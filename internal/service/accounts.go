package service

import (
	"encoding/json"
	"fmt"
	"math"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/cpa"
	"github.com/gsh20040816/cpa-billing-system/internal/db"
	"github.com/gsh20040816/cpa-billing-system/internal/domain"
)

var oauthQuotaURLs = map[string]string{
	"codex":  "https://chatgpt.com/backend-api/wham/usage",
	"xai":    "https://cli-chat-proxy.grok.com/v1/billing?format=credits",
	"claude": "https://api.anthropic.com/api/oauth/usage",
}

var quotaModelAliases = map[string]string{
	"codex_bengalfox": "gpt-5.3-codex-spark",
}

var additionalWindowRe = regexp.MustCompile(`(?i)^(.+?)\.(?:primary|secondary)_window$`)

func modelSlug(v string) string {
	s := strings.ToLower(strings.TrimSpace(v))
	if idx := strings.LastIndexByte(s, '/'); idx >= 0 {
		return s[idx+1:]
	}
	return s
}

func cpaAccountProvider(item map[string]any) string {
	p := strings.TrimSpace(strVal(item["provider"]))
	if p == "" {
		p = strings.TrimSpace(strVal(item["type"]))
	}
	return strings.ReplaceAll(strings.ToLower(p), "_", "-")
}

func oauthQuotaProvider(item map[string]any) string {
	p := cpaAccountProvider(item)
	if p == "codex" {
		return "codex"
	}
	if p == "xai" || p == "grok" {
		return "xai"
	}
	if _, ok := oauthQuotaURLs[p]; ok {
		return p
	}
	return ""
}

func upstreamAuthType(item map[string]any) (string, error) {
	v := strings.TrimSpace(strVal(item["account_type"]))
	if v == "" {
		v = strings.TrimSpace(strVal(item["auth_type"]))
	}
	if v == "" {
		v = "oauth"
	}
	norm := strings.ReplaceAll(strings.ReplaceAll(strings.ToLower(v), "-", "_"), " ", "_")
	if norm == "api_key" || norm == "apikey" || norm == "key" {
		return "api_key", nil
	}
	if norm == "oauth" || norm == "oauth2" {
		return "oauth", nil
	}
	return "", errBilling("不支持的 CPA 上游认证类型：" + v)
}

func cpaXAIHeaders(item map[string]any) map[string]string {
	h := map[string]string{
		"Authorization":        "Bearer $TOKEN$",
		"Accept":               "*/*",
		"Content-Type":         "application/json",
		"x-xai-token-auth":     "xai-grok-cli",
		"x-grok-client-version": "0.2.91",
		"User-Agent":           "grok-pager/0.2.91 grok-shell/0.2.91 (macos; aarch64)",
	}
	uid := strVal(item["sub"])
	if uid == "" {
		uid = strVal(item["user_id"])
	}
	if uid == "" {
		uid = strVal(item["userId"])
	}
	if uid == "" {
		if meta, ok := item["metadata"].(map[string]any); ok {
			uid = strVal(meta["sub"])
		}
	}
	if uid == "" {
		if attr, ok := item["attributes"].(map[string]any); ok {
			uid = strVal(attr["sub"])
		}
	}
	if uid != "" {
		h["x-userid"] = uid
	}
	return h
}

func quotaWindowLabel(sec *int64) string {
	if sec == nil || *sec <= 0 {
		return "窗口"
	}
	if *sec == 7*24*3600 {
		return "周"
	}
	if *sec >= 28*24*3600 && *sec <= 31*24*3600 {
		return "月"
	}
	return fmt.Sprintf("%g 小时", float64(*sec)/3600.0)
}

