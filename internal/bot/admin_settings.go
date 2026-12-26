package bot

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/htzserv/MBot/internal/db"
)

func cycleStr(cur string, list []string) string {
	for i, v := range list {
		if strings.EqualFold(cur, v) {
			return list[(i+1)%len(list)]
		}
	}
	return list[0]
}

func boolBadge(v bool) string {
	if v {
		return "● فعال"
	}
	return "○ خاموش"
}

func isASCIIDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (b *Bot) saveBotSettingsAndRefresh(st db.Settings) error {
	prev := b.store.GetBotSettings(b.botID)
	if err := b.store.SaveBotSettings(b.botID, st); err != nil {
		return err
	}
	if prev.MenuMode != st.MenuMode {
		b.resetReplyKBCleared()
	}
	if prev.BotToken != st.BotToken || prev.BotEnabled != st.BotEnabled || prev.SocksProxy != st.SocksProxy || prev.UseProxyTelegram != st.UseProxyTelegram {
		b.Reload()
	}
	return nil
}

func (b *Bot) handleAdminSettingsCallback(token string, u *db.User, msgID int64, data string, op *db.AdminBotOperator, st db.Settings) {
	uid := u.ID
	b.setAdminWiz(uid, nil)
	if op == nil || !op.SuperAdmin {
		b.render(token, uid, msgID, "✕ تنظیمات سراسری ربات فقط برای مدیر کل (SuperAdmin) در دسترس است.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}

	switch {
	case data == "ab:set":
		b.showAdminSettingsHub(token, uid, msgID, st)

	// ── Buttons Manager (Admin & Client) ──
	case data == "ab:set:btns:admin":
		b.showAdminBtnsList(token, uid, msgID, "admin", st)
	case data == "ab:set:btns:client":
		b.showAdminBtnsList(token, uid, msgID, "client", st)
	case data == "ab:set:btnadd:admin":
		b.adminAddBotButton(token, uid, msgID, "admin", st)
	case data == "ab:set:btnadd:client":
		b.adminAddBotButton(token, uid, msgID, "client", st)
	case data == "ab:set:btnrst:admin":
		st.AdminBotButtons = db.DefaultAdminBotButtons()
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminBtnsList(token, uid, msgID, "admin", st)
	case data == "ab:set:btnrst:client":
		st.MenuButtons = nil
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminBtnsList(token, uid, msgID, "client", b.settings())

	case strings.HasPrefix(data, "ab:set:btnsel:"):
		parts := strings.Split(strings.TrimPrefix(data, "ab:set:btnsel:"), ":")
		if len(parts) == 2 {
			idx, _ := strconv.Atoi(parts[1])
			b.showAdminBtnDetail(token, uid, msgID, parts[0], idx, st)
		}

	case strings.HasPrefix(data, "ab:set:btnact:"):
		parts := strings.Split(strings.TrimPrefix(data, "ab:set:btnact:"), ":")
		if len(parts) == 3 {
			idx, _ := strconv.Atoi(parts[1])
			b.execAdminBtnAction(token, uid, msgID, parts[0], idx, parts[2], st)
		}

	// ── Appearance & Layout ──
	case data == "ab:set:appear":
		b.showAdminAppearMenu(token, uid, msgID, st)
	case data == "ab:set:ap:mode":
		st.MenuMode = cycleStr(st.MenuMode, []string{"reply", "inline", "hybrid"})
		_ = b.saveBotSettingsAndRefresh(st)
		if isInlineMenuMode(st) {
			b.ensureInlineNoReplyKB(token, uid, st, true)
		}
		b.showAdminAppearMenu(token, uid, msgID, st)
	case data == "ab:set:ap:hidekb":
		b.removeReplyKeyboard(token, uid, true)
		b.sendKB(token, uid, "✓ کیبورد پایین بسته شد.", [][]map[string]string{{btn("‹ ظاهر و چیدمان", "ab:set:appear")}})
	case data == "ab:set:ap:layout":
		st.MenuLayout = cycleStr(st.MenuLayout, []string{"hero3", "hero2", "grid2", "grid3"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminAppearMenu(token, uid, msgID, st)
	case data == "ab:set:ap:color":
		st.ColoredButtons = db.BoolPtr(!db.BoolVal(st.ColoredButtons, true))
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminAppearMenu(token, uid, msgID, st)
	case data == "ab:set:ap:frame":
		st.MsgFrameStyle = cycleStr(st.MsgFrameStyle, []string{"minimal", "double", "boxed", "blockquote", "expandable", "dotted"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminAppearMenu(token, uid, msgID, st)
	case data == "ab:set:ap:bullet":
		st.MsgBullet = cycleStr(st.MsgBullet, []string{"▪", "◈", "✦", "▸", "•", "🔹", "⚡️"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminAppearMenu(token, uid, msgID, st)
	case data == "ab:set:ap:hicon":
		st.MsgHeaderIcon = cycleStr(st.MsgHeaderIcon, []string{"◆", "🚀", "💎", "✨", "🛡️"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminAppearMenu(token, uid, msgID, st)
	case data == "ab:set:ap:typing":
		st.TypingAnim = db.BoolPtr(!db.BoolVal(st.TypingAnim, true))
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminAppearMenu(token, uid, msgID, st)

	// ── Behaviors & Modules ──
	case data == "ab:set:behav":
		b.showAdminBehavMenu(token, uid, msgID, st)
	case data == "ab:set:bh:maint":
		st.MaintenanceMode = !st.MaintenanceMode
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminBehavMenu(token, uid, msgID, st)
	case data == "ab:set:bh:fj":
		st.ForceJoinEnabled = !st.ForceJoinEnabled
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminBehavMenu(token, uid, msgID, st)
	case data == "ab:set:bh:trial":
		st.TrialEnabled = !st.TrialEnabled
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminBehavMenu(token, uid, msgID, st)
	case data == "ab:set:bh:ref":
		st.ReferralEnabled = !st.ReferralEnabled
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminBehavMenu(token, uid, msgID, st)
	case data == "ab:set:bh:wheel":
		st.WheelEnabled = !st.WheelEnabled
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminBehavMenu(token, uid, msgID, st)
	case data == "ab:set:bh:qa":
		st.QuickAppEnabled = db.BoolPtr(!db.BoolVal(st.QuickAppEnabled, true))
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminBehavMenu(token, uid, msgID, st)
	case data == "ab:set:bh:rules":
		st.RulesEnabled = !st.RulesEnabled
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminBehavMenu(token, uid, msgID, st)
	case data == "ab:set:bh:abauto":
		st.AdminBotAutoOpen = db.BoolPtr(!db.BoolVal(st.AdminBotAutoOpen, true))
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminBehavMenu(token, uid, msgID, st)
	case data == "ab:set:bh:lang":
		st.ShowLang = db.BoolPtr(!db.BoolVal(st.ShowLang, false))
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminBehavMenu(token, uid, msgID, st)

	// ── Config Creation (Admin & Client) ──
	case data == "ab:set:cfg:admin":
		b.showAdminCfgMenu(token, uid, msgID, "admin", st)
	case data == "ab:set:cfg:client":
		b.showAdminCfgMenu(token, uid, msgID, "client", st)
	case data == "ab:set:cg:admin:mode":
		st.AdminCreateMode = cycleStr(st.AdminCreateMode, []string{"ask_or_auto", "auto", "ask"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, msgID, "admin", st)
	case data == "ab:set:cg:admin:pat":
		st.AdminUsernamePattern = cycleStr(st.AdminUsernamePattern, []string{"prefix_rand", "prefix_seq", "admin_seq", "admin_rand", "prefix_uid_rand", "custom_tpl"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, msgID, "admin", st)
	case data == "ab:set:cg:admin:sep":
		st.AdminUsernameSep = cycleStr(st.AdminUsernameSep, []string{"_", "-", ""})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, msgID, "admin", st)
	case data == "ab:set:cg:admin:rtype":
		st.AdminUsernameRandType = cycleStr(st.AdminUsernameRandType, []string{"hex", "digits", "letters", "alnum"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, msgID, "admin", st)

	case data == "ab:set:cg:client:mode":
		st.ClientCreateMode = cycleStr(st.ClientCreateMode, []string{"auto", "ask_or_auto", "ask"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, msgID, "client", st)
	case data == "ab:set:cg:client:pat":
		st.UsernamePattern = cycleStr(st.UsernamePattern, []string{"prefix_uid_rand", "prefix_rand", "prefix_seq", "tg_user_seq", "custom_user", "custom_user_rand", "custom_tpl"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, msgID, "client", st)
	case data == "ab:set:cg:client:sep":
		st.UsernameSep = cycleStr(st.UsernameSep, []string{"_", "-", ""})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, msgID, "client", st)
	case data == "ab:set:cg:client:rtype":
		st.UsernameRandType = cycleStr(st.UsernameRandType, []string{"hex", "digits", "letters", "alnum"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, msgID, "client", st)
	case data == "ab:set:cg:client:deliv":
		st.ConfigDeliveryMode = cycleStr(st.ConfigDeliveryMode, []string{"sub_only", "configs_only", "both"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, msgID, "client", st)
	case data == "ab:set:cg:client:reset":
		st.TrafficResetPolicy = cycleStr(st.TrafficResetPolicy, []string{"never", "daily", "weekly", "monthly"})
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, msgID, "client", st)

	// ── Pricing ──
	case data == "ab:set:price":
		b.showAdminPriceMenu(token, uid, msgID, st)
	case data == "ab:set:pr:cgb":
		st.AllowCustomVolume = !st.AllowCustomVolume
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminPriceMenu(token, uid, msgID, st)
	case data == "ab:set:pr:cdays":
		st.AllowCustomDuration = !st.AllowCustomDuration
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminPriceMenu(token, uid, msgID, st)

	// ── Finance Admin & Card Top-Up Modes ──
	case data == "ab:set:finance":
		b.showAdminFinanceMenu(token, uid, msgID, st)
	case data == "ab:set:fin:auto":
		st.SMSAutoApprove = !st.SMSAutoApprove
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminFinanceMenu(token, uid, msgID, st)
	case data == "ab:set:fin:support":
		st.CardSupportApprove = db.BoolPtr(!db.BoolVal(st.CardSupportApprove, true))
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminFinanceMenu(token, uid, msgID, st)
	case strings.HasPrefix(data, "ab:set:fin:tog:"):
		tgID, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:set:fin:tog:"), 10, 64)
		b.toggleFinanceAdminID(&st, tgID)
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminFinanceMenu(token, uid, msgID, st)

	// ── Premium Custom Emoji ID Extractor ──
	case data == "ab:set:emoid":
		b.promptAdminSettingInput(token, uid, msgID, "emo_extract", "", 0)

	// ── Text Edit Prompts ──
	case strings.HasPrefix(data, "ab:set:edit:"):
		key := strings.TrimPrefix(data, "ab:set:edit:")
		b.promptAdminSettingInput(token, uid, msgID, key, "", 0)
	}
}

func (b *Bot) showAdminSettingsHub(token string, uid, msgID int64, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	lines := []string{
		fmt.Sprintf("▪ برند: <b>%s</b> | مدل منو: <code>%s</code>", esc(st.BrandName), esc(st.MenuMode)),
		fmt.Sprintf("▪ قاب پیام: <code>%s</code> | بولت: <code>%s</code> | رنگ دکمه‌ها: <b>%s</b>", esc(st.MsgFrameStyle), esc(st.MsgBullet), boolBadge(db.BoolVal(st.ColoredButtons, true))),
		fmt.Sprintf("▪ ساخت ادمین: <code>%s</code> (<code>%s</code>)", esc(st.AdminCreateMode), esc(st.AdminUsernamePattern)),
		fmt.Sprintf("▪ ساخت کلاینت: <code>%s</code> (<code>%s</code>)", esc(st.ClientCreateMode), esc(st.UsernamePattern)),
		fmt.Sprintf("▪ تعمیرات: <b>%s</b> | تست: <b>%s</b> | عضویت اجباری: <b>%s</b>", boolBadge(st.MaintenanceMode), boolBadge(st.TrialEnabled), boolBadge(st.ForceJoinEnabled)),
	}
	var kb [][]map[string]string
	isSup := parseAdmins(st.AdminIDs)[uid]
	if admOp, ok := b.resolveAdminOperator(uid, st); ok && admOp.SuperAdmin {
		isSup = true
	}
	if mu := b.resolveMiniAppURLForAdmin(st, uid, isSup); mu != "" {
		kb = append(kb, []map[string]string{wbtnS("📱 باز کردن مینی‌اپ کامل مدیریت", mu, "primary", colOn)})
	}
	kb = append(kb,
		[]map[string]string{
			btnS("🛡 دکمه‌های ربات ادمین", "ab:set:btns:admin", "primary", colOn),
			btnS("👤 دکمه‌های ربات کلاینت", "ab:set:btns:client", "success", colOn),
		},
		[]map[string]string{
			btn("🎨 ظاهر و قاب پیام‌ها", "ab:set:appear"),
			btn("⚡ عملکردها و متن‌ها", "ab:set:behav"),
		},
		[]map[string]string{
			btn("🔧 ساخت کانفیگ ادمین", "ab:set:cfg:admin"),
			btn("🔧 ساخت کانفیگ کلاینت", "ab:set:cfg:client"),
		},
		[]map[string]string{
			btnS("💰 ادمین بخش مالی و کارت‌به‌کارت", "ab:set:finance", "success", colOn),
		},
		[]map[string]string{
			btnS("📚 مدیریت آموزش‌ها", "ab:tut", "primary", colOn),
			btnS("🗂 گروه چندبخشی (پشتیبانی/رسید/بکاپ)", "ab:grp", "primary", colOn),
		},
		[]map[string]string{
			btn("💰 قیمت‌گذاری سرویس دلخواه", "ab:set:price"),
			btn("💎 استخراج ID ایموجی پریمیوم", "ab:set:emoid"),
		},
		[]map[string]string{
			btn("‹ منوی ربات ادمین", "ab:home"),
		},
	)
	b.render(token, uid, msgID, b.formatCard(st, "تنظیمات کامل ربات ادمین و کلاینت", lines), kb)
}

func (b *Bot) getBtnsByScope(scope string, st db.Settings) []db.MenuButton {
	if scope == "admin" {
		if len(st.AdminBotButtons) == 0 {
			return db.DefaultAdminBotButtons()
		}
		out := make([]db.MenuButton, len(st.AdminBotButtons))
		copy(out, st.AdminBotButtons)
		return out
	}
	out := make([]db.MenuButton, len(st.MenuButtons))
	copy(out, st.MenuButtons)
	return out
}

func (b *Bot) saveBtnsByScope(scope string, btns []db.MenuButton, st db.Settings) db.Settings {
	if scope == "admin" {
		st.AdminBotButtons = btns
	} else {
		st.MenuButtons = btns
	}
	_ = b.saveBotSettingsAndRefresh(st)
	return st
}

func (b *Bot) showAdminBtnsList(token string, uid, msgID int64, scope string, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	btns := b.getBtnsByScope(scope, st)
	title := "دکمه‌های ربات ادمین"
	if scope == "client" {
		title = "دکمه‌های ربات کلاینت"
	}
	var kb [][]map[string]string
	for i, mb := range btns {
		ic := "●"
		if !mb.Enabled {
			ic = "○"
		}
		fw := ""
		if mb.FullWidth {
			fw = " [تمام‌عرض]"
		}
		lbl := fmt.Sprintf("%s %d. %s %s%s", ic, i+1, strings.TrimSpace(mb.Icon), strings.TrimSpace(mb.Label), fw)
		kb = append(kb, []map[string]string{btn(lbl, fmt.Sprintf("ab:set:btnsel:%s:%d", scope, i))})
	}
	kb = append(kb,
		[]map[string]string{
			btnS("➕ افزودن دکمه جدید", "ab:set:btnadd:"+scope, "success", colOn),
			btn("↺ پیش‌فرض", "ab:set:btnrst:"+scope),
		},
		[]map[string]string{btn("💎 استخراج ID ایموجی پریمیوم", "ab:set:emoid")},
		[]map[string]string{btn("‹ تنظیمات ربات‌ها", "ab:set"), btn("‹ منوی اصلی ادمین", "ab:home")},
	)
	b.render(token, uid, msgID, b.formatCard(st, title, []string{
		fmt.Sprintf("▪ تعداد کل دکمه‌ها: <b>%d</b>", len(btns)),
		"▪ روی هر دکمه بزنید تا عنوان، آیکون، رنگ، ترتیب یا وضعیت آن را تغییر دهید:",
	}), kb)
}

func (b *Bot) showAdminBtnDetail(token string, uid, msgID int64, scope string, idx int, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	btns := b.getBtnsByScope(scope, st)
	if idx < 0 || idx >= len(btns) {
		b.showAdminBtnsList(token, uid, msgID, scope, st)
		return
	}
	mb := btns[idx]
	colName := mb.Color
	if colName == "" {
		colName = "عادی"
	}
	cemoDisp := strings.TrimSpace(mb.CustomEmojiID)
	if cemoDisp == "" {
		cemoDisp = "تنظیم نشده"
	}
	lines := []string{
		fmt.Sprintf("▪ عنوان: <b>%s</b>", esc(mb.Label)),
		fmt.Sprintf("▪ آیکون: <code>%s</code> | عملگر: <code>%s</code>", esc(mb.Icon), esc(mb.Action)),
		fmt.Sprintf("▪ ایموجی پریمیوم (ID): <code>%s</code>", esc(cemoDisp)),
		fmt.Sprintf("▪ رنگ: <code>%s</code> | تمام‌عرض: <b>%s</b>", esc(colName), boolBadge(mb.FullWidth)),
		fmt.Sprintf("▪ وضعیت: <b>%s</b>", boolBadge(mb.Enabled)),
	}
	p := fmt.Sprintf("ab:set:btnact:%s:%d:", scope, idx)
	kb := [][]map[string]string{
		{btn("✏️ تغییر عنوان", p+"label"), btn("✨ تغییر آیکون", p+"icon")},
		{btnS("💎 ایموجی پریمیوم", p+"cemo", "primary", colOn), btn("🎨 رنگ ("+colName+")", p+"color")},
		{btn("⚡ تغییر عملگر", p+"action"), btn(boolBadge(mb.Enabled), p+"toggle")},
		{btn("↔ تمام‌عرض: "+boolBadge(mb.FullWidth), p+"fw")},
		{btn("⬆ جابه‌جایی بالا", p+"up"), btn("⬇ جابه‌جایی پایین", p+"down")},
		{btnS("🗑 حذف دکمه", p+"del", "danger", colOn), btn("‹ لیست دکمه‌ها", "ab:set:btns:"+scope)},
	}
	b.render(token, uid, msgID, b.formatCard(st, fmt.Sprintf("ویرایش دکمه #%d", idx+1), lines), kb)
}

func (b *Bot) adminAddBotButton(token string, uid, msgID int64, scope string, st db.Settings) {
	btns := b.getBtnsByScope(scope, st)
	btns = append(btns, db.MenuButton{
		ID:       fmt.Sprintf("%s_%d", scope, len(btns)+1),
		Label:    "دکمه جدید",
		Icon:     "✨",
		ShowIcon: true,
		Color:    "primary",
		Action:   "custom_text",
		Payload:  "متن پاسخ این دکمه را از تنظیمات تغییر دهید.",
		Enabled:  true,
	})
	st = b.saveBtnsByScope(scope, btns, st)
	b.showAdminBtnDetail(token, uid, msgID, scope, len(btns)-1, st)
}

func (b *Bot) execAdminBtnAction(token string, uid, msgID int64, scope string, idx int, act string, st db.Settings) {
	btns := b.getBtnsByScope(scope, st)
	if idx < 0 || idx >= len(btns) {
		b.showAdminBtnsList(token, uid, msgID, scope, st)
		return
	}
	switch act {
	case "toggle":
		btns[idx].Enabled = !btns[idx].Enabled
		st = b.saveBtnsByScope(scope, btns, st)
		b.showAdminBtnDetail(token, uid, msgID, scope, idx, st)
	case "fw":
		btns[idx].FullWidth = !btns[idx].FullWidth
		st = b.saveBtnsByScope(scope, btns, st)
		b.showAdminBtnDetail(token, uid, msgID, scope, idx, st)
	case "color":
		cols := []string{"", "primary", "success", "danger"}
		if scope == "client" {
			cols = []string{"", "primary", "success", "danger", "purple", "amber", "cyan"}
		}
		btns[idx].Color = cycleStr(btns[idx].Color, cols)
		st = b.saveBtnsByScope(scope, btns, st)
		b.showAdminBtnDetail(token, uid, msgID, scope, idx, st)
	case "action":
		acts := []string{"ab_miniapp", "ab_search", "ab_create", "ab_clone", "ab_list", "ab_tutorials", "ab_credit", "ab_payments", "ab_mystats", "ab_stats", "ab_settings", "ab_backup", "ab_lang", "hide_kb", "custom_text", "custom_url"}
		if scope == "client" {
			acts = []string{"shop", "lookup", "orders", "wallet", "profile", "topup_card", "custom_plan", "trial", "quick_app", "help", "invite", "referral", "wheel", "status", "agent", "gift_redeem", "coupons", "welcome", "rules", "support", "lang", "hide_kb", "custom_text", "custom_url"}
		}
		btns[idx].Action = cycleStr(btns[idx].Action, acts)
		st = b.saveBtnsByScope(scope, btns, st)
		b.showAdminBtnDetail(token, uid, msgID, scope, idx, st)
	case "up":
		if idx > 0 {
			btns[idx], btns[idx-1] = btns[idx-1], btns[idx]
			idx--
			st = b.saveBtnsByScope(scope, btns, st)
		}
		b.showAdminBtnDetail(token, uid, msgID, scope, idx, st)
	case "down":
		if idx+1 < len(btns) {
			btns[idx], btns[idx+1] = btns[idx+1], btns[idx]
			idx++
			st = b.saveBtnsByScope(scope, btns, st)
		}
		b.showAdminBtnDetail(token, uid, msgID, scope, idx, st)
	case "del":
		if len(btns) > 1 {
			btns = append(btns[:idx], btns[idx+1:]...)
			st = b.saveBtnsByScope(scope, btns, st)
		}
		b.showAdminBtnsList(token, uid, msgID, scope, st)
	case "label":
		b.promptAdminSettingInput(token, uid, msgID, "btn_label", scope, idx)
	case "icon":
		b.promptAdminSettingInput(token, uid, msgID, "btn_icon", scope, idx)
	case "cemo":
		b.promptAdminSettingInput(token, uid, msgID, "btn_cemo", scope, idx)
	}
}

func (b *Bot) showAdminAppearMenu(token string, uid, msgID int64, st db.Settings) {
	lines := []string{
		fmt.Sprintf("▪ برند: <b>%s</b> | پشتیبانی: <code>%s</code>", esc(st.BrandName), esc(st.SupportUser)),
		fmt.Sprintf("▪ مدل کیبورد کلاینت: <code>%s</code> | چیدمان: <code>%s</code>", esc(st.MenuMode), esc(st.MenuLayout)),
		fmt.Sprintf("▪ رنگ‌بندی دکمه‌ها: <b>%s</b> | انیمیشن تایپ: <b>%s</b>", boolBadge(db.BoolVal(st.ColoredButtons, true)), boolBadge(db.BoolVal(st.TypingAnim, true))),
		fmt.Sprintf("▪ قاب پیام: <code>%s</code> | بولت: <code>%s</code> | هدر: <code>%s</code>", esc(st.MsgFrameStyle), esc(st.MsgBullet), esc(st.MsgHeaderIcon)),
	}
	kb := [][]map[string]string{
		{btn("⌨ مدل منو: "+st.MenuMode, "ab:set:ap:mode"), btn("▦ چیدمان: "+st.MenuLayout, "ab:set:ap:layout")},
		{btn("🎨 رنگ دکمه‌ها: "+boolBadge(db.BoolVal(st.ColoredButtons, true)), "ab:set:ap:color"), btn("💬 تایپینگ: "+boolBadge(db.BoolVal(st.TypingAnim, true)), "ab:set:ap:typing")},
		{btn("🖼 قاب پیام: "+st.MsgFrameStyle, "ab:set:ap:frame"), btn("▪ بولت: "+st.MsgBullet, "ab:set:ap:bullet")},
		{btn("✦ آیکون هدر: "+st.MsgHeaderIcon, "ab:set:ap:hicon"), btn("✏️ نام برند", "ab:set:edit:brand")},
		{btn("💎 ایموجی پریمیوم هدر", "ab:set:edit:hicon_cemo"), btn("💎 ایموجی پریمیوم بولت", "ab:set:edit:bullet_cemo")},
		{btn("✏️ آیدی پشتیبانی", "ab:set:edit:support"), btn("✏️ Placeholder تایپ", "ab:set:edit:placeholder")},
		{btn("⌨️ بستن کیبورد پایین", "ab:set:ap:hidekb")},
		{btn("‹ تنظیمات ربات‌ها", "ab:set")},
	}
	b.render(token, uid, msgID, b.formatCard(st, "ظاهر، رنگ‌بندی و قاب پیام‌های ربات", lines), kb)
}

func (b *Bot) showAdminBehavMenu(token string, uid, msgID int64, st db.Settings) {
	lines := []string{
		fmt.Sprintf("▪ حالت تعمیرات: <b>%s</b> | خودکار ادمین: <b>%s</b>", boolBadge(st.MaintenanceMode), boolBadge(db.BoolVal(st.AdminBotAutoOpen, true))),
		fmt.Sprintf("▪ عضویت اجباری: <b>%s</b> (<code>%s</code>)", boolBadge(st.ForceJoinEnabled), esc(st.ForceJoinChannel)),
		fmt.Sprintf("▪ اکانت تست: <b>%s</b> | رفرال: <b>%s</b> | گردونه: <b>%s</b>", boolBadge(st.TrialEnabled), boolBadge(st.ReferralEnabled), boolBadge(st.WheelEnabled)),
		fmt.Sprintf("▪ افزودن سریع به اپ: <b>%s</b> | قوانین اجباری: <b>%s</b> | دکمه زبان: <b>%s</b>", boolBadge(db.BoolVal(st.QuickAppEnabled, true)), boolBadge(st.RulesEnabled), boolBadge(db.BoolVal(st.ShowLang, false))),
	}
	kb := [][]map[string]string{
		{btn("🛠 تعمیرات: "+boolBadge(st.MaintenanceMode), "ab:set:bh:maint"), btn("⚡ خودکار ادمین: "+boolBadge(db.BoolVal(st.AdminBotAutoOpen, true)), "ab:set:bh:abauto")},
		{btn("📢 عضویت اجباری: "+boolBadge(st.ForceJoinEnabled), "ab:set:bh:fj"), btn("⚡ اکانت تست: "+boolBadge(st.TrialEnabled), "ab:set:bh:trial")},
		{btn("👥 رفرال: "+boolBadge(st.ReferralEnabled), "ab:set:bh:ref"), btn("🎡 گردونه: "+boolBadge(st.WheelEnabled), "ab:set:bh:wheel")},
		{btn("📲 افزودن به اپ: "+boolBadge(db.BoolVal(st.QuickAppEnabled, true)), "ab:set:bh:qa"), btn("📜 قوانین: "+boolBadge(st.RulesEnabled), "ab:set:bh:rules")},
		{btn("🌐 دکمه تغییر زبان: "+boolBadge(db.BoolVal(st.ShowLang, false)), "ab:set:bh:lang")},
		{btn("✏️ خوش‌آمد کلاینت", "ab:set:edit:welcome"), btn("✏️ خوش‌آمد ادمین", "ab:set:edit:ab_welcome")},
		{btn("📉 متن اطلاعات کاربر", "ab:set:edit:profile_text"), btn("✏️ کانال عضویت اجباری", "ab:set:edit:fj_chan")},
		{btn("✏️ آدرس مینی‌اپ HTTPS", "ab:set:edit:miniapp_url"), btn("✏️ متن راهنما", "ab:set:edit:help")},
		{btn("✏️ متن قوانین", "ab:set:edit:rules_txt"), btn("‹ تنظیمات ربات‌ها", "ab:set")},
	}
	b.render(token, uid, msgID, b.formatCard(st, "عملکردها، ماژول‌ها و متن‌های ربات", lines), kb)
}

func (b *Bot) showAdminCfgMenu(token string, uid, msgID int64, scope string, st db.Settings) {
	if scope == "admin" {
		sepDisp := st.AdminUsernameSep
		if sepDisp == "" {
			sepDisp = "بدون"
		}
		lines := []string{
			fmt.Sprintf("▪ حالت ساخت: <code>%s</code>", esc(st.AdminCreateMode)),
			fmt.Sprintf("▪ الگو: <code>%s</code> | جداکننده: <code>%s</code>", esc(st.AdminUsernamePattern), esc(sepDisp)),
			fmt.Sprintf("▪ پیشوند: <code>%s</code> | پسوند: <code>%s</code> | رندوم: <code>%s (%d)</code>", esc(st.AdminUsernamePrefix), esc(st.AdminUsernameSuffix), esc(st.AdminUsernameRandType), st.AdminUsernameRandLen),
			fmt.Sprintf("▪ قالب دلخواه: <code>%s</code>", esc(st.AdminUsernameTemplate)),
		}
		kb := [][]map[string]string{
			{btn("حالت ساخت: "+st.AdminCreateMode, "ab:set:cg:admin:mode")},
			{btn("الگو: "+st.AdminUsernamePattern, "ab:set:cg:admin:pat")},
			{btn("جداکننده: "+sepDisp, "ab:set:cg:admin:sep"), btn("رندوم: "+st.AdminUsernameRandType, "ab:set:cg:admin:rtype")},
			{btn("✏️ پیشوند ادمین", "ab:set:edit:ab_pfx"), btn("✏️ پسوند ادمین", "ab:set:edit:ab_sfx")},
			{btn("✏️ قالب سفارشی ادمین", "ab:set:edit:ab_tpl")},
			{btn("‹ تنظیمات ربات‌ها", "ab:set")},
		}
		b.render(token, uid, msgID, b.formatCard(st, "روش ساخت کانفیگ ربات ادمین", lines), kb)
		return
	}

	sepDisp := st.UsernameSep
	if sepDisp == "" {
		sepDisp = "بدون"
	}
	lines := []string{
		fmt.Sprintf("▪ حالت ساخت: <code>%s</code>", esc(st.ClientCreateMode)),
		fmt.Sprintf("▪ الگو: <code>%s</code> | جداکننده: <code>%s</code>", esc(st.UsernamePattern), esc(sepDisp)),
		fmt.Sprintf("▪ پیشوند: <code>%s</code> | پسوند: <code>%s</code> | رندوم: <code>%s (%d)</code>", esc(st.UsernamePrefix), esc(st.UsernameSuffix), esc(st.UsernameRandType), st.UsernameRandLen),
		fmt.Sprintf("▪ تحویل کانفیگ: <code>%s</code> | ریست دوره‌ای: <code>%s</code>", esc(st.ConfigDeliveryMode), esc(st.TrafficResetPolicy)),
	}
	kb := [][]map[string]string{
		{btn("حالت ساخت: "+st.ClientCreateMode, "ab:set:cg:client:mode")},
		{btn("الگو: "+st.UsernamePattern, "ab:set:cg:client:pat")},
		{btn("جداکننده: "+sepDisp, "ab:set:cg:client:sep"), btn("رندوم: "+st.UsernameRandType, "ab:set:cg:client:rtype")},
		{btn("تحویل: "+st.ConfigDeliveryMode, "ab:set:cg:client:deliv"), btn("ریست: "+st.TrafficResetPolicy, "ab:set:cg:client:reset")},
		{btn("✏️ پیشوند کلاینت", "ab:set:edit:cl_pfx"), btn("✏️ پسوند کلاینت", "ab:set:edit:cl_sfx")},
		{btn("✏️ قالب سفارشی کلاینت", "ab:set:edit:cl_tpl")},
		{btn("‹ تنظیمات ربات‌ها", "ab:set")},
	}
	b.render(token, uid, msgID, b.formatCard(st, "روش ساخت کانفیگ ربات کلاینت", lines), kb)
}

func (b *Bot) showAdminPriceMenu(token string, uid, msgID int64, st db.Settings) {
	lines := []string{
		fmt.Sprintf("▪ حجم دلخواه کلاینت: <b>%s</b> | مدت دلخواه: <b>%s</b>", boolBadge(st.AllowCustomVolume), boolBadge(st.AllowCustomDuration)),
		fmt.Sprintf("▪ قیمت هر گیگابایت: <b>%d تومان</b>", st.PricePerGBIRR),
		fmt.Sprintf("▪ قیمت هر روز: <b>%d تومان</b>", st.PricePerDayIRR),
	}
	kb := [][]map[string]string{
		{btn("حجم دلخواه: "+boolBadge(st.AllowCustomVolume), "ab:set:pr:cgb"), btn("مدت دلخواه: "+boolBadge(st.AllowCustomDuration), "ab:set:pr:cdays")},
		{btn("✏️ قیمت هر GB (تومان)", "ab:set:edit:p_gb"), btn("✏️ قیمت هر روز (تومان)", "ab:set:edit:p_day")},
		{btn("‹ تنظیمات ربات‌ها", "ab:set")},
	}
	b.render(token, uid, msgID, b.formatCard(st, "قیمت‌گذاری سرویس دلخواه", lines), kb)
}

func (b *Bot) promptAdminSettingInput(token string, uid, msgID int64, key, scope string, idx int) {
	prompts := map[string]string{
		"btn_label":   "عنوان جدید دکمه را ارسال کنید:",
		"btn_icon":    "آیکون (ایموجی ساده یا پریمیوم) جدید دکمه را ارسال کنید (یا <code>-</code> برای حذف آیکون).\n<i>اگر ایموجی پریمیوم بفرستید، شناسه‌اش به‌صورت خودکار استخراج و ذخیره می‌شود.</i>",
		"btn_cemo":    "یک <b>ایموجی پریمیوم تلگرام</b> مستقیماً در چت بفرستید تا <code>custom_emoji_id</code> آن خودکار استخراج و روی دکمه ذخیره شود.\nهمچنین می‌توانید شناسه عددی را ارسال کنید یا <code>-</code> بفرستید تا حذف شود.\n<i>نکته تلگرام: برای نمایش ایموجی پریمیوم روی دکمه‌های ربات، اکانت سازنده ربات باید Telegram Premium داشته باشد (یا ربات یوزرنیم کلکسیونی Fragment داشته باشد).</i>",
		"emo_extract": "یک یا چند <b>ایموجی پریمیوم تلگرام</b> را در چت ارسال کنید تا شناسه عددی (<code>custom_emoji_id</code>) هر کدام برای استفاده در پنل وب یا مینی‌اپ نمایش داده شود.\n<i>برای خروج، روی دکمه بازگشت زیر بزنید.</i>",
		"hicon_cemo":  "یک <b>ایموجی پریمیوم تلگرام</b> برای <b>آیکون تیتر کارت‌ها</b> مستقیماً بفرستید (یا شناسه عددی ارسال کنید، یا <code>-</code> برای حذف):",
		"bullet_cemo": "یک <b>ایموجی پریمیوم تلگرام</b> برای <b>بولت سطرها</b> مستقیماً بفرستید (یا شناسه عددی ارسال کنید، یا <code>-</code> برای حذف):",
		"brand":       "نام برند جدید را ارسال کنید:",
		"support":     "آیدی پشتیبانی (مثلاً <code>@support</code>) را ارسال کنید:",
		"placeholder": "متن کادر تایپ پایین تلگرام (Placeholder) را ارسال کنید:",
		"welcome":      "متن خوش‌آمدگویی ربات کلاینت را ارسال کنید (متغیرها: <code>{brand}</code> <code>{name}</code> <code>{balance}</code> <code>{referrals}</code> <code>{active_services}</code>).\n<i>ایموجی‌های عادی و پریمیوم تلگرام پشتیبانی می‌شوند.</i>",
		"profile_text": "متن دکمه <b>«اطلاعات کاربر»</b> را ارسال کنید (یا <code>-</code> برای بازگشت به متن پیش‌فرض).\nمتغیرها: <code>{id}</code> <code>{name}</code> <code>{username}</code> <code>{balance}</code> <code>{referrals}</code> <code>{active_services}</code> <code>{orders}</code> <code>{brand}</code>\n<i>می‌توانید از هر ایموجی عادی یا ایموجی پریمیوم تلگرام و تگ HTML استفاده کنید!</i>",
		"ab_welcome":  "متن خوش‌آمدگویی ربات ادمین را ارسال کنید (متغیرها: <code>{brand}</code> <code>{name}</code>):",
		"fj_chan":     "یوزرنیم یا آیدی عددی کانال عضویت اجباری (مثلاً <code>@mychannel</code>) را ارسال کنید:",
		"miniapp_url": "آدرس HTTPS مینی‌اپ (مثلاً <code>https://panel.domain.com:2083/miniapp</code>) را ارسال کنید:",
		"help":        "متن راهنمای اتصال را ارسال کنید:",
		"rules_txt":   "متن قوانین ربات را ارسال کنید:",
		"ab_pfx":      "پیشوند جدید ساخت یوزر ادمین (انگلیسی، مثلاً <code>adm</code>) را ارسال کنید:",
		"ab_sfx":      "پسوند جدید ساخت یوزر ادمین (یا <code>-</code> برای بدون پسوند) را ارسال کنید:",
		"ab_tpl":      "قالب سفارشی ادمین (مثلاً <code>{prefix}_{admin}_{rand}</code>) را ارسال کنید:",
		"cl_pfx":      "پیشوند جدید ساخت یوزر کلاینت (انگلیسی، مثلاً <code>mb</code>) را ارسال کنید:",
		"cl_sfx":      "پسوند جدید ساخت یوزر کلاینت (یا <code>-</code> برای بدون پسوند) را ارسال کنید:",
		"cl_tpl":      "قالب سفارشی کلاینت (مثلاً <code>{prefix}_{user}_{rand}</code>) را ارسال کنید:",
		"p_gb":        "قیمت هر گیگابایت را به <b>تومان</b> (فقط عدد) ارسال کنید:",
		"p_day":       "قیمت هر روز را به <b>تومان</b> (فقط عدد) ارسال کنید:",
	}
	msg := prompts[key]
	if msg == "" {
		msg = "مقدار جدید را ارسال کنید:"
	}
	b.setAdminWiz(uid, &adminWizard{Step: "adm_set_val", SetScope: scope, SetKey: key, SetIdx: idx, MenuMsgID: msgID})
	b.render(token, uid, msgID, "<b>✏️ ویرایش تنظیم</b>\n────────────────────\n"+msg, [][]map[string]string{{btn("× انصراف", "ab:set")}})
}

func (b *Bot) handleAdminSettingsWizardInput(token string, u *db.User, w *adminWizard, text string, customEmoIDs []string, op *db.AdminBotOperator, st db.Settings) {
	uid := u.ID
	val := strings.TrimSpace(text)
	b.setAdminWiz(uid, nil)
	if op == nil || !op.SuperAdmin {
		b.render(token, uid, w.MenuMsgID, "✕ دسترسی تغییر تنظیمات سراسری فقط برای مدیر کل فعال است.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return
	}

	switch w.SetKey {
	case "btn_label":
		btns := b.getBtnsByScope(w.SetScope, st)
		if w.SetIdx >= 0 && w.SetIdx < len(btns) && val != "" {
			btns[w.SetIdx].Label = val
			st = b.saveBtnsByScope(w.SetScope, btns, st)
		}
		b.showAdminBtnDetail(token, uid, w.MenuMsgID, w.SetScope, w.SetIdx, st)
	case "btn_icon":
		btns := b.getBtnsByScope(w.SetScope, st)
		if w.SetIdx >= 0 && w.SetIdx < len(btns) {
			if val == "-" {
				btns[w.SetIdx].Icon = ""
				btns[w.SetIdx].CustomEmojiID = ""
				btns[w.SetIdx].ShowIcon = false
			} else {
				btns[w.SetIdx].Icon = val
				btns[w.SetIdx].ShowIcon = val != ""
				if len(customEmoIDs) > 0 {
					btns[w.SetIdx].CustomEmojiID = customEmoIDs[0]
				} else {
					btns[w.SetIdx].CustomEmojiID = ""
				}
			}
			st = b.saveBtnsByScope(w.SetScope, btns, st)
		}
		b.showAdminBtnDetail(token, uid, w.MenuMsgID, w.SetScope, w.SetIdx, st)
	case "btn_cemo":
		btns := b.getBtnsByScope(w.SetScope, st)
		if w.SetIdx >= 0 && w.SetIdx < len(btns) {
			cleanNum := normalizeDigits(val)
			switch {
			case val == "-":
				btns[w.SetIdx].CustomEmojiID = ""
				st = b.saveBtnsByScope(w.SetScope, btns, st)
				b.showAdminBtnDetail(token, uid, w.MenuMsgID, w.SetScope, w.SetIdx, st)
				return
			case len(customEmoIDs) > 0:
				btns[w.SetIdx].CustomEmojiID = customEmoIDs[0]
				st = b.saveBtnsByScope(w.SetScope, btns, st)
				b.showAdminBtnDetail(token, uid, w.MenuMsgID, w.SetScope, w.SetIdx, st)
				return
			case isASCIIDigits(cleanNum) && len(cleanNum) >= 8:
				btns[w.SetIdx].CustomEmojiID = cleanNum
				st = b.saveBtnsByScope(w.SetScope, btns, st)
				b.showAdminBtnDetail(token, uid, w.MenuMsgID, w.SetScope, w.SetIdx, st)
				return
			default:
				b.setAdminWiz(uid, w)
				b.render(token, uid, w.MenuMsgID,
					"✕ ایموجی پریمیوم یا شناسه عددی معتبر دریافت نشد.\nلطفاً یک <b>ایموجی پریمیوم تلگرام</b> مستقیماً بفرستید، شناسه عددی (حداقل ۸ رقم) ارسال کنید یا <code>-</code> بزنید:",
					[][]map[string]string{{btn("× انصراف", fmt.Sprintf("ab:set:btnsel:%s:%d", w.SetScope, w.SetIdx))}})
				return
			}
		}
		b.showAdminBtnsList(token, uid, w.MenuMsgID, w.SetScope, st)
	case "emo_extract":
		// Keep wizard open so admin can extract multiple Premium emoji IDs in a row
		b.setAdminWiz(uid, w)
		if len(customEmoIDs) == 0 {
			b.render(token, uid, 0,
				"✕ ایموجی پریمیوم (<code>custom_emoji</code>) در پیام شما پیدا نشد.\n<i>ایموجی‌های استاندارد شناسه عددی ندارند؛ فقط ایموجی‌های Telegram Premium دارای ID هستند.</i>",
				[][]map[string]string{{btn("‹ بازگشت به تنظیمات", "ab:set")}})
			return
		}
		lines := []string{fmt.Sprintf("✓ تعداد <b>%d</b> شناسه ایموجی پریمیوم استخراج شد (برای کپی لمس کنید):", len(customEmoIDs))}
		for i, id := range customEmoIDs {
			lines = append(lines, fmt.Sprintf("%d. <code>%s</code>", i+1, id))
		}
		lines = append(lines, "<i>می‌توانید ایموجی بعدی را بفرستید یا بازگردید.</i>")
		b.render(token, uid, 0, b.formatCard(st, "شناسه ایموجی پریمیوم", lines),
			[][]map[string]string{{btn("‹ بازگشت به تنظیمات", "ab:set")}})
	case "hicon_cemo", "bullet_cemo":
		cleanNum := normalizeDigits(val)
		newID := ""
		switch {
		case val == "-":
			newID = ""
		case len(customEmoIDs) > 0:
			newID = customEmoIDs[0]
		case isASCIIDigits(cleanNum) && len(cleanNum) >= 8:
			newID = cleanNum
		default:
			b.setAdminWiz(uid, w)
			b.render(token, uid, w.MenuMsgID,
				"✕ ایموجی پریمیوم یا شناسه عددی معتبر دریافت نشد. یک ایموجی پریمیوم تلگرام بفرستید یا <code>-</code> برای حذف:",
				[][]map[string]string{{btn("× انصراف", "ab:set:appear")}})
			return
		}
		if w.SetKey == "hicon_cemo" {
			st.MsgHeaderCustomEmojiID = newID
		} else {
			st.MsgBulletCustomEmojiID = newID
		}
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminAppearMenu(token, uid, w.MenuMsgID, st)
	case "brand":
		if val != "" {
			st.BrandName = val
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminAppearMenu(token, uid, w.MenuMsgID, st)
	case "support":
		st.SupportUser = val
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminAppearMenu(token, uid, w.MenuMsgID, st)
	case "placeholder":
		if val == "-" {
			val = ""
		}
		st.InputPlaceholder = val
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminAppearMenu(token, uid, w.MenuMsgID, st)
	case "welcome":
		if val != "" {
			st.WelcomeText = val
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminBehavMenu(token, uid, w.MenuMsgID, st)
	case "profile_text":
		if val == "-" {
			st.ProfileText = ""
			_ = b.saveBotSettingsAndRefresh(st)
		} else if val != "" {
			st.ProfileText = val
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminBehavMenu(token, uid, w.MenuMsgID, st)
	case "ab_welcome":
		if val != "" {
			st.AdminBotWelcome = val
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminBehavMenu(token, uid, w.MenuMsgID, st)
	case "fj_chan":
		if val == "-" {
			st.ForceJoinChannel = ""
			_ = b.saveBotSettingsAndRefresh(st)
		} else if val != "" {
			st.ForceJoinChannel = val
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminBehavMenu(token, uid, w.MenuMsgID, st)
	case "miniapp_url":
		if val == "-" {
			st.MiniAppURL = ""
			_ = b.saveBotSettingsAndRefresh(st)
		} else if strings.HasPrefix(strings.ToLower(val), "https://") {
			st.MiniAppURL = val
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminBehavMenu(token, uid, w.MenuMsgID, st)
	case "help":
		if val != "" {
			st.HelpText = val
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminBehavMenu(token, uid, w.MenuMsgID, st)
	case "rules_txt":
		if val != "" {
			st.RulesText = val
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminBehavMenu(token, uid, w.MenuMsgID, st)
	case "ab_pfx":
		if val != "" {
			st.AdminUsernamePrefix = val
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminCfgMenu(token, uid, w.MenuMsgID, "admin", st)
	case "ab_sfx":
		if val == "-" {
			val = ""
		}
		st.AdminUsernameSuffix = val
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, w.MenuMsgID, "admin", st)
	case "ab_tpl":
		if val != "" {
			st.AdminUsernameTemplate = val
			st.AdminUsernamePattern = "custom_tpl"
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminCfgMenu(token, uid, w.MenuMsgID, "admin", st)
	case "cl_pfx":
		if val != "" {
			st.UsernamePrefix = val
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminCfgMenu(token, uid, w.MenuMsgID, "client", st)
	case "cl_sfx":
		if val == "-" {
			val = ""
		}
		st.UsernameSuffix = val
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminCfgMenu(token, uid, w.MenuMsgID, "client", st)
	case "cl_tpl":
		if val != "" {
			st.UsernameTemplate = val
			st.UsernamePattern = "custom_tpl"
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminCfgMenu(token, uid, w.MenuMsgID, "client", st)
	case "p_gb":
		if n, err := strconv.ParseInt(normalizeDigits(val), 10, 64); err == nil && n > 0 {
			st.PricePerGBIRR = n
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminPriceMenu(token, uid, w.MenuMsgID, st)
	case "p_day":
		if n, err := strconv.ParseInt(normalizeDigits(val), 10, 64); err == nil && n > 0 {
			st.PricePerDayIRR = n
			_ = b.saveBotSettingsAndRefresh(st)
		}
		b.showAdminPriceMenu(token, uid, w.MenuMsgID, st)
	default:
		b.showAdminSettingsHub(token, uid, w.MenuMsgID, st)
	}
}
