package bot_test

import (
	"bytes"
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/bot"
	"github.com/gsh20040816/cpa-billing-system/internal/config"
	"github.com/gsh20040816/cpa-billing-system/internal/db"
	"github.com/gsh20040816/cpa-billing-system/internal/service"
)

type sentMsg struct {
	ChatID int64
	Text   string
	Markup *bot.InlineKeyboardMarkup
}

type mockTGAPI struct {
	username  string
	memberSt  string
	sent      []sentMsg
	edited    []sentMsg
	photos    [][]byte
	callbacks []string
}

func (m *mockTGAPI) GetMe(ctx context.Context) (*bot.TGUser, error) {
	if m.username == "" {
		return &bot.TGUser{ID: 1, IsBot: true, Username: "gaopi_bot"}, nil
	}
	return &bot.TGUser{ID: 1, IsBot: true, Username: m.username}, nil
}
func (m *mockTGAPI) GetUpdates(ctx context.Context, offset int64, timeout int) ([]bot.TGUpdate, error) {
	return nil, nil
}
func (m *mockTGAPI) GetChatMemberStatus(ctx context.Context, chatID, userID int64) (string, error) {
	if m.memberSt != "" {
		return m.memberSt, nil
	}
	return "member", nil
}
func (m *mockTGAPI) SendMessage(ctx context.Context, chatID int64, text, parseMode string, markup *bot.InlineKeyboardMarkup) error {
	m.sent = append(m.sent, sentMsg{ChatID: chatID, Text: text, Markup: markup})
	return nil
}
func (m *mockTGAPI) EditMessageText(ctx context.Context, chatID, messageID int64, text, parseMode string, markup *bot.InlineKeyboardMarkup) error {
	m.edited = append(m.edited, sentMsg{ChatID: chatID, Text: text, Markup: markup})
	return nil
}
func (m *mockTGAPI) AnswerCallbackQuery(ctx context.Context, callbackID, text string) error {
	m.callbacks = append(m.callbacks, callbackID)
	return nil
}
func (m *mockTGAPI) SendPhoto(ctx context.Context, chatID int64, filename string, data []byte, caption, parseMode string, markup *bot.InlineKeyboardMarkup) error {
	m.photos = append(m.photos, data)
	return nil
}
func (m *mockTGAPI) SetMyCommands(ctx context.Context, scope map[string]any, commands []bot.BotCommand) error {
	return nil
}

