package netutil

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type transportKey struct {
	proxy        string
	insecureTLS  bool
	blockPrivate bool
}

var (
	trMu   sync.RWMutex
	trPool = map[transportKey]*http.Transport{}

	pxProbeMu    sync.RWMutex
	pxProbeCache = map[string]proxyProbeEntry{}
)

type proxyProbeEntry struct {
	ok    bool
	expAt time.Time
}

// IsPrivateOrLocalIP reports whether ip is loopback, private, link-local,
// CGNAT (100.64.0.0/10), multicast, or unspecified.
func IsPrivateOrLocalIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip4 := ip.To4(); ip4 != nil {
		ip = ip4
		// 0.0.0.0/8
		if ip[0] == 0 {
			return true
		}
		// 100.64.0.0/10 (CGNAT / Tailscale)
		if ip[0] == 100 && ip[1] >= 64 && ip[1] <= 127 {
			return true
		}
	}
	return ip.IsLoopback() ||
		ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() ||
		ip.IsLinkLocalMulticast() ||
		ip.IsMulticast() ||
		ip.IsUnspecified()
}

// ValidatePublicHTTPURL checks that raw is a valid http/https URL whose host
// does not resolve to loopback, private, link-local, or cloud-metadata IPs.
func ValidatePublicHTTPURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, errors.New("invalid URL")
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, errors.New("only http and https URLs are allowed")
	}
	host := strings.TrimSpace(u.Hostname())
	if host == "" {
		return nil, errors.New("missing hostname")
	}
	lowHost := strings.ToLower(host)
	if lowHost == "localhost" || strings.HasSuffix(lowHost, ".localhost") || strings.HasSuffix(lowHost, ".local") || strings.HasSuffix(lowHost, ".internal") {
		return nil, errors.New("local hostnames are blocked")
	}
	if ip := net.ParseIP(host); ip != nil {
		if IsPrivateOrLocalIP(ip) {
			return nil, errors.New("private or local IP addresses are blocked")
		}
		return u, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
	defer cancel()
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil || len(addrs) == 0 {
		// Allow resolution via proxy if local DNS fails, except obviously bad hosts already filtered above.
		return u, nil
	}
	for _, a := range addrs {
		if IsPrivateOrLocalIP(a.IP) {
			return nil, errors.New("hostname resolves to a blocked private/local IP")
		}
	}
	return u, nil
}

// RedactSecrets strips sensitive tokens/passwords from error strings before logging or returning to UI.
func RedactSecrets(err error, secrets ...string) string {
	if err == nil {
		return ""
	}
	s := err.Error()
	for _, sec := range secrets {
		sec = strings.TrimSpace(sec)
		if len(sec) >= 4 {
			s = strings.ReplaceAll(s, sec, "[REDACTED]")
		}
	}
	// Also strip Telegram /bot<token>/ patterns defensively.
	for {
		idx := strings.Index(s, "/bot")
		if idx < 0 {
			break
		}
		rest := s[idx+4:]
		slash := strings.IndexByte(rest, '/')
		if slash < 10 {
			break
		}
		cand := rest[:slash]
		if !strings.Contains(cand, ":") || cand == "[REDACTED]" {
			break
		}
		s = s[:idx+4] + "[REDACTED]" + rest[slash:]
	}
	return s
}

func normalizeProxySpec(socksProxy string) (addr, user, pass string) {
	px := strings.TrimSpace(socksProxy)
	px = strings.TrimPrefix(px, "socks5h://")
	px = strings.TrimPrefix(px, "socks5://")
	if px == "" {
		return "", "", ""
	}
	if at := strings.LastIndex(px, "@"); at > 0 {
		creds := px[:at]
		addr = strings.TrimSpace(px[at+1:])
		if col := strings.IndexByte(creds, ':'); col >= 0 {
			user = creds[:col]
			pass = creds[col+1:]
		} else {
			user = creds
		}
		return addr, user, pass
	}
	return px, "", ""
}

