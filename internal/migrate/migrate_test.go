package migrate_test

import (
	"path/filepath"
	"testing"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/config"
	"github.com/gsh20040816/cpa-billing-system/internal/db"
	"github.com/gsh20040816/cpa-billing-system/internal/migrate"
)

func TestMigrateV1AndVerify(t *testing.T) {
	dir := t.TempDir()
	oldPath := filepath.Join(dir, "old.sqlite")
	newPath := filepath.Join(dir, "new.sqlite")

	oldDB, err := db.OpenBillingDB(oldPath)
	if err != nil {
		t.Fatalf("open old db: %v", err)
	}

	// Build v1-shaped source tables including raw_usage_events + rated_events + statements.
	_, err = oldDB.Exec(`
		CREATE TABLE cpamp_sources (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, schema_fingerprint TEXT NOT NULL, created_at_ms INTEGER NOT NULL);
		CREATE TABLE sync_checkpoints (source_id INTEGER PRIMARY KEY, last_event_id INTEGER NOT NULL DEFAULT 0, last_event_at_ms INTEGER, last_success_at_ms INTEGER, backlog INTEGER NOT NULL DEFAULT 0, last_error TEXT);
		CREATE TABLE telegram_users (telegram_user_id INTEGER PRIMARY KEY, username TEXT, first_name TEXT, last_name TEXT, is_admin INTEGER NOT NULL DEFAULT 0, manual_allowed INTEGER NOT NULL DEFAULT 0, registered_at_ms INTEGER, last_seen_at_ms INTEGER NOT NULL);
		CREATE TABLE group_memberships (telegram_user_id INTEGER NOT NULL, group_chat_id INTEGER NOT NULL, status TEXT NOT NULL, legal INTEGER NOT NULL, updated_at_ms INTEGER NOT NULL, PRIMARY KEY (telegram_user_id, group_chat_id));
		CREATE TABLE allowed_chats (chat_id INTEGER PRIMARY KEY, note TEXT, updated_at_ms INTEGER NOT NULL);
		CREATE TABLE api_keys (id INTEGER PRIMARY KEY AUTOINCREMENT, cpamp_hash TEXT NOT NULL UNIQUE, login_fingerprint TEXT NOT NULL UNIQUE, masked_value TEXT NOT NULL, display_name TEXT, billing_multiplier_ppm INTEGER, status TEXT NOT NULL, current_owner_id INTEGER, present_in_cpa INTEGER NOT NULL DEFAULT 1, last_seen_in_cpa_at_ms INTEGER, created_at_ms INTEGER NOT NULL, revoked_at_ms INTEGER);
		CREATE TABLE key_ownership_periods (id INTEGER PRIMARY KEY AUTOINCREMENT, api_key_id INTEGER NOT NULL, telegram_user_id INTEGER NOT NULL, valid_from_ms INTEGER NOT NULL, valid_to_ms INTEGER, source TEXT NOT NULL, reason TEXT, operator_user_id INTEGER, created_at_ms INTEGER NOT NULL);
		CREATE TABLE web_sessions (session_hash TEXT PRIMARY KEY, telegram_user_id INTEGER, api_key_id INTEGER NOT NULL, csrf_token TEXT NOT NULL, created_at_ms INTEGER NOT NULL, expires_at_ms INTEGER NOT NULL, revoked_at_ms INTEGER);
		CREATE TABLE admin_web_sessions (session_hash TEXT PRIMARY KEY, credential_fingerprint TEXT NOT NULL, csrf_token TEXT NOT NULL, created_at_ms INTEGER NOT NULL, expires_at_ms INTEGER NOT NULL, revoked_at_ms INTEGER);
		CREATE TABLE pricing_versions (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, status TEXT NOT NULL, source TEXT NOT NULL, created_at_ms INTEGER NOT NULL, activated_at_ms INTEGER);
		CREATE TABLE model_price_rules (pricing_version_id INTEGER NOT NULL, model TEXT NOT NULL, input_nano_per_token INTEGER NOT NULL, output_nano_per_token INTEGER NOT NULL, cache_read_nano_per_token INTEGER NOT NULL DEFAULT 0, cache_creation_nano_per_token INTEGER NOT NULL DEFAULT 0, priority_input_nano_per_token INTEGER, priority_output_nano_per_token INTEGER, priority_cache_read_nano_per_token INTEGER, priority_cache_creation_nano_per_token INTEGER, flex_input_nano_per_token INTEGER, flex_output_nano_per_token INTEGER, flex_cache_read_nano_per_token INTEGER, flex_cache_creation_nano_per_token INTEGER, long_threshold_tokens INTEGER, long_input_multiplier_ppm INTEGER NOT NULL DEFAULT 1000000, long_output_multiplier_ppm INTEGER NOT NULL DEFAULT 1000000, context_tiers_json TEXT, input_configured INTEGER NOT NULL DEFAULT 1, output_configured INTEGER NOT NULL DEFAULT 1, cache_read_configured INTEGER NOT NULL DEFAULT 1, cache_creation_configured INTEGER NOT NULL DEFAULT 1, raw_json TEXT, PRIMARY KEY (pricing_version_id, model));
		CREATE TABLE resource_pools (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, active INTEGER NOT NULL DEFAULT 1, created_at_ms INTEGER NOT NULL);
		CREATE TABLE pool_assignment_rules (id INTEGER PRIMARY KEY AUTOINCREMENT, pool_id INTEGER NOT NULL, priority INTEGER NOT NULL, auth_index_pattern TEXT, model_pattern TEXT, active INTEGER NOT NULL DEFAULT 1);
		CREATE TABLE gradient_rules (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, description TEXT, tiers_json TEXT NOT NULL, active INTEGER NOT NULL DEFAULT 1, created_at_ms INTEGER NOT NULL, updated_at_ms INTEGER NOT NULL);
		CREATE TABLE upstream_account_groups (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, is_default INTEGER NOT NULL DEFAULT 0, gradient_rule_id INTEGER NOT NULL, created_at_ms INTEGER NOT NULL, updated_at_ms INTEGER NOT NULL);
		CREATE TABLE upstream_account_configs (account_id TEXT PRIMARY KEY, group_id INTEGER NOT NULL, subscription_mode TEXT, period_start_at_ms INTEGER, period_end_at_ms INTEGER, recurring_unit TEXT, recurring_interval INTEGER, period_cost_cents INTEGER, rate_ppm INTEGER, updated_at_ms INTEGER NOT NULL);
		CREATE TABLE billing_cycles (id INTEGER PRIMARY KEY AUTOINCREMENT, name TEXT NOT NULL UNIQUE, start_at_ms INTEGER NOT NULL, end_at_ms INTEGER NOT NULL, timezone TEXT NOT NULL, status TEXT NOT NULL, pricing_version_id INTEGER NOT NULL, gradient_rule_id INTEGER NOT NULL, tiers_json TEXT NOT NULL, data_quality_waiver TEXT, created_at_ms INTEGER NOT NULL, closed_at_ms INTEGER, closed_by INTEGER);
		CREATE TABLE cycle_pool_costs (cycle_id INTEGER NOT NULL, pool_id INTEGER NOT NULL, fixed_cost_cents INTEGER NOT NULL, PRIMARY KEY (cycle_id, pool_id));
		CREATE TABLE cycle_upstream_costs (cycle_id INTEGER NOT NULL, account_id TEXT NOT NULL, auth_index TEXT NOT NULL, account_name TEXT NOT NULL, auth_type TEXT NOT NULL, fixed_cost_cents INTEGER, rate_ppm INTEGER, request_count INTEGER, token_count INTEGER, actual_weight_nano_usd INTEGER, amount_cents INTEGER, group_id INTEGER, group_name TEXT, subscription_mode TEXT, period_start_at_ms INTEGER, period_end_at_ms INTEGER, recurring_unit TEXT, recurring_interval INTEGER, period_cost_cents INTEGER, PRIMARY KEY (cycle_id, account_id));
		CREATE TABLE cycle_groups (cycle_id INTEGER NOT NULL, group_id INTEGER NOT NULL, group_name TEXT NOT NULL, gradient_rule_id INTEGER NOT NULL, tiers_json TEXT NOT NULL, is_default INTEGER NOT NULL DEFAULT 0, fixed_cost_cents INTEGER NOT NULL DEFAULT 0, dynamic_cost_cents INTEGER NOT NULL DEFAULT 0, metered_amount_cents INTEGER NOT NULL DEFAULT 0, residual_cost_cents INTEGER NOT NULL DEFAULT 0, member_amount_cents INTEGER NOT NULL DEFAULT 0, surplus_cents INTEGER NOT NULL DEFAULT 0, unallocated_cents INTEGER NOT NULL DEFAULT 0, PRIMARY KEY (cycle_id, group_id));
		CREATE TABLE statements (id INTEGER PRIMARY KEY AUTOINCREMENT, cycle_id INTEGER NOT NULL, telegram_user_id INTEGER NOT NULL, actual_weight_nano_usd INTEGER NOT NULL, billed_weight_nano_usd INTEGER NOT NULL, amount_cents INTEGER NOT NULL, adjustment_cents INTEGER NOT NULL, generated_at_ms INTEGER NOT NULL, final INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE statement_lines (id INTEGER PRIMARY KEY AUTOINCREMENT, statement_id INTEGER NOT NULL, pool_id INTEGER NOT NULL, group_id INTEGER, actual_weight_nano_usd INTEGER NOT NULL, billed_weight_nano_usd INTEGER NOT NULL, amount_cents INTEGER NOT NULL, api_key_count INTEGER NOT NULL);
		CREATE TABLE metered_key_charges (id INTEGER PRIMARY KEY AUTOINCREMENT, cycle_id INTEGER NOT NULL, pool_id INTEGER NOT NULL, api_key_id INTEGER NOT NULL, actual_weight_nano_usd INTEGER NOT NULL, multiplier_ppm INTEGER NOT NULL, amount_cents INTEGER NOT NULL, generated_at_ms INTEGER NOT NULL, final INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE adjustments (id INTEGER PRIMARY KEY AUTOINCREMENT, cycle_id INTEGER NOT NULL, telegram_user_id INTEGER NOT NULL, amount_cents INTEGER NOT NULL, reason TEXT NOT NULL, operator_user_id INTEGER, created_at_ms INTEGER NOT NULL);
		CREATE TABLE manual_usage_adjustments (id INTEGER PRIMARY KEY AUTOINCREMENT, cycle_id INTEGER NOT NULL, pool_id INTEGER NOT NULL, group_id INTEGER, telegram_user_id INTEGER NOT NULL, amount_nano_usd INTEGER NOT NULL, reason TEXT NOT NULL, operator_user_id INTEGER, created_at_ms INTEGER NOT NULL, updated_at_ms INTEGER);
		CREATE TABLE raw_usage_events (id INTEGER PRIMARY KEY AUTOINCREMENT, source_id INTEGER NOT NULL, source_event_id INTEGER NOT NULL, occurred_at_ms INTEGER NOT NULL, api_key_hash TEXT, auth_index TEXT, provider TEXT, account_snapshot TEXT, model TEXT, service_tier TEXT, failed INTEGER NOT NULL DEFAULT 0, input_tokens INTEGER NOT NULL DEFAULT 0, output_tokens INTEGER NOT NULL DEFAULT 0, reasoning_tokens INTEGER NOT NULL DEFAULT 0, cached_tokens INTEGER NOT NULL DEFAULT 0, cache_read_tokens INTEGER NOT NULL DEFAULT 0, cache_creation_tokens INTEGER NOT NULL DEFAULT 0, total_tokens INTEGER NOT NULL DEFAULT 0);
		CREATE TABLE rated_events (id INTEGER PRIMARY KEY AUTOINCREMENT, raw_event_id INTEGER NOT NULL, pricing_version_id INTEGER NOT NULL, telegram_user_id INTEGER, pool_id INTEGER, service_tier TEXT NOT NULL DEFAULT 'default', long_context_applied INTEGER NOT NULL DEFAULT 0, priced INTEGER NOT NULL DEFAULT 1, rated_weight_nano_usd INTEGER NOT NULL DEFAULT 0);
	`)
	if err != nil {
		t.Fatalf("create v1 schema: %v", err)
	}

	nowMs := time.Date(2026, 11, 15, 10, 15, 0, 0, time.UTC).UnixMilli()
	cStart := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	cEnd := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC).UnixMilli()
	tiers := `[{"left":0,"right":300,"multiplier":1},{"left":300,"right":null,"multiplier":0.8}]`

	stmts := []struct {
		q    string
		args []any
	}{
		{`INSERT INTO cpamp_sources (id, name, schema_fingerprint, created_at_ms) VALUES (1, 'cpamp-local', 'fp', ?)`, []any{nowMs}},
		{`INSERT INTO sync_checkpoints (source_id, last_event_id, backlog) VALUES (1, 2, 0)`, nil},
		{`INSERT INTO telegram_users (telegram_user_id, username, first_name, is_admin, registered_at_ms, last_seen_at_ms) VALUES (101, 'u1', 'User1', 0, ?, ?)`, []any{nowMs, nowMs}},
		{`INSERT INTO api_keys (id, cpamp_hash, login_fingerprint, masked_value, status, current_owner_id, present_in_cpa, created_at_ms) VALUES (1, 'h101', 'f101', 'sk...1', 'active', 101, 1, ?)`, []any{nowMs}},
		{`INSERT INTO key_ownership_periods (id, api_key_id, telegram_user_id, valid_from_ms, source, created_at_ms) VALUES (1, 1, 101, ?, 'tg', ?)`, []any{cStart, nowMs}},
		{`INSERT INTO pricing_versions (id, name, status, source, created_at_ms, activated_at_ms) VALUES (1, 'v1', 'active', 'test', ?, ?)`, []any{nowMs, nowMs}},
		{`INSERT INTO model_price_rules (pricing_version_id, model, input_nano_per_token, output_nano_per_token) VALUES (1, 'gpt-5', 2000, 10000)`, nil},
		{`INSERT INTO resource_pools (id, name, active, created_at_ms) VALUES (1, 'default-cpa', 1, ?)`, []any{nowMs}},
		{`INSERT INTO pool_assignment_rules (id, pool_id, priority, active) VALUES (1, 1, 1000, 1)`, nil},
		{`INSERT INTO gradient_rules (id, name, tiers_json, active, created_at_ms, updated_at_ms) VALUES (1, 'default-gradient', ?, 1, ?, ?)`, []any{tiers, nowMs, nowMs}},
		{`INSERT INTO upstream_account_groups (id, name, is_default, gradient_rule_id, created_at_ms, updated_at_ms) VALUES (1, 'default', 1, 1, ?, ?)`, []any{nowMs, nowMs}},
		{`INSERT INTO billing_cycles (id, name, start_at_ms, end_at_ms, timezone, status, pricing_version_id, gradient_rule_id, tiers_json, created_at_ms) VALUES (1, 'cycle-m1', ?, ?, 'Asia/Shanghai', 'preview', 1, 1, ?, ?)`, []any{cStart, cEnd, tiers, nowMs}},
		{`INSERT INTO cycle_pool_costs (cycle_id, pool_id, fixed_cost_cents) VALUES (1, 1, 5000)`, nil},
		{`INSERT INTO raw_usage_events (id, source_id, source_event_id, occurred_at_ms, api_key_hash, auth_index, provider, account_snapshot, model, service_tier, failed, total_tokens) VALUES (1, 1, 1, ?, 'h101', 'auth1', 'codex', 'a1', 'gpt-5', 'default', 0, 1000)`, []any{nowMs}},
		{`INSERT INTO raw_usage_events (id, source_id, source_event_id, occurred_at_ms, api_key_hash, auth_index, provider, account_snapshot, model, service_tier, failed, total_tokens) VALUES (2, 1, 2, ?, 'h101', 'auth1', 'codex', 'a1', 'gpt-5', 'default', 0, 2000)`, []any{nowMs + 5_000}},
		{`INSERT INTO rated_events (raw_event_id, pricing_version_id, telegram_user_id, pool_id, service_tier, long_context_applied, priced, rated_weight_nano_usd) VALUES (1, 1, 101, 1, 'default', 0, 1, 1000000000)`, nil},
		{`INSERT INTO rated_events (raw_event_id, pricing_version_id, telegram_user_id, pool_id, service_tier, long_context_applied, priced, rated_weight_nano_usd) VALUES (2, 1, 101, 1, 'default', 0, 1, 2000000000)`, nil},
	}
	for i, st := range stmts {
		if _, err := oldDB.Exec(st.q, st.args...); err != nil {
			t.Fatalf("seed stmt %d failed: %v", i, err)
		}
	}
	_ = oldDB.Close()

	rep, err := migrate.MigrateV1(oldPath, newPath)
	if err != nil {
		t.Fatalf("MigrateV1 failed: %v", err)
	}
	if rep.RawEventsOld != 2 || rep.RollupReqNew != 2 || rep.RollupRows != 1 {
		t.Fatalf("unexpected migration counts: %+v", rep)
	}

	loc, _ := time.LoadLocation("Asia/Shanghai")
	settings := &config.Settings{
		DatabasePath:  newPath,
		Timezone:      "Asia/Shanghai",
		Location:      loc,
		APIKeyPrefix:  "sk-cpa-",
		KeyPepper:     "p",
		SessionSecret: "s",
		AdminToken:    "a",
	}
	ver, err := migrate.VerifyMigration(oldPath, newPath, settings)
	if err != nil {
		t.Fatalf("VerifyMigration failed: %v", err)
	}
	if !ver.OK {
		t.Fatalf("expected verification OK, got: %+v", ver)
	}
}
