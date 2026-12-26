package api

import (
	"crypto/rand"
	"crypto/subtle"
	"crypto/tls"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/smtp"
	"strings"
	"sync"
	"time"
)

type recoveryOTP struct {
	Code      string
	ExpiresAt time.Time
	SentAt    time.Time
	Fails     int
}

type recoveryFail struct {
	Count   int
	ResetAt time.Time
}

var (
	otpMu      sync.Mutex
	otpStore   = map[string]recoveryOTP{}
	secQFailMu sync.Mutex
	secQFail   = map[string]recoveryFail{}
)

func gen6DigitOTP() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(900000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()+100000), nil
}

func maskEmail(em string) string {
	parts := strings.Split(em, "@")
	if len(parts) != 2 || len(parts[0]) == 0 {
		return ""
	}
	u := parts[0]
	if len(u) <= 2 {
		return u[:1] + "***@" + parts[1]
	}
	return u[:2] + "***@" + parts[1]
}

func sendSMTPEmail(host string, port int, user, pass, from, to, subject, body string) error {
	if strings.TrimSpace(host) == "" || strings.TrimSpace(to) == "" {
		return fmt.Errorf("SMTP host or recipient email is not configured")
	}
	if port <= 0 {
		port = 587
	}
	if strings.TrimSpace(from) == "" {
		from = user
	}
	addr := fmt.Sprintf("%s:%d", strings.TrimSpace(host), port)
	sanitizeHdr := func(v string) string { return strings.NewReplacer("\r", "", "\n", "").Replace(strings.TrimSpace(v)) }
	from = sanitizeHdr(from)
	to = sanitizeHdr(to)
	msg := []byte(fmt.Sprintf("From: %s\r\nTo: %s\r\nSubject: %s\r\nMIME-Version: 1.0\r\nContent-Type: text/plain; charset=UTF-8\r\n\r\n%s\r\n",
		from, to, sanitizeHdr(subject), body))
	var auth smtp.Auth
	if strings.TrimSpace(user) != "" {
		auth = smtp.PlainAuth("", strings.TrimSpace(user), pass, strings.TrimSpace(host))
	}
	if port == 465 {
		conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 12 * time.Second}, "tcp", addr, &tls.Config{ServerName: strings.TrimSpace(host)})
		if err == nil {
			_ = conn.SetDeadline(time.Now().Add(25 * time.Second))
		}
		if err != nil {
			return err
		}
		c, err := smtp.NewClient(conn, strings.TrimSpace(host))
		if err != nil {
			_ = conn.Close()
			return err
		}
		defer c.Quit()
		if auth != nil {
			if err := c.Auth(auth); err != nil {
				return err
			}
		}
		if err := c.Mail(from); err != nil {
			return err
		}
		if err := c.Rcpt(to); err != nil {
			return err
		}
		wc, err := c.Data()
		if err != nil {
			return err
		}
		if _, err := wc.Write(msg); err != nil {
			_ = wc.Close()
			return err
		}
		return wc.Close()
	}
	// Timeout-bounded SMTP client for ports 587/25 with optional STARTTLS (replaces blocking smtp.SendMail)
	conn, err := net.DialTimeout("tcp", addr, 12*time.Second)
	if err != nil {
		return err
	}
	_ = conn.SetDeadline(time.Now().Add(25 * time.Second))
	c, err := smtp.NewClient(conn, strings.TrimSpace(host))
	if err != nil {
		_ = conn.Close()
		return err
	}
	defer c.Quit()
	if ok, _ := c.Extension("STARTTLS"); ok {
		if err := c.StartTLS(&tls.Config{ServerName: strings.TrimSpace(host)}); err != nil {
			return err
		}
	}
	if auth != nil {
		if err := c.Auth(auth); err != nil {
			return err
		}
	}
	if err := c.Mail(from); err != nil {
		return err
	}
	if err := c.Rcpt(to); err != nil {
		return err
	}
	wc, err := c.Data()
	if err != nil {
		return err
	}
	if _, err := wc.Write(msg); err != nil {
		_ = wc.Close()
		return err
	}
	return wc.Close()
}

