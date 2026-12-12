package service_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/config"
	"github.com/gsh20040816/cpa-billing-system/internal/db"
	"github.com/gsh20040816/cpa-billing-system/internal/domain"
	"github.com/gsh20040816/cpa-billing-system/internal/service"
)

func setupTestEnv(t *testing.T) (*service.Service, string, func()) {
	t.Helper()
	dir := t.TempDir()
	cpampPath := filepath.Join(dir, "cpamp.sqlite")
	billingPath := filepath.Join(dir, "billing.sqlite")

	cDB, err := db.OpenBillingDB(cpampPath)
	if err != nil {
		t.Fatalf("open cpamp db: %v", err)
	}
	_, err = cDB.Exec(`
		CREATE TABLE usage_events (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			event_hash TEXT,
			request_id TEXT,
			timestamp_ms INTEGER NOT NULL,
			timestamp TEXT,
			provider TEXT,
			executor_type TEXT,
			model TEXT,
			requested_model TEXT,
			resolved_model TEXT,
			service_tier TEXT,
			api_key TEXT,
			api_key_hash TEXT,
			source_hash TEXT,
			source TEXT,
			account_snapshot TEXT,
			auth_id TEXT,
			auth_index TEXT,
			input_tokens INTEGER DEFAULT 0,
			output_tokens INTEGER DEFAULT 0,
			reasoning_tokens INTEGER DEFAULT 0,
			cached_tokens INTEGER DEFAULT 0,
			cache_tokens INTEGER DEFAULT 0,
			cache_read_tokens INTEGER DEFAULT 0,
			cache_creation_tokens INTEGER DEFAULT 0,
			total_tokens INTEGER DEFAULT 0,
			failed INTEGER DEFAULT 0,
			fail_status_code INTEGER DEFAULT 0,
			latency_ms INTEGER DEFAULT 0,
			ttft_ms INTEGER DEFAULT 0,
			response_metadata_json TEXT,
			header_quota_used_percent REAL,
			header_quota_recover_at_ms INTEGER,
			header_quota_plan_type TEXT
		);`)
	if err != nil {
		t.Fatalf("create cpamp schema: %v", err)
	}
	_, err = cDB.Exec(`
		CREATE TABLE model_prices (
			model TEXT PRIMARY KEY,
			prompt_per_1m REAL DEFAULT 0,
			completion_per_1m REAL DEFAULT 0,
			cache_read_per_1m REAL DEFAULT 0,
			cache_creation_per_1m REAL DEFAULT 0,
			source TEXT DEFAULT '',
			raw_json TEXT DEFAULT '',
			prompt_configured INTEGER DEFAULT 1,
			completion_configured INTEGER DEFAULT 1,
			cache_read_configured INTEGER DEFAULT 0,
			cache_creation_configured INTEGER DEFAULT 0
		);
	`)
	if err != nil {
		t.Fatalf("create model_prices: %v", err)
	}

	rawKey := "sk-test-user-0001"
	keyHash := domain.CPAMPKeyHash(rawKey)
	mockCPA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"api-keys": []string{rawKey}})
	}))

	nowMs := time.Now().UnixMilli()
	if _, err := cDB.Exec(`INSERT INTO model_prices (model, prompt_per_1m, completion_per_1m, source) VALUES ('gpt-5', 2.0, 10.0, 'test')`); err != nil {
		t.Fatalf("seed price: %v", err)
	}
	if _, err := cDB.Exec(`INSERT INTO usage_events (event_hash, request_id, timestamp_ms, timestamp, provider, executor_type, model, requested_model, resolved_model, service_tier, api_key, api_key_hash, source_hash, source, account_snapshot, auth_index, input_tokens, output_tokens, total_tokens, latency_ms) VALUES ('eh1', 'r1', ?, '2026-12-03', 'codex', 'codex', 'gpt-5', 'gpt-5', 'gpt-5', 'default', ?, ?, 'sh1', 'acct-a', 'acct-a', 'auth-1', 1000000, 100000, 1100000, 240)`, nowMs-60_000, rawKey, keyHash); err != nil {
		t.Fatalf("seed ev1: %v", err)
	}
	if _, err := cDB.Exec(`INSERT INTO usage_events (event_hash, request_id, timestamp_ms, timestamp, provider, executor_type, model, requested_model, resolved_model, service_tier, api_key, api_key_hash, source_hash, source, account_snapshot, auth_index, input_tokens, output_tokens, total_tokens, latency_ms, failed) VALUES ('eh2', 'r2', ?, '2026-12-03', 'codex', 'codex', 'gpt-5', 'gpt-5', 'gpt-5', 'default', ?, ?, 'sh1', 'acct-a', 'acct-a', 'auth-1', 500000, 50000, 550000, 320, 0)`, nowMs-30_000, rawKey, keyHash); err != nil {
		t.Fatalf("seed ev2: %v", err)
	}
	_ = cDB.Close()

	bDB, err := db.OpenBillingDB(billingPath)
	if err != nil {
		t.Fatalf("open billing db: %v", err)
	}
	if err := db.InitSchema(bDB); err != nil {
		t.Fatalf("init billing schema: %v", err)
	}

	loc, _ := time.LoadLocation("Asia/Shanghai")
	settings := &config.Settings{
		DatabasePath:          billingPath,
		CPAMPDatabasePath:     cpampPath,
		CPAMPSourceName:       "cpamp-local",
		CPABaseURL:            mockCPA.URL,
		CPAManagementKey:      "cpa-test",
		KeyPepper:             "test-pepper",
		SessionSecret:         "test-session-secret",
		AdminToken:            "test-admin-token",
		AdminUserIDs:          map[int64]bool{10001: true},
		AllowedGroupIDs:       map[int64]bool{},
		APIKeyPrefix:          "sk-cpa-",
		Timezone:              "Asia/Shanghai",
		Location:              loc,
		WorkerIntervalSeconds: 10,
		ActionTTLSeconds:      600,
		SessionTTLSeconds:     3600,
	}
	svc := service.New(settings, bDB)
	if err := svc.Bootstrap(); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}

	// Register test user + active key matching rawKey + seed active pricing version.
	if err := svc.UpsertUser(service.TGUserInput{ID: 10001, Username: "alice", FirstName: "Alice"}, true); err != nil {
		t.Fatalf("upsert user: %v", err)
	}
	var pvID int64
	res, err := bDB.Exec(`INSERT INTO pricing_versions (name, status, source, created_at_ms, activated_at_ms) VALUES ('v1', 'active', 'test', ?, ?)`, nowMs, nowMs)
	if err != nil {
		t.Fatalf("insert pv: %v", err)
	}
	pvID, _ = res.LastInsertId()
	if _, err := bDB.Exec(`
		INSERT INTO model_price_rules (pricing_version_id, model, input_nano_per_token, output_nano_per_token, cache_read_nano_per_token, cache_creation_nano_per_token, long_input_multiplier_ppm, long_output_multiplier_ppm, input_configured, output_configured)
		VALUES (?, 'gpt-5', 2000, 10000, 0, 0, 1000000, 1000000, 1, 1)`, pvID); err != nil {
		t.Fatalf("insert rule: %v", err)
	}
	fp := domain.LoginFingerprint(rawKey, settings.KeyPepper)
	resKey, err := bDB.Exec(`INSERT INTO api_keys (cpamp_hash, login_fingerprint, masked_value, display_name, status, current_owner_id, created_at_ms) VALUES (?, ?, 'sk-te...0001', 'alice-key', 'active', 10001, ?)`,
		keyHash, fp, nowMs-3_600_000)
	if err != nil {
		t.Fatalf("insert key: %v", err)
	}
	kid, _ := resKey.LastInsertId()
	if _, err := bDB.Exec(`INSERT INTO key_ownership_periods (api_key_id, telegram_user_id, valid_from_ms, source, created_at_ms) VALUES (?, 10001, ?, 'test', ?)`,
		kid, nowMs-3_600_000, nowMs-3_600_000); err != nil {
		t.Fatalf("insert ownership: %v", err)
	}

	return svc, rawKey, func() {
		mockCPA.Close()
		_ = bDB.Close()
	}
}

