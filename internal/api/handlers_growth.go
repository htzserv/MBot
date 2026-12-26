package api

import (
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
)

func (s *Server) handleListCoupons(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListCoupons(s.resolveBotID(r))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "coupons": list})
}

func (s *Server) handleCreateCoupon(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Code      string `json:"code"`
		Kind      string `json:"kind"`
		Value     int64  `json:"value"`
		MaxUses   int    `json:"max_uses"`
		ValidDays int    `json:"valid_days"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	var exp int64
	if req.ValidDays > 0 {
		exp = time.Now().Add(time.Duration(req.ValidDays) * 24 * time.Hour).Unix()
	}
	c := &db.Coupon{
		BotID:     s.resolveBotID(r),
		Code:      req.Code,
		Kind:      req.Kind,
		Value:     req.Value,
		MaxUses:   req.MaxUses,
		ExpiresAt: exp,
		Enabled:   true,
	}
	id, err := s.store.CreateCoupon(c)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id, "message": "Coupon created."})
}

func (s *Server) handleToggleCoupon(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	en, err := s.store.ToggleCoupon(s.resolveBotID(r), id)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "enabled": en})
}

func (s *Server) handleDeleteCoupon(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	_ = s.store.DeleteCoupon(s.resolveBotID(r), id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleListTickets(w http.ResponseWriter, r *http.Request) {
	st := r.URL.Query().Get("status")
	list, err := s.store.ListTickets(s.resolveBotID(r), st, 80)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "tickets": list})
}

func (s *Server) handleReplyTicket(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Reply  string `json:"reply"`
		Status string `json:"status"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	tk, err := s.store.GetTicket(id)
	if err != nil || tk.BotID != botID {
		fail(w, 404, "ticket not found")
		return
	}
	reply := strings.TrimSpace(req.Reply)
	if reply == "" && req.Status != "closed" {
		fail(w, 400, "reply text is required")
		return
	}
	st := req.Status
	if st == "" {
		st = "answered"
	}
	if st != "open" && st != "answered" && st != "closed" {
		fail(w, 400, "invalid ticket status")
		return
	}
	if err := s.store.ReplyTicket(id, reply, st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if reply != "" {
		s.bots.SendMessage(tk.BotID, tk.UserID, fmt.Sprintf("≡ <b>پاسخ پشتیبانی به تیکت #%d</b>\n────────────────────\n%s", tk.ID, escapeHTML(reply)))
		s.bots.NotifyTicketReply(tk.BotID, tk, reply)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Ticket updated & sent to user."})
}

func (s *Server) handleSendBackupTelegram(w http.ResponseWriter, r *http.Request) {
	// Always send full system backup (mbot.db + .secret.key + SSL + all bots) ONLY via Master Bot #1
	masterID := s.store.GetDefaultBotID()
	if err := s.bots.SendDatabaseBackup(masterID, "Dashboard Manual"); err != nil {
		fail(w, http.StatusBadGateway, "Telegram backup failed: "+err.Error())
		return
	}
	s.store.AddAuditLog(masterID, r.Header.Get("X-MB-User"), "backup.telegram", "Sent full system backup to Master Bot Telegram", r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "بکاپ کامل سیستم (mbot.db + .secret.key + گواهی SSL/certs + پنل‌ها/توکن‌ها + خروجی JSON) به تلگرام ارسال شد."})
}