func parseQuotaRows(payload map[string]any) ([]map[string]any, *int) {
	if payload == nil {
		return []map[string]any{}, nil
	}
	// Claude shape
	if claudeRows := parseClaudeQuotaRows(payload); len(claudeRows) > 0 {
		return claudeRows, nil
	}
	// xAI shape
	if xaiRows := parseXAIQuotaRows(payload); len(xaiRows) > 0 {
		return xaiRows, nil
	}

	var rows []map[string]any
	winSeconds := func(w map[string]any) *int64 {
		v := anyFirst(w["limit_window_seconds"], w["limitWindowSeconds"], w["seconds"])
		if v == nil {
			return nil
		}
		n, err := anyToInt64(v)
		if err != nil {
			return nil
		}
		return &n
	}
	addWindow := func(key, prefix string, winAny any, scope string, metric any, allowed, limitReached any) {
		w, ok := winAny.(map[string]any)
		if !ok {
			return
		}
		sec := winSeconds(w)
		rows = append(rows, map[string]any{
			"key":                 key,
			"label":               prefix + " · " + quotaWindowLabel(sec),
			"scope":               scope,
			"metric":              metric,
			"plan_type":           anyFirst(payload["plan_type"], payload["planType"]),
			"used_percent":        anyFirst(w["used_percent"], w["usedPercent"]),
			"allowed":             anyFirst(w["allowed"], allowed),
			"limit_reached":       anyFirst(w["limit_reached"], w["limitReached"], limitReached),
			"window_seconds":      sec,
			"reset_at":            anyFirst(w["reset_at"], w["resetAt"]),
			"reset_after_seconds": anyFirst(w["reset_after_seconds"], w["resetAfterSeconds"]),
			"window_usage_tokens": nil,
			"window_usage_cost":   nil,
		})
	}

	if rl, ok := anyFirst(payload["rate_limit"], payload["rateLimit"]).(map[string]any); ok {
		addWindow("rate_limit.primary_window", "正常用量", anyFirst(rl["primary_window"], rl["primaryWindow"]), "window", nil, rl["allowed"], anyFirst(rl["limit_reached"], rl["limitReached"]))
		addWindow("rate_limit.secondary_window", "正常用量", anyFirst(rl["secondary_window"], rl["secondaryWindow"]), "window", nil, rl["allowed"], anyFirst(rl["limit_reached"], rl["limitReached"]))
	}
	if cr, ok := anyFirst(payload["code_review_rate_limit"], payload["codeReviewRateLimit"]).(map[string]any); ok {
		addWindow("code_review_rate_limit.primary_window", "代码审查", anyFirst(cr["primary_window"], cr["primaryWindow"]), "feature", "code-review", cr["allowed"], anyFirst(cr["limit_reached"], cr["limitReached"]))
		addWindow("code_review_rate_limit.secondary_window", "代码审查", anyFirst(cr["secondary_window"], cr["secondaryWindow"]), "feature", "code-review", cr["allowed"], anyFirst(cr["limit_reached"], cr["limitReached"]))
	}
	if addList, ok := anyFirst(payload["additional_rate_limits"], payload["additionalRateLimits"]).([]any); ok {
		for idx, itemAny := range addList {
			item, ok := itemAny.(map[string]any)
			if !ok {
				continue
			}
			name := strings.TrimSpace(strVal(anyFirst(item["limit_name"], item["limitName"], item["metered_feature"])))
			if name == "" {
				name = fmt.Sprintf("附加用量 %d", idx+1)
			}
			metric := nullableStr(strVal(anyFirst(item["metered_feature"], item["meteredFeature"])))
			ri, ok := anyFirst(item["rate_limit"], item["rateLimit"]).(map[string]any)
			if !ok {
				continue
			}
			addWindow(fmt.Sprintf("additional_rate_limits.%s.primary_window", name), name, anyFirst(ri["primary_window"], ri["primaryWindow"]), "additional", metric, ri["allowed"], anyFirst(ri["limit_reached"], ri["limitReached"]))
			addWindow(fmt.Sprintf("additional_rate_limits.%s.secondary_window", name), name, anyFirst(ri["secondary_window"], ri["secondaryWindow"]), "additional", metric, ri["allowed"], anyFirst(ri["limit_reached"], ri["limitReached"]))
		}
	}
	var credits *int
	if rc, ok := anyFirst(payload["rate_limit_reset_credits"], payload["rateLimitResetCredits"]).(map[string]any); ok {
		if ac := anyFirst(rc["available_count"], rc["availableCount"]); ac != nil {
			if n, err := anyToInt64(ac); err == nil {
				v := int(n)
				credits = &v
			}
		}
	}
	if rows == nil {
		rows = []map[string]any{}
	}
	return rows, credits
}

func parseXAIQuotaRows(payload map[string]any) []map[string]any {
	cfg, ok := payload["config"].(map[string]any)
	if !ok {
		return nil
	}
	hasAny := false
	for _, k := range []string{"creditUsagePercent", "credit_usage_percent", "currentPeriod", "current_period", "productUsage", "product_usage"} {
		if _, ok := cfg[k]; ok {
			hasAny = true
			break
		}
	}
	if !hasAny {
		return nil
	}
	period, _ := anyFirst(cfg["currentPeriod"], cfg["current_period"]).(map[string]any)
	start := anyFirst(period["start"], cfg["billingPeriodStart"], cfg["billing_period_start"])
	end := anyFirst(period["end"], cfg["billingPeriodEnd"], cfg["billing_period_end"])
	var sec *int64
	if st, err1 := time.Parse(time.RFC3339, strings.ReplaceAll(strVal(start), "Z", "+00:00")); err1 == nil {
		if et, err2 := time.Parse(time.RFC3339, strings.ReplaceAll(strVal(end), "Z", "+00:00")); err2 == nil && et.After(st) {
			v := int64(math.Round(et.Sub(st).Seconds()))
			sec = &v
		}
	}
	ptype := strings.ToUpper(strVal(period["type"]))
	if sec == nil {
		if strings.Contains(ptype, "WEEKLY") {
			v := int64(7 * 86400)
			sec = &v
		} else if strings.Contains(ptype, "MONTHLY") {
			v := int64(30 * 86400)
			sec = &v
		}
	}
	wlabel := quotaWindowLabel(sec)
	var rows []map[string]any
	addRow := func(key, label string, pct any, scope string) {
		var reached, allowed any
		if f, err := anyToFloat(pct); err == nil {
			r := f >= 100
			a := !r
			reached, allowed = r, a
		}
		rows = append(rows, map[string]any{
			"key": key, "label": label, "scope": scope, "metric": nil,
			"plan_type": anyFirst(payload["plan_type"], payload["planType"]),
			"used_percent": pct, "allowed": allowed, "limit_reached": reached,
			"window_seconds": sec, "reset_at": end, "reset_after_seconds": nil,
			"window_usage_tokens": nil, "window_usage_cost": nil,
		})
	}
	pct := anyFirst(cfg["creditUsagePercent"], cfg["credit_usage_percent"])
	if pct != nil || len(period) > 0 || end != nil {
		addRow("xai.credit_usage", "OAuth 用量 · "+wlabel, pct, "window")
	}
	if prods, ok := anyFirst(cfg["productUsage"], cfg["product_usage"]).([]any); ok {
		for _, pAny := range prods {
			p, ok := pAny.(map[string]any)
			if !ok {
				continue
			}
			name := strings.TrimSpace(strVal(p["product"]))
			ppct := anyFirst(p["usagePercent"], p["usage_percent"])
			if name == "" || ppct == nil {
				continue
			}
			addRow("xai.product."+name, name+" · "+wlabel, ppct, "feature")
		}
	}
	return rows
}

