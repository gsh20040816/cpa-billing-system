package config

import (
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
)

type Settings struct {
	DatabasePath          string
	CPAMPDatabasePath     string
	CPAMPSourceName       string
	CPABaseURL            string
	CPAManagementKey      string
	CPAMPBaseURL          string
	CPAMPAdminKey         string
	KeyPepper             string
	SessionSecret         string
	AdminToken            string
	TelegramToken         string
	AdminUserIDs          map[int64]bool
	AllowedGroupIDs       map[int64]bool
	PublicBaseURL         string
	APIKeyPrefix          string
	Timezone              string
	Location              *time.Location
	WorkerIntervalSeconds float64
	ActionTTLSeconds      int64
	SessionTTLSeconds     int64
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func parseIDs(key string) map[int64]bool {
	out := make(map[int64]bool)
	for _, part := range strings.Split(os.Getenv(key), ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if id, err := strconv.ParseInt(part, 10, 64); err == nil {
			out[id] = true
		}
	}
	return out
}

func FromEnv(requireSecrets bool) (*Settings, error) {
	cpaKey := strings.TrimSpace(os.Getenv("CPA_MANAGEMENT_KEY"))
	pepper := strings.TrimSpace(os.Getenv("BILLING_KEY_PEPPER"))
	sessionSecret := strings.TrimSpace(os.Getenv("BILLING_SESSION_SECRET"))
	adminToken := strings.TrimSpace(os.Getenv("BILLING_ADMIN_TOKEN"))

	if requireSecrets {
		var missing []string
		if cpaKey == "" {
			missing = append(missing, "CPA_MANAGEMENT_KEY")
		}
		if pepper == "" {
			missing = append(missing, "BILLING_KEY_PEPPER")
		}
		if sessionSecret == "" {
			missing = append(missing, "BILLING_SESSION_SECRET")
		}
		if adminToken == "" {
			missing = append(missing, "BILLING_ADMIN_TOKEN")
		}
		if len(missing) > 0 {
			return nil, fmt.Errorf("missing required environment variables: %s", strings.Join(missing, ", "))
		}
	}

	tz := envOr("BILLING_TIMEZONE", "Asia/Shanghai")
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.FixedZone("CST", 8*3600)
	}

	interval := 10.0
	if raw := strings.TrimSpace(os.Getenv("BILLING_WORKER_INTERVAL_SECONDS")); raw != "" {
		if parsed, err := strconv.ParseFloat(raw, 64); err == nil && parsed > 0 {
			interval = parsed
		}
	}
	actionTTL := int64(600)
	if raw := strings.TrimSpace(os.Getenv("BILLING_ACTION_TTL_SECONDS")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			actionTTL = parsed
		}
	}
	sessionTTL := int64(43200)
	if raw := strings.TrimSpace(os.Getenv("BILLING_SESSION_TTL_SECONDS")); raw != "" {
		if parsed, err := strconv.ParseInt(raw, 10, 64); err == nil && parsed > 0 {
			sessionTTL = parsed
		}
	}

	prefix := strings.Trim(envOr("CPA_API_KEY_PREFIX", "sk-cpa"), "-")
	if prefix == "" {
		prefix = "sk-cpa"
	}

	return &Settings{
		DatabasePath:          envOr("BILLING_DATABASE_PATH", "/data/billing.sqlite"),
		CPAMPDatabasePath:     envOr("CPAMP_USAGE_DB", "/cpamp/usage.sqlite"),
		CPAMPSourceName:       envOr("CPAMP_SOURCE_NAME", "netcup-cpamp"),
		CPABaseURL:            strings.TrimRight(envOr("CPA_BASE_URL", "http://cli-proxy-api:8317"), "/"),
		CPAManagementKey:      cpaKey,
		CPAMPBaseURL:          strings.TrimRight(envOr("CPAMP_BASE_URL", "http://cpa-manager-plus:18317"), "/"),
		CPAMPAdminKey:         strings.TrimSpace(os.Getenv("CPAMP_ADMIN_KEY")),
		KeyPepper:             pepper,
		SessionSecret:         sessionSecret,
		AdminToken:            adminToken,
		TelegramToken:         strings.TrimSpace(os.Getenv("TG_BOT_TOKEN")),
		AdminUserIDs:          parseIDs("ADMIN_CHAT_IDS"),
		AllowedGroupIDs:       parseIDs("ALLOWED_GROUP_CHAT_IDS"),
		PublicBaseURL:         strings.TrimRight(envOr("BILLING_PUBLIC_URL", "https://billing.shgao.top"), "/"),
		APIKeyPrefix:          prefix,
		Timezone:              tz,
		Location:              loc,
		WorkerIntervalSeconds: interval,
		ActionTTLSeconds:      actionTTL,
		SessionTTLSeconds:     sessionTTL,
	}, nil
}
