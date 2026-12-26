package api

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"log"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

var (
	validSSLDomainRe = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?(\.[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?)+$`)
	validSSLEmailRe  = regexp.MustCompile(`^[a-zA-Z0-9._%+\-]+@[a-zA-Z0-9.\-]+\.[a-zA-Z]{2,}$`)
	safeSSLFileRe    = regexp.MustCompile(`[^a-zA-Z0-9.-]+`)
)

func (s *Server) sslPaths() (string, string) {
	dir := s.store.DataDir()
	return filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
}

func (s *Server) buildHTTPSURL(domain string) string {
	domain = strings.TrimSpace(domain)
	if domain == "" {
		return ""
	}
	if s.listenPort == "" || s.listenPort == "443" {
		return "https://" + domain
	}
	return "https://" + domain + ":" + s.listenPort
}

func parseCertInfo(certPath string) map[string]any {
	out := map[string]any{
		"has_cert": false,
	}
	b, err := os.ReadFile(certPath)
	if err != nil || len(b) == 0 {
		return out
	}
	block, _ := pem.Decode(b)
	if block == nil {
		return out
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return out
	}
	daysLeft := int(time.Until(cert.NotAfter).Hours() / 24)
	sans := append([]string{}, cert.DNSNames...)
	for _, ip := range cert.IPAddresses {
		sans = append(sans, ip.String())
	}
	domain := cert.Subject.CommonName
	if len(cert.DNSNames) > 0 {
		domain = cert.DNSNames[0]
	}
	out["has_cert"] = true
	out["domain"] = domain
	out["issuer"] = cert.Issuer.CommonName
	out["not_before"] = cert.NotBefore.Format("2006-01-02")
	out["not_after"] = cert.NotAfter.Format("2006-01-02")
	out["days_left"] = daysLeft
	out["sans"] = sans
	return out
}

func (s *Server) scheduleRestart(delay time.Duration) {
	go func() {
		time.Sleep(delay)
		if s.onRestart != nil {
			s.onRestart()
		}
	}()
}

func (s *Server) handleSSLStatus(w http.ResponseWriter, r *http.Request) {
	certPath, keyPath := s.sslPaths()
	_, e1 := os.Stat(certPath)
	_, e2 := os.Stat(keyPath)
	info := parseCertInfo(certPath)
	st := s.store.GetSettings()
	savedDom := s.store.GetSettingRaw("ssl_domain")
	if savedDom == "" {
		if d, ok := info["domain"].(string); ok {
			savedDom = d
		}
	}
	writeJSON(w, 200, map[string]any{
		"ok":          true,
		"enabled":     e1 == nil && e2 == nil && info["has_cert"] == true,
		"serving_tls": s.useTLS,
		"listen_port": s.listenPort,
		"domain":      savedDom,
		"email":       s.store.GetSettingRaw("ssl_email"),
		"public_url":  st.PublicURL,
		"https_url":   s.buildHTTPSURL(savedDom),
		"cert_path":   certPath,
		"key_path":    keyPath,
		"cert":        info,
	})
}

func (s *Server) issueLetsEncrypt(ctx context.Context, domain, email string) (string, error) {
	domain = strings.ToLower(strings.TrimSpace(domain))
	email = strings.TrimSpace(email)
	if !validSSLDomainRe.MatchString(domain) {
		return "", fmt.Errorf("invalid SSL domain")
	}
	if !validSSLEmailRe.MatchString(email) {
		return "", fmt.Errorf("invalid SSL email address")
	}
	certPath, keyPath := s.sslPaths()

	certbotBin, err := exec.LookPath("certbot")
	if err != nil {
		return "", fmt.Errorf("certbot روی سرور نصب نیست؛ لطفاً ابتدا با دستور apt install -y certbot آن را نصب کنید (اجرای خودکار اسکریپت از اینترنت برای امنیت غیرفعال شده است)")
	}
	args := []string{
		"certonly", "--standalone", "--non-interactive", "--agree-tos",
		"--email", email, "-d", domain, "--keep-until-expiring", "--preferred-challenges", "http",
	}
	outBytes, err := exec.CommandContext(ctx, certbotBin, args...).CombinedOutput()
	out := strings.TrimSpace(string(outBytes))
	if err != nil {
		return out, err
	}
	leLive := filepath.Join("/etc/letsencrypt/live", domain)
	if !strings.HasPrefix(filepath.Clean(leLive), "/etc/letsencrypt/live/") {
		return out, fmt.Errorf("unsafe certificate path")
	}
	crtBytes, err := os.ReadFile(filepath.Join(leLive, "fullchain.pem"))
	if err != nil {
		return out, fmt.Errorf("cannot read issued fullchain.pem: %w", err)
	}
	keyBytes, err := os.ReadFile(filepath.Join(leLive, "privkey.pem"))
	if err != nil {
		return out, fmt.Errorf("cannot read issued privkey.pem: %w", err)
	}
	if _, kerr := tls.X509KeyPair(crtBytes, keyBytes); kerr != nil {
		return out, fmt.Errorf("issued certificate failed verification: %w", kerr)
	}
	if err := atomicWriteFile(certPath, crtBytes, 0600); err != nil {
		return out, err
	}
	if err := atomicWriteFile(keyPath, keyBytes, 0600); err != nil {
		return out, err
	}
	return out, nil
}

func atomicWriteFile(path string, data []byte, perm os.FileMode) error {
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, data, perm); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// POST /api/ssl/acme — Issue real Let's Encrypt SSL via HTTP-01 (port 80)
func (s *Server) handleSSLACME(w http.ResponseWriter, r *http.Request) {
	s.sslMu.Lock()
	defer s.sslMu.Unlock()
	var req struct {
		Domain string `json:"domain"`
		Email  string `json:"email"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	domain := strings.ToLower(strings.TrimSpace(req.Domain))
	domain = strings.TrimPrefix(strings.TrimPrefix(domain, "https://"), "http://")
	domain = strings.Split(strings.Split(domain, "/")[0], ":")[0]
	if !validSSLDomainRe.MatchString(domain) {
		fail(w, http.StatusBadRequest, "لطفاً یک دامنه معتبر وارد کنید (مثلاً bot.example.com)")
		return
	}
	email := strings.TrimSpace(req.Email)
	if email == "" {
		email = "admin@" + domain
	}
	if !validSSLEmailRe.MatchString(email) {
		fail(w, http.StatusBadRequest, "لطفاً یک آدرس ایمیل معتبر وارد کنید")
		return
	}

	log.Printf("[ssl] issuing Let's Encrypt certificate for %s (requested by %s)", domain, r.Header.Get("X-MB-User"))
	ctx, cancel := context.WithTimeout(r.Context(), 180*time.Second)
	defer cancel()
	out, err := s.issueLetsEncrypt(ctx, domain, email)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{
			"ok":     false,
			"error":  "صدور گواهی SSL ناموفق بود (" + err.Error() + ")",
			"output": out,
		})
		return
	}

	_ = s.store.SetSettingRaw("ssl_domain", domain)
	_ = s.store.SetSettingRaw("ssl_email", email)
	st := s.store.GetSettings()
	httpsURL := s.buildHTTPSURL(domain)
	st.PublicURL = httpsURL
	_ = s.store.SaveSettings(st)
	s.store.AddAuditLog(1, r.Header.Get("X-MB-User"), "ssl.acme", "Issued LE cert for "+domain, r.RemoteAddr)

	writeJSON(w, 200, map[string]any{
		"ok":        true,
		"domain":    domain,
		"https_url": httpsURL,
		"output":    out,
		"message":   "گواهی Let's Encrypt برای " + domain + " صادر شد! سرویس روی HTTPS ریستارت می‌شود...",
	})
	s.scheduleRestart(1500 * time.Millisecond)
}

