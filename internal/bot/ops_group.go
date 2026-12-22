package bot

import (
	"encoding/json"
	"fmt"
	"log"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
)

type DetectedOpsGroup struct {
	ChatID          int64  `json:"chat_id"`
	Title           string `json:"title"`
	ChatType        string `json:"chat_type"`
	IsForum         bool   `json:"is_forum"`
	IsAdmin         bool   `json:"is_admin"`
	CanManageTopics bool   `json:"can_manage_topics"`
	SeenAt          int64  `json:"seen_at"`
}

func (b *Bot) detectedGroupsKey() string {
	return fmt.Sprintf("detected_ops_groups_bot_%d", b.botID)
}

func (b *Bot) ListDetectedGroups(refresh bool) []DetectedOpsGroup {
	raw := b.store.GetSettingRaw(b.detectedGroupsKey())
	var list []DetectedOpsGroup
	if raw != "" {
		_ = json.Unmarshal([]byte(raw), &list)
	}
	st := b.settings()
	if st.OpsGroupChatID < 0 {
		found := false
		for _, g := range list {
			if g.ChatID == st.OpsGroupChatID {
				found = true
				break
			}
		}
		if !found {
			list = append([]DetectedOpsGroup{{ChatID: st.OpsGroupChatID, Title: "گروه متصل فعلی", ChatType: "supergroup", IsForum: true, IsAdmin: true, CanManageTopics: true, SeenAt: time.Now().Unix()}}, list...)
		}
	}
	if refresh && strings.TrimSpace(st.BotToken) != "" && len(list) > 0 {
		changed := false
		for i := range list {
			res, _, err := b.tgAPI(st.BotToken, "getChat", map[string]any{"chat_id": list[i].ChatID}, 8*time.Second)
			if err != nil {
				continue
			}
			if ch, ok := res["result"].(map[string]any); ok {
				if t, _ := ch["title"].(string); strings.TrimSpace(t) != "" {
					list[i].Title = strings.TrimSpace(t)
				}
				if ct, _ := ch["type"].(string); ct != "" {
					list[i].ChatType = ct
				}
				list[i].IsForum, _ = ch["is_forum"].(bool)
				changed = true
			}
		}
		if changed {
			if bts, merr := json.Marshal(list); merr == nil {
				_ = b.store.SetSettingRaw(b.detectedGroupsKey(), string(bts))
			}
		}
	}
	return list
}

func (b *Bot) recordDetectedGroup(g DetectedOpsGroup) {
	if g.ChatID >= 0 {
		return
	}
	if strings.TrimSpace(g.Title) == "" {
		g.Title = fmt.Sprintf("گروه %d", g.ChatID)
	}
	g.SeenAt = time.Now().Unix()
	list := b.ListDetectedGroups(false)
	out := make([]DetectedOpsGroup, 0, len(list)+1)
	out = append(out, g)
	for _, item := range list {
		if item.ChatID == g.ChatID {
			continue
		}
		out = append(out, item)
		if len(out) >= 12 {
			break
		}
	}
	if bts, err := json.Marshal(out); err == nil {
		_ = b.store.SetSettingRaw(b.detectedGroupsKey(), string(bts))
	}
}

func (b *Bot) removeDetectedGroup(chatID int64) {
	list := b.ListDetectedGroups(false)
	out := make([]DetectedOpsGroup, 0, len(list))
	for _, item := range list {
		if item.ChatID != chatID {
			out = append(out, item)
		}
	}
	if bts, err := json.Marshal(out); err == nil {
		_ = b.store.SetSettingRaw(b.detectedGroupsKey(), string(bts))
	}
}

func (b *Bot) opsGroupAddURL() string {
	b.mu.Lock()
	uname := strings.TrimPrefix(strings.TrimSpace(b.botUsername), "@")
	b.mu.Unlock()
	if uname == "" {
		if bi, err := b.store.GetBot(b.botID, false); err == nil && bi != nil {
			uname = strings.TrimPrefix(strings.TrimSpace(bi.BotUsername), "@")
		}
	}
	if uname == "" {
		return ""
	}
	return fmt.Sprintf("https://t.me/%s?startgroup=mbot_ops&admin=manage_topics+delete_messages+pin_messages+invite_users", uname)
}

