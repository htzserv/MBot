package bot

import (
	"bytes"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf16"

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
	admTargets  map[int64]*adminClientTarget
	admWiz      map[int64]*adminWizard
	admClients   map[int64][]*adminClientTarget
	custView       map[int64]bool
	pendingBinds   map[int64]string
	pendingRef     map[int64]int64
	replyKBCleared map[int64]bool
	actionRL       map[string][]time.Time
	updSem         chan struct{}
}

func New(botID int64, store *db.Store, fulfiller *fulfill.Service) *Bot {
	if botID <= 0 {
		botID = 1
	}
	return &Bot{
		botID:          botID,
		store:          store,
		fulfiller:      fulfiller,
		stopCh:         make(chan struct{}),
		reloadCh:       make(chan struct{}, 2),
		states:         map[int64]*tgState{},
		coupons:        map[int64]*activeCoupon{},
		replyMap:       map[int64]map[string]string{},
		admTargets:     map[int64]*adminClientTarget{},
		admWiz:         map[int64]*adminWizard{},
		admClients:     map[int64][]*adminClientTarget{},
		custView:       map[int64]bool{},
		pendingBinds:   map[int64]string{},
		pendingRef:     map[int64]int64{},
		replyKBCleared: map[int64]bool{},
		actionRL:       map[string][]time.Time{},
		updSem:         make(chan struct{}, 64),
	}
}

func (b *Bot) allowBotAction(id int64, bucket string, max int, window time.Duration) bool {
	if max <= 0 || window <= 0 {
		return true
	}
	key := fmt.Sprintf("%s:%d", bucket, id)
	now := time.Now()
	cut := now.Add(-window)
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.actionRL == nil {
		b.actionRL = map[string][]time.Time{}
	}
	if len(b.actionRL) > 4096 {
		for k, ts := range b.actionRL {
			if len(ts) == 0 || now.Sub(ts[len(ts)-1]) > 30*time.Minute {
				delete(b.actionRL, k)
			}
		}
	}
	prev := b.actionRL[key]
	kept := prev[:0]
	for _, t := range prev {
		if t.After(cut) {
			kept = append(kept, t)
		}
	}
	if len(kept) >= max {
		b.actionRL[key] = kept
		return false
	}
	b.actionRL[key] = append(kept, now)
	return true
}

func (b *Bot) cleanupInMemoryMaps() {
	now := time.Now()
	b.mu.Lock()
	defer b.mu.Unlock()
	for uid, st := range b.states {
		if st == nil || now.Sub(st.Created) > 30*time.Minute {
			delete(b.states, uid)
		}
	}
	for uid, c := range b.coupons {
		if c == nil || now.After(c.Expires) {
			delete(b.coupons, uid)
		}
	}
	for k, ts := range b.actionRL {
		if len(ts) == 0 || now.Sub(ts[len(ts)-1]) > 30*time.Minute {
			delete(b.actionRL, k)
		}
	}
	if len(b.replyMap) > 5000 {
		b.replyMap = map[int64]map[string]string{}
	}
	if len(b.replyKBCleared) > 5000 {
		b.replyKBCleared = map[int64]bool{}
	}
	if len(b.admClients) > 200 {
		b.admClients = map[int64][]*adminClientTarget{}
	}
	if len(b.pendingBinds) > 2000 {
		b.pendingBinds = map[int64]string{}
	}
	if len(b.pendingRef) > 4000 {
		b.pendingRef = map[int64]int64{}
	}
}

func (b *Bot) setPendingRef(uid, refID int64) {
	if uid <= 0 || refID <= 0 || uid == refID {
		return
	}
	b.mu.Lock()
	if b.pendingRef == nil {
		b.pendingRef = map[int64]int64{}
	}
	b.pendingRef[uid] = refID
	b.mu.Unlock()
}

func (b *Bot) popPendingRef(uid int64) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.pendingRef == nil {
		return 0
	}
	refID := b.pendingRef[uid]
	delete(b.pendingRef, uid)
	return refID
}

func (b *Bot) applyPendingReferral(u *db.User, st db.Settings) {
	if u == nil {
		return
	}
	refID := b.popPendingRef(u.ID)
	if refID <= 0 || refID == u.ID {
		return
	}
	if linked, _ := b.store.SetUserReferrerIfEmpty(b.botID, u.ID, refID); linked && st.ReferralEnabled {
		if st.ReferralBonusIRR > 0 {
			_, _ = b.store.CreditReferralCommission(b.botID, refID, st.ReferralBonusIRR)
			b.SendMessage(refID, b.bt(st, nil, "ref_bonus_received", "{bonus}", strconv.FormatInt(st.ReferralBonusIRR, 10)))
			b.LogOpsTopic("referrals", fmt.Sprintf(
				"🎁 <b>پاداش عضویت زیرمجموعه جدید</b>\n────────────────────\n▪ معرف: <code>%d</code>\n▪ کاربر جدید: <b>%s</b> (<code>%d</code>)\n▪ پاداش: <b>+%d تومان</b>",
				refID, esc(u.FullName), u.ID, st.ReferralBonusIRR,
			))
		} else {
			b.SendMessage(refID, b.bt(st, nil, "ref_joined_notice"))
			b.LogOpsTopic("referrals", fmt.Sprintf(
				"🎁 <b>زیرمجموعه جدید ثبت شد</b>\n────────────────────\n▪ معرف: <code>%d</code>\n▪ کاربر جدید: <b>%s</b> (<code>%d</code>)",
				refID, esc(u.FullName), u.ID,
			))
		}
	}
}