func parseClaudeQuotaRows(payload map[string]any) []map[string]any {
	labels := map[string]string{
		"five_hour": "正常用量", "seven_day": "正常用量",
		"seven_day_opus": "Opus", "seven_day_sonnet": "Sonnet",
		"seven_day_oauth_apps": "OAuth 应用", "seven_day_cowork": "Cowork",
		"iguana_necktie": "Fable 5",
	}
	var rows []map[string]any
	for key, valAny := range payload {
		lbl, known := labels[key]
		if !known && !strings.HasPrefix(key, "seven_day_") {
			continue
		}
		win, ok := valAny.(map[string]any)
		if !ok {
			continue
		}
		util := win["utilization"]
		if util == nil {
			continue
		}
		if _, isBool := util.(bool); isBool {
			continue
		}
		pct, err := anyToFloat(util)
		if err != nil || math.IsNaN(pct) || math.IsInf(pct, 0) || pct < 0 {
			continue
		}
		if lbl == "" {
			lbl = strings.TrimPrefix(key, "seven_day_")
		}
		sec := int64(604800)
		if key == "five_hour" {
			sec = 18000
		}
		shared := key == "five_hour" || key == "seven_day"
		scope := "feature"
		var metric any = key
		if shared {
			scope = "window"
			metric = nil
		}
		rows = append(rows, map[string]any{
			"key":                   "claude." + key,
			"label":                 lbl + " · " + quotaWindowLabel(&sec),
			"scope":                 scope,
			"metric":                metric,
			"plan_type":             nil,
			"used_percent":          pct,
			"allowed":               pct < 100,
			"limit_reached":         pct >= 100,
			"window_seconds":        sec,
			"reset_at":              win["resets_at"],
			"reset_after_seconds":   nil,
			"window_usage_tokens":   nil,
			"window_usage_cost":     nil,
			"local_usage_supported": shared,
		})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i]["key"].(string) < rows[j]["key"].(string) })
	return rows
}

func quotaModelInfo(q map[string]any) (string, string) {
	metric := modelSlug(strVal(q["metric"]))
	labels := map[string]string{"gpt-5.3-codex-spark": "GPT-5.3-Codex-Spark"}
	key := strVal(q["key"])
	if strings.HasPrefix(strings.ToLower(key), "additional_rate_limits.") {
		suf := key[len("additional_rate_limits."):]
		if m := additionalWindowRe.FindStringSubmatch(suf); len(m) == 2 {
			km := strings.TrimSpace(m[1])
			canon := modelSlug(km)
			if canon != "" {
				if lbl, ok := labels[canon]; ok {
					return canon, lbl
				}
				return canon, km
			}
		}
	}
	if alias, ok := quotaModelAliases[metric]; ok {
		metric = alias
	}
	if metric == "" {
		return "", ""
	}
	if lbl, ok := labels[metric]; ok {
		return metric, lbl
	}
	return metric, metric
}

func quotaResetGuard(identity map[string]any, quotaRows []map[string]any) map[string]any {
	weekly := []map[string]any{}
	for _, q := range quotaRows {
		var sec int64
		if sPtr, ok := q["window_seconds"].(*int64); ok && sPtr != nil {
			sec = *sPtr
		}
		lbl := strVal(q["label"])
		if sec != 7*86400 && !strings.Contains(lbl, "周") && !strings.Contains(strings.ToLower(lbl), "week") {
			continue
		}
		weekly = append(weekly, map[string]any{
			"key":           q["key"],
			"label":         lbl,
			"used_percent":  q["used_percent"],
			"allowed":       q["allowed"],
			"limit_reached": q["limit_reached"],
			"reset_at":      q["reset_at"],
		})
	}
	cpaSt := strings.ToLower(strings.TrimSpace(strVal(identity["status"])))
	if cpaSt == "" {
		cpaSt = "unknown"
	}
	msg := strings.TrimSpace(strVal(identity["status_message"]))
	msgLow := strings.ToLower(msg)
	statusSig := cpaSt == "error" || cpaSt == "paused" || boolVal(identity["unavailable"])
	if !statusSig {
		for _, w := range []string{"quota", "limit", "rate", "cooldown", "exhaust", "暂停", "限额", "用量"} {
			if strings.Contains(msgLow, w) {
				statusSig = true
				break
			}
		}
	}
	winSig := false
	for _, w := range weekly {
		if b, ok := w["limit_reached"].(bool); ok && b {
			winSig = true
			break
		}
		if b, ok := w["allowed"].(bool); ok && !b {
			winSig = true
			break
		}
	}
	exhausted := len(weekly) > 0 && (statusSig || winSig)
	reqConf := 3
	if exhausted {
		reqConf = 2
	}
	return map[string]any{
		"weekly_windows":         weekly,
		"weekly_exhausted":       exhausted,
		"required_confirmations": reqConf,
		"cpa_status":             cpaSt,
		"cpa_status_message":     nullableStr(msg),
		"cpa_unavailable":        boolVal(identity["unavailable"]),
	}
}

