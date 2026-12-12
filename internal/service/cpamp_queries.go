package service

import (
	"database/sql"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/db"
	"github.com/gsh20040816/cpa-billing-system/internal/domain"
)

type RequestQuery struct {
	RangeName   string
	CycleName   string
	CustomHours *int
	Start       string
	End         string
	Models      []string
	Tier        string
	Provider    string
	Status      string
	KeyID       *int64
	FailureCode *int
	MinTokens   *int64
	MaxTokens   *int64
	MinCost     string
	MaxCost     string
	MinLatency  *int64
	MaxLatency  *int64
	MinTTFT     *int64
	MaxTTFT     *int64
	MinTPS      *float64
	MaxTPS      *float64
	LongContext *bool
	QueryText   string
	Sort        string
	Page        int
	PageSize    int
}

func (s *Service) RequestFilterOptions(userID *int64, allUsers bool, keyID *int64) (map[string]any, error) {
	if (userID == nil) != allUsers {
		return nil, errBilling("请求查询范围无效")
	}
	if keyID != nil && *keyID < 1 {
		return nil, errBilling("API Key 查询范围无效")
	}
	if !allUsers {
		users, _ := s.loadUsersMap()
		if users[*userID] == nil {
			return nil, errBilling("用户不存在")
		}
	}

	var args []any
	var conds []string
	if !allUsers {
		conds = append(conds, "telegram_user_id = ?")
		args = append(args, *userID)
	}
	var targetHash string
	if keyID != nil {
		err := s.DB.QueryRow(`SELECT cpamp_hash FROM api_keys WHERE id = ?`, *keyID).Scan(&targetHash)
		if err == sql.ErrNoRows {
			return map[string]any{
				"models": []string{}, "tiers": []string{}, "providers": []string{},
				"failure_codes": []int{}, "keys": []any{}, "range": map[string]any{"start": nil, "end": nil},
			}, nil
		} else if err != nil {
			return nil, err
		}
		conds = append(conds, "api_key_hash = ?")
		args = append(args, targetHash)
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}

	modelSet := make(map[string]bool)
	tierSet := make(map[string]bool)
	provSet := make(map[string]bool)
	keyHashSet := make(map[string]bool)
	var minMs, maxMs *int64

	rows, err := s.DB.Query(`
		SELECT model, service_tier, provider, api_key_hash,
		       min(first_occurred_at_ms), max(last_occurred_at_ms)
		FROM usage_rollups_hourly `+where+`
		GROUP BY model, service_tier, provider, api_key_hash`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var m, tier, prov, kh string
		var fMs, lMs int64
		if err := rows.Scan(&m, &tier, &prov, &kh, &fMs, &lMs); err != nil {
			return nil, err
		}
		if m != "" {
			modelSet[m] = true
		}
		if tier != "" {
			tierSet[tier] = true
		}
		if prov != "" {
			provSet[prov] = true
		}
		if kh != "" {
			keyHashSet[kh] = true
		}
		if fMs > 0 && (minMs == nil || fMs < *minMs) {
			v := fMs
			minMs = &v
		}
		if lMs > 0 && (maxMs == nil || lMs > *maxMs) {
			v := lMs
			maxMs = &v
		}
	}

	// Also grab distinct failure codes from bounded recent CPAMP rows (using idx_usage_events_timestamp + 5m cache, never full-scanning 9.9GB).
	cacheKey := "cpamp_fail_codes:" + targetHash
	fcAny, _ := s.ttlCached(cacheKey, 5*time.Minute, false, func() (any, error) {
		var codes []int
		cpampDB, err := s.openCPAMP()
		if err != nil {
			return codes, nil
		}
		defer cpampDB.Close()
		cutoffMs := db.NowMs() - 30*86_400_000
		var fcQuery string
		var fcArgs []any
		if targetHash != "" {
			fcQuery = `SELECT DISTINCT fail_status_code FROM (SELECT fail_status_code FROM usage_events WHERE api_key_hash = ? AND fail_status_code IS NOT NULL ORDER BY timestamp_ms DESC LIMIT 2000)`
			fcArgs = []any{targetHash}
		} else {
			fcQuery = `SELECT DISTINCT fail_status_code FROM (SELECT fail_status_code FROM usage_events WHERE timestamp_ms >= ? AND fail_status_code IS NOT NULL ORDER BY timestamp_ms DESC LIMIT 5000)`
			fcArgs = []any{cutoffMs}
		}
		if fcRows, err := cpampDB.Query(fcQuery, fcArgs...); err == nil {
			for fcRows.Next() {
				var code int
				if fcRows.Scan(&code) == nil {
					codes = append(codes, code)
				}
			}
			fcRows.Close()
		}
		sort.Ints(codes)
		return codes, nil
	})
	failCodes, _ := fcAny.([]int)
	if failCodes == nil {
		failCodes = []int{}
	}

	// Keys belonging to scope
	type kItem struct {
		ID     int64  `json:"id"`
		Masked string `json:"masked"`
		Name   any    `json:"name"`
		Status string `json:"status"`
	}
	var keysOut []kItem
	kQuery := `SELECT id, cpamp_hash, masked_value, coalesce(display_name,''), status FROM api_keys ORDER BY id DESC`
	if kRows, err := s.DB.Query(kQuery); err == nil {
		for kRows.Next() {
			var id int64
			var hash, masked, name, st string
			if kRows.Scan(&id, &hash, &masked, &name, &st) == nil {
				if keyID != nil && id != *keyID {
					continue
				}
				if !allUsers && !keyHashSet[hash] {
					// check current or past ownership
					var owned int
					_ = s.DB.QueryRow(`SELECT 1 FROM key_ownership_periods WHERE api_key_id = ? AND telegram_user_id = ? LIMIT 1`, id, *userID).Scan(&owned)
					if owned == 0 {
						continue
					}
				} else if allUsers && keyID == nil && !keyHashSet[hash] {
					continue
				}
				keysOut = append(keysOut, kItem{ID: id, Masked: masked, Name: nullableStr(name), Status: st})
			}
		}
		kRows.Close()
	}
	if keysOut == nil {
		keysOut = []kItem{}
	}

	return map[string]any{
		"models":        sortedKeys(modelSet),
		"tiers":         sortedKeys(tierSet),
		"providers":     sortedKeys(provSet),
		"failure_codes": failCodes,
		"keys":          keysOut,
		"range": map[string]any{
			"start": s.isoTimestamp(minMs),
			"end":   s.isoTimestamp(maxMs),
		},
	}, nil
}

func sortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (s *Service) RequestHistory(userID *int64, allUsers bool, q RequestQuery) (map[string]any, error) {
	if (userID == nil) != allUsers {
		return nil, errBilling("请求查询范围无效")
	}
	if q.Page < 1 {
		q.Page = 1
	}
	if q.PageSize < 1 || q.PageSize > 100 {
		q.PageSize = 50
	}
	for _, pair := range []struct {
		min, max *int64
		label    string
	}{
		{q.MinTokens, q.MaxTokens, "Token"},
		{q.MinLatency, q.MaxLatency, "延迟"},
		{q.MinTTFT, q.MaxTTFT, "TTFT"},
	} {
		if (pair.min != nil && *pair.min < 0) || (pair.max != nil && *pair.max < 0) {
			return nil, errBilling(pair.label + " 筛选值必须是非负数")
		}
		if pair.min != nil && pair.max != nil && *pair.min > *pair.max {
			return nil, errBilling(pair.label + " 筛选下限不能大于上限")
		}
	}

	var minCostNano, maxCostNano *int64
	if strings.TrimSpace(q.MinCost) != "" {
		v, err := domain.ParseDecimalUnits(q.MinCost, 9, false, domain.RatZero(), nil)
		if err != nil {
			return nil, errBilling("成本筛选值格式无效")
		}
		minCostNano = &v
	}
	if strings.TrimSpace(q.MaxCost) != "" {
		v, err := domain.ParseDecimalUnits(q.MaxCost, 9, false, domain.RatZero(), nil)
		if err != nil {
			return nil, errBilling("成本筛选值格式无效")
		}
		maxCostNano = &v
	}
	if minCostNano != nil && maxCostNano != nil && *minCostNano > *maxCostNano {
		return nil, errBilling("成本筛选下限不能大于上限")
	}
	for _, tv := range []*float64{q.MinTPS, q.MaxTPS} {
		if tv != nil && (math.IsNaN(*tv) || math.IsInf(*tv, 0) || *tv < 0) {
			return nil, errBilling("TPS 筛选值必须是非负有限数")
		}
	}
	if q.MinTPS != nil && q.MaxTPS != nil && *q.MinTPS > *q.MaxTPS {
		return nil, errBilling("TPS 筛选下限不能大于上限")
	}

	var sinceMs, untilMs *int64
	var err error
	if q.RangeName == "" {
		sinceMs, err = s.parseFilterTime(q.Start, false)
		if err != nil {
			return nil, err
		}
		untilMs, err = s.parseFilterTime(q.End, true)
		if err != nil {
			return nil, err
		}
		if sinceMs != nil && untilMs != nil && *sinceMs >= *untilMs {
			return nil, errBilling("结束时间必须晚于开始时间")
		}
	} else {
		sinceMs, untilMs, _, err = s.resolveTimeRange(q.RangeName, q.Start, q.End, q.CycleName, q.CustomHours)
		if err != nil {
			return nil, err
		}
	}

	cpampDB, err := s.openCPAMP()
	if err != nil {
		return nil, errDep("CPAMP 事件库不可用")
	}
	defer cpampDB.Close()

	_, cols, err := schemaFingerprint(cpampDB)
	if err != nil {
		return nil, err
	}

	// Load lookup maps once
	activeVid, err := s.activePricingID()
	if err != nil {
		return nil, err
	}
	cycleWindows, _ := s.loadCycleWindows()
	rulesCache := make(map[int64]map[string]*domain.ModelPriceRule)
	getRules := func(vid int64) map[string]*domain.ModelPriceRule {
		if r, ok := rulesCache[vid]; ok {
			return r
		}
		r, _ := s.loadPriceRules(vid)
		rulesCache[vid] = r
		return r
	}
	ownership, _ := s.loadAllOwnershipPeriods()
	keysByHash, _ := s.loadAPIKeysByHash()
	usersMap, _ := s.loadUsersMap()

	// Channel snapshot lookup
	type chanSnap struct {
		StartMs, EndMs int64
		Name, AuthType string
	}
	chanByAuth := make(map[string][]chanSnap)
	csRows, _ := s.DB.Query(`
		SELECT u.auth_index, u.account_name, u.auth_type, c.start_at_ms, c.end_at_ms
		FROM cycle_upstream_costs u
		JOIN billing_cycles c ON c.id = u.cycle_id
		ORDER BY c.start_at_ms DESC, c.id DESC`)
	if csRows != nil {
		for csRows.Next() {
			var ai, name, at string
			var sm, em int64
			if csRows.Scan(&ai, &name, &at, &sm, &em) == nil {
				chanByAuth[ai] = append(chanByAuth[ai], chanSnap{sm, em, name, at})
			}
		}
		csRows.Close()
	}

	// Build SQL pushdown filters on CPAMP usage_events
	var sqlConds []string
	var sqlArgs []any
	if sinceMs != nil {
		sqlConds = append(sqlConds, "timestamp_ms >= ?")
		sqlArgs = append(sqlArgs, *sinceMs)
	}
	if untilMs != nil {
		sqlConds = append(sqlConds, "timestamp_ms < ?")
		sqlArgs = append(sqlArgs, *untilMs)
	}
	if len(q.Models) > 0 {
		placeholders := strings.Repeat("?,", len(q.Models))
		placeholders = placeholders[:len(placeholders)-1]
		sqlConds = append(sqlConds, fmt.Sprintf("(model IN (%s) OR requested_model IN (%s) OR resolved_model IN (%s))", placeholders, placeholders, placeholders))
		for i := 0; i < 3; i++ {
			for _, m := range q.Models {
				sqlArgs = append(sqlArgs, m)
			}
		}
	}
	if q.Provider != "" {
		sqlConds = append(sqlConds, "provider = ?")
		sqlArgs = append(sqlArgs, q.Provider)
	}
	if q.Status == "success" {
		sqlConds = append(sqlConds, "failed = 0")
	} else if q.Status == "failed" {
		sqlConds = append(sqlConds, "failed != 0")
	} else if q.Status == "failed_200" {
		sqlConds = append(sqlConds, "failed != 0 AND fail_status_code = 200")
	} else if q.Status == "failed_other" {
		sqlConds = append(sqlConds, "failed != 0 AND (fail_status_code IS NULL OR fail_status_code != 200)")
	} else if q.Status != "" && q.Status != "all" && q.Status != "priced" && q.Status != "unpriced" {
		return nil, errBilling("请求状态筛选值无效")
	}
	if q.KeyID != nil {
		var kh string
		if err := s.DB.QueryRow(`SELECT cpamp_hash FROM api_keys WHERE id = ?`, *q.KeyID).Scan(&kh); err != nil {
			return emptyHistory(q.Page, q.PageSize), nil
		}
		sqlConds = append(sqlConds, "api_key_hash = ?")
		sqlArgs = append(sqlArgs, kh)
	}
	if !allUsers {
		// Restrict to hashes this user has ever owned
		uHashes := make([]string, 0)
		for kh, ps := range ownership {
			for _, p := range ps {
				if p.UserID == *userID {
					uHashes = append(uHashes, kh)
					break
				}
			}
		}
		if len(uHashes) == 0 {
			return emptyHistory(q.Page, q.PageSize), nil
		}
		ph := strings.Repeat("?,", len(uHashes))
		ph = ph[:len(ph)-1]
		sqlConds = append(sqlConds, "api_key_hash IN ("+ph+")")
		for _, h := range uHashes {
			sqlArgs = append(sqlArgs, h)
		}
	}
	if q.FailureCode != nil {
		sqlConds = append(sqlConds, "fail_status_code = ?")
		sqlArgs = append(sqlArgs, *q.FailureCode)
	}
	if q.MinTokens != nil {
		sqlConds = append(sqlConds, "total_tokens >= ?")
		sqlArgs = append(sqlArgs, *q.MinTokens)
	}
	if q.MaxTokens != nil {
		sqlConds = append(sqlConds, "total_tokens <= ?")
		sqlArgs = append(sqlArgs, *q.MaxTokens)
	}
	if q.MinLatency != nil {
		sqlConds = append(sqlConds, "latency_ms >= ?")
		sqlArgs = append(sqlArgs, *q.MinLatency)
	}
	if q.MaxLatency != nil {
		sqlConds = append(sqlConds, "latency_ms <= ?")
		sqlArgs = append(sqlArgs, *q.MaxLatency)
	}
	if q.MinTTFT != nil {
		sqlConds = append(sqlConds, "ttft_ms >= ?")
		sqlArgs = append(sqlArgs, *q.MinTTFT)
	}
	if q.MaxTTFT != nil {
		sqlConds = append(sqlConds, "ttft_ms <= ?")
		sqlArgs = append(sqlArgs, *q.MaxTTFT)
	}
	if strings.TrimSpace(q.QueryText) != "" {
		esc := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.TrimSpace(q.QueryText))
		pat := "%" + esc + "%"
		sqlConds = append(sqlConds, `(request_id LIKE ? ESCAPE '\' OR model LIKE ? ESCAPE '\' OR requested_model LIKE ? ESCAPE '\' OR resolved_model LIKE ? ESCAPE '\')`)
		sqlArgs = append(sqlArgs, pat, pat, pat, pat)
	}

	optExpr := func(col string) string {
		if cols[col] {
			return fmt.Sprintf(`coalesce(%s, '')`, col)
		}
		return `''`
	}

	normFilterTier := strings.ToLower(strings.TrimSpace(q.Tier))
	if normFilterTier != "" {
		tierSQL := fmt.Sprintf(`(CASE WHEN lower(trim(%s)) = 'priority' THEN 'priority' WHEN trim(%s) != '' THEN lower(trim(%s)) WHEN trim(coalesce(service_tier,'')) != '' THEN lower(trim(service_tier)) ELSE 'default' END)`,
			optExpr("request_service_tier"), optExpr("response_service_tier"), optExpr("response_service_tier"))
		sqlConds = append(sqlConds, tierSQL+" = ?")
		sqlArgs = append(sqlArgs, normFilterTier)
	}

	where := ""
	if len(sqlConds) > 0 {
		where = "WHERE " + strings.Join(sqlConds, " AND ")
	}

	sortMode := q.Sort
	if sortMode == "" {
		sortMode = "time_desc"
	}
	sqlOrderBy := ""
	switch sortMode {
	case "time_desc":
		sqlOrderBy = "ORDER BY timestamp_ms DESC, id DESC"
	case "time_asc":
		sqlOrderBy = "ORDER BY timestamp_ms ASC, id ASC"
	case "tokens_desc":
		sqlOrderBy = "ORDER BY total_tokens DESC, timestamp_ms DESC, id DESC"
	case "latency_desc":
		sqlOrderBy = "ORDER BY coalesce(latency_ms, -1) DESC, timestamp_ms DESC, id DESC"
	case "ttft_desc":
		sqlOrderBy = "ORDER BY coalesce(ttft_ms, -1) DESC, timestamp_ms DESC, id DESC"
	case "tps_desc":
		sqlOrderBy = "ORDER BY CASE WHEN latency_ms > 0 AND output_tokens > 0 THEN (CAST(output_tokens AS REAL) * 1000.0 / latency_ms) ELSE -1.0 END DESC, timestamp_ms DESC, id DESC"
	case "cost_desc":
		// Requires Go-side per-model/tier/context rating.
	default:
		return nil, errBilling("排序方式无效")
	}

	userKeysNeverShared := true
	if !allUsers && userID != nil {
		for _, ps := range ownership {
			userOwned := false
			otherOwnedInWindow := false
			for _, p := range ps {
				if p.UserID == *userID {
					userOwned = true
				} else {
					if (sinceMs == nil || p.ValidToMs == nil || *p.ValidToMs > *sinceMs) &&
						(untilMs == nil || p.ValidFromMs < *untilMs) {
						otherOwnedInWindow = true
					}
				}
			}
			if userOwned && otherOwnedInWindow {
				userKeysNeverShared = false
				break
			}
		}
	}

	canSQLFastPath := sqlOrderBy != "" &&
		(allUsers || userKeysNeverShared) &&
		q.Status != "priced" && q.Status != "unpriced" &&
		minCostNano == nil && maxCostNano == nil &&
		q.LongContext == nil && q.MinTPS == nil && q.MaxTPS == nil

	// Prevent accidental 9.9GB full-table scans when user chooses unbounded/31d+ window with unindexed sorts or post-SQL filters and no selective index filter.
	unindexedScanSort := sortMode == "cost_desc" || sortMode == "tps_desc" || sortMode == "tokens_desc" || sortMode == "latency_desc" || sortMode == "ttft_desc"
	needsScan := !canSQLFastPath || unindexedScanSort
	hasSelectiveIdx := q.KeyID != nil || len(q.Models) > 0 || q.Provider != "" || strings.TrimSpace(q.QueryText) != "" || q.FailureCode != nil || !allUsers
	wideOver31d := sinceMs == nil || untilMs == nil || (*untilMs-*sinceMs) > 31*86_400_000
	if needsScan && wideOver31d && !hasSelectiveIdx {
		return nil, errBilling("跨 31 天全库按成本/Token/延迟/TPS 排序或深度筛选涉及全表扫描，请先缩小时间范围或指定 Key / 模型")
	}

	selectCols := fmt.Sprintf(`
		SELECT id, coalesce(request_id,''), timestamp_ms, coalesce(provider,''),
		       coalesce(model,''), coalesce(requested_model,''), coalesce(resolved_model,''),
		       %s, coalesce(service_tier,''), %s, %s,
		       coalesce(api_key_hash,''), coalesce(source,''), coalesce(account_snapshot,''), coalesce(auth_index,''),
		       input_tokens, output_tokens, reasoning_tokens, cached_tokens, cache_tokens,
		       cache_read_tokens, cache_creation_tokens, total_tokens,
		       failed, fail_status_code, latency_ms, ttft_ms
		FROM usage_events %s`,
		optExpr("reasoning_effort"), optExpr("request_service_tier"), optExpr("response_service_tier"), where)

	type matchedEvent struct {
		ID, TsMs                                 int64
		RequestID, Provider, Model, ReqM, ResM   string
		ReasonEffort, Tier, KeyHash, SourceLabel string
		AcctSnap, AuthIndex                      string
		Input, Output, Reason, CacheRead, CacheC int64
		Total                                    int64
		Failed                                   bool
		StatusCode                               *int64
		LatencyMs, TTFTMs, GenMs                 *int64
		TPS                                      *float64
		LongContext                              *bool
		CostNano                                 *int64
		OwnerID                                  int64
	}

	scanRow := func(rows *sql.Rows) (matchedEvent, bool, error) {
		var ev matchedEvent
		var id, tsMs, inTok, outTok, reasTok, cachedTok, cacheTok, crTok, ccTok, totTok int64
		var failedInt int
		var reqID, prov, mod, reqM, resM, reasEff, svcTier, reqTier, respTier, kh, srcLbl, acctSnap, authIdx string
		var failCode, latMs, ttftMs sql.NullInt64
		if err := rows.Scan(
			&id, &reqID, &tsMs, &prov, &mod, &reqM, &resM,
			&reasEff, &svcTier, &reqTier, &respTier,
			&kh, &srcLbl, &acctSnap, &authIdx,
			&inTok, &outTok, &reasTok, &cachedTok, &cacheTok, &crTok, &ccTok, &totTok,
			&failedInt, &failCode, &latMs, &ttftMs,
		); err != nil {
			return ev, false, err
		}
		uid := ownerAt(ownership, kh, tsMs)
		if !allUsers && uid != *userID {
			return ev, false, nil
		}
		tier := domain.BillingServiceTier(reqTier, respTier, svcTier)
		toks := domain.EventTokens{
			InputTokens: max0(inTok), OutputTokens: max0(outTok), ReasoningTokens: max0(reasTok),
			CachedTokens: max0(cachedTok), CacheTokens: max0(cacheTok),
			CacheReadTokens: max0(crTok), CacheCreationTokens: max0(ccTok), TotalTokens: max0(totTok),
		}
		vid := cycleVersionAt(cycleWindows, tsMs, activeVid)
		rules := getRules(vid)
		var rule *domain.ModelPriceRule
		for _, cand := range []string{resM, reqM, mod} {
			if cand != "" {
				if r := rules[cand]; r != nil {
					rule = r
					break
				}
			}
		}
		var costPtr *int64
		var lcPtr *bool
		if rule != nil {
			cVal, lcVal := domain.RateEvent(rule, toks, tier)
			costPtr = &cVal
			lcPtr = &lcVal
		}
		var latPtr, ttftPtr, genPtr, codePtr *int64
		var tpsPtr *float64
		if failCode.Valid {
			v := failCode.Int64
			codePtr = &v
		}
		if latMs.Valid {
			v := latMs.Int64
			latPtr = &v
			if v > 0 && toks.OutputTokens > 0 {
				tVal := math.Round(float64(toks.OutputTokens)*1000/float64(v)*100) / 100
				tpsPtr = &tVal
			}
		}
		if ttftMs.Valid {
			v := ttftMs.Int64
			ttftPtr = &v
		}
		if latPtr != nil && ttftPtr != nil && *latPtr-*ttftPtr > 0 {
			g := *latPtr - *ttftPtr
			genPtr = &g
		}
		effCR := domain.EffectiveCacheReadTokens(toks)
		ev = matchedEvent{
			ID: id, TsMs: tsMs, RequestID: reqID, Provider: prov, Model: mod, ReqM: reqM, ResM: resM,
			ReasonEffort: reasEff, Tier: tier, KeyHash: kh, SourceLabel: srcLbl,
			AcctSnap: acctSnap, AuthIndex: authIdx,
			Input: toks.InputTokens, Output: toks.OutputTokens, Reason: toks.ReasoningTokens,
			CacheRead: effCR, CacheC: toks.CacheCreationTokens, Total: toks.TotalTokens,
			Failed: failedInt != 0, StatusCode: codePtr, LatencyMs: latPtr, TTFTMs: ttftPtr, GenMs: genPtr,
			TPS: tpsPtr, LongContext: lcPtr, CostNano: costPtr, OwnerID: uid,
		}
		return ev, true, nil
	}

	var pageEvents []matchedEvent
	var total int
	var sumTok, sumIn, sumOut, sumCost, sumFail, sumUnpriced int64

	if canSQLFastPath {
		// 1. Check fast rollup-backed summary first for wide windows when only rollup dimensions are filtered (avoids scanning 9.9GB on empty filters like tier=priority).
		rollupCompatible := (q.Status == "" || q.Status == "all" || q.Status == "success" || q.Status == "failed") &&
			q.FailureCode == nil && q.MinTokens == nil && q.MaxTokens == nil &&
			q.MinLatency == nil && q.MaxLatency == nil && q.MinTTFT == nil && q.MaxTTFT == nil &&
			strings.TrimSpace(q.QueryText) == ""
		wideWindow := sinceMs == nil || untilMs == nil || (*untilMs-*sinceMs) > 48*3_600_000

		computedFromRollup := false
		if rollupCompatible && wideWindow {
			var rConds []string
			var rArgs []any
			if sinceMs != nil {
				rConds = append(rConds, "hour_ms >= ?")
				rArgs = append(rArgs, (*sinceMs/3_600_000)*3_600_000)
			}
			if untilMs != nil {
				rConds = append(rConds, "hour_ms < ?")
				rArgs = append(rArgs, ((*untilMs+3_599_999)/3_600_000)*3_600_000)
			}
			if !allUsers && userID != nil {
				rConds = append(rConds, "telegram_user_id = ?")
				rArgs = append(rArgs, *userID)
			}
			if q.KeyID != nil {
				var kh string
				_ = s.DB.QueryRow(`SELECT cpamp_hash FROM api_keys WHERE id = ?`, *q.KeyID).Scan(&kh)
				rConds = append(rConds, "api_key_hash = ?")
				rArgs = append(rArgs, kh)
			}
			if normFilterTier != "" {
				rConds = append(rConds, "service_tier = ?")
				rArgs = append(rArgs, normFilterTier)
			}
			if q.Provider != "" {
				rConds = append(rConds, "provider = ?")
				rArgs = append(rArgs, q.Provider)
			}
			if len(q.Models) > 0 {
				ph := strings.Repeat("?,", len(q.Models))
				ph = ph[:len(ph)-1]
				rConds = append(rConds, "model IN ("+ph+")")
				for _, m := range q.Models {
					rArgs = append(rArgs, m)
				}
			}
			if q.Status == "success" {
				rConds = append(rConds, "failed = 0")
			} else if q.Status == "failed" {
				rConds = append(rConds, "failed != 0")
			}
			rWhere := ""
			if len(rConds) > 0 {
				rWhere = "WHERE " + strings.Join(rConds, " AND ")
			}
			var rReq int64
			if err := s.DB.QueryRow(`
				SELECT coalesce(sum(request_count),0), coalesce(sum(total_tokens),0),
				       coalesce(sum(input_tokens),0), coalesce(sum(output_tokens),0),
				       coalesce(sum(cost_nano_usd),0),
				       coalesce(sum(CASE WHEN failed != 0 THEN request_count ELSE 0 END),0),
				       coalesce(sum(CASE WHEN priced = 0 THEN request_count ELSE 0 END),0)
				FROM usage_rollups_hourly `+rWhere, rArgs...).Scan(
				&rReq, &sumTok, &sumIn, &sumOut, &sumCost, &sumFail, &sumUnpriced,
			); err == nil {
				total = int(rReq)
				computedFromRollup = true
				if total == 0 {
					return emptyHistory(q.Page, q.PageSize), nil
				}
			}
		}

		// 2. Fetch only the requested page slice from CPAMP via SQL LIMIT/OFFSET.
		limitArgs := append(append([]any{}, sqlArgs...), q.PageSize, (q.Page-1)*q.PageSize)
		pRows, err := cpampDB.Query(selectCols+" "+sqlOrderBy+" LIMIT ? OFFSET ?", limitArgs...)
		if err != nil {
			return nil, err
		}
		for pRows.Next() {
			ev, keep, err := scanRow(pRows)
			if err != nil {
				pRows.Close()
				return nil, err
			}
			if keep {
				pageEvents = append(pageEvents, ev)
			}
		}
		pRows.Close()

		if !computedFromRollup {
			var aggReq int64
			_ = cpampDB.QueryRow(`
				SELECT COUNT(*), coalesce(sum(total_tokens),0), coalesce(sum(input_tokens),0),
				       coalesce(sum(output_tokens),0), coalesce(sum(CASE WHEN failed != 0 THEN 1 ELSE 0 END),0)
				FROM usage_events `+where, sqlArgs...).Scan(&aggReq, &sumTok, &sumIn, &sumOut, &sumFail)
			total = int(aggReq)
			// Also compute exact cost for small matching sets (<= 20,000 rows, e.g., today / filtered).
			if aggReq > 0 && aggReq <= 20000 {
				var cRows *sql.Rows
				if cRows, err = cpampDB.Query(selectCols, sqlArgs...); err == nil {
					for cRows.Next() {
						ev, keep, scanErr := scanRow(cRows)
						if scanErr != nil || !keep {
							continue
						}
						if ev.CostNano != nil {
							sumCost += *ev.CostNano
						} else {
							sumUnpriced++
						}
					}
					cRows.Close()
				}
			}
		}
	} else {
		fallbackSQL := selectCols
		if sortMode == "time_desc" {
			// Single-column timestamp_ms DESC walks idx_usage_events_timestamp in reverse without temp B-tree sort.
			fallbackSQL += " ORDER BY timestamp_ms DESC"
		}
		rows, err := cpampDB.Query(fallbackSQL, sqlArgs...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()

		keepLimit := q.Page * q.PageSize
		if keepLimit < 50 {
			keepLimit = 50
		}
		sortMatched := func(s []matchedEvent) {
			switch sortMode {
			case "cost_desc":
				sort.Slice(s, func(i, j int) bool {
					ci, cj := int64(-1), int64(-1)
					if s[i].CostNano != nil {
						ci = *s[i].CostNano
					}
					if s[j].CostNano != nil {
						cj = *s[j].CostNano
					}
					if ci != cj {
						return ci > cj
					}
					return s[i].TsMs > s[j].TsMs
				})
			case "tps_desc":
				sort.Slice(s, func(i, j int) bool {
					ti, tj := -1.0, -1.0
					if s[i].TPS != nil {
						ti = *s[i].TPS
					}
					if s[j].TPS != nil {
						tj = *s[j].TPS
					}
					if ti != tj {
						return ti > tj
					}
					return s[i].TsMs > s[j].TsMs
				})
			}
		}

		var matched []matchedEvent
		for rows.Next() {
			ev, keep, err := scanRow(rows)
			if err != nil {
				return nil, err
			}
			if !keep {
				continue
			}
			if normFilterTier != "" && ev.Tier != normFilterTier {
				continue
			}
			if q.Status == "priced" && ev.CostNano == nil {
				continue
			}
			if q.Status == "unpriced" && ev.CostNano != nil {
				continue
			}
			if minCostNano != nil && (ev.CostNano == nil || *ev.CostNano < *minCostNano) {
				continue
			}
			if maxCostNano != nil && (ev.CostNano == nil || *ev.CostNano > *maxCostNano) {
				continue
			}
			if q.LongContext != nil && (ev.LongContext == nil || *ev.LongContext != *q.LongContext) {
				continue
			}
			if q.MinTPS != nil && (ev.TPS == nil || *ev.TPS < *q.MinTPS) {
				continue
			}
			if q.MaxTPS != nil && (ev.TPS == nil || *ev.TPS > *q.MaxTPS) {
				continue
			}

			sumTok += ev.Total
			sumIn += ev.Input
			sumOut += ev.Output
			if ev.CostNano != nil {
				sumCost += *ev.CostNano
			} else {
				sumUnpriced++
			}
			if ev.Failed {
				sumFail++
			}
			total++
			if sortMode == "time_desc" {
				if len(matched) < keepLimit {
					matched = append(matched, ev)
				}
			} else {
				matched = append(matched, ev)
				if len(matched) > keepLimit*4 {
					sortMatched(matched)
					matched = matched[:keepLimit]
				}
			}
		}

		sortMatched(matched)
		startIdx := (q.Page - 1) * q.PageSize
		if startIdx > len(matched) {
			startIdx = len(matched)
		}
		endIdx := startIdx + q.PageSize
		if endIdx > len(matched) {
			endIdx = len(matched)
		}
		pageEvents = matched[startIdx:endIdx]
	}

	items := make([]map[string]any, 0, len(pageEvents))
	for _, ev := range pageEvents {
		km, hasKey := keysByHash[ev.KeyHash]
		var keyPayload map[string]any
		if hasKey {
			keyPayload = map[string]any{"id": km.ID, "masked": km.MaskedValue, "name": nullableStr(km.DisplayName)}
		} else {
			keyPayload = map[string]any{"id": nil, "masked": domain.MaskHash(ev.KeyHash), "name": nil}
		}

		chanName := ev.AcctSnap
		var chanAuthType any
		for _, snap := range chanByAuth[ev.AuthIndex] {
			if snap.StartMs <= ev.TsMs && ev.TsMs < snap.EndMs {
				chanName = snap.Name
				chanAuthType = snap.AuthType
				break
			}
		}
		if chanName == "" && strings.TrimSpace(ev.SourceLabel) != "" {
			sl := strings.TrimSpace(ev.SourceLabel)
			if strings.HasPrefix(sl, "m:") {
				provLabel := ev.Provider
				if provLabel == "" {
					provLabel = "上游"
				}
				chanName = provLabel + " API key " + sl[2:]
				chanAuthType = "api_key"
			} else {
				chanName = sl
			}
		} else if chanName != "" && chanAuthType == nil && ev.AcctSnap != "" {
			chanAuthType = "oauth"
		}
		if chanName == "" {
			chanName = "未记录"
		}

		var costStr any
		pricingStatus := "unpriced"
		if ev.CostNano != nil {
			costStr = domain.FormatUSDNano(*ev.CostNano)
			pricingStatus = "priced"
		}
		item := map[string]any{
			"id":               ev.ID,
			"request_id":       nullableStr(ev.RequestID),
			"occurred_at_ms":   ev.TsMs,
			"occurred_at":      s.isoTimestampVal(ev.TsMs),
			"provider":         nullableStr(ev.Provider),
			"model":            ev.Model,
			"requested_model":  nullableStr(ev.ReqM),
			"resolved_model":   nullableStr(ev.ResM),
			"reasoning_effort": nullableStr(ev.ReasonEffort),
			"service_tier":     ev.Tier,
			"key":              keyPayload,
			"channel":          map[string]any{"name": chanName, "auth_type": chanAuthType},
			"tokens": map[string]any{
				"input":          ev.Input,
				"cache_read":     ev.CacheRead,
				"cache_creation": ev.CacheC,
				"output":         ev.Output,
				"reasoning":      ev.Reason,
				"total":          ev.Total,
			},
			"failed":         ev.Failed,
			"status_code":    ev.StatusCode,
			"latency_ms":     ev.LatencyMs,
			"ttft_ms":        ev.TTFTMs,
			"generation_ms":  ev.GenMs,
			"tps":            ev.TPS,
			"long_context":   ev.LongContext,
			"cost_nano_usd":  ev.CostNano,
			"cost":           costStr,
			"pricing_status": pricingStatus,
		}
		if allUsers {
			if ev.OwnerID > 0 {
				if u := usersMap[ev.OwnerID]; u != nil {
					item["owner"] = map[string]any{"telegram_user_id": u.ID, "name": u.DisplayName()}
				} else {
					item["owner"] = map[string]any{"telegram_user_id": ev.OwnerID, "name": strconv.FormatInt(ev.OwnerID, 10)}
				}
			} else {
				item["owner"] = nil
			}
		}
		items = append(items, item)
	}

	totalPages := (total + q.PageSize - 1) / q.PageSize
	return map[string]any{
		"items": items,
		"pagination": map[string]any{
			"page":        q.Page,
			"page_size":   q.PageSize,
			"total":       total,
			"total_pages": totalPages,
		},
		"summary": map[string]any{
			"requests":      total,
			"tokens":        sumTok,
			"input_tokens":  sumIn,
			"output_tokens": sumOut,
			"cost_nano_usd": sumCost,
			"cost":          domain.FormatUSDNano(sumCost),
			"failed":        sumFail,
			"unpriced":      sumUnpriced,
		},
	}, nil
}

