package service

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"math/big"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/db"
	"github.com/gsh20040816/cpa-billing-system/internal/domain"
)

type AuthSession struct {
	SessionHash   string
	User          *userInfo
	APIKeyID      int64
	CSRFToken     string
	IsAdmin       bool
	ViaAdminToken bool
}

type APIKeyItem struct {
	ID          int64
	CPAMPHash   string
	MaskedValue string
	DisplayName string
	Status      string
	OwnerID     *int64
	CreatedAtMs int64
	RevokedAtMs *int64
}

func (s *Service) AuthenticateKey(rawKey string) (*userInfo, *APIKeyItem, error) {
	fp := domain.LoginFingerprint(rawKey, s.Settings.KeyPepper)
	var k APIKeyItem
	var ownerID, revoked sql.NullInt64
	var dispName sql.NullString
	err := s.DB.QueryRow(`
		SELECT id, cpamp_hash, masked_value, display_name, status, current_owner_id, created_at_ms, revoked_at_ms
		FROM api_keys
		WHERE login_fingerprint = ? AND status IN ('active', 'unowned')`, fp).Scan(
		&k.ID, &k.CPAMPHash, &k.MaskedValue, &dispName, &k.Status, &ownerID, &k.CreatedAtMs, &revoked,
	)
	if err == sql.ErrNoRows {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	k.DisplayName = dispName.String
	if ownerID.Valid {
		v := ownerID.Int64
		k.OwnerID = &v
	}
	if revoked.Valid {
		v := revoked.Int64
		k.RevokedAtMs = &v
	}

	users, _ := s.loadUsersMap()
	if k.OwnerID != nil {
		u := users[*k.OwnerID]
		if u == nil || u.RegisteredAtMs == nil {
			return nil, nil, nil
		}
	}
	active, err := s.CPA.KeyIsActive(rawKey)
	if err != nil {
		return nil, nil, errDep("认证服务暂时不可用，请稍后再试。")
	}
	if !active {
		return nil, nil, nil
	}
	if k.OwnerID == nil {
		return nil, &k, nil
	}
	return users[*k.OwnerID], &k, nil
}

func (s *Service) CreateSession(userID *int64, apiKeyID int64) (string, string, error) {
	tok, err := domain.SecureToken(32)
	if err != nil {
		return "", "", err
	}
	csrf, err := domain.SecureToken(18)
	if err != nil {
		return "", "", err
	}
	now := db.NowMs()
	exp := now + s.Settings.SessionTTLSeconds*1000
	_, _ = s.DB.Exec(`DELETE FROM web_sessions WHERE expires_at_ms <= ?`, now)
	if _, err := s.DB.Exec(`
		INSERT INTO web_sessions (session_hash, telegram_user_id, api_key_id, csrf_token, created_at_ms, expires_at_ms)
		VALUES (?, ?, ?, ?, ?, ?)`,
		domain.HashToken(tok, s.Settings.SessionSecret), userID, apiKeyID, csrf, now, exp); err != nil {
		return "", "", err
	}
	return tok, csrf, nil
}

func (s *Service) GetSession(token string) (*AuthSession, error) {
	if token == "" {
		return nil, nil
	}
	sh := domain.HashToken(token, s.Settings.SessionSecret)
	var uidNull, revNull sql.NullInt64
	var keyID, expMs int64
	var csrf string
	err := s.DB.QueryRow(`SELECT telegram_user_id, api_key_id, csrf_token, expires_at_ms, revoked_at_ms FROM web_sessions WHERE session_hash = ?`, sh).
		Scan(&uidNull, &keyID, &csrf, &expMs, &revNull)
	if err == sql.ErrNoRows || revNull.Valid || expMs <= db.NowMs() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var keyStatus string
	var keyOwner sql.NullInt64
	err = s.DB.QueryRow(`SELECT status, current_owner_id FROM api_keys WHERE id = ?`, keyID).Scan(&keyStatus, &keyOwner)
	if err != nil {
		_, _ = s.DB.Exec(`UPDATE web_sessions SET revoked_at_ms = ? WHERE session_hash = ?`, db.NowMs(), sh)
		return nil, nil
	}
	var u *userInfo
	if uidNull.Valid {
		users, _ := s.loadUsersMap()
		u = users[uidNull.Int64]
	}
	validGuest := !uidNull.Valid && !keyOwner.Valid && (keyStatus == "active" || keyStatus == "unowned")
	validUser := u != nil && keyStatus == "active" && keyOwner.Valid && keyOwner.Int64 == u.ID
	if !validGuest && !validUser {
		_, _ = s.DB.Exec(`UPDATE web_sessions SET revoked_at_ms = ? WHERE session_hash = ?`, db.NowMs(), sh)
		return nil, nil
	}
	return &AuthSession{
		SessionHash: sh,
		User:        u,
		APIKeyID:    keyID,
		CSRFToken:   csrf,
		IsAdmin:     u != nil && u.IsAdmin,
	}, nil
}

func (s *Service) RevokeSession(token string) {
	if token == "" {
		return
	}
	_, _ = s.DB.Exec(`UPDATE web_sessions SET revoked_at_ms = ? WHERE session_hash = ?`, db.NowMs(), domain.HashToken(token, s.Settings.SessionSecret))
}

func (s *Service) AuthenticateAdminToken(raw string) bool {
	return domain.ConstantEqual(strings.TrimSpace(raw), s.Settings.AdminToken)
}

func (s *Service) CreateAdminSession() (string, string, error) {
	tok, err := domain.SecureToken(32)
	if err != nil {
		return "", "", err
	}
	csrf, err := domain.SecureToken(18)
	if err != nil {
		return "", "", err
	}
	now := db.NowMs()
	exp := now + s.Settings.SessionTTLSeconds*1000
	fp := domain.HashToken(s.Settings.AdminToken, s.Settings.SessionSecret)
	_, _ = s.DB.Exec(`DELETE FROM admin_web_sessions WHERE expires_at_ms <= ?`, now)
	if _, err := s.DB.Exec(`
		INSERT INTO admin_web_sessions (session_hash, credential_fingerprint, csrf_token, created_at_ms, expires_at_ms)
		VALUES (?, ?, ?, ?, ?)`, domain.HashToken(tok, s.Settings.SessionSecret), fp, csrf, now, exp); err != nil {
		return "", "", err
	}
	return tok, csrf, nil
}

func (s *Service) GetAdminSession(token string) (*AuthSession, error) {
	if token == "" {
		return nil, nil
	}
	sh := domain.HashToken(token, s.Settings.SessionSecret)
	var fp, csrf string
	var expMs int64
	var revNull sql.NullInt64
	err := s.DB.QueryRow(`SELECT credential_fingerprint, csrf_token, expires_at_ms, revoked_at_ms FROM admin_web_sessions WHERE session_hash = ?`, sh).
		Scan(&fp, &csrf, &expMs, &revNull)
	if err == sql.ErrNoRows || revNull.Valid || expMs <= db.NowMs() {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	expected := domain.HashToken(s.Settings.AdminToken, s.Settings.SessionSecret)
	if !domain.ConstantEqual(fp, expected) {
		_, _ = s.DB.Exec(`UPDATE admin_web_sessions SET revoked_at_ms = ? WHERE session_hash = ?`, db.NowMs(), sh)
		return nil, nil
	}
	return &AuthSession{
		SessionHash:   sh,
		CSRFToken:     csrf,
		IsAdmin:       true,
		ViaAdminToken: true,
	}, nil
}

func (s *Service) RevokeAdminSession(token string) {
	if token == "" {
		return
	}
	_, _ = s.DB.Exec(`UPDATE admin_web_sessions SET revoked_at_ms = ? WHERE session_hash = ?`, db.NowMs(), domain.HashToken(token, s.Settings.SessionSecret))
}

type TGUserInput struct {
	ID        int64
	Username  string
	FirstName string
	LastName  string
}

func (s *Service) UpsertUser(u TGUserInput, registered bool) error {
	now := db.NowMs()
	var exists int
	err := s.DB.QueryRow(`SELECT 1 FROM telegram_users WHERE telegram_user_id = ?`, u.ID).Scan(&exists)
	if err == sql.ErrNoRows {
		var reg any
		if registered {
			reg = now
		}
		isAdm := 0
		if s.Settings.AdminUserIDs[u.ID] {
			isAdm = 1
		}
		_, err = s.DB.Exec(`
			INSERT INTO telegram_users (telegram_user_id, username, first_name, last_name, is_admin, manual_allowed, registered_at_ms, last_seen_at_ms)
			VALUES (?, ?, ?, ?, ?, 0, ?, ?)`,
			u.ID, nullableStr(u.Username), nullableStr(u.FirstName), nullableStr(u.LastName), isAdm, reg, now)
		return err
	}
	if err != nil {
		return err
	}
	if registered {
		_, err = s.DB.Exec(`
			UPDATE telegram_users
			SET username = ?, first_name = ?, last_name = ?, last_seen_at_ms = ?, registered_at_ms = coalesce(registered_at_ms, ?)
			WHERE telegram_user_id = ?`,
			nullableStr(u.Username), nullableStr(u.FirstName), nullableStr(u.LastName), now, now, u.ID)
	} else {
		_, err = s.DB.Exec(`
			UPDATE telegram_users SET username = ?, first_name = ?, last_name = ?, last_seen_at_ms = ? WHERE telegram_user_id = ?`,
			nullableStr(u.Username), nullableStr(u.FirstName), nullableStr(u.LastName), now, u.ID)
	}
	return err
}

func (s *Service) SetMembership(u TGUserInput, groupID int64, status string, legal bool) error {
	if err := s.UpsertUser(u, false); err != nil {
		return err
	}
	lInt := 0
	if legal {
		lInt = 1
	}
	_, err := s.DB.Exec(`
		INSERT INTO group_memberships (telegram_user_id, group_chat_id, status, legal, updated_at_ms)
		VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (telegram_user_id, group_chat_id) DO UPDATE SET status = excluded.status, legal = excluded.legal, updated_at_ms = excluded.updated_at_ms`,
		u.ID, groupID, status, lInt, db.NowMs())
	return err
}

func (s *Service) UserIsEligibleCached(userID int64, maxAgeMs *int64) bool {
	if s.Settings.AdminUserIDs[userID] {
		return true
	}
	var man int
	if err := s.DB.QueryRow(`SELECT manual_allowed FROM telegram_users WHERE telegram_user_id = ?`, userID).Scan(&man); err == nil && man != 0 {
		return true
	}
	q := `SELECT 1 FROM group_memberships WHERE telegram_user_id = ? AND legal = 1`
	args := []any{userID}
	if maxAgeMs != nil {
		q += ` AND updated_at_ms >= ?`
		args = append(args, db.NowMs()-*maxAgeMs)
	}
	q += ` LIMIT 1`
	var ok int
	return s.DB.QueryRow(q, args...).Scan(&ok) == nil
}

func (s *Service) insertKeyTx(tx *sql.Tx, rawKey string, ownerID int64, source string) (int64, error) {
	hash := domain.CPAMPKeyHash(rawKey)
	var exists int
	if tx.QueryRow(`SELECT 1 FROM api_keys WHERE cpamp_hash = ?`, hash).Scan(&exists) == nil {
		return 0, errBilling("API Key already exists")
	}
	now := db.NowMs()
	res, err := tx.Exec(`
		INSERT INTO api_keys (cpamp_hash, login_fingerprint, masked_value, status, current_owner_id, present_in_cpa, last_seen_in_cpa_at_ms, created_at_ms)
		VALUES (?, ?, ?, 'active', ?, 1, ?, ?)`,
		hash, domain.LoginFingerprint(rawKey, s.Settings.KeyPepper), domain.MaskAPIKey(rawKey), ownerID, now, now)
	if err != nil {
		return 0, err
	}
	keyID, _ := res.LastInsertId()
	if _, err := tx.Exec(`
		INSERT INTO key_ownership_periods (api_key_id, telegram_user_id, valid_from_ms, valid_to_ms, source, created_at_ms)
		VALUES (?, ?, ?, NULL, ?, ?)`, keyID, ownerID, now, source, now); err != nil {
		return 0, err
	}
	return keyID, nil
}

func (s *Service) RegisterKey(u TGUserInput) (string, error) {
	if err := s.UpsertUser(u, true); err != nil {
		return "", err
	}
	rawKey, err := domain.GenerateAPIKey(s.Settings.APIKeyPrefix)
	if err != nil {
		return "", err
	}
	if err := s.CPA.AddKey(rawKey); err != nil {
		return "", err
	}
	tx, err := s.DB.Begin()
	if err != nil {
		_, _ = s.CPA.RemoveKeyHash(domain.CPAMPKeyHash(rawKey))
		return "", err
	}
	defer tx.Rollback()
	if _, err := s.insertKeyTx(tx, rawKey, u.ID, "telegram-register"); err != nil {
		_, _ = s.CPA.RemoveKeyHash(domain.CPAMPKeyHash(rawKey))
		return "", err
	}
	if err := tx.Commit(); err != nil {
		_, _ = s.CPA.RemoveKeyHash(domain.CPAMPKeyHash(rawKey))
		return "", err
	}
	return rawKey, nil
}

func (s *Service) ActiveKeys(userID int64) ([]APIKeyItem, error) {
	rows, err := s.DB.Query(`SELECT id, cpamp_hash, masked_value, coalesce(display_name,''), status, created_at_ms FROM api_keys WHERE current_owner_id = ? AND status = 'active' ORDER BY id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []APIKeyItem
	for rows.Next() {
		var k APIKeyItem
		uid := userID
		k.OwnerID = &uid
		if err := rows.Scan(&k.ID, &k.CPAMPHash, &k.MaskedValue, &k.DisplayName, &k.Status, &k.CreatedAtMs); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

func (s *Service) UserKeys(userID int64) (map[string]any, error) {
	users, _ := s.loadUsersMap()
	u := users[userID]
	if u == nil || u.RegisteredAtMs == nil {
		return nil, errBilling("用户不存在")
	}
	rows, err := s.DB.Query(`SELECT id, masked_value, coalesce(display_name,''), status, created_at_ms, revoked_at_ms FROM api_keys WHERE current_owner_id = ? ORDER BY id DESC`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	keys := []map[string]any{}
	for rows.Next() {
		var id, cr int64
		var masked, name, st string
		var rev sql.NullInt64
		if err := rows.Scan(&id, &masked, &name, &st, &cr, &rev); err != nil {
			return nil, err
		}
		var revPtr *int64
		if rev.Valid {
			v := rev.Int64
			revPtr = &v
		}
		keys = append(keys, map[string]any{
			"id": id, "masked": masked, "name": nullableStr(name), "status": st,
			"created_at": s.isoTimestampVal(cr), "revoked_at": s.isoTimestamp(revPtr),
		})
	}
	return map[string]any{"telegram_user_id": userID, "keys": keys}, nil
}

func (s *Service) ExecuteWebKeyAction(userID int64, rawCurrentKey, action string, targetKeyID *int64) (map[string]any, error) {
	u, _, err := s.AuthenticateKey(rawCurrentKey)
	if err != nil {
		return nil, err
	}
	if u == nil || u.ID != userID {
		return nil, errBilling("当前 API Key 验证失败")
	}
	return s.ExecuteKeyAction(userID, action, targetKeyID, "web-user", strconv.FormatInt(userID, 10))
}

func (s *Service) ExecuteKeyAction(userID int64, actionName string, targetID *int64, operatorType, operatorID string) (map[string]any, error) {
	if actionName != "add" && actionName != "reset" && actionName != "revoke" {
		return nil, errBilling("不支持的 Key 操作")
	}
	var targetHash string
	if actionName != "add" {
		if targetID == nil {
			return nil, errBilling("目标 API Key 无效")
		}
		var owner sql.NullInt64
		var st string
		err := s.DB.QueryRow(`SELECT cpamp_hash, current_owner_id, status FROM api_keys WHERE id = ?`, *targetID).Scan(&targetHash, &owner, &st)
		if err != nil || !owner.Valid || owner.Int64 != userID || st != "active" {
			return nil, errBilling("目标 API Key 无效或已吊销")
		}
	}
	var newRaw string
	if actionName == "add" || actionName == "reset" {
		var err error
		newRaw, err = domain.GenerateAPIKey(s.Settings.APIKeyPrefix)
		if err != nil {
			return nil, err
		}
	}

	var removedRaw string
	var err error
	switch actionName {
	case "add":
		err = s.CPA.AddKey(newRaw)
	case "reset":
		removedRaw, err = s.CPA.ReplaceKeyHash(targetHash, newRaw)
	case "revoke":
		removedRaw, err = s.CPA.RemoveKeyHash(targetHash)
		if err == nil && removedRaw == "" {
			err = errBilling("目标 API Key 已不在 CPA 有效列表中")
		}
	}
	if err != nil {
		return nil, err
	}

	rollbackCPA := func() {
		switch actionName {
		case "add":
			_, _ = s.CPA.RemoveKeyHash(domain.CPAMPKeyHash(newRaw))
		case "reset":
			if removedRaw != "" {
				_, _ = s.CPA.ReplaceKeyHash(domain.CPAMPKeyHash(newRaw), removedRaw)
			}
		case "revoke":
			if removedRaw != "" {
				_ = s.CPA.AddKey(removedRaw)
			}
		}
	}

	tx, err := s.DB.Begin()
	if err != nil {
		rollbackCPA()
		return nil, err
	}
	defer tx.Rollback()

	now := db.NowMs()
	var newKeyID *int64
	if actionName != "add" {
		res, err := tx.Exec(`UPDATE api_keys SET status = 'revoked', revoked_at_ms = ?, present_in_cpa = 0 WHERE id = ? AND current_owner_id = ? AND status = 'active'`,
			now, *targetID, userID)
		if err != nil {
			rollbackCPA()
			return nil, err
		}
		if aff, _ := res.RowsAffected(); aff != 1 {
			rollbackCPA()
			return nil, errBilling("目标 API Key 状态已变化，请刷新后重试")
		}
		_, _ = tx.Exec(`UPDATE key_ownership_periods SET valid_to_ms = ? WHERE api_key_id = ? AND valid_to_ms IS NULL`, now, *targetID)
		_, _ = tx.Exec(`UPDATE web_sessions SET revoked_at_ms = ? WHERE api_key_id = ? AND revoked_at_ms IS NULL`, now, *targetID)
	}
	if newRaw != "" {
		nid, err := s.insertKeyTx(tx, newRaw, userID, operatorType+"-"+actionName)
		if err != nil {
			rollbackCPA()
			return nil, err
		}
		newKeyID = &nid
	}
	_, _, _ = operatorType, operatorID, now
	if err := tx.Commit(); err != nil {
		rollbackCPA()
		return nil, err
	}
	return map[string]any{
		"action":        actionName,
		"target_key_id": targetID,
		"new_api_key":   nullableStr(newRaw),
		"new_key_id":    newKeyID,
	}, nil
}

func (s *Service) RenameKey(userID, keyID int64, name string) (map[string]any, error) {
	norm := strings.TrimSpace(name)
	if len([]rune(norm)) > 120 {
		return nil, errBilling("Key 名称不能超过 120 个字符")
	}
	var owner sql.NullInt64
	var before sql.NullString
	var masked, st string
	err := s.DB.QueryRow(`SELECT current_owner_id, display_name, masked_value, status FROM api_keys WHERE id = ?`, keyID).
		Scan(&owner, &before, &masked, &st)
	if err != nil || !owner.Valid || owner.Int64 != userID {
		return nil, errBilling("API Key 不存在或不属于当前用户")
	}
	if _, err := s.DB.Exec(`UPDATE api_keys SET display_name = ? WHERE id = ?`, nullableStr(norm), keyID); err != nil {
		return nil, err
	}
	_ = before
	return map[string]any{"id": keyID, "name": nullableStr(norm), "masked": masked, "status": st}, nil
}

func (s *Service) invalidateCyclePreviewsTx(tx *sql.Tx, cycleIDs []int64) {
	for _, cid := range cycleIDs {
		_, _ = tx.Exec(`DELETE FROM statement_lines WHERE statement_id IN (SELECT id FROM statements WHERE cycle_id = ?)`, cid)
		_, _ = tx.Exec(`DELETE FROM statements WHERE cycle_id = ?`, cid)
		_, _ = tx.Exec(`DELETE FROM metered_key_charges WHERE cycle_id = ?`, cid)
		_, _ = tx.Exec(`UPDATE billing_cycles SET status = 'open' WHERE id = ? AND status = 'preview'`, cid)
	}
}

func (s *Service) SetUserAdmin(userID int64, isAdmin bool, reason string, operatorID *int64, operatorType string) (map[string]any, error) {
	norm := strings.TrimSpace(reason)
	if norm == "" {
		return nil, errBilling("管理员权限变更原因不能为空")
	}
	if s.Settings.AdminUserIDs[userID] && !isAdmin {
		return nil, errBilling("配置文件中的管理员不能在面板撤销，请修改 ADMIN_CHAT_IDS")
	}
	var beforeInt int
	err := s.DB.QueryRow(`SELECT is_admin FROM telegram_users WHERE telegram_user_id = ?`, userID).Scan(&beforeInt)
	if err == sql.ErrNoRows {
		return nil, errBilling("Telegram 用户不存在")
	}
	if err != nil {
		return nil, err
	}
	before := beforeInt != 0
	if before != isAdmin {
		v := 0
		if isAdmin {
			v = 1
		}
		if _, err := s.DB.Exec(`UPDATE telegram_users SET is_admin = ? WHERE telegram_user_id = ?`, v, userID); err != nil {
			return nil, err
		}
		_, _ = operatorID, operatorType
	}
	return map[string]any{
		"id":               userID,
		"is_admin":         isAdmin || s.Settings.AdminUserIDs[userID],
		"configured_admin": s.Settings.AdminUserIDs[userID],
	}, nil
}

func (s *Service) UpdateUnownedKeyProfile(keyID int64, name, multiplier, reason string) (map[string]any, error) {
	var multPPM *int64
	if strings.TrimSpace(multiplier) != "" {
		v, err := domain.ParseDecimalUnits(strings.TrimSpace(multiplier), 6, false, domain.RatZero(), domain.RatInt(1000))
		if err != nil {
			return nil, errBilling("按量倍率格式或范围无效（必须在 0 到 1000 之间）")
		}
		multPPM = &v
	}
	var owner sql.NullInt64
	var beforeName sql.NullString
	var beforeMult sql.NullInt64
	var masked string
	err := s.DB.QueryRow(`SELECT current_owner_id, display_name, billing_multiplier_ppm, masked_value FROM api_keys WHERE id = ?`, keyID).
		Scan(&owner, &beforeName, &beforeMult, &masked)
	if err != nil || owner.Valid {
		return nil, errBilling("只能配置未绑定 Telegram 用户的 API Key")
	}
	normName := strings.TrimSpace(name)
	if len([]rune(normName)) > 120 {
		normName = string([]rune(normName)[:120])
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE api_keys SET display_name = ?, billing_multiplier_ppm = ? WHERE id = ?`, nullableStr(normName), multPPM, keyID); err != nil {
		return nil, err
	}
	cRows, _ := tx.Query(`SELECT id FROM billing_cycles WHERE status != 'closed'`)
	var openIDs []int64
	if cRows != nil {
		for cRows.Next() {
			var id int64
			if cRows.Scan(&id) == nil {
				openIDs = append(openIDs, id)
			}
		}
		cRows.Close()
	}
	s.invalidateCyclePreviewsTx(tx, openIDs)
	_, _, _ = beforeName, beforeMult, reason
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	var mStr any
	if multPPM != nil {
		mStr = domain.FormatPlainDecimal(*multPPM, 6)
	}
	return map[string]any{"id": keyID, "masked": masked, "name": nullableStr(normName), "multiplier": mStr}, nil
}

func (s *Service) TransferKey(keyID, newUserID int64, operatorID *int64, reason, operatorType string) error {
	if strings.TrimSpace(reason) == "" {
		return errBilling("变更 Key 归属必须填写原因")
	}
	var oldOwner sql.NullInt64
	if err := s.DB.QueryRow(`SELECT current_owner_id FROM api_keys WHERE id = ?`, keyID).Scan(&oldOwner); err != nil {
		return errBilling("key not found")
	}
	var userExists int
	if err := s.DB.QueryRow(`SELECT 1 FROM telegram_users WHERE telegram_user_id = ?`, newUserID).Scan(&userExists); err != nil {
		return errBilling("target user not found")
	}
	if oldOwner.Valid && oldOwner.Int64 == newUserID {
		return errBilling("key already belongs to this user")
	}
	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, _ = tx.Exec(`UPDATE key_ownership_periods SET valid_to_ms = ? WHERE api_key_id = ? AND valid_to_ms IS NULL`, now, keyID)
	if _, err := tx.Exec(`INSERT INTO key_ownership_periods (api_key_id, telegram_user_id, valid_from_ms, valid_to_ms, source, reason, operator_user_id, created_at_ms) VALUES (?, ?, ?, NULL, 'admin-transfer', ?, ?, ?)`,
		keyID, newUserID, now, strings.TrimSpace(reason), operatorID, now); err != nil {
		return err
	}
	if _, err := tx.Exec(`UPDATE api_keys SET current_owner_id = ?, status = CASE WHEN status = 'unowned' THEN 'active' ELSE status END WHERE id = ?`, newUserID, keyID); err != nil {
		return err
	}
	_, _ = oldOwner, operatorType
	return tx.Commit()
}

func (s *Service) AddAdjustment(cycleName string, userID, amountCents int64, reason string, operatorID *int64, operatorType string) error {
	if strings.TrimSpace(reason) == "" {
		return errBilling("adjustment reason is required")
	}
	c, err := s.getCycleByName(cycleName)
	if err != nil {
		return err
	}
	if c == nil || c.Status == "closed" {
		return errBilling("cycle is missing or closed")
	}
	var uEx int
	if s.DB.QueryRow(`SELECT 1 FROM telegram_users WHERE telegram_user_id = ?`, userID).Scan(&uEx) != nil {
		return errBilling("user not found")
	}
	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`INSERT INTO adjustments (cycle_id, telegram_user_id, amount_cents, reason, operator_user_id, created_at_ms) VALUES (?, ?, ?, ?, ?, ?)`,
		c.ID, userID, amountCents, strings.TrimSpace(reason), operatorID, now); err != nil {
		return err
	}
	s.invalidateCyclePreviewsTx(tx, []int64{c.ID})
	_ = operatorType
	return tx.Commit()
}

func (s *Service) AddManualUsageAdjustment(cycleName string, poolID, userID, amountNano int64, reason string, operatorID *int64, operatorType string, groupID *int64) (int64, error) {
	norm := strings.TrimSpace(reason)
	if norm == "" {
		return 0, errBilling("手动原始用量必须填写原因")
	}
	if amountNano == 0 {
		return 0, errBilling("手动原始用量不能为零")
	}
	s.manualUsageMu.Lock()
	defer s.manualUsageMu.Unlock()

	c, err := s.getCycleByName(cycleName)
	if err != nil {
		return 0, err
	}
	if c == nil || c.Status == "closed" {
		return 0, errBilling("账期不存在或已经关闭")
	}
	users, _ := s.loadUsersMap()
	if u := users[userID]; u == nil || u.RegisteredAtMs == nil {
		return 0, errBilling("Telegram 用户不存在或尚未注册")
	}
	var poolExists int
	if s.DB.QueryRow(`SELECT 1 FROM resource_pools WHERE id = ?`, poolID).Scan(&poolExists) != nil {
		return 0, errBilling("资源池不存在")
	}
	var hasUpstream int
	_ = s.DB.QueryRow(`SELECT 1 FROM cycle_upstream_costs WHERE cycle_id = ? LIMIT 1`, c.ID).Scan(&hasUpstream)
	var resolvedGID *int64
	if hasUpstream == 1 {
		if groupID != nil {
			var gEx int
			if s.DB.QueryRow(`SELECT 1 FROM upstream_account_groups WHERE id = ?`, *groupID).Scan(&gEx) != nil {
				return 0, errBilling("上游分组不存在")
			}
			resolvedGID = groupID
		} else {
			var dg int64
			if s.DB.QueryRow(`SELECT group_id FROM cycle_groups WHERE cycle_id = ? AND is_default = 1 LIMIT 1`, c.ID).Scan(&dg) == nil {
				resolvedGID = &dg
			} else if s.DB.QueryRow(`SELECT id FROM upstream_account_groups WHERE is_default = 1 LIMIT 1`).Scan(&dg) == nil {
				resolvedGID = &dg
			}
		}
	}

	var curBal int64
	_ = s.DB.QueryRow(`SELECT coalesce(sum(amount_nano_usd), 0) FROM manual_usage_adjustments WHERE cycle_id = ? AND pool_id = ? AND telegram_user_id = ?`,
		c.ID, poolID, userID).Scan(&curBal)
	if curBal+amountNano < 0 {
		return 0, errBilling("冲销金额不能超过该用户在此资源池的手动原始用量")
	}

	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`
		INSERT INTO manual_usage_adjustments (cycle_id, pool_id, group_id, telegram_user_id, amount_nano_usd, reason, operator_user_id, created_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, c.ID, poolID, resolvedGID, userID, amountNano, norm, operatorID, now)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	s.invalidateCyclePreviewsTx(tx, []int64{c.ID})
	_, _ = operatorType, resolvedGID
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return id, nil
}

func (s *Service) UpdateManualUsageAdjustment(adjID int64, cycleName string, poolID, userID, amountNano int64, reason string, operatorID *int64, operatorType string, groupID *int64) (int64, error) {
	norm := strings.TrimSpace(reason)
	if norm == "" {
		return 0, errBilling("手动原始用量必须填写原因")
	}
	if amountNano == 0 {
		return 0, errBilling("手动原始用量不能为零")
	}
	s.manualUsageMu.Lock()
	defer s.manualUsageMu.Unlock()

	var oldCycleID, oldPoolID, oldUserID, oldAmount int64
	var oldGroupID sql.NullInt64
	var oldReason string
	err := s.DB.QueryRow(`SELECT cycle_id, pool_id, group_id, telegram_user_id, amount_nano_usd, reason FROM manual_usage_adjustments WHERE id = ?`, adjID).
		Scan(&oldCycleID, &oldPoolID, &oldGroupID, &oldUserID, &oldAmount, &oldReason)
	if err == sql.ErrNoRows {
		return 0, errBilling("补录记录不存在")
	}
	if err != nil {
		return 0, err
	}
	var oldCycleName, oldCycleStatus string
	_ = s.DB.QueryRow(`SELECT name, status FROM billing_cycles WHERE id = ?`, oldCycleID).Scan(&oldCycleName, &oldCycleStatus)
	if oldCycleStatus == "closed" {
		return 0, errBilling("已关闭账期的补录不能修改")
	}
	targetCycle, err := s.getCycleByName(cycleName)
	if err != nil || targetCycle == nil || targetCycle.Status == "closed" {
		return 0, errBilling("账期不存在或已经关闭")
	}
	var hasUpstream int
	_ = s.DB.QueryRow(`SELECT 1 FROM cycle_upstream_costs WHERE cycle_id = ? LIMIT 1`, targetCycle.ID).Scan(&hasUpstream)
	var resolvedGID *int64
	if hasUpstream == 1 {
		if groupID != nil {
			resolvedGID = groupID
		} else {
			var dg int64
			if s.DB.QueryRow(`SELECT id FROM upstream_account_groups WHERE is_default = 1 LIMIT 1`).Scan(&dg) == nil {
				resolvedGID = &dg
			}
		}
	}

	if oldCycleID != targetCycle.ID || oldPoolID != poolID || oldUserID != userID {
		var srcWithout int64
		_ = s.DB.QueryRow(`SELECT coalesce(sum(amount_nano_usd),0) FROM manual_usage_adjustments WHERE cycle_id = ? AND pool_id = ? AND telegram_user_id = ? AND id != ?`,
			oldCycleID, oldPoolID, oldUserID, adjID).Scan(&srcWithout)
		if srcWithout < 0 {
			return 0, errBilling("该补录已有后续冲销，不能移动到其他账期、资源池或用户")
		}
	}
	var dstWithout int64
	_ = s.DB.QueryRow(`SELECT coalesce(sum(amount_nano_usd),0) FROM manual_usage_adjustments WHERE cycle_id = ? AND pool_id = ? AND telegram_user_id = ? AND id != ?`,
		targetCycle.ID, poolID, userID, adjID).Scan(&dstWithout)
	if dstWithout+amountNano < 0 {
		return 0, errBilling("更新后会导致目标补录余额为负数")
	}

	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE manual_usage_adjustments SET cycle_id = ?, pool_id = ?, group_id = ?, telegram_user_id = ?, amount_nano_usd = ?, reason = ?, updated_at_ms = ? WHERE id = ?`,
		targetCycle.ID, poolID, resolvedGID, userID, amountNano, norm, now, adjID); err != nil {
		return 0, err
	}
	s.invalidateCyclePreviewsTx(tx, []int64{oldCycleID, targetCycle.ID})
	_, _ = operatorType, operatorID
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return adjID, nil
}