func quotaAvailableEstimate(usedPctAny any, costNano int64) map[string]any {
	out := map[string]any{
		"status":                              "unavailable",
		"reason":                              nil,
		"basis_cost_nano_usd":                 costNano,
		"basis_cost":                          domain.FormatUSDNano(costNano),
		"used_percent_min":                    nil,
		"used_percent_max":                    nil,
		"available_percent_min":               nil,
		"available_percent_max":               nil,
		"estimated_total_cost_lower_nano_usd": nil,
		"estimated_total_cost_upper_nano_usd": nil,
		"estimated_total_cost_lower":          nil,
		"estimated_total_cost_upper":          nil,
		"available_cost_lower_nano_usd":       nil,
		"available_cost_upper_nano_usd":       nil,
		"available_cost_lower":                nil,
		"available_cost_upper":                nil,
	}
	obs, err := anyToFloat(usedPctAny)
	if err != nil || math.IsNaN(obs) || math.IsInf(obs, 0) || obs < 0 || obs > 100 {
		out["reason"] = "invalid_percent"
		return out
	}
	lower := math.Max(obs-0.5, 0)
	upper := math.Min(obs+0.5, 100)
	pctText := func(v float64) string {
		s := fmt.Sprintf("%.1f", v)
		s = strings.TrimRight(s, "0")
		s = strings.TrimRight(s, ".")
		if s == "" {
			return "0"
		}
		return s
	}
	out["used_percent_min"] = pctText(lower)
	out["used_percent_max"] = pctText(upper)
	out["available_percent_min"] = pctText(math.Max(0, 100-upper))
	out["available_percent_max"] = pctText(math.Min(100, 100-lower))
	if obs <= 0 {
		out["reason"] = "zero_percent"
		return out
	}
	if costNano <= 0 {
		out["reason"] = "zero_cost"
		return out
	}

	calcCost := func(numFactor, pct float64) int64 {
		r := new(big.Rat).Mul(big.NewRat(costNano, 1), new(big.Rat).SetFloat64(numFactor/pct))
		v, _ := r.Float64()
		res := int64(math.Round(v))
		if res < 0 {
			return 0
		}
		return res
	}
	totLow := calcCost(100, upper)
	lowCost := calcCost(100-upper, upper)
	out["status"] = "estimated"
	out["estimated_total_cost_lower_nano_usd"] = totLow
	out["estimated_total_cost_lower"] = domain.FormatUSDNano(totLow)
	out["available_cost_lower_nano_usd"] = lowCost
	out["available_cost_lower"] = domain.FormatUSDNano(lowCost)
	if lower > 0 {
		totUp := calcCost(100, lower)
		upCost := calcCost(100-lower, lower)
		out["estimated_total_cost_upper_nano_usd"] = totUp
		out["estimated_total_cost_upper"] = domain.FormatUSDNano(totUp)
		out["available_cost_upper_nano_usd"] = upCost
		out["available_cost_upper"] = domain.FormatUSDNano(upCost)
	}
	return out
}

func (s *Service) externalTimestampMs(v any) *int64 {
	if v == nil || v == "" {
		return nil
	}
	switch x := v.(type) {
	case float64:
		n := int64(x)
		if n <= 10_000_000_000 {
			n *= 1000
		}
		return &n
	case int64:
		n := x
		if n <= 10_000_000_000 {
			n *= 1000
		}
		return &n
	case int:
		n := int64(x)
		if n <= 10_000_000_000 {
			n *= 1000
		}
		return &n
	default:
		ms, err := s.parseLocalTimeMs(fmt.Sprint(v))
		if err != nil {
			return nil
		}
		return &ms
	}
}

func (s *Service) stableQuotaWindowStart(accountID, quotaKey string, cand *int64) *int64 {
	if cand == nil {
		return nil
	}
	k := accountID + "|" + quotaKey
	s.quotaWinMu.Lock()
	defer s.quotaWinMu.Unlock()
	cur, ok := s.quotaWinStarts[k]
	if !ok || math.Abs(float64(*cand-cur)) >= 5*60_000 {
		s.quotaWinStarts[k] = *cand
		return cand
	}
	v := cur
	return &v
}

func (s *Service) cpaUsageQuotaItem(provider, accountID, authIndex string, refreshedAt *string, headers map[string]string, resetMeta map[string]any) map[string]any {
	res := map[string]any{
		"account_id":              accountID,
		"auth_index":              authIndex,
		"status":                  "failed",
		"refreshed_at":            refreshedAt,
		"quota":                   map[string]any{},
		"reset_credits_available": nil,
		"reset_credits":           []any{},
		"reset_credits_error":     nil,
	}
	for k, v := range resetMeta {
		res[k] = v
	}
	callRes, err := s.CPA.APICall(authIndex, "GET", oauthQuotaURLs[provider], headers, "")
	if err != nil {
		res["error"] = "额度读取失败：" + err.Error()
		return res
	}
	code, _ := anyToInt64(callRes["status_code"])
	if code > 0 {
		res["http_status_code"] = code
	} else {
		res["http_status_code"] = nil
	}
	if code < 200 || code >= 300 {
		res["error"] = fmt.Sprintf("上游额度接口返回 HTTP %d", code)
		return res
	}
	var payload map[string]any
	switch b := callRes["body"].(type) {
	case string:
		if strings.TrimSpace(b) != "" {
			if err := json.Unmarshal([]byte(b), &payload); err != nil {
				res["error"] = "上游额度响应不是 JSON 对象"
				return res
			}
		}
	case map[string]any:
		payload = b
	}
	if payload == nil {
		res["error"] = "上游额度响应不是 JSON 对象"
		return res
	}
	if provider == "xai" && len(parseXAIQuotaRows(payload)) == 0 {
		res["error"] = "上游额度响应不是有效的 xAI billing 对象"
		return res
	}
	if provider == "claude" && len(parseClaudeQuotaRows(payload)) == 0 {
		res["error"] = "上游额度响应没有有效的 Claude 额度窗口"
		return res
	}
	res["status"] = "completed"
	res["quota"] = payload
	return res
}