func TestSyncRollupAndCycleLifecycle(t *testing.T) {
	svc, rawKey, cleanup := setupTestEnv(t)
	defer cleanup()

	synced, err := svc.SyncCPAMP(100)
	if err != nil {
		t.Fatalf("SyncCPAMP error: %v", err)
	}
	if synced != 2 {
		t.Fatalf("expected 2 synced events, got %d", synced)
	}

	uSum, err := svc.UsageSummary()
	if err != nil {
		t.Fatalf("UsageSummary error: %v", err)
	}
	if uSum["total_requests"] != int64(2) {
		t.Fatalf("expected 2 total requests, got %v", uSum["total_requests"])
	}
	// event1: 1M*2000 + 100k*10000 = $2 + $1 = $3.00
	// event2: 500k*2000 + 50k*10000 = $1 + $0.5 = $1.50 -> total $4.50
	if uSum["total_cost"] != "4.5000" {
		t.Fatalf("expected 4.5000 total_cost, got %v", uSum["total_cost"])
	}

	now := time.Now().In(svc.Settings.Location)
	startStr := now.Add(-2 * time.Hour).Format("2006-01-02T15:04")
	endStr := now.Add(2 * time.Hour).Format("2006-01-02T15:04")
	if err := svc.CreateCycle("cycle-test", startStr, endStr, 10000, "", nil, nil, "test", "1"); err != nil {
		t.Fatalf("CreateCycle error: %v", err)
	}
	if err := svc.PreviewCycle("cycle-test"); err != nil {
		t.Fatalf("PreviewCycle error: %v", err)
	}
	dash, err := svc.Dashboard("cycle-test", true)
	if err != nil {
		t.Fatalf("Dashboard error: %v", err)
	}
	rows, _ := dash["rows"].([]map[string]any)
	if len(rows) != 1 || rows[0]["amount"] != "100.00" {
		t.Fatalf("expected Alice to owe full 100.00, got %+v", rows)
	}

	if err := svc.CloseCycle("cycle-test", nil, false, "test"); err != nil {
		t.Fatalf("CloseCycle error: %v", err)
	}

	// Verify frozen trigger prevents modifying closed cycle directly in SQLite.
	if _, err := svc.DB.Exec(`UPDATE billing_cycles SET name = 'tampered' WHERE name = 'cycle-test'`); err == nil {
		t.Fatalf("expected closed cycle trigger error")
	}

	// Verify Auth + UserSummary + Ranking + RequestHistory
	u, k, err := svc.AuthenticateKey(rawKey)
	if err != nil || u == nil || k == nil || u.ID != 10001 {
		t.Fatalf("AuthenticateKey failed: u=%v k=%v err=%v", u, k, err)
	}
	us, err := svc.UserSummary(10001, "cycle-test")
	if err != nil {
		t.Fatalf("UserSummary failed: %v", err)
	}
	st, _ := us["statement"].(map[string]any)
	if st["amount"] != "100.00" || st["live"] != false {
		t.Fatalf("unexpected statement: %+v", st)
	}

	reqs, err := svc.RequestHistory(&u.ID, false, service.RequestQuery{RangeName: "7d", Page: 1, PageSize: 20})
	if err != nil {
		t.Fatalf("RequestHistory failed: %v", err)
	}
	pag, _ := reqs["pagination"].(map[string]any)
	if pag == nil || pag["total"] != 2 {
		t.Fatalf("expected 2 requests from CPAMP query, got %v", reqs)
	}

	status, err := svc.SiteStatus("24h", "", "", "", nil)
	if err != nil || status["overview"] == nil {
		t.Fatalf("SiteStatus failed: %v", err)
	}
}