func emptyHistory(page, pageSize int) map[string]any {
	return map[string]any{
		"items":      []any{},
		"pagination": map[string]any{"page": page, "page_size": pageSize, "total": 0, "total_pages": 0},
		"summary": map[string]any{
			"requests": 0, "tokens": 0, "input_tokens": 0, "output_tokens": 0,
			"cost_nano_usd": 0, "cost": "0.0000", "failed": 0, "unpriced": 0,
		},
	}
}

func (s *Service) localSyncStatus() []map[string]any {
	rows, err := s.DB.Query(`
		SELECT s.name, c.last_event_id, c.last_event_at_ms, c.last_success_at_ms, c.backlog, c.last_error
		FROM cpamp_sources s JOIN sync_checkpoints c ON c.source_id = s.id`)
	if err != nil {
		return []map[string]any{}
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var name string
		var lastID, backlog int64
		var lastEvMs, lastSuccMs sql.NullInt64
		var lastErr sql.NullString
		if rows.Scan(&name, &lastID, &lastEvMs, &lastSuccMs, &backlog, &lastErr) == nil {
			var evPtr, succPtr *int64
			if lastEvMs.Valid {
				v := lastEvMs.Int64
				evPtr = &v
			}
			if lastSuccMs.Valid {
				v := lastSuccMs.Int64
				succPtr = &v
			}
			out = append(out, map[string]any{
				"source":          name,
				"last_event_id":   lastID,
				"last_event_at":   s.isoTimestamp(evPtr),
				"last_success_at": s.isoTimestamp(succPtr),
				"backlog":         backlog,
				"last_error":      nullableStr(lastErr.String),
			})
		}
	}
	if out == nil {
		out = []map[string]any{}
	}
	return out
}

