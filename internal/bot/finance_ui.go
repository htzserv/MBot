package bot

import (
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/mlicense"
)

type adminMsgRef struct {
	ChatID    int64 `json:"chat_id"`
	ThreadID  int64 `json:"thread_id,omitempty"`
	MessageID int64 `json:"message_id"`
	IsMedia   bool  `json:"is_media"`
}

func extractTelegramMediaFileID(msg map[string]any) (fileID, mediaType string) {
	if arr, ok := msg["photo"].([]any); ok && len(arr) > 0 {
		// Telegram sorts photo sizes ascending; pick highest resolution
		if best, ok := arr[len(arr)-1].(map[string]any); ok {
			if fid, _ := best["file_id"].(string); strings.TrimSpace(fid) != "" {
				return strings.TrimSpace(fid), "photo"
			}
		}
	}
	if doc, ok := msg["document"].(map[string]any); ok {
		if fid, _ := doc["file_id"].(string); strings.TrimSpace(fid) != "" {
			return strings.TrimSpace(fid), "document"
		}
	}
	return "", ""
}

// resolveFinanceRecipientIDs returns the selected finance admin Telegram IDs.
// If none are explicitly chosen in settings, falls back to payment/super admins so receipts are never dropped.
func (b *Bot) resolveFinanceRecipientIDs(st db.Settings) []int64 {
	seen := map[int64]bool{}
	var out []int64
	for _, id := range st.FinanceAdminIDs {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) > 0 {
		return out
	}
	if ops, err := b.store.ListAdminBotOperators(b.botID); err == nil {
		for _, op := range ops {
			if op.Enabled && op.TelegramID > 0 && (op.SuperAdmin || op.CanPayments) && !seen[op.TelegramID] {
				seen[op.TelegramID] = true
				out = append(out, op.TelegramID)
			}
		}
	}
	if list, err := b.store.ListTGAdmins(b.botID); err == nil {
		for _, a := range list {
			if a.Enabled && (a.SuperAdmin || a.CanPayments) && !seen[a.TelegramID] {
				seen[a.TelegramID] = true
				out = append(out, a.TelegramID)
			}
		}
	}
	for id := range parseAdmins(st.AdminIDs) {
		if id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max-1]) + "…"
}

