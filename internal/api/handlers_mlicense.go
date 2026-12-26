package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/mlicense"
	"github.com/htzserv/MBot/internal/version"
)

func (s *Server) handleFinanceAdmins(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	writeJSON(w, 200, map[string]any{
		"ok":                   true,
		"bot_id":               botID,
		"candidates":           s.store.ListFinanceAdminCandidates(botID, st),
		"finance_admin_ids":    st.FinanceAdminIDs,
		"sms_auto_approve":     st.SMSAutoApprove,
		"card_support_approve": db.BoolVal(st.CardSupportApprove, true),
		"card_enabled":         st.CardEnabled,
		"card_number":          st.CardNumber,
		"card_holder":          st.CardHolder,
		"card_bank":            st.CardBank,
	})
}

func (s *Server) handleSaveFinanceConfig(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	var req struct {
		CardEnabled        *bool   `json:"card_enabled"`
		CardNumber         *string `json:"card_number"`
		CardHolder         *string `json:"card_holder"`
		CardBank           *string `json:"card_bank"`
		SMSAutoApprove     *bool   `json:"sms_auto_approve"`
		CardSupportApprove *bool   `json:"card_support_approve"`
		FinanceAdminIDs    []int64 `json:"finance_admin_ids"`
		HasFinanceAdminIDs bool    `json:"has_finance_admin_ids"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.CardEnabled != nil {
		st.CardEnabled = *req.CardEnabled
	}
	if req.CardNumber != nil {
		st.CardNumber = strings.TrimSpace(*req.CardNumber)
	}
	if req.CardHolder != nil {
		st.CardHolder = strings.TrimSpace(*req.CardHolder)
	}
	if req.CardBank != nil {
		st.CardBank = strings.TrimSpace(*req.CardBank)
	}
	if req.SMSAutoApprove != nil {
		st.SMSAutoApprove = *req.SMSAutoApprove
	}
	if req.CardSupportApprove != nil {
		st.CardSupportApprove = db.BoolPtr(*req.CardSupportApprove)
	}
	if req.HasFinanceAdminIDs || req.FinanceAdminIDs != nil {
		seen := map[int64]bool{}
		var clean []int64
		for _, id := range req.FinanceAdminIDs {
			if id > 0 && !seen[id] {
				seen[id] = true
				clean = append(clean, id)
			}
		}
		st.FinanceAdminIDs = clean
	}
	if err := s.store.SaveBotSettings(botID, st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.bots.ReloadBot(botID)
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "finance.config",
		fmt.Sprintf("auto=%v support=%v admins=%d", st.SMSAutoApprove, db.BoolVal(st.CardSupportApprove, true), len(st.FinanceAdminIDs)), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{
		"ok":                   true,
		"message":              "تنظیمات بخش مالی و تایید کارت‌به‌کارت ذخیره شد.",
		"finance_admin_ids":    st.FinanceAdminIDs,
		"sms_auto_approve":     st.SMSAutoApprove,
		"card_support_approve": db.BoolVal(st.CardSupportApprove, true),
	})
}

func (s *Server) handleMLicenseStatus(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	proxy := ""
	if st.UseProxyTelegram {
		proxy = st.SocksProxy
	}
	out := map[string]any{
		"ok":         true,
		"configured": strings.TrimSpace(st.MLicenseURL) != "" && strings.TrimSpace(st.MLicenseAPIKey) != "",
		"enabled":    st.MLicenseEnabled,
	}
	if r.Header.Get("X-MB-Role") == "superadmin" {
		out["mlv2"] = s.mlv2.Status()
	}
	if st.MLicenseURL != "" && st.MLicenseAPIKey != "" {
		mlc := mlicense.NewClient(st.MLicenseURL, st.MLicenseAPIKey, proxy)
		if ov, err := mlc.Overview(); err == nil {
			out["connected"] = true
			out["overview"] = ov
		} else {
			out["connected"] = false
			out["api_error"] = err.Error()
		}
	}
	writeJSON(w, 200, out)
}

func (s *Server) handleMLicenseHeartbeat(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	if strings.TrimSpace(st.MLicenseBundle) == "" {
		fail(w, 400, "کد لایسنس MBot (MCB1/MCL2) وارد نشده است")
		return
	}
	ds := s.store.GetDashboardStats(botID)
	proxy := ""
	if st.UseProxyTelegram {
		proxy = st.SocksProxy
	}
	lp, err := s.mlv2.Heartbeat(st.MLicenseBundle, st.MLicenseURL, proxy, mlicense.HeartbeatRequest{
		Product:       "mbot",
		Version:       version.Current,
		PanelName:     st.BrandName,
		ServersCount:  ds.ServersTotal,
		TunnelsCount:  ds.BotsTotal,
		MonitorsCount: ds.UsersTotal,
	})
	if err != nil && lp == nil {
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "lease": lp, "status": s.mlv2.Status()})
}

// handleMLicenseWebhook receives HMAC-signed outbound license lifecycle events from MLicense.
func (s *Server) handleMLicenseWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimitBucket("mlicense_wh", clientIPKey(r), 60, time.Minute) {
		fail(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		fail(w, 400, "read error")
		return
	}
	sig := strings.TrimSpace(r.Header.Get("X-MLicense-Signature"))
	if sig == "" {
		fail(w, 403, "missing X-MLicense-Signature")
		return
	}
	botsList, err := s.store.ListBots(false)
	if err != nil {
		fail(w, 500, "db error")
		return
	}
	var matchedBotID int64
	var matched bool
	for _, bi := range botsList {
		st := s.store.GetBotSettings(bi.ID)
		sec := strings.TrimSpace(st.MLicenseWebhookSecret)
		if sec != "" && mlicense.VerifyHMACSignature(raw, sig, sec) {
			matchedBotID = bi.ID
			matched = true
			break
		}
	}
	if !matched {
		fail(w, 403, "invalid X-MLicense-Signature")
		return
	}
	var ev struct {
		Event        string `json:"event"`
		LicenseID    int64  `json:"license_id"`
		Token        string `json:"token"`
		CustomerName string `json:"customer_name"`
		PlanName     string `json:"plan_name"`
		Detail       string `json:"detail"`
	}
	if json.Unmarshal(raw, &ev) != nil || strings.TrimSpace(ev.Event) == "" {
		fail(w, 400, "invalid webhook event")
		return
	}
	if ev.Event == "webhook.test" {
		writeJSON(w, 200, map[string]any{"ok": true, "test": true, "bot_id": matchedBotID})
		return
	}
	s.bots.NotifySuperAdmins(matchedBotID, fmt.Sprintf(
		"🔑 <b>رویداد لایسنس MLicense</b>\n────────────────────\n▪ رویداد: <code>%s</code>\n▪ مشتری: <b>%s</b>\n▪ پلن: <code>%s</code> | لایسنس: <code>#%d</code>\n▪ جزئیات: <code>%s</code>",
		escapeHTML(ev.Event), escapeHTML(ev.CustomerName), escapeHTML(ev.PlanName), ev.LicenseID, escapeHTML(ev.Detail),
	))
	writeJSON(w, 200, map[string]any{"ok": true, "bot_id": matchedBotID, "event": ev.Event})
}
