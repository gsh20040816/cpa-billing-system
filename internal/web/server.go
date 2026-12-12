package web

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"log"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/domain"
	"github.com/gsh20040816/cpa-billing-system/internal/service"
)

//go:embed assets/*
var assetsFS embed.FS

const (
	userCookieName  = "__Host-billing_session"
	adminCookieName = "__Host-billing_admin_session"
)

type rateLimiter struct {
	mu       sync.Mutex
	max      int
	window   time.Duration
	attempts map[string][]time.Time
}

func newRateLimiter(max int, window time.Duration) *rateLimiter {
	return &rateLimiter{max: max, window: window, attempts: make(map[string][]time.Time)}
}

func (l *rateLimiter) pruneLocked(key string, now time.Time) int {
	list := l.attempts[key]
	cutoff := now.Add(-l.window)
	i := 0
	for i < len(list) && list[i].Before(cutoff) {
		i++
	}
	list = list[i:]
	if len(list) == 0 {
		delete(l.attempts, key)
		return 0
	}
	l.attempts[key] = list
	return len(list)
}

func (l *rateLimiter) Allow(key string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.pruneLocked(key, time.Now()) < l.max
}

func (l *rateLimiter) Fail(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	l.pruneLocked(key, now)
	l.attempts[key] = append(l.attempts[key], now)
	if len(l.attempts) > 4096 {
		for k := range l.attempts {
			l.pruneLocked(k, now)
		}
	}
}

func (l *rateLimiter) Reset(key string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.attempts, key)
}

type cooldownLimiter struct {
	mu       sync.Mutex
	cooldown time.Duration
	next     map[string]time.Time
}

func newCooldownLimiter(d time.Duration) *cooldownLimiter {
	return &cooldownLimiter{cooldown: d, next: make(map[string]time.Time)}
}

func (c *cooldownLimiter) Check(key string) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if retryAt, ok := c.next[key]; ok && now.Before(retryAt) {
		sec := int(retryAt.Sub(now).Seconds()) + 1
		if sec < 1 {
			sec = 1
		}
		return sec
	}
	c.next[key] = now.Add(c.cooldown)
	if len(c.next) > 4096 {
		for k, v := range c.next {
			if !v.After(now) {
				delete(c.next, k)
			}
		}
	}
	return 0
}

type Server struct {
	svc          *service.Service
	loginLimiter *rateLimiter
	quotaLimiter *cooldownLimiter
	mux          *http.ServeMux
	assetSub     fs.FS
}

func NewServer(svc *service.Service) *Server {
	sub, _ := fs.Sub(assetsFS, "assets")
	s := &Server{
		svc:          svc,
		loginLimiter: newRateLimiter(8, 60*time.Second),
		quotaLimiter: newCooldownLimiter(10 * time.Second),
		mux:          http.NewServeMux(),
		assetSub:     sub,
	}
	s.routes()
	return s
}

func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", "default-src 'self'; base-uri 'none'; object-src 'none'; frame-ancestors 'none'; form-action 'self'; style-src 'self' 'unsafe-inline'; font-src 'self'; img-src 'self' data:; script-src 'self'; connect-src 'self'")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "same-origin")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Permissions-Policy", "camera=(), microphone=(), geolocation=()")
		if strings.HasPrefix(r.URL.Path, "/assets/") {
			w.Header().Set("Cache-Control", "no-cache")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
		s.mux.ServeHTTP(w, r)
	})
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]string{"status": "ok"})
	})
	s.mux.HandleFunc("GET /favicon.ico", s.serveFavicon)
	s.mux.HandleFunc("GET /favicon.svg", s.serveFavicon)
	s.mux.Handle("GET /assets/", http.StripPrefix("/assets/", http.FileServer(http.FS(s.assetSub))))

	// Auth
	s.mux.HandleFunc("POST /auth/api-key/login", s.handleUserLogin)
	s.mux.HandleFunc("POST /auth/admin/login", s.handleAdminLogin)
	s.mux.HandleFunc("POST /auth/logout", s.handleLogout)
	s.mux.HandleFunc("POST /auth/admin/logout", s.handleAdminLogout)

	// Session
	s.mux.HandleFunc("GET /api/session", s.handleSession)
	s.mux.HandleFunc("GET /api/admin/session", s.handleAdminSession)

	// User endpoints
	s.mux.HandleFunc("GET /api/dashboard", s.handleDashboard)
	s.mux.HandleFunc("GET /api/users", s.handleUsersList)
	s.mux.HandleFunc("GET /api/users/{user_id}/summary", s.handleUserSummary)
	s.mux.HandleFunc("GET /api/me/keys", s.handleMeKeys)
	s.mux.HandleFunc("PATCH /api/me/keys/{key_id}", s.handleRenameKey)
	s.mux.HandleFunc("POST /api/me/keys/actions", s.handleKeyAction)
	s.mux.HandleFunc("GET /api/me/usage/filter-options", s.handleMeFilterOptions)
	s.mux.HandleFunc("GET /api/me/usage/events", s.handleMeEvents)
	s.mux.HandleFunc("GET /api/rankings", s.handleRankings)
	s.mux.HandleFunc("GET /api/pricing", s.handlePricing)

	// Site status & accounts
	s.mux.HandleFunc("GET /api/site/pulse", s.handleSitePulse)
	s.mux.HandleFunc("GET /api/site/status", s.handleSiteStatus)
	s.mux.HandleFunc("GET /api/site/accounts", s.handleSiteAccounts)
	s.mux.HandleFunc("POST /api/site/accounts/refresh", s.handleRefreshAccounts)

	// Admin endpoints
	s.mux.HandleFunc("GET /api/admin/usage/filter-options", s.handleAdminFilterOptions)
	s.mux.HandleFunc("GET /api/admin/usage/events", s.handleAdminEvents)
	s.mux.HandleFunc("GET /api/admin/snapshot", s.handleAdminSnapshot)
	s.mux.HandleFunc("POST /api/admin/accounts/{account_id}/reset-upstream-quota", s.handleResetAccountQuota)
	s.mux.HandleFunc("PUT /api/admin/accounts/{account_id}/billing", s.handleConfigAccountBilling)
	s.mux.HandleFunc("PATCH /api/admin/users/{user_id}/admin", s.handleSetUserAdmin)
	s.mux.HandleFunc("POST /api/admin/cycles", s.handleCreateCycle)
	s.mux.HandleFunc("PUT /api/admin/cycles/{cycle_name}/configuration", s.handleConfigureCycle)
	s.mux.HandleFunc("POST /api/admin/cycles/{cycle_name}/preview", s.handlePreviewCycle)
	s.mux.HandleFunc("POST /api/admin/cycles/{cycle_name}/close", s.handleCloseCycle)
	s.mux.HandleFunc("POST /api/admin/adjustments", s.handleAddAdjustment)
	s.mux.HandleFunc("POST /api/admin/manual-usage-adjustments", s.handleAddManualUsage)
	s.mux.HandleFunc("PUT /api/admin/manual-usage-adjustments/{id}", s.handleUpdateManualUsage)
	s.mux.HandleFunc("POST /api/admin/ownership-transfers", s.handleTransferKey)
	s.mux.HandleFunc("POST /api/admin/pools", s.handleCreatePool)
	s.mux.HandleFunc("POST /api/admin/pricing-versions/sync", s.handleSyncPricing)
	s.mux.HandleFunc("PUT /api/admin/pricing-rules", s.handleUpdatePricingRule)
	s.mux.HandleFunc("PUT /api/admin/model-multipliers", s.handleSetModelMultiplier)
	s.mux.HandleFunc("POST /api/admin/gradient-rules", s.handleCreateGradient)
	s.mux.HandleFunc("PUT /api/admin/gradient-rules/{id}", s.handleUpdateGradient)
	s.mux.HandleFunc("DELETE /api/admin/gradient-rules/{id}", s.handleDeleteGradient)
	s.mux.HandleFunc("POST /api/admin/upstream-groups", s.handleCreateUpstreamGroup)
	s.mux.HandleFunc("PUT /api/admin/upstream-groups/{id}", s.handleUpdateUpstreamGroup)
	s.mux.HandleFunc("DELETE /api/admin/upstream-groups/{id}", s.handleDeleteUpstreamGroup)
	s.mux.HandleFunc("PATCH /api/admin/keys/{key_id}/billing-profile", s.handleUpdateKeyProfile)
	s.mux.HandleFunc("POST /api/admin/cpa-keys/sync", s.handleSyncCPAKeys)

	// SPA routes
	s.mux.HandleFunc("/", s.handleSPA)
}