func (s *Service) CreatePool(name, authPat, modelPat string, priority int) (int64, error) {
	if !versionNameRe.MatchString(name) {
		return 0, errBilling("pool name must use letters, numbers, dot, underscore, or hyphen")
	}
	for _, p := range []string{authPat, modelPat} {
		if p != "" {
			if _, err := regexp.Compile(p); err != nil {
				return 0, errBilling("invalid pool regular expression: " + err.Error())
			}
		}
	}
	var ex int
	if s.DB.QueryRow(`SELECT 1 FROM resource_pools WHERE name = ?`, name).Scan(&ex) == nil {
		return 0, errBilling("pool already exists")
	}
	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`INSERT INTO resource_pools (name, active, created_at_ms) VALUES (?, 1, ?)`, name, now)
	if err != nil {
		return 0, err
	}
	pid, _ := res.LastInsertId()
	if _, err := tx.Exec(`INSERT INTO pool_assignment_rules (pool_id, priority, auth_index_pattern, model_pattern, active) VALUES (?, ?, ?, ?, 1)`,
		pid, priority, nullableStr(authPat), nullableStr(modelPat)); err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return pid, nil
}

func (s *Service) CreateGradientRule(name, description string, tiersRaw []domain.TierRaw, reason string) (int64, error) {
	norm := strings.TrimSpace(name)
	if !versionNameRe.MatchString(norm) {
		return 0, errBilling("规则名称只能使用字母、数字、点、下划线或短横线")
	}
	if strings.TrimSpace(reason) == "" {
		return 0, errBilling("创建梯度规则必须填写原因")
	}
	specs, _, err := domain.CanonicalTiers(tiersRaw)
	if err != nil {
		return 0, errBilling("梯度区间必须从 0 开始、连续递增，且最后一段上限为空")
	}
	var ex int
	if s.DB.QueryRow(`SELECT 1 FROM gradient_rules WHERE name = ?`, norm).Scan(&ex) == nil {
		return 0, errBilling("梯度规则名称已存在")
	}
	tiersJSON, _ := json.Marshal(specs)
	now := db.NowMs()
	res, err := s.DB.Exec(`INSERT INTO gradient_rules (name, description, tiers_json, active, created_at_ms, updated_at_ms) VALUES (?, ?, ?, 1, ?, ?)`,
		norm, nullableStr(description), string(tiersJSON), now, now)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	_ = reason
	return id, nil
}

