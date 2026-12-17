package bot

import (
	"archive/zip"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime/multipart"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/fulfill"
	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/payment"
	"github.com/htzserv/MBot/internal/qrgen"
	"github.com/htzserv/MBot/internal/version"
	"github.com/htzserv/MBot/internal/xui"
)

type tgState struct {
	Step       string // "topup_amt" | "card_receipt" | "coupon_code" | "ticket_msg" | "custom_gb" | "custom_days" | "custom_name" | "add_vol" | "add_days"
	PaymentID  int64
	ProductID  int64
	OrderID    int64
	BuyMethod  string // "wallet" | "card" | "crypto" | "custom_plan"
	CustomGB   int
	CustomDays int
	MenuMsgID  int64
	Created    time.Time
}

type activeCoupon struct {
	CouponID  int64
	Code      string
	ProductID int64
	FinalIRR  int64
	Expires   time.Time
}

type Bot struct {
	botID     int64
	store     *db.Store
	fulfiller *fulfill.Service

	mu          sync.Mutex
	connected   bool
	botUsername string
	viaProxy    bool
	lastError   string
	stopCh      chan struct{}
	reloadCh    chan struct{}
	states      map[int64]*tgState
	coupons     map[int64]*activeCoupon
	replyMap    map[int64]map[string]string
}

func New(botID int64, store *db.Store, fulfiller *fulfill.Service) *Bot {
	if botID <= 0 {
		botID = 1
	}
	return &Bot{
		botID:     botID,
		store:     store,
		fulfiller: fulfiller,
		stopCh:    make(chan struct{}),
		reloadCh:  make(chan struct{}, 2),
		states:    map[int64]*tgState{},
		coupons:   map[int64]*activeCoupon{},
		replyMap:  map[int64]map[string]string{},
	}
}

func (b *Bot) setReplyMap(chatID int64, m map[string]string) {
	b.mu.Lock()
	if len(m) == 0 {
		delete(b.replyMap, chatID)
	} else {
		b.replyMap[chatID] = m
	}
	b.mu.Unlock()
}

func (b *Bot) lookupReplyAction(chatID int64, text string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if m, ok := b.replyMap[chatID]; ok {
		if cb, found := m[text]; found {
			return cb, true
		}
	}
	return "", false
}

// splitInlineToReply splits a keyboard into dynamic bottom Reply buttons (for callback_data)
// and any remaining inline URL buttons (since Telegram Reply Keyboard does not support URL buttons).
func (b *Bot) splitInlineToReply(chatID int64, kb [][]map[string]string) (replyKB [][]map[string]string, urlInline [][]map[string]string) {
	actMap := map[string]string{}
	for _, row := range kb {
		var rRow []map[string]string
		var uRow []map[string]string
		for _, cell := range row {
			if u := cell["url"]; u != "" {
				uRow = append(uRow, cell)
				continue
			}
			txt := cell["text"]
			cb := cell["callback_data"]
			if txt == "" || cb == "" {
				continue
			}
			rBtn := map[string]string{"text": txt}
			if st := cell["style"]; st != "" {
				rBtn["style"] = st
			}
			rRow = append(rRow, rBtn)
			actMap[txt] = cb
		}
		if len(rRow) > 0 {
			replyKB = append(replyKB, rRow)
		}
		if len(uRow) > 0 {
			urlInline = append(urlInline, uRow)
		}
	}
	b.setReplyMap(chatID, actMap)
	return replyKB, urlInline
}

func (b *Bot) settings() db.Settings {
	return b.store.GetBotSettings(b.botID)
}

func (b *Bot) Reload() {
	b.mu.Lock()
	b.connected = false
	b.lastError = ""
	b.mu.Unlock()
	select {
	case b.reloadCh <- struct{}{}:
	default:
	}
}

func (b *Bot) Stop() {
	select {
	case <-b.stopCh:
	default:
		close(b.stopCh)
	}
}

type BotStatus struct {
	BotID       int64  `json:"bot_id"`
	Connected   bool   `json:"connected"`
	BotUsername string `json:"bot_username"`
	ViaProxy    bool   `json:"via_proxy"`
	LastError   string `json:"last_error"`
}

func (b *Bot) Status() BotStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	return BotStatus{
		BotID:       b.botID,
		Connected:   b.connected,
		BotUsername: b.botUsername,
		ViaProxy:    b.viaProxy,
		LastError:   b.lastError,
	}
}

func (b *Bot) activeProxy(st db.Settings) string {
	if st.UseProxyTelegram && st.SocksProxy != "" && netutil.IsProxyReachable(st.SocksProxy) {
		return st.SocksProxy
	}
	return ""
}

func (b *Bot) tgAPI(token, method string, payload any, timeout time.Duration) (map[string]any, bool, error) {
	st := b.settings()
	var bodyBytes []byte
	if payload != nil {
		bodyBytes, _ = json.Marshal(payload)
	}
	u := fmt.Sprintf("https://api.telegram.org/bot%s/%s", token, method)
	doReq := func(proxy string) ([]byte, error) {
		hc := netutil.MakeHTTPClient(timeout, proxy, false)
		var req *http.Request
		var err error
		if payload != nil {
			req, err = http.NewRequest("POST", u, bytes.NewReader(bodyBytes))
			if err == nil {
				req.Header.Set("Content-Type", "application/json")
			}
		} else {
			req, err = http.NewRequest("GET", u, nil)
		}
		if err != nil {
			return nil, err
		}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	}

	var raw []byte
	var err error
	viaPx := false
	if px := b.activeProxy(st); px != "" {
		raw, err = doReq(px)
		if err == nil {
			viaPx = true
		}
	}
	if raw == nil {
		raw, err = doReq("")
		viaPx = false
	}
	if err != nil {
		return nil, viaPx, err
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, viaPx, fmt.Errorf("invalid telegram JSON")
	}
	if ok, _ := out["ok"].(bool); !ok {
		desc, _ := out["description"].(string)
		if desc == "" {
			desc = "telegram API error"
		}
		return out, viaPx, fmt.Errorf("%s", desc)
	}
	return out, viaPx, nil
}

func (b *Bot) sendDocument(token string, chatID int64, filename string, data []byte, caption string) error {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("chat_id", strconv.FormatInt(chatID, 10))
	if caption != "" {
		_ = mw.WriteField("caption", caption)
		_ = mw.WriteField("parse_mode", "HTML")
	}
	part, err := mw.CreateFormFile("document", filename)
	if err != nil {
		return err
	}
	if _, err := part.Write(data); err != nil {
		return err
	}
	_ = mw.Close()

	st := b.settings()
	u := fmt.Sprintf("https://api.telegram.org/bot%s/sendDocument", token)
	hc := netutil.MakeHTTPClient(45*time.Second, b.activeProxy(st), false)
	req, err := http.NewRequest("POST", u, bytes.NewReader(body.Bytes()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		OK          bool   `json:"ok"`
		Description string `json:"description"`
	}
	if json.Unmarshal(raw, &out) != nil || !out.OK {
		if out.Description == "" {
			out.Description = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("%s", out.Description)
	}
	return nil
}

func (b *Bot) SendDatabaseBackup(reason string) error {
	st := b.settings()
	if strings.TrimSpace(st.BotToken) == "" {
		return fmt.Errorf("bot token is empty")
	}
	dbBytes, err := os.ReadFile(b.store.DBPath())
	if err != nil {
		return err
	}
	keyBytes, _ := os.ReadFile(filepath.Join(b.store.DataDir(), ".secret.key"))

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if fw, err := zw.Create("mbot.db"); err == nil {
		_, _ = fw.Write(dbBytes)
	}
	if len(keyBytes) > 0 {
		if fw, err := zw.Create(".secret.key"); err == nil {
			_, _ = fw.Write(keyBytes)
		}
	}
	_ = zw.Close()

	var targets []int64
	if st.BackupChatID != 0 {
		targets = []int64{st.BackupChatID}
	} else {
		targets = b.superAdminIDs(st)
	}
	if len(targets) == 0 {
		return fmt.Errorf("no backup chat ID or superadmin configured")
	}
	fname := fmt.Sprintf("mbot-bot%d-backup-%s.zip", b.botID, time.Now().Format("20060102-1504"))
	ds := b.store.GetDashboardStats(b.botID)
	capText := fmt.Sprintf("<b>MBot v%s — Bot #%d Backup (%s)</b>\n▪ Users: <b>%d</b> | Orders: <b>%d</b> | Servers: <b>%d</b>",
		version.Current, b.botID, esc(reason), ds.UsersTotal, ds.OrdersActive, ds.ServersTotal)

	var lastErr error
	sent := 0
	for _, cid := range targets {
		if err := b.sendDocument(st.BotToken, cid, fname, buf.Bytes(), capText); err != nil {
			lastErr = err
		} else {
			sent++
		}
	}
	if sent == 0 && lastErr != nil {
		return lastErr
	}
	return nil
}

func (b *Bot) sendPhotoKB(token string, chatID int64, filename string, pngBytes []byte, caption string, kb [][]map[string]string) (int64, error) {
	var rm map[string]any
	if len(kb) > 0 {
		rm = map[string]any{"inline_keyboard": kb}
	}
	mid, err := b.sendPhotoMarkup(token, chatID, filename, pngBytes, caption, rm)
	if err != nil && len(kb) > 0 {
		if plain, had := stripKBStyles(kb); had {
			return b.sendPhotoMarkup(token, chatID, filename, pngBytes, caption, map[string]any{"inline_keyboard": plain})
		}
	}
	return mid, err
}

func (b *Bot) editCaptionKB(token string, chatID, msgID int64, caption string, kb [][]map[string]string) bool {
	if msgID <= 0 {
		return false
	}
	p := map[string]any{
		"chat_id":    chatID,
		"message_id": msgID,
		"caption":    caption,
		"parse_mode": "HTML",
	}
	if len(kb) > 0 {
		p["reply_markup"] = map[string]any{"inline_keyboard": kb}
	}
	_, _, err := b.tgAPI(token, "editMessageCaption", p, 15*time.Second)
	if err != nil && len(kb) > 0 {
		if plain, had := stripKBStyles(kb); had {
			p["reply_markup"] = map[string]any{"inline_keyboard": plain}
			_, _, err = b.tgAPI(token, "editMessageCaption", p, 15*time.Second)
		}
	}
	return err == nil || strings.Contains(strings.ToLower(err.Error()), "message is not modified")
}

func (b *Bot) SendMessage(chatID int64, html string) {
	st := b.settings()
	if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" || chatID == 0 {
		return
	}
	_, _, _ = b.tgAPI(st.BotToken, "sendMessage", map[string]any{
		"chat_id":                  chatID,
		"text":                     html,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}, 15*time.Second)
}

func (b *Bot) NotifySuperAdmins(html string) {
	st := b.settings()
	if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" {
		return
	}
	for _, id := range b.superAdminIDs(st) {
		b.sendKB(st.BotToken, id, html, nil)
	}
}

func normBtnStyle(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "primary", "success", "danger":
		return strings.ToLower(strings.TrimSpace(s))
	default:
		return ""
	}
}

func stripKBStyles(kb [][]map[string]string) ([][]map[string]string, bool) {
	hadStyle := false
	out := make([][]map[string]string, len(kb))
	for i, row := range kb {
		nr := make([]map[string]string, len(row))
		for j, m := range row {
			cm := make(map[string]string, len(m))
			for k, v := range m {
				if k == "style" || k == "icon_custom_emoji_id" {
					hadStyle = true
					continue
				}
				cm[k] = v
			}
			nr[j] = cm
		}
		out[i] = nr
	}
	return out, hadStyle
}

func (b *Bot) sendKB(token string, chatID int64, html string, kb [][]map[string]string) int64 {
	p := map[string]any{
		"chat_id":                  chatID,
		"text":                     html,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if len(kb) > 0 {
		p["reply_markup"] = map[string]any{"inline_keyboard": kb}
	}
	res, _, err := b.tgAPI(token, "sendMessage", p, 15*time.Second)
	if err != nil && len(kb) > 0 {
		if plain, had := stripKBStyles(kb); had {
			p["reply_markup"] = map[string]any{"inline_keyboard": plain}
			res, _, err = b.tgAPI(token, "sendMessage", p, 15*time.Second)
		}
	}
	if err != nil {
		log.Printf("[bot#%d] sendMessage to %d failed: %v", b.botID, chatID, err)
		return 0
	}
	if rm, ok := res["result"].(map[string]any); ok {
		if mid, ok := rm["message_id"].(float64); ok {
			return int64(mid)
		}
	}
	return 0
}

func (b *Bot) buildReplyMarkup(kb [][]map[string]string, placeholder string) map[string]any {
	rm := map[string]any{
		"keyboard":        kb,
		"resize_keyboard": true,
		"is_persistent":   true,
	}
	if strings.TrimSpace(placeholder) != "" {
		rm["input_field_placeholder"] = strings.TrimSpace(placeholder)
	}
	return rm
}

func (b *Bot) sendReplyKB(token string, chatID int64, html string, kb [][]map[string]string, placeholder string) int64 {
	p := map[string]any{
		"chat_id":                  chatID,
		"text":                     html,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
		"reply_markup":             b.buildReplyMarkup(kb, placeholder),
	}
	res, _, err := b.tgAPI(token, "sendMessage", p, 15*time.Second)
	if err != nil && len(kb) > 0 {
		if plain, had := stripKBStyles(kb); had {
			p["reply_markup"] = b.buildReplyMarkup(plain, placeholder)
			res, _, err = b.tgAPI(token, "sendMessage", p, 15*time.Second)
		}
	}
	if err != nil {
		log.Printf("[bot#%d] sendReplyKB to %d failed: %v", b.botID, chatID, err)
		return 0
	}
	if rm, ok := res["result"].(map[string]any); ok {
		if mid, ok := rm["message_id"].(float64); ok {
			return int64(mid)
		}
	}
	return 0
}

func (b *Bot) sendPhotoMarkup(token string, chatID int64, filename string, imgBytes []byte, caption string, replyMarkup map[string]any) (int64, error) {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("chat_id", strconv.FormatInt(chatID, 10))
	if caption != "" {
		_ = mw.WriteField("caption", caption)
		_ = mw.WriteField("parse_mode", "HTML")
	}
	if len(replyMarkup) > 0 {
		rm, _ := json.Marshal(replyMarkup)
		_ = mw.WriteField("reply_markup", string(rm))
	}
	part, err := mw.CreateFormFile("photo", filename)
	if err != nil {
		return 0, err
	}
	if _, err := part.Write(imgBytes); err != nil {
		return 0, err
	}
	_ = mw.Close()

	st := b.settings()
	u := fmt.Sprintf("https://api.telegram.org/bot%s/sendPhoto", token)
	hc := netutil.MakeHTTPClient(30*time.Second, b.activeProxy(st), false)
	req, err := http.NewRequest("POST", u, bytes.NewReader(body.Bytes()))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := hc.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		OK          bool           `json:"ok"`
		Description string         `json:"description"`
		Result      map[string]any `json:"result"`
	}
	if err := json.Unmarshal(raw, &out); err != nil || !out.OK {
		desc := out.Description
		if desc == "" {
			desc = fmt.Sprintf("HTTP %d", resp.StatusCode)
		}
		return 0, fmt.Errorf("%s", desc)
	}
	if mid, ok := out.Result["message_id"].(float64); ok {
		return int64(mid), nil
	}
	return 0, nil
}

