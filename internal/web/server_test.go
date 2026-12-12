package web_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/config"
	"github.com/gsh20040816/cpa-billing-system/internal/db"
	"github.com/gsh20040816/cpa-billing-system/internal/domain"
	"github.com/gsh20040816/cpa-billing-system/internal/service"
	"github.com/gsh20040816/cpa-billing-system/internal/web"
)

func TestWebAuthAndEndpoints(t *testing.T) {
	dir := t.TempDir()
	bDB, err := db.OpenBillingDB(filepath.Join(dir, "billing.sqlite"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer bDB.Close()
	if err := db.InitSchema(bDB); err != nil {
		t.Fatalf("init schema: %v", err)
	}
	rawKey := "sk-cpa-web-test-123"
	mockCPA := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"api-keys": []string{rawKey}})
	}))
	defer mockCPA.Close()

	loc, _ := time.LoadLocation("Asia/Shanghai")
	settings := &config.Settings{
		DatabasePath:          filepath.Join(dir, "billing.sqlite"),
		CPABaseURL:            mockCPA.URL,
		CPAManagementKey:      "cpa-mgmt-test",
		KeyPepper:             "pepper-w",
		SessionSecret:         "secret-w",
		AdminToken:            "admin-w",
		AdminUserIDs:          map[int64]bool{777: true},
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

	nowMs := time.Now().UnixMilli()
	_ = svc.UpsertUser(service.TGUserInput{ID: 777, Username: "webuser", FirstName: "Web"}, true)
	_, _ = bDB.Exec(`INSERT INTO pricing_versions (name, status, source, created_at_ms, activated_at_ms) VALUES ('v1', 'active', 'test', ?, ?)`, nowMs, nowMs)
	_, _ = bDB.Exec(`INSERT INTO api_keys (cpamp_hash, login_fingerprint, masked_value, display_name, status, current_owner_id, created_at_ms) VALUES (?, ?, 'sk-cp...123', 'my-key', 'active', 777, ?)`,
		domain.CPAMPKeyHash(rawKey), domain.LoginFingerprint(rawKey, settings.KeyPepper), nowMs)

	srv := httptest.NewServer(web.NewServer(svc).Handler())
	defer srv.Close()

	// Health check
	resp, err := http.Get(srv.URL + "/healthz")
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("healthz failed: resp=%v err=%v", resp, err)
	}
	resp.Body.Close()

	// Login with API Key
	loginBody, _ := json.Marshal(map[string]string{"api_key": rawKey})
	resp, err = http.Post(srv.URL+"/auth/api-key/login", "application/json", bytes.NewReader(loginBody))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("user login failed: %v err=%v", resp, err)
	}
	cookies := resp.Cookies()
	var loginRes map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&loginRes)
	resp.Body.Close()

	csrfToken, _ := loginRes["csrf_token"].(string)
	if csrfToken == "" {
		t.Fatalf("expected csrf_token in login response: %+v", loginRes)
	}

	// Authenticated GET /api/users/777/summary
	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/users/777/summary", nil)
	for _, c := range cookies {
		req.AddCookie(c)
	}
	resp, err = http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("GET /api/users/777/summary failed: %v err=%v", resp, err)
	}
	resp.Body.Close()

	// Mutation without CSRF header fails (403)
	renamePayload, _ := json.Marshal(map[string]string{"name": "renamed-via-web"})
	reqMut, _ := http.NewRequest(http.MethodPatch, srv.URL+"/api/me/keys/1", bytes.NewReader(renamePayload))
	reqMut.Header.Set("Content-Type", "application/json")
	for _, c := range cookies {
		reqMut.AddCookie(c)
	}
	resp, _ = http.DefaultClient.Do(reqMut)
	if resp.StatusCode != 403 {
		t.Fatalf("expected 403 without CSRF, got %d", resp.StatusCode)
	}
	resp.Body.Close()

	// Mutation with CSRF header succeeds (200)
	reqMut.Header.Set("X-CSRF-Token", csrfToken)
	resp, err = http.DefaultClient.Do(reqMut)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("expected 200 with CSRF, got %v err=%v", resp, err)
	}
	resp.Body.Close()

	// Admin login + snapshot (verifying audits removed!)
	admBody, _ := json.Marshal(map[string]string{"management_token": "admin-w"})
	resp, err = http.Post(srv.URL+"/auth/admin/login", "application/json", bytes.NewReader(admBody))
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("admin login failed: %v err=%v", resp, err)
	}
	admCookies := resp.Cookies()
	resp.Body.Close()

	admReq, _ := http.NewRequest(http.MethodGet, srv.URL+"/api/admin/snapshot", nil)
	for _, c := range admCookies {
		admReq.AddCookie(c)
	}
	resp, err = http.DefaultClient.Do(admReq)
	if err != nil || resp.StatusCode != 200 {
		t.Fatalf("admin snapshot failed: %v err=%v", resp, err)
	}
	var snap map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&snap)
	resp.Body.Close()
	if _, hasAudits := snap["audits"]; hasAudits {
		t.Fatalf("audits field should be removed from admin snapshot")
	}
	if _, hasAdm := snap["admin"]; !hasAdm {
		t.Fatalf("expected admin field in snapshot")
	}

	// Root index serves Swiss HTML
	resp, err = http.Get(srv.URL + "/")
	if err != nil || resp.StatusCode != 200 || !strings.Contains(resp.Header.Get("Content-Type"), "text/html") {
		t.Fatalf("index HTML failed: %v", resp)
	}
	resp.Body.Close()
}
