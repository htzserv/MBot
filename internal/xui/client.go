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
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/netutil"
)

type Client struct {
	BaseURL  string
	Username string
	Password string
	APIToken string
	HTTP     *http.Client
}

func NewClient(panelURL, username, password, apiToken, socksProxy string) *Client {
	jar, _ := cookiejar.New(nil)
	hc := netutil.MakeHTTPClient(12*time.Second, socksProxy, true)
	hc.Jar = jar
	return &Client{
		BaseURL:  strings.TrimRight(strings.TrimSpace(panelURL), "/"),
		Username: strings.TrimSpace(username),
		Password: strings.TrimSpace(password),
		APIToken: strings.TrimSpace(apiToken),
		HTTP:     hc,
	}
}

func (c *Client) authHeaders(req *http.Request) {
	req.Header.Set("Accept", "application/json")
	if c.APIToken != "" {
		req.Header.Set("Authorization", "Bearer "+c.APIToken)
	}
}

// Login authenticates against 3x-ui /login using username & password (cookie jar).
func (c *Client) Login() error {
	if c.Username == "" || c.Password == "" {
		if c.APIToken != "" {
			return nil
		}
		return errors.New("username and password (or API token) are required")
	}
	form := url.Values{}
	form.Set("username", c.Username)
	form.Set("password", c.Password)
	req, err := http.NewRequest("POST", c.BaseURL+"/login", strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("3x-ui login request failed: %w", err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode != 200 {
		return fmt.Errorf("3x-ui login HTTP %d at %s/login (check panel URL / web base path)", resp.StatusCode, c.BaseURL)
	}
	var out struct {
		Success bool   `json:"success"`
		Msg     string `json:"msg"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		snip := strings.TrimSpace(string(body))
		if len(snip) > 120 {
			snip = snip[:120] + "..."
		}
		return fmt.Errorf("3x-ui login returned non-JSON (HTTP %d at %s/login): %s", resp.StatusCode, c.BaseURL, snip)
	}
	if !out.Success {
		if out.Msg == "" {
			out.Msg = "invalid 3x-ui credentials"
		}
		return errors.New(out.Msg)
	}
	return nil
}

// ListInbounds fetches live inbounds from 3x-ui (/panel/api/inbounds/list).
func (c *Client) ListInbounds() ([]InboundInfo, error) {
	tryFetch := func() ([]InboundInfo, int, error) {
		req, err := http.NewRequest("GET", c.BaseURL+"/panel/api/inbounds/list", nil)
		if err != nil {
			return nil, 0, err
		}
		c.authHeaders(req)
		resp, err := c.HTTP.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		if resp.StatusCode != 200 {
			return nil, resp.StatusCode, fmt.Errorf("HTTP %d at %s/panel/api/inbounds/list", resp.StatusCode, c.BaseURL)
		}
		var out struct {
			Success bool   `json:"success"`
			Msg     string `json:"msg"`
			Obj     []struct {
				ID       int    `json:"id"`
				Tag      string `json:"tag"`
				Remark   string `json:"remark"`
				Protocol string `json:"protocol"`
				Port     int    `json:"port"`
				Enable   bool   `json:"enable"`
			} `json:"obj"`
		}
		if err := json.Unmarshal(body, &out); err != nil {
			ct := resp.Header.Get("Content-Type")
			return nil, resp.StatusCode, fmt.Errorf("non-JSON response (%s) from /panel/api/inbounds/list — verify web path & credentials", ct)
		}
		if !out.Success {
			return nil, resp.StatusCode, errors.New(out.Msg)
		}
		res := make([]InboundInfo, 0, len(out.Obj))
		for _, it := range out.Obj {
			lbl := it.Remark
			if lbl == "" {
				lbl = it.Tag
			}
			if lbl == "" {
				lbl = fmt.Sprintf("Inbound #%d", it.ID)
			}
			res = append(res, InboundInfo{
				ID:       it.ID,
				Tag:      it.Tag,
				Remark:   lbl,
				Protocol: strings.ToLower(it.Protocol),
				Port:     it.Port,
				Enable:   it.Enable,
				Selected: it.Enable,
			})
		}
		return res, 200, nil
	}

	// If API token is provided, try directly first; otherwise login first.
	if c.APIToken != "" {
		if inbs, _, err := tryFetch(); err == nil {
			return inbs, nil
		}
	}
	if err := c.Login(); err != nil {
		return nil, err
	}
	inbs, _, err := tryFetch()
	return inbs, err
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

// AddClientToInbounds adds a client across one or more 3x-ui inbounds using the same subId
// so all selected inbounds appear inside one unified 3x-ui subscription link.
func (c *Client) AddClientToInbounds(inboundIDs []int, email string, trafficGB, durationDays, ipLimit int, note string) (*CreatedClient, error) {
	if len(inboundIDs) == 0 {
		return nil, errors.New("no 3x-ui inbound IDs selected")
	}
	if err := c.Login(); err != nil {
		return nil, err
	}
	uuid := GenerateUUID()
	subID := GenerateSubID()
	var totalBytes int64
	if trafficGB > 0 {
		totalBytes = int64(trafficGB) * 1024 * 1024 * 1024
	}
	var expUnix int64
	var expMs int64
	if durationDays > 0 {
		expUnix = time.Now().Add(time.Duration(durationDays) * 24 * time.Hour).Unix()
		expMs = expUnix * 1000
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
		}
		settingsBytes, _ := json.Marshal(map[string]any{"clients": []any{clientObj}})
		payload, _ := json.Marshal(map[string]any{
			"id":       inbID,
			"settings": string(settingsBytes),
		})
		req, err := http.NewRequest("POST", c.BaseURL+"/panel/api/inbounds/addClient", bytes.NewReader(payload))
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		c.authHeaders(req)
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
			msg := out.Msg
			if msg == "" {
				msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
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
	return &CreatedClient{
		Email:     email,
		UUID:      uuid,
		SubID:     subID,
		ExpiresAt: expUnix,
	}, nil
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


type ClientTraffic struct {
	Email      string `json:"email"`
	Enable     bool   `json:"enable"`
	Up         int64  `json:"up"`
	Down       int64  `json:"down"`
	Total      int64  `json:"total"`
	ExpiryTime int64  `json:"expiryTime"` // ms
}

// AddClientToInboundsCustom supports exact bytes (e.g. 500MB trials) and exact time.Duration (e.g. 24h trials).
func (c *Client) AddClientToInboundsCustom(inboundIDs []int, email string, totalBytes int64, duration time.Duration, ipLimit int, note string) (*CreatedClient, error) {
	if len(inboundIDs) == 0 {
		return nil, errors.New("no 3x-ui inbound IDs selected")
	}
	if err := c.Login(); err != nil {
		return nil, err
	}
	uuid := GenerateUUID()
	subID := GenerateSubID()
	var expUnix, expMs int64
	if duration > 0 {
		expUnix = time.Now().Add(duration).Unix()
		expMs = expUnix * 1000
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
		}
		settingsBytes, _ := json.Marshal(map[string]any{"clients": []any{clientObj}})
		payload, _ := json.Marshal(map[string]any{
			"id":       inbID,
			"settings": string(settingsBytes),
		})
		req, err := http.NewRequest("POST", c.BaseURL+"/panel/api/inbounds/addClient", bytes.NewReader(payload))
		if err != nil {
			lastErr = err
			continue
		}
		req.Header.Set("Content-Type", "application/json")
		c.authHeaders(req)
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
			msg := out.Msg
			if msg == "" {
				msg = fmt.Sprintf("HTTP %d", resp.StatusCode)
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

// GetClientTraffic queries live traffic stats for a client email on 3X-UI.
func (c *Client) GetClientTraffic(email string) (*ClientTraffic, error) {
	if strings.TrimSpace(email) == "" {
		return nil, errors.New("client email is empty")
	}
	if err := c.Login(); err != nil {
		return nil, err
	}
	u := c.BaseURL + "/panel/api/inbounds/getClientTraffics/" + url.PathEscape(email)
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return nil, err
	}
	c.authHeaders(req)
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	var out struct {
		Success bool           `json:"success"`
		Msg     string         `json:"msg"`
		Obj     *ClientTraffic `json:"obj"`
	}
	if err := json.Unmarshal(body, &out); err != nil || !out.Success || out.Obj == nil {
		return nil, errors.New("client traffic not found")
	}
	return out.Obj, nil
}

// RenewClient resets usage & extends quota/expiry across all specified 3X-UI inbounds for an existing UUID/email.
func (c *Client) RenewClient(inboundIDs []int, uuid, email, subID string, trafficGB, durationDays, ipLimit int, note string) (int64, error) {
	if len(inboundIDs) == 0 || uuid == "" {
		return 0, errors.New("missing inbound IDs or client UUID")
	}
	if err := c.Login(); err != nil {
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
	updated := 0
	var lastErr error
	for idx, inbID := range inboundIDs {
		clEmail := email
		if idx > 0 {
			clEmail = fmt.Sprintf("%s_%d", email, inbID)
		}
		// Reset previous traffic counter first (best effort)
		resetURL := fmt.Sprintf("%s/panel/api/inbounds/%d/resetClientTraffic/%s", c.BaseURL, inbID, url.PathEscape(clEmail))
		if rreq, err := http.NewRequest("POST", resetURL, nil); err == nil {
			c.authHeaders(rreq)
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
		req.Header.Set("Content-Type", "application/json")
		c.authHeaders(req)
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
