package bot

import (
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
)

type OpsGroupResult struct {
	ChatID          int64  `json:"chat_id"`
	Title           string `json:"title"`
	SupportTopicID  int64  `json:"support_topic_id"`
	ReceiptsTopicID int64  `json:"receipts_topic_id"`
	BackupTopicID   int64  `json:"backup_topic_id"`
	CreatedSupport  bool   `json:"created_support"`
	CreatedReceipts bool   `json:"created_receipts"`
	CreatedBackup   bool   `json:"created_backup"`
}

func (b *Bot) createForumTopic(token string, chatID int64, name string, iconColor int) (int64, error) {
	res, _, err := b.tgAPI(token, "createForumTopic", map[string]any{
		"chat_id":    chatID,
		"name":       name,
		"icon_color": iconColor,
	}, 15*time.Second)
	if err != nil {
		return 0, err
	}
	if rm, ok := res["result"].(map[string]any); ok {
		if tid, ok := rm["message_thread_id"].(float64); ok && int64(tid) > 0 {
			return int64(tid), nil
		}
	}
	return 0, fmt.Errorf("createForumTopic returned invalid message_thread_id")
}

func (b *Bot) sendTopicMessage(token string, chatID, threadID int64, html string, markup map[string]any) (int64, error) {
	payload := map[string]any{
		"chat_id":                  chatID,
		"text":                     html,
		"parse_mode":               "HTML",
		"disable_web_page_preview": true,
	}
	if threadID > 0 {
		payload["message_thread_id"] = threadID
	}
	if markup != nil {
		payload["reply_markup"] = markup
	}
	res, _, err := b.tgAPI(token, "sendMessage", payload, 15*time.Second)
	if err != nil {
		return 0, err
	}
	if rm, ok := res["result"].(map[string]any); ok {
		if mid, ok := rm["message_id"].(float64); ok && int64(mid) > 0 {
			return int64(mid), nil
		}
	}
	return 0, nil
}

// SetupOpsGroupTopics verifies that chatID is a Telegram Supergroup with Topics (Forum mode) enabled,
// creates the 3 standard sections (Support, Receipts, Backups) as Forum Topics, saves their IDs,
// and posts a confirmation message inside each topic.
func (b *Bot) SetupOpsGroupTopics(chatID int64, forceRecreate bool) (*OpsGroupResult, error) {
	st := b.settings()
	token := strings.TrimSpace(st.BotToken)
	if token == "" {
		return nil, fmt.Errorf("توکن ربات تنظیم نشده است")
	}
	if chatID >= 0 {
		return nil, fmt.Errorf("آیدی سوپرگروه نامعتبر است (باید منفی و معمولاً با -100 شروع شود)")
	}
	res, _, err := b.tgAPI(token, "getChat", map[string]any{"chat_id": chatID}, 12*time.Second)
	if err != nil {
		return nil, fmt.Errorf("دسترسی به گروه ناموفق بود (ربات را در گروه ادمین کنید): %w", err)
	}
	chatObj, _ := res["result"].(map[string]any)
	chatType, _ := chatObj["type"].(string)
	title, _ := chatObj["title"].(string)
	isForum, _ := chatObj["is_forum"].(bool)
	if chatType != "supergroup" || !isForum {
		return nil, fmt.Errorf("این گروه هنوز «حالت موضوعات / Topics» را فعال ندارد. وارد تنظیمات گروه شوید ← Topics (موضوعات) را روشن کنید، ربات را ادمین با دسترسی Manage Topics کنید و دوباره بزنید.")
	}

	out := &OpsGroupResult{
		ChatID:          chatID,
		Title:           title,
		SupportTopicID:  st.TopicSupportID,
		ReceiptsTopicID: st.TopicReceiptsID,
		BackupTopicID:   st.TopicBackupID,
	}
	if st.OpsGroupChatID != chatID {
		out.SupportTopicID = 0
		out.ReceiptsTopicID = 0
		out.BackupTopicID = 0
	}

	if forceRecreate || out.SupportTopicID <= 0 {
		tid, cerr := b.createForumTopic(token, chatID, "💬 پشتیبانی", 0x6FB9F0)
		if cerr != nil {
			return nil, fmt.Errorf("ساخت تاپیک پشتیبانی ناموفق بود (دسترسی Manage Topics را چک کنید): %w", cerr)
		}
		out.SupportTopicID = tid
		out.CreatedSupport = true
		_, _ = b.sendTopicMessage(token, chatID, tid,
			"✓ <b>بخش پشتیبانی متصل شد</b>\nتیکت‌های جدید کاربران اینجا ارسال می‌شوند.\n<i>برای پاسخ به هر مشتری، کافیست روی پیام تیکت او در همین بخش <b>Reply</b> کنید تا پاسخ مستقیم به پی‌وی مشتری برود!</i>", nil)
	}
	if forceRecreate || out.ReceiptsTopicID <= 0 {
		tid, cerr := b.createForumTopic(token, chatID, "🧾 رسیدهای ارسال شده", 0xFFD67E)
		if cerr != nil {
			return nil, fmt.Errorf("ساخت تاپیک رسیدها ناموفق بود: %w", cerr)
		}
		out.ReceiptsTopicID = tid
		out.CreatedReceipts = true
		_, _ = b.sendTopicMessage(token, chatID, tid,
			"✓ <b>بخش رسیدهای ارسال شده متصل شد</b>\nاسکرین‌شات فیش‌ها + آیدی + آیدی عددی مشتری در یک پیام همراه دکمه‌های تایید/رد در این بخش ارسال می‌شوند.", nil)
	}
	if forceRecreate || out.BackupTopicID <= 0 {
		tid, cerr := b.createForumTopic(token, chatID, "💾 بکاپ‌ها", 0x8EEE98)
		if cerr != nil {
			return nil, fmt.Errorf("ساخت تاپیک بکاپ‌ها ناموفق بود: %w", cerr)
		}
		out.BackupTopicID = tid
		out.CreatedBackup = true
		_, _ = b.sendTopicMessage(token, chatID, tid,
			"✓ <b>بخش بکاپ‌ها متصل شد</b>\nبکاپ‌های دستی و دوره‌ای ربات (فایل ZIP) از این به بعد در همین بخش ذخیره می‌شوند.", nil)
	}

	st.OpsGroupChatID = out.ChatID
	st.TopicSupportID = out.SupportTopicID
	st.TopicReceiptsID = out.ReceiptsTopicID
	st.TopicBackupID = out.BackupTopicID
	if st.OpsGroupSendDM == nil {
		st.OpsGroupSendDM = db.BoolPtr(true)
	}
	if err := b.saveBotSettingsAndRefresh(st); err != nil {
		return nil, err
	}
	return out, nil
}