func (s *Service) cpaQuotaItem(item map[string]any, refreshedAt *string, force bool) map[string]any {
	authIndex := strings.TrimSpace(strVal(item["auth_index"]))
	accountID := strings.TrimSpace(strVal(item["id"]))
	if authIndex == "" || accountID == "" {
		return nil
	}
	unsupported := map[string]any{
		"account_id": accountID, "auth_index": authIndex, "status": "unsupported",
		"refreshed_at": nil, "quota": map[string]any{},
	}
	at, err := upstreamAuthType(item)
	if err != nil || at == "api_key" {
		return unsupported
	}
	if boolVal(item["disabled"]) || boolVal(item["unavailable"]) {
		return unsupported
	}
	qp := oauthQuotaProvider(item)
	if qp == "" {
		return unsupported
	}
	if qp == "xai" {
		return s.cpaUsageQuotaItem(qp, accountID, authIndex, refreshedAt, cpaXAIHeaders(item), nil)
	}
	if qp == "claude" {
		return s.cpaUsageQuotaItem(qp, accountID, authIndex, refreshedAt, map[string]string{
			"Authorization":  "Bearer $TOKEN$",
			"Content-Type":   "application/json",
			"anthropic-beta": "oauth-2025-04-20",
			"User-Agent":     "claude-cli/2.1.280 (external, cli)",
		}, nil)
	}
	var acctTokID string
	if idTok, ok := item["id_token"].(map[string]any); ok {
		acctTokID = strVal(anyFirst(idTok["chatgpt_account_id"], idTok["chatgptAccountId"]))
	}
	resetMeta := map[string]any{
		"reset_credits_available": nil,
		"reset_credits":           []any{},
		"reset_credits_error":     nil,
	}
	var wg sync.WaitGroup
	var usageRes map[string]any
	wg.Add(2)
	go func() {
		defer wg.Done()
		if rc, err := s.CPA.CodexResetCredits(authIndex, acctTokID, force); err == nil {
			resetMeta["reset_credits_available"] = rc.AvailableCount
			resetMeta["reset_credits"] = rc.Credits
		} else {
			resetMeta["reset_credits_error"] = err.Error()
		}
	}()
	go func() {
		defer wg.Done()
		usageRes = s.cpaUsageQuotaItem(qp, accountID, authIndex, refreshedAt, cpa.CodexHeaders(acctTokID, false), nil)
	}()
	wg.Wait()
	for k, v := range resetMeta {
		usageRes[k] = v
	}
	return usageRes
}

func (s *Service) AccountsSnapshot(force bool) (map[string]any, error) {
	rawAny, err := s.ttlCached("cpa_accounts_raw", 120*time.Second, force, func() (any, error) {
		files, err := s.CPA.UpstreamChannels()
		if err != nil {
			return nil, errDep("CPA 上游账号服务不可用")
		}
		refreshedAt := s.isoTimestampVal(db.NowMs())
		items := make([]map[string]any, len(files))
		sem := make(chan struct{}, 8)
		var wg sync.WaitGroup
		for i, f := range files {
			wg.Add(1)
			go func(idx int, identity map[string]any) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()
				items[idx] = s.cpaQuotaItem(identity, &refreshedAt, force)
			}(i, f)
		}
		wg.Wait()
		filtered := make([]map[string]any, 0, len(items))
		for _, it := range items {
			if it != nil {
				filtered = append(filtered, it)
			}
		}
		return map[string]any{"files": files, "quota_items": filtered}, nil
	})
	if err != nil {
		return nil, err
	}
	raw := rawAny.(map[string]any)
	files := raw["files"].([]map[string]any)
	quotaItems := raw["quota_items"].([]map[string]any)

	quotaByAuth := make(map[string]map[string]any)
	for _, qi := range quotaItems {
		quotaByAuth[strVal(qi["auth_index"])] = qi
	}

	accounts := make([]map[string]any, 0, len(files))
	authByAccount := make(map[string]string)

	for _, identity := range files {
		accountID := strings.TrimSpace(strVal(identity["id"]))
		authIndex := strings.TrimSpace(strVal(identity["auth_index"]))
		if accountID == "" || authIndex == "" {
			continue
		}
		authByAccount[accountID] = authIndex
		qi := quotaByAuth[authIndex]
		var qPayload map[string]any
		if qi != nil {
			qPayload, _ = qi["quota"].(map[string]any)
		}
		qRows, credits := parseQuotaRows(qPayload)
		for _, qr := range qRows {
			rMs := s.externalTimestampMs(qr["reset_at"])
			qr["_reset_at_ms"] = rMs
			qr["reset_at"] = s.isoTimestamp(rMs)
		}
		guard := quotaResetGuard(identity, qRows)
		idTok, _ := identity["id_token"].(map[string]any)
		planType := anyFirst(identity["plan_type"], identity["planType"], idTok["plan_type"], idTok["planType"])
		qStatus := "unsupported"
		if qi != nil && strVal(qi["status"]) != "" {
			qStatus = strVal(qi["status"])
		}
		authType, err := upstreamAuthType(identity)
		if err != nil {
			authType = "oauth"
		}
		disabled := boolVal(identity["disabled"]) || boolVal(identity["unavailable"])
		succCnt, _ := anyToInt64(identity["success"])
		failCnt, _ := anyToInt64(identity["failed"])
		var sr *float64
		if succCnt+failCnt > 0 {
			v := math.Round(float64(succCnt)*100/float64(succCnt+failCnt)*100) / 100
			sr = &v
		}
		name := strVal(anyFirst(identity["label"], identity["name"], identity["account"], identity["email"]))
		if name == "" {
			name = "上游账号 " + accountID
		}
		cpaStatus := strVal(identity["status"])
		if cpaStatus == "" {
			cpaStatus = "unknown"
		}
		var rcAvail any = credits
		if qi != nil && qi["reset_credits_available"] != nil {
			rcAvail = qi["reset_credits_available"]
		}
		var rcList any = []any{}
		if qi != nil && qi["reset_credits"] != nil {
			rcList = qi["reset_credits"]
		}
		var rcErr any
		var qRefAt, qHTTP, qErr any
		if qi != nil {
			rcErr = qi["reset_credits_error"]
			qRefAt = qi["refreshed_at"]
			qHTTP = qi["http_status_code"]
			qErr = qi["error"]
		}
		canRefresh := authType == "oauth" && oauthQuotaProvider(identity) != "" && !disabled
		accounts = append(accounts, map[string]any{
			"id":           accountID,
			"name":         name,
			"type":         identity["type"],
			"provider":     anyFirst(identity["provider"], identity["type"]),
			"auth_type":    authType,
			"plan_type":    planType,
			"disabled":     disabled,
			"active_start": idTok["chatgpt_subscription_active_start"],
			"active_until": idTok["chatgpt_subscription_active_until"],
			"usage": map[string]any{
				"requests": 0, "success": 0, "failed": 0, "success_rate": nil,
				"input_tokens": 0, "output_tokens": 0, "reasoning_tokens": 0,
				"cached_tokens": 0, "cache_read_tokens": 0, "cache_creation_tokens": 0,
				"total_tokens": 0, "cost_nano_usd": 0, "cost": "0.0000", "unpriced": 0,
				"first_used_at": nil, "last_used_at": nil, "source": "billing-panel",
			},
			"health": map[string]any{
				"total_success": succCnt, "total_failure": failCnt, "success_rate": sr,
				"window_seconds": nil, "window_start": nil, "window_end": nil, "buckets": []any{},
			},
			"quota":                   qRows,
			"quota_status":            qStatus,
			"quota_refreshed_at":      qRefAt,
			"quota_http_status":       qHTTP,
			"quota_error":             qErr,
			"cpa_status":              cpaStatus,
			"cpa_status_message":      nullableStr(strVal(identity["status_message"])),
			"cpa_unavailable":         boolVal(identity["unavailable"]),
			"quota_reset_guard":       guard,
			"reset_credits_available": rcAvail,
			"reset_credits":           rcList,
			"reset_credits_error":     rcErr,
			"can_refresh":             canRefresh,
		})
	}
	sort.Slice(accounts, func(i, j int) bool {
		di, dj := accounts[i]["disabled"].(bool), accounts[j]["disabled"].(bool)
		if di != dj {
			return !di
		}
		return strings.ToLower(accounts[i]["name"].(string)) < strings.ToLower(accounts[j]["name"].(string))
	})

	s.hydrateAccountUsage(accounts, authByAccount)
	return map[string]any{
		"accounts":   accounts,
		"inspection": accountInspection(accounts),
	}, nil
}

