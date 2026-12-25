package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/htzserv/MBot/internal/bot"
	"github.com/htzserv/MBot/internal/db"
)

func (s *Server) handleGetOpsGroup(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	bStat := s.bots.Status(botID)
	refresh := r.URL.Query().Get("refresh") == "1"
	writeJSON(w, 200, map[string]any{
		"ok":                true,
		"bot_id":            botID,
		"bot_username":      bStat.BotUsername,
		"add_to_group_url":  s.bots.OpsGroupAddURL(botID),
		"detected_groups":   s.bots.ListDetectedGroups(botID, refresh),
		"ops_group_chat_id": st.OpsGroupChatID,
		"topic_support_id":  st.TopicSupportID,
		"topic_receipts_id": st.TopicReceiptsID,
		"topic_backup_id":   st.TopicBackupID,
		"ops_topics":        st.OpsTopics,
		"topic_defs":        bot.OpsTopicDefs,
		"ops_group_send_dm": db.BoolVal(st.OpsGroupSendDM, true),
	})
}

func (s *Server) handleSetupOpsGroup(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	var req struct {
		ChatID        int64 `json:"chat_id"`
		ForceRecreate bool  `json:"force_recreate"`
		SendDM        *bool `json:"ops_group_send_dm"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.ChatID == 0 {
		st := s.store.GetBotSettings(botID)
		req.ChatID = st.OpsGroupChatID
	}
	if req.ChatID >= 0 {
		fail(w, 400, "آیدی عددی سوپرگروه باید با -100 شروع شود (مثلاً -1001234567890). یا دستور /setup_group را داخل خود گروه بزنید.")
		return
	}
	if req.SendDM != nil {
		st := s.store.GetBotSettings(botID)
		st.OpsGroupSendDM = db.BoolPtr(*req.SendDM)
		_ = s.store.SaveBotSettings(botID, st)
	}
	res, err := s.bots.SetupOpsGroupTopics(botID, req.ChatID, req.ForceRecreate)
	if err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "opsgroup.setup",
		fmt.Sprintf("chat=%d sup=%d rec=%d bak=%d", res.ChatID, res.SupportTopicID, res.ReceiptsTopicID, res.BackupTopicID), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{
		"ok":                true,
		"result":            res,
		"ops_group_chat_id": res.ChatID,
		"topic_support_id":  res.SupportTopicID,
		"topic_receipts_id": res.ReceiptsTopicID,
		"topic_backup_id":   res.BackupTopicID,
		"ops_topics":        res.Topics,
		"topic_defs":        bot.OpsTopicDefs,
		"message":           fmt.Sprintf("گروه چندبخشی با موفقیت متصل شد (%d بخش فعال).", len(res.Topics)),
	})
}

func (s *Server) handleSaveOpsGroup(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	var req struct {
		OpsGroupChatID  *int64 `json:"ops_group_chat_id"`
		TopicSupportID  *int64 `json:"topic_support_id"`
		TopicReceiptsID *int64 `json:"topic_receipts_id"`
		TopicBackupID   *int64 `json:"topic_backup_id"`
		OpsGroupSendDM  *bool  `json:"ops_group_send_dm"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.OpsGroupChatID != nil {
		if *req.OpsGroupChatID > 0 {
			fail(w, 400, "آیدی عددی سوپرگروه باید منفی باشد (مثلاً -1001234567890) یا ۰ برای غیرفعال‌سازی.")
			return
		}
		if *req.OpsGroupChatID != st.OpsGroupChatID {
			st.TopicSupportID = 0
			st.TopicReceiptsID = 0
			st.TopicBackupID = 0
			st.OpsTopics = nil
		}
		st.OpsGroupChatID = *req.OpsGroupChatID
	}
	if req.TopicSupportID != nil {
		st.TopicSupportID = *req.TopicSupportID
	}
	if req.TopicReceiptsID != nil {
		st.TopicReceiptsID = *req.TopicReceiptsID
	}
	if req.TopicBackupID != nil {
		st.TopicBackupID = *req.TopicBackupID
	}
	if req.OpsGroupSendDM != nil {
		st.OpsGroupSendDM = db.BoolPtr(*req.OpsGroupSendDM)
	}
	if err := s.store.SaveBotSettings(botID, st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.bots.ReloadBot(botID)
	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"message": "تنظیمات گروه چندبخشی ذخیره شد.",
	})
}

func (s *Server) handleTestOpsGroup(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	if strings.TrimSpace(st.BotToken) == "" {
		fail(w, 400, "توکن ربات تنظیم نشده است")
		return
	}
	if err := s.bots.TestOpsGroupTopics(botID); err != nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "پیام تست به بخش‌های گروه ارسال شد."})
}

func (s *Server) handleDeleteOpsGroup(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	var req struct {
		ChatID         int64 `json:"chat_id"`
		RemoveDetected *bool `json:"remove_detected"`
	}
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if req.ChatID == 0 {
		if q := strings.TrimSpace(r.URL.Query().Get("chat_id")); q != "" {
			req.ChatID, _ = strconv.ParseInt(q, 10, 64)
		}
	}
	remDet := true
	if req.RemoveDetected != nil {
		remDet = *req.RemoveDetected
	}

	// If deleting a specific non-active detected group from the list, keep active group untouched.
	if req.ChatID < 0 && st.OpsGroupChatID != 0 && req.ChatID != st.OpsGroupChatID {
		s.bots.RemoveDetectedGroup(botID, req.ChatID)
		writeJSON(w, 200, map[string]any{"ok": true, "message": "گروه از لیست شناسایی‌شده حذف شد."})
		return
	}

	oldCID := st.OpsGroupChatID
	if oldCID == 0 && req.ChatID < 0 {
		oldCID = req.ChatID
	}
	st.OpsGroupChatID = 0
	st.TopicSupportID = 0
	st.TopicReceiptsID = 0
	st.TopicBackupID = 0
	st.OpsTopics = nil
	if err := s.store.SaveBotSettings(botID, st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if remDet && oldCID < 0 {
		s.bots.RemoveDetectedGroup(botID, oldCID)
	}
	s.bots.ReloadBot(botID)
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "opsgroup.disconnect", fmt.Sprintf("Disconnected chat=%d", oldCID), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"message": "اتصال گروه حذف شد. اکنون می‌توانید گروه جدیدی اضافه و متصل کنید.",
	})
}