func (b *Bot) TestOpsGroupTopics() error {
	st := b.settings()
	token := strings.TrimSpace(st.BotToken)
	if token == "" {
		return fmt.Errorf("توکن ربات تنظیم نشده است")
	}
	if st.OpsGroupChatID == 0 {
		return fmt.Errorf("گروه چندبخشی هنوز متصل نشده است")
	}
	var lastErr error
	sent := 0
	checks := []struct {
		tid  int64
		name string
	}{
		{st.TopicSupportID, "💬 تست اتصال بخش پشتیبانی — وضعیت: OK"},
		{st.TopicReceiptsID, "🧾 تست اتصال بخش رسیدهای ارسال شده — وضعیت: OK"},
		{st.TopicBackupID, "💾 تست اتصال بخش بکاپ‌ها — وضعیت: OK"},
	}
	for _, c := range checks {
		if c.tid <= 0 {
			continue
		}
		if _, err := b.sendTopicMessage(token, st.OpsGroupChatID, c.tid, c.name, nil); err != nil {
			lastErr = err
		} else {
			sent++
		}
	}
	if sent == 0 {
		if lastErr != nil {
			return lastErr
		}
		return fmt.Errorf("هیچ بخشی (تاپیک) ثبت نشده است")
	}
	return nil
}

func (b *Bot) notifyOpsGroupSupportTicket(token string, st db.Settings, tid int64, u *db.User, text string) {
	if st.OpsGroupChatID == 0 || st.TopicSupportID <= 0 || tid <= 0 || u == nil {
		return
	}
	handle := "ندارد"
	if strings.TrimSpace(u.Username) != "" {
		handle = "@" + strings.TrimPrefix(strings.TrimSpace(u.Username), "@")
	}
	card := fmt.Sprintf(
		"💬 <b>تیکت پشتیبانی جدید #%d</b>\n"+
			"────────────────────\n"+
			"▪ نام: <b>%s</b>\n"+
			"▪ آیدی: <code>%s</code> | عددی: <code>%d</code>\n"+
			"▪ پیام:\n<pre>%s</pre>\n"+
			"<i>↩ برای پاسخ، روی همین پیام Reply بزنید.</i>",
		tid, esc(u.FullName), esc(handle), u.ID, esc(truncateRunes(text, 2500)),
	)
	mid, err := b.sendTopicMessage(token, st.OpsGroupChatID, st.TopicSupportID, card, nil)
	if err != nil {
		log.Printf("[bot#%d] send support ticket #%d to ops group failed: %v", b.botID, tid, err)
		return
	}
	if mid > 0 {
		_ = b.store.SetTicketGroupMsg(tid, st.OpsGroupChatID, mid)
	}
}

