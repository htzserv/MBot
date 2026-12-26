package bot

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/fulfill"
	"github.com/htzserv/MBot/internal/qrgen"
	"github.com/htzserv/MBot/internal/xui"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
)

type adminClientTarget struct {
	ServerID   int64
	ServerName string
	OrderID    int64
	OrderCode  string
	Email      string
	UUID       string
	SubID      string
	SubURL     string
	Enable     bool
	Up         int64
	Down       int64
	Total      int64
	ExpiryMs   int64
	IPLimit    int
	ResetDays  int
	InboundIDs []int
	Comment    string
	UpdatedAt  time.Time
}

type adminWizard struct {
	Step          string // "adm_search" | "adm_clone_link" | "adm_new_name" | "adm_new_gb" | "adm_new_days" | "adm_add_vol" | "adm_add_days" | "adm_set_val" | "adm_credit_q" | "adm_credit_amt" | "adm_tut_title" | "adm_tut_body" | "adm_tut_edit_body" | "adm_grp_id"
	ServerID      int64
	TargetUserID  int64
	SuggestedName string
	Name          string
	GB            int
	Days          int
	TutCat        string
	TutTitle      string
	TutID         int64
	SetScope      string
	SetKey        string
	SetIdx        int
	MenuMsgID     int64
	CreatedAt     time.Time
}

func (b *Bot) setCustomerView(_ int64, _ bool) {}

func (b *Bot) isCustomerView(_ int64) bool { return false }

func (b *Bot) setAdminTarget(uid int64, t *adminClientTarget) {
	b.mu.Lock()
	if t == nil {
		delete(b.admTargets, uid)
	} else {
		t.UpdatedAt = time.Now()
		b.admTargets[uid] = t
	}
	b.mu.Unlock()
}

func (b *Bot) getAdminTarget(uid int64) *adminClientTarget {
	b.mu.Lock()
	defer b.mu.Unlock()
	t := b.admTargets[uid]
	if t != nil && time.Since(t.UpdatedAt) > 45*time.Minute {
		delete(b.admTargets, uid)
		return nil
	}
	return t
}

func (b *Bot) setAdminWiz(uid int64, w *adminWizard) {
	b.mu.Lock()
	if w == nil {
		delete(b.admWiz, uid)
	} else {
		w.CreatedAt = time.Now()
		b.admWiz[uid] = w
	}
	b.mu.Unlock()
}

func (b *Bot) getAdminWiz(uid int64) *adminWizard {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.admWiz[uid]
	if w != nil && time.Since(w.CreatedAt) > 25*time.Minute {
		delete(b.admWiz, uid)
		return nil
	}
	return w
}

// resolveAdminOperator checks dedicated admin_bot_users FIRST, then falls back to legacy bot_tg_admins / st.AdminIDs.
func (b *Bot) resolveAdminOperator(uid int64, st db.Settings) (*db.AdminBotOperator, bool) {
	if op, ok := b.store.GetAdminBotOperatorByTG(b.botID, uid); ok {
		if !op.Enabled {
			return nil, false
		}
		return op, true
	}
	if a, ok := b.resolveAdmin(uid, st); ok {
		return &db.AdminBotOperator{
			BotID:            b.botID,
			Name:             a.Name,
			TelegramID:       a.TelegramID,
			AutoOpen:         db.BoolVal(st.AdminBotAutoOpen, true),
			BillingMode:      "standard",
			SuperAdmin:       a.SuperAdmin,
			CanCreateUsers:   a.SuperAdmin || a.CanOrders,
			CanManageClients: a.SuperAdmin || a.CanOrders || a.CanUsers,
			CanAddVolume:     a.SuperAdmin || a.CanOrders || a.CanUsers,
			CanAddDays:       a.SuperAdmin || a.CanOrders || a.CanUsers,
			CanResetTraffic:  a.SuperAdmin || a.CanOrders || a.CanUsers,
			CanRotateCreds:   a.SuperAdmin || a.CanOrders || a.CanUsers,
			CanDeleteClients: a.SuperAdmin || a.CanOrders,
			CanPayments:      a.SuperAdmin || a.CanPayments,
			CanOrders:        a.SuperAdmin || a.CanOrders,
			CanUsers:         a.SuperAdmin || a.CanUsers,
			CanBroadcast:     a.SuperAdmin || a.CanBroadcast,
			Enabled:          true,
		}, true
	}
	return nil, false
}

func (b *Bot) setAdminClientsCache(uid int64, list []*adminClientTarget) {
	b.mu.Lock()
	b.admClients[uid] = list
	b.mu.Unlock()
}

func (b *Bot) getAdminClientsCache(uid int64) []*adminClientTarget {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.admClients[uid]
}

// Admins ALWAYS get the dedicated Admin Bot view (no customer view fallback).
func (b *Bot) shouldAutoOpenAdminBot(uid int64, op *db.AdminBotOperator, st db.Settings) bool {
	if op == nil || !db.BoolVal(st.AdminBotEnabled, true) {
		return false
	}
	return true
}

// matchAdminBotButton resolves a reply-keyboard button text directly against st.AdminBotButtons
// (both Persian & English labels, with or without icon or pending count) so admin buttons work
// immediately even right after a service restart when in-memory replyMap is empty.
func (b *Bot) matchAdminBotButton(text string, u *db.User, op *db.AdminBotOperator, st db.Settings) (string, bool) {
	t := strings.TrimSpace(text)
	if t == "" || op == nil {
		return "", false
	}
	btns := st.AdminBotButtons
	if len(btns) == 0 {
		btns = db.DefaultAdminBotButtons()
	}
	enLabels := map[string]string{
		"ab_miniapp":  "Admin Mini App",
		"ab_search":   "Search / Lookup Client & Link",
		"ab_create":   "Quick Create Client",
		"ab_clone":    "Clone / Import Link",
		"ab_list":      "All 3X-UI Panel Clients",
		"ab_tutorials": "Tutorials Manager",
		"ab_credit":    "Customer Credit Top-up",
		"ab_payments":  "Payments & Receipts",
		"ab_mystats":  "My 7-Day Report",
		"ab_stats":    "Servers Status",
		"ab_settings": "Bot Settings",
		"ab_backup":   "Instant Backup (.zip)",
		"ab_lang":     "Language / تغییر زبان",
		"hide_kb":     "Hide Bottom Keyboard",
	}
	actionToCB := func(idx int, act string) string {
		switch act {
		case "ab_miniapp":
			return "ab:miniapp"
		case "ab_search":
			return "ab:search"
		case "ab_create":
			return "ab:create"
		case "ab_clone":
			return "ab:clone"
		case "ab_list":
			return "ab:list:0"
		case "ab_tutorials":
			return "ab:tut"
		case "ab_credit":
			return "ab:credit"
		case "ab_payments":
			return "mb:adm:pays"
		case "ab_mystats":
			return "ab:mystats"
		case "ab_stats":
			return "ab:stats"
		case "ab_settings":
			return "ab:set"
		case "ab_backup":
			return "mb:adm:backup"
		case "ab_lang":
			return "mb:lang:pick"
		case "hide_kb":
			return "ab:hidekb"
		case "submenu":
			return fmt.Sprintf("ab:sub:%d", idx)
		case "custom_url":
			return ""
		default:
			return fmt.Sprintf("ab:btn:%d", idx)
		}
	}
	stripCount := func(s string) string {
		s = strings.TrimSpace(s)
		if idx := strings.LastIndex(s, " ("); idx > 0 && strings.HasSuffix(s, ")") {
			inner := s[idx+2 : len(s)-1]
			if _, err := strconv.Atoi(inner); err == nil {
				return strings.TrimSpace(s[:idx])
			}
		}
		return s
	}
	tBase := stripCount(t)
	for idx, mb := range btns {
		if !mb.Enabled || (mb.AdminOnly && !op.SuperAdmin) {
			continue
		}
		cb := actionToCB(idx, mb.Action)
		if cb == "" {
			continue
		}
		icon := strings.TrimSpace(mb.Icon)
		cands := []string{strings.TrimSpace(mb.Label)}
		if el, ok := enLabels[mb.Action]; ok {
			cands = append(cands, el)
		}
		for _, c := range cands {
			if c == "" {
				continue
			}
			full := c
			if icon != "" && !strings.HasPrefix(full, icon) {
				full = icon + " " + full
			}
			coloredLbl := c
			if pfx := extColorPrefix(mb.Color); pfx != "" && !strings.HasPrefix(coloredLbl, pfx) {
				coloredLbl = pfx + coloredLbl
			}
			if strings.EqualFold(t, full) || strings.EqualFold(t, c) || strings.EqualFold(t, coloredLbl) ||
				strings.EqualFold(tBase, full) || strings.EqualFold(tBase, c) || strings.EqualFold(tBase, coloredLbl) {
				return cb, true
			}
		}
	}
	// Also catch common cancel / home reply buttons even if replyMap was cleared
	if t == "× انصراف" || t == "× انصراف و بازگشت" || t == "‹ منوی ربات ادمین" || t == "‹ Admin Menu" || t == "‹ پنل ادمین" {
		return "ab:home", true
	}
	return "", false
}

// resolveMiniAppURL returns the HTTPS URL for the Admin Telegram Mini App (/miniapp),
// using st.MiniAppURL if explicitly configured or automatically deriving from ssl_domain + listen_port.
func (b *Bot) isMiniAppAuthorized(uid int64, op *db.AdminBotOperator, st db.Settings) bool {
	if uid <= 0 {
		return false
	}
	if parseAdmins(st.AdminIDs)[uid] {
		return true
	}
	if a, ok := b.store.GetTGAdmin(b.botID, uid); ok && a != nil && a.Enabled {
		return true
	}
	if op != nil && op.Enabled && op.SuperAdmin {
		return true
	}
	return false
}

func (b *Bot) resolveMiniAppURL(st db.Settings) string {
	appendBotID := func(rawURL string) string {
		if b.botID <= 0 {
			return rawURL
		}
		pu, err := url.Parse(rawURL)
		if err != nil {
			return rawURL
		}
		q := pu.Query()
		if q.Get("bot_id") == "" {
			q.Set("bot_id", strconv.FormatInt(b.botID, 10))
			pu.RawQuery = q.Encode()
		}
		return pu.String()
	}
	custom := strings.TrimSpace(st.MiniAppURL)
	if strings.HasPrefix(strings.ToLower(custom), "https://") {
		if pu, err := url.Parse(custom); err == nil {
			if !strings.Contains(strings.ToLower(pu.Path), "/miniapp") {
				pu.Path = strings.TrimRight(pu.Path, "/") + "/miniapp"
			}
			return appendBotID(pu.String())
		}
	}
	dom := strings.TrimSpace(b.store.GetSettingRaw("ssl_domain"))
	if dom == "" {
		return ""
	}
	port := strings.TrimSpace(b.store.GetSettingRaw("listen_port"))
	if port == "" || port == "443" {
		return appendBotID("https://" + dom + "/miniapp")
	}
	return appendBotID("https://" + dom + ":" + port + "/miniapp")
}

func (b *Bot) signMiniAppLaunchToken(tgID int64, isSuper bool) string {
	if tgID <= 0 {
		return ""
	}
	role := "bot_admin"
	isMaster := b.botID == 1
	if bi, err := b.store.GetBot(b.botID, false); err == nil && bi != nil && bi.IsMaster {
		isMaster = true
	}
	if isSuper && isMaster {
		role = "superadmin"
	}
	claims := struct {
		U  string `json:"u"`
		R  string `json:"r"`
		B  int64  `json:"b"`
		V  int    `json:"v"`
		E  int64  `json:"e"`
		TG int64  `json:"tg,omitempty"`
	}{
		U:  "tg:" + strconv.FormatInt(tgID, 10),
		R:  role,
		B:  b.botID,
		V:  1,
		E:  time.Now().Add(24 * time.Hour).Unix(),
		TG: tgID,
	}
	raw, err := json.Marshal(claims)
	if err != nil {
		return ""
	}
	p := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, b.store.SignKey())
	mac.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (b *Bot) resolveMiniAppURLForAdmin(st db.Settings, tgID int64, isSuper bool) string {
	u := b.resolveMiniAppURL(st)
	if u == "" || tgID <= 0 {
		return u
	}
	tok := b.signMiniAppLaunchToken(tgID, isSuper)
	if tok == "" {
		return u
	}
	if pu, err := url.Parse(u); err == nil {
		q := pu.Query()
		q.Set("k", tok)
		pu.RawQuery = q.Encode()
		return pu.String()
	}
	return u
}

func (b *Bot) setAdminChatMiniAppButton(token string, chatID int64, miniURL string) {
	if token == "" || chatID <= 0 || !strings.HasPrefix(strings.ToLower(miniURL), "https://") {
		return
	}
	go func() {
		_, _, _ = b.tgAPI(token, "setChatMenuButton", map[string]any{
			"chat_id": chatID,
			"menu_button": map[string]any{
				"type": "web_app",
				"text": "مدیریت",
				"web_app": map[string]string{
					"url": miniURL,
				},
			},
		}, 10*time.Second)
	}()
}