// notifyFinanceAdminsReceipt sends ONE single message containing the screenshot (if attached),
// customer @username, numeric Telegram ID, amount, ref code, and approve/reject buttons to the
// configured Ops Group Receipts Topic and/or selected finance admins.
func (b *Bot) notifyFinanceAdminsReceipt(token string, st db.Settings, pay *db.Payment, u *db.User, note, fileID, mediaType string) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	type rcptTarget struct {
		chatID   int64
		threadID int64
	}
	var targets []rcptTarget
	rcptTid := b.TopicID(st, "receipts")
	hasGroupTopic := st.OpsGroupChatID != 0 && rcptTid > 0
	if hasGroupTopic {
		targets = append(targets, rcptTarget{chatID: st.OpsGroupChatID, threadID: rcptTid})
	}
	if !hasGroupTopic || db.BoolVal(st.OpsGroupSendDM, true) {
		for _, cid := range b.resolveFinanceRecipientIDs(st) {
			if hasGroupTopic && cid == st.OpsGroupChatID {
				continue
			}
			targets = append(targets, rcptTarget{chatID: cid, threadID: 0})
		}
	}
	if len(targets) == 0 {
		return
	}
	userHandle := "ندارد"
	if strings.TrimSpace(u.Username) != "" {
		userHandle = "@" + strings.TrimPrefix(strings.TrimSpace(u.Username), "@")
	}
	purpose := "افزایش اعتبار کیف پول"
	if pay.OrderID > 0 {
		if ord, err := b.store.GetOrder(pay.OrderID); err == nil && ord != nil {
			purpose = fmt.Sprintf("سفارش %s (%s)", ord.OrderCode, ord.ProductName)
		}
	}
	caption := fmt.Sprintf(
		"🧾 <b>صورت‌حساب / فیش واریز جدید (Bot #%d)</b>\n"+
			"────────────────────\n"+
			"▪ نام کاربر: <b>%s</b>\n"+
			"▪ آیدی کاربر: <code>%s</code>\n"+
			"▪ آیدی عددی: <code>%d</code>\n"+
			"▪ بابت: <b>%s</b>\n"+
			"▪ مبلغ: <b>%d تومان</b>\n"+
			"▪ روش: <code>%s</code> | کد: <code>%s</code>\n"+
			"▪ توضیح/پیگیری: <code>%s</code>",
		b.botID,
		esc(truncateRunes(u.FullName, 80)),
		esc(truncateRunes(userHandle, 64)),
		u.ID,
		esc(truncateRunes(purpose, 140)),
		pay.AmountIRR,
		esc(pay.Method),
		esc(pay.RefCode),
		esc(truncateRunes(note, 220)),
	)
	kb := [][]map[string]string{{
		btnS("✓ تایید و اعمال آنی", fmt.Sprintf("mb:adm:ok:%d", pay.ID), "success", colOn),
		btnS("× رد تراکنش", fmt.Sprintf("mb:adm:no:%d", pay.ID), "danger", colOn),
	}}
	markup := map[string]any{"inline_keyboard": marshalKeyboard(kb)}

	var refs []adminMsgRef
	for _, tgt := range targets {
		var res map[string]any
		var err error
		isMedia := false
		if fileID != "" && mediaType == "photo" {
			p := map[string]any{
				"chat_id":      tgt.chatID,
				"photo":        fileID,
				"caption":      caption,
				"parse_mode":   "HTML",
				"reply_markup": markup,
			}
			if tgt.threadID > 0 {
				p["message_thread_id"] = tgt.threadID
			}
			res, _, err = b.tgAPI(token, "sendPhoto", p, 15*time.Second)
			isMedia = err == nil
		} else if fileID != "" && mediaType == "document" {
			p := map[string]any{
				"chat_id":      tgt.chatID,
				"document":     fileID,
				"caption":      caption,
				"parse_mode":   "HTML",
				"reply_markup": markup,
			}
			if tgt.threadID > 0 {
				p["message_thread_id"] = tgt.threadID
			}
			res, _, err = b.tgAPI(token, "sendDocument", p, 15*time.Second)
			isMedia = err == nil
		}
		if res == nil || err != nil {
			p := map[string]any{
				"chat_id":      tgt.chatID,
				"text":         caption,
				"parse_mode":   "HTML",
				"reply_markup": markup,
			}
			if tgt.threadID > 0 {
				p["message_thread_id"] = tgt.threadID
			}
			res, _, err = b.tgAPI(token, "sendMessage", p, 12*time.Second)
			isMedia = false
		}
		if err != nil {
			log.Printf("[bot#%d] finance notify failed chat=%d thread=%d pay=%d: %v", b.botID, tgt.chatID, tgt.threadID, pay.ID, err)
			continue
		}
		if rm, ok := res["result"].(map[string]any); ok {
			if midF, ok := rm["message_id"].(float64); ok && int64(midF) > 0 {
				refs = append(refs, adminMsgRef{ChatID: tgt.chatID, ThreadID: tgt.threadID, MessageID: int64(midF), IsMedia: isMedia})
			}
		}
	}
	if len(refs) > 0 {
		if raw, err := json.Marshal(refs); err == nil {
			_ = b.store.UpdatePaymentAdminMsgRefs(pay.ID, string(raw))
		}
	}
}

// updateFinanceAdminCopies edits all copies of a receipt message once approved or rejected.
func (b *Bot) updateFinanceAdminCopies(token string, pay *db.Payment, statusLine string) {
	if pay == nil || strings.TrimSpace(pay.AdminMsgRefs) == "" {
		return
	}
	var refs []adminMsgRef
	if json.Unmarshal([]byte(pay.AdminMsgRefs), &refs) != nil {
		return
	}
	txt := fmt.Sprintf("<b>%s</b>\n▪ کد: <code>%s</code> | مبلغ: <b>%d تومان</b> | کاربر: <code>%d</code>",
		statusLine, esc(pay.RefCode), pay.AmountIRR, pay.UserID)
	for _, r := range refs {
		if r.IsMedia {
			_, _, _ = b.tgAPI(token, "editMessageCaption", map[string]any{
				"chat_id":    r.ChatID,
				"message_id": r.MessageID,
				"caption":    txt,
				"parse_mode": "HTML",
			}, 8*time.Second)
		} else {
			_, _, _ = b.tgAPI(token, "editMessageText", map[string]any{
				"chat_id":    r.ChatID,
				"message_id": r.MessageID,
				"text":       txt,
				"parse_mode": "HTML",
			}, 8*time.Second)
		}
	}
}

// ── Customer Bot: «افزایش با کارت به کارت» (Auto & Support Modes) ──