func (b *Bot) render(token string, chatID, msgID int64, html string, kb [][]map[string]string) int64 {
	st := b.settings()
	if st.MenuMode == "reply" && len(kb) > 0 {
		replyKB, urlInline := b.splitInlineToReply(chatID, kb)
		if len(urlInline) > 0 && len(replyKB) > 0 {
			// Send main message with inline URL button(s), then attach the dynamic bottom reply keyboard
			mid := b.sendKB(token, chatID, html, urlInline)
			b.sendReplyKB(token, chatID, "▾ از دکمه‌های زیر انتخاب کنید:", replyKB, st.InputPlaceholder)
			return mid
		}
		if len(replyKB) > 0 {
			return b.sendReplyKB(token, chatID, html, replyKB, st.InputPlaceholder)
		}
	}
	if msgID > 0 {
		p := map[string]any{
			"chat_id":                  chatID,
			"message_id":               msgID,
			"text":                     html,
			"parse_mode":               "HTML",
			"disable_web_page_preview": true,
		}
		if len(kb) > 0 {
			p["reply_markup"] = map[string]any{"inline_keyboard": kb}
		}
		_, _, err := b.tgAPI(token, "editMessageText", p, 15*time.Second)
		if err != nil && len(kb) > 0 {
			if plain, had := stripKBStyles(kb); had {
				p["reply_markup"] = map[string]any{"inline_keyboard": plain}
				_, _, err = b.tgAPI(token, "editMessageText", p, 15*time.Second)
			}
		}
		if err == nil || strings.Contains(strings.ToLower(err.Error()), "message is not modified") {
			return msgID
		}
	}
	return b.sendKB(token, chatID, html, kb)
}

func (b *Bot) answerCB(token, cbID, text string) {
	if cbID == "" {
		return
	}
	_, _, _ = b.tgAPI(token, "answerCallbackQuery", map[string]any{
		"callback_query_id": cbID,
		"text":              text,
	}, 8*time.Second)
}

func (b *Bot) deleteMsg(token string, chatID, msgID int64) {
	if msgID <= 0 {
		return
	}
	_, _, _ = b.tgAPI(token, "deleteMessage", map[string]any{"chat_id": chatID, "message_id": msgID}, 8*time.Second)
}

func btn(text, cb string) map[string]string { return map[string]string{"text": text, "callback_data": cb} }
func ubtn(text, u string) map[string]string { return map[string]string{"text": text, "url": u} }
func btnS(text, cb, style string, colored bool) map[string]string {
	m := map[string]string{"text": text, "callback_data": cb}
	if colored {
		if st := normBtnStyle(style); st != "" {
			m["style"] = st
		}
	}
	return m
}
func ubtnS(text, u, style string, colored bool) map[string]string {
	m := map[string]string{"text": text, "url": u}
	if colored {
		if st := normBtnStyle(style); st != "" {
			m["style"] = st
		}
	}
	return m
}
func rbtnS(text, style string, colored bool) map[string]string {
	m := map[string]string{"text": text}
	if colored {
		if st := normBtnStyle(style); st != "" {
			m["style"] = st
		}
	}
	return m
}

func esc(s string) string { return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s) }
func randCode(pfx string) string {
	rb := make([]byte, 4)
	_, _ = io.ReadFull(rand.Reader, rb)
	return pfx + strings.ToUpper(hex.EncodeToString(rb))
}

func parseAdmins(raw string) map[int64]bool {
	out := map[int64]bool{}
	for _, f := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == ';' }) {
		if id, err := strconv.ParseInt(strings.TrimSpace(f), 10, 64); err == nil && id != 0 {
			out[id] = true
		}
	}
	return out
}

func (b *Bot) superAdminIDs(st db.Settings) []int64 {
	seen := map[int64]bool{}
	var out []int64
	if list, err := b.store.ListTGAdmins(b.botID); err == nil {
		for _, a := range list {
			if a.Enabled && a.SuperAdmin && !seen[a.TelegramID] {
				seen[a.TelegramID] = true
				out = append(out, a.TelegramID)
			}
		}
	}
	for id := range parseAdmins(st.AdminIDs) {
		if !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func (b *Bot) resolveAdmin(uid int64, st db.Settings) (*db.TGAdmin, bool) {
	if a, ok := b.store.GetTGAdmin(b.botID, uid); ok {
		if !a.Enabled {
			return nil, false
		}
		return a, true
	}
	if parseAdmins(st.AdminIDs)[uid] {
		return &db.TGAdmin{
			BotID: b.botID, TelegramID: uid, Name: "Admin", SuperAdmin: true,
			CanPayments: true, CanOrders: true, CanUsers: true, CanBroadcast: true, Enabled: true,
		}, true
	}
	return nil, false
}

func (b *Bot) notifyPaymentAdmins(token string, st db.Settings, html string, kb [][]map[string]string) {
	sent := map[int64]bool{}
	if list, err := b.store.ListTGAdmins(b.botID); err == nil {
		for _, a := range list {
			if a.Enabled && (a.SuperAdmin || a.CanPayments) && !sent[a.TelegramID] {
				sent[a.TelegramID] = true
				b.sendKB(token, a.TelegramID, html, kb)
			}
		}
	}
	for id := range parseAdmins(st.AdminIDs) {
		if !sent[id] {
			sent[id] = true
			b.sendKB(token, id, html, kb)
		}
	}
}

func (b *Bot) checkForceJoin(token string, uid int64, st db.Settings) bool {
	if !st.ForceJoinEnabled || strings.TrimSpace(st.ForceJoinChannel) == "" {
		return true
	}
	ch := strings.TrimSpace(st.ForceJoinChannel)
	res, _, err := b.tgAPI(token, "getChatMember", map[string]any{
		"chat_id": ch,
		"user_id": uid,
	}, 8*time.Second)
	if err != nil {
		return true
	}
	if rm, ok := res["result"].(map[string]any); ok {
		status, _ := rm["status"].(string)
		switch status {
		case "member", "administrator", "creator", "restricted":
			return true
		}
	}
	return false
}

func (b *Bot) sendForceJoinGate(token string, uid, msgID int64, st db.Settings) {
	ch := strings.TrimSpace(st.ForceJoinChannel)
	joinURL := strings.TrimSpace(st.ForceJoinURL)
	if joinURL == "" && strings.HasPrefix(ch, "@") {
		joinURL = "https://t.me/" + strings.TrimPrefix(ch, "@")
	}
	var kb [][]map[string]string
	if joinURL != "" {
		kb = append(kb, []map[string]string{ubtn("▸ عضویت در کانال", joinURL)})
	}
	kb = append(kb, []map[string]string{btn("✓ عضو شدم (بررسی مجدد)", "mb:fj:check")})
	txt := fmt.Sprintf("<b>▪ عضویت در کانال الزامی است</b>\n────────────────────\nبرای استفاده از ربات <b>%s</b>، ابتدا در کانال زیر عضو شوید و سپس دکمه بررسی مجدد را بزنید:", esc(st.BrandName))
	b.render(token, uid, msgID, txt, kb)
}

func (b *Bot) TestConnection(token string, targetChatID int64) (string, bool, error) {
	token = strings.TrimSpace(token)
	if token == "" {
		return "", false, fmt.Errorf("bot token is empty")
	}
	res, viaPx, err := b.tgAPI(token, "getMe", nil, 10*time.Second)
	if err != nil {
		return "", viaPx, err
	}
	uname := ""
	if rm, ok := res["result"].(map[string]any); ok {
		uname, _ = rm["username"].(string)
	}
	if uname != "" {
		b.store.UpdateBotUsername(b.botID, uname)
	}
	if targetChatID == 0 {
		if list, err := b.store.ListTGAdmins(b.botID); err == nil {
			for _, a := range list {
				if a.Enabled {
					targetChatID = a.TelegramID
					break
				}
			}
		}
	}
	_, _, _ = b.tgAPI(token, "deleteWebhook", map[string]any{"drop_pending_updates": false}, 10*time.Second)
	if targetChatID > 0 {
		_, _, serr := b.tgAPI(token, "sendMessage", map[string]any{
			"chat_id":    targetChatID,
			"text":       fmt.Sprintf("✓ <b>اتصال ربات #%d (@%s) برقرار شد!</b>\nبرای باز کردن منو دستور <code>/start</code> را ارسال کنید.", b.botID, esc(uname)),
			"parse_mode": "HTML",
		}, 15*time.Second)
		if serr != nil {
			return uname, viaPx, fmt.Errorf("connected to @%s, but failed to message admin %d: %w (send /start to the bot first)", uname, targetChatID, serr)
		}
	}
	return uname, viaPx, nil
}

func (b *Bot) Broadcast(htmlText string) (int, error) {
	st := b.settings()
	if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" {
		return 0, fmt.Errorf("telegram bot is disabled or token is empty")
	}
	ids := b.store.ListAllUserIDs(b.botID)
	go func(tok, msg string, targets []int64) {
		for _, uid := range targets {
			b.sendKB(tok, uid, msg, nil)
			time.Sleep(50 * time.Millisecond)
		}
	}(st.BotToken, htmlText, ids)
	return len(ids), nil
}

func (b *Bot) SyncProfile() error {
	st := b.settings()
	tok := strings.TrimSpace(st.BotToken)
	if tok == "" {
		return fmt.Errorf("bot token is empty")
	}
	if desc := strings.TrimSpace(st.BotDescription); desc != "" {
		if _, _, err := b.tgAPI(tok, "setMyDescription", map[string]any{"description": desc}, 12*time.Second); err != nil {
			return fmt.Errorf("setMyDescription: %w", err)
		}
	}
	if about := strings.TrimSpace(st.BotShortAbout); about != "" {
		if _, _, err := b.tgAPI(tok, "setMyShortDescription", map[string]any{"short_description": about}, 12*time.Second); err != nil {
			return fmt.Errorf("setMyShortDescription: %w", err)
		}
	}
	_, _, err := b.tgAPI(tok, "setMyCommands", map[string]any{
		"commands": []map[string]string{
			{"command": "start", "description": "منوی اصلی فروشگاه"},
			{"command": "shop", "description": "خرید سرویس و محصولات"},
			{"command": "orders", "description": "سرویس‌ها و سفارش‌های من"},
			{"command": "wallet", "description": "کیف پول و شارژ حساب"},
			{"command": "help", "description": "راهنمای اتصال و پشتیبانی"},
		},
	}, 12*time.Second)
	return err
}

func (b *Bot) Start() {
	go func() {
		var offset int64
		for {
			select {
			case <-b.stopCh:
				return
			default:
			}
			st := b.settings()
			if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" {
				b.mu.Lock()
				b.connected = false
				b.botUsername = ""
				b.mu.Unlock()
				select {
				case <-b.reloadCh:
				case <-b.stopCh:
					return
				case <-time.After(5 * time.Second):
				}
				continue
			}

			b.mu.Lock()
			conn := b.connected
			b.mu.Unlock()
			if !conn {
				res, viaPx, err := b.tgAPI(st.BotToken, "getMe", nil, 10*time.Second)
				b.mu.Lock()
				if err != nil {
					b.connected = false
					b.lastError = err.Error()
					b.viaProxy = viaPx
				} else {
					b.connected = true
					b.lastError = ""
					b.viaProxy = viaPx
					if r, ok := res["result"].(map[string]any); ok {
						b.botUsername, _ = r["username"].(string)
					}
				}
				uname := b.botUsername
				b.mu.Unlock()
				if err != nil {
					log.Printf("[bot#%d] getMe failed (via_proxy=%v): %v", b.botID, viaPx, err)
					select {
					case <-b.reloadCh:
					case <-b.stopCh:
						return
					case <-time.After(8 * time.Second):
					}
					continue
				}
				if uname != "" {
					b.store.UpdateBotUsername(b.botID, uname)
				}
				_, _, _ = b.tgAPI(st.BotToken, "deleteWebhook", map[string]any{"drop_pending_updates": false}, 10*time.Second)
				_, _, _ = b.tgAPI(st.BotToken, "setMyCommands", map[string]any{
					"commands": []map[string]string{
						{"command": "start", "description": "منوی اصلی فروشگاه"},
						{"command": "shop", "description": "خرید سرویس و محصولات"},
						{"command": "orders", "description": "سرویس‌ها و سفارش‌های من"},
						{"command": "wallet", "description": "کیف پول و شارژ حساب"},
						{"command": "help", "description": "راهنمای اتصال و پشتیبانی"},
					},
				}, 10*time.Second)
				log.Printf("[bot#%d] connected as @%s (via_proxy=%v)", b.botID, uname, viaPx)
			}

			res, viaPx, err := b.tgAPI(st.BotToken, "getUpdates", map[string]any{
				"offset":  offset,
				"timeout": 25,
			}, 35*time.Second)
			if err != nil {
				log.Printf("[bot#%d] getUpdates failed (via_proxy=%v): %v", b.botID, viaPx, err)
				if strings.Contains(strings.ToLower(err.Error()), "webhook") {
					_, _, _ = b.tgAPI(st.BotToken, "deleteWebhook", map[string]any{"drop_pending_updates": false}, 10*time.Second)
				}
				b.mu.Lock()
				b.connected = false
				b.lastError = err.Error()
				b.viaProxy = viaPx
				b.mu.Unlock()
				select {
				case <-b.reloadCh:
				case <-b.stopCh:
					return
				case <-time.After(5 * time.Second):
				}
				continue
			}
			b.mu.Lock()
			b.connected = true
			b.lastError = ""
			b.viaProxy = viaPx
			b.mu.Unlock()

			if list, ok := res["result"].([]any); ok {
				for _, item := range list {
					if upd, ok := item.(map[string]any); ok {
						if uid, ok := upd["update_id"].(float64); ok && int64(uid) >= offset {
							offset = int64(uid) + 1
						}
						go b.handleUpdate(st.BotToken, upd)
					}
				}
			}
		}
	}()
}