func (s *Service) UpdateGradientRule(ruleID int64, name, description string, tiersRaw []domain.TierRaw, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errBilling("修改梯度规则必须填写原因")
	}
	norm := strings.TrimSpace(name)
	if !versionNameRe.MatchString(norm) {
		return errBilling("规则名称只能使用字母、数字、点、下划线或短横线")
	}
	specs, _, err := domain.CanonicalTiers(tiersRaw)
	if err != nil {
		return errBilling("梯度区间必须从 0 开始、连续递增，且最后一段上限为空")
	}
	var active int
	if err := s.DB.QueryRow(`SELECT active FROM gradient_rules WHERE id = ?`, ruleID).Scan(&active); err != nil || active == 0 {
		return errBilling("梯度规则不存在")
	}
	var dup int
	if s.DB.QueryRow(`SELECT 1 FROM gradient_rules WHERE name = ? AND id != ?`, norm, ruleID).Scan(&dup) == nil {
		return errBilling("梯度规则名称已存在")
	}
	tiersJSON, _ := json.Marshal(specs)
	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE gradient_rules SET name = ?, description = ?, tiers_json = ?, updated_at_ms = ? WHERE id = ?`,
		norm, nullableStr(description), string(tiersJSON), now, ruleID); err != nil {
		return err
	}
	_, _ = tx.Exec(`UPDATE billing_cycles SET tiers_json = ? WHERE gradient_rule_id = ? AND status != 'closed'`, string(tiersJSON), ruleID)
	_, _ = tx.Exec(`UPDATE cycle_groups SET tiers_json = ? WHERE gradient_rule_id = ? AND cycle_id IN (SELECT id FROM billing_cycles WHERE status != 'closed')`, string(tiersJSON), ruleID)
	cRows, _ := tx.Query(`SELECT id FROM billing_cycles WHERE status != 'closed' AND (gradient_rule_id = ? OR id IN (SELECT cycle_id FROM cycle_groups WHERE gradient_rule_id = ?))`, ruleID, ruleID)
	var cids []int64
	if cRows != nil {
		for cRows.Next() {
			var cid int64
			if cRows.Scan(&cid) == nil {
				cids = append(cids, cid)
			}
		}
		cRows.Close()
	}
	s.invalidateCyclePreviewsTx(tx, cids)
	_ = reason
	return tx.Commit()
}

func (s *Service) DeleteGradientRule(ruleID int64, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errBilling("删除梯度规则必须填写原因")
	}
	var active int
	if err := s.DB.QueryRow(`SELECT active FROM gradient_rules WHERE id = ?`, ruleID).Scan(&active); err != nil || active == 0 {
		return errBilling("梯度规则不存在")
	}
	var cnt int
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM billing_cycles WHERE gradient_rule_id = ? AND status != 'closed'`, ruleID).Scan(&cnt)
	if cnt > 0 {
		return errBilling("梯度规则仍被未关闭账期使用")
	}
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM upstream_account_groups WHERE gradient_rule_id = ?`, ruleID).Scan(&cnt)
	if cnt > 0 {
		return errBilling("梯度规则仍被上游账号分组使用")
	}
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM cycle_groups cg JOIN billing_cycles c ON c.id = cg.cycle_id WHERE cg.gradient_rule_id = ? AND c.status != 'closed'`, ruleID).Scan(&cnt)
	if cnt > 0 {
		return errBilling("梯度规则仍被未关闭账期的上游分组使用")
	}
	now := db.NowMs()
	_, err := s.DB.Exec(`UPDATE gradient_rules SET active = 0, updated_at_ms = ? WHERE id = ?`, now, ruleID)
	if err != nil {
		return err
	}
	return nil
}

func (s *Service) CreateUpstreamGroup(name string, gradientRuleID int64, reason string) (int64, error) {
	norm := strings.TrimSpace(name)
	if !versionNameRe.MatchString(norm) {
		return 0, errBilling("分组名称只能使用字母、数字、点、下划线或短横线")
	}
	if strings.TrimSpace(reason) == "" {
		return 0, errBilling("创建上游分组必须填写原因")
	}
	var ex int
	if s.DB.QueryRow(`SELECT 1 FROM upstream_account_groups WHERE name = ?`, norm).Scan(&ex) == nil {
		return 0, errBilling("上游分组名称已存在")
	}
	var gAct int
	if err := s.DB.QueryRow(`SELECT active FROM gradient_rules WHERE id = ?`, gradientRuleID).Scan(&gAct); err != nil || gAct == 0 {
		return 0, errBilling("梯度规则不存在或已停用")
	}
	now := db.NowMs()
	res, err := s.DB.Exec(`INSERT INTO upstream_account_groups (name, is_default, gradient_rule_id, created_at_ms, updated_at_ms) VALUES (?, 0, ?, ?, ?)`,
		norm, gradientRuleID, now, now)
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	return id, nil
}