func (s *Server) serveFavicon(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(s.assetSub, "favicon.svg")
	if err != nil {
		w.WriteHeader(404)
		return
	}
	w.Header().Set("Content-Type", "image/svg+xml")
	_, _ = w.Write(data)
}

func (s *Server) serveIndex(w http.ResponseWriter) {
	data, err := fs.ReadFile(s.assetSub, "index.html")
	if err != nil {
		http.Error(w, "UI asset missing", 500)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_, _ = w.Write(data)
}

func (s *Server) handleSPA(w http.ResponseWriter, r *http.Request) {
	p := r.URL.Path
	if strings.HasPrefix(p, "/api/") || strings.HasPrefix(p, "/auth/") {
		writeDetail(w, 404, "Not Found")
		return
	}
	if p == "/register" {
		writeDetail(w, 404, "Web 不开放注册，请私聊 Telegram Bot 执行 /register。")
		return
	}
	auth := s.resolveAuth(r)
	if p == "/login" || p == "/admin/login" {
		if auth != nil {
			http.Redirect(w, r, "/", http.StatusSeeOther)
			return
		}
		s.serveIndex(w)
		return
	}
	if auth == nil {
		http.Redirect(w, r, "/login", http.StatusSeeOther)
		return
	}
	if strings.HasPrefix(p, "/admin") {
		if !auth.IsAdmin {
			target := "/"
			if isReadOnlyGuest(auth) {
				target = "/requests"
			}
			http.Redirect(w, r, target, http.StatusSeeOther)
			return
		}
		s.serveIndex(w)
		return
	}
	if isReadOnlyGuest(auth) && p != "/requests" && p != "/status" && p != "/accounts" {
		http.Redirect(w, r, "/requests", http.StatusSeeOther)
		return
	}
	s.serveIndex(w)
}

func clientIP(r *http.Request) string {
	for _, h := range []string{"cf-connecting-ip", "x-real-ip"} {
		if v := strings.TrimSpace(r.Header.Get(h)); v != "" {
			return v
		}
	}
	if xff := r.Header.Get("x-forwarded-for"); xff != "" {
		if first := strings.TrimSpace(strings.SplitN(xff, ",", 2)[0]); first != "" {
			return first
		}
	}
	return r.RemoteAddr
}

func (s *Server) resolveAuth(r *http.Request) *service.AuthSession {
	if c, err := r.Cookie(userCookieName); err == nil && c.Value != "" {
		if auth, err := s.svc.GetSession(c.Value); err == nil && auth != nil {
			return auth
		}
	}
	if c, err := r.Cookie(adminCookieName); err == nil && c.Value != "" {
		if auth, err := s.svc.GetAdminSession(c.Value); err == nil && auth != nil {
			return auth
		}
	}
	return nil
}

func isReadOnlyGuest(auth *service.AuthSession) bool {
	return auth != nil && auth.User == nil && !auth.ViaAdminToken
}

func (s *Server) requireAuth(w http.ResponseWriter, r *http.Request) *service.AuthSession {
	auth := s.resolveAuth(r)
	if auth == nil {
		writeDetail(w, 401, "用户会话已失效")
		return nil
	}
	return auth
}

func (s *Server) requireFullUser(w http.ResponseWriter, r *http.Request) *service.AuthSession {
	auth := s.requireAuth(w, r)
	if auth == nil {
		return nil
	}
	if isReadOnlyGuest(auth) {
		writeDetail(w, 403, "未绑定 API Key 仅允许查看历史请求、全站状态和上游账号。")
		return nil
	}
	return auth
}

func (s *Server) requireAdmin(w http.ResponseWriter, r *http.Request) *service.AuthSession {
	auth := s.requireAuth(w, r)
	if auth == nil {
		return nil
	}
	if !auth.IsAdmin {
		writeDetail(w, 403, "需要管理员权限")
		return nil
	}
	return auth
}

func verifyCSRF(w http.ResponseWriter, r *http.Request, auth *service.AuthSession) bool {
	tok := r.Header.Get("x-csrf-token")
	if tok == "" || !domain.ConstantEqual(tok, auth.CSRFToken) {
		writeDetail(w, 403, "CSRF 校验失败，请刷新页面后重试。")
		return false
	}
	return true
}

func (s *Server) setCookie(w http.ResponseWriter, r *http.Request, name, value string, sameSite http.SameSite) {
	secure := strings.HasPrefix(s.svc.Settings.PublicBaseURL, "https://") || r.Header.Get("X-Forwarded-Proto") == "https" || r.TLS != nil
	cookieName := name
	if !secure && strings.HasPrefix(cookieName, "__Host-") {
		// Allow local plain-HTTP dev/test if not behind TLS
		cookieName = strings.TrimPrefix(cookieName, "__Host-")
	}
	_ = cookieName
	// Keep exact __Host- name if secure, otherwise standard cookie still works in browsers on localhost
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		MaxAge:   int(s.svc.Settings.SessionTTLSeconds),
		Secure:   secure,
		HttpOnly: true,
		SameSite: sameSite,
	})
}

