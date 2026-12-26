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
	now := time.Now().Unix()
	g.SeenAt = now
	list := b.ListDetectedGroups(false)
	// Throttle DB writes when group metadata is unchanged and recently seen (10 min).
	for _, item := range list {
		if item.ChatID == g.ChatID {
			if now-item.SeenAt < 600 && item.Title == g.Title && item.ChatType == g.ChatType &&
				item.IsForum == g.IsForum && item.IsAdmin == g.IsAdmin && item.CanManageTopics == g.CanManageTopics {
				return
			}
			break
		}
	}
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
		st := b.store.GetBotSettings(b.botID)
		if st.OpsGroupChatID == chatID {
			st.OpsGroupChatID = 0
			st.TopicSupportID = 0
			st.TopicReceiptsID = 0
			st.TopicBackupID = 0
			st.OpsTopics = nil
			_ = b.store.SaveBotSettings(b.botID, st)
		}
		return
	}
	from, _ := mcm["from"].(map[string]any)
	fromIDF, _ := from["id"].(float64)
	fromID := int64(fromIDF)
	if !b.isSuperAdminUser(fromID, st) {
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
	if isAdmin && canManageTopics && isForum && st.OpsGroupChatID == 0 {
		res, err := b.SetupOpsGroupTopics(chatID, false)
		if err == nil {
			b.SendMessage(fromID, fmt.Sprintf(
				"✓ <b>گروه «%s» به‌صورت خودکار متصل و %d بخش (تاپیک) ساخته شد!</b>\n────────────────────\n▪ 📢 اطلاع‌رسانی (ارسال همگانی): <code>#%d</code>\n▪ 🧾 رسیدها: <code>#%d</code>\n▪ 🤖 بکاپ ربات: <code>#%d</code> | 🖥 بکاپ پنل: <code>#%d</code>\n<i>بخش‌های گزارش خرید، خدمات، تست، مالی، پورسانت‌ها، خطاها، شبانه، هشدارها و سایر نیز فعال شدند. هر پیامی در بخش «اطلاع‌رسانی» بفرستید برای همه کاربران ارسال می‌شود.</i>",
				esc(title), len(res.Topics), res.Topics["announcements"], res.ReceiptsTopicID, res.Topics["backup_bot"], res.Topics["backup_panel"],
			))
		}
		return
	}
	if isAdmin && !isForum {
		b.SendMessage(fromID, fmt.Sprintf(
			"ℹ️ گروه <b>«%s»</b> شناسایی شد!\nبرای ساخت خودکار ۱۳ بخش گزارش و مدیریت، در تنظیمات همین گروه گزینه <b>Topics (موضوعات)</b> را روشن کنید و سپس روی دکمه اتصال بزنید.",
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
		"✓ <b>گروه «%s» متصل و %d بخش خودکار ساخته شد!</b>\n────────────────────\n▪ 📢 اطلاع‌رسانی (ارسال همگانی): <code>#%d</code>\n▪ 🧾 رسیدها: <code>#%d</code> | 🤖 بکاپ ربات: <code>#%d</code> | 🖥 بکاپ پنل: <code>#%d</code>\n<i>هر پیامی که در بخش «📢 اطلاع‌رسانی» تایپ یا ارسال کنید، مستقیم برای تمام کاربران ربات فرستاده می‌شود.</i>",
		esc(res.Title), len(res.Topics), res.Topics["announcements"], res.ReceiptsTopicID, res.Topics["backup_bot"], res.Topics["backup_panel"],
	), [][]map[string]string{{btn("‹ مدیریت گروه چندبخشی", "ab:grp")}})
}

type OpsTopicDef struct {
	Key   string `json:"key"`
	Name  string `json:"name"`
	Color int    `json:"color"`
}

// OpsTopicDefs defines all dedicated Forum Topics in the unified Telegram management group.
// Support goes directly to the support username PV (not into the group).
// Typing inside the "announcements" topic broadcasts directly to all bot users!
var OpsTopicDefs = []OpsTopicDef{
	{Key: "announcements", Name: "📢 اطلاع‌رسانی (ارسال همگانی)", Color: 0xFF93B2},
	{Key: "receipts", Name: "🧾 رسیدهای ارسال شده", Color: 0xFFD67E},
	{Key: "backup_bot", Name: "🤖 بکاپ ربات", Color: 0x8EEE98},
	{Key: "backup_panel", Name: "🖥 بکاپ پنل", Color: 0x6FB9F0},
	{Key: "purchases", Name: "🛍️ گزارش‌های خرید", Color: 0x8EEE98},
	{Key: "services", Name: "📌 گزارش خرید خدمات", Color: 0xCB86DB},
	{Key: "trials", Name: "🔑 گزارش اکانت تست", Color: 0xFFD67E},
	{Key: "finance", Name: "💰 گزارش مالی", Color: 0x8EEE98},
	{Key: "referrals", Name: "🎁 گزارش پورسانت‌ها", Color: 0xFB6F5F},
	{Key: "errors", Name: "❌ گزارش خطاها", Color: 0xFB6F5F},
	{Key: "nightly", Name: "🌙 گزارش شبانه", Color: 0xFF93B2},
	{Key: "notices", Name: "🔔 گزارش هشدارها", Color: 0x6FB9F0},
	{Key: "other", Name: "⚙️ سایر گزارشات", Color: 0xCB86DB},
}

func (b *Bot) TopicID(st db.Settings, key string) int64 {
	if st.OpsTopics != nil {
		if tid := st.OpsTopics[key]; tid > 0 {
			return tid
		}
	}
	switch key {
	case "support":
		return st.TopicSupportID
	case "receipts":
		return st.TopicReceiptsID
	case "backup_bot", "backup_panel", "backup":
		return st.TopicBackupID
	}
	return 0
}

// LogOpsTopic asynchronously posts a formatted HTML log message into the given Ops Group Forum Topic.
func (b *Bot) LogOpsTopic(key, html string) {
	st := b.settings()
	if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" || st.OpsGroupChatID == 0 {
		return
	}
	tid := b.TopicID(st, key)
	if tid <= 0 {
		return
	}
	tok := st.BotToken
	cid := st.OpsGroupChatID
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[bot#%d] recovered panic in LogOpsTopic(%s): %v", b.botID, key, r)
			}
		}()
		_, _ = b.sendTopicMessage(tok, cid, tid, html, nil)
	}()
}

