package service

import (
	"database/sql"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/db"
	"github.com/gsh20040816/cpa-billing-system/internal/domain"
)

type cycleUsageRow struct {
	AuthIndex  string
	PoolID     int64
	UserID     int64 // 0 = unowned
	KeyHash    string
	Requests   int64
	Tokens     int64
	ActualNano int64
}

type CycleEstimate struct {
	UserLines     map[int64][]userLineItem
	MeteredKeys   []map[string]any
	UpstreamCosts []map[string]any
	PoolTotals    []map[string]any
	GroupTotals   []map[string]any
	Adjustments   map[int64]int64
	GeneratedAtMs int64
	BillingModel  string
}

type userLineItem struct {
	GroupID    *int64
	PoolID     int64
	ActualNano int64
	BilledNano int64
	AmountCent int64
}

func (s *Service) cycleUnpricedCount(c *cycleRow) (int64, error) {
	var count int64
	err := s.DB.QueryRow(`
		SELECT coalesce(sum(request_count), 0)
		FROM usage_rollups_hourly
		WHERE pricing_version_id = ? AND hour_ms >= ? AND hour_ms < ? AND priced = 0`,
		c.PricingVersionID, c.StartAtMs, c.EndAtMs).Scan(&count)
	return count, err
}

func (s *Service) cycleUnassignedCount(c *cycleRow) (int64, error) {
	var count int64
	err := s.DB.QueryRow(`
		SELECT coalesce(sum(request_count), 0)
		FROM usage_rollups_hourly
		WHERE pricing_version_id = ? AND hour_ms >= ? AND hour_ms < ? AND pool_id = 0`,
		c.PricingVersionID, c.StartAtMs, c.EndAtMs).Scan(&count)
	return count, err
}