func (s *Service) hydrateAccountUsage(accounts []map[string]any, authByAccount map[string]string) {
	current := db.NowMs()

	// 1. Lifetime aggregates from usage_rollups_hourly (instant!)
	aggRows, err := s.DB.Query(`
		SELECT auth_index,
		       sum(request_count),
		       sum(CASE WHEN failed = 0 THEN request_count ELSE 0 END),
		       sum(CASE WHEN failed != 0 THEN request_count ELSE 0 END),
		       sum(input_tokens), sum(output_tokens), sum(reasoning_tokens),
		       sum(cached_tokens), sum(cache_read_tokens), sum(cache_creation_tokens),
		       sum(total_tokens), sum(cost_nano_usd),
		       sum(CASE WHEN priced = 0 THEN request_count ELSE 0 END),
		       min(first_occurred_at_ms), max(last_occurred_at_ms)
		FROM usage_rollups_hourly
		WHERE auth_index != ''
		GROUP BY auth_index`)
	aggByAuth := make(map[string]map[string]any)
	if err == nil {
		for aggRows.Next() {
			var ai string
			var req, succ, fail, inT, outT, reasT, cachedT, crT, ccT, totT, cost, unpriced, fMs, lMs int64
			if aggRows.Scan(&ai, &req, &succ, &fail, &inT, &outT, &reasT, &cachedT, &crT, &ccT, &totT, &cost, &unpriced, &fMs, &lMs) == nil {
				var sr *float64
				if req > 0 {
					v := math.Round(float64(succ)*100/float64(req)*100) / 100
					sr = &v
				}
				var fPtr, lPtr *int64
				if fMs > 0 {
					v := fMs
					fPtr = &v
				}
				if lMs > 0 {
					v := lMs
					lPtr = &v
				}
				effComp := cachedT - crT - ccT
				if effComp < 0 {
					effComp = 0
				}
				aggByAuth[ai] = map[string]any{
					"requests": req, "success": succ, "failed": fail, "success_rate": sr,
					"input_tokens": inT, "output_tokens": outT, "reasoning_tokens": reasT,
					"cached_tokens": effComp, "cache_read_tokens": crT, "cache_creation_tokens": ccT,
					"total_tokens": totT, "cost_nano_usd": cost, "cost": domain.FormatUSDNano(cost),
					"unpriced": unpriced, "first_used_at": s.isoTimestamp(fPtr), "last_used_at": s.isoTimestamp(lPtr),
					"source": "billing-panel",
				}
			}
		}
		aggRows.Close()
	}

	// 2. Window usage: query pre-aggregated usage_rollups_hourly in billing.sqlite once (sub-ms, avoids scanning 9.9GB usage.sqlite per account).
	type winReq struct {
		acctIdx       int
		authIndex     string
		quota         map[string]any
		startMs       *int64
		endMs         int64
		modelMetric   string
		modelLabel    string
		excludedModel []string
		addLabels     map[string]string
		addMetrics    []string
	}
	var allReqs []winReq
	minHourMs := current
	hasAllOpen := false

	for idx, acct := range accounts {
		ai := authByAccount[acct["id"].(string)]
		if u, ok := aggByAuth[ai]; ok {
			acct["usage"] = u
		}
		qRows, _ := acct["quota"].([]map[string]any)
		addLabels := make(map[string]string)
		for _, q := range qRows {
			if q["scope"] == "additional" {
				if metric, lbl := quotaModelInfo(q); metric != "" {
					if _, exists := addLabels[metric]; !exists {
						addLabels[metric] = lbl
					}
				}
			}
		}
		addMetrics := sortedKeys(func() map[string]bool {
			m := make(map[string]bool)
			for k := range addLabels {
				m[k] = true
			}
			return m
		}())

		for _, q := range qRows {
			if supp, ok := q["local_usage_supported"].(bool); ok && !supp {
				delete(q, "_reset_at_ms")
				q["usage_filter"] = map[string]any{"mode": "upstream_scope", "models": []string{}, "display_models": []string{}}
				q["available_estimate"] = map[string]any{"status": "unavailable", "reason": "upstream_scope"}
				continue
			}
			var winSec int64
			if sPtr, ok := q["window_seconds"].(*int64); ok && sPtr != nil {
				winSec = *sPtr
			}
			rPtr, _ := q["_reset_at_ms"].(*int64)
			delete(q, "_reset_at_ms")
			if rPtr == nil && q["reset_after_seconds"] != nil {
				if ras, err := anyToInt64(q["reset_after_seconds"]); err == nil {
					v := current + ras*1000
					rPtr = &v
				}
			}
			winEnd := current
			if rPtr != nil && *rPtr < current {
				winEnd = *rPtr
			}
			var candStart *int64
			if winSec > 0 {
				var cs int64
				if rPtr != nil {
					cs = *rPtr - winSec*1000
				} else {
					cs = current - winSec*1000
				}
				candStart = &cs
			}
			qKey := strVal(anyFirst(q["key"], q["label"]))
			if qKey == "" {
				qKey = "unknown"
			}
			winStart := s.stableQuotaWindowStart(acct["id"].(string), qKey, candStart)
			if winStart == nil {
				hasAllOpen = true
			} else {
				sh := (*winStart / 3_600_000) * 3_600_000
				if sh < minHourMs {
					minHourMs = sh
				}
			}
			isAdd := q["scope"] == "additional"
			var mm, ml string
			if isAdd {
				mm, ml = quotaModelInfo(q)
			}
			var excl []string
			if !isAdd {
				excl = addMetrics
			}
			allReqs = append(allReqs, winReq{idx, ai, q, winStart, winEnd, mm, ml, excl, addLabels, addMetrics})
		}
	}
	if len(allReqs) == 0 {
		return
	}
	if hasAllOpen {
		minHourMs = 0
	}

	type rollupSample struct {
		hourMs, req, tok, cost, unpriced int64
		slug                             string
	}
	byAuthSamples := make(map[string][]rollupSample)
	if rRows, err := s.DB.Query(`
		SELECT auth_index, hour_ms, model,
		       sum(request_count), sum(total_tokens), sum(cost_nano_usd),
		       sum(CASE WHEN priced = 0 THEN request_count ELSE 0 END)
		FROM usage_rollups_hourly
		WHERE auth_index != '' AND hour_ms >= ?
		GROUP BY auth_index, hour_ms, model`, minHourMs); err == nil {
		for rRows.Next() {
			var ai, mod string
			var hMs, req, tok, cost, unp int64
			if rRows.Scan(&ai, &hMs, &mod, &req, &tok, &cost, &unp) == nil {
				byAuthSamples[ai] = append(byAuthSamples[ai], rollupSample{
					hourMs: hMs, req: req, tok: tok, cost: cost, unpriced: unp, slug: modelSlug(mod),
				})
			}
		}
		rRows.Close()
	}

	for _, r := range allReqs {
		samples := byAuthSamples[r.authIndex]
		var startHourMs int64
		if r.startMs != nil {
			startHourMs = (*r.startMs / 3_600_000) * 3_600_000
		}
		endHourMs := (r.endMs / 3_600_000) * 3_600_000
		var wReq, wTok, wCost, wUnpriced int64
		for _, sp := range samples {
			if sp.hourMs > endHourMs {
				continue
			}
			if r.startMs != nil && sp.hourMs < startHourMs {
				continue
			}
			if r.modelMetric != "" && sp.slug != r.modelMetric {
				continue
			}
			if len(r.excludedModel) > 0 {
				excluded := false
				for _, ex := range r.excludedModel {
					if sp.slug == ex {
						excluded = true
						break
					}
				}
				if excluded {
					continue
				}
			}
			wReq += sp.req
			wTok += sp.tok
			wCost += sp.cost
			wUnpriced += sp.unpriced
		}
		q := r.quota
		if r.modelMetric != "" {
			disp := r.modelLabel
			if disp == "" {
				disp = r.modelMetric
			}
			q["usage_filter"] = map[string]any{"mode": "only_model", "models": []string{r.modelMetric}, "display_models": []string{disp}}
		} else if len(r.addMetrics) > 0 {
			dispModels := make([]string, len(r.addMetrics))
			for idx, am := range r.addMetrics {
				dispModels[idx] = r.addLabels[am]
			}
			q["usage_filter"] = map[string]any{"mode": "all_except_models", "models": r.addMetrics, "display_models": dispModels}
		} else {
			q["usage_filter"] = map[string]any{"mode": "all_models", "models": []string{}, "display_models": []string{}}
		}
		q["window_started_at"] = s.isoTimestamp(r.startMs)
		q["window_ended_at"] = s.isoTimestamp(&r.endMs)
		q["window_usage_requests"] = wReq
		q["window_usage_tokens"] = wTok
		q["window_usage_cost"] = domain.FormatUSDNano(wCost)
		q["window_unpriced"] = wUnpriced
		q["available_estimate"] = quotaAvailableEstimate(q["used_percent"], wCost)
		q["usage_source"] = "billing-panel"
	}
}

