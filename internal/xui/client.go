package xui

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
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
	loginMu   sync.Mutex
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
	BaseURL    string
	AuthMode   string // "auto" | "token" | "password"
	Username   string
	Password   string
	APIToken   string
	HTTP       *http.Client
	socksProxy string
	cacheKey   string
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
	// Never keep credentials in the cache key in clear text. Include a digest so
	// changing a password/token cannot accidentally reuse an old cookie jar.
	secretDigest := sha256.Sum256([]byte(pass + "\x00" + tok))
	key := base + "|" + mode + "|" + user + "|" + hex.EncodeToString(secretDigest[:]) + "|" + socksProxy

	sessMu.Lock()
	if len(sessCache) > 256 {
		for k, v := range sessCache {
			if time.Since(v.loggedAt) > 2*time.Hour && time.Since(v.checkedAt) > 2*time.Hour {
				delete(sessCache, k)
			}
		}
	}
	cs, ok := sessCache[key]
	if !ok || cs.jar == nil {
		jar, _ := cookiejar.New(nil)
		cs = &cachedSession{jar: jar}
		sessCache[key] = cs
	}
	jar := cs.jar
	sessMu.Unlock()

	hc := netutil.MakeHTTPClient(90*time.Second, socksProxy, true)
	hc.Jar = jar
	return &Client{
		BaseURL:    base,
		AuthMode:   mode,
		Username:   user,
		Password:   pass,
		APIToken:   tok,
		HTTP:       hc,
		socksProxy: socksProxy,
		cacheKey:   key,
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
	if len(b) >= 6 && strings.EqualFold(b[len(b)-6:], "/panel") {
		return b[:len(b)-6]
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
	return c.doPanelJSONPostWithClient(c.HTTP, apiPath, jsonBody, useBearer)
}

func isTimeoutErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	s := strings.ToLower(err.Error())
	return strings.Contains(s, "deadline exceeded") || strings.Contains(s, "timeout")
}