func (b *Bot) isSuperAdminUser(uid int64, st db.Settings) bool {
	if uid <= 0 {
		return false
	}
	if admOp, isOp := b.resolveAdminOperator(uid, st); isOp && admOp != nil && admOp.SuperAdmin {
		return true
	}
	if admObj, isAdm := b.resolveAdmin(uid, st); isAdm && admObj != nil && admObj.SuperAdmin {
		return true
	}
	return false
}

// handleMyChatMember automatically detects when the bot is added to or promoted in a Telegram group/supergroup.
// If a SuperAdmin adds/promotes it with Manage Topics in a Forum supergroup, it auto-creates the 3 topics immediately!
func (b *Bot) handleMyChatMember(token string, st db.Settings, mcm map[string]any) {
	chat, _ := mcm["chat"].(map[string]any)
	chatIDF, _ := chat["id"].(float64)
	chatID := int64(chatIDF)
	chatType, _ := chat["type"].(string)
	if chatID >= 0 || (chatType != "group" && chatType != "supergroup") {
		return
	}
	title, _ := chat["title"].(string)
	ncm, _ := mcm["new_chat_member"].(map[string]any)
	status, _ := ncm["status"].(string)
	if status == "left" || status == "kicked" {
		b.removeDetectedGroup(chatID)
		return
	}
	isAdmin := status == "administrator" || status == "creator"
	canManageTopics, _ := ncm["can_manage_topics"].(bool)
	if status == "creator" {
		canManageTopics = true
	}
	isForum := false
	if res, _, err := b.tgAPI(token, "getChat", map[string]any{"chat_id": chatID}, 8*time.Second); err == nil {
		if ch, ok := res["result"].(map[string]any); ok {
			isForum, _ = ch["is_forum"].(bool)
			if t, _ := ch["title"].(string); strings.TrimSpace(t) != "" {
				title = strings.TrimSpace(t)
			}
			if ct, _ := ch["type"].(string); ct != "" {
				chatType = ct
			}
		}
	}
	b.recordDetectedGroup(DetectedOpsGroup{
		ChatID:          chatID,
		Title:           title,
		ChatType:        chatType,
		IsForum:         isForum,
		IsAdmin:         isAdmin,
		CanManageTopics: canManageTopics,
	})

	from, _ := mcm["from"].(map[string]any)
	fromIDF, _ := from["id"].(float64)
	fromID := int64(fromIDF)
	if !b.isSuperAdminUser(fromID, st) {
		return
	}
	if isAdmin && canManageTopics && isForum && st.OpsGroupChatID == 0 {
		res, err := b.SetupOpsGroupTopics(chatID, false)
		if err == nil {
			b.SendMessage(fromID, fmt.Sprintf(
				"✓ <b>گروه «%s» به‌صورت خودکار متصل شد!</b>\n────────────────────\n▪ 💬 پشتیبانی: <code>#%d</code>\n▪ 🧾 رسیدهای ارسال شده: <code>#%d</code>\n▪ 💾 بکاپ‌ها: <code>#%d</code>",
				esc(title), res.SupportTopicID, res.ReceiptsTopicID, res.BackupTopicID,
			))
		}
		return
	}
	if isAdmin && !isForum {
		b.SendMessage(fromID, fmt.Sprintf(
			"ℹ️ گروه <b>«%s»</b> شناسایی شد!\nبرای ساخت ۳ بخش (پشتیبانی/رسیدها/بکاپ‌ها)، در تنظیمات همین گروه گزینه <b>Topics (موضوعات)</b> را روشن کنید و سپس در پنل یا ربات ادمین روی دکمه <b>«اتصال و ساخت ۳ بخش»</b> بزنید.",
			esc(title),
		))
	}
}