func (s *Service) UpdateUpstreamGroup(groupID int64, name string, gradientRuleID int64, reason string) error {
	norm := strings.TrimSpace(name)
	if !versionNameRe.MatchString(norm) {
		return errBilling("分组名称只能使用字母、数字、点、下划线或短横线")
	}
	if strings.TrimSpace(reason) == "" {
		return errBilling("修改上游分组必须填写原因")
	}
	var curName string
	var isDef int
	if err := s.DB.QueryRow(`SELECT name, is_default FROM upstream_account_groups WHERE id = ?`, groupID).Scan(&curName, &isDef); err != nil {
		return errBilling("上游分组不存在")
	}
	if isDef != 0 && norm != curName {
		return errBilling("默认上游分组不能改名")
	}
	var dup int
	if s.DB.QueryRow(`SELECT 1 FROM upstream_account_groups WHERE name = ? AND id != ?`, norm, groupID).Scan(&dup) == nil {
		return errBilling("上游分组名称已存在")
	}
	var gAct int
	var tiersJSON string
	if err := s.DB.QueryRow(`SELECT active, tiers_json FROM gradient_rules WHERE id = ?`, gradientRuleID).Scan(&gAct, &tiersJSON); err != nil || gAct == 0 {
		return errBilling("梯度规则不存在或已停用")
	}
	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE upstream_account_groups SET name = ?, gradient_rule_id = ?, updated_at_ms = ? WHERE id = ?`, norm, gradientRuleID, now, groupID); err != nil {
		return err
	}
	_, _ = tx.Exec(`UPDATE cycle_groups SET group_name = ?, gradient_rule_id = ?, tiers_json = ? WHERE group_id = ? AND cycle_id IN (SELECT id FROM billing_cycles WHERE status != 'closed')`,
		norm, gradientRuleID, tiersJSON, groupID)
	cRows, _ := tx.Query(`SELECT cg.cycle_id FROM cycle_groups cg JOIN billing_cycles c ON c.id = cg.cycle_id WHERE cg.group_id = ? AND c.status != 'closed'`, groupID)
	var cids []int64
	if cRows != nil {
		for cRows.Next() {
			var cid int64
			if cRows.Scan(&cid) == nil {
				cids = append(cids, cid)
			}
		}
		cRows.Close()
	}
	s.invalidateCyclePreviewsTx(tx, cids)
	_ = reason
	return tx.Commit()
}

func (s *Service) DeleteUpstreamGroup(groupID int64, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errBilling("删除上游分组必须填写原因")
	}
	var isDef int
	var name string
	if err := s.DB.QueryRow(`SELECT name, is_default FROM upstream_account_groups WHERE id = ?`, groupID).Scan(&name, &isDef); err != nil {
		return errBilling("上游分组不存在")
	}
	if isDef != 0 {
		return errBilling("默认上游分组不能删除")
	}
	var cnt int
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM upstream_account_configs WHERE group_id = ?`, groupID).Scan(&cnt)
	if cnt > 0 {
		return errBilling("上游分组仍有账号，不能删除")
	}
	_ = s.DB.QueryRow(`SELECT COUNT(*) FROM cycle_groups cg JOIN billing_cycles c ON c.id = cg.cycle_id WHERE cg.group_id = ? AND c.status != 'closed'`, groupID).Scan(&cnt)
	if cnt > 0 {
		return errBilling("上游分组仍被未关闭账期使用")
	}
	if _, err := s.DB.Exec(`DELETE FROM upstream_account_groups WHERE id = ?`, groupID); err != nil {
		return err
	}
	return nil
}

type AccountBillingInput struct {
	GroupID           int64
	SubscriptionMode  string
	PeriodStart       string
	PeriodEnd         string
	RecurringUnit     string
	RecurringInterval *int
	PeriodCostCents   *int64
	RatePPM           *int64
	Reason            string
}

func (s *Service) ConfigureAccountBilling(accountID string, in AccountBillingInput) (map[string]any, error) {
	if strings.TrimSpace(in.Reason) == "" {
		return nil, errBilling("修改上游账号计费配置必须填写原因")
	}
	files, err := s.CPA.UpstreamChannels()
	if err != nil {
		return nil, errDep("CPA 上游账号服务不可用")
	}
	var identity map[string]any
	for _, f := range files {
		if strVal(f["id"]) == accountID {
			identity = f
			break
		}
	}
	if identity == nil {
		return nil, errBilling("上游账号不存在或已失效")
	}
	authType, err := upstreamAuthType(identity)
	if err != nil {
		return nil, err
	}
	var startMs, endMs *int64
	if strings.TrimSpace(in.PeriodStart) != "" {
		v, err := s.parseLocalTimeMs(in.PeriodStart)
		if err != nil {
			return nil, errBilling("订阅开始时间格式无效")
		}
		startMs = &v
	}
	if strings.TrimSpace(in.PeriodEnd) != "" {
		v, err := s.parseLocalTimeMs(in.PeriodEnd)
		if err != nil {
			return nil, errBilling("订阅结束时间格式无效")
		}
		endMs = &v
	}
	mode := strings.TrimSpace(in.SubscriptionMode)
	unit := strings.TrimSpace(in.RecurringUnit)
	interval := in.RecurringInterval

	if authType == "oauth" {
		if in.RatePPM != nil {
			return nil, errBilling("OAuth 账号不能配置 API key 费率")
		}
		if mode != "one_time" && mode != "recurring" {
			return nil, errBilling("OAuth 账号必须配置一次性或循环订阅")
		}
		if startMs == nil || in.PeriodCostCents == nil || *in.PeriodCostCents < 0 {
			return nil, errBilling("OAuth 账号必须配置订阅开始时间和非负周期成本")
		}
		if mode == "one_time" {
			if endMs == nil || *endMs <= *startMs {
				return nil, errBilling("一次性订阅必须配置晚于开始时间的结束时间")
			}
			unit = ""
			interval = nil
		} else {
			if unit == "" {
				unit = "month"
			}
			iv := 1
			if interval != nil {
				iv = *interval
			}
			interval = &iv
			if (unit != "month" && unit != "day") || iv < 1 {
				return nil, errBilling("循环订阅周期无效")
			}
			if endMs != nil && *endMs <= *startMs {
				return nil, errBilling("循环订阅结束时间必须晚于开始时间")
			}
		}
	} else {
		if mode != "" || startMs != nil || endMs != nil || in.PeriodCostCents != nil {
			return nil, errBilling("API key 账号只配置分组和人民币/USD 费率")
		}
		if in.RatePPM == nil || *in.RatePPM < 0 {
			return nil, errBilling("API key 账号必须配置非负人民币/USD 费率")
		}
		unit = ""
		interval = nil
	}

	var groupName string
	if err := s.DB.QueryRow(`SELECT name FROM upstream_account_groups WHERE id = ?`, in.GroupID).Scan(&groupName); err != nil {
		return nil, errBilling("上游分组不存在")
	}
	now := db.NowMs()
	_, err = s.DB.Exec(`
		INSERT INTO upstream_account_configs (account_id, group_id, subscription_mode, period_start_at_ms, period_end_at_ms, recurring_unit, recurring_interval, period_cost_cents, rate_ppm, updated_at_ms)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (account_id) DO UPDATE SET
			group_id = excluded.group_id, subscription_mode = excluded.subscription_mode,
			period_start_at_ms = excluded.period_start_at_ms, period_end_at_ms = excluded.period_end_at_ms,
			recurring_unit = excluded.recurring_unit, recurring_interval = excluded.recurring_interval,
			period_cost_cents = excluded.period_cost_cents, rate_ppm = excluded.rate_ppm, updated_at_ms = excluded.updated_at_ms`,
		accountID, in.GroupID, nullableStr(mode), startMs, endMs, nullableStr(unit), interval, in.PeriodCostCents, in.RatePPM, now)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"account_id": accountID, "group_id": in.GroupID, "group_name": groupName,
		"subscription_mode": nullableStr(mode), "period_cost_cents": in.PeriodCostCents, "rate_ppm": in.RatePPM,
	}, nil
}

type UpstreamCostInput struct {
	AccountID      string
	GroupID        *int64
	FixedCostCents *int64
	RatePPM        *int64
}

