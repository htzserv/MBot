package api

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/qrgen"
	"github.com/htzserv/MBot/internal/updater"
)

func (s *Server) botWelcomePhotoPath(botID int64) string {
	p := filepath.Join(s.store.DataDir(), fmt.Sprintf("welcome_banner_%d.img", botID))
	if _, err := os.Stat(p); err == nil {
		return p
	}
	if botID == 1 {
		p2 := filepath.Join(s.store.DataDir(), "welcome_banner.img")
		if _, err := os.Stat(p2); err == nil {
			return p2
		}
	}
	return p
}

func (s *Server) botQRBgPath(botID int64) string {
	p := filepath.Join(s.store.DataDir(), fmt.Sprintf("qr_bg_%d.img", botID))
	if _, err := os.Stat(p); err == nil {
		return p
	}
	if botID == 1 {
		p2 := filepath.Join(s.store.DataDir(), "qr_bg.img")
		if _, err := os.Stat(p2); err == nil {
			return p2
		}
	}
	return p
}

func redactSettingsForRole(st db.Settings, role string) db.Settings {
	if role != "superadmin" {
		st.SMTPPass = ""
		st.UpdaterToken = ""
		st.MControlToken = ""
		st.MLicenseBundle = ""
	}
	if role != "superadmin" && role != "bot_admin" {
		st.BotToken = ""
		st.NOWPaymentsAPIKey = ""
		st.NOWPaymentsIPNSecret = ""
		st.SMSWebhookKey = ""
		st.MLicenseAPIKey = ""
		st.MLicenseWebhookSecret = ""
	}
	return st
}

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	role := r.Header.Get("X-MB-Role")
	st := redactSettingsForRole(s.store.GetBotSettings(botID), role)
	_, photoErr := os.Stat(s.botWelcomePhotoPath(botID))
	_, qrErr := os.Stat(s.botQRBgPath(botID))
	writeJSON(w, 200, map[string]any{
		"ok":                true,
		"bot_id":            botID,
		"settings":          st,
		"bot":               s.bots.Status(botID),
		"proxy_alive":       netutil.IsProxyReachable(st.SocksProxy),
		"has_welcome_photo": photoErr == nil,
		"has_qr_bg":         qrErr == nil,
	})
}

