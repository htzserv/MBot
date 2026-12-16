package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"io/fs"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/htzserv/MBot/internal/bot"
	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/fulfill"
	"github.com/htzserv/MBot/internal/version"
)

type Server struct {
	store      *db.Store
	bot        *bot.Bot
	fulfiller  *fulfill.Service
	webFS      embed.FS
	listenPort string
	useTLS     bool
	onRestart  func()

	rlMu sync.Mutex
	rl   map[string][]time.Time
}

func NewServer(store *db.Store, tgBot *bot.Bot, fulfiller *fulfill.Service, webFS embed.FS, listenPort string, useTLS bool, onRestart func()) *Server {
	return &Server{
		store:      store,
		bot:        tgBot,
		fulfiller:  fulfiller,
		webFS:      webFS,
		listenPort: listenPort,
		useTLS:     useTLS,
		onRestart:  onRestart,
		rl:         map[string][]time.Time{},
	}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	// Public / Auth endpoints
	mux.HandleFunc("GET /api/meta", s.handleMeta)
	mux.HandleFunc("POST /api/setup", s.handleSetup)
	mux.HandleFunc("POST /api/login", s.handleLogin)

	// Public Payment Webhooks (signature / API key authenticated internally)
	mux.HandleFunc("POST /api/payments/nowpayments-ipn", s.handleNOWPaymentsIPN)
	mux.HandleFunc("POST /api/payments/sms-webhook", s.handleBankSMSWebhook)

	// Protected Dashboard & Web App APIs
	mux.HandleFunc("GET /api/overview", s.auth(s.handleOverview))

	// 3X-UI Servers + Smart 2-Step Wizard
	mux.HandleFunc("GET /api/servers", s.auth(s.handleListServers))
	mux.HandleFunc("GET /api/servers/{id}", s.auth(s.handleGetServer))
	mux.HandleFunc("PUT /api/servers/{id}", s.auth(s.handleUpdateServer))
	mux.HandleFunc("POST /api/servers/wizard/probe", s.auth(s.handleServerWizardProbe))
	mux.HandleFunc("POST /api/servers/wizard/analyze", s.auth(s.handleServerWizardAnalyze))
	mux.HandleFunc("POST /api/servers/wizard/save", s.auth(s.handleServerWizardSave))
	mux.HandleFunc("POST /api/servers/{id}/toggle", s.auth(s.handleToggleServer))
	mux.HandleFunc("POST /api/servers/{id}/test", s.auth(s.handleTestServer))
	mux.HandleFunc("DELETE /api/servers/{id}", s.auth(s.handleDeleteServer))

	// Catalog: Categories, Multi-Type Products & Digital Stock
	mux.HandleFunc("GET /api/categories", s.auth(s.handleListCategories))
	mux.HandleFunc("POST /api/categories", s.auth(s.handleCreateCategory))
	mux.HandleFunc("DELETE /api/categories/{id}", s.auth(s.handleDeleteCategory))

	mux.HandleFunc("GET /api/products", s.auth(s.handleListProducts))
	mux.HandleFunc("POST /api/products", s.auth(s.handleCreateProduct))
	mux.HandleFunc("PUT /api/products/{id}", s.auth(s.handleUpdateProduct))
	mux.HandleFunc("DELETE /api/products/{id}", s.auth(s.handleDeleteProduct))
	mux.HandleFunc("GET /api/products/{id}/stock", s.auth(s.handleListStock))
	mux.HandleFunc("POST /api/products/{id}/stock", s.auth(s.handleAddStock))
	mux.HandleFunc("DELETE /api/stock/{id}", s.auth(s.handleDeleteStock))

	// Commerce: Users, Orders, Payments
	mux.HandleFunc("GET /api/users", s.auth(s.handleListUsers))
	mux.HandleFunc("POST /api/users/{id}/balance", s.auth(s.handleAdjustBalance))
	mux.HandleFunc("POST /api/users/{id}/block", s.auth(s.handleToggleBlock))
	mux.HandleFunc("GET /api/orders", s.auth(s.handleListOrders))
	mux.HandleFunc("POST /api/orders/{id}/deliver", s.auth(s.handleManualDeliverOrder))
	mux.HandleFunc("GET /api/payments", s.auth(s.handleListPayments))
	mux.HandleFunc("POST /api/payments/{id}/approve", s.auth(s.handleApprovePayment))
	mux.HandleFunc("POST /api/payments/{id}/reject", s.auth(s.handleRejectPayment))

	// Bot Live Test & Broadcast
	mux.HandleFunc("POST /api/bot/test", s.auth(s.handleBotTest))
	mux.HandleFunc("POST /api/bot/broadcast", s.authSuper(s.handleBotBroadcast))
	mux.HandleFunc("POST /api/bot/sync-profile", s.authSuper(s.handleBotSyncProfile))
	mux.HandleFunc("GET /api/bot/welcome-photo", s.auth(s.handleGetWelcomePhoto))
	mux.HandleFunc("POST /api/bot/welcome-photo", s.authSuper(s.handleUploadWelcomePhoto))
	mux.HandleFunc("DELETE /api/bot/welcome-photo", s.authSuper(s.handleDeleteWelcomePhoto))

	// Web Admins & Telegram Admins Management (Superadmin only)
	mux.HandleFunc("GET /api/admins/web", s.authSuper(s.handleListWebAdmins))
	mux.HandleFunc("POST /api/admins/web", s.authSuper(s.handleCreateWebAdmin))
	mux.HandleFunc("PUT /api/admins/web/{id}", s.authSuper(s.handleUpdateWebAdmin))
	mux.HandleFunc("DELETE /api/admins/web/{id}", s.authSuper(s.handleDeleteWebAdmin))
	mux.HandleFunc("GET /api/admins/telegram", s.authSuper(s.handleListTGAdmins))
	mux.HandleFunc("POST /api/admins/telegram", s.authSuper(s.handleSaveTGAdmin))
	mux.HandleFunc("DELETE /api/admins/telegram/{id}", s.authSuper(s.handleDeleteTGAdmin))

	// Settings, MControl Ecosystem, Updater (GitHub + Upload) & Backup
	mux.HandleFunc("GET /api/settings", s.auth(s.handleGetSettings))
	mux.HandleFunc("POST /api/settings", s.authSuper(s.handleSaveSettings))
	mux.HandleFunc("POST /api/settings/regen-sms-key", s.authSuper(s.handleRegenSMSKey))
	mux.HandleFunc("POST /api/password", s.auth(s.handleChangePassword))
	mux.HandleFunc("GET /api/updater/check", s.authSuper(s.handleUpdaterCheck))
	mux.HandleFunc("POST /api/updater/config", s.authSuper(s.handleUpdaterSaveConfig))
	mux.HandleFunc("POST /api/updater/github", s.authSuper(s.handleUpdaterGitHub))
	mux.HandleFunc("POST /api/updater/upload", s.authSuper(s.handleUpdaterUpload))
	mux.HandleFunc("GET /api/backup/db", s.authSuper(s.handleDownloadBackup))
	mux.HandleFunc("POST /api/backup/telegram", s.authSuper(s.handleSendBackupTelegram))

	// Coupons & Support Tickets
	mux.HandleFunc("GET /api/coupons", s.auth(s.handleListCoupons))
	mux.HandleFunc("POST /api/coupons", s.authSuper(s.handleCreateCoupon))
	mux.HandleFunc("POST /api/coupons/{id}/toggle", s.authSuper(s.handleToggleCoupon))
	mux.HandleFunc("DELETE /api/coupons/{id}", s.authSuper(s.handleDeleteCoupon))
	mux.HandleFunc("GET /api/tickets", s.auth(s.handleListTickets))
	mux.HandleFunc("POST /api/tickets/{id}/reply", s.auth(s.handleReplyTicket))

	// Domain & SSL (Let's Encrypt ACME, Custom PEM, Self-Signed, Download & Disable)
	mux.HandleFunc("GET /api/ssl/status", s.authSuper(s.handleSSLStatus))
	mux.HandleFunc("POST /api/ssl/acme", s.authSuper(s.handleSSLACME))
	mux.HandleFunc("POST /api/ssl/custom", s.authSuper(s.handleSSLCustom))
	mux.HandleFunc("POST /api/ssl/renew", s.authSuper(s.handleSSLRenew))
	mux.HandleFunc("DELETE /api/ssl", s.authSuper(s.handleSSLDisable))
	mux.HandleFunc("GET /api/ssl/download", s.authSuper(s.handleSSLDownload))

	// Embedded Web Dashboard (MLicense NOC) & Mobile Web App (PWA)
	subFS, _ := fs.Sub(s.webFS, "web")
	fileSrv := http.FileServer(http.FS(subFS))
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) {
		b, err := fs.ReadFile(subFS, "app.html")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(b)
	})
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" {
			b, err := fs.ReadFile(subFS, "index.html")
			if err != nil {
				http.NotFound(w, r)
				return
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write(b)
			return
		}
		fileSrv.ServeHTTP(w, r)
	})

	return mux
}

