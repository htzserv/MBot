package xui

import (
	"encoding/base64"
	"encoding/json"
	"net/url"
	"strconv"
	"strings"
)

type InboundInfo struct {
	ID       int    `json:"id"`
	Tag      string `json:"tag"`
	Remark   string `json:"remark"`
	Protocol string `json:"protocol"`
	Port     int    `json:"port"`
	Enable   bool   `json:"enable"`
	Selected bool   `json:"selected"`
}

type ParsedConfig struct {
	Protocol string `json:"protocol"`
	UUID     string `json:"uuid,omitempty"`
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Network  string `json:"network"`
	Security string `json:"security"`
	Remark   string `json:"remark"`
}

// ValidatePanelURL enforces no trailing slash and valid http(s) scheme.
func ValidatePanelURL(raw string) (string, string) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", "panel URL is required"
	}
	if strings.HasSuffix(u, "/") {
		return "", "panel URL must NOT end with a trailing slash (/)"
	}
	if !strings.HasPrefix(strings.ToLower(u), "http://") && !strings.HasPrefix(strings.ToLower(u), "https://") {
		return "", "panel URL must start with http:// or https://"
	}
	pu, err := url.Parse(u)
	if err != nil || pu.Host == "" {
		return "", "invalid panel URL format"
	}
	return u, ""
}

// ExtractSubBaseURL extracts the base subscription prefix from a sample subscription URL.
// Example: https://sub.example.com:2096/sub/abc123def -> https://sub.example.com:2096/sub
func ExtractSubBaseURL(raw string) string {
	pu, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || pu.Scheme == "" || pu.Host == "" {
		return ""
	}
	origin := pu.Scheme + "://" + pu.Host
	p := strings.TrimRight(pu.Path, "/")
	if p == "" {
		return origin
	}
	parts := strings.Split(strings.TrimLeft(p, "/"), "/")
	if len(parts) >= 2 {
		return origin + "/" + strings.Join(parts[:len(parts)-1], "/")
	}
	if len(parts) == 1 && len(parts[0]) >= 16 {
		return origin
	}
	return origin + "/" + parts[0]
}

func decodeBase64Flexible(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	for _, enc := range []*base64.Encoding{base64.StdEncoding, base64.RawStdEncoding, base64.URLEncoding, base64.RawURLEncoding} {
		if b, err := enc.DecodeString(s); err == nil && len(b) > 0 {
			return string(b), true
		}
	}
	return "", false
}

// ParseVPNURI parses a vless://, vmess://, trojan://, ss://, or hy2:// URI.
func ParseVPNURI(uri string) *ParsedConfig {
	uri = strings.TrimSpace(uri)
	if uri == "" {
		return nil
	}
	low := strings.ToLower(uri)
	if strings.HasPrefix(low, "vmess://") {
		dec, ok := decodeBase64Flexible(uri[8:])
		if !ok {
			return nil
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(dec), &m); err != nil {
			return nil
		}
		port := 0
		switch v := m["port"].(type) {
		case float64:
			port = int(v)
		case string:
			port, _ = strconv.Atoi(v)
		}
		remark, _ := m["ps"].(string)
		host, _ := m["add"].(string)
		netw, _ := m["net"].(string)
		tlsMode, _ := m["tls"].(string)
		uid, _ := m["id"].(string)
		return &ParsedConfig{
			Protocol: "vmess",
			UUID:     strings.TrimSpace(uid),
			Host:     host,
			Port:     port,
			Network:  netw,
			Security: tlsMode,
			Remark:   strings.TrimSpace(remark),
		}
	}
	for _, pfx := range []string{"vless://", "trojan://", "ss://", "hysteria2://", "hy2://", "tuic://"} {
		if strings.HasPrefix(low, pfx) {
			proto := strings.TrimSuffix(pfx, "://")
			if proto == "ss" {
				proto = "shadowsocks"
			}
			if proto == "hy2" {
				proto = "hysteria2"
			}
			// Split off #fragment before url.Parse so raw '%' in remarks (e.g. "#50% Off") never breaks parsing
			rawNoFrag := uri
			rawFrag := ""
			if hi := strings.IndexByte(uri, '#'); hi >= 0 {
				rawNoFrag = uri[:hi]
				rawFrag = uri[hi+1:]
				if unesc, uerr := url.QueryUnescape(rawFrag); uerr == nil {
					rawFrag = unesc
				}
			}
			// Handle legacy Shadowsocks ss://base64(method:pass@host:port)#remark
			if proto == "shadowsocks" && !strings.Contains(rawNoFrag[len(pfx):], "@") {
				if dec, ok := decodeBase64Flexible(rawNoFrag[len(pfx):]); ok && strings.Contains(dec, "@") {
					rawNoFrag = "ss://" + dec
				}
			}
			pu, err := url.Parse(rawNoFrag)
			if err != nil {
				return nil
			}
			port, _ := strconv.Atoi(pu.Port())
			q := pu.Query()
			remark := rawFrag
			uid := ""
			if pu.User != nil {
				uid = strings.TrimSpace(pu.User.Username())
				if pwd, hasPwd := pu.User.Password(); hasPwd && proto == "shadowsocks" && pwd != "" {
					uid = strings.TrimSpace(pwd)
				} else if proto == "shadowsocks" && uid != "" && !strings.Contains(uid, ":") {
					if dec, ok := decodeBase64Flexible(uid); ok {
						if idx := strings.LastIndex(dec, ":"); idx >= 0 && idx+1 < len(dec) {
							uid = strings.TrimSpace(dec[idx+1:])
						}
					}
				}
			}
			return &ParsedConfig{
				Protocol: proto,
				UUID:     uid,
				Host:     pu.Hostname(),
				Port:     port,
				Network:  q.Get("type"),
				Security: q.Get("security"),
				Remark:   strings.TrimSpace(remark),
			}
		}
	}
	return nil
}