func (s *Server) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	prev := s.store.GetBotSettings(botID)
	// Decode ON TOP OF existing settings so partial updates never wipe omitted fields.
	rawBody, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
	if err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "invalid request body"})
		return
	}
	st := prev
	var rawKeys map[string]json.RawMessage
	if json.Unmarshal(rawBody, &rawKeys) == nil {
		if _, has := rawKeys["button_emojis"]; has {
			st.ButtonEmojis = nil
		}
		if _, has := rawKeys["button_styles"]; has {
			st.ButtonStyles = nil
		}
		if _, has := rawKeys["button_labels"]; has {
			st.ButtonLabels = nil
		}
		if _, has := rawKeys["button_full_width"]; has {
			st.ButtonFullWidth = nil
		}
		if _, has := rawKeys["service_card_order"]; has {
			st.ServiceCardOrder = nil
		}
		if _, has := rawKeys["user_categories"]; has {
			st.UserCategories = nil
		}
	}
	if err := json.Unmarshal(rawBody, &st); err != nil {
		writeJSON(w, 400, map[string]any{"ok": false, "error": "invalid JSON: " + err.Error()})
		return
	}
	if strings.TrimSpace(st.SMSWebhookKey) == "" {
		st.SMSWebhookKey = prev.SMSWebhookKey
	}
	if strings.TrimSpace(st.MLicenseAPIKey) == "" {
		st.MLicenseAPIKey = prev.MLicenseAPIKey
	}
	if strings.TrimSpace(st.MLicenseWebhookSecret) == "" {
		st.MLicenseWebhookSecret = prev.MLicenseWebhookSecret
	}
	if strings.TrimSpace(st.MLicenseBundle) == "" {
		st.MLicenseBundle = prev.MLicenseBundle
	}
	if strings.TrimSpace(st.BotToken) == "" {
		st.BotToken = prev.BotToken
	}
	if strings.TrimSpace(st.NOWPaymentsAPIKey) == "" {
		st.NOWPaymentsAPIKey = prev.NOWPaymentsAPIKey
	}
	if strings.TrimSpace(st.NOWPaymentsIPNSecret) == "" {
		st.NOWPaymentsIPNSecret = prev.NOWPaymentsIPNSecret
	}
	if strings.TrimSpace(st.MControlToken) == "" {
		st.MControlToken = prev.MControlToken
	}
	if strings.TrimSpace(st.BotToken) != "" && strings.TrimSpace(prev.BotToken) == "" && !st.BotEnabled {
		st.BotEnabled = true
	}
	if r.Header.Get("X-MB-Role") != "superadmin" {
		// Prevent non-superadmin bot_admin from escalating privileges or hijacking global/system secrets & URLs.
		st.AdminIDs = prev.AdminIDs
		st.SMTPHost = prev.SMTPHost
		st.SMTPPort = prev.SMTPPort
		st.SMTPUser = prev.SMTPUser
		st.SMTPPass = prev.SMTPPass
		st.SMTPFrom = prev.SMTPFrom
		st.UpdaterRepo = prev.UpdaterRepo
		st.UpdaterToken = prev.UpdaterToken
		st.UseProxyGitHub = prev.UseProxyGitHub
		st.SocksProxy = prev.SocksProxy
		st.MControlURL = prev.MControlURL
		st.MControlToken = prev.MControlToken
		st.MLicenseBundle = prev.MLicenseBundle
		if strings.TrimSpace(st.MLicenseURL) != strings.TrimSpace(prev.MLicenseURL) && strings.TrimSpace(st.MLicenseAPIKey) == strings.TrimSpace(prev.MLicenseAPIKey) {
			// Prevent redirecting stored MLicenseAPIKey to a different host
			st.MLicenseURL = prev.MLicenseURL
		}
	} else {
		if strings.TrimSpace(st.AdminIDs) == "" {
			st.AdminIDs = prev.AdminIDs
		}
		if strings.TrimSpace(st.SMTPHost) == "" {
			st.SMTPHost = prev.SMTPHost
			st.SMTPPort = prev.SMTPPort
			st.SMTPUser = prev.SMTPUser
			st.SMTPPass = prev.SMTPPass
			st.SMTPFrom = prev.SMTPFrom
		} else if strings.TrimSpace(st.SMTPPass) == "" {
			st.SMTPPass = prev.SMTPPass
		}
		if strings.TrimSpace(st.UpdaterRepo) == "" {
			st.UpdaterRepo = prev.UpdaterRepo
		}
		if strings.TrimSpace(st.UpdaterToken) == "" {
			st.UpdaterToken = prev.UpdaterToken
		}
	}
	if st.UsernameRandLen < 3 || st.UsernameRandLen > 12 {
		st.UsernameRandLen = 4
	}
	if st.AdminUsernameRandLen < 3 || st.AdminUsernameRandLen > 12 {
		st.AdminUsernameRandLen = 4
	}
	if err := s.store.SaveBotSettings(botID, st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.bots.ReloadBot(botID)
	s.bots.SyncCommandsAsync(botID)
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "settings.save", fmt.Sprintf("Updated settings for Bot#%d", botID), r.RemoteAddr)
	fresh := redactSettingsForRole(s.store.GetBotSettings(botID), r.Header.Get("X-MB-Role"))
	writeJSON(w, 200, map[string]any{"ok": true, "message": "تنظیمات ذخیره و اعمال شد.", "settings": fresh})
}

func (s *Server) handleBotPushMenu(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	var req struct {
		Scope  string `json:"scope"`
		ChatID int64  `json:"chat_id"`
	}
	if !readOptionalJSON(w, r, &req) {
		return
	}
	chatID := req.ChatID
	if chatID <= 0 {
		u := strings.TrimSpace(r.Header.Get("X-MB-User"))
		if strings.HasPrefix(u, "tg:") {
			if tid, err := strconv.ParseInt(strings.TrimPrefix(u, "tg:"), 10, 64); err == nil && tid > 0 {
				chatID = tid
			}
		}
	}
	if err := s.bots.PushMenuPreview(botID, chatID, req.Scope); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "منوی جدید به چت تلگرام ارسال شد."})
}