// POST /api/ssl/renew — Renew active Let's Encrypt certificate
func (s *Server) handleSSLRenew(w http.ResponseWriter, r *http.Request) {
	s.sslMu.Lock()
	defer s.sslMu.Unlock()
	domain := strings.ToLower(strings.TrimSpace(s.store.GetSettingRaw("ssl_domain")))
	email := strings.TrimSpace(s.store.GetSettingRaw("ssl_email"))
	if !validSSLDomainRe.MatchString(domain) {
		fail(w, http.StatusBadRequest, "هیچ دامنه معتبری برای تمدید ثبت نشده است")
		return
	}
	if email == "" {
		email = "admin@" + domain
	}
	if !validSSLEmailRe.MatchString(email) {
		fail(w, http.StatusBadRequest, "ایمیل ثبت‌شده برای تمدید نامعتبر است")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 180*time.Second)
	defer cancel()
	out, err := s.issueLetsEncrypt(ctx, domain, email)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"ok": false, "error": "تمدید گواهی ناموفق بود", "output": out})
		return
	}
	s.store.AddAuditLog(1, r.Header.Get("X-MB-User"), "ssl.renew", "Renewed LE cert for "+domain, r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "output": out, "message": "گواهی SSL تمدید شد! در حال ریستارت سرویس..."})
	s.scheduleRestart(1500 * time.Millisecond)
}