func (b *Bot) NotifyTicketReply(tk *db.Ticket, reply string) {
	st := b.settings()
	if strings.TrimSpace(st.BotToken) == "" || st.OpsGroupChatID == 0 || st.TopicSupportID <= 0 || tk == nil {
		return
	}
	payload := map[string]any{
		"chat_id":           st.OpsGroupChatID,
		"message_thread_id": st.TopicSupportID,
		"text":              fmt.Sprintf("✓ <b>پاسخ از پنل وب به تیکت #%d ارسال شد:</b>\n%s", tk.ID, esc(truncateRunes(reply, 1200))),
		"parse_mode":        "HTML",
	}
	if tk.GroupChatID == st.OpsGroupChatID && tk.GroupMsgID > 0 {
		payload["reply_to_message_id"] = tk.GroupMsgID
	}
	_, _, _ = b.tgAPI(st.BotToken, "sendMessage", payload, 10*time.Second)
}

// handleGroupMessage processes messages arriving in Telegram groups/supergroups.
// 1) `/setup_group` from a SuperAdmin automatically creates the 3 Forum Topics.
// 2) Replies by an admin to a ticket card inside the Support Topic are forwarded straight to the customer.
func (b *Bot) handleGroupMessage(token string, st db.Settings, msg map[string]any) {
	chat, _ := msg["chat"].(map[string]any)
	chatIDF, _ := chat["id"].(float64)
	chatID := int64(chatIDF)
	if chatID == 0 {
		return
	}
	from, _ := msg["from"].(map[string]any)
	uidF, _ := from["id"].(float64)
	uid := int64(uidF)
	if uid <= 0 {
		return
	}
	text, _ := msg["text"].(string)
	text = strings.TrimSpace(text)
	lower := strings.ToLower(text)
	msgID := int64(0)
	if f, ok := msg["message_id"].(float64); ok {
		msgID = int64(f)
	}
	threadID := int64(0)
	if f, ok := msg["message_thread_id"].(float64); ok {
		threadID = int64(f)
	}

	// Command: /setup_group (or /setgroup)
	if strings.HasPrefix(lower, "/setup_group") || strings.HasPrefix(lower, "/setgroup") {
		admOp, isOp := b.resolveAdminOperator(uid, st)
		admObj, isAdm := b.resolveAdmin(uid, st)
		isSuper := (isOp && admOp.SuperAdmin) || (isAdm && admObj.SuperAdmin)
		if !isSuper {
			return
		}
		force := strings.Contains(lower, "reset") || strings.Contains(lower, "new")
		res, err := b.SetupOpsGroupTopics(chatID, force)
		reply := map[string]any{
			"chat_id":             chatID,
			"parse_mode":          "HTML",
			"reply_to_message_id": msgID,
		}
		if threadID > 0 {
			reply["message_thread_id"] = threadID
		}
		if err != nil {
			reply["text"] = "✕ " + esc(err.Error())
		} else {
			reply["text"] = fmt.Sprintf(
				"✓ <b>گروه چندبخشی با موفقیت راه‌اندازی شد!</b>\n"+
					"────────────────────\n"+
					"▪ شناسه گروه: <code>%d</code>\n"+
					"▪ 💬 پشتیبانی: <code>#%d</code>\n"+
					"▪ 🧾 رسیدهای ارسال شده: <code>#%d</code>\n"+
					"▪ 💾 بکاپ‌ها: <code>#%d</code>\n\n"+
					"<i>از این لحظه تیکت‌ها، رسیدها و بکاپ‌ها به بخش اختصاصی خودشان ارسال می‌شوند.</i>",
				res.ChatID, res.SupportTopicID, res.ReceiptsTopicID, res.BackupTopicID,
			)
		}
		_, _, _ = b.tgAPI(token, "sendMessage", reply, 15*time.Second)
		return
	}

	// Support topic two-way reply bridge: Admin replies to a ticket card -> customer gets the answer!
	if st.OpsGroupChatID == 0 || chatID != st.OpsGroupChatID || st.TopicSupportID <= 0 || threadID != st.TopicSupportID {
		return
	}
	if text == "" {
		return
	}
	admOp, isOp := b.resolveAdminOperator(uid, st)
	admObj, isAdm := b.resolveAdmin(uid, st)
	if !isOp && !isAdm {
		return
	}
	_ = admOp
	_ = admObj
	rpl, ok := msg["reply_to_message"].(map[string]any)
	if !ok {
		return
	}
	replyToIDF, _ := rpl["message_id"].(float64)
	replyToID := int64(replyToIDF)
	if replyToID <= 0 {
		return
	}
	tk, err := b.store.GetTicketByGroupMsg(b.botID, chatID, replyToID)
	if err != nil || tk == nil {
		return
	}
	_ = b.store.ReplyTicket(tk.ID, text, "answered")
	b.SendMessage(tk.UserID, fmt.Sprintf("≡ <b>پاسخ پشتیبانی به تیکت #%d</b>\n────────────────────\n%s", tk.ID, esc(text)))
	_, _, _ = b.tgAPI(token, "sendMessage", map[string]any{
		"chat_id":             chatID,
		"message_thread_id":   threadID,
		"reply_to_message_id": msgID,
		"text":                fmt.Sprintf("✓ پاسخ شما برای تیکت #%d به مشتری ارسال شد.", tk.ID),
	}, 10*time.Second)
}

