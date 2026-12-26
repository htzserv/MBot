package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/xui"
)

func (s *Server) resolveOperatorScope(r *http.Request, opID int64) (*db.AdminBotOperator, int64, bool) {
	activeBot := s.resolveBotID(r)
	if r.Header.Get("X-MB-Role") == "superadmin" {
		if op, err := s.store.GetAdminBotOperatorAny(opID); err == nil {
			return op, op.BotID, true
		}
		return nil, activeBot, false
	}
	op, err := s.store.GetAdminBotOperatorByID(activeBot, opID)
	if err != nil {
		return nil, activeBot, false
	}
	return op, activeBot, true
}

func (s *Server) handleListAdminBotOps(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	isSuper := r.Header.Get("X-MB-Role") == "superadmin"
	scopeFilter := botID
	if isSuper && r.URL.Query().Get("scope") == "all" {
		scopeFilter = 0
	}
	list, err := s.store.ListAdminBotOperators(scopeFilter)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	srvs, _ := s.store.ListServers(botID, false)
	resp := map[string]any{
		"ok":        true,
		"bot_id":    botID,
		"is_super":  isSuper,
		"operators": list,
		"servers":   srvs,
		"bot":       s.bots.Status(botID),
	}
	if isSuper {
		allBots, _ := s.store.ListBots(false)
		allSrvs, _ := s.store.ListServers(0, false)
		resp["all_bots"] = allBots
		resp["all_servers"] = allSrvs
	} else {
		if bi, berr := s.store.GetBot(botID, false); berr == nil {
			resp["all_bots"] = []db.BotInstance{*bi}
		}
		resp["all_servers"] = srvs
	}
	writeJSON(w, 200, resp)
}

func (s *Server) handleGetAdminBotReport(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	op, opBotID, found := s.resolveOperatorScope(r, id)
	if !found || op == nil {
		fail(w, 404, "ادمین یافت نشد")
		return
	}
	days := 7
	if raw := strings.TrimSpace(r.URL.Query().Get("days")); raw != "" {
		if v, err := strconv.Atoi(raw); err == nil && v >= 0 && v <= 365 {
			days = v
		}
	}
	var fromTs, toTs int64
	loc := time.Now().Location()
	if fStr := strings.TrimSpace(r.URL.Query().Get("from")); fStr != "" {
		if t, terr := time.ParseInLocation("2006-01-02", fStr, loc); terr == nil {
			fromTs = t.Unix()
		}
	}
	if tStr := strings.TrimSpace(r.URL.Query().Get("to")); tStr != "" {
		if t, terr := time.ParseInLocation("2006-01-02", tStr, loc); terr == nil {
			toTs = t.Add(24*time.Hour - time.Second).Unix()
		}
	}
	rep, err := s.store.GetAdminOperatorReportRange(opBotID, id, days, fromTs, toTs)
	if err != nil {
		fail(w, 404, "ادمین یافت نشد")
		return
	}
	srvs, _ := s.store.ListServers(opBotID, false)
	resp := map[string]any{
		"ok":      true,
		"report":  rep,
		"servers": srvs,
	}
	if r.Header.Get("X-MB-Role") == "superadmin" {
		allBots, _ := s.store.ListBots(false)
		allSrvs, _ := s.store.ListServers(0, false)
		resp["all_bots"] = allBots
		resp["all_servers"] = allSrvs
	} else {
		if bi, berr := s.store.GetBot(opBotID, false); berr == nil {
			resp["all_bots"] = []db.BotInstance{*bi}
		}
		resp["all_servers"] = srvs
	}
	writeJSON(w, 200, resp)
}