func accountInspection(accounts []map[string]any) map[string]any {
	results := make([]map[string]any, 0, len(accounts))
	var completed, normal, limitReached, unauth, otherFail int
	for _, a := range accounts {
		st := strVal(a["quota_status"])
		if st == "completed" {
			completed++
		} else if st == "failed" {
			otherFail++
		}
		hasLimit := false
		for _, q := range a["quota"].([]map[string]any) {
			if b, ok := q["limit_reached"].(bool); ok && b {
				hasLimit = true
				break
			}
		}
		httpSt, _ := anyToInt64(a["quota_http_status"])
		hasAuthFail := httpSt == 401 || httpSt == 402
		if hasLimit {
			limitReached++
		} else if st == "completed" && !hasAuthFail {
			normal++
		}
		if hasAuthFail {
			unauth++
		}
		resSt := st
		if hasLimit {
			resSt = "limit_reached"
		}
		results = append(results, map[string]any{
			"account_id":   a["id"],
			"name":         a["name"],
			"type":         a["type"],
			"status":       resSt,
			"refreshed_at": a["quota_refreshed_at"],
		})
	}
	return map[string]any{
		"total": len(accounts), "cached": completed, "running": 0, "completed": completed,
		"normal": normal, "limit_reached": limitReached,
		"unauthorized_401": unauth, "payment_required_402": 0, "unauthorized_401_402": unauth,
		"other_failed": otherFail, "unknown": 0, "results": results,
	}
}

