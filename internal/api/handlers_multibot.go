package api

import (
	"net/http"
	"strings"

	"github.com/htzserv/MBot/internal/db"
)

// ── Multi-Bot Management (Master + Sub-Bots) ──

func (s *Server) handleListBots(w http.ResponseWriter, r *http.Request) {
	role := r.Header.Get("X-MB-Role")
	user := r.Header.Get("X-MB-User")
	activeBotID := s.resolveBotID(r)
	statuses := s.bots.ListStatuses()

	if role != "superadmin" {
		allowed := s.store.GetAdminAllowedBotIDs(user)
		var bots []db.BotInstance
		filteredSt := map[int64]any{}
		for _, bid := range allowed {
			if bi, err := s.store.GetBot(bid, false); err == nil {
				bots = append(bots, *bi)
				filteredSt[bi.ID] = statuses[bi.ID]
			}
		}
		if len(bots) == 0 {
			if bi, err := s.store.GetBot(activeBotID, false); err == nil {
				bots = append(bots, *bi)
				filteredSt[bi.ID] = statuses[bi.ID]
			}
		}
		writeJSON(w, 200, map[string]any{
			"ok":            true,
			"active_bot_id": activeBotID,
			"is_super":      false,
			"can_switch":    len(bots) > 1,
			"bots":          bots,
			"statuses":      filteredSt,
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
		"is_super":      true,
		"can_switch":    true,
		"bots":          list,
		"statuses":      statuses,
	})
}

func (s *Server) handleGetBot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	bi, err := s.store.GetBot(id, false)
	if err != nil {
		fail(w, 404, "ربات یافت نشد")
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "bot": bi, "status": s.bots.Status(id)})
}

func (s *Server) handleCreateBot(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name         string   `json:"name"`
		BrandName    string   `json:"brand_name"`
		BotToken     string   `json:"bot_token"`
		AdminTGIDs   string   `json:"admin_tg_ids"`
		OwnerAdminID int64    `json:"owner_admin_id"`
		WebAdminIDs  []int64  `json:"web_admin_ids"`
		LiteMode     bool     `json:"lite_mode"`
		LiteFeatures []string `json:"lite_features"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	adminIDs := req.WebAdminIDs
	if len(adminIDs) == 0 && req.OwnerAdminID > 0 {
		adminIDs = []int64{req.OwnerAdminID}
	}
	id, err := s.store.CreateBotWithAdmins(req.Name, req.BotToken, req.BrandName, req.AdminTGIDs, adminIDs)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	if req.LiteMode || len(req.LiteFeatures) > 0 {
		_ = s.store.SetBotLiteConfig(id, req.LiteMode, req.LiteFeatures)
	}
	if strings.TrimSpace(req.BotToken) != "" {
		s.bots.ReloadBot(id)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id, "message": "ربات جدید ساخته شد و با دیتای کاملاً مستقل آماده است!"})
}

func (s *Server) handleUpdateBot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Name         string   `json:"name"`
		BrandName    string   `json:"brand_name"`
		BotToken     string   `json:"bot_token"`
		AdminTGIDs   *string  `json:"admin_tg_ids"`
		OwnerAdminID int64    `json:"owner_admin_id"`
		WebAdminIDs  []int64  `json:"web_admin_ids"`
		SyncWebAdms  bool     `json:"sync_web_admins"`
		Enabled      *bool    `json:"enabled"`
		LiteMode     *bool    `json:"lite_mode"`
		LiteFeatures []string `json:"lite_features"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	tgIDs := "__KEEP__"
	if req.AdminTGIDs != nil {
		tgIDs = *req.AdminTGIDs
	}
	webIDs := req.WebAdminIDs
	hasWeb := req.SyncWebAdms || req.WebAdminIDs != nil
	if !hasWeb && req.OwnerAdminID > 0 {
		webIDs = []int64{req.OwnerAdminID}
		hasWeb = true
	}
	en := true
	if req.Enabled != nil {
		en = *req.Enabled
	} else if cur, cerr := s.store.GetBot(id, false); cerr == nil && cur != nil {
		en = cur.Enabled
	}
	if err := s.store.UpdateBotMeta(id, req.Name, req.BrandName, req.BotToken, tgIDs, webIDs, hasWeb, en); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if req.LiteMode != nil {
		_ = s.store.SetBotLiteConfig(id, *req.LiteMode, req.LiteFeatures)
	}
	s.bots.ReloadBot(id)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "تنظیمات و ادمین‌های ربات بروزرسانی شد."})
}

func (s *Server) handleDeleteBot(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteSubBot(id); err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.bots.StopBot(id)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "ربات و تمام داده‌های ایزوله آن حذف شدند."})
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
	if p.ServerID > 0 {
		if sv, err := s.store.GetServer(p.ServerID, false); err != nil || sv.BotID != p.BotID {
			fail(w, 400, "invalid server_id for this bot")
			return
		}
	}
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
	if g.DefaultPresetID > 0 {
		if _, err := s.store.GetPreset(g.BotID, g.DefaultPresetID); err != nil {
			fail(w, 400, "invalid default_preset_id for this bot")
			return
		}
	}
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
	botID := s.resolveBotID(r)
	if req.GroupID > 0 {
		groups, _ := s.store.ListUserGroups(botID)
		found := false
		for _, g := range groups {
			if g.ID == req.GroupID {
				found = true
				break
			}
		}
		if !found {
			fail(w, 400, "invalid group_id for this bot")
			return
		}
	}
	if err := s.store.SetUserGroup(botID, uid, req.GroupID); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "گروه کاربر بروزرسانی شد."})
}
