package mlicense

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/htzserv/MBot/internal/netutil"
)

const mlv2SaltSize = 16

type SealedBundle struct {
	Endpoints []string `json:"e"`
	EdPub     string   `json:"k"`
	XPub      string   `json:"x"`
	Token     string   `json:"t,omitempty"`
}

type SignedEnvelope struct {
	PayloadB64 string `json:"payload_b64"`
	Signature  string `json:"signature"`
	KeyID      string `json:"key_id"`
}

type LeasePayload struct {
	Valid        bool         `json:"valid"`
	HWID         string       `json:"hwid"`
	Tier         string       `json:"tier"`
	PlanName     string       `json:"plan_name"`
	CustomerName string       `json:"customer_name"`
	Enforced     bool         `json:"enforced"`
	StrictLease  bool         `json:"strict_lease"`
	Locked       bool         `json:"locked"`
	LockMessage  string       `json:"lock_message"`
	ExpiresAt    int64        `json:"expires_at"`
	GraceUntil   int64        `json:"grace_until"`
	LeaseUntil   int64        `json:"lease_until"`
	ServerTime   int64        `json:"server_time"`
	Reason       string       `json:"reason,omitempty"`
	Broadcast    *struct {
		Message  string `json:"message"`
		Level    string `json:"level"`
		LinkText string `json:"link_text"`
		LinkURL  string `json:"link_url"`
	} `json:"broadcast,omitempty"`
}

type HeartbeatRequest struct {
	Token         string `json:"token"`
	HWID          string `json:"hwid"`
	Product       string `json:"product"`
	Version       string `json:"version"`
	Hostname      string `json:"hostname"`
	PanelName     string `json:"panel_name"`
	InstalledAt   int64  `json:"installed_at"`
	ServersCount  int    `json:"servers_count"`
	TunnelsCount  int    `json:"tunnels_count"`
	MonitorsCount int    `json:"monitors_count"`
}

// DecodeSealed decodes an MLicense MCB1:... or MCL2:... sealed code.
func DecodeSealed(code string) (*SealedBundle, error) {
	code = strings.TrimSpace(code)
	var prefix string
	switch {
	case strings.HasPrefix(code, "MCB1:"):
		prefix = "MCB1"
	case strings.HasPrefix(code, "MCL2:"):
		prefix = "MCL2"
	default:
		return nil, errors.New("کد لایسنس باید با MCB1: یا MCL2: شروع شود")
	}
	b64 := strings.TrimPrefix(code, prefix+":")
	raw, err := base64.RawURLEncoding.DecodeString(b64)
	if err != nil || len(raw) < 8+4+1 {
		return nil, errors.New("فرمت کد لایسنس نامعتبر است")
	}
	nonce := raw[:8]
	ct := raw[8 : len(raw)-4]
	gotTag := raw[len(raw)-4:]

	tagH := sha256.New()
	tagH.Write([]byte("mcontrol-seal-tag:"))
	tagH.Write(nonce)
	tagH.Write(ct)
	expTag := tagH.Sum(nil)[:4]
	if subtle.ConstantTimeCompare(gotTag, expTag) != 1 {
		return nil, errors.New("کد لایسنس دستکاری یا خراب شده است")
	}

	kh := sha256.Sum256(append([]byte("mcontrol-seal-v2:"+prefix+":"), nonce...))
	blk, err := aes.NewCipher(kh[:])
	if err != nil {
		return nil, err
	}
	stream := cipher.NewCTR(blk, kh[:aes.BlockSize])
	plain := make([]byte, len(ct))
	stream.XORKeyStream(plain, ct)

	var sb SealedBundle
	if err := json.Unmarshal(plain, &sb); err != nil {
		return nil, err
	}
	return &sb, nil
}

