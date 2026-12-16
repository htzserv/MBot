package api

import (
	"net/http"
	"strings"

	"github.com/htzserv/MBot/internal/db"
)

// ── Multi-Bot Management (Master + Sub-Bots) ──

func (s *Server) handleListBots(w http.ResponseWriter, r *http.Request) {
	role := r.Header.Get("X-MB-Role")
	activeBotID := s.resolveBotID(r)
	statuses := s.bots.ListStatuses()

	if role != "superadmin" {
		bi, err := s.store.GetBot(activeBotID, false)
		if err != nil {
			fail(w, 404, "bot not found")
			return
		}
		writeJSON(w, 200, map[string]any{
			"ok":            true,
			"active_bot_id": activeBotID,
			"can_switch":    false,
			"bots":          []db.BotInstance{*bi},
			"statuses":      map[int64]any{bi.ID: statuses[bi.ID]},
		})
		return
	}

	list, err := s.store.ListBots(false)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok":            true,
		"active_bot_id": activeBotID,
		"can_switch":    true,
		"bots":          list,
		"statuses":      statuses,
	})
}

func (s *Server) handleCreateBot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name         string `json:"name"`
		BrandName    string `json:"brand_name"`
		BotToken     string `json:"bot_token"`
		AdminTGIDs   string `json:"admin_tg_ids"`
		OwnerAdminID int64  `json:"owner_admin_id"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	id, err := s.store.CreateSubBot(req.Name, req.BotToken, req.BrandName, req.AdminTGIDs, req.OwnerAdminID)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if strings.TrimSpace(req.BotToken) != "" {
		s.bots.ReloadBot(id)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id, "message": "ربات زیرمجموعه ساخته شد و کاملاً ایزوله آماده است!"})
}

func (s *Server) handleUpdateBot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Name         string `json:"name"`
		BotToken     string `json:"bot_token"`
		OwnerAdminID int64  `json:"owner_admin_id"`
		Enabled      bool   `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.store.UpdateBotMeta(id, req.Name, req.BotToken, req.OwnerAdminID, req.Enabled); err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.bots.ReloadBot(id)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "تنظیمات ربات بروزرسانی شد."})
}

func (s *Server) handleDeleteBot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if id <= 1 {
		fail(w, 400, "ربات مستر (#1) قابل حذف نیست")
		return
	}
	s.bots.StopBot(id)
	if err := s.store.DeleteSubBot(id); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "ربات زیرمجموعه و تمام داده‌های ایزوله آن حذف شدند."})
}

// ── Provisioning Presets (Scoped by active bot) ──

func (s *Server) handleListPresets(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListPresets(s.resolveBotID(r))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "presets": list})
}

func (s *Server) handleCreatePreset(w http.ResponseWriter, r *http.Request) {
	var p db.Preset
	if !readJSON(w, r, &p) {
		return
	}
	p.BotID = s.resolveBotID(r)
	id, err := s.store.CreatePreset(&p)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id, "message": "پریست با موفقیت ذخیره شد."})
}

func (s *Server) handleApplyPreset(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	botID := s.resolveBotID(r)
	if err := s.store.ApplyPresetToBot(botID, id); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "پریست روی تنظیمات ساخت یوزر ربات فعال اعمال شد!"})
}

func (s *Server) handleDeletePreset(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	_ = s.store.DeletePreset(s.resolveBotID(r), id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

// ── User Groups (Scoped by active bot) ──

func (s *Server) handleListUserGroups(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListUserGroups(s.resolveBotID(r))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "groups": list})
}

func (s *Server) handleCreateUserGroup(w http.ResponseWriter, r *http.Request) {
	var g db.UserGroup
	if !readJSON(w, r, &g) {
		return
	}
	g.BotID = s.resolveBotID(r)
	id, err := s.store.CreateUserGroup(&g)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id, "message": "گروه کاربری ساخته شد."})
}

func (s *Server) handleDeleteUserGroup(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	_ = s.store.DeleteUserGroup(s.resolveBotID(r), id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleSetUserGroup(w http.ResponseWriter, r *http.Request) {
	uid, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		GroupID int64 `json:"group_id"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.store.SetUserGroup(s.resolveBotID(r), uid, req.GroupID); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "گروه کاربر بروزرسانی شد."})
}