// fetchCSRFToken warms the session cookie jar via GET / and extracts any CSRF token from cookies or HTML.
func (c *Client) fetchCSRFToken() string {
	req, err := http.NewRequest("GET", c.BaseURL+"/", nil)
	if err != nil {
		return ""
	}
	req.Header.Set("User-Agent", xuiUserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return ""
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	resp.Body.Close()
	if tok := strings.TrimSpace(resp.Header.Get("X-CSRF-Token")); tok != "" {
		return tok
	}
	if pu, perr := url.Parse(c.BaseURL + "/"); perr == nil && c.HTTP.Jar != nil {
		for _, ck := range c.HTTP.Jar.Cookies(pu) {
			ln := strings.ToLower(ck.Name)
			if (strings.Contains(ln, "csrf") || strings.Contains(ln, "xsrf")) && strings.TrimSpace(ck.Value) != "" {
				return strings.TrimSpace(ck.Value)
			}
		}
	}
	html := string(body)
	for _, marker := range []string{`name="csrf-token" content="`, `name="csrf_token" content="`, `name="_csrf" value="`, `name="csrf_token" value="`} {
		if idx := strings.Index(html, marker); idx >= 0 {
			rest := html[idx+len(marker):]
			if end := strings.IndexByte(rest, '"'); end > 0 && end < 256 {
				return strings.TrimSpace(rest[:end])
			}
		}
	}
	return ""
}

// verifyClientOnMaster queries the master panel directly (fast read, never waits for nodes)
// to confirm if a client exists after a slow node-sync write timeout.
func (c *Client) verifyClientOnMaster(email string) *LiveClientRecord {
	email = strings.TrimSpace(email)
	if email == "" {
		return nil
	}
	if rec, err := c.FindClientLive(email); err == nil && rec != nil {
		return rec
	}
	time.Sleep(1200 * time.Millisecond)
	if rec, err := c.FindClientLive(email); err == nil && rec != nil {
		return rec
	}
	return nil
}

// getClientRawBearer performs a fast, cookie-less GET /panel/api/clients/get/{email} directly on the Master panel.
// Returns (clientMap, inboundIDs, exists, reqOK). reqOK is true only when Master returned valid HTTP 200 JSON.
func (c *Client) getClientRawBearer(email string) (map[string]any, []int, bool, bool) {
	email = strings.TrimSpace(email)
	if email == "" || strings.TrimSpace(c.APIToken) == "" {
		return nil, nil, false, false
	}
	fastHC := netutil.MakeHTTPClient(6*time.Second, c.socksProxy, true)
	for _, base := range c.candidateBases() {
		req, err := http.NewRequest("GET", base+"/panel/api/clients/get/"+url.PathEscape(email), nil)
		if err != nil {
			continue
		}
		c.applyHeaders(req, true)
		resp, err := fastHC.Do(req)
		if err != nil {
			continue
		}
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if resp.StatusCode == 404 {
			continue
		}
		if resp.StatusCode != 200 {
			return nil, nil, false, false
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
			Obj     struct {
				Client     map[string]any `json:"client"`
				InboundIDs []int          `json:"inboundIds"`
			} `json:"obj"`
		}
		if json.Unmarshal(body, &out) != nil {
			return nil, nil, false, false
		}
		if out.Success && len(out.Obj.Client) > 0 {
			return out.Obj.Client, out.Obj.InboundIDs, true, true
		}
		return nil, nil, false, true
	}
	return nil, nil, false, false
}

// doPanelJSONPostWithClient posts JSON using an explicit http.Client (used for background node-sync completion).
func (c *Client) doPanelJSONPostWithClient(hc *http.Client, apiPath string, jsonBody []byte, useBearer bool) ([]byte, int, error) {
	var lastBody []byte
	var lastCode int
	var lastErr error
	var firstConnErr error
	for _, base := range c.candidateBases() {
		req, err := http.NewRequest("POST", base+apiPath, bytes.NewReader(jsonBody))
		if err != nil {
			if firstConnErr == nil {
				firstConnErr = err
			}
			lastErr = err
			continue
		}
		c.applyHeaders(req, useBearer)
		resp, err := hc.Do(req)
		if err != nil {
			if firstConnErr == nil {
				firstConnErr = err
			}
			lastErr = err
			continue
		}
		body, rerr := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
		resp.Body.Close()
		if resp.StatusCode != 404 {
			return body, resp.StatusCode, rerr
		}
		lastBody = body
		lastCode = resp.StatusCode
		if rerr != nil {
			lastErr = rerr
		}
	}
	if lastCode == 404 && firstConnErr != nil {
		return lastBody, lastCode, firstConnErr
	}
	return lastBody, lastCode, lastErr
}

// doBearerWriteAsync executes a Bearer write POST in a background goroutine (keeping the connection open up to 120s
// so the Master server finishes syncing all remote nodes in the background) while simultaneously polling the Master
// panel every 1s. As soon as EITHER the POST responds OR checkMaster confirms the change is committed on Master,
// this returns immediately (typically 1.5-3s instead of waiting 30-90s for slow remote nodes!).
func (c *Client) doBearerWriteAsync(apiPath string, jsonBody []byte, email string, checkMaster func(cl map[string]any, exists bool) bool) (body []byte, status int, masterCL map[string]any, masterConfirmed bool, err error) {
	type postRes struct {
		body   []byte
		status int
		err    error
	}
	resCh := make(chan postRes, 1)
	bgHC := netutil.MakeHTTPClient(120*time.Second, c.socksProxy, true)
	go func() {
		b, st, e := c.doPanelJSONPostWithClient(bgHC, apiPath, jsonBody, true)
		resCh <- postRes{body: b, status: st, err: e}
	}()

	if checkMaster == nil || strings.TrimSpace(email) == "" {
		r := <-resCh
		return r.body, r.status, nil, false, r.err
	}

	// First give fast Master responses 1.2s to win directly without any extra poll.
	firstTimer := time.NewTimer(1200 * time.Millisecond)
	defer firstTimer.Stop()
	select {
	case r := <-resCh:
		return r.body, r.status, nil, false, r.err
	case <-firstTimer.C:
	}

	// Poll Master panel every 1s up to 25s while the background POST continues syncing remote nodes.
	ticker := time.NewTicker(1000 * time.Millisecond)
	defer ticker.Stop()
	maxPoll := time.NewTimer(25 * time.Second)
	defer maxPoll.Stop()

	checkNow := func() (map[string]any, bool) {
		cl, _, exists, ok := c.getClientRawBearer(email)
		if ok && checkMaster(cl, exists) {
			return cl, true
		}
		return nil, false
	}

	if cl, ok := checkNow(); ok {
		return nil, 200, cl, true, nil
	}
	for {
		select {
		case r := <-resCh:
			return r.body, r.status, nil, false, r.err
		case <-ticker.C:
			if cl, ok := checkNow(); ok {
				return nil, 200, cl, true, nil
			}
		case <-maxPoll.C:
			// Fall back to awaiting the background POST result (up to its 120s timeout)
			r := <-resCh
			if r.err != nil {
				if cl, ok := checkNow(); ok {
					return nil, 200, cl, true, nil
				}
			}
			return r.body, r.status, nil, false, r.err
		}
	}
}

// buildMirzaBearerUpdatePayload merges changes onto the existing client fields (matching Mirza XuiSingle::modify)
// so limitIp, limitHwid, flow, comment, tgId, group, reset, and subId are preserved cleanly.
func (c *Client) buildMirzaBearerUpdatePayload(email string, patchFields map[string]any) map[string]any {
	upd := map[string]any{}
	if cur, _, exists, ok := c.getClientRawBearer(email); ok && exists && cur != nil {
		for _, k := range []string{"limitIp", "limitHwid", "flow", "comment", "tgId", "group", "reset", "totalGB", "expiryTime", "subId"} {
			if v, has := cur[k]; has && v != nil {
				upd[k] = v
			}
		}
	}
	upd["email"] = email
	for k, v := range patchFields {
		upd[k] = v
	}
	return upd
}

func (c *Client) applyHeaders(req *http.Request, useBearer bool) {
	req.Header.Set("Accept", "application/json")
	if req.Header.Get("Content-Type") == "" {
		req.Header.Set("Content-Type", "application/json")
	}
	if useBearer && c.APIToken != "" {
		// Match Mirza clean Bearer API headers (no Origin/Referer/CSRF interference)
		req.Header.Set("Authorization", "Bearer "+c.APIToken)
		return
	}
	req.Header.Set("User-Agent", xuiUserAgent)
	if orig := c.originHeader(); orig != "" {
		req.Header.Set("Origin", orig)
		req.Header.Set("Referer", c.BaseURL+"/")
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
	sessMu.Lock()
	cs := sessCache[c.cacheKey]
	sessMu.Unlock()
	if cs != nil {
		cs.loginMu.Lock()
		defer cs.loginMu.Unlock()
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
	csrfTok := c.fetchCSRFToken()
	form := url.Values{}
	form.Set("username", c.Username)
	form.Set("password", c.Password)
	if csrfTok != "" {
		form.Set("_csrf", csrfTok)
	}
	req, err := http.NewRequest("POST", c.BaseURL+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("X-Requested-With", "XMLHttpRequest")
	if csrfTok != "" {
		req.Header.Set("X-CSRF-Token", csrfTok)
	}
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
		var body []byte
		var statusCode int
		var rerr error
		for _, base := range c.candidateBases() {
			req, err := http.NewRequest("GET", base+"/panel/api/inbounds/list", nil)
			if err != nil {
				rerr = err
				continue
			}
			c.applyHeaders(req, useBearer)
			resp, err := c.HTTP.Do(req)
			if err != nil {
				rerr = err
				continue
			}
			b, re := io.ReadAll(io.LimitReader(resp.Body, 64<<20))
			resp.Body.Close()
			body, statusCode, rerr = b, resp.StatusCode, re
			if resp.StatusCode != 404 {
				break
			}
		}
		if statusCode == 0 && rerr != nil {
			return nil, 0, rerr
		}
		if rerr != nil && len(body) == 0 {
			return nil, statusCode, fmt.Errorf("read error: %w", rerr)
		}
		if statusCode != 200 {
			snip := bodySnippet(body)
			if snip != "" {
				return nil, statusCode, fmt.Errorf("HTTP %d (%s)", statusCode, snip)
			}
			return nil, statusCode, fmt.Errorf("HTTP %d at /panel/api/inbounds/list", statusCode)
		}
		// Strip optional UTF-8 BOM
		body = bytes.TrimPrefix(body, []byte{0xef, 0xbb, 0xbf})
		var out struct {
			Success bool             `json:"success"`
			Msg     string           `json:"msg"`
			Obj     []map[string]any `json:"obj"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			return nil, statusCode, fmt.Errorf("JSON parse error (%v, len=%dB): %s", err, len(body), bodySnippet(body))
		}
		if !out.Success {
			if out.Msg == "" {
				out.Msg = "panel returned success=false"
			}
			return nil, statusCode, errors.New(out.Msg)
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
	if c.AuthMode == "token" {
		if strings.TrimSpace(c.APIToken) == "" {
			return false, errors.New("API token is empty")
		}
		return true, nil
	}
	if c.AuthMode == "password" {
		if err := c.Login(false); err != nil {
			return false, fmt.Errorf("3x-ui session authentication failed: %w", err)
		}
		return false, nil
	}
	// Auto mode: if Bearer is already verified or no username is configured, use Bearer.
	if c.isBearerMode() {
		return true, nil
	}
	if c.APIToken != "" && (c.Username == "" || c.Password == "") {
		return true, nil
	}
	if c.APIToken != "" {
		if _, err := c.ListInbounds(); err == nil && c.isBearerMode() {
			return true, nil
		}
	}
	if err := c.Login(false); err != nil {
		return false, fmt.Errorf("3x-ui session authentication failed: %w", err)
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
	return c.AddClientToInboundsFull(inboundIDs, email, totalBytes, duration, ipLimit, 0, note)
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
	paths := []string{
		"/panel/api/inbounds/getClientTraffics/" + url.PathEscape(email),
		"/panel/api/clients/traffic/" + url.PathEscape(email),
	}
	if useBearer {
		paths[0], paths[1] = paths[1], paths[0]
	}
	hc := c.HTTP
	if useBearer {
		hc = netutil.MakeHTTPClient(8*time.Second, c.socksProxy, true)
	}
	var endpoints []string
	for _, p := range paths {
		for _, base := range c.candidateBases() {
			endpoints = append(endpoints, base+p)
		}
	}
	for _, u := range endpoints {
		req, err := http.NewRequest("GET", u, nil)
		if err != nil {
			continue
		}
		c.applyHeaders(req, useBearer)
		resp, err := hc.Do(req)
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

	// 1. Bearer Token API (Instant Master-First Async + Mirza field preservation)
	if useBearer && email != "" {
		// Fire resetTraffic asynchronously in background so it never stalls renewal
		go func() {
			bgHC := netutil.MakeHTTPClient(60*time.Second, c.socksProxy, true)
			_, _, _ = c.doPanelJSONPostWithClient(bgHC, "/panel/api/clients/resetTraffic/"+url.PathEscape(email), nil, true)
		}()
		patchFields := map[string]any{
			"totalGB":    totalBytes,
			"expiryTime": expMs,
			"enable":     true,
		}
		if ipLimit > 0 {
			patchFields["limitIp"] = ipLimit
		}
		if strings.TrimSpace(note) != "" {
			patchFields["comment"] = note
		}
		updPayload, _ := json.Marshal(c.buildMirzaBearerUpdatePayload(email, patchFields))
		body, status, _, masterOK, postErr := c.doBearerWriteAsync(
			"/panel/api/clients/update/"+url.PathEscape(email),
			updPayload,
			email,
			func(cl map[string]any, exists bool) bool {
				if !exists || cl == nil {
					return false
				}
				return jsonInt64(cl["totalGB"]) == totalBytes && (expMs == 0 || jsonInt64(cl["expiryTime"]) == expMs)
			},
		)
		if masterOK {
			return expUnix, nil
		}
		if postErr != nil {
			return 0, fmt.Errorf("Bearer renew request failed (HTTP %d): %w", status, postErr)
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if status == 200 && json.Unmarshal(body, &out) == nil && out.Success {
			return expUnix, nil
		}
		if c.AuthMode == "token" || (status != 404 && status != 405) {
			msg := out.Msg
			if msg == "" {
				msg = bodySnippet(body)
			}
			return 0, fmt.Errorf("Bearer renew rejected (HTTP %d): %s", status, msg)
		}
		if err := c.Login(false); err != nil {
			return 0, fmt.Errorf("Bearer renew returned HTTP %d and session login failed: %w", status, err)
		}
		useBearer = false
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
		// Preserve existing VLESS Reality flow and extra fields if present on the inbound
		if existing := c.fetchExistingClientObj(inbID, uuid, clEmail, useBearer); existing != nil {
			for k, v := range existing {
				if _, set := clientObj[k]; !set {
					clientObj[k] = v
				}
			}
			if fl, ok := existing["flow"]; ok {
				clientObj["flow"] = fl
			}
			if subID == "" {
				if sid, ok := existing["subId"]; ok {
					clientObj["subId"] = sid
				}
			}
		}
		settingsBytes, _ := json.Marshal(map[string]any{"clients": []any{clientObj}})
		payload, _ := json.Marshal(map[string]any{
			"id":       inbID,
			"settings": string(settingsBytes),
		})
		updURL := fmt.Sprintf("%s/panel/api/inbounds/updateClient/%s", c.BaseURL, url.PathEscape(uuid))
		body, err := c.doClassicPanelPost(updURL, payload, useBearer)
		if err != nil {
			lastErr = err
			continue
		}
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

// fetchExistingClientObj loads an existing client object from a classic 3X-UI inbound
// so updates preserve VLESS Reality flow (e.g. xtls-rprx-vision), subId, tgId, totalGB, expiryTime, and comment.
func (c *Client) fetchExistingClientObj(inbID int, uuid, email string, useBearer bool) map[string]any {
	u := fmt.Sprintf("%s/panel/api/inbounds/get/%d", c.BaseURL, inbID)
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil
	}
	c.applyHeaders(req, useBearer)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil
	}
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil
	}
	var env struct {
		Success bool `json:"success"`
		Obj     struct {
			Settings string `json:"settings"`
		} `json:"obj"`
	}
	if json.Unmarshal(body, &env) != nil || !env.Success || env.Obj.Settings == "" {
		return nil
	}
	var setObj struct {
		Clients []map[string]any `json:"clients"`
	}
	if json.Unmarshal([]byte(env.Obj.Settings), &setObj) != nil {
		return nil
	}
	lowEmail := strings.ToLower(strings.TrimSpace(email))
	lowUUID := strings.ToLower(strings.TrimSpace(uuid))
	for _, cl := range setObj.Clients {
		ce := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", cl["email"])))
		cid := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", cl["id"])))
		cpw := strings.ToLower(strings.TrimSpace(fmt.Sprintf("%v", cl["password"])))
		if (lowEmail != "" && ce == lowEmail) || (lowUUID != "" && (cid == lowUUID || cpw == lowUUID)) {
			return cl
		}
	}
	return nil
}

// doClassicPanelPost sends a JSON POST to classic 3X-UI and retries once with a fresh Login(true)
// if the panel session expired (HTTP 401/403/404-HTML or non-JSON login page).
func (c *Client) doClassicPanelPost(fullURL string, payload []byte, useBearer bool) ([]byte, error) {
	doOnce := func() ([]byte, int, error) {
		var bodyR io.Reader
		if payload != nil {
			bodyR = bytes.NewReader(payload)
		}
		req, err := http.NewRequest("POST", fullURL, bodyR)
		if err != nil {
			return nil, 0, err
		}
		c.applyHeaders(req, useBearer)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, 0, err
		}
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
		resp.Body.Close()
		return b, resp.StatusCode, nil
	}
	body, code, err := doOnce()
	if err != nil {
		return nil, err
	}
	looksUnauth := code == 401 || code == 403 || (len(body) > 0 && bytes.HasPrefix(bytes.TrimSpace(body), []byte("<")))
	if looksUnauth && !useBearer && c.Username != "" && c.Password != "" {
		if lerr := c.Login(true); lerr == nil {
			body, _, err = doOnce()
			return body, err
		}
	}
	return body, nil
}

// FetchSubscriptionBodySafe downloads a subscription URL with SSRF protection (blocks local/private/metadata IPs).
func FetchSubscriptionBodySafe(subURL, socksProxy string) string {
	if _, err := netutil.ValidatePublicHTTPURL(subURL); err != nil {
		return ""
	}
	hc := netutil.MakeSafeHTTPClient(3*time.Second, socksProxy, true)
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

// FetchSubscriptionBody downloads a subscription link to analyze its protocols/ports.
func FetchSubscriptionBody(subURL, socksProxy string) string {
	hc := netutil.MakeHTTPClient(3*time.Second, socksProxy, true)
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
	if strings.TrimSpace(email) == "" {
		return nil, errors.New("client email is empty")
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

	// Master-first Instant Async Bearer API (/panel/api/clients/add — Mirza-compatible).
	// Runs POST in background (so Master finishes syncing remote nodes undisturbed) and returns INSTANTLY
	// as soon as Master commits the client to its DB (usually 1.5-3 seconds!).
	if useBearer {
		cl := map[string]any{"email": email, "totalGB": totalBytes, "expiryTime": expMs,
			"tgId": 0, "comment": note, "enable": true, "subId": subID}
		if ipLimit > 0 {
			cl["limitIp"] = ipLimit
		}
		if resetDays > 0 {
			cl["reset"] = resetDays
		}
		sendAdd := func(ids []int) (*CreatedClient, int, string, error) {
			payload, _ := json.Marshal(map[string]any{"inboundIds": ids, "client": cl})
			body, status, masterCL, masterOK, postErr := c.doBearerWriteAsync(
				"/panel/api/clients/add",
				payload,
				email,
				func(mcl map[string]any, exists bool) bool {
					return exists && mcl != nil && jsonStr(mcl["subId"]) == subID
				},
			)
			if masterOK {
				realUUID, realSub := uuid, subID
				if s := jsonStr(masterCL["id"]); s != "" {
					realUUID = s
				} else if s := jsonStr(masterCL["password"]); s != "" {
					realUUID = s
				}
				if s := jsonStr(masterCL["subId"]); s != "" {
					realSub = s
				}
				return &CreatedClient{Email: email, UUID: realUUID, SubID: realSub, ExpiresAt: expUnix}, 200, "", nil
			}
			if postErr != nil {
				return nil, status, "", fmt.Errorf("Bearer create request failed (HTTP %d): %w", status, postErr)
			}
			var out struct {
				Success bool           `json:"success"`
				Msg     string         `json:"msg"`
				Obj     map[string]any `json:"obj"`
			}
			if status == 200 && json.Unmarshal(body, &out) == nil && out.Success {
				realUUID, realSub := uuid, subID
				if out.Obj != nil {
					if s := jsonStr(out.Obj["id"]); s != "" {
						realUUID = s
					} else if s := jsonStr(out.Obj["uuid"]); s != "" {
						realUUID = s
					}
					if s := jsonStr(out.Obj["subId"]); s != "" {
						realSub = s
					}
				}
				return &CreatedClient{Email: email, UUID: realUUID, SubID: realSub, ExpiresAt: expUnix}, 200, "", nil
			}
			msg := out.Msg
			if msg == "" {
				msg = bodySnippet(body)
			}
			return nil, status, msg, nil
		}

		cc, status, msg, reqErr := sendAdd(inboundIDs)
		if cc != nil {
			return cc, nil
		}
		// Mirza-style auto-filter: if add failed due to stale/deleted inbound IDs, fetch alive IDs and retry!
		if status != 404 && status != 405 {
			if aliveInbs, lerr := c.ListInbounds(); lerr == nil && len(aliveInbs) > 0 {
				aliveSet := map[int]bool{}
				for _, inb := range aliveInbs {
					aliveSet[inb.ID] = true
				}
				var kept []int
				for _, id := range inboundIDs {
					if aliveSet[id] {
						kept = append(kept, id)
					}
				}
				if len(kept) > 0 && len(kept) < len(inboundIDs) {
					cc2, st2, msg2, reqErr2 := sendAdd(kept)
					if cc2 != nil {
						return cc2, nil
					}
					status, msg, reqErr = st2, msg2, reqErr2
				}
			}
		}
		if reqErr != nil {
			return nil, reqErr
		}
		if c.AuthMode == "token" || (status != 404 && status != 405) {
			return nil, fmt.Errorf("Bearer create rejected (HTTP %d): %s", status, msg)
		}
		if lerr := c.Login(false); lerr != nil {
			return nil, fmt.Errorf("Bearer create returned HTTP %d and session login failed: %w", status, lerr)
		}
	}

	added := make([]int, 0, len(inboundIDs))
	for idx, inbID := range inboundIDs {
		clEmail := email
		if idx > 0 {
			clEmail = fmt.Sprintf("%s_%d", email, inbID)
		}
		clientObj := map[string]any{"id": uuid, "password": uuid, "email": clEmail,
			"limitIp": ipLimit, "totalGB": totalBytes, "expiryTime": expMs,
			"enable": true, "tgId": "", "subId": subID, "comment": note, "reset": resetDays}
		settingsBytes, _ := json.Marshal(map[string]any{"clients": []any{clientObj}})
		payload, _ := json.Marshal(map[string]any{"id": inbID, "settings": string(settingsBytes)})
		body, status, postErr := c.doPanelJSONPost("/panel/api/inbounds/addClient", payload, false)
		if postErr != nil {
			if isTimeoutErr(postErr) {
				if rec := c.verifyClientOnMaster(clEmail); rec != nil {
					added = append(added, inbID)
					continue
				}
			}
			c.rollbackCreatedClient(added, uuid)
			return nil, fmt.Errorf("inbound #%d create request failed (HTTP %d): %w", inbID, status, postErr)
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if err := json.Unmarshal(body, &out); err != nil || !out.Success {
			msg := out.Msg
			if msg == "" {
				msg = bodySnippet(body)
			}
			c.rollbackCreatedClient(added, uuid)
			return nil, fmt.Errorf("inbound #%d create rejected (HTTP %d): %s", inbID, status, msg)
		}
		added = append(added, inbID)
	}
	return &CreatedClient{Email: email, UUID: uuid, SubID: subID, ExpiresAt: expUnix}, nil
}

// rollbackCreatedClient removes any clients created earlier in a multi-inbound operation.
func (c *Client) rollbackCreatedClient(inboundIDs []int, uuid string) {
	for _, id := range inboundIDs {
		path := fmt.Sprintf("/panel/api/inbounds/%d/delClient/%s", id, url.PathEscape(uuid))
		_, _, _ = c.doPanelJSONPost(path, []byte("{}"), false)
	}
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
		if resetTraffic && totalBytes < 0 && expMs < 0 && newSubID == "" {
			body, status, _, masterOK, rerr := c.doBearerWriteAsync(
				"/panel/api/clients/resetTraffic/"+url.PathEscape(email),
				nil,
				email,
				func(_ map[string]any, exists bool) bool {
					if !exists {
						return false
					}
					tr, terr := c.GetClientTraffic(email)
					return terr == nil && tr != nil && (tr.Up+tr.Down) == 0
				},
			)
			if masterOK {
				return nil
			}
			if rerr == nil && status == 200 {
				var out struct{ Success bool `json:"success"` }
				if json.Unmarshal(body, &out) == nil && out.Success {
					return nil
				}
			}
			if rerr != nil {
				return fmt.Errorf("Bearer resetTraffic failed (HTTP %d): %w", status, rerr)
			}
			return fmt.Errorf("Bearer resetTraffic rejected (HTTP %d): %s", status, bodySnippet(body))
		}
		if resetTraffic {
			go func() {
				bgHC := netutil.MakeHTTPClient(60*time.Second, c.socksProxy, true)
				_, _, _ = c.doPanelJSONPostWithClient(bgHC, "/panel/api/clients/resetTraffic/"+url.PathEscape(email), nil, true)
			}()
		}
		patchFields := map[string]any{"enable": true}
		if strings.TrimSpace(note) != "" {
			patchFields["comment"] = note
		}
		if totalBytes >= 0 {
			patchFields["totalGB"] = totalBytes
		}
		if expMs >= 0 {
			patchFields["expiryTime"] = expMs
		}
		if newSubID != "" {
			patchFields["subId"] = newSubID
		}
		if ipLimit > 0 {
			patchFields["limitIp"] = ipLimit
		}
		if resetDays >= 0 {
			patchFields["reset"] = resetDays
		}
		updPayload, _ := json.Marshal(c.buildMirzaBearerUpdatePayload(email, patchFields))
		body, status, _, masterOK, postErr := c.doBearerWriteAsync(
			"/panel/api/clients/update/"+url.PathEscape(email),
			updPayload,
			email,
			func(cl map[string]any, exists bool) bool {
				if !exists || cl == nil {
					return false
				}
				okVol := totalBytes < 0 || jsonInt64(cl["totalGB"]) == totalBytes
				okExp := expMs < 0 || jsonInt64(cl["expiryTime"]) == expMs
				okSub := newSubID == "" || jsonStr(cl["subId"]) == newSubID
				return okVol && okExp && okSub
			},
		)
		if masterOK {
			return nil
		}
		if postErr != nil {
			return fmt.Errorf("Bearer update request failed (HTTP %d): %w", status, postErr)
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if status == 200 && json.Unmarshal(body, &out) == nil && out.Success {
			return nil
		}
		if c.AuthMode == "token" || (status != 404 && status != 405) {
			msg := out.Msg
			if msg == "" {
				msg = bodySnippet(body)
			}
			return fmt.Errorf("Bearer update rejected (HTTP %d): %s", status, msg)
		}
		if lerr := c.Login(false); lerr != nil {
			return fmt.Errorf("Bearer update returned HTTP %d and session login failed: %w", status, lerr)
		}
		useBearer = false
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
			"id":       uuid,
			"password": uuid,
			"email":    clEmail,
			"limitIp":  ipLimit,
			"enable":   true,
			"tgId":     "",
			"comment":  note,
		}
		// Preserve existing VLESS Reality flow, subId, totalGB, expiryTime, and reset when partially updating
		if existing := c.fetchExistingClientObj(inbID, uuid, clEmail, useBearer); existing != nil {
			for k, v := range existing {
				clientObj[k] = v
			}
			clientObj["id"] = uuid
			clientObj["email"] = clEmail
			if ipLimit > 0 {
				clientObj["limitIp"] = ipLimit
			}
			if note != "" {
				clientObj["comment"] = note
			}
		}
		if newSubID != "" {
			clientObj["subId"] = newSubID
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
		body, err := c.doClassicPanelPost(updURL, payload, useBearer)
		if err != nil {
			lastErr = err
			continue
		}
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
		body, status, _, masterOK, postErr := c.doBearerWriteAsync(
			"/panel/api/clients/del/"+url.PathEscape(email),
			nil,
			email,
			func(_ map[string]any, exists bool) bool {
				return !exists
			},
		)
		if masterOK {
			return nil
		}
		if postErr != nil {
			return fmt.Errorf("Bearer delete request failed (HTTP %d): %w", status, postErr)
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
		}
		if status == 200 && json.Unmarshal(body, &out) == nil && out.Success {
			return nil
		}
		if c.AuthMode == "token" || (status != 404 && status != 405) {
			msg := out.Msg
			if msg == "" {
				msg = bodySnippet(body)
			}
			return fmt.Errorf("Bearer delete rejected (HTTP %d): %s", status, msg)
		}
		if lerr := c.Login(false); lerr != nil {
			return fmt.Errorf("Bearer delete returned HTTP %d and session login failed: %w", status, lerr)
		}
		useBearer = false
	}
	if uuid == "" || len(inboundIDs) == 0 {
		return fmt.Errorf("missing uuid or inbound IDs for delete")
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
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		resp.Body.Close()
		if resp.StatusCode == 200 {
			var xr struct {
				Success *bool  `json:"success"`
				Msg     string `json:"msg"`
			}
			if json.Unmarshal(b, &xr) == nil && xr.Success != nil && !*xr.Success {
				lastErr = fmt.Errorf("3X-UI delClient rejected: %s", xr.Msg)
				continue
			}
			deleted++
		} else {
			lastErr = fmt.Errorf("3X-UI delClient HTTP %d", resp.StatusCode)
		}
	}
	if deleted == 0 && lastErr != nil {
		return lastErr
	}
	return nil
}