func (s *Server) handleBotRemoveKeyboard(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	var req struct {
		ChatID   int64 `json:"chat_id"`
		AllUsers bool  `json:"all_users"`
	}
	if !readOptionalJSON(w, r, &req) {
		return
	}
	if req.AllUsers {
		cnt, err := s.bots.RemoveKeyboardForAll(botID)
		if err != nil {
			fail(w, 400, err.Error())
			return
		}
		writeJSON(w, 200, map[string]any{
			"ok":      true,
			"count":   cnt,
			"message": fmt.Sprintf("درخواست بستن کیبورد پایین برای %d کاربر/ادمین در صف ارسال قرار گرفت.", cnt),
		})
		return
	}
	chatID := req.ChatID
	if chatID <= 0 {
		u := strings.TrimSpace(r.Header.Get("X-MB-User"))
		if strings.HasPrefix(u, "tg:") {
			if tid, err := strconv.ParseInt(strings.TrimPrefix(u, "tg:"), 10, 64); err == nil && tid > 0 {
				chatID = tid
			}
		}
	}
	if err := s.bots.RemoveKeyboardForChat(botID, chatID); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "کیبورد پایین در تلگرام بسته شد."})
}

func (s *Server) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		CurrentPassword string `json:"current_password"`
		NewPassword     string `json:"new_password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	user := r.Header.Get("X-MB-User")
	if _, _, _, ok := s.store.VerifyAdmin(user, req.CurrentPassword); !ok {
		fail(w, 400, "current password is incorrect")
		return
	}
	if err := s.store.UpdateAdminPassword(user, req.NewPassword); err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.store.AddAuditLog(1, user, "auth.password_change", "Admin changed own password", r.RemoteAddr)
	ver, role, botID, _ := s.store.AdminTokenInfo(user)
	writeJSON(w, 200, map[string]any{"ok": true, "token": s.signToken(user, role, botID, ver), "message": "Password updated."})
}

func (s *Server) handleUpdaterSaveConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Repo  string `json:"repo"`
		Token string `json:"token"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	st := s.store.GetBotSettings(1)
	if repo := strings.TrimSpace(req.Repo); repo != "" {
		if !updater.IsValidRepo(repo) {
			fail(w, 400, "invalid GitHub repository format (expected owner/repo)")
			return
		}
		st.UpdaterRepo = repo
	}
	if req.Token != "__KEEP__" {
		st.UpdaterToken = strings.TrimSpace(req.Token)
	}
	if err := s.store.SaveBotSettings(1, st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.store.AddAuditLog(1, r.Header.Get("X-MB-User"), "updater.config", "Repo="+st.UpdaterRepo, r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "repo": st.UpdaterRepo, "has_token": st.UpdaterToken != ""})
}

func (s *Server) handleUpdaterCheck(w http.ResponseWriter, r *http.Request) {
	st := s.store.GetBotSettings(1)
	px := ""
	if st.UseProxyGitHub && netutil.IsProxyReachable(st.SocksProxy) {
		px = st.SocksProxy
	}
	info := updater.CheckGitHub(st.UpdaterRepo, st.UpdaterToken, px)
	writeJSON(w, 200, map[string]any{"ok": true, "release": info})
}