func (s *Service) ReconciliationCached() (map[string]any, error) {
	v, err := s.ttlCached("reconciliation", 20*time.Second, false, func() (any, error) {
		return s.Reconciliation()
	})
	if err != nil {
		return nil, err
	}
	return v.(map[string]any), nil
}

func (s *Service) Reconciliation() (map[string]any, error) {
	var cpampCount, cpampMaxID int64
	if cpampDB, err := s.openCPAMP(); err == nil {
		_ = cpampDB.QueryRow(`SELECT COUNT(*), coalesce(MAX(id), 0) FROM usage_events`).Scan(&cpampCount, &cpampMaxID)
		cpampDB.Close()
	} else {
		return nil, err
	}

	var rolledReq, pricedReq, unownedReq, unassignedReq int64
	_ = s.DB.QueryRow(`
		SELECT coalesce(sum(request_count),0),
		       coalesce(sum(CASE WHEN priced = 1 THEN request_count ELSE 0 END),0),
		       coalesce(sum(CASE WHEN priced = 1 AND telegram_user_id = 0 THEN request_count ELSE 0 END),0),
		       coalesce(sum(CASE WHEN priced = 1 AND pool_id = 0 THEN request_count ELSE 0 END),0)
		FROM usage_rollups_hourly`).Scan(&rolledReq, &pricedReq, &unownedReq, &unassignedReq)

	var lastSyncMs sql.NullInt64
	var lastEventID int64
	var hasErrCnt int64
	_ = s.DB.QueryRow(`SELECT max(last_success_at_ms), coalesce(max(last_event_id),0), coalesce(sum(CASE WHEN last_error IS NOT NULL THEN 1 ELSE 0 END),0) FROM sync_checkpoints`).Scan(&lastSyncMs, &lastEventID, &hasErrCnt)

	syncBacklog := cpampMaxID - lastEventID
	if syncBacklog < 0 {
		syncBacklog = 0
	}
	rawExcess := rolledReq - cpampCount
	if rawExcess < 0 {
		rawExcess = 0
	}
	unpriced := rolledReq - pricedReq
	if unpriced < 0 {
		unpriced = 0
	}
	staleAfter := int64(s.Settings.WorkerIntervalSeconds * 5000)
	if staleAfter < 60_000 {
		staleAfter = 60_000
	}
	var lastSyncPtr *int64
	syncStale := true
	if lastSyncMs.Valid {
		v := lastSyncMs.Int64
		lastSyncPtr = &v
		syncStale = db.NowMs()-v > staleAfter
	}
	syncHasErr := hasErrCnt > 0
	syncDegraded := syncHasErr || syncBacklog > 5000 || (syncBacklog > 0 && syncStale)
	ok := rawExcess == 0 && unassignedReq == 0
	return map[string]any{
		"cpamp_events":      cpampCount,
		"raw_events":        rolledReq,
		"rated_events":      pricedReq,
		"unpriced_events":   unpriced,
		"dead_letters":      0,
		"unowned_events":    unownedReq,
		"unassigned_events": unassignedReq,
		"sync_backlog":      syncBacklog,
		"raw_excess":        rawExcess,
		"sync_pending":      syncBacklog > 0,
		"sync_stale":        syncStale,
		"sync_has_error":    syncHasErr,
		"sync_degraded":     syncDegraded,
		"last_sync_at":      s.isoTimestamp(lastSyncPtr),
		"rating_pending":    unpriced > 0,
		"ok":                ok,
		"settlement_ready":  ok && syncBacklog == 0 && unpriced == 0,
	}, nil
}