// handleChatShared handles Telegram's native request_chat picker response from Admin Bot.
func (b *Bot) handleChatShared(token string, u *db.User, st db.Settings, shared map[string]any) {
	if !b.isSuperAdminUser(u.ID, st) {
		return
	}
	cidF, _ := shared["chat_id"].(float64)
	chatID := int64(cidF)
	title, _ := shared["title"].(string)
	if chatID >= 0 {
		return
	}
	b.recordDetectedGroup(DetectedOpsGroup{
		ChatID:   chatID,
		Title:    title,
		ChatType: "supergroup",
		IsForum:  true,
		IsAdmin:  true,
	})
	res, err := b.SetupOpsGroupTopics(chatID, false)
	if err != nil {
		b.sendKB(token, u.ID, "✕ "+esc(err.Error())+"\n\n<i>گروه در لیست ذخیره شد؛ پس از روشن کردن Topics و ادمین کردن ربات، از دکمه زیر بزنید:</i>", [][]map[string]string{
			{btn("↻ تلاش مجدد اتصال این گروه", fmt.Sprintf("ab:grp:use:%d", chatID))},
			{btn("‹ مدیریت گروه چندبخشی", "ab:grp")},
		})
		return
	}
	b.sendKB(token, u.ID, fmt.Sprintf(
		"✓ <b>گروه «%s» متصل و ۳ بخش خودکار ساخته شد!</b>\n────────────────────\n▪ 💬 پشتیبانی: <code>#%d</code>\n▪ 🧾 رسیدهای ارسال شده: <code>#%d</code>\n▪ 💾 بکاپ‌ها: <code>#%d</code>",
		esc(res.Title), res.SupportTopicID, res.ReceiptsTopicID, res.BackupTopicID,
	), [][]map[string]string{{btn("‹ مدیریت گروه چندبخشی", "ab:grp")}})
}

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

	// Always remember any group where a SuperAdmin interacts so it shows up in 1-click picker!
	isSuper := b.isSuperAdminUser(uid, st)
	if isSuper {
		title, _ := chat["title"].(string)
		chatType, _ := chat["type"].(string)
		isForum, _ := chat["is_forum"].(bool)
		b.recordDetectedGroup(DetectedOpsGroup{
			ChatID:   chatID,
			Title:    title,
			ChatType: chatType,
			IsForum:  isForum,
		})
	}

	// Command: /setup_group, /setgroup, or /start@bot mbot_ops (sent automatically by 1-click ?startgroup=mbot_ops link!)
	isStartOps := strings.HasPrefix(lower, "/start") && strings.Contains(lower, "mbot_ops")
	if strings.HasPrefix(lower, "/setup_group") || strings.HasPrefix(lower, "/setgroup") || isStartOps {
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
	switch {
	case data == "ab:grp":
		b.showAdminOpsGroupMenu(token, uid, msgID, st)
	case data == "ab:grp:pick":
		// Native Telegram Reply Keyboard with request_chat (opens built-in Supergroup+Topics picker!)
		kb := map[string]any{
			"keyboard": [][]map[string]any{
				{{
					"text": "📂 انتخاب سوپرگروه (با Topics فعال)",
					"request_chat": map[string]any{
						"request_id":      7701,
						"chat_is_channel": false,
						"chat_is_forum":   true,
						"user_administrator_rights": map[string]any{
							"can_manage_chat": true,
						},
						"bot_administrator_rights": map[string]any{
							"can_manage_chat":     true,
							"can_manage_topics":   true,
							"can_delete_messages": true,
						},
					},
				}},
			},
			"resize_keyboard":   true,
			"one_time_keyboard": true,
		}
		_, _, _ = b.tgAPI(token, "sendMessage", map[string]any{
			"chat_id":      uid,
			"text":         "<b>📂 انتخاب مستقیم گروه از تلگرام</b>\n────────────────────\nروی دکمه پایین صفحه بزنید و سوپرگروهی که گزینه <b>Topics</b> آن روشن است را انتخاب کنید تا ۳ بخش خودکار ساخته شوند (بدون نیاز به آیدی عددی!):",
			"parse_mode":   "HTML",
			"reply_markup": kb,
		}, 12*time.Second)
	case strings.HasPrefix(data, "ab:grp:use:"):
		cid, _ := strconv.ParseInt(strings.TrimPrefix(data, "ab:grp:use:"), 10, 64)
		res, err := b.SetupOpsGroupTopics(cid, false)
		if err != nil {
			b.render(token, uid, msgID, "✕ "+esc(err.Error()), [][]map[string]string{{btn("‹ بازگشت", "ab:grp")}})
			return true
		}
		b.render(token, uid, msgID,
			fmt.Sprintf("✓ <b>گروه «%s» متصل و ۳ بخش ساخته شد!</b>\n▪ 💬 پشتیبانی: <code>#%d</code>\n▪ 🧾 رسیدها: <code>#%d</code>\n▪ 💾 بکاپ‌ها: <code>#%d</code>", esc(res.Title), res.SupportTopicID, res.ReceiptsTopicID, res.BackupTopicID),
			[][]map[string]string{{btn("‹ مدیریت گروه", "ab:grp")}})
	case data == "ab:grp:setid":
		b.setAdminWiz(uid, &adminWizard{Step: "adm_grp_id", MenuMsgID: msgID})
		b.render(token, uid, msgID,
			"<b>🗂 ورود دستی آیدی گروه</b>\n────────────────────\nآیدی عددی سوپرگروه (مثلاً <code>-1001234567890</code>) را بفرستید:",
			[][]map[string]string{{btn("× انصراف", "ab:grp")}})
	case data == "ab:grp:recreate":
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
	case data == "ab:grp:test":
		if err := b.TestOpsGroupTopics(); err != nil {
			b.render(token, uid, msgID, "✕ خطای تست: <code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", "ab:grp")}})
			return true
		}
		b.render(token, uid, msgID, "✓ پیام تست به هر ۳ بخش گروه ارسال شد.", [][]map[string]string{{btn("‹ مدیریت گروه", "ab:grp")}})
	case data == "ab:grp:dm":
		st.OpsGroupSendDM = db.BoolPtr(!db.BoolVal(st.OpsGroupSendDM, true))
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminOpsGroupMenu(token, uid, msgID, st)
	case data == "ab:grp:clear":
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
		"<i>نیازی به پیدا کردن آیدی عددی نیست! روی دکمه اول بزنید تا مستقیم از داخل تلگرام گروه را انتخاب کنید و ۳ بخش خودکار ساخته شوند.</i>",
	}
	var kb [][]map[string]string
	if addURL := b.opsGroupAddURL(); addURL != "" {
		kb = append(kb, []map[string]string{ubtnS("➕ افزودن ربات به گروه (اتصال خودکار)", addURL, "primary", colOn)})
	}
	kb = append(kb, []map[string]string{btnS("📂 انتخاب مستقیم گروه از لیست تلگرام", "ab:grp:pick", "success", colOn)})
	for _, g := range b.ListDetectedGroups(false) {
		if g.ChatID == st.OpsGroupChatID {
			continue
		}
		tag := ""
		if g.IsForum {
			tag = " ✓"
		}
		kb = append(kb, []map[string]string{
			btn(fmt.Sprintf("📁 اتصال به «%s»%s", truncateRunes(g.Title, 26), tag), fmt.Sprintf("ab:grp:use:%d", g.ChatID)),
		})
	}
	kb = append(kb, []map[string]string{btn("ارسال رونوشت پی‌وی: "+boolBadge(db.BoolVal(st.OpsGroupSendDM, true)), "ab:grp:dm")})
	if st.OpsGroupChatID != 0 {
		kb = append(kb,
			[]map[string]string{
				btnS("🔔 تست هر ۳ بخش", "ab:grp:test", "success", colOn),
				btn("↻ ساخت مجدد ۳ بخش", "ab:grp:recreate"),
			},
			[]map[string]string{btnS("🗑 قطع اتصال گروه", "ab:grp:clear", "danger", colOn)},
		)
	}
	kb = append(kb,
		[]map[string]string{btn("✏️ ورود دستی آیدی (اختیاری)", "ab:grp:setid")},
		[]map[string]string{btn("‹ تنظیمات ربات‌ها", "ab:set"), btn("‹ منوی ربات ادمین", "ab:home")},
	)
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
