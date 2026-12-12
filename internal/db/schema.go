package db

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

func NowMs() int64 {
	return time.Now().UnixMilli()
}

func OpenBillingDB(path string) (*sql.DB, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return nil, err
	}
	dsn := fmt.Sprintf("file:%s?_pragma=journal_mode(WAL)&_pragma=foreign_keys(ON)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(15000)&_pragma=temp_store(FILE)", path)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	// WAL allows concurrent readers alongside a single writer; >1 conn avoids self-deadlock if nested reads happen.
	conn.SetMaxOpenConns(4)
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

func OpenReadOnlySQLite(path string) (*sql.DB, error) {
	dsn := fmt.Sprintf("file:%s?mode=ro&_pragma=query_only(ON)&_pragma=busy_timeout(15000)&_pragma=cache_size(-8192)&_pragma=temp_store(MEMORY)", path)
	conn, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	conn.SetMaxOpenConns(4)
	if err := conn.Ping(); err != nil {
		conn.Close()
		return nil, err
	}
	return conn, nil
}

const SchemaSQL = `
CREATE TABLE IF NOT EXISTS cpamp_sources (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	schema_fingerprint TEXT NOT NULL,
	created_at_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS sync_checkpoints (
	source_id INTEGER PRIMARY KEY REFERENCES cpamp_sources(id),
	last_event_id INTEGER NOT NULL DEFAULT 0,
	last_event_at_ms INTEGER,
	last_success_at_ms INTEGER,
	backlog INTEGER NOT NULL DEFAULT 0,
	last_error TEXT
);

CREATE TABLE IF NOT EXISTS telegram_users (
	telegram_user_id INTEGER PRIMARY KEY,
	username TEXT,
	first_name TEXT,
	last_name TEXT,
	is_admin INTEGER NOT NULL DEFAULT 0,
	manual_allowed INTEGER NOT NULL DEFAULT 0,
	registered_at_ms INTEGER,
	last_seen_at_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS group_memberships (
	telegram_user_id INTEGER NOT NULL REFERENCES telegram_users(telegram_user_id),
	group_chat_id INTEGER NOT NULL,
	status TEXT NOT NULL,
	legal INTEGER NOT NULL,
	updated_at_ms INTEGER NOT NULL,
	PRIMARY KEY (telegram_user_id, group_chat_id)
);

CREATE TABLE IF NOT EXISTS allowed_chats (
	chat_id INTEGER PRIMARY KEY,
	note TEXT,
	updated_at_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS api_keys (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	cpamp_hash TEXT NOT NULL UNIQUE,
	login_fingerprint TEXT UNIQUE,
	masked_value TEXT NOT NULL,
	display_name TEXT,
	status TEXT NOT NULL,
	current_owner_id INTEGER REFERENCES telegram_users(telegram_user_id),
	billing_multiplier_ppm INTEGER,
	present_in_cpa INTEGER NOT NULL DEFAULT 0,
	last_seen_in_cpa_at_ms INTEGER,
	created_at_ms INTEGER NOT NULL,
	revoked_at_ms INTEGER
);
CREATE INDEX IF NOT EXISTS idx_api_keys_owner_status ON api_keys (current_owner_id, status);

CREATE TABLE IF NOT EXISTS key_ownership_periods (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	api_key_id INTEGER NOT NULL REFERENCES api_keys(id),
	telegram_user_id INTEGER NOT NULL REFERENCES telegram_users(telegram_user_id),
	valid_from_ms INTEGER NOT NULL,
	valid_to_ms INTEGER,
	source TEXT NOT NULL,
	reason TEXT,
	operator_user_id INTEGER,
	created_at_ms INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS idx_ownership_key_period ON key_ownership_periods (api_key_id, valid_from_ms, valid_to_ms);

CREATE TABLE IF NOT EXISTS web_sessions (
	session_hash TEXT PRIMARY KEY,
	telegram_user_id INTEGER REFERENCES telegram_users(telegram_user_id),
	api_key_id INTEGER NOT NULL REFERENCES api_keys(id),
	csrf_token TEXT NOT NULL,
	created_at_ms INTEGER NOT NULL,
	expires_at_ms INTEGER NOT NULL,
	revoked_at_ms INTEGER
);

CREATE TABLE IF NOT EXISTS admin_web_sessions (
	session_hash TEXT PRIMARY KEY,
	credential_fingerprint TEXT NOT NULL,
	csrf_token TEXT NOT NULL,
	created_at_ms INTEGER NOT NULL,
	expires_at_ms INTEGER NOT NULL,
	revoked_at_ms INTEGER
);

CREATE TABLE IF NOT EXISTS pricing_versions (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	status TEXT NOT NULL,
	source TEXT NOT NULL,
	created_at_ms INTEGER NOT NULL,
	activated_at_ms INTEGER
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_pricing_versions_single_active ON pricing_versions (status) WHERE status = 'active';

CREATE TABLE IF NOT EXISTS model_price_rules (
	pricing_version_id INTEGER NOT NULL REFERENCES pricing_versions(id),
	model TEXT NOT NULL,
	input_nano_per_token INTEGER NOT NULL,
	output_nano_per_token INTEGER NOT NULL,
	cache_read_nano_per_token INTEGER NOT NULL,
	cache_creation_nano_per_token INTEGER NOT NULL,
	priority_input_nano_per_token INTEGER,
	priority_output_nano_per_token INTEGER,
	priority_cache_read_nano_per_token INTEGER,
	priority_cache_creation_nano_per_token INTEGER,
	flex_input_nano_per_token INTEGER,
	flex_output_nano_per_token INTEGER,
	flex_cache_read_nano_per_token INTEGER,
	flex_cache_creation_nano_per_token INTEGER,
	long_threshold_tokens INTEGER,
	long_input_multiplier_ppm INTEGER NOT NULL DEFAULT 1000000,
	long_output_multiplier_ppm INTEGER NOT NULL DEFAULT 1000000,
	context_tiers_json TEXT,
	input_configured INTEGER NOT NULL DEFAULT 1,
	output_configured INTEGER NOT NULL DEFAULT 1,
	cache_read_configured INTEGER NOT NULL DEFAULT 0,
	cache_creation_configured INTEGER NOT NULL DEFAULT 0,
	raw_json TEXT,
	PRIMARY KEY (pricing_version_id, model)
);

CREATE TABLE IF NOT EXISTS model_multipliers (
	model TEXT PRIMARY KEY,
	multiplier_ppm INTEGER NOT NULL DEFAULT 1000000,
	updated_at_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS resource_pools (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	active INTEGER NOT NULL DEFAULT 1,
	created_at_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS pool_assignment_rules (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	pool_id INTEGER NOT NULL REFERENCES resource_pools(id),
	priority INTEGER NOT NULL,
	auth_index_pattern TEXT,
	model_pattern TEXT,
	active INTEGER NOT NULL DEFAULT 1
);

CREATE TABLE IF NOT EXISTS gradient_rules (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	description TEXT,
	tiers_json TEXT NOT NULL,
	active INTEGER NOT NULL DEFAULT 1,
	created_at_ms INTEGER NOT NULL,
	updated_at_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS upstream_account_groups (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	is_default INTEGER NOT NULL DEFAULT 0,
	gradient_rule_id INTEGER NOT NULL REFERENCES gradient_rules(id),
	created_at_ms INTEGER NOT NULL,
	updated_at_ms INTEGER NOT NULL
);
CREATE UNIQUE INDEX IF NOT EXISTS uq_upstream_account_groups_single_default ON upstream_account_groups (is_default) WHERE is_default = 1;

CREATE TABLE IF NOT EXISTS upstream_account_configs (
	account_id TEXT PRIMARY KEY,
	group_id INTEGER NOT NULL REFERENCES upstream_account_groups(id),
	subscription_mode TEXT,
	period_start_at_ms INTEGER,
	period_end_at_ms INTEGER,
	recurring_unit TEXT,
	recurring_interval INTEGER,
	period_cost_cents INTEGER,
	rate_ppm INTEGER,
	updated_at_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS billing_cycles (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	name TEXT NOT NULL UNIQUE,
	start_at_ms INTEGER NOT NULL,
	end_at_ms INTEGER NOT NULL,
	timezone TEXT NOT NULL,
	status TEXT NOT NULL,
	pricing_version_id INTEGER NOT NULL REFERENCES pricing_versions(id),
	gradient_rule_id INTEGER NOT NULL REFERENCES gradient_rules(id),
	tiers_json TEXT NOT NULL,
	data_quality_waiver TEXT,
	created_at_ms INTEGER NOT NULL,
	closed_at_ms INTEGER,
	closed_by INTEGER
);

CREATE TABLE IF NOT EXISTS cycle_pool_costs (
	cycle_id INTEGER NOT NULL REFERENCES billing_cycles(id),
	pool_id INTEGER NOT NULL REFERENCES resource_pools(id),
	fixed_cost_cents INTEGER NOT NULL,
	PRIMARY KEY (cycle_id, pool_id)
);

CREATE TABLE IF NOT EXISTS cycle_upstream_costs (
	cycle_id INTEGER NOT NULL REFERENCES billing_cycles(id),
	account_id TEXT NOT NULL,
	auth_index TEXT NOT NULL,
	account_name TEXT NOT NULL,
	auth_type TEXT NOT NULL,
	fixed_cost_cents INTEGER,
	rate_ppm INTEGER,
	request_count INTEGER,
	token_count INTEGER,
	actual_weight_nano_usd INTEGER,
	amount_cents INTEGER,
	group_id INTEGER,
	group_name TEXT,
	subscription_mode TEXT,
	period_start_at_ms INTEGER,
	period_end_at_ms INTEGER,
	recurring_unit TEXT,
	recurring_interval INTEGER,
	period_cost_cents INTEGER,
	PRIMARY KEY (cycle_id, account_id),
	UNIQUE (cycle_id, auth_index)
);

CREATE TABLE IF NOT EXISTS cycle_groups (
	cycle_id INTEGER NOT NULL REFERENCES billing_cycles(id),
	group_id INTEGER NOT NULL,
	group_name TEXT NOT NULL,
	gradient_rule_id INTEGER NOT NULL REFERENCES gradient_rules(id),
	tiers_json TEXT NOT NULL,
	is_default INTEGER NOT NULL DEFAULT 0,
	fixed_cost_cents INTEGER NOT NULL DEFAULT 0,
	dynamic_cost_cents INTEGER NOT NULL DEFAULT 0,
	metered_amount_cents INTEGER NOT NULL DEFAULT 0,
	residual_cost_cents INTEGER NOT NULL DEFAULT 0,
	member_amount_cents INTEGER NOT NULL DEFAULT 0,
	surplus_cents INTEGER NOT NULL DEFAULT 0,
	unallocated_cents INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (cycle_id, group_id)
);

CREATE TABLE IF NOT EXISTS statements (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	cycle_id INTEGER NOT NULL REFERENCES billing_cycles(id),
	telegram_user_id INTEGER NOT NULL REFERENCES telegram_users(telegram_user_id),
	actual_weight_nano_usd INTEGER NOT NULL,
	billed_weight_nano_usd INTEGER NOT NULL,
	amount_cents INTEGER NOT NULL,
	adjustment_cents INTEGER NOT NULL,
	generated_at_ms INTEGER NOT NULL,
	final INTEGER NOT NULL DEFAULT 0,
	UNIQUE (cycle_id, telegram_user_id)
);

CREATE TABLE IF NOT EXISTS statement_lines (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	statement_id INTEGER NOT NULL REFERENCES statements(id),
	pool_id INTEGER NOT NULL REFERENCES resource_pools(id),
	group_id INTEGER,
	actual_weight_nano_usd INTEGER NOT NULL,
	billed_weight_nano_usd INTEGER NOT NULL,
	amount_cents INTEGER NOT NULL,
	api_key_count INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS metered_key_charges (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	cycle_id INTEGER NOT NULL REFERENCES billing_cycles(id),
	pool_id INTEGER NOT NULL REFERENCES resource_pools(id),
	api_key_id INTEGER NOT NULL REFERENCES api_keys(id),
	actual_weight_nano_usd INTEGER NOT NULL,
	multiplier_ppm INTEGER NOT NULL,
	amount_cents INTEGER NOT NULL,
	generated_at_ms INTEGER NOT NULL,
	final INTEGER NOT NULL DEFAULT 0,
	UNIQUE (cycle_id, pool_id, api_key_id)
);

CREATE TABLE IF NOT EXISTS adjustments (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	cycle_id INTEGER NOT NULL REFERENCES billing_cycles(id),
	telegram_user_id INTEGER NOT NULL REFERENCES telegram_users(telegram_user_id),
	amount_cents INTEGER NOT NULL,
	reason TEXT NOT NULL,
	operator_user_id INTEGER,
	created_at_ms INTEGER NOT NULL
);

CREATE TABLE IF NOT EXISTS manual_usage_adjustments (
	id INTEGER PRIMARY KEY AUTOINCREMENT,
	cycle_id INTEGER NOT NULL REFERENCES billing_cycles(id),
	pool_id INTEGER NOT NULL REFERENCES resource_pools(id),
	group_id INTEGER REFERENCES upstream_account_groups(id),
	telegram_user_id INTEGER NOT NULL REFERENCES telegram_users(telegram_user_id),
	amount_nano_usd INTEGER NOT NULL CHECK (amount_nano_usd != 0),
	reason TEXT NOT NULL,
	operator_user_id INTEGER,
	created_at_ms INTEGER NOT NULL,
	updated_at_ms INTEGER
);
CREATE INDEX IF NOT EXISTS idx_manual_usage_cycle_group_pool_user ON manual_usage_adjustments (cycle_id, group_id, pool_id, telegram_user_id);

-- Pre-aggregated hourly usage rollups replacing raw_usage_events + rated_events (2.4GB -> ~2MB).
-- Empty string / -1 sentinels keep NULL-free composite primary keys clean for SQLite ON CONFLICT upsert.
CREATE TABLE IF NOT EXISTS usage_rollups_hourly (
	hour_ms INTEGER NOT NULL,
	pricing_version_id INTEGER NOT NULL,
	api_key_hash TEXT NOT NULL DEFAULT '',
	telegram_user_id INTEGER NOT NULL DEFAULT 0, -- 0 means unowned
	pool_id INTEGER NOT NULL DEFAULT 0,          -- 0 means unassigned
	auth_index TEXT NOT NULL DEFAULT '',
	provider TEXT NOT NULL DEFAULT '',
	account_snapshot TEXT NOT NULL DEFAULT '',
	model TEXT NOT NULL DEFAULT '',
	service_tier TEXT NOT NULL DEFAULT 'default',
	long_context INTEGER NOT NULL DEFAULT 0,
	priced INTEGER NOT NULL DEFAULT 1,
	failed INTEGER NOT NULL DEFAULT 0,
	request_count INTEGER NOT NULL DEFAULT 0,
	input_tokens INTEGER NOT NULL DEFAULT 0,
	output_tokens INTEGER NOT NULL DEFAULT 0,
	reasoning_tokens INTEGER NOT NULL DEFAULT 0,
	cached_tokens INTEGER NOT NULL DEFAULT 0,
	cache_read_tokens INTEGER NOT NULL DEFAULT 0,
	cache_creation_tokens INTEGER NOT NULL DEFAULT 0,
	total_tokens INTEGER NOT NULL DEFAULT 0,
	cost_nano_usd INTEGER NOT NULL DEFAULT 0,
	first_occurred_at_ms INTEGER NOT NULL DEFAULT 0,
	last_occurred_at_ms INTEGER NOT NULL DEFAULT 0,
	PRIMARY KEY (
		hour_ms, pricing_version_id, api_key_hash, telegram_user_id,
		pool_id, auth_index, provider, account_snapshot, model,
		service_tier, long_context, priced, failed
	)
);
CREATE INDEX IF NOT EXISTS idx_rollups_hour ON usage_rollups_hourly (hour_ms);
CREATE INDEX IF NOT EXISTS idx_rollups_version_hour ON usage_rollups_hourly (pricing_version_id, hour_ms);
CREATE INDEX IF NOT EXISTS idx_rollups_auth ON usage_rollups_hourly (auth_index, hour_ms);
CREATE INDEX IF NOT EXISTS idx_rollups_user_hour ON usage_rollups_hourly (telegram_user_id, hour_ms);
`