func (s *Service) SitePulse() map[string]any {
	var acctStatus map[string]any
	if snap, err := s.AccountsSnapshot(false); err == nil {
		insp := snap["inspection"].(map[string]any)
		acctStatus = map[string]any{
			"available":     true,
			"total":         insp["total"],
			"normal":        insp["normal"],
			"limit_reached": insp["limit_reached"],
			"failed":        insp["other_failed"],
		}
	} else {
		acctStatus = map[string]any{"available": false, "error": "CPA 上游账号额度不可用"}
	}
	syncList := s.localSyncStatus()
	healthy := len(syncList) > 0
	var backlog int64
	for _, item := range syncList {
		if item["last_error"] != nil {
			healthy = false
		}
		if b, ok := item["backlog"].(int64); ok {
			backlog += b
		}
	}
	return map[string]any{
		"generated_at": s.isoTimestampVal(db.NowMs()),
		"cpa":          s.CPA.Health(),
		"accounts":     acctStatus,
		"worker": map[string]any{
			"healthy": healthy,
			"backlog": backlog,
			"sources": syncList,
		},
	}
}

func (s *Service) SiteStatus(rangeName, startStr, endStr, cycleName string, customHours *int) (map[string]any, error) {
	sincePtr, untilPtr, selectedCycle, err := s.resolveTimeRange(rangeName, startStr, endStr, cycleName, customHours)
	if err != nil {
		return nil, err
	}
	if untilPtr == nil {
		return nil, errBilling("全站状态缺少结束时间")
	}
	endMs := *untilPtr
	var startMs int64
	if sincePtr != nil {
		startMs = *sincePtr
	} else {
		var minHr sql.NullInt64
		_ = s.DB.QueryRow(`SELECT min(hour_ms) FROM usage_rollups_hourly`).Scan(&minHr)
		if minHr.Valid {
			startMs = minHr.Int64
		} else {
			startMs = endMs - 60_000
			if startMs < 0 {
				startMs = 0
			}
		}
	}

	var wg sync.WaitGroup
	var cpaHealth, recon, acctSnap, usageSum map[string]any
	var reconErr, acctErr error

	wg.Add(4)
	go func() {
		defer wg.Done()
		cpaHealth = s.CPA.Health()
	}()
	go func() {
		defer wg.Done()
		v, err := s.ttlCached("reconciliation", 30*time.Second, false, func() (any, error) {
			return s.Reconciliation()
		})
		if err != nil {
			reconErr = err
		} else {
			recon = v.(map[string]any)
		}
	}()
	go func() {
		defer wg.Done()
		acctSnap, acctErr = s.AccountsSnapshot(false)
	}()
	go func() {
		defer wg.Done()
		v, _ := s.ttlCached("usage_summary", 30*time.Second, false, func() (any, error) {
			return s.UsageSummary()
		})
		if v != nil {
			usageSum = v.(map[string]any)
		}
	}()

	realtime, totals := s.buildRealtimeAndTotals(startMs, endMs, rangeName, selectedCycle)
	overview := s.buildOverview(startMs, endMs, totals)
	wg.Wait()

	var errs []string
	if reachable, _ := cpaHealth["reachable"].(bool); !reachable {
		errs = append(errs, "cpa")
	}
	if reconErr != nil {
		recon = map[string]any{"ok": false, "error": "CPAMP 对账不可用"}
		errs = append(errs, "reconciliation")
	}
	var acctStatus map[string]any
	if acctErr != nil {
		acctStatus = map[string]any{"available": false, "error": "CPA 上游账号额度不可用"}
		errs = append(errs, "accounts")
	} else {
		accts := acctSnap["accounts"].([]map[string]any)
		compactAccts := make([]map[string]any, 0, len(accts))
		for _, a := range accts {
			qList, _ := a["quota"].([]map[string]any)
			compactAccts = append(compactAccts, map[string]any{
				"id":          a["id"],
				"name":        a["name"],
				"status":      a["quota_status"],
				"quota_count": len(qList),
			})
		}
		acctStatus = map[string]any{
			"available":  true,
			"inspection": acctSnap["inspection"],
			"accounts":   compactAccts,
		}
	}
	if errs == nil {
		errs = []string{}
	}

	return map[string]any{
		"generated_at": s.isoTimestampVal(db.NowMs()),
		"degraded":     len(errs) > 0,
		"errors":       errs,
		"cpa":          cpaHealth,
		"range": map[string]any{
			"name":  rangeName,
			"start": s.isoTimestampVal(startMs),
			"end":   s.isoTimestampVal(endMs),
		},
		"overview": overview,
		"realtime": realtime,
		"accounts": acctStatus,
		"billing": map[string]any{
			"sync":           s.localSyncStatus(),
			"usage":          usageSum,
			"reconciliation": recon,
		},
	}, nil
}

