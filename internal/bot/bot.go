package bot

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/fulfill"
	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/payment"
	"github.com/htzserv/MBot/internal/version"
)

type tgState struct {
	Step      string // "topup_amt" | "card_receipt"
	PaymentID int64
	MenuMsgID int64
	Created   time.Time
}

type Bot struct {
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
}

func New(store *db.Store, fulfiller *fulfill.Service) *Bot {
	return &Bot{
		store:     store,
		fulfiller: fulfiller,
		stopCh:    make(chan struct{}),
		reloadCh:  make(chan struct{}, 2),
		states:    map[int64]*tgState{},
	}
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
	Connected   bool   `json:"connected"`
	BotUsername string `json:"bot_username"`
	ViaProxy    bool   `json:"via_proxy"`
	LastError   string `json:"last_error"`
}

func (b *Bot) Status() BotStatus {
	b.mu.Lock()
	defer b.mu.Unlock()
	return BotStatus{
		Connected:   b.connected,
		BotUsername: b.botUsername,
		ViaProxy:    b.viaProxy,
		LastError:   b.lastError,
	}
}

func (b *Bot) tgAPI(token, method string, payload any, timeout time.Duration) (map[string]any, bool, error) {
	st := b.store.GetSettings()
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
	if st.UseProxyTelegram && st.SocksProxy != "" && netutil.IsProxyReachable(st.SocksProxy) {
		raw, err = doReq(st.SocksProxy)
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

func (b *Bot) SendMessage(chatID int64, html string) {
	st := b.store.GetSettings()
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
	if err != nil {
		log.Printf("[bot] sendMessage to %d failed: %v", chatID, err)
		return 0
	}
	if rm, ok := res["result"].(map[string]any); ok {
		if mid, ok := rm["message_id"].(float64); ok {
			return int64(mid)
		}
	}
	return 0
}

func (b *Bot) render(token string, chatID, msgID int64, html string, kb [][]map[string]string) int64 {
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

func btn(text, cb string) map[string]string  { return map[string]string{"text": text, "callback_data": cb} }
func ubtn(text, u string) map[string]string  { return map[string]string{"text": text, "url": u} }
func esc(s string) string                    { return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s) }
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

func (b *Bot) resolveAdmin(uid int64, st db.Settings) (*db.TGAdmin, bool) {
	if a, ok := b.store.GetTGAdmin(uid); ok {
		if !a.Enabled {
			return nil, false
		}
		return a, true
	}
	if parseAdmins(st.AdminIDs)[uid] {
		return &db.TGAdmin{
			TelegramID: uid, Name: "Admin", SuperAdmin: true,
			CanPayments: true, CanOrders: true, CanUsers: true, CanBroadcast: true, Enabled: true,
		}, true
	}
	return nil, false
}

func (b *Bot) notifyPaymentAdmins(token string, st db.Settings, html string, kb [][]map[string]string) {
	sent := map[int64]bool{}
	if list, err := b.store.ListTGAdmins(); err == nil {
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

// TestConnection verifies BotToken via getMe and optionally sends a test message to the first admin.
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
	if targetChatID == 0 {
		if list, err := b.store.ListTGAdmins(); err == nil {
			for _, a := range list {
				if a.Enabled {
					targetChatID = a.TelegramID
					break
				}
			}
		}
	}
	// Ensure no stale webhook blocks long polling
	_, _, _ = b.tgAPI(token, "deleteWebhook", map[string]any{"drop_pending_updates": false}, 10*time.Second)
	if targetChatID > 0 {
		_, _, serr := b.tgAPI(token, "sendMessage", map[string]any{
			"chat_id":    targetChatID,
			"text":       "✓ <b>اتصال ربات MBot برقرار شد!</b>\nبرای باز کردن منوی فروشگاه و پنل ادمین دستور <code>/start</code> را ارسال کنید.",
			"parse_mode": "HTML",
		}, 15*time.Second)
		if serr != nil {
			return uname, viaPx, fmt.Errorf("connected to @%s, but failed to message admin %d: %w (send /start to the bot first)", uname, targetChatID, serr)
		}
	}
	return uname, viaPx, nil
}

// Broadcast sends an HTML message to all non-blocked Telegram users asynchronously and returns target count.
func (b *Bot) Broadcast(htmlText string) (int, error) {
	st := b.store.GetSettings()
	if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" {
		return 0, fmt.Errorf("telegram bot is disabled or token is empty")
	}
	ids := b.store.ListAllUserIDs()
	go func(tok, msg string, targets []int64) {
		for _, uid := range targets {
			b.sendKB(tok, uid, msg, nil)
			time.Sleep(50 * time.Millisecond)
		}
	}(st.BotToken, htmlText, ids)
	return len(ids), nil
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
			st := b.store.GetSettings()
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
				b.mu.Unlock()
				if err != nil {
					log.Printf("[bot] getMe failed (via_proxy=%v): %v", viaPx, err)
					select {
					case <-b.reloadCh:
					case <-b.stopCh:
						return
					case <-time.After(8 * time.Second):
					}
					continue
				}
				// Clear any existing webhook (e.g. from Mirza/PHP) so long polling getUpdates works immediately!
				if _, _, dwErr := b.tgAPI(st.BotToken, "deleteWebhook", map[string]any{"drop_pending_updates": false}, 10*time.Second); dwErr != nil {
					log.Printf("[bot] deleteWebhook warning: %v", dwErr)
				}
				_, _, _ = b.tgAPI(st.BotToken, "setMyCommands", map[string]any{
					"commands": []map[string]string{
						{"command": "start", "description": "منوی اصلی فروشگاه"},
						{"command": "shop", "description": "خرید سرویس و محصولات"},
						{"command": "orders", "description": "سرویس‌ها و سفارش‌های من"},
						{"command": "wallet", "description": "کیف پول و شارژ حساب"},
					},
				}, 10*time.Second)
				log.Printf("[bot] connected as @%s (via_proxy=%v, webhook cleared)", b.botUsername, viaPx)
			}

			res, viaPx, err := b.tgAPI(st.BotToken, "getUpdates", map[string]any{
				"offset":  offset,
				"timeout": 25,
			}, 35*time.Second)
			if err != nil {
				log.Printf("[bot] getUpdates failed (via_proxy=%v): %v", viaPx, err)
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

func (b *Bot) mainMenu(u *db.User, st db.Settings, isAdmin bool) (string, [][]map[string]string) {
	brand := st.BrandName
	if brand == "" {
		brand = "MBot Store"
	}
	hdr := fmt.Sprintf(
		"<b>%s</b>\n────────────────────\n▪ کاربر: <b>%s</b> (<code>%d</code>)\n▪ موجودی کیف پول: <b>%d تومان</b>\n\nبخش مورد نظر را انتخاب کنید:",
		esc(brand), esc(u.FullName), u.ID, u.BalanceIRR,
	)
	kb := [][]map[string]string{
		{btn("◆ خرید سرویس / محصول", "mb:shop"), btn("▪ سرویس‌های من", "mb:orders")},
		{btn("◈ کیف پول و شارژ", "mb:wallet"), btn("◎ پشتیبانی", "mb:support")},
	}
	if isAdmin {
		kb = append(kb, []map[string]string{btn("≡ پنل مدیریت ادمین", "mb:admin")})
	}
	return hdr, kb
}

func (b *Bot) handleUpdate(token string, upd map[string]any) {
	st := b.store.GetSettings()

	if cb, ok := upd["callback_query"].(map[string]any); ok {
		cbID, _ := cb["id"].(string)
		data, _ := cb["data"].(string)
		from, _ := cb["from"].(map[string]any)
		msg, _ := cb["message"].(map[string]any)
		uid := int64(0)
		msgID := int64(0)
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
		u, _ := b.store.UpsertUser(uid, uname, fname, st.Language)
		admObj, isAdm := b.resolveAdmin(uid, st)
		if u != nil && u.Blocked && !isAdm {
			b.answerCB(token, cbID, "حساب شما مسدود است")
			return
		}
		b.answerCB(token, cbID, "")
		b.handleCallback(token, u, msgID, data, admObj, st)
		return
	}

	msg, ok := upd["message"].(map[string]any)
	if !ok {
		return
	}
	from, _ := msg["from"].(map[string]any)
	uid := int64(0)
	userMsgID := int64(0)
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
	u, err := b.store.UpsertUser(uid, uname, fname, st.Language)
	if err != nil {
		log.Printf("[bot] UpsertUser(%d) failed: %v", uid, err)
		return
	}
	admObj, isAdm := b.resolveAdmin(uid, st)
	if u.Blocked && !isAdm {
		b.sendKB(token, uid, "✕ دسترسی حساب شما توسط مدیریت محدود شده است.", nil)
		return
	}

	text, _ := msg["text"].(string)
	caption, _ := msg["caption"].(string)
	_, hasPhoto := msg["photo"]
	text = strings.TrimSpace(text)

	if strings.HasPrefix(text, "/") {
		b.setState(uid, nil)
		cmd := strings.ToLower(strings.Fields(text)[0])
		if at := strings.Index(cmd, "@"); at > 0 {
			cmd = cmd[:at]
		}
		switch cmd {
		case "/shop":
			b.showCategories(token, uid, 0)
		case "/orders":
			b.showOrders(token, uid, 0)
		case "/wallet":
			b.showWallet(token, u, 0, st)
		case "/admin":
			if admObj != nil {
				b.handleCallback(token, u, 0, "mb:admin", admObj, st)
			} else {
				txt, kb := b.mainMenu(u, st, false)
				b.sendKB(token, uid, txt, kb)
			}
		default:
			txt, kb := b.mainMenu(u, st, admObj != nil)
			b.sendKB(token, uid, txt, kb)
		}
		return
	}

	if active := b.getState(uid); active != nil {
		b.handleWizardInput(token, u, userMsgID, active, text, caption, hasPhoto, st)
		return
	}

	txt, kb := b.mainMenu(u, st, admObj != nil)
	b.sendKB(token, uid, txt, kb)
}

func (b *Bot) handleCallback(token string, u *db.User, msgID int64, data string, adm *db.TGAdmin, st db.Settings) {
	isAdmin := adm != nil
	uid := u.ID
	switch {
	case data == "mb:home":
		b.setState(uid, nil)
		txt, kb := b.mainMenu(u, st, isAdmin)
		b.render(token, uid, msgID, txt, kb)

	case data == "mb:shop":
		b.setState(uid, nil)
		b.showCategories(token, uid, msgID)

	case strings.HasPrefix(data, "mb:cat:"):
		cid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:cat:"), 10, 64)
		b.showProducts(token, uid, msgID, cid)

	case strings.HasPrefix(data, "mb:prod:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:prod:"), 10, 64)
		b.showProductDetail(token, u, msgID, pid, st)

	case strings.HasPrefix(data, "mb:buy:wallet:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:buy:wallet:"), 10, 64)
		b.buyWithWallet(token, u, msgID, pid)

	case strings.HasPrefix(data, "mb:buy:card:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:buy:card:"), 10, 64)
		b.startCardPayment(token, u, msgID, pid, 0, st)

	case strings.HasPrefix(data, "mb:buy:crypto:"):
		pid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:buy:crypto:"), 10, 64)
		b.startCryptoPayment(token, u, msgID, pid, 0, st)

	case data == "mb:orders":
		b.showOrders(token, uid, msgID)

	case strings.HasPrefix(data, "mb:ord:"):
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:ord:"), 10, 64)
		b.showOrderDetail(token, uid, msgID, oid)

	case data == "mb:wallet":
		b.showWallet(token, u, msgID, st)

	case data == "mb:topup:card":
		b.setState(uid, &tgState{Step: "topup_amt", MenuMsgID: msgID})
		b.render(token, uid, msgID, "<b>◈ شارژ کیف پول (کارت‌به‌کارت)</b>\n────────────────────\nمبلغ شارژ را به <b>تومان</b> وارد و ارسال کنید (مثلاً <code>150000</code>):", [][]map[string]string{
			{btn("‹ بازگشت", "mb:wallet")},
		})

	case data == "mb:support":
		sup := st.SupportUser
		if sup == "" {
			sup = "پشتیبانی هنوز تنظیم نشده است."
		}
		b.render(token, uid, msgID, fmt.Sprintf("<b>◎ پشتیبانی</b>\n────────────────────\nارتباط با مدیریت: <b>%s</b>", esc(sup)), [][]map[string]string{
			{btn("‹ منوی اصلی", "mb:home")},
		})

	case data == "mb:admin":
		if !isAdmin {
			return
		}
		ds := b.store.GetDashboardStats()
		txt := fmt.Sprintf(
			"<b>≡ پنل مدیریت MBot v%s</b>\n────────────────────\n"+
				"▪ سرورهای 3X-UI: <b>%d/%d</b> آنلاین\n"+
				"▪ کل کاربران: <b>%d</b> | سفارش فعال: <b>%d</b>\n"+
				"▪ موجودی انبار دیجیتال: <b>%d</b>\n"+
				"▪ تراکنش در انتظار تایید: <b>%d</b>\n"+
				"▪ کل فروش تاییدشده: <b>%d تومان</b>",
			version.Current, ds.ServersOnline, ds.ServersTotal,
			ds.UsersTotal, ds.OrdersActive, ds.StockAvailable, ds.PaymentsWait, ds.RevenueIRR,
		)
		kb := [][]map[string]string{
			{btn("◈ تراکنش‌های در انتظار تایید", "mb:adm:pays")},
			{btn("‹ منوی اصلی", "mb:home")},
		}
		b.render(token, uid, msgID, txt, kb)

	case data == "mb:adm:pays":
		if !isAdmin || (!adm.SuperAdmin && !adm.CanPayments) {
			b.render(token, uid, msgID, "✕ شما مجوز تایید تراکنش‌های مالی را ندارید.", [][]map[string]string{{btn("‹ پنل ادمین", "mb:admin")}})
			return
		}
		pays, _ := b.store.ListPayments("waiting", 10)
		var kb [][]map[string]string
		var sb strings.Builder
		sb.WriteString("<b>◈ تراکنش‌های در انتظار تایید</b>\n────────────────────\n")
		if len(pays) == 0 {
			sb.WriteString("موردی در صف انتظار وجود ندارد.")
		}
		for _, p := range pays {
			sb.WriteString(fmt.Sprintf("▪ <code>%s</code> | کاربر <code>%d</code> | <b>%d تومان</b>\n", esc(p.RefCode), p.UserID, p.AmountIRR))
			kb = append(kb, []map[string]string{
				btn(fmt.Sprintf("✓ تایید %s", p.RefCode), fmt.Sprintf("mb:adm:ok:%d", p.ID)),
				btn(fmt.Sprintf("× رد %s", p.RefCode), fmt.Sprintf("mb:adm:no:%d", p.ID)),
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

func (b *Bot) showCategories(token string, uid, msgID int64) {
	cats, _ := b.store.ListCategories(true)
	var kb [][]map[string]string
	for _, c := range cats {
		kb = append(kb, []map[string]string{btn("▪ "+c.Name, fmt.Sprintf("mb:cat:%d", c.ID))})
	}
	if len(cats) == 0 {
		// Show all enabled products directly if no categories defined
		b.showProducts(token, uid, msgID, 0)
		return
	}
	kb = append(kb, []map[string]string{btn("‹ منوی اصلی", "mb:home")})
	b.render(token, uid, msgID, "<b>◆ فروشگاه — انتخاب دسته‌بندی</b>\n────────────────────\nدسته‌بندی مورد نظر را انتخاب کنید:", kb)
}

func (b *Bot) showProducts(token string, uid, msgID, catID int64) {
	prods, _ := b.store.ListProducts(catID, true)
	var kb [][]map[string]string
	for _, p := range prods {
		lbl := fmt.Sprintf("◆ %s · %d تومان", p.Name, p.PriceIRR)
		if p.Kind == "digital_stock" {
			lbl = fmt.Sprintf("◆ %s (%d عدد) · %d تومان", p.Name, p.StockAvail, p.PriceIRR)
		}
		kb = append(kb, []map[string]string{btn(lbl, fmt.Sprintf("mb:prod:%d", p.ID))})
	}
	back := "mb:shop"
	if catID == 0 {
		back = "mb:home"
	}
	kb = append(kb, []map[string]string{btn("‹ بازگشت", back)})
	txt := "<b>◆ انتخاب محصول</b>\n────────────────────\nبرای مشاهده جزئیات و خرید روی محصول بزنید:"
	if len(prods) == 0 {
		txt = "<b>◆ فروشگاه</b>\n────────────────────\nفعلاً محصول فعالی ثبت نشده است."
	}
	b.render(token, uid, msgID, txt, kb)
}

func (b *Bot) showProductDetail(token string, u *db.User, msgID, pid int64, st db.Settings) {
	p, err := b.store.GetProduct(pid)
	if err != nil {
		b.showCategories(token, u.ID, msgID)
		return
	}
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
	priceLine := fmt.Sprintf("<b>%d تومان</b>", p.PriceIRR)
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
		if p.PriceIRR > 0 && u.BalanceIRR >= p.PriceIRR {
			kb = append(kb, []map[string]string{btn("✓ پرداخت از کیف پول (آنی)", fmt.Sprintf("mb:buy:wallet:%d", p.ID))})
		}
		if st.CardEnabled && st.CardNumber != "" {
			kb = append(kb, []map[string]string{btn("▪ پرداخت کارت‌به‌کارت", fmt.Sprintf("mb:buy:card:%d", p.ID))})
		}
		if st.CryptoEnabled && (st.NOWPaymentsAPIKey != "" || (st.ManualCryptoEnabled && st.ManualCryptoWallet != "")) {
			kb = append(kb, []map[string]string{btn("◈ پرداخت ارزی (Crypto / USDT)", fmt.Sprintf("mb:buy:crypto:%d", p.ID))})
		}
	} else {
		txt += "\n\n<i>✕ موجودی این کالا در حال حاضر به اتمام رسیده است.</i>"
	}
	kb = append(kb, []map[string]string{btn("‹ بازگشت", fmt.Sprintf("mb:cat:%d", p.CategoryID))})
	b.render(token, u.ID, msgID, txt, kb)
}

func (b *Bot) buyWithWallet(token string, u *db.User, msgID, pid int64) {
	p, err := b.store.GetProduct(pid)
	if err != nil {
		return
	}
	if p.Kind == "digital_stock" && p.StockAvail <= 0 {
		b.render(token, u.ID, msgID, "✕ موجودی این کالا به اتمام رسیده است.", [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
		return
	}
	if _, err := b.store.DeductUserBalanceAtomic(u.ID, p.PriceIRR); err != nil {
		b.render(token, u.ID, msgID, "✕ موجودی کیف پول شما کافی نیست.", [][]map[string]string{{btn("◈ شارژ کیف پول", "mb:wallet")}})
		return
	}
	ord := &db.Order{
		OrderCode:   randCode("ORD-"),
		UserID:      u.ID,
		ProductID:   p.ID,
		ProductName: p.Name,
		ProductKind: p.Kind,
		ServerID:    p.ServerID,
		AmountIRR:   p.PriceIRR,
		AmountUSD:   p.PriceUSD,
		Status:      "pending",
	}
	oid, err := b.store.CreateOrder(ord)
	if err != nil {
		_, _ = b.store.AdjustUserBalance(u.ID, p.PriceIRR)
		b.render(token, u.ID, msgID, "✕ خطای ثبت سفارش.", [][]map[string]string{{btn("‹ منو", "mb:home")}})
		return
	}
	b.render(token, u.ID, msgID, "▸ در حال ساخت و تحویل سفارش شما...", nil)
	delivered, ferr := b.fulfiller.FulfillOrder(oid)
	if ferr != nil {
		_, _ = b.store.AdjustUserBalance(u.ID, p.PriceIRR)
		b.render(token, u.ID, msgID, "✕ خطا در تحویل خودکار (مبلغ به کیف پول برگشت داده شد):\n<code>"+esc(ferr.Error())+"</code>", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
		return
	}
	b.showOrderDetail(token, u.ID, msgID, delivered.ID)
}

func (b *Bot) startCardPayment(token string, u *db.User, msgID, pid, customAmountIRR int64, st db.Settings) {
	var orderID int64
	amount := customAmountIRR
	desc := "شارژ کیف پول"
	if pid > 0 {
		p, err := b.store.GetProduct(pid)
		if err != nil {
			return
		}
		amount = p.PriceIRR
		desc = p.Name
		oid, err := b.store.CreateOrder(&db.Order{
			OrderCode:   randCode("ORD-"),
			UserID:      u.ID,
			ProductID:   p.ID,
			ProductName: p.Name,
			ProductKind: p.Kind,
			ServerID:    p.ServerID,
			AmountIRR:   p.PriceIRR,
			AmountUSD:   p.PriceUSD,
			Status:      "pending",
		})
		if err != nil {
			return
		}
		orderID = oid
	}
	ref := randCode("PAY-")
	payID, err := b.store.CreatePayment(&db.Payment{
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

func (b *Bot) startCryptoPayment(token string, u *db.User, msgID, pid, customAmountIRR int64, st db.Settings) {
	var orderID int64
	amountIRR := customAmountIRR
	amountUSD := "0"
	desc := "Wallet Top-up"
	if pid > 0 {
		p, err := b.store.GetProduct(pid)
		if err != nil {
			return
		}
		amountIRR = p.PriceIRR
		amountUSD = p.PriceUSD
		if amountUSD == "" || amountUSD == "0" {
			amountUSD = fmt.Sprintf("%.2f", float64(p.PriceIRR)/float64(st.USDToIRRRate))
		}
		desc = p.Name
		oid, err := b.store.CreateOrder(&db.Order{
			OrderCode:   randCode("ORD-"),
			UserID:      u.ID,
			ProductID:   p.ID,
			ProductName: p.Name,
			ProductKind: p.Kind,
			ServerID:    p.ServerID,
			AmountIRR:   p.PriceIRR,
			AmountUSD:   amountUSD,
			Status:      "pending",
		})
		if err != nil {
			return
		}
		orderID = oid
	} else {
		amountUSD = fmt.Sprintf("%.2f", float64(amountIRR)/float64(st.USDToIRRRate))
	}

	ref := randCode("CRY-")
	// Hosted NOWPayments invoice if API key configured
	if st.NOWPaymentsAPIKey != "" {
		ipnURL := ""
		if strings.TrimSpace(st.PublicURL) != "" {
			ipnURL = strings.TrimRight(st.PublicURL, "/") + "/api/payments/nowpayments-ipn"
		}
		px := ""
		if st.UseProxyTelegram && netutil.IsProxyReachable(st.SocksProxy) {
			px = st.SocksProxy
		}
		inv, err := payment.CreateNOWPaymentsInvoice(st.NOWPaymentsAPIKey, ref, amountUSD, st.CryptoPayCurrency, ipnURL, desc, px)
		if err == nil {
			_, _ = b.store.CreatePayment(&db.Payment{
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

	// Fallback: Manual Crypto Wallet (USDT TRC20 / TON)
	if st.ManualCryptoEnabled && st.ManualCryptoWallet != "" {
		payID, _ := b.store.CreatePayment(&db.Payment{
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
	switch active.Step {
	case "topup_amt":
		b.deleteMsg(token, u.ID, userMsgID)
		clean := strings.NewReplacer(",", "", "٬", "", " ", "").Replace(text)
		amt, err := strconv.ParseInt(clean, 10, 64)
		if err != nil || amt < 10000 {
			b.render(token, u.ID, active.MenuMsgID, "✕ مبلغ معتبر به تومان وارد کنید (حداقل ۱۰٬۰۰۰ تومان):", [][]map[string]string{{btn("× انصراف", "mb:wallet")}})
			return
		}
		b.setState(u.ID, nil)
		b.startCardPayment(token, u, active.MenuMsgID, 0, amt, st)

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

		// Notify Admins with 1-click Approve / Reject buttons
		b.notifyPaymentAdmins(token, st, fmt.Sprintf(
			"◈ <b>رسید پرداخت جدید</b>\n────────────────────\n▪ کد: <code>%s</code>\n▪ کاربر: <b>%s</b> (<code>%d</code>)\n▪ مبلغ: <b>%d تومان</b> ($%s)\n▪ روش: <code>%s</code>\n▪ یادداشت/رسید: <code>%s</code>",
			esc(pay.RefCode), esc(u.FullName), u.ID, pay.AmountIRR, esc(pay.AmountUSD), esc(pay.Method), esc(note),
		), [][]map[string]string{{
			btn("✓ تایید و تحویل آنی", fmt.Sprintf("mb:adm:ok:%d", pay.ID)),
			btn("× رد تراکنش", fmt.Sprintf("mb:adm:no:%d", pay.ID)),
		}})
	}
}

func (b *Bot) showOrders(token string, uid, msgID int64) {
	ords, _ := b.store.ListOrders(uid, 10)
	var kb [][]map[string]string
	for _, o := range ords {
		kb = append(kb, []map[string]string{btn(fmt.Sprintf("▪ %s · %s (%s)", o.OrderCode, o.ProductName, o.Status), fmt.Sprintf("mb:ord:%d", o.ID))})
	}
	kb = append(kb, []map[string]string{btn("‹ منوی اصلی", "mb:home")})
	txt := "<b>▪ سرویس‌ها و سفارش‌های من</b>\n────────────────────\nبرای مشاهده لینک اشتراک یا اطلاعات تحویلی روی سفارش بزنید:"
	if len(ords) == 0 {
		txt = "<b>▪ سرویس‌های من</b>\n────────────────────\nشما هنوز سفارشی ثبت نکرده‌اید."
	}
	b.render(token, uid, msgID, txt, kb)
}

func (b *Bot) showOrderDetail(token string, uid, msgID, oid int64) {
	o, err := b.store.GetOrder(oid)
	if err != nil || o.UserID != uid {
		b.showOrders(token, uid, msgID)
		return
	}
	txt := fmt.Sprintf(
		"<b>▪ سفارش %s</b>\n────────────────────\n▪ محصول: <b>%s</b>\n▪ وضعیت: <code>%s</code>\n",
		esc(o.OrderCode), esc(o.ProductName), esc(o.Status),
	)
	if o.SubURL != "" {
		txt += fmt.Sprintf("▪ لینک اشتراک (Sub):\n<code>%s</code>\n", esc(o.SubURL))
	}
	if o.DeliveredData != "" && o.SubURL == "" {
		txt += fmt.Sprintf("\n<pre>%s</pre>", esc(o.DeliveredData))
	}
	b.render(token, uid, msgID, txt, [][]map[string]string{
		{btn("‹ لیست سفارش‌ها", "mb:orders"), btn("‹ منوی اصلی", "mb:home")},
	})
}

func (b *Bot) showWallet(token string, u *db.User, msgID int64, st db.Settings) {
	var kb [][]map[string]string
	if st.CardEnabled && st.CardNumber != "" {
		kb = append(kb, []map[string]string{btn("▪ شارژ با کارت‌به‌کارت", "mb:topup:card")})
	}
	kb = append(kb, []map[string]string{btn("‹ منوی اصلی", "mb:home")})
	b.render(token, u.ID, msgID, fmt.Sprintf(
		"<b>◈ کیف پول من</b>\n────────────────────\n▪ موجودی فعلی: <b>%d تومان</b>\n▪ شناسه کاربری: <code>%d</code>",
		u.BalanceIRR, u.ID,
	), kb)
}