func (b *Bot) showAdminSubmenu(token string, u *db.User, msgID int64, parentIdx int, parent db.MenuButton, op *db.AdminBotOperator, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	canMiniApp := b.isMiniAppAuthorized(u.ID, op, st)
	miniAppURL := ""
	if canMiniApp {
		miniAppURL = b.resolveMiniAppURLForAdmin(st, u.ID, op.SuperAdmin)
	}
	ds := b.store.GetDashboardStats(b.botID)
	cols := 2
	if st.MenuLayout == "grid3" || st.MenuLayout == "hero3" {
		cols = 3
	}
	var kb [][]map[string]string
	var curRow []map[string]string
	flush := func() {
		if len(curRow) > 0 {
			kb = append(kb, curRow)
			curRow = nil
		}
	}
	for cIdx, ch := range parent.Children {
		if !ch.Enabled || ch.Action == "submenu" || (ch.AdminOnly && !op.SuperAdmin) {
			continue
		}
		cb, btnURL, btnWebApp := "", "", ""
		switch ch.Action {
		case "ab_miniapp":
			if !canMiniApp {
				continue
			}
			if miniAppURL != "" {
				btnWebApp = miniAppURL
			} else {
				cb = "ab:miniapp"
			}
		case "ab_search":
			if !op.SuperAdmin && !op.CanManageClients && !op.CanOrders {
				continue
			}
			cb = "ab:search"
		case "ab_create":
			if !op.SuperAdmin && !op.CanCreateUsers {
				continue
			}
			cb = "ab:create"
		case "ab_clone":
			if !op.SuperAdmin && !op.CanCreateUsers {
				continue
			}
			cb = "ab:clone"
		case "ab_list":
			if !op.SuperAdmin && !op.CanManageClients && !op.CanOrders {
				continue
			}
			cb = "ab:list:0"
		case "ab_tutorials":
			if !op.SuperAdmin && !op.CanOrders && !op.CanUsers {
				continue
			}
			cb = "ab:tut"
		case "ab_credit":
			if !op.SuperAdmin && !op.CanPayments && !op.CanUsers {
				continue
			}
			cb = "ab:credit"
		case "ab_payments":
			if !op.SuperAdmin && !op.CanPayments {
				continue
			}
			cb = "mb:adm:pays"
		case "ab_mystats":
			if op.ID <= 0 {
				continue
			}
			cb = "ab:mystats"
		case "ab_stats":
			cb = "ab:stats"
		case "ab_settings":
			if !op.SuperAdmin {
				continue
			}
			cb = "ab:set"
		case "ab_backup":
			if !op.SuperAdmin {
				continue
			}
			cb = "mb:adm:backup"
		case "ab_lang":
			cb = "mb:lang:pick"
		case "hide_kb":
			cb = "ab:hidekb"
		case "custom_url":
			if strings.TrimSpace(ch.Payload) == "" {
				continue
			}
			btnURL = strings.TrimSpace(ch.Payload)
		default:
			cb = fmt.Sprintf("ab:sub:%d:%d", parentIdx, cIdx)
		}
		lbl := strings.TrimSpace(ch.Label)
		if ch.Action == "ab_payments" && ds.PaymentsWait > 0 {
			lbl = fmt.Sprintf("%s (%d)", lbl, ds.PaymentsWait)
		}
		if icon := strings.TrimSpace(ch.Icon); ch.ShowIcon && icon != "" && !strings.HasPrefix(lbl, icon) {
			lbl = icon + " " + lbl
		}
		var m map[string]string
		if btnWebApp != "" {
			m = wbtnS(lbl, btnWebApp, ch.Color, colOn)
		} else if btnURL != "" {
			m = ubtnS(lbl, btnURL, ch.Color, colOn)
		} else {
			m = btnS(lbl, cb, ch.Color, colOn)
		}
		if ce := strings.TrimSpace(ch.CustomEmojiID); ce != "" {
			m["icon_custom_emoji_id"] = ce
		}
		if ch.FullWidth {
			flush()
			kb = append(kb, []map[string]string{m})
		} else {
			curRow = append(curRow, m)
			if len(curRow) >= cols {
				flush()
			}
		}
	}
	flush()
	kb = append(kb, []map[string]string{btn(b.tr(u, "‹ منوی ربات ادمین", "‹ Admin Menu"), "ab:home")})
	hdr := fmt.Sprintf("<b>%s</b>", esc(strings.TrimSpace(parent.Label)))
	if pTxt := strings.TrimSpace(parent.Payload); pTxt != "" {
		hdr += "\n────────────────────\n" + b.expandVars(pTxt, u, st)
	}
	b.render(token, u.ID, msgID, hdr, kb)
}

func (b *Bot) showAdminBotHome(token string, u *db.User, msgID int64, op *db.AdminBotOperator, st db.Settings) {
	b.showAdminBotHomeOpts(token, u, msgID, op, st, false)
}

func (b *Bot) showAdminBotHomeOpts(token string, u *db.User, msgID int64, op *db.AdminBotOperator, st db.Settings, isWelcome bool) {
	b.setCustomerView(u.ID, false)
	b.setAdminWiz(u.ID, nil)
	b.setState(u.ID, nil)

	colOn := db.BoolVal(st.ColoredButtons, true)
	en := b.isEn(u)
	ds := b.store.GetDashboardStats(b.botID)
	var tpl string
	if en {
		if isWelcome {
			tpl = "<b>⚙️ {brand} — Admin Control Bot</b>\n────────────────────\n▪ Admin: <b>{name}</b>\n▪ Choose an action from your management menu:"
		} else {
			tpl = "<b>⚙️ {brand} — Admin Menu</b>\n────────────────────\n▪ Admin: <b>{name}</b>"
		}
	} else {
		if isWelcome {
			tpl = db.ResolveBotText(st, "admin_welcome")
		} else {
			tpl = db.ResolveBotText(st, "admin_main_menu")
		}
	}
	hdr := b.expandVars(tpl, u, st)
	if op.PanelName != "" {
		hdr += fmt.Sprintf("\n▪ %s: <b>%s</b>", b.tr(u, "پنل اختصاصی", "Panel"), esc(op.PanelName))
	}
	if op.PanelURL != "" {
		hdr += fmt.Sprintf("\n▪ %s: <code>%s</code>", b.tr(u, "آدرس پنل", "Panel URL"), esc(op.PanelURL))
	}
	if op.BillingMode == "prepaid" {
		if en {
			hdr += fmt.Sprintf("\n▪ Account: <b>Prepaid</b> | Balance: <b>%d T</b>\n▪ Rates: <code>%d</code>/GB | <code>%d</code>/Day",
				op.BalanceIRR, op.PricePerGBIRR, op.PricePerDayIRR)
		} else {
			hdr += fmt.Sprintf("\n▪ نوع حساب: <b>شارژی (Prepaid)</b> | موجودی: <b>%d تومان</b>\n▪ تعرفه شما: هر GB <code>%d</code> ت | هر روز <code>%d</code> ت",
				op.BalanceIRR, op.PricePerGBIRR, op.PricePerDayIRR)
		}
	} else {
		hdr += fmt.Sprintf("\n▪ %s: <b>%s</b>", b.tr(u, "نوع حساب", "Account"), b.tr(u, "استاندارد (آزاد)", "Standard (Unlimited)"))
	}
	if en {
		hdr += fmt.Sprintf("\n▪ Servers: <b>%d/%d</b> Online | Active Services: <b>%d</b>\n▪ Pending Receipts: <b>%d</b> | Open Tickets: <b>%d</b>",
			ds.ServersOnline, ds.ServersTotal, ds.OrdersActive, ds.PaymentsWait, ds.TicketsOpen)
	} else {
		hdr += fmt.Sprintf("\n▪ سرورها: <b>%d/%d</b> آنلاین | سرویس فعال: <b>%d</b>\n▪ فیش در انتظار: <b>%d</b> | تیکت باز: <b>%d</b>",
			ds.ServersOnline, ds.ServersTotal, ds.OrdersActive, ds.PaymentsWait, ds.TicketsOpen)
	}

	btns := st.AdminBotButtons
	if len(btns) == 0 {
		btns = db.DefaultAdminBotButtons()
	}

	canMiniApp := b.isMiniAppAuthorized(u.ID, op, st)
	miniAppURL := ""
	if canMiniApp {
		miniAppURL = b.resolveMiniAppURLForAdmin(st, u.ID, op.SuperAdmin)
		if miniAppURL != "" {
			b.setAdminChatMiniAppButton(token, u.ID, miniAppURL)
		}
	}
	enLabels := map[string]string{
		"ab_miniapp":  "Admin Mini App",
		"ab_search":   "Search / Lookup Client & Link",
		"ab_create":   "Quick Create Client",
		"ab_clone":    "Clone / Import Link",
		"ab_list":      "All 3X-UI Panel Clients",
		"ab_tutorials": "Tutorials Manager",
		"ab_credit":    "Customer Credit Top-up",
		"ab_payments":  "Payments & Receipts",
		"ab_mystats":  "My 7-Day Report",
		"ab_stats":    "Servers Status",
		"ab_settings": "Bot Settings",
		"ab_backup":   "Instant Backup (.zip)",
		"ab_lang":     "Language / تغییر زبان",
		"hide_kb":     "Hide Bottom Keyboard",
	}

	var kb [][]map[string]string
	var curRow []map[string]string
	flush := func() {
		if len(curRow) > 0 {
			kb = append(kb, curRow)
			curRow = nil
		}
	}

	for idx, mb := range btns {
		if !mb.Enabled {
			continue
		}
		if mb.AdminOnly && !op.SuperAdmin {
			continue
		}
		// Permission check per built-in admin action
		cb := ""
		btnURL := ""
		btnWebApp := ""
		switch mb.Action {
		case "ab_miniapp":
			if !canMiniApp {
				continue
			}
			if miniAppURL != "" {
				btnWebApp = miniAppURL
			} else {
				cb = "ab:miniapp"
			}
		case "ab_search":
			if !op.SuperAdmin && !op.CanManageClients && !op.CanOrders {
				continue
			}
			cb = "ab:search"
		case "ab_create":
			if !op.SuperAdmin && !op.CanCreateUsers {
				continue
			}
			cb = "ab:create"
		case "ab_clone":
			if !op.SuperAdmin && !op.CanCreateUsers {
				continue
			}
			cb = "ab:clone"
		case "ab_list":
			if !op.SuperAdmin && !op.CanManageClients && !op.CanOrders {
				continue
			}
			cb = "ab:list:0"
		case "ab_tutorials":
			if !op.SuperAdmin && !op.CanOrders && !op.CanUsers {
				continue
			}
			cb = "ab:tut"
		case "ab_credit":
			if !op.SuperAdmin && !op.CanPayments && !op.CanUsers {
				continue
			}
			cb = "ab:credit"
		case "ab_payments":
			if !op.SuperAdmin && !op.CanPayments {
				continue
			}
			cb = "mb:adm:pays"
		case "ab_mystats":
			if op.ID <= 0 {
				continue
			}
			cb = "ab:mystats"
		case "ab_stats":
			cb = "ab:stats"
		case "ab_settings":
			if !op.SuperAdmin {
				continue
			}
			cb = "ab:set"
		case "ab_backup":
			if !op.SuperAdmin {
				continue
			}
			cb = "mb:adm:backup"
		case "ab_lang":
			cb = "mb:lang:pick"
		case "hide_kb":
			cb = "ab:hidekb"
		case "submenu":
			cb = fmt.Sprintf("ab:sub:%d", idx)
		case "custom_url":
			if strings.TrimSpace(mb.Payload) == "" {
				continue
			}
			btnURL = strings.TrimSpace(mb.Payload)
		default:
			cb = fmt.Sprintf("ab:btn:%d", idx)
		}

		lbl := strings.TrimSpace(mb.Label)
		if en {
			if el, ok := enLabels[mb.Action]; ok {
				lbl = el
			}
		}
		if mb.Action == "ab_payments" && ds.PaymentsWait > 0 {
			lbl = fmt.Sprintf("%s (%d)", lbl, ds.PaymentsWait)
		}
		icon := strings.TrimSpace(mb.Icon)
		if mb.ShowIcon && icon != "" && !strings.HasPrefix(lbl, icon) {
			lbl = icon + " " + lbl
		} else if !mb.ShowIcon {
			if pfx := extColorPrefix(mb.Color); pfx != "" && !strings.HasPrefix(lbl, pfx) {
				lbl = pfx + lbl
			}
		}
		var m map[string]string
		if btnWebApp != "" {
			m = wbtnS(lbl, btnWebApp, mb.Color, colOn)
		} else if btnURL != "" {
			m = ubtnS(lbl, btnURL, mb.Color, colOn)
		} else {
			m = btnS(lbl, cb, mb.Color, colOn)
		}
		if ce := strings.TrimSpace(mb.CustomEmojiID); ce != "" {
			m["icon_custom_emoji_id"] = ce
		}
		cols := 2
		if st.MenuLayout == "grid3" || st.MenuLayout == "hero3" {
			cols = 3
		}
		if mb.FullWidth {
			flush()
			kb = append(kb, []map[string]string{m})
		} else {
			curRow = append(curRow, m)
			if len(curRow) >= cols {
				flush()
			}
		}
	}
	flush()

	if isInlineMenuMode(st) {
		b.ensureInlineNoReplyKB(token, u.ID, st, isWelcome || msgID == 0)
	}
	b.render(token, u.ID, msgID, hdr, kb)
}

