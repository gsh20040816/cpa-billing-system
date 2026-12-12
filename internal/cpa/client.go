package cpa

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/gsh20040816/cpa-billing-system/internal/config"
	"github.com/gsh20040816/cpa-billing-system/internal/domain"
)

const (
	resetCreditSuccessCacheTTL = 300 * time.Second
	resetCreditRateLimitTTL    = 60 * time.Second
)

type resetCreditCacheEntry struct {
	expiresAt time.Time
	payload   *ResetCreditsPayload
	errMsg    string
}

type ResetCreditItem struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	GrantedAt any    `json:"granted_at"`
	ExpiresAt any    `json:"expires_at"`
}

type ResetCreditsPayload struct {
	AvailableCount int               `json:"available_count"`
	Credits        []ResetCreditItem `json:"credits"`
}

type Client struct {
	baseURL  string
	key      string
	http     *http.Client
	keyMu    sync.Mutex
	cacheMu  sync.Mutex
	rcCache  map[string]resetCreditCacheEntry
}

func NewClient(cfg *config.Settings) *Client {
	return &Client{
		baseURL: cfg.CPABaseURL,
		key:     cfg.CPAManagementKey,
		http:    &http.Client{Timeout: 8 * time.Second},
		rcCache: make(map[string]resetCreditCacheEntry),
	}
}

func (c *Client) request(method, path string, body any) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, c.baseURL+path, reader)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("CPA %s %s returned HTTP %d", method, path, resp.StatusCode)
	}
	return data, nil
}