// POST /api/ssl/custom — Install custom PEM certificate OR generate Self-Signed ECDSA cert
func (s *Server) handleSSLCustom(w http.ResponseWriter, r *http.Request) {
	s.sslMu.Lock()
	defer s.sslMu.Unlock()
	var req struct {
		Mode   string `json:"mode"` // "custom" | "selfsigned"
		Domain string `json:"domain"`
		Cert   string `json:"cert"`
		Key    string `json:"key"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	certPath, keyPath := s.sslPaths()
	var certPEM, keyPEM []byte

	if req.Mode == "selfsigned" {
		priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		serial, _ := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
		host := strings.TrimSpace(req.Domain)
		cn := "MBot Panel"
		if host != "" {
			cn = host
		}
		tmpl := x509.Certificate{
			SerialNumber: serial,
			Subject:      pkix.Name{CommonName: cn},
			NotBefore:    time.Now().Add(-time.Hour),
			NotAfter:     time.Now().Add(397 * 24 * time.Hour),
			KeyUsage:     x509.KeyUsageDigitalSignature,
			ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		}
		if ip := net.ParseIP(host); ip != nil {
			tmpl.IPAddresses = append(tmpl.IPAddresses, ip)
		} else if host != "" {
			tmpl.DNSNames = append(tmpl.DNSNames, host)
		}
		der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &priv.PublicKey, priv)
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		keyDER, err := x509.MarshalECPrivateKey(priv)
		if err != nil {
			fail(w, 500, err.Error())
			return
		}
		certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
	} else {
		certPEM = []byte(strings.TrimSpace(req.Cert))
		keyPEM = []byte(strings.TrimSpace(req.Key))
		if len(certPEM) == 0 || len(keyPEM) == 0 {
			fail(w, http.StatusBadRequest, "هر دو فایل Certificate (PEM) و Private Key (PEM) الزامی هستند")
			return
		}
		if _, err := tls.X509KeyPair(certPEM, keyPEM); err != nil {
			fail(w, http.StatusBadRequest, "جفت گواهی و کلید خصوصی نامعتبر است: "+err.Error())
			return
		}
	}

	if err := atomicWriteFile(certPath, certPEM, 0600); err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := atomicWriteFile(keyPath, keyPEM, 0600); err != nil {
		fail(w, 500, err.Error())
		return
	}
	dom := strings.ToLower(strings.TrimSpace(req.Domain))
	if dom == "" {
		if d, ok := parseCertInfo(certPath)["domain"].(string); ok {
			dom = strings.ToLower(strings.TrimSpace(d))
		}
	}
	if validSSLDomainRe.MatchString(dom) {
		_ = s.store.SetSettingRaw("ssl_domain", dom)
		st := s.store.GetSettings()
		st.PublicURL = s.buildHTTPSURL(dom)
		_ = s.store.SaveSettings(st)
	}
	s.store.AddAuditLog(1, r.Header.Get("X-MB-User"), "ssl.custom", "Installed "+req.Mode+" SSL cert ("+dom+")", r.RemoteAddr)

	writeJSON(w, 200, map[string]any{
		"ok":        true,
		"https_url": s.buildHTTPSURL(dom),
		"message":   "گواهی SSL نصب و HTTPS فعال شد! سرویس در حال ریستارت است...",
	})
	s.scheduleRestart(1200 * time.Millisecond)
}

// DELETE /api/ssl — Remove TLS files and revert to HTTP
func (s *Server) handleSSLDisable(w http.ResponseWriter, r *http.Request) {
	certPath, keyPath := s.sslPaths()
	_ = os.Remove(certPath)
	_ = os.Remove(keyPath)
	st := s.store.GetSettings()
	if strings.HasPrefix(st.PublicURL, "https://") {
		st.PublicURL = "http://" + strings.TrimPrefix(st.PublicURL, "https://")
		_ = s.store.SaveSettings(st)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "گواهی SSL حذف شد. سرویس روی HTTP ریستارت می‌شود..."})
	s.scheduleRestart(1200 * time.Millisecond)
}

// GET /api/ssl/download — Download fullchain.pem + privkey.pem as ZIP
func (s *Server) handleSSLDownload(w http.ResponseWriter, r *http.Request) {
	certPath, keyPath := s.sslPaths()
	cb, e1 := os.ReadFile(certPath)
	kb, e2 := os.ReadFile(keyPath)
	if e1 != nil || e2 != nil {
		fail(w, http.StatusNotFound, "فایل‌های گواهی SSL روی سرور یافت نشد")
		return
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	if f, err := zw.Create("fullchain.pem"); err == nil {
		_, _ = f.Write(cb)
	}
	if f, err := zw.Create("privkey.pem"); err == nil {
		_, _ = f.Write(kb)
	}
	_ = zw.Close()
	dom := s.store.GetSettingRaw("ssl_domain")
	if dom == "" {
		dom = "mbot"
	}
	w.Header().Set("Content-Type", "application/zip")
	safeDom := safeSSLFileRe.ReplaceAllString(dom, "_")
	if safeDom == "" {
		safeDom = "mbot"
	}
	s.store.AddAuditLog(1, r.Header.Get("X-MB-User"), "ssl.download", "Downloaded SSL cert bundle", r.RemoteAddr)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=ssl-%s.zip", safeDom))
	_, _ = w.Write(buf.Bytes())
}