func (s *Service) resolveUpstreamCosts(configs []UpstreamCostInput, existing []map[string]any, cycleStartMs, cycleEndMs int64) ([]upstreamCostRow, error) {
	if len(configs) == 0 {
		return nil, errBilling("至少需要配置一个上游账号成本")
	}
	files, err := s.CPA.UpstreamChannels()
	if err != nil {
		return nil, errDep("CPA 上游账号服务不可用，无法冻结账期成本配置")
	}
	byID := make(map[string]map[string]any)
	for _, f := range files {
		byID[strVal(f["id"])] = f
	}
	existingIDs := make(map[string]bool)
	for _, ex := range existing {
		id := strVal(ex["id"])
		existingIDs[id] = true
		if _, ok := byID[id]; !ok {
			byID[id] = ex
		}
	}
	configuredSet := make(map[string]bool)
	for _, cfg := range configs {
		configuredSet[strings.TrimSpace(cfg.AccountID)] = true
	}
	var missing []string
	for id, item := range byID {
		if id != "" && strings.TrimSpace(strVal(item["auth_index"])) != "" && !boolVal(item["disabled"]) && !boolVal(item["unavailable"]) {
			if !configuredSet[id] {
				missing = append(missing, id)
			}
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		return nil, errBilling("以下有效上游账号尚未配置成本：" + strings.Join(missing, ", "))
	}

	type storedCfg struct {
		GroupID           int64
		SubMode, RecUnit  string
		PeriodStart       *int64
		PeriodEnd         *int64
		RecInterval       int
		PeriodCostCents   *int64
		RatePPM           *int64
	}
	acctConfigs := make(map[string]storedCfg)
	acRows, _ := s.DB.Query(`SELECT account_id, group_id, coalesce(subscription_mode,''), period_start_at_ms, period_end_at_ms, coalesce(recurring_unit,''), coalesce(recurring_interval,0), period_cost_cents, rate_ppm FROM upstream_account_configs`)
	if acRows != nil {
		for acRows.Next() {
			var aid string
			var sc storedCfg
			var ps, pe, pc, rp sql.NullInt64
			if acRows.Scan(&aid, &sc.GroupID, &sc.SubMode, &ps, &pe, &sc.RecUnit, &sc.RecInterval, &pc, &rp) == nil {
				if ps.Valid {
					v := ps.Int64
					sc.PeriodStart = &v
				}
				if pe.Valid {
					v := pe.Int64
					sc.PeriodEnd = &v
				}
				if pc.Valid {
					v := pc.Int64
					sc.PeriodCostCents = &v
				}
				if rp.Valid {
					v := rp.Int64
					sc.RatePPM = &v
				}
				acctConfigs[aid] = sc
			}
		}
		acRows.Close()
	}

	groups := make(map[int64]string)
	var defGroupID int64
	var defGroupName string
	gRows, _ := s.DB.Query(`SELECT id, name, is_default FROM upstream_account_groups`)
	if gRows != nil {
		for gRows.Next() {
			var id int64
			var name string
			var isDef int
			if gRows.Scan(&id, &name, &isDef) == nil {
				groups[id] = name
				if isDef != 0 {
					defGroupID = id
					defGroupName = name
				}
			}
		}
		gRows.Close()
	}

	seen := make(map[string]bool)
	var resolved []upstreamCostRow
	for _, cfg := range configs {
		aid := strings.TrimSpace(cfg.AccountID)
		identity, ok := byID[aid]
		if aid == "" || !ok {
			return nil, errBilling("CPA 上游账号不存在或已失效：" + aid)
		}
		if !existingIDs[aid] && (boolVal(identity["disabled"]) || boolVal(identity["unavailable"])) {
			return nil, errBilling("已停用的上游账号不能配置新账期成本：" + aid)
		}
		if seen[aid] {
			return nil, errBilling("上游账号成本重复配置：" + aid)
		}
		seen[aid] = true
		ai := strings.TrimSpace(strVal(identity["auth_index"]))
		if ai == "" {
			return nil, errBilling("CPA 上游账号缺少 auth_index：" + aid)
		}
		authType, err := upstreamAuthType(identity)
		if err != nil {
			return nil, err
		}
		stored, hasStored := acctConfigs[aid]
		gid := defGroupID
		gname := defGroupName
		if cfg.GroupID != nil {
			if gn, ok := groups[*cfg.GroupID]; ok {
				gid = *cfg.GroupID
				gname = gn
			}
		} else if hasStored {
			if gn, ok := groups[stored.GroupID]; ok {
				gid = stored.GroupID
				gname = gn
			}
		}

		var fixedPtr, ratePtr *int64
		var subMode, recUnit string
		var recInt int
		var ps, pe, pc *int64
		if cfg.FixedCostCents != nil {
			v := *cfg.FixedCostCents
			fixedPtr = &v
		}
		if cfg.RatePPM != nil {
			v := *cfg.RatePPM
			ratePtr = &v
		}
		if hasStored {
			subMode, recUnit, recInt = stored.SubMode, stored.RecUnit, stored.RecInterval
			ps, pe, pc = stored.PeriodStart, stored.PeriodEnd, stored.PeriodCostCents
		}

		if authType == "oauth" {
			if ratePtr != nil {
				return nil, errBilling("OAuth 账号不能配置 API key 费率：" + aid)
			}
			if (subMode == "one_time" || subMode == "recurring") && pc != nil && ps != nil {
				fc, err := domain.ProrateSubscriptionCost(subMode, *pc, *ps, pe, recUnit, recInt, cycleStartMs, cycleEndMs, s.Settings.Location)
				if err != nil {
					return nil, errBilling(fmt.Sprintf("上游账号 %s 的订阅周期无效：%v", aid, err))
				}
				fixedPtr = &fc
			} else if fixedPtr != nil && *fixedPtr >= 0 {
				subMode, recUnit, recInt = "", "", 0
				ps, pe, pc = nil, nil, nil
			} else {
				return nil, errBilling("OAuth 账号必须配置订阅周期或非负固定成本：" + aid)
			}
		} else {
			if fixedPtr != nil {
				return nil, errBilling("API key 账号不能配置 OAuth 固定成本：" + aid)
			}
			if ratePtr == nil && hasStored && stored.RatePPM != nil {
				v := *stored.RatePPM
				ratePtr = &v
			}
			if ratePtr == nil || *ratePtr < 0 {
				return nil, errBilling("API key 账号必须配置非负人民币/USD 费率：" + aid)
			}
			subMode, recUnit, recInt = "", "", 0
			ps, pe, pc = nil, nil, nil
		}

		acctName := strVal(anyFirst(identity["label"], identity["name"], identity["account"], identity["email"]))
		if acctName == "" {
			acctName = "上游账号 " + aid
		}
		if len([]rune(acctName)) > 200 {
			acctName = string([]rune(acctName)[:200])
		}
		gCopy := gid
		resolved = append(resolved, upstreamCostRow{
			AccountID: aid, AuthIndex: ai, AccountName: acctName, AuthType: authType,
			FixedCostCents: fixedPtr, RatePPM: ratePtr, GroupID: &gCopy, GroupName: gname,
			SubscriptionMode: subMode, PeriodStartAtMs: ps, PeriodEndAtMs: pe,
			RecurringUnit: recUnit, RecurringInterval: recInt, PeriodCostCents: pc,
		})
	}
	return resolved, nil
}

func (s *Service) replaceCycleGroupSnapshotsTx(tx *sql.Tx, cycleID int64, groupIDs map[int64]bool) error {
	if _, err := tx.Exec(`DELETE FROM cycle_groups WHERE cycle_id = ?`, cycleID); err != nil {
		return err
	}
	for gid := range groupIDs {
		var name string
		var isDef int
		var gradID int64
		var tiersJSON string
		err := tx.QueryRow(`
			SELECT g.name, g.is_default, g.gradient_rule_id, r.tiers_json
			FROM upstream_account_groups g
			JOIN gradient_rules r ON r.id = g.gradient_rule_id
			WHERE g.id = ?`, gid).Scan(&name, &isDef, &gradID, &tiersJSON)
		if err != nil {
			return errBilling("上游账号分组不存在")
		}
		if _, err := tx.Exec(`
			INSERT INTO cycle_groups (cycle_id, group_id, group_name, gradient_rule_id, tiers_json, is_default)
			VALUES (?, ?, ?, ?, ?, ?)`, cycleID, gid, name, gradID, tiersJSON, isDef); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) CreateCycle(name, start, end string, fixedCostCents int64, waiver string, gradRuleID *int64, upstreamInputs []UpstreamCostInput, operatorType, operatorID string) error {
	if !versionNameRe.MatchString(name) {
		return errBilling("cycle name must use letters, numbers, dot, underscore, or hyphen")
	}
	if fixedCostCents < 0 {
		return errBilling("fixed cost cannot be negative")
	}
	startMs, err := s.parseLocalTimeMs(start)
	if err != nil {
		return errBilling("cycle time is invalid")
	}
	endMs, err := s.parseLocalTimeMs(end)
	if err != nil || endMs <= startMs {
		return errBilling("cycle end must be after start")
	}
	var ex int
	if s.DB.QueryRow(`SELECT 1 FROM billing_cycles WHERE name = ?`, name).Scan(&ex) == nil {
		return errBilling("billing cycle already exists")
	}
	activeVerID, err := s.activePricingID()
	if err != nil {
		return err
	}
	var resolvedUp []upstreamCostRow
	if upstreamInputs != nil {
		resolvedUp, err = s.resolveUpstreamCosts(upstreamInputs, nil, startMs, endMs)
		if err != nil {
			return err
		}
	}

	var gID int64
	var tiersJSON string
	if gradRuleID != nil {
		var act int
		if err := s.DB.QueryRow(`SELECT active, tiers_json FROM gradient_rules WHERE id = ?`, *gradRuleID).Scan(&act, &tiersJSON); err != nil || act == 0 {
			return errBilling("active gradient rule is missing")
		}
		gID = *gradRuleID
	} else {
		if err := s.DB.QueryRow(`
			SELECT r.id, r.tiers_json
			FROM upstream_account_groups g JOIN gradient_rules r ON r.id = g.gradient_rule_id
			WHERE g.is_default = 1 AND r.active = 1 LIMIT 1`).Scan(&gID, &tiersJSON); err != nil {
			if err := s.DB.QueryRow(`SELECT id, tiers_json FROM gradient_rules WHERE active = 1 ORDER BY id LIMIT 1`).Scan(&gID, &tiersJSON); err != nil {
				return errBilling("active gradient rule is missing")
			}
		}
	}

	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	res, err := tx.Exec(`
		INSERT INTO billing_cycles (name, start_at_ms, end_at_ms, timezone, status, pricing_version_id, gradient_rule_id, tiers_json, data_quality_waiver, created_at_ms)
		VALUES (?, ?, ?, ?, 'open', ?, ?, ?, ?, ?)`,
		name, startMs, endMs, s.Settings.Timezone, activeVerID, gID, tiersJSON, nullableStr(waiver), now)
	if err != nil {
		return err
	}
	cycleID, _ := res.LastInsertId()

	if len(resolvedUp) > 0 {
		gids := make(map[int64]bool)
		for _, u := range resolvedUp {
			if _, err := tx.Exec(`
				INSERT INTO cycle_upstream_costs (cycle_id, account_id, auth_index, account_name, auth_type, fixed_cost_cents, rate_ppm, group_id, group_name, subscription_mode, period_start_at_ms, period_end_at_ms, recurring_unit, recurring_interval, period_cost_cents)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
				cycleID, u.AccountID, u.AuthIndex, u.AccountName, u.AuthType, u.FixedCostCents, u.RatePPM,
				u.GroupID, u.GroupName, nullableStr(u.SubscriptionMode), u.PeriodStartAtMs, u.PeriodEndAtMs,
				nullableStr(u.RecurringUnit), u.RecurringInterval, u.PeriodCostCents); err != nil {
				return err
			}
			if u.GroupID != nil {
				gids[*u.GroupID] = true
			}
		}
		if err := s.replaceCycleGroupSnapshotsTx(tx, cycleID, gids); err != nil {
			return err
		}
	} else {
		var poolID int64
		if err := tx.QueryRow(`SELECT id FROM resource_pools WHERE name = 'default-cpa'`).Scan(&poolID); err != nil {
			return errBilling("default pool is missing")
		}
		if _, err := tx.Exec(`INSERT INTO cycle_pool_costs (cycle_id, pool_id, fixed_cost_cents) VALUES (?, ?, ?)`, cycleID, poolID, fixedCostCents); err != nil {
			return err
		}
	}

	_, _ = operatorType, operatorID
	return tx.Commit()
}

func (s *Service) ConfigureCycle(name string, gradRuleID *int64, upstreamInputs []UpstreamCostInput, reason string) error {
	if strings.TrimSpace(reason) == "" {
		return errBilling("修改账期配置必须填写原因")
	}
	c, err := s.getCycleByName(name)
	if err != nil {
		return err
	}
	if c == nil || c.Status == "closed" {
		return errBilling("账期不存在或已经关闭")
	}
	var existingUp []map[string]any
	curUp, _ := s.loadCycleUpstreamCosts(c.ID)
	for _, u := range curUp {
		existingUp = append(existingUp, map[string]any{
			"id": u.AccountID, "auth_index": u.AuthIndex, "account_type": u.AuthType, "name": u.AccountName,
		})
	}
	resolvedUp, err := s.resolveUpstreamCosts(upstreamInputs, existingUp, c.StartAtMs, c.EndAtMs)
	if err != nil {
		return err
	}
	targetRule := c.GradientRuleID
	if gradRuleID != nil {
		targetRule = *gradRuleID
	}
	var act int
	var tiersJSON string
	if err := s.DB.QueryRow(`SELECT active, tiers_json FROM gradient_rules WHERE id = ?`, targetRule).Scan(&act, &tiersJSON); err != nil || act == 0 {
		return errBilling("梯度规则不存在或已停用")
	}

	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE billing_cycles SET gradient_rule_id = ?, tiers_json = ? WHERE id = ?`, targetRule, tiersJSON, c.ID); err != nil {
		return err
	}
	_, _ = tx.Exec(`DELETE FROM cycle_pool_costs WHERE cycle_id = ?`, c.ID)
	_, _ = tx.Exec(`DELETE FROM cycle_upstream_costs WHERE cycle_id = ?`, c.ID)
	_, _ = tx.Exec(`DELETE FROM cycle_groups WHERE cycle_id = ?`, c.ID)
	gids := make(map[int64]bool)
	for _, u := range resolvedUp {
		if _, err := tx.Exec(`
			INSERT INTO cycle_upstream_costs (cycle_id, account_id, auth_index, account_name, auth_type, fixed_cost_cents, rate_ppm, group_id, group_name, subscription_mode, period_start_at_ms, period_end_at_ms, recurring_unit, recurring_interval, period_cost_cents)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			c.ID, u.AccountID, u.AuthIndex, u.AccountName, u.AuthType, u.FixedCostCents, u.RatePPM,
			u.GroupID, u.GroupName, nullableStr(u.SubscriptionMode), u.PeriodStartAtMs, u.PeriodEndAtMs,
			nullableStr(u.RecurringUnit), u.RecurringInterval, u.PeriodCostCents); err != nil {
			return err
		}
		if u.GroupID != nil {
			gids[*u.GroupID] = true
		}
	}
	if err := s.replaceCycleGroupSnapshotsTx(tx, c.ID, gids); err != nil {
		return err
	}
	s.invalidateCyclePreviewsTx(tx, []int64{c.ID})
	return tx.Commit()
}

func (s *Service) UpdateCycleTime(name, start, end string) error {
	startMs, err := s.parseLocalTimeMs(start)
	if err != nil {
		return errBilling("cycle time is invalid")
	}
	endMs, err := s.parseLocalTimeMs(end)
	if err != nil || endMs <= startMs {
		return errBilling("cycle end must be after start")
	}
	c, err := s.getCycleByName(name)
	if err != nil {
		return err
	}
	if c == nil || c.Status == "closed" {
		return errBilling("cycle is missing or closed")
	}
	tx, err := s.DB.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE billing_cycles SET start_at_ms = ?, end_at_ms = ? WHERE id = ?`, startMs, endMs, c.ID); err != nil {
		return err
	}
	s.invalidateCyclePreviewsTx(tx, []int64{c.ID})
	return tx.Commit()
}

func (s *Service) SyncUpstreamPrices(name, operatorType, operatorID, reason string) (map[string]any, error) {
	if strings.TrimSpace(reason) == "" {
		return nil, errBilling("价格同步必须填写原因")
	}
	// Collect used models from rollups
	usedSet := make(map[string]bool)
	if mRows, err := s.DB.Query(`SELECT DISTINCT model FROM usage_rollups_hourly WHERE model != ''`); err == nil {
		for mRows.Next() {
			var m string
			if mRows.Scan(&m) == nil && strings.TrimSpace(m) != "" {
				usedSet[strings.TrimSpace(m)] = true
			}
		}
		mRows.Close()
	}
	usedModels := sortedKeys(usedSet)
	upstream, err := s.CPAMP.SyncModelPrices(usedModels)
	if err != nil {
		return nil, errDep("CPAMP 上游价格同步失败：" + err.Error())
	}

	versionName := strings.TrimSpace(name)
	if versionName == "" {
		versionName = "cpamp-" + time.Now().In(s.Settings.Location).Format("20060102-150405")
	}
	if !versionNameRe.MatchString(versionName) {
		return nil, errBilling("价格版本名称只能包含字母、数字、点、下划线或短横线")
	}

	cpampDB, err := s.openCPAMP()
	if err != nil {
		return nil, errDep("无法打开 CPAMP 数据库")
	}
	defer cpampDB.Close()

	rows, err := cpampDB.Query(`
		SELECT model, prompt_per_1m, completion_per_1m, cache_read_per_1m, cache_creation_per_1m,
		       coalesce(source,''), coalesce(raw_json,''),
		       coalesce(prompt_configured,1), coalesce(completion_configured,1),
		       coalesce(cache_read_configured,0), coalesce(cache_creation_configured,0)
		FROM model_prices ORDER BY model`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var nextRules []*domain.ModelPriceRule
	for rows.Next() {
		var model, src, rawJSON string
		var p1m, c1m, cr1m, cc1m float64
		var pCfg, cCfg, crCfg, ccCfg int
		if err := rows.Scan(&model, &p1m, &c1m, &cr1m, &cc1m, &src, &rawJSON, &pCfg, &cCfg, &crCfg, &ccCfg); err != nil {
			return nil, err
		}
		inR, _ := domain.NanoRateFromPerMillion(strconv.FormatFloat(p1m, 'f', -1, 64))
		outR, _ := domain.NanoRateFromPerMillion(strconv.FormatFloat(c1m, 'f', -1, 64))
		crR, _ := domain.NanoRateFromPerMillion(strconv.FormatFloat(cr1m, 'f', -1, 64))
		ccR, _ := domain.NanoRateFromPerMillion(strconv.FormatFloat(cc1m, 'f', -1, 64))
		rule := &domain.ModelPriceRule{
			Model: model, InputNanoPerToken: inR, OutputNanoPerToken: outR,
			CacheReadNanoPerToken: crR, CacheCreationNanoPerToken: ccR,
			InputConfigured: pCfg != 0, OutputConfigured: cCfg != 0,
			CacheReadConfigured: crCfg != 0, CacheCreationConfigured: ccCfg != 0,
			RawJSON: rawJSON,
		}
		if err := domain.ParseCPAMPContextRules(src, rawJSON, inR, outR, crR, ccR, rule); err != nil {
			return nil, errBilling(fmt.Sprintf("CPAMP 模型 %s 价格无效：%v", model, err))
		}
		nextRules = append(nextRules, rule)
	}
	if len(nextRules) == 0 {
		return nil, errBilling("CPAMP model_prices is empty")
	}

	s.writeMu.Lock()
	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	defer tx.Rollback()

	var ex int
	if tx.QueryRow(`SELECT 1 FROM pricing_versions WHERE name = ?`, versionName).Scan(&ex) == nil {
		s.writeMu.Unlock()
		return nil, errBilling("pricing version already exists")
	}
	if _, err := tx.Exec(`UPDATE pricing_versions SET status = 'retired' WHERE status = 'active'`); err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	res, err := tx.Exec(`INSERT INTO pricing_versions (name, status, source, created_at_ms, activated_at_ms) VALUES (?, 'active', 'CPAMP model_prices snapshot', ?, ?)`,
		versionName, now, now)
	if err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	newVerID, _ := res.LastInsertId()
	if err := insertPriceRulesTx(tx, newVerID, nextRules); err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	_, _ = tx.Exec(`UPDATE billing_cycles SET pricing_version_id = ? WHERE status != 'closed'`, newVerID)
	cRows, _ := tx.Query(`SELECT id FROM billing_cycles WHERE status != 'closed'`)
	var openIDs []int64
	if cRows != nil {
		for cRows.Next() {
			var cid int64
			if cRows.Scan(&cid) == nil {
				openIDs = append(openIDs, cid)
			}
		}
		cRows.Close()
	}
	s.invalidateCyclePreviewsTx(tx, openIDs)
	_, _, _ = operatorType, operatorID, reason
	if err := tx.Commit(); err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	s.writeMu.Unlock()

	rated, err := s.RerateOpenCycles()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"version_id":    newVerID,
		"name":          versionName,
		"source":        upstream["source"],
		"sources":       upstream["sources"],
		"imported":      upstream["imported"],
		"skipped":       upstream["skipped"],
		"unmatched":     upstream["unmatched"],
		"rated_events":  rated,
		"rating_status": "completed",
	}, nil
}

func (s *Service) UpdatePricingRule(model string, rule *domain.ModelPriceRule, versionName, reason, operatorType, operatorID string) (map[string]any, error) {
	model = strings.TrimSpace(model)
	reason = strings.TrimSpace(reason)
	if model == "" || len(model) > 160 {
		return nil, errBilling("模型名称无效")
	}
	if reason == "" {
		return nil, errBilling("手动调整价格必须填写原因")
	}
	reqName := strings.TrimSpace(versionName)
	if reqName != "" && !versionNameRe.MatchString(reqName) {
		return nil, errBilling("价格版本名称只能包含字母、数字、点、下划线或短横线")
	}

	s.writeMu.Lock()
	activeID, err := s.activePricingID()
	if err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	curRules, err := s.loadPriceRules(activeID)
	if err != nil {
		s.writeMu.Unlock()
		return nil, err
	}

	candName := reqName
	if candName == "" {
		base := "manual-" + time.Now().In(s.Settings.Location).Format("20060102-150405")
		candName = base
		for suffix := 2; ; suffix++ {
			var ex int
			if s.DB.QueryRow(`SELECT 1 FROM pricing_versions WHERE name = ?`, candName).Scan(&ex) != nil {
				break
			}
			candName = fmt.Sprintf("%s-%d", base, suffix)
		}
	} else {
		var ex int
		if s.DB.QueryRow(`SELECT 1 FROM pricing_versions WHERE name = ?`, candName).Scan(&ex) == nil {
			s.writeMu.Unlock()
			return nil, errBilling("价格版本名称已存在")
		}
	}

	rule.Model = model
	rule.InputConfigured = true
	rule.OutputConfigured = true
	rule.CacheReadConfigured = true
	rule.CacheCreationConfigured = true
	if rule.LongInputMultiplierPPM == 0 {
		rule.LongInputMultiplierPPM = 1_000_000
	}
	if rule.LongOutputMultiplierPPM == 0 {
		rule.LongOutputMultiplierPPM = 1_000_000
	}
	curRules[model] = rule

	var nextList []*domain.ModelPriceRule
	for _, r := range curRules {
		nextList = append(nextList, r)
	}

	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(`UPDATE pricing_versions SET status = 'retired' WHERE status = 'active'`); err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	res, err := tx.Exec(`INSERT INTO pricing_versions (name, status, source, created_at_ms, activated_at_ms) VALUES (?, 'active', 'manual adjustment', ?, ?)`,
		candName, now, now)
	if err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	newVerID, _ := res.LastInsertId()
	if err := insertPriceRulesTx(tx, newVerID, nextList); err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	_, _ = tx.Exec(`UPDATE billing_cycles SET pricing_version_id = ? WHERE status != 'closed'`, newVerID)
	cRows, _ := tx.Query(`SELECT id, name FROM billing_cycles WHERE status != 'closed'`)
	var openIDs []int64
	var openNames []string
	if cRows != nil {
		for cRows.Next() {
			var cid int64
			var cn string
			if cRows.Scan(&cid, &cn) == nil {
				openIDs = append(openIDs, cid)
				openNames = append(openNames, cn)
			}
		}
		cRows.Close()
	}
	s.invalidateCyclePreviewsTx(tx, openIDs)
	_, _ = operatorType, operatorID
	if err := tx.Commit(); err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	s.writeMu.Unlock()

	rated, err := s.RerateOpenCycles()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"version_id":    newVerID,
		"name":          candName,
		"source":        "manual adjustment",
		"model":         model,
		"cycles":        openNames,
		"rated_events":  rated,
		"rating_status": "completed",
	}, nil
}

// SetModelMultiplier updates the persistent per-model billing multiplier and rerates open cycles.
func (s *Service) SetModelMultiplier(model, multiplier, reason, operatorType, operatorID string) (map[string]any, error) {
	model = strings.TrimSpace(model)
	reason = strings.TrimSpace(reason)
	if model == "" || len(model) > 160 {
		return nil, errBilling("模型名称无效")
	}
	if reason == "" {
		return nil, errBilling("设置模型倍率必须填写原因")
	}
	multStr := strings.TrimSpace(multiplier)
	if multStr == "" {
		multStr = "1"
	}
	multPPM, err := ParseMultiplierToPPM(multStr, "模型倍率")
	if err != nil {
		return nil, err
	}

	s.writeMu.Lock()
	now := db.NowMs()
	tx, err := s.DB.Begin()
	if err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	defer tx.Rollback()

	if multPPM == 1_000_000 {
		if _, err := tx.Exec(`DELETE FROM model_multipliers WHERE model = ?`, model); err != nil {
			s.writeMu.Unlock()
			return nil, err
		}
	} else {
		if _, err := tx.Exec(`
			INSERT INTO model_multipliers (model, multiplier_ppm, updated_at_ms)
			VALUES (?, ?, ?)
			ON CONFLICT(model) DO UPDATE SET
				multiplier_ppm = excluded.multiplier_ppm,
				updated_at_ms = excluded.updated_at_ms`,
			model, multPPM, now); err != nil {
			s.writeMu.Unlock()
			return nil, err
		}
	}

	cRows, _ := tx.Query(`SELECT id, name FROM billing_cycles WHERE status != 'closed'`)
	var openIDs []int64
	var openNames []string
	if cRows != nil {
		for cRows.Next() {
			var cid int64
			var cn string
			if cRows.Scan(&cid, &cn) == nil {
				openIDs = append(openIDs, cid)
				openNames = append(openNames, cn)
			}
		}
		cRows.Close()
	}
	s.invalidateCyclePreviewsTx(tx, openIDs)
	_, _, _ = operatorType, operatorID, reason
	if err := tx.Commit(); err != nil {
		s.writeMu.Unlock()
		return nil, err
	}
	s.writeMu.Unlock()

	rated, err := s.RerateOpenCycles()
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"model":          model,
		"multiplier_ppm": multPPM,
		"multiplier":     domain.FormatPlainDecimal(multPPM, 6),
		"cycles":         openNames,
		"rated_events":   rated,
		"rating_status":  "completed",
	}, nil
}

func insertPriceRulesTx(tx *sql.Tx, versionID int64, rules []*domain.ModelPriceRule) error {
	stmt, err := tx.Prepare(`
		INSERT INTO model_price_rules (
			pricing_version_id, model, input_nano_per_token, output_nano_per_token,
			cache_read_nano_per_token, cache_creation_nano_per_token,
			priority_input_nano_per_token, priority_output_nano_per_token,
			priority_cache_read_nano_per_token, priority_cache_creation_nano_per_token,
			flex_input_nano_per_token, flex_output_nano_per_token,
			flex_cache_read_nano_per_token, flex_cache_creation_nano_per_token,
			long_threshold_tokens, long_input_multiplier_ppm, long_output_multiplier_ppm,
			context_tiers_json, input_configured, output_configured, cache_read_configured, cache_creation_configured, raw_json
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`)
	if err != nil {
		return err
	}
	defer stmt.Close()
	btoi := func(b bool) int {
		if b {
			return 1
		}
		return 0
	}
	for _, r := range rules {
		if _, err := stmt.Exec(
			versionID, r.Model, r.InputNanoPerToken, r.OutputNanoPerToken,
			r.CacheReadNanoPerToken, r.CacheCreationNanoPerToken,
			r.PriorityInputNano, r.PriorityOutputNano, r.PriorityCacheReadNano, r.PriorityCacheCreationNano,
			r.FlexInputNano, r.FlexOutputNano, r.FlexCacheReadNano, r.FlexCacheCreationNano,
			r.LongThresholdTokens, r.LongInputMultiplierPPM, r.LongOutputMultiplierPPM,
			nullableStr(r.ContextTiersJSON), btoi(r.InputConfigured), btoi(r.OutputConfigured),
			btoi(r.CacheReadConfigured), btoi(r.CacheCreationConfigured), nullableStr(r.RawJSON),
		); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) AdminSnapshot() (map[string]any, error) {
	usersMap, err := s.loadUsersMap()
	if err != nil {
		return nil, err
	}
	activeKeyCounts := make(map[int64]int)
	keysOut := []map[string]any{}
	keysByID := make(map[int64]string)
	kRows, err := s.DB.Query(`SELECT id, masked_value, coalesce(display_name,''), status, current_owner_id, present_in_cpa, last_seen_in_cpa_at_ms, billing_multiplier_ppm, created_at_ms, revoked_at_ms FROM api_keys ORDER BY id`)
	if err != nil {
		return nil, err
	}
	for kRows.Next() {
		var id, cr int64
		var masked, name, st string
		var ownerID, lastSeen, mult, rev sql.NullInt64
		var present int
		if err := kRows.Scan(&id, &masked, &name, &st, &ownerID, &present, &lastSeen, &mult, &cr, &rev); err != nil {
			kRows.Close()
			return nil, err
		}
		keysByID[id] = masked
		var ownerPtr *int64
		ownerLabel := "未绑定"
		if ownerID.Valid {
			v := ownerID.Int64
			ownerPtr = &v
			if st == "active" {
				activeKeyCounts[v]++
			}
			if u := usersMap[v]; u != nil {
				ownerLabel = u.DisplayName()
			} else {
				ownerLabel = strconv.FormatInt(v, 10)
			}
		}
		var lsPtr, revPtr, multPtr *int64
		var multStr any
		if lastSeen.Valid {
			v := lastSeen.Int64
			lsPtr = &v
		}
		if rev.Valid {
			v := rev.Int64
			revPtr = &v
		}
		if mult.Valid {
			v := mult.Int64
			multPtr = &v
			multStr = domain.FormatPlainDecimal(v, 6)
		}
		keysOut = append(keysOut, map[string]any{
			"id": id, "masked": masked, "name": nullableStr(name), "status": st,
			"owner_id": ownerPtr, "owner": ownerLabel, "present_in_cpa": present != 0,
			"last_seen_in_cpa_at":    s.isoTimestamp(lsPtr),
			"billing_multiplier_ppm": multPtr, "billing_multiplier": multStr,
			"billing_profile_editable": ownerPtr == nil,
			"created_at":               s.formatTimestampVal(cr),
			"revoked_at":               s.formatTimestamp(revPtr),
		})
	}
	kRows.Close()

	var usersOut []map[string]any
	var uids []int64
	for uid := range usersMap {
		uids = append(uids, uid)
	}
	sort.Slice(uids, func(i, j int) bool { return uids[i] < uids[j] })
	for _, uid := range uids {
		u := usersMap[uid]
		usersOut = append(usersOut, map[string]any{
			"id": uid, "name": u.DisplayName(),
			"registered": u.RegisteredAtMs != nil, "manual_allowed": u.ManualAllowed,
			"is_admin": u.IsAdmin, "configured_admin": s.Settings.AdminUserIDs[uid],
			"active_keys": activeKeyCounts[uid],
		})
	}

	// Gradients
	gradRows, _ := s.DB.Query(`SELECT id, name, coalesce(description,''), tiers_json, active, created_at_ms, updated_at_ms FROM gradient_rules ORDER BY active DESC, id`)
	gradMap := make(map[int64]string)
	type gradRaw struct {
		id         int64
		name, desc string
		tiersJSON  string
		active     bool
		cr, up     int64
	}
	var gradList []gradRaw
	if gradRows != nil {
		for gradRows.Next() {
			var g gradRaw
			var act int
			if gradRows.Scan(&g.id, &g.name, &g.desc, &g.tiersJSON, &act, &g.cr, &g.up) == nil {
				g.active = act != 0
				gradMap[g.id] = g.name
				gradList = append(gradList, g)
			}
		}
		gradRows.Close()
	}

	// Pricing versions
	pvRows, _ := s.DB.Query(`SELECT id, name, status, source, activated_at_ms FROM pricing_versions ORDER BY id DESC`)
	pvMap := make(map[int64]string)
	var pricingOut []map[string]any
	var activePV map[string]any
	var activePVID int64
	if pvRows != nil {
		for pvRows.Next() {
			var id int64
			var name, st, src string
			var act sql.NullInt64
			if pvRows.Scan(&id, &name, &st, &src, &act) == nil {
				pvMap[id] = name
				var aPtr *int64
				if act.Valid {
					v := act.Int64
					aPtr = &v
				}
				item := map[string]any{"id": id, "name": name, "status": st, "source": src, "activated_at": s.isoTimestamp(aPtr)}
				pricingOut = append(pricingOut, item)
				if st == "active" && activePV == nil {
					activePV = item
					activePVID = id
				}
			}
		}
		pvRows.Close()
	}

	var activeModelsOut []map[string]any
	if activePVID > 0 {
		if rMap, err := s.loadPriceRules(activePVID); err == nil {
			var mNames []string
			for m := range rMap {
				mNames = append(mNames, m)
			}
			sort.Strings(mNames)
			for _, m := range mNames {
				activeModelsOut = append(activeModelsOut, modelPricePayload(rMap[m]))
			}
		}
	}
	if activeModelsOut == nil {
		activeModelsOut = []map[string]any{}
	}

	// Upstream groups & configs
	acctCounts := make(map[int64]int)
	var acctConfigsOut []map[string]any
	grpMap := make(map[int64]string)
	grpList := []map[string]any{}
	gradUseCounts := make(map[int64]int)

	ugRows, _ := s.DB.Query(`SELECT id, name, is_default, gradient_rule_id, created_at_ms, updated_at_ms FROM upstream_account_groups ORDER BY is_default DESC, id`)
	type ugTmp struct {
		id, gradID, cr, up int64
		name               string
		isDef              bool
	}
	var ugTmps []ugTmp
	if ugRows != nil {
		for ugRows.Next() {
			var u ugTmp
			var isD int
			if ugRows.Scan(&u.id, &u.name, &isD, &u.gradID, &u.cr, &u.up) == nil {
				u.isDef = isD != 0
				grpMap[u.id] = u.name
				gradUseCounts[u.gradID]++
				ugTmps = append(ugTmps, u)
			}
		}
		ugRows.Close()
	}

	uacRows, _ := s.DB.Query(`SELECT account_id, group_id, coalesce(subscription_mode,''), period_start_at_ms, period_end_at_ms, coalesce(recurring_unit,''), recurring_interval, period_cost_cents, rate_ppm FROM upstream_account_configs`)
	if uacRows != nil {
		for uacRows.Next() {
			var aid, mode, unit string
			var gid int64
			var ps, pe, ri, pc, rp sql.NullInt64
			if uacRows.Scan(&aid, &gid, &mode, &ps, &pe, &unit, &ri, &pc, &rp) == nil {
				acctCounts[gid]++
				var psP, peP, pcP, rpP *int64
				var pcStr, rpStr, riVal any
				if ps.Valid {
					v := ps.Int64
					psP = &v
				}
				if pe.Valid {
					v := pe.Int64
					peP = &v
				}
				if ri.Valid {
					riVal = ri.Int64
				}
				if pc.Valid {
					v := pc.Int64
					pcP = &v
					pcStr = domain.FormatCents(v)
				}
				if rp.Valid {
					v := rp.Int64
					rpP = &v
					rpStr = domain.FormatPlainDecimal(v, 6)
				}
				acctConfigsOut = append(acctConfigsOut, map[string]any{
					"account_id": aid, "group_id": gid, "group_name": nullableStr(grpMap[gid]),
					"subscription_mode": nullableStr(mode), "period_start": s.isoTimestamp(psP), "period_end": s.isoTimestamp(peP),
					"recurring_unit": nullableStr(unit), "recurring_interval": riVal,
					"period_cost_cents": pcP, "period_cost": pcStr, "rate_ppm": rpP, "rate": rpStr,
				})
			}
		}
		uacRows.Close()
	}
	if acctConfigsOut == nil {
		acctConfigsOut = []map[string]any{}
	}
	for _, u := range ugTmps {
		grpList = append(grpList, map[string]any{
			"id": u.id, "name": u.name, "is_default": u.isDef,
			"gradient_rule_id": u.gradID, "gradient_rule": nullableStr(gradMap[u.gradID]),
			"account_count": acctCounts[u.id],
			"created_at":    s.isoTimestampVal(u.cr), "updated_at": s.isoTimestampVal(u.up),
		})
	}

	// Cycles + children
	poolsMap, _ := s.loadPoolsMap()
	cycleMap := make(map[int64]*cycleRow)
	var cycles []*cycleRow
	cRows, _ := s.DB.Query(`SELECT ` + cycleSelectCols + ` FROM billing_cycles ORDER BY start_at_ms DESC`)
	if cRows != nil {
		for cRows.Next() {
			if c, err := scanCycle(cRows); err == nil {
				cycles = append(cycles, c)
				cycleMap[c.ID] = c
				if c.Status != "closed" {
					gradUseCounts[c.GradientRuleID]++
				}
			}
		}
		cRows.Close()
	}

	cyclePoolCosts := make(map[int64][]map[string]any)
	poolSum := make(map[int64]int64)
	cpRows, _ := s.DB.Query(`SELECT cycle_id, pool_id, fixed_cost_cents FROM cycle_pool_costs ORDER BY cycle_id, pool_id`)
	if cpRows != nil {
		for cpRows.Next() {
			var cid, pid, fc int64
			if cpRows.Scan(&cid, &pid, &fc) == nil {
				cyclePoolCosts[cid] = append(cyclePoolCosts[cid], map[string]any{
					"pool_id": pid, "pool": poolsMap[pid], "fixed_cost_cents": fc, "fixed_cost": domain.FormatCents(fc),
				})
				poolSum[cid] += fc
			}
		}
		cpRows.Close()
	}

	cycleUpCosts := make(map[int64][]map[string]any)
	upFixedSum := make(map[int64]int64)
	cuRows, _ := s.DB.Query(`SELECT cycle_id, account_id, account_name, auth_type, group_id, coalesce(group_name,''), coalesce(subscription_mode,''), period_cost_cents, fixed_cost_cents, rate_ppm, actual_weight_nano_usd, amount_cents FROM cycle_upstream_costs ORDER BY cycle_id, account_name`)
	if cuRows != nil {
		for cuRows.Next() {
			var cid int64
			var aid, aname, at, gn, sm string
			var gid, pc, fc, rp, aw, amt sql.NullInt64
			if cuRows.Scan(&cid, &aid, &aname, &at, &gid, &gn, &sm, &pc, &fc, &rp, &aw, &amt) == nil {
				var gidV, pcV, fcV, rpV any
				var pcS, fcS, rpS, awS, amtS any
				if gid.Valid {
					gidV = gid.Int64
				}
				if pc.Valid {
					pcV = pc.Int64
					pcS = domain.FormatCents(pc.Int64)
				}
				if fc.Valid {
					fcV = fc.Int64
					fcS = domain.FormatCents(fc.Int64)
					upFixedSum[cid] += fc.Int64
				}
				if rp.Valid {
					rpV = rp.Int64
					rpS = domain.FormatPlainDecimal(rp.Int64, 6)
				}
				if aw.Valid {
					awS = domain.FormatUSDNano(aw.Int64)
				}
				if amt.Valid {
					amtS = domain.FormatCents(amt.Int64)
				}
				cycleUpCosts[cid] = append(cycleUpCosts[cid], map[string]any{
					"account_id": aid, "account_name": aname, "auth_type": at, "group_id": gidV,
					"group_name": nullableStr(gn), "subscription_mode": nullableStr(sm),
					"period_cost_cents": pcV, "period_cost": pcS, "fixed_cost_cents": fcV, "fixed_cost": fcS,
					"rate_ppm": rpV, "rate": rpS, "actual": awS, "amount": amtS,
				})
			}
		}
		cuRows.Close()
	}

	cycleGroupsOut := make(map[int64][]map[string]any)
	cgRows, _ := s.DB.Query(`SELECT cycle_id, group_id, group_name, gradient_rule_id, is_default, fixed_cost_cents, dynamic_cost_cents, member_amount_cents FROM cycle_groups ORDER BY cycle_id, group_name`)
	if cgRows != nil {
		for cgRows.Next() {
			var cid, gid, grid, fc, dc, mc int64
			var gname string
			var isD int
			if cgRows.Scan(&cid, &gid, &gname, &grid, &isD, &fc, &dc, &mc) == nil {
				cycleGroupsOut[cid] = append(cycleGroupsOut[cid], map[string]any{
					"group_id": gid, "group": gname, "gradient_rule_id": grid,
					"gradient_rule": nullableStr(gradMap[grid]), "is_default": isD != 0,
					"fixed_cost": domain.FormatCents(fc), "dynamic_cost": domain.FormatCents(dc), "member_amount": domain.FormatCents(mc),
				})
			}
		}
		cgRows.Close()
	}

	cyclesOut := make([]map[string]any, 0, len(cycles))
	for _, c := range cycles {
		fc := poolSum[c.ID] + upFixedSum[c.ID]
		upList := cycleUpCosts[c.ID]
		bm := "legacy_pool_fixed"
		if len(upList) > 0 {
			bm = "upstream_channels"
		}
		if upList == nil {
			upList = []map[string]any{}
		}
		pcList := cyclePoolCosts[c.ID]
		if pcList == nil {
			pcList = []map[string]any{}
		}
		cgList := cycleGroupsOut[c.ID]
		if cgList == nil {
			cgList = []map[string]any{}
		}
		cyclesOut = append(cyclesOut, map[string]any{
			"id": c.ID, "name": c.Name, "start": s.formatTimestampVal(c.StartAtMs), "end": s.formatTimestampVal(c.EndAtMs),
			"status": c.Status, "waiver": nullableStr(c.Waiver.String),
			"pricing_version_id": c.PricingVersionID, "pricing_version": nullableStr(pvMap[c.PricingVersionID]),
			"gradient_rule_id": c.GradientRuleID, "gradient_rule": nullableStr(gradMap[c.GradientRuleID]),
			"pool_costs": pcList, "upstream_costs": upList, "groups": cgList,
			"billing_model": bm, "fixed_cost_cents": fc, "fixed_cost": domain.FormatCents(fc),
		})
	}

	gradientsOut := make([]map[string]any, 0, len(gradList))
	for _, g := range gradList {
		var tiers []any
		_ = json.Unmarshal([]byte(g.tiersJSON), &tiers)
		gradientsOut = append(gradientsOut, map[string]any{
			"id": g.id, "name": g.name, "description": nullableStr(g.desc), "tiers": tiers,
			"active": g.active, "created_at": s.isoTimestampVal(g.cr), "updated_at": s.isoTimestampVal(g.up),
			"open_cycle_count": gradUseCounts[g.id],
		})
	}

	// Pools (query rules after closing pRows so cursors never nest)
	poolsOut := []map[string]any{}
	type poolRow struct {
		id     int64
		name   string
		active bool
	}
	var poolRows []poolRow
	pRows, _ := s.DB.Query(`SELECT id, name, active FROM resource_pools ORDER BY id`)
	if pRows != nil {
		for pRows.Next() {
			var pid int64
			var pname string
			var pact int
			if pRows.Scan(&pid, &pname, &pact) == nil {
				poolRows = append(poolRows, poolRow{pid, pname, pact != 0})
			}
		}
		pRows.Close()
	}
	rulesByPool := make(map[int64][]map[string]any)
	rRows, _ := s.DB.Query(`SELECT pool_id, id, priority, coalesce(auth_index_pattern,''), coalesce(model_pattern,''), active FROM pool_assignment_rules ORDER BY priority, id`)
	if rRows != nil {
		for rRows.Next() {
			var pid, rid, prio, ract int64
			var ap, mp string
			if rRows.Scan(&pid, &rid, &prio, &ap, &mp, &ract) == nil {
				rulesByPool[pid] = append(rulesByPool[pid], map[string]any{
					"id": rid, "priority": prio, "auth_index_pattern": nullableStr(ap),
					"model_pattern": nullableStr(mp), "active": ract != 0,
				})
			}
		}
		rRows.Close()
	}
	for _, p := range poolRows {
		rules := rulesByPool[p.id]
		if rules == nil {
			rules = []map[string]any{}
		}
		poolsOut = append(poolsOut, map[string]any{"id": p.id, "name": p.name, "active": p.active, "rules": rules})
	}

	// Ownerships
	ownOut := []map[string]any{}
	oRows, _ := s.DB.Query(`SELECT api_key_id, telegram_user_id, valid_from_ms, valid_to_ms, source, coalesce(reason,'') FROM key_ownership_periods ORDER BY valid_from_ms DESC LIMIT 100`)
	if oRows != nil {
		for oRows.Next() {
			var kid, uid, vf int64
			var vt sql.NullInt64
			var src, rsn string
			if oRows.Scan(&kid, &uid, &vf, &vt, &src, &rsn) == nil {
				var vtPtr *int64
				if vt.Valid {
					v := vt.Int64
					vtPtr = &v
				}
				uName := strconv.FormatInt(uid, 10)
				if u := usersMap[uid]; u != nil {
					uName = u.DisplayName()
				}
				ownOut = append(ownOut, map[string]any{
					"key_id": kid, "key": keysByID[kid], "user_id": uid, "user": uName,
					"from": s.formatTimestampVal(vf), "to": s.formatTimestamp(vtPtr),
					"source": src, "reason": nullableStr(rsn),
				})
			}
		}
		oRows.Close()
	}

	// Adjustments & manual usage adjustments
	adjOut := []map[string]any{}
	aRows, _ := s.DB.Query(`SELECT cycle_id, telegram_user_id, amount_cents, reason, operator_user_id, created_at_ms FROM adjustments ORDER BY id DESC LIMIT 100`)
	if aRows != nil {
		for aRows.Next() {
			var cid, uid, amt, cr int64
			var rsn string
			var op sql.NullInt64
			if aRows.Scan(&cid, &uid, &amt, &rsn, &op, &cr) == nil {
				cName := strconv.FormatInt(cid, 10)
				if c := cycleMap[cid]; c != nil {
					cName = c.Name
				}
				var opVal any
				if op.Valid {
					opVal = op.Int64
				}
				adjOut = append(adjOut, map[string]any{
					"cycle": cName, "user_id": uid, "amount": domain.FormatCents(amt),
					"reason": rsn, "operator": opVal, "at": s.formatTimestampVal(cr),
				})
			}
		}
		aRows.Close()
	}

	manOut := []map[string]any{}
	mRows, _ := s.DB.Query(`SELECT id, cycle_id, pool_id, group_id, telegram_user_id, amount_nano_usd, reason, operator_user_id, created_at_ms, updated_at_ms FROM manual_usage_adjustments ORDER BY id DESC`)
	if mRows != nil {
		for mRows.Next() {
			var id, cid, pid, uid, amt, cr int64
			var gid, op, up sql.NullInt64
			var rsn string
			if mRows.Scan(&id, &cid, &pid, &gid, &uid, &amt, &rsn, &op, &cr, &up) == nil {
				cName := strconv.FormatInt(cid, 10)
				editable := false
				if c := cycleMap[cid]; c != nil {
					cName = c.Name
					editable = c.Status != "closed"
				}
				var gidV, opV any
				var grpN any
				if gid.Valid {
					gidV = gid.Int64
					grpN = nullableStr(grpMap[gid.Int64])
				}
				if op.Valid {
					opV = op.Int64
				}
				var upPtr *int64
				atMs := cr
				if up.Valid {
					v := up.Int64
					upPtr = &v
					atMs = v
				}
				uName := strconv.FormatInt(uid, 10)
				if u := usersMap[uid]; u != nil {
					uName = u.DisplayName()
				}
				manOut = append(manOut, map[string]any{
					"id": id, "cycle": cName, "pool_id": pid, "pool": poolsMap[pid],
					"group_id": gidV, "group": grpN, "user_id": uid, "user": uName,
					"amount_nano_usd": amt, "amount_usd": domain.FormatPlainDecimal(amt, 9),
					"reason": rsn, "operator": opV,
					"created_at": s.formatTimestampVal(cr),
					"updated_at": nullableStr(func() string {
						if upPtr == nil {
							return ""
						}
						return s.formatTimestampVal(*upPtr)
					}()),
					"at": s.formatTimestampVal(atMs), "editable": editable,
				})
			}
		}
		mRows.Close()
	}

	return map[string]any{
		"cycles":                   cyclesOut,
		"sync":                     s.localSyncStatus(),
		"users":                    usersOut,
		"keys":                     keysOut,
		"ownership":                ownOut,
		"pools":                    poolsOut,
		"gradients":                gradientsOut,
		"upstream_groups":          grpList,
		"account_configs":          acctConfigsOut,
		"pricing":                  pricingOut,
		"pricing_rules":            map[string]any{"active_version": activePV, "models": activeModelsOut},
		"adjustments":              adjOut,
		"manual_usage_adjustments": manOut,
		"dead_letters":             []any{},
	}, nil
}

// --- Bot & CLI helpers ---

func (s *Service) SetManualAllowed(userID int64, allowed bool) error {
	now := db.NowMs()
	v := 0
	if allowed {
		v = 1
	}
	isAdm := 0
	if s.Settings.AdminUserIDs[userID] {
		isAdm = 1
	}
	_, err := s.DB.Exec(`
		INSERT INTO telegram_users (telegram_user_id, is_admin, manual_allowed, last_seen_at_ms)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (telegram_user_id) DO UPDATE SET manual_allowed = excluded.manual_allowed`,
		userID, isAdm, v, now)
	return err
}

func (s *Service) RevokeUser(userID int64) (int, error) {
	keys, err := s.ActiveKeys(userID)
	if err != nil {
		return 0, err
	}
	revoked := 0
	for _, k := range keys {
		kid := k.ID
		if _, err := s.ExecuteKeyAction(userID, "revoke", &kid, "telegram", strconv.FormatInt(userID, 10)); err != nil {
			return revoked, err
		}
		revoked++
	}
	_ = s.SetManualAllowed(userID, false)
	return revoked, nil
}

func (s *Service) SetAllowedChat(chatID int64, note string) error {
	_, err := s.DB.Exec(`
		INSERT INTO allowed_chats (chat_id, note, updated_at_ms) VALUES (?, ?, ?)
		ON CONFLICT (chat_id) DO UPDATE SET note = excluded.note, updated_at_ms = excluded.updated_at_ms`,
		chatID, nullableStr(note), db.NowMs())
	return err
}

func (s *Service) RemoveAllowedChat(chatID int64) error {
	_, err := s.DB.Exec(`DELETE FROM allowed_chats WHERE chat_id = ?`, chatID)
	return err
}

func (s *Service) ListAllowedChats() ([]map[string]any, error) {
	rows, err := s.DB.Query(`SELECT chat_id, coalesce(note,'') FROM allowed_chats ORDER BY chat_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var cid int64
		var note string
		if rows.Scan(&cid, &note) == nil {
			out = append(out, map[string]any{"chat_id": cid, "note": nullableStr(note)})
		}
	}
	return out, rows.Err()
}

func (s *Service) ChatIsAllowed(chatID int64) bool {
	var ok int
	return s.DB.QueryRow(`SELECT 1 FROM allowed_chats WHERE chat_id = ?`, chatID).Scan(&ok) == nil
}

func (s *Service) NameUnownedKey(keyOrHash, name string) error {
	kh := strings.ToLower(strings.TrimSpace(keyOrHash))
	if !hex64Re.MatchString(kh) {
		kh = domain.CPAMPKeyHash(keyOrHash)
	}
	norm := strings.TrimSpace(name)
	if len([]rune(norm)) > 120 {
		norm = string([]rune(norm)[:120])
	}
	var owner sql.NullInt64
	err := s.DB.QueryRow(`SELECT current_owner_id FROM api_keys WHERE cpamp_hash = ?`, kh).Scan(&owner)
	if err == sql.ErrNoRows {
		_, err = s.DB.Exec(`INSERT INTO api_keys (cpamp_hash, masked_value, display_name, status, created_at_ms) VALUES (?, ?, ?, 'unowned', ?)`,
			kh, domain.MaskHash(kh), nullableStr(norm), db.NowMs())
		return err
	}
	if err != nil {
		return err
	}
	if owner.Valid {
		return errBilling("key is or was owned by a Telegram user")
	}
	_, err = s.DB.Exec(`UPDATE api_keys SET display_name = ? WHERE cpamp_hash = ?`, nullableStr(norm), kh)
	return err
}

func (s *Service) ListUsers(limit int) ([]map[string]any, error) {
	if limit <= 0 {
		limit = 30
	}
	rows, err := s.DB.Query(`
		SELECT u.telegram_user_id, coalesce(u.username,''), u.registered_at_ms IS NOT NULL,
		       coalesce((SELECT COUNT(*) FROM api_keys k WHERE k.current_owner_id = u.telegram_user_id AND k.status = 'active'), 0)
		FROM telegram_users u
		ORDER BY u.last_seen_at_ms DESC, u.telegram_user_id
		LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var id, keys int64
		var uname string
		var reg int
		if rows.Scan(&id, &uname, &reg, &keys) == nil {
			if uname == "" {
				uname = "-"
			}
			out = append(out, map[string]any{"id": id, "username": uname, "registered": reg != 0, "keys": keys})
		}
	}
	return out, rows.Err()
}

func (s *Service) UserStats() (int, int, error) {
	var total, reg int
	err := s.DB.QueryRow(`SELECT COUNT(*), COUNT(NULLIF(registered_at_ms, 0)) FROM telegram_users`).Scan(&total, &reg)
	return total, reg, err
}

func (s *Service) ListCycles() ([]map[string]any, error) {
	rows, err := s.DB.Query(`
		SELECT c.name, c.start_at_ms, c.end_at_ms, c.status, coalesce(c.data_quality_waiver,''), c.gradient_rule_id, coalesce(g.name,'')
		FROM billing_cycles c LEFT JOIN gradient_rules g ON g.id = c.gradient_rule_id
		ORDER BY c.start_at_ms DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []map[string]any
	for rows.Next() {
		var name, st, waiver, gname string
		var sm, em, gid int64
		if rows.Scan(&name, &sm, &em, &st, &waiver, &gid, &gname) == nil {
			out = append(out, map[string]any{
				"name": name, "start": s.formatTimestampVal(sm), "end": s.formatTimestampVal(em),
				"status": st, "waiver": nullableStr(waiver), "gradient_rule_id": gid, "gradient_rule": nullableStr(gname),
			})
		}
	}
	return out, rows.Err()
}

func ParseMoneyToCents(v string) (int64, error) {
	val, err := domain.ParseDecimalUnits(v, 2, true, domain.RatZero(), nil)
	if err != nil {
		return 0, errBilling("固定成本格式无效（最多保留两位小数且非负）")
	}
	return val, nil
}

func ParseRateToPPM(v string) (int64, error) {
	val, err := domain.ParseDecimalUnits(v, 6, true, domain.RatZero(), domain.RatInt(1000))
	if err != nil {
		return 0, errBilling("人民币/USD 费率必须在 0 到 1000 之间且最多保留六位小数")
	}
	return val, nil
}

func ParseManualUsageToNano(v string) (int64, error) {
	val, err := domain.ParseDecimalUnits(v, 9, true, nil, nil)
	if err != nil {
		return 0, errBilling("原始等效用量格式无效（最多保留九位小数）")
	}
	return val, nil
}

func ParseUSDPerMillionToNano(v string, label string) (int64, error) {
	if strings.TrimSpace(v) == "" {
		return 0, errBilling(label + "不能为空")
	}
	val, err := domain.ParseDecimalUnits(v, 3, true, domain.RatZero(), nil)
	if err != nil {
		return 0, errBilling(label + "格式无效（非负且最多保留三位小数）")
	}
	return val, nil
}

func ParseMultiplierToPPM(v string, label string) (int64, error) {
	if strings.TrimSpace(v) == "" {
		return 0, errBilling(label + "不能为空")
	}
	val, err := domain.ParseDecimalUnits(v, 6, true, domain.RatZero(), nil)
	if err != nil {
		return 0, errBilling(label + "格式无效（非负且最多保留六位小数）")
	}
	return val, nil
}

// unused import guard
var _ = big.NewInt
