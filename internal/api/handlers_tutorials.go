package api

import (
	"net/http"
	"strings"

	"github.com/htzserv/MBot/internal/db"
)

func (s *Server) handleListTutorials(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	cat := strings.TrimSpace(r.URL.Query().Get("category"))
	onlyEn := r.URL.Query().Get("enabled") == "1"
	list, err := s.store.ListTutorials(botID, cat, onlyEn)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "tutorials": list})
}

func (s *Server) handleCreateTutorial(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	var req struct {
		Title       string `json:"title"`
		Category    string `json:"category"`
		Body        string `json:"body"`
		MediaType   string `json:"media_type"`
		MediaFileID string `json:"media_file_id"`
		VideoURL      string `json:"video_url"`
		ButtonLabel   string `json:"button_label"`
		CustomEmojiID string `json:"custom_emoji_id"`
		SortOrder     int    `json:"sort_order"`
		Enabled     *bool  `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	enabled := true
	if req.Enabled != nil {
		enabled = *req.Enabled
	}
	t := &db.Tutorial{
		BotID:       botID,
		Title:       req.Title,
		Category:    req.Category,
		Body:        req.Body,
		MediaType:   req.MediaType,
		MediaFileID: req.MediaFileID,
		VideoURL:      req.VideoURL,
		ButtonLabel:   req.ButtonLabel,
		CustomEmojiID: strings.TrimSpace(req.CustomEmojiID),
		SortOrder:     req.SortOrder,
		Enabled:     enabled,
	}
	id, err := s.store.CreateTutorial(t)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	t.ID = id
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "tutorial.create", t.Title, r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "id": id, "tutorial": t, "message": "آموزش ذخیره شد."})
}

func (s *Server) handleUpdateTutorial(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	existing, err := s.store.GetTutorial(id)
	if err != nil || existing.BotID != botID {
		fail(w, 404, "آموزش یافت نشد")
		return
	}
	var req struct {
		Title       *string `json:"title"`
		Category    *string `json:"category"`
		Body        *string `json:"body"`
		MediaType   *string `json:"media_type"`
		MediaFileID *string `json:"media_file_id"`
		VideoURL      *string `json:"video_url"`
		ButtonLabel   *string `json:"button_label"`
		CustomEmojiID *string `json:"custom_emoji_id"`
		SortOrder     *int    `json:"sort_order"`
		Enabled     *bool   `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Title != nil {
		existing.Title = *req.Title
	}
	if req.Category != nil {
		existing.Category = *req.Category
	}
	if req.Body != nil {
		existing.Body = *req.Body
	}
	if req.MediaType != nil {
		existing.MediaType = *req.MediaType
	}
	if req.MediaFileID != nil {
		existing.MediaFileID = *req.MediaFileID
	}
	if req.VideoURL != nil {
		existing.VideoURL = *req.VideoURL
	}
	if req.ButtonLabel != nil {
		existing.ButtonLabel = *req.ButtonLabel
	}
	if req.CustomEmojiID != nil {
		existing.CustomEmojiID = strings.TrimSpace(*req.CustomEmojiID)
	}
	if req.SortOrder != nil {
		existing.SortOrder = *req.SortOrder
	}
	if req.Enabled != nil {
		existing.Enabled = *req.Enabled
	}
	if err := s.store.UpdateTutorial(existing); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "tutorial": existing, "message": "آموزش بروزرسانی شد."})
}

func (s *Server) handleToggleTutorial(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	en, err := s.store.ToggleTutorial(botID, id)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "enabled": en})
}

func (s *Server) handleDeleteTutorial(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteTutorial(botID, id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "آموزش حذف شد."})
}