type rtTotals struct {
	Requests, Tokens, CostNano, Failed, Unpriced int64
}

func (s *Service) buildRealtimeAndTotals(startMs, endMs int64, rangeName string, selectedCycle *cycleRow) (map[string]any, rtTotals) {
	durationMs := endMs - startMs
	if durationMs < 60_000 {
		durationMs = 60_000
	}
	bucketMs := int64(3_600_000)
	if durationMs <= 3_600_000 {
		bucketMs = 60_000
	} else if durationMs <= 24*3_600_000 {
		bucketMs = 1_800_000 // 30m buckets for 24h/today
	} else {
		bucketMs = ((durationMs/120 + 3_599_999) / 3_600_000) * 3_600_000
		if bucketMs < 3_600_000 {
			bucketMs = 3_600_000
		}
	}
	bucketCount := int((durationMs + bucketMs - 1) / bucketMs)
	if bucketCount < 1 {
		bucketCount = 1
	}

	type bucketAgg struct {
		Tokens, Requests, Success, Failure, Cached, Input int64
		ModelEff                                          map[string][2]int64 // [tokens, costNano]
	}
	buckets := make([]bucketAgg, bucketCount)
	for i := range buckets {
		buckets[i].ModelEff = make(map[string][2]int64)
	}

	type dimStats struct{ Req, Tok, Cost int64 }
	modelsMap := make(map[string]*dimStats)
	accountsMap := make(map[string]*dimStats)
	providersMap := make(map[string]*dimStats)
	modelEffAll := make(map[string]bool)
	keyHashes := make(map[string]bool)
	var totals rtTotals

	startHour := (startMs / 3_600_000) * 3_600_000
	endHour := (endMs / 3_600_000) * 3_600_000
	if endMs%3_600_000 != 0 {
		endHour += 3_600_000
	}

	var args []any
	q := `SELECT hour_ms, api_key_hash, model, account_snapshot, provider,
	             request_count, failed, input_tokens, output_tokens, cached_tokens, cache_read_tokens, cache_creation_tokens, total_tokens, cost_nano_usd, priced
	      FROM usage_rollups_hourly WHERE hour_ms >= ? AND hour_ms < ?`
	args = append(args, startHour, endHour)
	if selectedCycle != nil {
		q += ` AND pricing_version_id = ?`
		args = append(args, selectedCycle.PricingVersionID)
	}

	if rows, err := s.DB.Query(q, args...); err == nil {
		for rows.Next() {
			var hMs, req, failedFlag, inTok, outTok, cachedTok, crTok, ccTok, totTok, cost, priced int64
			var kh, mod, acct, prov string
			if rows.Scan(&hMs, &kh, &mod, &acct, &prov, &req, &failedFlag, &inTok, &outTok, &cachedTok, &crTok, &ccTok, &totTok, &cost, &priced) != nil {
				continue
			}
			if kh != "" {
				keyHashes[kh] = true
			}
			if mod == "" {
				mod = "未知模型"
			}
			if acct == "" {
				acct = "未标记账号"
			}
			if prov == "" {
				prov = "未知 Provider"
			}
			idx := int((hMs - startMs) / bucketMs)
			if idx < 0 {
				idx = 0
			}
			if idx >= bucketCount {
				idx = bucketCount - 1
			}
			b := &buckets[idx]
			b.Requests += req
			b.Tokens += totTok
			if failedFlag != 0 {
				b.Failure += req
				totals.Failed += req
			} else {
				b.Success += req
			}
			if priced == 0 {
				totals.Unpriced += req
			}
			effCR := domain.EffectiveCacheReadTokens(domain.EventTokens{
				CachedTokens: cachedTok, CacheReadTokens: crTok, CacheCreationTokens: ccTok,
			})
			b.Cached += effCR
			b.Input += inTok
			me := b.ModelEff[mod]
			me[0] += inTok + outTok
			me[1] += cost
			b.ModelEff[mod] = me
			modelEffAll[mod] = true

			for _, pair := range []struct {
				m map[string]*dimStats
				k string
			}{
				{modelsMap, mod}, {accountsMap, acct}, {providersMap, prov},
			} {
				st, ok := pair.m[pair.k]
				if !ok {
					st = &dimStats{}
					pair.m[pair.k] = st
				}
				st.Req += req
				st.Tok += totTok
				st.Cost += cost
			}
			totals.Requests += req
			totals.Tokens += totTok
			totals.CostNano += cost
		}
		rows.Close()
	}

	// Query TTFT / Latency P50 & P95 per bucket from CPAMP :ro (bounded to trailing 14 days so range=all never scans 9.9GB).
	type pPair struct{ p50, p95 *int64 }
	ttftPct := make(map[int]pPair)
	latPct := make(map[int]pPair)
	pStart := startMs
	if endMs-pStart > 14*86_400_000 {
		pStart = endMs - 14*86_400_000
	}
	if cpampDB, err := s.openCPAMP(); err == nil {
		var ttftVals = make(map[int][]int64)
		var latVals = make(map[int][]int64)
		pRows, err := cpampDB.Query(`SELECT timestamp_ms, ttft_ms, latency_ms FROM usage_events WHERE timestamp_ms >= ? AND timestamp_ms < ?`, pStart, endMs)
		if err == nil {
			for pRows.Next() {
				var ts int64
				var ttft, lat sql.NullInt64
				if pRows.Scan(&ts, &ttft, &lat) == nil {
					idx := int((ts - startMs) / bucketMs)
					if idx < 0 {
						idx = 0
					}
					if idx >= bucketCount {
						idx = bucketCount - 1
					}
					if ttft.Valid {
						ttftVals[idx] = append(ttftVals[idx], ttft.Int64)
					}
					if lat.Valid {
						latVals[idx] = append(latVals[idx], lat.Int64)
					}
				}
			}
			pRows.Close()
		}
		cpampDB.Close()
		calcPct := func(vals []int64) pPair {
			if len(vals) == 0 {
				return pPair{}
			}
			sort.Slice(vals, func(i, j int) bool { return vals[i] < vals[j] })
			n := len(vals)
			i50 := int(math.Ceil(0.50*float64(n))) - 1
			i95 := int(math.Ceil(0.95*float64(n))) - 1
			if i50 < 0 {
				i50 = 0
			}
			if i95 < 0 {
				i95 = 0
			}
			v50, v95 := vals[i50], vals[i95]
			return pPair{&v50, &v95}
		}
		for idx, vs := range ttftVals {
			ttftPct[idx] = calcPct(vs)
		}
		for idx, vs := range latVals {
			latPct[idx] = calcPct(vs)
		}
	}

	modelNames := sortedKeys(modelEffAll)
	tokenVel := make([]map[string]any, 0, bucketCount)
	respLevel := make([]map[string]any, 0, bucketCount)
	reqLevel := make([]map[string]any, 0, bucketCount)
	cacheLevel := make([]map[string]any, 0, bucketCount)
	tokEff := make([]map[string]any, 0, bucketCount)

	for i, b := range buckets {
		bAt := s.isoTimestampVal(startMs + int64(i)*bucketMs)
		tokenVel = append(tokenVel, map[string]any{
			"bucket":            bAt,
			"tokens_per_minute": math.Round(float64(b.Tokens)*60_000/float64(bucketMs)*100) / 100,
		})
		tp := ttftPct[i]
		lp := latPct[i]
		respLevel = append(respLevel, map[string]any{
			"bucket":         bAt,
			"ttft_p50_ms":    tp.p50,
			"ttft_p95_ms":    tp.p95,
			"latency_p50_ms": lp.p50,
			"latency_p95_ms": lp.p95,
		})
		reqLevel = append(reqLevel, map[string]any{
			"bucket":   bAt,
			"requests": b.Requests,
			"success":  b.Success,
			"failure":  b.Failure,
		})
		var hitRate *float64
		if b.Input > 0 {
			hr := math.Round(float64(b.Cached)*100/float64(b.Input)*1000) / 1000
			hitRate = &hr
		}
		cacheLevel = append(cacheLevel, map[string]any{
			"bucket":            bAt,
			"cached_tokens":     b.Cached,
			"input_tokens":      b.Input,
			"cache_read_tokens": b.Cached,
			"cache_hit_rate":    hitRate,
		})
		mList := make([]map[string]any, 0, len(modelNames))
		for _, mod := range modelNames {
			me := b.ModelEff[mod]
			var tpd *float64
			if me[1] > 0 {
				v := math.Round(float64(me[0])*float64(domain.NanoUSD)/float64(me[1])*100) / 100
				tpd = &v
			}
			mList = append(mList, map[string]any{"label": mod, "tokens_per_dollar": tpd})
		}
		tokEff = append(tokEff, map[string]any{"bucket": bAt, "models": mList})
	}

	usageRowsFmt := func(m map[string]*dimStats) []map[string]any {
		type entry struct {
			lbl string
			st  *dimStats
		}
		list := make([]entry, 0, len(m))
		var totCost int64
		for k, v := range m {
			list = append(list, entry{k, v})
			totCost += v.Cost
		}
		sort.Slice(list, func(i, j int) bool {
			if list[i].st.Cost != list[j].st.Cost {
				return list[i].st.Cost > list[j].st.Cost
			}
			return list[i].st.Req > list[j].st.Req
		})
		out := make([]map[string]any, 0, len(list))
		for _, e := range list {
			share := 0.0
			if totCost > 0 {
				share = math.Round(float64(e.st.Cost)*100/float64(totCost)*100) / 100
			}
			out = append(out, map[string]any{
				"label":    e.lbl,
				"requests": e.st.Req,
				"tokens":   e.st.Tok,
				"cost":     domain.FormatUSDNano(e.st.Cost),
				"share":    share,
			})
		}
		return out
	}

	return map[string]any{
		"range":            rangeName,
		"window":           rangeName,
		"timezone":         s.Settings.Timezone,
		"bucket_seconds":   bucketMs / 1000,
		"window_start":     s.isoTimestampVal(startMs),
		"window_end":       s.isoTimestampVal(endMs),
		"token_velocity":   tokenVel,
		"response_level":   respLevel,
		"request_level":    reqLevel,
		"cache_level":      cacheLevel,
		"token_efficiency": tokEff,
		"current_usage": map[string]any{
			"models": usageRowsFmt(modelsMap),
			"api_keys": map[string]any{
				"count":    len(keyHashes),
				"requests": totals.Requests,
				"tokens":   totals.Tokens,
				"cost":     domain.FormatUSDNano(totals.CostNano),
			},
			"upstream_accounts": usageRowsFmt(accountsMap),
			"ai_providers":      usageRowsFmt(providersMap),
		},
		"source": "billing-panel",
	}, totals
}

