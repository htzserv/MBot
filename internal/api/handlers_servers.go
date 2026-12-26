package api

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/xui"
)

func (s *Server) listInboundsWithFallback(botID int64, panelURL, authMode, username, password, apiToken string) ([]xui.InboundInfo, error) {
	cli := xui.NewClientWithMode(panelURL, authMode, username, password, apiToken, "")
	inbs, err := cli.ListInbounds()
	if err == nil {
		return inbs, nil
	}
	st := s.store.GetBotSettings(botID)
	if st.SocksProxy != "" && netutil.IsProxyReachable(st.SocksProxy) {
		cliPx := xui.NewClientWithMode(panelURL, authMode, username, password, apiToken, st.SocksProxy)
		if inbsPx, errPx := cliPx.ListInbounds(); errPx == nil {
			return inbsPx, nil
		}
	}
	return nil, err
}

func (s *Server) handleListServers(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListServers(s.resolveBotID(r), false)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "servers": list})
}

func (s *Server) handleServerWizardProbe(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	var req struct {
		ServerID  int64  `json:"server_id"`
		PanelURL  string `json:"panel_url"`
		AuthMode  string `json:"auth_mode"`
		Username  string `json:"username"`
		SecretAPI string `json:"secret_api"`
		Name      string `json:"name"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	cleanURL, errMsg := xui.ValidatePanelURL(req.PanelURL)
	if errMsg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]any{
			"ok":             false,
			"error":          errMsg,
			"trailing_slash": strings.HasSuffix(strings.TrimSpace(req.PanelURL), "/"),
			"clean_url":      strings.TrimRight(strings.TrimSpace(req.PanelURL), "/"),
		})
		return
	}
	secret := strings.TrimSpace(req.SecretAPI)
	if secret == "" && req.ServerID > 0 {
		if existing, gerr := s.store.GetServer(req.ServerID, true); gerr == nil && existing.BotID == botID {
			// Only reuse stored credentials if cleanURL targets the exact same scheme+host+port as existing.PanelURL (prevents credential exfiltration)
			uOld, e1 := url.Parse(strings.TrimRight(existing.PanelURL, "/"))
			uNew, e2 := url.Parse(cleanURL)
			if e1 == nil && e2 == nil && strings.EqualFold(uOld.Scheme, uNew.Scheme) && strings.EqualFold(uOld.Host, uNew.Host) {
				secret = existing.Password
				if secret == "" {
					secret = existing.APIToken
				}
			}
		}
	}
	xui.ClearSessionCache(cleanURL)
	inbounds, err := s.listInboundsWithFallback(botID, cleanURL, req.AuthMode, req.Username, secret, secret)
	probeOK := err == nil
	msg := "Connected to 3X-UI and loaded live inbounds."
	if err != nil {
		msg = "Could not fetch live inbounds (" + err.Error() + "); paste a sample config in Step 2 to identify server & sub URL."
	}
	suggestedName := strings.TrimSpace(req.Name)
	if suggestedName == "" {
		if pu, perr := url.Parse(cleanURL); perr == nil && pu.Hostname() != "" {
			suggestedName = pu.Hostname()
		} else {
			suggestedName = "3X-UI-1"
		}
	}
	writeJSON(w, 200, map[string]any{
		"ok":             true,
		"probe_ok":       probeOK,
		"message":        msg,
		"panel_url":      cleanURL,
		"suggested_name": suggestedName,
		"live_inbounds":  inbounds,
		"sub_hint":       cleanURL + "/sub",
	})
}

func (s *Server) handleServerWizardAnalyze(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SampleConfig string            `json:"sample_config"`
		PanelURL     string            `json:"panel_url"`
		LiveInbounds []xui.InboundInfo `json:"live_inbounds"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if strings.TrimSpace(req.SampleConfig) == "" {
		fail(w, http.StatusBadRequest, "sample config or subscription link is required")
		return
	}
	subURLs, configs := xui.ParseSampleBlock(req.SampleConfig)
	if len(subURLs) > 5 {
		subURLs = subURLs[:5]
	}
	subBase := ""
	for _, su := range subURLs {
		if subBase == "" {
			subBase = xui.ExtractSubBaseURL(su)
		}
		if _, uerr := netutil.ValidatePublicHTTPURL(su); uerr != nil {
			continue
		}
		body := xui.FetchSubscriptionBody(su, "")
		if body != "" {
			_, fetched := xui.ParseSampleBlock(body)
			configs = append(configs, fetched...)
		}
	}
	if subBase == "" && strings.TrimSpace(req.PanelURL) != "" {
		subBase = strings.TrimRight(strings.TrimSpace(req.PanelURL), "/") + "/sub"
	}

	var resultInbounds []xui.InboundInfo
	if len(req.LiveInbounds) > 0 {
		resultInbounds = xui.MatchInbounds(req.LiveInbounds, configs)
	} else {
		for i, c := range configs {
			rem := c.Remark
			if rem == "" {
				rem = strings.ToUpper(c.Protocol)
			}
			resultInbounds = append(resultInbounds, xui.InboundInfo{
				ID:       i + 1,
				Tag:      rem,
				Remark:   rem,
				Protocol: c.Protocol,
				Port:     c.Port,
				Enable:   true,
				Selected: true,
			})
		}
	}

	protosMap := map[string]bool{}
	var protos []string
	for _, c := range configs {
		if c.Protocol != "" && !protosMap[c.Protocol] {
			protosMap[c.Protocol] = true
			protos = append(protos, c.Protocol)
		}
	}

	writeJSON(w, 200, map[string]any{
		"ok":           true,
		"sub_base_url": strings.TrimRight(subBase, "/"),
		"parsed_count": len(configs),
		"protocols":    protos,
		"inbounds":     resultInbounds,
		"message":      "Config analyzed and matched against 3X-UI inbounds.",
	})
}

func (s *Server) handleServerWizardSave(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	var req struct {
		Name        string            `json:"name"`
		PanelURL    string            `json:"panel_url"`
		SubBaseURL  string            `json:"sub_base_url"`
		AuthMode    string            `json:"auth_mode"`
		Username    string            `json:"username"`
		SecretAPI   string            `json:"secret_api"`
		ShowQR      *bool             `json:"show_qr"`
		ShowDetails *bool             `json:"show_details"`
		ShowLink    *bool             `json:"show_link"`
		ShowFlags   *bool             `json:"show_flags"`
		Inbounds    []xui.InboundInfo `json:"inbounds"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	cleanURL, errMsg := xui.ValidatePanelURL(req.PanelURL)
	if errMsg != "" {
		fail(w, http.StatusBadRequest, errMsg)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = "3X-UI"
	}
	var selected []xui.InboundInfo
	for _, it := range req.Inbounds {
		if it.Selected {
			selected = append(selected, it)
		}
	}
	if len(selected) == 0 && len(req.Inbounds) > 0 {
		selected = req.Inbounds
	}
	inbBytes, _ := json.Marshal(selected)
	subBase := strings.TrimRight(strings.TrimSpace(req.SubBaseURL), "/")
	if subBase == "" {
		subBase = cleanURL + "/sub"
	}

	initStatus, initErr := "online", ""
	if _, perr := s.listInboundsWithFallback(botID, cleanURL, req.AuthMode, strings.TrimSpace(req.Username), strings.TrimSpace(req.SecretAPI), strings.TrimSpace(req.SecretAPI)); perr != nil {
		initStatus = "offline"
		initErr = perr.Error()
	}
	srv := &db.Server3XUI{
		BotID:        botID,
		Name:         name,
		PanelURL:     cleanURL,
		SubBaseURL:   subBase,
		AuthMode:     req.AuthMode,
		Username:     strings.TrimSpace(req.Username),
		Password:     strings.TrimSpace(req.SecretAPI),
		APIToken:     strings.TrimSpace(req.SecretAPI),
		InboundsJSON: string(inbBytes),
		ShowQR:       db.BoolVal(req.ShowQR, true),
		ShowDetails:  db.BoolVal(req.ShowDetails, true),
		ShowLink:     db.BoolVal(req.ShowLink, true),
		ShowFlags:    db.BoolVal(req.ShowFlags, true),
		Enabled:      true,
		Status:       initStatus,
		LastError:    initErr,
	}
	id, err := s.store.AddServer(srv)
	if err != nil {
		fail(w, http.StatusBadRequest, "failed to save server: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "id": id, "message": "3X-UI server added and ready!"})
}

func (s *Server) handleToggleServer(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	srv, err := s.store.GetServer(id, false)
	if err != nil || srv.BotID != s.resolveBotID(r) {
		fail(w, 404, "server not found")
		return
	}
	en, err := s.store.ToggleServer(id)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "enabled": en})
}

func (s *Server) handleGetServer(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	srv, err := s.store.GetServer(id, false)
	if err != nil || srv.BotID != s.resolveBotID(r) {
		fail(w, 404, "server not found")
		return
	}
	var inbs []xui.InboundInfo
	_ = json.Unmarshal([]byte(srv.InboundsJSON), &inbs)
	writeJSON(w, 200, map[string]any{"ok": true, "server": srv, "inbounds": inbs})
}

func (s *Server) handleUpdateServer(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	existing, err := s.store.GetServer(id, true)
	if err != nil || existing.BotID != botID {
		fail(w, 404, "server not found")
		return
	}
	var req struct {
		Name        string            `json:"name"`
		PanelURL    string            `json:"panel_url"`
		SubBaseURL  string            `json:"sub_base_url"`
		AuthMode    string            `json:"auth_mode"`
		Username    string            `json:"username"`
		SecretAPI   string            `json:"secret_api"`
		ShowQR      *bool             `json:"show_qr"`
		ShowDetails *bool             `json:"show_details"`
		ShowLink    *bool             `json:"show_link"`
		ShowFlags   *bool             `json:"show_flags"`
		Enabled     *bool             `json:"enabled"`
		Inbounds    []xui.InboundInfo `json:"inbounds"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	cleanURL, errMsg := xui.ValidatePanelURL(req.PanelURL)
	if errMsg != "" {
		fail(w, http.StatusBadRequest, errMsg)
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		name = existing.Name
	}
	subBase := strings.TrimRight(strings.TrimSpace(req.SubBaseURL), "/")
	if subBase == "" {
		subBase = cleanURL + "/sub"
	}
	en := existing.Enabled
	if req.Enabled != nil {
		en = *req.Enabled
	}
	inbJSON := existing.InboundsJSON
	if req.Inbounds != nil {
		selected := make([]xui.InboundInfo, 0, len(req.Inbounds))
		for _, it := range req.Inbounds {
			if it.Selected {
				selected = append(selected, it)
			}
		}
		if b, merr := json.Marshal(selected); merr == nil {
			inbJSON = string(b)
		}
	}
	newSec := strings.TrimSpace(req.SecretAPI)
	mode := strings.TrimSpace(req.AuthMode)
	if mode == "" {
		mode = existing.AuthMode
	}
	xui.ClearSessionCache(existing.PanelURL)
	xui.ClearSessionCache(cleanURL)
	upd := &db.Server3XUI{
		ID:           id,
		BotID:        botID,
		Name:         name,
		PanelURL:     cleanURL,
		SubBaseURL:   subBase,
		AuthMode:     mode,
		Username:     strings.TrimSpace(req.Username),
		Password:     newSec,
		APIToken:     newSec,
		InboundsJSON: inbJSON,
		ShowQR:       db.BoolVal(req.ShowQR, existing.ShowQR),
		ShowDetails:  db.BoolVal(req.ShowDetails, existing.ShowDetails),
		ShowLink:     db.BoolVal(req.ShowLink, existing.ShowLink),
		ShowFlags:    db.BoolVal(req.ShowFlags, existing.ShowFlags),
		Enabled:      en,
	}
	if err := s.store.UpdateServer(upd); err != nil {
		fail(w, http.StatusBadRequest, "failed to update server: "+err.Error())
		return
	}
	checkSec := newSec
	if checkSec == "" {
		checkSec = existing.Password
		if checkSec == "" {
			checkSec = existing.APIToken
		}
	}
	inbs, perr := s.listInboundsWithFallback(botID, cleanURL, upd.AuthMode, upd.Username, checkSec, checkSec)
	if perr != nil {
		_ = s.store.UpdateServerStatus(id, "offline", perr.Error())
		writeJSON(w, 200, map[string]any{
			"ok":         true,
			"status":     "offline",
			"last_error": perr.Error(),
			"message":    "تغییرات ذخیره شد ولی اتصال برقرار نشد: " + perr.Error(),
		})
		return
	}
	_ = s.store.UpdateServerStatus(id, "online", "")
	writeJSON(w, 200, map[string]any{
		"ok":             true,
		"status":         "online",
		"last_error":     "",
		"inbounds_count": len(inbs),
		"message":        "تغییرات سرور ذخیره شد و اتصال با موفقیت برقرار شد!",
	})
}

func (s *Server) handleTestServer(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	srv, err := s.store.GetServer(id, true)
	if err != nil || srv.BotID != botID {
		fail(w, 404, "server not found")
		return
	}
	inbs, err := s.listInboundsWithFallback(botID, srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken)
	if err != nil {
		_ = s.store.UpdateServerStatus(id, "offline", err.Error())
		fail(w, http.StatusBadGateway, err.Error())
		return
	}
	_ = s.store.UpdateServerStatus(id, "online", "")
	writeJSON(w, 200, map[string]any{"ok": true, "inbounds_count": len(inbs), "inbounds": inbs})
}

func (s *Server) handleDeleteServer(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	srv, err := s.store.GetServer(id, false)
	if err != nil || srv.BotID != s.resolveBotID(r) {
		fail(w, 404, "server not found")
		return
	}
	if err := s.store.DeleteServer(id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}