func TestSetModelMultiplierReratesOpenCycle(t *testing.T) {
	svc, _, cleanup := setupTestEnv(t)
	defer cleanup()

	if _, err := svc.SyncCPAMP(100); err != nil {
		t.Fatalf("SyncCPAMP error: %v", err)
	}
	now := time.Now().In(svc.Settings.Location)
	startStr := now.Add(-2 * time.Hour).Format("2006-01-02T15:04")
	endStr := now.Add(2 * time.Hour).Format("2006-01-02T15:04")
	if err := svc.CreateCycle("cycle-mult", startStr, endStr, 10000, "", nil, nil, "test", "1"); err != nil {
		t.Fatalf("CreateCycle error: %v", err)
	}

	res, err := svc.SetModelMultiplier("gpt-5", "3", "3x promo", "web-admin", "admin-token")
	if err != nil {
		t.Fatalf("SetModelMultiplier error: %v", err)
	}
	if res["multiplier"] != "3" || res["rated_events"] != 2 {
		t.Fatalf("unexpected result: %v", res)
	}

	uSum, err := svc.UsageSummary()
	if err != nil {
		t.Fatalf("UsageSummary error: %v", err)
	}
	if uSum["total_cost"] != "13.5000" {
		t.Fatalf("expected 13.5000 total_cost after 3x multiplier, got %v", uSum["total_cost"])
	}
}

var _ *sql.DB