// DialSOCKS5 connects through a SOCKS5 proxy (e.g. MControl Outbound 127.0.0.1:10808)
// using remote DNS resolution (ATYP=0x03) for hostnames and optional RFC 1929 auth.
func DialSOCKS5(ctx context.Context, proxyAddr, network, addr string) (net.Conn, error) {
	pAddr, pUser, pPass := normalizeProxySpec(proxyAddr)
	if pAddr == "" {
		return nil, errors.New("empty socks5 proxy address")
	}
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("invalid port: %s", portStr)
	}
	d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", pAddr)
	if err != nil {
		return nil, err
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	} else {
		_ = conn.SetDeadline(time.Now().Add(10 * time.Second))
	}

	methods := []byte{0x00}
	if pUser != "" || pPass != "" {
		methods = []byte{0x00, 0x02}
	}
	greet := append([]byte{0x05, byte(len(methods))}, methods...)
	if _, err := conn.Write(greet); err != nil {
		conn.Close()
		return nil, err
	}
	resp := make([]byte, 2)
	if _, err := io.ReadFull(conn, resp); err != nil || resp[0] != 0x05 {
		conn.Close()
		return nil, errors.New("socks5 greeting failed")
	}
	if resp[1] == 0x02 {
		if len(pUser) > 255 || len(pPass) > 255 {
			conn.Close()
			return nil, errors.New("socks5 credentials too long")
		}
		authReq := make([]byte, 0, 3+len(pUser)+len(pPass))
		authReq = append(authReq, 0x01, byte(len(pUser)))
		authReq = append(authReq, pUser...)
		authReq = append(authReq, byte(len(pPass)))
		authReq = append(authReq, pPass...)
		if _, err := conn.Write(authReq); err != nil {
			conn.Close()
			return nil, err
		}
		authResp := make([]byte, 2)
		if _, err := io.ReadFull(conn, authResp); err != nil || authResp[1] != 0x00 {
			conn.Close()
			return nil, errors.New("socks5 authentication failed")
		}
	} else if resp[1] != 0x00 {
		conn.Close()
		return nil, errors.New("socks5 no acceptable auth method")
	}

	req := make([]byte, 0, 7+len(host))
	req = append(req, 0x05, 0x01, 0x00)
	if ip := net.ParseIP(host); ip != nil {
		if ip4 := ip.To4(); ip4 != nil {
			req = append(req, 0x01)
			req = append(req, ip4...)
		} else {
			req = append(req, 0x04)
			req = append(req, ip.To16()...)
		}
	} else {
		if len(host) > 255 {
			conn.Close()
			return nil, errors.New("hostname too long")
		}
		req = append(req, 0x03, byte(len(host)))
		req = append(req, host...)
	}
	var pb [2]byte
	binary.BigEndian.PutUint16(pb[:], uint16(port))
	req = append(req, pb[0], pb[1])
	if _, err := conn.Write(req); err != nil {
		conn.Close()
		return nil, err
	}
	hdr := make([]byte, 4)
	if _, err := io.ReadFull(conn, hdr); err != nil {
		conn.Close()
		return nil, err
	}
	if hdr[1] != 0x00 {
		conn.Close()
		return nil, fmt.Errorf("socks5 connect failed (code %d)", hdr[1])
	}
	var skip int
	switch hdr[3] {
	case 0x01:
		skip = 4 + 2
	case 0x03:
		lb := make([]byte, 1)
		if _, err := io.ReadFull(conn, lb); err != nil {
			conn.Close()
			return nil, err
		}
		skip = int(lb[0]) + 2
	case 0x04:
		skip = 16 + 2
	}
	if skip > 0 {
		buf := make([]byte, skip)
		if _, err := io.ReadFull(conn, buf); err != nil {
			conn.Close()
			return nil, err
		}
	}
	_ = conn.SetDeadline(time.Time{})
	return conn, nil
}

func dialSafeDirect(ctx context.Context, network, addr string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, err
	}
	if ip := net.ParseIP(host); ip != nil {
		if IsPrivateOrLocalIP(ip) {
			return nil, errors.New("connection to private or local IP blocked")
		}
		d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
		return d.DialContext(ctx, network, addr)
	}
	addrs, err := net.DefaultResolver.LookupIPAddr(ctx, host)
	if err != nil {
		return nil, err
	}
	if len(addrs) == 0 {
		return nil, errors.New("no DNS records found")
	}
	var dialIP net.IP
	for _, a := range addrs {
		if IsPrivateOrLocalIP(a.IP) {
			return nil, errors.New("target resolved to private or local IP")
		}
		if dialIP == nil {
			dialIP = a.IP
		}
	}
	d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}
	return d.DialContext(ctx, network, net.JoinHostPort(dialIP.String(), port))
}

