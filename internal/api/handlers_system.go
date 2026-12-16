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
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/updater"
)

func (s *Server) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	st := s.store.GetSettings()
	_, photoErr := os.Stat(filepath.Join(s.store.DataDir(), "welcome_banner.img"))
	writeJSON(w, 200, map[string]any{
		"ok":                true,
		"settings":          st,
		"bot":               s.bot.Status(),
		"proxy_alive":       netutil.IsProxyReachable(st.SocksProxy),
		"has_welcome_photo": photoErr == nil,
	})
}

func (s *Server) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var st db.Settings
	if !readJSON(w, r, &st) {
		return
	}
	prev := s.store.GetSettings()
	if strings.TrimSpace(st.SMSWebhookKey) == "" {
		st.SMSWebhookKey = prev.SMSWebhookKey
	}
	if strings.TrimSpace(st.AdminIDs) == "" {
		st.AdminIDs = prev.AdminIDs
	}
	// Auto-enable bot if user just pasted a brand-new token while bot_enabled was still false
	if strings.TrimSpace(st.BotToken) != "" && strings.TrimSpace(prev.BotToken) == "" && !st.BotEnabled {
		st.BotEnabled = true
	}
	if err := s.store.SaveSettings(st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.bot.Reload()
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Settings saved."})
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
	if _, _, ok := s.store.VerifyAdmin(user, req.CurrentPassword); !ok {
		fail(w, 400, "current password is incorrect")
		return
	}
	if err := s.store.UpdateAdminPassword(user, req.NewPassword); err != nil {
		fail(w, 400, err.Error())
		return
	}
	ver, role, _ := s.store.AdminTokenInfo(user)
	writeJSON(w, 200, map[string]any{"ok": true, "token": s.signToken(user, role, ver), "message": "Password updated."})
}

func (s *Server) handleUpdaterSaveConfig(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Repo  string `json:"repo"`
		Token string `json:"token"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	st := s.store.GetSettings()
	if repo := strings.TrimSpace(req.Repo); repo != "" {
		st.UpdaterRepo = repo
	}
	if req.Token != "__KEEP__" {
		st.UpdaterToken = strings.TrimSpace(req.Token)
	}
	if err := s.store.SaveSettings(st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "repo": st.UpdaterRepo, "has_token": st.UpdaterToken != ""})
}

func (s *Server) handleUpdaterCheck(w http.ResponseWriter, r *http.Request) {
	st := s.store.GetSettings()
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
	if !readJSON(w, r, &req) {
		return
	}
	st := s.store.GetSettings()
	px := ""
	if st.UseProxyGitHub && netutil.IsProxyReachable(st.SocksProxy) {
		px = st.SocksProxy
	}
	if strings.TrimSpace(req.DownloadURL) == "" {
		info := updater.CheckGitHub(st.UpdaterRepo, st.UpdaterToken, px)
		if info.DownloadURL == "" {
			fail(w, 400, "no downloadable release binary found for linux/"+info.Arch)
			return
		}
		req.DownloadURL = info.DownloadURL
		req.SHA256URL = info.SHA256URL
	}
	if err := updater.InstallFromGitHub(req.DownloadURL, req.SHA256URL, st.UpdaterToken, px); err != nil {
		fail(w, 500, err.Error())
		return
	}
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
	data, err := io.ReadAll(io.LimitReader(f, 120<<20))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if err := updater.ApplyUploadedBytes(data); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Package installed & verified! Restarting MBot..."})
	go func() {
		time.Sleep(1200 * time.Millisecond)
		if s.onRestart != nil {
			s.onRestart()
		}
	}()
}

func (s *Server) handleDownloadBackup(w http.ResponseWriter, r *http.Request) {
	data, err := os.ReadFile(s.store.DBPath())
	if err != nil {
		fail(w, 500, "cannot read database file")
		return
	}
	fn := fmt.Sprintf("mbot-backup-%s.db", time.Now().Format("20060102-150405"))
	w.Header().Set("Content-Type", "application/octet-stream")
	w.Header().Set("Content-Disposition", "attachment; filename="+filepath.Base(fn))
	_, _ = w.Write(data)
}


// ── Bot Test & Broadcast ──

func (s *Server) handleBotTest(w http.ResponseWriter, r *http.Request) {
	var req struct {
		BotToken     string `json:"bot_token"`
		TargetChatID int64  `json:"target_chat_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	tok := strings.TrimSpace(req.BotToken)
	if tok == "" {
		tok = strings.TrimSpace(s.store.GetSettings().BotToken)
	}
	uname, viaPx, err := s.bot.TestConnection(tok, req.TargetChatID)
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
	cnt, err := s.bot.Broadcast(msg)
	if err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "queued": cnt, "message": fmt.Sprintf("Broadcast queued for %d user(s).", cnt)})
}

