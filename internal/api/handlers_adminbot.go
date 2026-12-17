package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/xui"
)

func (s *Server) handleListAdminBotOps(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	list, err := s.store.ListAdminBotOperators(botID)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	srvs, _ := s.store.ListServers(botID, false)
	writeJSON(w, 200, map[string]any{
		"ok":        true,
		"bot_id":    botID,
		"operators": list,
		"servers":   srvs,
		"bot":       s.bots.Status(botID),
	})
}

func (s *Server) handleGetAdminBotReport(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	days := 7
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 0 && v <= 365 {
			days = v
		}
	}
	rep, err := s.store.GetAdminOperatorReport(botID, id, days)
	if err != nil {
		fail(w, 404, "ادمین یافت نشد")
		return
	}
	srvs, _ := s.store.ListServers(botID, false)
	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"report":  rep,
		"servers": srvs,
	})
}

// GET /api/adminbot/operators/{id}/live-traffic — Queries 3X-UI live to compute exact real GB consumed by THIS admin's clients!
func (s *Server) handleGetAdminBotLiveTraffic(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	ords, err := s.store.ListOrdersByAdmin(botID, id, 100)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	srvCache := map[int64]*xui.Client{}
	var totalUsedBytes, totalQuotaBytes int64
	items := make([]map[string]any, 0, len(ords))

	for _, o := range ords {
		if o.ProductKind != "vpn_3xui" || o.ServerID <= 0 || o.ClientEmail == "" {
			continue
		}
		cli, exists := srvCache[o.ServerID]
		if !exists {
			if srv, serr := s.store.GetServer(o.ServerID, true); serr == nil {
				cli = xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
			}
			srvCache[o.ServerID] = cli
		}
		if cli == nil {
			continue
		}
		if tr, terr := cli.GetClientTraffic(o.ClientEmail); terr == nil && tr != nil {
			used := tr.Up + tr.Down
			totalUsedBytes += used
			totalQuotaBytes += tr.Total
			items = append(items, map[string]any{
				"order_id":    o.ID,
				"order_code":  o.OrderCode,
				"email":       o.ClientEmail,
				"used_bytes":  used,
				"total_bytes": tr.Total,
				"enable":      tr.Enable,
			})
		}
	}
	writeJSON(w, 200, map[string]any{
		"ok":                true,
		"checked_clients":   len(items),
		"total_used_bytes":  totalUsedBytes,
		"total_used_gb":     float64(totalUsedBytes) / (1024 * 1024 * 1024),
		"total_quota_bytes": totalQuotaBytes,
		"clients":           items,
	})
}

func (s *Server) handleChargeAdminBotOp(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		DeltaIRR int64  `json:"delta_irr"`
		Note     string `json:"note"`
	}
	if !readJSON(w, r, &req) || req.DeltaIRR == 0 {
		fail(w, 400, "مبلغ معتبر وارد کنید")
		return
	}
	actor := r.Header.Get("X-MB-User")
	newBal, err := s.store.AdjustAdminBalance(botID, id, req.DeltaIRR, actor, strings.TrimSpace(req.Note))
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.store.AddAuditLog(botID, actor, "adminbot.credit", fmt.Sprintf("Admin #%d %+d T -> %d T", id, req.DeltaIRR, newBal), r.RemoteAddr)
	if op, oerr := s.store.GetAdminBotOperatorByID(botID, id); oerr == nil && op.TelegramID > 0 {
		dir := "شارژ شد"
		amt := req.DeltaIRR
		if req.DeltaIRR < 0 {
			dir = "کسر شد"
			amt = -req.DeltaIRR
		}
		s.bots.SendMessage(botID, op.TelegramID, fmt.Sprintf(
			"💰 <b>کیف پول ادمین شما %s</b>\n────────────────────\n▪ مبلغ: <b>%d تومان</b>\n▪ موجودی فعلی: <b>%d تومان</b>",
			dir, amt, newBal,
		))
	}
	writeJSON(w, 200, map[string]any{"ok": true, "balance_irr": newBal, "message": "موجودی کیف پول ادمین بروزرسانی شد."})
}

func (s *Server) handleCreateAdminBotOp(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	var req db.AdminBotOperator
	if !readJSON(w, r, &req) {
		return
	}
	req.BotID = botID
	req.Enabled = true
	id, code, err := s.store.CreateAdminBotOperator(&req)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "adminbot.add", fmt.Sprintf("%s (mode=%s, tg=%d)", req.Name, req.BillingMode, req.TelegramID), r.RemoteAddr)
	if req.TelegramID > 0 {
		st := s.store.GetBotSettings(botID)
		pName := req.PanelName
		if pName == "" {
			pName = st.BrandName
		}
		s.bots.SendMessage(botID, req.TelegramID, fmt.Sprintf(
			"⚙️ <b>دسترسی ربات ادمین (%s) برای شما فعال شد!</b>\n────────────────────\nبرای باز کردن منوی اختصاصی مدیریت، دستور <code>/start</code> یا <code>/admin</code> را ارسال کنید.",
			pName,
		))
	}
	writeJSON(w, 200, map[string]any{
		"ok":              true,
		"id":              id,
		"activation_code": code,
		"message":         "ادمین ربات با موفقیت ثبت شد!",
	})
}

func (s *Server) handleUpdateAdminBotOp(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req db.AdminBotOperator
	if !readJSON(w, r, &req) {
		return
	}
	req.ID = id
	req.BotID = botID
	if err := s.store.UpdateAdminBotOperator(&req); err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "adminbot.update", fmt.Sprintf("Admin #%d (%s, mode=%s)", id, req.Name, req.BillingMode), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "تنظیمات و دسترسی‌های ادمین بروزرسانی شد."})
}

func (s *Server) handleToggleAdminBotOp(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	en, err := s.store.ToggleAdminBotOperator(s.resolveBotID(r), id)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "enabled": en})
}

func (s *Server) handleDeleteAdminBotOp(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteAdminBotOperator(s.resolveBotID(r), id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "ادمین حذف شد."})
}