func getSharedTransport(socksProxy string, insecureTLS, blockPrivate bool) *http.Transport {
	px := strings.TrimSpace(socksProxy)
	px = strings.TrimPrefix(px, "socks5h://")
	px = strings.TrimPrefix(px, "socks5://")
	key := transportKey{proxy: px, insecureTLS: insecureTLS, blockPrivate: blockPrivate}

	trMu.RLock()
	if tr, ok := trPool[key]; ok {
		trMu.RUnlock()
		return tr
	}
	trMu.RUnlock()

	trMu.Lock()
	defer trMu.Unlock()
	if tr, ok := trPool[key]; ok {
		return tr
	}
	// Cap pool size defensively against arbitrary user-supplied proxy strings.
	if len(trPool) >= 64 {
		for k, old := range trPool {
			old.CloseIdleConnections()
			delete(trPool, k)
		}
	}
	tr := &http.Transport{
		TLSClientConfig:     &tls.Config{InsecureSkipVerify: insecureTLS},
		ForceAttemptHTTP2:   false,
		MaxIdleConns:        64,
		MaxIdleConnsPerHost: 16,
		IdleConnTimeout:     60 * time.Second,
		TLSHandshakeTimeout: 10 * time.Second,
	}
	if px != "" {
		tr.DialContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
			if blockPrivate {
				if h, _, err := net.SplitHostPort(addr); err == nil {
					lh := strings.ToLower(strings.TrimSpace(h))
					if lh == "localhost" || strings.HasSuffix(lh, ".localhost") || strings.HasSuffix(lh, ".local") || strings.HasSuffix(lh, ".internal") {
						return nil, errors.New("connection to local host blocked")
					}
					if ip := net.ParseIP(h); ip != nil && IsPrivateOrLocalIP(ip) {
						return nil, errors.New("connection to private or local IP blocked")
					}
				}
			}
			return DialSOCKS5(ctx, px, network, addr)
		}
	} else if blockPrivate {
		tr.DialContext = dialSafeDirect
	} else {
		tr.DialContext = (&net.Dialer{Timeout: 10 * time.Second, KeepAlive: 30 * time.Second}).DialContext
	}
	trPool[key] = tr
	return tr
}

// MakeHTTPClient returns an http.Client backed by a shared pooled http.Transport,
// optionally routed through a SOCKS5 proxy.
func MakeHTTPClient(timeout time.Duration, socksProxy string, insecureTLS bool) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: getSharedTransport(socksProxy, insecureTLS, false),
	}
}

// MakeSafeHTTPClient returns an SSRF-protected http.Client that blocks connections
// and redirects to loopback, private, link-local, and cloud-metadata addresses.
func MakeSafeHTTPClient(timeout time.Duration, socksProxy string, insecureTLS bool) *http.Client {
	return &http.Client{
		Timeout:   timeout,
		Transport: getSharedTransport(socksProxy, insecureTLS, true),
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return errors.New("too many redirects")
			}
			if _, err := ValidatePublicHTTPURL(req.URL.String()); err != nil {
				return fmt.Errorf("redirect blocked: %w", err)
			}
			return nil
		},
	}
}

// IsProxyReachable checks (with short caching) if a local SOCKS5 proxy port is listening.
func IsProxyReachable(socksProxy string) bool {
	pAddr, _, _ := normalizeProxySpec(socksProxy)
	if pAddr == "" {
		return false
	}
	now := time.Now()
	pxProbeMu.RLock()
	if ent, ok := pxProbeCache[pAddr]; ok && now.Before(ent.expAt) {
		pxProbeMu.RUnlock()
		return ent.ok
	}
	pxProbeMu.RUnlock()

	c, err := net.DialTimeout("tcp", pAddr, 350*time.Millisecond)
	ok := err == nil
	if ok {
		_ = c.Close()
	}
	ttl := 5 * time.Second
	if ok {
		ttl = 20 * time.Second
	}
	pxProbeMu.Lock()
	if len(pxProbeCache) > 64 {
		pxProbeCache = map[string]proxyProbeEntry{}
	}
	pxProbeCache[pAddr] = proxyProbeEntry{ok: ok, expAt: now.Add(ttl)}
	pxProbeMu.Unlock()
	return ok
}