func (b *Bot) setState(uid int64, st *tgState) {
	b.mu.Lock()
	if st == nil {
		delete(b.states, uid)
	} else {
		st.Created = time.Now()
		b.states[uid] = st
	}
	b.mu.Unlock()
}

func (b *Bot) getState(uid int64) *tgState {
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.states[uid]
	if s != nil && time.Since(s.Created) > 20*time.Minute {
		delete(b.states, uid)
		return nil
	}
	return s
}

func (b *Bot) setCoupon(uid int64, c *activeCoupon) {
	b.mu.Lock()
	if c == nil {
		delete(b.coupons, uid)
	} else {
		c.Expires = time.Now().Add(30 * time.Minute)
		b.coupons[uid] = c
	}
	b.mu.Unlock()
}

func (b *Bot) getCoupon(uid, prodID int64) *activeCoupon {
	b.mu.Lock()
	defer b.mu.Unlock()
	c := b.coupons[uid]
	if c == nil || time.Now().After(c.Expires) || c.ProductID != prodID {
		return nil
	}
	return c
}

func (b *Bot) expandVars(tpl string, u *db.User, st db.Settings) string {
	brand := st.BrandName
	if brand == "" {
		brand = "MBot Store"
	}
	uname := u.Username
	if uname != "" && !strings.HasPrefix(uname, "@") {
		uname = "@" + uname
	}
	if uname == "" {
		uname = "—"
	}
	r := strings.NewReplacer(
		"{brand}", esc(brand),
		"{name}", esc(u.FullName),
		"{username}", esc(uname),
		"{id}", strconv.FormatInt(u.ID, 10),
		"{balance}", strconv.FormatInt(u.BalanceIRR, 10),
		"{orders}", strconv.Itoa(u.OrderCount),
	)
	return r.Replace(tpl)
}

func (b *Bot) formatWelcome(u *db.User, st db.Settings) string {
	tpl := strings.TrimSpace(st.WelcomeText)
	if tpl == "" {
		tpl = "<b>{brand}</b>\n────────────────────\n▪ کاربر: <b>{name}</b> (<code>{id}</code>)\n▪ موجودی کیف پول: <b>{balance} تومان</b>\n\nبخش مورد نظر را انتخاب کنید:"
	}
	out := b.expandVars(tpl, u, st)
	if ft := strings.TrimSpace(st.MessageFooter); ft != "" {
		out += "\n\n" + b.expandVars(ft, u, st)
	}
	return out
}

func (b *Bot) mainMenu(u *db.User, st db.Settings, isAdmin bool) (string, [][]map[string]string, [][]map[string]string) {
	hdr := b.formatWelcome(u, st)
	colored := db.BoolVal(st.ColoredButtons, true)
	type item struct {
		label string
		cb    string
		url   string
		style string
	}
	var items []item
	if db.BoolVal(st.ShowShop, true) {
		items = append(items, item{label: st.BtnShop, cb: "mb:shop", style: st.BtnShopStyle})
	}
	if db.BoolVal(st.ShowOrders, true) {
		items = append(items, item{label: st.BtnOrders, cb: "mb:orders", style: st.BtnOrdersStyle})
	}
	if db.BoolVal(st.ShowWallet, true) {
		items = append(items, item{label: st.BtnWallet, cb: "mb:wallet", style: st.BtnWalletStyle})
	}
	if st.TrialEnabled {
		items = append(items, item{label: st.BtnTrial, cb: "mb:trial", style: st.BtnTrialStyle})
	}
	if st.ReferralEnabled {
		items = append(items, item{label: st.BtnReferral, cb: "mb:ref", style: st.BtnReferralStyle})
	}
	if db.BoolVal(st.ShowSupport, true) {
		items = append(items, item{label: st.BtnSupport, cb: "mb:support", style: st.BtnSupportStyle})
	}
	if db.BoolVal(st.ShowHelp, true) {
		items = append(items, item{label: st.BtnHelp, cb: "mb:help", style: st.BtnHelpStyle})
	}
	for idx, cb := range st.CustomButtons {
		lbl := strings.TrimSpace(cb.Label)
		if lbl == "" {
			continue
		}
		if cb.Kind == "url" && strings.TrimSpace(cb.Value) != "" {
			items = append(items, item{label: lbl, url: strings.TrimSpace(cb.Value), style: cb.Style})
		} else {
			items = append(items, item{label: lbl, cb: fmt.Sprintf("mb:cbtn:%d", idx), style: cb.Style})
		}
	}

	makeInline := func(it item) map[string]string {
		if it.url != "" {
			return ubtnS(it.label, it.url, it.style, colored)
		}
		return btnS(it.label, it.cb, it.style, colored)
	}
	makeReply := func(it item) map[string]string {
		return rbtnS(it.label, it.style, colored)
	}

	cols := 2
	hero := false
	switch st.MenuLayout {
	case "grid3":
		cols = 3
	case "hero2":
		cols = 2
		hero = true
	case "hero3":
		cols = 3
		hero = true
	}

	var inlineKB [][]map[string]string
	var replyKB [][]map[string]string
	startIdx := 0
	if hero && len(items) > 0 {
		inlineKB = append(inlineKB, []map[string]string{makeInline(items[0])})
		replyKB = append(replyKB, []map[string]string{makeReply(items[0])})
		startIdx = 1
	}
	for i := startIdx; i < len(items); i += cols {
		end := i + cols
		if end > len(items) {
			end = len(items)
		}
		var iRow, rRow []map[string]string
		for j := i; j < end; j++ {
			iRow = append(iRow, makeInline(items[j]))
			rRow = append(rRow, makeReply(items[j]))
		}
		inlineKB = append(inlineKB, iRow)
		replyKB = append(replyKB, rRow)
	}
	if isAdmin {
		inlineKB = append(inlineKB, []map[string]string{btnS("≡ پنل مدیریت ادمین", "mb:admin", st.BtnAdminStyle, colored)})
		replyKB = append(replyKB, []map[string]string{rbtnS("≡ پنل مدیریت ادمین", st.BtnAdminStyle, colored)})
	}
	return hdr, inlineKB, replyKB
}

func (b *Bot) loadWelcomePhoto() []byte {
	candidates := []string{
		filepath.Join(b.store.DataDir(), fmt.Sprintf("welcome_banner_%d.img", b.botID)),
	}
	if b.botID == 1 {
		candidates = append(candidates, filepath.Join(b.store.DataDir(), "welcome_banner.img"))
	}
	for _, p := range candidates {
		if d, err := os.ReadFile(p); err == nil && len(d) >= 64 {
			return d
		}
	}
	return nil
}

func (b *Bot) qrBgPath() string {
	p := filepath.Join(b.store.DataDir(), fmt.Sprintf("qr_bg_%d.img", b.botID))
	if _, err := os.Stat(p); err == nil {
		return p
	}
	if b.botID == 1 {
		p2 := filepath.Join(b.store.DataDir(), "qr_bg.img")
		if _, err := os.Stat(p2); err == nil {
			return p2
		}
	}
	return ""
}

func (b *Bot) sendMainMenu(token string, u *db.User, msgID int64, st db.Settings, isAdmin bool) {
	hdr, inlineKB, replyKB := b.mainMenu(u, st, isAdmin)
	var banner []byte
	if st.WelcomePhotoEnabled && msgID == 0 {
		banner = b.loadWelcomePhoto()
	}

	if st.MenuMode == "reply" {
		b.setReplyMap(u.ID, nil)
		if len(banner) > 0 && len([]rune(hdr)) <= 1000 {
			rm := b.buildReplyMarkup(replyKB, st.InputPlaceholder)
			if _, err := b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, rm); err == nil {
				return
			}
			if plain, had := stripKBStyles(replyKB); had {
				if _, err := b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, b.buildReplyMarkup(plain, st.InputPlaceholder)); err == nil {
					return
				}
			}
		}
		b.sendReplyKB(token, u.ID, hdr, replyKB, st.InputPlaceholder)
		return
	}

	if st.MenuMode == "hybrid" && msgID == 0 {
		b.sendReplyKB(token, u.ID, fmt.Sprintf("<b>%s</b> · منوی سریع فعال شد ▾", esc(st.BrandName)), replyKB, st.InputPlaceholder)
		if len(banner) > 0 && len([]rune(hdr)) <= 1000 {
			if _, err := b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, map[string]any{"inline_keyboard": inlineKB}); err == nil {
				return
			}
			if plain, had := stripKBStyles(inlineKB); had {
				if _, err := b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, map[string]any{"inline_keyboard": plain}); err == nil {
					return
				}
			}
		}
		b.sendKB(token, u.ID, hdr, inlineKB)
		return
	}

	if len(banner) > 0 && len([]rune(hdr)) <= 1000 {
		if _, err := b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, map[string]any{"inline_keyboard": inlineKB}); err == nil {
			return
		}
		if plain, had := stripKBStyles(inlineKB); had {
			if _, err := b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, map[string]any{"inline_keyboard": plain}); err == nil {
				return
			}
		}
	}
	b.render(token, u.ID, msgID, hdr, inlineKB)
}