func (s *Service) cycleUsageRows(c *cycleRow) ([]cycleUsageRow, error) {
	rows, err := s.DB.Query(`
		SELECT auth_index, pool_id, telegram_user_id,
		       CASE WHEN telegram_user_id = 0 THEN api_key_hash ELSE '' END AS unowned_hash,
		       sum(request_count), sum(total_tokens), sum(cost_nano_usd)
		FROM usage_rollups_hourly
		WHERE pricing_version_id = ? AND hour_ms >= ? AND hour_ms < ? AND priced = 1
		GROUP BY auth_index, pool_id, telegram_user_id, unowned_hash`,
		c.PricingVersionID, c.StartAtMs, c.EndAtMs)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cycleUsageRow
	for rows.Next() {
		var r cycleUsageRow
		if err := rows.Scan(&r.AuthIndex, &r.PoolID, &r.UserID, &r.KeyHash, &r.Requests, &r.Tokens, &r.ActualNano); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type upstreamCostRow struct {
	AccountID         string
	AuthIndex         string
	AccountName       string
	AuthType          string
	FixedCostCents    *int64
	RatePPM           *int64
	RequestCount      *int64
	TokenCount        *int64
	ActualWeightNano  *int64
	AmountCents       *int64
	GroupID           *int64
	GroupName         string
	SubscriptionMode  string
	PeriodStartAtMs   *int64
	PeriodEndAtMs     *int64
	RecurringUnit     string
	RecurringInterval int
	PeriodCostCents   *int64
}

func (s *Service) loadCycleUpstreamCosts(cycleID int64) ([]upstreamCostRow, error) {
	rows, err := s.DB.Query(`
		SELECT account_id, auth_index, account_name, auth_type, fixed_cost_cents, rate_ppm,
		       request_count, token_count, actual_weight_nano_usd, amount_cents,
		       group_id, coalesce(group_name,''), coalesce(subscription_mode,''),
		       period_start_at_ms, period_end_at_ms, coalesce(recurring_unit,''),
		       coalesce(recurring_interval, 0), period_cost_cents
		FROM cycle_upstream_costs WHERE cycle_id = ? ORDER BY account_name`, cycleID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []upstreamCostRow
	for rows.Next() {
		var r upstreamCostRow
		var fc, rp, rc, tc, aw, ac, gid, ps, pe, pc sql.NullInt64
		if err := rows.Scan(
			&r.AccountID, &r.AuthIndex, &r.AccountName, &r.AuthType, &fc, &rp,
			&rc, &tc, &aw, &ac, &gid, &r.GroupName, &r.SubscriptionMode,
			&ps, &pe, &r.RecurringUnit, &r.RecurringInterval, &pc,
		); err != nil {
			return nil, err
		}
		if fc.Valid {
			v := fc.Int64
			r.FixedCostCents = &v
		}
		if rp.Valid {
			v := rp.Int64
			r.RatePPM = &v
		}
		if rc.Valid {
			v := rc.Int64
			r.RequestCount = &v
		}
		if tc.Valid {
			v := tc.Int64
			r.TokenCount = &v
		}
		if aw.Valid {
			v := aw.Int64
			r.ActualWeightNano = &v
		}
		if ac.Valid {
			v := ac.Int64
			r.AmountCents = &v
		}
		if gid.Valid {
			v := gid.Int64
			r.GroupID = &v
		}
		if ps.Valid {
			v := ps.Int64
			r.PeriodStartAtMs = &v
		}
		if pe.Valid {
			v := pe.Int64
			r.PeriodEndAtMs = &v
		}
		if pc.Valid {
			v := pc.Int64
			r.PeriodCostCents = &v
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

type cycleGroupRow struct {
	CycleID          int64
	GroupID          int64
	GroupName        string
	GradientRuleID   int64
	TiersJSON        string
	IsDefault        bool
	FixedCostCents   int64
	DynamicCostCents int64
	MeteredCents     int64
	ResidualCents    int64
	MemberCents      int64
	SurplusCents     int64
	UnallocatedCents int64
}

func (s *Service) cycleGroupSnapshots(c *cycleRow) ([]cycleGroupRow, error) {
	rows, err := s.DB.Query(`
		SELECT cycle_id, group_id, group_name, gradient_rule_id, tiers_json, is_default,
		       fixed_cost_cents, dynamic_cost_cents, metered_amount_cents, residual_cost_cents,
		       member_amount_cents, surplus_cents, unallocated_cents
		FROM cycle_groups WHERE cycle_id = ? ORDER BY group_id`, c.ID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []cycleGroupRow
	for rows.Next() {
		var g cycleGroupRow
		var isDef int
		if err := rows.Scan(
			&g.CycleID, &g.GroupID, &g.GroupName, &g.GradientRuleID, &g.TiersJSON, &isDef,
			&g.FixedCostCents, &g.DynamicCostCents, &g.MeteredCents, &g.ResidualCents,
			&g.MemberCents, &g.SurplusCents, &g.UnallocatedCents,
		); err != nil {
			return nil, err
		}
		g.IsDefault = isDef != 0
		out = append(out, g)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(out) > 0 {
		return out, nil
	}
	var defID int64
	var defName string
	if err := s.DB.QueryRow(`SELECT id, name FROM upstream_account_groups WHERE is_default = 1 ORDER BY id LIMIT 1`).Scan(&defID, &defName); err != nil {
		return nil, err
	}
	return []cycleGroupRow{{
		CycleID: c.ID, GroupID: defID, GroupName: defName,
		GradientRuleID: c.GradientRuleID, TiersJSON: c.TiersJSON, IsDefault: true,
	}}, nil
}

func (s *Service) oauthCycleAmount(r upstreamCostRow, c *cycleRow) (int64, error) {
	if (r.SubscriptionMode == "one_time" || r.SubscriptionMode == "recurring") && r.PeriodCostCents != nil && r.PeriodStartAtMs != nil {
		tz := c.Timezone
		if tz == "" {
			tz = s.Settings.Timezone
		}
		loc, err := time.LoadLocation(tz)
		if err != nil {
			loc = s.Settings.Location
		}
		amount, err := domain.ProrateSubscriptionCost(
			r.SubscriptionMode, *r.PeriodCostCents, *r.PeriodStartAtMs, r.PeriodEndAtMs,
			r.RecurringUnit, r.RecurringInterval, c.StartAtMs, c.EndAtMs, loc,
		)
		if err != nil {
			return 0, errBilling(fmt.Sprintf("上游账号 %s 的订阅周期无效：%v", r.AccountName, err))
		}
		return amount, nil
	}
	if r.FixedCostCents != nil {
		return *r.FixedCostCents, nil
	}
	return 0, nil
}

func (s *Service) loadPoolsMap() (map[int64]string, error) {
	rows, err := s.DB.Query(`SELECT id, name FROM resource_pools`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]string)
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

type apiKeyMeta struct {
	ID                   int64
	CPAMPHash            string
	MaskedValue          string
	DisplayName          string
	BillingMultiplierPPM *int64
}

func (s *Service) loadAPIKeysByHash() (map[string]apiKeyMeta, error) {
	rows, err := s.DB.Query(`SELECT id, cpamp_hash, masked_value, coalesce(display_name,''), billing_multiplier_ppm FROM api_keys`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]apiKeyMeta)
	for rows.Next() {
		var m apiKeyMeta
		var mult sql.NullInt64
		if err := rows.Scan(&m.ID, &m.CPAMPHash, &m.MaskedValue, &m.DisplayName, &mult); err != nil {
			return nil, err
		}
		if mult.Valid {
			v := mult.Int64
			m.BillingMultiplierPPM = &v
		}
		out[m.CPAMPHash] = m
	}
	return out, rows.Err()
}

func (s *Service) buildCycleEstimate(c *cycleRow, strict bool, usageRows []cycleUsageRow) (*CycleEstimate, error) {
	var err error
	if usageRows == nil {
		usageRows, err = s.cycleUsageRows(c)
		if err != nil {
			return nil, err
		}
	}
	pools, err := s.loadPoolsMap()
	if err != nil {
		return nil, err
	}
	keysByHash, err := s.loadAPIKeysByHash()
	if err != nil {
		return nil, err
	}

	type unownedAgg struct{ Requests, Tokens, Actual int64 }
	unownedUsage := make(map[string]*unownedAgg) // key: "poolID|keyHash"
	for _, r := range usageRows {
		if r.UserID == 0 && r.PoolID > 0 && r.KeyHash != "" {
			k := fmt.Sprintf("%d|%s", r.PoolID, r.KeyHash)
			a, ok := unownedUsage[k]
			if !ok {
				a = &unownedAgg{}
				unownedUsage[k] = a
			}
			a.Requests += r.Requests
			a.Tokens += r.Tokens
			a.Actual += r.ActualNano
		}
	}

	meteredByPool := make(map[int64][]map[string]any)
	var meteredKeys []map[string]any

	// Deterministic sort
	var unownedKeys []string
	for k := range unownedUsage {
		unownedKeys = append(unownedKeys, k)
	}
	sort.Strings(unownedKeys)
	for _, uk := range unownedKeys {
		var poolID int64
		var keyHash string
		fmt.Sscanf(uk, "%d|", &poolID)
		idx := strings.IndexByte(uk, '|')
		keyHash = uk[idx+1:]
		km, ok := keysByHash[keyHash]
		if !ok || km.BillingMultiplierPPM == nil {
			continue
		}
		agg := unownedUsage[uk]
		amt := domain.MeteredAmountCents(agg.Actual, *km.BillingMultiplierPPM)
		var dispName *string
		if km.DisplayName != "" {
			v := km.DisplayName
			dispName = &v
		}
		item := map[string]any{
			"pool_id":         poolID,
			"pool":            pools[poolID],
			"key_id":          km.ID,
			"masked":          km.MaskedValue,
			"name":            dispName,
			"requests":        agg.Requests,
			"tokens":          agg.Tokens,
			"actual_nano_usd": agg.Actual,
			"multiplier_ppm":  *km.BillingMultiplierPPM,
			"amount_cents":    amt,
		}
		meteredByPool[poolID] = append(meteredByPool[poolID], item)
		meteredKeys = append(meteredKeys, item)
	}
	sort.Slice(meteredKeys, func(i, j int) bool {
		ai := meteredKeys[i]["amount_cents"].(int64)
		aj := meteredKeys[j]["amount_cents"].(int64)
		if ai != aj {
			return ai > aj
		}
		return meteredKeys[i]["actual_nano_usd"].(int64) > meteredKeys[j]["actual_nano_usd"].(int64)
	})

	adjustments := make(map[int64]int64)
	adjRows, err := s.DB.Query(`SELECT telegram_user_id, amount_cents FROM adjustments WHERE cycle_id = ?`, c.ID)
	if err != nil {
		return nil, err
	}
	for adjRows.Next() {
		var uid, amt int64
		if err := adjRows.Scan(&uid, &amt); err != nil {
			adjRows.Close()
			return nil, err
		}
		adjustments[uid] += amt
	}
	adjRows.Close()

	upstreamRows, err := s.loadCycleUpstreamCosts(c.ID)
	if err != nil {
		return nil, err
	}

	if len(upstreamRows) > 0 {
		return s.buildGroupedUpstreamEstimate(c, strict, usageRows, pools, upstreamRows, keysByHash, meteredKeys, meteredByPool, adjustments)
	}

	// Legacy pool-fixed model
	poolUsers := make(map[int64]map[int64]int64)
	for _, r := range usageRows {
		if r.UserID > 0 && r.PoolID > 0 {
			if poolUsers[r.PoolID] == nil {
				poolUsers[r.PoolID] = make(map[int64]int64)
			}
			poolUsers[r.PoolID][r.UserID] += r.ActualNano
		}
	}
	mRows, err := s.DB.Query(`SELECT pool_id, telegram_user_id, sum(amount_nano_usd) FROM manual_usage_adjustments WHERE cycle_id = ? GROUP BY pool_id, telegram_user_id`, c.ID)
	if err != nil {
		return nil, err
	}
	for mRows.Next() {
		var pid, uid, mw int64
		if err := mRows.Scan(&pid, &uid, &mw); err != nil {
			mRows.Close()
			return nil, err
		}
		if mw < 0 {
			mRows.Close()
			return nil, errBilling("手动原始用量余额不能为负数")
		}
		if poolUsers[pid] == nil {
			poolUsers[pid] = make(map[int64]int64)
		}
		poolUsers[pid][uid] += mw
	}
	mRows.Close()

	costs := make(map[int64]int64)
	cRows, err := s.DB.Query(`SELECT pool_id, fixed_cost_cents FROM cycle_pool_costs WHERE cycle_id = ?`, c.ID)
	if err != nil {
		return nil, err
	}
	for cRows.Next() {
		var pid, fc int64
		if err := cRows.Scan(&pid, &fc); err != nil {
			cRows.Close()
			return nil, err
		}
		costs[pid] = fc
	}
	cRows.Close()

	_, tiers, err := domain.CanonicalTiersFromJSON(c.TiersJSON)
	if err != nil {
		return nil, err
	}

	poolIDSet := make(map[int64]bool)
	for pid := range costs {
		poolIDSet[pid] = true
	}
	for pid := range poolUsers {
		poolIDSet[pid] = true
	}
	for pid := range meteredByPool {
		poolIDSet[pid] = true
	}
	var poolIDs []int64
	for pid := range poolIDSet {
		poolIDs = append(poolIDs, pid)
	}
	sort.Slice(poolIDs, func(i, j int) bool { return poolIDs[i] < poolIDs[j] })

	userLines := make(map[int64][]userLineItem)
	var poolTotals []map[string]any
	for _, pid := range poolIDs {
		totalCost := costs[pid]
		var metered int64
		for _, item := range meteredByPool[pid] {
			metered += item["amount_cents"].(int64)
		}
		residual := totalCost - metered
		if residual < 0 {
			residual = 0
		}
		users := poolUsers[pid]
		billed := make(map[int64]int64, len(users))
		hasPositive := false
		for uid, w := range users {
			bw := domain.TieredWeight(w, tiers)
			billed[uid] = bw
			if bw > 0 {
				hasPositive = true
			}
		}
		if strict && residual > 0 && !hasPositive {
			return nil, errBilling(fmt.Sprintf("pool %d has residual cost but no billable Telegram usage", pid))
		}
		allocated := domain.LargestRemainder(residual, billed)
		var memberAmt int64
		for uid, actual := range users {
			amt := allocated[uid]
			userLines[uid] = append(userLines[uid], userLineItem{
				GroupID: nil, PoolID: pid, ActualNano: actual, BilledNano: billed[uid], AmountCent: amt,
			})
			memberAmt += amt
		}
		surplus := metered - totalCost
		if surplus < 0 {
			surplus = 0
		}
		unalloc := residual - memberAmt
		if unalloc < 0 {
			unalloc = 0
		}
		poolTotals = append(poolTotals, map[string]any{
			"pool_id":              pid,
			"pool":                 pools[pid],
			"fixed_cost_cents":     totalCost,
			"dynamic_cost_cents":   int64(0),
			"metered_amount_cents": metered,
			"residual_cost_cents":  residual,
			"member_amount_cents":  memberAmt,
			"surplus_cents":        surplus,
			"unallocated_cents":    unalloc,
		})
	}
	return &CycleEstimate{
		UserLines:     userLines,
		MeteredKeys:   meteredKeys,
		UpstreamCosts: []map[string]any{},
		PoolTotals:    poolTotals,
		GroupTotals:   []map[string]any{},
		Adjustments:   adjustments,
		GeneratedAtMs: db.NowMs(),
		BillingModel:  "legacy_pool_fixed",
	}, nil
}

func (s *Service) buildGroupedUpstreamEstimate(
	c *cycleRow,
	strict bool,
	usageRows []cycleUsageRow,
	pools map[int64]string,
	upstreamRows []upstreamCostRow,
	keysByHash map[string]apiKeyMeta,
	meteredKeys []map[string]any,
	meteredByPool map[int64][]map[string]any,
	adjustments map[int64]int64,
) (*CycleEstimate, error) {
	type poolStats struct{ Requests, Tokens, ActualNano int64 }
	usageByAuth := make(map[string]map[int64]*poolStats)
	userUsageByAuth := make(map[string]map[int64]map[int64]int64) // auth -> user -> pool -> actualNano

	for _, r := range usageRows {
		if r.AuthIndex == "" || r.PoolID == 0 {
			continue
		}
		if usageByAuth[r.AuthIndex] == nil {
			usageByAuth[r.AuthIndex] = make(map[int64]*poolStats)
		}
		ps, ok := usageByAuth[r.AuthIndex][r.PoolID]
		if !ok {
			ps = &poolStats{}
			usageByAuth[r.AuthIndex][r.PoolID] = ps
		}
		ps.Requests += r.Requests
		ps.Tokens += r.Tokens
		ps.ActualNano += r.ActualNano
		if r.UserID > 0 {
			if userUsageByAuth[r.AuthIndex] == nil {
				userUsageByAuth[r.AuthIndex] = make(map[int64]map[int64]int64)
			}
			if userUsageByAuth[r.AuthIndex][r.UserID] == nil {
				userUsageByAuth[r.AuthIndex][r.UserID] = make(map[int64]int64)
			}
			userUsageByAuth[r.AuthIndex][r.UserID][r.PoolID] += r.ActualNano
		}
	}

	groupRows, err := s.cycleGroupSnapshots(c)
	if err != nil {
		return nil, err
	}
	groupByID := make(map[int64]cycleGroupRow)
	defaultGroupID := groupRows[0].GroupID
	for _, g := range groupRows {
		groupByID[g.GroupID] = g
		if g.IsDefault {
			defaultGroupID = g.GroupID
		}
	}
	var defaultPoolID int64
	for pid, name := range pools {
		if name == "default-cpa" {
			defaultPoolID = pid
			break
		}
	}

	var upstreamCosts []map[string]any
	groupFixed := make(map[int64]int64)
	groupDynamic := make(map[int64]int64)
	groupAuth := make(map[int64]map[string]bool)
	poolFixed := make(map[int64]int64)
	poolDynamic := make(map[int64]int64)

	for _, row := range upstreamRows {
		gid := defaultGroupID
		if row.GroupID != nil {
			if _, ok := groupByID[*row.GroupID]; ok {
				gid = *row.GroupID
			}
		}
		byPool := usageByAuth[row.AuthIndex]
		var totalActual, totalReq, totalTok int64
		weights := make(map[int64]int64, len(byPool))
		for pid, st := range byPool {
			totalActual += st.ActualNano
			totalReq += st.Requests
			totalTok += st.Tokens
			weights[pid] = st.ActualNano
		}
		var amount int64
		var fixedCostVal *int64
		if row.AuthType == "oauth" {
			amount, err = s.oauthCycleAmount(row, c)
			if err != nil {
				return nil, err
			}
			hasPos := false
			for _, w := range weights {
				if w > 0 {
					hasPos = true
					break
				}
			}
			if !hasPos && defaultPoolID > 0 {
				weights = map[int64]int64{defaultPoolID: 1}
			}
			alloc := domain.LargestRemainder(amount, weights)
			groupFixed[gid] += amount
			for pid, pa := range alloc {
				poolFixed[pid] += pa
			}
			v := amount
			fixedCostVal = &v
		} else {
			var rate int64
			if row.RatePPM != nil {
				rate = *row.RatePPM
			}
			amount = domain.MeteredAmountCents(totalActual, rate)
			alloc := domain.LargestRemainder(amount, weights)
			groupDynamic[gid] += amount
			for pid, pa := range alloc {
				poolDynamic[pid] += pa
			}
		}
		if groupAuth[gid] == nil {
			groupAuth[gid] = make(map[string]bool)
		}
		groupAuth[gid][row.AuthIndex] = true

		upstreamCosts = append(upstreamCosts, map[string]any{
			"account_id":        row.AccountID,
			"account_name":      row.AccountName,
			"auth_type":         row.AuthType,
			"group_id":          gid,
			"group_name":        groupByID[gid].GroupName,
			"fixed_cost_cents":  fixedCostVal,
			"rate_ppm":          row.RatePPM,
			"requests":          totalReq,
			"tokens":            totalTok,
			"actual_nano_usd":   totalActual,
			"amount_cents":      amount,
			"subscription_mode": nullableStr(row.SubscriptionMode),
			"period_cost_cents": row.PeriodCostCents,
		})
	}
	sort.Slice(upstreamCosts, func(i, j int) bool {
		return upstreamCosts[i]["amount_cents"].(int64) > upstreamCosts[j]["amount_cents"].(int64)
	})

	authToGroup := make(map[string]int64)
	for gid, auths := range groupAuth {
		for ai := range auths {
			authToGroup[ai] = gid
		}
	}

	groupMetered := make(map[int64]int64)
	for _, r := range usageRows {
		if r.UserID != 0 || r.PoolID == 0 || r.AuthIndex == "" {
			continue
		}
		km, ok := keysByHash[r.KeyHash]
		if !ok || km.BillingMultiplierPPM == nil {
			continue
		}
		amt := domain.MeteredAmountCents(r.ActualNano, *km.BillingMultiplierPPM)
		gid, ok := authToGroup[r.AuthIndex]
		if !ok {
			gid = defaultGroupID
		}
		groupMetered[gid] += amt
	}

	manualByGroup := make(map[int64]map[int64]map[int64]int64)
	mRows, err := s.DB.Query(`
		SELECT pool_id, telegram_user_id, group_id, sum(amount_nano_usd)
		FROM manual_usage_adjustments
		WHERE cycle_id = ?
		GROUP BY pool_id, telegram_user_id, group_id`, c.ID)
	if err != nil {
		return nil, err
	}
	for mRows.Next() {
		var pid, uid, mw int64
		var gid sql.NullInt64
		if err := mRows.Scan(&pid, &uid, &gid, &mw); err != nil {
			mRows.Close()
			return nil, err
		}
		if mw < 0 {
			mRows.Close()
			return nil, errBilling("手动原始用量余额不能为负数")
		}
		targetGid := defaultGroupID
		if gid.Valid {
			targetGid = gid.Int64
		}
		if manualByGroup[targetGid] == nil {
			manualByGroup[targetGid] = make(map[int64]map[int64]int64)
		}
		if manualByGroup[targetGid][uid] == nil {
			manualByGroup[targetGid][uid] = make(map[int64]int64)
		}
		manualByGroup[targetGid][uid][pid] += mw
	}
	mRows.Close()

	involvedSet := make(map[int64]bool)
	for gid := range groupByID {
		involvedSet[gid] = true
	}
	for gid := range groupFixed {
		involvedSet[gid] = true
	}
	for gid := range groupDynamic {
		involvedSet[gid] = true
	}
	for gid := range groupMetered {
		involvedSet[gid] = true
	}
	for gid := range manualByGroup {
		involvedSet[gid] = true
	}
	var involvedIDs []int64
	for gid := range involvedSet {
		involvedIDs = append(involvedIDs, gid)
	}
	sort.Slice(involvedIDs, func(i, j int) bool { return involvedIDs[i] < involvedIDs[j] })

	userLines := make(map[int64][]userLineItem)
	var groupTotals []map[string]any
	poolMember := make(map[int64]int64)

	for _, gid := range involvedIDs {
		snap, ok := groupByID[gid]
		if !ok {
			continue
		}
		_, groupTiers, err := domain.CanonicalTiersFromJSON(snap.TiersJSON)
		if err != nil {
			return nil, err
		}
		users := make(map[int64]map[int64]int64)
		for ai := range groupAuth[gid] {
			for uid, byPool := range userUsageByAuth[ai] {
				if users[uid] == nil {
					users[uid] = make(map[int64]int64)
				}
				for pid, act := range byPool {
					users[uid][pid] += act
				}
			}
		}
		for uid, byPool := range manualByGroup[gid] {
			if users[uid] == nil {
				users[uid] = make(map[int64]int64)
			}
			for pid, act := range byPool {
				users[uid][pid] += act
			}
		}

		totals := make(map[int64]int64, len(users))
		billed := make(map[int64]int64, len(users))
		hasPos := false
		for uid, byPool := range users {
			var sumAct int64
			for _, a := range byPool {
				sumAct += a
			}
			totals[uid] = sumAct
			bw := domain.TieredWeight(sumAct, groupTiers)
			billed[uid] = bw
			if bw > 0 {
				hasPos = true
			}
		}
		fixed := groupFixed[gid]
		dynamic := groupDynamic[gid]
		metered := groupMetered[gid]
		totalCost := fixed + dynamic
		residual := totalCost - metered
		if residual < 0 {
			residual = 0
		}
		if strict && residual > 0 && !hasPos {
			return nil, errBilling(fmt.Sprintf("group %s has residual cost but no billable Telegram usage", snap.GroupName))
		}
		allocated := domain.LargestRemainder(residual, billed)
		var memberAmt int64
		for uid := range totals {
			poolWeights := users[uid]
			poolAmounts := domain.LargestRemainder(allocated[uid], poolWeights)
			poolBilled := domain.LargestRemainder(billed[uid], poolWeights)
			gCopy := gid
			for pid, pAct := range poolWeights {
				amt := poolAmounts[pid]
				userLines[uid] = append(userLines[uid], userLineItem{
					GroupID:    &gCopy,
					PoolID:     pid,
					ActualNano: pAct,
					BilledNano: poolBilled[pid],
					AmountCent: amt,
				})
				poolMember[pid] += amt
			}
			memberAmt += allocated[uid]
		}
		surplus := metered - totalCost
		if surplus < 0 {
			surplus = 0
		}
		unalloc := residual - memberAmt
		if unalloc < 0 {
			unalloc = 0
		}
		groupTotals = append(groupTotals, map[string]any{
			"group_id":             gid,
			"group":                snap.GroupName,
			"gradient_rule_id":     snap.GradientRuleID,
			"fixed_cost_cents":     fixed,
			"dynamic_cost_cents":   dynamic,
			"metered_amount_cents": metered,
			"residual_cost_cents":  residual,
			"member_amount_cents":  memberAmt,
			"surplus_cents":        surplus,
			"unallocated_cents":    unalloc,
		})
	}
	sort.Slice(groupTotals, func(i, j int) bool {
		return groupTotals[i]["group"].(string) < groupTotals[j]["group"].(string)
	})

	poolSet := make(map[int64]bool)
	for pid := range poolFixed {
		poolSet[pid] = true
	}
	for pid := range poolDynamic {
		poolSet[pid] = true
	}
	for pid := range poolMember {
		poolSet[pid] = true
	}
	for pid := range meteredByPool {
		poolSet[pid] = true
	}
	var poolIDs []int64
	for pid := range poolSet {
		poolIDs = append(poolIDs, pid)
	}
	sort.Slice(poolIDs, func(i, j int) bool { return poolIDs[i] < poolIDs[j] })

	var poolTotals []map[string]any
	for _, pid := range poolIDs {
		fixed := poolFixed[pid]
		dynamic := poolDynamic[pid]
		var metered int64
		for _, item := range meteredByPool[pid] {
			metered += item["amount_cents"].(int64)
		}
		totalCost := fixed + dynamic
		residual := totalCost - metered
		if residual < 0 {
			residual = 0
		}
		memberAmt := poolMember[pid]
		surplus := metered - totalCost
		if surplus < 0 {
			surplus = 0
		}
		unalloc := residual - memberAmt
		if unalloc < 0 {
			unalloc = 0
		}
		poolTotals = append(poolTotals, map[string]any{
			"pool_id":              pid,
			"pool":                 pools[pid],
			"fixed_cost_cents":     fixed,
			"dynamic_cost_cents":   dynamic,
			"metered_amount_cents": metered,
			"residual_cost_cents":  residual,
			"member_amount_cents":  memberAmt,
			"surplus_cents":        surplus,
			"unallocated_cents":    unalloc,
		})
	}

	return &CycleEstimate{
		UserLines:     userLines,
		MeteredKeys:   meteredKeys,
		UpstreamCosts: upstreamCosts,
		PoolTotals:    poolTotals,
		GroupTotals:   groupTotals,
		Adjustments:   adjustments,
		GeneratedAtMs: db.NowMs(),
		BillingModel:  "upstream_channels",
	}, nil
}

func (s *Service) persistCycleEstimate(c *cycleRow, est *CycleEstimate) error {
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	if _, err := tx.Exec(`DELETE FROM statement_lines WHERE statement_id IN (SELECT id FROM statements WHERE cycle_id = ?)`, c.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM statements WHERE cycle_id = ?`, c.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM metered_key_charges WHERE cycle_id = ?`, c.ID); err != nil {
		return err
	}

	upstreamByID := make(map[string]map[string]any)
	for _, item := range est.UpstreamCosts {
		upstreamByID[item["account_id"].(string)] = item
	}
	rows, err := tx.Query(`SELECT account_id, auth_type FROM cycle_upstream_costs WHERE cycle_id = ?`, c.ID)
	if err != nil {
		return err
	}
	type upTarget struct{ AccountID, AuthType string }
	var targets []upTarget
	for rows.Next() {
		var t upTarget
		if err := rows.Scan(&t.AccountID, &t.AuthType); err != nil {
			rows.Close()
			return err
		}
		targets = append(targets, t)
	}
	rows.Close()

	for _, t := range targets {
		item := upstreamByID[t.AccountID]
		if item == nil {
			_, _ = tx.Exec(`UPDATE cycle_upstream_costs SET request_count = NULL, token_count = NULL, actual_weight_nano_usd = NULL, amount_cents = NULL WHERE cycle_id = ? AND account_id = ?`, c.ID, t.AccountID)
			continue
		}
		if t.AuthType == "oauth" && item["fixed_cost_cents"] != nil {
			if fc, ok := item["fixed_cost_cents"].(*int64); ok && fc != nil {
				_, _ = tx.Exec(`UPDATE cycle_upstream_costs SET fixed_cost_cents = ? WHERE cycle_id = ? AND account_id = ?`, *fc, c.ID, t.AccountID)
			}
		}
		_, err = tx.Exec(`UPDATE cycle_upstream_costs SET request_count = ?, token_count = ?, actual_weight_nano_usd = ?, amount_cents = ? WHERE cycle_id = ? AND account_id = ?`,
			item["requests"], item["tokens"], item["actual_nano_usd"], item["amount_cents"], c.ID, t.AccountID)
		if err != nil {
			return err
		}
	}

	for _, item := range est.GroupTotals {
		_, err = tx.Exec(`
			UPDATE cycle_groups
			SET fixed_cost_cents = ?, dynamic_cost_cents = ?, metered_amount_cents = ?,
			    residual_cost_cents = ?, member_amount_cents = ?, surplus_cents = ?, unallocated_cents = ?
			WHERE cycle_id = ? AND group_id = ?`,
			item["fixed_cost_cents"], item["dynamic_cost_cents"], item["metered_amount_cents"],
			item["residual_cost_cents"], item["member_amount_cents"], item["surplus_cents"], item["unallocated_cents"],
			c.ID, item["group_id"])
		if err != nil {
			return err
		}
	}

	keyCounts := make(map[int64]int)
	kcRows, err := tx.Query(`SELECT current_owner_id, COUNT(id) FROM api_keys WHERE current_owner_id IS NOT NULL GROUP BY current_owner_id`)
	if err != nil {
		return err
	}
	for kcRows.Next() {
		var uid int64
		var cnt int
		if err := kcRows.Scan(&uid, &cnt); err != nil {
			kcRows.Close()
			return err
		}
		keyCounts[uid] = cnt
	}
	kcRows.Close()

	userSet := make(map[int64]bool)
	for uid := range est.UserLines {
		userSet[uid] = true
	}
	for uid := range est.Adjustments {
		userSet[uid] = true
	}
	for uid := range userSet {
		lines := est.UserLines[uid]
		var sumAct, sumBilled, sumAmt int64
		for _, ln := range lines {
			sumAct += ln.ActualNano
			sumBilled += ln.BilledNano
			sumAmt += ln.AmountCent
		}
		adj := est.Adjustments[uid]
		res, err := tx.Exec(`
			INSERT INTO statements (cycle_id, telegram_user_id, actual_weight_nano_usd, billed_weight_nano_usd, amount_cents, adjustment_cents, generated_at_ms, final)
			VALUES (?, ?, ?, ?, ?, ?, ?, 0)`,
			c.ID, uid, sumAct, sumBilled, sumAmt+adj, adj, est.GeneratedAtMs)
		if err != nil {
			return err
		}
		stmtID, _ := res.LastInsertId()
		kc := keyCounts[uid]
		for _, ln := range lines {
			if _, err := tx.Exec(`
				INSERT INTO statement_lines (statement_id, pool_id, group_id, actual_weight_nano_usd, billed_weight_nano_usd, amount_cents, api_key_count)
				VALUES (?, ?, ?, ?, ?, ?, ?)`,
				stmtID, ln.PoolID, ln.GroupID, ln.ActualNano, ln.BilledNano, ln.AmountCent, kc); err != nil {
				return err
			}
		}
	}

	for _, item := range est.MeteredKeys {
		if _, err := tx.Exec(`
			INSERT INTO metered_key_charges (cycle_id, pool_id, api_key_id, actual_weight_nano_usd, multiplier_ppm, amount_cents, generated_at_ms, final)
			VALUES (?, ?, ?, ?, ?, ?, ?, 0)`,
			c.ID, item["pool_id"], item["key_id"], item["actual_nano_usd"], item["multiplier_ppm"], item["amount_cents"], est.GeneratedAtMs); err != nil {
			return err
		}
	}

	return tx.Commit()
}

func (s *Service) PreviewCycle(cycleName string) error {
	c, err := s.getCycleByName(cycleName)
	if err != nil {
		return err
	}
	if c == nil {
		return errBilling("billing cycle not found")
	}
	if c.Status == "closed" {
		return nil
	}
	unpriced, err := s.cycleUnpricedCount(c)
	if err != nil {
		return err
	}
	if unpriced > 0 {
		return errBilling(fmt.Sprintf("cycle has %d unrated events", unpriced))
	}
	unassigned, err := s.cycleUnassignedCount(c)
	if err != nil {
		return err
	}
	if unassigned > 0 {
		return errBilling(fmt.Sprintf("cycle has %d unassigned events", unassigned))
	}
	est, err := s.buildCycleEstimate(c, true, nil)
	if err != nil {
		return err
	}
	if err := s.persistCycleEstimate(c, est); err != nil {
		return err
	}
	_, err = s.DB.Exec(`UPDATE billing_cycles SET status = 'preview' WHERE id = ?`, c.ID)
	return err
}

func (s *Service) CloseCycle(cycleName string, operatorID *int64, confirmWaiver bool, operatorType string) error {
	if err := s.PreviewCycle(cycleName); err != nil {
		return err
	}
	c, err := s.getCycleByName(cycleName)
	if err != nil {
		return err
	}
	if c == nil || c.Status == "closed" {
		return errBilling("cycle is missing or already closed")
	}
	if c.Waiver.Valid && strings.TrimSpace(c.Waiver.String) != "" && !confirmWaiver {
		return errBilling("data quality waiver confirmation is required")
	}
	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE billing_cycles SET status = 'closed', closed_at_ms = ?, closed_by = ? WHERE id = ?`, now, operatorID, c.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE statements SET final = 1 WHERE cycle_id = ?`, c.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE metered_key_charges SET final = 1 WHERE cycle_id = ?`, c.ID); err != nil {
		return err
	}
	_, _, _ = operatorID, operatorType, now
	return tx.Commit()
}

type cycleBillingResult struct {
	LiveUser      map[int64][3]int64
	MeteredKeys   []map[string]any
	UpstreamCosts []map[string]any
	PoolTotals    []map[string]any
	GroupTotals   []map[string]any
	GeneratedAtMs int64
	BillingModel  string
}

func (s *Service) cycleBilling(c *cycleRow, usageRows []cycleUsageRow) (*cycleBillingResult, error) {
	if c.Status != "closed" {
		est, err := s.buildCycleEstimate(c, false, usageRows)
		if err != nil {
			return nil, err
		}
		liveUser := make(map[int64][3]int64)
		for uid, lines := range est.UserLines {
			var a, b, amt int64
			for _, ln := range lines {
				a += ln.ActualNano
				b += ln.BilledNano
				amt += ln.AmountCent
			}
			liveUser[uid] = [3]int64{a, b, amt + est.Adjustments[uid]}
		}
		for uid, adj := range est.Adjustments {
			if _, ok := liveUser[uid]; !ok {
				liveUser[uid] = [3]int64{0, 0, adj}
			}
		}
		return &cycleBillingResult{
			LiveUser:      liveUser,
			MeteredKeys:   est.MeteredKeys,
			UpstreamCosts: est.UpstreamCosts,
			PoolTotals:    est.PoolTotals,
			GroupTotals:   est.GroupTotals,
			GeneratedAtMs: est.GeneratedAtMs,
			BillingModel:  est.BillingModel,
		}, nil
	}

	// Closed cycle: read frozen tables directly
	liveUser := make(map[int64][3]int64)
	var genMs int64
	sRows, err := s.DB.Query(`SELECT telegram_user_id, actual_weight_nano_usd, billed_weight_nano_usd, amount_cents, generated_at_ms FROM statements WHERE cycle_id = ?`, c.ID)
	if err != nil {
		return nil, err
	}
	for sRows.Next() {
		var uid, act, bil, amt, g int64
		if err := sRows.Scan(&uid, &act, &bil, &amt, &g); err != nil {
			sRows.Close()
			return nil, err
		}
		liveUser[uid] = [3]int64{act, bil, amt}
		if g > genMs {
			genMs = g
		}
	}
	sRows.Close()
	if genMs == 0 {
		if c.ClosedAtMs.Valid {
			genMs = c.ClosedAtMs.Int64
		} else {
			genMs = db.NowMs()
		}
	}

	pools, _ := s.loadPoolsMap()
	keysByID := make(map[int64]apiKeyMeta)
	keysByHash, _ := s.loadAPIKeysByHash()
	for _, km := range keysByHash {
		keysByID[km.ID] = km
	}

	type statPair struct{ req, tok int64 }
	meteredStats := make(map[string]statPair)
	for _, r := range usageRows {
		if r.UserID == 0 && r.PoolID > 0 && r.KeyHash != "" {
			if km, ok := keysByHash[r.KeyHash]; ok {
				k := fmt.Sprintf("%d|%d", r.PoolID, km.ID)
				p := meteredStats[k]
				p.req += r.Requests
				p.tok += r.Tokens
				meteredStats[k] = p
			}
		}
	}

	var meteredKeys []map[string]any
	meteredByPool := make(map[int64]int64)
	mcRows, err := s.DB.Query(`SELECT pool_id, api_key_id, actual_weight_nano_usd, multiplier_ppm, amount_cents FROM metered_key_charges WHERE cycle_id = ?`, c.ID)
	if err != nil {
		return nil, err
	}
	for mcRows.Next() {
		var pid, kid, act, mult, amt int64
		if err := mcRows.Scan(&pid, &kid, &act, &mult, &amt); err != nil {
			mcRows.Close()
			return nil, err
		}
		km, ok := keysByID[kid]
		masked := "key:****"
		var name *string
		if ok {
			masked = km.MaskedValue
			if km.DisplayName != "" {
				v := km.DisplayName
				name = &v
			}
		}
		st := meteredStats[fmt.Sprintf("%d|%d", pid, kid)]
		meteredKeys = append(meteredKeys, map[string]any{
			"pool_id":         pid,
			"pool":            pools[pid],
			"key_id":          kid,
			"masked":          masked,
			"name":            name,
			"requests":        st.req,
			"tokens":          st.tok,
			"actual_nano_usd": act,
			"multiplier_ppm":  mult,
			"amount_cents":    amt,
		})
		meteredByPool[pid] += amt
	}
	mcRows.Close()

	upstreamRows, err := s.loadCycleUpstreamCosts(c.ID)
	if err != nil {
		return nil, err
	}
	var upstreamCosts []map[string]any
	var fixedTotal, dynamicTotal int64
	for _, item := range upstreamRows {
		var req, tok, act, amt int64
		if item.RequestCount != nil {
			req = *item.RequestCount
		}
		if item.TokenCount != nil {
			tok = *item.TokenCount
		}
		if item.ActualWeightNano != nil {
			act = *item.ActualWeightNano
		}
		if item.AmountCents != nil {
			amt = *item.AmountCents
		}
		if item.FixedCostCents != nil {
			fixedTotal += *item.FixedCostCents
		}
		if item.AuthType == "api_key" {
			dynamicTotal += amt
		}
		upstreamCosts = append(upstreamCosts, map[string]any{
			"account_id":        item.AccountID,
			"account_name":      item.AccountName,
			"auth_type":         item.AuthType,
			"group_id":          item.GroupID,
			"group_name":        item.GroupName,
			"fixed_cost_cents":  item.FixedCostCents,
			"rate_ppm":          item.RatePPM,
			"requests":          req,
			"tokens":            tok,
			"actual_nano_usd":   act,
			"amount_cents":      amt,
			"subscription_mode": nullableStr(item.SubscriptionMode),
			"period_cost_cents": item.PeriodCostCents,
		})
	}

	memberByPool := make(map[int64]int64)
	mpRows, err := s.DB.Query(`
		SELECT l.pool_id, coalesce(sum(l.amount_cents), 0)
		FROM statement_lines l
		JOIN statements st ON st.id = l.statement_id
		WHERE st.cycle_id = ?
		GROUP BY l.pool_id`, c.ID)
	if err != nil {
		return nil, err
	}
	for mpRows.Next() {
		var pid, amt int64
		if err := mpRows.Scan(&pid, &amt); err != nil {
			mpRows.Close()
			return nil, err
		}
		memberByPool[pid] = amt
	}
	mpRows.Close()

	var poolTotals []map[string]any
	if len(upstreamRows) > 0 {
		ob := make(map[int64]int64)
		for pid, amt := range memberByPool {
			ob[pid] += amt
		}
		for pid, amt := range meteredByPool {
			ob[pid] += amt
		}
		fixedAlloc := domain.LargestRemainder(fixedTotal, ob)
		dynAlloc := domain.LargestRemainder(dynamicTotal, ob)
		var pids []int64
		for pid := range ob {
			pids = append(pids, pid)
		}
		sort.Slice(pids, func(i, j int) bool { return pids[i] < pids[j] })
		for _, pid := range pids {
			fa, da := fixedAlloc[pid], dynAlloc[pid]
			m := meteredByPool[pid]
			sur := m - fa - da
			if sur < 0 {
				sur = 0
			}
			poolTotals = append(poolTotals, map[string]any{
				"pool_id":              pid,
				"pool":                 pools[pid],
				"fixed_cost_cents":     fa,
				"dynamic_cost_cents":   da,
				"metered_amount_cents": m,
				"residual_cost_cents":  memberByPool[pid],
				"member_amount_cents":  memberByPool[pid],
				"surplus_cents":        sur,
				"unallocated_cents":    int64(0),
			})
		}
	} else {
		cpRows, err := s.DB.Query(`SELECT pool_id, fixed_cost_cents FROM cycle_pool_costs WHERE cycle_id = ?`, c.ID)
		if err != nil {
			return nil, err
		}
		for cpRows.Next() {
			var pid, fixed int64
			if err := cpRows.Scan(&pid, &fixed); err != nil {
				cpRows.Close()
				return nil, err
			}
			m := meteredByPool[pid]
			res := fixed - m
			if res < 0 {
				res = 0
			}
			sur := m - fixed
			if sur < 0 {
				sur = 0
			}
			poolTotals = append(poolTotals, map[string]any{
				"pool_id":              pid,
				"pool":                 pools[pid],
				"fixed_cost_cents":     fixed,
				"dynamic_cost_cents":   int64(0),
				"metered_amount_cents": m,
				"residual_cost_cents":  res,
				"member_amount_cents":  memberByPool[pid],
				"surplus_cents":        sur,
				"unallocated_cents":    int64(0),
			})
		}
		cpRows.Close()
	}

	cgRows, err := s.cycleGroupSnapshots(c)
	if err != nil {
		return nil, err
	}
	var groupTotals []map[string]any
	if len(upstreamRows) > 0 {
		for _, item := range cgRows {
			groupTotals = append(groupTotals, map[string]any{
				"group_id":             item.GroupID,
				"group":                item.GroupName,
				"gradient_rule_id":     item.GradientRuleID,
				"fixed_cost_cents":     item.FixedCostCents,
				"dynamic_cost_cents":   item.DynamicCostCents,
				"metered_amount_cents": item.MeteredCents,
				"residual_cost_cents":  item.ResidualCents,
				"member_amount_cents":  item.MemberCents,
				"surplus_cents":        item.SurplusCents,
				"unallocated_cents":    item.UnallocatedCents,
			})
		}
	}

	model := "legacy_pool_fixed"
	if len(upstreamRows) > 0 {
		model = "upstream_channels"
	}
	return &cycleBillingResult{
		LiveUser:      liveUser,
		MeteredKeys:   meteredKeys,
		UpstreamCosts: upstreamCosts,
		PoolTotals:    poolTotals,
		GroupTotals:   groupTotals,
		GeneratedAtMs: genMs,
		BillingModel:  model,
	}, nil
}

func (s *Service) Dashboard(cycleName string, includeModels bool) (map[string]any, error) {
	c, err := s.displayCycle(cycleName)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cycleName) != "" && c == nil {
		return nil, errBilling("账期不存在")
	}

	cRows, err := s.DB.Query(`SELECT name, status FROM billing_cycles ORDER BY start_at_ms DESC`)
	if err != nil {
		return nil, err
	}
	cyclesList := []map[string]any{}
	for cRows.Next() {
		var name, status string
		if err := cRows.Scan(&name, &status); err != nil {
			cRows.Close()
			return nil, err
		}
		cyclesList = append(cyclesList, map[string]any{"name": name, "status": status})
	}
	cRows.Close()

	if c == nil {
		return map[string]any{
			"cycle": nil, "cycles": cyclesList, "rows": []any{}, "models": []any{},
			"metered_keys": []any{}, "upstream_costs": []any{}, "pool_totals": []any{},
			"group_totals": []any{}, "billing_model": nil,
			"totals": map[string]any{
				"requests": 0, "tokens": 0, "actual": "0.0000", "request_actual": "0.0000",
				"manual_actual": "0.0000", "billed": "0.0000", "fixed_cost": "0.00",
				"dynamic_cost": "0.00", "member_amount": "0.00", "metered_amount": "0.00",
				"amount": "0.00", "global_rate": nil,
			},
		}, nil
	}

	usageRows, err := s.cycleUsageRows(c)
	if err != nil {
		return nil, err
	}
	type userAgg struct{ Requests, Tokens, Actual int64 }
	usageByUser := make(map[int64]*userAgg)
	unownedHashes := make(map[string]bool)
	for _, r := range usageRows {
		a, ok := usageByUser[r.UserID]
		if !ok {
			a = &userAgg{}
			usageByUser[r.UserID] = a
		}
		a.Requests += r.Requests
		a.Tokens += r.Tokens
		a.Actual += r.ActualNano
		if r.UserID == 0 && r.KeyHash != "" {
			unownedHashes[r.KeyHash] = true
		}
	}

	manualUsage := make(map[int64]int64)
	muRows, err := s.DB.Query(`SELECT telegram_user_id, sum(amount_nano_usd) FROM manual_usage_adjustments WHERE cycle_id = ? GROUP BY telegram_user_id`, c.ID)
	if err != nil {
		return nil, err
	}
	for muRows.Next() {
		var uid, amt int64
		if err := muRows.Scan(&uid, &amt); err != nil {
			muRows.Close()
			return nil, err
		}
		manualUsage[uid] = amt
	}
	muRows.Close()

	billing, err := s.cycleBilling(c, usageRows)
	if err != nil {
		return nil, err
	}

	keyCounts := make(map[int64]int)
	kcRows, err := s.DB.Query(`SELECT current_owner_id, COUNT(id) FROM api_keys WHERE status = 'active' AND current_owner_id IS NOT NULL GROUP BY current_owner_id`)
	if err != nil {
		return nil, err
	}
	for kcRows.Next() {
		var uid int64
		var cnt int
		if err := kcRows.Scan(&uid, &cnt); err != nil {
			kcRows.Close()
			return nil, err
		}
		keyCounts[uid] = cnt
	}
	kcRows.Close()

	usersMap, err := s.loadUsersMap()
	if err != nil {
		return nil, err
	}
	var regUserIDs []int64
	for uid, u := range usersMap {
		if u.RegisteredAtMs != nil {
			regUserIDs = append(regUserIDs, uid)
		}
	}
	sort.Slice(regUserIDs, func(i, j int) bool { return regUserIDs[i] < regUserIDs[j] })

	rows := make([]map[string]any, 0, len(regUserIDs)+1)
	var totalReq, totalTok, totalReqAct, totalManAct, totalActualNano, memberAmtCents, memberBilledNano int64

	for _, uid := range regUserIDs {
		u := usersMap[uid]
		ua := usageByUser[uid]
		var req, tok, reqAct int64
		if ua != nil {
			req, tok, reqAct = ua.Requests, ua.Tokens, ua.Actual
		}
		manAct := manualUsage[uid]
		act := reqAct + manAct
		est := billing.LiveUser[uid] // [actual, billed, amount_cents]
		rows = append(rows, map[string]any{
			"telegram_user_id":    uid,
			"name":                u.DisplayName(),
			"requests":            req,
			"tokens":              tok,
			"actual":              domain.FormatUSDNano(act),
			"actual_nano":         act,
			"request_actual":      domain.FormatUSDNano(reqAct),
			"request_actual_nano": reqAct,
			"manual_actual":       domain.FormatUSDNano(manAct),
			"manual_actual_nano":  manAct,
			"billed":              domain.FormatUSDNano(est[1]),
			"amount":              domain.FormatCents(est[2]),
			"amount_cents":        est[2],
			"user_rate":           domain.FormatYuanPerUSD(est[2], act),
			"key_count":           keyCounts[uid],
			"unowned":             false,
		})
		totalReq += req
		totalTok += tok
		totalReqAct += reqAct
		totalManAct += manAct
		totalActualNano += act
		memberAmtCents += est[2]
	}
	for _, est := range billing.LiveUser {
		memberBilledNano += est[1]
	}

	var meteredAmtCents int64
	for _, mk := range billing.MeteredKeys {
		meteredAmtCents += mk["amount_cents"].(int64)
	}
	if ua, hasUnowned := usageByUser[0]; hasUnowned {
		rows = append(rows, map[string]any{
			"telegram_user_id":    nil,
			"name":                "未绑定 Telegram 的 API Key",
			"requests":            ua.Requests,
			"tokens":              ua.Tokens,
			"actual":              domain.FormatUSDNano(ua.Actual),
			"actual_nano":         ua.Actual,
			"request_actual":      domain.FormatUSDNano(ua.Actual),
			"request_actual_nano": ua.Actual,
			"manual_actual":       "0.0000",
			"manual_actual_nano":  int64(0),
			"billed":              "0.0000",
			"amount":              domain.FormatCents(meteredAmtCents),
			"amount_cents":        meteredAmtCents,
			"user_rate":           nil,
			"key_count":           len(unownedHashes),
			"unowned":             true,
		})
		totalReq += ua.Requests
		totalTok += ua.Tokens
		totalReqAct += ua.Actual
		totalActualNano += ua.Actual
	}
	sort.Slice(rows, func(i, j int) bool {
		ai, aj := rows[i]["actual_nano"].(int64), rows[j]["actual_nano"].(int64)
		if ai != aj {
			return ai > aj
		}
		return rows[i]["requests"].(int64) > rows[j]["requests"].(int64)
	})

	models := []map[string]any{}
	if includeModels {
		mRows, err := s.DB.Query(`
			SELECT model, sum(request_count), sum(total_tokens), sum(cost_nano_usd)
			FROM usage_rollups_hourly
			WHERE pricing_version_id = ? AND hour_ms >= ? AND hour_ms < ? AND priced = 1
			GROUP BY model
			ORDER BY sum(cost_nano_usd) DESC
			LIMIT 20`, c.PricingVersionID, c.StartAtMs, c.EndAtMs)
		if err != nil {
			return nil, err
		}
		for mRows.Next() {
			var m string
			var req, tok, cost int64
			if err := mRows.Scan(&m, &req, &tok, &cost); err != nil {
				mRows.Close()
				return nil, err
			}
			models = append(models, map[string]any{
				"model": m, "requests": req, "tokens": tok, "cost": domain.FormatUSDNano(cost),
			})
		}
		mRows.Close()
	}

	unpriced, _ := s.cycleUnpricedCount(c)
	var gradName, verName sql.NullString
	_ = s.DB.QueryRow(`SELECT name FROM gradient_rules WHERE id = ?`, c.GradientRuleID).Scan(&gradName)
	_ = s.DB.QueryRow(`SELECT name FROM pricing_versions WHERE id = ?`, c.PricingVersionID).Scan(&verName)

	formattedMetered := make([]map[string]any, 0, len(billing.MeteredKeys))
	for _, item := range billing.MeteredKeys {
		cp := make(map[string]any, len(item)+3)
		for k, v := range item {
			cp[k] = v
		}
		cp["actual"] = domain.FormatUSDNano(item["actual_nano_usd"].(int64))
		cp["multiplier"] = domain.FormatPlainDecimal(item["multiplier_ppm"].(int64), 6)
		cp["amount"] = domain.FormatCents(item["amount_cents"].(int64))
		formattedMetered = append(formattedMetered, cp)
	}

	formattedUpstream := make([]map[string]any, 0, len(billing.UpstreamCosts))
	var dynamicCents, oauthFixedCents int64
	for _, item := range billing.UpstreamCosts {
		cp := make(map[string]any, len(item)+3)
		for k, v := range item {
			cp[k] = v
		}
		cp["actual"] = domain.FormatUSDNano(item["actual_nano_usd"].(int64))
		if fc, ok := item["fixed_cost_cents"].(*int64); ok && fc != nil {
			cp["fixed_cost"] = domain.FormatCents(*fc)
			if item["auth_type"] == "oauth" {
				oauthFixedCents += *fc
			}
		} else {
			cp["fixed_cost"] = nil
		}
		if rp, ok := item["rate_ppm"].(*int64); ok && rp != nil {
			cp["rate"] = domain.FormatPlainDecimal(*rp, 6)
		} else {
			cp["rate"] = nil
		}
		amt := item["amount_cents"].(int64)
		cp["amount"] = domain.FormatCents(amt)
		if item["auth_type"] == "api_key" {
			dynamicCents += amt
		}
		formattedUpstream = append(formattedUpstream, cp)
	}

	formattedPools := make([]map[string]any, 0, len(billing.PoolTotals))
	var poolFixedCents int64
	for _, item := range billing.PoolTotals {
		cp := make(map[string]any, len(item)+5)
		for k, v := range item {
			cp[k] = v
		}
		fc := item["fixed_cost_cents"].(int64)
		poolFixedCents += fc
		cp["fixed_cost"] = domain.FormatCents(fc)
		cp["dynamic_cost"] = domain.FormatCents(item["dynamic_cost_cents"].(int64))
		cp["metered_amount"] = domain.FormatCents(item["metered_amount_cents"].(int64))
		cp["residual_cost"] = domain.FormatCents(item["residual_cost_cents"].(int64))
		cp["member_amount"] = domain.FormatCents(item["member_amount_cents"].(int64))
		formattedPools = append(formattedPools, cp)
	}

	formattedGroups := make([]map[string]any, 0, len(billing.GroupTotals))
	for _, item := range billing.GroupTotals {
		cp := make(map[string]any, len(item)+5)
		for k, v := range item {
			cp[k] = v
		}
		cp["fixed_cost"] = domain.FormatCents(item["fixed_cost_cents"].(int64))
		cp["dynamic_cost"] = domain.FormatCents(item["dynamic_cost_cents"].(int64))
		cp["metered_amount"] = domain.FormatCents(item["metered_amount_cents"].(int64))
		cp["residual_cost"] = domain.FormatCents(item["residual_cost_cents"].(int64))
		cp["member_amount"] = domain.FormatCents(item["member_amount_cents"].(int64))
		formattedGroups = append(formattedGroups, cp)
	}

	fixedCostTotal := oauthFixedCents
	if fixedCostTotal == 0 {
		fixedCostTotal = poolFixedCents
	}

	return map[string]any{
		"cycle": map[string]any{
			"name":                  c.Name,
			"status":                c.Status,
			"start":                 s.formatTimestampVal(c.StartAtMs),
			"end":                   s.formatTimestampVal(c.EndAtMs),
			"waiver":                nullableStr(c.Waiver.String),
			"gradient_rule_id":      c.GradientRuleID,
			"gradient_rule":         nullableStr(gradName.String),
			"pricing_version_id":    c.PricingVersionID,
			"pricing_version":       nullableStr(verName.String),
			"estimate_live":         c.Status != "closed",
			"estimate_complete":     unpriced == 0,
			"unpriced_events":       unpriced,
			"estimate_generated_at": s.isoTimestampVal(billing.GeneratedAtMs),
		},
		"cycles":         cyclesList,
		"rows":           rows,
		"metered_keys":   formattedMetered,
		"upstream_costs": formattedUpstream,
		"billing_model":  billing.BillingModel,
		"pool_totals":    formattedPools,
		"group_totals":   formattedGroups,
		"models":         models,
		"totals": map[string]any{
			"requests":       totalReq,
			"tokens":         totalTok,
			"actual":         domain.FormatUSDNano(totalActualNano),
			"request_actual": domain.FormatUSDNano(totalReqAct),
			"manual_actual":  domain.FormatUSDNano(totalManAct),
			"billed":         domain.FormatUSDNano(memberBilledNano),
			"member_amount":  domain.FormatCents(memberAmtCents),
			"metered_amount": domain.FormatCents(meteredAmtCents),
			"dynamic_cost":   domain.FormatCents(dynamicCents),
			"amount":         domain.FormatCents(memberAmtCents + meteredAmtCents),
			"fixed_cost":     domain.FormatCents(fixedCostTotal),
			"global_rate":    domain.FormatYuanPerUSD(memberAmtCents, memberBilledNano),
		},
	}, nil
}

func (s *Service) UserSummary(userID int64, cycleName string) (map[string]any, error) {
	users, err := s.loadUsersMap()
	if err != nil {
		return nil, err
	}
	u := users[userID]
	if u == nil || u.RegisteredAtMs == nil {
		return nil, errBilling("user not found")
	}
	c, err := s.displayCycle(cycleName)
	if err != nil {
		return nil, err
	}
	cRows, err := s.DB.Query(`SELECT name, status FROM billing_cycles ORDER BY start_at_ms DESC`)
	if err != nil {
		return nil, err
	}
	cyclesList := []map[string]any{}
	for cRows.Next() {
		var n, st string
		if err := cRows.Scan(&n, &st); err != nil {
			cRows.Close()
			return nil, err
		}
		cyclesList = append(cyclesList, map[string]any{"name": n, "status": st})
	}
	cRows.Close()

	out := map[string]any{
		"telegram_user_id": userID,
		"username":         nullableStr(u.Username),
		"first_name":       nullableStr(u.FirstName),
		"last_name":        nullableStr(u.LastName),
		"statement":        nil,
		"cycle":            nil,
		"cycles":           cyclesList,
		"summary": map[string]any{
			"requests": 0, "tokens": 0, "cost": "0.0000", "failed": 0, "success_rate": "-", "long_context": 0,
		},
		"models": []any{},
		"tiers":  []any{},
	}
	if c == nil {
		return out, nil
	}

	usageRows, err := s.cycleUsageRows(c)
	if err != nil {
		return nil, err
	}
	billing, err := s.cycleBilling(c, usageRows)
	if err != nil {
		return nil, err
	}
	var manualActual int64
	_ = s.DB.QueryRow(`SELECT coalesce(sum(amount_nano_usd), 0) FROM manual_usage_adjustments WHERE cycle_id = ? AND telegram_user_id = ?`, c.ID, userID).Scan(&manualActual)
	var reqActual int64
	for _, r := range usageRows {
		if r.UserID == userID {
			reqActual += r.ActualNano
		}
	}
	est := billing.LiveUser[userID]
	actual := reqActual + manualActual

	out["statement"] = map[string]any{
		"actual":         domain.FormatUSDNano(actual),
		"request_actual": domain.FormatUSDNano(reqActual),
		"manual_actual":  domain.FormatUSDNano(manualActual),
		"billed":         domain.FormatUSDNano(est[1]),
		"amount":         domain.FormatCents(est[2]),
		"live":           c.Status != "closed",
		"generated_at":   s.isoTimestampVal(billing.GeneratedAtMs),
	}
	out["cycle"] = map[string]any{
		"name":   c.Name,
		"status": c.Status,
		"start":  s.formatTimestampVal(c.StartAtMs),
		"end":    s.formatTimestampVal(c.EndAtMs),
	}

	mRows, err := s.DB.Query(`
		SELECT model, service_tier, sum(request_count), sum(total_tokens), sum(cost_nano_usd),
		       sum(CASE WHEN failed != 0 THEN request_count ELSE 0 END),
		       sum(CASE WHEN long_context != 0 THEN request_count ELSE 0 END)
		FROM usage_rollups_hourly
		WHERE pricing_version_id = ? AND hour_ms >= ? AND hour_ms < ? AND priced = 1 AND telegram_user_id = ?
		GROUP BY model, service_tier`,
		c.PricingVersionID, c.StartAtMs, c.EndAtMs, userID)
	if err != nil {
		return nil, err
	}
	defer mRows.Close()

	type mAgg struct{ req, tok, cost int64 }
	type tAgg struct{ req, cost int64 }
	modelsMap := make(map[string]*mAgg)
	tiersMap := make(map[string]*tAgg)
	var totReq, totTok, totCost, totFailed, totLC int64

	for mRows.Next() {
		var model, tier string
		var req, tok, cost, fail, lc int64
		if err := mRows.Scan(&model, &tier, &req, &tok, &cost, &fail, &lc); err != nil {
			return nil, err
		}
		ma, ok := modelsMap[model]
		if !ok {
			ma = &mAgg{}
			modelsMap[model] = ma
		}
		ma.req += req
		ma.tok += tok
		ma.cost += cost
		ta, ok := tiersMap[tier]
		if !ok {
			ta = &tAgg{}
			tiersMap[tier] = ta
		}
		ta.req += req
		ta.cost += cost
		totReq += req
		totTok += tok
		totCost += cost
		totFailed += fail
		totLC += lc
	}

	modelsList := make([]map[string]any, 0, len(modelsMap))
	type mPair struct {
		name string
		agg  *mAgg
	}
	var mPairs []mPair
	for k, v := range modelsMap {
		mPairs = append(mPairs, mPair{k, v})
	}
	sort.Slice(mPairs, func(i, j int) bool {
		if mPairs[i].agg.cost != mPairs[j].agg.cost {
			return mPairs[i].agg.cost > mPairs[j].agg.cost
		}
		return mPairs[i].name < mPairs[j].name
	})
	for _, p := range mPairs {
		modelsList = append(modelsList, map[string]any{
			"model": p.name, "requests": p.agg.req, "tokens": p.agg.tok, "cost": domain.FormatUSDNano(p.agg.cost),
		})
	}

	var tierNames []string
	for k := range tiersMap {
		tierNames = append(tierNames, k)
	}
	sort.Strings(tierNames)
	tiersList := make([]map[string]any, 0, len(tierNames))
	for _, tn := range tierNames {
		ta := tiersMap[tn]
		tiersList = append(tiersList, map[string]any{
			"tier": tn, "requests": ta.req, "cost": domain.FormatUSDNano(ta.cost),
		})
	}

	succRate := "-"
	if totReq > 0 {
		succRate = fmt.Sprintf("%.1f%%", float64(totReq-totFailed)*100/float64(totReq))
	}
	out["summary"] = map[string]any{
		"requests":     totReq,
		"tokens":       totTok,
		"cost":         domain.FormatUSDNano(totCost),
		"failed":       totFailed,
		"success_rate": succRate,
		"long_context": totLC,
	}
	out["models"] = modelsList
	out["tiers"] = tiersList
	return out, nil
}

func (s *Service) UsageSummary() (map[string]any, error) {
	cutoff := db.NowMs() - 86_400_000
	cutoffHour := (cutoff / 3_600_000) * 3_600_000
	var totReq, totTok, totCost, recReq, recTok, recCost int64
	err := s.DB.QueryRow(`
		SELECT coalesce(sum(request_count),0), coalesce(sum(total_tokens),0), coalesce(sum(cost_nano_usd),0),
		       coalesce(sum(CASE WHEN hour_ms >= ? THEN request_count ELSE 0 END),0),
		       coalesce(sum(CASE WHEN hour_ms >= ? THEN total_tokens ELSE 0 END),0),
		       coalesce(sum(CASE WHEN hour_ms >= ? THEN cost_nano_usd ELSE 0 END),0)
		FROM usage_rollups_hourly`, cutoffHour, cutoffHour, cutoffHour).Scan(&totReq, &totTok, &totCost, &recReq, &recTok, &recCost)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"total_requests":  totReq,
		"total_tokens":    totTok,
		"total_cost":      domain.FormatUSDNano(totCost),
		"recent_requests": recReq,
		"recent_tokens":   recTok,
		"recent_cost":     domain.FormatUSDNano(recCost),
	}, nil
}

func (s *Service) RankingSnapshot(rangeName, startStr, endStr, cycleName, sortBy string, customHours *int) (map[string]any, error) {
	sinceMs, untilMs, selectedCycle, err := s.resolveTimeRange(rangeName, startStr, endStr, cycleName, customHours)
	if err != nil {
		return nil, err
	}

	var args []any
	var conds []string
	if sinceMs != nil {
		conds = append(conds, "hour_ms >= ?")
		args = append(args, (*sinceMs/3_600_000)*3_600_000)
	}
	if untilMs != nil {
		endHr := (*untilMs / 3_600_000) * 3_600_000
		if *untilMs%3_600_000 != 0 {
			endHr += 3_600_000
		}
		conds = append(conds, "hour_ms < ?")
		args = append(args, endHr)
	}
	if selectedCycle != nil {
		conds = append(conds, "pricing_version_id = ?")
		args = append(args, selectedCycle.PricingVersionID)
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}

	rows, err := s.DB.Query(`
		SELECT telegram_user_id,
		       CASE WHEN telegram_user_id = 0 THEN api_key_hash ELSE '' END AS kh,
		       sum(request_count), sum(total_tokens), sum(cost_nano_usd),
		       sum(CASE WHEN failed != 0 THEN request_count ELSE 0 END),
		       sum(CASE WHEN long_context != 0 THEN request_count ELSE 0 END)
		FROM usage_rollups_hourly `+where+`
		GROUP BY telegram_user_id, kh`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	type rkStats struct {
		Req, Tok, Cost, Failed, LC int64
	}
	userStats := make(map[int64]rkStats)
	unownedStats := make(map[string]rkStats)
	for rows.Next() {
		var uid int64
		var kh string
		var st rkStats
		if err := rows.Scan(&uid, &kh, &st.Req, &st.Tok, &st.Cost, &st.Failed, &st.LC); err != nil {
			return nil, err
		}
		if uid > 0 {
			prev := userStats[uid]
			userStats[uid] = rkStats{prev.Req + st.Req, prev.Tok + st.Tok, prev.Cost + st.Cost, prev.Failed + st.Failed, prev.LC + st.LC}
		} else {
			prev := unownedStats[kh]
			unownedStats[kh] = rkStats{prev.Req + st.Req, prev.Tok + st.Tok, prev.Cost + st.Cost, prev.Failed + st.Failed, prev.LC + st.LC}
		}
	}

	keyCounts := make(map[int64]int)
	kcRows, _ := s.DB.Query(`SELECT current_owner_id, COUNT(id) FROM api_keys WHERE current_owner_id IS NOT NULL AND status = 'active' GROUP BY current_owner_id`)
	if kcRows != nil {
		for kcRows.Next() {
			var uid int64
			var cnt int
			if kcRows.Scan(&uid, &cnt) == nil {
				keyCounts[uid] = cnt
			}
		}
		kcRows.Close()
	}

	usersMap, err := s.loadUsersMap()
	if err != nil {
		return nil, err
	}
	keysByHash, _ := s.loadAPIKeysByHash()

	var resultRows []map[string]any
	var totReq, totTok, totCost, totFail int64

	for uid, u := range usersMap {
		if u.RegisteredAtMs == nil {
			continue
		}
		st := userStats[uid]
		var succRate *float64
		if st.Req > 0 {
			v := float64(int64(float64(st.Req-st.Failed)*10000/float64(st.Req)+0.5)) / 100
			succRate = &v
		}
		resultRows = append(resultRows, map[string]any{
			"telegram_user_id": uid,
			"name":             u.DisplayName(),
			"requests":         st.Req,
			"tokens":           st.Tok,
			"cost_nano_usd":    st.Cost,
			"cost":             domain.FormatUSDNano(st.Cost),
			"failed":           st.Failed,
			"long_context":     st.LC,
			"success_rate":     succRate,
			"key_count":        keyCounts[uid],
			"unowned":          false,
		})
		totReq += st.Req
		totTok += st.Tok
		totCost += st.Cost
		totFail += st.Failed
	}

	for kh, st := range unownedStats {
		km, ok := keysByHash[kh]
		var kid *int64
		label := "未知 API Key"
		if ok {
			v := km.ID
			kid = &v
			if km.DisplayName != "" {
				label = km.DisplayName
			} else if km.MaskedValue != "" {
				label = km.MaskedValue
			}
		} else if kh != "" {
			label = domain.MaskHash(kh)
		}
		var succRate *float64
		if st.Req > 0 {
			v := float64(int64(float64(st.Req-st.Failed)*10000/float64(st.Req)+0.5)) / 100
			succRate = &v
		}
		resultRows = append(resultRows, map[string]any{
			"telegram_user_id": nil,
			"api_key_id":       kid,
			"name":             label,
			"requests":         st.Req,
			"tokens":           st.Tok,
			"cost_nano_usd":    st.Cost,
			"cost":             domain.FormatUSDNano(st.Cost),
			"failed":           st.Failed,
			"long_context":     st.LC,
			"success_rate":     succRate,
			"key_count":        1,
			"unowned":          true,
		})
		totReq += st.Req
		totTok += st.Tok
		totCost += st.Cost
		totFail += st.Failed
	}

	sortField := "cost_nano_usd"
	switch sortBy {
	case "cost":
		sortField = "cost_nano_usd"
	case "tokens":
		sortField = "tokens"
	case "requests":
		sortField = "requests"
	case "failures":
		sortField = "failed"
	default:
		return nil, errBilling("排行排序方式无效")
	}
	sort.Slice(resultRows, func(i, j int) bool {
		vi, vj := resultRows[i][sortField].(int64), resultRows[j][sortField].(int64)
		if vi != vj {
			return vi > vj
		}
		return resultRows[i]["requests"].(int64) > resultRows[j]["requests"].(int64)
	})

	var selCycleName *string
	if selectedCycle != nil {
		selCycleName = &selectedCycle.Name
	}
	return map[string]any{
		"range": map[string]any{
			"name":  rangeName,
			"start": s.isoTimestamp(sinceMs),
			"end":   s.isoTimestamp(untilMs),
			"cycle": selCycleName,
		},
		"sort": sortBy,
		"rows": resultRows,
		"totals": map[string]any{
			"requests":      totReq,
			"tokens":        totTok,
			"cost_nano_usd": totCost,
			"cost":          domain.FormatUSDNano(totCost),
			"failed":        totFail,
		},
	}, nil
}

type HourlySeries struct {
	Name   string
	Values map[string]int64
	Total  int64
}

func (s *Service) HourlyUsage(hours, limit int) ([]string, []HourlySeries, error) {
	if hours < 1 || hours > 168 || limit < 1 || limit > 100 {
		return nil, nil, fmt.Errorf("invalid hours or limit")
	}
	now := db.NowMs()
	start := now - int64(hours)*3_600_000
	startHour := (start / 3_600_000) * 3_600_000
	labels := make([]string, hours+1)
	for i := 0; i <= hours; i++ {
		t := time.UnixMilli(start + int64(i)*3_600_000).In(s.Settings.Location)
		labels[i] = t.Format("01-02 15")
	}

	usersMap, _ := s.loadUsersMap()
	keysByHash, _ := s.loadAPIKeysByHash()

	rows, err := s.DB.Query(`
		SELECT telegram_user_id, api_key_hash, hour_ms, sum(total_tokens)
		FROM usage_rollups_hourly
		WHERE hour_ms >= ?
		GROUP BY telegram_user_id, api_key_hash, hour_ms`, startHour)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()

	seriesMap := make(map[string]*HourlySeries)
	for rows.Next() {
		var uid int64
		var kh string
		var hMs, tok int64
		if err := rows.Scan(&uid, &kh, &hMs, &tok); err != nil {
			return nil, nil, err
		}
		var seriesKey, name string
		if uid > 0 {
			seriesKey = fmt.Sprintf("u:%d", uid)
			if u := usersMap[uid]; u != nil {
				name = u.DisplayName()
			} else {
				name = fmt.Sprintf("%d", uid)
			}
		} else {
			seriesKey = "h:" + kh
			if km, ok := keysByHash[kh]; ok {
				if km.DisplayName != "" {
					name = km.DisplayName
				} else {
					name = km.MaskedValue
				}
			} else if kh != "" {
				name = domain.MaskHash(kh)
			} else {
				name = "未知 API Key"
			}
		}
		sr, ok := seriesMap[seriesKey]
		if !ok {
			sr = &HourlySeries{Name: name, Values: make(map[string]int64)}
			seriesMap[seriesKey] = sr
		}
		idx := int((hMs - startHour) / 3_600_000)
		if idx < 0 {
			idx = 0
		}
		if idx > hours {
			idx = hours
		}
		lbl := labels[idx]
		sr.Values[lbl] += tok
		sr.Total += tok
	}

	var all []HourlySeries
	for _, sr := range seriesMap {
		all = append(all, *sr)
	}
	sort.Slice(all, func(i, j int) bool {
		if all[i].Total != all[j].Total {
			return all[i].Total > all[j].Total
		}
		return all[i].Name < all[j].Name
	})
	if len(all) > limit {
		all = all[:limit]
	}
	return labels, all, nil
}

func (s *Service) ModelUsage(limit int) ([]map[string]any, error) {
	if limit <= 0 {
		limit = 20
	}
	rows, err := s.DB.Query(`
		SELECT model, sum(request_count), sum(total_tokens), sum(cost_nano_usd)
		FROM usage_rollups_hourly
		GROUP BY model
		ORDER BY sum(cost_nano_usd) DESC
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var m string
		var req, tok, cost int64
		if err := rows.Scan(&m, &req, &tok, &cost); err != nil {
			return nil, err
		}
		out = append(out, map[string]any{
			"model": m, "requests": req, "tokens": tok, "cost": domain.FormatUSDNano(cost),
		})
	}
	return out, rows.Err()
}

func priceRatePayload(rate *int64) map[string]any {
	if rate == nil {
		return nil
	}
	return map[string]any{
		"nano_usd_per_token": *rate,
		"usd_per_million":    domain.FormatPlainDecimal(*rate, 3),
	}
}

func modelPricePayload(rule *domain.ModelPriceRule) map[string]any {
	ctxOut := make([]map[string]any, 0, len(rule.ContextPrices))
	for _, cp := range domain.ContextPricesForRule(rule) {
		in, out, cr, cc := cp.Input, cp.Output, cp.CacheRead, cp.CacheCreation
		ctxOut = append(ctxOut, map[string]any{
			"service_tier":     cp.ServiceTier,
			"threshold_tokens": cp.Threshold,
			"input":            priceRatePayload(&in),
			"output":           priceRatePayload(&out),
			"cache_read":       priceRatePayload(&cr),
			"cache_creation":   priceRatePayload(&cc),
		})
	}
	multPPM := int64(1_000_000)
	if rule.MultiplierPPM != nil {
		multPPM = *rule.MultiplierPPM
	}
	return map[string]any{
		"model":          rule.Model,
		"multiplier_ppm": multPPM,
		"multiplier":     domain.FormatPlainDecimal(multPPM, 6),
		"default": map[string]any{
			"input":          priceRatePayload(&rule.InputNanoPerToken),
			"output":         priceRatePayload(&rule.OutputNanoPerToken),
			"cache_read":     priceRatePayload(&rule.CacheReadNanoPerToken),
			"cache_creation": priceRatePayload(&rule.CacheCreationNanoPerToken),
		},
		"priority": map[string]any{
			"input":          priceRatePayload(rule.PriorityInputNano),
			"output":         priceRatePayload(rule.PriorityOutputNano),
			"cache_read":     priceRatePayload(rule.PriorityCacheReadNano),
			"cache_creation": priceRatePayload(rule.PriorityCacheCreationNano),
		},
		"flex": map[string]any{
			"input":          priceRatePayload(rule.FlexInputNano),
			"output":         priceRatePayload(rule.FlexOutputNano),
			"cache_read":     priceRatePayload(rule.FlexCacheReadNano),
			"cache_creation": priceRatePayload(rule.FlexCacheCreationNano),
		},
		"configured": map[string]any{
			"input":          rule.InputConfigured,
			"output":         rule.OutputConfigured,
			"cache_read":     rule.CacheReadConfigured,
			"cache_creation": rule.CacheCreationConfigured,
		},
		"context_tiers": ctxOut,
		"long_context": map[string]any{
			"threshold_tokens":      rule.LongThresholdTokens,
			"input_multiplier_ppm":  rule.LongInputMultiplierPPM,
			"output_multiplier_ppm": rule.LongOutputMultiplierPPM,
		},
	}
}

func (s *Service) PricingSnapshot(cycleName string) (map[string]any, error) {
	activeID, err := s.activePricingID()
	if err != nil {
		return nil, err
	}
	c, err := s.displayCycle(cycleName)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(cycleName) != "" && c == nil {
		return nil, errBilling("账期不存在")
	}
	selectedID := activeID
	if c != nil {
		selectedID = c.PricingVersionID
	}

	loadVersion := func(id int64, unpriced *int64) map[string]any {
		var name, status, source string
		var actMs sql.NullInt64
		_ = s.DB.QueryRow(`SELECT name, status, source, activated_at_ms FROM pricing_versions WHERE id = ?`, id).Scan(&name, &status, &source, &actMs)
		var actPtr *int64
		if actMs.Valid {
			v := actMs.Int64
			actPtr = &v
		}
		m := map[string]any{
			"id": id, "name": name, "status": status, "source": source,
			"activated_at": s.isoTimestamp(actPtr),
		}
		if unpriced != nil {
			m["unpriced_events"] = *unpriced
		}
		return m
	}

	var unpriced int64
	if c != nil {
		unpriced, _ = s.cycleUnpricedCount(c)
	} else {
		_ = s.DB.QueryRow(`SELECT coalesce(sum(request_count), 0) FROM usage_rollups_hourly WHERE priced = 0`).Scan(&unpriced)
	}

	rulesMap, err := s.loadPriceRules(selectedID)
	if err != nil {
		return nil, err
	}
	var modelNames []string
	for m := range rulesMap {
		modelNames = append(modelNames, m)
	}
	sort.Strings(modelNames)
	modelsOut := make([]map[string]any, 0, len(modelNames))
	for _, m := range modelNames {
		modelsOut = append(modelsOut, modelPricePayload(rulesMap[m]))
	}

	cRows, _ := s.DB.Query(`SELECT name, status FROM billing_cycles ORDER BY start_at_ms DESC`)
	cyclesList := []map[string]any{}
	if cRows != nil {
		for cRows.Next() {
			var n, st string
			if cRows.Scan(&n, &st) == nil {
				cyclesList = append(cyclesList, map[string]any{"name": n, "status": st})
			}
		}
		cRows.Close()
	}

	tiersOut := make([]map[string]any, 0)
	tiersJSON := ""
	if c != nil {
		tiersJSON = c.TiersJSON
	} else {
		for _, dt := range domain.DefaultTiers {
			tiersOut = append(tiersOut, map[string]any{
				"left_usd": dt.Left, "right_usd": dt.Right, "multiplier": dt.Multiplier,
			})
		}
	}
	if tiersJSON != "" {
		if specs, _, err := domain.CanonicalTiersFromJSON(tiersJSON); err == nil {
			for _, sp := range specs {
				tiersOut = append(tiersOut, map[string]any{
					"left_usd": sp.Left, "right_usd": sp.Right, "multiplier": sp.Multiplier,
				})
			}
		}
	}

	var cycleInfo map[string]any
	var upstreamOut []map[string]any
	if c != nil {
		var gradName sql.NullString
		_ = s.DB.QueryRow(`SELECT name FROM gradient_rules WHERE id = ?`, c.GradientRuleID).Scan(&gradName)
		cycleInfo = map[string]any{
			"name":               c.Name,
			"status":             c.Status,
			"start":              s.isoTimestampVal(c.StartAtMs),
			"end":                s.isoTimestampVal(c.EndAtMs),
			"waiver":             nullableStr(c.Waiver.String),
			"pricing_version_id": c.PricingVersionID,
			"gradient_rule_id":   c.GradientRuleID,
			"gradient_rule":      nullableStr(gradName.String),
		}
		usageRows, _ := s.cycleUsageRows(c)
		billing, err := s.cycleBilling(c, usageRows)
		if err == nil {
			for _, item := range billing.UpstreamCosts {
				cp := make(map[string]any, len(item)+3)
				for k, v := range item {
					cp[k] = v
				}
				if fc, ok := item["fixed_cost_cents"].(*int64); ok && fc != nil {
					cp["fixed_cost"] = domain.FormatCents(*fc)
				} else {
					cp["fixed_cost"] = nil
				}
				if rp, ok := item["rate_ppm"].(*int64); ok && rp != nil {
					cp["rate"] = domain.FormatPlainDecimal(*rp, 6)
				} else {
					cp["rate"] = nil
				}
				cp["actual"] = domain.FormatUSDNano(item["actual_nano_usd"].(int64))
				cp["amount"] = domain.FormatCents(item["amount_cents"].(int64))
				upstreamOut = append(upstreamOut, cp)
			}
		}
	}
	if upstreamOut == nil {
		upstreamOut = []map[string]any{}
	}

	poolCosts := make(map[int64]int64)
	if c != nil {
		pcRows, _ := s.DB.Query(`SELECT pool_id, fixed_cost_cents FROM cycle_pool_costs WHERE cycle_id = ?`, c.ID)
		if pcRows != nil {
			for pcRows.Next() {
				var pid, fc int64
				if pcRows.Scan(&pid, &fc) == nil {
					poolCosts[pid] = fc
				}
			}
			pcRows.Close()
		}
	}
	poolsMap, _ := s.loadPoolsMap()
	var poolIDs []int64
	for pid := range poolsMap {
		poolIDs = append(poolIDs, pid)
	}
	sort.Slice(poolIDs, func(i, j int) bool { return poolIDs[i] < poolIDs[j] })
	poolsOut := make([]map[string]any, 0, len(poolIDs))
	for _, pid := range poolIDs {
		fc := poolCosts[pid]
		poolsOut = append(poolsOut, map[string]any{
			"id":               pid,
			"name":             poolsMap[pid],
			"active":           true,
			"fixed_cost_cents": fc,
			"fixed_cost":       domain.FormatCents(fc),
			"rules":            []any{},
		})
	}

	bModel := "legacy_pool_fixed"
	if len(upstreamOut) > 0 {
		bModel = "upstream_channels"
	}

	return map[string]any{
		"active_version":   loadVersion(activeID, nil),
		"selected_version": loadVersion(selectedID, &unpriced),
		"models":           modelsOut,
		"billing": map[string]any{
			"cycles":         cyclesList,
			"cycle":          cycleInfo,
			"tiers":          tiersOut,
			"billing_model":  bModel,
			"upstream_costs": upstreamOut,
			"pools":          poolsOut,
			"semantics": map[string]any{
				"cached_is_input_subset":                        true,
				"reasoning_is_output_subset":                    true,
				"long_context_uses_total_input":                 true,
				"unowned_keys_without_multiplier_are_billed":    false,
				"unowned_metered_keys_use_cost_multiplier":      true,
				"metered_keys_reduce_pool_fixed_cost_before_allocation": true,
				"oauth_accounts_use_fixed_cost":                 len(upstreamOut) > 0,
				"upstream_api_keys_use_dynamic_rate":            len(upstreamOut) > 0,
				"allocation_method":                             "largest_remainder",
			},
		},
	}, nil
}

func nullableStr(s string) any {
	if strings.TrimSpace(s) == "" {
		return nil
	}
	return s
}