func (s *Server) handleUpdaterGitHub(w http.ResponseWriter, r *http.Request) {
	var req struct {
		DownloadURL string `json:"download_url"`
		SHA256URL   string `json:"sha256_url"`
	}
	if !readOptionalJSON(w, r, &req) {
		return
	}
	st := s.store.GetBotSettings(1)
	px := ""
	if st.UseProxyGitHub && netutil.IsProxyReachable(st.SocksProxy) {
		px = st.SocksProxy
	}
	// Always resolve release URLs server-side from configured st.UpdaterRepo (prevents arbitrary repo/SSRF injection)
	info := updater.CheckGitHub(st.UpdaterRepo, st.UpdaterToken, px)
	if info.Error != "" {
		fail(w, http.StatusBadGateway, info.Error)
		return
	}
	if info.DownloadURL == "" || info.SHA256URL == "" {
		fail(w, 400, "no downloadable release binary/checksum found for linux/"+info.Arch)
		return
	}
	if err := updater.InstallFromGitHub(info.DownloadURL, info.SHA256URL, st.UpdaterToken, px); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.store.AddAuditLog(1, r.Header.Get("X-MB-User"), "updater.github", "Installed "+info.LatestTag+" from "+st.UpdaterRepo, r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Update installed! Restarting MBot service..."})
	go func() {
		time.Sleep(1200 * time.Millisecond)
		if s.onRestart != nil {
			s.onRestart()
		}
	}()
}

func (s *Server) handleUpdaterUpload(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, 120<<20)
	if err := r.ParseMultipartForm(32 << 20); err != nil {
		fail(w, 400, "failed to parse upload")
		return
	}
	f, _, err := r.FormFile("file")
	if err != nil {
		fail(w, 400, "file field is required")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 120<<20+1))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if len(data) > 120<<20 {
		fail(w, 400, "uploaded package exceeds 120 MB limit")
		return
	}
	if err := updater.ApplyUploadedBytes(data); err != nil {
		fail(w, 400, err.Error())
		return
	}
	s.store.AddAuditLog(1, r.Header.Get("X-MB-User"), "updater.upload", fmt.Sprintf("Uploaded package (%d bytes)", len(data)), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Package installed & verified! Restarting MBot..."})
	go func() {
		time.Sleep(1200 * time.Millisecond)
		if s.onRestart != nil {
			s.onRestart()
		}
	}()
}