// ── Admin Bot UI: «گروه چندبخشی (پشتیبانی · رسیدها · بکاپ‌ها)» ──

func (b *Bot) handleAdminOpsGroupCallback(token string, u *db.User, msgID int64, data string, op *db.AdminBotOperator, st db.Settings) bool {
	if data != "ab:grp" && !strings.HasPrefix(data, "ab:grp:") {
		return false
	}
	uid := u.ID
	if op == nil || !op.SuperAdmin {
		b.render(token, uid, msgID, "✕ تنظیم گروه چندبخشی فقط برای مدیر کل (SuperAdmin) مجاز است.", [][]map[string]string{{btn("‹ منوی ربات ادمین", "ab:home")}})
		return true
	}
	switch data {
	case "ab:grp":
		b.showAdminOpsGroupMenu(token, uid, msgID, st)
	case "ab:grp:setid":
		b.setAdminWiz(uid, &adminWizard{Step: "adm_grp_id", MenuMsgID: msgID})
		b.render(token, uid, msgID,
			"<b>🗂 اتصال گروه چندبخشی</b>\n────────────────────\n"+
				"آیدی عددی سوپرگروه (مثلاً <code>-1001234567890</code>) را بفرستید.\n\n"+
				"<i>راهنما: یک سوپرگروه بسازید ← Topics (موضوعات) را روشن کنید ← این ربات را ادمین با دسترسی Manage Topics کنید.\n"+
				"یا ساده‌تر: داخل خود گروه دستور <code>/setup_group</code> را بزنید!</i>",
			[][]map[string]string{{btn("× انصراف", "ab:grp")}})
	case "ab:grp:recreate":
		if st.OpsGroupChatID == 0 {
			b.showAdminOpsGroupMenu(token, uid, msgID, st)
			return true
		}
		res, err := b.SetupOpsGroupTopics(st.OpsGroupChatID, true)
		if err != nil {
			b.render(token, uid, msgID, "✕ "+esc(err.Error()), [][]map[string]string{{btn("‹ بازگشت", "ab:grp")}})
			return true
		}
		b.render(token, uid, msgID,
			fmt.Sprintf("✓ ۳ بخش جدید ساخته شد:\n▪ 💬 پشتیبانی: <code>#%d</code>\n▪ 🧾 رسیدها: <code>#%d</code>\n▪ 💾 بکاپ‌ها: <code>#%d</code>", res.SupportTopicID, res.ReceiptsTopicID, res.BackupTopicID),
			[][]map[string]string{{btn("‹ مدیریت گروه", "ab:grp")}})
	case "ab:grp:test":
		if err := b.TestOpsGroupTopics(); err != nil {
			b.render(token, uid, msgID, "✕ خطای تست: <code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", "ab:grp")}})
			return true
		}
		b.render(token, uid, msgID, "✓ پیام تست به هر ۳ بخش گروه ارسال شد.", [][]map[string]string{{btn("‹ مدیریت گروه", "ab:grp")}})
	case "ab:grp:dm":
		st.OpsGroupSendDM = db.BoolPtr(!db.BoolVal(st.OpsGroupSendDM, true))
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminOpsGroupMenu(token, uid, msgID, st)
	case "ab:grp:clear":
		st.OpsGroupChatID = 0
		st.TopicSupportID = 0
		st.TopicReceiptsID = 0
		st.TopicBackupID = 0
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminOpsGroupMenu(token, uid, msgID, st)
	}
	return true
}