func (b *Bot) handleUpdate(token string, upd map[string]any) {
	st := b.settings()

	if cb, ok := upd["callback_query"].(map[string]any); ok {
		cbID, _ := cb["id"].(string)
		data, _ := cb["data"].(string)
		from, _ := cb["from"].(map[string]any)
		msg, _ := cb["message"].(map[string]any)
		uid, msgID := int64(0), int64(0)
		uname, fname := "", ""
		if f, ok := from["id"].(float64); ok {
			uid = int64(f)
		}
		if s, ok := from["username"].(string); ok {
			uname = s
		}
		if s, ok := from["first_name"].(string); ok {
			fname = s
		}
		if f, ok := msg["message_id"].(float64); ok {
			msgID = int64(f)
		}
		u, _ := b.store.UpsertUser(b.botID, uid, uname, fname, st.Language)
		admObj, isAdm := b.resolveAdmin(uid, st)
		if u != nil && u.Blocked && !isAdm {
			b.answerCB(token, cbID, "حساب شما مسدود است")
			return
		}
		if st.MaintenanceMode && !isAdm {
			b.answerCB(token, cbID, "ربات در حال بروزرسانی است")
			return
		}
		b.answerCB(token, cbID, "")
		if data == "mb:fj:check" {
			if !b.checkForceJoin(token, uid, st) {
				b.sendForceJoinGate(token, uid, msgID, st)
				return
			}
			b.sendMainMenu(token, u, msgID, st, isAdm)
			return
		}
		if data == "mb:rules:accept" {
			_ = b.store.AcceptUserRules(b.botID, uid)
			u.RulesAccepted = true
			b.sendMainMenu(token, u, msgID, st, isAdm)
			return
		}
		if !isAdm && !b.checkForceJoin(token, uid, st) {
			b.sendForceJoinGate(token, uid, msgID, st)
			return
		}
		if !isAdm && st.RulesEnabled && !u.RulesAccepted {
			b.render(token, uid, msgID, st.RulesText, [][]map[string]string{{btn("✓ قوانین را می‌پذیرم", "mb:rules:accept")}})
			return
		}
		b.handleCallback(token, u, msgID, data, admObj, st)
		return
	}

	msg, ok := upd["message"].(map[string]any)
	if !ok {
		return
	}
	from, _ := msg["from"].(map[string]any)
	uid, userMsgID := int64(0), int64(0)
	uname, fname := "", ""
	if f, ok := from["id"].(float64); ok {
		uid = int64(f)
	}
	if f, ok := msg["message_id"].(float64); ok {
		userMsgID = int64(f)
	}
	if s, ok := from["username"].(string); ok {
		uname = s
	}
	if s, ok := from["first_name"].(string); ok {
		fname = s
	}
	if uid == 0 {
		return
	}
	u, isNewUser, err := b.store.UpsertUserTracked(b.botID, uid, uname, fname, st.Language)
	if err != nil {
		log.Printf("[bot#%d] UpsertUser(%d) failed: %v", b.botID, uid, err)
		return
	}
	admObj, isAdm := b.resolveAdmin(uid, st)
	if u.Blocked && !isAdm {
		b.sendKB(token, uid, "✕ دسترسی حساب شما توسط مدیریت محدود شده است.", nil)
		return
	}
	if st.MaintenanceMode && !isAdm {
		b.sendKB(token, uid, st.MaintenanceText, nil)
		return
	}

	text, _ := msg["text"].(string)
	caption, _ := msg["caption"].(string)
	_, hasPhoto := msg["photo"]
	text = strings.TrimSpace(text)

	if strings.HasPrefix(strings.ToLower(text), "/start ") {
		arg := strings.TrimSpace(text[7:])
		if strings.HasPrefix(arg, "ref_") {
			if refID, rerr := strconv.ParseInt(strings.TrimPrefix(arg, "ref_"), 10, 64); rerr == nil && refID > 0 {
				if linked, _ := b.store.SetUserReferrerIfEmpty(b.botID, uid, refID); linked && st.ReferralEnabled {
					if st.ReferralBonusIRR > 0 {
						_, _ = b.store.CreditReferralCommission(b.botID, refID, st.ReferralBonusIRR)
						b.SendMessage(refID, fmt.Sprintf("◎ کاربر جدید با لینک دعوت شما عضو شد و <b>%d تومان</b> پاداش به کیف پول شما اضافه گردید.", st.ReferralBonusIRR))
					} else {
						b.SendMessage(refID, "◎ یک کاربر جدید با لینک دعوت شما وارد ربات شد! از هر خرید او پورسانت دریافت می‌کنید.")
					}
				}
			}
		}
	}

	if !isAdm && !b.checkForceJoin(token, uid, st) {
		b.sendForceJoinGate(token, uid, 0, st)
		return
	}
	if !isAdm && st.RulesEnabled && !u.RulesAccepted {
		b.sendKB(token, uid, st.RulesText, [][]map[string]string{{btn("✓ قوانین را می‌پذیرم", "mb:rules:accept")}})
		return
	}

	if strings.HasPrefix(text, "/") {
		b.setState(uid, nil)
		cmd := strings.ToLower(strings.Fields(text)[0])
		if at := strings.Index(cmd, "@"); at > 0 {
			cmd = cmd[:at]
		}
		switch cmd {
		case "/shop":
			b.showCategories(token, u, 0, st)
		case "/orders":
			b.showOrders(token, uid, 0)
		case "/wallet":
			b.showWallet(token, u, 0, st)
		case "/help":
			b.sendKB(token, uid, b.expandVars(st.HelpText, u, st), [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
		case "/admin":
			if admObj != nil {
				b.handleCallback(token, u, 0, "mb:admin", admObj, st)
			} else {
				b.sendMainMenu(token, u, 0, st, false)
			}
		default:
			if isNewUser && strings.TrimSpace(st.FirstWelcomeText) != "" {
				b.sendKB(token, uid, b.expandVars(st.FirstWelcomeText, u, st), nil)
			}
			b.sendMainMenu(token, u, 0, st, isAdm)
		}
		return
	}

	switch text {
	case st.BtnShop:
		b.setState(uid, nil)
		b.showCategories(token, u, 0, st)
		return
	case st.BtnOrders:
		b.setState(uid, nil)
		b.showOrders(token, uid, 0)
		return
	case st.BtnWallet:
		b.setState(uid, nil)
		b.showWallet(token, u, 0, st)
		return
	case st.BtnTrial:
		b.setState(uid, nil)
		b.handleCallback(token, u, 0, "mb:trial", admObj, st)
		return
	case st.BtnReferral:
		b.setState(uid, nil)
		b.handleCallback(token, u, 0, "mb:ref", admObj, st)
		return
	case st.BtnSupport:
		b.setState(uid, nil)
		b.handleCallback(token, u, 0, "mb:support", admObj, st)
		return
	case st.BtnHelp:
		b.setState(uid, nil)
		b.handleCallback(token, u, 0, "mb:help", admObj, st)
		return
	case "≡ پنل مدیریت ادمین":
		if admObj != nil {
			b.setState(uid, nil)
			b.handleCallback(token, u, 0, "mb:admin", admObj, st)
			return
		}
	}
	for _, cb := range st.CustomButtons {
		if strings.TrimSpace(cb.Label) != "" && text == strings.TrimSpace(cb.Label) {
			b.setState(uid, nil)
			if cb.Kind == "url" && strings.TrimSpace(cb.Value) != "" {
				b.sendKB(token, uid, fmt.Sprintf("<b>%s</b>\nبرای باز کردن لینک روی دکمه زیر بزنید:", esc(cb.Label)), [][]map[string]string{
					{ubtnS("▸ باز کردن لینک", strings.TrimSpace(cb.Value), cb.Style, db.BoolVal(st.ColoredButtons, true))},
				})
			} else {
				b.sendKB(token, uid, b.expandVars(cb.Value, u, st), [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
			}
			return
		}
	}

	// Dynamic Reply Keyboard button dispatch (changes bottom keyboard on every click!)
	if cbData, ok := b.lookupReplyAction(uid, text); ok {
		if cbData == "mb:fj:check" {
			if !b.checkForceJoin(token, uid, st) {
				b.sendForceJoinGate(token, uid, 0, st)
				return
			}
			b.sendMainMenu(token, u, 0, st, isAdm)
			return
		}
		if cbData == "mb:rules:accept" {
			_ = b.store.AcceptUserRules(b.botID, uid)
			u.RulesAccepted = true
			b.sendMainMenu(token, u, 0, st, isAdm)
			return
		}
		b.handleCallback(token, u, 0, cbData, admObj, st)
		return
	}

	if active := b.getState(uid); active != nil {
		b.handleWizardInput(token, u, userMsgID, active, text, caption, hasPhoto, st)
		return
	}

	b.sendMainMenu(token, u, 0, st, isAdm)
}

func (b *Bot) needsCustomName(st db.Settings) bool {
	return st.UsernamePattern == "custom_user" || st.UsernamePattern == "custom_user_rand"
}

func (b *Bot) handleCallback(token string, u *db.User, msgID int64, data string, adm *db.TGAdmin, st db.Settings) {
	isAdmin := adm != nil
	uid := u.ID
	colOn := db.BoolVal(st.ColoredButtons, true)

	switch {
	case data == "mb:home":
		b.setState(uid, nil)
		b.sendMainMenu(token, u, msgID, st, isAdmin)

	case data == "mb:shop":
		b.setState(uid, nil)
		b.showCategories(token, u, msgID, st)

	case strings.HasPrefix(data, "mb:cat:"):
		cid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:cat:"), 10, 64)
		b.showProducts(token, u, msgID, cid, st)

	case strings.HasPrefix(data, "mb:prod:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:prod:"), 10, 64)
		b.showProductDetail(token, u, msgID, pid, st)

	case data == "mb:custom:start":
		if !st.AllowCustomVolume && !st.AllowCustomDuration {
			b.showCategories(token, u, msgID, st)
			return
		}
		if st.AllowCustomVolume {
			b.setState(uid, &tgState{Step: "custom_gb", CustomDays: 30, MenuMsgID: msgID})
			b.render(token, uid, msgID, fmt.Sprintf(
				"<b>▸ ساخت سرویس دلخواه (۱/۲ — حجم)</b>\n────────────────────\n▪ قیمت هر گیگ: <b>%d تومان</b>\n▪ بازه مجاز: <b>%d تا %d گیگابایت</b>\n\nحجم مورد نظر را به عدد (GB) ارسال کنید:",
				st.PricePerGBIRR, st.MinCustomGB, st.MaxCustomGB,
			), [][]map[string]string{{btn("× انصراف", "mb:shop")}})
		} else {
			b.setState(uid, &tgState{Step: "custom_days", CustomGB: 50, MenuMsgID: msgID})
			b.render(token, uid, msgID, fmt.Sprintf(
				"<b>▸ ساخت سرویس دلخواه (مدت اعتبار)</b>\n────────────────────\n▪ قیمت هر روز: <b>%d تومان</b>\n▪ بازه مجاز: <b>%d تا %d روز</b>\n\nتعداد روز مورد نظر را ارسال کنید:",
				st.PricePerDayIRR, st.MinCustomDays, st.MaxCustomDays,
			), [][]map[string]string{{btn("× انصراف", "mb:shop")}})
		}

	case strings.HasPrefix(data, "mb:custom:pay:"):
		parts := strings.Split(strings.TrimPrefix(data, "mb:custom:pay:"), ":")
		if len(parts) != 2 {
			return
		}
		gb, _ := strconv.Atoi(parts[0])
		days, _ := strconv.Atoi(parts[1])
		if b.needsCustomName(st) {
			b.setState(uid, &tgState{Step: "custom_name", BuyMethod: "custom_plan", CustomGB: gb, CustomDays: days, MenuMsgID: msgID})
			b.render(token, uid, msgID, "<b>▸ نام دلخواه کانفیگ</b>\n────────────────────\nیک نام انگلیسی کوتاه برای کانفیگ خود تایپ و ارسال کنید (مثلاً <code>ali_vip</code>):", [][]map[string]string{{btn("× انصراف", "mb:shop")}})
			return
		}
		b.finishCustomPlanBuy(token, u, msgID, gb, days, "", st)

	case strings.HasPrefix(data, "mb:coupon:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:coupon:"), 10, 64)
		b.setState(uid, &tgState{Step: "coupon_code", ProductID: pid, MenuMsgID: msgID})
		b.render(token, uid, msgID, "<b>◈ اعمال کد تخفیف</b>\n────────────────────\nکد تخفیف خود را تایپ و ارسال کنید:", [][]map[string]string{
			{btn("‹ بازگشت به محصول", fmt.Sprintf("mb:prod:%d", pid))},
		})

	case strings.HasPrefix(data, "mb:buy:wallet:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:buy:wallet:"), 10, 64)
		if p, perr := b.store.GetProduct(pid); perr == nil && p.Kind == "vpn_3xui" && b.needsCustomName(st) {
			b.setState(uid, &tgState{Step: "custom_name", ProductID: pid, BuyMethod: "wallet", MenuMsgID: msgID})
			b.render(token, uid, msgID, "<b>▸ نام دلخواه کانفیگ</b>\n────────────────────\nنام انگلیسی دلخواه برای سرویس خود ارسال کنید (مثلاً <code>myvpn</code>):", [][]map[string]string{{btn("‹ بازگشت", fmt.Sprintf("mb:prod:%d", pid))}})
			return
		}
		b.buyWithWallet(token, u, msgID, pid, "")

	case strings.HasPrefix(data, "mb:buy:card:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:buy:card:"), 10, 64)
		if p, perr := b.store.GetProduct(pid); perr == nil && p.Kind == "vpn_3xui" && b.needsCustomName(st) {
			b.setState(uid, &tgState{Step: "custom_name", ProductID: pid, BuyMethod: "card", MenuMsgID: msgID})
			b.render(token, uid, msgID, "<b>▸ نام دلخواه کانفیگ</b>\n────────────────────\nنام انگلیسی دلخواه برای سرویس خود ارسال کنید (مثلاً <code>myvpn</code>):", [][]map[string]string{{btn("‹ بازگشت", fmt.Sprintf("mb:prod:%d", pid))}})
			return
		}
		b.startCardPayment(token, u, msgID, pid, 0, "", st)

	case strings.HasPrefix(data, "mb:buy:crypto:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:buy:crypto:"), 10, 64)
		if p, perr := b.store.GetProduct(pid); perr == nil && p.Kind == "vpn_3xui" && b.needsCustomName(st) {
			b.setState(uid, &tgState{Step: "custom_name", ProductID: pid, BuyMethod: "crypto", MenuMsgID: msgID})
			b.render(token, uid, msgID, "<b>▸ نام دلخواه کانفیگ</b>\n────────────────────\nنام انگلیسی دلخواه برای سرویس خود ارسال کنید (مثلاً <code>myvpn</code>):", [][]map[string]string{{btn("‹ بازگشت", fmt.Sprintf("mb:prod:%d", pid))}})
			return
		}
		b.startCryptoPayment(token, u, msgID, pid, 0, "", st)

	case data == "mb:trial":
		b.render(token, uid, msgID, "▸ در حال ساخت اکانت تست رایگان روی سرور 3X-UI...", nil)
		ord, err := b.fulfiller.ProvisionTrial(b.botID, uid)
		if err != nil {
			b.render(token, uid, msgID, "✕ "+esc(err.Error()), [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
			return
		}
		b.showOrderDetail(token, uid, msgID, ord.ID, true)

	case data == "mb:ref":
		b.mu.Lock()
		botUser := b.botUsername
		b.mu.Unlock()
		link := fmt.Sprintf("https://t.me/%s?start=ref_%d", botUser, uid)
		txt := fmt.Sprintf(
			"<b>◎ دعوت از دوستان و کسب درآمد</b>\n────────────────────\n"+
				"▪ درصد پورسانت از هر خرید دوستان: <b>%d%%</b>\n"+
				"▪ تعداد دعوت‌شده‌ها: <b>%d نفر</b>\n"+
				"▪ کل درآمد کسب‌شده: <b>%d تومان</b>\n\n"+
				"لینک اختصاصی شما (برای کپی لمس کنید):\n<code>%s</code>",
			st.ReferralPercent, u.ReferralCount, u.ReferralEarningsIRR, esc(link),
		)
		b.render(token, uid, msgID, txt, [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})

	case strings.HasPrefix(data, "mb:cbtn:"):
		idx, _ := strconv.Atoi(strings.TrimPrefix(data, "mb:cbtn:"))
		if idx >= 0 && idx < len(st.CustomButtons) {
			cb := st.CustomButtons[idx]
			b.render(token, uid, msgID, b.expandVars(cb.Value, u, st), [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
			return
		}
		b.sendMainMenu(token, u, msgID, st, isAdmin)

	case data == "mb:help":
		b.render(token, uid, msgID, b.expandVars(st.HelpText, u, st), [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})

	case data == "mb:orders":
		b.showOrders(token, uid, msgID)

	case strings.HasPrefix(data, "mb:ord:"):
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:ord:"), 10, 64)
		b.showOrderDetail(token, uid, msgID, oid, false)

	case strings.HasPrefix(data, "mb:ordref:"):
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:ordref:"), 10, 64)
		b.showOrderDetail(token, uid, msgID, oid, true)

	case strings.HasPrefix(data, "mb:cfgs:"):
		if !db.BoolVal(st.ClientCanViewConfigs, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:cfgs:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.UserID != uid || o.SubURL == "" {
			return
		}
		lines := xui.FetchRawConfigLines(o.SubURL, b.activeProxy(st))
		if len(lines) == 0 {
			b.sendKB(token, uid, "✕ کانفیگ تکی در لینک اشتراک یافت نشد.", nil)
			return
		}
		var sb strings.Builder
		sb.WriteString(fmt.Sprintf("<b>▪ کانفیگ‌های تکی سفارش %s (%d عدد)</b>\n────────────────────\n", esc(o.OrderCode), len(lines)))
		for i, ln := range lines {
			if i >= 10 {
				sb.WriteString(fmt.Sprintf("\n<i>... و %d کانفیگ دیگر داخل لینک اشتراک</i>", len(lines)-10))
				break
			}
			sb.WriteString(fmt.Sprintf("<code>%s</code>\n\n", esc(ln)))
		}
		b.sendKB(token, uid, sb.String(), [][]map[string]string{{btn("‹ بازگشت به سفارش", fmt.Sprintf("mb:ord:%d", oid))}})

	case strings.HasPrefix(data, "mb:renew:"):
		if !db.BoolVal(st.ClientCanRenew, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:renew:"), 10, 64)
		b.renewOrderWithWallet(token, u, msgID, oid)

	case strings.HasPrefix(data, "mb:addvol:"):
		if !db.BoolVal(st.ClientCanAddVolume, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:addvol:"), 10, 64)
		b.setState(uid, &tgState{Step: "add_vol", OrderID: oid, MenuMsgID: msgID})
		b.sendKB(token, uid, fmt.Sprintf("<b>▸ خرید حجم اضافه</b>\n────────────────────\n▪ هزینه هر گیگ: <b>%d تومان</b>\n▪ موجودی شما: <b>%d تومان</b>\n\nتعداد گیگابایت مورد نظر را ارسال کنید (مثلاً <code>20</code>):", st.PricePerGBIRR, u.BalanceIRR), [][]map[string]string{{btn("× انصراف", fmt.Sprintf("mb:ord:%d", oid))}})

	case strings.HasPrefix(data, "mb:adddays:"):
		if !db.BoolVal(st.ClientCanAddTime, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:adddays:"), 10, 64)
		b.setState(uid, &tgState{Step: "add_days", OrderID: oid, MenuMsgID: msgID})
		b.sendKB(token, uid, fmt.Sprintf("<b>▸ خرید زمان اضافه</b>\n────────────────────\n▪ هزینه هر روز: <b>%d تومان</b>\n▪ موجودی شما: <b>%d تومان</b>\n\nتعداد روز مورد نظر را ارسال کنید (مثلاً <code>15</code>):", st.PricePerDayIRR, u.BalanceIRR), [][]map[string]string{{btn("× انصراف", fmt.Sprintf("mb:ord:%d", oid))}})

	case strings.HasPrefix(data, "mb:revoke:"):
		if !db.BoolVal(st.ClientCanRevokeSub, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:revoke:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.UserID != uid {
			return
		}
		if _, rerr := b.fulfiller.RevokeOrderSub(oid); rerr != nil {
			b.sendKB(token, uid, "✕ خطا در تغییر لینک اشتراک: <code>"+esc(rerr.Error())+"</code>", nil)
			return
		}
		b.showOrderDetail(token, uid, msgID, oid, true)

	case strings.HasPrefix(data, "mb:resettr:"):
		if !db.BoolVal(st.ClientCanResetTraffic, false) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:resettr:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.UserID != uid {
			return
		}
		if _, rerr := b.fulfiller.ResetOrderTraffic(oid); rerr != nil {
			b.sendKB(token, uid, "✕ خطا در ریست ترافیک: <code>"+esc(rerr.Error())+"</code>", nil)
			return
		}
		b.showOrderDetail(token, uid, msgID, oid, true)

	case data == "mb:wallet":
		b.showWallet(token, u, msgID, st)

	case data == "mb:gift:redeem":
		b.setState(uid, &tgState{Step: "gift_code", MenuMsgID: msgID})
		b.render(token, uid, msgID, "<b>◈ شارژ کیف پول با کارت هدیه</b>\n────────────────────\nکد کارت هدیه خود را ارسال کنید (مثلاً <code>GIFT-A1B2-C3D4</code>):", [][]map[string]string{
			{btn("‹ بازگشت به کیف پول", "mb:wallet")},
		})

	case data == "mb:topup:card":
		b.setState(uid, &tgState{Step: "topup_amt", MenuMsgID: msgID})
		b.render(token, uid, msgID, "<b>◈ شارژ کیف پول (کارت‌به‌کارت)</b>\n────────────────────\nمبلغ شارژ را به <b>تومان</b> وارد و ارسال کنید (مثلاً <code>150000</code>):", [][]map[string]string{
			{btn("‹ بازگشت", "mb:wallet")},
		})

	case data == "mb:support":
		sup := st.SupportUser
		if sup == "" {
			sup = "ثبت تیکت مستقیم در ربات"
		}
		kb := [][]map[string]string{
			{btnS("▸ ارسال تیکت مستقیم به پشتیبانی", "mb:ticket:new", "primary", colOn)},
			{btn("‹ منوی اصلی", "mb:home")},
		}
		b.render(token, uid, msgID, fmt.Sprintf("<b>≡ پشتیبانی و تیکت</b>\n────────────────────\n▪ آیدی پشتیبانی: <b>%s</b>\nمی‌توانید مستقیم تیکت ثبت کنید تا پاسخ آن در همین چت برایتان ارسال شود:", esc(sup)), kb)

	case data == "mb:ticket:new":
		b.setState(uid, &tgState{Step: "ticket_msg", MenuMsgID: msgID})
		b.render(token, uid, msgID, "<b>▸ ارسال تیکت پشتیبانی</b>\n────────────────────\nپیام یا سوال خود را در یک پیام بنویسید و ارسال کنید:", [][]map[string]string{
			{btn("× انصراف", "mb:support")},
		})

	case data == "mb:admin":
		if !isAdmin {
			return
		}
		ds := b.store.GetDashboardStats(b.botID)
		txt := fmt.Sprintf(
			"<b>≡ پنل مدیریت Bot #%d (%s · v%s)</b>\n────────────────────\n"+
				"▪ سرورهای 3X-UI: <b>%d/%d</b> آنلاین\n"+
				"▪ کل کاربران: <b>%d</b> | سفارش فعال: <b>%d</b>\n"+
				"▪ انبار دیجیتال: <b>%d</b> | تیکت باز: <b>%d</b>\n"+
				"▪ تراکنش در انتظار تایید: <b>%d</b>\n"+
				"▪ کل فروش تاییدشده: <b>%d تومان</b>",
			b.botID, esc(st.BrandName), version.Current, ds.ServersOnline, ds.ServersTotal,
			ds.UsersTotal, ds.OrdersActive, ds.StockAvailable, ds.TicketsOpen, ds.PaymentsWait, ds.RevenueIRR,
		)
		var kb [][]map[string]string
		if adm.SuperAdmin || adm.CanPayments {
			kb = append(kb, []map[string]string{btnS(fmt.Sprintf("◈ تراکنش‌های در انتظار (%d)", ds.PaymentsWait), "mb:adm:pays", "primary", colOn)})
		}
		if adm.SuperAdmin {
			kb = append(kb, []map[string]string{btn("▫ دریافت بکاپ فوری (.zip)", "mb:adm:backup")})
		}
		kb = append(kb, []map[string]string{btn("‹ منوی اصلی", "mb:home")})
		b.render(token, uid, msgID, txt, kb)

	case data == "mb:adm:backup":
		if !isAdmin || !adm.SuperAdmin {
			return
		}
		b.render(token, uid, msgID, "▸ در حال ساخت و ارسال بکاپ...", nil)
		if err := b.SendDatabaseBackup("Admin Manual"); err != nil {
			b.render(token, uid, msgID, "✕ خطا در بکاپ: <code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ پنل ادمین", "mb:admin")}})
			return
		}
		b.render(token, uid, msgID, "✓ فایل بکاپ (.zip) ارسال شد.", [][]map[string]string{{btn("‹ پنل ادمین", "mb:admin")}})

	case data == "mb:adm:pays":
		if !isAdmin || (!adm.SuperAdmin && !adm.CanPayments) {
			b.render(token, uid, msgID, "✕ شما مجوز تایید تراکنش‌های مالی را ندارید.", [][]map[string]string{{btn("‹ پنل ادمین", "mb:admin")}})
			return
		}
		pays, _ := b.store.ListPayments(b.botID, "waiting", 10)
		var kb [][]map[string]string
		var sb strings.Builder
		sb.WriteString("<b>◈ تراکنش‌های در انتظار تایید</b>\n────────────────────\n")
		if len(pays) == 0 {
			sb.WriteString("موردی در صف انتظار وجود ندارد.")
		}
		for _, p := range pays {
			sb.WriteString(fmt.Sprintf("▪ <code>%s</code> | کاربر <code>%d</code> | <b>%d تومان</b>\n", esc(p.RefCode), p.UserID, p.AmountIRR))
			kb = append(kb, []map[string]string{
				btnS(fmt.Sprintf("✓ تایید %s", p.RefCode), fmt.Sprintf("mb:adm:ok:%d", p.ID), "success", colOn),
				btnS(fmt.Sprintf("× رد %s", p.RefCode), fmt.Sprintf("mb:adm:no:%d", p.ID), "danger", colOn),
			})
		}
		kb = append(kb, []map[string]string{btn("‹ پنل ادمین", "mb:admin")})
		b.render(token, uid, msgID, sb.String(), kb)

	case strings.HasPrefix(data, "mb:adm:ok:"):
		if !isAdmin || (!adm.SuperAdmin && !adm.CanPayments) {
			return
		}
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:adm:ok:"), 10, 64)
		pay, err := b.fulfiller.SettlePayment(pid, "Approved via Telegram Admin")
		if err != nil {
			b.render(token, uid, msgID, "✕ خطا در تایید: <code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", "mb:adm:pays")}})
			return
		}
		b.render(token, uid, msgID, fmt.Sprintf("✓ تراکنش <code>%s</code> با موفقیت تایید و تحویل/شارژ شد.", esc(pay.RefCode)), [][]map[string]string{{btn("‹ لیست انتظار", "mb:adm:pays")}})

	case strings.HasPrefix(data, "mb:adm:no:"):
		if !isAdmin || (!adm.SuperAdmin && !adm.CanPayments) {
			return
		}
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:adm:no:"), 10, 64)
		pay, _ := b.store.GetPayment(pid)
		_ = b.store.RejectPayment(pid, "Rejected via Telegram Admin")
		if pay != nil {
			b.SendMessage(pay.UserID, fmt.Sprintf("× پرداخت شما با کد <code>%s</code> توسط مدیریت رد شد.", esc(pay.RefCode)))
		}
		b.render(token, uid, msgID, "✓ تراکنش رد شد.", [][]map[string]string{{btn("‹ لیست انتظار", "mb:adm:pays")}})
	}
}

func (b *Bot) showCategories(token string, u *db.User, msgID int64, st db.Settings) {
	cats, _ := b.store.ListCategories(b.botID, true)
	var kb [][]map[string]string
	if st.AllowCustomVolume || st.AllowCustomDuration {
		kb = append(kb, []map[string]string{btnS("▸ ساخت سرویس دلخواه (حجم / زمان)", "mb:custom:start", "primary", db.BoolVal(st.ColoredButtons, true))})
	}
	for _, c := range cats {
		kb = append(kb, []map[string]string{btn("▪ "+c.Name, fmt.Sprintf("mb:cat:%d", c.ID))})
	}
	if len(cats) == 0 {
		b.showProducts(token, u, msgID, 0, st)
		return
	}
	kb = append(kb, []map[string]string{btn("‹ منوی اصلی", "mb:home")})
	b.render(token, u.ID, msgID, "<b>◆ فروشگاه — انتخاب دسته‌بندی</b>\n────────────────────\nدسته‌بندی مورد نظر را انتخاب کنید:", kb)
}

func (b *Bot) showProducts(token string, u *db.User, msgID, catID int64, st db.Settings) {
	prods, _ := b.store.ListProducts(b.botID, catID, true)
	var kb [][]map[string]string
	if catID == 0 && (st.AllowCustomVolume || st.AllowCustomDuration) {
		kb = append(kb, []map[string]string{btnS("▸ ساخت سرویس دلخواه (حجم / زمان)", "mb:custom:start", "primary", db.BoolVal(st.ColoredButtons, true))})
	}
	shown := 0
	for _, p := range prods {
		// Group visibility guard
		if p.GroupID > 0 && u.GroupID != p.GroupID {
			continue
		}
		shown++
		price := b.applyGroupDiscount(u, p.PriceIRR)
		lbl := fmt.Sprintf("◆ %s · %d تومان", p.Name, price)
		if p.Kind == "digital_stock" {
			lbl = fmt.Sprintf("◆ %s (%d عدد) · %d تومان", p.Name, p.StockAvail, price)
		}
		kb = append(kb, []map[string]string{btn(lbl, fmt.Sprintf("mb:prod:%d", p.ID))})
	}
	back := "mb:shop"
	if catID == 0 {
		back = "mb:home"
	}
	kb = append(kb, []map[string]string{btn("‹ بازگشت", back)})
	txt := "<b>◆ انتخاب محصول</b>\n────────────────────\nبرای مشاهده جزئیات و خرید روی محصول بزنید:"
	if shown == 0 && len(kb) <= 1 {
		txt = "<b>◆ فروشگاه</b>\n────────────────────\nفعلاً محصول فعالی ثبت نشده است."
	}
	b.render(token, u.ID, msgID, txt, kb)
}

func (b *Bot) applyGroupDiscount(u *db.User, priceIRR int64) int64 {
	if u == nil || u.GroupID <= 0 || priceIRR <= 0 {
		return priceIRR
	}
	g, err := b.store.GetUserGroup(u.GroupID)
	if err != nil || g.DiscountPercent <= 0 {
		return priceIRR
	}
	disc := (priceIRR * int64(g.DiscountPercent)) / 100
	if priceIRR-disc < 0 {
		return 0
	}
	return priceIRR - disc
}

func (b *Bot) effectivePrice(u *db.User, p *db.Product) (int64, *activeCoupon) {
	base := b.applyGroupDiscount(u, p.PriceIRR)
	if ac := b.getCoupon(u.ID, p.ID); ac != nil {
		return ac.FinalIRR, ac
	}
	return base, nil
}

func (b *Bot) showProductDetail(token string, u *db.User, msgID, pid int64, st db.Settings) {
	p, err := b.store.GetProduct(pid)
	if err != nil || p.BotID != b.botID {
		b.showCategories(token, u, msgID, st)
		return
	}
	finalIRR, ac := b.effectivePrice(u, p)
	kindLbl := "سرویس VPN (3X-UI)"
	extra := ""
	if p.Kind == "vpn_3xui" {
		tr := "نامحدود"
		if p.TrafficGB > 0 {
			tr = fmt.Sprintf("%d GB", p.TrafficGB)
		}
		dur := "نامحدود"
		if p.DurationDays > 0 {
			dur = fmt.Sprintf("%d روز", p.DurationDays)
		}
		extra = fmt.Sprintf("\n▪ حجم: <b>%s</b> | مدت: <b>%s</b>", tr, dur)
	} else if p.Kind == "digital_stock" {
		kindLbl = "کالای دیجیتال / اکانت (تحویل آنی)"
		extra = fmt.Sprintf("\n▪ موجودی انبار: <b>%d عدد</b>", p.StockAvail)
	} else {
		kindLbl = "سرویس اختصاصی / سرور"
	}
	priceLine := fmt.Sprintf("<b>%d تومان</b>", finalIRR)
	if finalIRR < p.PriceIRR && ac == nil {
		priceLine = fmt.Sprintf("<s>%d</s> → <b>%d تومان</b> (تخفیف گروه %s)", p.PriceIRR, finalIRR, esc(u.GroupName))
	} else if ac != nil {
		priceLine = fmt.Sprintf("<s>%d</s> → <b>%d تومان</b> (کد <code>%s</code>)", p.PriceIRR, finalIRR, esc(ac.Code))
	}
	if p.PriceUSD != "" && p.PriceUSD != "0" {
		priceLine += fmt.Sprintf("  |  <code>$%s</code>", esc(p.PriceUSD))
	}
	txt := fmt.Sprintf(
		"<b>◆ %s</b>\n────────────────────\n▪ نوع: <code>%s</code>%s\n▪ قیمت: %s\n▪ موجودی کیف پول شما: <b>%d تومان</b>",
		esc(p.Name), kindLbl, extra, priceLine, u.BalanceIRR,
	)
	if p.Description != "" {
		txt += "\n\n" + esc(p.Description)
	}
	var kb [][]map[string]string
	canBuy := p.Kind != "digital_stock" || p.StockAvail > 0
	if canBuy {
		colOn := db.BoolVal(st.ColoredButtons, true)
		if finalIRR == 0 {
			kb = append(kb, []map[string]string{btnS("✓ دریافت رایگان (آنی)", fmt.Sprintf("mb:buy:wallet:%d", p.ID), "success", colOn)})
		} else if u.BalanceIRR >= finalIRR {
			kb = append(kb, []map[string]string{btnS("✓ خرید و پرداخت از کیف پول (آنی)", fmt.Sprintf("mb:buy:wallet:%d", p.ID), "success", colOn)})
		} else {
			diff := finalIRR - u.BalanceIRR
			kb = append(kb, []map[string]string{btnS(fmt.Sprintf("◈ شارژ کیف پول و خرید (کسری: %d ت)", diff), "mb:wallet", "success", colOn)})
		}
		hasGateway := false
		if finalIRR > 0 && st.CardEnabled && strings.TrimSpace(st.CardNumber) != "" {
			hasGateway = true
			kb = append(kb, []map[string]string{btnS("▪ خرید با کارت‌به‌کارت", fmt.Sprintf("mb:buy:card:%d", p.ID), "primary", colOn)})
		}
		if finalIRR > 0 && st.CryptoEnabled && (strings.TrimSpace(st.NOWPaymentsAPIKey) != "" || (st.ManualCryptoEnabled && strings.TrimSpace(st.ManualCryptoWallet) != "")) {
			hasGateway = true
			kb = append(kb, []map[string]string{btn("◈ خرید با درگاه ارزی (Crypto / USDT)", fmt.Sprintf("mb:buy:crypto:%d", p.ID))})
		}
		if finalIRR > 0 && !hasGateway && u.BalanceIRR < finalIRR {
			txt += "\n\n<i>▪ برای شارژ کیف پول یا هماهنگی پرداخت، با پشتیبانی در ارتباط باشید.</i>"
			kb = append(kb, []map[string]string{btnS("≡ هماهنگی خرید با پشتیبانی", "mb:support", "primary", colOn)})
		}
		if db.BoolVal(st.ShowCoupons, true) && ac == nil && finalIRR > 0 {
			kb = append(kb, []map[string]string{btn("▫ اعمال کد تخفیف", fmt.Sprintf("mb:coupon:%d", p.ID))})
		}
	} else {
		txt += "\n\n<i>✕ موجودی این کالا در حال حاضر به اتمام رسیده است.</i>"
	}
	kb = append(kb, []map[string]string{btn("‹ بازگشت", fmt.Sprintf("mb:cat:%d", p.CategoryID))})
	b.render(token, u.ID, msgID, txt, kb)
}

func (b *Bot) finishCustomPlanBuy(token string, u *db.User, msgID int64, gb, days int, customName string, st db.Settings) {
	priceIRR := int64(gb)*st.PricePerGBIRR + int64(days)*st.PricePerDayIRR
	priceIRR = b.applyGroupDiscount(u, priceIRR)
	if _, err := b.store.DeductUserBalanceAtomic(b.botID, u.ID, priceIRR); err != nil {
		b.render(token, u.ID, msgID, fmt.Sprintf("✕ موجودی کیف پول کافی نیست.\n▪ مبلغ سرویس دلخواه: <b>%d تومان</b>\n▪ موجودی شما: <b>%d تومان</b>", priceIRR, u.BalanceIRR), [][]map[string]string{
			{btnS("◈ شارژ کیف پول", "mb:wallet", "success", db.BoolVal(st.ColoredButtons, true))},
			{btn("‹ فروشگاه", "mb:shop")},
		})
		return
	}
	b.render(token, u.ID, msgID, "▸ در حال ساخت سرویس دلخواه شما روی سرور 3X-UI...", nil)
	ord, err := b.fulfiller.ProvisionCustomPlan(b.botID, u.ID, gb, days, customName, priceIRR)
	if err != nil {
		_, _ = b.store.AdjustUserBalance(b.botID, u.ID, priceIRR)
		b.render(token, u.ID, msgID, "✕ خطا در ساخت سرویس (مبلغ به کیف پول برگشت داده شد):\n<code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
		return
	}
	b.fulfiller.RewardReferrer(b.botID, u.ID, priceIRR)
	b.showOrderDetail(token, u.ID, msgID, ord.ID, true)
}

func (b *Bot) buyWithWallet(token string, u *db.User, msgID, pid int64, customName string) {
	p, err := b.store.GetProduct(pid)
	if err != nil || p.BotID != b.botID {
		return
	}
	if p.Kind == "digital_stock" && p.StockAvail <= 0 {
		b.render(token, u.ID, msgID, "✕ موجودی این کالا به اتمام رسیده است.", [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
		return
	}
	finalIRR, ac := b.effectivePrice(u, p)
	if finalIRR > 0 {
		if _, err := b.store.DeductUserBalanceAtomic(b.botID, u.ID, finalIRR); err != nil {
			b.render(token, u.ID, msgID, "✕ موجودی کیف پول شما کافی نیست.", [][]map[string]string{{btn("◈ شارژ کیف پول", "mb:wallet")}})
			return
		}
	}
	ord := &db.Order{
		BotID:       b.botID,
		OrderCode:   randCode("ORD-"),
		UserID:      u.ID,
		ProductID:   p.ID,
		ProductName: p.Name,
		ProductKind: p.Kind,
		ServerID:    p.ServerID,
		AmountIRR:   finalIRR,
		AmountUSD:   p.PriceUSD,
		Status:      "pending",
	}
	oid, err := b.store.CreateOrder(ord)
	if err != nil {
		if finalIRR > 0 {
			_, _ = b.store.AdjustUserBalance(b.botID, u.ID, finalIRR)
		}
		b.render(token, u.ID, msgID, "✕ خطای ثبت سفارش.", [][]map[string]string{{btn("‹ منو", "mb:home")}})
		return
	}
	if ac != nil {
		_ = b.store.ConsumeCoupon(ac.CouponID, u.ID, oid)
		b.setCoupon(u.ID, nil)
	}
	b.render(token, u.ID, msgID, "▸ در حال ساخت و تحویل سفارش شما...", nil)
	delivered, ferr := b.fulfiller.FulfillOrderOpts(oid, false, customName)
	if ferr != nil {
		if finalIRR > 0 {
			_, _ = b.store.AdjustUserBalance(b.botID, u.ID, finalIRR)
		}
		b.render(token, u.ID, msgID, "✕ خطا در تحویل خودکار (مبلغ به کیف پول برگشت داده شد):\n<code>"+esc(ferr.Error())+"</code>", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
		return
	}
	if finalIRR > 0 {
		b.fulfiller.RewardReferrer(b.botID, u.ID, finalIRR)
	}
	b.showOrderDetail(token, u.ID, msgID, delivered.ID, true)
}

func (b *Bot) startCardPayment(token string, u *db.User, msgID, pid, customAmountIRR int64, customName string, st db.Settings) {
	var orderID int64
	amount := customAmountIRR
	desc := "شارژ کیف پول"
	if pid > 0 {
		p, err := b.store.GetProduct(pid)
		if err != nil || p.BotID != b.botID {
			return
		}
		finalIRR, ac := b.effectivePrice(u, p)
		amount = finalIRR
		desc = p.Name
		clientEmail := ""
		if customName != "" && p.Kind == "vpn_3xui" {
			clientEmail = b.fulfiller.GenerateClientEmail(b.botID, u.ID, 0, customName)
		}
		oid, err := b.store.CreateOrder(&db.Order{
			BotID:       b.botID,
			OrderCode:   randCode("ORD-"),
			UserID:      u.ID,
			ProductID:   p.ID,
			ProductName: p.Name,
			ProductKind: p.Kind,
			ServerID:    p.ServerID,
			AmountIRR:   finalIRR,
			AmountUSD:   p.PriceUSD,
			ClientEmail: clientEmail,
			Status:      "pending",
		})
		if err != nil {
			return
		}
		if ac != nil {
			_ = b.store.ConsumeCoupon(ac.CouponID, u.ID, oid)
			b.setCoupon(u.ID, nil)
		}
		orderID = oid
	}
	ref := randCode("PAY-")
	payID, err := b.store.CreatePayment(&db.Payment{
		BotID:     b.botID,
		RefCode:   ref,
		UserID:    u.ID,
		OrderID:   orderID,
		Method:    "card_to_card",
		AmountIRR: amount,
		Status:    "pending",
	})
	if err != nil {
		return
	}
	b.setState(u.ID, &tgState{Step: "card_receipt", PaymentID: payID, MenuMsgID: msgID})
	txt := fmt.Sprintf(
		"<b>▪ پرداخت کارت‌به‌کارت</b>\n────────────────────\n"+
			"▪ بابت: <b>%s</b>\n"+
			"▪ مبلغ دقیق: <b>%d تومان</b>\n"+
			"▪ شماره کارت:\n<code>%s</code>\n"+
			"▪ به نام: <b>%s</b> (%s)\n"+
			"▪ کد پیگیری سفارش: <code>%s</code>\n\n"+
			"پس از واریز، <b>تصویر رسید یا شماره پیگیری بانکی</b> را همین‌جا ارسال کنید:",
		esc(desc), amount, esc(st.CardNumber), esc(st.CardHolder), esc(st.CardBank), esc(ref),
	)
	b.render(token, u.ID, msgID, txt, [][]map[string]string{{btn("× انصراف", "mb:home")}})
}

func (b *Bot) startCryptoPayment(token string, u *db.User, msgID, pid, customAmountIRR int64, customName string, st db.Settings) {
	var orderID int64
	amountIRR := customAmountIRR
	amountUSD := "0"
	desc := "Wallet Top-up"
	if pid > 0 {
		p, err := b.store.GetProduct(pid)
		if err != nil || p.BotID != b.botID {
			return
		}
		finalIRR, ac := b.effectivePrice(u, p)
		amountIRR = finalIRR
		amountUSD = p.PriceUSD
		if ac != nil || amountUSD == "" || amountUSD == "0" {
			amountUSD = fmt.Sprintf("%.2f", float64(finalIRR)/float64(st.USDToIRRRate))
		}
		desc = p.Name
		clientEmail := ""
		if customName != "" && p.Kind == "vpn_3xui" {
			clientEmail = b.fulfiller.GenerateClientEmail(b.botID, u.ID, 0, customName)
		}
		oid, err := b.store.CreateOrder(&db.Order{
			BotID:       b.botID,
			OrderCode:   randCode("ORD-"),
			UserID:      u.ID,
			ProductID:   p.ID,
			ProductName: p.Name,
			ProductKind: p.Kind,
			ServerID:    p.ServerID,
			AmountIRR:   finalIRR,
			AmountUSD:   amountUSD,
			ClientEmail: clientEmail,
			Status:      "pending",
		})
		if err != nil {
			return
		}
		if ac != nil {
			_ = b.store.ConsumeCoupon(ac.CouponID, u.ID, oid)
			b.setCoupon(u.ID, nil)
		}
		orderID = oid
	} else {
		amountUSD = fmt.Sprintf("%.2f", float64(amountIRR)/float64(st.USDToIRRRate))
	}

	ref := randCode("CRY-")
	if st.NOWPaymentsAPIKey != "" {
		ipnURL := ""
		if strings.TrimSpace(st.PublicURL) != "" {
			ipnURL = strings.TrimRight(st.PublicURL, "/") + "/api/payments/nowpayments-ipn"
		}
		inv, err := payment.CreateNOWPaymentsInvoice(st.NOWPaymentsAPIKey, ref, amountUSD, st.CryptoPayCurrency, ipnURL, desc, b.activeProxy(st))
		if err == nil {
			_, _ = b.store.CreatePayment(&db.Payment{
				BotID:      b.botID,
				RefCode:    ref,
				UserID:     u.ID,
				OrderID:    orderID,
				Method:     "nowpayments",
				AmountIRR:  amountIRR,
				AmountUSD:  amountUSD,
				Status:     "pending",
				ExternalID: inv.ID,
				PayURL:     inv.InvoiceURL,
			})
			txt := fmt.Sprintf(
				"<b>◈ پرداخت ارزی خودکار (NOWPayments)</b>\n────────────────────\n▪ بابت: <b>%s</b>\n▪ مبلغ: <code>$%s</code>\n▪ کد پیگیری: <code>%s</code>\n\nروی دکمه زیر بزنید؛ پس از تایید شبکه، سرویس به صورت خودکار ارسال می‌شود:",
				esc(desc), esc(amountUSD), esc(ref),
			)
			kb := [][]map[string]string{
				{ubtn("▸ ورود به درگاه پرداخت ارزی", inv.InvoiceURL)},
				{btn("‹ منوی اصلی", "mb:home")},
			}
			b.render(token, u.ID, msgID, txt, kb)
			return
		}
	}

	if st.ManualCryptoEnabled && st.ManualCryptoWallet != "" {
		payID, _ := b.store.CreatePayment(&db.Payment{
			BotID:     b.botID,
			RefCode:   ref,
			UserID:    u.ID,
			OrderID:   orderID,
			Method:    "manual_crypto",
			AmountIRR: amountIRR,
			AmountUSD: amountUSD,
			Status:    "pending",
		})
		b.setState(u.ID, &tgState{Step: "card_receipt", PaymentID: payID, MenuMsgID: msgID})
		txt := fmt.Sprintf(
			"<b>◈ پرداخت ارزی مستقیم (%s)</b>\n────────────────────\n▪ بابت: <b>%s</b>\n▪ مبلغ: <code>$%s USDT</code>\n▪ آدرس ولت:\n<code>%s</code>\n▪ کد پیگیری: <code>%s</code>\n\nپس از انتقال، <b>هش تراکنش (TXID)</b> را ارسال کنید:",
			esc(st.ManualCryptoNetwork), esc(desc), esc(amountUSD), esc(st.ManualCryptoWallet), esc(ref),
		)
		b.render(token, u.ID, msgID, txt, [][]map[string]string{{btn("× انصراف", "mb:home")}})
		return
	}

	b.render(token, u.ID, msgID, "✕ درگاه پرداخت ارزی در حال حاضر تنظیم نشده است.", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
}

func (b *Bot) handleWizardInput(token string, u *db.User, userMsgID int64, active *tgState, text, caption string, hasPhoto bool, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	switch active.Step {
	case "gift_code":
		b.deleteMsg(token, u.ID, userMsgID)
		amt, newBal, gerr := b.store.RedeemGiftCard(b.botID, u.ID, text)
		if gerr != nil {
			b.render(token, u.ID, active.MenuMsgID, "✕ "+esc(gerr.Error())+"\n\nکد دیگری ارسال کنید یا بازگردید:", [][]map[string]string{{btn("‹ بازگشت به کیف پول", "mb:wallet")}})
			return
		}
		b.setState(u.ID, nil)
		b.render(token, u.ID, active.MenuMsgID, fmt.Sprintf("✓ <b>کارت هدیه با موفقیت اعمال شد!</b>\n────────────────────\n▪ مبلغ هدیه: <b>%d تومان</b>\n▪ موجودی فعلی کیف پول: <b>%d تومان</b>", amt, newBal), [][]map[string]string{
			{btnS("◆ رفتن به فروشگاه", "mb:shop", "primary", colOn)},
			{btn("‹ منوی اصلی", "mb:home")},
		})

	case "topup_amt":
		b.deleteMsg(token, u.ID, userMsgID)
		clean := strings.NewReplacer(",", "", "٬", "", " ", "").Replace(text)
		amt, err := strconv.ParseInt(clean, 10, 64)
		if err != nil || amt < 10000 {
			b.render(token, u.ID, active.MenuMsgID, "✕ مبلغ معتبر به تومان وارد کنید (حداقل ۱۰٬۰۰۰ تومان):", [][]map[string]string{{btn("× انصراف", "mb:wallet")}})
			return
		}
		b.setState(u.ID, nil)
		b.startCardPayment(token, u, active.MenuMsgID, 0, amt, "", st)

	case "custom_gb":
		b.deleteMsg(token, u.ID, userMsgID)
		gb, err := strconv.Atoi(strings.TrimSpace(text))
		if err != nil || gb < st.MinCustomGB || gb > st.MaxCustomGB {
			b.render(token, u.ID, active.MenuMsgID, fmt.Sprintf("✕ عددی بین <b>%d</b> تا <b>%d</b> گیگابایت ارسال کنید:", st.MinCustomGB, st.MaxCustomGB), [][]map[string]string{{btn("× انصراف", "mb:shop")}})
			return
		}
		if st.AllowCustomDuration {
			b.setState(u.ID, &tgState{Step: "custom_days", CustomGB: gb, MenuMsgID: active.MenuMsgID})
			b.render(token, u.ID, active.MenuMsgID, fmt.Sprintf(
				"<b>▸ ساخت سرویس دلخواه (۲/۲ — مدت اعتبار)</b>\n────────────────────\n▪ حجم انتخابی: <b>%d GB</b>\n▪ قیمت هر روز: <b>%d تومان</b>\n▪ بازه مجاز: <b>%d تا %d روز</b>\n\nتعداد روز مورد نظر را ارسال کنید:",
				gb, st.PricePerDayIRR, st.MinCustomDays, st.MaxCustomDays,
			), [][]map[string]string{{btn("× انصراف", "mb:shop")}})
			return
		}
		b.setState(u.ID, nil)
		b.showCustomPlanConfirm(token, u, active.MenuMsgID, gb, 30, st)

	case "custom_days":
		b.deleteMsg(token, u.ID, userMsgID)
		days, err := strconv.Atoi(strings.TrimSpace(text))
		if err != nil || days < st.MinCustomDays || days > st.MaxCustomDays {
			b.render(token, u.ID, active.MenuMsgID, fmt.Sprintf("✕ عددی بین <b>%d</b> تا <b>%d</b> روز ارسال کنید:", st.MinCustomDays, st.MaxCustomDays), [][]map[string]string{{btn("× انصراف", "mb:shop")}})
			return
		}
		b.setState(u.ID, nil)
		b.showCustomPlanConfirm(token, u, active.MenuMsgID, active.CustomGB, days, st)

	case "custom_name":
		b.deleteMsg(token, u.ID, userMsgID)
		nm := strings.TrimSpace(text)
		if len(nm) < 2 || len(nm) > 24 {
			b.render(token, u.ID, active.MenuMsgID, "✕ نام کانفیگ باید بین ۲ تا ۲۴ کاراکتر انگلیسی باشد:", [][]map[string]string{{btn("× انصراف", "mb:shop")}})
			return
		}
		b.setState(u.ID, nil)
		switch active.BuyMethod {
		case "custom_plan":
			b.finishCustomPlanBuy(token, u, active.MenuMsgID, active.CustomGB, active.CustomDays, nm, st)
		case "card":
			b.startCardPayment(token, u, active.MenuMsgID, active.ProductID, 0, nm, st)
		case "crypto":
			b.startCryptoPayment(token, u, active.MenuMsgID, active.ProductID, 0, nm, st)
		default:
			b.buyWithWallet(token, u, active.MenuMsgID, active.ProductID, nm)
		}

	case "add_vol":
		b.deleteMsg(token, u.ID, userMsgID)
		gb, err := strconv.Atoi(strings.TrimSpace(text))
		if err != nil || gb < 1 || gb > 500 {
			b.sendKB(token, u.ID, "✕ عدد معتبر بین ۱ تا ۵۰۰ گیگابایت ارسال کنید.", nil)
			return
		}
		b.setState(u.ID, nil)
		cost := b.applyGroupDiscount(u, int64(gb)*st.PricePerGBIRR)
		if _, derr := b.store.DeductUserBalanceAtomic(b.botID, u.ID, cost); derr != nil {
			b.sendKB(token, u.ID, fmt.Sprintf("✕ موجودی کافی نیست (هزینه %dGB: <b>%d تومان</b>).", gb, cost), [][]map[string]string{{btn("◈ شارژ کیف پول", "mb:wallet")}})
			return
		}
		if _, ferr := b.fulfiller.AddOrderVolume(active.OrderID, gb); ferr != nil {
			_, _ = b.store.AdjustUserBalance(b.botID, u.ID, cost)
			b.sendKB(token, u.ID, "✕ خطا در افزودن حجم (مبلغ برگشت داده شد): <code>"+esc(ferr.Error())+"</code>", nil)
			return
		}
		b.fulfiller.RewardReferrer(b.botID, u.ID, cost)
		b.sendKB(token, u.ID, fmt.Sprintf("✓ <b>%d گیگابایت</b> حجم اضافه با موفقیت روی سرویس شما اعمال شد.", gb), [][]map[string]string{{btn("▪ مشاهده سرویس", fmt.Sprintf("mb:ord:%d", active.OrderID))}})

	case "add_days":
		b.deleteMsg(token, u.ID, userMsgID)
		days, err := strconv.Atoi(strings.TrimSpace(text))
		if err != nil || days < 1 || days > 365 {
			b.sendKB(token, u.ID, "✕ عدد معتبر بین ۱ تا ۳۶۵ روز ارسال کنید.", nil)
			return
		}
		b.setState(u.ID, nil)
		cost := b.applyGroupDiscount(u, int64(days)*st.PricePerDayIRR)
		if _, derr := b.store.DeductUserBalanceAtomic(b.botID, u.ID, cost); derr != nil {
			b.sendKB(token, u.ID, fmt.Sprintf("✕ موجودی کافی نیست (هزینه %d روز: <b>%d تومان</b>).", days, cost), [][]map[string]string{{btn("◈ شارژ کیف پول", "mb:wallet")}})
			return
		}
		if _, ferr := b.fulfiller.AddOrderDays(active.OrderID, days); ferr != nil {
			_, _ = b.store.AdjustUserBalance(b.botID, u.ID, cost)
			b.sendKB(token, u.ID, "✕ خطا در افزودن زمان (مبلغ برگشت داده شد): <code>"+esc(ferr.Error())+"</code>", nil)
			return
		}
		b.fulfiller.RewardReferrer(b.botID, u.ID, cost)
		b.sendKB(token, u.ID, fmt.Sprintf("✓ <b>%d روز</b> زمان اضافه با موفقیت روی سرویس شما اعمال شد.", days), [][]map[string]string{{btn("▪ مشاهده سرویس", fmt.Sprintf("mb:ord:%d", active.OrderID))}})

	case "coupon_code":
		b.deleteMsg(token, u.ID, userMsgID)
		p, err := b.store.GetProduct(active.ProductID)
		if err != nil {
			b.setState(u.ID, nil)
			return
		}
		basePrice := b.applyGroupDiscount(u, p.PriceIRR)
		c, finalIRR, verr := b.store.ValidateCoupon(b.botID, text, u.ID, basePrice)
		if verr != nil {
			b.render(token, u.ID, active.MenuMsgID, "✕ "+esc(verr.Error())+"\n\nکد دیگری ارسال کنید یا بازگردید:", [][]map[string]string{
				{btn("‹ بازگشت به محصول", fmt.Sprintf("mb:prod:%d", p.ID))},
			})
			return
		}
		b.setState(u.ID, nil)
		b.setCoupon(u.ID, &activeCoupon{CouponID: c.ID, Code: c.Code, ProductID: p.ID, FinalIRR: finalIRR})
		b.showProductDetail(token, u, active.MenuMsgID, p.ID, st)

	case "ticket_msg":
		if strings.TrimSpace(text) == "" {
			return
		}
		b.setState(u.ID, nil)
		tid, err := b.store.CreateTicket(b.botID, u.ID, "تیکت تلگرام", text)
		if err != nil {
			b.render(token, u.ID, active.MenuMsgID, "✕ خطا در ثبت تیکت.", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
			return
		}
		b.render(token, u.ID, active.MenuMsgID, fmt.Sprintf("✓ <b>تیکت #%d ثبت شد</b>\nپشتیبانی به زودی پاسخ شما را در همین چت ارسال می‌کند.", tid), [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
		b.NotifySuperAdmins(fmt.Sprintf("≡ <b>تیکت پشتیبانی جدید #%d (Bot #%d)</b>\n▪ کاربر: <b>%s</b> (<code>%d</code>)\n▪ پیام:\n<pre>%s</pre>", tid, b.botID, esc(u.FullName), u.ID, esc(text)))

	case "card_receipt":
		note := text
		if hasPhoto {
			note = "[Photo Receipt] " + caption
		}
		if strings.TrimSpace(note) == "" {
			return
		}
		b.setState(u.ID, nil)
		_ = b.store.UpdatePaymentReceipt(active.PaymentID, note, "waiting")
		pay, _ := b.store.GetPayment(active.PaymentID)
		b.render(token, u.ID, active.MenuMsgID, fmt.Sprintf(
			"✓ <b>رسید شما ثبت شد و در صف بررسی است</b>\n▪ کد پیگیری: <code>%s</code>\nپس از تایید، سرویس/موجودی شما بلافاصله فعال خواهد شد.",
			esc(pay.RefCode),
		), [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})

		b.notifyPaymentAdmins(token, st, fmt.Sprintf(
			"◈ <b>رسید پرداخت جدید (Bot #%d)</b>\n────────────────────\n▪ کد: <code>%s</code>\n▪ کاربر: <b>%s</b> (<code>%d</code>)\n▪ مبلغ: <b>%d تومان</b> ($%s)\n▪ روش: <code>%s</code>\n▪ یادداشت/رسید: <code>%s</code>",
			b.botID, esc(pay.RefCode), esc(u.FullName), u.ID, pay.AmountIRR, esc(pay.AmountUSD), esc(pay.Method), esc(note),
		), [][]map[string]string{{
			btnS("✓ تایید و تحویل آنی", fmt.Sprintf("mb:adm:ok:%d", pay.ID), "success", colOn),
			btnS("× رد تراکنش", fmt.Sprintf("mb:adm:no:%d", pay.ID), "danger", colOn),
		}})
	}
}

func (b *Bot) showCustomPlanConfirm(token string, u *db.User, msgID int64, gb, days int, st db.Settings) {
	price := b.applyGroupDiscount(u, int64(gb)*st.PricePerGBIRR+int64(days)*st.PricePerDayIRR)
	txt := fmt.Sprintf(
		"<b>▸ تایید سرویس دلخواه</b>\n────────────────────\n▪ حجم: <b>%d GB</b>\n▪ مدت اعتبار: <b>%d روز</b>\n▪ مبلغ قابل پرداخت: <b>%d تومان</b>\n▪ موجودی کیف پول شما: <b>%d تومان</b>",
		gb, days, price, u.BalanceIRR,
	)
	kb := [][]map[string]string{
		{btnS("✓ پرداخت از کیف پول و ساخت آنی", fmt.Sprintf("mb:custom:pay:%d:%d", gb, days), "success", db.BoolVal(st.ColoredButtons, true))},
		{btn("◈ شارژ کیف پول", "mb:wallet"), btn("× انصراف", "mb:shop")},
	}
	b.render(token, u.ID, msgID, txt, kb)
}

func (b *Bot) showOrders(token string, uid, msgID int64) {
	ords, _ := b.store.ListOrders(b.botID, uid, 12)
	var kb [][]map[string]string
	for _, o := range ords {
		kb = append(kb, []map[string]string{btn(fmt.Sprintf("▪ %s · %s (%s)", o.OrderCode, o.ProductName, o.Status), fmt.Sprintf("mb:ord:%d", o.ID))})
	}
	kb = append(kb, []map[string]string{btn("‹ منوی اصلی", "mb:home")})
	txt := "<b>▪ سرویس‌ها و سفارش‌های من</b>\n────────────────────\nبرای مشاهده مصرف زنده، لینک اشتراک یا مدیریت سرویس روی سفارش بزنید:"
	if len(ords) == 0 {
		txt = "<b>▪ سرویس‌های من</b>\n────────────────────\nشما هنوز سفارشی ثبت نکرده‌اید."
	}
	b.render(token, uid, msgID, txt, kb)
}

func fmtBytesGB(b int64) string {
	if b <= 0 {
		return "0 MB"
	}
	gb := float64(b) / (1024 * 1024 * 1024)
	if gb < 1 {
		return fmt.Sprintf("%.0f MB", float64(b)/(1024*1024))
	}
	return fmt.Sprintf("%.2f GB", gb)
}

func usageBar(used, total int64) string {
	if total <= 0 {
		return "نامحدود"
	}
	pct := int((float64(used) / float64(total)) * 100)
	if pct > 100 {
		pct = 100
	}
	filled := pct / 10
	return fmt.Sprintf("%s%s %d%%", strings.Repeat("▓", filled), strings.Repeat("░", 10-filled), pct)
}

func (b *Bot) DeliverOrderCard(orderID int64) {
	st := b.settings()
	if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" {
		return
	}
	o, err := b.store.GetOrder(orderID)
	if err != nil || o.UserID == 0 {
		return
	}
	b.showOrderDetail(st.BotToken, o.UserID, 0, o.ID, true)
}

func (b *Bot) buildOrderCard(o *db.Order, refresh bool) (string, bool, [][]map[string]string) {
	st := b.settings()
	colOn := db.BoolVal(st.ColoredButtons, true)
	showQR, showDetails, showLink, showFlags := true, true, true, true
	var srv *db.Server3XUI
	if o.ServerID > 0 {
		if s, err := b.store.GetServer(o.ServerID, true); err == nil {
			srv = s
			showQR = s.ShowQR
			showDetails = s.ShowDetails
			showLink = s.ShowLink
			showFlags = s.ShowFlags
		}
	}

	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<b>◆ %s</b>\n────────────────────\n", esc(o.ProductName)))

	if showDetails {
		statusFa := o.Status
		switch o.Status {
		case "active":
			statusFa = "فعال ●"
		case "delivered":
			statusFa = "تحویل‌شده ✓"
		case "pending":
			statusFa = "در انتظار"
		case "failed":
			statusFa = "خطا ✕"
		}
		sb.WriteString(fmt.Sprintf("▪ کد سفارش: <code>%s</code>\n▪ وضعیت: <b>%s</b>\n", esc(o.OrderCode), esc(statusFa)))
		if o.ClientEmail != "" {
			sb.WriteString(fmt.Sprintf("▪ شناسه سرویس: <code>%s</code>\n", esc(o.ClientEmail)))
		}
		if srv != nil && srv.Name != "" {
			sb.WriteString(fmt.Sprintf("▪ سرور: <b>%s</b>\n", esc(srv.Name)))
		}
		if o.ExpiresAt > 0 {
			rem := time.Until(time.Unix(o.ExpiresAt, 0))
			if rem > 0 {
				sb.WriteString(fmt.Sprintf("▪ اعتبار باقی‌مانده: <b>%d روز و %d ساعت</b>\n", int(rem.Hours())/24, int(rem.Hours())%24))
			} else {
				sb.WriteString("▪ اعتبار: <b>منقضی شده</b>\n")
			}
		}
		if o.ProductKind == "vpn_3xui" && srv != nil && o.ClientEmail != "" {
			cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
			if tr, terr := cli.GetClientTraffic(o.ClientEmail); terr == nil {
				used := tr.Up + tr.Down
				totStr := "نامحدود"
				if tr.Total > 0 {
					totStr = fmtBytesGB(tr.Total)
				}
				sb.WriteString(fmt.Sprintf("▪ مصرف حجم: <code>%s / %s</code>\n▪ نمودار: <code>%s</code>\n",
					fmtBytesGB(used), totStr, usageBar(used, tr.Total)))
			}
		}
	}

	if showFlags && o.SubURL != "" {
		insp := xui.InspectSubscriptionFlags(o.SubURL, b.activeProxy(st), refresh)
		if len(insp.Flags) > 0 {
			sb.WriteString(fmt.Sprintf("▪ کشورها: %s", strings.Join(insp.Flags, " ")))
			if insp.ConfigCount > 0 {
				sb.WriteString(fmt.Sprintf(" (<b>%d</b> کانفیگ)", insp.ConfigCount))
			}
			sb.WriteString("\n")
		} else if insp.ConfigCount > 0 {
			sb.WriteString(fmt.Sprintf("▪ تعداد کانفیگ‌ها: <b>%d</b>\n", insp.ConfigCount))
		}
	}

	// Respect ConfigDeliveryMode (sub_only | configs_only | both)
	if showLink && o.SubURL != "" && st.ConfigDeliveryMode != "configs_only" {
		sb.WriteString(fmt.Sprintf("\n▪ لینک اشتراک (برای کپی لمس کنید):\n<code>%s</code>\n", esc(o.SubURL)))
	}
	if o.SubURL != "" && (st.ConfigDeliveryMode == "configs_only" || st.ConfigDeliveryMode == "both") {
		if lines := xui.FetchRawConfigLines(o.SubURL, b.activeProxy(st)); len(lines) > 0 {
			sb.WriteString("\n▪ کانفیگ تکی اول:\n<code>" + esc(lines[0]) + "</code>\n")
		}
	}

	if o.DeliveredData != "" && o.SubURL == "" {
		sb.WriteString(fmt.Sprintf("\n<pre>%s</pre>", esc(o.DeliveredData)))
	}

	var kb [][]map[string]string
	if o.ProductKind == "vpn_3xui" {
		row1 := []map[string]string{btn("↻ بروزرسانی مصرف", fmt.Sprintf("mb:ordref:%d", o.ID))}
		if o.ProductID > 0 && db.BoolVal(st.ClientCanRenew, true) {
			row1 = append(row1, btnS("▸ تمدید سریع", fmt.Sprintf("mb:renew:%d", o.ID), "success", colOn))
		}
		kb = append(kb, row1)

		var row2 []map[string]string
		if db.BoolVal(st.ClientCanAddVolume, true) {
			row2 = append(row2, btn("+ حجم اضافه", fmt.Sprintf("mb:addvol:%d", o.ID)))
		}
		if db.BoolVal(st.ClientCanAddTime, true) {
			row2 = append(row2, btn("+ زمان اضافه", fmt.Sprintf("mb:adddays:%d", o.ID)))
		}
		if len(row2) > 0 {
			kb = append(kb, row2)
		}

		var row3 []map[string]string
		if db.BoolVal(st.ClientCanViewConfigs, true) && o.SubURL != "" {
			row3 = append(row3, btn("▫ کانفیگ‌های تکی", fmt.Sprintf("mb:cfgs:%d", o.ID)))
		}
		if db.BoolVal(st.ClientCanRevokeSub, true) {
			row3 = append(row3, btnS("↻ تغییر لینک", fmt.Sprintf("mb:revoke:%d", o.ID), "danger", colOn))
		}
		if db.BoolVal(st.ClientCanResetTraffic, false) {
			row3 = append(row3, btn("↻ ریست حجم", fmt.Sprintf("mb:resettr:%d", o.ID)))
		}
		if len(row3) > 0 {
			kb = append(kb, row3)
		}
	}
	kb = append(kb, []map[string]string{btn("‹ لیست سفارش‌ها", "mb:orders"), btn("‹ منوی اصلی", "mb:home")})
	return sb.String(), showQR && o.SubURL != "", kb
}

func (b *Bot) showOrderDetail(token string, uid, msgID, oid int64, refresh bool) {
	o, err := b.store.GetOrder(oid)
	if err != nil || o.UserID != uid {
		b.showOrders(token, uid, msgID)
		return
	}
	st := b.settings()
	txt, wantQR, kb := b.buildOrderCard(o, refresh)

	if wantQR {
		if refresh && msgID > 0 && len([]rune(txt)) <= 1000 {
			if b.editCaptionKB(token, uid, msgID, txt, kb) {
				return
			}
		}
		bgPath := ""
		if st.QRBgEnabled {
			bgPath = b.qrBgPath()
		}
		pngBytes, qerr := qrgen.GeneratePNG(o.SubURL, qrgen.Options{
			BgPath:   bgPath,
			Position: st.QRPosition,
			SizePct:  st.QRSizePct,
			Padding:  st.QRPadding,
		})
		if qerr == nil && len(pngBytes) > 0 {
			if msgID > 0 {
				b.deleteMsg(token, uid, msgID)
			}
			if st.MenuMode == "reply" {
				replyKB, _ := b.splitInlineToReply(uid, kb)
				if len([]rune(txt)) <= 1000 {
					rm := b.buildReplyMarkup(replyKB, st.InputPlaceholder)
					if _, serr := b.sendPhotoMarkup(token, uid, "qrcode.png", pngBytes, txt, rm); serr == nil {
						return
					}
					if plain, had := stripKBStyles(replyKB); had {
						if _, serr := b.sendPhotoMarkup(token, uid, "qrcode.png", pngBytes, txt, b.buildReplyMarkup(plain, st.InputPlaceholder)); serr == nil {
							return
						}
					}
				} else {
					_, _ = b.sendPhotoMarkup(token, uid, "qrcode.png", pngBytes, "<b>◆ QR Code اشتراک</b>", nil)
					b.sendReplyKB(token, uid, txt, replyKB, st.InputPlaceholder)
					return
				}
			} else if len([]rune(txt)) <= 1000 {
				if _, serr := b.sendPhotoKB(token, uid, "qrcode.png", pngBytes, txt, kb); serr == nil {
					return
				}
			} else {
				_, _ = b.sendPhotoKB(token, uid, "qrcode.png", pngBytes, "<b>◆ QR Code اشتراک</b>", nil)
				b.sendKB(token, uid, txt, kb)
				return
			}
		}
	}
	b.render(token, uid, msgID, txt, kb)
}

func (b *Bot) renewOrderWithWallet(token string, u *db.User, msgID, oid int64) {
	o, err := b.store.GetOrder(oid)
	if err != nil || o.UserID != u.ID || o.ProductID <= 0 {
		return
	}
	p, err := b.store.GetProduct(o.ProductID)
	if err != nil {
		b.render(token, u.ID, msgID, "✕ پلن اصلی این سرویس یافت نشد.", [][]map[string]string{{btn("‹ بازگشت", fmt.Sprintf("mb:ord:%d", oid))}})
		return
	}
	price := b.applyGroupDiscount(u, p.PriceIRR)
	if _, err := b.store.DeductUserBalanceAtomic(b.botID, u.ID, price); err != nil {
		b.render(token, u.ID, msgID, fmt.Sprintf("✕ موجودی کیف پول کافی نیست (هزینه تمدید: <b>%d تومان</b>).", price), [][]map[string]string{
			{btn("◈ شارژ کیف پول", "mb:wallet")},
			{btn("‹ بازگشت", fmt.Sprintf("mb:ord:%d", oid))},
		})
		return
	}
	b.render(token, u.ID, msgID, "▸ در حال تمدید و ریست حجم روی سرور 3X-UI...", nil)
	if _, rerr := b.fulfiller.RenewOrder(oid); rerr != nil {
		_, _ = b.store.AdjustUserBalance(b.botID, u.ID, price)
		b.render(token, u.ID, msgID, "✕ خطا در تمدید (مبلغ برگشت داده شد):\n<code>"+esc(rerr.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", fmt.Sprintf("mb:ord:%d", oid))}})
		return
	}
	b.fulfiller.RewardReferrer(b.botID, u.ID, price)
	b.showOrderDetail(token, u.ID, msgID, oid, true)
}

func (b *Bot) showWallet(token string, u *db.User, msgID int64, st db.Settings) {
	var kb [][]map[string]string
	if st.CardEnabled && st.CardNumber != "" {
		kb = append(kb, []map[string]string{btnS("▪ شارژ با کارت‌به‌کارت", "mb:topup:card", "success", db.BoolVal(st.ColoredButtons, true))})
	}
	kb = append(kb, []map[string]string{btnS("◈ شارژ با کارت هدیه", "mb:gift:redeem", "primary", db.BoolVal(st.ColoredButtons, true))})
	kb = append(kb, []map[string]string{btn("‹ منوی اصلی", "mb:home")})
	grpLine := ""
	if u.GroupName != "" {
		grpLine = fmt.Sprintf("\n▪ گروه کاربری: <b>%s</b>", esc(u.GroupName))
	}
	b.render(token, u.ID, msgID, fmt.Sprintf(
		"<b>◈ کیف پول من</b>\n────────────────────\n▪ موجودی فعلی: <b>%d تومان</b>\n▪ شناسه کاربری: <code>%d</code>%s",
		u.BalanceIRR, u.ID, grpLine,
	), kb)
}