func (c *Client) ListKeys() ([]string, error) {
	raw, err := c.request("GET", "/v0/management/api-keys", nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		APIKeys []string `json:"api-keys"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, errors.New("CPA api-keys response is invalid")
	}
	if payload.APIKeys == nil {
		return []string{}, nil
	}
	return payload.APIKeys, nil
}

func (c *Client) KeyIsActive(rawKey string) (bool, error) {
	keys, err := c.ListKeys()
	if err != nil {
		return false, err
	}
	candidate := domain.CPAMPKeyHash(rawKey)
	for _, k := range keys {
		if domain.ConstantEqual(domain.CPAMPKeyHash(k), candidate) {
			return true, nil
		}
	}
	return false, nil
}

func (c *Client) putKeys(keys []string) error {
	_, err := c.request("PUT", "/v0/management/api-keys", keys)
	return err
}

func (c *Client) AddKey(rawKey string) error {
	c.keyMu.Lock()
	defer c.keyMu.Unlock()
	keys, err := c.ListKeys()
	if err != nil {
		return err
	}
	for _, k := range keys {
		if domain.ConstantEqual(k, rawKey) {
			return nil
		}
	}
	return c.putKeys(append(keys, rawKey))
}

func (c *Client) RemoveKeyHash(keyHash string) (string, error) {
	c.keyMu.Lock()
	defer c.keyMu.Unlock()
	keys, err := c.ListKeys()
	if err != nil {
		return "", err
	}
	var removed string
	updated := make([]string, 0, len(keys))
	for _, k := range keys {
		if removed == "" && domain.ConstantEqual(domain.CPAMPKeyHash(k), keyHash) {
			removed = k
			continue
		}
		updated = append(updated, k)
	}
	if removed == "" {
		return "", nil
	}
	if err := c.putKeys(updated); err != nil {
		return "", err
	}
	return removed, nil
}

func (c *Client) ReplaceKeyHash(keyHash, newRawKey string) (string, error) {
	c.keyMu.Lock()
	defer c.keyMu.Unlock()
	keys, err := c.ListKeys()
	if err != nil {
		return "", err
	}
	var replaced string
	updated := make([]string, 0, len(keys))
	for _, k := range keys {
		if replaced == "" && domain.ConstantEqual(domain.CPAMPKeyHash(k), keyHash) {
			replaced = k
			updated = append(updated, newRawKey)
		} else {
			updated = append(updated, k)
		}
	}
	if replaced == "" {
		return "", errors.New("target API Key is no longer active in CPA")
	}
	if err := c.putKeys(updated); err != nil {
		return "", err
	}
	return replaced, nil
}

func (c *Client) Health() map[string]any {
	start := time.Now()
	keys, err := c.ListKeys()
	if err != nil {
		return map[string]any{"reachable": false, "error": "CPA 管理接口不可用"}
	}
	return map[string]any{
		"reachable":     true,
		"api_key_count": len(keys),
		"latency_ms":    time.Since(start).Milliseconds(),
	}
}

func (c *Client) AuthFiles() ([]map[string]any, error) {
	raw, err := c.request("GET", "/v0/management/auth-files", nil)
	if err != nil {
		return nil, err
	}
	var payload struct {
		Files []map[string]any `json:"files"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil || payload.Files == nil {
		return nil, errors.New("CPA auth-files response is invalid")
	}
	return payload.Files, nil
}

func (c *Client) UpstreamChannels() ([]map[string]any, error) {
	channels, err := c.AuthFiles()
	if err != nil {
		return nil, err
	}
	directSections := [][2]string{
		{"gemini-api-key", "Gemini"},
		{"interactions-api-key", "Gemini Interactions"},
		{"claude-api-key", "Claude"},
		{"vertex-api-key", "Vertex"},
		{"codex-api-key", "Codex"},
		{"xai-api-key", "xAI"},
	}
	for _, sec := range directSections {
		section, label := sec[0], sec[1]
		raw, err := c.request("GET", "/v0/management/"+section, nil)
		if err != nil {
			return nil, err
		}
		var payload map[string]json.RawMessage
		if err := json.Unmarshal(raw, &payload); err != nil {
			return nil, fmt.Errorf("CPA %s response is invalid", section)
		}
		var entries []map[string]any
		if rawEntries, ok := payload[section]; ok {
			if err := json.Unmarshal(rawEntries, &entries); err != nil {
				return nil, fmt.Errorf("CPA %s response is invalid", section)
			}
		}
		for pos, entry := range entries {
			authIndex := strings.TrimSpace(firstStr(entry["auth-index"], entry["auth_index"]))
			if authIndex == "" {
				continue
			}
			rawKey := strings.TrimSpace(firstStr(entry["api-key"], entry["api_key"]))
			keyLabel := fmt.Sprintf("#%d", pos+1)
			if rawKey != "" {
				keyLabel = domain.MaskAPIKey(rawKey)
			}
			channels = append(channels, map[string]any{
				"id":           section + ":" + authIndex,
				"auth_index":   authIndex,
				"account_type": "api_key",
				"type":         section,
				"provider":     strings.TrimSuffix(section, "-api-key"),
				"label":        fmt.Sprintf("%s API key %s", label, keyLabel),
				"disabled":     asBool(entry["disabled"]),
			})
		}
	}

	section := "openai-compatibility"
	raw, err := c.request("GET", "/v0/management/"+section, nil)
	if err != nil {
		return nil, err
	}
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(raw, &payload); err != nil {
		return nil, fmt.Errorf("CPA %s response is invalid", section)
	}
	var providers []map[string]any
	if rawProviders, ok := payload[section]; ok {
		if err := json.Unmarshal(rawProviders, &providers); err != nil {
			return nil, fmt.Errorf("CPA %s response is invalid", section)
		}
	}
	for _, prov := range providers {
		provName := strings.TrimSpace(firstStr(prov["name"]))
		if provName == "" {
			provName = "OpenAI-compatible"
		}
		entriesAny, _ := prov["api-key-entries"].([]any)
		for pos, entryAny := range entriesAny {
			entry, ok := entryAny.(map[string]any)
			if !ok {
				continue
			}
			authIndex := strings.TrimSpace(firstStr(entry["auth-index"], entry["auth_index"]))
			if authIndex == "" {
				continue
			}
			rawKey := strings.TrimSpace(firstStr(entry["api-key"], entry["api_key"]))
			keyLabel := fmt.Sprintf("#%d", pos+1)
			if rawKey != "" {
				keyLabel = domain.MaskAPIKey(rawKey)
			}
			channels = append(channels, map[string]any{
				"id":           section + ":" + authIndex,
				"auth_index":   authIndex,
				"account_type": "api_key",
				"type":         section,
				"provider":     provName,
				"label":        fmt.Sprintf("%s API key %s", provName, keyLabel),
				"disabled":     asBool(prov["disabled"]) || asBool(entry["disabled"]),
			})
		}
	}
	return channels, nil
}

func (c *Client) APICall(authIndex, method, targetURL string, headers map[string]string, data string) (map[string]any, error) {
	if headers == nil {
		headers = map[string]string{}
	}
	raw, err := c.request("POST", "/v0/management/api-call", map[string]any{
		"auth_index": authIndex,
		"method":     method,
		"url":        targetURL,
		"header":     headers,
		"data":       data,
	})
	if err != nil {
		return nil, err
	}
	var res map[string]any
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, errors.New("CPA api-call response is invalid")
	}
	return res, nil
}

