package api

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/fulfill"
	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/xui"
)

func (s *Server) activeSocksProxy(botID int64) string {
	st := s.store.GetBotSettings(botID)
	px := strings.TrimSpace(st.SocksProxy)
	if px != "" && netutil.IsProxyReachable(px) {
		return px
	}
	return ""
}

func (s *Server) handleWebAppCreateClient(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	var req struct {
		ServerID int64  `json:"server_id"`
		Email    string `json:"email"`
		GB       int    `json:"gb"`
		Days     int    `json:"days"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.GB < 0 || req.GB > 100000 || req.Days < 0 || req.Days > 3650 {
		fail(w, http.StatusBadRequest, "مقدار حجم یا مدت نامعتبر است")
		return
	}
	var srv *db.Server3XUI
	var err error
	if req.ServerID > 0 {
		srv, err = s.store.GetServer(req.ServerID, true)
		if err != nil || srv.BotID != botID {
			fail(w, http.StatusNotFound, "سرور 3X-UI یافت نشد")
			return
		}
	} else {
		srv, err = s.store.PickLeastLoadedServer(botID)
		if err != nil {
			fail(w, http.StatusBadRequest, "هیچ سرور 3X-UI فعالی ثبت نشده است")
			return
		}
	}
	inbIDs := fulfill.ParseInboundIDs("", srv.InboundsJSON)
	if len(inbIDs) == 0 {
		fail(w, http.StatusBadRequest, "هیچ اینباندی روی سرور انتخاب نشده است")
		return
	}
	st := s.store.GetBotSettings(botID)
	actor := r.Header.Get("X-MB-User")
	if actor == "" {
		actor = "webapp"
	}
	email := s.fulfiller.GenerateAdminClientEmail(botID, 0, actor, req.Email)
	var totalBytes int64
	if req.GB > 0 {
		totalBytes = int64(req.GB) * 1024 * 1024 * 1024
	}
	var dur time.Duration
	if req.Days > 0 {
		dur = time.Duration(req.Days) * 24 * time.Hour
	}
	resetDays := xui.ResetDaysFromPolicy(st.TrafficResetPolicy)
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	created, cerr := cli.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, 0, resetDays, "WebApp by "+actor)
	if cerr != nil {
		if px := s.activeSocksProxy(botID); px != "" {
			cliPx := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, px)
			if c2, err2 := cliPx.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, 0, resetDays, "WebApp by "+actor); err2 == nil {
				created, cerr = c2, nil
			}
		}
	}
	if cerr != nil {
		fail(w, http.StatusBadGateway, cerr.Error())
		return
	}
	subBase := strings.TrimRight(srv.SubBaseURL, "/")
	if subBase == "" {
		subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
	}
	subURL := subBase + "/" + created.SubID
	rb := make([]byte, 3)
	_, _ = rand.Read(rb)
	ordCode := fmt.Sprintf("WA-%d-%s", time.Now().Unix()%1000000, strings.ToUpper(hex.EncodeToString(rb)))
	oid, _ := s.store.CreateOrder(&db.Order{
		BotID:         botID,
		OrderCode:     ordCode,
		UserID:        0,
		ProductID:     0,
		ProductName:   fmt.Sprintf("ساخت وب‌اپ (%dGB · %d روز)", req.GB, req.Days),
		ProductKind:   "vpn_3xui",
		ServerID:      srv.ID,
		Status:        "active",
		ClientEmail:   created.Email,
		ClientUUID:    created.UUID,
		SubID:         created.SubID,
		SubURL:        subURL,
		DeliveredData: "Subscription: " + subURL,
		ExpiresAt:     created.ExpiresAt,
	})
	s.store.AddAuditLog(botID, actor, "webapp.create_client", fmt.Sprintf("%s on %s (%dGB/%dd)", created.Email, srv.Name, req.GB, req.Days), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{
		"ok":          true,
		"order_id":    oid,
		"server_id":   srv.ID,
		"server_name": srv.Name,
		"email":       created.Email,
		"uuid":        created.UUID,
		"sub_id":      created.SubID,
		"sub_url":     subURL,
		"expires_at":  created.ExpiresAt,
	})
}

func extractWebAppSearchTerms(raw string) ([]string, string) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, ""
	}
	var terms []string
	var pastedSub string
	seen := map[string]bool{}
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		l := strings.ToLower(s)
		if !seen[l] {
			seen[l] = true
			terms = append(terms, s)
		}
	}
	subURLs, cfgs := xui.ParseSampleBlock(raw)
	for _, su := range subURLs {
		if pastedSub == "" {
			pastedSub = su
		}
		if pu, err := url.Parse(strings.TrimSpace(su)); err == nil {
			parts := strings.Split(strings.Trim(pu.Path, "/"), "/")
			if len(parts) > 0 && len(parts[len(parts)-1]) >= 3 {
				add(parts[len(parts)-1])
			}
		}
		add(su)
	}
	for _, c := range cfgs {
		if c.UUID != "" {
			add(c.UUID)
		}
		if c.Remark != "" {
			add(c.Remark)
			for _, sep := range []string{"-", "|", ":", " "} {
				if idx := strings.LastIndex(c.Remark, sep); idx >= 0 && idx+1 < len(c.Remark) {
					tail := strings.TrimSpace(c.Remark[idx+1:])
					if len(tail) >= 3 {
						add(tail)
					}
				}
			}
		}
	}
	if len(terms) == 0 {
		add(raw)
	}
	return terms, pastedSub
}

func (s *Server) handleWebAppFindClient(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	rawQ := strings.TrimSpace(r.URL.Query().Get("q"))
	if rawQ == "" {
		fail(w, http.StatusBadRequest, "نام کاربری، UUID یا لینک اشتراک را وارد کنید")
		return
	}
	terms, pastedSub := extractWebAppSearchTerms(rawQ)

	for _, term := range terms {
		if ords, err := s.store.SearchOrdersAdmin(botID, term, 3); err == nil && len(ords) > 0 {
			for _, o := range ords {
				for _, extra := range []string{o.ClientEmail, o.SubID, o.ClientUUID} {
					extra = strings.TrimSpace(extra)
					if extra != "" {
						terms = append(terms, extra)
					}
				}
			}
			break
		}
	}

	srvs, _ := s.store.ListServers(botID, true)
	px := s.activeSocksProxy(botID)

	tryFind := func(cands []string) (*db.Server3XUI, *xui.LiveClientRecord) {
		for i := range srvs {
			srv := srvs[i]
			if !srv.Enabled {
				continue
			}
			cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
			for _, term := range cands {
				if rec, err := cli.FindClientLive(term); err == nil && rec != nil {
					return &srv, rec
				}
			}
			if px != "" {
				cliPx := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, px)
				for _, term := range cands {
					if rec, err := cliPx.FindClientLive(term); err == nil && rec != nil {
						return &srv, rec
					}
				}
			}
		}
		return nil, nil
	}

	srv, rec := tryFind(terms)
	if rec == nil && pastedSub != "" {
		if _, uerr := netutil.ValidatePublicHTTPURL(pastedSub); uerr == nil {
			body := xui.FetchSubscriptionBody(pastedSub, px)
			if body == "" && px != "" {
				body = xui.FetchSubscriptionBody(pastedSub, "")
			}
			if body != "" {
				extraTerms, _ := extractWebAppSearchTerms(body)
				if len(extraTerms) > 0 {
					srv, rec = tryFind(extraTerms)
				}
			}
		}
	}

	if rec != nil && srv != nil {
		subBase := strings.TrimRight(srv.SubBaseURL, "/")
		if subBase == "" {
			subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
		}
		subURL := ""
		if rec.SubID != "" {
			subURL = subBase + "/" + rec.SubID
		}
		inbIDs := rec.InboundIDs
		if len(inbIDs) == 0 {
			inbIDs = fulfill.ParseInboundIDs("", srv.InboundsJSON)
		}
		writeJSON(w, 200, map[string]any{
			"ok": true,
			"client": map[string]any{
				"server_id":   srv.ID,
				"server_name": srv.Name,
				"email":       rec.Email,
				"uuid":        rec.UUID,
				"sub_id":      rec.SubID,
				"sub_url":     subURL,
				"enable":      rec.Enable,
				"up":          rec.Up,
				"down":        rec.Down,
				"total":       rec.Total,
				"expiry_ms":   rec.ExpiryTime,
				"reset_days":  rec.ResetDays,
				"inbound_ids": inbIDs,
			},
		})
		return
	}
	fail(w, http.StatusNotFound, "کاربری با این مشخصات روی سرورهای 3X-UI یافت نشد")
}

func (s *Server) handleWebAppClientAction(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	var req struct {
		ServerID   int64  `json:"server_id"`
		Email      string `json:"email"`
		UUID       string `json:"uuid"`
		SubID      string `json:"sub_id"`
		InboundIDs []int  `json:"inbound_ids"`
		Total      int64  `json:"total"`
		ExpiryMs   int64  `json:"expiry_ms"`
		ResetDays  int    `json:"reset_days"`
		Enable     bool   `json:"enable"`
		Action     string `json:"action"` // add_gb | add_days | reset | toggle | delete
		Value      int    `json:"value"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	srv, err := s.store.GetServer(req.ServerID, true)
	if err != nil || srv.BotID != botID {
		fail(w, http.StatusNotFound, "سرور یافت نشد")
		return
	}
	allowedInbs := fulfill.ParseInboundIDs("", srv.InboundsJSON)
	allowedSet := map[int]bool{}
	for _, id := range allowedInbs {
		allowedSet[id] = true
	}
	var inbIDs []int
	for _, id := range req.InboundIDs {
		if len(allowedSet) == 0 || allowedSet[id] {
			inbIDs = append(inbIDs, id)
		}
	}
	if len(inbIDs) == 0 {
		inbIDs = allowedInbs
	}
	px := s.activeSocksProxy(botID)
	runWithFallback := func(fn func(cli *xui.Client) error) error {
		cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
		e1 := fn(cli)
		if e1 != nil && px != "" {
			cliPx := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, px)
			if e2 := fn(cliPx); e2 == nil {
				return nil
			}
		}
		return e1
	}
	// Refresh live client state from 3X-UI server-side before relative mutations (fixes stale-state overwrites)
	curTotal := req.Total
	curExpMs := req.ExpiryMs
	curEnable := req.Enable
	if req.Email != "" && (req.Action == "add_gb" || req.Action == "add_days" || req.Action == "toggle") {
		var liveTr *xui.ClientTraffic
		if runWithFallback(func(cli *xui.Client) error {
			var e error
			liveTr, e = cli.GetClientTraffic(req.Email)
			return e
		}) == nil && liveTr != nil {
			curTotal = liveTr.Total
			curExpMs = liveTr.ExpiryTime
			curEnable = liveTr.Enable
		}
	}
	actor := r.Header.Get("X-MB-User")

	switch req.Action {
	case "add_gb":
		if req.Value == 0 || req.Value > 10000 || req.Value < -10000 {
			fail(w, http.StatusBadRequest, "مقدار حجم نامعتبر است")
			return
		}
		newTotal := curTotal + int64(req.Value)*1024*1024*1024
		if newTotal < 0 {
			newTotal = 0
		}
		if err := runWithFallback(func(cli *xui.Client) error {
			return cli.ModifyClientParams(inbIDs, req.UUID, req.Email, req.SubID, newTotal, curExpMs, 0, req.ResetDays, false, "WebApp Volume")
		}); err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		s.store.AddAuditLog(botID, actor, "webapp.add_gb", fmt.Sprintf("%s %+dGB", req.Email, req.Value), r.RemoteAddr)
		writeJSON(w, 200, map[string]any{"ok": true, "total": newTotal, "expiry_ms": curExpMs, "enable": curEnable, "message": fmt.Sprintf("%+d GB اعمال شد", req.Value)})
	case "add_days":
		if req.Value == 0 || req.Value > 3650 || req.Value < -3650 {
			fail(w, http.StatusBadRequest, "تعداد روز نامعتبر است")
			return
		}
		base := time.Now()
		if curExpMs > base.Unix()*1000 {
			base = time.Unix(curExpMs/1000, 0)
		}
		newExpMs := base.Add(time.Duration(req.Value) * 24 * time.Hour).Unix() * 1000
		if err := runWithFallback(func(cli *xui.Client) error {
			return cli.ModifyClientParams(inbIDs, req.UUID, req.Email, req.SubID, curTotal, newExpMs, 0, req.ResetDays, false, "WebApp Days")
		}); err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		s.store.AddAuditLog(botID, actor, "webapp.add_days", fmt.Sprintf("%s %+dd", req.Email, req.Value), r.RemoteAddr)
		writeJSON(w, 200, map[string]any{"ok": true, "total": curTotal, "expiry_ms": newExpMs, "enable": curEnable, "message": fmt.Sprintf("%+d روز تمدید شد", req.Value)})
	case "reset":
		if err := runWithFallback(func(cli *xui.Client) error {
			return cli.ModifyClientParams(inbIDs, req.UUID, req.Email, "", -1, -1, 0, -1, true, "WebApp Reset")
		}); err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		s.store.AddAuditLog(botID, actor, "webapp.reset", req.Email, r.RemoteAddr)
		writeJSON(w, 200, map[string]any{"ok": true, "message": "مصرف ترافیک صفر شد"})
	case "toggle":
		next := !curEnable
		if err := runWithFallback(func(cli *xui.Client) error {
			return cli.SetClientEnabled(inbIDs, req.UUID, req.Email, req.SubID, curTotal, curExpMs, 0, req.ResetDays, next)
		}); err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		s.store.AddAuditLog(botID, actor, "webapp.toggle", fmt.Sprintf("%s enable=%v", req.Email, next), r.RemoteAddr)
		msg := "کاربر غیرفعال شد"
		if next {
			msg = "کاربر فعال شد"
		}
		writeJSON(w, 200, map[string]any{"ok": true, "total": curTotal, "expiry_ms": curExpMs, "enable": next, "message": msg})
	case "delete":
		if err := runWithFallback(func(cli *xui.Client) error {
			return cli.DeleteClient(inbIDs, req.UUID, req.Email)
		}); err != nil {
			fail(w, http.StatusBadGateway, err.Error())
			return
		}
		s.store.AddAuditLog(botID, actor, "webapp.delete", req.Email, r.RemoteAddr)
		writeJSON(w, 200, map[string]any{"ok": true, "message": "کاربر از سرور حذف شد"})
	default:
		fail(w, http.StatusBadRequest, "عملیات ناشناخته")
	}
}
