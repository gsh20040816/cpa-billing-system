package bot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/gsh20040816/cpa-billing-system/internal/domain"
	"github.com/gsh20040816/cpa-billing-system/internal/service"
)

const commandMessageLimit = 3900

type BotCommand struct {
	Command     string `json:"command"`
	Description string `json:"description"`
}

var commonCommands = []BotCommand{
	{Command: "usage", Description: "查看总用量和最近 24 小时汇总"},
	{Command: "models", Description: "按模型查看调用次数与费用"},
	{Command: "ranking", Description: "查看用户用量排行榜"},
	{Command: "chart", Description: "生成小时级 Token 趋势图"},
	{Command: "accounts", Description: "查看上游账号状态与额度"},
	{Command: "billing", Description: "查看账期汇总与个人账单"},
	{Command: "id", Description: "查看当前会话与用户 ID"},
	{Command: "help", Description: "查看帮助和全部命令"},
}

var privateCommands = []BotCommand{
	{Command: "register", Description: "领取或查看你的 CPA API Key"},
	{Command: "mykey", Description: "查看当前持有的全部 API Key"},
	{Command: "renamekey", Description: "修改指定 API Key 的显示名称"},
	{Command: "resetkey", Description: "重置 API Key（支持按键选择与确认）"},
	{Command: "revoke", Description: "吊销 API Key（支持按键选择与确认）"},
	{Command: "mybill", Description: "查看当前或指定账期的个人账单"},
}

var adminCommands = []BotCommand{
	{Command: "billconfig", Description: "创建或配置账期"},
	{Command: "billcycles", Description: "查看全部账期"},
	{Command: "billcycle", Description: "修改未关账期的起止时间"},
	{Command: "stats", Description: "查看系统与用户统计"},
	{Command: "users", Description: "查看已注册用户列表"},
	{Command: "allowuser", Description: "手动允许用户领 Key"},
	{Command: "revokeuser", Description: "撤销用户资格并清理 Key"},
	{Command: "checkuser", Description: "检查用户群成员与资格状态"},
	{Command: "namekey", Description: "为无主 Key 设置别名"},
	{Command: "allowchat", Description: "添加群聊白名单"},
	{Command: "delchat", Description: "移除群聊白名单"},
	{Command: "listchats", Description: "查看全部群聊白名单"},
}