func (s *Service) RefreshAccountQuotas(accountIDs []string) (map[string]any, error) {
	snap, err := s.AccountsSnapshot(true)
	if err != nil {
		return nil, err
	}
	accts := snap["accounts"].([]map[string]any)
	refreshable := make(map[string]bool)
	for _, a := range accts {
		if b, _ := a["can_refresh"].(bool); b {
			refreshable[a["id"].(string)] = true
		}
	}
	selected := make(map[string]bool)
	if len(accountIDs) == 0 {
		for id := range refreshable {
			selected[id] = true
		}
	} else {
		for _, id := range accountIDs {
			if !refreshable[id] {
				return nil, errBilling("上游账号不存在、未支持额度查询或已失效")
			}
			selected[id] = true
		}
	}
	rejected := []map[string]any{}
	for _, a := range accts {
		id := a["id"].(string)
		if selected[id] && a["quota_status"] == "failed" {
			errMsg := strVal(a["quota_error"])
			if errMsg == "" {
				errMsg = "额度读取失败"
			}
			rejected = append(rejected, map[string]any{"account_id": id, "error": errMsg})
		}
	}
	return map[string]any{
		"tasks":      []any{},
		"rejected":   rejected,
		"accepted":   len(selected) - len(rejected),
		"skipped":    len(refreshable) - len(selected),
		"limit":      len(refreshable),
		"accounts":   accts,
		"inspection": snap["inspection"],
	}, nil
}

func (s *Service) ResetAccountQuota(accountID, reason string, confirmations int, operatorID *int64, operatorType string) (map[string]any, error) {
	if strings.TrimSpace(reason) == "" {
		return nil, errBilling("重置上游 Codex 额度必须填写原因")
	}
	files, err := s.CPA.UpstreamChannels()
	if err != nil {
		return nil, errDep("CPA 上游账号服务不可用")
	}
	var target map[string]any
	for _, f := range files {
		if strVal(f["id"]) == accountID {
			target = f
			break
		}
	}
	if target == nil {
		return nil, errBilling("上游账号不存在或已失效")
	}
	nowStr := s.isoTimestampVal(db.NowMs())
	qi := s.cpaQuotaItem(target, &nowStr, true)
	if qi == nil {
		return nil, errBilling("上游账号不存在或已失效")
	}
	qPayload, _ := qi["quota"].(map[string]any)
	qRows, _ := parseQuotaRows(qPayload)
	for _, qr := range qRows {
		rMs := s.externalTimestampMs(qr["reset_at"])
		qr["reset_at"] = s.isoTimestamp(rMs)
	}
	guard := quotaResetGuard(target, qRows)
	reqConf := guard["required_confirmations"].(int)
	if confirmations < reqConf {
		if reqConf == 3 {
			return nil, errBilling("当前 CPA 未报告本周额度已耗尽或账号已暂停，必须完成三次确认")
		}
		return nil, errBilling("重置上游 Codex 额度必须完成二次确认")
	}
	if rcErr := strVal(qi["reset_credits_error"]); rcErr != "" {
		return nil, errDep(rcErr)
	}
	credits, _ := qi["reset_credits"].([]cpa.ResetCreditItem)
	if len(credits) == 0 {
		return nil, errBilling("该账号没有可用的主动重置次数")
	}
	if boolVal(target["disabled"]) || boolVal(target["unavailable"]) {
		return nil, errBilling("已停用的上游账号不能重置上游 Codex 额度")
	}
	var acctTokID string
	if idTok, ok := target["id_token"].(map[string]any); ok {
		acctTokID = strVal(anyFirst(idTok["chatgpt_account_id"], idTok["chatgptAccountId"]))
	}
	winReset, err := s.CPA.ConsumeCodexResetCredit(strVal(target["auth_index"]), acctTokID)
	if err != nil {
		return nil, errDep("上游 Codex 主动重置失败：" + err.Error())
	}
	s.ttlInvalidate("cpa_accounts_raw")
	_, _, _ = operatorType, operatorID, reason
	return map[string]any{
		"ok":                     true,
		"account_id":             accountID,
		"status":                 "reset",
		"windows_reset":          winReset,
		"required_confirmations": reqConf,
	}, nil
}

func anyFirst(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func strVal(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}

func boolVal(v any) bool {
	b, _ := v.(bool)
	return b
}

func anyToInt64(v any) (int64, error) {
	switch x := v.(type) {
	case int64:
		return x, nil
	case int:
		return int64(x), nil
	case float64:
		return int64(x), nil
	case string:
		return strconv.ParseInt(strings.TrimSpace(x), 10, 64)
	default:
		return 0, fmt.Errorf("not int")
	}
}

func anyToFloat(v any) (float64, error) {
	switch x := v.(type) {
	case float64:
		return x, nil
	case int64:
		return float64(x), nil
	case int:
		return float64(x), nil
	case string:
		return strconv.ParseFloat(strings.TrimSpace(x), 64)
	default:
		return 0, fmt.Errorf("not float")
	}
}