const TriggersSQL = `
CREATE TRIGGER IF NOT EXISTS trg_billing_cycles_closed_update BEFORE UPDATE ON billing_cycles WHEN OLD.status = 'closed' BEGIN SELECT RAISE(ABORT, 'integrity: closed billing cycle is frozen'); END;
CREATE TRIGGER IF NOT EXISTS trg_billing_cycles_closed_delete BEFORE DELETE ON billing_cycles WHEN OLD.status = 'closed' BEGIN SELECT RAISE(ABORT, 'integrity: closed billing cycle is frozen'); END;
CREATE TRIGGER IF NOT EXISTS trg_pricing_versions_retired BEFORE UPDATE OF status ON pricing_versions WHEN OLD.status = 'retired' AND NEW.status <> 'retired' BEGIN SELECT RAISE(ABORT, 'integrity: retired pricing version cannot be reactivated'); END;
CREATE TRIGGER IF NOT EXISTS trg_statements_final_update BEFORE UPDATE ON statements WHEN OLD.final = 1 BEGIN SELECT RAISE(ABORT, 'integrity: final statement is frozen'); END;
CREATE TRIGGER IF NOT EXISTS trg_statements_final_delete BEFORE DELETE ON statements WHEN OLD.final = 1 BEGIN SELECT RAISE(ABORT, 'integrity: final statement is frozen'); END;
CREATE TRIGGER IF NOT EXISTS trg_metered_key_charges_final_update BEFORE UPDATE ON metered_key_charges WHEN OLD.final = 1 BEGIN SELECT RAISE(ABORT, 'integrity: final statement is frozen'); END;
CREATE TRIGGER IF NOT EXISTS trg_metered_key_charges_final_delete BEFORE DELETE ON metered_key_charges WHEN OLD.final = 1 BEGIN SELECT RAISE(ABORT, 'integrity: final statement is frozen'); END;
CREATE TRIGGER IF NOT EXISTS trg_key_ownership_no_overlap BEFORE INSERT ON key_ownership_periods WHEN EXISTS (
	SELECT 1 FROM key_ownership_periods p
	WHERE p.api_key_id = NEW.api_key_id
	  AND (p.valid_to_ms IS NULL OR p.valid_to_ms > NEW.valid_from_ms)
	  AND (NEW.valid_to_ms IS NULL OR NEW.valid_to_ms > p.valid_from_ms)
) BEGIN SELECT RAISE(ABORT, 'integrity: key ownership periods overlap'); END;
`

