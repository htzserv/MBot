package xui

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/htzserv/MBot/internal/netutil"
)

const xuiUserAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/128.0.0.0 Safari/537.36"

type cachedSession struct {
	jar       http.CookieJar
	loggedAt  time.Time
	bearerOK  bool
	checkedAt time.Time
}

var (
	sessMu    sync.Mutex
	sessCache = map[string]*cachedSession{}
)

// ClearSessionCache removes cached cookies/mode for a panel URL (e.g. after editing credentials).
func ClearSessionCache(panelURL string) {
	base := strings.TrimRight(strings.TrimSpace(panelURL), "/")
	sessMu.Lock()
	for k := range sessCache {
		if strings.HasPrefix(k, base+"|") {
			delete(sessCache, k)
		}
	}
	sessMu.Unlock()
}

type Client struct {
	BaseURL  string
	AuthMode string // "auto" | "token" | "password"
	Username string
	Password string
	APIToken string
	HTTP     *http.Client
	cacheKey string
}

func NewClient(panelURL, username, password, apiToken, socksProxy string) *Client {
	return NewClientWithMode(panelURL, "auto", username, password, apiToken, socksProxy)
}

func NewClientWithMode(panelURL, authMode, username, password, apiToken, socksProxy string) *Client {
	base := strings.TrimRight(strings.TrimSpace(panelURL), "/")
	mode := strings.ToLower(strings.TrimSpace(authMode))
	if mode != "token" && mode != "password" {
		mode = "auto"
	}
	user := strings.TrimSpace(username)
	pass := strings.TrimSpace(password)
	tok := strings.TrimSpace(apiToken)
	key := base + "|" + mode + "|" + user + "|" + socksProxy

	sessMu.Lock()
	cs, ok := sessCache[key]
	if !ok || cs.jar == nil {
		jar, _ := cookiejar.New(nil)
		cs = &cachedSession{jar: jar}
		sessCache[key] = cs
	}
	jar := cs.jar
	sessMu.Unlock()

	hc := netutil.MakeHTTPClient(30*time.Second, socksProxy, true)
	hc.Jar = jar
	return &Client{
		BaseURL:  base,
		AuthMode: mode,
		Username: user,
		Password: pass,
		APIToken: tok,
		HTTP:     hc,
		cacheKey: key,
	}
}

func (c *Client) originHeader() string {
	pu, err := url.Parse(c.BaseURL)
	if err != nil || pu.Scheme == "" || pu.Host == "" {
		return ""
	}
	return pu.Scheme + "://" + pu.Host
}

func (c *Client) effectiveBaseURL() string {
	b := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	if strings.HasSuffix(strings.ToLower(b), "/panel") {
		return strings.TrimSuffix(b, "/panel")
	}
	return b
}

func (c *Client) candidateBases() []string {
	b1 := strings.TrimRight(strings.TrimSpace(c.BaseURL), "/")
	b2 := c.effectiveBaseURL()
	if b2 != "" && b2 != b1 {
		return []string{b1, b2}
	}
	return []string{b1}
}

func (c *Client) doPanelJSONPost(apiPath string, jsonBody []byte, useBearer bool) ([]byte, int, error) {
	var lastBody []byte
	var lastCode int
	var lastErr error
	for _, base := range c.candidateBases() {
		req, err := http.NewRequest("POST", base+apiPath, bytes.NewReader(jsonBody))
		if err != nil {
			lastErr = err
			continue
		}
		c.applyHeaders(req, useBearer)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		lastBody = body
		lastCode = resp.StatusCode
		lastErr = rerr
		if resp.StatusCode != 404 {
			return body, resp.StatusCode, rerr
		}
	}
	return lastBody, lastCode, lastErr
}

func (c *Client) applyHeaders(req *http.Request, useBearer bool) {
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", xuiUserAgent)
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if orig := c.originHeader(); orig != "" {
		req.Header.Set("Origin", orig)
		req.Header.Set("Referer", c.BaseURL+"/")
	}
	if useBearer && c.APIToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIToken)
	}
}

func (c *Client) isBearerMode() bool {
	if c.AuthMode == "token" {
		return true
	}
	if c.AuthMode == "password" {
		return false
	}
	sessMu.Lock()
	cs := sessCache[c.cacheKey]
	ok := cs != nil && cs.bearerOK && time.Since(cs.checkedAt) < 2*time.Hour
	sessMu.Unlock()
	return ok
}

