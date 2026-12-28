package api

import (
	"net/http"

	"github.com/htzserv/MBot/internal/db"
)

type agentReq struct {
	Name              string          `json:"name"`
	Code              string          `json:"code"`
	TelegramID        int64           `json:"telegram_id"`
	Mode              string          `json:"mode"`
	DiscountPercent   int             `json:"discount_percent"`
	CommissionPercent int             `json:"commission_percent"`
	CanReport         bool            `json:"can_report"`
	CanInvite         bool            `json:"can_invite"`
	Enabled           bool            `json:"enabled"`
	Profile           db.AgentProfile `json:"profile"`
}

func (r agentReq) toAgent(botID, id int64) *db.Agent {
	return &db.Agent{
		ID: id, BotID: botID, Name: r.Name, Code: r.Code, TelegramID: r.TelegramID, Mode: r.Mode,
		DiscountPercent: r.DiscountPercent, CommissionPercent: r.CommissionPercent,
		CanReport: r.CanReport, CanInvite: r.CanInvite, Enabled: r.Enabled, Profile: r.Profile,
	}
}

func (s *Server) handleListAgents(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListAgents(s.resolveBotID(r))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "agents": list})
}

func (s *Server) handleCreateAgent(w http.ResponseWriter, r *http.Request) {
	var req agentReq
	if !readJSON(w, r, &req) {
		return
	}
	a := req.toAgent(s.resolveBotID(r), 0)
	id, err := s.store.CreateAgent(a)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id, "code": a.Code, "message": "نماینده ساخته شد."})
}

func (s *Server) handleUpdateAgent(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req agentReq
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.store.UpdateAgent(req.toAgent(s.resolveBotID(r), id)); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "نماینده ذخیره شد."})
}

func (s *Server) handleDeleteAgent(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	_ = s.store.DeleteAgent(s.resolveBotID(r), id)
	writeJSON(w, 200, map[string]any{"ok": true})
}