// ── Auth & JSON Helpers ──

type authClaims struct {
	U string `json:"u"`
	R string `json:"r"`
	V int    `json:"v"`
	E int64  `json:"e"`
}

func (s *Server) signToken(user, role string, ver int) string {
	b, _ := json.Marshal(authClaims{U: user, R: role, V: ver, E: time.Now().Add(7 * 24 * time.Hour).Unix()})
	p := base64.RawURLEncoding.EncodeToString(b)
	mac := hmac.New(sha256.New, s.store.SignKey())
	mac.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) verifyToken(tok string) (string, string, bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 2 {
		return "", "", false
	}
	mac := hmac.New(sha256.New, s.store.SignKey())
	mac.Write([]byte(parts[0]))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(parts[1])) {
		return "", "", false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", "", false
	}
	var c authClaims
	if json.Unmarshal(raw, &c) != nil || c.E < time.Now().Unix() {
		return "", "", false
	}
	ver, role, ok := s.store.AdminTokenInfo(c.U)
	if !ok || ver != c.V {
		return "", "", false
	}
	return c.U, role, true
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if tok == "" {
			tok = r.URL.Query().Get("token")
		}
		user, role, ok := s.verifyToken(tok)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		r.Header.Set("X-MB-User", user)
		r.Header.Set("X-MB-Role", role)
		next(w, r)
	}
}