func (s *Server) handleDownloadBackup(w http.ResponseWriter, r *http.Request) {
	data, err := s.store.ReadConsistentDBBytes()
	if err != nil {
		fail(w, 500, "cannot read database file")
		return
	}
	fn := fmt.Sprintf("mbot-backup-%s.db", time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename="+filepath.Base(fn))
	_, _ = w.Write(data)
}

// ── Bot Test, Broadcast, Welcome Photo & QR Background ──

func (s *Server) handleBotTest(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	var req struct {
		BotToken     string `json:"bot_token"`
		TargetChatID int64  `json:"target_chat_id"`
	}
	if !readOptionalJSON(w, r, &req) {
		return
	}
	tok := strings.TrimSpace(req.BotToken)
	if tok == "" {
		tok = strings.TrimSpace(s.store.GetBotSettings(botID).BotToken)
	}
	uname, viaPx, err := s.bots.TestConnection(botID, tok, req.TargetChatID)
	if err != nil {
		fail(w, http.StatusBadGateway, "Telegram test failed: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{
		"ok":           true,
		"bot_username": uname,
		"via_proxy":    viaPx,
		"message":      "Connected to @" + uname,
	})
}

func (s *Server) handleBotBroadcast(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Message string `json:"message"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	msg := strings.TrimSpace(req.Message)
	if msg == "" {
		fail(w, 400, "broadcast message cannot be empty")
		return
	}
	cnt, err := s.bots.Broadcast(s.resolveBotID(r), msg)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "queued": cnt, "message": fmt.Sprintf("Broadcast queued for %d user(s).", cnt)})
}

func (s *Server) handleBotGetProfile(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	prof, err := s.bots.FetchProfile(botID)
	if err != nil {
		fail(w, http.StatusBadGateway, "دریافت پروفایل از تلگرام ناموفق بود: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "profile": prof})
}

func (s *Server) handleBotGetAvatar(w http.ResponseWriter, r *http.Request) {
	data, ct, err := s.bots.FetchAvatarBytes(s.resolveBotID(r))
	if err != nil || len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", ct)
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) handleBotSyncProfile(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	if err := s.bots.SyncProfile(botID); err != nil {
		fail(w, http.StatusBadGateway, "همگام‌سازی با تلگرام ناموفق بود: "+err.Error())
		return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "bot.sync_profile", "Synced name, description, bio & slash commands to Telegram", r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "نام نمایشی، توضیحات، بیو و دستورات ربات روی تلگرام با موفقیت همگام‌سازی شد!"})
}

func (s *Server) handleGetWelcomePhoto(w http.ResponseWriter, r *http.Request) {
	data, err := os.ReadFile(s.botWelcomePhotoPath(s.resolveBotID(r)))
	if err != nil || len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) handleUploadWelcomePhoto(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	r.Body = http.MaxBytesReader(w, r.Body, 6<<20)
	if err := r.ParseMultipartForm(6 << 20); err != nil {
		fail(w, 400, "فایل عکس نامعتبر یا بزرگ‌تر از ۵ مگابایت است")
		return
	}
	f, _, err := r.FormFile("photo")
	if err != nil {
		fail(w, 400, "فیلد photo ارسال نشده است")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 5<<20))
	if err != nil || len(data) < 64 {
		fail(w, 400, "فایل تصویر خالی است")
		return
	}
	if !strings.HasPrefix(http.DetectContentType(data), "image/") {
		fail(w, 400, "فقط فایل تصویری (JPG / PNG) مجاز است")
		return
	}
	p := filepath.Join(s.store.DataDir(), fmt.Sprintf("welcome_banner_%d.img", botID))
	if err := os.WriteFile(p, data, 0640); err != nil {
		fail(w, 500, err.Error())
		return
	}
	st := s.store.GetBotSettings(botID)
	st.WelcomePhotoEnabled = true
	_ = s.store.SaveBotSettings(botID, st)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "بنر خوش‌آمدگویی ذخیره و فعال شد!"})
}

func (s *Server) handleDeleteWelcomePhoto(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	_ = os.Remove(filepath.Join(s.store.DataDir(), fmt.Sprintf("welcome_banner_%d.img", botID)))
	if botID == 1 {
		_ = os.Remove(filepath.Join(s.store.DataDir(), "welcome_banner.img"))
	}
	st := s.store.GetBotSettings(botID)
	st.WelcomePhotoEnabled = false
	_ = s.store.SaveBotSettings(botID, st)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "بنر خوش‌آمدگویی حذف شد."})
}

func (s *Server) handleGetQRBg(w http.ResponseWriter, r *http.Request) {
	data, err := os.ReadFile(s.botQRBgPath(s.resolveBotID(r)))
	if err != nil || len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) handleUploadQRBg(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	r.Body = http.MaxBytesReader(w, r.Body, 6<<20)
	if err := r.ParseMultipartForm(6 << 20); err != nil {
		fail(w, 400, "فایل عکس نامعتبر یا بزرگ‌تر از ۵ مگابایت است")
		return
	}
	f, _, err := r.FormFile("photo")
	if err != nil {
		fail(w, 400, "فیلد photo ارسال نشده است")
		return
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 5<<20))
	if err != nil || len(data) < 64 {
		fail(w, 400, "فایل تصویر خالی است")
		return
	}
	ct := http.DetectContentType(data)
	if ct != "image/png" && ct != "image/jpeg" {
		fail(w, 400, "برای بکگراند QR فقط فرمت JPG یا PNG پشتیبانی می‌شود")
		return
	}
	p := filepath.Join(s.store.DataDir(), fmt.Sprintf("qr_bg_%d.img", botID))
	if err := os.WriteFile(p, data, 0640); err != nil {
		fail(w, 500, err.Error())
		return
	}
	st := s.store.GetBotSettings(botID)
	st.QRBgEnabled = true
	_ = s.store.SaveBotSettings(botID, st)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "بکگراند QR Code ذخیره و فعال شد!"})
}

func (s *Server) handleDeleteQRBg(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	_ = os.Remove(filepath.Join(s.store.DataDir(), fmt.Sprintf("qr_bg_%d.img", botID)))
	if botID == 1 {
		_ = os.Remove(filepath.Join(s.store.DataDir(), "qr_bg.img"))
	}
	st := s.store.GetBotSettings(botID)
	st.QRBgEnabled = false
	_ = s.store.SaveBotSettings(botID, st)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "بکگراند QR Code حذف شد."})
}

func (s *Server) handleQRPreview(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	bgPath := ""
	if st.QRBgEnabled {
		p := s.botQRBgPath(botID)
		if _, err := os.Stat(p); err == nil {
			bgPath = p
		}
	}
	pos := r.URL.Query().Get("pos")
	if pos == "" {
		pos = st.QRPosition
	}
	sizePct := st.QRSizePct
	if v := r.URL.Query().Get("size"); v != "" {
		_, _ = fmt.Sscanf(v, "%d", &sizePct)
	}
	tpl := r.URL.Query().Get("tpl")
	if tpl == "" { tpl = st.QRTemplate }
	if !st.QRBgEnabled && r.URL.Query().Get("tpl") == "" { tpl = "" }
	pngBytes, err := qrgen.GeneratePNG("https://sub.example.com/sub/mbot-preview-demo", qrgen.Options{
		BgPath:   bgPath,
		Template: tpl,
		Position: pos,
		SizePct:  sizePct,
		Padding:  st.QRPadding,
	})
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	w.Header().Set("Content-Type", "image/png")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(pngBytes)
}

func (s *Server) handleRegenSMSKey(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	b := make([]byte, 16)
	_, _ = io.ReadFull(rand.Reader, b)
	st := s.store.GetBotSettings(botID)
	st.SMSWebhookKey = hex.EncodeToString(b)
	if err := s.store.SaveBotSettings(botID, st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "sms_webhook_key": st.SMSWebhookKey})
}

// ── Web Admins CRUD (Superadmin assigns optional BotID for isolated Sub-Bot Admin) ──

func (s *Server) handleListWebAdmins(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListWebAdmins()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "admins": list})
}

func (s *Server) handleCreateWebAdmin(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
		Role     string `json:"role"`
		BotID    int64  `json:"bot_id"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.store.CreateAdminWithRole(req.Username, req.Password, req.Role, req.BotID); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "ادمین پنل وب ساخته شد."})
}