type OpsGroupResult struct {
	ChatID          int64            `json:"chat_id"`
	Title           string           `json:"title"`
	SupportTopicID  int64            `json:"support_topic_id"`
	ReceiptsTopicID int64            `json:"receipts_topic_id"`
	BackupTopicID   int64            `json:"backup_topic_id"`
	Topics          map[string]int64 `json:"topics"`
	CreatedCount    int              `json:"created_count"`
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

	topics := map[string]int64{}
	if st.OpsGroupChatID == chatID {
		for k, v := range st.OpsTopics {
			if v > 0 {
				topics[k] = v
			}
		}
		if topics["receipts"] <= 0 && st.TopicReceiptsID > 0 {
			topics["receipts"] = st.TopicReceiptsID
		}
		if topics["backup_bot"] <= 0 && st.TopicBackupID > 0 {
			topics["backup_bot"] = st.TopicBackupID
		}
	}

	out := &OpsGroupResult{
		ChatID: chatID,
		Title:  title,
		Topics: topics,
	}

	for _, def := range OpsTopicDefs {
		if !forceRecreate && topics[def.Key] > 0 {
			continue
		}
		tid, cerr := b.createForumTopic(token, chatID, def.Name, def.Color)
		if cerr != nil {
			if out.CreatedCount == 0 {
				return nil, fmt.Errorf("ساخت تاپیک %s ناموفق بود (دسترسی Manage Topics را چک کنید): %w", def.Name, cerr)
			}
			log.Printf("[bot#%d] createForumTopic(%s) failed: %v", b.botID, def.Key, cerr)
			continue
		}
		topics[def.Key] = tid
		out.CreatedCount++
		if def.Key == "announcements" {
			_, _ = b.sendTopicMessage(token, chatID, tid,
				"✓ <b>بخش اطلاع‌رسانی همگانی (Announcement) متصل شد</b>\n<i>هر پیام (متن، عکس، ویدیو یا فایل) که ادمین در این بخش ارسال کند، بلافاصله برای تمام کاربران ربات فرستاده می‌شود.\n(پیام‌های شروع‌شده با / یا Reply به پیام‌های قبلی ارسال همگانی نمی‌شوند.)</i>", nil)
		}
		time.Sleep(260 * time.Millisecond)
	}

	out.SupportTopicID = 0
	out.ReceiptsTopicID = topics["receipts"]
	out.BackupTopicID = topics["backup_bot"]
	if out.BackupTopicID <= 0 {
		out.BackupTopicID = topics["backup_panel"]
	}

	st.OpsGroupChatID = out.ChatID
	st.TopicSupportID = 0
	st.TopicReceiptsID = out.ReceiptsTopicID
	st.TopicBackupID = out.BackupTopicID
	delete(topics, "support")
	st.OpsTopics = topics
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
		key  string
		name string
	}{
		{"announcements", "📢 تست اتصال بخش اطلاع‌رسانی همگانی — آماده ارسال (هر پیام ادمین اینجا برای همه کاربران می‌رود)"},
		{"receipts", "🧾 تست اتصال بخش رسیدها — OK"},
		{"backup_bot", "🤖 تست اتصال بخش بکاپ ربات — OK"},
		{"backup_panel", "🖥 تست اتصال بخش بکاپ پنل — OK"},
		{"other", "⚙️ تست اتصال گروه گزارشات — همه بخش‌ها آماده هستند ✓"},
	}
	for _, c := range checks {
		tid := b.TopicID(st, c.key)
		if tid <= 0 {
			continue
		}
		if _, err := b.sendTopicMessage(token, st.OpsGroupChatID, tid, c.name, nil); err != nil {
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
	supTid := b.TopicID(st, "support")
	if st.OpsGroupChatID == 0 || supTid <= 0 || tid <= 0 || u == nil {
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
	mid, err := b.sendTopicMessage(token, st.OpsGroupChatID, supTid, card, nil)
	if err != nil {
		log.Printf("[bot#%d] send support ticket #%d to ops group failed: %v", b.botID, tid, err)
		return
	}
	if mid > 0 {
		_ = b.store.SetTicketGroupMsg(tid, st.OpsGroupChatID, mid)
	}
}

func (b *Bot) NotifyTicketReply(tk *db.Ticket, reply string) {
	// Support is handled directly via support PV (not posted to Ops Group).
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
				"✓ <b>گروه چندبخشی با موفقیت راه‌اندازی شد! (%d بخش فعال)</b>\n"+
					"────────────────────\n"+
					"▪ شناسه گروه: <code>%d</code>\n"+
					"▪ 📢 اطلاع‌رسانی (ارسال همگانی): <code>#%d</code>\n"+
					"▪ 🧾 رسیدها: <code>#%d</code> | 🤖 بکاپ ربات: <code>#%d</code> | 🖥 بکاپ پنل: <code>#%d</code>\n\n"+
					"<i>همه بخش‌های گزارشات متصل شدند. هر پیامی که ادمین در بخش «📢 اطلاع‌رسانی» بفرستد مستقیم به تمام کاربران ارسال می‌شود.</i>",
				len(res.Topics), res.ChatID, res.Topics["announcements"], res.ReceiptsTopicID, res.Topics["backup_bot"], res.Topics["backup_panel"],
			)
		}
		_, _, _ = b.tgAPI(token, "sendMessage", reply, 15*time.Second)
		return
	}

	// Announcement topic direct broadcast: any text/media posted by an authorized admin here goes to ALL bot users!
	annTid := b.TopicID(st, "announcements")
	if st.OpsGroupChatID == 0 || chatID != st.OpsGroupChatID || annTid <= 0 || threadID != annTid || msgID <= 0 {
		return
	}
	if isBot, _ := from["is_bot"].(bool); isBot {
		return
	}
	if strings.HasPrefix(text, "/") {
		return
	}
	// In Telegram Forum Topics, normal messages carry reply_to_message pointing to the topic root (message_id == threadID).
	// Skip ONLY genuine replies to another message inside the topic so admins can chat/reply without triggering broadcast.
	if rpl, ok := msg["reply_to_message"].(map[string]any); ok {
		rplIDF, _ := rpl["message_id"].(float64)
		rplID := int64(rplIDF)
		if rplID > 0 && rplID != threadID && rpl["forum_topic_created"] == nil {
			return
		}
	}
	hasContent := text != "" || msg["caption"] != nil || msg["photo"] != nil || msg["video"] != nil ||
		msg["document"] != nil || msg["audio"] != nil || msg["voice"] != nil || msg["animation"] != nil ||
		msg["sticker"] != nil || msg["poll"] != nil
	if !hasContent {
		return
	}
	admOp, isOp := b.resolveAdminOperator(uid, st)
	admObj, isAdm := b.resolveAdmin(uid, st)
	canBcast := isSuper ||
		(isOp && admOp != nil && (admOp.SuperAdmin || admOp.CanBroadcast)) ||
		(isAdm && admObj != nil && (admObj.SuperAdmin || admObj.CanBroadcast))
	if !canBcast {
		return
	}
	actorName := ""
	if admOp != nil && strings.TrimSpace(admOp.Name) != "" {
		actorName = admOp.Name
	} else if admObj != nil && strings.TrimSpace(admObj.Name) != "" {
		actorName = admObj.Name
	} else if fn, _ := from["first_name"].(string); strings.TrimSpace(fn) != "" {
		actorName = strings.TrimSpace(fn)
	} else {
		actorName = strconv.FormatInt(uid, 10)
	}
	// Require explicit 1-click confirmation before broadcasting to all users to prevent accidental/album storms.
	colOn := db.BoolVal(st.ColoredButtons, true)
	totalUsers := len(b.store.ListAllUserIDs(b.botID))
	if totalUsers == 0 {
		_, _, _ = b.tgAPI(token, "sendMessage", map[string]any{
			"chat_id":             chatID,
			"message_thread_id":   threadID,
			"reply_to_message_id": msgID,
			"parse_mode":          "HTML",
			"text":                "ℹ️ هنوز هیچ کاربری در ربات ثبت نشده است.",
		}, 10*time.Second)
		return
	}
	confirmKB := [][]map[string]string{{
		btnS(fmt.Sprintf("✓ ارسال همگانی به %d کاربر", totalUsers), fmt.Sprintf("mb:bcast:go:%d:%d", threadID, msgID), "success", colOn),
		btnS("× لغو", "mb:bcast:no", "danger", colOn),
	}}
	_, _, _ = b.tgAPI(token, "sendMessage", map[string]any{
		"chat_id":             chatID,
		"message_thread_id":   threadID,
		"reply_to_message_id": msgID,
		"parse_mode":          "HTML",
		"text":                fmt.Sprintf("📢 <b>تایید ارسال همگانی</b>\n▪ فرستنده: <b>%s</b> | گیرندگان: <b>%d کاربر</b>\n<i>برای شروع ارسال، دکمه زیر را بزنید:</i>", esc(actorName), totalUsers),
		"reply_markup":        map[string]any{"inline_keyboard": marshalKeyboard(confirmKB)},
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
			"text":         "<b>📂 انتخاب مستقیم گروه از تلگرام</b>\n────────────────────\nروی دکمه پایین صفحه بزنید و سوپرگروهی که گزینه <b>Topics</b> آن روشن است را انتخاب کنید تا ۱۳ بخش مدیریت و گزارشات خودکار ساخته شوند (بدون نیاز به آیدی عددی!):",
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
			fmt.Sprintf("✓ <b>گروه «%s» متصل و %d بخش فعال شد!</b>\n▪ 📢 اطلاع‌رسانی (ارسال همگانی): <code>#%d</code>\n▪ 🧾 رسیدها: <code>#%d</code> | 🤖 بکاپ ربات: <code>#%d</code> | 🖥 بکاپ پنل: <code>#%d</code>",
				esc(res.Title), len(res.Topics), res.Topics["announcements"], res.ReceiptsTopicID, res.Topics["backup_bot"], res.Topics["backup_panel"]),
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
		res, err := b.SetupOpsGroupTopics(st.OpsGroupChatID, false)
		if err != nil {
			b.render(token, uid, msgID, "✕ "+esc(err.Error()), [][]map[string]string{{btn("‹ بازگشت", "ab:grp")}})
			return true
		}
		b.render(token, uid, msgID,
			fmt.Sprintf("✓ همگام‌سازی کامل شد! (%d بخش جدید ساخته شد، جمعاً %d بخش فعال).", res.CreatedCount, len(res.Topics)),
			[][]map[string]string{{btn("‹ مدیریت گروه", "ab:grp")}})
	case data == "ab:grp:test":
		if err := b.TestOpsGroupTopics(); err != nil {
			b.render(token, uid, msgID, "✕ خطای تست: <code>"+esc(err.Error())+"</code>", [][]map[string]string{{btn("‹ بازگشت", "ab:grp")}})
			return true
		}
		b.render(token, uid, msgID, "✓ پیام تست به بخش‌های گروه ارسال شد.", [][]map[string]string{{btn("‹ مدیریت گروه", "ab:grp")}})
	case data == "ab:grp:dm":
		st.OpsGroupSendDM = db.BoolPtr(!db.BoolVal(st.OpsGroupSendDM, true))
		_ = b.saveBotSettingsAndRefresh(st)
		b.showAdminOpsGroupMenu(token, uid, msgID, st)
	case data == "ab:grp:clear":
		oldCID := st.OpsGroupChatID
		st.OpsGroupChatID = 0
		st.TopicSupportID = 0
		st.TopicReceiptsID = 0
		st.TopicBackupID = 0
		st.OpsTopics = nil
		_ = b.saveBotSettingsAndRefresh(st)
		if oldCID < 0 {
			b.removeDetectedGroup(oldCID)
		}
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
	activeTopics := 0
	for _, def := range OpsTopicDefs {
		if b.TopicID(st, def.Key) > 0 {
			activeTopics++
		}
	}
	lines := []string{
		"▪ وضعیت گروه: <b>" + statusLine + "</b>",
		fmt.Sprintf("▪ بخش‌های فعال: <b>%d از %d تاپیک</b> (اطلاع‌رسانی همگانی، رسیدها، بکاپ ربات/پنل، خرید، خدمات، تست، مالی، پورسانت، خطاها، شبانه، هشدارها، سایر)", activeTopics, len(OpsTopicDefs)),
		fmt.Sprintf("▪ ارسال رونوشت رسید به پی‌وی ادمین مالی: <b>%s</b>", boolBadge(db.BoolVal(st.OpsGroupSendDM, true))),
		"<i>هر پیامی در بخش «📢 اطلاع‌رسانی» تایپ کنید مستقیم برای همه کاربران ارسال می‌شود. پشتیبانی نیز مستقیم به پی‌وی پشتیبان وصل است.</i>",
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
				btnS("🔔 تست بخش‌ها", "ab:grp:test", "success", colOn),
				btn("↻ تکمیل/ساخت ۱۳ بخش", "ab:grp:recreate"),
			},
			[]map[string]string{btnS("🗑 قطع اتصال گروه", "ab:grp:clear", "danger", colOn)},
		)
	}
	kb = append(kb,
		[]map[string]string{btn("✏️ ورود دستی آیدی (اختیاری)", "ab:grp:setid")},
		[]map[string]string{btn("‹ تنظیمات ربات‌ها", "ab:set"), btn("‹ منوی ربات ادمین", "ab:home")},
	)
	b.render(token, uid, msgID, b.formatCard(st, "گروه چندبخشی گزارشات و مدیریت", lines), kb)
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
		fmt.Sprintf("✓ <b>گروه چندبخشی متصل و %d بخش فعال شد!</b>\n▪ 📢 اطلاع‌رسانی (ارسال همگانی): <code>#%d</code>\n▪ 🧾 رسیدها: <code>#%d</code> | 🤖 بکاپ ربات: <code>#%d</code> | 🖥 بکاپ پنل: <code>#%d</code>",
			len(res.Topics), res.Topics["announcements"], res.ReceiptsTopicID, res.Topics["backup_bot"], res.Topics["backup_panel"]),
		[][]map[string]string{{btn("‹ مدیریت گروه", "ab:grp")}})
}