func (s *Server) authSuper(next http.HandlerFunc) http.HandlerFunc {
	return s.auth(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-MB-Role") != "superadmin" {
			fail(w, http.StatusForbidden, "superadmin privileges required")
			return
		}
		next(w, r)
	})
}

func (s *Server) checkRateLimit(ip string) bool {
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	now := time.Now()
	var kept []time.Time
	for _, t := range s.rl[ip] {
		if now.Sub(t) < 15*time.Minute {
			kept = append(kept, t)
		}
	}
	if len(kept) >= 12 {
		s.rl[ip] = kept
		return false
	}
	s.rl[ip] = append(kept, now)
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, msg string) {
	writeJSON(w, code, map[string]any{"ok": false, "error": msg})
}

func readJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil {
		fail(w, http.StatusBadRequest, "invalid JSON payload")
		return false
	}
	return true
}

func pathID(w http.ResponseWriter, r *http.Request) (int64, bool) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		fail(w, http.StatusBadRequest, "invalid ID")
		return 0, false
	}
	return id, true
}

func (s *Server) handleMeta(w http.ResponseWriter, r *http.Request) {
	st := s.store.GetSettings()
	writeJSON(w, 200, map[string]any{
		"ok":         true,
		"version":    version.Current,
		"setup_done": s.store.HasAdmin(),
		"brand_name": st.BrandName,
		"language":   st.Language,
	})
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if s.store.HasAdmin() {
		fail(w, http.StatusForbidden, "initial setup is already complete")
		return
	}
	var req struct {
		Username    string `json:"username"`
		Password    string `json:"password"`
		BrandName   string `json:"brand_name"`
		BotToken    string `json:"bot_token"`
		AdminTGIDs  string `json:"admin_tg_ids"`
		SocksProxy  string `json:"socks_proxy"`
		SupportUser string `json:"support_user"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.store.CreateAdminWithRole(req.Username, req.Password, "superadmin"); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	st := s.store.GetSettings()
	if strings.TrimSpace(req.BrandName) != "" {
		st.BrandName = strings.TrimSpace(req.BrandName)
	}
	if strings.TrimSpace(req.SocksProxy) != "" {
		st.SocksProxy = strings.TrimSpace(req.SocksProxy)
	}
	if strings.TrimSpace(req.SupportUser) != "" {
		st.SupportUser = strings.TrimSpace(req.SupportUser)
	}
	if tokStr := strings.TrimSpace(req.BotToken); tokStr != "" {
		st.BotToken = tokStr
		st.BotEnabled = true
	}
	if idsRaw := strings.TrimSpace(req.AdminTGIDs); idsRaw != "" {
		st.AdminIDs = idsRaw
		for _, part := range strings.FieldsFunc(idsRaw, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == ';' }) {
			if tid, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64); err == nil && tid > 0 {
				_ = s.store.UpsertTGAdmin(db.TGAdmin{
					TelegramID: tid, Name: "SuperAdmin", SuperAdmin: true,
					CanPayments: true, CanOrders: true, CanUsers: true, CanBroadcast: true, Enabled: true,
				})
			}
		}
	}
	_ = s.store.SaveSettings(st)
	if st.BotEnabled && st.BotToken != "" {
		s.bot.Reload()
	}
	tok := s.signToken(strings.TrimSpace(req.Username), "superadmin", 1)
	writeJSON(w, 200, map[string]any{"ok": true, "token": tok, "username": strings.TrimSpace(req.Username), "role": "superadmin"})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimit(r.RemoteAddr) {
		fail(w, http.StatusTooManyRequests, "too many login attempts; wait 15 minutes")
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	ver, role, ok := s.store.VerifyAdmin(req.Username, req.Password)
	if !ok {
		fail(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	tok := s.signToken(strings.TrimSpace(req.Username), role, ver)
	writeJSON(w, 200, map[string]any{"ok": true, "token": tok, "username": strings.TrimSpace(req.Username), "role": role})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	stats := s.store.GetDashboardStats()
	srvs, _ := s.store.ListServers(false)
	ords, _ := s.store.ListOrders(0, 8)
	pays, _ := s.store.ListPayments("waiting", 8)
	writeJSON(w, 200, map[string]any{
		"ok":                 true,
		"version":            version.Current,
		"current_user":       r.Header.Get("X-MB-User"),
		"current_role":       r.Header.Get("X-MB-Role"),
		"needs_first_server": stats.ServersTotal == 0,
		"stats":              stats,
		"bot":                s.bot.Status(),
		"servers":            srvs,
		"recent_orders":      ords,
		"waiting_payments":   pays,
	})
}