func deriveMask(domain string, salt []byte) [32]byte {
	h := sha256.New()
	h.Write([]byte(domain))
	h.Write(salt)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

func deriveSessionAEAD(shared, salt []byte) (reqAEAD, respAEAD cipher.AEAD, reqNonce, respNonce []byte, err error) {
	mk := func(label string) (cipher.AEAD, error) {
		h := sha256.New()
		h.Write([]byte(label))
		h.Write(shared)
		h.Write(salt)
		blk, e := aes.NewCipher(h.Sum(nil))
		if e != nil {
			return nil, e
		}
		return cipher.NewGCM(blk)
	}
	mn := func(label string) []byte {
		h := sha256.New()
		h.Write([]byte(label))
		h.Write(shared)
		h.Write(salt)
		return h.Sum(nil)[:12]
	}
	reqAEAD, err = mk("mlv2-req-key:")
	if err != nil {
		return
	}
	respAEAD, err = mk("mlv2-resp-key:")
	if err != nil {
		return
	}
	reqNonce = mn("mlv2-req-nonce:")
	respNonce = mn("mlv2-resp-nonce:")
	return
}

func padPayload(plain []byte) []byte {
	var rb [1]byte
	_, _ = rand.Read(rb[:])
	padLen := 16 + int(rb[0]%80)
	out := make([]byte, 1+padLen+len(plain))
	out[0] = byte(padLen)
	_, _ = rand.Read(out[1 : 1+padLen])
	copy(out[1+padLen:], plain)
	return out
}

func unpadPayload(padded []byte) ([]byte, error) {
	if len(padded) < 2 {
		return nil, errors.New("short padded frame")
	}
	padLen := int(padded[0])
	if 1+padLen >= len(padded) {
		return nil, errors.New("invalid pad length")
	}
	return padded[1+padLen:], nil
}

// VerifyEnvelope checks the Ed25519 signature ("mlic-v2:" + payload_b64) and unmarshals the LeasePayload.
func VerifyEnvelope(env *SignedEnvelope, edPubHex string) (*LeasePayload, error) {
	if env == nil || env.PayloadB64 == "" || env.Signature == "" {
		return nil, errors.New("empty signed envelope")
	}
	pubBytes, err := hex.DecodeString(strings.TrimSpace(edPubHex))
	if err != nil || len(pubBytes) != ed25519.PublicKeySize {
		return nil, errors.New("invalid MLicense Ed25519 public key")
	}
	sigBytes, err := hex.DecodeString(strings.TrimSpace(env.Signature))
	if err != nil || len(sigBytes) != ed25519.SignatureSize {
		return nil, errors.New("invalid signature hex")
	}
	if !ed25519.Verify(ed25519.PublicKey(pubBytes), []byte("mlic-v2:"+env.PayloadB64), sigBytes) {
		return nil, errors.New("Ed25519 lease signature verification failed")
	}
	raw, err := base64.RawURLEncoding.DecodeString(env.PayloadB64)
	if err != nil {
		return nil, err
	}
	var lp LeasePayload
	if err := json.Unmarshal(raw, &lp); err != nil {
		return nil, err
	}
	return &lp, nil
}

// ComputeHWID derives a stable hardware identifier persisted inside dataDir.
func ComputeHWID(dataDir string) string {
	p := filepath.Join(dataDir, ".hwid")
	if b, err := os.ReadFile(p); err == nil {
		if v := strings.TrimSpace(string(b)); v != "" {
			return v
		}
	}
	host, _ := os.Hostname()
	mid := ""
	for _, cand := range []string{"/etc/machine-id", "/var/lib/dbus/machine-id"} {
		if b, err := os.ReadFile(cand); err == nil && len(bytes.TrimSpace(b)) > 0 {
			mid = string(bytes.TrimSpace(b))
			break
		}
	}
	seed := host + "|" + mid
	if mid == "" {
		rb := make([]byte, 16)
		_, _ = rand.Read(rb)
		seed += "|" + hex.EncodeToString(rb)
	}
	sum := sha256.Sum256([]byte("mbot-hwid-v1:" + seed))
	id := "mbot-" + hex.EncodeToString(sum[:12])
	_ = os.WriteFile(p, []byte(id+"\n"), 0o600)
	return id
}

// MLV2Client performs encrypted, zero-magic MLV2 heartbeats against MLicense /v2/blob endpoints.
type MLV2Client struct {
	mu      sync.RWMutex
	dataDir string
	hwid    string
	lease   *LeasePayload
	lastErr string
	lastOK  int64
}

func NewMLV2Client(dataDir string) *MLV2Client {
	c := &MLV2Client{
		dataDir: dataDir,
		hwid:    ComputeHWID(dataDir),
	}
	c.loadCache()
	return c
}

func (c *MLV2Client) HWID() string { return c.hwid }

func (c *MLV2Client) Status() map[string]any {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := map[string]any{
		"hwid":    c.hwid,
		"last_ok": c.lastOK,
		"error":   c.lastErr,
	}
	if c.lease != nil {
		cp := *c.lease
		out["lease"] = &cp
	}
	return out
}

func (c *MLV2Client) loadCache() {
	// Cached lease is only trusted after signature & HWID verification in Heartbeat.
	c.lease = nil
}

func (c *MLV2Client) loadVerifiedCache(edPubHex string) *LeasePayload {
	if strings.TrimSpace(edPubHex) == "" {
		return nil
	}
	b, err := os.ReadFile(filepath.Join(c.dataDir, ".mlv2_lease.json"))
	if err != nil {
		return nil
	}
	var env SignedEnvelope
	if json.Unmarshal(b, &env) != nil || env.PayloadB64 == "" || env.Signature == "" {
		return nil
	}
	lp, verr := VerifyEnvelope(&env, edPubHex)
	if verr != nil || lp == nil || (c.hwid != "" && lp.HWID != "" && lp.HWID != c.hwid) {
		return nil
	}
	return lp
}

func (c *MLV2Client) saveCache(env *SignedEnvelope) {
	if env == nil {
		return
	}
	if raw, err := json.Marshal(env); err == nil {
		_ = os.WriteFile(filepath.Join(c.dataDir, ".mlv2_lease.json"), raw, 0o600)
	}
}

func (c *MLV2Client) Heartbeat(bundleCode, fallbackURL, proxy string, req HeartbeatRequest) (*LeasePayload, error) {
	bundleCode = strings.TrimSpace(bundleCode)
	if bundleCode == "" {
		return nil, nil
	}
	sb, err := DecodeSealed(bundleCode)
	if err != nil {
		c.mu.Lock()
		c.lastErr = err.Error()
		c.mu.Unlock()
		return nil, err
	}
	if pinned := strings.TrimSpace(os.Getenv("MBOT_MLICENSE_EDPUB")); pinned != "" {
		if !strings.EqualFold(pinned, strings.TrimSpace(sb.EdPub)) {
			err := errors.New("کلید عمومی Ed25519 لایسنس با کلید معتبر سیستم مطابقت ندارد")
			c.mu.Lock()
			c.lastErr = err.Error()
			c.mu.Unlock()
			return nil, err
		}
	}
	if req.Token == "" {
		req.Token = sb.Token
	}
	if req.HWID == "" {
		req.HWID = c.hwid
	}
	if req.Product == "" {
		req.Product = "mbot"
	}
	endpoints := append([]string{}, sb.Endpoints...)
	if fallbackURL = strings.TrimRight(strings.TrimSpace(fallbackURL), "/"); fallbackURL != "" {
		endpoints = append(endpoints, fallbackURL)
	}
	if len(endpoints) == 0 {
		return nil, errors.New("هیچ آدرس سروری در کد لایسنس پیدا نشد")
	}
	xPubBytes, err := hex.DecodeString(strings.TrimSpace(sb.XPub))
	if err != nil || len(xPubBytes) != 32 {
		return nil, errors.New("کلید عمومی X25519 لایسنس نامعتبر است")
	}
	srvXPub, err := ecdh.X25519().NewPublicKey(xPubBytes)
	if err != nil {
		return nil, err
	}
	plainReq, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}

	var lastErr error
	rejected := false
	for _, ep := range endpoints {
		ep = strings.TrimRight(strings.TrimSpace(ep), "/")
		if ep == "" || strings.HasPrefix(strings.ToLower(ep), "veil://") {
			continue
		}
		target := ep
		if !strings.HasSuffix(target, "/v2/blob") {
			target += "/v2/blob"
		}
		if _, uerr := netutil.ValidatePublicHTTPURL(target); uerr != nil {
			lastErr = uerr
			continue
		}
		lp, env, err := c.sendBlobOnce(target, proxy, srvXPub, sb.EdPub, plainReq)
		if err == nil && lp != nil {
			if c.hwid != "" && lp.HWID != "" && lp.HWID != c.hwid {
				lastErr = errors.New("شناسه سخت‌افزاری (HWID) لایسنس با این سرور همخوانی ندارد")
				rejected = true
				continue
			}
			now := time.Now().Unix()
			if !lp.Valid || lp.Locked || (lp.ExpiresAt > 0 && now >= lp.ExpiresAt) {
				rejected = true
				msg := lp.Reason
				if msg == "" && lp.Locked {
					msg = lp.LockMessage
				}
				if msg == "" {
					msg = "لایسنس نامعتبر، منقضی یا قفل شده است"
				}
				lastErr = errors.New(msg)
				c.mu.Lock()
				c.lease = lp
				c.lastErr = msg
				c.mu.Unlock()
				return lp, lastErr
			}
			c.mu.Lock()
			c.lease = lp
			c.lastOK = now
			c.lastErr = ""
			c.mu.Unlock()
			c.saveCache(env)
			return lp, nil
		}
		lastErr = err
	}
	c.mu.Lock()
	if lastErr != nil {
		c.lastErr = lastErr.Error()
	}
	cached := c.lease
	c.mu.Unlock()
	if rejected {
		return nil, lastErr
	}
	if cached == nil {
		cached = c.loadVerifiedCache(sb.EdPub)
	}
	now := time.Now().Unix()
	if cached != nil && cached.Valid && !cached.Locked && !cached.StrictLease &&
		(cached.ExpiresAt == 0 || now < cached.ExpiresAt) && now < cached.LeaseUntil {
		cp := *cached
		return &cp, lastErr
	}
	return nil, lastErr
}