func (b *Bot) showCardTopupModePicker(token string, u *db.User, msgID int64, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	if !st.CardEnabled || strings.TrimSpace(st.CardNumber) == "" {
		b.render(token, u.ID, msgID, "✕ پرداخت کارت‌به‌کارت در حال حاضر غیرفعال است.", [][]map[string]string{{btn("‹ بازگشت", "mb:wallet")}})
		return
	}
	autoOn := st.SMSAutoApprove
	supOn := db.BoolVal(st.CardSupportApprove, true)
	if autoOn && !supOn {
		b.setState(u.ID, &tgState{Step: "topup_amt", BuyMethod: "card_auto", MenuMsgID: msgID})
		b.render(token, u.ID, msgID,
			"<b>◈ افزایش با کارت‌به‌کارت (تایید اتوماتیک)</b>\n────────────────────\nمبلغ افزایش اعتبار را به <b>تومان</b> وارد و ارسال کنید (مثلاً <code>150000</code>):",
			[][]map[string]string{{btn("‹ بازگشت", "mb:wallet")}})
		return
	}
	if !autoOn && supOn {
		b.setState(u.ID, &tgState{Step: "topup_amt", BuyMethod: "card_support", MenuMsgID: msgID})
		b.render(token, u.ID, msgID,
			"<b>◈ افزایش با کارت‌به‌کارت (تایید توسط پشتیبان)</b>\n────────────────────\nمبلغ افزایش اعتبار را به <b>تومان</b> وارد و ارسال کنید (مثلاً <code>150000</code>):",
			[][]map[string]string{{btn("‹ بازگشت", "mb:wallet")}})
		return
	}
	if !autoOn && !supOn {
		b.render(token, u.ID, msgID, "✕ هیچ روش تاییدی (اتوماتیک / پشتیبان) برای کارت‌به‌کارت فعال نیست.", [][]map[string]string{{btn("‹ بازگشت", "mb:wallet")}})
		return
	}
	// Both modes enabled: show both clear options!
	kb := [][]map[string]string{
		{btnS("⚡ تایید اتوماتیک (آنی با پیامک بانکی)", "mb:topup:card:auto", "success", colOn)},
		{btnS("🧾 تایید توسط پشتیبان (ارسال اسکرین‌شات)", "mb:topup:card:support", "primary", colOn)},
		{btn("‹ بازگشت به کیف پول", "mb:wallet")},
	}
	b.render(token, u.ID, msgID, b.formatCard(st, "افزایش با کارت‌به‌کارت", []string{
		"▪ لطفاً روش تایید واریز خود را انتخاب کنید:",
		"▪ <b>تایید اتوماتیک:</b> واریز به‌صورت خودکار با پیامک بانکی تایید و شارژ می‌شود.",
		"▪ <b>تایید توسط پشتیبان:</b> اسکرین‌شات فیش برای ادمین بخش مالی ارسال و تایید می‌شود.",
	}), kb)
}