// POST /api/auth/forgot/init — Returns available recovery methods & security questions for username
func (s *Server) handleForgotInit(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimit(clientIPKey(r)) {
		fail(w, http.StatusTooManyRequests, "تعداد تلاش‌ها زیاد است؛ لطفاً ۱۵ دقیقه صبر کنید")
		return
	}
	var req struct {
		Username string `json:"username"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	adm, err := s.store.GetAdminRecoveryInfo(req.Username)
	if err != nil {
		fail(w, http.StatusNotFound, "حساب کاربری با این نام یافت نشد")
		return
	}
	st := s.store.GetBotSettings(1)
	hasTG := adm.RecoveryTGID > 0 && st.BotEnabled && strings.TrimSpace(st.BotToken) != ""
	hasEmail := adm.RecoveryEmail != "" && strings.TrimSpace(st.SMTPHost) != ""
	writeJSON(w, 200, map[string]any{
		"ok":           true,
		"username":     adm.Username,
		"has_sec_q":    adm.HasSecQ,
		"sec_q1":       adm.SecQ1,
		"sec_q2":       adm.SecQ2,
		"has_telegram": hasTG,
		"has_email":    hasEmail,
		"masked_email": maskEmail(adm.RecoveryEmail),
	})
}

// POST /api/auth/forgot/send-otp — Sends 6-digit OTP via Telegram Bot or SMTP Email
func (s *Server) handleForgotSendOTP(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimit(clientIPKey(r)) {
		fail(w, http.StatusTooManyRequests, "تعداد تلاش‌ها زیاد است؛ لطفاً ۱۵ دقیقه صبر کنید")
		return
	}
	var req struct {
		Username string `json:"username"`
		Channel  string `json:"channel"` // "telegram" | "email"
	}
	if !readJSON(w, r, &req) {
		return
	}
	adm, err := s.store.GetAdminRecoveryInfo(req.Username)
	if err != nil {
		fail(w, http.StatusNotFound, "حساب کاربری یافت نشد")
		return
	}
	key := strings.ToLower(adm.Username)
	otpMu.Lock()
	if prev, exists := otpStore[key]; exists && time.Since(prev.SentAt) < 60*time.Second {
		otpMu.Unlock()
		fail(w, http.StatusTooManyRequests, "لطفاً ۶۰ ثانیه قبل از درخواست مجدد کد صبر کنید")
		return
	}
	// Prune expired OTP records opportunistically
	now := time.Now()
	if len(otpStore) > 128 {
		for k, v := range otpStore {
			if now.After(v.ExpiresAt) {
				delete(otpStore, k)
			}
		}
	}
	otpMu.Unlock()

	code, gerr := gen6DigitOTP()
	if gerr != nil {
		fail(w, 500, "خطا در تولید کد تایید")
		return
	}

	switch strings.ToLower(strings.TrimSpace(req.Channel)) {
	case "telegram":
		if adm.RecoveryTGID <= 0 {
			fail(w, 400, "آیدی تلگرام بازیابی برای این حساب تنظیم نشده است")
			return
		}
		st := s.store.GetBotSettings(1)
		if !st.BotEnabled || strings.TrimSpace(st.BotToken) == "" {
			fail(w, 400, "ربات مستر برای ارسال کد تلگرام فعال نیست")
			return
		}
		otpMu.Lock()
		otpStore[key] = recoveryOTP{Code: code, ExpiresAt: time.Now().Add(10 * time.Minute), SentAt: time.Now()}
		otpMu.Unlock()
		s.bots.SendMessage(1, adm.RecoveryTGID, fmt.Sprintf(
			"🔐 <b>کد بازیابی رمز عبور پنل MBot</b>\n────────────────────\n▪ نام کاربری: <code>%s</code>\n▪ کد تایید (معتبر تا ۱۰ دقیقه): <code>%s</code>",
			escapeHTML(adm.Username), code,
		))
		writeJSON(w, 200, map[string]any{"ok": true, "message": "کد ۶ رقمی بازیابی به تلگرام شما ارسال شد."})

	case "email":
		if adm.RecoveryEmail == "" {
			fail(w, 400, "ایمیل بازیابی برای این حساب تنظیم نشده است")
			return
		}
		st := s.store.GetBotSettings(1)
		body := fmt.Sprintf("MBot Password Recovery\n\nUsername: %s\nVerification Code (valid 10 minutes): %s\n", adm.Username, code)
		if err := sendSMTPEmail(st.SMTPHost, st.SMTPPort, st.SMTPUser, st.SMTPPass, st.SMTPFrom, adm.RecoveryEmail, "MBot Password Recovery Code", body); err != nil {
			fail(w, http.StatusBadGateway, "ارسال ایمیل ناموفق بود: "+err.Error())
			return
		}
		otpMu.Lock()
		otpStore[key] = recoveryOTP{Code: code, ExpiresAt: time.Now().Add(10 * time.Minute), SentAt: time.Now()}
		otpMu.Unlock()
		writeJSON(w, 200, map[string]any{"ok": true, "message": "کد ۶ رقمی بازیابی به ایمیل شما ارسال شد."})

	default:
		fail(w, 400, "کانال ارسال نامعتبر است (telegram یا email)")
	}
}

// POST /api/auth/forgot/reset — Verifies Security Questions OR OTP and sets new password
func (s *Server) handleForgotReset(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimit(clientIPKey(r)) {
		fail(w, http.StatusTooManyRequests, "تعداد تلاش‌ها زیاد است؛ لطفاً ۱۵ دقیقه صبر کنید")
		return
	}
	var req struct {
		Username    string `json:"username"`
		Method      string `json:"method"` // "questions" | "otp"
		Answer1     string `json:"answer1"`
		Answer2     string `json:"answer2"`
		OTPCode     string `json:"otp_code"`
		NewPassword string `json:"new_password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if len(req.NewPassword) < 6 {
		fail(w, 400, "رمز عبور جدید باید حداقل ۶ کاراکتر باشد")
		return
	}
	adm, err := s.store.GetAdminRecoveryInfo(req.Username)
	if err != nil {
		fail(w, 404, "حساب کاربری یافت نشد")
		return
	}

	switch strings.ToLower(strings.TrimSpace(req.Method)) {
	case "questions":
		key := strings.ToLower(adm.Username)
		// Pre-increment attempt counter atomically before bcrypt to close TOCTOU brute-force race
		secQFailMu.Lock()
		now := time.Now()
		if len(secQFail) > 256 {
			for k, v := range secQFail {
				if now.After(v.ResetAt) {
					delete(secQFail, k)
				}
			}
		}
		fr := secQFail[key]
		if now.After(fr.ResetAt) {
			fr = recoveryFail{ResetAt: now.Add(15 * time.Minute)}
		}
		if fr.Count >= 5 {
			secQFailMu.Unlock()
			fail(w, http.StatusTooManyRequests, "تعداد تلاش‌های اشتباه زیاد است؛ لطفاً ۱۵ دقیقه صبر کنید")
			return
		}
		fr.Count++
		secQFail[key] = fr
		secQFailMu.Unlock()
		if !s.store.VerifyAdminSecurityAnswers(adm.Username, req.Answer1, req.Answer2) {
			fail(w, http.StatusUnauthorized, "پاسخ سوالات امنیتی اشتباه است")
			return
		}
		secQFailMu.Lock()
		delete(secQFail, key)
		secQFailMu.Unlock()
	case "otp":
		key := strings.ToLower(adm.Username)
		otpMu.Lock()
		rec, ok := otpStore[key]
		gotCode := []byte(strings.TrimSpace(req.OTPCode))
		if ok && time.Now().Before(rec.ExpiresAt) && len(gotCode) == len(rec.Code) && subtle.ConstantTimeCompare(gotCode, []byte(rec.Code)) == 1 {
			delete(otpStore, key)
			otpMu.Unlock()
		} else {
			if ok {
				rec.Fails++
				if rec.Fails >= 5 || time.Now().After(rec.ExpiresAt) {
					delete(otpStore, key)
				} else {
					otpStore[key] = rec
				}
			}
			otpMu.Unlock()
			fail(w, http.StatusUnauthorized, "کد تایید اشتباه یا منقضی شده است")
			return
		}
	default:
		fail(w, 400, "روش بازیابی نامعتبر است")
		return
	}

	if err := s.store.UpdateAdminPassword(adm.Username, req.NewPassword); err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.store.AddAuditLog(1, adm.Username, "auth.password_reset", "Password reset via "+req.Method, r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "رمز عبور با موفقیت تغییر یافت! اکنون می‌توانید وارد شوید."})
}