func (s *Server) handleUpdateWebAdmin(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Role        string `json:"role"`
		BotID       int64  `json:"bot_id"`
		NewPassword string `json:"new_password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.store.UpdateWebAdmin(id, req.Role, req.BotID, req.NewPassword); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "ادمین پنل وب بروزرسانی شد."})
}

func (s *Server) handleDeleteWebAdmin(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteWebAdmin(id); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "ادمین پنل وب حذف شد."})
}

// ── Telegram Admins CRUD (Scoped by active bot) ──

func (s *Server) handleListTGAdmins(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListTGAdmins(s.resolveBotID(r))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "admins": list})
}

func (s *Server) handleSaveTGAdmin(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	isSuper := r.Header.Get("X-MB-Role") == "superadmin"
	var req struct {
		TelegramID   int64  `json:"telegram_id"`
		Name         string `json:"name"`
		SuperAdmin   bool   `json:"super_admin"`
		CanPayments  bool   `json:"can_payments"`
		CanOrders    bool   `json:"can_orders"`
		CanUsers     bool   `json:"can_users"`
		CanBroadcast bool   `json:"can_broadcast"`
		Enabled      *bool  `json:"enabled"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.TelegramID <= 0 {
		fail(w, 400, "invalid telegram_id")
		return
	}
	if !isSuper {
		if req.SuperAdmin {
			fail(w, http.StatusForbidden, "فقط مالک کل می‌تواند دسترسی super_admin تعریف کند")
			return
		}
		if bi, berr := s.store.GetBot(botID, false); (berr == nil && bi != nil && bi.IsMaster) || botID == 1 {
			fail(w, http.StatusForbidden, "تغییر ادمین‌های تلگرام ربات مستر فقط مجاز برای مالک کل است")
			return
		}
	}
	adm := db.TGAdmin{
		BotID:        botID,
		TelegramID:   req.TelegramID,
		Name:         strings.TrimSpace(req.Name),
		SuperAdmin:   req.SuperAdmin,
		CanPayments:  req.CanPayments,
		CanOrders:    req.CanOrders,
		CanUsers:     req.CanUsers,
		CanBroadcast: req.CanBroadcast,
		Enabled:      db.BoolVal(req.Enabled, true),
	}
	if err := s.store.UpsertTGAdmin(botID, adm); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "ادمین تلگرام ذخیره شد."})
}