func InitSchema(conn *sql.DB) error {
	if _, err := conn.Exec(SchemaSQL); err != nil {
		return fmt.Errorf("create schema: %w", err)
	}
	if _, err := conn.Exec(TriggersSQL); err != nil {
		return fmt.Errorf("create triggers: %w", err)
	}
	return nil
}

func BootstrapDefaults(conn *sql.DB, sourceName string, adminUserIDs map[int64]bool, defaultTiersJSON string) error {
	now := NowMs()
	tx, err := conn.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var sourceID int64
	err = tx.QueryRow(`SELECT id FROM cpamp_sources WHERE name = ?`, sourceName).Scan(&sourceID)
	if err == sql.ErrNoRows {
		res, err := tx.Exec(`INSERT INTO cpamp_sources (name, schema_fingerprint, created_at_ms) VALUES (?, '', ?)`, sourceName, now)
		if err != nil {
			return err
		}
		sourceID, _ = res.LastInsertId()
	} else if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT OR IGNORE INTO sync_checkpoints (source_id, last_event_id, backlog) VALUES (?, 0, 0)`, sourceID); err != nil {
		return err
	}

	var poolID int64
	err = tx.QueryRow(`SELECT id FROM resource_pools WHERE name = 'default-cpa'`).Scan(&poolID)
	if err == sql.ErrNoRows {
		res, err := tx.Exec(`INSERT INTO resource_pools (name, active, created_at_ms) VALUES ('default-cpa', 1, ?)`, now)
		if err != nil {
			return err
		}
		poolID, _ = res.LastInsertId()
		if _, err := tx.Exec(`INSERT INTO pool_assignment_rules (pool_id, priority, active) VALUES (?, 1000, 1)`, poolID); err != nil {
			return err
		}
	} else if err != nil {
		return err
	}

	var gradID int64
	err = tx.QueryRow(`SELECT id FROM gradient_rules WHERE active = 1 ORDER BY id LIMIT 1`).Scan(&gradID)
	if err == sql.ErrNoRows {
		if strings.TrimSpace(defaultTiersJSON) == "" {
			raw, _ := json.Marshal([]map[string]any{
				{"left": 0, "right": 300, "multiplier": 1},
				{"left": 300, "right": 800, "multiplier": 0.9},
				{"left": 800, "right": 1400, "multiplier": 0.8},
				{"left": 1400, "right": 2000, "multiplier": 0.7},
				{"left": 2000, "right": nil, "multiplier": 0.6},
			})
			defaultTiersJSON = string(raw)
		}
		res, err := tx.Exec(`INSERT INTO gradient_rules (name, description, tiers_json, active, created_at_ms, updated_at_ms) VALUES ('default-gradient', '默认梯度计费规则', ?, 1, ?, ?)`, defaultTiersJSON, now, now)
		if err != nil {
			return err
		}
		gradID, _ = res.LastInsertId()
	} else if err != nil {
		return err
	}

	var defaultGroupCount int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM upstream_account_groups WHERE is_default = 1`).Scan(&defaultGroupCount); err != nil {
		return err
	}
	if defaultGroupCount == 0 {
		var existingID int64
		err = tx.QueryRow(`SELECT id FROM upstream_account_groups WHERE name = 'default'`).Scan(&existingID)
		if err == sql.ErrNoRows {
			if _, err := tx.Exec(`INSERT INTO upstream_account_groups (name, is_default, gradient_rule_id, created_at_ms, updated_at_ms) VALUES ('default', 1, ?, ?, ?)`, gradID, now, now); err != nil {
				return err
			}
		} else if err == nil {
			if _, err := tx.Exec(`UPDATE upstream_account_groups SET is_default = 1, updated_at_ms = ? WHERE id = ?`, now, existingID); err != nil {
				return err
			}
		} else {
			return err
		}
	}

	for uid := range adminUserIDs {
		var exists int
		err := tx.QueryRow(`SELECT 1 FROM telegram_users WHERE telegram_user_id = ?`, uid).Scan(&exists)
		if err == sql.ErrNoRows {
			if _, err := tx.Exec(`INSERT INTO telegram_users (telegram_user_id, is_admin, manual_allowed, last_seen_at_ms) VALUES (?, 1, 0, ?)`, uid, now); err != nil {
				return err
			}
		} else if err == nil {
			if _, err := tx.Exec(`UPDATE telegram_users SET is_admin = 1 WHERE telegram_user_id = ?`, uid); err != nil {
				return err
			}
		} else {
			return err
		}
	}

	return tx.Commit()
}