func (b *Bot) signQuickAppURL(st db.Settings, app, sub, name string) string {
	base := strings.TrimRight(strings.TrimSpace(st.PublicURL), "/")
	if base == "" {
		if dom := strings.TrimSpace(b.store.GetSettingRaw("ssl_domain")); dom != "" {
			port := strings.TrimSpace(b.store.GetSettingRaw("listen_port"))
			if port == "" || port == "443" {
				base = "https://" + dom
			} else {
				base = "https://" + dom + ":" + port
			}
		}
	}
	low := strings.ToLower(base)
	if !strings.HasPrefix(low, "https://") && !strings.HasPrefix(low, "http://") {
		return ""
	}
	mac := hmac.New(sha256.New, b.store.SignKey())
	mac.Write([]byte("quickapp:" + app + "|" + sub + "|" + name))
	sig := hex.EncodeToString(mac.Sum(nil))[:24]
	q := url.Values{}
	q.Set("app", app)
	q.Set("sub", sub)
	q.Set("name", name)
	q.Set("sig", sig)
	return base + "/open?" + q.Encode()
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
			if wa := cell["web_app_url"]; wa != "" {
				// Telegram Bot API only sends signed initData for InlineKeyboardButton web_app
				// (ReplyKeyboardMarkup web_app buttons ALWAYS send empty initData!).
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
			if ce := cell["icon_custom_emoji_id"]; ce != "" {
				rBtn["icon_custom_emoji_id"] = ce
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

func isInlineMenuMode(st db.Settings) bool {
	m := strings.ToLower(strings.TrimSpace(st.MenuMode))
	return m == "" || m == "inline"
}

func (b *Bot) resetReplyKBCleared() {
	b.mu.Lock()
	b.replyKBCleared = map[int64]bool{}
	b.mu.Unlock()
}

func (b *Bot) markReplyKBActive(chatID int64) {
	b.mu.Lock()
	if b.replyKBCleared != nil {
		delete(b.replyKBCleared, chatID)
	}
	b.mu.Unlock()
}

func (b *Bot) isReplyKBCleared(chatID int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.replyKBCleared[chatID]
}

// removeReplyKeyboard sends a silent remove_keyboard payload and deletes the helper message
// so any previously pinned bottom ReplyKeyboard disappears immediately in inline mode.
func (b *Bot) removeReplyKeyboard(token string, chatID int64, force bool) {
	if chatID <= 0 || strings.TrimSpace(token) == "" {
		return
	}
	if !force && b.isReplyKBCleared(chatID) {
		return
	}
	b.setReplyMap(chatID, nil)
	res, _, err := b.tgAPI(token, "sendMessage", map[string]any{
		"chat_id":              chatID,
		"text":                 "⏳",
		"disable_notification": true,
		"reply_markup":         map[string]any{"remove_keyboard": true},
	}, 10*time.Second)
	if err != nil {
		return
	}
	if rm, ok := res["result"].(map[string]any); ok {
		if mid, ok := rm["message_id"].(float64); ok && mid > 0 {
			b.deleteMsg(token, chatID, int64(mid))
		}
	}
	b.mu.Lock()
	if b.replyKBCleared == nil {
		b.replyKBCleared = map[int64]bool{}
	}
	b.replyKBCleared[chatID] = true
	b.mu.Unlock()
}

func (b *Bot) ensureInlineNoReplyKB(token string, chatID int64, st db.Settings, force bool) {
	if !isInlineMenuMode(st) {
		return
	}
	b.removeReplyKeyboard(token, chatID, force)
}

func (b *Bot) Reload() {
	b.mu.Lock()
	b.connected = false
	b.lastError = ""
	b.replyKBCleared = map[int64]bool{}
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
		return nil, viaPx, fmt.Errorf("%s", netutil.RedactSecrets(err, token))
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
	return b.sendDocumentTo(token, chatID, 0, filename, data, caption)
}

func (b *Bot) sendDocumentTo(token string, chatID, threadID int64, filename string, data []byte, caption string) error {
	var body bytes.Buffer
	mw := multipart.NewWriter(&body)
	_ = mw.WriteField("chat_id", strconv.FormatInt(chatID, 10))
	if threadID > 0 {
		_ = mw.WriteField("message_thread_id", strconv.FormatInt(threadID, 10))
	}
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
		return fmt.Errorf("%s", netutil.RedactSecrets(err, token))
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := hc.Do(req)
	if err != nil {
		return fmt.Errorf("%s", netutil.RedactSecrets(err, token))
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
	zipBytes, sum, err := b.store.BuildFullBackupZipOpts(version.Current, version.Commit, true)
	if err != nil {
		return err
	}
	compactFallback := false
	// Telegram Bot API hard upload ceiling is 50 MB; drop redundant per-bot JSON exports if needed
	// while keeping the complete WAL-safe mbot.db, .secret.key, SSL certs, assets & MLV2 state intact.
	if len(zipBytes) > 48<<20 {
		if cBytes, cSum, cErr := b.store.BuildFullBackupZipOpts(version.Current, version.Commit, false); cErr == nil && len(cBytes) > 0 {
			zipBytes, sum = cBytes, cSum
			compactFallback = true
		}
	}
	if len(zipBytes) > 49<<20 {
		return fmt.Errorf("حجم فایل بکاپ (%.1f MB) از سقف ۵۰ مگابایت تلگرام بیشتر است؛ لطفاً از پنل وب یا دستور mbot backup دانلود کنید", float64(len(zipBytes))/(1<<20))
	}

	type bakTarget struct {
		chatID   int64
		threadID int64
	}
	var targets []bakTarget
	if tid := b.TopicID(st, "backup_panel"); st.OpsGroupChatID != 0 && tid > 0 {
		targets = append(targets, bakTarget{chatID: st.OpsGroupChatID, threadID: tid})
	}
	if st.BackupChatID != 0 && st.BackupChatID != st.OpsGroupChatID {
		targets = append(targets, bakTarget{chatID: st.BackupChatID, threadID: 0})
	} else if len(targets) == 0 {
		for _, id := range b.superAdminIDs(st) {
			targets = append(targets, bakTarget{chatID: id, threadID: 0})
		}
	}
	if len(targets) == 0 {
		return fmt.Errorf("no backup chat ID or superadmin configured")
	}
	fname := fmt.Sprintf("mbot-panel-backup-%s.zip", time.Now().Format("20060102-1504"))
	sslLbl := "ندارد"
	if sum.HasTLSCert && sum.HasTLSKey {
		sslLbl = "✓ tls.crt + tls.key"
		if sum.CertFiles > 0 || sum.LetsEncryptFiles > 0 {
			sslLbl += fmt.Sprintf(" (+%d certs)", sum.CertFiles+sum.LetsEncryptFiles)
		}
	}
	keyLbl := "✕"
	if sum.HasSecretKey {
		keyLbl = "✓ .secret.key"
	}
	compactNote := ""
	if compactFallback {
		compactNote = "\n<i>ℹ️ حالت فشرده تلگرام: برای رعایت سقف ۵۰MB، خروجی JSON تکراری حذف شد اما دیتابیس کامل mbot.db، کلید، SSL و تمام فایل‌ها کامل هستند.</i>"
	}
	capText := fmt.Sprintf(
		"<b>🖥 MBot v%s — بکاپ کامل پنل و سیستم (%s)</b>\n"+
			"────────────────────\n"+
			"▪ کلید رمزنگاری: <b>%s</b> | SSL: <b>%s</b>\n"+
			"▪ ربات‌ها: <b>%d</b> | سرورها/پنل‌ها: <b>%d</b> | آموزش‌ها: <b>%d</b>\n"+
			"▪ کاربران: <b>%d</b> | سفارش‌ها: <b>%d</b> | فایل‌ها: <b>%d</b>\n"+
			"<i>شامل mbot.db، کلید، گواهی SSL/certs، توکن‌ها، یوزر/پس پنل‌ها و تصاویر. محرمانه نگهداری کنید.</i>%s",
		version.Current, esc(reason), keyLbl, esc(sslLbl),
		sum.BotsCount, sum.ServersCount, sum.TutorialsCount,
		sum.UsersCount, sum.OrdersCount, len(sum.Files), compactNote,
	)

	var lastErr error
	sent := 0
	for _, tgt := range targets {
		if err := b.sendDocumentTo(st.BotToken, tgt.chatID, tgt.threadID, fname, zipBytes, capText); err != nil {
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

// SendBotJSONBackup sends a complete per-bot ZIP archive (decrypted JSON + welcome banner & QR bg)
// to this bot's Telegram backup topic/chat.
func (b *Bot) SendBotJSONBackup(reason string) error {
	st := b.settings()
	if strings.TrimSpace(st.BotToken) == "" {
		return fmt.Errorf("توکن این ربات تنظیم نشده است")
	}
	zipBytes, err := b.store.BuildBotBackupZip(b.botID)
	if err != nil {
		return err
	}
	if len(zipBytes) > 49<<20 {
		return fmt.Errorf("حجم بکاپ اختصاصی ربات (%.1f MB) از سقف ۵۰ مگابایت تلگرام بیشتر است", float64(len(zipBytes))/(1<<20))
	}

	type jbakTarget struct {
		chatID   int64
		threadID int64
	}
	var targets []jbakTarget
	if tid := b.TopicID(st, "backup_bot"); st.OpsGroupChatID != 0 && tid > 0 {
		targets = append(targets, jbakTarget{chatID: st.OpsGroupChatID, threadID: tid})
	}
	if st.BackupChatID != 0 && st.BackupChatID != st.OpsGroupChatID {
		targets = append(targets, jbakTarget{chatID: st.BackupChatID, threadID: 0})
	} else if len(targets) == 0 {
		for _, id := range b.superAdminIDs(st) {
			targets = append(targets, jbakTarget{chatID: id, threadID: 0})
		}
	}
	if len(targets) == 0 {
		return fmt.Errorf("چت‌آیدی بکاپ یا ادمین تلگرام برای این ربات تنظیم نشده است")
	}
	fname := fmt.Sprintf("mbot-bot%d-backup-%s.zip", b.botID, time.Now().Format("20060102-1504"))
	ds := b.store.GetDashboardStats(b.botID)
	capText := fmt.Sprintf("<b>🤖 MBot v%s — بکاپ اختصاصی ربات #%d (%s)</b>\n────────────────────\n▪ کاربران: <b>%d</b> | سفارش فعال: <b>%d</b> | سرورها: <b>%d</b>\n<i>شامل تنظیمات، توکن‌ها، پنل‌ها/یوزرپس‌ها، آموزش‌ها، گزارش ادمین‌ها و تصاویر همین ربات.</i>",
		version.Current, b.botID, esc(reason), ds.UsersTotal, ds.OrdersActive, ds.ServersTotal)

	var lastErr error
	sent := 0
	for _, tgt := range targets {
		if err := b.sendDocumentTo(st.BotToken, tgt.chatID, tgt.threadID, fname, zipBytes, capText); err != nil {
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
		rm = map[string]any{"inline_keyboard": marshalKeyboard(kb)}
	}
	mid, err := b.sendPhotoMarkup(token, chatID, filename, pngBytes, caption, rm)
	if err != nil {
		if len(kb) > 0 {
			if noEmo, hadEmo := stripCustomEmojisOnly(kb); hadEmo {
				log.Printf("[bot#%d] sendPhoto custom_emoji rejected (chat=%d): %v — retrying without icon_custom_emoji_id", b.botID, chatID, err)
				mid, err = b.sendPhotoMarkup(token, chatID, filename, pngBytes, caption, map[string]any{"inline_keyboard": marshalKeyboard(noEmo)})
			}
			if err != nil {
				if plain, had := stripKBStyles(kb); had {
					log.Printf("[bot#%d] sendPhoto style/emoji rejected (chat=%d): %v — retrying plain keyboard", b.botID, chatID, err)
					mid, err = b.sendPhotoMarkup(token, chatID, filename, pngBytes, caption, map[string]any{"inline_keyboard": marshalKeyboard(plain)})
				}
			}
		}
		if err != nil {
			if plainCap, hadTag := stripTGEmojiTags(caption); hadTag {
				log.Printf("[bot#%d] sendPhoto tg-emoji rejected (chat=%d): %v — retrying fallback caption", b.botID, chatID, err)
				mid, err = b.sendPhotoMarkup(token, chatID, filename, pngBytes, plainCap, rm)
				if err != nil && len(kb) > 0 {
					if plain, had := stripKBStyles(kb); had {
						mid, err = b.sendPhotoMarkup(token, chatID, filename, pngBytes, plainCap, map[string]any{"inline_keyboard": marshalKeyboard(plain)})
					}
				}
			}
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
		p["reply_markup"] = map[string]any{"inline_keyboard": marshalKeyboard(kb)}
	}
	_, _, err := b.tgAPI(token, "editMessageCaption", p, 15*time.Second)
	if err != nil {
		if len(kb) > 0 {
			if noEmo, hadEmo := stripCustomEmojisOnly(kb); hadEmo {
				log.Printf("[bot#%d] editMessageCaption custom_emoji rejected (chat=%d): %v — retrying without icon_custom_emoji_id", b.botID, chatID, err)
				p["reply_markup"] = map[string]any{"inline_keyboard": marshalKeyboard(noEmo)}
				_, _, err = b.tgAPI(token, "editMessageCaption", p, 15*time.Second)
			}
			if err != nil {
				if plain, had := stripKBStyles(kb); had {
					log.Printf("[bot#%d] editMessageCaption style/emoji rejected (chat=%d): %v — retrying plain keyboard", b.botID, chatID, err)
					p["reply_markup"] = map[string]any{"inline_keyboard": marshalKeyboard(plain)}
					_, _, err = b.tgAPI(token, "editMessageCaption", p, 15*time.Second)
				}
			}
		}
		if err != nil {
			if plainCap, hadTag := stripTGEmojiTags(caption); hadTag {
				p["caption"] = plainCap
				_, _, err = b.tgAPI(token, "editMessageCaption", p, 15*time.Second)
			}
		}
	}
	return err == nil || strings.Contains(strings.ToLower(err.Error()), "message is not modified")
}

func (b *Bot) SendMessage(chatID int64, html string) {
	st := b.settings()
	if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" || chatID == 0 {
		return
	}
	_, _, err := b.tgAPI(st.BotToken, "sendMessage", map[string]any{
		"chat_id":                  chatID,
		"text":                     html,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}, 15*time.Second)
	if err != nil {
		if plainHTML, hadTag := stripTGEmojiTags(html); hadTag {
			_, _, _ = b.tgAPI(st.BotToken, "sendMessage", map[string]any{
				"chat_id":                  chatID,
				"text":                     plainHTML,
				"parse_mode":               "HTML",
				"disable_web_page_preview": true,
			}, 15*time.Second)
		}
	}
}

func (b *Bot) SendGiftCardPhoto(chatID int64, filename string, imgBytes []byte, caption, giftCode string) error {
	st := b.settings()
	if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" {
		return fmt.Errorf("ربات فعال نیست یا توکن تنظیم نشده")
	}
	if chatID == 0 {
		ids := b.superAdminIDs(st)
		if len(ids) > 0 {
			chatID = ids[0]
		}
	}
	if chatID == 0 {
		return fmt.Errorf("چت آیدی مقصد مشخص نیست")
	}
	b.mu.Lock()
	uname := strings.TrimSpace(b.botUsername)
	b.mu.Unlock()
	if uname == "" {
		if bi, err := b.store.GetBot(b.botID, false); err == nil && bi != nil {
			uname = strings.TrimSpace(bi.BotUsername)
		}
	}
	uname = strings.TrimPrefix(uname, "@")
	var kb [][]map[string]string
	if c := strings.TrimSpace(giftCode); c != "" {
		colOn := db.BoolVal(st.ColoredButtons, true)
		if uname != "" {
			// URL button survives Telegram message forwarding (callback_data buttons are stripped by Telegram on forward)
			deepURL := fmt.Sprintf("https://t.me/%s?start=gift_%s", uname, c)
			kb = append(kb, []map[string]string{
				ubtnS("🎁 فعال‌سازی کد هدیه", deepURL, "success", colOn),
			})
		} else {
			kb = append(kb, []map[string]string{
				btnS("🎁 فعال‌سازی کد هدیه", "mb:gift:quick:"+c, "success", colOn),
			})
		}
	}
	_, err := b.sendPhotoKB(st.BotToken, chatID, filename, imgBytes, caption, kb)
	return err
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
	case "primary":
		return "primary"
	case "success":
		return "success"
	case "danger":
		return "danger"
	default:
		return ""
	}
}

func extColorPrefix(color string) string {
	switch strings.ToLower(strings.TrimSpace(color)) {
	case "purple":
		return "🟣 "
	case "amber":
		return "🟠 "
	case "yellow":
		return "🟡 "
	case "cyan":
		return "💠 "
	case "pink":
		return "🌸 "
	case "dark":
		return "⚫ "
	default:
		return ""
	}
}

func (b *Bot) sendChatAction(token string, chatID int64, action string) {
	st := b.settings()
	if !db.BoolVal(st.TypingAnim, true) || chatID == 0 {
		return
	}
	_, _, _ = b.tgAPI(token, "sendChatAction", map[string]any{
		"chat_id": chatID,
		"action":  action,
	}, 5*time.Second)
}

var tgEmojiTagRe = regexp.MustCompile(`(?is)<tg-emoji\b[^>]*>(.*?)</tg-emoji>`)

func stripTGEmojiTags(html string) (string, bool) {
	if !strings.Contains(strings.ToLower(html), "<tg-emoji") {
		return html, false
	}
	out := tgEmojiTagRe.ReplaceAllString(html, "$1")
	return out, out != html
}

func formatIconHTML(rawIcon, customEmojiID, fallback string) string {
	ic := strings.TrimSpace(rawIcon)
	if strings.Contains(strings.ToLower(ic), "<tg-emoji") {
		return ic
	}
	if ic == "" {
		ic = fallback
	}
	if ce := strings.TrimSpace(customEmojiID); ce != "" {
		return fmt.Sprintf(`<tg-emoji emoji-id="%s">%s</tg-emoji>`, esc(ce), esc(ic))
	}
	return esc(ic)
}

func (b *Bot) formatCard(st db.Settings, title string, lines []string) string {
	hicHTML := formatIconHTML(st.MsgHeaderIcon, st.MsgHeaderCustomEmojiID, "◆")
	bulHTML := formatIconHTML(st.MsgBullet, st.MsgBulletCustomEmojiID, "▪")
	var bodyLines []string
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		if strings.HasPrefix(ln, "▪ ") {
			ln = bulHTML + " " + strings.TrimPrefix(ln, "▪ ")
		}
		bodyLines = append(bodyLines, ln)
	}
	body := strings.Join(bodyLines, "\n")

	switch st.MsgFrameStyle {
	case "double":
		return fmt.Sprintf("<b>%s %s</b>\n════════════════════\n%s", hicHTML, title, body)
	case "dotted":
		return fmt.Sprintf("<b>%s %s</b>\n· · · · · · · · · · · ·\n%s", hicHTML, title, body)
	case "boxed":
		var boxed []string
		for _, ln := range bodyLines {
			boxed = append(boxed, "│ "+ln)
		}
		return fmt.Sprintf("╭─ <b>%s %s</b>\n%s\n╰──────────────────", hicHTML, title, strings.Join(boxed, "\n"))
	case "blockquote":
		return fmt.Sprintf("<b>%s %s</b>\n<blockquote>%s</blockquote>", hicHTML, title, body)
	case "expandable":
		return fmt.Sprintf("<b>%s %s</b>\n<blockquote expandable>%s</blockquote>", hicHTML, title, body)
	default:
		return fmt.Sprintf("<b>%s %s</b>\n────────────────────\n%s", hicHTML, title, body)
	}
}

func stripCustomEmojisOnly(kb [][]map[string]string) ([][]map[string]string, bool) {
	hadEmo := false
	out := make([][]map[string]string, len(kb))
	for i, row := range kb {
		nr := make([]map[string]string, len(row))
		for j, m := range row {
			cm := make(map[string]string, len(m))
			for k, v := range m {
				if k == "icon_custom_emoji_id" {
					hadEmo = true
					continue
				}
				cm[k] = v
			}
			nr[j] = cm
		}
		out[i] = nr
	}
	return out, hadEmo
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

// extractCustomEmojiIDs collects unique custom_emoji_id strings from Telegram message entities/caption_entities.
func extractCustomEmojiIDs(msg map[string]any) []string {
	if msg == nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	scan := func(key string) {
		arr, ok := msg[key].([]any)
		if !ok {
			return
		}
		for _, raw := range arr {
			em, ok := raw.(map[string]any)
			if !ok {
				continue
			}
			tp, _ := em["type"].(string)
			if tp != "custom_emoji" {
				continue
			}
			id := ""
			switch v := em["custom_emoji_id"].(type) {
			case string:
				id = strings.TrimSpace(v)
			case float64:
				id = fmt.Sprintf("%.0f", v)
			}
			if id != "" && !seen[id] {
				seen[id] = true
				out = append(out, id)
			}
		}
	}
	scan("entities")
	scan("caption_entities")
	return out
}

// applyCustomEmojiTags preserves Telegram Premium custom_emoji entities in an admin's text
// by wrapping their UTF-16 spans into <tg-emoji emoji-id="...">fallback</tg-emoji>.
func applyCustomEmojiTags(text string, msg map[string]any) string {
	return applyCustomEmojiTagsFrom(text, msg, "entities")
}

// applyCaptionCustomEmojiTags preserves Telegram Premium custom_emoji entities in media captions.
func applyCaptionCustomEmojiTags(caption string, msg map[string]any) string {
	return applyCustomEmojiTagsFrom(caption, msg, "caption_entities")
}

func applyCustomEmojiTagsFrom(text string, msg map[string]any, entKey string) string {
	if text == "" || msg == nil {
		return text
	}
	arr, ok := msg[entKey].([]any)
	if !ok || len(arr) == 0 {
		return text
	}
	u16 := utf16.Encode([]rune(text))
	type emoSpan struct {
		off int
		ln  int
		id  string
	}
	var spans []emoSpan
	for _, raw := range arr {
		em, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		if tp, _ := em["type"].(string); tp != "custom_emoji" {
			continue
		}
		id := ""
		switch v := em["custom_emoji_id"].(type) {
		case string:
			id = strings.TrimSpace(v)
		case float64:
			id = fmt.Sprintf("%.0f", v)
		}
		offF, _ := em["offset"].(float64)
		lnF, _ := em["length"].(float64)
		off, ln := int(offF), int(lnF)
		if id != "" && off >= 0 && ln > 0 && off+ln <= len(u16) {
			spans = append(spans, emoSpan{off: off, ln: ln, id: id})
		}
	}
	if len(spans) == 0 {
		return text
	}
	for i := 1; i < len(spans); i++ {
		for j := i; j > 0 && spans[j].off < spans[j-1].off; j-- {
			spans[j], spans[j-1] = spans[j-1], spans[j]
		}
	}
	var sb strings.Builder
	cur := 0
	for _, sp := range spans {
		if sp.off < cur {
			continue
		}
		sb.WriteString(string(utf16.Decode(u16[cur:sp.off])))
		fb := string(utf16.Decode(u16[sp.off : sp.off+sp.ln]))
		sb.WriteString(`<tg-emoji emoji-id="`)
		sb.WriteString(sp.id)
		sb.WriteString(`">`)
		sb.WriteString(fb)
		sb.WriteString(`</tg-emoji>`)
		cur = sp.off + sp.ln
	}
	sb.WriteString(string(utf16.Decode(u16[cur:])))
	return sb.String()
}

func isRichTextSettingKey(k string) bool {
	switch k {
	case "profile_text", "welcome", "first_welcome", "ab_welcome", "help", "rules_txt",
		"btn_pay", "invite_text", "maintenance_text", "quick_app_text", "msg_footer":
		return true
	}
	return false
}

func formatCommas(n int64) string {
	neg := n < 0
	if neg {
		n = -n
	}
	s := strconv.FormatInt(n, 10)
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}

func (b *Bot) sendKB(token string, chatID int64, html string, kb [][]map[string]string) int64 {
	return b.sendKBEff(token, chatID, html, kb, "")
}

func (b *Bot) sendKBEff(token string, chatID int64, html string, kb [][]map[string]string, effectID string) int64 {
	p := map[string]any{
		"chat_id":                  chatID,
		"text":                     html,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if len(kb) > 0 {
		p["reply_markup"] = map[string]any{"inline_keyboard": marshalKeyboard(kb)}
	}
	if strings.TrimSpace(effectID) != "" {
		p["message_effect_id"] = strings.TrimSpace(effectID)
	}
	res, _, err := b.tgAPI(token, "sendMessage", p, 15*time.Second)
	if err != nil {
		if _, hasEff := p["message_effect_id"]; hasEff {
			log.Printf("[bot#%d] sendMessage effect rejected (chat=%d): %v — retrying without message_effect_id", b.botID, chatID, err)
			delete(p, "message_effect_id")
			res, _, err = b.tgAPI(token, "sendMessage", p, 15*time.Second)
		}
		if err != nil && len(kb) > 0 {
			if noEmo, hadEmo := stripCustomEmojisOnly(kb); hadEmo {
				log.Printf("[bot#%d] sendMessage inline custom_emoji rejected (chat=%d): %v — retrying without icon_custom_emoji_id", b.botID, chatID, err)
				p["reply_markup"] = map[string]any{"inline_keyboard": marshalKeyboard(noEmo)}
				res, _, err = b.tgAPI(token, "sendMessage", p, 15*time.Second)
			}
		}
		if err != nil && len(kb) > 0 {
			if plain, had := stripKBStyles(kb); had {
				log.Printf("[bot#%d] sendMessage inline style/emoji rejected (chat=%d): %v — retrying plain keyboard", b.botID, chatID, err)
				p["reply_markup"] = map[string]any{"inline_keyboard": marshalKeyboard(plain)}
				res, _, err = b.tgAPI(token, "sendMessage", p, 15*time.Second)
			}
		}
		if err != nil {
			if plainHTML, hadTag := stripTGEmojiTags(html); hadTag {
				log.Printf("[bot#%d] sendMessage tg-emoji rejected (chat=%d): %v — retrying fallback HTML", b.botID, chatID, err)
				p["text"] = plainHTML
				res, _, err = b.tgAPI(token, "sendMessage", p, 15*time.Second)
			}
		}
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "parse") {
			delete(p, "parse_mode")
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
		"keyboard":        marshalKeyboard(kb),
		"resize_keyboard": true,
		"is_persistent":   true,
	}
	if strings.TrimSpace(placeholder) != "" {
		rm["input_field_placeholder"] = strings.TrimSpace(placeholder)
	}
	return rm
}

func (b *Bot) sendReplyKB(token string, chatID int64, html string, kb [][]map[string]string, placeholder string) int64 {
	return b.sendReplyKBEff(token, chatID, html, kb, placeholder, "")
}

func (b *Bot) sendReplyKBEff(token string, chatID int64, html string, kb [][]map[string]string, placeholder, effectID string) int64 {
	b.markReplyKBActive(chatID)
	p := map[string]any{
		"chat_id":                  chatID,
		"text":                     html,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
		"reply_markup":             b.buildReplyMarkup(kb, placeholder),
	}
	if strings.TrimSpace(effectID) != "" {
		p["message_effect_id"] = strings.TrimSpace(effectID)
	}
	res, _, err := b.tgAPI(token, "sendMessage", p, 15*time.Second)
	if err != nil {
		if _, hasEff := p["message_effect_id"]; hasEff {
			log.Printf("[bot#%d] sendReplyKB effect rejected (chat=%d): %v — retrying without message_effect_id", b.botID, chatID, err)
			delete(p, "message_effect_id")
			res, _, err = b.tgAPI(token, "sendMessage", p, 15*time.Second)
		}
		if err != nil && len(kb) > 0 {
			if noEmo, hadEmo := stripCustomEmojisOnly(kb); hadEmo {
				log.Printf("[bot#%d] sendReplyKB custom_emoji rejected (chat=%d): %v — retrying without icon_custom_emoji_id", b.botID, chatID, err)
				p["reply_markup"] = b.buildReplyMarkup(noEmo, placeholder)
				res, _, err = b.tgAPI(token, "sendMessage", p, 15*time.Second)
			}
		}
		if err != nil && len(kb) > 0 {
			if plain, had := stripKBStyles(kb); had {
				log.Printf("[bot#%d] sendReplyKB style/emoji rejected (chat=%d): %v — retrying plain keyboard", b.botID, chatID, err)
				p["reply_markup"] = b.buildReplyMarkup(plain, placeholder)
				res, _, err = b.tgAPI(token, "sendMessage", p, 15*time.Second)
			}
		}
		if err != nil {
			if plainHTML, hadTag := stripTGEmojiTags(html); hadTag {
				log.Printf("[bot#%d] sendReplyKB tg-emoji rejected (chat=%d): %v — retrying fallback HTML", b.botID, chatID, err)
				p["text"] = plainHTML
				res, _, err = b.tgAPI(token, "sendMessage", p, 15*time.Second)
			}
		}
		if err != nil && strings.Contains(strings.ToLower(err.Error()), "parse") {
			delete(p, "parse_mode")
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
	if replyMarkup != nil {
		if _, hasReplyKB := replyMarkup["keyboard"]; hasReplyKB {
			b.markReplyKBActive(chatID)
		}
	}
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
		return 0, fmt.Errorf("%s", netutil.RedactSecrets(err, token))
	}
	req.Header.Set("Content-Type", mw.FormDataContentType())
	resp, err := hc.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%s", netutil.RedactSecrets(err, token))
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
			b.sendReplyKB(token, chatID, b.btRaw(st, "reply_choose_below"), replyKB, st.InputPlaceholder)
			return mid
		}
		if len(replyKB) > 0 {
			return b.sendReplyKB(token, chatID, html, replyKB, st.InputPlaceholder)
		}
	}
	if isInlineMenuMode(st) {
		b.ensureInlineNoReplyKB(token, chatID, st, false)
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
			p["reply_markup"] = map[string]any{"inline_keyboard": marshalKeyboard(kb)}
		}
		_, _, err := b.tgAPI(token, "editMessageText", p, 15*time.Second)
		if err != nil {
			if len(kb) > 0 {
				if noEmo, hadEmo := stripCustomEmojisOnly(kb); hadEmo {
					log.Printf("[bot#%d] editMessageText custom_emoji rejected (chat=%d): %v — retrying without icon_custom_emoji_id", b.botID, chatID, err)
					p["reply_markup"] = map[string]any{"inline_keyboard": marshalKeyboard(noEmo)}
					_, _, err = b.tgAPI(token, "editMessageText", p, 15*time.Second)
				}
				if err != nil {
					if plain, had := stripKBStyles(kb); had {
						log.Printf("[bot#%d] editMessageText style/emoji rejected (chat=%d): %v — retrying plain keyboard", b.botID, chatID, err)
						p["reply_markup"] = map[string]any{"inline_keyboard": marshalKeyboard(plain)}
						_, _, err = b.tgAPI(token, "editMessageText", p, 15*time.Second)
					}
				}
			}
			if err != nil {
				if plainHTML, hadTag := stripTGEmojiTags(html); hadTag {
					p["text"] = plainHTML
					_, _, err = b.tgAPI(token, "editMessageText", p, 15*time.Second)
				}
			}
			if err != nil && strings.Contains(strings.ToLower(err.Error()), "parse") {
				delete(p, "parse_mode")
				_, _, err = b.tgAPI(token, "editMessageText", p, 15*time.Second)
			}
		}
		if err == nil || strings.Contains(strings.ToLower(err.Error()), "message is not modified") {
			return msgID
		}
		if strings.Contains(strings.ToLower(err.Error()), "no text in the message") {
			b.deleteMsg(token, chatID, msgID)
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

func btn(text, cb string) map[string]string {
	return map[string]string{"text": text, "callback_data": cb}
}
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
func wbtnS(text, webAppURL, style string, colored bool) map[string]string {
	m := map[string]string{"text": text, "web_app_url": webAppURL}
	if colored {
		if st := normBtnStyle(style); st != "" {
			m["style"] = st
		}
	}
	return m
}

func cleanBtnLabelForCustomEmoji(text string) string {
	for _, pfx := range []string{
		"▸ ", "▪ ", "▫ ", "◈ ", "◆ ", "↻ ", "✕ ", "✓ ", "‹ ", "+ ", "≡ ",
		"🛒 ", "⚡ ", "🤖 ", "🍎 ", "🪟 ", "💻 ", "🐧 ", "📚 ", "📲 ",
		"🛡 ", "🛍 ", "⭐ ", "🔑 ", "🔓 ", "🌐 ", "📦 ", "📄 ", "🎬 ", "🖼️ ",
	} {
		if strings.HasPrefix(text, pfx) {
			return strings.TrimSpace(strings.TrimPrefix(text, pfx))
		}
	}
	return text
}

func withBtnEmoji(m map[string]string, st db.Settings, key string) map[string]string {
	if m == nil {
		return m
	}
	if len(st.ButtonLabels) > 0 {
		if lbl := strings.TrimSpace(st.ButtonLabels[key]); lbl != "" {
			m["text"] = lbl
		}
	}
	if len(st.ButtonStyles) > 0 {
		if rawStyle, ok := st.ButtonStyles[key]; ok {
			cs := strings.ToLower(strings.TrimSpace(rawStyle))
			if cs == "default" || cs == "none" {
				delete(m, "style")
			} else if db.BoolVal(st.ColoredButtons, true) {
				if ns := normBtnStyle(cs); ns != "" {
					m["style"] = ns
				}
			}
		}
	}
	if len(st.ButtonEmojis) > 0 {
		if ce := strings.TrimSpace(st.ButtonEmojis[key]); ce != "" {
			m["icon_custom_emoji_id"] = ce
			if cleaned := cleanBtnLabelForCustomEmoji(m["text"]); cleaned != "" {
				m["text"] = cleaned
			}
		}
	}
	return m
}

func btnE(st db.Settings, key, text, cb string) map[string]string {
	return withBtnEmoji(btn(text, cb), st, key)
}

func btnSE(st db.Settings, key, text, cb, style string, colored bool) map[string]string {
	return withBtnEmoji(btnS(text, cb, style, colored), st, key)
}

func ubtnE(st db.Settings, key, text, u string) map[string]string {
	return withBtnEmoji(ubtn(text, u), st, key)
}

func ubtnSE(st db.Settings, key, text, u, style string, colored bool) map[string]string {
	return withBtnEmoji(ubtnS(text, u, style, colored), st, key)
}

// marshalKeyboard converts our internal [][]map[string]string buttons into Telegram API button objects,
// properly nesting `"web_app_url"` as `"web_app": {"url": "..."}` for both Reply and Inline keyboards.
func marshalKeyboard(kb [][]map[string]string) [][]map[string]any {
	out := make([][]map[string]any, 0, len(kb))
	for _, row := range kb {
		nr := make([]map[string]any, 0, len(row))
		for _, cell := range row {
			m := make(map[string]any, len(cell))
			for k, v := range cell {
				if k == "web_app_url" {
					if strings.TrimSpace(v) != "" {
						m["web_app"] = map[string]string{"url": strings.TrimSpace(v)}
					}
					continue
				}
				m[k] = v
			}
			nr = append(nr, m)
		}
		if len(nr) > 0 {
			out = append(out, nr)
		}
	}
	return out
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

func esc(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}

// normalizeDigits converts Persian (۰-۹) and Arabic-Indic (٠-٩) numerals to ASCII 0-9 and strips separators.
func normalizeDigits(s string) string {
	s = strings.TrimSpace(s)
	var sb strings.Builder
	sb.Grow(len(s))
	for _, r := range s {
		switch {
		case r >= '۰' && r <= '۹':
			sb.WriteByte(byte('0' + (r - '۰')))
		case r >= '٠' && r <= '٩':
			sb.WriteByte(byte('0' + (r - '٠')))
		case r == ',' || r == '٬' || r == '،' || r == ' ':
			continue
		default:
			sb.WriteRune(r)
		}
	}
	return sb.String()
}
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
	if op, ok := b.store.GetAdminBotOperatorByTG(b.botID, uid); ok {
		if !op.Enabled {
			return nil, false
		}
		return &db.TGAdmin{
			BotID: b.botID, TelegramID: op.TelegramID, Name: op.Name,
			SuperAdmin: op.SuperAdmin, CanPayments: op.CanPayments,
			CanOrders: op.CanOrders, CanUsers: op.CanUsers,
			CanBroadcast: op.CanBroadcast, Enabled: true,
		}, true
	}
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
		log.Printf("[bot#%d] checkForceJoin getChatMember(%s, %d) failed: %v", b.botID, ch, uid, err)
		return false
	}
	if rm, ok := res["result"].(map[string]any); ok {
		status, _ := rm["status"].(string)
		switch status {
		case "member", "administrator", "creator":
			return true
		case "restricted":
			isMem, _ := rm["is_member"].(bool)
			return isMem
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
		kb = append(kb, []map[string]string{ubtn(b.btRaw(st, "force_join_btn"), joinURL)})
	}
	kb = append(kb, []map[string]string{btn(b.btRaw(st, "force_join_check_btn"), "mb:fj:check")})
	txt := b.bt(st, nil, "force_join")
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
	b.LogOpsTopic("notices", fmt.Sprintf(
		"📝 <b>ارسال پیام همگانی آغاز شد</b>\n────────────────────\n▪ تعداد گیرندگان: <b>%d</b> کاربر\n▪ پیش‌نمایش:\n<pre>%s</pre>",
		len(ids), esc(truncateRunes(htmlText, 600)),
	))
	go func(tok, msg string, targets []int64) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[bot#%d] recovered panic in Broadcast: %v", b.botID, r)
			}
		}()
		for _, uid := range targets {
			select {
			case <-b.stopCh:
				return
			default:
			}
			b.sendKB(tok, uid, msg, nil)
			time.Sleep(50 * time.Millisecond)
		}
	}(st.BotToken, htmlText, ids)
	return len(ids), nil
}

// BroadcastCopyToTopic copies an admin's message (text, photo, video, file, formatted post, etc.)
// sent inside the Ops Group Announcement topic directly to every user of this bot using Telegram copyMessage.
func (b *Bot) BroadcastCopyToTopic(fromChatID, threadID, messageID int64, actor string) (int, error) {
	st := b.settings()
	if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" {
		return 0, fmt.Errorf("telegram bot is disabled or token is empty")
	}
	ids := b.store.ListAllUserIDs(b.botID)
	if len(ids) == 0 {
		return 0, nil
	}
	b.store.AddAuditLog(b.botID, actor, "broadcast.topic", fmt.Sprintf("Announcement copy msg=%d -> %d users", messageID, len(ids)), "telegram")
	go func(tok string, srcChat, srcThread, srcMsg int64, targets []int64) {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[bot#%d] recovered panic in BroadcastCopyToTopic: %v", b.botID, r)
			}
		}()
		okCnt, failCnt := 0, 0
		for _, uid := range targets {
			select {
			case <-b.stopCh:
				return
			default:
			}
			_, _, err := b.tgAPI(tok, "copyMessage", map[string]any{
				"chat_id":      uid,
				"from_chat_id": srcChat,
				"message_id":   srcMsg,
			}, 12*time.Second)
			if err != nil {
				failCnt++
			} else {
				okCnt++
			}
			time.Sleep(50 * time.Millisecond)
		}
		_, _, _ = b.tgAPI(tok, "sendMessage", map[string]any{
			"chat_id":             srcChat,
			"message_thread_id":   srcThread,
			"reply_to_message_id": srcMsg,
			"parse_mode":          "HTML",
			"text": fmt.Sprintf(
				"✓ <b>ارسال همگانی تکمیل شد</b>\n▪ ارسال موفق: <b>%d</b> | ناموفق: <b>%d</b>",
				okCnt, failCnt,
			),
		}, 12*time.Second)
	}(st.BotToken, fromChatID, threadID, messageID, ids)
	return len(ids), nil
}

func supportDirectURL(sup string) string {
	s := strings.TrimSpace(sup)
	if s == "" {
		return ""
	}
	low := strings.ToLower(s)
	if strings.HasPrefix(low, "https://") || strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "tg://") {
		return s
	}
	s = strings.TrimPrefix(s, "@")
	if strings.ContainsAny(s, " \t\r\n/") {
		return ""
	}
	return "https://t.me/" + s
}

func (b *Bot) Start() {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[bot#%d] recovered panic in polling loop: %v", b.botID, r)
			}
		}()
		var offset int64
		var errStreak int
		lastCleanup := time.Now()
		for {
			select {
			case <-b.stopCh:
				return
			default:
			}
			if time.Since(lastCleanup) > 5*time.Minute {
				b.cleanupInMemoryMaps()
				lastCleanup = time.Now()
			}
			st := b.settings()
			if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" {
				errStreak = 0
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
					b.lastError = netutil.RedactSecrets(err, st.BotToken)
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
					errStreak++
					wait := time.Duration(8*errStreak) * time.Second
					if wait > 60*time.Second {
						wait = 60 * time.Second
					}
					log.Printf("[bot#%d] getMe failed (via_proxy=%v, retry=%s): %s", b.botID, viaPx, wait, netutil.RedactSecrets(err, st.BotToken))
					select {
					case <-b.reloadCh:
						errStreak = 0
					case <-b.stopCh:
						return
					case <-time.After(wait):
					}
					continue
				}
				errStreak = 0
				if uname != "" {
					b.store.UpdateBotUsername(b.botID, uname)
				}
				_, _, _ = b.tgAPI(st.BotToken, "deleteWebhook", map[string]any{"drop_pending_updates": false}, 10*time.Second)
				_, _, _ = b.tgAPI(st.BotToken, "setMyCommands", map[string]any{
					"commands": b.resolveBotCommands(st),
				}, 10*time.Second)
				log.Printf("[bot#%d] connected as @%s (via_proxy=%v)", b.botID, uname, viaPx)
			}

			res, viaPx, err := b.tgAPI(st.BotToken, "getUpdates", map[string]any{
				"offset":          offset,
				"timeout":         25,
				"allowed_updates": []string{"message", "callback_query", "inline_query", "my_chat_member", "pre_checkout_query"},
			}, 35*time.Second)
			if err != nil {
				errStreak++
				redErr := netutil.RedactSecrets(err, st.BotToken)
				lowErr := strings.ToLower(redErr)
				wait := time.Duration(5*errStreak) * time.Second
				if strings.Contains(lowErr, "conflict") || strings.Contains(lowErr, "unauthorized") {
					wait = 30 * time.Second
				}
				if wait > 60*time.Second {
					wait = 60 * time.Second
				}
				log.Printf("[bot#%d] getUpdates failed (via_proxy=%v, retry=%s): %s", b.botID, viaPx, wait, redErr)
				if strings.Contains(lowErr, "webhook") {
					_, _, _ = b.tgAPI(st.BotToken, "deleteWebhook", map[string]any{"drop_pending_updates": false}, 10*time.Second)
				}
				b.mu.Lock()
				b.connected = false
				b.lastError = redErr
				b.viaProxy = viaPx
				b.mu.Unlock()
				select {
				case <-b.reloadCh:
					errStreak = 0
				case <-b.stopCh:
					return
				case <-time.After(wait):
				}
				continue
			}
			errStreak = 0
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
						tok := st.BotToken
						uCopy := upd
						select {
						case b.updSem <- struct{}{}:
							go func() {
								defer func() { <-b.updSem }()
								b.handleUpdate(tok, uCopy)
							}()
						case <-b.stopCh:
							return
						}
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
	if s == nil {
		return nil
	}
	if time.Since(s.Created) > 20*time.Minute {
		delete(b.states, uid)
		return nil
	}
	cp := *s
	return &cp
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
	return b.expandVarsWithExtra(tpl, u, st)
}

func (b *Bot) expandVarsWithExtra(tpl string, u *db.User, st db.Settings, extraVars ...string) string {
	brand := st.BrandName
	if brand == "" {
		brand = "MBot Store"
	}
	pairs := make([]string, 0, 24+len(extraVars))
	// Put extraVars first so explicit template placeholders take precedence in a single pass
	// without ever re-substituting placeholders inside user-controlled names or extra values.
	if len(extraVars) >= 2 {
		n := len(extraVars) - (len(extraVars) % 2)
		pairs = append(pairs, extraVars[:n]...)
	}
	pairs = append(pairs,
		"{brand}", esc(brand),
		"{support}", esc(st.SupportUser),
	)
	if u != nil {
		uname := u.Username
		if uname != "" && !strings.HasPrefix(uname, "@") {
			uname = "@" + uname
		}
		if uname == "" {
			uname = "—"
		}
		activeSvcStr := "0"
		if strings.Contains(tpl, "{active_services}") {
			activeSvcStr = strconv.Itoa(b.store.CountUserActiveOrders(b.botID, u.ID))
		}
		grp := strings.TrimSpace(u.GroupName)
		if grp == "" {
			grp = "عادی"
		}
		pairs = append(pairs,
			"{name}", esc(u.FullName),
			"{username}", esc(uname),
			"{id}", strconv.FormatInt(u.ID, 10),
			"{balance}", formatCommas(u.BalanceIRR),
			"{orders}", strconv.Itoa(u.OrderCount),
			"{referrals}", strconv.Itoa(u.ReferralCount),
			"{ref_earnings}", formatCommas(u.ReferralEarningsIRR),
			"{active_services}", activeSvcStr,
			"{group}", esc(grp),
		)
	}
	return strings.NewReplacer(pairs...).Replace(tpl)
}

func (b *Bot) isEn(u *db.User) bool {
	if u == nil || !strings.EqualFold(strings.TrimSpace(u.Lang), "en") {
		return false
	}
	st := b.settings()
	if (st.LiteMode || u.LiteMode) && !liteActionAllowed("lang", st) {
		return false
	}
	return true
}

func (b *Bot) isLiteFor(u *db.User, st db.Settings) bool {
	return st.LiteMode || (u != nil && u.LiteMode)
}

func (b *Bot) tr(u *db.User, fa, en string) string {
	if b.isEn(u) {
		return en
	}
	return fa
}

func (b *Bot) sendLanguagePicker(token string, uid, msgID int64) {
	st := b.settings()
	txt := b.bt(st, nil, "lang_picker")
	kb := [][]map[string]string{
		{
			btnS("🇮🇷 فارسی (Persian)", "mb:lang:fa", "primary", true),
			btnS("🇬🇧 English", "mb:lang:en", "primary", true),
		},
	}
	b.render(token, uid, msgID, txt, kb)
}

func (b *Bot) formatWelcome(u *db.User, st db.Settings) string {
	return b.applyMsgFrame(b.bt(st, u, "welcome"), u, st)
}

func (b *Bot) formatMainMenu(u *db.User, st db.Settings) string {
	return b.applyMsgFrame(b.bt(st, u, "main_menu"), u, st)
}

func menuBtnDisplay(mb db.MenuButton) string {
	lbl := strings.TrimSpace(mb.Label)
	ic := strings.TrimSpace(mb.Icon)
	if mb.ShowIcon && ic != "" {
		if lbl == "" {
			return ic
		}
		return ic + " " + lbl
	}
	if pfx := extColorPrefix(mb.Color); pfx != "" && !mb.ShowIcon {
		return pfx + lbl
	}
	return lbl
}

func (b *Bot) mainMenu(u *db.User, st db.Settings, isAdmin bool) (string, [][]map[string]string, [][]map[string]string) {
	return b.buildMainMenu(u, st, isAdmin, false)
}

func (b *Bot) buildMainMenu(u *db.User, st db.Settings, isAdmin, isWelcome bool) (string, [][]map[string]string, [][]map[string]string) {
	hdr := b.formatMainMenu(u, st)
	if isWelcome {
		hdr = b.formatWelcome(u, st)
	}
	colored := db.BoolVal(st.ColoredButtons, true)
	type item struct {
		label     string
		cb        string
		url       string
		style     string
		customEmo string
		fullWidth bool
	}
	var items []item
	hasAdminBtn := false
	hasLangBtn := false
	liteActive := st.LiteMode || (u != nil && u.LiteMode)
	for idx, mb := range st.MenuButtons {
		if !mb.Enabled {
			continue
		}
		if liteActive && !isAdmin && mb.Action != "submenu" && !liteActionAllowed(mb.Action, st) {
			continue
		}
		if liteActive && !isAdmin && mb.Action == "submenu" {
			hasVisibleChild := false
			for _, ch := range mb.Children {
				if ch.Enabled && !ch.AdminOnly && ch.Action != "admin" && ch.Action != "submenu" && liteActionAllowed(ch.Action, st) {
					hasVisibleChild = true
					break
				}
			}
			if !hasVisibleChild {
				continue
			}
		}
		if (mb.AdminOnly || mb.Action == "admin") && !isAdmin {
			continue
		}
		if mb.Action == "admin" {
			hasAdminBtn = true
		}
		if mb.Action == "lang" {
			hasLangBtn = true
		}
		lbl := menuBtnDisplay(mb)
		if lbl == "" {
			continue
		}
		it := item{
			label:     lbl,
			cb:        fmt.Sprintf("mb:op:%d", idx),
			style:     mb.Color,
			customEmo: strings.TrimSpace(mb.CustomEmojiID),
			fullWidth: mb.FullWidth,
		}
		if mb.Action == "custom_url" && strings.TrimSpace(mb.Payload) != "" {
			it.url = strings.TrimSpace(mb.Payload)
		} else if mb.Action == "support" {
			if supURL := supportDirectURL(st.SupportUser); supURL != "" {
				it.url = supURL
			}
		}
		items = append(items, it)
	}
	if liteActive && !isAdmin {
		present := map[string]bool{}
		for _, mb := range st.MenuButtons {
			// Track all configured actions (including explicitly disabled ones) so
			// turning a button OFF in Mini App / Panel is always respected.
			if act := strings.ToLower(strings.TrimSpace(mb.Action)); act != "" {
				present[act] = true
			}
		}
		liteDefaults := []struct {
			act   string
			label string
			cb    string
			style string
			full  bool
		}{
			{"shop", "خرید سرویس", "mb:shop", "primary", true},
			{"lookup", "استعلام سرویس", "mb:lookup", "cyan", true},
			{"orders", "سرویس‌های من", "mb:orders", "", false},
			{"wallet", "کیف پول", "mb:wallet", "", false},
			{"topup_card", "افزایش با کارت‌به‌کارت", "mb:topup:card", "success", false},
			{"custom_plan", "ساخت سرویس دلخواه", "mb:custom:start", "primary", false},
			{"trial", "اکانت تست رایگان", "mb:trial", "amber", false},
			{"quick_app", "افزودن سریع به برنامه", "mb:quickapp:menu", "cyan", false},
			{"profile", "اطلاعات کاربری", "mb:profile", "", false},
			{"support", "پشتیبانی", "mb:support", "", false},
			{"help", "راهنما و آموزش", "mb:help", "", false},
			{"rules", "قوانین", "mb:rules", "", false},
			{"coupons", "کد تخفیف", "mb:shop", "", false},
			{"gift_redeem", "کارت هدیه", "mb:gift:redeem", "", false},
			{"referral", "زیرمجموعه‌گیری", "mb:ref", "", false},
			{"invite", "دعوت از دیگران", "mb:invite", "purple", false},
			{"wheel", "گردونه شانس", "mb:wheel", "", false},
			{"agent", "نمایندگان", "mb:agent", "", false},
			{"status", "وضعیت سرورها", "mb:status", "", false},
		}
		for _, ld := range liteDefaults {
			if liteActionAllowed(ld.act, st) && !present[ld.act] {
				it := item{label: ld.label, cb: ld.cb, style: ld.style, fullWidth: ld.full}
				if ld.act == "support" {
					if supURL := supportDirectURL(st.SupportUser); supURL != "" {
						it.url = supURL
					}
				}
				items = append(items, it)
				present[ld.act] = true
			}
		}
	}
	if db.BoolVal(st.ShowLang, false) && !hasLangBtn && (!liteActive || isAdmin || liteActionAllowed("lang", st)) {
		langLbl := "تغییر زبان / Language"
		if b.isEn(u) {
			langLbl = "Language / زبان"
		}
		items = append(items, item{label: langLbl, cb: "mb:lang:pick", fullWidth: true})
	}
	if isAdmin && !hasAdminBtn {
		items = append(items, item{label: b.tr(u, "⚙️ پنل مدیریت ادمین", "⚙️ Admin Panel"), cb: "mb:admin", style: st.BtnAdminStyle, fullWidth: true})
	}

	makeInline := func(it item) map[string]string {
		var m map[string]string
		if it.url != "" {
			m = ubtnS(it.label, it.url, it.style, colored)
		} else {
			m = btnS(it.label, it.cb, it.style, colored)
		}
		if it.customEmo != "" {
			m["icon_custom_emoji_id"] = it.customEmo
		}
		return m
	}
	makeReply := func(it item) map[string]string {
		m := rbtnS(it.label, it.style, colored)
		if it.customEmo != "" {
			m["icon_custom_emoji_id"] = it.customEmo
		}
		return m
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
	var curI, curR []map[string]string
	flush := func() {
		if len(curI) > 0 {
			inlineKB = append(inlineKB, curI)
			replyKB = append(replyKB, curR)
			curI, curR = nil, nil
		}
	}
	for i, it := range items {
		if it.fullWidth || (hero && i == 0) {
			flush()
			inlineKB = append(inlineKB, []map[string]string{makeInline(it)})
			replyKB = append(replyKB, []map[string]string{makeReply(it)})
			continue
		}
		curI = append(curI, makeInline(it))
		curR = append(curR, makeReply(it))
		if len(curI) >= cols {
			flush()
		}
	}
	flush()
	return hdr, inlineKB, replyKB
}

func (b *Bot) showClientSubmenu(token string, u *db.User, msgID int64, parentIdx int, parent db.MenuButton, isAdmin bool, st db.Settings) {
	colored := db.BoolVal(st.ColoredButtons, true)
	liteActive := st.LiteMode || (u != nil && u.LiteMode)
	cols := 2
	if st.MenuLayout == "grid3" || st.MenuLayout == "hero3" {
		cols = 3
	}
	var kb [][]map[string]string
	var cur []map[string]string
	flush := func() {
		if len(cur) > 0 {
			kb = append(kb, cur)
			cur = nil
		}
	}
	for cIdx, ch := range parent.Children {
		if !ch.Enabled || ch.Action == "submenu" {
			continue
		}
		if (ch.AdminOnly || ch.Action == "admin") && !isAdmin {
			continue
		}
		if liteActive && !isAdmin && !liteActionAllowed(ch.Action, st) {
			continue
		}
		lbl := menuBtnDisplay(ch)
		if lbl == "" {
			continue
		}
		var m map[string]string
		if ch.Action == "custom_url" && strings.TrimSpace(ch.Payload) != "" {
			m = ubtnS(lbl, strings.TrimSpace(ch.Payload), ch.Color, colored)
		} else if ch.Action == "support" {
			if supURL := supportDirectURL(st.SupportUser); supURL != "" {
				m = ubtnS(lbl, supURL, ch.Color, colored)
			} else {
				m = btnS(lbl, fmt.Sprintf("mb:sub:%d:%d", parentIdx, cIdx), ch.Color, colored)
			}
		} else {
			m = btnS(lbl, fmt.Sprintf("mb:sub:%d:%d", parentIdx, cIdx), ch.Color, colored)
		}
		if ce := strings.TrimSpace(ch.CustomEmojiID); ce != "" {
			m["icon_custom_emoji_id"] = ce
		}
		if ch.FullWidth {
			flush()
			kb = append(kb, []map[string]string{m})
		} else {
			cur = append(cur, m)
			if len(cur) >= cols {
				flush()
			}
		}
	}
	flush()
	kb = append(kb, []map[string]string{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")})
	hdr := fmt.Sprintf("<b>%s</b>", esc(menuBtnDisplay(parent)))
	if pTxt := strings.TrimSpace(parent.Payload); pTxt != "" {
		hdr += "\n────────────────────\n" + b.expandVars(pTxt, u, st)
	}
	b.render(token, u.ID, msgID, hdr, kb)
}

func (b *Bot) execMenuButton(token string, u *db.User, msgID int64, mb db.MenuButton, admObj *db.TGAdmin, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	switch mb.Action {
	case "shop":
		b.handleCallback(token, u, msgID, "mb:shop", admObj, st)
	case "lookup":
		b.handleCallback(token, u, msgID, "mb:lookup", admObj, st)
	case "orders":
		b.handleCallback(token, u, msgID, "mb:orders", admObj, st)
	case "wallet":
		b.handleCallback(token, u, msgID, "mb:wallet", admObj, st)
	case "profile":
		b.handleCallback(token, u, msgID, "mb:profile", admObj, st)
	case "topup_card":
		b.handleCallback(token, u, msgID, "mb:topup:card", admObj, st)
	case "custom_plan":
		b.handleCallback(token, u, msgID, "mb:custom:start", admObj, st)
	case "trial":
		b.handleCallback(token, u, msgID, "mb:trial", admObj, st)
	case "welcome":
		b.handleCallback(token, u, msgID, "mb:welcome", admObj, st)
	case "invite":
		b.handleCallback(token, u, msgID, "mb:invite", admObj, st)
	case "referral":
		b.handleCallback(token, u, msgID, "mb:ref", admObj, st)
	case "wheel":
		b.handleCallback(token, u, msgID, "mb:wheel", admObj, st)
	case "status":
		b.handleCallback(token, u, msgID, "mb:status", admObj, st)
	case "agent":
		b.handleCallback(token, u, msgID, "mb:agent", admObj, st)
	case "quick_app":
		b.handleCallback(token, u, msgID, "mb:quickapp:menu", admObj, st)
	case "gift_redeem":
		b.handleCallback(token, u, msgID, "mb:gift:redeem", admObj, st)
	case "coupons":
		b.render(token, u.ID, msgID,
			b.bt(st, u, "coupon_info"),
			[][]map[string]string{
				{btnS("🛒 ورود به فروشگاه", "mb:shop", "primary", colOn)},
				{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")},
			})
	case "lang":
		b.sendLanguagePicker(token, u.ID, msgID)
	case "support":
		b.handleCallback(token, u, msgID, "mb:support", admObj, st)
	case "help":
		b.handleCallback(token, u, msgID, "mb:help", admObj, st)
	case "rules":
		b.handleCallback(token, u, msgID, "mb:rules", admObj, st)
	case "admin":
		if admObj != nil {
			b.handleCallback(token, u, msgID, "mb:admin", admObj, st)
		}
	case "hide_kb":
		b.handleHideReplyKeyboard(token, u, st)
	case "custom_url":
		uStr := strings.TrimSpace(mb.Payload)
		if uStr != "" {
			b.sendKB(token, u.ID, fmt.Sprintf("<b>%s</b>\nبرای باز کردن لینک روی دکمه زیر بزنید:", esc(menuBtnDisplay(mb))), [][]map[string]string{
				{ubtnS("▸ باز کردن لینک", uStr, mb.Color, colOn)},
				{btn("‹ منوی اصلی", "mb:home")},
			})
		}
	case "custom_text":
		txt := strings.TrimSpace(mb.Payload)
		if txt == "" {
			txt = "محتوایی برای این دکمه ثبت نشده است."
		}
		b.render(token, u.ID, msgID, b.expandVars(txt, u, st), [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
	default:
		b.sendMainMenu(token, u, msgID, st, admObj != nil)
	}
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
	b.sendMainMenuOpts(token, u, msgID, st, isAdmin, false)
}

func (b *Bot) continueOnboarding(token string, u *db.User, msgID int64, st db.Settings, isAdm bool) {
	uid := u.ID
	lite := b.isLiteFor(u, st)
	if !isAdm && (!lite || liteActionAllowed("force_join", st)) && !b.checkForceJoin(token, uid, st) {
		b.sendForceJoinGate(token, uid, msgID, st)
		return
	}
	if !isAdm && st.RulesEnabled && !u.RulesAccepted && (!lite || liteActionAllowed("rules", st)) {
		b.render(token, uid, msgID, b.bt(st, u, "rules"), [][]map[string]string{{btn(b.btRaw(st, "rules_accept_btn"), "mb:rules:accept")}})
		return
	}
	b.applyPendingReferral(u, st)
	if !isAdm && db.BoolVal(st.ShowLang, false) && !u.LangChosen && (!lite || liteActionAllowed("lang", st)) {
		b.sendLanguagePicker(token, uid, msgID)
		return
	}
	if tok := b.popPendingBind(uid); tok != "" {
		b.completeServiceBind(token, u, msgID, tok, st, isAdm)
		return
	}
	if admOp, ok := b.resolveAdminOperator(uid, st); ok && db.BoolVal(st.AdminBotEnabled, true) {
		b.showAdminBotHome(token, u, msgID, admOp, st)
		return
	}
	b.sendWelcomeMenu(token, u, msgID, st, isAdm)
}

func (b *Bot) sendWelcomeMenu(token string, u *db.User, msgID int64, st db.Settings, isAdmin bool) {
	b.sendMainMenuOpts(token, u, msgID, st, isAdmin, true)
}

func (b *Bot) sendMainMenuOpts(token string, u *db.User, msgID int64, st db.Settings, isAdmin, isWelcome bool) {
	if admOp, ok := b.resolveAdminOperator(u.ID, st); ok && db.BoolVal(st.AdminBotEnabled, true) {
		b.showAdminBotHomeOpts(token, u, msgID, admOp, st, isWelcome)
		return
	}
	hdr, inlineKB, replyKB := b.buildMainMenu(u, st, isAdmin, isWelcome)
	var banner []byte
	if isWelcome && st.WelcomePhotoEnabled && msgID == 0 {
		banner = b.loadWelcomePhoto()
	}

	if st.MenuMode == "reply" {
		b.setReplyMap(u.ID, nil)
		if len(banner) > 0 && len([]rune(hdr)) <= 1000 {
			rm := b.buildReplyMarkup(replyKB, st.InputPlaceholder)
			_, err := b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, rm)
			if err == nil {
				return
			}
			if noEmo, hadEmo := stripCustomEmojisOnly(replyKB); hadEmo {
				log.Printf("[bot#%d] welcome reply photo custom_emoji rejected (chat=%d): %v — retrying without icon_custom_emoji_id", b.botID, u.ID, err)
				if _, err = b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, b.buildReplyMarkup(noEmo, st.InputPlaceholder)); err == nil {
					return
				}
			}
			if plain, had := stripKBStyles(replyKB); had {
				log.Printf("[bot#%d] welcome reply photo style/emoji rejected (chat=%d): %v — retrying plain keyboard", b.botID, u.ID, err)
				if _, err = b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, b.buildReplyMarkup(plain, st.InputPlaceholder)); err == nil {
					return
				}
			}
		}
		eff := ""
		if isWelcome && msgID == 0 {
			eff = st.MsgEffectWelcome
		}
		b.sendReplyKBEff(token, u.ID, hdr, replyKB, st.InputPlaceholder, eff)
		return
	}

	if st.MenuMode == "hybrid" && msgID == 0 {
		b.sendReplyKB(token, u.ID, b.bt(st, u, "hybrid_menu_ready"), replyKB, st.InputPlaceholder)
		if len(banner) > 0 && len([]rune(hdr)) <= 1000 {
			_, err := b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, map[string]any{"inline_keyboard": marshalKeyboard(inlineKB)})
			if err == nil {
				return
			}
			if noEmo, hadEmo := stripCustomEmojisOnly(inlineKB); hadEmo {
				log.Printf("[bot#%d] welcome hybrid photo custom_emoji rejected (chat=%d): %v — retrying without icon_custom_emoji_id", b.botID, u.ID, err)
				if _, err = b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, map[string]any{"inline_keyboard": marshalKeyboard(noEmo)}); err == nil {
					return
				}
			}
			if plain, had := stripKBStyles(inlineKB); had {
				log.Printf("[bot#%d] welcome hybrid photo style/emoji rejected (chat=%d): %v — retrying plain keyboard", b.botID, u.ID, err)
				if _, err = b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, map[string]any{"inline_keyboard": marshalKeyboard(plain)}); err == nil {
					return
				}
			}
			if plainHdr, hadTag := stripTGEmojiTags(hdr); hadTag {
				if _, err = b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, plainHdr, map[string]any{"inline_keyboard": marshalKeyboard(inlineKB)}); err == nil {
					return
				}
			}
		}
		eff := ""
		if isWelcome {
			eff = st.MsgEffectWelcome
		}
		b.sendKBEff(token, u.ID, hdr, inlineKB, eff)
		return
	}

	if isInlineMenuMode(st) {
		b.ensureInlineNoReplyKB(token, u.ID, st, isWelcome || msgID == 0)
	}
	if len(banner) > 0 && len([]rune(hdr)) <= 1000 {
		_, err := b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, map[string]any{"inline_keyboard": marshalKeyboard(inlineKB)})
		if err == nil {
			return
		}
		if noEmo, hadEmo := stripCustomEmojisOnly(inlineKB); hadEmo {
			log.Printf("[bot#%d] welcome inline photo custom_emoji rejected (chat=%d): %v — retrying without icon_custom_emoji_id", b.botID, u.ID, err)
			if _, err = b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, map[string]any{"inline_keyboard": marshalKeyboard(noEmo)}); err == nil {
				return
			}
		}
		if plain, had := stripKBStyles(inlineKB); had {
			log.Printf("[bot#%d] welcome inline photo style/emoji rejected (chat=%d): %v — retrying plain keyboard", b.botID, u.ID, err)
			if _, err = b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, hdr, map[string]any{"inline_keyboard": marshalKeyboard(plain)}); err == nil {
				return
			}
		}
		if plainHdr, hadTag := stripTGEmojiTags(hdr); hadTag {
			if _, err = b.sendPhotoMarkup(token, u.ID, "welcome.jpg", banner, plainHdr, map[string]any{"inline_keyboard": marshalKeyboard(inlineKB)}); err == nil {
				return
			}
		}
	}
	if isWelcome && msgID == 0 && strings.TrimSpace(st.MsgEffectWelcome) != "" {
		b.sendKBEff(token, u.ID, hdr, inlineKB, st.MsgEffectWelcome)
		return
	}
	b.render(token, u.ID, msgID, hdr, inlineKB)
}