// ParseSampleBlock parses raw text containing URIs, Base64 subscriptions, or http(s) sub URLs.
func ParseSampleBlock(raw string) (subURLs []string, configs []ParsedConfig) {
	lines := strings.FieldsFunc(raw, func(r rune) bool { return r == '\n' || r == '\r' })
	seenURI := map[string]bool{}
	addURI := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" || seenURI[u] {
			return
		}
		if pc := ParseVPNURI(u); pc != nil {
			seenURI[u] = true
			configs = append(configs, *pc)
		}
	}
	seenSub := map[string]bool{}
	addSub := func(u string) {
		u = strings.TrimRight(strings.TrimSpace(u), "),.;]}>")
		if u != "" && !seenSub[strings.ToLower(u)] {
			seenSub[strings.ToLower(u)] = true
			subURLs = append(subURLs, u)
		}
	}
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		low := strings.ToLower(ln)
		if strings.HasPrefix(low, "http://") || strings.HasPrefix(low, "https://") {
			addSub(strings.Fields(ln)[0])
			continue
		}
		if pc := ParseVPNURI(ln); pc != nil {
			addURI(ln)
			continue
		}
		// Also scan inline tokens in forwarded messages (e.g. "لینک: https://.../sub/abc" or "vless://...")
		foundInline := false
		for _, tok := range strings.Fields(ln) {
			tLow := strings.ToLower(tok)
			if strings.HasPrefix(tLow, "http://") || strings.HasPrefix(tLow, "https://") {
				addSub(tok)
				foundInline = true
				continue
			}
			if ParseVPNURI(tok) != nil {
				addURI(tok)
				foundInline = true
			}
		}
		if foundInline {
			continue
		}
		if dec, ok := decodeBase64Flexible(ln); ok {
			for _, dl := range strings.FieldsFunc(dec, func(r rune) bool { return r == '\n' || r == '\r' }) {
				addURI(dl)
			}
		}
	}
	// Handle MIME-wrapped multi-line Base64 subscription payloads
	if len(configs) == 0 && len(subURLs) == 0 {
		joined := strings.Join(lines, "")
		if dec, ok := decodeBase64Flexible(joined); ok {
			for _, dl := range strings.FieldsFunc(dec, func(r rune) bool { return r == '\n' || r == '\r' }) {
				addURI(dl)
			}
		}
	}
	return subURLs, configs
}

// MatchInbounds marks live 3x-ui inbounds that match parsed sample configs by port, protocol, or remark.
func MatchInbounds(live []InboundInfo, parsed []ParsedConfig) []InboundInfo {
	if len(live) == 0 {
		return nil
	}
	ports := map[int]bool{}
	protos := map[string]bool{}
	remarks := []string{}
	for _, p := range parsed {
		if p.Port > 0 {
			ports[p.Port] = true
		}
		if p.Protocol != "" {
			protos[strings.ToLower(p.Protocol)] = true
		}
		if p.Remark != "" {
			remarks = append(remarks, strings.ToLower(p.Remark))
		}
	}
	out := make([]InboundInfo, len(live))
	matchedStrong := false
	for i, inb := range live {
		cp := inb
		hit := false
		if cp.Port > 0 && ports[cp.Port] {
			hit = true
		}
		if !hit && (cp.Remark != "" || cp.Tag != "") {
			lowRem := strings.ToLower(cp.Remark)
			lowTag := strings.ToLower(cp.Tag)
			for _, rm := range remarks {
				if (lowRem != "" && strings.Contains(rm, lowRem)) || (lowTag != "" && strings.Contains(rm, lowTag)) {
					hit = true
					break
				}
			}
		}
		cp.Selected = hit || len(parsed) == 0
		if cp.Selected {
			matchedStrong = true
		}
		out[i] = cp
	}
	// Fall back to protocol match only if no port/remark matched
	if !matchedStrong {
		matchedAny := false
		for i := range out {
			if out[i].Protocol != "" && protos[strings.ToLower(out[i].Protocol)] {
				out[i].Selected = true
				matchedAny = true
			}
		}
		if !matchedAny {
			for i := range out {
				out[i].Selected = out[i].Enable
			}
		}
	}
	return out
}