func (s *Server) handleDeleteTGAdmin(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	botID := s.resolveBotID(r)
	isSuper := r.Header.Get("X-MB-Role") == "superadmin"
	if !isSuper {
		if bi, berr := s.store.GetBot(botID, false); (berr == nil && bi != nil && bi.IsMaster) || botID == 1 {
			fail(w, http.StatusForbidden, "حذف ادمین‌های تلگرام ربات مستر فقط مجاز برای مالک کل است")
			return
		}
		if existing, found := s.store.GetTGAdmin(botID, id); found && existing.SuperAdmin {
			fail(w, http.StatusForbidden, "حذف سوپرادمین تلگرام فقط مجاز برای مالک کل است")
			return
		}
	}
	if err := s.store.DeleteTGAdmin(botID, id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "tg_admin.delete", fmt.Sprintf("TG#%d on Bot#%d", id, botID), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "ادمین تلگرام حذف شد."})
}


// handleMControlStatus queries the configured MControl Master panel (tunnels & servers) for live ecosystem visibility.
func (s *Server) handleMControlStatus(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	mcURL := strings.TrimRight(strings.TrimSpace(st.MControlURL), "/")
	mcTok := strings.TrimSpace(st.MControlToken)
	if mcURL == "" {
		fail(w, http.StatusBadRequest, "آدرس پنل مستر MControl هنوز تنظیم نشده است")
		return
	}
	lowMC := strings.ToLower(mcURL)
	if (!strings.HasPrefix(lowMC, "https://") && !strings.HasPrefix(lowMC, "http://")) || strings.Contains(lowMC, "169.254.169.254") {
		fail(w, http.StatusBadRequest, "آدرس پنل MControl نامعتبر است")
		return
	}
	hc := netutil.MakeHTTPClient(8*time.Second, "", true)
	doMC := func(path string) ([]byte, int, error) {
		req, err := http.NewRequest("GET", mcURL+path, nil)
		if err != nil {
			return nil, 0, err
		}
		req.Header.Set("Accept", "application/json")
		if mcTok != "" {
			req.Header.Set("Authorization", "Bearer "+mcTok)
		}
		resp, err := hc.Do(req)
		if err != nil {
			return nil, 0, err
		}
		defer resp.Body.Close()
		b, rerr := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
		return b, resp.StatusCode, rerr
	}

	bPings, stP, errP := doMC("/api/tunnels/live-pings?cached=1")
	if errP != nil {
		fail(w, http.StatusBadGateway, "خطا در اتصال به MControl: "+errP.Error())
		return
	}
	if stP == 401 || stP == 403 {
		fail(w, http.StatusBadGateway, "توکن API پنل MControl نامعتبر است (HTTP "+strconv.Itoa(stP)+")")
		return
	}
	if stP < 200 || stP >= 300 {
		fail(w, http.StatusBadGateway, "خطا در پاسخ پنل MControl (HTTP "+strconv.Itoa(stP)+")")
		return
	}
	var pingsResp struct {
		OK    bool `json:"ok"`
		Pings map[string]struct {
			Connected  bool   `json:"connected"`
			PingMs     string `json:"ping_ms"`
			ConnDetail string `json:"conn_detail"`
		} `json:"pings"`
	}
	_ = json.Unmarshal(bPings, &pingsResp)

	tunsTotal, tunsUp := len(pingsResp.Pings), 0
	for _, p := range pingsResp.Pings {
		if p.Connected {
			tunsUp++
		}
	}
	srvsTotal := 0
	if bSrvs, stS, errS := doMC("/api/servers"); errS == nil && stS == 200 {
		var srvsResp struct {
			Servers []map[string]any `json:"servers"`
		}
		if json.Unmarshal(bSrvs, &srvsResp) == nil {
			srvsTotal = len(srvsResp.Servers)
		}
	}
	writeJSON(w, 200, map[string]any{
		"ok":             true,
		"mcontrol_url":   mcURL,
		"tunnels_total":  tunsTotal,
		"tunnels_online": tunsUp,
		"servers_total":  srvsTotal,
		"socks_proxy":    st.SocksProxy,
		"proxy_online":   netutil.IsProxyReachable(st.SocksProxy),
	})
}