func TestBotCommandsAndChart(t *testing.T) {
	dir := t.TempDir()
	bDB, err := db.OpenBillingDB(filepath.Join(dir, "billing.sqlite"))
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	defer bDB.Close()
	if err := db.InitSchema(bDB); err != nil {
		t.Fatalf("init schema: %v", err)
	}
	loc, _ := time.LoadLocation("Asia/Shanghai")
	settings := &config.Settings{
		DatabasePath:          filepath.Join(dir, "billing.sqlite"),
		KeyPepper:             "pepper-b",
		SessionSecret:         "secret-b",
		AdminToken:            "admin-b",
		AdminUserIDs:          map[int64]bool{9001: true},
		AllowedGroupIDs:       map[int64]bool{},
		APIKeyPrefix:          "sk-cpa-",
		Timezone:              "Asia/Shanghai",
		Location:              loc,
		WorkerIntervalSeconds: 10,
	}
	svc := service.New(settings, bDB)
	if err := svc.Bootstrap(); err != nil {
		t.Fatalf("bootstrap: %v", err)
	}

	nowMs := time.Now().UnixMilli()
	hourMs := (nowMs / 3_600_000) * 3_600_000
	if _, err := bDB.Exec(`INSERT OR REPLACE INTO telegram_users (telegram_user_id, username, first_name, is_admin, registered_at_ms, last_seen_at_ms) VALUES (9001, 'adm', 'Admin', 1, ?, ?)`, nowMs, nowMs); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if _, err := bDB.Exec(`INSERT INTO api_keys (cpamp_hash, login_fingerprint, masked_value, display_name, status, current_owner_id, created_at_ms) VALUES ('hash9001', 'fp9001', 'sk-cpa-...9001', 'primary', 'active', 9001, ?)`, nowMs); err != nil {
		t.Fatalf("seed key: %v", err)
	}
	if _, err := bDB.Exec(`INSERT INTO usage_rollups_hourly (hour_ms, pricing_version_id, api_key_hash, telegram_user_id, model, request_count, total_tokens, cost_nano_usd, priced) VALUES (?, 1, 'hash9001', 9001, 'gpt-5', 3, 150000, 750000000, 1)`, hourMs); err != nil {
		t.Fatalf("seed rollup: %v", err)
	}

	api := &mockTGAPI{}
	b := bot.New(svc, api)
	ctx := context.Background()

	user := &bot.TGUser{ID: 9001, Username: "adm", FirstName: "Admin"}
	privChat := &bot.TGChat{ID: 9001, Type: "private"}

	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: user, Chat: privChat, Text: "/help"}})
	if len(api.sent) == 0 || !strings.Contains(api.sent[0].Text, "/renamekey") || !strings.Contains(api.sent[0].Text, "/mybill") {
		t.Fatalf("unexpected /help response: %+v", api.sent)
	}

	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: user, Chat: privChat, Text: "/mykey"}})
	if !strings.Contains(api.sent[len(api.sent)-1].Text, "primary") {
		t.Fatalf("expected primary key name in /mykey: %s", api.sent[len(api.sent)-1].Text)
	}

	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: user, Chat: privChat, Text: "/usage"}})
	if !strings.Contains(api.sent[len(api.sent)-1].Text, "0.7500") {
		t.Fatalf("expected 0.7500 cost in /usage: %s", api.sent[len(api.sent)-1].Text)
	}

	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: user, Chat: privChat, Text: "/chart 24"}})
	if len(api.photos) != 1 || !bytes.HasPrefix(api.photos[0], []byte("\x89PNG\r\n\x1a\n")) {
		t.Fatalf("expected valid PNG bytes from /chart")
	}

	// Private command rejected in non-private allowed chat.
	grpChat := &bot.TGChat{ID: -100123, Type: "supergroup"}
	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: user, Chat: grpChat, Text: "/mykey"}})
	if !strings.Contains(api.sent[len(api.sent)-1].Text, "私聊") {
		t.Fatalf("expected private chat warning: %s", api.sent[len(api.sent)-1].Text)
	}

	// Inline button cancel flow on /resetkey
	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: user, Chat: privChat, Text: "/resetkey"}})
	if api.sent[len(api.sent)-1].Markup == nil {
		t.Fatalf("expected inline keyboard confirmation for /resetkey")
	}
	b.HandleUpdate(ctx, bot.TGUpdate{CallbackQuery: &bot.TGCallbackQuery{
		ID: "cb1", From: user, Message: &bot.TGMessage{MessageID: 55, Chat: privChat}, Data: "kx",
	}})
	if len(api.edited) != 1 || !strings.Contains(api.edited[0].Text, "取消") {
		t.Fatalf("expected callback cancel edit: %+v", api.edited)
	}

	// SplitHTMLChunks check
	long := strings.Repeat("line\n", 1000)
	chunks := bot.SplitHTMLChunks(long, 300)
	if len(chunks) < 10 {
		t.Fatalf("expected multiple chunks, got %d", len(chunks))
	}

	// Non-admin user in ALLOWED_GROUP_CHAT_IDS group should succeed without DB allowed_chats row.
	settings.AllowedGroupIDs[-1003733006292] = true
	member := &bot.TGUser{ID: 8637673874, Username: "changingntt", FirstName: "Changing"}
	allowedGrp := &bot.TGChat{ID: -1003733006292, Type: "supergroup"}
	before := len(api.sent)
	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: member, Chat: allowedGrp, Text: "/usage"}})
	if len(api.sent) != before+1 || !strings.Contains(api.sent[len(api.sent)-1].Text, "0.7500") {
		t.Fatalf("expected /usage response in AllowedGroupIDs chat, got %+v", api.sent[before:])
	}

	// /id works and /users formats id/username/keys correctly.
	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: member, Chat: allowedGrp, Text: "/id"}})
	if !strings.Contains(api.sent[len(api.sent)-1].Text, "-1003733006292") {
		t.Fatalf("expected chat_id in /id response: %s", api.sent[len(api.sent)-1].Text)
	}
	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: user, Chat: privChat, Text: "/users"}})
	usersResp := api.sent[len(api.sent)-1].Text
	if !strings.Contains(usersResp, "9001") || !strings.Contains(usersResp, "@adm") || strings.Contains(usersResp, "<nil>") {
		t.Fatalf("unexpected /users response: %s", usersResp)
	}

	// Non-eligible user in unapproved group is ignored.
	api.memberSt = "left"
	unapprovedGrp := &bot.TGChat{ID: -100999999, Type: "supergroup"}
	before = len(api.sent)
	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: member, Chat: unapprovedGrp, Text: "/usage"}})
	if len(api.sent) != before {
		t.Fatalf("expected unapproved group message to be ignored, got %+v", api.sent[before:])
	}

	// Mentioning another bot in group should be ignored once botUsername is known via Run/ConfigureCommands.
	runCtx, cancel := context.WithCancel(ctx)
	cancel()
	b.Run(runCtx)
	before = len(api.sent)
	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: member, Chat: allowedGrp, Text: "/usage@other_bot"}})
	if len(api.sent) != before {
		t.Fatalf("expected command for @other_bot to be ignored, got %+v", api.sent[before:])
	}
	b.HandleUpdate(ctx, bot.TGUpdate{Message: &bot.TGMessage{From: member, Chat: allowedGrp, Text: "/usage@gaopi_bot"}})
	if len(api.sent) != before+1 {
		t.Fatalf("expected command for @gaopi_bot to be handled, got %+v", api.sent[before:])
	}
}