func (s *Server) handleGetAdminBotLiveTraffic(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	_, opBotID, found := s.resolveOperatorScope(r, id)
	if !found {
		fail(w, 404, "ادمین یافت نشد")
		return
	}
	ords, err := s.store.ListOrdersByAdmin(opBotID, id, 100)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	srvCache := map[int64]*xui.Client{}
	stBot := s.store.GetBotSettings(opBotID)
	px := ""
	if netutil.IsProxyReachable(stBot.SocksProxy) {
		px = stBot.SocksProxy
	}
	var totalUsedBytes, totalQuotaBytes int64
	items := make([]map[string]any, 0, len(ords))

	for _, o := range ords {
		if o.ProductKind != "vpn_3xui" || o.ServerID <= 0 || o.ClientEmail == "" {
			continue
		}
		cli, exists := srvCache[o.ServerID]
		var srv *db.Server3XUI
		if !exists {
			if sv, serr := s.store.GetServer(o.ServerID, true); serr == nil && sv.BotID == opBotID {
				srv = sv
				cli = xui.NewClientWithMode(sv.PanelURL, sv.AuthMode, sv.Username, sv.Password, sv.APIToken, "")
			}
			srvCache[o.ServerID] = cli
		}
		if cli == nil {
			continue
		}
		tr, terr := cli.GetClientTraffic(o.ClientEmail)
		if terr != nil && px != "" {
			if srv == nil {
				if sv, serr := s.store.GetServer(o.ServerID, true); serr == nil && sv.BotID == opBotID {
					srv = sv
				}
			}
			if srv != nil {
				cliP := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, px)
				if tr2, terr2 := cliP.GetClientTraffic(o.ClientEmail); terr2 == nil {
					tr, terr = tr2, nil
					srvCache[o.ServerID] = cliP
				}
			}
		}
		if terr == nil && tr != nil {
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

func (s *Server) handleResetAdminBotStats(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	op, opBotID, found := s.resolveOperatorScope(r, id)
	if !found || op == nil {
		fail(w, 404, "ادمین یافت نشد")
		return
	}
	deleted, err := s.store.ResetAdminOperatorStats(opBotID, id)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.store.AddAuditLog(opBotID, r.Header.Get("X-MB-User"), "adminbot.reset_stats", fmt.Sprintf("Reset stats for %s (#%d, cleared %d events)", op.Name, id, deleted), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"deleted": deleted,
		"message": fmt.Sprintf("آمار و تاریخچه فعالیت‌های %s با موفقیت ریست شد (%d رکورد پاک شد).", op.Name, deleted),
	})
}

func (s *Server) handleChargeAdminBotOp(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	op, opBotID, found := s.resolveOperatorScope(r, id)
	if !found || op == nil {
		fail(w, 404, "ادمین یافت نشد")
		return
	}
	var req struct {
		DeltaIRR int64  `json:"delta_irr"`
		Note     string `json:"note"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.DeltaIRR == 0 {
		fail(w, 400, "مبلغ معتبر وارد کنید")
		return
	}
	actor := r.Header.Get("X-MB-User")
	newBal, err := s.store.AdjustAdminBalance(opBotID, id, req.DeltaIRR, actor, strings.TrimSpace(req.Note))
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.store.AddAuditLog(opBotID, actor, "adminbot.credit", fmt.Sprintf("Admin #%d %+d T -> %d T", id, req.DeltaIRR, newBal), r.RemoteAddr)
	if op.TelegramID > 0 {
		dir := "شارژ شد"
		amt := req.DeltaIRR
		if req.DeltaIRR < 0 {
			dir = "کسر شد"
			amt = -req.DeltaIRR
		}
		s.bots.SendMessage(opBotID, op.TelegramID, fmt.Sprintf(
			"💰 <b>کیف پول ادمین شما %s</b>\n────────────────────\n▪ مبلغ: <b>%d تومان</b>\n▪ موجودی فعلی: <b>%d تومان</b>",
			dir, amt, newBal,
		))
	}
	writeJSON(w, 200, map[string]any{"ok": true, "balance_irr": newBal, "message": "موجودی کیف پول ادمین بروزرسانی شد."})
}

func (s *Server) handleCreateAdminBotOp(w http.ResponseWriter, r *http.Request) {
	activeBotID := s.resolveBotID(r)
	isSuper := r.Header.Get("X-MB-Role") == "superadmin"
	var req struct {
		db.AdminBotOperator
		TargetBotID int64  `json:"target_bot_id"`
		NewBotName         string   `json:"new_bot_name"`
		NewBotToken        string   `json:"new_bot_token"`
		NewBotLiteMode     bool     `json:"new_bot_lite_mode"`
		NewBotLiteFeatures []string `json:"new_bot_lite_features"`
		WebUsername string `json:"web_username"`
		WebPassword string `json:"web_password"`
	}
	if !readJSON(w, r, &req) {
		return
	}

	targetBot := activeBotID
	if isSuper {
		if req.TargetBotID == -1 {
			// Quick-create a dedicated new Telegram Sub-Bot right for this admin!
			bName := strings.TrimSpace(req.NewBotName)
			if bName == "" {
				bName = strings.TrimSpace(req.PanelName)
			}
			if bName == "" {
				bName = "Bot " + strings.TrimSpace(req.Name)
			}
			tgStr := ""
			if req.TelegramID > 0 {
				tgStr = strconv.FormatInt(req.TelegramID, 10)
			}
			newBID, berr := s.store.CreateSubBot(bName, strings.TrimSpace(req.NewBotToken), bName, tgStr, 0)
			if berr != nil {
				fail(w, 400, "خطا در ساخت ربات جدید: "+berr.Error())
				return
			}
			if req.NewBotLiteMode || len(req.NewBotLiteFeatures) > 0 {
				_ = s.store.SetBotLiteConfig(newBID, req.NewBotLiteMode, req.NewBotLiteFeatures)
			}
			if strings.TrimSpace(req.NewBotToken) != "" {
				s.bots.ReloadBot(newBID)
			}
			targetBot = newBID
		} else if req.TargetBotID > 0 {
			if _, berr := s.store.GetBot(req.TargetBotID, false); berr != nil {
				fail(w, 400, "ربات مقصد یافت نشد")
				return
			}
			targetBot = req.TargetBotID
		}
	}

	op := req.AdminBotOperator
	op.BotID = targetBot
	op.Enabled = true
	op.WebAdminID = 0
	if !isSuper {
		if op.SuperAdmin {
			fail(w, http.StatusForbidden, "فقط مالک کل می‌تواند دسترسی super_admin تعریف کند")
			return
		}
		if strings.TrimSpace(req.WebUsername) != "" {
			fail(w, http.StatusForbidden, "ساخت اکانت پنل وب فقط توسط مالک کل مجاز است")
			return
		}
	}

	if op.AssignedServerID > 0 {
		sv, serr := s.store.GetServer(op.AssignedServerID, false)
		if serr != nil || sv.BotID != targetBot {
			fail(w, 400, "سرور انتخاب‌شده متعلق به این ربات نیست")
			return
		}
		if op.PanelName == "" {
			op.PanelName = sv.Name
		}
		if op.PanelURL == "" {
			op.PanelURL = sv.PanelURL
		}
	}

	var createdWebID int64
	if wu := strings.TrimSpace(req.WebUsername); wu != "" {
		if len(req.WebPassword) < 6 {
			fail(w, 400, "رمز عبور پنل وب ادمین باید حداقل ۶ کاراکتر باشد")
			return
		}
		webID, werr := s.store.CreateAdminWithRoleID(wu, req.WebPassword, "bot_admin", targetBot)
		if werr != nil {
			fail(w, 400, "خطا در ساخت یوزر پنل وب (ممکن است نام کاربری تکراری باشد): "+werr.Error())
			return
		}
		createdWebID = webID
		op.WebAdminID = webID
	}

	id, code, err := s.store.CreateAdminBotOperator(&op)
	if err != nil {
		if createdWebID > 0 {
			_ = s.store.DeleteWebAdmin(createdWebID)
		}
		fail(w, 400, err.Error())
		return
	}
	s.store.AddAuditLog(targetBot, r.Header.Get("X-MB-User"), "adminbot.add", fmt.Sprintf("%s on Bot#%d (mode=%s, srv=%d)", op.Name, targetBot, op.BillingMode, op.AssignedServerID), r.RemoteAddr)
	if op.TelegramID > 0 {
		st := s.store.GetBotSettings(targetBot)
		pName := op.PanelName
		if pName == "" {
			pName = st.BrandName
		}
		s.bots.SendMessage(targetBot, op.TelegramID, fmt.Sprintf(
			"⚙️ <b>دسترسی ربات ادمین (%s) برای شما فعال شد!</b>\n────────────────────\nبرای باز کردن منوی اختصاصی مدیریت، دستور <code>/start</code> یا <code>/admin</code> را ارسال کنید.",
			escapeHTML(pName),
		))
	}
	writeJSON(w, 200, map[string]any{
		"ok":              true,
		"id":              id,
		"bot_id":          targetBot,
		"activation_code": code,
		"message":         fmt.Sprintf("ادمین روی ربات #%d ثبت و فعال شد!", targetBot),
	})
}

func (s *Server) handleUpdateAdminBotOp(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	existing, curBotID, found := s.resolveOperatorScope(r, id)
	if !found || existing == nil {
		fail(w, 404, "ادمین یافت نشد")
		return
	}
	// Decode on top of existing operator so partial updates don't wipe omitted fields.
	req := struct {
		db.AdminBotOperator
		TargetBotID int64  `json:"target_bot_id"`
		WebUsername string `json:"web_username"`
		WebPassword string `json:"web_password"`
	}{
		AdminBotOperator: *existing,
	}
	if !readJSON(w, r, &req) {
		return
	}
	op := req.AdminBotOperator
	op.ID = id
	op.BotID = curBotID
	op.WebAdminID = existing.WebAdminID
	isSuper := r.Header.Get("X-MB-Role") == "superadmin"
	if !isSuper {
		if op.SuperAdmin && !existing.SuperAdmin {
			fail(w, http.StatusForbidden, "فقط مالک کل می‌تواند دسترسی super_admin اعطا کند")
			return
		}
		if existing.SuperAdmin {
			fail(w, http.StatusForbidden, "ویرایش اپراتور super_admin فقط توسط مالک کل مجاز است")
			return
		}
		if strings.TrimSpace(req.WebUsername) != "" {
			fail(w, http.StatusForbidden, "ساخت اکانت پنل وب فقط توسط مالک کل مجاز است")
			return
		}
	}
	if isSuper && req.TargetBotID > 0 {
		if _, berr := s.store.GetBot(req.TargetBotID, false); berr != nil {
			fail(w, 400, "ربات مقصد یافت نشد")
			return
		}
		op.BotID = req.TargetBotID
	}
	if op.AssignedServerID > 0 {
		sv, serr := s.store.GetServer(op.AssignedServerID, false)
		if serr != nil || sv.BotID != op.BotID {
			fail(w, 400, "سرور انتخاب‌شده متعلق به این ربات نیست")
			return
		}
	}
	if op.WebAdminID > 0 {
		if !isSuper {
			webAdms, _ := s.store.ListWebAdmins()
			var targetWA *db.WebAdmin
			for i := range webAdms {
				if webAdms[i].ID == op.WebAdminID {
					targetWA = &webAdms[i]
					break
				}
			}
			allowedOnlyThisBot := targetWA != nil && targetWA.Role != "superadmin" && targetWA.BotID == curBotID
			if targetWA != nil && targetWA.Role != "superadmin" && len(targetWA.BotIDs) > 0 {
				allowedOnlyThisBot = len(targetWA.BotIDs) == 1 && targetWA.BotIDs[0] == curBotID
			}
			if !allowedOnlyThisBot {
				fail(w, http.StatusForbidden, "اکانت وب ادمین متصل‌شده متعلق به این ربات نیست")
				return
			}
		}
		if err := s.store.UpdateWebAdmin(op.WebAdminID, "bot_admin", op.BotID, strings.TrimSpace(req.WebPassword)); err != nil {
			fail(w, 400, "خطا در بروزرسانی اکانت وب ادمین: "+err.Error())
			return
		}
	} else if wu := strings.TrimSpace(req.WebUsername); wu != "" {
		if len(req.WebPassword) < 6 {
			fail(w, 400, "برای ساخت اکانت پنل وب، رمز عبور حداقل ۶ کاراکتر الزامی است")
			return
		}
		webID, werr := s.store.CreateAdminWithRoleID(wu, req.WebPassword, "bot_admin", op.BotID)
		if werr != nil {
			fail(w, 400, "خطا در ساخت یوزر پنل وب: "+werr.Error())
			return
		}
		op.WebAdminID = webID
	}
	if err := s.store.UpdateAdminBotOperator(&op); err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.store.AddAuditLog(op.BotID, r.Header.Get("X-MB-User"), "adminbot.update", fmt.Sprintf("Admin #%d -> Bot#%d, Srv#%d (%s)", id, op.BotID, op.AssignedServerID, op.BillingMode), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "تنظیمات، ربات، پنل و دسترسی‌های ادمین بروزرسانی شد."})
}

func (s *Server) handleToggleAdminBotOp(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	_, opBotID, found := s.resolveOperatorScope(r, id)
	if !found {
		fail(w, 404, "ادمین یافت نشد")
		return
	}
	en, err := s.store.ToggleAdminBotOperator(opBotID, id)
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
	_, opBotID, found := s.resolveOperatorScope(r, id)
	if !found {
		fail(w, 404, "ادمین یافت نشد")
		return
	}
	if err := s.store.DeleteAdminBotOperator(opBotID, id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "ادمین حذف شد."})
}