func (c *Client) markBearerOK(ok bool) {
	sessMu.Lock()
	if cs := sessCache[c.cacheKey]; cs != nil {
		cs.bearerOK = ok
		cs.checkedAt = time.Now()
	}
	sessMu.Unlock()
}

func (c *Client) hasFreshSession() bool {
	sessMu.Lock()
	cs := sessCache[c.cacheKey]
	fresh := cs != nil && !cs.loggedAt.IsZero() && time.Since(cs.loggedAt) < 40*time.Minute
	sessMu.Unlock()
	return fresh
}

func (c *Client) markSessionLoggedIn() {
	sessMu.Lock()
	if cs := sessCache[c.cacheKey]; cs != nil {
		cs.loggedAt = time.Now()
	}
	sessMu.Unlock()
}

func (c *Client) resetSession() {
	sessMu.Lock()
	if cs := sessCache[c.cacheKey]; cs != nil {
		jar, _ := cookiejar.New(nil)
		cs.jar = jar
		cs.loggedAt = time.Time{}
		c.HTTP.Jar = jar
	}
	sessMu.Unlock()
}

func bodySnippet(b []byte) string {
	s := strings.TrimSpace(string(b))
	s = strings.ReplaceAll(s, "\n", " ")
	s = strings.ReplaceAll(s, "\r", " ")
	if len(s) > 140 {
		s = s[:140] + "..."
	}
	return s
}

// Login authenticates against 3x-ui /login using username & password and caches the session cookie.
func (c *Client) Login(force bool) error {
	if c.AuthMode == "token" {
		if c.APIToken == "" {
			return errors.New("API token is empty")
		}
		return nil
	}
	if !force && c.hasFreshSession() {
		return nil
	}
	if c.Username == "" || c.Password == "" {
		return errors.New("username and password are required for session login")
	}
	if force {
		c.resetSession()
	}
	form := url.Values{}
	form.Set("username", c.Username)
	form.Set("password", c.Password)
	req, err := http.NewRequest("POST", c.BaseURL+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	c.applyHeaders(req, false) // NEVER send Bearer token to /login!
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("3x-ui login request failed: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		snip := bodySnippet(body)
		if snip != "" {
			return fmt.Errorf("3x-ui /login HTTP %d (%s)", resp.StatusCode, snip)
		}
		return fmt.Errorf("3x-ui /login HTTP %d at %s/login", resp.StatusCode, c.BaseURL)
	}
	var out struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return fmt.Errorf("3x-ui /login returned non-JSON (HTTP %d): %s", resp.StatusCode, bodySnippet(body))
	}
	if !out.Success {
		if out.Msg == "" {
			out.Msg = "invalid 3x-ui username or password"
		}
		return errors.New(out.Msg)
	}
	c.markSessionLoggedIn()
	return nil
}

