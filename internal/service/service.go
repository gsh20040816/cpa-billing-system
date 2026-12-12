package service

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/config"
	"github.com/gsh20040816/cpa-billing-system/internal/cpa"
	"github.com/gsh20040816/cpa-billing-system/internal/db"
	"github.com/gsh20040816/cpa-billing-system/internal/domain"
)

type BillingError struct{ Msg string }

func (e *BillingError) Error() string { return e.Msg }

type DependencyError struct{ Msg string }

func (e *DependencyError) Error() string { return e.Msg }

func errBilling(msg string) error { return &BillingError{Msg: msg} }
func errDep(msg string) error     { return &DependencyError{Msg: msg} }

var (
	versionNameRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,80}$`)
	hex64Re       = regexp.MustCompile(`^[0-9a-fA-F]{64}$`)
)

var cpampRequiredCols = []string{
	"id", "event_hash", "request_id", "timestamp_ms", "timestamp",
	"provider", "executor_type", "model", "requested_model", "resolved_model",
	"service_tier", "api_key_hash", "source_hash", "source", "account_snapshot",
	"auth_index", "input_tokens", "output_tokens", "reasoning_tokens",
	"cached_tokens", "cache_tokens", "cache_read_tokens", "cache_creation_tokens",
	"total_tokens", "failed", "fail_status_code", "latency_ms", "ttft_ms",
	"response_metadata_json", "header_quota_used_percent",
	"header_quota_recover_at_ms", "header_quota_plan_type",
}

type ttlCacheEntry struct {
	expiresAt time.Time
	value     any
}

type Service struct {
	Settings *config.Settings
	DB       *sql.DB
	CPA      *cpa.Client
	CPAMP    *cpa.CPAMPClient

	writeMu          sync.Mutex
	manualUsageMu    sync.Mutex
	quotaWinMu       sync.Mutex
	quotaWinStarts   map[string]int64
	ttlMu            sync.Mutex
	ttlEntries       map[string]ttlCacheEntry
	ttlLoadLocks     map[string]*sync.Mutex
}

func New(settings *config.Settings, database *sql.DB) *Service {
	return &Service{
		Settings:       settings,
		DB:             database,
		CPA:            cpa.NewClient(settings),
		CPAMP:          cpa.NewCPAMPClient(settings),
		quotaWinStarts: make(map[string]int64),
		ttlEntries:     make(map[string]ttlCacheEntry),
		ttlLoadLocks:   make(map[string]*sync.Mutex),
	}
}

func (s *Service) Bootstrap() error {
	if err := db.InitSchema(s.DB); err != nil {
		return err
	}
	rawTiers, _ := json.Marshal([]map[string]any{
		{"left": 0, "right": 300, "multiplier": 1},
		{"left": 300, "right": 800, "multiplier": 0.9},
		{"left": 800, "right": 1400, "multiplier": 0.8},
		{"left": 1400, "right": 2000, "multiplier": 0.7},
		{"left": 2000, "right": nil, "multiplier": 0.6},
	})
	return db.BootstrapDefaults(s.DB, s.Settings.CPAMPSourceName, s.Settings.AdminUserIDs, string(rawTiers))
}

func (s *Service) openCPAMP() (*sql.DB, error) {
	return db.OpenReadOnlySQLite(s.Settings.CPAMPDatabasePath)
}

func (s *Service) ttlCached(name string, ttl time.Duration, force bool, loader func() (any, error)) (any, error) {
	s.ttlMu.Lock()
	lock, ok := s.ttlLoadLocks[name]
	if !ok {
		lock = &sync.Mutex{}
		s.ttlLoadLocks[name] = lock
	}
	s.ttlMu.Unlock()

	lock.Lock()
	defer lock.Unlock()

	if !force {
		s.ttlMu.Lock()
		entry, exists := s.ttlEntries[name]
		s.ttlMu.Unlock()
		if exists && entry.expiresAt.After(time.Now()) {
			return entry.value, nil
		}
	}
	val, err := loader()
	if err != nil {
		return nil, err
	}
	s.ttlMu.Lock()
	s.ttlEntries[name] = ttlCacheEntry{expiresAt: time.Now().Add(ttl), value: val}
	s.ttlMu.Unlock()
	return val, nil
}

func (s *Service) ttlInvalidate(name string) {
	s.ttlMu.Lock()
	delete(s.ttlEntries, name)
	s.ttlMu.Unlock()
}

func (s *Service) formatTimestamp(ms *int64) string {
	if ms == nil {
		return "-"
	}
	return time.UnixMilli(*ms).In(s.Settings.Location).Format("2006-01-02 15:04:05")
}

func (s *Service) formatTimestampVal(ms int64) string {
	return time.UnixMilli(ms).In(s.Settings.Location).Format("2006-01-02 15:04:05")
}

func (s *Service) isoTimestamp(ms *int64) *string {
	if ms == nil {
		return nil
	}
	str := time.UnixMilli(*ms).In(s.Settings.Location).Format(time.RFC3339)
	return &str
}

func (s *Service) isoTimestampVal(ms int64) string {
	return time.UnixMilli(ms).In(s.Settings.Location).Format(time.RFC3339)
}

func (s *Service) parseLocalTimeMs(value string) (int64, error) {
	str := strings.TrimSpace(value)
	if str == "" {
		return 0, errors.New("empty timestamp")
	}
	// Try RFC3339 / ISO with offset first
	for _, layout := range []string{
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02T15:04",
		"2006-01-02 15:04:05",
		"2006-01-02 15:04",
	} {
		if strings.HasSuffix(layout, "Z") || strings.Contains(layout, "07:00") {
			if t, err := time.Parse(layout, str); err == nil {
				return t.UnixMilli(), nil
			}
		} else {
			if t, err := time.ParseInLocation(layout, str, s.Settings.Location); err == nil {
				return t.UnixMilli(), nil
			}
		}
	}
	if t, err := time.ParseInLocation("2006-01-02", str, s.Settings.Location); err == nil {
		return t.UnixMilli(), nil
	}
	return 0, fmt.Errorf("invalid timestamp: %s", value)
}

func (s *Service) parseFilterTime(value string, endOfDate bool) (*int64, error) {
	raw := strings.TrimSpace(value)
	if raw == "" {
		return nil, nil
	}
	// Date-only string YYYY-MM-DD
	if len(raw) == 10 && raw[4] == '-' && raw[7] == '-' {
		t, err := time.ParseInLocation("2006-01-02", raw, s.Settings.Location)
		if err != nil {
			return nil, errBilling("时间格式无效")
		}
		if endOfDate {
			t = t.AddDate(0, 0, 1)
		}
		ms := t.UnixMilli()
		return &ms, nil
	}
	ms, err := s.parseLocalTimeMs(raw)
	if err != nil {
		return nil, errBilling("时间格式无效")
	}
	return &ms, nil
}

type cycleRow struct {
	ID               int64
	Name             string
	StartAtMs        int64
	EndAtMs          int64
	Timezone         string
	Status           string
	PricingVersionID int64
	GradientRuleID   int64
	TiersJSON        string
	Waiver           sql.NullString
	CreatedAtMs      int64
	ClosedAtMs       sql.NullInt64
	ClosedBy         sql.NullInt64
}

func scanCycle(row interface {
	Scan(dest ...any) error
}) (*cycleRow, error) {
	var c cycleRow
	err := row.Scan(
		&c.ID, &c.Name, &c.StartAtMs, &c.EndAtMs, &c.Timezone, &c.Status,
		&c.PricingVersionID, &c.GradientRuleID, &c.TiersJSON, &c.Waiver,
		&c.CreatedAtMs, &c.ClosedAtMs, &c.ClosedBy,
	)
	if err != nil {
		return nil, err
	}
	return &c, nil
}

const cycleSelectCols = `id, name, start_at_ms, end_at_ms, timezone, status, pricing_version_id, gradient_rule_id, tiers_json, data_quality_waiver, created_at_ms, closed_at_ms, closed_by`

func (s *Service) getCycleByName(name string) (*cycleRow, error) {
	row := s.DB.QueryRow(`SELECT `+cycleSelectCols+` FROM billing_cycles WHERE name = ?`, name)
	c, err := scanCycle(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return c, err
}

func (s *Service) displayCycle(name string) (*cycleRow, error) {
	if strings.TrimSpace(name) != "" {
		return s.getCycleByName(name)
	}
	now := db.NowMs()
	row := s.DB.QueryRow(`SELECT `+cycleSelectCols+` FROM billing_cycles WHERE start_at_ms <= ? AND end_at_ms > ? ORDER BY start_at_ms DESC LIMIT 1`, now, now)
	c, err := scanCycle(row)
	if err == nil {
		return c, nil
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	row = s.DB.QueryRow(`SELECT `+cycleSelectCols+` FROM billing_cycles WHERE status != 'closed' ORDER BY start_at_ms DESC LIMIT 1`)
	c, err = scanCycle(row)
	if err == nil {
		return c, nil
	}
	if err != sql.ErrNoRows {
		return nil, err
	}
	row = s.DB.QueryRow(`SELECT `+cycleSelectCols+` FROM billing_cycles ORDER BY start_at_ms DESC LIMIT 1`)
	c, err = scanCycle(row)
	if err == sql.ErrNoRows {
		return nil, nil
	}
	return c, err
}

func (s *Service) resolveTimeRange(rangeName, startStr, endStr, cycleName string, customHours *int) (*int64, *int64, *cycleRow, error) {
	now := db.NowMs()
	nowTime := time.UnixMilli(now).In(s.Settings.Location)

	switch rangeName {
	case "today":
		start := time.Date(nowTime.Year(), nowTime.Month(), nowTime.Day(), 0, 0, 0, 0, s.Settings.Location).UnixMilli()
		return &start, &now, nil, nil
	case "1h":
		start := now - 3_600_000
		return &start, &now, nil, nil
	case "24h":
		start := now - 86_400_000
		return &start, &now, nil, nil
	case "7d":
		start := now - 7*86_400_000
		return &start, &now, nil, nil
	case "30d":
		start := now - 30*86_400_000
		return &start, &now, nil, nil
	case "hours":
		if customHours == nil || *customHours < 1 || *customHours > 8760 {
			return nil, nil, nil, errBilling("自定义小时数必须在 1 到 8760 之间")
		}
		start := now - int64(*customHours)*3_600_000
		return &start, &now, nil, nil
	case "all":
		return nil, &now, nil, nil
	case "cycle":
		c, err := s.displayCycle(cycleName)
		if err != nil {
			return nil, nil, nil, err
		}
		if c == nil {
			return nil, nil, nil, errBilling("账期不存在")
		}
		return &c.StartAtMs, &c.EndAtMs, c, nil
	case "custom":
		startMs, err := s.parseFilterTime(startStr, false)
		if err != nil {
			return nil, nil, nil, err
		}
		endMs, err := s.parseFilterTime(endStr, true)
		if err != nil {
			return nil, nil, nil, err
		}
		if startMs == nil || endMs == nil {
			return nil, nil, nil, errBilling("自定义时间范围必须填写开始和结束时间")
		}
		if *startMs >= *endMs {
			return nil, nil, nil, errBilling("结束时间必须晚于开始时间")
		}
		return startMs, endMs, nil, nil
	default:
		return nil, nil, nil, errBilling("时间范围参数无效")
	}
}

func (s *Service) activePricingID() (int64, error) {
	var id int64
	err := s.DB.QueryRow(`SELECT id FROM pricing_versions WHERE status = 'active' ORDER BY id DESC LIMIT 1`).Scan(&id)
	if err == sql.ErrNoRows {
		return 0, errBilling("no active pricing version")
	}
	return id, err
}

func (s *Service) loadPriceRules(versionID int64) (map[string]*domain.ModelPriceRule, error) {
	rows, err := s.DB.Query(`
		SELECT pricing_version_id, model, input_nano_per_token, output_nano_per_token,
		       cache_read_nano_per_token, cache_creation_nano_per_token,
		       priority_input_nano_per_token, priority_output_nano_per_token,
		       priority_cache_read_nano_per_token, priority_cache_creation_nano_per_token,
		       flex_input_nano_per_token, flex_output_nano_per_token,
		       flex_cache_read_nano_per_token, flex_cache_creation_nano_per_token,
		       long_threshold_tokens, long_input_multiplier_ppm, long_output_multiplier_ppm,
		       context_tiers_json, input_configured, output_configured,
		       cache_read_configured, cache_creation_configured, raw_json
		FROM model_price_rules WHERE pricing_version_id = ? ORDER BY model`, versionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	rules := make(map[string]*domain.ModelPriceRule)
	for rows.Next() {
		var r domain.ModelPriceRule
		var pIn, pOut, pCR, pCC, fIn, fOut, fCR, fCC, longThresh sql.NullInt64
		var ctxJSON, rawJSON sql.NullString
		var inCfg, outCfg, crCfg, ccCfg int
		if err := rows.Scan(
			&r.PricingVersionID, &r.Model, &r.InputNanoPerToken, &r.OutputNanoPerToken,
			&r.CacheReadNanoPerToken, &r.CacheCreationNanoPerToken,
			&pIn, &pOut, &pCR, &pCC, &fIn, &fOut, &fCR, &fCC,
			&longThresh, &r.LongInputMultiplierPPM, &r.LongOutputMultiplierPPM,
			&ctxJSON, &inCfg, &outCfg, &crCfg, &ccCfg, &rawJSON,
		); err != nil {
			return nil, err
		}
		if pIn.Valid {
			v := pIn.Int64
			r.PriorityInputNano = &v
		}
		if pOut.Valid {
			v := pOut.Int64
			r.PriorityOutputNano = &v
		}
		if pCR.Valid {
			v := pCR.Int64
			r.PriorityCacheReadNano = &v
		}
		if pCC.Valid {
			v := pCC.Int64
			r.PriorityCacheCreationNano = &v
		}
		if fIn.Valid {
			v := fIn.Int64
			r.FlexInputNano = &v
		}
		if fOut.Valid {
			v := fOut.Int64
			r.FlexOutputNano = &v
		}
		if fCR.Valid {
			v := fCR.Int64
			r.FlexCacheReadNano = &v
		}
		if fCC.Valid {
			v := fCC.Int64
			r.FlexCacheCreationNano = &v
		}
		if longThresh.Valid {
			v := longThresh.Int64
			r.LongThresholdTokens = &v
		}
		r.ContextTiersJSON = ctxJSON.String
		r.InputConfigured = inCfg != 0
		r.OutputConfigured = outCfg != 0
		r.CacheReadConfigured = crCfg != 0
		r.CacheCreationConfigured = ccCfg != 0
		r.RawJSON = rawJSON.String
		domain.ContextPricesForRule(&r)
		rules[r.Model] = &r
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if mRows, err := s.DB.Query(`SELECT model, multiplier_ppm FROM model_multipliers`); err == nil {
		for mRows.Next() {
			var model string
			var multPPM int64
			if mRows.Scan(&model, &multPPM) == nil {
				if rule, ok := rules[model]; ok {
					v := multPPM
					rule.MultiplierPPM = &v
				}
			}
		}
		mRows.Close()
	}
	return rules, nil
}

type ownershipPeriod struct {
	ValidFromMs int64
	ValidToMs   *int64
	UserID      int64
}

func (s *Service) loadAllOwnershipPeriods() (map[string][]ownershipPeriod, error) {
	rows, err := s.DB.Query(`
		SELECT k.cpamp_hash, p.valid_from_ms, p.valid_to_ms, p.telegram_user_id
		FROM key_ownership_periods p
		JOIN api_keys k ON k.id = p.api_key_id
		ORDER BY p.valid_from_ms DESC, p.valid_to_ms DESC, p.id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]ownershipPeriod)
	for rows.Next() {
		var hash string
		var fromMs, uid int64
		var toMs sql.NullInt64
		if err := rows.Scan(&hash, &fromMs, &toMs, &uid); err != nil {
			return nil, err
		}
		var toPtr *int64
		if toMs.Valid {
			v := toMs.Int64
			toPtr = &v
		}
		out[hash] = append(out[hash], ownershipPeriod{ValidFromMs: fromMs, ValidToMs: toPtr, UserID: uid})
	}
	return out, rows.Err()
}