func CodexHeaders(accountID string, resetCredits bool) map[string]string {
	h := map[string]string{
		"Authorization": "Bearer $TOKEN$",
		"Content-Type":  "application/json",
		"User-Agent":    "codex_cli_rs/0.76.0 (Debian 13.0.0; x86_64) WindowsTerminal",
	}
	if accountID != "" {
		h["Chatgpt-Account-Id"] = accountID
	}
	if resetCredits {
		h["Accept"] = "application/json"
		h["OpenAI-Beta"] = "codex-1"
		h["Originator"] = "Codex Desktop"
	}
	return h
}

func copyResetCredits(p *ResetCreditsPayload) *ResetCreditsPayload {
	cp := &ResetCreditsPayload{
		AvailableCount: p.AvailableCount,
		Credits:        make([]ResetCreditItem, len(p.Credits)),
	}
	copy(cp.Credits, p.Credits)
	return cp
}

func (c *Client) CodexResetCredits(authIndex, accountID string, force bool) (*ResetCreditsPayload, error) {
	cacheKey := authIndex + "|" + accountID
	now := time.Now()
	c.cacheMu.Lock()
	if entry, ok := c.rcCache[cacheKey]; ok {
		if entry.expiresAt.After(now) {
			if entry.errMsg != "" {
				c.cacheMu.Unlock()
				return nil, errors.New(entry.errMsg)
			}
			if !force && entry.payload != nil {
				res := copyResetCredits(entry.payload)
				c.cacheMu.Unlock()
				return res, nil
			}
		} else {
			delete(c.rcCache, cacheKey)
		}
	}
	c.cacheMu.Unlock()

	res, err := c.APICall(authIndex, "GET", "https://chatgpt.com/backend-api/wham/rate-limit-reset-credits", CodexHeaders(accountID, true), "")
	if err != nil {
		return nil, err
	}
	statusCode := asInt(res["status_code"])
	if statusCode < 200 || statusCode >= 300 {
		if statusCode == 429 {
			errMsg := fmt.Sprintf("CPA 主动重置次数读取被上游连接器限流（HTTP 429），将在 %d 秒后重试", int(resetCreditRateLimitTTL.Seconds()))
			c.cacheMu.Lock()
			c.rcCache[cacheKey] = resetCreditCacheEntry{expiresAt: time.Now().Add(resetCreditRateLimitTTL), errMsg: errMsg}
			c.cacheMu.Unlock()
			return nil, errors.New(errMsg)
		}
		return nil, fmt.Errorf("主动重置次数接口返回 HTTP %d", statusCode)
	}
	var payload map[string]any
	switch b := res["body"].(type) {
	case string:
		if strings.TrimSpace(b) != "" {
			if err := json.Unmarshal([]byte(b), &payload); err != nil {
				return nil, err
			}
		}
	case map[string]any:
		payload = b
	}
	if payload == nil {
		return nil, errors.New("主动重置次数响应不是 JSON 对象")
	}
	_, hasCredits := payload["credits"]
	_, hasAvail := payload["available_count"]
	_, hasAvailCamel := payload["availableCount"]
	if !hasCredits && !hasAvail && !hasAvailCamel {
		return nil, errors.New("主动重置次数响应格式无效")
	}

	var credits []ResetCreditItem
	if rawList, ok := payload["credits"].([]any); ok {
		for _, itemAny := range rawList {
			item, ok := itemAny.(map[string]any)
			if !ok {
				continue
			}
			resetType := strings.TrimSpace(firstStr(item["reset_type"], item["resetType"]))
			status := strings.TrimSpace(firstStr(item["status"]))
			expiresAt := firstVal(item["expires_at"], item["expiresAt"])
			if resetType != "codex_rate_limits" || status != "available" || expiresAt == nil {
				continue
			}
			credits = append(credits, ResetCreditItem{
				ID:        firstStr(item["id"]),
				Status:    status,
				GrantedAt: firstVal(item["granted_at"], item["grantedAt"]),
				ExpiresAt: expiresAt,
			})
		}
	}
	if credits == nil {
		credits = []ResetCreditItem{}
	}
	availVal := firstVal(payload["available_count"], payload["availableCount"])
	availCount := len(credits)
	if availVal != nil {
		availCount = asInt(availVal)
	}
	normalized := &ResetCreditsPayload{AvailableCount: availCount, Credits: credits}
	c.cacheMu.Lock()
	c.rcCache[cacheKey] = resetCreditCacheEntry{expiresAt: time.Now().Add(resetCreditSuccessCacheTTL), payload: normalized}
	c.cacheMu.Unlock()
	return copyResetCredits(normalized), nil
}