// handleAdminBotCallback handles all `ab:*` callbacks (both inline and dynamic reply keyboard).
func (b *Bot) handleAdminBotCallback(token string, u *db.User, msgID int64, data string, op *db.AdminBotOperator, st db.Settings) bool {
	if !strings.HasPrefix(data, "ab:") {
		return false
	}
	if op == nil || !db.BoolVal(st.AdminBotEnabled, true) {
		return true
	}
	uid := u.ID
	colOn := db.BoolVal(st.ColoredButtons, true)

	switch {
	case data == "ab:home":
		b.showAdminBotHome(token, u, msgID, op, st)

	case data == "ab:hidekb":
		b.removeReplyKeyboard(token, uid, true)
		b.sendKB(token, uid, b.tr(u, "✓ کیبورد پایین بسته شد.", "✓ Bottom keyboard hidden."), [][]map[string]string{{btn(b.tr(u, "‹ منوی ربات ادمین", "‹ Admin Menu"), "ab:home")}})
		return true

	case data == "ab:credit" || strings.HasPrefix(data, "ab:credit:"):
		b.handleAdminCreditCallback(token, u, msgID, data, op, st)

	case data == "ab:tut" || strings.HasPrefix(data, "ab:tut:"):
		b.handleAdminTutorialsCallback(token, u, msgID, data, op, st)

	case data == "ab:grp" || strings.HasPrefix(data, "ab:grp:"):
		b.handleAdminOpsGroupCallback(token, u, msgID, data, op, st)

	case data == "ab:set" || strings.HasPrefix(data, "ab:set:"):
		b.handleAdminSettingsCallback(token, u, msgID, data, op, st)

	case data == "ab:miniapp":
		if !b.isMiniAppAuthorized(uid, op, st) {
			b.render(token, uid, msgID, "دسترسی مینی‌اپ فقط مخصوص مالک و ادمین‌های ربات است.", [][]map[string]string{{btn("‹ بازگشت", "ab:home")}})
			return true
		}
		mu := b.resolveMiniAppURLForAdmin(st, uid, op.SuperAdmin)
		if mu != "" {
			b.setAdminChatMiniAppButton(token, uid, mu)
			b.sendKB(token, uid,
				"<b>📱 مینی‌اپ اختصاصی مدیریت ادمین</b>\n────────────────────\nبرای مدیریت ظاهر دکمه‌ها، روش ساخت کانفیگ و قیمت‌گذاری روی دکمه زیر بزنید:",
				[][]map[string]string{
					{wbtnS("📱 باز کردن مینی‌اپ مدیریت", mu, "primary", colOn)},
					{btn("‹ منوی ربات ادمین", "ab:home")},
				})
		} else {
			b.render(token, uid, msgID,
				"<b>📱 مینی‌اپ تلگرام نیاز به HTTPS دارد</b>\n────────────────────\nبرای باز شدن مینی‌اپ داخل تلگرام یکی از این دو کار را انجام دهید:\n۱. از پنل وب بخش <b>دامنه و گواهی SSL</b>، گواهی HTTPS فعال کنید (آدرس مینی‌اپ خودکار ساخته می‌شود).\n۲. یا در بخش <b>تنظیمات ربات ادمین</b> آدرس HTTPS مینی‌اپ (مثلاً <code>https://panel.domain.com:2083/miniapp</code>) را وارد و ذخیره کنید.",
				[][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		}

	case data == "ab:custview":
		b.showAdminBotHome(token, u, msgID, op, st)

	case strings.HasPrefix(data, "ab:sub:"):
		abBtns := b.getBtnsByScope("admin", st)
		parts := strings.Split(strings.TrimPrefix(data, "ab:sub:"), ":")
		if len(parts) == 1 {
			pIdx, _ := strconv.Atoi(parts[0])
			if pIdx >= 0 && pIdx < len(abBtns) && abBtns[pIdx].Action == "submenu" && abBtns[pIdx].Enabled {
				b.showAdminSubmenu(token, u, msgID, pIdx, abBtns[pIdx], op, st)
				return true
			}
		} else if len(parts) == 2 {
			pIdx, _ := strconv.Atoi(parts[0])
			cIdx, _ := strconv.Atoi(parts[1])
			if pIdx >= 0 && pIdx < len(abBtns) && abBtns[pIdx].Action == "submenu" && abBtns[pIdx].Enabled {
				parent := abBtns[pIdx]
				if cIdx >= 0 && cIdx < len(parent.Children) {
					ch := parent.Children[cIdx]
					if !ch.Enabled || (ch.AdminOnly && !op.SuperAdmin) {
						return true
					}
					txt := strings.TrimSpace(ch.Payload)
					if txt == "" {
						txt = ch.Label
					}
					b.render(token, uid, msgID, b.expandVars(txt, u, st), [][]map[string]string{{btn(b.tr(u, "‹ بازگشت", "‹ Back"), fmt.Sprintf("ab:sub:%d", pIdx))}})
					return true
				}
			}
		}
		b.showAdminBotHome(token, u, msgID, op, st)

	case strings.HasPrefix(data, "ab:btn:"):
		abBtns := b.getBtnsByScope("admin", st)
		idx, _ := strconv.Atoi(strings.TrimPrefix(data, "ab:btn:"))
		if idx >= 0 && idx < len(abBtns) {
			mb := abBtns[idx]
			if !mb.Enabled || (mb.AdminOnly && !op.SuperAdmin) {
				return true
			}
			txt := strings.TrimSpace(mb.Payload)
			if txt == "" {
				txt = mb.Label
			}
			b.render(token, uid, msgID, b.expandVars(txt, u, st), [][]map[string]string{{btn(b.tr(u, "‹ منوی ربات ادمین", "‹ Admin Menu"), "ab:home")}})
		}

	case strings.HasPrefix(data, "ab:live:"):
		if !op.SuperAdmin && !op.CanManageClients && !op.CanOrders {
			b.render(token, uid, msgID, "✕ دسترسی مدیریت کلاینت برای شما فعال نیست.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return true
		}
		idx, _ := strconv.Atoi(strings.TrimPrefix(data, "ab:live:"))
		cache := b.getAdminClientsCache(uid)
		if idx >= 0 && idx < len(cache) {
			t := cache[idx]
			if !op.SuperAdmin && op.AssignedServerID > 0 && t.ServerID != op.AssignedServerID {
				b.render(token, uid, msgID, "✕ شما فقط به سرور اختصاص‌یافته خود دسترسی دارید.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
				return true
			}
			b.setAdminTarget(uid, t)
			b.renderAdminTargetCard(token, uid, msgID, t, op, st)
		} else {
			b.showAdminOrdersList(token, u, msgID, 0, op, st)
		}

	case data == "ab:search":
		if !op.SuperAdmin && !op.CanManageClients && !op.CanOrders {
			b.render(token, uid, msgID, "✕ دسترسی استعلام و مدیریت کلاینت برای شما فعال نیست.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return true
		}
		b.setAdminWiz(uid, &adminWizard{Step: "adm_search", MenuMsgID: msgID})
		b.render(token, uid, msgID,
			"<b>🔍 جستجو و استعلام لینک / کاربر</b>\n────────────────────\nیکی از موارد زیر را ارسال کنید:\n▪ <b>اسم کلاینت</b> (مثلاً <code>DedBot_008</code>)\n▪ <b>لینک اشتراک</b> (<code>https://.../sub/...</code>)\n▪ <b>لینک کانفیگ تکی</b> (<code>vless://...</code> / <code>vmess://...</code> / <code>trojan://...</code>)\n▪ <b>کد سفارش</b> یا <b>آیدی عددی کاربر</b>",
			[][]map[string]string{{btn("× انصراف و بازگشت", "ab:home")}})

	case data == "ab:clone":
		if !op.SuperAdmin && !op.CanCreateUsers {
			b.render(token, uid, msgID, "✕ دسترسی ساخت کاربر برای شما فعال نیست.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return true
		}
		b.setAdminWiz(uid, &adminWizard{Step: "adm_clone_link", MenuMsgID: msgID})
		b.render(token, uid, msgID,
			"<b>🔗 ساخت یا استعلام از روی لینک</b>\n────────────────────\nلینک اشتراک (<code>https://.../sub/...</code>) یا یک کانفیگ (<code>vless://</code> / <code>vmess://</code> / <code>trojan://</code>) را بفرستید:\n▪ اگر داخل پنل موجود باشد، پنل مدیریت همان کاربر باز می‌شود.\n▪ اگر در پنل نباشد، بلافاصله می‌توانید از روی آن کاربر جدید بسازید.",
			[][]map[string]string{{btn("× انصراف و بازگشت", "ab:home")}})

	case data == "ab:create":
		if !op.SuperAdmin && !op.CanCreateUsers {
			b.render(token, uid, msgID, "✕ دسترسی ساخت کاربر جدید برای شما فعال نیست.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return true
		}
		b.startAdminCreateFlow(token, uid, msgID, "", st)

	case strings.HasPrefix(data, "ab:createfrom:"):
		if !op.SuperAdmin && !op.CanCreateUsers {
			return true
		}
		sug := strings.TrimPrefix(data, "ab:createfrom:")
		b.startAdminCreateFlow(token, uid, msgID, sug, st)

	case strings.HasPrefix(data, "ab:csrv:"):
		if !op.SuperAdmin && !op.CanCreateUsers {
			b.render(token, uid, msgID, "✕ دسترسی ساخت کاربر برای شما فعال نیست.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return true
		}
		sid, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:csrv:"), 10, 64)
		if !op.SuperAdmin && op.AssignedServerID > 0 && sid != op.AssignedServerID {
			b.render(token, uid, msgID, "✕ شما فقط به سرور اختصاص‌یافته خود دسترسی دارید.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return true
		}
		w := b.getAdminWiz(uid)
		sug := ""
		if w != nil {
			sug = w.SuggestedName
		}
		b.askAdminCreateName(token, uid, msgID, sid, sug, st)

	case data == "ab:cr:autoname":
		if !op.SuperAdmin && !op.CanCreateUsers {
			b.render(token, uid, msgID, "✕ دسترسی ساخت کاربر جدید برای شما فعال نیست.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return true
		}
		w := b.getAdminWiz(uid)
		if w == nil || w.ServerID <= 0 {
			b.showAdminBotHome(token, u, msgID, op, st)
			return true
		}
		w.Name = ""
		w.Step = "adm_new_gb"
		w.MenuMsgID = msgID
		b.setAdminWiz(uid, w)
		b.render(token, uid, msgID,
			"<b>➕ ساخت یوزر (۲/۳ — حجم)</b>\n────────────────────\n▪ نام کاربری: <b>تولید خودکار ⚡</b>\nحجم را به <b>گیگابایت (GB)</b> ارسال کنید (عدد <code>0</code> برای نامحدود):",
			[][]map[string]string{{btn("× انصراف", "ab:home")}})

	case strings.HasPrefix(data, "ab:list:"):
		if !op.SuperAdmin && !op.CanManageClients && !op.CanOrders {
			b.render(token, uid, msgID, "✕ دسترسی مشاهده لیست کاربران برای شما فعال نیست.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return true
		}
		page, _ := strconv.Atoi(strings.TrimPrefix(data, "ab:list:"))
		b.showAdminOrdersList(token, u, msgID, page, op, st)

	case strings.HasPrefix(data, "ab:ord:"):
		if !op.SuperAdmin && !op.CanManageClients && !op.CanOrders {
			b.render(token, uid, msgID, "✕ دسترسی مشاهده سفارش‌ها برای شما فعال نیست.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return true
		}
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:ord:"), 10, 64)
		b.openAdminOrderTarget(token, uid, msgID, oid, op, st)

	case data == "ab:stats":
		b.showAdminStatsReport(token, uid, msgID, op, st)

	case data == "ab:mystats":
		b.showAdminMyStats(token, uid, msgID, op, st)

	case data == "ab:cl:refresh":
		if !op.SuperAdmin && !op.CanManageClients && !op.CanOrders {
			return true
		}
		t := b.getAdminTarget(uid)
		if t == nil {
			b.showAdminBotHome(token, u, msgID, op, st)
			return true
		}
		b.refreshAdminTargetAndRender(token, uid, msgID, t, op, st)

	case data == "ab:cl:addvol":
		if !op.SuperAdmin && (!op.CanManageClients || !op.CanAddVolume) {
			b.render(token, uid, msgID, "✕ دسترسی افزودن حجم برای شما فعال نیست.", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
			return true
		}
		t := b.getAdminTarget(uid)
		if t == nil {
			b.showAdminBotHome(token, u, msgID, op, st)
			return true
		}
		b.setAdminWiz(uid, &adminWizard{Step: "adm_add_vol", MenuMsgID: msgID})
		b.render(token, uid, msgID, fmt.Sprintf("<b>➕ افزودن حجم به <code>%s</code></b>\n────────────────────\nمقدار حجم اضافه را به <b>گیگابایت (GB)</b> ارسال کنید (مثلاً <code>20</code> یا برای کسر <code>-10</code>):", esc(t.Email)), [][]map[string]string{{btn("× انصراف", "ab:cl:refresh")}})

	case data == "ab:cl:adddays":
		if !op.SuperAdmin && (!op.CanManageClients || !op.CanAddDays) {
			b.render(token, uid, msgID, "✕ دسترسی افزودن زمان/تمدید برای شما فعال نیست.", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
			return true
		}
		t := b.getAdminTarget(uid)
		if t == nil {
			b.showAdminBotHome(token, u, msgID, op, st)
			return true
		}
		b.setAdminWiz(uid, &adminWizard{Step: "adm_add_days", MenuMsgID: msgID})
		b.render(token, uid, msgID, fmt.Sprintf("<b>⏳ افزودن زمان به <code>%s</code></b>\n────────────────────\nتعداد روز اضافه را ارسال کنید (مثلاً <code>30</code>):", esc(t.Email)), [][]map[string]string{{btn("× انصراف", "ab:cl:refresh")}})

	case data == "ab:cl:reset":
		if !op.SuperAdmin && (!op.CanManageClients || !op.CanResetTraffic) {
			b.render(token, uid, msgID, "✕ دسترسی ریست حجم برای شما فعال نیست.", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
			return true
		}
		b.adminActionResetTraffic(token, uid, msgID, op, st)

	case data == "ab:cl:rotate":
		if !op.SuperAdmin && (!op.CanManageClients || !op.CanRotateCreds) {
			b.render(token, uid, msgID, "✕ دسترسی تعویض UUID و لینک برای شما فعال نیست.", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
			return true
		}
		t := b.getAdminTarget(uid)
		if t == nil {
			b.render(token, uid, msgID, "✕ جلسه مدیریت این کاربر منقضی شده است؛ لطفاً دوباره جستجو کنید.", [][]map[string]string{{btn("🔍 جستجوی کاربر", "ab:search"), btn("‹ منوی ربات ادمین", "ab:home")}})
			return true
		}
		b.render(token, uid, msgID, fmt.Sprintf(
			"🔑 <b>تایید تعویض UUID و لینک اشتراک</b>\n────────────────────\nآیا می‌خواهید <b>UUID</b> و <b>Sub Link</b> کاربر <code>%s</code> عوض شود؟\n<i>لینک قبلی بلافاصله از کار می‌افتد و لینک جدید + QR ارسال می‌شود.</i>",
			esc(t.Email),
		), [][]map[string]string{
			{btnS("✓ بله، UUID و لینک عوض شود", "ab:cl:rotate:yes", "danger", colOn)},
			{btn("‹ بازگشت", "ab:cl:refresh")},
		})

	case data == "ab:cl:rotate:yes":
		if !op.SuperAdmin && (!op.CanManageClients || !op.CanRotateCreds) {
			return true
		}
		b.adminActionRotateCreds(token, uid, msgID, op, st)

	case data == "ab:cl:toggle":
		if !op.SuperAdmin && !op.CanManageClients {
			return true
		}
		b.adminActionToggleEnable(token, uid, msgID, op, st)

	case data == "ab:cl:sendcard":
		if !op.SuperAdmin && !op.CanManageClients && !op.CanOrders {
			return true
		}
		b.adminActionSendCustomerCard(token, uid, st)

	case data == "ab:cl:del":
		if !op.SuperAdmin && (!op.CanManageClients || !op.CanDeleteClients) {
			b.render(token, uid, msgID, "✕ دسترسی حذف کلاینت برای شما فعال نیست.", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
			return true
		}
		t := b.getAdminTarget(uid)
		if t == nil {
			b.render(token, uid, msgID, "✕ جلسه مدیریت این کاربر منقضی شده است؛ لطفاً دوباره جستجو کنید.", [][]map[string]string{{btn("🔍 جستجوی کاربر", "ab:search"), btn("‹ منوی ربات ادمین", "ab:home")}})
			return true
		}
		b.render(token, uid, msgID, fmt.Sprintf(
			"🗑 <b>تایید حذف دائمی کاربر</b>\n────────────────────\nآیا مطمئن هستید که کاربر <code>%s</code> روی سرور <b>%s</b> برای همیشه حذف شود؟",
			esc(t.Email), esc(t.ServerName),
		), [][]map[string]string{
			{btnS("✓ بله، حذف شود", "ab:cl:del:yes", "danger", colOn)},
			{btn("‹ انصراف", "ab:cl:refresh")},
		})

	case data == "ab:cl:del:yes":
		if !op.SuperAdmin && (!op.CanManageClients || !op.CanDeleteClients) {
			return true
		}
		b.adminActionDeleteClient(token, uid, msgID, op, st)
	}
	return true
}

func (b *Bot) handleAdminWizardInput(token string, u *db.User, userMsgID int64, w *adminWizard, text string, customEmoIDs []string, op *db.AdminBotOperator, st db.Settings) {
	uid := u.ID
	colOn := db.BoolVal(st.ColoredButtons, true)

	switch w.Step {
	case "adm_credit_q":
		b.setAdminWiz(uid, nil)
		b.showAdminCreditUsers(token, uid, w.MenuMsgID, strings.TrimSpace(text), 0, st)

	case "adm_credit_amt":
		rawAmt := normalizeDigits(text)
		delta, err := strconv.ParseInt(rawAmt, 10, 64)
		if err != nil || delta == 0 {
			b.render(token, uid, w.MenuMsgID, "✕ مبلغ معتبر غیرصفر به تومان وارد کنید (مثلاً <code>100000</code> یا <code>-50000</code>):", [][]map[string]string{{btn("× انصراف", fmt.Sprintf("ab:credit:u:%d", w.TargetUserID))}})
			return
		}
		b.setAdminWiz(uid, nil)
		b.execAdminAdjustCustomerCredit(token, uid, w.MenuMsgID, op, w.TargetUserID, delta, colOn, st)

	case "adm_grp_id":
		b.handleAdminOpsGroupWizardInput(token, u, w, text, st)

	case "adm_search", "adm_clone_link":
		b.setAdminWiz(uid, nil)
		b.sendChatAction(token, uid, "typing")
		b.runAdminSearchOrClone(token, uid, w.MenuMsgID, text, w.Step == "adm_clone_link", op, st)

	case "adm_new_name":
		name := strings.TrimSpace(text)
		if name == "-" || strings.EqualFold(name, "auto") {
			name = ""
		}
		w.Name = name
		w.Step = "adm_new_gb"
		b.setAdminWiz(uid, w)
		b.render(token, uid, w.MenuMsgID,
			"<b>➕ ساخت یوزر (۲/۳ — حجم)</b>\n────────────────────\nحجم را به <b>گیگابایت (GB)</b> ارسال کنید (عدد <code>0</code> برای نامحدود):",
			[][]map[string]string{{btn("× انصراف", "ab:home")}})

	case "adm_new_gb":
		gb, err := strconv.Atoi(normalizeDigits(text))
		if err != nil || gb < 0 || gb > 10000 {
			b.render(token, uid, w.MenuMsgID, "✕ عدد صحیح بین ۰ تا ۱۰۰۰۰ (به GB) ارسال کنید:", [][]map[string]string{{btn("× انصراف", "ab:home")}})
			return
		}
		if op.BillingMode == "prepaid" && !op.SuperAdmin && gb <= 0 {
			b.render(token, uid, w.MenuMsgID, "✕ برای اپراتور اعتباری (Prepaid)، حجم نامحدود (0) مجاز نیست. لطفاً حجم حداقل 1 گیگابایت ارسال کنید:", [][]map[string]string{{btn("× انصراف", "ab:home")}})
			return
		}
		w.GB = gb
		w.Step = "adm_new_days"
		b.setAdminWiz(uid, w)
		b.render(token, uid, w.MenuMsgID,
			fmt.Sprintf("<b>➕ ساخت یوزر (۳/۳ — مدت اعتبار)</b>\n────────────────────\n▪ حجم: <b>%d GB</b>\nتعداد روز اعتبار را ارسال کنید (عدد <code>0</code> برای نامحدود):", gb),
			[][]map[string]string{{btn("× انصراف", "ab:home")}})

	case "adm_new_days":
		days, err := strconv.Atoi(normalizeDigits(text))
		if err != nil || days < 0 || days > 3650 {
			b.render(token, uid, w.MenuMsgID, "✕ تعداد روز معتبر (۰ تا ۳۶۵۰) ارسال کنید:", [][]map[string]string{{btn("× انصراف", "ab:home")}})
			return
		}
		if op.BillingMode == "prepaid" && !op.SuperAdmin && days <= 0 {
			b.render(token, uid, w.MenuMsgID, "✕ برای اپراتور اعتباری (Prepaid)، مدت نامحدود (0) مجاز نیست. لطفاً حداقل 1 روز ارسال کنید:", [][]map[string]string{{btn("× انصراف", "ab:home")}})
			return
		}
		b.setAdminWiz(uid, nil)
		b.executeAdminCreateUser(token, uid, w.MenuMsgID, w.ServerID, w.Name, w.GB, days, 0, op, st)

	case "adm_add_vol":
		b.setAdminWiz(uid, nil)
		gb, err := strconv.Atoi(normalizeDigits(text))
		if err != nil || gb == 0 || gb < -5000 || gb > 50000 {
			b.render(token, uid, w.MenuMsgID, "✕ مقدار معتبر بر حسب GB وارد کنید.", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
			return
		}
		b.adminActionAddVolume(token, uid, w.MenuMsgID, gb, op, st)

	case "adm_add_days":
		b.setAdminWiz(uid, nil)
		days, err := strconv.Atoi(normalizeDigits(text))
		if err != nil || days == 0 || days < -365 || days > 3650 {
			b.render(token, uid, w.MenuMsgID, "✕ تعداد روز معتبر وارد کنید.", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
			return
		}
		b.adminActionAddDays(token, uid, w.MenuMsgID, days, op, st)

	case "adm_set_val":
		b.handleAdminSettingsWizardInput(token, u, w, text, customEmoIDs, op, st)

	default:
		b.setAdminWiz(uid, nil)
		b.showAdminBotHome(token, u, 0, op, st)
	}
	_ = colOn
	_ = userMsgID
}

// ── Admin Search / Link Inspector across DB + ALL live 3X-UI servers of this bot ──

func extractSubIDFromURL(rawURL string) string {
	pu, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.Trim(pu.Path, "/"), "/")
	if len(parts) == 0 {
		return ""
	}
	last := strings.TrimSpace(parts[len(parts)-1])
	if len(last) >= 3 && len(last) <= 128 {
		return last
	}
	return ""
}

func appendRemarkTokens(add func(string), remark string) {
	rm := strings.TrimSpace(remark)
	if rm == "" {
		return
	}
	add(rm)
	// 3X-UI remarks often look like "🇩🇪 Germany-ClientName" or "DE1 | ClientName"
	for _, sep := range []string{"-", "|", ":", " "} {
		if idx := strings.LastIndex(rm, sep); idx >= 0 && idx+1 < len(rm) {
			tail := strings.TrimSpace(rm[idx+1:])
			if len(tail) >= 3 {
				add(tail)
			}
		}
	}
}

func (b *Bot) runAdminSearchOrClone(token string, uid, msgID int64, raw string, cloneFocus bool, op *db.AdminBotOperator, st db.Settings) {
	q := strings.TrimSpace(raw)
	colOn := db.BoolVal(st.ColoredButtons, true)

	// Parse subscription URLs & config URIs (vless, vmess, trojan, ss, hy2, tuic) even inside forwarded messages
	subURLs, cfgs := xui.ParseSampleBlock(q)
	var searchTerms []string
	seenTerm := map[string]bool{}
	addTerm := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		low := strings.ToLower(s)
		if seenTerm[low] {
			return
		}
		seenTerm[low] = true
		searchTerms = append(searchTerms, s)
	}
	var suggestedName string
	var pastedSubURL string

	for _, su := range subURLs {
		if pastedSubURL == "" {
			pastedSubURL = su
		}
		if sid := extractSubIDFromURL(su); sid != "" {
			addTerm(sid)
		}
		addTerm(su)
	}
	for _, cfg := range cfgs {
		if cfg.UUID != "" {
			addTerm(cfg.UUID)
		}
		if cfg.Remark != "" {
			if suggestedName == "" {
				suggestedName = cfg.Remark
			}
			appendRemarkTokens(addTerm, cfg.Remark)
		}
	}
	if len(searchTerms) == 0 {
		addTerm(q)
		suggestedName = q
	}

	// 1. Search local DB orders first (ALL statuses including expired/disabled, 100% case-insensitive!)
	var matchedOrders []db.Order
	for _, term := range searchTerms {
		if list, err := b.store.SearchOrdersAdmin(b.botID, term, 8); err == nil && len(list) > 0 {
			for _, o := range list {
				if !op.SuperAdmin && op.AssignedServerID > 0 && o.ServerID != op.AssignedServerID {
					continue
				}
				matchedOrders = append(matchedOrders, o)
			}
			if len(matchedOrders) > 0 {
				break
			}
		}
	}
	if len(matchedOrders) == 1 {
		b.openAdminOrderTarget(token, uid, msgID, matchedOrders[0].ID, op, st)
		return
	}
	if len(matchedOrders) > 1 {
		var kb [][]map[string]string
		for _, o := range matchedOrders {
			lbl := fmt.Sprintf("▪ %s · %s (%s)", o.ClientEmail, o.OrderCode, o.Status)
			if o.ClientEmail == "" {
				lbl = fmt.Sprintf("▪ %s · %s", o.OrderCode, o.ProductName)
			}
			kb = append(kb, []map[string]string{btn(lbl, fmt.Sprintf("ab:ord:%d", o.ID))})
		}
		kb = append(kb, []map[string]string{btn("‹ منوی ربات ادمین", "ab:home")})
		b.render(token, uid, msgID, fmt.Sprintf("<b>🔍 %d مورد در سفارش‌های ربات یافت شد</b>\nیکی را برای مدیریت انتخاب کنید:", len(matchedOrders)), kb)
		return
	}

	// 2. Search LIVE across enabled 3X-UI server(s) allowed for this admin (includes expired/depleted/disabled!)
	srvs, _ := b.store.ListServers(b.botID, true)
	px := b.activeProxy(st)
	tryLive := func(terms []string) (*db.Server3XUI, *xui.LiveClientRecord) {
		for i := range srvs {
			srv := srvs[i]
			if !srv.Enabled {
				continue
			}
			if op != nil && op.AssignedServerID > 0 && srv.ID != op.AssignedServerID {
				continue
			}
			cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
			for _, term := range terms {
				if rec, err := cli.FindClientLive(term); err == nil && rec != nil {
					return &srv, rec
				}
			}
			if px != "" {
				cliPx := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, px)
				for _, term := range terms {
					if rec, err := cliPx.FindClientLive(term); err == nil && rec != nil {
						return &srv, rec
					}
				}
			}
		}
		return nil, nil
	}

	foundSrv, foundRec := tryLive(searchTerms)
	// If a sub URL was pasted and direct subId didn't match, fetch its configs and search by their UUID/remark too!
	if foundRec == nil && pastedSubURL != "" {
		body := xui.FetchSubscriptionBody(pastedSubURL, px)
		if body == "" && px != "" {
			body = xui.FetchSubscriptionBody(pastedSubURL, "")
		}
		if body != "" {
			_, subCfgs := xui.ParseSampleBlock(body)
			var extraTerms []string
			addExtra := func(s string) {
				s = strings.TrimSpace(s)
				if s == "" || seenTerm[strings.ToLower(s)] {
					return
				}
				seenTerm[strings.ToLower(s)] = true
				extraTerms = append(extraTerms, s)
			}
			for _, sc := range subCfgs {
				if sc.UUID != "" {
					addExtra(sc.UUID)
				}
				if sc.Remark != "" {
					appendRemarkTokens(addExtra, sc.Remark)
				}
			}
			if len(extraTerms) > 0 {
				foundSrv, foundRec = tryLive(extraTerms)
			}
		}
	}
	if foundRec != nil && foundSrv != nil {
		srv := *foundSrv
		rec := foundRec
		if true {
			if true {
				subBase := strings.TrimRight(srv.SubBaseURL, "/")
				if subBase == "" {
					subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
				}
				subURL := ""
				if rec.SubID != "" {
					subURL = subBase + "/" + rec.SubID
				}
				inbIDs := rec.InboundIDs
				if len(inbIDs) == 0 {
					inbIDs = fulfill.ParseInboundIDs("", srv.InboundsJSON)
				}
				t := &adminClientTarget{
					ServerID:   srv.ID,
					ServerName: srv.Name,
					Email:      rec.Email,
					UUID:       rec.UUID,
					SubID:      rec.SubID,
					SubURL:     subURL,
					Enable:     rec.Enable,
					Up:         rec.Up,
					Down:       rec.Down,
					Total:      rec.Total,
					ExpiryMs:   rec.ExpiryTime,
					IPLimit:    rec.IPLimit,
					ResetDays:  rec.ResetDays,
					InboundIDs: inbIDs,
					Comment:    rec.Comment,
				}
				b.setAdminTarget(uid, t)
				b.renderAdminTargetCard(token, uid, msgID, t, op, st)
				return
			}
		}
	}

	// 3. Not found in DB or 3X-UI — Analyze pasted link (if any) & offer instant 1-click creation!
	var infoLines []string
	infoLines = append(infoLines, "▪ جستجو در سفارش‌ها و تمام سرورهای 3X-UI انجام شد اما این کاربر/لینک پیدا نشد.")
	if pastedSubURL != "" {
		insp := xui.InspectSubscriptionFlags(pastedSubURL, b.activeProxy(st), true)
		infoLines = append(infoLines, fmt.Sprintf("▪ لینک ارسالی بررسی شد: <b>%d</b> کانفیگ", insp.ConfigCount))
		if len(insp.Flags) > 0 {
			infoLines = append(infoLines, "▪ پرچم‌های داخل لینک: "+strings.Join(insp.Flags, " "))
		}
	} else if len(cfgs) > 0 {
		infoLines = append(infoLines, fmt.Sprintf("▪ پروتکل شناسایی‌شده: <code>%s</code> | ریمارک: <code>%s</code>", strings.ToUpper(cfgs[0].Protocol), esc(cfgs[0].Remark)))
	}
	cleanSug := strings.TrimSpace(suggestedName)
	if len(cleanSug) > 22 || strings.Contains(cleanSug, "://") || strings.Contains(cleanSug, " ") {
		cleanSug = ""
	}
	var kb [][]map[string]string
	if op.SuperAdmin || op.CanCreateUsers {
		kb = append(kb, []map[string]string{btnS("➕ ساخت کاربر جدید از روی این لینک / نام", "ab:createfrom:"+cleanSug, "success", colOn)})
	}
	kb = append(kb, []map[string]string{btn("🔍 جستجوی مورد دیگر", "ab:search"), btn("‹ منوی ربات ادمین", "ab:home")})
	title := "کاربر یا لینک در پنل یافت نشد"
	if cloneFocus {
		title = "لینک در پنل موجود نیست — آماده ساخت"
	}
	b.render(token, uid, msgID, b.formatCard(st, title, infoLines), kb)
}

func (b *Bot) openAdminOrderTarget(token string, uid, msgID, oid int64, op *db.AdminBotOperator, st db.Settings) {
	o, err := b.store.GetOrder(oid)
	if err != nil || o.BotID != b.botID {
		b.render(token, uid, msgID, "✕ سفارش یافت نشد.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	if !op.SuperAdmin && op.AssignedServerID > 0 && o.ServerID != op.AssignedServerID {
		b.render(token, uid, msgID, "✕ شما فقط به سرور اختصاص‌یافته خود دسترسی دارید.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	t := &adminClientTarget{
		ServerID:  o.ServerID,
		OrderID:   o.ID,
		OrderCode: o.OrderCode,
		Email:     o.ClientEmail,
		UUID:      o.ClientUUID,
		SubID:     o.SubID,
		SubURL:    o.SubURL,
		Enable:    o.Status == "active",
		ExpiryMs:  o.ExpiresAt * 1000,
	}
	if o.ServerID > 0 {
		if srv, serr := b.store.GetServer(o.ServerID, true); serr == nil {
			t.ServerName = srv.Name
			t.InboundIDs = fulfill.ParseInboundIDs("", srv.InboundsJSON)
			if o.ProductID > 0 {
				if prod, perr := b.store.GetProduct(o.ProductID); perr == nil {
					t.InboundIDs = fulfill.ParseInboundIDs(prod.InboundIDs, srv.InboundsJSON)
				}
			}
			cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
			var rec *xui.LiveClientRecord
			for _, cand := range []string{o.ClientEmail, o.SubID, o.ClientUUID} {
				if strings.TrimSpace(cand) == "" {
					continue
				}
				if r, rerr := cli.FindClientLive(cand); rerr == nil && r != nil {
					rec = r
					break
				}
			}
			if rec != nil {
				t.Email = rec.Email
				if rec.UUID != "" {
					t.UUID = rec.UUID
				}
				if rec.SubID != "" {
					t.SubID = rec.SubID
				}
				t.Enable = rec.Enable
				t.Up = rec.Up
				t.Down = rec.Down
				t.Total = rec.Total
				t.ExpiryMs = rec.ExpiryTime
				t.IPLimit = rec.IPLimit
				t.ResetDays = rec.ResetDays
				if len(rec.InboundIDs) > 0 {
					t.InboundIDs = rec.InboundIDs
				}
			} else if tr, terr := cli.GetClientTraffic(o.ClientEmail); terr == nil && tr != nil {
				t.Up = tr.Up
				t.Down = tr.Down
				t.Total = tr.Total
				if tr.ExpiryTime != 0 {
					t.ExpiryMs = tr.ExpiryTime
				}
				t.Enable = tr.Enable
			}
		}
	}
	b.setAdminTarget(uid, t)
	b.renderAdminTargetCard(token, uid, msgID, t, op, st)
}

func (b *Bot) refreshAdminTargetAndRender(token string, uid, msgID int64, t *adminClientTarget, op *db.AdminBotOperator, st db.Settings) {
	if t.ServerID > 0 && t.Email != "" {
		if srv, err := b.store.GetServer(t.ServerID, true); err == nil {
			cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
			if rec, rerr := cli.FindClientLive(t.Email); rerr == nil && rec != nil {
				t.UUID = rec.UUID
				t.SubID = rec.SubID
				t.Enable = rec.Enable
				t.Up = rec.Up
				t.Down = rec.Down
				t.Total = rec.Total
				t.ExpiryMs = rec.ExpiryTime
				t.IPLimit = rec.IPLimit
				t.ResetDays = rec.ResetDays
				if len(rec.InboundIDs) > 0 {
					t.InboundIDs = rec.InboundIDs
				}
				if rec.SubID != "" {
					subBase := strings.TrimRight(srv.SubBaseURL, "/")
					if subBase == "" {
						subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
					}
					t.SubURL = subBase + "/" + rec.SubID
				}
			}
		}
	}
	b.setAdminTarget(uid, t)
	b.renderAdminTargetCard(token, uid, msgID, t, op, st)
}

func (b *Bot) renderAdminTargetCard(token string, uid, msgID int64, t *adminClientTarget, op *db.AdminBotOperator, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	used := t.Up + t.Down
	statusTxt := "فعال ●"
	if !t.Enable {
		statusTxt = "غیرفعال ○"
	} else if t.Total > 0 && used >= t.Total {
		statusTxt = "حجم تمام شده 🪫"
	} else if t.ExpiryMs > 0 && time.Until(time.Unix(t.ExpiryMs/1000, 0)) <= 0 {
		statusTxt = "منقضی شده ⌛"
	}
	totStr := "نامحدود"
	if t.Total > 0 {
		totStr = fmtBytesGB(t.Total)
	}
	expStr := "نامحدود"
	if t.ExpiryMs > 0 {
		rem := time.Until(time.Unix(t.ExpiryMs/1000, 0))
		if rem > 0 {
			expStr = fmt.Sprintf("%d روز و %d ساعت (%s)", int(rem.Hours())/24, int(rem.Hours())%24, time.Unix(t.ExpiryMs/1000, 0).Format("2006-01-02"))
		} else {
			expStr = "منقضی شده"
		}
	}

	lines := []string{
		fmt.Sprintf("▪ کاربر: <code>%s</code>", esc(t.Email)),
		fmt.Sprintf("▪ سرور: <b>%s</b> | وضعیت: <b>%s</b>", esc(t.ServerName), statusTxt),
		fmt.Sprintf("▪ مصرف: <code>%s / %s</code>", fmtBytesGB(used), totStr),
		fmt.Sprintf("▪ نمودار: <code>%s</code>", usageBar(used, t.Total)),
		fmt.Sprintf("▪ اعتبار: <b>%s</b>", expStr),
		fmt.Sprintf("▪ اینباندها: <code>%d</code>", len(t.InboundIDs)),
	}
	if t.UUID != "" {
		lines = append(lines, fmt.Sprintf("▪ UUID: <code>%s</code>", esc(t.UUID)))
	}
	if t.SubURL != "" {
		insp := xui.InspectSubscriptionFlags(t.SubURL, b.activeProxy(st), false)
		if len(insp.Flags) > 0 {
			lines = append(lines, fmt.Sprintf("▪ کشورها: %s (<b>%d</b> کانفیگ)", strings.Join(insp.Flags, " "), insp.ConfigCount))
		}
	}

	txt := b.formatCard(st, "پنل مدیریت کلاینت", lines)
	if t.SubURL != "" {
		txt += fmt.Sprintf("\n\n▪ لینک اشتراک:\n<code>%s</code>", esc(t.SubURL))
	}

	var kb [][]map[string]string
	if op.SuperAdmin || op.CanManageClients {
		var r1 []map[string]string
		if op.SuperAdmin || op.CanAddVolume {
			r1 = append(r1, btnS("➕ افزودن حجم (GB)", "ab:cl:addvol", "success", colOn))
		}
		if op.SuperAdmin || op.CanAddDays {
			r1 = append(r1, btnS("⏳ افزودن زمان (روز)", "ab:cl:adddays", "primary", colOn))
		}
		if len(r1) > 0 { kb = append(kb, r1) }

		var r2 []map[string]string
		if op.SuperAdmin || op.CanResetTraffic {
			r2 = append(r2, btn("🔄 ریست حجم مصرفی", "ab:cl:reset"))
		}
		togLbl := "⏸ غیرفعال کردن"
		if !t.Enable { togLbl = "▶ فعال‌سازی مجدد" }
		r2 = append(r2, btn(togLbl, "ab:cl:toggle"))
		kb = append(kb, r2)

		var r3 []map[string]string
		if op.SuperAdmin || op.CanRotateCreds {
			r3 = append(r3, btnS("🔑 تعویض UUID + لینک ساب", "ab:cl:rotate", "danger", colOn))
		}
		r3 = append(r3, btnS("📲 ارسال QR + لینک مشتری", "ab:cl:sendcard", "primary", colOn))
		kb = append(kb, r3)

		var r4 []map[string]string
		r4 = append(r4, btn("↻ بروزرسانی زنده", "ab:cl:refresh"))
		if op.SuperAdmin || op.CanDeleteClients {
			r4 = append(r4, btnS("🗑 حذف دائمی", "ab:cl:del", "danger", colOn))
		}
		kb = append(kb, r4)
	} else {
		kb = append(kb, []map[string]string{btnS("📲 ارسال QR + لینک مشتری", "ab:cl:sendcard", "primary", colOn)})
	}
	kb = append(kb, []map[string]string{btn("🔍 جستجوی جدید", "ab:search"), btn("‹ منوی ربات ادمین", "ab:home")})

	// Render as a rich Customer-Style QR Code Photo Card whenever SubURL is present!
	if t.SubURL != "" {
		bgPath, tpl := "", ""
		if st.QRBgEnabled {
			bgPath = b.qrBgPath()
			tpl = st.QRTemplate
		}
		if pngBytes, err := qrgen.GeneratePNG(t.SubURL, qrgen.Options{
			BgPath: bgPath, Template: tpl, Position: st.QRPosition, SizePct: st.QRSizePct, Padding: st.QRPadding,
		}); err == nil && len(pngBytes) > 0 {
			if msgID > 0 {
				b.deleteMsg(token, uid, msgID)
			}
			if len([]rune(txt)) <= 1000 {
				if _, perr := b.sendPhotoKB(token, uid, "qrcode.png", pngBytes, txt, kb); perr == nil {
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

// ── Admin Direct Client Actions (Add Volume, Add Days, Reset, Rotate UUID+Sub, Toggle, Send QR Card, Delete) ──

func (b *Bot) adminActionAddVolume(token string, uid, msgID int64, addGB int, op *db.AdminBotOperator, st db.Settings) {
	t := b.getAdminTarget(uid)
	if t == nil {
		b.render(token, uid, msgID, "✕ جلسه مدیریت این کاربر منقضی شده است؛ لطفاً دوباره جستجو کنید.", [][]map[string]string{{btn("🔍 جستجو", "ab:search"), btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	srv, err := b.store.GetServer(t.ServerID, true)
	if err != nil || srv.BotID != b.botID || (!op.SuperAdmin && op.AssignedServerID > 0 && srv.ID != op.AssignedServerID) {
		b.render(token, uid, msgID, "✕ سرور یافت نشد یا مجاز نیست.", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
		return
	}
	if addGB < 0 && t.Total == 0 {
		b.render(token, uid, msgID, "✕ این سرویس نامحدود است و امکان کسر حجم از آن وجود ندارد.", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
		return
	}
	if addGB > 0 && t.Total == 0 {
		b.render(token, uid, msgID, "✕ این سرویس در حال حاضر نامحدود است.", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
		return
	}
	newTotal := t.Total + int64(addGB)*1024*1024*1024
	if addGB < 0 && newTotal <= 0 {
		b.render(token, uid, msgID, "✕ مقدار کسرشده نباید کل حجم را صفر (نامحدود) کند.", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
		return
	}
	var cost int64
	if op.BillingMode == "prepaid" && op.ID > 0 && addGB > 0 {
		cost = int64(addGB) * op.PricePerGBIRR
		if curBal, derr := b.store.DeductAdminBalanceAtomic(b.botID, op.ID, cost); derr != nil {
			b.render(token, uid, msgID, fmt.Sprintf("✕ <b>موجودی کیف پول ادمین کافی نیست!</b>\n▪ هزینه %dGB: <b>%d تومان</b>\n▪ موجودی فعلی شما: <b>%d تومان</b>\nبرای شارژ کیف پول با مدیر کل تماس بگیرید.", addGB, cost, curBal), [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
			return
		}
	}
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	if err := cli.ModifyClientParams(t.InboundIDs, t.UUID, t.Email, t.SubID, newTotal, t.ExpiryMs, t.IPLimit, t.ResetDays, false, "AdminBot Volume"); err != nil {
		if cost > 0 && op.ID > 0 {
			_, _ = b.store.AdjustAdminBalance(b.botID, op.ID, cost, "system", "برگشت وجه خطای 3X-UI")
		}
		b.render(token, uid, msgID, "✕ خطا در تغییر حجم روی 3X-UI:\n<code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
		return
	}
	t.Total = newTotal
	b.store.RecordAdminActivity(db.AdminActivity{
		BotID: b.botID, AdminID: op.ID, AdminTGID: uid, AdminName: op.Name,
		Action: "add_volume", TargetEmail: t.Email, ServerID: srv.ID, ServerName: srv.Name,
		VolumeGB: addGB, CostIRR: cost, Note: fmt.Sprintf("%+d GB", addGB),
	})
	b.store.AddAuditLog(b.botID, op.Name, "adminbot.addvol", fmt.Sprintf("%s %+dGB (cost=%d)", t.Email, addGB, cost), "telegram")
	b.refreshAdminTargetAndRender(token, uid, msgID, t, op, st)
}

func (b *Bot) adminActionAddDays(token string, uid, msgID int64, addDays int, op *db.AdminBotOperator, st db.Settings) {
	t := b.getAdminTarget(uid)
	if t == nil {
		b.render(token, uid, msgID, "✕ جلسه مدیریت این کاربر منقضی شده است؛ لطفاً دوباره جستجو کنید.", [][]map[string]string{{btn("🔍 جستجو", "ab:search"), btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	srv, err := b.store.GetServer(t.ServerID, true)
	if err != nil || srv.BotID != b.botID || (!op.SuperAdmin && op.AssignedServerID > 0 && srv.ID != op.AssignedServerID) {
		return
	}
	var cost int64
	if op.BillingMode == "prepaid" && op.ID > 0 && addDays > 0 {
		cost = int64(addDays) * op.PricePerDayIRR
		if curBal, derr := b.store.DeductAdminBalanceAtomic(b.botID, op.ID, cost); derr != nil {
			b.render(token, uid, msgID, fmt.Sprintf("✕ <b>موجودی کیف پول ادمین کافی نیست!</b>\n▪ هزینه %d روز تمدید: <b>%d تومان</b>\n▪ موجودی فعلی شما: <b>%d تومان</b>", addDays, cost, curBal), [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
			return
		}
	}
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	base := time.Now()
	if t.ExpiryMs > base.Unix()*1000 {
		base = time.Unix(t.ExpiryMs/1000, 0)
	}
	newExpUnix := base.Add(time.Duration(addDays) * 24 * time.Hour).Unix()
	if err := cli.ModifyClientParams(t.InboundIDs, t.UUID, t.Email, t.SubID, t.Total, newExpUnix*1000, t.IPLimit, t.ResetDays, false, "AdminBot Days"); err != nil {
		if cost > 0 && op.ID > 0 {
			_, _ = b.store.AdjustAdminBalance(b.botID, op.ID, cost, "system", "برگشت وجه خطای 3X-UI")
		}
		b.render(token, uid, msgID, "✕ خطا در تغییر تاریخ:\n<code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
		return
	}
	t.ExpiryMs = newExpUnix * 1000
	if t.OrderID > 0 {
		_ = b.store.UpdateOrderExpiry(t.OrderID, newExpUnix)
	}
	b.store.RecordAdminActivity(db.AdminActivity{
		BotID: b.botID, AdminID: op.ID, AdminTGID: uid, AdminName: op.Name,
		Action: "add_days", TargetEmail: t.Email, ServerID: srv.ID, ServerName: srv.Name,
		Days: addDays, CostIRR: cost, Note: fmt.Sprintf("تمدید %+d روز", addDays),
	})
	b.store.AddAuditLog(b.botID, op.Name, "adminbot.adddays", fmt.Sprintf("%s %+dd (cost=%d)", t.Email, addDays, cost), "telegram")
	b.refreshAdminTargetAndRender(token, uid, msgID, t, op, st)
}

func (b *Bot) adminActionResetTraffic(token string, uid, msgID int64, op *db.AdminBotOperator, st db.Settings) {
	t := b.getAdminTarget(uid)
	if t == nil {
		b.render(token, uid, msgID, "✕ جلسه مدیریت این کاربر منقضی شده است؛ لطفاً دوباره جستجو کنید.", [][]map[string]string{{btn("🔍 جستجو", "ab:search"), btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	srv, err := b.store.GetServer(t.ServerID, true)
	if err != nil || srv.BotID != b.botID || (!op.SuperAdmin && op.AssignedServerID > 0 && srv.ID != op.AssignedServerID) {
		return
	}
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	if err := cli.ModifyClientParams(t.InboundIDs, t.UUID, t.Email, "", -1, -1, t.IPLimit, -1, true, "AdminBot Reset"); err != nil {
		b.render(token, uid, msgID, "✕ خطا در ریست حجم:\n<code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
		return
	}
	t.Up, t.Down = 0, 0
	b.store.RecordAdminActivity(db.AdminActivity{BotID: b.botID, AdminID: op.ID, AdminTGID: uid, AdminName: op.Name, Action: "reset_traffic", TargetEmail: t.Email, ServerID: srv.ID, ServerName: srv.Name, Note: "ریست حجم مصرفی"})
	b.store.AddAuditLog(b.botID, op.Name, "adminbot.reset", t.Email, "telegram")
	b.refreshAdminTargetAndRender(token, uid, msgID, t, op, st)
}

func (b *Bot) adminActionRotateCreds(token string, uid, msgID int64, op *db.AdminBotOperator, st db.Settings) {
	t := b.getAdminTarget(uid)
	if t == nil {
		b.render(token, uid, msgID, "✕ جلسه مدیریت این کاربر منقضی شده است؛ لطفاً دوباره جستجو کنید.", [][]map[string]string{{btn("🔍 جستجو", "ab:search"), btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	srv, err := b.store.GetServer(t.ServerID, true)
	if err != nil || srv.BotID != b.botID || (!op.SuperAdmin && op.AssignedServerID > 0 && srv.ID != op.AssignedServerID) {
		return
	}
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	newUUID, newSubID, err := cli.RotateClientCredentials(t.InboundIDs, t.UUID, t.Email, t.Total, t.ExpiryMs, t.IPLimit, t.ResetDays, t.Enable, "AdminBot Rotate")
	if err != nil {
		b.render(token, uid, msgID, "✕ خطا در تعویض UUID و ساب:\n<code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
		return
	}
	subBase := strings.TrimRight(srv.SubBaseURL, "/")
	if subBase == "" {
		subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
	}
	t.UUID = newUUID
	t.SubID = newSubID
	t.SubURL = subBase + "/" + newSubID
	if t.OrderID > 0 {
		_ = b.store.UpdateOrderCredentials(t.OrderID, newUUID, newSubID, t.SubURL)
	}
	b.store.RecordAdminActivity(db.AdminActivity{BotID: b.botID, AdminID: op.ID, AdminTGID: uid, AdminName: op.Name, Action: "rotate_creds", TargetEmail: t.Email, ServerID: srv.ID, ServerName: srv.Name, Note: "تعویض UUID + SubID"})
	b.store.AddAuditLog(b.botID, op.Name, "adminbot.rotate", fmt.Sprintf("%s newSub=%s", t.Email, newSubID), "telegram")
	b.setAdminTarget(uid, t)
	b.renderAdminTargetCard(token, uid, msgID, t, op, st)
}

func (b *Bot) adminActionToggleEnable(token string, uid, msgID int64, op *db.AdminBotOperator, st db.Settings) {
	t := b.getAdminTarget(uid)
	if t == nil {
		b.render(token, uid, msgID, "✕ جلسه مدیریت این کاربر منقضی شده است؛ لطفاً دوباره جستجو کنید.", [][]map[string]string{{btn("🔍 جستجو", "ab:search"), btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	srv, err := b.store.GetServer(t.ServerID, true)
	if err != nil || srv.BotID != b.botID || (!op.SuperAdmin && op.AssignedServerID > 0 && srv.ID != op.AssignedServerID) {
		return
	}
	nextEn := !t.Enable
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	if err := cli.SetClientEnabled(t.InboundIDs, t.UUID, t.Email, t.SubID, t.Total, t.ExpiryMs, t.IPLimit, t.ResetDays, nextEn); err != nil {
		b.render(token, uid, msgID, "✕ خطا در تغییر وضعیت:\n<code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
		return
	}
	t.Enable = nextEn
	b.store.RecordAdminActivity(db.AdminActivity{BotID: b.botID, AdminID: op.ID, AdminTGID: uid, AdminName: op.Name, Action: "toggle_client", TargetEmail: t.Email, ServerID: srv.ID, ServerName: srv.Name, Note: fmt.Sprintf("enable=%v", nextEn)})
	b.store.AddAuditLog(b.botID, op.Name, "adminbot.toggle", fmt.Sprintf("%s enable=%v", t.Email, nextEn), "telegram")
	b.refreshAdminTargetAndRender(token, uid, msgID, t, op, st)
}

func (b *Bot) adminActionSendCustomerCard(token string, uid int64, st db.Settings) {
	t := b.getAdminTarget(uid)
	if t == nil || t.SubURL == "" {
		b.sendKB(token, uid, "✕ لینک اشتراک برای این کاربر ثبت نشده است.", nil)
		return
	}
	b.sendChatAction(token, uid, "upload_photo")
	totStr := "نامحدود"
	if t.Total > 0 {
		totStr = fmtBytesGB(t.Total)
	}
	expStr := "نامحدود"
	if t.ExpiryMs > 0 {
		rem := time.Until(time.Unix(t.ExpiryMs/1000, 0))
		if rem > 0 {
			expStr = fmt.Sprintf("%d روز و %d ساعت", int(rem.Hours())/24, int(rem.Hours())%24)
		} else {
			expStr = "منقضی شده"
		}
	}
	lines := []string{
		fmt.Sprintf("▪ شناسه سرویس: <code>%s</code>", esc(t.Email)),
		fmt.Sprintf("▪ حجم: <code>%s / %s</code>", fmtBytesGB(t.Up+t.Down), totStr),
		fmt.Sprintf("▪ اعتبار: <b>%s</b>", expStr),
	}
	insp := xui.InspectSubscriptionFlags(t.SubURL, b.activeProxy(st), true)
	if len(insp.Flags) > 0 {
		lines = append(lines, fmt.Sprintf("▪ کشورها: %s (<b>%d</b> کانفیگ)", strings.Join(insp.Flags, " "), insp.ConfigCount))
	}
	capTxt := b.formatCard(st, esc(st.BrandName), lines) + fmt.Sprintf("\n\n%s لینک اشتراک (برای کپی لمس کنید):\n<code>%s</code>", esc(st.MsgBullet), esc(t.SubURL))

	bgPath, tpl := "", ""
	if st.QRBgEnabled {
		bgPath = b.qrBgPath()
		tpl = st.QRTemplate
	}
	if pngBytes, err := qrgen.GeneratePNG(t.SubURL, qrgen.Options{
		BgPath: bgPath, Template: tpl, Position: st.QRPosition, SizePct: st.QRSizePct, Padding: st.QRPadding,
	}); err == nil && len(pngBytes) > 0 {
		_, _ = b.sendPhotoKB(token, uid, "qrcode.png", pngBytes, capTxt, nil)
		return
	}
	b.sendKB(token, uid, capTxt, nil)
}

func (b *Bot) adminActionDeleteClient(token string, uid, msgID int64, op *db.AdminBotOperator, st db.Settings) {
	t := b.getAdminTarget(uid)
	if t == nil {
		return
	}
	if !op.SuperAdmin && op.AssignedServerID > 0 && t.ServerID != op.AssignedServerID {
		b.render(token, uid, msgID, "✕ شما فقط به سرور اختصاص‌یافته خود دسترسی دارید.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	var delErr error
	if t.OrderID > 0 {
		delErr = b.fulfiller.DeleteOrderService(b.botID, t.OrderID)
	} else if t.ServerID > 0 {
		if srv, err := b.store.GetServer(t.ServerID, true); err == nil && srv.BotID == b.botID {
			cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
			delErr = cli.DeleteClient(t.InboundIDs, t.UUID, t.Email)
		} else if err != nil {
			delErr = err
		} else {
			delErr = fmt.Errorf("server does not belong to this bot")
		}
	}
	if delErr != nil {
		b.render(token, uid, msgID, "✕ خطا در حذف کاربر روی 3X-UI:\n<code>"+esc(delErr.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", "ab:cl:refresh")}})
		return
	}
	b.store.RecordAdminActivity(db.AdminActivity{BotID: b.botID, AdminID: op.ID, AdminTGID: uid, AdminName: op.Name, Action: "delete_client", TargetEmail: t.Email, ServerID: t.ServerID, ServerName: t.ServerName, Note: "حذف کلاینت"})
	b.store.AddAuditLog(b.botID, op.Name, "adminbot.delete", t.Email, "telegram")
	b.setAdminTarget(uid, nil)
	b.render(token, uid, msgID, fmt.Sprintf("✓ کاربر <code>%s</code> با موفقیت از سرور حذف شد.", esc(t.Email)), [][]map[string]string{
		{btn("🔍 جستجوی دیگر", "ab:search"), btn("‹ منوی ربات ادمین", "ab:home")},
	})
}

// ── Admin Guided Fast User Creation Flow ──

func (b *Bot) startAdminCreateFlow(token string, uid, msgID int64, suggestedName string, st db.Settings) {
	admOp, _ := b.resolveAdminOperator(uid, st)
	if admOp != nil && admOp.AssignedServerID > 0 {
		b.askAdminCreateName(token, uid, msgID, admOp.AssignedServerID, suggestedName, st)
		return
	}
	srvs, _ := b.store.ListServers(b.botID, false)
	var active []db.Server3XUI
	for _, s := range srvs {
		if s.Enabled {
			active = append(active, s)
		}
	}
	if len(active) == 0 {
		b.render(token, uid, msgID, "✕ هیچ سرور 3X-UI فعالی برای این ربات ثبت نشده است.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	if len(active) == 1 {
		b.askAdminCreateName(token, uid, msgID, active[0].ID, suggestedName, st)
		return
	}
	b.setAdminWiz(uid, &adminWizard{SuggestedName: suggestedName, MenuMsgID: msgID})
	var kb [][]map[string]string
	for _, s := range active {
		stIcon := "●"
		if s.Status != "online" {
			stIcon = "○"
		}
		kb = append(kb, []map[string]string{btn(fmt.Sprintf("%s %s", stIcon, s.Name), fmt.Sprintf("ab:csrv:%d", s.ID))})
	}
	kb = append(kb, []map[string]string{btn("× انصراف", "ab:home")})
	b.render(token, uid, msgID, "<b>➕ ساخت یوزر سریع — انتخاب سرور 3X-UI</b>\nسرور مقصد را انتخاب کنید:", kb)
}

func (b *Bot) askAdminCreateName(token string, uid, msgID, serverID int64, suggestedName string, st db.Settings) {
	mode := strings.ToLower(strings.TrimSpace(st.AdminCreateMode))
	if mode == "auto" && strings.TrimSpace(suggestedName) == "" {
		b.setAdminWiz(uid, &adminWizard{Step: "adm_new_gb", ServerID: serverID, Name: "", MenuMsgID: msgID})
		b.render(token, uid, msgID,
			"<b>➕ ساخت یوزر (۱/۲ — حجم)</b>\n────────────────────\n▪ نام کاربری: <b>تولید خودکار ⚡</b>\nحجم را به <b>گیگابایت (GB)</b> ارسال کنید (عدد <code>0</code> برای نامحدود):",
			[][]map[string]string{{btn("× انصراف", "ab:home")}})
		return
	}
	b.setAdminWiz(uid, &adminWizard{Step: "adm_new_name", ServerID: serverID, SuggestedName: suggestedName, MenuMsgID: msgID})
	colOn := db.BoolVal(st.ColoredButtons, true)
	var kb [][]map[string]string
	if mode != "ask" {
		kb = append(kb, []map[string]string{btnS("⚡ تولید نام خودکار", "ab:cr:autoname", "primary", colOn)})
	}
	kb = append(kb, []map[string]string{btn("× انصراف", "ab:home")})
	hint := "نام انگلیسی کاربر را ارسال کنید (یا دکمه <b>تولید نام خودکار</b> را بزنید):"
	if mode == "ask" {
		hint = "نام انگلیسی دلخواه برای کاربر را ارسال کنید:"
	} else if suggestedName != "" {
		hint = fmt.Sprintf("نام انگلیسی کاربر را ارسال کنید (پیشنهاد از لینک: <code>%s</code> — یا دکمه نام خودکار را بزنید):", esc(suggestedName))
	}
	b.render(token, uid, msgID, "<b>➕ ساخت یوزر (۱/۳ — نام کاربر)</b>\n────────────────────\n"+hint, kb)
}

func (b *Bot) executeAdminCreateUser(token string, uid, msgID, serverID int64, customName string, gb, days, ipLimit int, op *db.AdminBotOperator, st db.Settings) {
	b.sendChatAction(token, uid, "typing")
	if !op.SuperAdmin && op.AssignedServerID > 0 && serverID != op.AssignedServerID {
		b.render(token, uid, msgID, "✕ شما مجاز به ساخت کاربر روی این سرور نیستید.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	srv, err := b.store.GetServer(serverID, true)
	if err != nil || srv.BotID != b.botID {
		b.render(token, uid, msgID, "✕ سرور انتخاب‌شده یافت نشد.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	inbIDs := fulfill.ParseInboundIDs("", srv.InboundsJSON)
	if len(inbIDs) == 0 {
		b.render(token, uid, msgID, "✕ هیچ اینباندی روی سرور "+esc(srv.Name)+" انتخاب نشده است.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	email := b.fulfiller.GenerateAdminClientEmail(b.botID, uid, op.Name, customName)
	var totalBytes int64
	if gb > 0 {
		totalBytes = int64(gb) * 1024 * 1024 * 1024
	}
	var dur time.Duration
	if days > 0 {
		dur = time.Duration(days) * 24 * time.Hour
	}
	var cost int64
	if op.BillingMode == "prepaid" && op.ID > 0 {
		if !op.SuperAdmin && (gb <= 0 || days <= 0) {
			b.render(token, uid, msgID, "✕ برای اپراتور اعتباری (Prepaid)، ساخت سرویس با حجم یا مدت نامحدود (0) مجاز نیست.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return
		}
		if gb < 0 || gb > 10000 || days < 0 || days > 3650 {
			b.render(token, uid, msgID, "✕ مقادیر حجم یا مدت خارج از بازه مجاز است.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return
		}
		cost = op.BaseCreateFeeIRR + int64(gb)*op.PricePerGBIRR + int64(days)*op.PricePerDayIRR
		if cost < 0 {
			b.render(token, uid, msgID, "✕ محاسبه هزینه نامعتبر است.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return
		}
		if curBal, derr := b.store.DeductAdminBalanceAtomic(b.botID, op.ID, cost); derr != nil {
			b.render(token, uid, msgID, fmt.Sprintf("✕ <b>موجودی کیف پول ادمین کافی نیست!</b>\n▪ هزینه ساخت (%dGB · %d روز): <b>%d تومان</b>\n▪ موجودی فعلی شما: <b>%d تومان</b>\nبرای شارژ کیف پول با مدیر کل تماس بگیرید.", gb, days, cost, curBal), [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
			return
		}
	}
	resetDays := xui.ResetDaysFromPolicy(st.TrafficResetPolicy)
	px := b.activeProxy(st)
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	created, err := cli.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, ipLimit, resetDays, "AdminBot by "+op.Name)
	if err != nil && px != "" {
		cliPx := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, px)
		if c2, err2 := cliPx.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, ipLimit, resetDays, "AdminBot by "+op.Name); err2 == nil {
			created, err = c2, nil
		}
	}
	if err != nil {
		if cost > 0 && op.ID > 0 {
			_, _ = b.store.AdjustAdminBalance(b.botID, op.ID, cost, "system", "برگشت وجه خطای 3X-UI")
		}
		b.render(token, uid, msgID, "✕ خطا در ساخت کاربر روی 3X-UI:\n<code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	subBase := strings.TrimRight(srv.SubBaseURL, "/")
	if subBase == "" {
		subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
	}
	subURL := subBase + "/" + created.SubID
	ordCode := randCode("ADM-")
	oid, _ := b.store.CreateOrder(&db.Order{
		BotID:            b.botID,
		OrderCode:        ordCode,
		UserID:           uid,
		ProductID:        0,
		ProductName:      fmt.Sprintf("ساخت ادمین (%dGB · %d روز)", gb, days),
		ProductKind:      "vpn_3xui",
		ServerID:         srv.ID,
		AmountIRR:        cost,
		AmountUSD:        "0",
		Status:           "active",
		ClientEmail:      created.Email,
		ClientUUID:       created.UUID,
		SubID:            created.SubID,
		SubURL:           subURL,
		DeliveredData:    "Subscription: " + subURL,
		ExpiresAt:        created.ExpiresAt,
		CreatedByAdminID: op.ID,
	})
	b.store.RecordAdminActivity(db.AdminActivity{
		BotID: b.botID, AdminID: op.ID, AdminTGID: uid, AdminName: op.Name,
		Action: "create_user", TargetEmail: created.Email, ServerID: srv.ID, ServerName: srv.Name,
		VolumeGB: gb, Days: days, CostIRR: cost, Note: fmt.Sprintf("ساخت %dGB · %d روز", gb, days),
	})
	b.store.AddAuditLog(b.botID, op.Name, "adminbot.create", fmt.Sprintf("%s on %s (%dGB/%dd, cost=%d)", created.Email, srv.Name, gb, days, cost), "telegram")

	t := &adminClientTarget{
		ServerID:   srv.ID,
		ServerName: srv.Name,
		OrderID:    oid,
		OrderCode:  ordCode,
		Email:      created.Email,
		UUID:       created.UUID,
		SubID:      created.SubID,
		SubURL:     subURL,
		Enable:     true,
		Total:      totalBytes,
		ExpiryMs:   created.ExpiresAt * 1000,
		IPLimit:    ipLimit,
		ResetDays:  resetDays,
		InboundIDs: inbIDs,
	}
	b.setAdminTarget(uid, t)
	b.renderAdminTargetCard(token, uid, msgID, t, op, st)
}

// showAdminOrdersList fetches ALL live clients directly from the admin's 3X-UI panel(s)
// (including clients created before MBot was installed!) so the admin has full panel visibility.
func (b *Bot) showAdminOrdersList(token string, u *db.User, msgID int64, page int, op *db.AdminBotOperator, st db.Settings) {
	uid := u.ID
	if page < 0 {
		page = 0
	}
	var list []*adminClientTarget
	if page > 0 {
		list = b.getAdminClientsCache(uid)
	}
	if len(list) == 0 {
		var srvs []db.Server3XUI
		if op != nil && op.AssignedServerID > 0 {
			if sv, err := b.store.GetServer(op.AssignedServerID, true); err == nil && sv != nil && sv.Enabled {
				srvs = append(srvs, *sv)
			}
		} else {
			allSrvs, _ := b.store.ListServers(b.botID, true)
			for _, sv := range allSrvs {
				if sv.Enabled {
					srvs = append(srvs, sv)
				}
			}
		}
		px := b.activeProxy(st)
		for _, sv := range srvs {
			cli := xui.NewClientWithMode(sv.PanelURL, sv.AuthMode, sv.Username, sv.Password, sv.APIToken, "")
			recs, err := cli.ListAllClientsLive()
			if err != nil && px != "" {
				cli = xui.NewClientWithMode(sv.PanelURL, sv.AuthMode, sv.Username, sv.Password, sv.APIToken, px)
				recs, err = cli.ListAllClientsLive()
			}
			if err != nil {
				continue
			}
			for _, r := range recs {
				subURL := ""
				if r.SubID != "" {
					sb := strings.TrimRight(sv.SubBaseURL, "/")
					if sb == "" {
						sb = strings.TrimRight(sv.PanelURL, "/") + "/sub"
					}
					subURL = sb + "/" + r.SubID
				}
				list = append(list, &adminClientTarget{
					ServerID:   sv.ID,
					ServerName: sv.Name,
					Email:      r.Email,
					UUID:       r.UUID,
					SubID:      r.SubID,
					SubURL:     subURL,
					Enable:     r.Enable,
					Up:         r.Up,
					Down:       r.Down,
					Total:      r.Total,
					ExpiryMs:   r.ExpiryTime,
					IPLimit:    r.IPLimit,
					ResetDays:  r.ResetDays,
					InboundIDs: r.InboundIDs,
					Comment:    r.Comment,
				})
			}
		}
		b.setAdminClientsCache(uid, list)
	}

	const perPage = 10
	start := page * perPage
	if start >= len(list) {
		start = 0
		page = 0
	}
	end := start + perPage
	if end > len(list) {
		end = len(list)
	}

	var kb [][]map[string]string
	for i := start; i < end; i++ {
		c := list[i]
		dot := "●"
		if !c.Enable {
			dot = "○"
		}
		used := fmtBytesGB(c.Up + c.Down)
		tot := "∞"
		if c.Total > 0 {
			tot = fmtBytesGB(c.Total)
		}
		lbl := fmt.Sprintf("%s %s · %s/%s (%s)", dot, c.Email, used, tot, c.ServerName)
		kb = append(kb, []map[string]string{btn(lbl, fmt.Sprintf("ab:live:%d", i))})
	}
	var nav []map[string]string
	if page > 0 {
		nav = append(nav, btn(b.tr(u, "‹ صفحه قبل", "‹ Prev"), fmt.Sprintf("ab:list:%d", page-1)))
	}
	if end < len(list) {
		nav = append(nav, btn(b.tr(u, "صفحه بعد ›", "Next ›"), fmt.Sprintf("ab:list:%d", page+1)))
	}
	if len(nav) > 0 {
		kb = append(kb, nav)
	}
	kb = append(kb, []map[string]string{
		btn(b.tr(u, "🔍 جستجو با اسم / لینک", "🔍 Search Client / Link"), "ab:search"),
		btn(b.tr(u, "‹ منوی ربات ادمین", "‹ Admin Menu"), "ab:home"),
	})
	title := fmt.Sprintf(
		b.tr(u, "<b>📋 همه کاربران زنده پنل 3X-UI (%d کاربر)</b>\nشامل کاربران ساخته‌شده از قبل در پنل — برای مشاهده QR و مدیریت روی هر کاربر بزنید:",
			"<b>📋 All Live 3X-UI Panel Clients (%d users)</b>\nIncludes pre-existing panel clients — tap any user to open QR & management:"),
		len(list),
	)
	b.render(token, uid, msgID, title, kb)
}

func (b *Bot) showAdminStatsReport(token string, uid, msgID int64, op *db.AdminBotOperator, st db.Settings) {
	b.sendChatAction(token, uid, "typing")
	var srvs []db.Server3XUI
	if op != nil && op.AssignedServerID > 0 {
		if sv, err := b.store.GetServer(op.AssignedServerID, true); err == nil && sv != nil {
			srvs = append(srvs, *sv)
		}
	} else {
		srvs, _ = b.store.ListServers(b.botID, true)
	}
	if len(srvs) == 0 {
		b.render(token, uid, msgID, "✕ هیچ سرور 3X-UI برای این ربات ثبت نشده است.", [][]map[string]string{
			{btn("↻ بروزرسانی", "ab:stats"), btn("‹ منوی ربات ادمین", "ab:home")},
		})
		return
	}

	type probeOut struct {
		srv db.Server3XUI
		rep xui.PanelHealthReport
	}
	results := make([]probeOut, len(srvs))
	px := b.activeProxy(st)
	var wg sync.WaitGroup
	for i := range srvs {
		results[i].srv = srvs[i]
		if !srvs[i].Enabled {
			continue
		}
		wg.Add(1)
		go func(idx int, sv db.Server3XUI) {
			defer wg.Done()
			cli := xui.NewClientWithMode(sv.PanelURL, sv.AuthMode, sv.Username, sv.Password, sv.APIToken, "")
			rep := cli.FetchLivePanelHealth()
			if !rep.Online && px != "" {
				cliPx := xui.NewClientWithMode(sv.PanelURL, sv.AuthMode, sv.Username, sv.Password, sv.APIToken, px)
				if repPx := cliPx.FetchLivePanelHealth(); repPx.Online {
					rep = repPx
				}
			}
			if rep.Online {
				_ = b.store.UpdateServerStatus(sv.ID, "online", "")
			} else {
				_ = b.store.UpdateServerStatus(sv.ID, "offline", rep.Error)
			}
			results[idx].rep = rep
		}(i, srvs[i])
	}
	wg.Wait()

	var lines []string
	totalPanels, onlinePanels := 0, 0
	totalNodes, onlineNodes := 0, 0

	for _, r := range results {
		s := r.srv
		if !s.Enabled {
			lines = append(lines, fmt.Sprintf("⏸ <b>%s</b> — خاموش", esc(s.Name)))
			continue
		}
		totalPanels++
		if r.rep.Online {
			onlinePanels++
			meta := fmt.Sprintf("<code>%dms</code>", r.rep.LatencyMs)
			if r.rep.CPUPercent > 0 || r.rep.MemPercent > 0 {
				meta += fmt.Sprintf(" · CPU <code>%.0f%%</code> · RAM <code>%.0f%%</code>", r.rep.CPUPercent, r.rep.MemPercent)
			}
			if r.rep.InboundsCount > 0 {
				meta += fmt.Sprintf(" · <code>%d</code> اینباند", r.rep.InboundsCount)
			}
			lines = append(lines, fmt.Sprintf("🟢 <b>%s</b> — آنلاین (%s)", esc(s.Name), meta))
			for _, nd := range r.rep.Nodes {
				if !nd.Enabled {
					lines = append(lines, fmt.Sprintf("   ⏸ %s — غیرفعال", esc(nd.Name)))
					continue
				}
				totalNodes++
				if nd.Online {
					onlineNodes++
					ndMeta := ""
					if nd.CPUPercent > 0 || nd.MemPercent > 0 {
						ndMeta = fmt.Sprintf(" (CPU <code>%.0f%%</code> · RAM <code>%.0f%%</code>)", nd.CPUPercent, nd.MemPercent)
					}
					lines = append(lines, fmt.Sprintf("   🟢 <b>%s</b> — آنلاین%s", esc(nd.Name), ndMeta))
				} else {
					lines = append(lines, fmt.Sprintf("   🔴 <b>%s</b> — آفلاین", esc(nd.Name)))
				}
			}
		} else {
			errMsg := truncateRunes(strings.TrimSpace(r.rep.Error), 60)
			if errMsg != "" {
				lines = append(lines, fmt.Sprintf("🔴 <b>%s</b> — آفلاین (<code>%s</code>)", esc(s.Name), esc(errMsg)))
			} else {
				lines = append(lines, fmt.Sprintf("🔴 <b>%s</b> — آفلاین", esc(s.Name)))
			}
		}
	}

	summary := fmt.Sprintf("▪ پنل‌های آنلاین: <b>%d/%d</b>", onlinePanels, totalPanels)
	if totalNodes > 0 {
		summary += fmt.Sprintf(" | نودهای آنلاین: <b>%d/%d</b>", onlineNodes, totalNodes)
	}
	lines = append([]string{summary, "────────────────────"}, lines...)

	b.render(token, uid, msgID, b.formatCard(st, "وضعیت زنده سرورها و نودهای پنل", lines), [][]map[string]string{
		{btn("↻ بررسی مجدد زنده", "ab:stats"), btn("‹ منوی ربات ادمین", "ab:home")},
	})
}

func (b *Bot) showAdminMyStats(token string, uid, msgID int64, op *db.AdminBotOperator, st db.Settings) {
	if op.ID <= 0 {
		b.showAdminStatsReport(token, uid, msgID, op, st)
		return
	}
	rep, err := b.store.GetAdminOperatorReport(b.botID, op.ID, 7)
	if err != nil {
		b.render(token, uid, msgID, "✕ خطا در دریافت گزارش.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}
	lines := []string{
		fmt.Sprintf("▪ ادمین: <b>%s</b>", esc(rep.Operator.Name)),
		fmt.Sprintf("▪ یوزرهای ساخته‌شده (۷ روز): <b>%d</b>", rep.UsersCreated),
		fmt.Sprintf("▪ تعداد تمدید / افزودن زمان: <b>%d</b> (%d روز)", rep.RenewalsCount, rep.TotalAddedDays),
		fmt.Sprintf("▪ کل حجم تخصیص‌یافته: <b>%d GB</b>", rep.TotalAssignedGB),
		fmt.Sprintf("▪ ریست حجم: <b>%d</b> | تعویض لینک: <b>%d</b> | حذف: <b>%d</b>", rep.ResetsCount, rep.RotatesCount, rep.DeletesCount),
		fmt.Sprintf("▪ سرویس‌های فعال شما: <b>%d</b>", rep.ActiveOrdersCnt),
	}
	if rep.Operator.BillingMode == "prepaid" {
		lines = append(lines, fmt.Sprintf("▪ کل هزینه ۷ روز اخیر: <b>%d تومان</b>", rep.TotalSpentIRR))
		lines = append(lines, fmt.Sprintf("▪ موجودی فعلی کیف پول: <b>%d تومان</b>", rep.Operator.BalanceIRR))
	}
	b.render(token, uid, msgID, b.formatCard(st, "گزارش عملکرد ۷ روز اخیر شما", lines), [][]map[string]string{
		{btn("↻ بروزرسانی", "ab:mystats"), btn("‹ منوی ربات ادمین", "ab:home")},
	})
}
