package api

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/htzserv/MBot/internal/db"
)

func (s *Server) handleListBotTexts(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	cats, items, customCnt := db.ListBotTextItems(st)
	writeJSON(w, 200, map[string]any{
		"ok":               true,
		"bot_id":           botID,
		"categories":       cats,
		"items":            items,
		"customized_count": customCnt,
	})
}

func (s *Server) handleSaveBotText(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key   string `json:"key"`
		Value string `json:"value"`
		Reset bool   `json:"reset"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		fail(w, 400, "کلید متن الزامی است.")
		return
	}
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	if err := db.ApplyBotTextUpdate(&st, key, req.Value, req.Reset); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if err := s.store.SaveBotSettings(botID, st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.bots.ReloadBot(botID)
	act := "text.update"
	msg := "متن ربات ذخیره شد."
	if req.Reset {
		act = "text.reset"
		msg = "متن ربات به پیش‌فرض بازنشانی شد."
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), act, key, r.RemoteAddr)
	cats, items, customCnt := db.ListBotTextItems(st)
	var updated *db.BotTextItem
	for i := range items {
		if items[i].Key == key {
			cp := items[i]
			updated = &cp
			break
		}
	}
	writeJSON(w, 200, map[string]any{
		"ok":               true,
		"message":          msg,
		"item":             updated,
		"categories":       cats,
		"items":            items,
		"customized_count": customCnt,
	})
}

func (s *Server) handleResetBotTexts(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Category string `json:"category"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !readJSON(w, r, &req) {
			return
		}
	}
	cat := strings.TrimSpace(req.Category)
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	db.ResetBotTextsByCategory(&st, cat)
	if err := s.store.SaveBotSettings(botID, st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.bots.ReloadBot(botID)
	scope := "همه دسته‌ها"
	if cat != "" {
		scope = cat
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "text.reset_bulk", scope, r.RemoteAddr)
	cats, items, customCnt := db.ListBotTextItems(st)
	writeJSON(w, 200, map[string]any{
		"ok":               true,
		"message":          fmt.Sprintf("متن‌های «%s» به پیش‌فرض بازنشانی شدند.", scope),
		"categories":       cats,
		"items":            items,
		"customized_count": customCnt,
	})
}