func clearCookie(w http.ResponseWriter, name string) {
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		HttpOnly: true,
	})
}

func (s *Server) handleUserLogin(w http.ResponseWriter, r *http.Request) {
	lkey := "user:" + clientIP(r)
	if !s.loginLimiter.Allow(lkey) {
		w.Header().Set("Retry-After", "60")
		writeDetail(w, 429, "登录失败次数过多，请稍后再试。")
		return
	}
	var payload struct {
		APIKey string `json:"api_key"`
	}
	if err := decodeJSON(r, &payload); err != nil || strings.TrimSpace(payload.APIKey) == "" {
		writeDetail(w, 422, "API Key 不能为空")
		return
	}
	user, key, err := s.svc.AuthenticateKey(payload.APIKey)
	if err != nil {
		handleErr(w, err)
		return
	}
	if key == nil {
		s.loginLimiter.Fail(lkey)
		time.Sleep(350 * time.Millisecond)
		writeDetail(w, 401, "API Key 无效、已撤销或当前未在 CPA 中启用。")
		return
	}
	s.loginLimiter.Reset(lkey)
	var uid *int64
	if user != nil {
		v := user.ID
		uid = &v
	}
	tok, csrf, err := s.svc.CreateSession(uid, key.ID)
	if err != nil {
		handleErr(w, err)
		return
	}
	s.setCookie(w, r, userCookieName, tok, http.SameSiteLaxMode)
	clearCookie(w, adminCookieName)
	writeJSON(w, 200, map[string]any{
		"ok":               true,
		"telegram_user_id": uid,
		"read_only":        user == nil,
		"csrf_token":       csrf,
	})
}

func (s *Server) handleAdminLogin(w http.ResponseWriter, r *http.Request) {
	lkey := "admin:" + clientIP(r)
	if !s.loginLimiter.Allow(lkey) {
		w.Header().Set("Retry-After", "60")
		writeDetail(w, 429, "登录失败次数过多，请稍后再试。")
		return
	}
	var payload struct {
		ManagementToken string `json:"management_token"`
	}
	if err := decodeJSON(r, &payload); err != nil || strings.TrimSpace(payload.ManagementToken) == "" {
		writeDetail(w, 422, "管理 token 不能为空")
		return
	}
	if !s.svc.AuthenticateAdminToken(payload.ManagementToken) {
		s.loginLimiter.Fail(lkey)
		time.Sleep(500 * time.Millisecond)
		writeDetail(w, 401, "管理 token 无效。")
		return
	}
	s.loginLimiter.Reset(lkey)
	tok, csrf, err := s.svc.CreateAdminSession()
	if err != nil {
		handleErr(w, err)
		return
	}
	s.setCookie(w, r, adminCookieName, tok, http.SameSiteStrictMode)
	clearCookie(w, userCookieName)
	writeJSON(w, 200, map[string]any{"ok": true, "is_admin": true, "csrf_token": csrf})
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAuth(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	if c, err := r.Cookie(userCookieName); err == nil {
		s.svc.RevokeSession(c.Value)
	}
	if c, err := r.Cookie(adminCookieName); err == nil {
		s.svc.RevokeAdminSession(c.Value)
	}
	clearCookie(w, userCookieName)
	clearCookie(w, adminCookieName)
	w.WriteHeader(204)
}

func (s *Server) handleAdminLogout(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	if c, err := r.Cookie(adminCookieName); err == nil {
		s.svc.RevokeAdminSession(c.Value)
	}
	clearCookie(w, adminCookieName)
	clearCookie(w, userCookieName)
	w.WriteHeader(204)
}

func (s *Server) handleSession(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAuth(w, r)
	if auth == nil {
		return
	}
	var uid, keyID any
	name := "未绑定 API Key"
	if auth.ViaAdminToken {
		name = "管理员"
	} else if auth.User != nil {
		uid = auth.User.ID
		keyID = auth.APIKeyID
		name = auth.User.DisplayName()
	}
	writeJSON(w, 200, map[string]any{
		"telegram_user_id":   uid,
		"name":               name,
		"is_admin":           auth.IsAdmin,
		"login_key_id":       keyID,
		"management_session": auth.ViaAdminToken,
		"read_only":          isReadOnlyGuest(auth),
		"csrf_token":         auth.CSRFToken,
	})
}

func (s *Server) handleAdminSession(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil {
		return
	}
	writeJSON(w, 200, map[string]any{"is_admin": true, "csrf_token": auth.CSRFToken})
}

func (s *Server) handleDashboard(w http.ResponseWriter, r *http.Request) {
	if s.requireFullUser(w, r) == nil {
		return
	}
	res, err := s.svc.Dashboard(r.URL.Query().Get("cycle"), true)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleUsersList(w http.ResponseWriter, r *http.Request) {
	if s.requireFullUser(w, r) == nil {
		return
	}
	res, err := s.svc.Dashboard(r.URL.Query().Get("cycle"), false)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"cycle": res["cycle"], "users": res["rows"]})
}