func (b *Bot) handleUpdate(token string, upd map[string]any) {
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[bot#%d] recovered panic in handleUpdate: %v", b.botID, r)
		}
	}()
	st := b.settings()

	if mcm, ok := upd["my_chat_member"].(map[string]any); ok {
		b.handleMyChatMember(token, st, mcm)
		return
	}

	if iq, ok := upd["inline_query"].(map[string]any); ok {
		b.handleInlineQuery(token, st, iq)
		return
	}

	if pcq, ok := upd["pre_checkout_query"].(map[string]any); ok {
		b.handlePreCheckout(token, pcq)
		return
	}
	if m, ok := upd["message"].(map[string]any); ok {
		if sp, ok := m["successful_payment"].(map[string]any); ok {
			b.handleStarsPaid(token, m, sp)
			return
		}
	}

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
		cbChat, _ := msg["chat"].(map[string]any)
		cbChatType, _ := cbChat["type"].(string)
		isGroupCB := cbChatType == "group" || cbChatType == "supergroup"
		if uid <= 0 {
			b.answerCB(token, cbID, "شناسه کاربر تلگرام نامعتبر است")
			return
		}
		// Group receipt approve/reject buttons (inside Ops Group Receipts Topic)
		if isGroupCB && (strings.HasPrefix(data, "mb:adm:ok:") || strings.HasPrefix(data, "mb:adm:no:")) {
			admObjG, isAdmG := b.resolveAdmin(uid, st)
			admOpG, isOpG := b.resolveAdminOperator(uid, st)
			canPay := (isAdmG && admObjG != nil && (admObjG.SuperAdmin || admObjG.CanPayments)) ||
				(isOpG && admOpG != nil && (admOpG.SuperAdmin || admOpG.CanPayments))
			if !canPay {
				b.answerCB(token, cbID, "✕ دسترسی تایید مالی ندارید.")
				return
			}
			actorName := strings.TrimSpace(fname)
			if actorName == "" {
				actorName = strconv.FormatInt(uid, 10)
			}
			if strings.HasPrefix(data, "mb:adm:ok:") {
				pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:adm:ok:"), 10, 64)
				existingPay, gerr := b.store.GetPayment(pid)
				if gerr != nil || existingPay.BotID != b.botID {
					b.answerCB(token, cbID, "تراکنش یافت نشد.")
					return
				}
				if existingPay.Status != "pending" && existingPay.Status != "waiting" {
					b.answerCB(token, cbID, "این تراکنش قبلاً تعیین تکلیف شده است.")
					return
				}
				pay, err := b.fulfiller.SettlePayment(pid, "Approved via Ops Group Topic by "+actorName)
				if err != nil {
					b.answerCB(token, cbID, "خطا در تایید: "+truncateRunes(err.Error(), 120))
					return
				}
				b.updateFinanceAdminCopies(token, pay, fmt.Sprintf("✓ تایید شده توسط %s", esc(actorName)))
				b.answerCB(token, cbID, "✓ تایید و اعمال شد.")
				return
			}
			pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:adm:no:"), 10, 64)
			pay, perr := b.store.GetPayment(pid)
			if perr != nil || pay.BotID != b.botID {
				b.answerCB(token, cbID, "تراکنش یافت نشد.")
				return
			}
			rejected, _ := b.store.RejectPaymentChecked(pid, "Rejected via Ops Group Topic by "+actorName)
			if !rejected {
				b.answerCB(token, cbID, "این تراکنش قبلاً تعیین تکلیف شده است.")
				return
			}
			b.updateFinanceAdminCopies(token, pay, fmt.Sprintf("× رد شده توسط %s", esc(actorName)))
			b.SendMessage(pay.UserID, b.bt(st, nil, "payment_rejected", "{ref}", esc(pay.RefCode)))
			b.LogOpsTopic("finance", fmt.Sprintf(
				"💰 <b>پرداخت رد شد</b>\n────────────────────\n▪ کاربر: <code>%d</code> | مبلغ: <b>%d تومان</b>\n▪ کد: <code>%s</code> | توسط: <b>%s</b>",
				pay.UserID, pay.AmountIRR, esc(pay.RefCode), esc(actorName),
			))
			b.answerCB(token, cbID, "× تراکنش رد شد.")
			return
		}
		if isGroupCB && (data == "mb:bcast:no" || strings.HasPrefix(data, "mb:bcast:go:")) {
			admObjG, isAdmG := b.resolveAdmin(uid, st)
			admOpG, isOpG := b.resolveAdminOperator(uid, st)
			canBcast := b.isSuperAdminUser(uid, st) ||
				(isAdmG && admObjG != nil && (admObjG.SuperAdmin || admObjG.CanBroadcast)) ||
				(isOpG && admOpG != nil && (admOpG.SuperAdmin || admOpG.CanBroadcast))
			if !canBcast {
				b.answerCB(token, cbID, "✕ دسترسی ارسال همگانی ندارید.")
				return
			}
			cbChatIDF, _ := cbChat["id"].(float64)
			cbChatID := int64(cbChatIDF)
			actorName := strings.TrimSpace(fname)
			if actorName == "" {
				actorName = strconv.FormatInt(uid, 10)
			}
			if data == "mb:bcast:no" {
				_, _, _ = b.tgAPI(token, "editMessageText", map[string]any{
					"chat_id":    cbChatID,
					"message_id": msgID,
					"parse_mode": "HTML",
					"text":       fmt.Sprintf("× ارسال همگانی توسط <b>%s</b> لغو شد.", esc(actorName)),
				}, 10*time.Second)
				b.answerCB(token, cbID, "لغو شد.")
				return
			}
			parts := strings.Split(strings.TrimPrefix(data, "mb:bcast:go:"), ":")
			if len(parts) != 2 || cbChatID != st.OpsGroupChatID {
				b.answerCB(token, cbID, "درخواست نامعتبر است.")
				return
			}
			tID, _ := strconv.ParseInt(parts[0], 10, 64)
			srcMsgID, _ := strconv.ParseInt(parts[1], 10, 64)
			if tID <= 0 || srcMsgID <= 0 {
				b.answerCB(token, cbID, "شناسه پیام نامعتبر است.")
				return
			}
			cnt, berr := b.BroadcastCopyToTopic(cbChatID, tID, srcMsgID, actorName)
			statusTxt := fmt.Sprintf("📢 <b>اطلاع‌رسانی در صف ارسال همگانی قرار گرفت...</b>\n▪ تعداد گیرندگان: <b>%d کاربر</b>\n▪ تایید توسط: <b>%s</b>", cnt, esc(actorName))
			if berr != nil {
				statusTxt = "✕ خطا در شروع ارسال همگانی: <code>" + esc(berr.Error()) + "</code>"
			}
			_, _, _ = b.tgAPI(token, "editMessageText", map[string]any{
				"chat_id":    cbChatID,
				"message_id": msgID,
				"parse_mode": "HTML",
				"text":       statusTxt,
			}, 10*time.Second)
			b.answerCB(token, cbID, "✓ ارسال همگانی شروع شد.")
			return
		}
		if isGroupCB {
			b.answerCB(token, cbID, "")
			return
		}
		u, _, userErr := b.store.UpsertUserTracked(b.botID, uid, uname, fname, st.Language)
		if userErr != nil || u == nil {
			log.Printf("[bot#%d] callback user upsert failed uid=%d: %v", b.botID, uid, userErr)
			b.answerCB(token, cbID, "خطا در ذخیره اطلاعات کاربر؛ دوباره تلاش کنید")
			return
		}
		admObj, isAdm := b.resolveAdmin(uid, st)
		admOp, isOp := b.resolveAdminOperator(uid, st)
		if isOp && db.BoolVal(st.AdminBotEnabled, true) {
			isAdm = true
			if admObj == nil {
				admObj = &db.TGAdmin{
					BotID: b.botID, TelegramID: uid, Name: admOp.Name,
					SuperAdmin: admOp.SuperAdmin, CanPayments: admOp.CanPayments,
					CanOrders: admOp.CanOrders, CanUsers: admOp.CanUsers, CanBroadcast: admOp.CanBroadcast,
				}
			}
		}
		if u != nil && u.Blocked && !isAdm {
			b.answerCB(token, cbID, "حساب شما مسدود است")
			return
		}
		if st.MaintenanceMode && !isAdm {
			b.answerCB(token, cbID, "ربات در حال بروزرسانی است")
			return
		}
		b.answerCB(token, cbID, "")
		if data == "mb:lang:pick" {
			if !isAdm && b.isLiteFor(u, st) && !liteActionAllowed("lang", st) {
				b.sendMainMenu(token, u, msgID, st, isAdm)
				return
			}
			b.sendLanguagePicker(token, uid, msgID)
			return
		}
		if data == "mb:lang:fa" || data == "mb:lang:en" {
			lang := "fa"
			if data == "mb:lang:en" {
				lang = "en"
			}
			if err := b.store.SetUserLang(b.botID, uid, lang); err != nil {
				log.Printf("[bot#%d] save language failed uid=%d lang=%s: %v", b.botID, uid, lang, err)
				b.sendKB(token, uid, "ذخیره زبان انجام نشد؛ لطفاً دوباره انتخاب کنید.", nil)
				b.sendLanguagePicker(token, uid, 0)
				return
			}
			savedUser, err := b.store.GetUser(b.botID, uid)
			if err != nil || savedUser == nil || !savedUser.LangChosen {
				log.Printf("[bot#%d] verify saved language failed uid=%d: %v", b.botID, uid, err)
				b.sendKB(token, uid, "تأیید ذخیره زبان ناموفق بود؛ دوباره انتخاب کنید.", nil)
				b.sendLanguagePicker(token, uid, 0)
				return
			}
			u = savedUser
			b.continueOnboarding(token, u, msgID, st, isAdm)
			return
		}
		if data == "mb:fj:check" {
			if !b.checkForceJoin(token, uid, st) {
				b.sendForceJoinGate(token, uid, msgID, st)
				return
			}
			b.continueOnboarding(token, u, msgID, st, isAdm)
			return
		}
		if data == "mb:rules:accept" {
			_ = b.store.AcceptUserRules(b.botID, uid)
			u.RulesAccepted = true
			b.continueOnboarding(token, u, msgID, st, isAdm)
			return
		}
		liteCB := b.isLiteFor(u, st)
		if !isAdm && (!liteCB || liteActionAllowed("force_join", st)) && !b.checkForceJoin(token, uid, st) {
			b.sendForceJoinGate(token, uid, msgID, st)
			return
		}
		if !isAdm && st.RulesEnabled && !u.RulesAccepted && (!liteCB || liteActionAllowed("rules", st)) {
			b.render(token, uid, msgID, b.bt(st, u, "rules"), [][]map[string]string{{btn(b.btRaw(st, "rules_accept_btn"), "mb:rules:accept")}})
			return
		}
		if strings.HasPrefix(data, "ab:") {
			admOp, _ := b.resolveAdminOperator(uid, st)
			b.handleAdminBotCallback(token, u, msgID, data, admOp, st)
			return
		}
		b.handleCallback(token, u, msgID, data, admObj, st)
		return
	}

	msg, ok := upd["message"].(map[string]any)
	if !ok {
		return
	}
	if chatObj, cok := msg["chat"].(map[string]any); cok {
		if ctype, _ := chatObj["type"].(string); ctype == "group" || ctype == "supergroup" {
			b.handleGroupMessage(token, st, msg)
			return
		}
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
	if isNewUser {
		uHandle := "ندارد"
		if strings.TrimSpace(uname) != "" {
			uHandle = "@" + strings.TrimPrefix(strings.TrimSpace(uname), "@")
		}
		b.LogOpsTopic("other", fmt.Sprintf(
			"🎉 <b>یک کاربر جدید ربات را استارت کرد</b>\n────────────────────\n▪ نام: <b>%s</b>\n▪ یوزرنیم: <code>%s</code>\n▪ آیدی عددی: <code>%d</code>",
			esc(fname), esc(uHandle), uid,
		))
	}
	if shared, sok := msg["chat_shared"].(map[string]any); sok {
		b.handleChatShared(token, u, st, shared)
		return
	}
	admObj, isAdm := b.resolveAdmin(uid, st)
	admOp, isOp := b.resolveAdminOperator(uid, st)
	adminBotActive := isOp && db.BoolVal(st.AdminBotEnabled, true)
	if adminBotActive {
		isAdm = true
		if admObj == nil {
			admObj = &db.TGAdmin{
				BotID: b.botID, TelegramID: uid, Name: admOp.Name,
				SuperAdmin: admOp.SuperAdmin, CanPayments: admOp.CanPayments,
				CanOrders: admOp.CanOrders, CanUsers: admOp.CanUsers, CanBroadcast: admOp.CanBroadcast,
			}
		}
	}
	if u.Blocked && !isAdm {
		b.sendKB(token, uid, b.bt(st, u, "user_blocked"), nil)
		return
	}
	if st.MaintenanceMode && !isAdm {
		b.sendKB(token, uid, b.bt(st, u, "maintenance"), nil)
		return
	}

	text, _ := msg["text"].(string)
	caption, _ := msg["caption"].(string)
	receiptFileID, receiptType := extractTelegramMediaFileID(msg)
	hasPhoto := receiptFileID != ""
	text = strings.TrimSpace(text)
	customEmoIDs := extractCustomEmojiIDs(msg)

	pendingStartBind := ""
	startBuyProdID := int64(0)
	startOpenShop := false
	startGiftCode := ""
	if strings.HasPrefix(strings.ToLower(text), "/start ") {
		arg := strings.TrimSpace(text[7:])
		if strings.HasPrefix(arg, "bind_") {
			pendingStartBind = strings.TrimSpace(strings.TrimPrefix(arg, "bind_"))
		} else if strings.HasPrefix(arg, "gift_") {
			startGiftCode = strings.TrimSpace(strings.TrimPrefix(arg, "gift_"))
		} else if strings.EqualFold(arg, "shop") {
			startOpenShop = true
		} else if strings.HasPrefix(arg, "buy_") {
			if pid, perr := strconv.ParseInt(strings.TrimPrefix(arg, "buy_"), 10, 64); perr == nil && pid > 0 {
				startBuyProdID = pid
			}
		} else if strings.HasPrefix(arg, "ref_") && isNewUser {
			if refID, rerr := strconv.ParseInt(strings.TrimPrefix(arg, "ref_"), 10, 64); rerr == nil && refID > 0 && refID != uid {
				// Defer crediting referral bonus until force-join & rules gates are satisfied.
				b.setPendingRef(uid, refID)
			}
		}
	}

	liteMsg := b.isLiteFor(u, st)
	if !isAdm && (!liteMsg || liteActionAllowed("force_join", st)) && !b.checkForceJoin(token, uid, st) {
		if pendingStartBind != "" {
			b.setPendingBind(uid, pendingStartBind)
		}
		b.sendForceJoinGate(token, uid, 0, st)
		return
	}
	if !isAdm && st.RulesEnabled && !u.RulesAccepted && (!liteMsg || liteActionAllowed("rules", st)) {
		if pendingStartBind != "" {
			b.setPendingBind(uid, pendingStartBind)
		}
		b.sendKB(token, uid, b.bt(st, u, "rules"), [][]map[string]string{{btn(b.btRaw(st, "rules_accept_btn"), "mb:rules:accept")}})
		return
	}
	b.applyPendingReferral(u, st)

	if pendingStartBind != "" {
		b.setState(uid, nil)
		b.setAdminWiz(uid, nil)
		b.completeServiceBind(token, u, 0, pendingStartBind, st, isAdm)
		return
	}
	if startGiftCode != "" {
		b.setState(uid, nil)
		b.processGiftCodeInput(token, u, 0, startGiftCode, st)
		return
	}
	if startOpenShop && !adminBotActive {
		b.setState(uid, nil)
		b.showCategories(token, u, 0, st)
		return
	}
	if startBuyProdID > 0 && !adminBotActive {
		b.setState(uid, nil)
		b.showProductDetail(token, u, 0, startBuyProdID, st)
		return
	}

	if strings.HasPrefix(text, "/") {
		b.setState(uid, nil)
		b.setAdminWiz(uid, nil)
		cmd := strings.ToLower(strings.Fields(text)[0])
		if at := strings.Index(cmd, "@"); at > 0 {
			cmd = cmd[:at]
		}
		if adminBotActive {
			switch cmd {
			case "/lang", "/language":
				b.sendLanguagePicker(token, uid, 0)
			case "/hidekb", "/hide", "/clearkb":
				b.removeReplyKeyboard(token, uid, true)
				b.sendKB(token, uid, b.tr(u, "✓ کیبورد پایین بسته شد.", "✓ Bottom keyboard hidden."), [][]map[string]string{{btn(b.tr(u, "‹ منوی ربات ادمین", "‹ Admin Menu"), "ab:home")}})
			default:
				b.showAdminBotHomeOpts(token, u, 0, admOp, st, true)
			}
			return
		}
		switch cmd {
		case "/hidekb", "/hide", "/clearkb":
			b.handleHideReplyKeyboard(token, u, st)
		case "/shop":
			b.handleCallback(token, u, 0, "mb:shop", admObj, st)
		case "/lookup", "/check", "/estelam":
			b.handleCallback(token, u, 0, "mb:lookup", admObj, st)
		case "/orders":
			b.handleCallback(token, u, 0, "mb:orders", admObj, st)
		case "/wallet":
			b.handleCallback(token, u, 0, "mb:wallet", admObj, st)
		case "/support":
			b.handleCallback(token, u, 0, "mb:support", admObj, st)
		case "/profile", "/account":
			b.handleCallback(token, u, 0, "mb:profile", admObj, st)
		case "/help", "/tutorial":
			b.handleCallback(token, u, 0, "mb:help", admObj, st)
		case "/welcome":
			b.handleCallback(token, u, 0, "mb:welcome", admObj, st)
		case "/invite":
			b.handleCallback(token, u, 0, "mb:invite", admObj, st)
		case "/referral":
			b.handleCallback(token, u, 0, "mb:ref", admObj, st)
		case "/agent":
			b.handleCallback(token, u, 0, "mb:agent", admObj, st)
		case "/status":
			b.handleCallback(token, u, 0, "mb:status", admObj, st)
		case "/wheel":
			b.handleCallback(token, u, 0, "mb:wheel", admObj, st)
		case "/quickapp":
			b.handleCallback(token, u, 0, "mb:quickapp:menu", admObj, st)
		case "/rules":
			b.handleCallback(token, u, 0, "mb:rules", admObj, st)
		case "/lang", "/language":
			if !isAdm && liteMsg && !liteActionAllowed("lang", st) {
				b.sendWelcomeMenu(token, u, 0, st, false)
				return
			}
			b.sendLanguagePicker(token, uid, 0)
		case "/activate":
			arg := strings.TrimSpace(strings.TrimPrefix(text, strings.Fields(text)[0]))
			if arg == "" {
				b.sendKB(token, uid, "برای فعال‌سازی ربات ادمین، کد فعال‌سازی یکتای خود را همراه دستور ارسال کنید:\n<code>/activate ADM-XXXX-XXXX</code>", nil)
				return
			}
			if !b.allowBotAction(uid, "adm_act", 5, 15*time.Minute) {
				b.sendKB(token, uid, "✕ تعداد تلاش‌های فعال‌سازی بیش از حد مجاز است. لطفاً چند دقیقه دیگر دوباره تلاش کنید.", nil)
				return
			}
			op, aerr := b.store.ActivateAdminOperator(b.botID, arg, uid)
			if aerr != nil {
				b.sendKB(token, uid, "✕ "+esc(aerr.Error()), nil)
				return
			}
			b.store.AddAuditLog(b.botID, op.Name, "adminbot.activate", fmt.Sprintf("TG %d activated via %s", uid, arg), "telegram")
			b.LogOpsTopic("other", fmt.Sprintf("⚙️ <b>اپراتور ربات ادمین فعال شد</b>\n▪ نام: <b>%s</b> | آیدی: <code>%d</code>", esc(op.Name), uid))
			b.showAdminBotHome(token, u, 0, op, st)
		case "/admin":
			arg := strings.TrimSpace(strings.TrimPrefix(text, strings.Fields(text)[0]))
			if arg != "" && admObj == nil {
				if !b.allowBotAction(uid, "adm_act", 5, 15*time.Minute) {
					b.sendKB(token, uid, "✕ تعداد تلاش‌های فعال‌سازی بیش از حد مجاز است.", nil)
					return
				}
				if op, aerr := b.store.ActivateAdminOperator(b.botID, arg, uid); aerr == nil {
					b.store.AddAuditLog(b.botID, op.Name, "adminbot.activate", fmt.Sprintf("TG %d activated via /admin", uid), "telegram")
					b.showAdminBotHome(token, u, 0, op, st)
					return
				}
			}
			if admOp, ok := b.resolveAdminOperator(uid, st); ok && db.BoolVal(st.AdminBotEnabled, true) {
				b.showAdminBotHomeOpts(token, u, 0, admOp, st, true)
			} else if admObj != nil {
				b.handleCallback(token, u, 0, "mb:admin", admObj, st)
			} else {
				b.sendWelcomeMenu(token, u, 0, st, false)
			}
		default:
			if admOp, ok := b.resolveAdminOperator(uid, st); ok && db.BoolVal(st.AdminBotEnabled, true) {
				b.showAdminBotHomeOpts(token, u, 0, admOp, st, true)
				return
			}
			if isAdm {
				b.handleCallback(token, u, 0, "mb:admin", admObj, st)
				return
			}
			if db.BoolVal(st.ShowLang, false) && !u.LangChosen && (!liteMsg || liteActionAllowed("lang", st)) {
				b.sendLanguagePicker(token, uid, 0)
				return
			}
			if isNewUser && strings.TrimSpace(st.FirstWelcomeText) != "" {
				b.sendKB(token, uid, b.bt(st, u, "first_welcome"), nil)
			}
			b.sendWelcomeMenu(token, u, 0, st, false)
		}
		return
	}

	// Strict Admin-Only message & reply-keyboard router: admins NEVER touch customer MenuButtons or sendMainMenu!
	if adminBotActive {
		if cbData, ok := b.lookupReplyAction(uid, text); ok {
			b.ensureInlineNoReplyKB(token, uid, st, true)
			if strings.HasPrefix(cbData, "ab:") {
				if cbData == "ab:home" || cbData == "ab:cl:refresh" {
					b.setAdminWiz(uid, nil)
				}
				b.handleAdminBotCallback(token, u, 0, cbData, admOp, st)
				return
			}
			if strings.HasPrefix(cbData, "mb:adm:") || strings.HasPrefix(cbData, "mb:lang:") || cbData == "mb:admin" {
				b.setAdminWiz(uid, nil)
				b.handleCallback(token, u, 0, cbData, admObj, st)
				return
			}
			b.showAdminBotHome(token, u, 0, admOp, st)
			return
		}
		if cbData, ok := b.matchAdminBotButton(text, u, admOp, st); ok {
			b.ensureInlineNoReplyKB(token, uid, st, true)
			b.setAdminWiz(uid, nil)
			if strings.HasPrefix(cbData, "ab:") {
				b.handleAdminBotCallback(token, u, 0, cbData, admOp, st)
			} else {
				b.handleCallback(token, u, 0, cbData, admObj, st)
			}
			return
		}
		if aw := b.getAdminWiz(uid); aw != nil {
			if strings.HasPrefix(aw.Step, "adm_tut_") {
				tfid, tmt := extractTutorialMediaFileID(msg)
				richTxt := applyCustomEmojiTags(text, msg)
				richCap := applyCaptionCustomEmojiTags(caption, msg)
				b.handleAdminTutorialWizardInput(token, u, aw, richTxt, richCap, tfid, tmt, st)
				return
			}
			inTxt := text
			if aw.Step == "adm_set_val" && isRichTextSettingKey(aw.SetKey) {
				inTxt = applyCustomEmojiTags(text, msg)
			}
			b.handleAdminWizardInput(token, u, userMsgID, aw, inTxt, customEmoIDs, admOp, st)
			return
		}
		if active := b.getState(uid); active != nil {
			b.handleWizardInput(token, u, userMsgID, active, text, caption, hasPhoto, receiptFileID, receiptType, st)
			return
		}
		b.showAdminBotHome(token, u, 0, admOp, st)
		return
	}

	// Dynamic MenuButton dispatch for Reply Keyboard taps (enforcing LiteMode & button enabled state)
	menuActEnabled := func(act string) bool {
		if len(st.MenuButtons) == 0 {
			return true
		}
		foundAny := false
		for _, mb := range st.MenuButtons {
			if strings.EqualFold(mb.Action, act) {
				foundAny = true
				if mb.Enabled {
					return true
				}
			}
		}
		return !foundAny
	}
	for _, mb := range st.MenuButtons {
		if !mb.Enabled {
			continue
		}
		if (mb.AdminOnly || mb.Action == "admin") && admObj == nil {
			continue
		}
		if liteMsg && admObj == nil && !liteActionAllowed(mb.Action, st) {
			continue
		}
		disp := menuBtnDisplay(mb)
		if disp != "" && text == disp {
			b.ensureInlineNoReplyKB(token, uid, st, true)
			b.setState(uid, nil)
			b.execMenuButton(token, u, 0, mb, admObj, st)
			return
		}
	}

	switch text {
	case "استعلام سرویس":
		if menuActEnabled("lookup") {
			b.setState(uid, nil)
			b.handleCallback(token, u, 0, "mb:lookup", admObj, st)
			return
		}
	case st.BtnShop, "خرید سرویس":
		if menuActEnabled("shop") {
			b.setState(uid, nil)
			b.handleCallback(token, u, 0, "mb:shop", admObj, st)
			return
		}
	case st.BtnOrders:
		if menuActEnabled("orders") {
			b.setState(uid, nil)
			b.handleCallback(token, u, 0, "mb:orders", admObj, st)
			return
		}
	case st.BtnWallet:
		if menuActEnabled("wallet") {
			b.setState(uid, nil)
			b.handleCallback(token, u, 0, "mb:wallet", admObj, st)
			return
		}
	case st.BtnTrial:
		if menuActEnabled("trial") {
			b.setState(uid, nil)
			b.handleCallback(token, u, 0, "mb:trial", admObj, st)
			return
		}
	case st.BtnReferral:
		if menuActEnabled("referral") {
			b.setState(uid, nil)
			b.handleCallback(token, u, 0, "mb:ref", admObj, st)
			return
		}
	case st.BtnWheel:
		if menuActEnabled("wheel") {
			b.setState(uid, nil)
			b.handleCallback(token, u, 0, "mb:wheel", admObj, st)
			return
		}
	case st.BtnSupport:
		if menuActEnabled("support") {
			b.setState(uid, nil)
			b.handleCallback(token, u, 0, "mb:support", admObj, st)
			return
		}
	case st.BtnHelp:
		if menuActEnabled("help") {
			b.setState(uid, nil)
			b.handleCallback(token, u, 0, "mb:help", admObj, st)
			return
		}
	case "≡ پنل مدیریت ادمین", "⚙️ پنل مدیریت ادمین":
		if admObj != nil {
			b.setState(uid, nil)
			b.handleCallback(token, u, 0, "mb:admin", admObj, st)
			return
		}
	}
	for _, cb := range st.CustomButtons {
		if strings.TrimSpace(cb.Label) != "" && text == strings.TrimSpace(cb.Label) {
			b.ensureInlineNoReplyKB(token, uid, st, true)
			b.setState(uid, nil)
			if cb.Kind == "url" && strings.TrimSpace(cb.Value) != "" {
				um := ubtnS("▸ باز کردن لینک", strings.TrimSpace(cb.Value), cb.Style, db.BoolVal(st.ColoredButtons, true))
				if ce := strings.TrimSpace(cb.CustomEmojiID); ce != "" {
					um["icon_custom_emoji_id"] = ce
				}
				b.sendKB(token, uid, fmt.Sprintf("<b>%s</b>\nبرای باز کردن لینک روی دکمه زیر بزنید:", esc(cb.Label)), [][]map[string]string{{um}})
			} else {
				b.sendKB(token, uid, b.expandVars(cb.Value, u, st), [][]map[string]string{{btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
			}
			return
		}
	}

	// Direct activation by pasting ADM-XXXX-XXXX code
	if !isAdm && strings.HasPrefix(strings.ToUpper(text), "ADM-") && len(text) <= 24 {
		if b.allowBotAction(uid, "adm_act", 5, 15*time.Minute) {
			if op, aerr := b.store.ActivateAdminOperator(b.botID, text, uid); aerr == nil {
				b.store.AddAuditLog(b.botID, op.Name, "adminbot.activate", fmt.Sprintf("TG %d activated via code", uid), "telegram")
				b.showAdminBotHome(token, u, 0, op, st)
				return
			}
		}
	}

	// Dynamic Reply Keyboard button dispatch (changes bottom keyboard on every click!)
	if cbData, ok := b.lookupReplyAction(uid, text); ok {
		b.ensureInlineNoReplyKB(token, uid, st, true)
		if strings.HasPrefix(cbData, "ab:") {
			if cbData == "ab:home" || cbData == "ab:cl:refresh" {
				b.setAdminWiz(uid, nil)
			}
			admOp, _ := b.resolveAdminOperator(uid, st)
			b.handleAdminBotCallback(token, u, 0, cbData, admOp, st)
			return
		}
		if cbData == "mb:home" || cbData == "mb:shop" || cbData == "mb:wallet" || cbData == "mb:orders" || cbData == "mb:support" || strings.HasPrefix(cbData, "mb:ord:") || strings.HasPrefix(cbData, "mb:prod:") {
			b.setState(uid, nil)
		}
		if cbData == "mb:fj:check" {
			if !b.checkForceJoin(token, uid, st) {
				b.sendForceJoinGate(token, uid, 0, st)
				return
			}
			b.continueOnboarding(token, u, 0, st, isAdm)
			return
		}
		if cbData == "mb:rules:accept" {
			_ = b.store.AcceptUserRules(b.botID, uid)
			u.RulesAccepted = true
			b.continueOnboarding(token, u, 0, st, isAdm)
			return
		}
		b.handleCallback(token, u, 0, cbData, admObj, st)
		return
	}

	if aw := b.getAdminWiz(uid); aw != nil {
		if admOp, ok := b.resolveAdminOperator(uid, st); ok {
			inTxt := text
			if aw.Step == "adm_set_val" && isRichTextSettingKey(aw.SetKey) {
				inTxt = applyCustomEmojiTags(text, msg)
			}
			b.handleAdminWizardInput(token, u, userMsgID, aw, inTxt, customEmoIDs, admOp, st)
			return
		}
	}

	if active := b.getState(uid); active != nil {
		b.handleWizardInput(token, u, userMsgID, active, text, caption, hasPhoto, receiptFileID, receiptType, st)
		return
	}

	b.sendMainMenu(token, u, 0, st, isAdm)
}

func (b *Bot) needsCustomName(st db.Settings) bool {
	m := strings.ToLower(strings.TrimSpace(st.ClientCreateMode))
	if m == "auto" {
		return false
	}
	if m == "ask" || m == "ask_or_auto" {
		return true
	}
	return st.UsernamePattern == "custom_user" || st.UsernamePattern == "custom_user_rand"
}

func (b *Bot) customNamePromptKB(st db.Settings, backCB string) [][]map[string]string {
	colOn := db.BoolVal(st.ColoredButtons, true)
	var kb [][]map[string]string
	if strings.ToLower(strings.TrimSpace(st.ClientCreateMode)) == "ask_or_auto" {
		kb = append(kb, []map[string]string{btnS("⚡ ساخت با نام خودکار", "mb:cname:auto", "primary", colOn)})
	}
	kb = append(kb, []map[string]string{btn("‹ انصراف", backCB)})
	return kb
}

func (b *Bot) handleCallback(token string, u *db.User, msgID int64, data string, adm *db.TGAdmin, st db.Settings) {
	isAdmin := adm != nil
	uid := u.ID
	colOn := db.BoolVal(st.ColoredButtons, true)

	if !isAdmin && b.isLiteFor(u, st) {
		if reqFeat := liteCallbackFeature(data); reqFeat != "" {
			allowed := liteActionAllowed(reqFeat, st)
			if !allowed && reqFeat == "wallet" && strings.HasPrefix(data, "mb:topup:card") && liteActionAllowed("topup_card", st) {
				allowed = true
			}
			if !allowed && reqFeat == "orders" && strings.HasPrefix(data, "mb:ord:") && liteActionAllowed("lookup", st) {
				if _, nerr := strconv.ParseInt(strings.TrimPrefix(data, "mb:ord:"), 10, 64); nerr == nil {
					allowed = true
				}
			}
			if !allowed {
				b.sendMainMenu(token, u, msgID, st, false)
				return
			}
		}
	}

	switch {
	case data == "mb:hidekb":
		b.handleHideReplyKeyboard(token, u, st)
		return
	case data == "mb:lookup":
		b.startServiceLookup(token, u, msgID, st)
		return
	case strings.HasPrefix(data, "mb:op:"):
		idx, _ := strconv.Atoi(strings.TrimPrefix(data, "mb:op:"))
		if idx >= 0 && idx < len(st.MenuButtons) {
			mb := st.MenuButtons[idx]
			liteActive := st.LiteMode || (u != nil && u.LiteMode)
			if !mb.Enabled || ((mb.AdminOnly || mb.Action == "admin") && !isAdmin) || (mb.Action != "submenu" && liteActive && !isAdmin && !liteActionAllowed(mb.Action, st)) {
				b.sendMainMenu(token, u, msgID, st, isAdmin)
				return
			}
			b.setState(uid, nil)
			if mb.Action == "submenu" {
				b.showClientSubmenu(token, u, msgID, idx, mb, isAdmin, st)
				return
			}
			b.execMenuButton(token, u, msgID, mb, adm, st)
			return
		}
		b.sendMainMenu(token, u, msgID, st, isAdmin)

	case strings.HasPrefix(data, "mb:sub:"):
		parts := strings.Split(strings.TrimPrefix(data, "mb:sub:"), ":")
		if len(parts) == 1 {
			pIdx, _ := strconv.Atoi(parts[0])
			if pIdx >= 0 && pIdx < len(st.MenuButtons) && st.MenuButtons[pIdx].Action == "submenu" && st.MenuButtons[pIdx].Enabled {
				b.showClientSubmenu(token, u, msgID, pIdx, st.MenuButtons[pIdx], isAdmin, st)
				return
			}
		} else if len(parts) == 2 {
			pIdx, _ := strconv.Atoi(parts[0])
			cIdx, _ := strconv.Atoi(parts[1])
			if pIdx >= 0 && pIdx < len(st.MenuButtons) && st.MenuButtons[pIdx].Action == "submenu" && st.MenuButtons[pIdx].Enabled {
				parent := st.MenuButtons[pIdx]
				if cIdx >= 0 && cIdx < len(parent.Children) {
					ch := parent.Children[cIdx]
					liteActive := st.LiteMode || (u != nil && u.LiteMode)
					if !ch.Enabled || ch.Action == "submenu" || ((ch.AdminOnly || ch.Action == "admin") && !isAdmin) || (liteActive && !isAdmin && !liteActionAllowed(ch.Action, st)) {
						b.showClientSubmenu(token, u, msgID, pIdx, parent, isAdmin, st)
						return
					}
					b.setState(uid, nil)
					b.execMenuButton(token, u, msgID, ch, adm, st)
					return
				}
			}
		}
		b.sendMainMenu(token, u, msgID, st, isAdmin)

	case data == "mb:lang:pick":
		b.sendLanguagePicker(token, uid, msgID)

	case data == "mb:lang:fa" || data == "mb:lang:en":
		lang := "fa"
		if data == "mb:lang:en" {
			lang = "en"
		}
		if err := b.store.SetUserLang(b.botID, uid, lang); err != nil {
			b.sendKB(token, uid, "ذخیره زبان انجام نشد؛ لطفاً دوباره انتخاب کنید.", nil)
			b.sendLanguagePicker(token, uid, 0)
			return
		}
		if savedUser, err := b.store.GetUser(b.botID, uid); err == nil && savedUser != nil {
			u = savedUser
		}
		if admOp, ok := b.resolveAdminOperator(uid, st); ok && db.BoolVal(st.AdminBotEnabled, true) {
			b.showAdminBotHome(token, u, msgID, admOp, st)
			return
		}
		b.sendMainMenu(token, u, msgID, st, isAdmin)

	case data == "mb:home":
		b.setState(uid, nil)
		b.sendMainMenu(token, u, msgID, st, isAdmin)

	case data == "mb:shop":
		b.setState(uid, nil)
		if b.hasOtherProducts(u) {
			b.showShopSections(token, u, msgID, st)
			return
		}
		b.showCategories(token, u, msgID, st)

	case data == "mb:shop:vpn":
		b.setState(uid, nil)
		b.showCategoriesByGroup(token, u, msgID, "vpn", st)

	case data == "mb:shop:other":
		b.setState(uid, nil)
		b.showCategoriesByGroup(token, u, msgID, "other", st)

	case strings.HasPrefix(data, "mb:cat:"):
		parts := strings.Split(strings.TrimPrefix(data, "mb:cat:"), ":")
		cid, _ := strconv.ParseInt(parts[0], 10, 64)
		if len(parts) >= 2 && (parts[1] == "vpn" || parts[1] == "other") {
			b.showProductsFiltered(token, u, msgID, cid, parts[1], st)
		} else {
			b.showProducts(token, u, msgID, cid, st)
		}

	case strings.HasPrefix(data, "mb:prod:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:prod:"), 10, 64)
		b.showProductDetail(token, u, msgID, pid, st)

	case data == "mb:custom:start":
		if !b.isCustomPlanAllowedForUser(u, st) {
			b.showCategories(token, u, msgID, st)
			return
		}
		perGB, perDay, _, _ := b.userCustomRates(u, st)
		if st.AllowCustomVolume {
			b.setState(uid, &tgState{Step: "custom_gb", CustomDays: 30, MenuMsgID: msgID})
			b.render(token, uid, msgID, b.bt(st, u, "custom_plan_gb",
				"{price}", strconv.FormatInt(perGB, 10),
				"{min}", strconv.Itoa(st.MinCustomGB),
				"{max}", strconv.Itoa(st.MaxCustomGB),
			), [][]map[string]string{{btn("× انصراف", "mb:shop")}})
		} else {
			b.setState(uid, &tgState{Step: "custom_days", CustomGB: 50, MenuMsgID: msgID})
			b.render(token, uid, msgID, b.bt(st, u, "custom_plan_days",
				"{price}", strconv.FormatInt(perDay, 10),
				"{min}", strconv.Itoa(st.MinCustomDays),
				"{max}", strconv.Itoa(st.MaxCustomDays),
			), [][]map[string]string{{btn("× انصراف", "mb:shop")}})
		}

	case strings.HasPrefix(data, "mb:custom:pay:"):
		if !b.isCustomPlanAllowedForUser(u, st) {
			return
		}
		parts := strings.Split(strings.TrimPrefix(data, "mb:custom:pay:"), ":")
		if len(parts) != 2 {
			return
		}
		gb, _ := strconv.Atoi(parts[0])
		days, _ := strconv.Atoi(parts[1])
		if !st.AllowCustomVolume {
			gb = 50
		}
		if !st.AllowCustomDuration {
			days = 30
		}
		if gb < 1 || gb > 10000 || days < 1 || days > 3650 ||
			(st.AllowCustomVolume && (gb < st.MinCustomGB || gb > st.MaxCustomGB)) ||
			(st.AllowCustomDuration && (days < st.MinCustomDays || days > st.MaxCustomDays)) {
			b.render(token, uid, msgID, "✕ مقادیر حجم یا مدت انتخاب‌شده خارج از بازه مجاز است.", [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
			return
		}
		if b.needsCustomNameForUser(u, st) {
			b.setState(uid, &tgState{Step: "custom_name", BuyMethod: "custom_plan", CustomGB: gb, CustomDays: days, MenuMsgID: msgID})
			b.render(token, uid, msgID, b.bt(st, u, "custom_name_prompt"), b.customNamePromptKB(st, "mb:shop"))
			return
		}
		b.finishCustomPlanBuy(token, u, msgID, gb, days, "", st)

	case strings.HasPrefix(data, "mb:coupon:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:coupon:"), 10, 64)
		if p, perr := b.store.GetProduct(pid); perr != nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
			return
		}
		b.setState(uid, &tgState{Step: "coupon_code", ProductID: pid, MenuMsgID: msgID})
		b.render(token, uid, msgID, b.bt(st, u, "coupon_prompt"), [][]map[string]string{
			{btn("‹ بازگشت به محصول", fmt.Sprintf("mb:prod:%d", pid))},
		})

	case data == "mb:cname:auto":
		active := b.getState(uid)
		if active == nil || active.Step != "custom_name" {
			b.sendMainMenu(token, u, msgID, st, isAdmin)
			return
		}
		b.setState(uid, nil)
		switch active.BuyMethod {
		case "custom_plan":
			b.finishCustomPlanBuy(token, u, msgID, active.CustomGB, active.CustomDays, "", st)
		case "card":
			b.startCardPayment(token, u, msgID, active.ProductID, 0, "", st)
		case "crypto":
			b.startCryptoPayment(token, u, msgID, active.ProductID, 0, "", st)
		case "stars":
			b.startStarsPayment(token, u, msgID, active.ProductID, "", st)
		default:
			b.buyWithWallet(token, u, msgID, active.ProductID, "")
		}

	case strings.HasPrefix(data, "mb:buy:wallet:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:buy:wallet:"), 10, 64)
		if p, perr := b.store.GetProduct(pid); perr == nil && p.BotID == b.botID && b.isProductAllowedForUser(u, p, st) && p.Kind == "vpn_3xui" && b.needsCustomNameForUser(u, st) {
			b.setState(uid, &tgState{Step: "custom_name", ProductID: pid, BuyMethod: "wallet", MenuMsgID: msgID})
			b.render(token, uid, msgID, "<b>▸ نام دلخواه کانفیگ</b>\n────────────────────\nنام انگلیسی دلخواه برای سرویس خود ارسال کنید (مثلاً <code>myvpn</code>):", b.customNamePromptKB(st, fmt.Sprintf("mb:prod:%d", pid)))
			return
		}
		b.buyWithWallet(token, u, msgID, pid, "")

	case strings.HasPrefix(data, "mb:mlic:"):
		b.handleMLicenseOrderCallback(token, u, msgID, data, st)

	case strings.HasPrefix(data, "mb:pay:check:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:pay:check:"), 10, 64)
		b.handleActiveSMSMatchCheck(token, u, msgID, pid, st)

	case strings.HasPrefix(data, "mb:buy:card:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:buy:card:"), 10, 64)
		p, perr := b.store.GetProduct(pid)
		if perr != nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
			b.render(token, uid, msgID, b.bt(st, u, "product_unavailable"), [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
			return
		}
		if p.Kind == "digital_stock" && p.StockAvail <= 0 {
			b.render(token, uid, msgID, b.bt(st, u, "product_out_of_stock"), [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
			return
		}
		if p.Kind == "vpn_3xui" && b.needsCustomNameForUser(u, st) {
			b.setState(uid, &tgState{Step: "custom_name", ProductID: pid, BuyMethod: "card", MenuMsgID: msgID})
			b.render(token, uid, msgID, b.bt(st, u, "custom_name_prompt"), b.customNamePromptKB(st, fmt.Sprintf("mb:prod:%d", pid)))
			return
		}
		b.startCardPayment(token, u, msgID, pid, 0, "", st)

	case strings.HasPrefix(data, "mb:buy:crypto:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:buy:crypto:"), 10, 64)
		p, perr := b.store.GetProduct(pid)
		if perr != nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
			b.render(token, uid, msgID, b.bt(st, u, "product_unavailable"), [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
			return
		}
		if p.Kind == "digital_stock" && p.StockAvail <= 0 {
			b.render(token, uid, msgID, b.bt(st, u, "product_out_of_stock"), [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
			return
		}
		if p.Kind == "vpn_3xui" && b.needsCustomNameForUser(u, st) {
			b.setState(uid, &tgState{Step: "custom_name", ProductID: pid, BuyMethod: "crypto", MenuMsgID: msgID})
			b.render(token, uid, msgID, b.bt(st, u, "custom_name_prompt"), b.customNamePromptKB(st, fmt.Sprintf("mb:prod:%d", pid)))
			return
		}
		b.startCryptoPayment(token, u, msgID, pid, 0, "", st)

	case strings.HasPrefix(data, "mb:buy:stars:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:buy:stars:"), 10, 64)
		p, perr := b.store.GetProduct(pid)
		if perr != nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
			b.render(token, uid, msgID, b.bt(st, u, "product_unavailable"), [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
			return
		}
		if p.Kind == "digital_stock" && p.StockAvail <= 0 {
			b.render(token, uid, msgID, b.bt(st, u, "product_out_of_stock"), [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
			return
		}
		if p.Kind == "vpn_3xui" && b.needsCustomNameForUser(u, st) {
			b.setState(uid, &tgState{Step: "custom_name", ProductID: pid, BuyMethod: "stars", MenuMsgID: msgID})
			b.render(token, uid, msgID, b.bt(st, u, "custom_name_prompt"), b.customNamePromptKB(st, fmt.Sprintf("mb:prod:%d", pid)))
			return
		}
		b.startStarsPayment(token, u, msgID, pid, "", st)

	case data == "mb:trial":
		b.render(token, uid, msgID, b.bt(st, u, "trial_creating"), nil)
		ord, err := b.fulfiller.ProvisionTrial(b.botID, uid)
		if err != nil {
			b.render(token, uid, msgID, "✕ "+esc(err.Error()), [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
			return
		}
		b.showOrderDetail(token, uid, msgID, ord.ID, true)

	case data == "mb:welcome":
		hdr := b.formatWelcome(u, st)
		wkb := [][]map[string]string{
			{btnS("🛒 فروشگاه و خرید", "mb:shop", "primary", colOn), btn("📘 آموزش اتصال", "mb:help")},
			{btn("📲 افزودن سریع به برنامه", "mb:quickapp:menu"), btn("📜 قوانین", "mb:rules")},
			{btn("‹ منوی اصلی", "mb:home")},
		}
		if st.WelcomePhotoEnabled {
			if banner := b.loadWelcomePhoto(); len(banner) > 0 && len([]rune(hdr)) <= 1000 {
				if msgID > 0 {
					b.deleteMsg(token, uid, msgID)
				}
				if _, err := b.sendPhotoKB(token, uid, "welcome.jpg", banner, hdr, wkb); err == nil {
					return
				}
			}
		}
		if strings.TrimSpace(st.MsgEffectWelcome) != "" && st.MenuMode != "reply" {
			b.sendKBEff(token, uid, hdr, wkb, st.MsgEffectWelcome)
			return
		}
		b.render(token, uid, msgID, hdr, wkb)

	case data == "mb:invite":
		b.mu.Lock()
		botUser := b.botUsername
		b.mu.Unlock()
		link := fmt.Sprintf("https://t.me/%s?start=ref_%d", botUser, uid)
		tpl := strings.TrimSpace(st.InviteText)
		if tpl == "" {
			tpl = "<b>📨 دعوت از دوستان به {brand}</b>\n────────────────────\nلینک زیر را برای دوستانتان بفرستید تا با هر خرید آن‌ها <b>{percent}% پورسانت</b> دریافت کنید:\n\n<code>{link}</code>"
		}
		txt := strings.NewReplacer(
			"{percent}", strconv.Itoa(st.ReferralPercent),
			"{count}", strconv.Itoa(u.ReferralCount),
			"{earned}", strconv.FormatInt(u.ReferralEarningsIRR, 10),
			"{link}", esc(link),
		).Replace(b.expandVars(tpl, u, st))
		shareText := strings.TrimSpace(st.InviteShareText)
		if shareText == "" {
			shareText = fmt.Sprintf("سرویس پرسرعت VPN در %s! با لینک من عضو شو:", st.BrandName)
		}
		shareText = strings.NewReplacer(
			"{brand}", st.BrandName,
			"{name}", u.FullName,
			"{support}", st.SupportUser,
		).Replace(shareText)
		shareURL := "https://t.me/share/url?url=" + url.QueryEscape(link) + "&text=" + url.QueryEscape(shareText)
		b.render(token, uid, msgID, txt, [][]map[string]string{
			{ubtnS("📨 اشتراک‌گذاری مستقیم با دوستان", shareURL, "success", colOn)},
			{btn("👥 آمار زیرمجموعه‌های من", "mb:ref"), btn("‹ منوی اصلی", "mb:home")},
		})

	case data == "mb:ref":
		b.mu.Lock()
		botUser := b.botUsername
		b.mu.Unlock()
		link := fmt.Sprintf("https://t.me/%s?start=ref_%d", botUser, uid)
		lines := []string{
			fmt.Sprintf("▪ درصد پورسانت از هر خرید زیرمجموعه: <b>%d%%</b>", st.ReferralPercent),
			fmt.Sprintf("▪ تعداد کل زیرمجموعه‌های شما: <b>%d نفر</b>", u.ReferralCount),
			fmt.Sprintf("▪ کل درآمد کسب‌شده: <b>%d تومان</b>", u.ReferralEarningsIRR),
		}
		if st.ReferralBonusIRR > 0 {
			lines = append(lines, fmt.Sprintf("▪ پاداش ثابت عضویت هر نفر: <b>%d تومان</b>", st.ReferralBonusIRR))
		}
		if refs, rerr := b.store.ListReferredUsers(b.botID, uid, 6); rerr == nil && len(refs) > 0 {
			lines = append(lines, "▪ آخرین افراد دعوت‌شده:")
			for _, ru := range refs {
				nm := ru.FullName
				if nm == "" {
					nm = fmt.Sprintf("کاربر %d", ru.ID)
				}
				lines = append(lines, fmt.Sprintf("   • %s (%s)", esc(nm), time.Unix(ru.CreatedAt, 0).Format("2006/01/02")))
			}
		}
		txt := b.formatCard(st, "زیرمجموعه‌گیری و درآمد (Affiliate)", lines) + fmt.Sprintf("\n\n%s لینک اختصاصی شما:\n<code>%s</code>", esc(st.MsgBullet), esc(link))
		b.render(token, uid, msgID, txt, [][]map[string]string{
			{btnS("📨 دریافت بنر دعوت از دیگران", "mb:invite", "primary", colOn)},
			{btn("💳 کیف پول من", "mb:wallet"), btn("‹ منوی اصلی", "mb:home")},
		})

	case data == "mb:rules":
		stLine := "▪ وضعیت تایید شما: <b>در انتظار تایید</b>"
		if u.RulesAccepted {
			stLine = "▪ وضعیت تایید شما: <b>تایید شده ✓</b>"
		}
		rTxt := b.formatCard(st, "قوانین و شرایط استفاده", []string{stLine}) + "\n\n" + b.expandVars(st.RulesText, u, st)
		var rkb [][]map[string]string
		if !u.RulesAccepted {
			rkb = append(rkb, []map[string]string{btnS("✓ قوانین را می‌پذیرم", "mb:rules:accept", "success", colOn)})
		}
		rkb = append(rkb, []map[string]string{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")})
		b.render(token, uid, msgID, rTxt, rkb)

	case data == "mb:agent":
		b.showAgentEntry(token, u, msgID, st)

	case data == "mb:agent:top":
		ag := b.store.GetAgentByTelegram(b.botID, uid)
		if ag == nil || !ag.CanReport {
			return
		}
		b.showAgentTop(token, u, msgID, ag, st)

	case data == "mb:status":
		b.showServerStatus(token, u, msgID, st)

	case data == "mb:wheel":
		if !st.WheelEnabled {
			b.render(token, uid, msgID, b.formatCard(st, "گردونه شانس", []string{b.bt(st, u, "wheel_disabled")}), [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
			return
		}
		lastAt := b.store.GetUserLastWheelAt(b.botID, uid)
		cdSec := int64(st.WheelCooldownHours) * 3600
		rem := (lastAt + cdSec) - time.Now().Unix()
		if st.WheelPurchaseMode {
			every := st.WheelEveryPurchases
			if every <= 0 {
				every = 2
			}
			if b.store.WheelSpinsAvailable(b.botID, uid, every) <= 0 {
				paid := b.store.CountPaidOrders(b.botID, uid)
				need := every - (paid % every)
				b.render(token, uid, msgID, b.formatCard(st, "گردونه شانس", []string{
					fmt.Sprintf("▪ با هر <b>%d خرید موفق</b> یک شانس چرخش گردونه هدیه می‌گیرید.", every),
					fmt.Sprintf("▪ <b>%d خرید</b> دیگر تا چرخش بعدی باقی مانده است.", need),
				}), [][]map[string]string{{btnS("◆ رفتن به فروشگاه", "mb:shop", "primary", colOn)}, {btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
				return
			}
			rem = 0
			lastAt = 0
		}
		if lastAt > 0 && rem > 0 {
			hrs := rem / 3600
			mins := (rem % 3600) / 60
			b.render(token, uid, msgID, b.formatCard(st, "گردونه شانس", []string{
				b.bt(st, u, "wheel_cooldown", "{hours}", strconv.FormatInt(hrs, 10), "{mins}", strconv.FormatInt(mins, 10)),
			}), [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
			return
		}
		wLines := []string{
			fmt.Sprintf("▪ هر <b>%d ساعت</b> یک بار شانس خود را امتحان کنید و اعتبار کیف پول برنده شوید!", st.WheelCooldownHours),
			"▪ جوایز این دوره:",
		}
		for _, ln := range strings.Split(st.WheelPrizesText, "\n") {
			parts := strings.Split(strings.TrimSpace(ln), "|")
			if len(parts) >= 2 && strings.TrimSpace(parts[0]) != "" {
				wLines = append(wLines, "   • "+esc(strings.TrimSpace(parts[0])))
			}
		}
		b.render(token, uid, msgID, b.formatCard(st, "گردونه شانس "+esc(st.BrandName), wLines), [][]map[string]string{
			{btnS("🎡 چرخاندن گردونه شانس!", "mb:wheel:spin", "success", colOn)},
			{btn("‹ منوی اصلی", "mb:home")},
		})

	case data == "mb:wheel:spin":
		if !st.WheelEnabled {
			return
		}
		cdSec := int64(st.WheelCooldownHours) * 3600
		var claimed bool
		if st.WheelPurchaseMode {
			every := st.WheelEveryPurchases
			if every <= 0 {
				every = 2
			}
			claimed = b.store.TryClaimWheelPurchaseSpin(b.botID, uid, every)
		} else {
			claimed, _ = b.store.TryClaimWheelSpin(b.botID, uid, time.Now().Unix(), cdSec)
		}
		if !claimed {
			b.handleCallback(token, u, msgID, "mb:wheel", adm, st)
			return
		}
		type wPrize struct {
			Label  string
			Amt    int64
			Weight int64
		}
		var prizes []wPrize
		var totalW int64
		for _, ln := range strings.Split(st.WheelPrizesText, "\n") {
			parts := strings.Split(strings.TrimSpace(ln), "|")
			if len(parts) < 2 {
				continue
			}
			amt, _ := strconv.ParseInt(strings.TrimSpace(parts[1]), 10, 64)
			w := int64(10)
			if len(parts) >= 3 {
				if pw, _ := strconv.ParseInt(strings.TrimSpace(parts[2]), 10, 64); pw > 0 {
					w = pw
				}
			}
			prizes = append(prizes, wPrize{Label: strings.TrimSpace(parts[0]), Amt: amt, Weight: w})
			totalW += w
		}
		if len(prizes) == 0 || totalW <= 0 {
			prizes = []wPrize{{Label: "۵٬۰۰۰ تومان شارژ کیف پول", Amt: 5000, Weight: 1}}
			totalW = 1
		}
		var pick int64
		if rndN, rerr := rand.Int(rand.Reader, big.NewInt(totalW)); rerr == nil && rndN != nil {
			pick = rndN.Int64()
		}
		win := prizes[0]
		var acc int64
		for _, pr := range prizes {
			acc += pr.Weight
			if pick < acc {
				win = pr
				break
			}
		}
		if win.Amt > 0 {
			newBal, _ := b.store.AdjustUserBalance(b.botID, uid, win.Amt)
			b.LogOpsTopic("referrals", fmt.Sprintf(
				"🎁 <b>جایزه گردونه شانس واریز شد</b>\n────────────────────\n▪ کاربر: <b>%s</b> (<code>%d</code>)\n▪ جایزه: <b>%s</b> (+%d تومان)\n▪ موجودی جدید: <b>%d تومان</b>",
				esc(u.FullName), uid, esc(win.Label), win.Amt, newBal,
			))
			winTxt := b.formatCard(st, "تبریک! برنده گردونه شدید", []string{
				b.bt(st, u, "wheel_win", "{prize}", esc(win.Label), "{balance}", strconv.FormatInt(newBal, 10)),
			})
			winKB := [][]map[string]string{
				{btnS("◆ رفتن به فروشگاه", "mb:shop", "primary", colOn)},
				{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")},
			}
			if st.MenuMode != "reply" && strings.TrimSpace(st.MsgEffectWheel) != "" {
				b.sendKBEff(token, uid, winTxt, winKB, st.MsgEffectWheel)
			} else {
				b.render(token, uid, msgID, winTxt, winKB)
			}
		} else {
			b.render(token, uid, msgID, b.bt(st, u, "wheel_lose", "{prize}", esc(win.Label)), [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
		}

	case strings.HasPrefix(data, "mb:cbtn:"):
		idx, _ := strconv.Atoi(strings.TrimPrefix(data, "mb:cbtn:"))
		if idx >= 0 && idx < len(st.CustomButtons) {
			cb := st.CustomButtons[idx]
			b.render(token, uid, msgID, b.expandVars(cb.Value, u, st), [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
			return
		}
		b.sendMainMenu(token, u, msgID, st, isAdmin)

	case data == "mb:help":
		b.showClientTutorialsHome(token, u, msgID, st)

	case strings.HasPrefix(data, "mb:tutid:"):
		tid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:tutid:"), 10, 64)
		b.showClientTutorialItem(token, u, msgID, tid, st)

	case strings.HasPrefix(data, "mb:tut:"):
		osName := strings.TrimPrefix(data, "mb:tut:")
		b.showClientTutorialCategory(token, u, msgID, osName, st)

	case data == "mb:orders":
		b.showOrders(token, uid, msgID)

	case strings.HasPrefix(data, "mb:ord:"):
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:ord:"), 10, 64)
		b.showOrderDetail(token, uid, msgID, oid, false)

	case strings.HasPrefix(data, "mb:ordref:"):
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:ordref:"), 10, 64)
		b.showOrderDetail(token, uid, msgID, oid, true)

	case strings.HasPrefix(data, "mb:cfgs:"):
		stEff := b.effectiveDeliverySettings(u, st)
		if !db.BoolVal(stEff.ClientCanViewConfigs, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:cfgs:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.BotID != b.botID || o.UserID != uid || o.SubURL == "" {
			return
		}
		lines := xui.FetchRawConfigLines(o.SubURL, b.activeProxy(st))
		if len(lines) == 0 {
			b.sendKB(token, uid, b.bt(st, u, "configs_empty"), nil)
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
		stEff := b.effectiveDeliverySettings(u, st)
		if !db.BoolVal(stEff.ClientCanRenew, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:renew:"), 10, 64)
		b.renewOrderWithWallet(token, u, msgID, oid)

	case strings.HasPrefix(data, "mb:addvol:"):
		stEff := b.effectiveDeliverySettings(u, st)
		if !db.BoolVal(stEff.ClientCanAddVolume, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:addvol:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.BotID != b.botID || o.UserID != uid || o.ProductKind != "vpn_3xui" || o.Status != "active" {
			return
		}
		b.setState(uid, &tgState{Step: "add_vol", OrderID: oid, MenuMsgID: msgID})
		perGB, _, _, _ := b.userCustomRates(u, st)
		b.sendKB(token, uid, b.bt(st, u, "add_vol_prompt", "{price}", strconv.FormatInt(perGB, 10), "{balance}", strconv.FormatInt(u.BalanceIRR, 10)), [][]map[string]string{{btn("× انصراف", fmt.Sprintf("mb:ord:%d", oid))}})

	case strings.HasPrefix(data, "mb:adddays:"):
		stEff := b.effectiveDeliverySettings(u, st)
		if !db.BoolVal(stEff.ClientCanAddTime, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:adddays:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.BotID != b.botID || o.UserID != uid || o.ProductKind != "vpn_3xui" || o.Status != "active" {
			return
		}
		b.setState(uid, &tgState{Step: "add_days", OrderID: oid, MenuMsgID: msgID})
		_, perDay, _, _ := b.userCustomRates(u, st)
		b.sendKB(token, uid, b.bt(st, u, "add_days_prompt", "{price}", strconv.FormatInt(perDay, 10), "{balance}", strconv.FormatInt(u.BalanceIRR, 10)), [][]map[string]string{{btn("× انصراف", fmt.Sprintf("mb:ord:%d", oid))}})

	case strings.HasPrefix(data, "mb:revoke:"):
		stEff := b.effectiveDeliverySettings(u, st)
		if !db.BoolVal(stEff.ClientCanRevokeSub, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:revoke:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.BotID != b.botID || o.UserID != uid || o.Status != "active" {
			return
		}
		if _, rerr := b.fulfiller.RevokeOrderSub(oid); rerr != nil {
			b.sendKB(token, uid, "✕ خطا در تغییر لینک اشتراک: <code>"+esc(rerr.Error())+"</code>", nil)
			return
		}
		b.showOrderDetail(token, uid, msgID, oid, true)

	case data == "mb:quickapp:menu":
		if !db.BoolVal(st.QuickAppEnabled, true) {
			b.render(token, uid, msgID, b.formatCard(st, "افزودن سریع به برنامه", []string{b.bt(st, u, "quick_app_disabled")}), [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
			return
		}
		ords, _ := b.store.ListOrders(b.botID, uid, 20)
		var activeSubs []db.Order
		for _, o := range ords {
			if o.SubURL != "" && o.Status == "active" {
				activeSubs = append(activeSubs, o)
			}
		}
		if len(activeSubs) == 0 {
			var ekb [][]map[string]string
			ekb = append(ekb, []map[string]string{btnS("🛒 خرید سرویس جدید", "mb:shop", "primary", colOn)})
			if st.TrialEnabled {
				ekb = append(ekb, []map[string]string{btnS("⚡ دریافت اکانت تست رایگان", "mb:trial", "success", colOn)})
			}
			ekb = append(ekb, []map[string]string{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")})
			b.render(token, uid, msgID, b.formatCard(st, "افزودن سریع سرورها به برنامه", []string{
				b.bt(st, u, "quick_app_no_service"),
			}), ekb)
			return
		}
		if len(activeSubs) == 1 {
			b.handleCallback(token, u, msgID, fmt.Sprintf("mb:quickapp:%d", activeSubs[0].ID), adm, st)
			return
		}
		var skb [][]map[string]string
		for _, o := range activeSubs {
			lbl := fmt.Sprintf("📲 %s · %s", o.OrderCode, o.ProductName)
			skb = append(skb, []map[string]string{btn(lbl, fmt.Sprintf("mb:quickapp:%d", o.ID))})
		}
		skb = append(skb, []map[string]string{btn("‹ منوی اصلی", "mb:home")})
		intro := strings.TrimSpace(st.QuickAppText)
		if intro == "" {
			intro = "سرویس مورد نظر را انتخاب کنید تا دکمه‌های افزودن مستقیم به برنامه نمایش داده شوند:"
		}
		b.render(token, uid, msgID, b.formatCard(st, "افزودن سریع سرورها به برنامه", []string{"▪ " + esc(intro)}), skb)

	case strings.HasPrefix(data, "mb:quickapp:"):
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:quickapp:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.UserID != uid || o.BotID != b.botID || o.SubURL == "" {
			return
		}
		subName := st.BrandName + "-" + o.OrderCode
		var qkb [][]map[string]string
		var fallbackLines []string
		addAppBtn := func(enabled bool, app, key, label, rawDeep string) {
			if !enabled {
				return
			}
			if httpsURL := b.signQuickAppURL(st, app, o.SubURL, subName); httpsURL != "" {
				qkb = append(qkb, []map[string]string{ubtnE(st, key, label, httpsURL)})
			} else {
				fallbackLines = append(fallbackLines, fmt.Sprintf("▪ %s:\n<code>%s</code>", esc(label), esc(rawDeep)))
			}
		}
		encSub := url.QueryEscape(o.SubURL)
		encName := url.PathEscape(subName)
		addAppBtn(db.BoolVal(st.QuickAppV2Box, true), "v2box", "quickapp_v2box", "📦 افزودن به V2Box (آیفون / اندروید / مک)", "v2box://install-sub?url="+encSub+"&name="+encName)
		addAppBtn(db.BoolVal(st.QuickAppIncy, true), "incy", "quickapp_incy", "🛡 افزودن به Incy (آیفون / اندروید)", "incy://add/"+o.SubURL)
		addAppBtn(db.BoolVal(st.QuickAppV2rayNG, true), "v2rayng", "quickapp_v2rayng", "🤖 افزودن به v2rayNG (اندروید)", "v2rayng://install-sub?url="+encSub+"&name="+encName+"#"+encName)
		addAppBtn(db.BoolVal(st.QuickAppNPV, true), "npv", "quickapp_npv", "⚡ افزودن به NPV Tunnel (اندروید / آیفون)", "npvtunnel://import/"+o.SubURL)
		addAppBtn(db.BoolVal(st.QuickAppV2rayTun, true), "v2raytun", "quickapp_v2raytun", "🚀 افزودن به v2RayTun (آیفون / اندروید / ویندوز)", "v2raytun://import/"+encSub)
		addAppBtn(db.BoolVal(st.QuickAppHiddify, true), "hiddify", "quickapp_hiddify", "🌐 افزودن به Hiddify (اندروید/آیفون/ویندوز/مک)", "hiddify://import/"+o.SubURL+"#"+encName)
		addAppBtn(db.BoolVal(st.QuickAppStreisand, true), "streisand", "quickapp_streisand", "🍎 افزودن به Streisand (آیفون)", "streisand://import/"+o.SubURL)
		addAppBtn(db.BoolVal(st.QuickAppHapp, true), "happ", "quickapp_happ", "⚡ افزودن به Happ (اندروید / آیفون)", "happ://add/"+o.SubURL)
		qkb = append(qkb, []map[string]string{btnE(st, "back", "‹ بازگشت به سرویس", fmt.Sprintf("mb:ord:%d", o.ID)), btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home")})
		qIntro := strings.TrimSpace(st.QuickAppText)
		if qIntro == "" {
			qIntro = "برنامه نصب‌شده روی گوشی یا سیستم خود را انتخاب کنید تا لینک اشتراک خودکار وارد شود:"
		}
		cardLines := []string{
			"▪ " + esc(qIntro),
			fmt.Sprintf("▪ سرویس: <b>%s</b>", esc(o.ProductName)),
		}
		if len(fallbackLines) > 0 {
			cardLines = append(cardLines, fmt.Sprintf("▪ لینک اشتراک:\n<code>%s</code>", esc(o.SubURL)))
			cardLines = append(cardLines, fallbackLines...)
		}
		b.sendKB(token, uid, b.formatCard(st, "افزودن سریع سرویس "+esc(o.OrderCode), cardLines), qkb)
		return

	case strings.HasPrefix(data, "mb:delord:ask:"):
		stEff := b.effectiveDeliverySettings(u, st)
		if !db.BoolVal(stEff.ClientCanDeleteService, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:delord:ask:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.BotID != b.botID || o.UserID != uid {
			return
		}
		b.render(token, uid, msgID, b.bt(st, u, "delete_service_confirm", "{service}", esc(o.ProductName), "{code}", esc(o.OrderCode)), [][]map[string]string{
			{btnS("✓ بله، سرویس حذف شود", fmt.Sprintf("mb:delord:yes:%d", o.ID), "danger", colOn)},
			{btn("‹ انصراف و بازگشت", fmt.Sprintf("mb:ord:%d", o.ID))},
		})

	case strings.HasPrefix(data, "mb:delord:yes:"):
		stEff := b.effectiveDeliverySettings(u, st)
		if !db.BoolVal(stEff.ClientCanDeleteService, true) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:delord:yes:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.BotID != b.botID || o.UserID != uid {
			return
		}
		if derr := b.fulfiller.DeleteOrderService(b.botID, oid); derr != nil {
			b.render(token, uid, msgID, "✕ خطا در حذف سرویس: <code>"+esc(derr.Error())+"</code>", [][]map[string]string{{btn("‹ لیست سفارش‌ها", "mb:orders")}})
			return
		}
		b.render(token, uid, msgID, b.bt(st, u, "delete_service_done", "{service}", esc(o.ProductName), "{code}", esc(o.OrderCode)), [][]map[string]string{
			{btn("▪ سرویس‌های من", "mb:orders"), btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")},
		})

	case strings.HasPrefix(data, "mb:resettr:"):
		stEff := b.effectiveDeliverySettings(u, st)
		if !db.BoolVal(stEff.ClientCanResetTraffic, false) {
			return
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:resettr:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.BotID != b.botID || o.UserID != uid || o.Status != "active" {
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
		b.render(token, uid, msgID, b.bt(st, u, "gift_prompt"), [][]map[string]string{
			{btn("‹ بازگشت به کیف پول", "mb:wallet")},
		})

	case strings.HasPrefix(data, "mb:gift:quick:"):
		code := strings.TrimSpace(strings.TrimPrefix(data, "mb:gift:quick:"))
		b.setState(uid, nil)
		b.processGiftCodeInput(token, u, 0, code, st)

	case strings.HasPrefix(data, "mb:gift:use:"):
		parts := strings.Split(strings.TrimPrefix(data, "mb:gift:use:"), ":")
		if len(parts) == 2 {
			gid, _ := strconv.ParseInt(parts[0], 10, 64)
			pid, _ := strconv.ParseInt(parts[1], 10, 64)
			b.setState(uid, nil)
			b.buyWithGiftCard(token, u, msgID, gid, pid, st)
		}

	case data == "mb:topup:card":
		b.showCardTopupModePicker(token, u, msgID, st)

	case data == "mb:topup:card:auto":
		if !st.CardEnabled || !st.SMSAutoApprove || strings.TrimSpace(st.CardNumber) == "" {
			b.showCardTopupModePicker(token, u, msgID, st)
			return
		}
		b.setState(uid, &tgState{Step: "topup_amt", BuyMethod: "card_auto", MenuMsgID: msgID})
		b.render(token, uid, msgID, b.bt(st, u, "topup_auto_prompt"), [][]map[string]string{
			{btn("‹ بازگشت", "mb:topup:card")},
		})

	case data == "mb:topup:card:support":
		if !st.CardEnabled || !db.BoolVal(st.CardSupportApprove, true) || strings.TrimSpace(st.CardNumber) == "" {
			b.showCardTopupModePicker(token, u, msgID, st)
			return
		}
		b.setState(uid, &tgState{Step: "topup_amt", BuyMethod: "card_support", MenuMsgID: msgID})
		b.render(token, uid, msgID, b.bt(st, u, "topup_support_prompt"), [][]map[string]string{
			{btn("‹ بازگشت", "mb:topup:card")},
		})

	case data == "mb:profile":
		freshU := u
		if fu, ferr := b.store.GetUser(b.botID, uid); ferr == nil && fu != nil {
			freshU = fu
		}
		tpl := strings.TrimSpace(st.ProfileText)
		if tpl == "" {
			tpl = "📉 <b>اطلاعات حساب شما</b>\n\n🧾 شناسه کاربری: <code>{id}</code>\n💰 موجودی: <b>{balance} تومان</b>\n👥 زیرمجموعه‌ها: <b>{referrals}</b>\n📦 سرویس‌های فعال: <b>{active_services}</b>"
		}
		pkb := [][]map[string]string{
			{btnS("📦 سرویس‌های من", "mb:orders", "primary", colOn), btnS("💳 کیف پول و شارژ", "mb:wallet", "success", colOn)},
			{btn("👥 زیرمجموعه‌گیری", "mb:ref"), btn("‹ منوی اصلی", "mb:home")},
		}
		b.render(token, uid, msgID, b.expandVars(tpl, freshU, st), pkb)

	case data == "mb:support":
		sup := strings.TrimSpace(st.SupportUser)
		supURL := supportDirectURL(sup)
		var kb [][]map[string]string
		if supURL != "" {
			disp := sup
			if !strings.HasPrefix(disp, "@") && !strings.HasPrefix(strings.ToLower(disp), "http") {
				disp = "@" + disp
			}
			kb = append(kb, []map[string]string{ubtnS("💬 پیام مستقیم به پشتیبانی ("+disp+")", supURL, "primary", colOn)})
			kb = append(kb, []map[string]string{btn("▸ ارسال پیام به پی‌وی پشتیبان از داخل ربات", "mb:ticket:new")})
			kb = append(kb, []map[string]string{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")})
			b.render(token, uid, msgID, b.bt(st, u, "support_direct", "{support}", esc(disp)), kb)
		} else {
			kb = [][]map[string]string{
				{btnS("▸ ارسال پیام مستقیم به پشتیبانی", "mb:ticket:new", "primary", colOn)},
				{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")},
			}
			b.render(token, uid, msgID, b.bt(st, u, "support_no_user"), kb)
		}

	case data == "mb:ticket:new":
		b.setState(uid, &tgState{Step: "ticket_msg", MenuMsgID: msgID})
		b.render(token, uid, msgID, b.bt(st, u, "ticket_prompt"), [][]map[string]string{
			{btn("× انصراف", "mb:support")},
		})

	case data == "mb:admin":
		if !isAdmin {
			return
		}
		if admOp, ok := b.resolveAdminOperator(uid, st); ok && db.BoolVal(st.AdminBotEnabled, true) {
			b.showAdminBotHome(token, u, msgID, admOp, st)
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
		backCB := "mb:admin"
		if _, ok := b.resolveAdminOperator(uid, st); ok && db.BoolVal(st.AdminBotEnabled, true) {
			backCB = "ab:home"
		}
		b.render(token, uid, msgID, "▸ در حال ساخت و ارسال جداگانه بکاپ پنل و بکاپ ربات...", nil)
		panelErr := b.SendDatabaseBackup("Admin Manual")
		botErr := b.SendBotJSONBackup("Admin Manual")
		if panelErr != nil && botErr != nil {
			b.render(token, uid, msgID, "✕ خطا در بکاپ: <code>"+esc(panelErr.Error())+"</code>", [][]map[string]string{{btn("‹ منوی ربات ادمین", backCB)}})
			return
		}
		resMsg := "✓ هر ۲ فایل جداگانه ارسال شدند:\n▪ 🖥 بکاپ کامل پنل (DB + Key + SSL)\n▪ 🤖 بکاپ اختصاصی ربات"
		if panelErr != nil {
			resMsg = "✓ بکاپ ربات ارسال شد (خطا در بکاپ پنل: <code>" + esc(panelErr.Error()) + "</code>)"
		} else if botErr != nil {
			resMsg = "✓ بکاپ پنل ارسال شد (خطا در بکاپ ربات: <code>" + esc(botErr.Error()) + "</code>)"
		}
		b.render(token, uid, msgID, resMsg, [][]map[string]string{{btn("‹ منوی ربات ادمین", backCB)}})

	case data == "mb:adm:pays":
		backCB := "mb:admin"
		if _, ok := b.resolveAdminOperator(uid, st); ok && db.BoolVal(st.AdminBotEnabled, true) {
			backCB = "ab:home"
		}
		if !isAdmin || (!adm.SuperAdmin && !adm.CanPayments) {
			b.render(token, uid, msgID, "✕ شما مجوز تایید تراکنش‌های مالی را ندارید.", [][]map[string]string{{btn("‹ منوی ربات ادمین", backCB)}})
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
		kb = append(kb, []map[string]string{btn("‹ منوی ربات ادمین", backCB)})
		b.render(token, uid, msgID, sb.String(), kb)

	case strings.HasPrefix(data, "mb:adm:ok:"):
		if !isAdmin || (!adm.SuperAdmin && !adm.CanPayments) {
			return
		}
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:adm:ok:"), 10, 64)
		existingPay, gerr := b.store.GetPayment(pid)
		if gerr != nil || existingPay.BotID != b.botID {
			b.render(token, uid, msgID, "✕ تراکنش یافت نشد.", [][]map[string]string{{btn("‹ لیست انتظار", "mb:adm:pays")}})
			return
		}
		if existingPay.Status != "pending" && existingPay.Status != "waiting" {
			b.render(token, uid, msgID, "ℹ️ این تراکنش قبلاً تعیین تکلیف شده است.", [][]map[string]string{{btn("‹ لیست انتظار", "mb:adm:pays")}})
			return
		}
		pay, err := b.fulfiller.SettlePayment(pid, "Approved via Telegram Admin")
		if err != nil {
			b.render(token, uid, msgID, "✕ خطا در تایید: <code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", "mb:adm:pays")}})
			return
		}
		b.updateFinanceAdminCopies(token, pay, fmt.Sprintf("✓ تایید شده توسط %s", esc(u.FullName)))
		b.render(token, uid, msgID, fmt.Sprintf("✓ تراکنش <code>%s</code> با موفقیت تایید و تحویل/شارژ شد.", esc(pay.RefCode)), [][]map[string]string{{btn("‹ لیست انتظار", "mb:adm:pays")}})

	case strings.HasPrefix(data, "mb:adm:no:"):
		if !isAdmin || (!adm.SuperAdmin && !adm.CanPayments) {
			return
		}
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:adm:no:"), 10, 64)
		pay, perr := b.store.GetPayment(pid)
		if perr != nil || pay.BotID != b.botID {
			b.render(token, uid, msgID, "✕ تراکنش یافت نشد.", [][]map[string]string{{btn("‹ لیست انتظار", "mb:adm:pays")}})
			return
		}
		rejected, _ := b.store.RejectPaymentChecked(pid, "Rejected via Telegram Admin")
		if !rejected {
			b.render(token, uid, msgID, "این تراکنش قبلاً تعیین تکلیف شده است.", [][]map[string]string{{btn("‹ لیست انتظار", "mb:adm:pays")}})
			return
		}
		b.updateFinanceAdminCopies(token, pay, fmt.Sprintf("× رد شده توسط %s", esc(u.FullName)))
		b.SendMessage(pay.UserID, b.bt(st, nil, "payment_rejected", "{ref}", esc(pay.RefCode)))
		b.LogOpsTopic("finance", fmt.Sprintf(
			"💰 <b>پرداخت رد شد</b>\n────────────────────\n▪ کاربر: <code>%d</code> | مبلغ: <b>%d تومان</b>\n▪ کد: <code>%s</code> | توسط: <b>%s</b>",
			pay.UserID, pay.AmountIRR, esc(pay.RefCode), esc(u.FullName),
		))
		b.render(token, uid, msgID, "✓ تراکنش رد شد.", [][]map[string]string{{btn("‹ لیست انتظار", "mb:adm:pays")}})
	}
}

// hasOtherProducts reports whether any visible non-VPN product (accounts, gift cards, premium, stars...) exists.
func (b *Bot) hasOtherProducts(u *db.User) bool {
	st := b.settings()
	prods, _ := b.store.ListProducts(b.botID, 0, true)
	for i := range prods {
		p := &prods[i]
		if p.Kind == "vpn_3xui" || p.Kind == "mlicense" {
			continue
		}
		if !b.isProductAllowedForUser(u, p, st) {
			continue
		}
		return true
	}
	return false
}

func (b *Bot) showShopSections(token string, u *db.User, msgID int64, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	kb := [][]map[string]string{
		{btnSE(st, "shop_vpn", "🛡 خرید VPN", "mb:shop:vpn", "primary", colOn)},
		{btnSE(st, "shop_other", "🛍 سایر محصولات (اکانت، پریمیوم، استارز، گیفت کارت)", "mb:shop:other", "primary", colOn)},
		{btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home")},
	}
	b.render(token, u.ID, msgID, b.formatCard(st, "فروشگاه", []string{"بخش مورد نظر را انتخاب کنید:"}), kb)
}

func (b *Bot) showOtherProducts(token string, u *db.User, msgID int64, st db.Settings) {
	prods, _ := b.store.ListProducts(b.botID, 0, true)
	var kb [][]map[string]string
	for i := range prods {
		p := &prods[i]
		if p.Kind == "vpn_3xui" || p.Kind == "mlicense" {
			continue
		}
		if !b.isProductAllowedForUser(u, p, st) {
			continue
		}
		price, _, _ := b.userProductPrice(u, p, st)
		lbl := fmt.Sprintf("◆ %s · %d تومان", p.Name, price)
		if p.Kind == "digital_stock" {
			lbl = fmt.Sprintf("◆ %s (%d عدد) · %d تومان", p.Name, p.StockAvail, price)
		}
		m := btn(lbl, fmt.Sprintf("mb:prod:%d", p.ID))
		if ce := strings.TrimSpace(p.CustomEmojiID); ce != "" {
			m["icon_custom_emoji_id"] = ce
		}
		kb = append(kb, []map[string]string{m})
	}
	kb = append(kb, []map[string]string{btnE(st, "back", "‹ بازگشت", "mb:shop")})
	txt := b.bt(st, u, "shop_products")
	if len(kb) <= 1 {
		txt = b.bt(st, u, "shop_empty")
	}
	b.render(token, u.ID, msgID, txt, kb)
}

func (b *Bot) showCategories(token string, u *db.User, msgID int64, st db.Settings) {
	prods, _ := b.store.ListProducts(b.botID, 0, true)
	hasVPN, hasOther := false, false
	for i := range prods {
		p := &prods[i]
		if !b.isProductAllowedForUser(u, p, st) {
			continue
		}
		if p.Kind == "vpn_3xui" {
			hasVPN = true
		} else {
			hasOther = true
		}
	}
	if hasVPN && hasOther {
		colOn := db.BoolVal(st.ColoredButtons, true)
		var kb [][]map[string]string
		kb = append(kb, []map[string]string{btnSE(st, "shop_vpn", "خرید سرویس VPN", "mb:shop:vpn", "primary", colOn)})
		kb = append(kb, []map[string]string{btnSE(st, "shop_other", "خرید دیگر محصولات (اکانت، پرمیوم، استارز، گیفت کارت)", "mb:shop:other", "success", colOn)})
		if b.isCustomPlanAllowedForUser(u, st) {
			kb = append(kb, []map[string]string{btnSE(st, "custom_plan", "▸ ساخت سرویس دلخواه (حجم / زمان)", "mb:custom:start", "cyan", colOn)})
		}
		kb = append(kb, []map[string]string{btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home")})
		b.render(token, u.ID, msgID, b.bt(st, u, "shop_categories"), kb)
		return
	}
	b.showCategoriesByGroup(token, u, msgID, "", st)
}

func (b *Bot) showCategoriesByGroup(token string, u *db.User, msgID int64, groupKind string, st db.Settings) {
	cats, _ := b.store.ListCategories(b.botID, true)
	allProds, _ := b.store.ListProducts(b.botID, 0, true)
	catMatch := map[int64]bool{}
	uncatMatch := false
	for i := range allProds {
		p := &allProds[i]
		if !b.isProductAllowedForUser(u, p, st) {
			continue
		}
		if groupKind == "vpn" && p.Kind != "vpn_3xui" {
			continue
		}
		if groupKind == "other" && p.Kind == "vpn_3xui" {
			continue
		}
		if p.CategoryID > 0 {
			catMatch[p.CategoryID] = true
		} else {
			uncatMatch = true
		}
	}
	var kb [][]map[string]string
	if groupKind != "other" && b.isCustomPlanAllowedForUser(u, st) {
		kb = append(kb, []map[string]string{btnSE(st, "custom_plan", "▸ ساخت سرویس دلخواه (حجم / زمان)", "mb:custom:start", "primary", db.BoolVal(st.ColoredButtons, true))})
	}
	if groupKind != "" {
		for _, c := range cats {
			if !catMatch[c.ID] {
				continue
			}
			ce := strings.TrimSpace(c.CustomEmojiID)
			var m map[string]string
			catCB := fmt.Sprintf("mb:cat:%d:%s", c.ID, groupKind)
			if ce != "" {
				m = btn(c.Name, catCB)
				m["icon_custom_emoji_id"] = ce
			} else {
				m = btn("▪ "+c.Name, catCB)
			}
			kb = append(kb, []map[string]string{m})
		}
		if uncatMatch || len(kb) == 0 || (len(kb) == 1 && groupKind == "vpn" && b.isCustomPlanAllowedForUser(u, st)) {
			b.showProductsFiltered(token, u, msgID, 0, groupKind, st)
			return
		}
		kb = append(kb, []map[string]string{btnE(st, "back", "‹ بازگشت به فروشگاه", "mb:shop")})
		b.render(token, u.ID, msgID, b.bt(st, u, "shop_categories"), kb)
		return
	}
	_, _, catRulesActive := b.activeUserCategoryConfig(u, st)
	for _, c := range cats {
		if catRulesActive && !catMatch[c.ID] {
			continue
		}
		ce := strings.TrimSpace(c.CustomEmojiID)
		var m map[string]string
		if ce != "" {
			m = btn(c.Name, fmt.Sprintf("mb:cat:%d", c.ID))
			m["icon_custom_emoji_id"] = ce
		} else {
			m = btn("▪ "+c.Name, fmt.Sprintf("mb:cat:%d", c.ID))
		}
		kb = append(kb, []map[string]string{m})
	}
	if len(cats) == 0 || (catRulesActive && len(catMatch) == 0) {
		b.showProducts(token, u, msgID, 0, st)
		return
	}
	kb = append(kb, []map[string]string{btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home")})
	b.render(token, u.ID, msgID, b.bt(st, u, "shop_categories"), kb)
}

func (b *Bot) showProducts(token string, u *db.User, msgID, catID int64, st db.Settings) {
	prods, _ := b.store.ListProducts(b.botID, catID, true)
	var kb [][]map[string]string
	if catID == 0 && b.isCustomPlanAllowedForUser(u, st) {
		kb = append(kb, []map[string]string{btnSE(st, "custom_plan", "▸ ساخت سرویس دلخواه (حجم / زمان)", "mb:custom:start", "primary", db.BoolVal(st.ColoredButtons, true))})
	}
	shown := 0
	for i := range prods {
		p := &prods[i]
		if !b.isProductAllowedForUser(u, p, st) {
			continue
		}
		shown++
		price, _, _ := b.userProductPrice(u, p, st)
		ce := strings.TrimSpace(p.CustomEmojiID)
		lbl := fmt.Sprintf("◆ %s · %d تومان", p.Name, price)
		if p.Kind == "digital_stock" {
			lbl = fmt.Sprintf("◆ %s (%d عدد) · %d تومان", p.Name, p.StockAvail, price)
		}
		if ce != "" {
			lbl = fmt.Sprintf("%s · %d تومان", p.Name, price)
			if p.Kind == "digital_stock" {
				lbl = fmt.Sprintf("%s (%d عدد) · %d تومان", p.Name, p.StockAvail, price)
			}
		}
		m := btn(lbl, fmt.Sprintf("mb:prod:%d", p.ID))
		if ce != "" {
			m["icon_custom_emoji_id"] = ce
		}
		kb = append(kb, []map[string]string{m})
	}
	back := "mb:shop"
	if catID == 0 {
		back = "mb:home"
	}
	kb = append(kb, []map[string]string{btnE(st, "back", "‹ بازگشت", back)})
	txt := b.bt(st, u, "shop_products")
	if shown == 0 && len(kb) <= 1 {
		txt = b.bt(st, u, "shop_empty")
	}
	b.render(token, u.ID, msgID, txt, kb)
}

func (b *Bot) showProductsFiltered(token string, u *db.User, msgID, catID int64, groupKind string, st db.Settings) {
	prods, _ := b.store.ListProducts(b.botID, catID, true)
	var kb [][]map[string]string
	shown := 0
	for i := range prods {
		p := &prods[i]
		if !b.isProductAllowedForUser(u, p, st) {
			continue
		}
		if groupKind == "vpn" && p.Kind != "vpn_3xui" {
			continue
		}
		if groupKind == "other" && p.Kind == "vpn_3xui" {
			continue
		}
		shown++
		price, _, _ := b.userProductPrice(u, p, st)
		ce := strings.TrimSpace(p.CustomEmojiID)
		lbl := fmt.Sprintf("◆ %s · %d تومان", p.Name, price)
		if p.Kind == "digital_stock" {
			lbl = fmt.Sprintf("◆ %s (%d عدد) · %d تومان", p.Name, p.StockAvail, price)
		}
		if ce != "" {
			lbl = fmt.Sprintf("%s · %d تومان", p.Name, price)
			if p.Kind == "digital_stock" {
				lbl = fmt.Sprintf("%s (%d عدد) · %d تومان", p.Name, p.StockAvail, price)
			}
		}
		m := btn(lbl, fmt.Sprintf("mb:prod:%d", p.ID))
		if ce != "" {
			m["icon_custom_emoji_id"] = ce
		}
		kb = append(kb, []map[string]string{m})
	}
	kb = append(kb, []map[string]string{btnE(st, "back", "‹ بازگشت به فروشگاه", "mb:shop")})
	txt := b.bt(st, u, "shop_products")
	if shown == 0 {
		txt = b.bt(st, u, "shop_empty")
	}
	b.render(token, u.ID, msgID, txt, kb)
}

func (b *Bot) applyGroupDiscount(u *db.User, priceIRR int64) int64 {
	return b.applyDiscountsWithTier(u, priceIRR, b.settings())
}

func (b *Bot) effectivePrice(u *db.User, p *db.Product) (int64, *activeCoupon) {
	base, _, _ := b.userProductPrice(u, p, b.settings())
	if ac := b.getCoupon(u.ID, p.ID); ac != nil {
		return ac.FinalIRR, ac
	}
	return base, nil
}

func (b *Bot) showProductDetail(token string, u *db.User, msgID, pid int64, st db.Settings) {
	p, err := b.store.GetProduct(pid)
	if err != nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
		b.showCategories(token, u, msgID, st)
		return
	}
	finalIRR, ac := b.effectivePrice(u, p)
	_, effUSD, tierLbl := b.userProductPrice(u, p, st)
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
	} else if p.Kind == "mlicense" {
		kindLbl = "لایسنس MLicense (صدور و تحویل آنی)"
		dur := "دائمی"
		if p.DurationDays > 0 {
			dur = fmt.Sprintf("%d روز", p.DurationDays)
		}
		extra = fmt.Sprintf("\n▪ اعتبار: <b>%s</b>", dur)
	} else {
		kindLbl = "سرویس اختصاصی / سرور"
	}
	priceLine := fmt.Sprintf("<b>%d تومان</b>", finalIRR)
	if finalIRR != p.PriceIRR && ac == nil {
		tag := tierLbl
		if u.GroupName != "" {
			tag = "گروه " + u.GroupName
		}
		if _, _, catActive := b.activeUserCategoryConfig(u, st); catActive {
			tag = "تعرفه " + tierLbl
		}
		if finalIRR < p.PriceIRR {
			priceLine = fmt.Sprintf("<s>%d</s> → <b>%d تومان</b> (%s)", p.PriceIRR, finalIRR, esc(tag))
		} else {
			priceLine = fmt.Sprintf("<b>%d تومان</b> (%s)", finalIRR, esc(tag))
		}
	} else if ac != nil {
		priceLine = fmt.Sprintf("<s>%d</s> → <b>%d تومان</b> (کد <code>%s</code>)", p.PriceIRR, finalIRR, esc(ac.Code))
	}
	if effUSD != "" && effUSD != "0" {
		priceLine += fmt.Sprintf("  |  <code>$%s</code>", esc(effUSD))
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
		liteUser := b.isLiteFor(u, st)
		allowWalletTopup := !liteUser || liteActionAllowed("wallet", st)
		hasBuyBtn := false
		if finalIRR == 0 {
			hasBuyBtn = true
			kb = append(kb, []map[string]string{btnSE(st, "pay_wallet", "✓ دریافت رایگان (آنی)", fmt.Sprintf("mb:buy:wallet:%d", p.ID), "success", colOn)})
		} else if u.BalanceIRR >= finalIRR {
			// Always allow paying from existing wallet balance when user has sufficient funds (even in Lite Mode).
			hasBuyBtn = true
			kb = append(kb, []map[string]string{btnSE(st, "pay_wallet", "✓ خرید و پرداخت از کیف پول (آنی)", fmt.Sprintf("mb:buy:wallet:%d", p.ID), "success", colOn)})
		} else if allowWalletTopup {
			diff := finalIRR - u.BalanceIRR
			hasBuyBtn = true
			kb = append(kb, []map[string]string{btnSE(st, "pay_wallet", fmt.Sprintf("◈ شارژ کیف پول و خرید (کسری: %d ت)", diff), "mb:wallet", "success", colOn)})
		}
		hasGateway := false
		if finalIRR > 0 && st.CardEnabled && strings.TrimSpace(st.CardNumber) != "" && (st.SMSAutoApprove || db.BoolVal(st.CardSupportApprove, true)) {
			hasGateway = true
			hasBuyBtn = true
			kb = append(kb, []map[string]string{btnSE(st, "pay_card", "▪ خرید با کارت‌به‌کارت", fmt.Sprintf("mb:buy:card:%d", p.ID), "primary", colOn)})
		}
		if finalIRR > 0 && st.CryptoEnabled && (strings.TrimSpace(st.NOWPaymentsAPIKey) != "" || (st.ManualCryptoEnabled && strings.TrimSpace(st.ManualCryptoWallet) != "")) {
			hasGateway = true
			hasBuyBtn = true
			kb = append(kb, []map[string]string{btnE(st, "pay_crypto", "◈ خرید با درگاه ارزی (Crypto / USDT)", fmt.Sprintf("mb:buy:crypto:%d", p.ID))})
		}
		if finalIRR > 0 && st.StarsEnabled && st.StarsPriceIRR > 0 {
			hasGateway = true
			hasBuyBtn = true
			kb = append(kb, []map[string]string{btnE(st, "pay_stars", fmt.Sprintf("⭐ خرید با استارز تلگرام (%d ⭐)", starsFor(finalIRR, st.StarsPriceIRR)), fmt.Sprintf("mb:buy:stars:%d", p.ID))})
		}
		if finalIRR > 0 && !hasBuyBtn {
			txt += "\n\n<i>▪ موجودی کیف پول شما کافی نیست و درگاه پرداختی فعال نشده است. برای شارژ یا خرید با پشتیبانی در ارتباط باشید.</i>"
			if !liteUser || liteActionAllowed("support", st) {
				kb = append(kb, []map[string]string{btnSE(st, "pay_support", "≡ هماهنگی خرید با پشتیبانی", "mb:support", "primary", colOn)})
			}
		} else if finalIRR > 0 && !hasGateway && u.BalanceIRR < finalIRR && (!liteUser || liteActionAllowed("support", st)) {
			txt += "\n\n<i>▪ برای شارژ کیف پول یا هماهنگی پرداخت، با پشتیبانی در ارتباط باشید.</i>"
			kb = append(kb, []map[string]string{btnSE(st, "pay_support", "≡ هماهنگی خرید با پشتیبانی", "mb:support", "primary", colOn)})
		}
		if db.BoolVal(st.ShowCoupons, true) && ac == nil && finalIRR > 0 && (!liteUser || liteActionAllowed("coupons", st)) {
			kb = append(kb, []map[string]string{btnE(st, "coupon", "▫ اعمال کد تخفیف", fmt.Sprintf("mb:coupon:%d", p.ID))})
		}
	} else {
		txt += "\n\n<i>✕ موجودی این کالا در حال حاضر به اتمام رسیده است.</i>"
	}
	kb = append(kb, []map[string]string{btnE(st, "back", "‹ بازگشت", fmt.Sprintf("mb:cat:%d", p.CategoryID))})
	b.render(token, u.ID, msgID, txt, kb)
}

func (b *Bot) finishCustomPlanBuy(token string, u *db.User, msgID int64, gb, days int, customName string, st db.Settings) {
	if !st.AllowCustomVolume {
		gb = 50
	}
	if !st.AllowCustomDuration {
		days = 30
	}
	if gb < 1 || gb > 10000 || days < 1 || days > 3650 {
		b.render(token, u.ID, msgID, "✕ مقادیر حجم یا مدت انتخاب‌شده نامعتبر است.", [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
		return
	}
	priceIRR := b.userCustomPlanTotal(u, gb, days, st)
	if priceIRR < 0 {
		b.render(token, u.ID, msgID, "✕ محاسبه مبلغ سرویس نامعتبر است.", [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
		return
	}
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
	st := b.settings()
	p, err := b.store.GetProduct(pid)
	if err != nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
		b.render(token, u.ID, msgID, "✕ این محصول در حال حاضر در دسترس نیست.", [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
		return
	}
	if p.Kind == "digital_stock" && p.StockAvail <= 0 {
		b.render(token, u.ID, msgID, "✕ موجودی این کالا به اتمام رسیده است.", [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
		return
	}
	finalIRR, ac := b.effectivePrice(u, p)
	_, effUSD, _ := b.userProductPrice(u, p, st)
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
		AmountUSD:   effUSD,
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
		if cerr := b.store.ConsumeCoupon(ac.CouponID, u.ID, oid); cerr != nil {
			_ = b.store.UpdateOrderStatus(oid, "failed")
			if finalIRR > 0 {
				_, _ = b.store.AdjustUserBalance(b.botID, u.ID, finalIRR)
			}
			b.setCoupon(u.ID, nil)
			b.render(token, u.ID, msgID, "✕ کد تخفیف دیگر معتبر یا قابل استفاده نیست. لطفاً دوباره قیمت محصول را بررسی کنید.", [][]map[string]string{{btn("‹ بازگشت به محصول", fmt.Sprintf("mb:prod:%d", p.ID))}})
			return
		}
		b.setCoupon(u.ID, nil)
	}
	b.render(token, u.ID, msgID, b.bt(st, u, "order_creating"), nil)
	delivered, ferr := b.fulfiller.FulfillOrderOpts(oid, false, customName)
	if ferr != nil {
		if ac != nil {
			b.store.RefundCoupon(ac.CouponID, u.ID, oid)
		}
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

func (b *Bot) processGiftCodeInput(token string, u *db.User, msgID int64, rawCode string, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	g, err := b.store.PreviewGiftCard(b.botID, u.ID, rawCode)
	if err != nil {
		b.render(token, u.ID, msgID, "✕ "+esc(err.Error())+"\n\nکد دیگری ارسال کنید یا بازگردید:", [][]map[string]string{{btn("‹ بازگشت به کیف پول", "mb:wallet")}})
		return
	}
	// General wallet gift card (no product/category restriction)
	if g.TargetProductID == 0 && g.TargetCategoryID == 0 {
		amt, newBal, gerr := b.store.RedeemGiftCard(b.botID, u.ID, g.Code)
		if gerr != nil {
			b.render(token, u.ID, msgID, "✕ "+esc(gerr.Error()), [][]map[string]string{{btn("‹ بازگشت به کیف پول", "mb:wallet")}})
			return
		}
		b.setState(u.ID, nil)
		b.LogOpsTopic("referrals", fmt.Sprintf(
			"🎁 <b>کارت هدیه استفاده شد</b>\n────────────────────\n▪ کاربر: <b>%s</b> (<code>%d</code>)\n▪ کد: <code>%s</code> | مبلغ: <b>+%d تومان</b>\n▪ موجودی جدید: <b>%d تومان</b>",
			esc(u.FullName), u.ID, esc(g.Code), amt, newBal,
		))
		msg := b.bt(st, u, "gift_success", "{amount}", strconv.FormatInt(amt, 10), "{balance}", strconv.FormatInt(newBal, 10))
		if g.Note != "" {
			msg += "\n▪ بابت: <b>" + esc(g.Note) + "</b>"
		}
		b.render(token, u.ID, msgID, msg, [][]map[string]string{
			{btnS("◆ رفتن به فروشگاه", "mb:shop", "primary", colOn)},
			{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")},
		})
		return
	}

	b.setState(u.ID, nil)
	// Product-restricted gift card
	if g.TargetProductID > 0 {
		p, perr := b.store.GetProduct(g.TargetProductID)
		if perr != nil || p == nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
			b.render(token, u.ID, msgID, "✕ محصول تعیین‌شده برای این کارت هدیه در حال حاضر فعال نیست.", [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
			return
		}
		prodPrice, _, _ := b.userProductPrice(u, p, st)
		remPay := prodPrice - g.AmountIRR
		if remPay < 0 {
			remPay = 0
		}
		lines := []string{
			fmt.Sprintf("▪ کد هدیه: <code>%s</code>", esc(g.Code)),
			fmt.Sprintf("▪ محصول مجاز: <b>%s</b>", esc(p.Name)),
			fmt.Sprintf("▪ قیمت محصول: <b>%d تومان</b>", prodPrice),
			fmt.Sprintf("▪ اعتبار کارت هدیه: <b>%d تومان</b>", g.AmountIRR),
			fmt.Sprintf("▪ قابل پرداخت از کیف پول: <b>%d تومان</b>", remPay),
		}
		if g.Note != "" {
			lines = append(lines, "▪ مناسبت: <b>"+esc(g.Note)+"</b>")
		}
		btnTxt := "🎁 تایید و دریافت رایگان محصول"
		if remPay > 0 {
			btnTxt = fmt.Sprintf("🎁 تایید و پرداخت %d تومان باقی‌مانده", remPay)
		}
		b.render(token, u.ID, msgID, b.formatCard(st, "کارت هدیه اختصاصی محصول", lines), [][]map[string]string{
			{btnS(btnTxt, fmt.Sprintf("mb:gift:use:%d:%d", g.ID, p.ID), "success", colOn)},
			{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")},
		})
		return
	}

	// Category-restricted gift card
	prods, _ := b.store.ListProducts(b.botID, g.TargetCategoryID, true)
	var catName string
	if cats, cerr := b.store.ListCategories(b.botID, false); cerr == nil {
		for _, c := range cats {
			if c.ID == g.TargetCategoryID {
				catName = c.Name
				break
			}
		}
	}
	if len(prods) == 0 {
		b.render(token, u.ID, msgID, "✕ هیچ محصول فعالی در دسته‌بندی مجاز این کارت هدیه یافت نشد.", [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
		return
	}
	lines := []string{
		fmt.Sprintf("▪ کد هدیه: <code>%s</code>", esc(g.Code)),
		fmt.Sprintf("▪ اعتبار کارت هدیه: <b>%d تومان</b>", g.AmountIRR),
	}
	if catName != "" {
		lines = append(lines, "▪ دسته‌بندی مجاز: <b>"+esc(catName)+"</b>")
	}
	if g.Note != "" {
		lines = append(lines, "▪ مناسبت: <b>"+esc(g.Note)+"</b>")
	}
	lines = append(lines, "▪ یکی از محصولات زیر را برای اعمال این کارت هدیه انتخاب کنید:")
	var kb [][]map[string]string
	for i := range prods {
		p := &prods[i]
		if !b.isProductAllowedForUser(u, p, st) {
			continue
		}
		prodPrice, _, _ := b.userProductPrice(u, p, st)
		rem := prodPrice - g.AmountIRR
		if rem < 0 {
			rem = 0
		}
		lbl := fmt.Sprintf("🎁 %s (رایگان با هدیه)", p.Name)
		if rem > 0 {
			lbl = fmt.Sprintf("🎁 %s (باقی‌مانده: %d T)", p.Name, rem)
		}
		kb = append(kb, []map[string]string{btnS(lbl, fmt.Sprintf("mb:gift:use:%d:%d", g.ID, p.ID), "primary", colOn)})
	}
	kb = append(kb, []map[string]string{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")})
	b.render(token, u.ID, msgID, b.formatCard(st, "انتخاب محصول برای کارت هدیه", lines), kb)
}

func (b *Bot) buyWithGiftCard(token string, u *db.User, msgID, giftID, pid int64, st db.Settings) {
	p, err := b.store.GetProduct(pid)
	if err != nil || p == nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
		b.render(token, u.ID, msgID, "✕ این محصول در حال حاضر در دسترس نیست.", [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
		return
	}
	if p.Kind == "digital_stock" && p.StockAvail <= 0 {
		b.render(token, u.ID, msgID, "✕ موجودی این کالا به اتمام رسیده است.", [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
		return
	}
	prodPrice, _, _ := b.userProductPrice(u, p, st)
	giftAmt, walletPaid, rerr := b.store.RedeemGiftCardForPurchase(b.botID, u.ID, giftID, p.ID, p.CategoryID, prodPrice)
	if rerr != nil {
		b.render(token, u.ID, msgID, "✕ "+esc(rerr.Error()), [][]map[string]string{
			{btn("◈ شارژ کیف پول", "mb:wallet")},
			{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")},
		})
		return
	}
	ord := &db.Order{
		BotID:       b.botID,
		OrderCode:   randCode("ORD-"),
		UserID:      u.ID,
		ProductID:   p.ID,
		ProductName: p.Name,
		ProductKind: p.Kind,
		ServerID:    p.ServerID,
		AmountIRR:   walletPaid,
		AmountUSD:   p.PriceUSD,
		Status:      "pending",
	}
	oid, err := b.store.CreateOrder(ord)
	if err != nil {
		b.store.RefundGiftCard(b.botID, giftID)
		if walletPaid > 0 {
			_, _ = b.store.AdjustUserBalance(b.botID, u.ID, walletPaid)
		}
		b.render(token, u.ID, msgID, "✕ خطای ثبت سفارش (کارت هدیه بازگردانده شد).", [][]map[string]string{{btn("‹ منو", "mb:home")}})
		return
	}
	b.render(token, u.ID, msgID, b.bt(st, u, "order_creating"), nil)
	delivered, ferr := b.fulfiller.FulfillOrderOpts(oid, false, "")
	if ferr != nil {
		b.store.RefundGiftCard(b.botID, giftID)
		if walletPaid > 0 {
			_, _ = b.store.AdjustUserBalance(b.botID, u.ID, walletPaid)
		}
		b.render(token, u.ID, msgID, "✕ خطا در تحویل خودکار (کارت هدیه و مبلغ به حساب شما بازگشت داده شد):\n<code>"+esc(ferr.Error())+"</code>", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
		return
	}
	b.LogOpsTopic("referrals", fmt.Sprintf(
		"🎁 <b>خرید محصول با کارت هدیه</b>\n────────────────────\n▪ کاربر: <b>%s</b> (<code>%d</code>)\n▪ محصول: <b>%s</b>\n▪ اعتبار هدیه: <b>%d تومان</b> | پرداختی کیف پول: <b>%d تومان</b>",
		esc(u.FullName), u.ID, esc(p.Name), giftAmt, walletPaid,
	))
	b.showOrderDetail(token, u.ID, msgID, delivered.ID, true)
}

func (b *Bot) startCardPayment(token string, u *db.User, msgID, pid, customAmountIRR int64, customName string, st db.Settings) {
	b.startCardPaymentMode(token, u, msgID, pid, customAmountIRR, customName, "", st)
}

func (b *Bot) startCardPaymentMode(token string, u *db.User, msgID, pid, customAmountIRR int64, customName, mode string, st db.Settings) {
	autoMode := mode == "card_auto" || (mode == "" && st.SMSAutoApprove)
	supMode := mode == "card_support" || (mode == "" && db.BoolVal(st.CardSupportApprove, true))
	if !autoMode && !supMode {
		b.render(token, u.ID, msgID, "✕ هیچ روش تایید کارت‌به‌کارت (اتوماتیک یا پشتیبان) در حال حاضر فعال نیست.", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
		return
	}
	var orderID int64
	amount := customAmountIRR
	desc := "افزایش اعتبار کیف پول"
	var consumedCouponID int64
	if pid > 0 {
		p, err := b.store.GetProduct(pid)
		if err != nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
			return
		}
		finalIRR, ac := b.effectivePrice(u, p)
		_, effUSD, _ := b.userProductPrice(u, p, st)
		if finalIRR <= 0 {
			b.buyWithWallet(token, u, msgID, pid, customName)
			return
		}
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
			AmountUSD:   effUSD,
			ClientEmail: clientEmail,
			Status:      "pending",
		})
		if err != nil {
			return
		}
		if ac != nil {
			if cerr := b.store.ConsumeCoupon(ac.CouponID, u.ID, oid); cerr != nil {
				_ = b.store.UpdateOrderStatus(oid, "failed")
				b.setCoupon(u.ID, nil)
				b.render(token, u.ID, msgID, "✕ کد تخفیف دیگر معتبر یا قابل استفاده نیست. لطفاً دوباره قیمت محصول را بررسی کنید.", [][]map[string]string{{btn("‹ بازگشت به محصول", fmt.Sprintf("mb:prod:%d", p.ID))}})
				return
			}
			consumedCouponID = ac.CouponID
			b.setCoupon(u.ID, nil)
		}
		orderID = oid
	}
	if amount <= 0 {
		return
	}
	ref := b.store.NewInvoiceCode()
	if ref == "" {
		ref = randCode("PAY-")
	}
	payID, uniqueAmount, err := b.store.CreateCardPaymentUnique(&db.Payment{
		BotID:     b.botID,
		RefCode:   ref,
		UserID:    u.ID,
		OrderID:   orderID,
		Method:    "card_to_card",
		AmountIRR: amount,
		Status:    "pending",
	}, autoMode, 45*60)
	if err != nil {
		if consumedCouponID > 0 && orderID > 0 {
			b.store.RefundCoupon(consumedCouponID, u.ID, orderID)
		}
		if orderID > 0 {
			_ = b.store.UpdateOrderStatus(orderID, "failed")
		}
		b.render(token, u.ID, msgID, "✕ خطا در ایجاد فاکتور کارت‌به‌کارت. لطفاً چند لحظه بعد دوباره تلاش کنید.", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
		return
	}
	amount = uniqueAmount
	if supMode {
		b.setState(u.ID, &tgState{Step: "card_receipt", PaymentID: payID, MenuMsgID: msgID})
	} else {
		b.setState(u.ID, nil)
	}
	modeHint := fmt.Sprintf("کد فاکتور ۵ رقمی شما: <code>%s</code> — می‌توانید این کد را در توضیحات واریز بنویسید یا پس از واریز، <b>کد فاکتور و تصویر فیش</b> را همین‌جا ارسال کنید:", esc(ref))
	if autoMode && !supMode {
		modeHint = fmt.Sprintf("لطفاً <b>دقیقاً مبلغ %d تومان</b> (با رقم یکتا) را واریز کرده و روی دکمه <b>بررسی و تایید اتوماتیک</b> بزنید:", amount)
	} else if autoMode && supMode {
		modeHint = fmt.Sprintf("برای تایید اتوماتیک، <b>دقیقاً مبلغ %d تومان</b> را واریز کنید (یا <b>تصویر فیش</b> را همین‌جا بفرستید):", amount)
	}
	txt := b.bt(st, u, "card_payment_info",
		"{desc}", esc(desc),
		"{amount}", strconv.FormatInt(amount, 10),
		"{card}", esc(st.CardNumber),
		"{holder}", esc(st.CardHolder),
		"{bank}", esc(st.CardBank),
		"{ref}", esc(ref),
		"{hint}", modeHint,
	)
	var kb [][]map[string]string
	if autoMode {
		kb = append(kb, []map[string]string{btnS("⚡ بررسی و تایید اتوماتیک (پیامک بانکی)", fmt.Sprintf("mb:pay:check:%d", payID), "success", db.BoolVal(st.ColoredButtons, true))})
	}
	kb = append(kb, []map[string]string{btn("× انصراف", "mb:home")})
	b.render(token, u.ID, msgID, txt, kb)
}

func (b *Bot) startCryptoPayment(token string, u *db.User, msgID, pid, customAmountIRR int64, customName string, st db.Settings) {
	var orderID int64
	amountIRR := customAmountIRR
	amountUSD := "0"
	desc := "Wallet Top-up"
	usdRate := st.USDToIRRRate
	if usdRate <= 0 {
		usdRate = 75000
	}
	var consumedCouponID int64
	if pid > 0 {
		p, err := b.store.GetProduct(pid)
		if err != nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
			return
		}
		finalIRR, ac := b.effectivePrice(u, p)
		_, effUSD, _ := b.userProductPrice(u, p, st)
		if finalIRR <= 0 {
			b.buyWithWallet(token, u, msgID, pid, customName)
			return
		}
		amountIRR = finalIRR
		amountUSD = effUSD
		if ac != nil || amountUSD == "" || amountUSD == "0" {
			amountUSD = fmt.Sprintf("%.2f", float64(finalIRR)/float64(usdRate))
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
			if cerr := b.store.ConsumeCoupon(ac.CouponID, u.ID, oid); cerr != nil {
				_ = b.store.UpdateOrderStatus(oid, "failed")
				b.setCoupon(u.ID, nil)
				b.render(token, u.ID, msgID, "✕ کد تخفیف دیگر معتبر یا قابل استفاده نیست. لطفاً دوباره قیمت محصول را بررسی کنید.", [][]map[string]string{{btn("‹ بازگشت به محصول", fmt.Sprintf("mb:prod:%d", p.ID))}})
				return
			}
			consumedCouponID = ac.CouponID
			b.setCoupon(u.ID, nil)
		}
		orderID = oid
	} else {
		amountUSD = fmt.Sprintf("%.2f", float64(amountIRR)/float64(usdRate))
	}
	rollbackCryptoOrder := func() {
		if consumedCouponID > 0 && orderID > 0 {
			b.store.RefundCoupon(consumedCouponID, u.ID, orderID)
		}
		if orderID > 0 {
			_ = b.store.UpdateOrderStatus(orderID, "failed")
		}
	}

	ref := b.store.NewInvoiceCode()
	if ref == "" {
		ref = randCode("CRY-")
	}
	if st.NOWPaymentsAPIKey != "" {
		ipnURL := ""
		if strings.TrimSpace(st.PublicURL) != "" {
			ipnURL = strings.TrimRight(st.PublicURL, "/") + "/api/payments/nowpayments-ipn"
		}
		inv, err := payment.CreateNOWPaymentsInvoice(st.NOWPaymentsAPIKey, ref, amountUSD, st.CryptoPayCurrency, ipnURL, desc, b.activeProxy(st))
		if err == nil {
			if _, perr := b.store.CreatePayment(&db.Payment{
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
			}); perr != nil {
				rollbackCryptoOrder()
				log.Printf("[bot#%d] CreatePayment(nowpayments) failed: %v", b.botID, perr)
				b.render(token, u.ID, msgID, "✕ خطا در ثبت فاکتور پرداخت ارزی. لطفاً مجدداً تلاش کنید.", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
				return
			}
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
		payID, perr := b.store.CreatePayment(&db.Payment{
			BotID:     b.botID,
			RefCode:   ref,
			UserID:    u.ID,
			OrderID:   orderID,
			Method:    "manual_crypto",
			AmountIRR: amountIRR,
			AmountUSD: amountUSD,
			Status:    "pending",
		})
		if perr != nil || payID <= 0 {
			rollbackCryptoOrder()
			log.Printf("[bot#%d] CreatePayment(manual_crypto) failed: %v", b.botID, perr)
			b.render(token, u.ID, msgID, "✕ خطا در ثبت فاکتور پرداخت ارزی. لطفاً مجدداً تلاش کنید.", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
			return
		}
		b.setState(u.ID, &tgState{Step: "card_receipt", PaymentID: payID, MenuMsgID: msgID})
		txt := fmt.Sprintf(
			"<b>◈ پرداخت ارزی مستقیم (%s)</b>\n────────────────────\n▪ بابت: <b>%s</b>\n▪ مبلغ: <code>$%s USDT</code>\n▪ آدرس ولت:\n<code>%s</code>\n▪ کد پیگیری: <code>%s</code>\n\nپس از انتقال، <b>هش تراکنش (TXID)</b> را ارسال کنید:",
			esc(st.ManualCryptoNetwork), esc(desc), esc(amountUSD), esc(st.ManualCryptoWallet), esc(ref),
		)
		b.render(token, u.ID, msgID, txt, [][]map[string]string{{btn("× انصراف", "mb:home")}})
		return
	}

	rollbackCryptoOrder()
	b.render(token, u.ID, msgID, b.bt(st, u, "crypto_unavailable"), [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
}

func (b *Bot) handleWizardInput(token string, u *db.User, userMsgID int64, active *tgState, text, caption string, hasPhoto bool, receiptFileID, receiptType string, st db.Settings) {
	switch active.Step {
	case "service_lookup":
		b.handleServiceLookupInput(token, u, userMsgID, active, text, st)
		return
	case "gift_code":
		b.deleteMsg(token, u.ID, userMsgID)
		b.processGiftCodeInput(token, u, active.MenuMsgID, text, st)

	case "topup_amt":
		b.deleteMsg(token, u.ID, userMsgID)
		clean := normalizeDigits(text)
		amt, err := strconv.ParseInt(clean, 10, 64)
		if err != nil || amt < 10000 {
			b.render(token, u.ID, active.MenuMsgID, b.bt(st, u, "topup_min_error"), [][]map[string]string{{btn("× انصراف", "mb:wallet")}})
			return
		}
		mode := active.BuyMethod
		b.setState(u.ID, nil)
		b.startCardPaymentMode(token, u, active.MenuMsgID, 0, amt, "", mode, st)

	case "custom_gb":
		b.deleteMsg(token, u.ID, userMsgID)
		gb, err := strconv.Atoi(normalizeDigits(text))
		if err != nil || gb < st.MinCustomGB || gb > st.MaxCustomGB {
			b.render(token, u.ID, active.MenuMsgID, fmt.Sprintf("✕ عددی بین <b>%d</b> تا <b>%d</b> گیگابایت ارسال کنید:", st.MinCustomGB, st.MaxCustomGB), [][]map[string]string{{btn("× انصراف", "mb:shop")}})
			return
		}
		if st.AllowCustomDuration {
			_, perDay, _, _ := b.userCustomRates(u, st)
			b.setState(u.ID, &tgState{Step: "custom_days", CustomGB: gb, MenuMsgID: active.MenuMsgID})
			b.render(token, u.ID, active.MenuMsgID, fmt.Sprintf(
				"<b>▸ ساخت سرویس دلخواه (۲/۲ — مدت اعتبار)</b>\n────────────────────\n▪ حجم انتخابی: <b>%d GB</b>\n▪ قیمت هر روز: <b>%d تومان</b>\n▪ بازه مجاز: <b>%d تا %d روز</b>\n\nتعداد روز مورد نظر را ارسال کنید:",
				gb, perDay, st.MinCustomDays, st.MaxCustomDays,
			), [][]map[string]string{{btn("× انصراف", "mb:shop")}})
			return
		}
		b.setState(u.ID, nil)
		b.showCustomPlanConfirm(token, u, active.MenuMsgID, gb, 30, st)

	case "custom_days":
		b.deleteMsg(token, u.ID, userMsgID)
		days, err := strconv.Atoi(normalizeDigits(text))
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
		case "stars":
			b.startStarsPayment(token, u, active.MenuMsgID, active.ProductID, nm, st)
		default:
			b.buyWithWallet(token, u, active.MenuMsgID, active.ProductID, nm)
		}

	case "add_vol":
		b.deleteMsg(token, u.ID, userMsgID)
		gb, err := strconv.Atoi(normalizeDigits(text))
		if err != nil || gb < 1 || gb > 500 {
			b.sendKB(token, u.ID, "✕ عدد معتبر بین ۱ تا ۵۰۰ گیگابایت ارسال کنید.", nil)
			return
		}
		b.setState(u.ID, nil)
		perGB, _, customGB, _ := b.userCustomRates(u, st)
		cost := int64(gb) * perGB
		if !customGB {
			cost = b.applyDiscountsWithTier(u, cost, st)
		}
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
		b.sendKB(token, u.ID, b.bt(st, u, "add_vol_success", "{gb}", strconv.Itoa(gb)), [][]map[string]string{{btn("▪ مشاهده سرویس", fmt.Sprintf("mb:ord:%d", active.OrderID))}})

	case "add_days":
		b.deleteMsg(token, u.ID, userMsgID)
		days, err := strconv.Atoi(normalizeDigits(text))
		if err != nil || days < 1 || days > 365 {
			b.sendKB(token, u.ID, "✕ عدد معتبر بین ۱ تا ۳۶۵ روز ارسال کنید.", nil)
			return
		}
		b.setState(u.ID, nil)
		_, perDay, _, customDay := b.userCustomRates(u, st)
		cost := int64(days) * perDay
		if !customDay {
			cost = b.applyDiscountsWithTier(u, cost, st)
		}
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
		b.sendKB(token, u.ID, b.bt(st, u, "add_days_success", "{days}", strconv.Itoa(days)), [][]map[string]string{{btn("▪ مشاهده سرویس", fmt.Sprintf("mb:ord:%d", active.OrderID))}})

	case "agent_code":
		b.handleAgentCode(token, u, userMsgID, active, text, st)

	case "coupon_code":
		b.deleteMsg(token, u.ID, userMsgID)
		p, err := b.store.GetProduct(active.ProductID)
		if err != nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
			b.setState(u.ID, nil)
			return
		}
		basePrice, _, _ := b.userProductPrice(u, p, st)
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
		b.render(token, u.ID, active.MenuMsgID, b.bt(st, u, "ticket_submitted", "{id}", strconv.FormatInt(tid, 10)), [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
		uHandle := "ندارد"
		if strings.TrimSpace(u.Username) != "" {
			uHandle = "@" + strings.TrimPrefix(strings.TrimSpace(u.Username), "@")
		}
		b.NotifySuperAdmins(fmt.Sprintf(
			"💬 <b>پیام پشتیبانی جدید #%d (Bot #%d)</b>\n────────────────────\n▪ نام: <b>%s</b>\n▪ آیدی: <code>%s</code> | عددی: <code>%d</code>\n▪ پیام:\n<pre>%s</pre>",
			tid, b.botID, esc(u.FullName), esc(uHandle), u.ID, esc(text),
		))

	case "card_receipt":
		note := text
		if hasPhoto {
			if receiptType == "document" {
				note = "[File Receipt] " + caption
			} else {
				note = "[Photo Receipt] " + caption
			}
		}
		if strings.TrimSpace(note) == "" && receiptFileID == "" {
			return
		}
		b.setState(u.ID, nil)
		pay, perr := b.store.GetPayment(active.PaymentID)
		if perr != nil || pay == nil || pay.BotID != b.botID || pay.UserID != u.ID {
			b.render(token, u.ID, active.MenuMsgID, "✕ فاکتور پرداخت یافت نشد.", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
			return
		}
		if pay.Status != "pending" && pay.Status != "waiting" {
			b.render(token, u.ID, active.MenuMsgID, "ℹ️ این فاکتور قبلاً تعیین تکلیف شده است.", [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
			return
		}
		if uerr := b.store.UpdatePaymentReceiptMedia(pay.ID, note, receiptFileID, receiptType, "waiting"); uerr != nil {
			b.render(token, u.ID, active.MenuMsgID, "ℹ️ این فاکتور قبلاً تعیین تکلیف شده یا قابل ثبت رسید نیست.", [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
			return
		}
		b.render(token, u.ID, active.MenuMsgID, b.bt(st, u, "receipt_submitted", "{ref}", esc(pay.RefCode)), [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})

		b.notifyFinanceAdminsReceipt(token, st, pay, u, note, receiptFileID, receiptType)
	}
}

func (b *Bot) showCustomPlanConfirm(token string, u *db.User, msgID int64, gb, days int, st db.Settings) {
	price := b.userCustomPlanTotal(u, gb, days, st)
	txt := b.bt(st, u, "custom_plan_confirm",
		"{gb}", strconv.Itoa(gb),
		"{days}", strconv.Itoa(days),
		"{price}", strconv.FormatInt(price, 10),
	)
	kb := [][]map[string]string{
		{btnSE(st, "pay_wallet", "✓ پرداخت از کیف پول و ساخت آنی", fmt.Sprintf("mb:custom:pay:%d:%d", gb, days), "success", db.BoolVal(st.ColoredButtons, true))},
		{btnE(st, "pay_wallet", "◈ شارژ کیف پول", "mb:wallet"), btnE(st, "back", "× انصراف", "mb:shop")},
	}
	b.render(token, u.ID, msgID, txt, kb)
}

func (b *Bot) showOrders(token string, uid, msgID int64) {
	st := b.settings()
	ords, _ := b.store.ListOrders(b.botID, uid, 12)
	var kb [][]map[string]string
	for _, o := range ords {
		kb = append(kb, []map[string]string{btn(fmt.Sprintf("▪ %s · %s (%s)", o.OrderCode, o.ProductName, o.Status), fmt.Sprintf("mb:ord:%d", o.ID))})
	}
	kb = append(kb, []map[string]string{btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home")})
	txt := b.bt(st, nil, "orders_list")
	if len(ords) == 0 {
		txt = b.bt(st, nil, "orders_empty")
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
	if used < 0 {
		used = 0
	}
	pct := int((float64(used) / float64(total)) * 100)
	if pct < 0 {
		pct = 0
	}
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
	var ownerU *db.User
	if o != nil && o.UserID > 0 {
		if u, uerr := b.store.GetUser(b.botID, o.UserID); uerr == nil {
			ownerU = u
			st = b.effectiveDeliverySettings(u, st)
		}
	}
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
	showQR = b.effectiveShowQR(ownerU, showQR)

	var cardLines []string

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
		cardLines = append(cardLines, fmt.Sprintf("▪ کد سفارش: <code>%s</code>", esc(o.OrderCode)))
		cardLines = append(cardLines, fmt.Sprintf("▪ وضعیت: <b>%s</b>", esc(statusFa)))
		if o.ClientEmail != "" {
			cardLines = append(cardLines, fmt.Sprintf("▪ شناسه سرویس: <code>%s</code>", esc(o.ClientEmail)))
		}
		if srv != nil && srv.Name != "" {
			cardLines = append(cardLines, fmt.Sprintf("▪ سرور: <b>%s</b>", esc(srv.Name)))
		}
		if o.ExpiresAt > 0 {
			rem := time.Until(time.Unix(o.ExpiresAt, 0))
			if rem > 0 {
				cardLines = append(cardLines, fmt.Sprintf("▪ اعتبار باقی‌مانده: <b>%d روز و %d ساعت</b>", int(rem.Hours())/24, int(rem.Hours())%24))
			} else {
				cardLines = append(cardLines, "▪ اعتبار: <b>منقضی شده</b>")
			}
		}
		if o.ProductKind == "vpn_3xui" && srv != nil && o.ClientEmail != "" {
			cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
			tr, terr := cli.GetClientTraffic(o.ClientEmail)
			if terr != nil {
				if px := b.activeProxy(st); px != "" {
					cliPx := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, px)
					tr, terr = cliPx.GetClientTraffic(o.ClientEmail)
				}
			}
			if terr == nil && tr != nil {
				used := tr.Up + tr.Down
				totStr := "نامحدود"
				if tr.Total > 0 {
					totStr = fmtBytesGB(tr.Total)
				}
				cardLines = append(cardLines, fmt.Sprintf("▪ مصرف حجم: <code>%s / %s</code>", fmtBytesGB(used), totStr))
				cardLines = append(cardLines, fmt.Sprintf("▪ نمودار: <code>%s</code>", usageBar(used, tr.Total)))
			}
		}
	}

	if showFlags && o.SubURL != "" {
		insp := xui.InspectSubscriptionFlags(o.SubURL, b.activeProxy(st), refresh)
		if len(insp.Flags) > 0 {
			flLine := fmt.Sprintf("▪ کشورها: %s", strings.Join(insp.Flags, " "))
			if insp.ConfigCount > 0 {
				flLine += fmt.Sprintf(" (<b>%d</b> کانفیگ)", insp.ConfigCount)
			}
			cardLines = append(cardLines, flLine)
		} else if insp.ConfigCount > 0 {
			cardLines = append(cardLines, fmt.Sprintf("▪ تعداد کانفیگ‌ها: <b>%d</b>", insp.ConfigCount))
		}
	}

	cardOut := b.formatCard(st, esc(o.ProductName), cardLines)
	bulHTML := formatIconHTML(st.MsgBullet, st.MsgBulletCustomEmojiID, "▪")
	if showLink && o.SubURL != "" && st.ConfigDeliveryMode != "configs_only" {
		cardOut += fmt.Sprintf("\n\n%s لینک اشتراک (برای کپی لمس کنید):\n<code>%s</code>", bulHTML, esc(o.SubURL))
	}
	if o.SubURL != "" && (st.ConfigDeliveryMode == "configs_only" || st.ConfigDeliveryMode == "both") {
		if lines := xui.FetchRawConfigLines(o.SubURL, b.activeProxy(st)); len(lines) > 0 {
			cardOut += "\n\n" + bulHTML + " کانفیگ تکی اول:\n<code>" + esc(lines[0]) + "</code>"
		}
	}
	if o.DeliveredData != "" && o.SubURL == "" {
		cardOut += fmt.Sprintf("\n\n<pre>%s</pre>", esc(o.DeliveredData))
	}

	var kb [][]map[string]string
	if o.ProductKind == "vpn_3xui" {
		type svcBtnItem struct {
			key   string
			btn   map[string]string
			defFW bool
		}
		avail := map[string]svcBtnItem{
			"order_refresh": {key: "order_refresh", btn: btnE(st, "order_refresh", "↻ بروزرسانی مصرف", fmt.Sprintf("mb:ordref:%d", o.ID))},
		}
		if o.ProductID > 0 && db.BoolVal(st.ClientCanRenew, true) {
			avail["order_renew"] = svcBtnItem{key: "order_renew", btn: btnSE(st, "order_renew", "▸ تمدید سریع", fmt.Sprintf("mb:renew:%d", o.ID), "success", colOn)}
		}
		if db.BoolVal(st.ClientCanAddVolume, true) {
			avail["order_addvol"] = svcBtnItem{key: "order_addvol", btn: btnE(st, "order_addvol", "+ حجم اضافه", fmt.Sprintf("mb:addvol:%d", o.ID))}
		}
		if db.BoolVal(st.ClientCanAddTime, true) {
			avail["order_adddays"] = svcBtnItem{key: "order_adddays", btn: btnE(st, "order_adddays", "+ زمان اضافه", fmt.Sprintf("mb:adddays:%d", o.ID))}
		}
		if db.BoolVal(st.ClientCanViewConfigs, true) && o.SubURL != "" {
			avail["order_cfgs"] = svcBtnItem{key: "order_cfgs", btn: btnE(st, "order_cfgs", "▫ کانفیگ‌های تکی", fmt.Sprintf("mb:cfgs:%d", o.ID))}
		}
		if db.BoolVal(st.ClientCanRevokeSub, true) {
			avail["order_revoke"] = svcBtnItem{key: "order_revoke", btn: btnSE(st, "order_revoke", "↻ تغییر لینک", fmt.Sprintf("mb:revoke:%d", o.ID), "danger", colOn)}
		}
		if db.BoolVal(st.ClientCanResetTraffic, false) {
			avail["order_resettr"] = svcBtnItem{key: "order_resettr", btn: btnE(st, "order_resettr", "↻ ریست حجم", fmt.Sprintf("mb:resettr:%d", o.ID))}
		}
		if db.BoolVal(st.ClientCanDeleteService, true) {
			avail["order_delete"] = svcBtnItem{key: "order_delete", btn: btnSE(st, "order_delete", "✕ حذف سرویس", fmt.Sprintf("mb:delord:ask:%d", o.ID), "danger", colOn)}
		}
		if db.BoolVal(st.QuickAppEnabled, true) && o.SubURL != "" {
			avail["order_quickapp"] = svcBtnItem{key: "order_quickapp", btn: btnSE(st, "order_quickapp", "▸ افزودن سریع به برنامه", fmt.Sprintf("mb:quickapp:%d", o.ID), "primary", colOn), defFW: true}
		}

		layout := strings.ToLower(strings.TrimSpace(st.ServiceCardLayout))
		hasCustom := (layout != "" && layout != "classic") || len(st.ServiceCardOrder) > 0 || len(st.ButtonFullWidth) > 0
		if !hasCustom {
			// Clean 2-column classic grouping so buttons match message width and never clip
			row1 := []map[string]string{avail["order_refresh"].btn}
			if it, ok := avail["order_renew"]; ok {
				row1 = append(row1, it.btn)
			}
			kb = append(kb, row1)
			var row2 []map[string]string
			if it, ok := avail["order_addvol"]; ok {
				row2 = append(row2, it.btn)
			}
			if it, ok := avail["order_adddays"]; ok {
				row2 = append(row2, it.btn)
			}
			if len(row2) > 0 {
				kb = append(kb, row2)
			}
			var rest []map[string]string
			for _, k := range []string{"order_cfgs", "order_revoke", "order_resettr", "order_delete"} {
				if it, ok := avail[k]; ok {
					rest = append(rest, it.btn)
				}
			}
			for i := 0; i < len(rest); i += 2 {
				end := i + 2
				if end > len(rest) {
					end = len(rest)
				}
				kb = append(kb, rest[i:end])
			}
			if it, ok := avail["order_quickapp"]; ok {
				kb = append(kb, []map[string]string{it.btn})
			}
		} else {
			// Dynamic columns, full-width sizing, and custom ordering
			defOrder := []string{"order_refresh", "order_renew", "order_addvol", "order_adddays", "order_cfgs", "order_revoke", "order_resettr", "order_delete", "order_quickapp"}
			var ordered []svcBtnItem
			seen := map[string]bool{}
			for _, k := range st.ServiceCardOrder {
				if it, ok := avail[k]; ok && !seen[k] {
					seen[k] = true
					ordered = append(ordered, it)
				}
			}
			for _, k := range defOrder {
				if it, ok := avail[k]; ok && !seen[k] {
					seen[k] = true
					ordered = append(ordered, it)
				}
			}
			cols := 2
			hero := false
			switch layout {
			case "grid1":
				cols = 1
			case "grid3":
				cols = 3
			case "hero2":
				cols = 2
				hero = true
			case "hero3":
				cols = 3
				hero = true
			default: // grid2 or classic with custom order/fw
				cols = 2
			}
			var cur []map[string]string
			flush := func() {
				if len(cur) > 0 {
					kb = append(kb, cur)
					cur = nil
				}
			}
			for idx, it := range ordered {
				fw := it.defFW
				if st.ButtonFullWidth != nil {
					if v, has := st.ButtonFullWidth[it.key]; has {
						fw = v
					}
				}
				if cols == 1 || fw || (hero && idx == 0) {
					flush()
					kb = append(kb, []map[string]string{it.btn})
					continue
				}
				cur = append(cur, it.btn)
				if len(cur) >= cols {
					flush()
				}
			}
			flush()
		}
	} else if o.ProductKind == "mlicense" && o.SubID != "" {
		kb = append(kb,
			[]map[string]string{
				btnSE(st, "mlic_renew", "↻ تمدید لایسنس", fmt.Sprintf("mb:mlic:ext:%d", o.ID), "success", colOn),
				btnE(st, "mlic_hwid", "🔓 ریست HWID", fmt.Sprintf("mb:mlic:hwid:%d", o.ID)),
			},
			[]map[string]string{
				btnSE(st, "mlic_rotate", "🔑 چرخش توکن (کد جدید)", fmt.Sprintf("mb:mlic:rot:%d", o.ID), "danger", colOn),
			},
		)
	}
	backOrdersBtn := btnE(st, "back_orders", "‹ لیست سفارش‌ها", "mb:orders")
	backMenuBtn := btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home")
	fwBO := st.ButtonFullWidth != nil && st.ButtonFullWidth["back_orders"]
	fwBM := st.ButtonFullWidth != nil && st.ButtonFullWidth["back_menu"]
	if strings.ToLower(strings.TrimSpace(st.ServiceCardLayout)) == "grid1" || fwBO || fwBM {
		kb = append(kb, []map[string]string{backOrdersBtn}, []map[string]string{backMenuBtn})
	} else {
		kb = append(kb, []map[string]string{backOrdersBtn, backMenuBtn})
	}
	return cardOut, showQR && o.SubURL != "", kb
}

func (b *Bot) showOrderDetail(token string, uid, msgID, oid int64, refresh bool) {
	o, err := b.store.GetOrder(oid)
	if err != nil || o.UserID != uid || o.BotID != b.botID {
		b.showOrders(token, uid, msgID)
		return
	}
	st := b.settings()
	txt, wantQR, kb := b.buildOrderCard(o, refresh)

	if wantQR {
		b.sendChatAction(token, uid, "upload_photo")
		if refresh && msgID > 0 && len([]rune(txt)) <= 1000 {
			if b.editCaptionKB(token, uid, msgID, txt, kb) {
				return
			}
		}
		bgPath := ""
		tpl := ""
		if st.QRBgEnabled {
			bgPath = b.qrBgPath()
			tpl = st.QRTemplate
		}
		pngBytes, qerr := qrgen.GeneratePNG(o.SubURL, qrgen.Options{
			BgPath:   bgPath,
			Template: tpl,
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
					_, serr := b.sendPhotoMarkup(token, uid, "qrcode.png", pngBytes, txt, rm)
					if serr == nil {
						return
					}
					if noEmo, hadEmo := stripCustomEmojisOnly(replyKB); hadEmo {
						log.Printf("[bot#%d] qr reply photo custom_emoji rejected (chat=%d): %v — retrying without icon_custom_emoji_id", b.botID, uid, serr)
						if _, serr = b.sendPhotoMarkup(token, uid, "qrcode.png", pngBytes, txt, b.buildReplyMarkup(noEmo, st.InputPlaceholder)); serr == nil {
							return
						}
					}
					if plain, had := stripKBStyles(replyKB); had {
						log.Printf("[bot#%d] qr reply photo style/emoji rejected (chat=%d): %v — retrying plain keyboard", b.botID, uid, serr)
						if _, serr = b.sendPhotoMarkup(token, uid, "qrcode.png", pngBytes, txt, b.buildReplyMarkup(plain, st.InputPlaceholder)); serr == nil {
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
	if err != nil || o.BotID != b.botID || o.UserID != u.ID || o.ProductID <= 0 || o.Status != "active" {
		return
	}
	st := b.settings()
	p, err := b.store.GetProduct(o.ProductID)
	if err != nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
		b.render(token, u.ID, msgID, "✕ پلن اصلی این سرویس دیگر برای تمدید در دسترس نیست.", [][]map[string]string{{btn("‹ بازگشت", fmt.Sprintf("mb:ord:%d", oid))}})
		return
	}
	price, _, _ := b.userProductPrice(u, p, st)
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
		kb = append(kb, []map[string]string{btnS("💳 افزایش با کارت به کارت", "mb:topup:card", "success", db.BoolVal(st.ColoredButtons, true))})
	}
	kb = append(kb, []map[string]string{btnS("◈ شارژ با کارت هدیه", "mb:gift:redeem", "primary", db.BoolVal(st.ColoredButtons, true))})
	kb = append(kb, []map[string]string{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")})
	wLines := []string{
		fmt.Sprintf("▪ موجودی فعلی: <b>%d تومان</b>", u.BalanceIRR),
		fmt.Sprintf("▪ شناسه کاربری: <code>%d</code>", u.ID),
	}
	if u.GroupName != "" {
		wLines = append(wLines, fmt.Sprintf("▪ گروه کاربری: <b>%s</b>", esc(u.GroupName)))
	}
	b.render(token, u.ID, msgID, b.formatCard(st, b.btRaw(st, "wallet_title"), wLines), kb)
}

func extractInlineSearchTerms(raw string) []string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil
	}
	var terms []string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		l := strings.ToLower(s)
		if !seen[l] {
			seen[l] = true
			terms = append(terms, s)
		}
	}
	add(raw)
	if idx := strings.LastIndex(raw, "/"); idx >= 0 && idx+1 < len(raw) {
		seg := strings.TrimSpace(strings.SplitN(raw[idx+1:], "?", 2)[0])
		if len(seg) >= 2 {
			add(seg)
		}
	}
	if strings.Contains(raw, "://") {
		if idx := strings.Index(raw, "#"); idx >= 0 && idx+1 < len(raw) {
			add(raw[idx+1:])
		}
	}
	return terms
}

func (b *Bot) answerInlineQuery(token, iqID string, results []map[string]any, cacheTime int, switchText, switchParam string) {
	if iqID == "" {
		return
	}
	if results == nil {
		results = []map[string]any{}
	}
	payload := map[string]any{
		"inline_query_id": iqID,
		"results":         results,
		"cache_time":      cacheTime,
		"is_personal":     true,
	}
	if switchText != "" && switchParam != "" {
		payload["button"] = map[string]any{
			"text":            switchText,
			"start_parameter": switchParam,
		}
	}
	_, _, _ = b.tgAPI(token, "answerInlineQuery", payload, 10*time.Second)
}

func (b *Bot) botDeepLink(startParam string) string {
	b.mu.Lock()
	botUser := strings.TrimSpace(b.botUsername)
	b.mu.Unlock()
	if botUser == "" {
		return ""
	}
	if startParam == "" {
		return "https://t.me/" + botUser
	}
	return fmt.Sprintf("https://t.me/%s?start=%s", botUser, startParam)
}

func (b *Bot) handleInlineQuery(token string, st db.Settings, iq map[string]any) {
	iqID, _ := iq["id"].(string)
	query, _ := iq["query"].(string)
	from, _ := iq["from"].(map[string]any)
	var uid int64
	if f, ok := from["id"].(float64); ok {
		uid = int64(f)
	}
	if uid <= 0 {
		b.answerInlineQuery(token, iqID, nil, 5, "", "")
		return
	}

	admObj, isAdm := b.resolveAdmin(uid, st)
	admOp, isOp := b.resolveAdminOperator(uid, st)
	if isOp && db.BoolVal(st.AdminBotEnabled, true) {
		isAdm = true
	}
	isStaff := isAdm || isOp
	if !isStaff {
		if a, ok := b.store.GetTGAdmin(b.botID, uid); ok && a != nil && a.Enabled {
			isStaff = true
		}
	}

	q := strings.TrimSpace(query)

	// Customer / non-admin inline mode: buy products + lookup own orders/sub links
	if !isStaff {
		cu, _ := b.store.GetUser(b.botID, uid)
		if st.MaintenanceMode || (cu != nil && cu.Blocked) {
			b.answerInlineQuery(token, iqID, nil, 5, "", "")
			return
		}
		allowShopInline := !b.isLiteFor(cu, st) || liteActionAllowed("shop", st)
		results := make([]map[string]any, 0, 12)
		shopLink := b.botDeepLink("shop")

		// 1. If query looks like a sub link / order code / UUID, check user's own orders (case-insensitive)
		if q != "" {
			terms := extractInlineSearchTerms(q)
			seen := map[int64]bool{}
			for _, t := range terms {
				ords, err := b.store.SearchOrdersAdmin(b.botID, t, 8)
				if err != nil {
					continue
				}
				for _, o := range ords {
					if o.UserID != uid || seen[o.ID] {
						continue
					}
					seen[o.ID] = true
					lbl := strings.TrimSpace(o.ProductName)
					if lbl == "" {
						lbl = o.OrderCode
					}
					lines := []string{
						fmt.Sprintf("📦 <b>سفارش:</b> <code>%s</code> (%s)", esc(o.OrderCode), esc(o.Status)),
					}
					if o.ClientEmail != "" {
						lines = append(lines, fmt.Sprintf("👤 <b>کاربر:</b> <code>%s</code>", esc(o.ClientEmail)))
					}
					if o.SubURL != "" {
						lines = append(lines, fmt.Sprintf("🔗 <b>ساب:</b> <code>%s</code>", esc(o.SubURL)))
					}
					if o.ExpiresAt > 0 {
						lines = append(lines, fmt.Sprintf("⏳ <b>انقضا:</b> %s", time.Unix(o.ExpiresAt, 0).Format("2006-01-02")))
					}
					desc := fmt.Sprintf("وضعیت: %s", o.Status)
					if o.SubID != "" {
						desc += " | Sub: " + o.SubID
					}
					results = append(results, map[string]any{
						"type":        "article",
						"id":          fmt.Sprintf("myord-%d", o.ID),
						"title":       "استعلام: " + lbl,
						"description": desc,
						"input_message_content": map[string]any{
							"message_text": strings.Join(lines, "\n"),
							"parse_mode":   "HTML",
						},
					})
				}
			}
		}

		// 2. Also list user's own recent orders when query is empty or no match
		if len(results) == 0 {
			if myOrds, err := b.store.ListOrders(b.botID, uid, 5); err == nil {
				qLow := strings.ToLower(q)
				for _, o := range myOrds {
					if qLow != "" {
						hay := strings.ToLower(o.OrderCode + " " + o.ClientEmail + " " + o.SubID + " " + o.SubURL + " " + o.ClientUUID + " " + o.ProductName)
						if !strings.Contains(hay, qLow) {
							continue
						}
					}
					lbl := strings.TrimSpace(o.ProductName)
					if lbl == "" {
						lbl = o.OrderCode
					}
					lines := []string{
						fmt.Sprintf("📦 <b>سفارش:</b> <code>%s</code> (%s)", esc(o.OrderCode), esc(o.Status)),
					}
					if o.SubURL != "" {
						lines = append(lines, fmt.Sprintf("🔗 <b>ساب:</b> <code>%s</code>", esc(o.SubURL)))
					}
					if o.ExpiresAt > 0 {
						lines = append(lines, fmt.Sprintf("⏳ <b>انقضا:</b> %s", time.Unix(o.ExpiresAt, 0).Format("2006-01-02")))
					}
					resItem := map[string]any{
						"type":        "article",
						"id":          fmt.Sprintf("my-%d", o.ID),
						"title":       "سرویس من: " + lbl,
						"description": fmt.Sprintf("کد: %s | وضعیت: %s", o.OrderCode, o.Status),
						"input_message_content": map[string]any{
							"message_text": strings.Join(lines, "\n"),
							"parse_mode":   "HTML",
						},
					}
					if shopLink != "" {
						resItem["reply_markup"] = map[string]any{
							"inline_keyboard": [][]map[string]any{
								{{"text": "🛒 خرید / مدیریت در ربات", "url": shopLink}},
							},
						}
					}
					results = append(results, resItem)
				}
			}
		}

		// 3. Products catalog for buying (respecting VIP group, User Category & Lite Mode)
		if allowShopInline {
			if prods, err := b.store.ListProducts(b.botID, 0, true); err == nil {
				qLow := strings.ToLower(q)
				for i := range prods {
					p := &prods[i]
					if !b.isProductAllowedForUser(cu, p, st) {
						continue
					}
					if qLow != "" && !strings.Contains(strings.ToLower(p.Name+" "+p.Description), qLow) {
						continue
					}
					effIRR, _, _ := b.userProductPrice(cu, p, st)
					priceTxt := fmt.Sprintf("%d تومان", effIRR)
					desc := fmt.Sprintf("%s | %d گیگ · %d روز", priceTxt, p.TrafficGB, p.DurationDays)
					msgTxt := fmt.Sprintf("🛒 <b>%s</b>\n▪ قیمت: <b>%s</b>\n▪ حجم/مدت: <b>%d GB</b> · <b>%d روز</b>", esc(p.Name), esc(priceTxt), p.TrafficGB, p.DurationDays)
					itemMap := map[string]any{
						"type":        "article",
						"id":          fmt.Sprintf("prod-%d", p.ID),
						"title":       "🛒 خرید: " + p.Name,
						"description": desc,
						"input_message_content": map[string]any{
							"message_text": msgTxt,
							"parse_mode":   "HTML",
						},
					}
					buyURL := b.botDeepLink(fmt.Sprintf("buy_%d", p.ID))
					if buyURL != "" {
						itemMap["reply_markup"] = map[string]any{
							"inline_keyboard": [][]map[string]any{
								{{"text": "💳 تکمیل خرید در ربات", "url": buyURL}},
							},
						}
					}
					results = append(results, itemMap)
					if len(results) >= 12 {
						break
					}
				}
			}
		}

		if len(results) == 0 {
			msgTxt := "🛒 برای خرید سرویس یا استعلام لینک ساب وارد ربات شوید."
			if shopLink != "" {
				msgTxt = fmt.Sprintf("🛒 <a href=\"%s\">ورود به فروشگاه ربات</a>", esc(shopLink))
			}
			resItem := map[string]any{
				"type":        "article",
				"id":          "shop-cta",
				"title":       "🛒 خرید سرویس / استعلام لینک ساب",
				"description": "برای ثبت سفارش یا استعلام سرویس خود وارد ربات شوید.",
				"input_message_content": map[string]any{
					"message_text": msgTxt,
					"parse_mode":   "HTML",
				},
			}
			if shopLink != "" {
				resItem["reply_markup"] = map[string]any{
					"inline_keyboard": [][]map[string]any{
						{{"text": "🛒 باز کردن ربات", "url": shopLink}},
					},
				}
			}
			results = append(results, resItem)
		}

		b.answerInlineQuery(token, iqID, results, 10, "🛒 خرید / استعلام در ربات", "shop")
		return
	}

	// Staff / Admin / Operator inline mode: search across all bot orders/users + live 3X-UI & offer 1-click Bind button
	if q == "" {
		b.answerInlineQuery(token, iqID, []map[string]any{
			{
				"type":        "article",
				"id":          "hint",
				"title":       "🔗 اتصال یوزر یا جستجو (نام کاربری / لینک / ساب)",
				"description": "نام کاربری، ایمیل، UUID، شناسه یا لینک ساب را تایپ کنید تا دکمه اتصال ارسال شود.",
				"input_message_content": map[string]any{
					"message_text": "🔎 برای جستجو یا اتصال سرویس، نام کاربری، لینک یا ساب را کنار آیدی ربات بنویسید.",
				},
			},
		}, 15, "⚙️ پنل مدیریت", "admin")
		return
	}

	terms, pastedSubURL := extractRichInlineTerms(q)
	seenOrder := map[int64]bool{}
	var matches []db.Order
	for _, t := range terms {
		ords, err := b.store.SearchOrdersAdmin(b.botID, t, 12)
		if err != nil {
			continue
		}
		for _, o := range ords {
			if !seenOrder[o.ID] {
				seenOrder[o.ID] = true
				matches = append(matches, o)
				if len(matches) >= 12 {
					break
				}
			}
		}
		if len(matches) >= 12 {
			break
		}
	}

	if isOp && admOp != nil && !admOp.SuperAdmin && (admObj == nil || !admObj.SuperAdmin) {
		filtered := matches[:0]
		for _, o := range matches {
			if o.CreatedByAdminID == admOp.ID || o.UserID == admOp.TelegramID || o.UserID == 0 {
				filtered = append(filtered, o)
			}
		}
		matches = filtered
	}

	var liveMatches []inlineLiveMatch
	if len(matches) == 0 && len(terms) > 0 && (!isOp || admOp == nil || admOp.SuperAdmin || admOp.AssignedServerID > 0 || (admObj != nil && admObj.SuperAdmin)) {
		liveMatches = b.findLiveClientsForInline(st, admOp, terms, pastedSubURL)
	}

	results := b.buildStaffInlineBindResults(st, uid, admOp, matches, liveMatches)

	if len(results) == 0 {
		results = append(results, map[string]any{
			"type":        "article",
			"id":          "notfound",
			"title":       "کاربری یافت نشد",
			"description": "موردی با «" + q + "» در سفارش‌ها و سرورهای 3X-UI پیدا نشد.",
			"input_message_content": map[string]any{
				"message_text": fmt.Sprintf("🔎 موردی برای <code>%s</code> یافت نشد.", esc(q)),
				"parse_mode":   "HTML",
			},
		})
	}

	b.answerInlineQuery(token, iqID, results, 5, "⚙️ پنل مدیریت", "admin")
}

func liteActionAllowed(action string, st db.Settings) bool {
	act := strings.ToLower(strings.TrimSpace(action))
	if act == "" {
		return false
	}
	if act == "hide_kb" {
		return true
	}
	if len(st.LiteFeatures) > 0 {
		for _, f := range st.LiteFeatures {
			if strings.EqualFold(strings.TrimSpace(f), act) {
				return true
			}
		}
		return false
	}
	// Base Lite Mode default: ONLY Service Purchase (shop) & Service Inquiry/Lookup (lookup)
	return act == "shop" || act == "lookup"
}

func liteCallbackFeature(data string) string {
	switch {
	case data == "mb:home" || data == "mb:noop" || data == "mb:hidekb" || data == "mb:fj:check" || data == "mb:rules:accept" || strings.HasPrefix(data, "mb:op:") || strings.HasPrefix(data, "mb:sub:") || strings.HasPrefix(data, "mb:cname:") || strings.HasPrefix(data, "mb:pay:check:"):
		return ""
	case data == "mb:lookup":
		return "lookup"
	case data == "mb:shop" || strings.HasPrefix(data, "mb:shop:") || strings.HasPrefix(data, "mb:cat:") || strings.HasPrefix(data, "mb:prod:") || strings.HasPrefix(data, "mb:buy:"):
		return "shop"
	case data == "mb:orders" || strings.HasPrefix(data, "mb:ord:") || strings.HasPrefix(data, "mb:ordref:") || strings.HasPrefix(data, "mb:cfgs:") || strings.HasPrefix(data, "mb:renew:") || strings.HasPrefix(data, "mb:addvol:") || strings.HasPrefix(data, "mb:adddays:") || strings.HasPrefix(data, "mb:revoke:") || strings.HasPrefix(data, "mb:delord:") || strings.HasPrefix(data, "mb:resettr:") || strings.HasPrefix(data, "mb:mlic:"):
		return "orders"
	case data == "mb:wallet" || strings.HasPrefix(data, "mb:topup:"):
		return "wallet"
	case data == "mb:profile":
		return "profile"
	case strings.HasPrefix(data, "mb:custom:"):
		return "custom_plan"
	case data == "mb:trial":
		return "trial"
	case strings.HasPrefix(data, "mb:quickapp:"):
		return "quick_app"
	case data == "mb:support" || strings.HasPrefix(data, "mb:ticket:"):
		return "support"
	case data == "mb:help" || strings.HasPrefix(data, "mb:tut:") || strings.HasPrefix(data, "mb:tutid:"):
		return "help"
	case data == "mb:rules":
		return "rules"
	case strings.HasPrefix(data, "mb:coupon:"):
		return "coupons"
	case strings.HasPrefix(data, "mb:gift:"):
		return "gift_redeem"
	case data == "mb:ref":
		return "referral"
	case data == "mb:invite":
		return "invite"
	case strings.HasPrefix(data, "mb:wheel"):
		return "wheel"
	case strings.HasPrefix(data, "mb:agent"):
		return "agent"
	case data == "mb:status":
		return "status"
	case data == "mb:welcome":
		return "welcome"
	case strings.HasPrefix(data, "mb:lang:"):
		return "lang"
	default:
		return ""
	}
}

func (b *Bot) startServiceLookup(token string, u *db.User, msgID int64, st db.Settings) {
	b.setState(u.ID, &tgState{Step: "service_lookup", MenuMsgID: msgID})
	var kb [][]map[string]string
	if myOrds, err := b.store.ListOrders(b.botID, u.ID, 6); err == nil && len(myOrds) > 0 {
		for _, o := range myOrds {
			if o.ClientEmail == "" && o.OrderCode == "" {
				continue
			}
			lbl := o.ClientEmail
			if lbl == "" {
				lbl = o.OrderCode
			}
			kb = append(kb, []map[string]string{btn("▪ " + lbl + " (" + o.Status + ")", fmt.Sprintf("mb:ord:%d", o.ID))})
		}
	}
	kb = append(kb, []map[string]string{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")})
	txt := "<b>استعلام وضعیت سرویس</b>\n────────────────────\nلینک اشتراک (Sub Link)، کانفیگ، کد سفارش یا نام کاربری سرویس خود را ارسال کنید:"
	b.render(token, u.ID, msgID, txt, kb)
}

func (b *Bot) handleServiceLookupInput(token string, u *db.User, userMsgID int64, active *tgState, raw string, st db.Settings) {
	q := strings.TrimSpace(raw)
	if q == "" {
		return
	}
	if !b.allowBotAction(u.ID, "lookup", 8, time.Minute) {
		b.setState(u.ID, nil)
		b.render(token, u.ID, active.MenuMsgID, "⏳ تعداد درخواست‌های استعلام بیش از حد مجاز است. لطفاً یک دقیقه دیگر دوباره تلاش کنید.", [][]map[string]string{{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
		return
	}
	colOn := db.BoolVal(st.ColoredButtons, true)
	terms, pastedSubURL := extractRichInlineTerms(q)
	if len(terms) == 0 {
		terms = []string{q}
	}
	termSet := map[string]bool{}
	for _, t := range terms {
		termSet[strings.ToLower(strings.TrimSpace(t))] = true
	}

	// 1. Check user's own orders first (case-insensitive)
	if myOrds, err := b.store.ListOrders(b.botID, u.ID, 30); err == nil {
		for _, o := range myOrds {
			for _, field := range []string{o.OrderCode, o.ClientEmail, o.SubID, o.SubURL, o.ClientUUID} {
				f := strings.ToLower(strings.TrimSpace(field))
				if f != "" && termSet[f] {
					b.setState(u.ID, nil)
					b.showOrderDetail(token, u.ID, active.MenuMsgID, o.ID, true)
					return
				}
			}
		}
	}

	// 2. Live 3X-UI lookup: for customer privacy, only allow high-entropy tokens (UUID / SubID >= 12 chars or pasted Sub URL)
	// so attackers cannot enumerate short sequential client usernames across servers.
	var highEntropyTerms []string
	highEntropySet := map[string]bool{}
	for _, t := range terms {
		tt := strings.TrimSpace(t)
		if len(tt) >= 12 {
			highEntropyTerms = append(highEntropyTerms, tt)
			highEntropySet[strings.ToLower(tt)] = true
		}
	}
	var picked *inlineLiveMatch
	if len(highEntropyTerms) > 0 || pastedSubURL != "" {
		liveMatches := b.findLiveClientsForInline(st, nil, highEntropyTerms, pastedSubURL)
		for i := range liveMatches {
			rec := liveMatches[i].Record
			if rec == nil {
				continue
			}
			for _, field := range []string{rec.UUID, rec.SubID} {
				f := strings.ToLower(strings.TrimSpace(field))
				if f != "" && highEntropySet[f] {
					picked = &liveMatches[i]
					break
				}
			}
			if picked == nil && pastedSubURL != "" && (rec.UUID != "" || rec.SubID != "") {
				picked = &liveMatches[i]
			}
			if picked != nil {
				break
			}
		}
	}

	if picked == nil || picked.Record == nil {
		b.setState(u.ID, nil)
		kb := [][]map[string]string{
			{btnS("استعلام مجدد", "mb:lookup", "primary", colOn)},
			{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")},
		}
		b.render(token, u.ID, active.MenuMsgID, "✕ سرویسی با مشخصات ارسالی یافت نشد.\nلطفاً لینک اشتراک (Sub Link)، کانفیگ یا UUID دقیق سرویس خود را ارسال کنید.", kb)
		return
	}

	b.setState(u.ID, nil)
	rec := picked.Record
	used := rec.Up + rec.Down
	if used < 0 {
		used = 0
	}
	totalStr := "نامحدود"
	remStr := "نامحدود"
	barLine := ""
	depleted := false
	if rec.Total > 0 {
		totalStr = fmtBytesGB(rec.Total)
		rem := rec.Total - used
		if rem <= 0 {
			rem = 0
			depleted = true
		}
		remStr = fmtBytesGB(rem)
		pct := int((used * 100) / rec.Total)
		if pct < 0 {
			pct = 0
		}
		if pct > 100 {
			pct = 100
		}
		filled := pct / 10
		barLine = fmt.Sprintf("\n▪ نمودار مصرف: <code>[%s%s] %d%%</code>", strings.Repeat("█", filled), strings.Repeat("░", 10-filled), pct)
	}
	expStr := "نامحدود"
	expired := false
	if rec.ExpiryTime > 0 {
		expT := time.Unix(rec.ExpiryTime/1000, 0)
		diff := time.Until(expT)
		if diff <= 0 {
			expired = true
			expStr = "منقضی‌شده (" + expT.Format("2006-01-02") + ")"
		} else {
			daysLeft := int(diff.Hours() / 24)
			hrsLeft := int(diff.Hours()) % 24
			expStr = fmt.Sprintf("%d روز و %d ساعت (%s)", daysLeft, hrsLeft, expT.Format("2006-01-02"))
		}
	}
	statusStr := "فعال"
	if !rec.Enable {
		statusStr = "غیرفعال"
	} else if expired {
		statusStr = "منقضی‌شده"
	} else if depleted {
		statusStr = "اتمام حجم"
	}

	txt := fmt.Sprintf(
		"<b>نتیجه استعلام سرویس</b>\n────────────────────\n▪ سرویس: <code>%s</code>\n▪ سرور: <b>%s</b>\n▪ وضعیت: <b>%s</b>\n▪ مصرف‌شده: <b>%s</b> از <b>%s</b>\n▪ حجم باقی‌مانده: <b>%s</b>%s\n▪ اعتبار: <b>%s</b>",
		esc(rec.Email), esc(picked.Server.Name), statusStr, fmtBytesGB(used), totalStr, remStr, barLine, expStr,
	)
	kb := [][]map[string]string{
		{btnS("استعلام سرویس دیگر", "mb:lookup", "cyan", colOn)},
	}
	if !b.isLiteFor(u, st) || liteActionAllowed("shop", st) {
		kb = append(kb, []map[string]string{btnS("خرید سرویس جدید", "mb:shop", "primary", colOn)})
	}
	kb = append(kb, []map[string]string{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")})
	b.render(token, u.ID, active.MenuMsgID, txt, kb)
}

func (b *Bot) SyncCommandsAsync() {
	st := b.settings()
	tok := strings.TrimSpace(st.BotToken)
	if !st.BotEnabled || tok == "" {
		return
	}
	go func() {
		_, _, _ = b.tgAPI(tok, "setMyCommands", map[string]any{
			"commands": b.resolveBotCommands(st),
		}, 10*time.Second)
	}()
}

// PushMenuPreview immediately sends the freshly saved Admin or Customer menu keyboard
// to the given Telegram chat so changes made in Mini App or Panel apply instantly.
func (b *Bot) PushMenuPreview(chatID int64, scope string) error {
	st := b.settings()
	tok := strings.TrimSpace(st.BotToken)
	if tok == "" {
		return fmt.Errorf("توکن ربات تنظیم نشده است")
	}
	if chatID <= 0 {
		for id := range parseAdmins(st.AdminIDs) {
			if id > 0 {
				chatID = id
				break
			}
		}
	}
	if chatID <= 0 {
		return fmt.Errorf("شناسه تلگرام ادمین برای ارسال پیش‌نمایش یافت نشد")
	}
	u, err := b.store.GetUser(b.botID, chatID)
	if err != nil || u == nil {
		u = &db.User{ID: chatID, BotID: b.botID, FullName: "Admin", Lang: st.Language}
	}
	sc := strings.ToLower(strings.TrimSpace(scope))
	if sc == "client" || sc == "customer" {
		hdr, inlineKB, replyKB := b.buildMainMenu(u, st, false, false)
		hdr = "<b>پیش‌نمایش زنده منوی مشتری</b>\n────────────────────\n" + hdr
		if st.MenuMode == "reply" {
			b.setReplyMap(u.ID, nil)
			b.sendReplyKB(tok, u.ID, hdr, replyKB, st.InputPlaceholder)
			return nil
		}
		if st.MenuMode == "hybrid" {
			b.sendReplyKB(tok, u.ID, b.bt(st, u, "hybrid_menu_ready"), replyKB, st.InputPlaceholder)
		} else {
			b.ensureInlineNoReplyKB(tok, u.ID, st, true)
		}
		b.sendKB(tok, u.ID, hdr, inlineKB)
		return nil
	}
	if isInlineMenuMode(st) {
		b.ensureInlineNoReplyKB(tok, chatID, st, true)
	}
	if admOp, ok := b.resolveAdminOperator(chatID, st); ok && db.BoolVal(st.AdminBotEnabled, true) {
		b.showAdminBotHomeOpts(tok, u, 0, admOp, st, false)
		return nil
	}
	_, isAdm := b.resolveAdmin(chatID, st)
	b.sendMainMenuOpts(tok, u, 0, st, isAdm, false)
	return nil
}

func (b *Bot) handleHideReplyKeyboard(token string, u *db.User, st db.Settings) {
	if u == nil {
		return
	}
	b.removeReplyKeyboard(token, u.ID, true)
	// Use sendKB directly (not render) so reply mode does not immediately re-open the bottom keyboard.
	b.sendKB(token, u.ID,
		b.tr(u, "✓ کیبورد پایین بسته شد.\n<i>برای نمایش دوباره منو روی دکمه زیر بزنید یا /start بفرستید.</i>", "✓ Bottom keyboard hidden.\n<i>Tap below or send /start to open the menu again.</i>"),
		[][]map[string]string{{btnE(st, "back_menu", b.btRaw(st, "back_to_menu_btn"), "mb:home")}})
}

// RemoveKeyboardForChat sends a silent remove_keyboard payload to a single chat (e.g. active admin).
func (b *Bot) RemoveKeyboardForChat(chatID int64) error {
	st := b.settings()
	tok := strings.TrimSpace(st.BotToken)
	if tok == "" {
		return fmt.Errorf("توکن ربات تنظیم نشده است")
	}
	if chatID <= 0 {
		for id := range parseAdmins(st.AdminIDs) {
			if id > 0 {
				chatID = id
				break
			}
		}
	}
	if chatID <= 0 {
		return fmt.Errorf("شناسه تلگرام برای بستن کیبورد یافت نشد")
	}
	b.removeReplyKeyboard(tok, chatID, true)
	return nil
}

// RemoveKeyboardForAll asynchronously sends remove_keyboard to all known users and admins of this bot.
func (b *Bot) RemoveKeyboardForAll() (int, error) {
	st := b.settings()
	tok := strings.TrimSpace(st.BotToken)
	if tok == "" {
		return 0, fmt.Errorf("توکن ربات تنظیم نشده است")
	}
	seen := map[int64]bool{}
	var targets []int64
	addTarget := func(id int64) {
		if id > 0 && !seen[id] {
			seen[id] = true
			targets = append(targets, id)
		}
	}
	for _, id := range b.store.ListAllUserIDs(b.botID) {
		addTarget(id)
	}
	for id := range parseAdmins(st.AdminIDs) {
		addTarget(id)
	}
	if len(targets) == 0 {
		return 0, nil
	}
	b.resetReplyKBCleared()
	go func(token string, ids []int64) {
		for _, id := range ids {
			b.removeReplyKeyboard(token, id, true)
			time.Sleep(50 * time.Millisecond)
		}
	}(tok, targets)
	return len(targets), nil
}