func (b *Bot) showAdminOpsGroupMenu(token string, uid, msgID int64, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	statusLine := "○ متصل نشده"
	if st.OpsGroupChatID != 0 {
		statusLine = fmt.Sprintf("● متصل (<code>%d</code>)", st.OpsGroupChatID)
	}
	lines := []string{
		"▪ وضعیت گروه: <b>" + statusLine + "</b>",
		fmt.Sprintf("▪ 💬 پشتیبانی: <code>#%d</code> | 🧾 رسیدها: <code>#%d</code> | 💾 بکاپ‌ها: <code>#%d</code>", st.TopicSupportID, st.TopicReceiptsID, st.TopicBackupID),
		fmt.Sprintf("▪ ارسال رونوشت رسید به پی‌وی ادمین مالی: <b>%s</b>", boolBadge(db.BoolVal(st.OpsGroupSendDM, true))),
		"<i>نکته: تلگرام اجازه ساخت خودکار گروه جدید توسط ربات را نمی‌دهد؛ یک سوپرگروه بسازید، Topics را فعال کنید، ربات را ادمین کنید و داخلش <code>/setup_group</code> بزنید تا ۳ بخش خودکار ساخته شوند.</i>",
	}
	kb := [][]map[string]string{
		{btnS("➕ اتصال گروه با آیدی (-100...)", "ab:grp:setid", "primary", colOn)},
		{btn("ارسال رونوشت پی‌وی: "+boolBadge(db.BoolVal(st.OpsGroupSendDM, true)), "ab:grp:dm")},
	}
	if st.OpsGroupChatID != 0 {
		kb = append(kb,
			[]map[string]string{
				btnS("🔔 تست هر ۳ بخش", "ab:grp:test", "success", colOn),
				btn("↻ ساخت مجدد ۳ بخش", "ab:grp:recreate"),
			},
			[]map[string]string{btnS("🗑 قطع اتصال گروه", "ab:grp:clear", "danger", colOn)},
		)
	}
	kb = append(kb, []map[string]string{btn("‹ تنظیمات ربات‌ها", "ab:set"), btn("‹ منوی ربات ادمین", "ab:home")})
	b.render(token, uid, msgID, b.formatCard(st, "گروه چندبخشی (پشتیبانی · رسیدها · بکاپ‌ها)", lines), kb)
}

func (b *Bot) handleAdminOpsGroupWizardInput(token string, u *db.User, w *adminWizard, text string, st db.Settings) {
	uid := u.ID
	clean := normalizeDigits(strings.TrimSpace(text))
	cid, err := strconv.ParseInt(clean, 10, 64)
	if err != nil || cid >= 0 {
		b.render(token, uid, w.MenuMsgID, "✕ آیدی گروه معتبر نیست (باید با <code>-100</code> شروع شود؛ مثلاً <code>-1001234567890</code>). دوباره ارسال کنید:", [][]map[string]string{{btn("× انصراف", "ab:grp")}})
		return
	}
	b.setAdminWiz(uid, nil)
	res, serr := b.SetupOpsGroupTopics(cid, false)
	if serr != nil {
		b.render(token, uid, w.MenuMsgID, "✕ "+esc(serr.Error()), [][]map[string]string{{btn("‹ بازگشت", "ab:grp")}})
		return
	}
	b.render(token, uid, w.MenuMsgID,
		fmt.Sprintf("✓ <b>گروه چندبخشی متصل و ۳ بخش ساخته شد!</b>\n▪ 💬 پشتیبانی: <code>#%d</code>\n▪ 🧾 رسیدها: <code>#%d</code>\n▪ 💾 بکاپ‌ها: <code>#%d</code>",
			res.SupportTopicID, res.ReceiptsTopicID, res.BackupTopicID),
		[][]map[string]string{{btn("‹ مدیریت گروه", "ab:grp")}})
}