// ListInbounds fetches live inbounds from 3x-ui (/panel/api/inbounds/list).
// Supports both Bearer Token API (no /login) and standard 3x-ui Cookie Session API.
func (c *Client) ListInbounds() ([]InboundInfo, error) {
	tryFetch := func(useBearer bool) ([]InboundInfo, int, error) {
		req, err := http.NewRequest("GET", c.BaseURL+"/panel/api/inbounds/list", nil)
		if err != nil {
			return nil, 0, err
		}
		c.applyHeaders(req, useBearer)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
		if rerr != nil && len(body) == 0 {
			return nil, resp.StatusCode, fmt.Errorf("read error: %w", rerr)
		}
		if resp.StatusCode != 200 {
			snip := bodySnippet(body)
			if snip != "" {
				return nil, resp.StatusCode, fmt.Errorf("HTTP %d (%s)", resp.StatusCode, snip)
			}
			return nil, resp.StatusCode, fmt.Errorf("HTTP %d at /panel/api/inbounds/list", resp.StatusCode)
		}
		// Strip optional UTF-8 BOM
		body = bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
		var out struct {
			Success bool             `json:"success"`
			Msg     string           `json:"msg"`
			Obj     []map[string]any `json:"obj"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, resp.StatusCode, fmt.Errorf("JSON parse error (%v, len=%dB): %s", err, len(body), bodySnippet(body))
		}
		if !out.Success {
			if out.Msg == "" {
				out.Msg = "panel returned success=false"
			}
			return nil, resp.StatusCode, errors.New(out.Msg)
		}
		toInt := func(v any) int {
			switch t := v.(type) {
			case float64:
				return int(t)
			case string:
				n, _ := strconv.Atoi(strings.TrimSpace(t))
				return n
			default:
				return 0
			}
		}
		toBool := func(v any, def bool) bool {
			switch t := v.(type) {
			case bool:
				return t
			case float64:
				return t != 0
			case string:
				l := strings.ToLower(strings.TrimSpace(t))
				return l == "true" || l == "1"
			default:
				return def
			}
		}
		toStr := func(v any) string {
			if s, ok := v.(string); ok {
				return strings.TrimSpace(s)
			}
			return ""
		}
		res := make([]InboundInfo, 0, len(out.Obj))
		for _, it := range out.Obj {
			id := toInt(it["id"])
			if id <= 0 {
				continue
			}
			tag := toStr(it["tag"])
			remark := toStr(it["remark"])
			proto := strings.ToLower(toStr(it["protocol"]))
			port := toInt(it["port"])
			en := toBool(it["enable"], true)
			lbl := remark
			if lbl == "" {
				lbl = tag
			}
			if lbl == "" {
				lbl = fmt.Sprintf("Inbound #%d", id)
			}
			res = append(res, InboundInfo{
				ID:       id,
				Tag:      tag,
				Remark:   lbl,
				Protocol: proto,
				Port:     port,
				Enable:   en,
				Selected: en,
			})
		}
		return res, 200, nil
	}

	// Mode 1: Pure Bearer Token (Bearer Token API — NEVER calls /login!)
	if c.AuthMode == "token" {
		if c.APIToken == "" {
			return nil, errors.New("API Token is empty")
		}
		inbs, _, err := tryFetch(true)
		if err != nil {
			return nil, fmt.Errorf("Bearer API failed: %w", err)
		}
		c.markBearerOK(true)
		return inbs, nil
	}

	// Mode 2: Pure Password Session (NEVER sends Bearer token!)
	if c.AuthMode == "password" {
		if c.hasFreshSession() {
			if inbs, _, err := tryFetch(false); err == nil {
				return inbs, nil
			}
		}
		if err := c.Login(true); err != nil {
			return nil, err
		}
		inbs, _, err := tryFetch(false)
		return inbs, err
	}

	// Mode 3: Auto — try Bearer first (Bearer Token), then cached session, then /login.
	// If all fail, report BOTH errors transparently so the root cause is never hidden!
	var bearerErr error
	if c.APIToken != "" {
		if inbs, _, err := tryFetch(true); err == nil {
			c.markBearerOK(true)
			return inbs, nil
		} else {
			bearerErr = err
			c.markBearerOK(false)
		}
	}
	if c.hasFreshSession() {
		if inbs, _, err := tryFetch(false); err == nil {
			return inbs, nil
		}
	}
	if c.Username != "" && c.Password != "" {
		if lerr := c.Login(true); lerr != nil {
			if bearerErr != nil {
				return nil, fmt.Errorf("Bearer API: %v | Session Login: %v", bearerErr, lerr)
			}
			return nil, lerr
		}
		inbs, _, err := tryFetch(false)
		return inbs, err
	}
	if bearerErr != nil {
		return nil, fmt.Errorf("Bearer API: %v", bearerErr)
	}
	return nil, errors.New("neither API Token nor Username/Password provided")
}

func GenerateUUID() string {
	b := make([]byte, 16)
	_, _ = io.ReadFull(rand.Reader, b)
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

func GenerateSubID() string {
	b := make([]byte, 8)
	_, _ = io.ReadFull(rand.Reader, b)
	return hex.EncodeToString(b)
}

type CreatedClient struct {
	Email     string
	UUID      string
	SubID     string
	ExpiresAt int64
}

type ClientTraffic struct {
	Email      string `json:"email"`
	Enable     bool   `json:"enable"`
	Up         int64  `json:"up"`
	Down       int64  `json:"down"`
	Total      int64  `json:"total"`
	ExpiryTime int64  `json:"expiryTime"` // ms
}

func (c *Client) ensureAuth() (bool, error) {
	if c.AuthMode == "token" || c.isBearerMode() {
		return true, nil
	}
	if c.AuthMode == "auto" && c.APIToken != "" {
		// Quick check if Bearer works on /inbounds/list
		if _, err := c.ListInbounds(); err == nil && c.isBearerMode() {
			return true, nil
		}
	}
	if err := c.Login(false); err != nil {
		return false, err
	}
	return false, nil
}

// AddClientToInbounds adds a client across one or more 3x-ui inbounds using the same subId.
func (c *Client) AddClientToInbounds(inboundIDs []int, email string, trafficGB, durationDays, ipLimit int, note string) (*CreatedClient, error) {
	var totalBytes int64
	if trafficGB > 0 {
		totalBytes = int64(trafficGB) * 1024 * 1024 * 1024
	}
	var dur time.Duration
	if durationDays > 0 {
		dur = time.Duration(durationDays) * 24 * time.Hour
	}
	return c.AddClientToInboundsCustom(inboundIDs, email, totalBytes, dur, ipLimit, note)
}

// AddClientToInboundsCustom supports BOTH Bearer Token API (/panel/api/clients/add) and classic 3x-ui (/panel/api/inbounds/addClient).
func (c *Client) AddClientToInboundsCustom(inboundIDs []int, email string, totalBytes int64, duration time.Duration, ipLimit int, note string) (*CreatedClient, error) {
	if len(inboundIDs) == 0 {
		return nil, errors.New("no 3x-ui inbound IDs selected")
	}
	useBearer, err := c.ensureAuth()
	if err != nil {
		return nil, err
	}
	uuid := GenerateUUID()
	subID := GenerateSubID()
	var expUnix, expMs int64
	if duration > 0 {
		expUnix = time.Now().Add(duration).Unix()
		expMs = expUnix * 1000
	}

	// 1. If Bearer Token mode (Bearer Token API), try unified /panel/api/clients/add first!
	if useBearer {
		cl := map[string]any{
			"email":      email,
			"totalGB":    totalBytes,
			"expiryTime": expMs,
			"tgId":       0,
			"comment":    note,
			"enable":     true,
			"subId":      subID,
		}
		if ipLimit > 0 {
			cl["limitIp"] = ipLimit
		}
		payload, _ := json.Marshal(map[string]any{
			"inboundIds": inboundIDs,
			"client":     cl,
		})
		if req, rerr := http.NewRequest("POST", c.BaseURL+"/panel/api/clients/add", bytes.NewReader(payload)); rerr == nil {
			c.applyHeaders(req, true)
			if resp, derr := c.HTTP.Do(req); derr == nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				resp.Body.Close()
				var out struct {
					Success bool   `json:"success"`
					Msg     string `json:"msg"`
				}
				if resp.StatusCode == 200 && json.Unmarshal(body, &out) == nil && out.Success {
					return &CreatedClient{Email: email, UUID: uuid, SubID: subID, ExpiresAt: expUnix}, nil
				}
			}
		}
	}

	// 2. Classic 3X-UI per-inbound /panel/api/inbounds/addClient
	added := 0
	var lastErr error
	for idx, inbID := range inboundIDs {
		clEmail := email
		if idx > 0 {
			clEmail = fmt.Sprintf("%s_%d", email, inbID)
		}
		clientObj := map[string]any{
			"id":         uuid,
			"password":   uuid,
			"email":      clEmail,
			"limitIp":    ipLimit,
			"totalGB":    totalBytes,
			"expiryTime": expMs,
			"enable":     true,
			"tgId":       "",
			"subId":      subID,
			"comment":    note,
		}
		settingsBytes, _ := json.Marshal(map[string]any{"clients": []any{clientObj}})
		payload, _ := json.Marshal(map[string]any{
			"id":       inbID,
			"settings": string(settingsBytes),
		})
		body, statusCode, err := c.doPanelJSONPost("/panel/api/inbounds/addClient", payload, useBearer)
		if err != nil {
			lastErr = err
			continue
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if uerr := json.Unmarshal(body, &out); uerr != nil || !out.Success {
			msg := out.Msg
			if msg == "" {
				msg = fmt.Sprintf("HTTP %d (%s)", statusCode, bodySnippet(body))
			}
			lastErr = fmt.Errorf("inbound #%d: %s", inbID, msg)
			continue
		}
		added++
	}
	if added == 0 {
		if lastErr == nil {
			lastErr = errors.New("failed to add client to 3x-ui")
		}
		return nil, lastErr
	}
	return &CreatedClient{Email: email, UUID: uuid, SubID: subID, ExpiresAt: expUnix}, nil
}

// GetClientTraffic queries live traffic stats (supports both Bearer /panel/api/clients/traffic/{email} and classic /panel/api/inbounds/getClientTraffics/{email}).
func (c *Client) GetClientTraffic(email string) (*ClientTraffic, error) {
	if strings.TrimSpace(email) == "" {
		return nil, errors.New("client email is empty")
	}
	useBearer, err := c.ensureAuth()
	if err != nil {
		return nil, err
	}
	endpoints := []string{
		c.BaseURL + "/panel/api/inbounds/getClientTraffics/" + url.PathEscape(email),
		c.BaseURL + "/panel/api/clients/traffic/" + url.PathEscape(email),
	}
	if useBearer {
		endpoints[0], endpoints[1] = endpoints[1], endpoints[0]
	}
	for _, u := range endpoints {
		req, err := http.NewRequest("GET", u, nil)
		if err != nil {
			continue
		}
		c.applyHeaders(req, useBearer)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		var out struct {
			Success bool           `json:"success"`
			Obj     *ClientTraffic `json:"obj"`
		}
		if resp.StatusCode == 200 && json.Unmarshal(body, &out) == nil && out.Success && out.Obj != nil {
			return out.Obj, nil
		}
	}
	return nil, errors.New("client traffic not found")
}

// RenewClient resets usage & extends quota/expiry (supports both Bearer Token API and classic 3x-ui API).
func (c *Client) RenewClient(inboundIDs []int, uuid, email, subID string, trafficGB, durationDays, ipLimit int, note string) (int64, error) {
	if len(inboundIDs) == 0 || (uuid == "" && email == "") {
		return 0, errors.New("missing inbound IDs or client identifier")
	}
	useBearer, err := c.ensureAuth()
	if err != nil {
		return 0, err
	}
	var totalBytes int64
	if trafficGB > 0 {
		totalBytes = int64(trafficGB) * 1024 * 1024 * 1024
	}
	var expUnix, expMs int64
	if durationDays > 0 {
		expUnix = time.Now().Add(time.Duration(durationDays) * 24 * time.Hour).Unix()
		expMs = expUnix * 1000
	}

	// 1. Bearer Token API (/panel/api/clients/resetTraffic + /panel/api/clients/update)
	if useBearer && email != "" {
		if rreq, err := http.NewRequest("POST", c.BaseURL+"/panel/api/clients/resetTraffic/"+url.PathEscape(email), bytes.NewReader([]byte("{}"))); err == nil {
			c.applyHeaders(rreq, true)
			if rresp, rerr := c.HTTP.Do(rreq); rerr == nil {
				rresp.Body.Close()
			}
		}
		updPayload, _ := json.Marshal(map[string]any{
			"email":      email,
			"totalGB":    totalBytes,
			"expiryTime": expMs,
			"enable":     true,
			"limitIp":    ipLimit,
			"comment":    note,
		})
		if ureq, err := http.NewRequest("POST", c.BaseURL+"/panel/api/clients/update/"+url.PathEscape(email), bytes.NewReader(updPayload)); err == nil {
			c.applyHeaders(ureq, true)
			if uresp, uerr := c.HTTP.Do(ureq); uerr == nil {
				body, _ := io.ReadAll(io.LimitReader(uresp.Body, 1<<20))
				uresp.Body.Close()
				var out struct {
					Success bool `json:"success"`
				}
				if uresp.StatusCode == 200 && json.Unmarshal(body, &out) == nil && out.Success {
					return expUnix, nil
				}
			}
		}
	}

	// 2. Classic 3x-ui per-inbound reset + updateClient
	updated := 0
	var lastErr error
	for idx, inbID := range inboundIDs {
		clEmail := email
		if idx > 0 {
			clEmail = fmt.Sprintf("%s_%d", email, inbID)
		}
		resetURL := fmt.Sprintf("%s/panel/api/inbounds/%d/resetClientTraffic/%s", c.BaseURL, inbID, url.PathEscape(clEmail))
		if rreq, err := http.NewRequest("POST", resetURL, nil); err == nil {
			c.applyHeaders(rreq, useBearer)
			if rresp, rerr := c.HTTP.Do(rreq); rerr == nil {
				rresp.Body.Close()
			}
		}
		clientObj := map[string]any{
			"id":         uuid,
			"password":   uuid,
			"email":      clEmail,
			"limitIp":    ipLimit,
			"totalGB":    totalBytes,
			"expiryTime": expMs,
			"enable":     true,
			"tgId":       "",
			"subId":      subID,
			"comment":    note,
		}
		settingsBytes, _ := json.Marshal(map[string]any{"clients": []any{clientObj}})
		payload, _ := json.Marshal(map[string]any{
			"id":       inbID,
			"settings": string(settingsBytes),
		})
		updURL := fmt.Sprintf("%s/panel/api/inbounds/updateClient/%s", c.BaseURL, url.PathEscape(uuid))
		req, err := http.NewRequest("POST", updURL, bytes.NewReader(payload))
		if err != nil {
			lastErr = err
			continue
		}
		c.applyHeaders(req, useBearer)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if err := json.Unmarshal(body, &out); err != nil || !out.Success {
			lastErr = fmt.Errorf("inbound #%d renew failed: %s", inbID, out.Msg)
			continue
		}
		updated++
	}
	if updated == 0 {
		if lastErr == nil {
			lastErr = errors.New("renew failed on 3x-ui")
		}
		return 0, lastErr
	}
	return expUnix, nil
}

// FetchSubscriptionBody downloads a subscription link to analyze its protocols/ports.
func FetchSubscriptionBody(subURL, socksProxy string) string {
	hc := netutil.MakeHTTPClient(8*time.Second, socksProxy, true)
	req, err := http.NewRequest("GET", subURL, nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", "v2rayNG/1.8.5")
	resp, err := hc.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return ""
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	return string(b)
}

// ResetDaysFromPolicy converts policy name ("never"|"daily"|"weekly"|"monthly") into 3X-UI client reset days.
func ResetDaysFromPolicy(policy string) int {
	switch strings.ToLower(strings.TrimSpace(policy)) {
	case "daily":
		return 1
	case "weekly":
		return 7
	case "monthly":
		return 30
	default:
		return 0
	}
}

// AddClientToInboundsFull creates a client with explicit bytes, duration, IP limit, and periodic traffic reset days.
func (c *Client) AddClientToInboundsFull(inboundIDs []int, email string, totalBytes int64, duration time.Duration, ipLimit, resetDays int, note string) (*CreatedClient, error) {
	if len(inboundIDs) == 0 {
		return nil, errors.New("no 3x-ui inbound IDs selected")
	}
	useBearer, err := c.ensureAuth()
	if err != nil {
		return nil, err
	}
	uuid := GenerateUUID()
	subID := GenerateSubID()
	var expUnix, expMs int64
	if duration > 0 {
		expUnix = time.Now().Add(duration).Unix()
		expMs = expUnix * 1000
	}

	if useBearer {
		cl := map[string]any{
			"email":      email,
			"totalGB":    totalBytes,
			"expiryTime": expMs,
			"tgId":       0,
			"comment":    note,
			"enable":     true,
			"subId":      subID,
		}
		if ipLimit > 0 {
			cl["limitIp"] = ipLimit
		}
		if resetDays > 0 {
			cl["reset"] = resetDays
		}
		payload, _ := json.Marshal(map[string]any{
			"inboundIds": inboundIDs,
			"client":     cl,
		})
		if req, rerr := http.NewRequest("POST", c.BaseURL+"/panel/api/clients/add", bytes.NewReader(payload)); rerr == nil {
			c.applyHeaders(req, true)
			if resp, derr := c.HTTP.Do(req); derr == nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				resp.Body.Close()
				var out struct {
					Success bool   `json:"success"`
					Msg     string `json:"msg"`
				}
				if resp.StatusCode == 200 && json.Unmarshal(body, &out) == nil && out.Success {
					return &CreatedClient{Email: email, UUID: uuid, SubID: subID, ExpiresAt: expUnix}, nil
				}
			}
		}
	}

	added := 0
	var lastErr error
	for idx, inbID := range inboundIDs {
		clEmail := email
		if idx > 0 {
			clEmail = fmt.Sprintf("%s_%d", email, inbID)
		}
		clientObj := map[string]any{
			"id":         uuid,
			"password":   uuid,
			"email":      clEmail,
			"limitIp":    ipLimit,
			"totalGB":    totalBytes,
			"expiryTime": expMs,
			"enable":     true,
			"tgId":       "",
			"subId":      subID,
			"comment":    note,
			"reset":      resetDays,
		}
		settingsBytes, _ := json.Marshal(map[string]any{"clients": []any{clientObj}})
		payload, _ := json.Marshal(map[string]any{
			"id":       inbID,
			"settings": string(settingsBytes),
		})
		body, statusCode, err := c.doPanelJSONPost("/panel/api/inbounds/addClient", payload, useBearer)
		if err != nil {
			lastErr = err
			continue
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if uerr := json.Unmarshal(body, &out); uerr != nil || !out.Success {
			msg := out.Msg
			if msg == "" {
				msg = fmt.Sprintf("HTTP %d (%s)", statusCode, bodySnippet(body))
			}
			lastErr = fmt.Errorf("inbound #%d: %s", inbID, msg)
			continue
		}
		added++
	}
	if added == 0 {
		if lastErr == nil {
			lastErr = errors.New("failed to add client to 3x-ui")
		}
		return nil, lastErr
	}
	return &CreatedClient{Email: email, UUID: uuid, SubID: subID, ExpiresAt: expUnix}, nil
}

// ModifyClientParams updates totalBytes, expMs, subID, resetDays, and/or resets traffic on 3X-UI (both Bearer Token & standard).
func (c *Client) ModifyClientParams(inboundIDs []int, uuid, email, newSubID string, totalBytes, expMs int64, ipLimit, resetDays int, resetTraffic bool, note string) error {
	if len(inboundIDs) == 0 || (uuid == "" && email == "") {
		return errors.New("missing inbound IDs or client identifier")
	}
	useBearer, err := c.ensureAuth()
	if err != nil {
		return err
	}
	if useBearer && email != "" {
		if resetTraffic {
			if rreq, err := http.NewRequest("POST", c.BaseURL+"/panel/api/clients/resetTraffic/"+url.PathEscape(email), bytes.NewReader([]byte("{}"))); err == nil {
				c.applyHeaders(rreq, true)
				if rresp, rerr := c.HTTP.Do(rreq); rerr == nil {
					rresp.Body.Close()
				}
			}
		}
		upd := map[string]any{
			"email":   email,
			"enable":  true,
			"comment": note,
		}
		if totalBytes >= 0 {
			upd["totalGB"] = totalBytes
		}
		if expMs >= 0 {
			upd["expiryTime"] = expMs
		}
		if newSubID != "" {
			upd["subId"] = newSubID
		}
		if ipLimit > 0 {
			upd["limitIp"] = ipLimit
		}
		if resetDays >= 0 {
			upd["reset"] = resetDays
		}
		updPayload, _ := json.Marshal(upd)
		if ureq, err := http.NewRequest("POST", c.BaseURL+"/panel/api/clients/update/"+url.PathEscape(email), bytes.NewReader(updPayload)); err == nil {
			c.applyHeaders(ureq, true)
			if uresp, uerr := c.HTTP.Do(ureq); uerr == nil {
				body, _ := io.ReadAll(io.LimitReader(uresp.Body, 1<<20))
				uresp.Body.Close()
				var out struct {
					Success bool `json:"success"`
				}
				if uresp.StatusCode == 200 && json.Unmarshal(body, &out) == nil && out.Success {
					return nil
				}
			}
		}
	}

	updated := 0
	var lastErr error
	for idx, inbID := range inboundIDs {
		clEmail := email
		if idx > 0 {
			clEmail = fmt.Sprintf("%s_%d", email, inbID)
		}
		if resetTraffic {
			resetURL := fmt.Sprintf("%s/panel/api/inbounds/%d/resetClientTraffic/%s", c.BaseURL, inbID, url.PathEscape(clEmail))
			if rreq, err := http.NewRequest("POST", resetURL, nil); err == nil {
				c.applyHeaders(rreq, useBearer)
				if rresp, rerr := c.HTTP.Do(rreq); rerr == nil {
					rresp.Body.Close()
				}
			}
		}
		if totalBytes < 0 && expMs < 0 && newSubID == "" {
			updated++
			continue
		}
		clientObj := map[string]any{
			"id":      uuid,
			"password": uuid,
			"email":   clEmail,
			"limitIp": ipLimit,
			"enable":  true,
			"tgId":    "",
			"subId":   newSubID,
			"comment": note,
		}
		if totalBytes >= 0 {
			clientObj["totalGB"] = totalBytes
		}
		if expMs >= 0 {
			clientObj["expiryTime"] = expMs
		}
		if resetDays >= 0 {
			clientObj["reset"] = resetDays
		}
		settingsBytes, _ := json.Marshal(map[string]any{"clients": []any{clientObj}})
		payload, _ := json.Marshal(map[string]any{"id": inbID, "settings": string(settingsBytes)})
		updURL := fmt.Sprintf("%s/panel/api/inbounds/updateClient/%s", c.BaseURL, url.PathEscape(uuid))
		req, err := http.NewRequest("POST", updURL, bytes.NewReader(payload))
		if err != nil {
			lastErr = err
			continue
		}
		c.applyHeaders(req, useBearer)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if err := json.Unmarshal(body, &out); err != nil || !out.Success {
			lastErr = fmt.Errorf("inbound #%d modify failed: %s", inbID, out.Msg)
			continue
		}
		updated++
	}
	if updated == 0 {
		if lastErr == nil {
			lastErr = errors.New("modify failed on 3x-ui")
		}
		return lastErr
	}
	return nil
}

// FetchRawConfigLines downloads a subscription URL and returns individual vless/vmess/trojan/ss/hy2 lines.
func FetchRawConfigLines(subURL, socksProxy string) []string {
	body := FetchSubscriptionBody(subURL, socksProxy)
	if body == "" && socksProxy != "" {
		body = FetchSubscriptionBody(subURL, "")
	}
	raw := strings.TrimSpace(body)
	if raw == "" {
		return nil
	}
	if !strings.Contains(raw, "://") {
		if dec, ok := decodeBase64Flexible(raw); ok {
			raw = dec
		}
	}
	var out []string
	for _, ln := range strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == '\r' }) {
		ln = strings.TrimSpace(ln)
		if ParseVPNURI(ln) != nil {
			out = append(out, ln)
		}
	}
	return out
}

// DeleteClient removes a client from 3X-UI (supports both Bearer Token API and standard 3X-UI).
func (c *Client) DeleteClient(inboundIDs []int, uuid, email string) error {
	useBearer, err := c.ensureAuth()
	if err != nil {
		return err
	}
	if useBearer && strings.TrimSpace(email) != "" {
		req, err := http.NewRequest("POST", c.BaseURL+"/panel/api/clients/del/"+url.PathEscape(email), bytes.NewReader([]byte("{}")))
		if err == nil {
			c.applyHeaders(req, true)
			if resp, derr := c.HTTP.Do(req); derr == nil {
				body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
				resp.Body.Close()
				var out struct {
					Success bool `json:"success"`
				}
				if resp.StatusCode == 200 && json.Unmarshal(body, &out) == nil && out.Success {
					return nil
				}
			}
		}
	}
	if uuid == "" || len(inboundIDs) == 0 {
		return nil
	}
	deleted := 0
	var lastErr error
	for _, inbID := range inboundIDs {
		delURL := fmt.Sprintf("%s/panel/api/inbounds/%d/delClient/%s", c.BaseURL, inbID, url.PathEscape(uuid))
		req, err := http.NewRequest("POST", delURL, nil)
		if err != nil {
			lastErr = err
			continue
		}
		c.applyHeaders(req, useBearer)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			lastErr = err
			continue
		}
		resp.Body.Close()
		if resp.StatusCode == 200 {
			deleted++
		}
	}
	if deleted == 0 && lastErr != nil {
		return lastErr
	}
	return nil
}