func (s *Service) buildOverview(startMs, endMs int64, totals rtTotals) map[string]any {
	durMin := float64(endMs-startMs) / 60_000.0
	if durMin < 1 {
		durMin = 1
	}
	blockCount := 48
	blockMs := (endMs - startMs + int64(blockCount) - 1) / int64(blockCount)
	if blockMs < 1 {
		blockMs = 1
	}

	blockSucc := make([]int64, blockCount)
	blockFail := make([]int64, blockCount)

	startHour := (startMs / 3_600_000) * 3_600_000
	endHour := (endMs / 3_600_000) * 3_600_000
	if endMs%3_600_000 != 0 {
		endHour += 3_600_000
	}
	if rows, err := s.DB.Query(`SELECT hour_ms, failed, sum(request_count) FROM usage_rollups_hourly WHERE hour_ms >= ? AND hour_ms < ? GROUP BY hour_ms, failed`, startHour, endHour); err == nil {
		for rows.Next() {
			var hMs, failed, cnt int64
			if rows.Scan(&hMs, &failed, &cnt) == nil {
				idx := int((hMs - startMs) / blockMs)
				if idx < 0 {
					idx = 0
				}
				if idx >= blockCount {
					idx = blockCount - 1
				}
				if failed != 0 {
					blockFail[idx] += cnt
				} else {
					blockSucc[idx] += cnt
				}
			}
		}
		rows.Close()
	}

	details := make([]map[string]any, 0, blockCount)
	for i := 0; i < blockCount; i++ {
		sc, fl := blockSucc[i], blockFail[i]
		tot := sc + fl
		rate := -1.0
		if tot > 0 {
			rate = math.Round(float64(sc)*100/float64(tot)*1000) / 1000
		}
		details = append(details, map[string]any{
			"start_time": s.isoTimestampVal(startMs + int64(i)*blockMs),
			"success":    sc,
			"failure":    fl,
			"rate":       rate,
		})
	}
	succ := totals.Requests - totals.Failed
	var succRate *float64
	if totals.Requests > 0 {
		v := math.Round(float64(succ)*100/float64(totals.Requests)*1000) / 1000
		succRate = &v
	}

	return map[string]any{
		"summary": map[string]any{
			"request_count":   totals.Requests,
			"token_count":     totals.Tokens,
			"rpm":             math.Round(float64(totals.Requests)/durMin*100) / 100,
			"tpm":             math.Round(float64(totals.Tokens)/durMin*100) / 100,
			"total_cost":      domain.FormatUSDNano(totals.CostNano),
			"cost_available":  true,
			"cost_complete":   totals.Unpriced == 0,
			"unpriced_events": totals.Unpriced,
			"source":          "billing-panel",
		},
		"service_health": map[string]any{
			"total_success": succ,
			"total_failure": totals.Failed,
			"success_rate":  succRate,
			"block_details": details,
			"source":        "billing-panel",
		},
	}
}
