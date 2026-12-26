package mlicense

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/netutil"
)

type FeatureFlags struct {
	MSmart      bool `json:"msmart"`
	BackhaulPro bool `json:"backhaul_pro"`
	MultiHop    bool `json:"multihop"`
	Domains     bool `json:"domains"`
	Monitor     bool `json:"monitor"`
	PeerAgent   bool `json:"peer_agent"`
	FleetOps    bool `json:"fleet_ops"`
}

// PlanConfig defines how a product with kind="mlicense" provisions a license in MLicense.
type PlanConfig struct {
	Product         string       `json:"product"` // "mcontrol" | "mbot"
	Role            string       `json:"role"`    // "pro" | "admin" | "owner"
	PlanName        string       `json:"plan_name"`
	DurationDays    int          `json:"duration_days"`
	MaxServers      int          `json:"max_servers"`
	MaxTunnels      int          `json:"max_tunnels"`
	MaxMonitors     int          `json:"max_monitors"`
	LeaseHours      int          `json:"lease_hours"`
	StrictLease     bool         `json:"strict_lease"`
	BindHWID        bool         `json:"bind_hwid"`
	AllowOwnerPanel bool         `json:"allow_owner_panel"`
	Features        FeatureFlags `json:"features"`
}

func ParsePlanConfig(raw string, fallbackDays int) PlanConfig {
	cfg := PlanConfig{
		Product:      "mcontrol",
		Role:         "pro",
		PlanName:     "PRO",
		DurationDays: fallbackDays,
		LeaseHours:   12,
		BindHWID:     true,
		Features: FeatureFlags{
			MSmart: true, BackhaulPro: true, MultiHop: true,
			Domains: true, Monitor: true, PeerAgent: true, FleetOps: true,
		},
	}
	if strings.TrimSpace(raw) != "" {
		if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
			// Fail conservatively on malformed plan JSON rather than granting all Pro features
			cfg.Features = FeatureFlags{}
		}
	}
	if cfg.Product == "" {
		cfg.Product = "mcontrol"
	}
	if cfg.Role == "" {
		cfg.Role = "pro"
	}
	if cfg.PlanName == "" {
		cfg.PlanName = strings.ToUpper(cfg.Role)
	}
	if cfg.DurationDays <= 0 && fallbackDays > 0 {
		cfg.DurationDays = fallbackDays
	}
	if cfg.LeaseHours <= 0 {
		cfg.LeaseHours = 12
	}
	return cfg
}

type License struct {
	ID           int64        `json:"id"`
	Token        string       `json:"token"`
	Product      string       `json:"product"`
	CustomerName string       `json:"customer_name"`
	Contact      string       `json:"contact"`
	Role         string       `json:"role"`
	PlanName     string       `json:"plan_name"`
	Active       bool         `json:"active"`
	Locked       bool         `json:"locked"`
	LockMessage  string       `json:"lock_message"`
	ExpiresAt    int64        `json:"expires_at"`
	HWID         string       `json:"hwid"`
	BindHWID     bool         `json:"bind_hwid"`
	Features     FeatureFlags `json:"features"`
}

type SMSMessage struct {
	ID          int64  `json:"id"`
	DeviceID    int64  `json:"device_id"`
	Sender      string `json:"sender"`
	Body        string `json:"body"`
	AmountRial  int64  `json:"amount_rial"`
	AmountToman int64  `json:"amount_toman"`
	TxType      string `json:"tx_type"`
	RefCode     string `json:"ref_code"`
	Claimed     bool   `json:"claimed"`
	ClaimedBy   string `json:"claimed_by"`
	ReceivedAt  int64  `json:"received_at"`
}

// Client talks to the MLicense Admin API using X-API-Key.
type Client struct {
	BaseURL string
	APIKey  string
	Proxy   string
}