func ownerAt(periods map[string][]ownershipPeriod, keyHash string, occurredAtMs int64) int64 {
	if keyHash == "" {
		return 0
	}
	for _, p := range periods[keyHash] {
		if p.ValidFromMs <= occurredAtMs && (p.ValidToMs == nil || *p.ValidToMs > occurredAtMs) {
			return p.UserID
		}
	}
	return 0
}

type poolRule struct {
	PoolID      int64
	AuthRegex   *regexp.Regexp
	ModelRegex  *regexp.Regexp
}

func (s *Service) loadPoolRules() ([]poolRule, error) {
	rows, err := s.DB.Query(`SELECT pool_id, auth_index_pattern, model_pattern FROM pool_assignment_rules WHERE active = 1 ORDER BY priority, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var rules []poolRule
	for rows.Next() {
		var pid int64
		var authPat, modelPat sql.NullString
		if err := rows.Scan(&pid, &authPat, &modelPat); err != nil {
			return nil, err
		}
		var ar, mr *regexp.Regexp
		if strings.TrimSpace(authPat.String) != "" {
			ar, _ = regexp.Compile(authPat.String)
		}
		if strings.TrimSpace(modelPat.String) != "" {
			mr, _ = regexp.Compile(modelPat.String)
		}
		rules = append(rules, poolRule{PoolID: pid, AuthRegex: ar, ModelRegex: mr})
	}
	return rules, rows.Err()
}

func poolFor(rules []poolRule, authIndex, resolvedModel, model string) int64 {
	targetModel := resolvedModel
	if targetModel == "" {
		targetModel = model
	}
	for _, r := range rules {
		if r.AuthRegex != nil && !r.AuthRegex.MatchString(authIndex) {
			continue
		}
		if r.ModelRegex != nil && !r.ModelRegex.MatchString(targetModel) {
			continue
		}
		return r.PoolID
	}
	return 0
}

type userInfo struct {
	ID             int64
	Username       string
	FirstName      string
	LastName       string
	IsAdmin        bool
	ManualAllowed  bool
	RegisteredAtMs *int64
	LastSeenAtMs   int64
}

func (u *userInfo) DisplayName() string {
	if u == nil {
		return ""
	}
	if u.Username != "" {
		return "@" + u.Username
	}
	full := strings.TrimSpace(u.FirstName + " " + u.LastName)
	if full != "" {
		return full
	}
	return fmt.Sprintf("%d", u.ID)
}

func (s *Service) loadUsersMap() (map[int64]*userInfo, error) {
	rows, err := s.DB.Query(`SELECT telegram_user_id, coalesce(username,''), coalesce(first_name,''), coalesce(last_name,''), is_admin, manual_allowed, registered_at_ms, last_seen_at_ms FROM telegram_users ORDER BY telegram_user_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]*userInfo)
	for rows.Next() {
		var u userInfo
		var isAdm, man int
		var reg sql.NullInt64
		if err := rows.Scan(&u.ID, &u.Username, &u.FirstName, &u.LastName, &isAdm, &man, &reg, &u.LastSeenAtMs); err != nil {
			return nil, err
		}
		u.IsAdmin = isAdm != 0 || s.Settings.AdminUserIDs[u.ID]
		u.ManualAllowed = man != 0
		if reg.Valid {
			v := reg.Int64
			u.RegisteredAtMs = &v
		}
		out[u.ID] = &u
	}
	return out, rows.Err()
}

