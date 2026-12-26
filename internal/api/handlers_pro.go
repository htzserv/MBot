package api

import (
	"encoding/csv"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

func (s *Server) handleAnalytics(w http.ResponseWriter, r *http.Request) {
	days := 7
	if d, err := strconv.Atoi(r.URL.Query().Get("days")); err == nil && d >= 7 && d <= 30 {
		days = d
	}
	sum := s.store.GetAnalytics(s.resolveBotID(r), days)
	writeJSON(w, 200, map[string]any{"ok": true, "analytics": sum})
}

func (s *Server) handleListAuditLogs(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListAuditLogs(s.resolveBotID(r), 100)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "logs": list})
}

func (s *Server) handleListGiftCards(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListGiftCards(s.resolveBotID(r))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "cards": list})
}

func (s *Server) handleCreateGiftCards(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AmountIRR int64  `json:"amount_irr"`
		Count     int    `json:"count"`
		Note      string `json:"note"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	botID := s.resolveBotID(r)
	cards, err := s.store.CreateGiftCards(botID, req.AmountIRR, req.Count, req.Note)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "giftcard.create", fmt.Sprintf("%d x %d T", len(cards), req.AmountIRR), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "cards": cards, "message": fmt.Sprintf("%d کارت هدیه ساخته شد.", len(cards))})
}

func (s *Server) handleDeleteGiftCard(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	_ = s.store.DeleteGiftCard(s.resolveBotID(r), id)
	writeJSON(w, 200, map[string]any{"ok": true})
}

func csvSafe(v string) string {
	trimmed := strings.TrimLeft(v, " \t\r\n")
	if len(v) > 0 && (v[0] == '=' || v[0] == '+' || v[0] == '-' || v[0] == '@' || v[0] == '\t' || v[0] == '\r' || v[0] == '\n') {
		return "'" + v
	}
	if len(trimmed) > 0 && (trimmed[0] == '=' || trimmed[0] == '+' || trimmed[0] == '-' || trimmed[0] == '@') {
		return "'" + v
	}
	return v
}

func (s *Server) handleExportOrdersCSV(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	ords, err := s.store.ListOrders(botID, 0, 10000)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=mbot-bot%d-orders-%s.csv", botID, time.Now().Format("20060102")))
	// UTF-8 BOM for clean Persian rendering in Microsoft Excel
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"OrderCode", "UserID", "Username", "Product", "Kind", "AmountIRR", "Status", "ClientEmail", "SubURL", "CreatedAt"})
	for _, o := range ords {
		_ = cw.Write([]string{
			csvSafe(o.OrderCode), strconv.FormatInt(o.UserID, 10), csvSafe(o.Username), csvSafe(o.ProductName), o.ProductKind,
			strconv.FormatInt(o.AmountIRR, 10), o.Status, csvSafe(o.ClientEmail), csvSafe(o.SubURL),
			time.Unix(o.CreatedAt, 0).Format("2006-01-02 15:04:05"),
		})
	}
	cw.Flush()
}

func (s *Server) handleExportUsersCSV(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	users, _, err := s.store.ListUsers(botID, "", 10000, 0)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "text/csv; charset=utf-8")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=mbot-bot%d-users-%s.csv", botID, time.Now().Format("20060102")))
	_, _ = w.Write([]byte{0xEF, 0xBB, 0xBF})
	cw := csv.NewWriter(w)
	_ = cw.Write([]string{"UserID", "FullName", "Username", "Group", "BalanceIRR", "Orders", "Blocked", "JoinedAt"})
	for _, u := range users {
		blk := "no"
		if u.Blocked {
			blk = "yes"
		}
		_ = cw.Write([]string{
			strconv.FormatInt(u.ID, 10), csvSafe(u.FullName), csvSafe(u.Username), csvSafe(u.GroupName),
			strconv.FormatInt(u.BalanceIRR, 10), strconv.Itoa(u.OrderCount), blk,
			time.Unix(u.CreatedAt, 0).Format("2006-01-02 15:04:05"),
		})
	}
	cw.Flush()
}