func NewClient(baseURL, apiKey, proxy string) *Client {
	return &Client{
		BaseURL: strings.TrimRight(strings.TrimSpace(baseURL), "/"),
		APIKey:  strings.TrimSpace(apiKey),
		Proxy:   strings.TrimSpace(proxy),
	}
}

func (c *Client) Configured() bool {
	return c != nil && c.BaseURL != "" && c.APIKey != ""
}

func (c *Client) doJSON(method, path string, body any, out any) error {
	if !c.Configured() {
		return errors.New("MLicense API URL یا API Key تنظیم نشده است")
	}
	lowURL := strings.ToLower(c.BaseURL)
	if !strings.HasPrefix(lowURL, "https://") && !strings.HasPrefix(lowURL, "http://") {
		return errors.New("آدرس MLicense باید با https:// یا http:// شروع شود")
	}
	if strings.Contains(lowURL, "169.254.169.254") {
		return errors.New("آدرس MLicense مجاز نیست")
	}
	var rawBody []byte
	if body != nil {
		var err error
		rawBody, err = json.Marshal(body)
		if err != nil {
			return err
		}
	}
	buildReq := func() (*http.Request, error) {
		var reader io.Reader
		if rawBody != nil {
			reader = bytes.NewReader(rawBody)
		}
		req, err := http.NewRequest(method, c.BaseURL+path, reader)
		if err != nil {
			return nil, err
		}
		req.Header.Set("X-API-Key", c.APIKey)
		req.Header.Set("Accept", "application/json")
		if rawBody != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		return req, nil
	}
	req, err := buildReq()
	if err != nil {
		return err
	}
	hc := netutil.MakeHTTPClient(15*time.Second, c.Proxy, false)
	resp, err := hc.Do(req)
	if err != nil && c.Proxy != "" && !netutil.IsProxyReachable(c.Proxy) {
		// Only fall back to direct if the local SOCKS5 proxy itself is unreachable, using a fresh request body.
		if req2, rerr := buildReq(); rerr == nil {
			hc2 := netutil.MakeHTTPClient(15*time.Second, "", false)
			resp, err = hc2.Do(req2)
		}
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode >= 400 {
		var er struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &er)
		if er.Error != "" {
			return fmt.Errorf("MLicense HTTP %d: %s", resp.StatusCode, er.Error)
		}
		return fmt.Errorf("MLicense HTTP %d", resp.StatusCode)
	}
	if out != nil {
		if err := json.Unmarshal(raw, out); err != nil {
			return err
		}
	}
	return nil
}

func (c *Client) CreateLicense(customerName, contact string, cfg PlanConfig) (*License, error) {
	var exp int64
	if cfg.DurationDays > 0 {
		exp = time.Now().Add(time.Duration(cfg.DurationDays) * 24 * time.Hour).Unix()
	}
	payload := map[string]any{
		"product":           cfg.Product,
		"customer_name":     customerName,
		"contact":           contact,
		"role":              cfg.Role,
		"plan_name":         cfg.PlanName,
		"active":            true,
		"max_servers":       cfg.MaxServers,
		"max_tunnels":       cfg.MaxTunnels,
		"max_monitors":      cfg.MaxMonitors,
		"features":          cfg.Features,
		"expires_at":        exp,
		"lease_hours":       cfg.LeaseHours,
		"strict_lease":      cfg.StrictLease,
		"bind_hwid":         cfg.BindHWID,
		"allow_owner_panel": cfg.AllowOwnerPanel,
	}
	var res struct {
		OK      bool     `json:"ok"`
		License *License `json:"license"`
		Error   string   `json:"error"`
	}
	if err := c.doJSON(http.MethodPost, "/api/admin/licenses", payload, &res); err != nil {
		return nil, err
	}
	if !res.OK || res.License == nil {
		return nil, fmt.Errorf("MLicense create failed: %s", res.Error)
	}
	return res.License, nil
}