// GET /api/account/recovery — Returns current admin's recovery profile + SMTP config (for superadmin)
func (s *Server) handleGetAccountRecovery(w http.ResponseWriter, r *http.Request) {
	user := r.Header.Get("X-MB-User")
	adm, err := s.store.GetAdminRecoveryInfo(user)
	if err != nil {
		fail(w, 404, "account not found")
		return
	}
	resp := map[string]any{
		"ok":             true,
		"username":       adm.Username,
		"recovery_email": adm.RecoveryEmail,
		"recovery_tg_id": adm.RecoveryTGID,
		"sec_q1":         adm.SecQ1,
		"sec_q2":         adm.SecQ2,
		"has_sec_q":      adm.HasSecQ,
	}
	if r.Header.Get("X-MB-Role") == "superadmin" {
		st := s.store.GetBotSettings(1)
		resp["smtp_host"] = st.SMTPHost
		resp["smtp_port"] = st.SMTPPort
		resp["smtp_user"] = st.SMTPUser
		resp["has_smtp_pass"] = st.SMTPPass != ""
		resp["smtp_from"] = st.SMTPFrom
	}
	writeJSON(w, 200, resp)
}

// POST /api/account/recovery — Updates current admin's recovery email, Telegram ID, 2 security questions & SMTP
func (s *Server) handleSaveAccountRecovery(w http.ResponseWriter, r *http.Request) {
	user := r.Header.Get("X-MB-User")
	var req struct {
		RecoveryEmail string `json:"recovery_email"`
		RecoveryTGID  int64  `json:"recovery_tg_id"`
		SecQ1         string `json:"sec_q1"`
		SecA1         string `json:"sec_a1"`
		SecQ2         string `json:"sec_q2"`
		SecA2         string `json:"sec_a2"`
		SMTPHost      string `json:"smtp_host"`
		SMTPPort      int    `json:"smtp_port"`
		SMTPUser      string `json:"smtp_user"`
		SMTPPass      string `json:"smtp_pass"`
		SMTPFrom      string `json:"smtp_from"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.store.UpdateAdminRecovery(user, req.RecoveryEmail, req.RecoveryTGID, req.SecQ1, req.SecA1, req.SecQ2, req.SecA2); err != nil {
		fail(w, 400, err.Error())
		return
	}
	if r.Header.Get("X-MB-Role") == "superadmin" && (req.SMTPHost != "" || req.SMTPUser != "" || req.SMTPFrom != "") {
		st := s.store.GetBotSettings(1)
		st.SMTPHost = strings.TrimSpace(req.SMTPHost)
		st.SMTPPort = req.SMTPPort
		st.SMTPUser = strings.TrimSpace(req.SMTPUser)
		if req.SMTPPass != "" {
			st.SMTPPass = req.SMTPPass
		}
		st.SMTPFrom = strings.TrimSpace(req.SMTPFrom)
		_ = s.store.SaveBotSettings(1, st)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "تنظیمات بازیابی حساب و سوالات امنیتی ذخیره شد."})
}