func (c *MLV2Client) sendBlobOnce(urlStr, proxy string, srvXPub *ecdh.PublicKey, edPubHex string, plainReq []byte) (*LeasePayload, *SignedEnvelope, error) {
	salt := make([]byte, mlv2SaltSize)
	if _, err := rand.Read(salt); err != nil {
		return nil, nil, err
	}
	ephPriv, err := ecdh.X25519().GenerateKey(rand.Reader)
	if err != nil {
		return nil, nil, err
	}
	shared, err := ephPriv.ECDH(srvXPub)
	if err != nil {
		return nil, nil, err
	}
	reqAEAD, respAEAD, reqNonce, respNonce, err := deriveSessionAEAD(shared, salt)
	if err != nil {
		return nil, nil, err
	}
	pubMask := deriveMask("mlv2-pub-mask:", salt)
	ephPub := ephPriv.PublicKey().Bytes()
	maskedPub := make([]byte, 32)
	for i := 0; i < 32; i++ {
		maskedPub[i] = ephPub[i] ^ pubMask[i]
	}
	ct := reqAEAD.Seal(nil, reqNonce, padPayload(plainReq), salt)
	blob := make([]byte, 0, mlv2SaltSize+32+len(ct))
	blob = append(blob, salt...)
	blob = append(blob, maskedPub...)
	blob = append(blob, ct...)

	httpReq, err := http.NewRequest(http.MethodPost, urlStr, bytes.NewReader(blob))
	if err != nil {
		return nil, nil, err
	}
	httpReq.Header.Set("Content-Type", "application/octet-stream")
	hc := netutil.MakeSafeHTTPClient(12*time.Second, proxy, false)
	resp, err := hc.Do(httpReq)
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, nil, fmt.Errorf("MLV2 HTTP %d", resp.StatusCode)
	}
	respCT, err := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	if err != nil {
		return nil, nil, err
	}
	paddedResp, err := respAEAD.Open(nil, respNonce, respCT, salt)
	if err != nil {
		return nil, nil, errors.New("MLV2 response decryption failed")
	}
	plainResp, err := unpadPayload(paddedResp)
	if err != nil {
		return nil, nil, err
	}
	var hbResp struct {
		OK       bool            `json:"ok"`
		Envelope *SignedEnvelope `json:"envelope"`
	}
	if err := json.Unmarshal(plainResp, &hbResp); err != nil {
		return nil, nil, err
	}
	if !hbResp.OK || hbResp.Envelope == nil {
		return nil, nil, errors.New("MLV2 server returned invalid envelope")
	}
	lp, verr := VerifyEnvelope(hbResp.Envelope, edPubHex)
	if verr != nil {
		return nil, nil, verr
	}
	return lp, hbResp.Envelope, nil
}