func (s *Server) handleUserSummary(w http.ResponseWriter, r *http.Request) {
	if s.requireFullUser(w, r) == nil {
		return
	}
	uid, err := strconv.ParseInt(r.PathValue("user_id"), 10, 64)
	if err != nil {
		writeDetail(w, 422, "invalid user_id")
		return
	}
	res, err := s.svc.UserSummary(uid, r.URL.Query().Get("cycle"))
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleMeKeys(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAuth(w, r)
	if auth == nil {
		return
	}
	if auth.User == nil {
		writeDetail(w, 403, "管理 Token 没有个人 API Key")
		return
	}
	res, err := s.svc.UserKeys(auth.User.ID)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleRenameKey(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAuth(w, r)
	if auth == nil {
		return
	}
	if auth.User == nil {
		writeDetail(w, 403, "管理 Token 不能操作个人 API Key")
		return
	}
	if !verifyCSRF(w, r, auth) {
		return
	}
	kid, err := strconv.ParseInt(r.PathValue("key_id"), 10, 64)
	if err != nil {
		writeDetail(w, 422, "invalid key_id")
		return
	}
	var payload struct {
		Name string `json:"name"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	res, err := s.svc.RenameKey(auth.User.ID, kid, payload.Name)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleKeyAction(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAuth(w, r)
	if auth == nil {
		return
	}
	if auth.User == nil {
		writeDetail(w, 403, "管理 Token 不能操作个人 API Key")
		return
	}
	if !verifyCSRF(w, r, auth) {
		return
	}
	var payload struct {
		Action        string `json:"action"`
		CurrentAPIKey string `json:"current_api_key"`
		TargetKeyID   *int64 `json:"target_key_id"`
	}
	if err := decodeJSON(r, &payload); err != nil || strings.TrimSpace(payload.CurrentAPIKey) == "" {
		writeDetail(w, 422, "invalid payload")
		return
	}
	res, err := s.svc.ExecuteWebKeyAction(auth.User.ID, payload.CurrentAPIKey, payload.Action, payload.TargetKeyID)
	if err != nil {
		handleErr(w, err)
		return
	}
	targetIsLogin := payload.TargetKeyID != nil && *payload.TargetKeyID == auth.APIKeyID
	sessionEnded := payload.Action == "revoke" && targetIsLogin
	res["session_ended"] = sessionEnded
	if payload.Action == "reset" && targetIsLogin && res["new_key_id"] != nil {
		newKID := res["new_key_id"].(*int64)
		if newKID != nil {
			uid := auth.User.ID
			tok, csrf, err := s.svc.CreateSession(&uid, *newKID)
			if err == nil {
				res["csrf_token"] = csrf
				s.setCookie(w, r, userCookieName, tok, http.SameSiteLaxMode)
			}
		}
	}
	if sessionEnded {
		clearCookie(w, userCookieName)
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleMeFilterOptions(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAuth(w, r)
	if auth == nil {
		return
	}
	var res map[string]any
	var err error
	if auth.ViaAdminToken {
		res, err = s.svc.RequestFilterOptions(nil, true, nil)
	} else if auth.User == nil {
		kid := auth.APIKeyID
		res, err = s.svc.RequestFilterOptions(nil, true, &kid)
	} else {
		uid := auth.User.ID
		res, err = s.svc.RequestFilterOptions(&uid, false, nil)
	}
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleAdminFilterOptions(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	res, err := s.svc.RequestFilterOptions(nil, true, nil)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func parseRequestQuery(r *http.Request) service.RequestQuery {
	q := r.URL.Query()
	rq := service.RequestQuery{
		RangeName: q.Get("range"),
		CycleName: q.Get("cycle"),
		Start:     q.Get("start"),
		End:       q.Get("end"),
		Models:    q["model"],
		Tier:      q.Get("tier"),
		Provider:  q.Get("provider"),
		Status:    q.Get("status"),
		MinCost:   q.Get("min_cost"),
		MaxCost:   q.Get("max_cost"),
		QueryText: q.Get("q"),
		Sort:      q.Get("sort"),
		Page:      1,
		PageSize:  50,
	}
	if rq.RangeName == "" && q.Has("range") {
		rq.RangeName = ""
	} else if !q.Has("range") {
		rq.RangeName = "today"
	}
	if rq.Sort == "" {
		rq.Sort = "time_desc"
	}
	if v, err := strconv.Atoi(q.Get("hours")); err == nil && v > 0 {
		rq.CustomHours = &v
	}
	if v, err := strconv.ParseInt(q.Get("key_id"), 10, 64); err == nil && v > 0 {
		rq.KeyID = &v
	}
	if v, err := strconv.Atoi(q.Get("failure_code")); err == nil {
		rq.FailureCode = &v
	}
	if v, err := strconv.ParseInt(q.Get("min_tokens"), 10, 64); err == nil {
		rq.MinTokens = &v
	}
	if v, err := strconv.ParseInt(q.Get("max_tokens"), 10, 64); err == nil {
		rq.MaxTokens = &v
	}
	if v, err := strconv.ParseInt(q.Get("min_latency"), 10, 64); err == nil {
		rq.MinLatency = &v
	}
	if v, err := strconv.ParseInt(q.Get("max_latency"), 10, 64); err == nil {
		rq.MaxLatency = &v
	}
	if v, err := strconv.ParseInt(q.Get("min_ttft"), 10, 64); err == nil {
		rq.MinTTFT = &v
	}
	if v, err := strconv.ParseInt(q.Get("max_ttft"), 10, 64); err == nil {
		rq.MaxTTFT = &v
	}
	if v, err := strconv.ParseFloat(q.Get("min_tps"), 64); err == nil {
		rq.MinTPS = &v
	}
	if v, err := strconv.ParseFloat(q.Get("max_tps"), 64); err == nil {
		rq.MaxTPS = &v
	}
	if s := q.Get("long_context"); s == "true" {
		b := true
		rq.LongContext = &b
	} else if s == "false" {
		b := false
		rq.LongContext = &b
	}
	if v, err := strconv.Atoi(q.Get("page")); err == nil && v > 0 {
		rq.Page = v
	}
	if v, err := strconv.Atoi(q.Get("page_size")); err == nil && v > 0 {
		rq.PageSize = v
	}
	return rq
}

func (s *Server) handleMeEvents(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAuth(w, r)
	if auth == nil {
		return
	}
	rq := parseRequestQuery(r)
	allUsers := auth.User == nil
	if isReadOnlyGuest(auth) {
		kid := auth.APIKeyID
		rq.KeyID = &kid
	}
	var uid *int64
	if !allUsers {
		v := auth.User.ID
		uid = &v
	}
	res, err := s.svc.RequestHistory(uid, allUsers, rq)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleAdminEvents(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	res, err := s.svc.RequestHistory(nil, true, parseRequestQuery(r))
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func parseTimeParams(r *http.Request) (string, string, string, string, *int) {
	q := r.URL.Query()
	rn := q.Get("range")
	if rn == "" {
		rn = "today"
	}
	var ch *int
	if v, err := strconv.Atoi(q.Get("hours")); err == nil && v > 0 {
		ch = &v
	}
	return rn, q.Get("start"), q.Get("end"), q.Get("cycle"), ch
}

func (s *Server) handleRankings(w http.ResponseWriter, r *http.Request) {
	if s.requireFullUser(w, r) == nil {
		return
	}
	rn, st, en, cy, ch := parseTimeParams(r)
	sortBy := r.URL.Query().Get("sort")
	if sortBy == "" {
		sortBy = "cost"
	}
	res, err := s.svc.RankingSnapshot(rn, st, en, cy, sortBy, ch)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handlePricing(w http.ResponseWriter, r *http.Request) {
	if s.requireFullUser(w, r) == nil {
		return
	}
	res, err := s.svc.PricingSnapshot(r.URL.Query().Get("cycle"))
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleSitePulse(w http.ResponseWriter, r *http.Request) {
	if s.requireAuth(w, r) == nil {
		return
	}
	writeJSON(w, 200, s.svc.SitePulse())
}

func (s *Server) handleSiteStatus(w http.ResponseWriter, r *http.Request) {
	if s.requireAuth(w, r) == nil {
		return
	}
	rn, st, en, cy, ch := parseTimeParams(r)
	res, err := s.svc.SiteStatus(rn, st, en, cy, ch)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleSiteAccounts(w http.ResponseWriter, r *http.Request) {
	if s.requireAuth(w, r) == nil {
		return
	}
	res, err := s.svc.AccountsSnapshot(false)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleRefreshAccounts(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAuth(w, r)
	if auth == nil {
		return
	}
	if isReadOnlyGuest(auth) {
		writeDetail(w, 403, "未绑定 API Key 只能查看上游账号，不能刷新额度。")
		return
	}
	if !verifyCSRF(w, r, auth) {
		return
	}
	lkey := "admin-token"
	if auth.User != nil {
		lkey = strconv.FormatInt(auth.User.ID, 10)
	}
	if retry := s.quotaLimiter.Check(lkey); retry > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(retry))
		writeDetail(w, 429, "额度刷新操作过于频繁，请稍后再试。")
		return
	}
	var payload struct {
		AccountIDs []string `json:"account_ids"`
	}
	_ = decodeJSON(r, &payload)
	res, err := s.svc.RefreshAccountQuotas(payload.AccountIDs)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleAdminSnapshot(w http.ResponseWriter, r *http.Request) {
	if s.requireAdmin(w, r) == nil {
		return
	}
	var wg sync.WaitGroup
	var accts, recon, usage, admin map[string]any
	var usageErr, adminErr error

	wg.Add(4)
	go func() {
		defer wg.Done()
		var err error
		accts, err = s.svc.AccountsSnapshot(false)
		if err != nil {
			accts = map[string]any{"accounts": []any{}, "inspection": map[string]any{}, "error": err.Error()}
		}
	}()
	go func() {
		defer wg.Done()
		var err error
		recon, err = s.svc.ReconciliationCached()
		if err != nil {
			recon = map[string]any{"ok": false, "error": err.Error()}
		}
	}()
	go func() {
		defer wg.Done()
		usage, usageErr = s.svc.UsageSummary()
	}()
	go func() {
		defer wg.Done()
		admin, adminErr = s.svc.AdminSnapshot()
	}()
	wg.Wait()

	if usageErr != nil {
		handleErr(w, usageErr)
		return
	}
	if adminErr != nil {
		handleErr(w, adminErr)
		return
	}
	writeJSON(w, 200, map[string]any{
		"reconciliation": recon,
		"usage":          usage,
		"accounts":       accts,
		"admin":          admin,
	})
}

func (s *Server) handleResetAccountQuota(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	aid, _ := url.PathUnescape(r.PathValue("account_id"))
	var payload struct {
		Reason        string `json:"reason"`
		Confirmations int    `json:"confirmations"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	var opID *int64
	if auth.User != nil {
		v := auth.User.ID
		opID = &v
	}
	res, err := s.svc.ResetAccountQuota(aid, payload.Reason, payload.Confirmations, opID, "web-admin")
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleConfigAccountBilling(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	aid, _ := url.PathUnescape(r.PathValue("account_id"))
	var payload struct {
		GroupID           int64   `json:"group_id"`
		SubscriptionMode  string  `json:"subscription_mode"`
		PeriodStart       string  `json:"period_start"`
		PeriodEnd         string  `json:"period_end"`
		RecurringUnit     string  `json:"recurring_unit"`
		RecurringInterval *int    `json:"recurring_interval"`
		PeriodCost        *string `json:"period_cost"`
		Rate              *string `json:"rate"`
		Reason            string  `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	var pcCents, ratePPM *int64
	if payload.PeriodCost != nil && strings.TrimSpace(*payload.PeriodCost) != "" {
		v, err := service.ParseMoneyToCents(*payload.PeriodCost)
		if err != nil {
			handleErr(w, err)
			return
		}
		pcCents = &v
	}
	if payload.Rate != nil && strings.TrimSpace(*payload.Rate) != "" {
		v, err := service.ParseRateToPPM(*payload.Rate)
		if err != nil {
			handleErr(w, err)
			return
		}
		ratePPM = &v
	}
	res, err := s.svc.ConfigureAccountBilling(aid, service.AccountBillingInput{
		GroupID: payload.GroupID, SubscriptionMode: payload.SubscriptionMode,
		PeriodStart: payload.PeriodStart, PeriodEnd: payload.PeriodEnd,
		RecurringUnit: payload.RecurringUnit, RecurringInterval: payload.RecurringInterval,
		PeriodCostCents: pcCents, RatePPM: ratePPM, Reason: payload.Reason,
	})
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleSetUserAdmin(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	uid, err := strconv.ParseInt(r.PathValue("user_id"), 10, 64)
	if err != nil {
		writeDetail(w, 422, "invalid user_id")
		return
	}
	var payload struct {
		IsAdmin bool   `json:"is_admin"`
		Reason  string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	var opID *int64
	opType := "web-admin-token"
	if auth.User != nil {
		v := auth.User.ID
		opID = &v
		opType = "web-admin-user"
	}
	res, err := s.svc.SetUserAdmin(uid, payload.IsAdmin, payload.Reason, opID, opType)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func parseUpstreamCostPayloads(raw []struct {
	AccountID string  `json:"account_id"`
	GroupID   *int64  `json:"group_id"`
	FixedCost *string `json:"fixed_cost"`
	Rate      *string `json:"rate"`
}) ([]service.UpstreamCostInput, error) {
	if raw == nil {
		return nil, nil
	}
	out := make([]service.UpstreamCostInput, 0, len(raw))
	for _, item := range raw {
		var fc, rp *int64
		if item.FixedCost != nil && strings.TrimSpace(*item.FixedCost) != "" {
			v, err := service.ParseMoneyToCents(*item.FixedCost)
			if err != nil {
				return nil, err
			}
			fc = &v
		}
		if item.Rate != nil && strings.TrimSpace(*item.Rate) != "" {
			v, err := service.ParseRateToPPM(*item.Rate)
			if err != nil {
				return nil, err
			}
			rp = &v
		}
		out = append(out, service.UpstreamCostInput{
			AccountID: item.AccountID, GroupID: item.GroupID, FixedCostCents: fc, RatePPM: rp,
		})
	}
	return out, nil
}

func (s *Server) handleCreateCycle(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	var payload struct {
		Name           string  `json:"name"`
		Start          string  `json:"start"`
		End            string  `json:"end"`
		FixedCost      string  `json:"fixed_cost"`
		GradientRuleID *int64  `json:"gradient_rule_id"`
		Waiver         string  `json:"waiver"`
		UpstreamCosts  []struct {
			AccountID string  `json:"account_id"`
			GroupID   *int64  `json:"group_id"`
			FixedCost *string `json:"fixed_cost"`
			Rate      *string `json:"rate"`
		} `json:"upstream_costs"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	if strings.TrimSpace(payload.FixedCost) == "" {
		payload.FixedCost = "0"
	}
	fc, err := service.ParseMoneyToCents(payload.FixedCost)
	if err != nil {
		handleErr(w, err)
		return
	}
	ups, err := parseUpstreamCostPayloads(payload.UpstreamCosts)
	if err != nil {
		handleErr(w, err)
		return
	}
	if err := s.svc.CreateCycle(payload.Name, payload.Start, payload.End, fc, payload.Waiver, payload.GradientRuleID, ups, "web-admin", "admin-token"); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleConfigureCycle(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	cname, _ := url.PathUnescape(r.PathValue("cycle_name"))
	var payload struct {
		GradientRuleID *int64 `json:"gradient_rule_id"`
		Reason         string `json:"reason"`
		UpstreamCosts  []struct {
			AccountID string  `json:"account_id"`
			GroupID   *int64  `json:"group_id"`
			FixedCost *string `json:"fixed_cost"`
			Rate      *string `json:"rate"`
		} `json:"upstream_costs"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	ups, err := parseUpstreamCostPayloads(payload.UpstreamCosts)
	if err != nil {
		handleErr(w, err)
		return
	}
	if err := s.svc.ConfigureCycle(cname, payload.GradientRuleID, ups, payload.Reason); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handlePreviewCycle(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	cname, _ := url.PathUnescape(r.PathValue("cycle_name"))
	if err := s.svc.PreviewCycle(cname); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleCloseCycle(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	cname, _ := url.PathUnescape(r.PathValue("cycle_name"))
	var payload struct {
		ConfirmClose  bool `json:"confirm_close"`
		ConfirmWaiver bool `json:"confirm_waiver"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	if !payload.ConfirmClose {
		handleErr(w, &service.BillingError{Msg: "关闭账期前必须确认账单将被冻结"})
		return
	}
	var opID *int64
	if auth.User != nil {
		v := auth.User.ID
		opID = &v
	}
	if err := s.svc.CloseCycle(cname, opID, payload.ConfirmWaiver, "web-admin"); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleAddAdjustment(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	var payload struct {
		Cycle          string `json:"cycle"`
		TelegramUserID int64  `json:"telegram_user_id"`
		AmountCents    int64  `json:"amount_cents"`
		Reason         string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	if err := s.svc.AddAdjustment(payload.Cycle, payload.TelegramUserID, payload.AmountCents, payload.Reason, nil, "web-admin"); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleAddManualUsage(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	var payload struct {
		Cycle          string `json:"cycle"`
		PoolID         int64  `json:"pool_id"`
		GroupID        *int64 `json:"group_id"`
		TelegramUserID int64  `json:"telegram_user_id"`
		AmountUSD      string `json:"amount_usd"`
		Reason         string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	nano, err := service.ParseManualUsageToNano(payload.AmountUSD)
	if err != nil {
		handleErr(w, err)
		return
	}
	id, err := s.svc.AddManualUsageAdjustment(payload.Cycle, payload.PoolID, payload.TelegramUserID, nano, payload.Reason, nil, "web-admin", payload.GroupID)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleUpdateManualUsage(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeDetail(w, 422, "invalid id")
		return
	}
	var payload struct {
		Cycle          string `json:"cycle"`
		PoolID         int64  `json:"pool_id"`
		GroupID        *int64 `json:"group_id"`
		TelegramUserID int64  `json:"telegram_user_id"`
		AmountUSD      string `json:"amount_usd"`
		Reason         string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	nano, err := service.ParseManualUsageToNano(payload.AmountUSD)
	if err != nil {
		handleErr(w, err)
		return
	}
	uid, err := s.svc.UpdateManualUsageAdjustment(id, payload.Cycle, payload.PoolID, payload.TelegramUserID, nano, payload.Reason, nil, "web-admin", payload.GroupID)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": uid})
}

func (s *Server) handleTransferKey(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	var payload struct {
		KeyID           int64  `json:"key_id"`
		TelegramUserID  int64  `json:"telegram_user_id"`
		Reason          string `json:"reason"`
		ConfirmTransfer bool   `json:"confirm_transfer"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	if !payload.ConfirmTransfer {
		handleErr(w, &service.BillingError{Msg: "变更 Key 归属前必须明确确认"})
		return
	}
	if err := s.svc.TransferKey(payload.KeyID, payload.TelegramUserID, nil, payload.Reason, "web-admin"); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleCreatePool(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	var payload struct {
		Name         string `json:"name"`
		AuthPattern  string `json:"auth_pattern"`
		ModelPattern string `json:"model_pattern"`
		Priority     int    `json:"priority"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	if payload.Priority == 0 {
		payload.Priority = 100
	}
	if _, err := s.svc.CreatePool(payload.Name, payload.AuthPattern, payload.ModelPattern, payload.Priority); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleSyncPricing(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	var payload struct {
		Name   string `json:"name"`
		Reason string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	res, err := s.svc.SyncUpstreamPrices(payload.Name, "web-admin", "admin-token", payload.Reason)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleSetModelMultiplier(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	var payload struct {
		Model      string `json:"model"`
		Multiplier string `json:"multiplier"`
		Reason     string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	res, err := s.svc.SetModelMultiplier(payload.Model, payload.Multiplier, payload.Reason, "web-admin", "admin-token")
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleUpdatePricingRule(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	var payload struct {
		Model                     string `json:"model"`
		InputUSDPerMillion        string `json:"input_usd_per_million"`
		OutputUSDPerMillion       string `json:"output_usd_per_million"`
		CacheReadUSDPerMillion    string `json:"cache_read_usd_per_million"`
		CacheCreationUSDPerMillion string `json:"cache_creation_usd_per_million"`
		PriorityInput             *string `json:"priority_input_usd_per_million"`
		PriorityOutput            *string `json:"priority_output_usd_per_million"`
		PriorityCacheRead         *string `json:"priority_cache_read_usd_per_million"`
		PriorityCacheCreation     *string `json:"priority_cache_creation_usd_per_million"`
		FlexInput                 *string `json:"flex_input_usd_per_million"`
		FlexOutput                *string `json:"flex_output_usd_per_million"`
		FlexCacheRead             *string `json:"flex_cache_read_usd_per_million"`
		FlexCacheCreation         *string `json:"flex_cache_creation_usd_per_million"`
		ContextTiers              []struct {
			ThresholdTokens           int64  `json:"threshold_tokens"`
			ServiceTier               string `json:"service_tier"`
			InputUSDPerMillion        string `json:"input_usd_per_million"`
			OutputUSDPerMillion       string `json:"output_usd_per_million"`
			CacheReadUSDPerMillion    string `json:"cache_read_usd_per_million"`
			CacheCreationUSDPerMillion string `json:"cache_creation_usd_per_million"`
		} `json:"context_tiers"`
		VersionName string `json:"version_name"`
		Reason      string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}

	optRate := func(v *string, lbl string) (*int64, error) {
		if v == nil || strings.TrimSpace(*v) == "" {
			return nil, nil
		}
		n, err := service.ParseUSDPerMillionToNano(*v, lbl)
		if err != nil {
			return nil, err
		}
		return &n, nil
	}

	inR, err := service.ParseUSDPerMillionToNano(payload.InputUSDPerMillion, "Input 价格")
	if err != nil {
		handleErr(w, err)
		return
	}
	outR, err := service.ParseUSDPerMillionToNano(payload.OutputUSDPerMillion, "Output 价格")
	if err != nil {
		handleErr(w, err)
		return
	}
	crR, err := service.ParseUSDPerMillionToNano(payload.CacheReadUSDPerMillion, "Cache read 价格")
	if err != nil {
		handleErr(w, err)
		return
	}
	ccR, err := service.ParseUSDPerMillionToNano(payload.CacheCreationUSDPerMillion, "Cache creation 价格")
	if err != nil {
		handleErr(w, err)
		return
	}

	rule := &domain.ModelPriceRule{
		Model:                     payload.Model,
		InputNanoPerToken:         inR,
		OutputNanoPerToken:        outR,
		CacheReadNanoPerToken:     crR,
		CacheCreationNanoPerToken: ccR,
		LongInputMultiplierPPM:    1_000_000,
		LongOutputMultiplierPPM:   1_000_000,
		ContextTiersJSON:          "[]",
	}
	if rule.PriorityInputNano, err = optRate(payload.PriorityInput, "Priority Input"); err != nil {
		handleErr(w, err); return
	}
	if rule.PriorityOutputNano, err = optRate(payload.PriorityOutput, "Priority Output"); err != nil {
		handleErr(w, err); return
	}
	if rule.PriorityCacheReadNano, err = optRate(payload.PriorityCacheRead, "Priority Cache read"); err != nil {
		handleErr(w, err); return
	}
	if rule.PriorityCacheCreationNano, err = optRate(payload.PriorityCacheCreation, "Priority Cache creation"); err != nil {
		handleErr(w, err); return
	}
	if rule.FlexInputNano, err = optRate(payload.FlexInput, "Flex Input"); err != nil {
		handleErr(w, err); return
	}
	if rule.FlexOutputNano, err = optRate(payload.FlexOutput, "Flex Output"); err != nil {
		handleErr(w, err); return
	}
	if rule.FlexCacheReadNano, err = optRate(payload.FlexCacheRead, "Flex Cache read"); err != nil {
		handleErr(w, err); return
	}
	if rule.FlexCacheCreationNano, err = optRate(payload.FlexCacheCreation, "Flex Cache creation"); err != nil {
		handleErr(w, err); return
	}

	var ctxPrices []domain.ContextPrice
	for _, ct := range payload.ContextTiers {
		ci, err := service.ParseUSDPerMillionToNano(ct.InputUSDPerMillion, "上下文 Input")
		if err != nil { handleErr(w, err); return }
		co, err := service.ParseUSDPerMillionToNano(ct.OutputUSDPerMillion, "上下文 Output")
		if err != nil { handleErr(w, err); return }
		ccr, err := service.ParseUSDPerMillionToNano(ct.CacheReadUSDPerMillion, "上下文 Cache read")
		if err != nil { handleErr(w, err); return }
		ccc, err := service.ParseUSDPerMillionToNano(ct.CacheCreationUSDPerMillion, "上下文 Cache creation")
		if err != nil { handleErr(w, err); return }
		ctxPrices = append(ctxPrices, domain.ContextPrice{
			ServiceTier: ct.ServiceTier, Threshold: ct.ThresholdTokens,
			Input: ci, Output: co, CacheRead: ccr, CacheCreation: ccc,
		})
	}
	normCtx, err := domain.NormalizeContextPrices(ctxPrices)
	if err != nil {
		handleErr(w, &service.BillingError{Msg: "上下文价格无效：" + err.Error()})
		return
	}
	bCtx, _ := json.Marshal(normCtx)
	rule.ContextTiersJSON = string(bCtx)
	rule.ContextPrices = normCtx

	opType, opID := "web-admin-token", "admin-token"
	if auth.User != nil {
		opType = "web-admin-user"
		opID = strconv.FormatInt(auth.User.ID, 10)
	}
	res, err := s.svc.UpdatePricingRule(payload.Model, rule, payload.VersionName, payload.Reason, opType, opID)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleCreateGradient(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	var payload struct {
		Name        string           `json:"name"`
		Description string           `json:"description"`
		Tiers       []domain.TierRaw `json:"tiers"`
		Reason      string           `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	id, err := s.svc.CreateGradientRule(payload.Name, payload.Description, payload.Tiers, payload.Reason)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleUpdateGradient(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeDetail(w, 422, "invalid id")
		return
	}
	var payload struct {
		Name        string           `json:"name"`
		Description string           `json:"description"`
		Tiers       []domain.TierRaw `json:"tiers"`
		Reason      string           `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	if err := s.svc.UpdateGradientRule(id, payload.Name, payload.Description, payload.Tiers, payload.Reason); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteGradient(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeDetail(w, 422, "invalid id")
		return
	}
	var payload struct {
		Reason string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	if err := s.svc.DeleteGradientRule(id, payload.Reason); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleCreateUpstreamGroup(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	var payload struct {
		Name           string `json:"name"`
		GradientRuleID int64  `json:"gradient_rule_id"`
		Reason         string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	id, err := s.svc.CreateUpstreamGroup(payload.Name, payload.GradientRuleID, payload.Reason)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id})
}

func (s *Server) handleUpdateUpstreamGroup(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeDetail(w, 422, "invalid id")
		return
	}
	var payload struct {
		Name           string `json:"name"`
		GradientRuleID int64  `json:"gradient_rule_id"`
		Reason         string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	if err := s.svc.UpdateUpstreamGroup(id, payload.Name, payload.GradientRuleID, payload.Reason); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleDeleteUpstreamGroup(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeDetail(w, 422, "invalid id")
		return
	}
	var payload struct {
		Reason string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	if err := s.svc.DeleteUpstreamGroup(id, payload.Reason); err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (s *Server) handleUpdateKeyProfile(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	kid, err := strconv.ParseInt(r.PathValue("key_id"), 10, 64)
	if err != nil {
		writeDetail(w, 422, "invalid key_id")
		return
	}
	var payload struct {
		Name       string `json:"name"`
		Multiplier string `json:"multiplier"`
		Reason     string `json:"reason"`
	}
	if err := decodeJSON(r, &payload); err != nil {
		writeDetail(w, 422, "invalid payload")
		return
	}
	res, err := s.svc.UpdateUnownedKeyProfile(kid, payload.Name, payload.Multiplier, payload.Reason)
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func (s *Server) handleSyncCPAKeys(w http.ResponseWriter, r *http.Request) {
	auth := s.requireAdmin(w, r)
	if auth == nil || !verifyCSRF(w, r, auth) {
		return
	}
	res, err := s.svc.SyncCPAKeys()
	if err != nil {
		handleErr(w, err)
		return
	}
	writeJSON(w, 200, res)
}

func decodeJSON(r *http.Request, dst any) error {
	dec := json.NewDecoder(r.Body)
	dec.UseNumber()
	return dec.Decode(dst)
}

func writeJSON(w http.ResponseWriter, status int, data any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(data); err != nil {
		log.Printf("json encode error: %v", err)
	}
}

func writeDetail(w http.ResponseWriter, status int, msg string) {
	writeJSON(w, status, map[string]string{"detail": msg})
}

func handleErr(w http.ResponseWriter, err error) {
	var be *service.BillingError
	var de *service.DependencyError
	switch {
	case errors.As(err, &de):
		writeJSON(w, 503, map[string]string{"error": de.Msg})
	case errors.As(err, &be):
		writeJSON(w, 400, map[string]string{"error": be.Msg})
	default:
		log.Printf("internal error: %v", err)
		writeJSON(w, 500, map[string]string{"error": "内部服务错误"})
	}
}