func (s *Server) handleBotSyncProfile(w http.ResponseWriter, r *http.Request) {
	if err := s.bot.SyncProfile(); err != nil {
		fail(w, http.StatusBadGateway, "Telegram profile sync failed: "+err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "توضیحات، بیو و منوی دستورات ربات روی تلگرام همگام‌سازی شد!"})
}

func (s *Server) handleGetWelcomePhoto(w http.ResponseWriter, r *http.Request) {
	p := filepath.Join(s.store.DataDir(), "welcome_banner.img")
	data, err := os.ReadFile(p)
	if err != nil || len(data) == 0 {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("Content-Type", http.DetectContentType(data))
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(data)
}

func (s *Server) handleUploadWelcomePhoto(w http.ResponseWriter, r *http.Request) {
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
	if !strings.HasPrefix(ct, "image/") {
		fail(w, 400, "فقط فایل تصویری (JPG / PNG / WEBP) مجاز است")
		return
	}
	p := filepath.Join(s.store.DataDir(), "welcome_banner.img")
	if err := os.WriteFile(p, data, 0640); err != nil {
		fail(w, 500, err.Error())
		return
	}
	st := s.store.GetSettings()
	st.WelcomePhotoEnabled = true
	_ = s.store.SaveSettings(st)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "بنر خوش‌آمدگویی ذخیره و فعال شد!"})
}

func (s *Server) handleDeleteWelcomePhoto(w http.ResponseWriter, r *http.Request) {
	_ = os.Remove(filepath.Join(s.store.DataDir(), "welcome_banner.img"))
	st := s.store.GetSettings()
	st.WelcomePhotoEnabled = false
	_ = s.store.SaveSettings(st)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "بنر خوش‌آمدگویی حذف شد."})
}

func (s *Server) handleRegenSMSKey(w http.ResponseWriter, r *http.Request) {
	b := make([]byte, 16)
	_, _ = io.ReadFull(rand.Reader, b)
	st := s.store.GetSettings()
	st.SMSWebhookKey = hex.EncodeToString(b)
	if err := s.store.SaveSettings(st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "sms_webhook_key": st.SMSWebhookKey})
}

// ── Web Admins CRUD ──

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
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.store.CreateAdminWithRole(req.Username, req.Password, req.Role); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Web admin created."})
}

func (s *Server) handleUpdateWebAdmin(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Role        string `json:"role"`
		NewPassword string `json:"new_password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.store.UpdateWebAdmin(id, req.Role, req.NewPassword); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Web admin updated."})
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
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Web admin deleted."})
}

// ── Telegram Admins CRUD ──

func (s *Server) handleListTGAdmins(w http.ResponseWriter, r *http.Request) {
	list, err := s.store.ListTGAdmins()
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "admins": list})
}

func (s *Server) handleSaveTGAdmin(w http.ResponseWriter, r *http.Request) {
	var req db.TGAdmin
	if !readJSON(w, r, &req) {
		return
	}
	if !req.Enabled && req.CreatedAt == 0 {
		req.Enabled = true
	}
	if err := s.store.UpsertTGAdmin(req); err != nil {
		fail(w, 400, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Telegram admin saved."})
}

func (s *Server) handleDeleteTGAdmin(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	if err := s.store.DeleteTGAdmin(id); err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "Telegram admin removed."})
}