func (b *Bot) handleActiveSMSMatchCheck(token string, u *db.User, msgID, payID int64, st db.Settings) {
	pay, err := b.store.GetPayment(payID)
	if err != nil || pay.BotID != b.botID || pay.UserID != u.ID || pay.Method != "card_to_card" {
		b.render(token, u.ID, msgID, "✕ تراکنش یافت نشد.", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
		return
	}
	if pay.Status == "paid" {
		b.render(token, u.ID, msgID, fmt.Sprintf("✓ پرداخت <code>%s</code> قبلاً تایید و اعمال شده است.", esc(pay.RefCode)), [][]map[string]string{{btn("◈ کیف پول من", "mb:wallet")}})
		return
	}
	if pay.Status != "pending" && pay.Status != "waiting" {
		b.render(token, u.ID, msgID, "✕ این تراکنش منقضی یا رد شده است.", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
		return
	}
	if !st.SMSAutoApprove {
		b.render(token, u.ID, msgID, "✕ تایید اتوماتیک پیامک بانکی فعال نیست.", [][]map[string]string{{btn("‹ بازگشت", "mb:wallet")}})
		return
	}
	if !b.allowBotAction(pay.ID, "sms_check", 1, 8*time.Second) {
		b.render(token, u.ID, msgID, "⏳ لطفاً چند ثانیه صبر کنید و دوباره روی بررسی مجدد بزنید.", [][]map[string]string{
			{btn("↻ بررسی مجدد", fmt.Sprintf("mb:pay:check:%d", pay.ID))},
			{btn("‹ منوی اصلی", "mb:home")},
		})
		return
	}
	mlc := mlicense.NewClient(st.MLicenseURL, st.MLicenseAPIKey, b.activeProxy(st))
	if !mlc.Configured() {
		b.render(token, u.ID, msgID,
			"⏳ هنوز پیامک واریز دریافت نشده است.\nاگر واریز انجام داده‌اید چند ثانیه دیگر دوباره بررسی کنید یا تصویر فیش را ارسال نمایید.",
			[][]map[string]string{
				{btn("↻ بررسی مجدد", fmt.Sprintf("mb:pay:check:%d", pay.ID))},
				{btn("‹ منوی اصلی", "mb:home")},
			})
		return
	}
	msg, matched, merr := mlc.MatchSMSDeposit(pay.AmountIRR, pay.RefCode, 180)
	if merr != nil {
		b.render(token, u.ID, msgID, "✕ خطا در ارتباط با پل پیامکی: <code>"+esc(merr.Error())+"</code>", [][]map[string]string{
			{btn("↻ بررسی مجدد", fmt.Sprintf("mb:pay:check:%d", pay.ID))},
			{btn("‹ منوی اصلی", "mb:home")},
		})
		return
	}
	if !matched || msg == nil || msg.ID <= 0 {
		b.render(token, u.ID, msgID,
			fmt.Sprintf("⏳ هنوز پیامک واریز دقیقاً به مبلغ <b>%d تومان</b> ثبت نشده است.\nلطفاً چند ثانیه بعد مجدداً بزنید یا رسید را برای پشتیبان ارسال کنید.", pay.AmountIRR),
			[][]map[string]string{
				{btn("↻ بررسی مجدد", fmt.Sprintf("mb:pay:check:%d", pay.ID))},
				{btn("‹ منوی اصلی", "mb:home")},
			})
		return
	}
	dedupKey := fmt.Sprintf("mlid:%d:%d", b.botID, msg.ID)
	if !b.store.RecordSMSDedup(dedupKey, b.botID, pay.ID) {
		b.render(token, u.ID, msgID, "✕ این پیامک بانکی قبلاً برای تراکنش دیگری استفاده شده است. در صورت نیاز با پشتیبانی تماس بگیرید.", [][]map[string]string{
			{btn("‹ منوی اصلی", "mb:home")},
		})
		return
	}
	note := fmt.Sprintf("MLicense SMS Bridge #%d (ref:%s)", msg.ID, msg.RefCode)
	settled, serr := b.fulfiller.SettlePayment(pay.ID, note)
	if serr != nil || settled == nil || settled.Status != "paid" {
		if settled == nil || settled.Status != "paid" {
			b.store.DeleteSMSDedup(dedupKey)
		}
		if settled != nil && settled.Status == "paid" {
			b.render(token, u.ID, msgID, "✓ واریز شناسایی شد ولی تحویل با خطا مواجه شد و مبلغ به کیف پول برگشت خورد.", [][]map[string]string{{btn("◈ کیف پول", "mb:wallet")}})
		} else {
			b.render(token, u.ID, msgID, "✕ خطای موقت در ثبت شارژ؛ لطفاً چند ثانیه بعد مجدداً «بررسی مجدد» را بزنید.", [][]map[string]string{
				{btn("↻ بررسی مجدد", fmt.Sprintf("mb:pay:check:%d", pay.ID))},
				{btn("‹ منوی اصلی", "mb:home")},
			})
		}
		return
	}
	b.updateFinanceAdminCopies(token, settled, "⚡ تایید اتوماتیک با پیامک بانکی")
	b.render(token, u.ID, msgID, fmt.Sprintf("✓ <b>واریز شما به‌صورت اتوماتیک تایید شد!</b>\n▪ مبلغ: <b>%d تومان</b>\n▪ کد پیگیری: <code>%s</code>", settled.AmountIRR, esc(settled.RefCode)), [][]map[string]string{
		{btn("◈ کیف پول من", "mb:wallet"), btn("‹ منوی اصلی", "mb:home")},
	})
}

// ── Admin Bot: «افزایش اعتبار مشتریان» ──

func (b *Bot) handleAdminCreditCallback(token string, u *db.User, msgID int64, data string, op *db.AdminBotOperator, st db.Settings) bool {
	if !strings.HasPrefix(data, "ab:credit") {
		return false
	}
	uid := u.ID
	if op == nil || (!op.SuperAdmin && !op.CanPayments) {
		b.render(token, uid, msgID, "✕ دسترسی افزایش اعتبار مشتریان فقط برای ادمین مالی فعال است.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return true
	}
	colOn := db.BoolVal(st.ColoredButtons, true)
	switch {
	case data == "ab:credit":
		b.showAdminCreditUsers(token, uid, msgID, "", 0, st)
	case strings.HasPrefix(data, "ab:credit:p:"):
		pg, _ := strconv.Atoi(strings.TrimPrefix(data, "ab:credit:p:"))
		b.showAdminCreditUsers(token, uid, msgID, "", pg, st)
	case data == "ab:credit:search":
		b.setAdminWiz(uid, &adminWizard{Step: "adm_credit_q", MenuMsgID: msgID})
		b.render(token, uid, msgID,
			"<b>🔍 جستجوی مشتری برای افزایش اعتبار</b>\n────────────────────\nنام، <code>@username</code> یا <b>آیدی عددی</b> مشتری را ارسال کنید:",
			[][]map[string]string{{btn("× انصراف", "ab:credit")}})
	case strings.HasPrefix(data, "ab:credit:u:"):
		targetID, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:credit:u:"), 10, 64)
		b.showAdminCreditUserDetail(token, uid, msgID, targetID, st)
	case strings.HasPrefix(data, "ab:credit:custom:"):
		targetID, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:credit:custom:"), 10, 64)
		b.setAdminWiz(uid, &adminWizard{Step: "adm_credit_amt", TargetUserID: targetID, MenuMsgID: msgID})
		b.render(token, uid, msgID,
			fmt.Sprintf("<b>💰 مبلغ افزایش/کاهش اعتبار</b>\n────────────────────\n▪ مشتری: <code>%d</code>\nمبلغ را به <b>تومان</b> بفرستید (برای کسر، علامت <code>-</code> بگذارید؛ مثلاً <code>100000</code> یا <code>-50000</code>):", targetID),
			[][]map[string]string{{btn("× انصراف", fmt.Sprintf("ab:credit:u:%d", targetID))}})
	case strings.HasPrefix(data, "ab:credit:reset:"):
		targetID, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:credit:reset:"), 10, 64)
		if targetID > 0 {
			newBal, rerr := b.store.SetUserBalance(b.botID, targetID, 0)
			if rerr != nil {
				b.render(token, uid, msgID, "✕ خطا در ریست موجودی: <code>"+esc(rerr.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", fmt.Sprintf("ab:credit:u:%d", targetID))}})
				return true
			}
			actor := op.Name
			if actor == "" {
				actor = "TG:" + strconv.FormatInt(uid, 10)
			}
			b.store.AddAuditLog(b.botID, actor, "user.balance", fmt.Sprintf("AdminBot %d reset -> %d T", targetID, newBal), "telegram")
			b.SendMessage(targetID, "ℹ️ موجودی کیف پول شما توسط مدیریت ریست (۰ تومان) شد.")
			b.LogOpsTopic("finance", fmt.Sprintf(
				"💰 <b>ریست موجودی کیف پول</b>\n────────────────────\n▪ کاربر: <code>%d</code>\n▪ موجودی جدید: <b>0 تومان</b>\n▪ توسط ادمین: <b>%s</b> (ربات ادمین)",
				targetID, esc(actor),
			))
			b.showAdminCreditUserDetail(token, uid, msgID, targetID, st)
		}
	case strings.HasPrefix(data, "ab:credit:add:"):
		parts := strings.Split(strings.TrimPrefix(data, "ab:credit:add:"), ":")
		if len(parts) == 2 {
			targetID, _ := strconv.ParseInt(parts[0], 10, 64)
			delta, _ := strconv.ParseInt(parts[1], 10, 64)
			if targetID > 0 && delta != 0 {
				b.execAdminAdjustCustomerCredit(token, uid, msgID, op, targetID, delta, colOn, st)
			}
		}
	}
	return true
}

func (b *Bot) showAdminCreditUsers(token string, uid, msgID int64, query string, page int, st db.Settings) {
	if page < 0 {
		page = 0
	}
	const perPage = 8
	users, total, _ := b.store.ListUsers(b.botID, query, perPage, page*perPage)
	var sb strings.Builder
	sb.WriteString("<b>💰 افزایش اعتبار مشتریان</b>\n────────────────────\n")
	if query != "" {
		sb.WriteString(fmt.Sprintf("▪ فیلتر: <code>%s</code> (%d نفر)\n", esc(query), total))
	} else {
		sb.WriteString(fmt.Sprintf("▪ تعداد کل مشتریان: <b>%d</b> نفر — یکی را انتخاب کنید:\n", total))
	}
	var kb [][]map[string]string
	kb = append(kb, []map[string]string{btnS("🔍 جستجوی مشتری (آیدی / یوزرنیم / نام)", "ab:credit:search", "primary", db.BoolVal(st.ColoredButtons, true))})
	for _, cu := range users {
		lbl := strings.TrimSpace(cu.FullName)
		if lbl == "" {
			lbl = strconv.FormatInt(cu.ID, 10)
		}
		if cu.Username != "" {
			lbl += " (@" + cu.Username + ")"
		}
		lbl += fmt.Sprintf(" · %d ت", cu.BalanceIRR)
		kb = append(kb, []map[string]string{btn(truncateRunes(lbl, 48), fmt.Sprintf("ab:credit:u:%d", cu.ID))})
	}
	if len(users) == 0 {
		sb.WriteString("\n<i>مشتری‌ای یافت نشد.</i>")
	}
	var nav []map[string]string
	if page > 0 {
		nav = append(nav, btn("‹ قبلی", fmt.Sprintf("ab:credit:p:%d", page-1)))
	}
	if (page+1)*perPage < total {
		nav = append(nav, btn("بعدی ›", fmt.Sprintf("ab:credit:p:%d", page+1)))
	}
	if len(nav) > 0 {
		kb = append(kb, nav)
	}
	kb = append(kb, []map[string]string{btn("‹ منوی ربات ادمین", "ab:home")})
	b.render(token, uid, msgID, sb.String(), kb)
}

func (b *Bot) showAdminCreditUserDetail(token string, uid, msgID, targetID int64, st db.Settings) {
	cu, err := b.store.GetUser(b.botID, targetID)
	if err != nil || cu == nil {
		b.render(token, uid, msgID, "✕ مشتری یافت نشد.", [][]map[string]string{{btn("‹ لیست مشتریان", "ab:credit")}})
		return
	}
	colOn := db.BoolVal(st.ColoredButtons, true)
	handle := "ندارد"
	if cu.Username != "" {
		handle = "@" + cu.Username
	}
	txt := b.formatCard(st, "افزایش اعتبار مشتری", []string{
		fmt.Sprintf("▪ نام: <b>%s</b>", esc(cu.FullName)),
		fmt.Sprintf("▪ آیدی: <code>%s</code> | عددی: <code>%d</code>", esc(handle), cu.ID),
		fmt.Sprintf("▪ موجودی فعلی کیف پول: <b>%d تومان</b>", cu.BalanceIRR),
		fmt.Sprintf("▪ تعداد سفارش‌ها: <b>%d</b>", cu.OrderCount),
	})
	kb := [][]map[string]string{
		{
			btnS("+۲۰٬۰۰۰ ت", fmt.Sprintf("ab:credit:add:%d:20000", cu.ID), "success", colOn),
			btnS("+۵۰٬۰۰۰ ت", fmt.Sprintf("ab:credit:add:%d:50000", cu.ID), "success", colOn),
		},
		{
			btnS("+۱۰۰٬۰۰۰ ت", fmt.Sprintf("ab:credit:add:%d:100000", cu.ID), "success", colOn),
			btnS("+۲۰۰٬۰۰۰ ت", fmt.Sprintf("ab:credit:add:%d:200000", cu.ID), "success", colOn),
		},
		{
			btnS("+۵۰۰٬۰۰۰ ت", fmt.Sprintf("ab:credit:add:%d:500000", cu.ID), "success", colOn),
			btnS("+۱٬۰۰۰٬۰۰۰ ت", fmt.Sprintf("ab:credit:add:%d:1000000", cu.ID), "success", colOn),
		},
		{
			btnS("+۲٬۰۰۰٬۰۰۰ ت", fmt.Sprintf("ab:credit:add:%d:2000000", cu.ID), "success", colOn),
			btnS("✏️ مبلغ دلخواه", fmt.Sprintf("ab:credit:custom:%d", cu.ID), "primary", colOn),
		},
		{
			btnS("↺ ریست موجودی (صفر)", fmt.Sprintf("ab:credit:reset:%d", cu.ID), "danger", colOn),
			btn("‹ لیست مشتریان", "ab:credit"),
		},
	}
	b.render(token, uid, msgID, txt, kb)
}

func (b *Bot) execAdminAdjustCustomerCredit(token string, uid, msgID int64, op *db.AdminBotOperator, targetID, delta int64, colOn bool, st db.Settings) {
	newBal, err := b.store.AdjustUserBalance(b.botID, targetID, delta)
	if err != nil {
		b.render(token, uid, msgID, "✕ خطا در تغییر موجودی: <code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", fmt.Sprintf("ab:credit:u:%d", targetID))}})
		return
	}
	actor := op.Name
	if actor == "" {
		actor = "TG:" + strconv.FormatInt(uid, 10)
	}
	b.store.AddAuditLog(b.botID, actor, "user.balance", fmt.Sprintf("AdminBot %d delta %+d T -> %d T", targetID, delta, newBal), "telegram")
	if delta > 0 {
		b.SendMessage(targetID, fmt.Sprintf("💰 <b>اعتبار کیف پول شما افزایش یافت</b>\n────────────────────\n▪ مبلغ شارژ: <b>+%d تومان</b>\n▪ موجودی فعلی: <b>%d تومان</b>", delta, newBal))
	} else {
		b.SendMessage(targetID, fmt.Sprintf("💸 <b>از اعتبار کیف پول شما کسر شد</b>\n────────────────────\n▪ مبلغ کسرشده: <b>%d تومان</b>\n▪ موجودی فعلی: <b>%d تومان</b>", -delta, newBal))
	}
	b.LogOpsTopic("finance", fmt.Sprintf(
		"💰 <b>تغییر دستی اعتبار مشتری</b>\n────────────────────\n▪ کاربر: <code>%d</code>\n▪ تغییر: <b>%+d تومان</b> | موجودی جدید: <b>%d تومان</b>\n▪ توسط ادمین: <b>%s</b> (ربات ادمین)",
		targetID, delta, newBal, esc(actor),
	))
	b.render(token, uid, msgID,
		fmt.Sprintf("✓ موجودی کاربر <code>%d</code> با موفقیت بروزرسانی شد.\n▪ تغییر: <b>%+d تومان</b>\n▪ موجودی جدید: <b>%d تومان</b>", targetID, delta, newBal),
		[][]map[string]string{
			{btnS("مشاهده مشتری", fmt.Sprintf("ab:credit:u:%d", targetID), "primary", colOn)},
			{btn("‹ لیست مشتریان", "ab:credit")},
		})
}

// ── Admin Bot Settings: «ادمین بخش مالی» & Two Approval Fields ──

func (b *Bot) showAdminFinanceMenu(token string, uid, msgID int64, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	cands := b.store.ListFinanceAdminCandidates(b.botID, st)
	supOn := db.BoolVal(st.CardSupportApprove, true)
	lines := []string{
		fmt.Sprintf("▪ تایید اتوماتیک (پیامک بانکی): <b>%s</b>", boolBadge(st.SMSAutoApprove)),
		fmt.Sprintf("▪ تایید توسط پشتیبان (ارسال فیش): <b>%s</b>", boolBadge(supOn)),
		fmt.Sprintf("▪ ادمین‌های انتخاب‌شده بخش مالی: <b>%d نفر</b>", len(st.FinanceAdminIDs)),
		"<i>صورت‌حساب و اسکرین‌شات دریافتی + آیدی + آیدی عددی مشتری در یک پیام به ادمین‌های انتخاب‌شده ارسال می‌شود.</i>",
	}
	kb := [][]map[string]string{
		{btnS("⚡ تایید اتوماتیک: "+boolBadge(st.SMSAutoApprove), "ab:set:fin:auto", "primary", colOn)},
		{btnS("🧾 تایید توسط پشتیبان: "+boolBadge(supOn), "ab:set:fin:support", "success", colOn)},
	}
	for _, c := range cands {
		mark := "⬜ "
		if c.Selected {
			mark = "✅ "
		}
		kb = append(kb, []map[string]string{
			btn(fmt.Sprintf("%s%s (%d)", mark, truncateRunes(c.Name, 26), c.TelegramID), fmt.Sprintf("ab:set:fin:tog:%d", c.TelegramID)),
		})
	}
	if len(cands) == 0 {
		lines = append(lines, "⚠ هیچ ادمینی با آیدی عددی تلگرام پیدا نشد.")
	}
	kb = append(kb, []map[string]string{btn("‹ بازگشت به تنظیمات", "ab:set")})
	b.render(token, uid, msgID, b.formatCard(st, "ادمین بخش مالی و تایید کارت‌به‌کارت", lines), kb)
}

func (b *Bot) toggleFinanceAdminID(st *db.Settings, tgID int64) {
	if tgID <= 0 {
		return
	}
	found := false
	var next []int64
	for _, id := range st.FinanceAdminIDs {
		if id == tgID {
			found = true
			continue
		}
		if id > 0 {
			next = append(next, id)
		}
	}
	if !found {
		next = append(next, tgID)
	}
	st.FinanceAdminIDs = next
}

// ── Customer Bot: MLicense Self-Service Actions ──

func (b *Bot) handleMLicenseOrderCallback(token string, u *db.User, msgID int64, data string, st db.Settings) bool {
	uid := u.ID
	switch {
	case strings.HasPrefix(data, "mb:mlic:hwid:"):
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:mlic:hwid:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.BotID != b.botID || o.UserID != uid || o.ProductKind != "mlicense" || (o.Status != "active" && o.Status != "delivered") {
			return true
		}
		if rerr := b.fulfiller.ResetOrderLicenseHWID(oid); rerr != nil {
			b.sendKB(token, uid, "✕ خطا در ریست HWID: <code>"+esc(rerr.Error())+"</code>", nil)
			return true
		}
		b.sendKB(token, uid, "✓ قفل HWID این لایسنس با موفقیت ریست شد. اکنون می‌توانید آن را روی سرور جدید فعال کنید.", [][]map[string]string{{btn("‹ بازگشت به سفارش", fmt.Sprintf("mb:ord:%d", oid))}})
		return true

	case strings.HasPrefix(data, "mb:mlic:rot:"):
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:mlic:rot:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.BotID != b.botID || o.UserID != uid || o.ProductKind != "mlicense" || (o.Status != "active" && o.Status != "delivered") {
			return true
		}
		upd, rerr := b.fulfiller.RotateOrderLicenseToken(oid)
		if rerr != nil {
			b.sendKB(token, uid, "✕ خطا در چرخش توکن: <code>"+esc(rerr.Error())+"</code>", nil)
			return true
		}
		b.sendKB(token, uid, fmt.Sprintf("✓ <b>توکن جدید لایسنس صادر شد</b>\n▪ توکن: <code>%s</code>\n▪ کد فعال‌سازی (MCL2):\n<pre>%s</pre>", esc(upd.ClientUUID), esc(upd.DeliveredData)), [][]map[string]string{{btn("‹ بازگشت به سفارش", fmt.Sprintf("mb:ord:%d", oid))}})
		return true

	case strings.HasPrefix(data, "mb:mlic:ext:"):
		oid, _ := strconv.ParseInt(strings.TrimPrefix(data, "mb:mlic:ext:"), 10, 64)
		o, err := b.store.GetOrder(oid)
		if err != nil || o.BotID != b.botID || o.UserID != uid || o.ProductKind != "mlicense" || (o.Status != "active" && o.Status != "delivered") {
			return true
		}
		prod, perr := b.store.GetProduct(o.ProductID)
		if perr != nil || prod.BotID != b.botID || !b.isProductAllowedForUser(u, prod, st) {
			b.sendKB(token, uid, "✕ پلن اصلی این لایسنس برای تمدید در دسترس نیست.", nil)
			return true
		}
		price, _, _ := b.userProductPrice(u, prod, st)
		if price > 0 {
			if _, derr := b.store.DeductUserBalanceAtomic(b.botID, uid, price); derr != nil {
				b.sendKB(token, uid, fmt.Sprintf("✕ موجودی کیف پول کافی نیست (هزینه تمدید: <b>%d تومان</b>).", price), [][]map[string]string{{btn("◈ افزایش با کارت‌به‌کارت", "mb:topup:card")}})
				return true
			}
		}
		days := prod.DurationDays
		if days <= 0 {
			days = 30
		}
		if _, eerr := b.fulfiller.ExtendOrderLicense(oid, days); eerr != nil {
			if price > 0 {
				_, _ = b.store.AdjustUserBalance(b.botID, uid, price)
			}
			b.sendKB(token, uid, "✕ خطا در تمدید لایسنس (مبلغ برگشت داده شد): <code>"+esc(eerr.Error())+"</code>", nil)
			return true
		}
		if price > 0 {
			b.fulfiller.RewardReferrer(b.botID, uid, price)
		}
		b.showOrderDetail(token, uid, msgID, oid, false)
		return true
	}
	return false
}