type TGUser struct {
	ID        int64  `json:"id"`
	IsBot     bool   `json:"is_bot"`
	Username  string `json:"username"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
}

type TGChat struct {
	ID   int64  `json:"id"`
	Type string `json:"type"`
}

type TGMessage struct {
	MessageID int64   `json:"message_id"`
	From      *TGUser `json:"from"`
	Chat      *TGChat `json:"chat"`
	Text      string  `json:"text"`
}

type TGCallbackQuery struct {
	ID      string     `json:"id"`
	From    *TGUser    `json:"from"`
	Message *TGMessage `json:"message"`
	Data    string     `json:"data"`
}

type TGChatMemberStatus struct {
	User   *TGUser `json:"user"`
	Status string  `json:"status"`
}

type TGChatMemberUpdated struct {
	Chat          *TGChat             `json:"chat"`
	NewChatMember *TGChatMemberStatus `json:"new_chat_member"`
}

type TGUpdate struct {
	UpdateID      int64                `json:"update_id"`
	Message       *TGMessage           `json:"message"`
	CallbackQuery *TGCallbackQuery     `json:"callback_query"`
	ChatMember    *TGChatMemberUpdated `json:"chat_member"`
}

type InlineButton struct {
	Text         string `json:"text"`
	CallbackData string `json:"callback_data,omitempty"`
}

type InlineKeyboardMarkup struct {
	InlineKeyboard [][]InlineButton `json:"inline_keyboard"`
}

type TelegramAPI interface {
	GetMe(ctx context.Context) (*TGUser, error)
	GetUpdates(ctx context.Context, offset int64, timeout int) ([]TGUpdate, error)
	GetChatMemberStatus(ctx context.Context, chatID, userID int64) (string, error)
	SendMessage(ctx context.Context, chatID int64, text string, parseMode string, markup *InlineKeyboardMarkup) error
	EditMessageText(ctx context.Context, chatID, messageID int64, text string, parseMode string, markup *InlineKeyboardMarkup) error
	AnswerCallbackQuery(ctx context.Context, callbackID, text string) error
	SendPhoto(ctx context.Context, chatID int64, filename string, data []byte, caption, parseMode string, markup *InlineKeyboardMarkup) error
	SetMyCommands(ctx context.Context, scope map[string]any, commands []BotCommand) error
}

type httpTelegramAPI struct {
	base   string
	client *http.Client
}

func NewHTTPTelegramAPI(token string) TelegramAPI {
	return &httpTelegramAPI{
		base: "https://api.telegram.org/bot" + strings.TrimSpace(token),
		client: &http.Client{
			Timeout: 45 * time.Second,
		},
	}
}

func (a *httpTelegramAPI) postJSON(ctx context.Context, method string, body any, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/"+method, bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	var wrap struct {
		OK          bool            `json:"ok"`
		Description string          `json:"description"`
		Result      json.RawMessage `json:"result"`
	}
	if err := json.Unmarshal(data, &wrap); err != nil {
		return fmt.Errorf("telegram %s decode: %w (status %d)", method, err, resp.StatusCode)
	}
	if !wrap.OK {
		return fmt.Errorf("telegram %s error (%d): %s", method, resp.StatusCode, wrap.Description)
	}
	if out != nil && len(wrap.Result) > 0 {
		return json.Unmarshal(wrap.Result, out)
	}
	return nil
}

func (a *httpTelegramAPI) GetMe(ctx context.Context) (*TGUser, error) {
	var me TGUser
	if err := a.postJSON(ctx, "getMe", map[string]any{}, &me); err != nil {
		return nil, err
	}
	return &me, nil
}

func (a *httpTelegramAPI) GetUpdates(ctx context.Context, offset int64, timeout int) ([]TGUpdate, error) {
	var updates []TGUpdate
	err := a.postJSON(ctx, "getUpdates", map[string]any{
		"offset":          offset,
		"timeout":         timeout,
		"allowed_updates": []string{"message", "callback_query", "chat_member"},
	}, &updates)
	return updates, err
}

func (a *httpTelegramAPI) GetChatMemberStatus(ctx context.Context, chatID, userID int64) (string, error) {
	var member struct {
		Status   string `json:"status"`
		IsMember bool   `json:"is_member"`
	}
	err := a.postJSON(ctx, "getChatMember", map[string]any{
		"chat_id": chatID,
		"user_id": userID,
	}, &member)
	if err == nil && member.Status == "restricted" && member.IsMember {
		return "member", nil
	}
	return member.Status, err
}

func (a *httpTelegramAPI) SendMessage(ctx context.Context, chatID int64, text string, parseMode string, markup *InlineKeyboardMarkup) error {
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	}
	if parseMode != "" {
		payload["parse_mode"] = parseMode
	}
	if markup != nil {
		payload["reply_markup"] = markup
	}
	return a.postJSON(ctx, "sendMessage", payload, nil)
}

func (a *httpTelegramAPI) EditMessageText(ctx context.Context, chatID, messageID int64, text string, parseMode string, markup *InlineKeyboardMarkup) error {
	payload := map[string]any{
		"chat_id":                  chatID,
		"message_id":               messageID,
		"text":                     text,
		"disable_web_page_preview": true,
	}
	if parseMode != "" {
		payload["parse_mode"] = parseMode
	}
	if markup != nil {
		payload["reply_markup"] = markup
	}
	return a.postJSON(ctx, "editMessageText", payload, nil)
}

func (a *httpTelegramAPI) AnswerCallbackQuery(ctx context.Context, callbackID, text string) error {
	payload := map[string]any{"callback_query_id": callbackID}
	if text != "" {
		payload["text"] = text
	}
	return a.postJSON(ctx, "answerCallbackQuery", payload, nil)
}

func (a *httpTelegramAPI) SendPhoto(ctx context.Context, chatID int64, filename string, data []byte, caption, parseMode string, markup *InlineKeyboardMarkup) error {
	var buf bytes.Buffer
	mw := multipart.NewWriter(&buf)
	_ = mw.WriteField("chat_id", strconv.FormatInt(chatID, 10))
	if caption != "" {
		_ = mw.WriteField("caption", caption)
	}
	if parseMode != "" {
		_ = mw.WriteField("parse_mode", parseMode)
	}
	if markup != nil {
		raw, _ := json.Marshal(markup)
		_ = mw.WriteField("reply_markup", string(raw))
	}
	fw, err := mw.CreateFormFile("photo", filename)
	if err != nil {
		return err
	}
	if _, err := fw.Write(data); err != nil {
		return err
	}
	if err := mw.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.base+"/sendPhoto", &buf)
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := a.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	var wrap struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if err := json.Unmarshal(body, &wrap); err != nil {
		return fmt.Errorf("telegram sendPhoto decode: %w", err)
	}
	if !wrap.OK {
		return fmt.Errorf("telegram sendPhoto error: %s", wrap.Description)
	}
	return nil
}

func (a *httpTelegramAPI) SetMyCommands(ctx context.Context, scope map[string]any, commands []BotCommand) error {
	return a.postJSON(ctx, "setMyCommands", map[string]any{
		"commands": commands,
		"scope":    scope,
	}, nil)
}

type Bot struct {
	svc         *service.Service
	api         TelegramAPI
	botUsername string
}

func New(svc *service.Service, api TelegramAPI) *Bot {
	if api == nil && svc != nil && strings.TrimSpace(svc.Settings.TelegramToken) != "" {
		api = NewHTTPTelegramAPI(svc.Settings.TelegramToken)
	}
	return &Bot{svc: svc, api: api}
}

func (b *Bot) ConfigureCommands(ctx context.Context) {
	if b.api == nil {
		return
	}
	if err := b.api.SetMyCommands(ctx, map[string]any{"type": "default"}, commonCommands); err != nil {
		log.Printf("bot setMyCommands default warning: %v", err)
	}
	priv := append(append([]BotCommand{}, privateCommands...), commonCommands...)
	if err := b.api.SetMyCommands(ctx, map[string]any{"type": "all_private_chats"}, priv); err != nil {
		log.Printf("bot setMyCommands private warning: %v", err)
	}
	admAll := append(append(append([]BotCommand{}, adminCommands...), privateCommands...), commonCommands...)
	for uid := range b.svc.Settings.AdminUserIDs {
		if err := b.api.SetMyCommands(ctx, map[string]any{"type": "chat", "chat_id": uid}, admAll); err != nil {
			log.Printf("bot setMyCommands admin %d warning: %v", uid, err)
		}
	}
}

func (b *Bot) Run(ctx context.Context) {
	if b.api == nil {
		log.Printf("telegram bot disabled (empty TG_BOT_TOKEN)")
		return
	}
	if me, err := b.api.GetMe(ctx); err != nil {
		log.Printf("telegram getMe warning: %v", err)
	} else if me != nil {
		b.botUsername = strings.TrimSpace(me.Username)
	}
	b.ConfigureCommands(ctx)
	var offset int64
	for {
		select {
		case <-ctx.Done():
			return
		default:
		}
		updates, err := b.api.GetUpdates(ctx, offset, 25)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("telegram getUpdates error: %v", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(3 * time.Second):
			}
			continue
		}
		for _, upd := range updates {
			if upd.UpdateID >= offset {
				offset = upd.UpdateID + 1
			}
			b.HandleUpdate(ctx, upd)
		}
	}
}

func (b *Bot) HandleUpdate(ctx context.Context, upd TGUpdate) {
	if upd.ChatMember != nil {
		b.handleChatMember(upd.ChatMember)
	}
	if upd.CallbackQuery != nil {
		b.handleCallback(ctx, upd.CallbackQuery)
	}
	if upd.Message != nil {
		b.handleMessage(ctx, upd.Message)
	}
}

func (b *Bot) handleChatMember(cm *TGChatMemberUpdated) {
	if cm == nil || cm.Chat == nil || cm.NewChatMember == nil || cm.NewChatMember.User == nil {
		return
	}
	if !b.svc.Settings.AllowedGroupIDs[cm.Chat.ID] {
		return
	}
	u := cm.NewChatMember.User
	if u.IsBot {
		return
	}
	st := cm.NewChatMember.Status
	legal := st == "creator" || st == "administrator" || st == "member"
	_ = b.svc.SetMembership(tgInput(u), cm.Chat.ID, st, legal)
}

func (b *Bot) isAdmin(userID int64) bool {
	if b.svc.Settings.AdminUserIDs[userID] {
		return true
	}
	var isAdm int
	_ = b.svc.DB.QueryRow(`SELECT is_admin FROM telegram_users WHERE telegram_user_id = ?`, userID).Scan(&isAdm)
	return isAdm != 0
}

func (b *Bot) isAllowedChat(chat *TGChat, userID int64) bool {
	if chat == nil {
		return false
	}
	if chat.Type == "private" || b.isAdmin(userID) || b.svc.Settings.AllowedGroupIDs[chat.ID] {
		return true
	}
	return b.svc.ChatIsAllowed(chat.ID)
}

func (b *Bot) isEligible(ctx context.Context, user *TGUser) bool {
	if user == nil || user.IsBot {
		return false
	}
	maxAge := int64(3600_000)
	if b.svc.UserIsEligibleCached(user.ID, &maxAge) {
		return true
	}
	if len(b.svc.Settings.AllowedGroupIDs) > 0 && b.api != nil {
		for gid := range b.svc.Settings.AllowedGroupIDs {
			st, err := b.api.GetChatMemberStatus(ctx, gid, user.ID)
			if err != nil {
				continue
			}
			legal := st == "creator" || st == "administrator" || st == "member"
			_ = b.svc.SetMembership(tgInput(user), gid, st, legal)
			if legal {
				return true
			}
		}
	}
	return b.svc.UserIsEligibleCached(user.ID, nil)
}

func (b *Bot) sendHTML(ctx context.Context, chatID int64, text string, markup *InlineKeyboardMarkup) {
	chunks := SplitHTMLChunks(text, commandMessageLimit)
	for i, ch := range chunks {
		var mk *InlineKeyboardMarkup
		if i == len(chunks)-1 {
			mk = markup
		}
		if err := b.api.SendMessage(ctx, chatID, ch, "HTML", mk); err != nil {
			log.Printf("telegram sendMessage error: %v", err)
		}
	}
}

func (b *Bot) handleMessage(ctx context.Context, msg *TGMessage) {
	if msg.From == nil || msg.Chat == nil || msg.From.IsBot {
		return
	}
	text := strings.TrimSpace(msg.Text)
	if !strings.HasPrefix(text, "/") {
		return
	}
	fields := strings.Fields(text)
	cmdTok := strings.TrimPrefix(fields[0], "/")
	if idx := strings.IndexByte(cmdTok, '@'); idx >= 0 {
		mention := cmdTok[idx+1:]
		cmdTok = cmdTok[:idx]
		if b.botUsername != "" && !strings.EqualFold(mention, b.botUsername) {
			return
		}
	}
	cmd := strings.ToLower(cmdTok)
	_ = b.svc.UpsertUser(tgInput(msg.From), false)

	if !b.isAllowedChat(msg.Chat, msg.From.ID) && !b.isEligible(ctx, msg.From) {
		return
	}

	args := fields[1:]
	isPrivate := msg.Chat.Type == "private"
	isAdm := b.isAdmin(msg.From.ID)

	requirePrivate := func() bool {
		if !isPrivate {
			b.sendHTML(ctx, msg.Chat.ID, "请在私聊中执行此命令，避免泄露 API Key 或个人账单详情。", nil)
			return false
		}
		return true
	}

	switch cmd {
	case "start", "help":
		b.sendHTML(ctx, msg.Chat.ID, b.renderHelp(isPrivate, isAdm), nil)

	case "id":
		b.sendHTML(ctx, msg.Chat.ID, fmt.Sprintf(
			"chat_id: <code>%d</code>\nuser_id: <code>%d</code>\ntype: <code>%s</code>",
			msg.Chat.ID, msg.From.ID, html.EscapeString(msg.Chat.Type),
		), nil)

	case "register":
		if !requirePrivate() {
			return
		}
		if !b.isEligible(ctx, msg.From) {
			b.sendHTML(ctx, msg.Chat.ID, "未检测到受邀群成员资格或管理员白名单权限，暂时无法领取 API Key。", nil)
			return
		}
		rawKey, err := b.svc.RegisterKey(tgInput(msg.From))
		if err != nil {
			b.sendHTML(ctx, msg.Chat.ID, "领取失败："+html.EscapeString(err.Error()), nil)
			return
		}
		var sb strings.Builder
		sb.WriteString("<b>API Key 已签发</b>\n\n")
		sb.WriteString("<pre>" + html.EscapeString(rawKey) + "</pre>\n")
		sb.WriteString("请妥善保存，此完整明文 Key 仅在领取或重置时展示一次。")
		if u := strings.TrimSpace(b.svc.Settings.PublicBaseURL); u != "" {
			sb.WriteString("\nWeb 面板：" + html.EscapeString(u))
		}
		b.sendHTML(ctx, msg.Chat.ID, sb.String(), nil)

	case "mykey":
		if !requirePrivate() {
			return
		}
		keys, err := b.svc.ActiveKeys(msg.From.ID)
		if err != nil {
			b.sendHTML(ctx, msg.Chat.ID, "查询失败："+html.EscapeString(err.Error()), nil)
			return
		}
		if len(keys) == 0 {
			b.sendHTML(ctx, msg.Chat.ID, "当前没有生效中的 API Key，请先使用 /register 领取。", nil)
			return
		}
		var sb strings.Builder
		sb.WriteString("<b>当前持有 API Key</b>\n")
		for _, k := range keys {
			name := k.DisplayName
			if name == "" {
				name = "未命名"
			}
			created := time.UnixMilli(k.CreatedAtMs).In(b.svc.Settings.Location).Format("2006-01-02 15:04")
			sb.WriteString(fmt.Sprintf("\n• <code>#%d</code> %s — <code>%s</code> (%s)",
				k.ID, html.EscapeString(name), html.EscapeString(k.MaskedValue), created))
		}
		sb.WriteString("\n\n可用 <code>/renamekey ID 名称</code> 重命名，或使用 /resetkey /revoke。")
		b.sendHTML(ctx, msg.Chat.ID, sb.String(), nil)

	case "renamekey":
		if !requirePrivate() {
			return
		}
		if len(args) < 2 {
			b.sendHTML(ctx, msg.Chat.ID, "用法：<code>/renamekey KEY_ID 新名称</code>", nil)
			return
		}
		kid, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			b.sendHTML(ctx, msg.Chat.ID, "KEY_ID 必须是整数。", nil)
			return
		}
		name := strings.Join(args[1:], " ")
		res, err := b.svc.RenameKey(msg.From.ID, kid, name)
		if err != nil {
			b.sendHTML(ctx, msg.Chat.ID, "重命名失败："+html.EscapeString(err.Error()), nil)
			return
		}
		b.sendHTML(ctx, msg.Chat.ID, fmt.Sprintf("Key <code>#%d</code> (<code>%s</code>) 已更名为 <b>%s</b>。",
			kid, html.EscapeString(strVal(res["masked"])), html.EscapeString(name)), nil)

	case "resetkey", "revoke":
		if !requirePrivate() {
			return
		}
		b.startKeyAction(ctx, msg.Chat.ID, msg.From.ID, cmd, args)

	case "mybill":
		if !requirePrivate() {
			return
		}
		cycleName := ""
		if len(args) > 0 {
			cycleName = args[0]
		}
		b.sendHTML(ctx, msg.Chat.ID, b.renderMyBill(msg.From.ID, cycleName), nil)

	case "usage":
		b.sendHTML(ctx, msg.Chat.ID, b.renderUsage(), nil)

	case "models":
		b.sendHTML(ctx, msg.Chat.ID, b.renderModels(), nil)

	case "ranking":
		rng := "7d"
		sortBy := "cost"
		if len(args) >= 1 && strings.TrimSpace(args[0]) != "" {
			rng = strings.ToLower(args[0])
		}
		if len(args) >= 2 && strings.TrimSpace(args[1]) != "" {
			sortBy = strings.ToLower(args[1])
		}
		txt, mk := b.renderRanking(rng, sortBy)
		b.sendHTML(ctx, msg.Chat.ID, txt, mk)

	case "chart":
		hours := 24
		if len(args) >= 1 {
			if v, err := strconv.Atoi(args[0]); err == nil && v >= 1 && v <= 168 {
				hours = v
			}
		}
		b.sendChart(ctx, msg.Chat.ID, hours)

	case "accounts":
		b.sendHTML(ctx, msg.Chat.ID, b.renderAccounts(), nil)

	case "billing", "bill":
		cycleName := ""
		if len(args) > 0 {
			cycleName = args[0]
		}
		var caller *int64
		if isPrivate {
			id := msg.From.ID
			caller = &id
		}
		b.sendHTML(ctx, msg.Chat.ID, b.renderBilling(cycleName, caller), nil)

	// --- Admin Commands ---
	case "billconfig", "billcycles", "billcycle", "stats", "users", "allowuser", "revokeuser", "checkuser", "namekey", "allowchat", "delchat", "listchats":
		if !isAdm {
			b.sendHTML(ctx, msg.Chat.ID, "仅管理员可执行此命令。", nil)
			return
		}
		b.handleAdminCommand(ctx, msg, cmd, args)

	default:
		b.sendHTML(ctx, msg.Chat.ID, "未知命令，使用 /help 查看可用指令。", nil)
	}
}

func (b *Bot) startKeyAction(ctx context.Context, chatID, userID int64, cmd string, args []string) {
	action := "reset"
	label := "重置"
	if cmd == "revoke" {
		action = "revoke"
		label = "吊销"
	}
	keys, err := b.svc.ActiveKeys(userID)
	if err != nil {
		b.sendHTML(ctx, chatID, "读取 Key 失败："+html.EscapeString(err.Error()), nil)
		return
	}
	if len(keys) == 0 {
		b.sendHTML(ctx, chatID, "当前没有生效中的 API Key，请先使用 /register 领取。", nil)
		return
	}

	var target *service.APIKeyItem
	if len(args) >= 1 {
		kid, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			b.sendHTML(ctx, chatID, "KEY_ID 必须是整数。", nil)
			return
		}
		for i := range keys {
			if keys[i].ID == kid {
				target = &keys[i]
				break
			}
		}
		if target == nil {
			b.sendHTML(ctx, chatID, "未找到该生效中的 KEY_ID。", nil)
			return
		}
	} else if len(keys) == 1 {
		target = &keys[0]
	}

	if target == nil {
		var rows [][]InlineButton
		for _, k := range keys {
			name := k.DisplayName
			if name == "" {
				name = k.MaskedValue
			}
			rows = append(rows, []InlineButton{{
				Text:         fmt.Sprintf("#%d %s (%s)", k.ID, name, k.MaskedValue),
				CallbackData: fmt.Sprintf("ka:%s:%d", action, k.ID),
			}})
		}
		rows = append(rows, []InlineButton{{Text: "取消", CallbackData: "kx"}})
		b.sendHTML(ctx, chatID, fmt.Sprintf("请选择要%s的 API Key：", label), &InlineKeyboardMarkup{InlineKeyboard: rows})
		return
	}

	mk := &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineButton{
			{
				{Text: "确认" + label, CallbackData: fmt.Sprintf("kc:%s:%d", action, target.ID)},
				{Text: "取消", CallbackData: "kx"},
			},
		},
	}
	desc := target.MaskedValue
	if target.DisplayName != "" {
		desc = target.DisplayName + " (" + target.MaskedValue + ")"
	}
	b.sendHTML(ctx, chatID, fmt.Sprintf("确认要%s Key <code>#%d</code> (%s) 吗？此操作会立即同步到 CPA 上游。",
		label, target.ID, html.EscapeString(desc)), mk)
}

func (b *Bot) handleCallback(ctx context.Context, cq *TGCallbackQuery) {
	if cq.From == nil || cq.Message == nil || cq.Message.Chat == nil {
		return
	}
	_ = b.api.AnswerCallbackQuery(ctx, cq.ID, "")
	chatID := cq.Message.Chat.ID
	msgID := cq.Message.MessageID
	uid := cq.From.ID
	data := strings.TrimSpace(cq.Data)

	switch {
	case data == "kx":
		_ = b.api.EditMessageText(ctx, chatID, msgID, "操作已取消。", "HTML", nil)

	case strings.HasPrefix(data, "ka:"):
		parts := strings.Split(data, ":")
		if len(parts) != 3 {
			return
		}
		action, kidStr := parts[1], parts[2]
		kid, err := strconv.ParseInt(kidStr, 10, 64)
		if err != nil {
			return
		}
		label := "重置"
		if action == "revoke" {
			label = "吊销"
		}
		mk := &InlineKeyboardMarkup{
			InlineKeyboard: [][]InlineButton{
				{
					{Text: "确认" + label, CallbackData: fmt.Sprintf("kc:%s:%d", action, kid)},
					{Text: "取消", CallbackData: "kx"},
				},
			},
		}
		_ = b.api.EditMessageText(ctx, chatID, msgID, fmt.Sprintf("确认要%s Key <code>#%d</code> 吗？", label, kid), "HTML", mk)

	case strings.HasPrefix(data, "kc:"):
		if cq.Message.Chat.Type != "private" {
			return
		}
		parts := strings.Split(data, ":")
		if len(parts) != 3 {
			return
		}
		action := parts[1]
		kid, err := strconv.ParseInt(parts[2], 10, 64)
		if err != nil {
			return
		}
		if action != "reset" && action != "revoke" {
			return
		}
		res, err := b.svc.ExecuteKeyAction(uid, action, &kid, "telegram", strconv.FormatInt(uid, 10))
		if err != nil {
			_ = b.api.EditMessageText(ctx, chatID, msgID, "执行失败："+html.EscapeString(err.Error()), "HTML", nil)
			return
		}
		if action == "revoke" {
			_ = b.api.EditMessageText(ctx, chatID, msgID, fmt.Sprintf("Key <code>#%d</code> 已吊销。", kid), "HTML", nil)
			return
		}
		newKey := strVal(res["new_api_key"])
		_ = b.api.EditMessageText(ctx, chatID, msgID,
			fmt.Sprintf("<b>Key #%d 已重置</b>\n\n新 Key：\n<pre>%s</pre>", kid, html.EscapeString(newKey)), "HTML", nil)

	case strings.HasPrefix(data, "rk:"):
		parts := strings.Split(data, ":")
		if len(parts) != 3 {
			return
		}
		txt, mk := b.renderRanking(parts[1], parts[2])
		_ = b.api.EditMessageText(ctx, chatID, msgID, txt, "HTML", mk)

	case strings.HasPrefix(data, "ch:"):
		h, err := strconv.Atoi(strings.TrimPrefix(data, "ch:"))
		if err != nil || h < 1 || h > 168 {
			return
		}
		b.sendChart(ctx, chatID, h)
	}
}

func (b *Bot) handleAdminCommand(ctx context.Context, msg *TGMessage, cmd string, args []string) {
	chatID := msg.Chat.ID
	switch cmd {
	case "stats":
		totalUsers, activeKeys, err := b.svc.UserStats()
		if err != nil {
			b.sendHTML(ctx, chatID, "统计读取失败："+html.EscapeString(err.Error()), nil)
			return
		}
		uSum, _ := b.svc.UsageSummary()
		b.sendHTML(ctx, chatID, fmt.Sprintf(
			"<b>系统统计</b>\n• 注册用户：%d\n• 生效 Key：%d\n• 累计请求：%s\n• 累计费用：$%s",
			totalUsers, activeKeys,
			html.EscapeString(fmt.Sprintf("%v", uSum["total_requests"])),
			html.EscapeString(strVal(uSum["total_cost"])),
		), nil)

	case "users":
		users, err := b.svc.ListUsers(50)
		if err != nil {
			b.sendHTML(ctx, chatID, "读取失败："+html.EscapeString(err.Error()), nil)
			return
		}
		if len(users) == 0 {
			b.sendHTML(ctx, chatID, "暂无已注册用户。", nil)
			return
		}
		var sb strings.Builder
		sb.WriteString("<b>注册用户列表</b>\n")
		for _, u := range users {
			uid := int64Val(u["id"])
			adm := ""
			if b.isAdmin(uid) {
				adm = " [admin]"
			}
			regMark := ""
			if reg, _ := u["registered"].(bool); !reg {
				regMark = " [未领Key]"
			}
			uname := strVal(u["username"])
			if uname != "" && uname != "-" {
				uname = "@" + uname
			}
			sb.WriteString(fmt.Sprintf("\n• <code>%d</code> %s%s%s (%v keys)",
				uid, html.EscapeString(uname), adm, regMark, u["keys"]))
		}
		b.sendHTML(ctx, chatID, sb.String(), nil)

	case "allowuser", "revokeuser", "checkuser":
		if len(args) < 1 {
			b.sendHTML(ctx, chatID, fmt.Sprintf("用法：<code>/%s TELEGRAM_USER_ID</code>", cmd), nil)
			return
		}
		uid, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			b.sendHTML(ctx, chatID, "TELEGRAM_USER_ID 必须是整数。", nil)
			return
		}
		switch cmd {
		case "allowuser":
			if err := b.svc.SetManualAllowed(uid, true); err != nil {
				b.sendHTML(ctx, chatID, "操作失败："+html.EscapeString(err.Error()), nil)
				return
			}
			b.sendHTML(ctx, chatID, fmt.Sprintf("已允许用户 <code>%d</code> 手动领 Key。", uid), nil)
		case "revokeuser":
			n, err := b.svc.RevokeUser(uid)
			if err != nil {
				b.sendHTML(ctx, chatID, "操作失败："+html.EscapeString(err.Error()), nil)
				return
			}
			b.sendHTML(ctx, chatID, fmt.Sprintf("已撤销用户 <code>%d</code> 资格并清理 %d 个 Key。", uid, n), nil)
		case "checkuser":
			eligible := b.svc.UserIsEligibleCached(uid, nil)
			keys, _ := b.svc.ActiveKeys(uid)
			var manual, isAdm int
			_ = b.svc.DB.QueryRow(`SELECT manual_allowed, is_admin FROM telegram_users WHERE telegram_user_id = ?`, uid).Scan(&manual, &isAdm)
			b.sendHTML(ctx, chatID, fmt.Sprintf(
				"<b>用户 <code>%d</code> 状态</b>\n• 允许领 Key：%v\n• 手动白名单：%v\n• 管理员：%v\n• 生效 Key 数：%d",
				uid, eligible, manual != 0, isAdm != 0 || b.svc.Settings.AdminUserIDs[uid], len(keys),
			), nil)
		}

	case "namekey":
		if len(args) < 2 {
			b.sendHTML(ctx, chatID, "用法：<code>/namekey KEY_OR_HASH 名称</code>", nil)
			return
		}
		keyRef := args[0]
		name := strings.Join(args[1:], " ")
		if err := b.svc.NameUnownedKey(keyRef, name); err != nil {
			b.sendHTML(ctx, chatID, "设置失败："+html.EscapeString(err.Error()), nil)
			return
		}
		b.sendHTML(ctx, chatID, fmt.Sprintf("已将 <code>%s</code> 命名为 <b>%s</b>。", html.EscapeString(keyRef), html.EscapeString(name)), nil)

	case "allowchat":
		if len(args) < 1 {
			b.sendHTML(ctx, chatID, "用法：<code>/allowchat CHAT_ID [备注]</code>", nil)
			return
		}
		cid, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			b.sendHTML(ctx, chatID, "CHAT_ID 必须是整数。", nil)
			return
		}
		note := strings.Join(args[1:], " ")
		if err := b.svc.SetAllowedChat(cid, note); err != nil {
			b.sendHTML(ctx, chatID, "添加失败："+html.EscapeString(err.Error()), nil)
			return
		}
		b.sendHTML(ctx, chatID, fmt.Sprintf("群聊 <code>%d</code> 已加入白名单。", cid), nil)

	case "delchat":
		if len(args) < 1 {
			b.sendHTML(ctx, chatID, "用法：<code>/delchat CHAT_ID</code>", nil)
			return
		}
		cid, err := strconv.ParseInt(args[0], 10, 64)
		if err != nil {
			b.sendHTML(ctx, chatID, "CHAT_ID 必须是整数。", nil)
			return
		}
		if err := b.svc.RemoveAllowedChat(cid); err != nil {
			b.sendHTML(ctx, chatID, "移除失败："+html.EscapeString(err.Error()), nil)
			return
		}
		b.sendHTML(ctx, chatID, fmt.Sprintf("群聊 <code>%d</code> 已移出白名单。", cid), nil)

	case "listchats":
		chats, err := b.svc.ListAllowedChats()
		if err != nil {
			b.sendHTML(ctx, chatID, "查询失败："+html.EscapeString(err.Error()), nil)
			return
		}
		var sb strings.Builder
		sb.WriteString("<b>群聊白名单</b>\n")
		for gid := range b.svc.Settings.AllowedGroupIDs {
			sb.WriteString(fmt.Sprintf("\n• <code>%d</code> [env]", gid))
		}
		for _, c := range chats {
			sb.WriteString(fmt.Sprintf("\n• <code>%v</code> %s", c["chat_id"], html.EscapeString(strVal(c["note"]))))
		}
		b.sendHTML(ctx, chatID, sb.String(), nil)

	case "billcycles":
		cycles, err := b.svc.ListCycles()
		if err != nil {
			b.sendHTML(ctx, chatID, "读取失败："+html.EscapeString(err.Error()), nil)
			return
		}
		if len(cycles) == 0 {
			b.sendHTML(ctx, chatID, "暂无账期。", nil)
			return
		}
		var sb strings.Builder
		sb.WriteString("<b>全部账期</b>\n")
		for _, c := range cycles {
			sb.WriteString(fmt.Sprintf("\n• <b>%s</b> [%s]\n  %s → %s",
				html.EscapeString(strVal(c["name"])), html.EscapeString(strVal(c["status"])),
				html.EscapeString(strVal(c["start"])), html.EscapeString(strVal(c["end"]))))
		}
		b.sendHTML(ctx, chatID, sb.String(), nil)

	case "billcycle":
		if len(args) < 3 {
			b.sendHTML(ctx, chatID, "用法：<code>/billcycle 账期名 开始时间 结束时间</code>", nil)
			return
		}
		if err := b.svc.UpdateCycleTime(args[0], args[1], args[2]); err != nil {
			b.sendHTML(ctx, chatID, "更新失败："+html.EscapeString(err.Error()), nil)
			return
		}
		b.sendHTML(ctx, chatID, fmt.Sprintf("账期 <b>%s</b> 时间已更新并重置预估状态。", html.EscapeString(args[0])), nil)

	case "billconfig":
		if len(args) < 3 {
			b.sendHTML(ctx, chatID, "用法：<code>/billconfig 账期名 开始时间 结束时间 [分摊固定成本分]</code>\n时间格式示例：<code>2026-12-01T00:00</code>", nil)
			return
		}
		var fixedCents int64
		if len(args) >= 4 {
			v, err := strconv.ParseInt(args[3], 10, 64)
			if err != nil || v < 0 {
				b.sendHTML(ctx, chatID, "固定成本分必须为非负整数。", nil)
				return
			}
			fixedCents = v
		}
		err := b.svc.CreateCycle(args[0], args[1], args[2], fixedCents, "", nil, nil, "telegram", strconv.FormatInt(msg.From.ID, 10))
		if err != nil {
			b.sendHTML(ctx, chatID, "创建失败："+html.EscapeString(err.Error()), nil)
			return
		}
		b.sendHTML(ctx, chatID, fmt.Sprintf("账期 <b>%s</b> 已创建，自动继承当前上游渠道配置；如需精细调价请打开 Web 管理后台。", html.EscapeString(args[0])), nil)
	}
}

func (b *Bot) renderHelp(isPrivate, isAdm bool) string {
	var sb strings.Builder
	sb.WriteString("<b>CPA Billing 助手命令</b>\n")
	appendGroup := func(title string, list []BotCommand) {
		sb.WriteString("\n<b>" + title + "</b>")
		for _, c := range list {
			sb.WriteString(fmt.Sprintf("\n/%s — %s", c.Command, html.EscapeString(c.Description)))
		}
	}
	appendGroup("通用统计", commonCommands)
	if isPrivate {
		appendGroup("个人 Key 与账单", privateCommands)
	}
	if isAdm {
		appendGroup("管理员操作", adminCommands)
	}
	if u := strings.TrimSpace(b.svc.Settings.PublicBaseURL); u != "" {
		sb.WriteString("\n\nWeb 面板：" + html.EscapeString(u))
	}
	return sb.String()
}

func (b *Bot) renderUsage() string {
	u, err := b.svc.UsageSummary()
	if err != nil {
		return "查询失败：" + html.EscapeString(err.Error())
	}
	return fmt.Sprintf(
		"<b>全站用量汇总</b>\n\n• 累计请求：<code>%v</code>\n• 累计 Token：<code>%v</code>\n• 累计等值：<code>$%s</code>\n\n• 最近 24h 请求：<code>%v</code>\n• 最近 24h Token：<code>%v</code>\n• 最近 24h 等值：<code>$%s</code>",
		u["total_requests"], u["total_tokens"], html.EscapeString(strVal(u["total_cost"])),
		u["recent_requests"], u["recent_tokens"], html.EscapeString(strVal(u["recent_cost"])),
	)
}

func (b *Bot) renderModels() string {
	rows, err := b.svc.ModelUsage(15)
	if err != nil {
		return "查询失败：" + html.EscapeString(err.Error())
	}
	if len(rows) == 0 {
		return "暂无模型调用记录。"
	}
	var sb strings.Builder
	sb.WriteString("<b>模型用量排行 (Top 15)</b>\n")
	for i, r := range rows {
		sb.WriteString(fmt.Sprintf("\n%d. <code>%s</code> — $%s (%v req, %s tok)",
			i+1, html.EscapeString(strVal(r["model"])), html.EscapeString(strVal(r["cost"])),
			r["requests"], formatCompactInt(int64Val(r["tokens"]))))
	}
	return sb.String()
}

func (b *Bot) renderRanking(rng, sortBy string) (string, *InlineKeyboardMarkup) {
	snap, err := b.svc.RankingSnapshot(rng, "", "", "", sortBy, nil)
	if err != nil {
		return "排行榜查询失败：" + html.EscapeString(err.Error()), nil
	}
	rows, _ := snap["rows"].([]map[string]any)
	totals, _ := snap["totals"].(map[string]any)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<b>用量排行榜 (%s · 按 %s)</b>\n总计：%v 请求 · $%s\n",
		html.EscapeString(rng), html.EscapeString(sortBy), totals["requests"], html.EscapeString(strVal(totals["cost"]))))
	max := 15
	if len(rows) < max {
		max = len(rows)
	}
	for i := 0; i < max; i++ {
		r := rows[i]
		sb.WriteString(fmt.Sprintf("\n%d. <b>%s</b> — $%s · %v req · %s tok",
			i+1, html.EscapeString(strVal(r["name"])), html.EscapeString(strVal(r["cost"])),
			r["requests"], formatCompactInt(int64Val(r["tokens"]))))
	}
	if len(rows) == 0 {
		sb.WriteString("\n该时间窗口暂无调用。")
	}
	mk := &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineButton{
			{
				{Text: "按费用", CallbackData: fmt.Sprintf("rk:%s:cost", rng)},
				{Text: "按 Token", CallbackData: fmt.Sprintf("rk:%s:tokens", rng)},
				{Text: "按请求", CallbackData: fmt.Sprintf("rk:%s:requests", rng)},
			},
			{
				{Text: "24h", CallbackData: fmt.Sprintf("rk:24h:%s", sortBy)},
				{Text: "7d", CallbackData: fmt.Sprintf("rk:7d:%s", sortBy)},
				{Text: "本账期", CallbackData: fmt.Sprintf("rk:cycle:%s", sortBy)},
			},
		},
	}
	return sb.String(), mk
}

func (b *Bot) sendChart(ctx context.Context, chatID int64, hours int) {
	labels, series, err := b.svc.HourlyUsage(hours, 6)
	if err != nil {
		b.sendHTML(ctx, chatID, "生成趋势图失败："+html.EscapeString(err.Error()), nil)
		return
	}
	imgBytes, err := RenderHourlyUsagePNG(fmt.Sprintf("HOURLY TOKEN USAGE (%dH)", hours), labels, series)
	if err != nil {
		b.sendHTML(ctx, chatID, "绘图失败："+html.EscapeString(err.Error()), nil)
		return
	}
	var capSB strings.Builder
	capSB.WriteString(fmt.Sprintf("<b>最近 %d 小时 Token 趋势</b>", hours))
	for i, s := range series {
		capSB.WriteString(fmt.Sprintf("\n%d. %s — %s tokens", i+1, html.EscapeString(s.Name), formatCompactInt(s.Total)))
	}
	mk := &InlineKeyboardMarkup{
		InlineKeyboard: [][]InlineButton{{
			{Text: "24h", CallbackData: "ch:24"},
			{Text: "72h", CallbackData: "ch:72"},
			{Text: "7d", CallbackData: "ch:168"},
		}},
	}
	if err := b.api.SendPhoto(ctx, chatID, fmt.Sprintf("usage-%dh.png", hours), imgBytes, capSB.String(), "HTML", mk); err != nil {
		log.Printf("telegram sendPhoto error: %v", err)
	}
}

func (b *Bot) renderAccounts() string {
	snap, err := b.svc.AccountsSnapshot(false)
	if err != nil {
		return "读取上游账号失败：" + html.EscapeString(err.Error())
	}
	accts, _ := snap["accounts"].([]map[string]any)
	if len(accts) == 0 {
		return "当前没有配置或拉取到 CPA 上游账号。"
	}
	var sb strings.Builder
	sb.WriteString("<b>上游账号状态与额度</b>\n")
	for _, a := range accts {
		if dis, _ := a["disabled"].(bool); dis {
			continue
		}
		name := strVal(a["name"])
		provider := strVal(a["provider"])
		plan := strVal(a["plan_type"])
		cpaSt := strVal(a["cpa_status"])
		meta := strings.TrimSpace(strings.TrimSpace(provider + " " + plan))
		if meta != "" {
			meta = " (" + html.EscapeString(meta) + ")"
		}
		usage, _ := a["usage"].(map[string]any)
		sb.WriteString(fmt.Sprintf("\n• <b>%s</b>%s [%s] — 累计等值 $%s",
			html.EscapeString(name), meta,
			html.EscapeString(cpaSt), html.EscapeString(strVal(usage["cost"]))))
		if qRows, ok := a["quota"].([]map[string]any); ok {
			for _, q := range qRows {
				lbl := strVal(q["label"])
				used, hasUsed := floatVal(q["used_percent"])
				if !hasUsed {
					continue
				}
				rem := 100.0 - used
				if rem < 0 {
					rem = 0
				} else if rem > 100 {
					rem = 100
				}
				resetTxt := formatResetAt(strVal(q["reset_at"]), b.svc.Settings.Location)
				if resetTxt != "" {
					sb.WriteString(fmt.Sprintf("\n   ├ %s: 余 %.1f%% (重置 %s)",
						html.EscapeString(lbl), rem, html.EscapeString(resetTxt)))
				} else {
					sb.WriteString(fmt.Sprintf("\n   ├ %s: 余 %.1f%%",
						html.EscapeString(lbl), rem))
				}
			}
		}
	}
	return sb.String()
}

func (b *Bot) renderBilling(cycleName string, callerID *int64) string {
	dash, err := b.svc.Dashboard(cycleName, false)
	if err != nil {
		return "账单查询失败：" + html.EscapeString(err.Error())
	}
	cy, _ := dash["cycle"].(map[string]any)
	if cy == nil {
		return "当前尚无账期。"
	}
	tot, _ := dash["totals"].(map[string]any)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<b>账期 %s [%s]</b>\n%s → %s\n",
		html.EscapeString(strVal(cy["name"])), html.EscapeString(strVal(cy["status"])),
		html.EscapeString(strVal(cy["start"])), html.EscapeString(strVal(cy["end"]))))
	globalRate := strVal(tot["global_rate"])
	if globalRate == "" {
		globalRate = "-"
	}
	sb.WriteString(fmt.Sprintf("\n• 固定成本：<code>¥%s</code> · 动态上游：<code>¥%s</code>\n• 计量 Key：<code>¥%s</code> · 成员分摊：<code>¥%s</code>\n• 原始等值：<code>$%s</code> · 加权：<code>$%s</code> · 全局汇率：<code>¥%s/$</code>\n",
		html.EscapeString(strVal(tot["fixed_cost"])), html.EscapeString(strVal(tot["dynamic_cost"])),
		html.EscapeString(strVal(tot["metered_amount"])), html.EscapeString(strVal(tot["member_amount"])),
		html.EscapeString(strVal(tot["actual"])), html.EscapeString(strVal(tot["billed"])),
		html.EscapeString(globalRate),
	))

	if groups, ok := dash["group_totals"].([]map[string]any); ok && len(groups) > 0 {
		sb.WriteString("\n<b>上游分组</b>")
		for _, g := range groups {
			sb.WriteString(fmt.Sprintf("\n• %s: ¥%s (固定 ¥%s + 动态 ¥%s)",
				html.EscapeString(strVal(g["group_name"])),
				html.EscapeString(strVal(g["member_amount"])),
				html.EscapeString(strVal(g["fixed_cost"])),
				html.EscapeString(strVal(g["dynamic_cost"]))))
		}
		sb.WriteByte('\n')
	}

	if rows, ok := dash["rows"].([]map[string]any); ok && len(rows) > 0 {
		sb.WriteString("\n<b>成员账单</b>")
		for _, r := range rows {
			mark := ""
			if callerID != nil {
				if uid, ok := r["telegram_user_id"].(int64); ok && uid == *callerID {
					mark = " 👈"
				}
			}
			sb.WriteString(fmt.Sprintf("\n• %s: <b>¥%s</b> ($%s → 加权 $%s)%s",
				html.EscapeString(strVal(r["name"])),
				html.EscapeString(strVal(r["amount"])),
				html.EscapeString(strVal(r["actual"])),
				html.EscapeString(strVal(r["billed"])),
				mark))
		}
	}
	return sb.String()
}

func (b *Bot) renderMyBill(userID int64, cycleName string) string {
	u, err := b.svc.UserSummary(userID, cycleName)
	if err != nil {
		return "未找到你的个人账单：" + html.EscapeString(err.Error())
	}
	cy, _ := u["cycle"].(map[string]any)
	st, _ := u["statement"].(map[string]any)
	sum, _ := u["summary"].(map[string]any)
	if cy == nil || st == nil {
		return "当前暂无可展示的个人账单。"
	}
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<b>个人账单 — %s [%s]</b>\n%s → %s\n",
		html.EscapeString(strVal(cy["name"])), html.EscapeString(strVal(cy["status"])),
		html.EscapeString(strVal(cy["start"])), html.EscapeString(strVal(cy["end"]))))
	sb.WriteString(fmt.Sprintf("\n• 应付金额：<b>¥%s</b>\n• 原始用量：<code>$%s</code> · 梯度加权：<code>$%s</code>\n• 请求数：<code>%v</code> · 成功率：<code>%s</code>\n",
		html.EscapeString(strVal(st["amount"])),
		html.EscapeString(strVal(st["actual"])),
		html.EscapeString(strVal(st["billed"])),
		sum["requests"], html.EscapeString(strVal(sum["success_rate"])),
	))
	if models, ok := u["models"].([]map[string]any); ok && len(models) > 0 {
		sb.WriteString("\n<b>常用模型</b>")
		limit := 6
		if len(models) < limit {
			limit = len(models)
		}
		for i := 0; i < limit; i++ {
			m := models[i]
			sb.WriteString(fmt.Sprintf("\n• <code>%s</code>: $%s (%v req)",
				html.EscapeString(strVal(m["model"])), html.EscapeString(strVal(m["cost"])), m["requests"]))
		}
	}
	return sb.String()
}

func SplitHTMLChunks(text string, limit int) []string {
	if limit <= 0 {
		limit = commandMessageLimit
	}
	if len(text) <= limit {
		return []string{text}
	}
	var out []string
	var cur strings.Builder
	for _, line := range strings.Split(text, "\n") {
		if cur.Len() > 0 && cur.Len()+1+len(line) > limit {
			out = append(out, cur.String())
			cur.Reset()
		}
		if cur.Len() > 0 {
			cur.WriteByte('\n')
		}
		cur.WriteString(line)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}

func tgInput(u *TGUser) service.TGUserInput {
	if u == nil {
		return service.TGUserInput{}
	}
	return service.TGUserInput{
		ID:        u.ID,
		Username:  u.Username,
		FirstName: u.FirstName,
		LastName:  u.LastName,
	}
}

func strVal(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case *string:
		if x == nil {
			return ""
		}
		return *x
	default:
		return fmt.Sprintf("%v", v)
	}
}

func int64Val(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case int:
		return int64(x)
	case float64:
		return int64(x)
	default:
		return 0
	}
}

func floatVal(v any) (float64, bool) {
	switch x := v.(type) {
	case float64:
		return x, true
	case *float64:
		if x != nil {
			return *x, true
		}
	case float32:
		return float64(x), true
	case int:
		return float64(x), true
	case int64:
		return float64(x), true
	case *int64:
		if x != nil {
			return float64(*x), true
		}
	}
	return 0, false
}

func formatResetAt(raw string, loc *time.Location) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		if loc != nil {
			t = t.In(loc)
		}
		return t.Format("01-02 15:04")
	}
	return s
}

var _ = domain.FormatCents