func (c *Client) ConsumeCodexResetCredit(authIndex, accountID string) (int, error) {
	bodyRaw, _ := json.Marshal(map[string]string{"redeem_request_id": uuid.NewString()})
	res, err := c.APICall(authIndex, "POST", "https://chatgpt.com/backend-api/wham/rate-limit-reset-credits/consume", CodexHeaders(accountID, false), string(bodyRaw))
	if err != nil {
		return 0, err
	}
	statusCode := asInt(res["status_code"])
	if statusCode < 200 || statusCode >= 300 {
		return 0, fmt.Errorf("上游主动重置接口返回 HTTP %d", statusCode)
	}
	var payload map[string]any
	switch b := res["body"].(type) {
	case string:
		if err := json.Unmarshal([]byte(b), &payload); err != nil {
			return 0, err
		}
	case map[string]any:
		payload = b
	}
	if payload == nil || firstStr(payload["code"]) != "reset" {
		return 0, errors.New("上游主动重置响应无效")
	}
	wr := firstVal(payload["windows_reset"], payload["windowsReset"])
	if wr == nil {
		return 0, errors.New("上游主动重置响应缺少 windows_reset")
	}
	c.cacheMu.Lock()
	delete(c.rcCache, authIndex+"|"+accountID)
	c.cacheMu.Unlock()
	return asInt(wr), nil
}

type CPAMPClient struct {
	baseURL string
	key     string
	http    *http.Client
}

func NewCPAMPClient(cfg *config.Settings) *CPAMPClient {
	return &CPAMPClient{
		baseURL: cfg.CPAMPBaseURL,
		key:     cfg.CPAMPAdminKey,
		http:    &http.Client{Timeout: 120 * time.Second},
	}
}

func (c *CPAMPClient) SyncModelPrices(models []string) (map[string]any, error) {
	if c.key == "" {
		return nil, errors.New("CPAMP 管理密钥未配置")
	}
	body, _ := json.Marshal(map[string]any{"models": models})
	req, err := http.NewRequest("POST", c.baseURL+"/v0/management/model-prices/sync", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+c.key)
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := strings.TrimSpace(string(raw))
		if len(detail) > 200 {
			detail = detail[:200] + "..."
		}
		if detail != "" {
			return nil, fmt.Errorf("CPAMP returned HTTP %d: %s", resp.StatusCode, detail)
		}
		return nil, fmt.Errorf("CPAMP returned HTTP %d", resp.StatusCode)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, errors.New("CPAMP model price sync response is invalid")
	}
	return out, nil
}

func firstVal(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

func firstStr(vals ...any) string {
	for _, v := range vals {
		if v != nil {
			if s, ok := v.(string); ok {
				if s != "" {
					return s
				}
			} else {
				return fmt.Sprint(v)
			}
		}
	}
	return ""
}

func asBool(v any) bool {
	switch x := v.(type) {
	case bool:
		return x
	case float64:
		return x != 0
	case int:
		return x != 0
	case string:
		return strings.EqualFold(x, "true") || x == "1"
	default:
		return false
	}
}

func asInt(v any) int {
	switch x := v.(type) {
	case int:
		return x
	case int64:
		return int(x)
	case float64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	default:
		return 0
	}
}