func (c *Client) GetSealedToken(licenseID int64) (string, error) {
	var res struct {
		OK          bool   `json:"ok"`
		Sealed      string `json:"sealed"`
		SealedToken string `json:"sealed_token"`
		ShortToken  string `json:"short_token"`
		Token       string `json:"token"`
		Error       string `json:"error"`
	}
	if err := c.doJSON(http.MethodGet, "/api/admin/licenses/"+strconv.FormatInt(licenseID, 10)+"/sealed", nil, &res); err != nil {
		return "", err
	}
	code := strings.TrimSpace(res.SealedToken)
	if code == "" {
		code = strings.TrimSpace(res.Sealed)
	}
	if !res.OK || code == "" {
		return "", fmt.Errorf("sealed token unavailable: %s", res.Error)
	}
	return code, nil
}

func (c *Client) ExtendLicense(licenseID int64, days int) (*License, error) {
	if days <= 0 {
		days = 30
	}
	var res struct {
		OK      bool     `json:"ok"`
		License *License `json:"license"`
		Error   string   `json:"error"`
	}
	if err := c.doJSON(http.MethodPost, "/api/admin/licenses/"+strconv.FormatInt(licenseID, 10)+"/extend", map[string]any{"days": days}, &res); err != nil {
		return nil, err
	}
	if !res.OK {
		return nil, errors.New(res.Error)
	}
	return res.License, nil
}

func (c *Client) ResetHWID(licenseID int64) error {
	return c.doJSON(http.MethodPost, "/api/admin/licenses/"+strconv.FormatInt(licenseID, 10)+"/reset-hwid", map[string]any{}, nil)
}

func (c *Client) RotateToken(licenseID int64) (*License, error) {
	var res struct {
		OK      bool     `json:"ok"`
		License *License `json:"license"`
		Error   string   `json:"error"`
	}
	if err := c.doJSON(http.MethodPost, "/api/admin/licenses/"+strconv.FormatInt(licenseID, 10)+"/rotate-token", map[string]any{}, &res); err != nil {
		return nil, err
	}
	if !res.OK {
		return nil, errors.New(res.Error)
	}
	return res.License, nil
}

func (c *Client) LockLicense(licenseID int64, locked bool, message string) error {
	return c.doJSON(http.MethodPost, "/api/admin/licenses/"+strconv.FormatInt(licenseID, 10)+"/lock", map[string]any{
		"locked":       locked,
		"lock_message": message,
	}, nil)
}

func (c *Client) Overview() (map[string]any, error) {
	var res map[string]any
	if err := c.doJSON(http.MethodGet, "/api/admin/overview", nil, &res); err != nil {
		return nil, err
	}
	return res, nil
}

// MatchSMSDeposit atomically matches & claims an unclaimed bank deposit SMS in MLicense.
func (c *Client) MatchSMSDeposit(amountToman int64, orderRef string, withinMinutes int) (*SMSMessage, bool, error) {
	if withinMinutes <= 0 {
		withinMinutes = 60
	}
	var res struct {
		OK      bool        `json:"ok"`
		Matched bool        `json:"matched"`
		Message *SMSMessage `json:"message"`
	}
	err := c.doJSON(http.MethodPost, "/api/admin/sms/match", map[string]any{
		"amount_toman":   amountToman,
		"order_id":       orderRef,
		"within_minutes": withinMinutes,
	}, &res)
	if err != nil {
		return nil, false, err
	}
	return res.Message, res.Matched && res.Message != nil, nil
}

// VerifyHMACSignature verifies MLicense's X-MLicense-Signature hex HMAC-SHA256 header.
func VerifyHMACSignature(rawBody []byte, sigHex, secret string) bool {
	secret = strings.TrimSpace(secret)
	sigHex = strings.TrimSpace(strings.ToLower(sigHex))
	if secret == "" || sigHex == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	_, _ = mac.Write(rawBody)
	expected := hex.EncodeToString(mac.Sum(nil))
	return hmac.Equal([]byte(sigHex), []byte(expected))
}
