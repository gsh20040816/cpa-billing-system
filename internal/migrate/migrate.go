package migrate

import (
	"fmt"
	"os"
	"sort"

	"github.com/gsh20040816/cpa-billing-system/internal/config"
	"github.com/gsh20040816/cpa-billing-system/internal/db"
	"github.com/gsh20040816/cpa-billing-system/internal/service"
)

type MigrationReport struct {
	TablesCopied map[string]int `json:"tables_copied"`
	RollupRows   int            `json:"rollup_rows"`
	RawEventsOld int64          `json:"raw_events_old"`
	RollupReqNew int64          `json:"rollup_requests_new"`
}

func MigrateV1(oldPath, newPath string) (*MigrationReport, error) {
	if _, err := os.Stat(oldPath); err != nil {
		return nil, fmt.Errorf("old database not found: %w", err)
	}
	if _, err := os.Stat(newPath); err == nil {
		return nil, fmt.Errorf("target database already exists: %s (remove or pick a fresh path)", newPath)
	}

	oldDB, err := db.OpenReadOnlySQLite(oldPath)
	if err != nil {
		return nil, fmt.Errorf("open old db: %w", err)
	}
	defer oldDB.Close()

	newDB, err := db.OpenBillingDB(newPath)
	if err != nil {
		return nil, fmt.Errorf("create new db: %w", err)
	}
	defer newDB.Close()

	if err := db.InitSchema(newDB); err != nil {
		return nil, err
	}

	report := &MigrationReport{TablesCopied: make(map[string]int)}
	tx, err := newDB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()

	copyTable := func(name string, cols []string) error {
		colList := ""
		placeholders := ""
		for i, c := range cols {
			if i > 0 {
				colList += ", "
				placeholders += ", "
			}
			colList += c
			placeholders += "?"
		}
		rows, err := oldDB.Query(fmt.Sprintf(`SELECT %s FROM %s`, colList, name))
		if err != nil {
			return fmt.Errorf("select %s: %w", name, err)
		}
		defer rows.Close()
		stmt, err := tx.Prepare(fmt.Sprintf(`INSERT INTO %s (%s) VALUES (%s)`, name, colList, placeholders))
		if err != nil {
			return fmt.Errorf("prepare %s: %w", name, err)
		}
		defer stmt.Close()

		vals := make([]any, len(cols))
		ptrs := make([]any, len(cols))
		for i := range vals {
			ptrs[i] = &vals[i]
		}
		cnt := 0
		for rows.Next() {
			if err := rows.Scan(ptrs...); err != nil {
				return fmt.Errorf("scan %s: %w", name, err)
			}
			if _, err := stmt.Exec(vals...); err != nil {
				return fmt.Errorf("insert %s: %w", name, err)
			}
			cnt++
		}
		if err := rows.Err(); err != nil {
			return err
		}
		report.TablesCopied[name] = cnt
		return nil
	}

	steps := []struct {
		name string
		cols []string
	}{
		{"cpamp_sources", []string{"id", "name", "schema_fingerprint", "created_at_ms"}},
		{"sync_checkpoints", []string{"source_id", "last_event_id", "last_event_at_ms", "last_success_at_ms", "backlog", "last_error"}},
		{"telegram_users", []string{"telegram_user_id", "username", "first_name", "last_name", "is_admin", "manual_allowed", "registered_at_ms", "last_seen_at_ms"}},
		{"group_memberships", []string{"telegram_user_id", "group_chat_id", "status", "legal", "updated_at_ms"}},
		{"allowed_chats", []string{"chat_id", "note", "updated_at_ms"}},
		{"api_keys", []string{"id", "cpamp_hash", "login_fingerprint", "masked_value", "display_name", "status", "current_owner_id", "billing_multiplier_ppm", "present_in_cpa", "last_seen_in_cpa_at_ms", "created_at_ms", "revoked_at_ms"}},
		{"key_ownership_periods", []string{"id", "api_key_id", "telegram_user_id", "valid_from_ms", "valid_to_ms", "source", "reason", "operator_user_id", "created_at_ms"}},
		{"web_sessions", []string{"session_hash", "telegram_user_id", "api_key_id", "csrf_token", "created_at_ms", "expires_at_ms", "revoked_at_ms"}},
		{"admin_web_sessions", []string{"session_hash", "credential_fingerprint", "csrf_token", "created_at_ms", "expires_at_ms", "revoked_at_ms"}},
		{"pricing_versions", []string{"id", "name", "status", "source", "created_at_ms", "activated_at_ms"}},
		{"model_price_rules", []string{
			"pricing_version_id", "model", "input_nano_per_token", "output_nano_per_token",
			"cache_read_nano_per_token", "cache_creation_nano_per_token",
			"priority_input_nano_per_token", "priority_output_nano_per_token",
			"priority_cache_read_nano_per_token", "priority_cache_creation_nano_per_token",
			"flex_input_nano_per_token", "flex_output_nano_per_token",
			"flex_cache_read_nano_per_token", "flex_cache_creation_nano_per_token",
			"long_threshold_tokens", "long_input_multiplier_ppm", "long_output_multiplier_ppm",
			"context_tiers_json", "input_configured", "output_configured",
			"cache_read_configured", "cache_creation_configured", "raw_json",
		}},
		{"resource_pools", []string{"id", "name", "active", "created_at_ms"}},
		{"pool_assignment_rules", []string{"id", "pool_id", "priority", "auth_index_pattern", "model_pattern", "active"}},
		{"gradient_rules", []string{"id", "name", "description", "tiers_json", "active", "created_at_ms", "updated_at_ms"}},
		{"upstream_account_groups", []string{"id", "name", "is_default", "gradient_rule_id", "created_at_ms", "updated_at_ms"}},
		{"upstream_account_configs", []string{"account_id", "group_id", "subscription_mode", "period_start_at_ms", "period_end_at_ms", "recurring_unit", "recurring_interval", "period_cost_cents", "rate_ppm", "updated_at_ms"}},
		{"billing_cycles", []string{"id", "name", "start_at_ms", "end_at_ms", "timezone", "status", "pricing_version_id", "gradient_rule_id", "tiers_json", "data_quality_waiver", "created_at_ms", "closed_at_ms", "closed_by"}},
		{"cycle_pool_costs", []string{"cycle_id", "pool_id", "fixed_cost_cents"}},
		{"cycle_upstream_costs", []string{"cycle_id", "account_id", "auth_index", "account_name", "auth_type", "fixed_cost_cents", "rate_ppm", "request_count", "token_count", "actual_weight_nano_usd", "amount_cents", "group_id", "group_name", "subscription_mode", "period_start_at_ms", "period_end_at_ms", "recurring_unit", "recurring_interval", "period_cost_cents"}},
		{"cycle_groups", []string{"cycle_id", "group_id", "group_name", "gradient_rule_id", "tiers_json", "is_default", "fixed_cost_cents", "dynamic_cost_cents", "metered_amount_cents", "residual_cost_cents", "member_amount_cents", "surplus_cents", "unallocated_cents"}},
		{"statements", []string{"id", "cycle_id", "telegram_user_id", "actual_weight_nano_usd", "billed_weight_nano_usd", "amount_cents", "adjustment_cents", "generated_at_ms", "final"}},
		{"statement_lines", []string{"id", "statement_id", "pool_id", "group_id", "actual_weight_nano_usd", "billed_weight_nano_usd", "amount_cents", "api_key_count"}},
		{"metered_key_charges", []string{"id", "cycle_id", "pool_id", "api_key_id", "actual_weight_nano_usd", "multiplier_ppm", "amount_cents", "generated_at_ms", "final"}},
		{"adjustments", []string{"id", "cycle_id", "telegram_user_id", "amount_cents", "reason", "operator_user_id", "created_at_ms"}},
		{"manual_usage_adjustments", []string{"id", "cycle_id", "pool_id", "group_id", "telegram_user_id", "amount_nano_usd", "reason", "operator_user_id", "created_at_ms", "updated_at_ms"}},
	}

	for _, st := range steps {
		if err := copyTable(st.name, st.cols); err != nil {
			return nil, err
		}
	}

	var activeVerID int64
	if err := oldDB.QueryRow(`SELECT id FROM pricing_versions WHERE status = 'active' ORDER BY id DESC LIMIT 1`).Scan(&activeVerID); err != nil {
		return nil, fmt.Errorf("find active pricing version: %w", err)
	}
	_ = oldDB.QueryRow(`SELECT COUNT(*) FROM raw_usage_events`).Scan(&report.RawEventsOld)

	rollupRows, err := oldDB.Query(`
		SELECT
			(e.occurred_at_ms / 3600000) * 3600000 AS hour_ms,
			coalesce(
				(SELECT bc.pricing_version_id FROM billing_cycles bc
				 WHERE bc.start_at_ms <= e.occurred_at_ms AND bc.end_at_ms > e.occurred_at_ms
				 ORDER BY bc.start_at_ms DESC, bc.id DESC LIMIT 1),
				?
			) AS vid,
			coalesce(e.api_key_hash, ''),
			coalesce(r.telegram_user_id, 0),
			coalesce(r.pool_id, 0),
			coalesce(e.auth_index, ''),
			coalesce(e.provider, ''),
			coalesce(e.account_snapshot, ''),
			coalesce(e.model, ''),
			coalesce(r.service_tier, 'default'),
			coalesce(r.long_context_applied, 0),
			CASE WHEN r.id IS NOT NULL THEN 1 ELSE 0 END AS priced,
			CASE WHEN e.failed != 0 THEN 1 ELSE 0 END AS failed,
			COUNT(*),
			SUM(e.input_tokens),
			SUM(e.output_tokens),
			SUM(e.reasoning_tokens),
			SUM(e.cached_tokens),
			SUM(e.cache_read_tokens),
			SUM(e.cache_creation_tokens),
			SUM(e.total_tokens),
			SUM(coalesce(r.rated_weight_nano_usd, 0)),
			MIN(e.occurred_at_ms),
			MAX(e.occurred_at_ms)
		FROM raw_usage_events e
		LEFT JOIN rated_events r ON r.raw_event_id = e.id
			AND r.pricing_version_id = coalesce(
				(SELECT bc.pricing_version_id FROM billing_cycles bc
				 WHERE bc.start_at_ms <= e.occurred_at_ms AND bc.end_at_ms > e.occurred_at_ms
				 ORDER BY bc.start_at_ms DESC, bc.id DESC LIMIT 1),
				?
			)
		GROUP BY 1,2,3,4,5,6,7,8,9,10,11,12,13`, activeVerID, activeVerID)
	if err != nil {
		return nil, fmt.Errorf("aggregate raw_usage_events: %w", err)
	}
	defer rollupRows.Close()

	insStmt, err := tx.Prepare(`
		INSERT INTO usage_rollups_hourly (
			hour_ms, pricing_version_id, api_key_hash, telegram_user_id, pool_id,
			auth_index, provider, account_snapshot, model, service_tier,
			long_context, priced, failed,
			request_count, input_tokens, output_tokens, reasoning_tokens,
			cached_tokens, cache_read_tokens, cache_creation_tokens, total_tokens,
			cost_nano_usd, first_occurred_at_ms, last_occurred_at_ms
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return nil, err
	}
	defer insStmt.Close()

	for rollupRows.Next() {
		var hMs, vid, uid, pid, lc, priced, failed, req, inT, outT, reasT, cachedT, crT, ccT, totT, cost, fMs, lMs int64
		var kh, ai, prov, acct, mod, tier string
		if err := rollupRows.Scan(
			&hMs, &vid, &kh, &uid, &pid, &ai, &prov, &acct, &mod, &tier,
			&lc, &priced, &failed, &req, &inT, &outT, &reasT, &cachedT, &crT, &ccT, &totT, &cost, &fMs, &lMs,
		); err != nil {
			return nil, fmt.Errorf("scan rollup: %w", err)
		}
		if _, err := insStmt.Exec(
			hMs, vid, kh, uid, pid, ai, prov, acct, mod, tier,
			lc, priced, failed, req, inT, outT, reasT, cachedT, crT, ccT, totT, cost, fMs, lMs,
		); err != nil {
			return nil, fmt.Errorf("insert rollup: %w", err)
		}
		report.RollupRows++
		report.RollupReqNew += req
	}
	if err := rollupRows.Err(); err != nil {
		return nil, err
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return report, nil
}

type CycleVerifyResult struct {
	CycleName string `json:"cycle_name"`
	Status    string `json:"status"`
	UsersOK   int    `json:"users_checked"`
	Diffs     []string `json:"diffs,omitempty"`
}

type VerificationReport struct {
	OK            bool                `json:"ok"`
	GlobalOldReq  int64               `json:"global_old_requests"`
	GlobalNewReq  int64               `json:"global_new_requests"`
	GlobalOldTok  int64               `json:"global_old_tokens"`
	GlobalNewTok  int64               `json:"global_new_tokens"`
	GlobalOldCost int64               `json:"global_old_cost_nano_usd"`
	GlobalNewCost int64               `json:"global_new_cost_nano_usd"`
	CheckpointOld int64               `json:"checkpoint_old_event_id"`
	CheckpointNew int64               `json:"checkpoint_new_event_id"`
	Cycles        []CycleVerifyResult `json:"cycles"`
	Errors        []string            `json:"errors,omitempty"`
}

func VerifyMigration(oldPath, newPath string, settings *config.Settings) (*VerificationReport, error) {
	oldDB, err := db.OpenReadOnlySQLite(oldPath)
	if err != nil {
		return nil, err
	}
	defer oldDB.Close()

	newDB, err := db.OpenReadOnlySQLite(newPath)
	if err != nil {
		return nil, err
	}
	defer newDB.Close()

	rep := &VerificationReport{OK: true}
	fail := func(msg string) {
		rep.OK = false
		rep.Errors = append(rep.Errors, msg)
	}

	// 1. Checkpoints & entity counts
	_ = oldDB.QueryRow(`SELECT coalesce(max(last_event_id),0) FROM sync_checkpoints`).Scan(&rep.CheckpointOld)
	_ = newDB.QueryRow(`SELECT coalesce(max(last_event_id),0) FROM sync_checkpoints`).Scan(&rep.CheckpointNew)
	if rep.CheckpointOld != rep.CheckpointNew {
		fail(fmt.Sprintf("sync_checkpoints mismatch: old=%d new=%d", rep.CheckpointOld, rep.CheckpointNew))
	}

	for _, tbl := range []string{"telegram_users", "api_keys", "key_ownership_periods", "billing_cycles", "statements", "statement_lines", "metered_key_charges", "manual_usage_adjustments", "adjustments"} {
		var c1, c2 int64
		_ = oldDB.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&c1)
		_ = newDB.QueryRow(`SELECT COUNT(*) FROM ` + tbl).Scan(&c2)
		if c1 != c2 {
			fail(fmt.Sprintf("table %s row count mismatch: old=%d new=%d", tbl, c1, c2))
		}
	}

	// 2. Global totals (requests, tokens, cost_nano_usd)
	var activeVerID int64
	_ = oldDB.QueryRow(`SELECT id FROM pricing_versions WHERE status = 'active' ORDER BY id DESC LIMIT 1`).Scan(&activeVerID)
	err = oldDB.QueryRow(`
		SELECT COUNT(*), coalesce(SUM(e.total_tokens), 0), coalesce(SUM(r.rated_weight_nano_usd), 0)
		FROM raw_usage_events e
		LEFT JOIN rated_events r ON r.raw_event_id = e.id
			AND r.pricing_version_id = coalesce(
				(SELECT bc.pricing_version_id FROM billing_cycles bc
				 WHERE bc.start_at_ms <= e.occurred_at_ms AND bc.end_at_ms > e.occurred_at_ms
				 ORDER BY bc.start_at_ms DESC, bc.id DESC LIMIT 1),
				?
			)`, activeVerID).Scan(&rep.GlobalOldReq, &rep.GlobalOldTok, &rep.GlobalOldCost)
	if err != nil {
		return nil, fmt.Errorf("old global query: %w", err)
	}
	err = newDB.QueryRow(`SELECT coalesce(SUM(request_count),0), coalesce(SUM(total_tokens),0), coalesce(SUM(cost_nano_usd),0) FROM usage_rollups_hourly`).
		Scan(&rep.GlobalNewReq, &rep.GlobalNewTok, &rep.GlobalNewCost)
	if err != nil {
		return nil, fmt.Errorf("new global query: %w", err)
	}
	if rep.GlobalOldReq != rep.GlobalNewReq || rep.GlobalOldTok != rep.GlobalNewTok || rep.GlobalOldCost != rep.GlobalNewCost {
		fail(fmt.Sprintf("global totals mismatch: old=(req=%d tok=%d cost=%d) new=(req=%d tok=%d cost=%d)",
			rep.GlobalOldReq, rep.GlobalOldTok, rep.GlobalOldCost, rep.GlobalNewReq, rep.GlobalNewTok, rep.GlobalNewCost))
	}

	// 3. Per-cycle verification using Go service Dashboard on newDB vs old statements / old raw+rated
	svc := service.New(settings, newDB)
	cRows, err := oldDB.Query(`SELECT id, name, status, start_at_ms, end_at_ms, pricing_version_id FROM billing_cycles ORDER BY id`)
	if err != nil {
		return nil, err
	}
	type cy struct {
		id, start, end, pv int64
		name, status       string
	}
	var cycles []cy
	for cRows.Next() {
		var item cy
		if cRows.Scan(&item.id, &item.name, &item.status, &item.start, &item.end, &item.pv) == nil {
			cycles = append(cycles, item)
		}
	}
	cRows.Close()

	for _, c := range cycles {
		cv := CycleVerifyResult{CycleName: c.name, Status: c.status}
		dash, err := svc.Dashboard(c.name, false)
		if err != nil {
			fail(fmt.Sprintf("new dashboard(%s) failed: %v", c.name, err))
			cv.Diffs = append(cv.Diffs, err.Error())
			rep.Cycles = append(rep.Cycles, cv)
			continue
		}

		// Map new dashboard rows by telegram_user_id
		newByUser := make(map[int64][2]int64) // [actual_nano, amount_cents]
		for _, r := range dash["rows"].([]map[string]any) {
			if uidAny := r["telegram_user_id"]; uidAny != nil {
				uid := uidAny.(int64)
				newByUser[uid] = [2]int64{r["actual_nano"].(int64), r["amount_cents"].(int64)}
			}
		}

		// Compare against old statements table
		stRows, err := oldDB.Query(`SELECT telegram_user_id, actual_weight_nano_usd, amount_cents FROM statements WHERE cycle_id = ?`, c.id)
		if err != nil {
			return nil, err
		}
		oldSt := make(map[int64][2]int64)
		for stRows.Next() {
			var uid, act, amt int64
			if stRows.Scan(&uid, &act, &amt) == nil {
				oldSt[uid] = [2]int64{act, amt}
			}
		}
		stRows.Close()

		// Also compare raw per-user actual nano directly from old raw_usage_events + rated_events + manual_usage_adjustments
		rawUserActual := make(map[int64]int64)
		ruRows, err := oldDB.Query(`
			SELECT r.telegram_user_id, coalesce(SUM(r.rated_weight_nano_usd), 0)
			FROM rated_events r
			WHERE r.pricing_version_id = ? AND r.occurred_at_ms >= ? AND r.occurred_at_ms < ? AND r.telegram_user_id IS NOT NULL
			GROUP BY r.telegram_user_id`, c.pv, c.start, c.end)
		if err == nil {
			for ruRows.Next() {
				var uid, act int64
				if ruRows.Scan(&uid, &act) == nil {
					rawUserActual[uid] += act
				}
			}
			ruRows.Close()
		}
		muRows, err := oldDB.Query(`SELECT telegram_user_id, coalesce(SUM(amount_nano_usd),0) FROM manual_usage_adjustments WHERE cycle_id = ? GROUP BY telegram_user_id`, c.id)
		if err == nil {
			for muRows.Next() {
				var uid, act int64
				if muRows.Scan(&uid, &act) == nil {
					rawUserActual[uid] += act
				}
			}
			muRows.Close()
		}

		uidSet := make(map[int64]bool)
		for uid := range oldSt {
			uidSet[uid] = true
		}
		for uid := range rawUserActual {
			uidSet[uid] = true
		}
		var uids []int64
		for uid := range uidSet {
			uids = append(uids, uid)
		}
		sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })

		for _, uid := range uids {
			cv.UsersOK++
			nw := newByUser[uid]
			if rawAct, hasRaw := rawUserActual[uid]; hasRaw || nw[0] != 0 {
				if nw[0] != rawAct {
					d := fmt.Sprintf("cycle %s user %d actual_nano mismatch: old_raw=%d new=%d", c.name, uid, rawAct, nw[0])
					cv.Diffs = append(cv.Diffs, d)
					fail(d)
				}
			}
			if st, hasSt := oldSt[uid]; hasSt {
				if c.status == "closed" && (nw[0] != st[0] || nw[1] != st[1]) {
					d := fmt.Sprintf("closed cycle %s user %d statement mismatch: old=(%d,%d) new=(%d,%d)", c.name, uid, st[0], st[1], nw[0], nw[1])
					cv.Diffs = append(cv.Diffs, d)
					fail(d)
				}
				// For open/preview cycles: if oldSt was generated before newer events arrived, rawUserActual vs nw[0] checks exact rollup;
				// if no new events arrived since preview, amount_cents also matches!
				if c.status != "closed" && st[0] == nw[0] && st[1] != nw[1] {
					d := fmt.Sprintf("open cycle %s user %d amount mismatch with same actual: old_amt=%d new_amt=%d", c.name, uid, st[1], nw[1])
					cv.Diffs = append(cv.Diffs, d)
					fail(d)
				}
			}
		}
		rep.Cycles = append(rep.Cycles, cv)
	}

	return rep, nil
}