func (s *Service) pricingVersionForTimestamp(tsMs, defaultVersionID int64) int64 {
	var vid int64
	err := s.DB.QueryRow(`SELECT pricing_version_id FROM billing_cycles WHERE start_at_ms <= ? AND end_at_ms > ? ORDER BY start_at_ms DESC, id DESC LIMIT 1`, tsMs, tsMs).Scan(&vid)
	if err == nil {
		return vid
	}
	return defaultVersionID
}

// schemaFingerprint inspects CPAMP usage_events columns and validates required columns.
func schemaFingerprint(cpampDB *sql.DB) (string, map[string]bool, error) {
	var exists int
	err := cpampDB.QueryRow(`SELECT 1 FROM sqlite_master WHERE type='table' AND name='usage_events'`).Scan(&exists)
	if err != nil {
		return "", nil, errBilling("CPAMP usage_events table is missing")
	}
	rows, err := cpampDB.Query(`PRAGMA table_info(usage_events)`)
	if err != nil {
		return "", nil, err
	}
	defer rows.Close()
	colTypes := make(map[string]string)
	colPresent := make(map[string]bool)
	for rows.Next() {
		var cid int
		var name, typ string
		var notnull int
		var dflt sql.NullString
		var pk int
		if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
			return "", nil, err
		}
		colTypes[name] = strings.ToUpper(strings.TrimSpace(typ))
		colPresent[name] = true
	}
	var missing []string
	for _, req := range cpampRequiredCols {
		if !colPresent[req] {
			missing = append(missing, req)
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return "", nil, errBilling("CPAMP schema missing columns: " + strings.Join(missing, ", "))
	}
	sortedReq := make([]string, len(cpampRequiredCols))
	copy(sortedReq, cpampRequiredCols)
	sort.Strings(sortedReq)
	contract := make([][2]string, 0, len(sortedReq))
	for _, name := range sortedReq {
		contract = append(contract, [2]string{name, colTypes[name]})
	}
	encoded, _ := json.Marshal(contract)
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), colPresent, nil
}

