package api

import (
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
	writeJSON(w, 200, map[string]any{
		"ok":          true,
		"settings":    st,
		"bot":         s.bot.Status(),
		"proxy_alive": netutil.IsProxyReachable(st.SocksProxy),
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
	if _, ok := s.store.VerifyAdmin(user, req.CurrentPassword); !ok {
		fail(w, 400, "current password is incorrect")
		return
	}
	if err := s.store.UpdateAdminPassword(user, req.NewPassword); err != nil {
		fail(w, 400, err.Error())
		return
	}
	ver, _ := s.store.AdminTokenVersion(user)
	writeJSON(w, 200, map[string]any{"ok": true, "token": s.signToken(user, ver), "message": "Password updated."})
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