type cpampCycleWindow struct {
	StartAtMs        int64
	EndAtMs          int64
	PricingVersionID int64
}

func (s *Service) loadCycleWindows() ([]cpampCycleWindow, error) {
	rows, err := s.DB.Query(`SELECT start_at_ms, end_at_ms, pricing_version_id FROM billing_cycles ORDER BY start_at_ms DESC, id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cpampCycleWindow
	for rows.Next() {
		var w cpampCycleWindow
		if err := rows.Scan(&w.StartAtMs, &w.EndAtMs, &w.PricingVersionID); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func cycleVersionAt(windows []cpampCycleWindow, tsMs, activeVersionID int64) int64 {
	for _, w := range windows {
		if w.StartAtMs <= tsMs && tsMs < w.EndAtMs {
			return w.PricingVersionID
		}
	}
	return activeVersionID
}

type rollupAccumKey struct {
	HourMs          int64
	PricingVersion  int64
	APIKeyHash      string
	UserID          int64
	PoolID          int64
	AuthIndex       string
	Provider        string
	AccountSnapshot string
	Model           string
	ServiceTier     string
	LongContext     int
	Priced          int
	Failed          int
}

type rollupAccumVal struct {
	Requests     int64
	InputTokens  int64
	OutputTokens int64
	ReasonTokens int64
	CachedTokens int64
	CacheRead    int64
	CacheCreate  int64
	TotalTokens  int64
	CostNanoUSD  int64
	FirstMs      int64
	LastMs       int64
}

func max0(v int64) int64 {
	if v < 0 {
		return 0
	}
	return v
}

// SyncCPAMP incrementally imports new usage_events from CPAMP :ro and pre-aggregates them into usage_rollups_hourly.
func (s *Service) SyncCPAMP(batchSize int) (int, error) {
	if batchSize <= 0 {
		batchSize = 2000
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	cpampDB, err := s.openCPAMP()
	if err != nil {
		return 0, err
	}
	defer cpampDB.Close()

	fingerprint, cols, err := schemaFingerprint(cpampDB)
	if err != nil {
		return 0, err
	}

	var sourceID, lastEventID int64
	var storedFP string
	err = s.DB.QueryRow(`
		SELECT s.id, s.schema_fingerprint, c.last_event_id
		FROM cpamp_sources s
		JOIN sync_checkpoints c ON c.source_id = s.id
		WHERE s.name = ?`, s.Settings.CPAMPSourceName).Scan(&sourceID, &storedFP, &lastEventID)
	if err != nil {
		return 0, errBilling("sync checkpoint is missing")
	}
	if storedFP != "" && storedFP != fingerprint {
		msg := "CPAMP schema fingerprint changed; review required"
		_, _ = s.DB.Exec(`UPDATE sync_checkpoints SET last_error = ? WHERE source_id = ?`, msg, sourceID)
		return 0, errBilling(msg)
	}
	if storedFP == "" {
		_, _ = s.DB.Exec(`UPDATE cpamp_sources SET schema_fingerprint = ? WHERE id = ?`, fingerprint, sourceID)
	}

	optExpr := func(col string) string {
		if cols[col] {
			return fmt.Sprintf(`coalesce(%s, '')`, col)
		}
		return `''`
	}

	query := fmt.Sprintf(`
		SELECT id, timestamp_ms, coalesce(provider,''), coalesce(model,''), coalesce(requested_model,''),
		       coalesce(resolved_model,''), coalesce(service_tier,''), %s, %s,
		       coalesce(api_key_hash,''), coalesce(account_snapshot,''), coalesce(auth_index,''),
		       input_tokens, output_tokens, reasoning_tokens, cached_tokens, cache_tokens,
		       cache_read_tokens, cache_creation_tokens, total_tokens, failed
		FROM usage_events
		WHERE id > ?
		ORDER BY id
		LIMIT ?`, optExpr("request_service_tier"), optExpr("response_service_tier"))

	rows, err := cpampDB.Query(query, lastEventID, batchSize)
	if err != nil {
		_, _ = s.DB.Exec(`UPDATE sync_checkpoints SET last_error = ? WHERE source_id = ?`, err.Error(), sourceID)
		return 0, err
	}
	defer rows.Close()

	activeVersionID, err := s.activePricingID()
	if err != nil {
		return 0, err
	}
	cycleWindows, err := s.loadCycleWindows()
	if err != nil {
		return 0, err
	}
	ownership, err := s.loadAllOwnershipPeriods()
	if err != nil {
		return 0, err
	}
	poolRules, err := s.loadPoolRules()
	if err != nil {
		return 0, err
	}
	rulesCache := make(map[int64]map[string]*domain.ModelPriceRule)
	getRules := func(vid int64) (map[string]*domain.ModelPriceRule, error) {
		if r, ok := rulesCache[vid]; ok {
			return r, nil
		}
		r, err := s.loadPriceRules(vid)
		if err != nil {
			return nil, err
		}
		rulesCache[vid] = r
		return r, nil
	}

	accum := make(map[rollupAccumKey]*rollupAccumVal)
	var count int
	var maxID = lastEventID
	var maxTsMs int64

	for rows.Next() {
		var id, tsMs int64
		var provider, model, reqModel, resModel, svcTier, reqTier, respTier string
		var apiKeyHash, acctSnap, authIdx string
		var inTok, outTok, reasTok, cachedTok, cacheTok, crTok, ccTok, totTok int64
		var failedInt int
		if err := rows.Scan(
			&id, &tsMs, &provider, &model, &reqModel, &resModel,
			&svcTier, &reqTier, &respTier, &apiKeyHash, &acctSnap, &authIdx,
			&inTok, &outTok, &reasTok, &cachedTok, &cacheTok, &crTok, &ccTok, &totTok, &failedInt,
		); err != nil {
			return 0, err
		}
		count++
		if id > maxID {
			maxID = id
		}
		maxTsMs = tsMs

		vid := cycleVersionAt(cycleWindows, tsMs, activeVersionID)
		rules, err := getRules(vid)
		if err != nil {
			return 0, err
		}

		toks := domain.EventTokens{
			InputTokens:         max0(inTok),
			OutputTokens:        max0(outTok),
			ReasoningTokens:     max0(reasTok),
			CachedTokens:        max0(cachedTok),
			CacheTokens:         max0(cacheTok),
			CacheReadTokens:     max0(crTok),
			CacheCreationTokens: max0(ccTok),
			TotalTokens:         max0(totTok),
		}

		var priceRule *domain.ModelPriceRule
		for _, candidate := range []string{resModel, reqModel, model} {
			if candidate != "" {
				if r, ok := rules[candidate]; ok {
					priceRule = r
					break
				}
			}
		}

		tier := domain.BillingServiceTier(reqTier, respTier, svcTier)
		var costNano int64
		var longCtxInt, pricedInt int
		if priceRule != nil {
			var lc bool
			costNano, lc = domain.RateEvent(priceRule, toks, tier)
			pricedInt = 1
			if lc {
				longCtxInt = 1
			}
		}

		uid := ownerAt(ownership, apiKeyHash, tsMs)
		pid := poolFor(poolRules, authIdx, resModel, model)
		hourMs := (tsMs / 3_600_000) * 3_600_000
		if tsMs < 0 {
			hourMs = 0
		}
		failedFlag := 0
		if failedInt != 0 {
			failedFlag = 1
		}

		k := rollupAccumKey{
			HourMs:          hourMs,
			PricingVersion:  vid,
			APIKeyHash:      apiKeyHash,
			UserID:          uid,
			PoolID:          pid,
			AuthIndex:       authIdx,
			Provider:        provider,
			AccountSnapshot: acctSnap,
			Model:           model,
			ServiceTier:     tier,
			LongContext:     longCtxInt,
			Priced:          pricedInt,
			Failed:          failedFlag,
		}
		v, ok := accum[k]
		if !ok {
			v = &rollupAccumVal{FirstMs: tsMs, LastMs: tsMs}
			accum[k] = v
		}
		v.Requests++
		v.InputTokens += toks.InputTokens
		v.OutputTokens += toks.OutputTokens
		v.ReasonTokens += toks.ReasoningTokens
		v.CachedTokens += toks.CachedTokens
		v.CacheRead += toks.CacheReadTokens
		v.CacheCreate += toks.CacheCreationTokens
		v.TotalTokens += toks.TotalTokens
		v.CostNanoUSD += costNano
		if tsMs < v.FirstMs {
			v.FirstMs = tsMs
		}
		if tsMs > v.LastMs {
			v.LastMs = tsMs
		}
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	var maxSourceID int64
	_ = cpampDB.QueryRow(`SELECT coalesce(max(id), 0) FROM usage_events`).Scan(&maxSourceID)
	backlog := maxSourceID - maxID
	if backlog < 0 {
		backlog = 0
	}

	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()

	if len(accum) > 0 {
		stmt, err := tx.Prepare(`
			INSERT INTO usage_rollups_hourly (
				hour_ms, pricing_version_id, api_key_hash, telegram_user_id, pool_id,
				auth_index, provider, account_snapshot, model, service_tier,
				long_context, priced, failed,
				request_count, input_tokens, output_tokens, reasoning_tokens,
				cached_tokens, cache_read_tokens, cache_creation_tokens, total_tokens,
				cost_nano_usd, first_occurred_at_ms, last_occurred_at_ms
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (
				hour_ms, pricing_version_id, api_key_hash, telegram_user_id,
				pool_id, auth_index, provider, account_snapshot, model,
				service_tier, long_context, priced, failed
			) DO UPDATE SET
				request_count = request_count + excluded.request_count,
				input_tokens = input_tokens + excluded.input_tokens,
				output_tokens = output_tokens + excluded.output_tokens,
				reasoning_tokens = reasoning_tokens + excluded.reasoning_tokens,
				cached_tokens = cached_tokens + excluded.cached_tokens,
				cache_read_tokens = cache_read_tokens + excluded.cache_read_tokens,
				cache_creation_tokens = cache_creation_tokens + excluded.cache_creation_tokens,
				total_tokens = total_tokens + excluded.total_tokens,
				cost_nano_usd = cost_nano_usd + excluded.cost_nano_usd,
				first_occurred_at_ms = CASE WHEN first_occurred_at_ms = 0 OR excluded.first_occurred_at_ms < first_occurred_at_ms THEN excluded.first_occurred_at_ms ELSE first_occurred_at_ms END,
				last_occurred_at_ms = MAX(last_occurred_at_ms, excluded.last_occurred_at_ms)`)
		if err != nil {
			return 0, err
		}
		defer stmt.Close()
		for k, v := range accum {
			if _, err := stmt.Exec(
				k.HourMs, k.PricingVersion, k.APIKeyHash, k.UserID, k.PoolID,
				k.AuthIndex, k.Provider, k.AccountSnapshot, k.Model, k.ServiceTier,
				k.LongContext, k.Priced, k.Failed,
				v.Requests, v.InputTokens, v.OutputTokens, v.ReasonTokens,
				v.CachedTokens, v.CacheRead, v.CacheCreate, v.TotalTokens,
				v.CostNanoUSD, v.FirstMs, v.LastMs,
			); err != nil {
				return 0, err
			}
		}
	}

	now := db.NowMs()
	if count > 0 {
		_, err = tx.Exec(`UPDATE sync_checkpoints SET last_event_id = ?, last_event_at_ms = ?, last_success_at_ms = ?, backlog = ?, last_error = NULL WHERE source_id = ?`,
			maxID, maxTsMs, now, backlog, sourceID)
	} else {
		_, err = tx.Exec(`UPDATE sync_checkpoints SET last_success_at_ms = ?, backlog = ?, last_error = NULL WHERE source_id = ?`,
			now, backlog, sourceID)
	}
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return count, nil
}

// RerateOpenCycles recomputes usage_rollups_hourly directly from CPAMP :ro for all open/preview cycles
// whenever pricing rules are updated or synced.
func (s *Service) RerateOpenCycles() (int, error) {
	cpampDB, err := s.openCPAMP()
	if err != nil {
		return 0, err
	}
	defer cpampDB.Close()

	_, cols, err := schemaFingerprint(cpampDB)
	if err != nil {
		return 0, err
	}
	var lastSyncedID int64
	_ = s.DB.QueryRow(`SELECT coalesce(max(last_event_id), 0) FROM sync_checkpoints`).Scan(&lastSyncedID)

	rows, err := s.DB.Query(`SELECT id, start_at_ms, end_at_ms, pricing_version_id FROM billing_cycles WHERE status != 'closed' ORDER BY start_at_ms`)
	if err != nil {
		return 0, err
	}
	var openCycles []cpampCycleWindow
	for rows.Next() {
		var cid, startMs, endMs, vid int64
		if err := rows.Scan(&cid, &startMs, &endMs, &vid); err != nil {
			rows.Close()
			return 0, err
		}
		openCycles = append(openCycles, cpampCycleWindow{StartAtMs: startMs, EndAtMs: endMs, PricingVersionID: vid})
	}
	rows.Close()
	if len(openCycles) == 0 {
		return 0, nil
	}

	ownership, err := s.loadAllOwnershipPeriods()
	if err != nil {
		return 0, err
	}
	poolRules, err := s.loadPoolRules()
	if err != nil {
		return 0, err
	}

	optExpr := func(col string) string {
		if cols[col] {
			return fmt.Sprintf(`coalesce(%s, '')`, col)
		}
		return `''`
	}

	totalRated := 0
	for _, cw := range openCycles {
		rules, err := s.loadPriceRules(cw.PricingVersionID)
		if err != nil {
			return totalRated, err
		}
		query := fmt.Sprintf(`
			SELECT timestamp_ms, coalesce(provider,''), coalesce(model,''), coalesce(requested_model,''),
			       coalesce(resolved_model,''), coalesce(service_tier,''), %s, %s,
			       coalesce(api_key_hash,''), coalesce(account_snapshot,''), coalesce(auth_index,''),
			       input_tokens, output_tokens, reasoning_tokens, cached_tokens, cache_tokens,
			       cache_read_tokens, cache_creation_tokens, total_tokens, failed
			FROM usage_events
			WHERE id <= ? AND timestamp_ms >= ? AND timestamp_ms < ?`,
			optExpr("request_service_tier"), optExpr("response_service_tier"))
		evRows, err := cpampDB.Query(query, lastSyncedID, cw.StartAtMs, cw.EndAtMs)
		if err != nil {
			return totalRated, err
		}
		accum := make(map[rollupAccumKey]*rollupAccumVal)
		for evRows.Next() {
			var tsMs int64
			var provider, model, reqModel, resModel, svcTier, reqTier, respTier string
			var apiKeyHash, acctSnap, authIdx string
			var inTok, outTok, reasTok, cachedTok, cacheTok, crTok, ccTok, totTok int64
			var failedInt int
			if err := evRows.Scan(
				&tsMs, &provider, &model, &reqModel, &resModel,
				&svcTier, &reqTier, &respTier, &apiKeyHash, &acctSnap, &authIdx,
				&inTok, &outTok, &reasTok, &cachedTok, &cacheTok, &crTok, &ccTok, &totTok, &failedInt,
			); err != nil {
				evRows.Close()
				return totalRated, err
			}
			totalRated++
			toks := domain.EventTokens{
				InputTokens:         max0(inTok),
				OutputTokens:        max0(outTok),
				ReasoningTokens:     max0(reasTok),
				CachedTokens:        max0(cachedTok),
				CacheTokens:         max0(cacheTok),
				CacheReadTokens:     max0(crTok),
				CacheCreationTokens: max0(ccTok),
				TotalTokens:         max0(totTok),
			}
			var priceRule *domain.ModelPriceRule
			for _, candidate := range []string{resModel, reqModel, model} {
				if candidate != "" {
					if r, ok := rules[candidate]; ok {
						priceRule = r
						break
					}
				}
			}
			tier := domain.BillingServiceTier(reqTier, respTier, svcTier)
			var costNano int64
			var longCtxInt, pricedInt int
			if priceRule != nil {
				var lc bool
				costNano, lc = domain.RateEvent(priceRule, toks, tier)
				pricedInt = 1
				if lc {
					longCtxInt = 1
				}
			}
			uid := ownerAt(ownership, apiKeyHash, tsMs)
			pid := poolFor(poolRules, authIdx, resModel, model)
			hourMs := (tsMs / 3_600_000) * 3_600_000
			failedFlag := 0
			if failedInt != 0 {
				failedFlag = 1
			}
			k := rollupAccumKey{
				HourMs: hourMs, PricingVersion: cw.PricingVersionID, APIKeyHash: apiKeyHash,
				UserID: uid, PoolID: pid, AuthIndex: authIdx, Provider: provider,
				AccountSnapshot: acctSnap, Model: model, ServiceTier: tier,
				LongContext: longCtxInt, Priced: pricedInt, Failed: failedFlag,
			}
			v, ok := accum[k]
			if !ok {
				v = &rollupAccumVal{FirstMs: tsMs, LastMs: tsMs}
				accum[k] = v
			}
			v.Requests++
			v.InputTokens += toks.InputTokens
			v.OutputTokens += toks.OutputTokens
			v.ReasonTokens += toks.ReasoningTokens
			v.CachedTokens += toks.CachedTokens
			v.CacheRead += toks.CacheReadTokens
			v.CacheCreate += toks.CacheCreationTokens
			v.TotalTokens += toks.TotalTokens
			v.CostNanoUSD += costNano
			if tsMs < v.FirstMs {
				v.FirstMs = tsMs
			}
			if tsMs > v.LastMs {
				v.LastMs = tsMs
			}
		}
		evRows.Close()

		tx, err := s.DB.Begin()
		if err != nil {
			return totalRated, err
		}
		startHour := (cw.StartAtMs / 3_600_000) * 3_600_000
		endHour := (cw.EndAtMs / 3_600_000) * 3_600_000
		if cw.EndAtMs%3_600_000 != 0 {
			endHour += 3_600_000
		}
		if _, err := tx.Exec(`DELETE FROM usage_rollups_hourly WHERE hour_ms >= ? AND hour_ms < ?`, startHour, endHour); err != nil {
			tx.Rollback()
			return totalRated, err
		}
		stmt, err := tx.Prepare(`
			INSERT INTO usage_rollups_hourly (
				hour_ms, pricing_version_id, api_key_hash, telegram_user_id, pool_id,
				auth_index, provider, account_snapshot, model, service_tier,
				long_context, priced, failed,
				request_count, input_tokens, output_tokens, reasoning_tokens,
				cached_tokens, cache_read_tokens, cache_creation_tokens, total_tokens,
				cost_nano_usd, first_occurred_at_ms, last_occurred_at_ms
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT DO UPDATE SET
				request_count = request_count + excluded.request_count,
				input_tokens = input_tokens + excluded.input_tokens,
				output_tokens = output_tokens + excluded.output_tokens,
				reasoning_tokens = reasoning_tokens + excluded.reasoning_tokens,
				cached_tokens = cached_tokens + excluded.cached_tokens,
				cache_read_tokens = cache_read_tokens + excluded.cache_read_tokens,
				cache_creation_tokens = cache_creation_tokens + excluded.cache_creation_tokens,
				total_tokens = total_tokens + excluded.total_tokens,
				cost_nano_usd = cost_nano_usd + excluded.cost_nano_usd,
				first_occurred_at_ms = MIN(first_occurred_at_ms, excluded.first_occurred_at_ms),
				last_occurred_at_ms = MAX(last_occurred_at_ms, excluded.last_occurred_at_ms)`)
		if err != nil {
			tx.Rollback()
			return totalRated, err
		}
		for k, v := range accum {
			if _, err := stmt.Exec(
				k.HourMs, k.PricingVersion, k.APIKeyHash, k.UserID, k.PoolID,
				k.AuthIndex, k.Provider, k.AccountSnapshot, k.Model, k.ServiceTier,
				k.LongContext, k.Priced, k.Failed,
				v.Requests, v.InputTokens, v.OutputTokens, v.ReasonTokens,
				v.CachedTokens, v.CacheRead, v.CacheCreate, v.TotalTokens,
				v.CostNanoUSD, v.FirstMs, v.LastMs,
			); err != nil {
				stmt.Close()
				tx.Rollback()
				return totalRated, err
			}
		}
		stmt.Close()
		if err := tx.Commit(); err != nil {
			return totalRated, err
		}
	}
	return totalRated, nil
}

func (s *Service) SyncCPAKeys() (map[string]int, error) {
	rawKeys, err := s.CPA.ListKeys()
	if err != nil {
		return nil, err
	}
	s.writeMu.Lock()
	defer s.writeMu.Unlock()

	observed := db.NowMs()
	currentHashes := make(map[string]string, len(rawKeys))
	for _, raw := range rawKeys {
		currentHashes[domain.CPAMPKeyHash(raw)] = raw
	}
	counts := map[string]int{"created": 0, "updated": 0, "retired": 0, "current": len(rawKeys)}

	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	type existingKey struct {
		ID      int64
		OwnerID sql.NullInt64
		FP      sql.NullString
		Status  string
	}
	existing := make(map[string]existingKey)
	rows, err := tx.Query(`SELECT id, cpamp_hash, current_owner_id, login_fingerprint, status FROM api_keys`)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		var hash string
		var k existingKey
		if err := rows.Scan(&k.ID, &hash, &k.OwnerID, &k.FP, &k.Status); err != nil {
			rows.Close()
			return nil, err
		}
		existing[hash] = k
	}
	rows.Close()

	for keyHash, raw := range currentHashes {
		k, ok := existing[keyHash]
		masked := domain.MaskAPIKey(raw)
		fp := domain.LoginFingerprint(raw, s.Settings.KeyPepper)
		if !ok {
			if _, err := tx.Exec(`
				INSERT INTO api_keys (cpamp_hash, login_fingerprint, masked_value, status, current_owner_id, present_in_cpa, last_seen_in_cpa_at_ms, created_at_ms)
				VALUES (?, ?, ?, 'unowned', NULL, 1, ?, ?)`,
				keyHash, fp, masked, observed, observed,
			); err != nil {
				return nil, err
			}
			counts["created"]++
			continue
		}
		newStatus := k.Status
		if k.Status == "retired" {
			if k.OwnerID.Valid {
				newStatus = "active"
			} else {
				newStatus = "unowned"
			}
		}
		newFP := k.FP.String
		if !k.FP.Valid || newFP == "" {
			newFP = fp
		}
		if _, err := tx.Exec(`UPDATE api_keys SET masked_value = ?, login_fingerprint = ?, present_in_cpa = 1, last_seen_in_cpa_at_ms = ?, status = ? WHERE id = ?`,
			masked, newFP, observed, newStatus, k.ID,
		); err != nil {
			return nil, err
		}
		counts["updated"]++
	}

	for keyHash, k := range existing {
		if _, ok := currentHashes[keyHash]; ok {
			continue
		}
		newStatus := k.Status
		if k.Status == "active" || k.Status == "unowned" {
			newStatus = "retired"
			counts["retired"]++
		}
		if _, err := tx.Exec(`UPDATE api_keys SET present_in_cpa = 0, status = ? WHERE id = ?`, newStatus, k.ID); err != nil {
			return nil, err
		}
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return counts, nil
}
