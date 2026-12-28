package api

import (
	"compress/gzip"
	"crypto/hmac"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/htzserv/MBot/internal/bot"
	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/fulfill"
	"github.com/htzserv/MBot/internal/mlicense"
	"github.com/htzserv/MBot/internal/version"
)

type Server struct {
	store      *db.Store
	bots       *bot.Manager
	fulfiller  *fulfill.Service
	webFS      embed.FS
	listenPort string
	useTLS     bool
	onRestart  func()
	mlv2       *mlicense.MLV2Client

	rlMu          sync.Mutex
	rl            map[string][]time.Time
	rlLastPrune   time.Time
	setupMu       sync.Mutex
	sslMu         sync.Mutex
	restoreMu     sync.Mutex
	beforeRestore func()
}

func (s *Server) SetBeforeRestore(fn func()) {
	s.beforeRestore = fn
}

func NewServer(store *db.Store, botMgr *bot.Manager, fulfiller *fulfill.Service, webFS embed.FS, listenPort string, useTLS bool, onRestart func()) *Server {
	return &Server{
		store:      store,
		bots:       botMgr,
		fulfiller:  fulfiller,
		webFS:      webFS,
		listenPort: listenPort,
		useTLS:     useTLS,
		onRestart:  onRestart,
		mlv2:       mlicense.NewMLV2Client(store.DataDir()),
		rl:         map[string][]time.Time{},
	}
}

func (s *Server) Routes() http.Handler {
	mux := http.NewServeMux()

	// Public / Auth & Password Recovery endpoints
	mux.HandleFunc("GET /healthz", s.handleHealthz)
	mux.HandleFunc("GET /open", s.handleQuickAppRedirect)
	mux.HandleFunc("GET /api/meta", s.handleMeta)
	mux.HandleFunc("POST /api/setup", s.handleSetup)
	mux.HandleFunc("POST /api/setup/inspect-backup", s.handleSetupInspectBackup)
	mux.HandleFunc("POST /api/setup/restore", s.handleSetupRestore)
	mux.HandleFunc("POST /api/login", s.handleLogin)
	mux.HandleFunc("POST /api/logout", s.auth(s.handleLogout))
	mux.HandleFunc("POST /api/auth/forgot/init", s.handleForgotInit)
	mux.HandleFunc("POST /api/auth/forgot/send-otp", s.handleForgotSendOTP)
	mux.HandleFunc("POST /api/auth/forgot/reset", s.handleForgotReset)

	// Public Payment & MLicense Webhooks
	mux.HandleFunc("POST /api/payments/nowpayments-ipn", s.handleNOWPaymentsIPN)
	mux.HandleFunc("POST /api/payments/sms-webhook", s.handleBankSMSWebhook)
	mux.HandleFunc("POST /api/webhooks/mlicense", s.handleMLicenseWebhook)

	// Protected Dashboard & Web App APIs (tenant-scoped by resolveBotID)
	mux.HandleFunc("GET /api/overview", s.auth(s.handleOverview))
	mux.HandleFunc("GET /api/analytics", s.auth(s.handleAnalytics))
	mux.HandleFunc("GET /api/audit", s.authBotAdmin(s.handleListAuditLogs))
	mux.HandleFunc("GET /api/giftcards", s.authBotAdmin(s.handleListGiftCards))
	mux.HandleFunc("POST /api/giftcards", s.authBotAdmin(s.handleCreateGiftCards))
	mux.HandleFunc("POST /api/giftcards/{id}/send", s.authBotAdmin(s.handleSendGiftCardPhoto))
	mux.HandleFunc("DELETE /api/giftcards/{id}", s.authBotAdmin(s.handleDeleteGiftCard))
	mux.HandleFunc("GET /api/export/orders.csv", s.authBotAdmin(s.handleExportOrdersCSV))
	mux.HandleFunc("GET /api/export/users.csv", s.authBotAdmin(s.handleExportUsersCSV))

	// Multi-Bot Management (Master + Sub-Bots — Superadmin only for create/edit/delete)
	mux.HandleFunc("GET /api/bots", s.auth(s.handleListBots))
	mux.HandleFunc("GET /api/bots/{id}", s.authSuper(s.handleGetBot))
	mux.HandleFunc("POST /api/bots", s.authSuper(s.handleCreateBot))
	mux.HandleFunc("PUT /api/bots/{id}", s.authSuper(s.handleUpdateBot))
	mux.HandleFunc("DELETE /api/bots/{id}", s.authSuper(s.handleDeleteBot))

	// 3X-UI Servers + Smart 2-Step Wizard (scoped to active bot)
	mux.HandleFunc("GET /api/servers", s.auth(s.handleListServers))
	mux.HandleFunc("GET /api/servers/{id}", s.auth(s.handleGetServer))
	mux.HandleFunc("PUT /api/servers/{id}", s.authBotAdmin(s.handleUpdateServer))
	mux.HandleFunc("POST /api/servers/wizard/probe", s.authBotAdmin(s.handleServerWizardProbe))
	mux.HandleFunc("POST /api/servers/wizard/analyze", s.authBotAdmin(s.handleServerWizardAnalyze))
	mux.HandleFunc("POST /api/servers/wizard/save", s.authBotAdmin(s.handleServerWizardSave))
	mux.HandleFunc("POST /api/servers/{id}/toggle", s.authBotAdmin(s.handleToggleServer))
	mux.HandleFunc("POST /api/servers/{id}/test", s.authBotAdmin(s.handleTestServer))
	mux.HandleFunc("DELETE /api/servers/{id}", s.authBotAdmin(s.handleDeleteServer))

	// Catalog: Categories, Products & Digital Stock (scoped to active bot)
	mux.HandleFunc("GET /api/categories", s.auth(s.handleListCategories))
	mux.HandleFunc("POST /api/categories", s.authBotAdmin(s.handleCreateCategory))
	mux.HandleFunc("PUT /api/categories/{id}", s.authBotAdmin(s.handleUpdateCategory))
	mux.HandleFunc("DELETE /api/categories/{id}", s.authBotAdmin(s.handleDeleteCategory))

	mux.HandleFunc("GET /api/products", s.auth(s.handleListProducts))
	mux.HandleFunc("POST /api/products", s.authBotAdmin(s.handleCreateProduct))
	mux.HandleFunc("PUT /api/products/{id}", s.authBotAdmin(s.handleUpdateProduct))
	mux.HandleFunc("DELETE /api/products/{id}", s.authBotAdmin(s.handleDeleteProduct))
	mux.HandleFunc("GET /api/products/{id}/stock", s.authBotAdmin(s.handleListStock))
	mux.HandleFunc("POST /api/products/{id}/stock", s.authBotAdmin(s.handleAddStock))
	mux.HandleFunc("DELETE /api/stock/{id}", s.authBotAdmin(s.handleDeleteStock))

	// Presets & User Groups (scoped to active bot)
	mux.HandleFunc("GET /api/presets", s.auth(s.handleListPresets))
	mux.HandleFunc("POST /api/presets", s.authBotAdmin(s.handleCreatePreset))
	mux.HandleFunc("POST /api/presets/{id}/apply", s.authBotAdmin(s.handleApplyPreset))
	mux.HandleFunc("DELETE /api/presets/{id}", s.authBotAdmin(s.handleDeletePreset))

	mux.HandleFunc("GET /api/groups", s.auth(s.handleListUserGroups))
	mux.HandleFunc("POST /api/groups", s.authBotAdmin(s.handleCreateUserGroup))
	mux.HandleFunc("DELETE /api/groups/{id}", s.authBotAdmin(s.handleDeleteUserGroup))

	// User Categories (کاربر عادی / ادمین / فروشنده — custom allowed products & pricing per tier)
	mux.HandleFunc("GET /api/user-categories", s.auth(s.handleGetUserCategories))
	mux.HandleFunc("POST /api/user-categories/{tier}", s.authBotAdmin(s.handleSaveUserCategory))

	// Commerce: Users, Orders, Payments (scoped to active bot)
	mux.HandleFunc("GET /api/users", s.auth(s.handleListUsers))
	mux.HandleFunc("GET /api/users/{id}", s.auth(s.handleGetUser))
	mux.HandleFunc("PUT /api/users/{id}", s.authBotAdmin(s.handleUpdateUser))
	mux.HandleFunc("DELETE /api/users/{id}", s.authBotAdmin(s.handleDeleteUser))
	mux.HandleFunc("POST /api/users/{id}/balance", s.authBotAdmin(s.handleAdjustBalance))
	mux.HandleFunc("POST /api/users/{id}/block", s.authBotAdmin(s.handleToggleBlock))
	mux.HandleFunc("POST /api/users/{id}/lite", s.authBotAdmin(s.handleToggleUserLite))
	mux.HandleFunc("POST /api/users/{id}/group", s.authBotAdmin(s.handleSetUserGroup))
	mux.HandleFunc("POST /api/users/{id}/category", s.authBotAdmin(s.handleSetUserCategory))
	mux.HandleFunc("GET /api/orders", s.auth(s.handleListOrders))
	mux.HandleFunc("DELETE /api/orders/{id}", s.authBotAdmin(s.handleDeleteOrder))
	mux.HandleFunc("POST /api/orders/{id}/deliver", s.authBotAdmin(s.handleManualDeliverOrder))
	mux.HandleFunc("GET /api/payments", s.auth(s.handleListPayments))
	mux.HandleFunc("POST /api/payments/{id}/approve", s.authBotAdmin(s.handleApprovePayment))
	mux.HandleFunc("POST /api/payments/{id}/reject", s.authBotAdmin(s.handleRejectPayment))

	// Finance Admin Routing, Unified Ops Group (Forum Topics) & MLicense Integration
	mux.HandleFunc("GET /api/finance/admins", s.authBotAdmin(s.handleFinanceAdmins))
	mux.HandleFunc("POST /api/finance/config", s.authBotAdmin(s.handleSaveFinanceConfig))
	mux.HandleFunc("GET /api/ops-group", s.authBotAdmin(s.handleGetOpsGroup))
	mux.HandleFunc("POST /api/ops-group/setup", s.authBotAdmin(s.handleSetupOpsGroup))
	mux.HandleFunc("POST /api/ops-group/save", s.authBotAdmin(s.handleSaveOpsGroup))
	mux.HandleFunc("POST /api/ops-group/test", s.authBotAdmin(s.handleTestOpsGroup))
	mux.HandleFunc("DELETE /api/ops-group", s.authBotAdmin(s.handleDeleteOpsGroup))
	mux.HandleFunc("POST /api/ops-group/disconnect", s.authBotAdmin(s.handleDeleteOpsGroup))
	mux.HandleFunc("GET /api/mlicense/status", s.authBotAdmin(s.handleMLicenseStatus))
	mux.HandleFunc("POST /api/mlicense/heartbeat", s.authSuper(s.handleMLicenseHeartbeat))

	// Tutorials / Guides CMS (Panel, MiniApp, Client Bot & Admin Bot)
	mux.HandleFunc("GET /api/tutorials", s.auth(s.handleListTutorials))
	mux.HandleFunc("POST /api/tutorials", s.authBotAdmin(s.handleCreateTutorial))
	mux.HandleFunc("PUT /api/tutorials/{id}", s.authBotAdmin(s.handleUpdateTutorial))
	mux.HandleFunc("POST /api/tutorials/{id}/toggle", s.authBotAdmin(s.handleToggleTutorial))
	mux.HandleFunc("DELETE /api/tutorials/{id}", s.authBotAdmin(s.handleDeleteTutorial))

	// Bot Texts CMS (Categorized Editable Texts for Panel & Mini App)
	mux.HandleFunc("GET /api/texts", s.auth(s.handleListBotTexts))
	mux.HandleFunc("POST /api/texts", s.authBotAdmin(s.handleSaveBotText))
	mux.HandleFunc("POST /api/texts/reset", s.authBotAdmin(s.handleResetBotTexts))

	// Bot Operations, Welcome Photo & Branded QR Background (scoped to active bot)
	mux.HandleFunc("POST /api/bot/test", s.authBotAdmin(s.handleBotTest))
	mux.HandleFunc("POST /api/bot/push-menu", s.authBotAdmin(s.handleBotPushMenu))
	mux.HandleFunc("POST /api/bot/remove-keyboard", s.authBotAdmin(s.handleBotRemoveKeyboard))
	mux.HandleFunc("POST /api/bot/broadcast", s.authBotAdmin(s.handleBotBroadcast))
	mux.HandleFunc("GET /api/bot/profile", s.authBotAdmin(s.handleBotGetProfile))
	mux.HandleFunc("GET /api/bot/avatar", s.auth(s.handleBotGetAvatar))
	mux.HandleFunc("POST /api/bot/sync-profile", s.authBotAdmin(s.handleBotSyncProfile))
	mux.HandleFunc("GET /api/bot/welcome-photo", s.auth(s.handleGetWelcomePhoto))
	mux.HandleFunc("POST /api/bot/welcome-photo", s.authBotAdmin(s.handleUploadWelcomePhoto))
	mux.HandleFunc("DELETE /api/bot/welcome-photo", s.authBotAdmin(s.handleDeleteWelcomePhoto))
	mux.HandleFunc("GET /api/bot/qr-bg", s.auth(s.handleGetQRBg))
	mux.HandleFunc("POST /api/bot/qr-bg", s.authBotAdmin(s.handleUploadQRBg))
	mux.HandleFunc("DELETE /api/bot/qr-bg", s.authBotAdmin(s.handleDeleteQRBg))
	mux.HandleFunc("GET /api/bot/qr-preview", s.auth(s.handleQRPreview))

	// Admins Management
	mux.HandleFunc("GET /api/admins/web", s.authSuper(s.handleListWebAdmins))
	mux.HandleFunc("POST /api/admins/web", s.authSuper(s.handleCreateWebAdmin))
	mux.HandleFunc("PUT /api/admins/web/{id}", s.authSuper(s.handleUpdateWebAdmin))
	mux.HandleFunc("DELETE /api/admins/web/{id}", s.authSuper(s.handleDeleteWebAdmin))
	mux.HandleFunc("GET /api/admins/telegram", s.authBotAdmin(s.handleListTGAdmins))
	mux.HandleFunc("POST /api/admins/telegram", s.authBotAdmin(s.handleSaveTGAdmin))
	mux.HandleFunc("DELETE /api/admins/telegram/{id}", s.authBotAdmin(s.handleDeleteTGAdmin))

	// Dedicated Admin Bot Operators (Telegram ID / Email / Activation Code)
	mux.HandleFunc("GET /api/adminbot/operators", s.authBotAdmin(s.handleListAdminBotOps))
	mux.HandleFunc("POST /api/adminbot/operators", s.authBotAdmin(s.handleCreateAdminBotOp))
	mux.HandleFunc("GET /api/adminbot/operators/{id}/report", s.authBotAdmin(s.handleGetAdminBotReport))
	mux.HandleFunc("GET /api/adminbot/operators/{id}/live-traffic", s.authBotAdmin(s.handleGetAdminBotLiveTraffic))
	mux.HandleFunc("POST /api/adminbot/operators/{id}/credit", s.authBotAdmin(s.handleChargeAdminBotOp))
	mux.HandleFunc("POST /api/adminbot/operators/{id}/reset-stats", s.authBotAdmin(s.handleResetAdminBotStats))
	mux.HandleFunc("PUT /api/adminbot/operators/{id}", s.authBotAdmin(s.handleUpdateAdminBotOp))
	mux.HandleFunc("POST /api/adminbot/operators/{id}/toggle", s.authBotAdmin(s.handleToggleAdminBotOp))
	mux.HandleFunc("DELETE /api/adminbot/operators/{id}", s.authBotAdmin(s.handleDeleteAdminBotOp))

	// Mobile Web App Quick 3X-UI Client Endpoints
	mux.HandleFunc("POST /api/webapp/clients/create", s.authBotAdmin(s.handleWebAppCreateClient))
	mux.HandleFunc("GET /api/webapp/clients/find", s.authBotAdmin(s.handleWebAppFindClient))
	mux.HandleFunc("POST /api/webapp/clients/action", s.authBotAdmin(s.handleWebAppClientAction))

	// Admin-Only Telegram Mini App Endpoints
	mux.HandleFunc("POST /api/miniapp/auth", s.handleMiniAppAuth)
	mux.HandleFunc("GET /api/miniapp/bootstrap", s.authBotAdmin(s.handleMiniAppBootstrap))

	// Settings, MControl Ecosystem, Updater & Backup
	mux.HandleFunc("GET /api/settings", s.auth(s.handleGetSettings))
	mux.HandleFunc("POST /api/settings", s.authBotAdmin(s.handleSaveSettings))
	mux.HandleFunc("POST /api/settings/regen-sms-key", s.authBotAdmin(s.handleRegenSMSKey))
	mux.HandleFunc("GET /api/mcontrol/status", s.authSuper(s.handleMControlStatus))
	mux.HandleFunc("POST /api/password", s.auth(s.handleChangePassword))
	mux.HandleFunc("GET /api/account/recovery", s.auth(s.handleGetAccountRecovery))
	mux.HandleFunc("POST /api/account/recovery", s.auth(s.handleSaveAccountRecovery))
	mux.HandleFunc("GET /api/updater/check", s.authSuper(s.handleUpdaterCheck))
	mux.HandleFunc("POST /api/updater/config", s.authSuper(s.handleUpdaterSaveConfig))
	mux.HandleFunc("POST /api/updater/github", s.authSuper(s.handleUpdaterGitHub))
	mux.HandleFunc("POST /api/updater/upload", s.authSuper(s.handleUpdaterUpload))
	mux.HandleFunc("GET /api/backup/bot", s.authBotAdmin(s.handleDownloadBotBackup))
	mux.HandleFunc("POST /api/backup/bot/restore", s.authBotAdmin(s.handleRestoreBotBackup))
	mux.HandleFunc("POST /api/backup/bot/telegram", s.authBotAdmin(s.handleSendBotBackupTelegram))
	mux.HandleFunc("GET /api/backup/db", s.authSuper(s.handleDownloadBackup))
	mux.HandleFunc("GET /api/backup/full.zip", s.authSuper(s.handleDownloadFullBackupZip))
	mux.HandleFunc("POST /api/backup/full/inspect", s.authSuper(s.handleInspectFullBackup))
	mux.HandleFunc("POST /api/backup/full/restore", s.authSuper(s.handleRestoreFullBackup))
	mux.HandleFunc("POST /api/backup/telegram", s.authSuper(s.handleSendBackupTelegram))

	// Coupons & Support Tickets (scoped to active bot)
	mux.HandleFunc("GET /api/coupons", s.auth(s.handleListCoupons))
	mux.HandleFunc("GET /api/agents", s.auth(s.handleListAgents))
	mux.HandleFunc("POST /api/agents", s.authBotAdmin(s.handleCreateAgent))
	mux.HandleFunc("POST /api/agents/{id}", s.authBotAdmin(s.handleUpdateAgent))
	mux.HandleFunc("PUT /api/agents/{id}", s.authBotAdmin(s.handleUpdateAgent))
	mux.HandleFunc("DELETE /api/agents/{id}", s.authBotAdmin(s.handleDeleteAgent))
	mux.HandleFunc("POST /api/coupons", s.authBotAdmin(s.handleCreateCoupon))
	mux.HandleFunc("POST /api/coupons/{id}/toggle", s.authBotAdmin(s.handleToggleCoupon))
	mux.HandleFunc("DELETE /api/coupons/{id}", s.authBotAdmin(s.handleDeleteCoupon))
	mux.HandleFunc("GET /api/tickets", s.auth(s.handleListTickets))
	mux.HandleFunc("POST /api/tickets/{id}/reply", s.auth(s.handleReplyTicket))

	// Domain & SSL (Master / System-level — Superadmin only)
	mux.HandleFunc("GET /api/ssl/status", s.authSuper(s.handleSSLStatus))
	mux.HandleFunc("POST /api/ssl/acme", s.authSuper(s.handleSSLACME))
	mux.HandleFunc("POST /api/ssl/custom", s.authSuper(s.handleSSLCustom))
	mux.HandleFunc("POST /api/ssl/renew", s.authSuper(s.handleSSLRenew))
	mux.HandleFunc("DELETE /api/ssl", s.authSuper(s.handleSSLDisable))
	mux.HandleFunc("GET /api/ssl/download", s.authSuper(s.handleSSLDownload))

	// Embedded Web Dashboard & Mobile Web App
	subFS, _ := fs.Sub(s.webFS, "web")
	fileSrv := http.FileServer(http.FS(subFS))
	assetETag := fmt.Sprintf(`"mbot-%s-%s"`, version.Current, version.ShortCommit())
	serveHTML := func(w http.ResponseWriter, r *http.Request, name string) {
		b, err := fs.ReadFile(subFS, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Cache-Control", "no-cache, must-revalidate")
		w.Header().Set("ETag", assetETag)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		if r.Header.Get("If-None-Match") == assetETag {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		_, _ = w.Write(b)
	}
	setNoCache := func(w http.ResponseWriter) {
		w.Header().Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
		w.Header().Set("Pragma", "no-cache")
		w.Header().Set("Expires", "0")
	}
	mux.HandleFunc("GET /app", func(w http.ResponseWriter, r *http.Request) { serveHTML(w, r, "app.html") })
	mux.HandleFunc("GET /app/", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/app", http.StatusMovedPermanently) })
	mux.HandleFunc("GET /ui2", func(w http.ResponseWriter, r *http.Request) { serveHTML(w, r, "ui2.html") })
	mux.HandleFunc("GET /ui2/", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/ui2", http.StatusMovedPermanently) })
	mux.HandleFunc("GET /miniapp", func(w http.ResponseWriter, r *http.Request) { serveHTML(w, r, "app.html") })
	mux.HandleFunc("GET /miniapp/", func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, "/miniapp", http.StatusMovedPermanently) })
	mux.HandleFunc("GET /sw.js", func(w http.ResponseWriter, r *http.Request) {
		b, err := fs.ReadFile(subFS, "sw.js")
		if err != nil {
			http.NotFound(w, r)
			return
		}
		setNoCache(w)
		w.Header().Set("Content-Type", "application/javascript; charset=utf-8")
		_, _ = w.Write(b)
	})
	isMobileUA := func(ua string) bool {
		u := strings.ToLower(ua)
		for _, kw := range []string{"iphone", "ipod", "android", "mobile", "windows phone", "opera mini", "iemobile", "blackberry"} {
			if strings.Contains(u, kw) && !strings.Contains(u, "ipad") {
				return true
			}
		}
		return false
	}
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "/index.html" {
			q := r.URL.Query()
			if q.Get("desktop") == "1" {
				http.SetCookie(w, &http.Cookie{Name: "mbot_view", Value: "desktop", Path: "/", MaxAge: 86400 * 30, HttpOnly: true, Secure: s.useTLS, SameSite: http.SameSiteLaxMode})
			} else if q.Get("mobile") == "1" {
				http.SetCookie(w, &http.Cookie{Name: "mbot_view", Value: "app", Path: "/", MaxAge: 86400 * 30, HttpOnly: true, Secure: s.useTLS, SameSite: http.SameSiteLaxMode})
				http.Redirect(w, r, "/app", http.StatusFound)
				return
			} else if isMobileUA(r.UserAgent()) {
				pref := ""
				if ck, err := r.Cookie("mbot_view"); err == nil {
					pref = ck.Value
				}
				if pref != "desktop" {
					http.Redirect(w, r, "/app", http.StatusFound)
					return
				}
			}
			serveHTML(w, r, "index.html")
			return
		}
		if r.URL.Path == "/app.html" {
			serveHTML(w, r, "app.html")
			return
		}
		if r.URL.Path == "/ui2.html" {
			serveHTML(w, r, "ui2.html")
			return
		}
		fileSrv.ServeHTTP(w, r)
	})

	return s.withSecurityAndGzip(mux)
}

type gzipResponseWriter struct {
	http.ResponseWriter
	gw          *gzip.Writer
	wroteHeader bool
	statusCode  int
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.wroteHeader = true
	g.statusCode = code
	if code == http.StatusNotModified || code == http.StatusNoContent {
		g.Header().Del("Content-Encoding")
		g.Header().Del("Content-Length")
	} else {
		g.Header().Set("Content-Encoding", "gzip")
		g.Header().Del("Content-Length")
	}
	g.ResponseWriter.WriteHeader(code)
}

func (g *gzipResponseWriter) Write(b []byte) (int, error) {
	if !g.wroteHeader {
		g.WriteHeader(http.StatusOK)
	}
	if g.statusCode == http.StatusNotModified || g.statusCode == http.StatusNoContent {
		return 0, nil
	}
	if g.gw == nil {
		g.gw = gzip.NewWriter(g.ResponseWriter)
	}
	return g.gw.Write(b)
}

func (g *gzipResponseWriter) Close() {
	if g.gw != nil {
		_ = g.gw.Close()
	}
}

func (s *Server) withSecurityAndGzip(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		if s.useTLS {
			h.Set("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
		}
		p := r.URL.Path
		if strings.HasPrefix(p, "/api/") {
			h.Set("Cache-Control", "no-store, no-cache, must-revalidate, max-age=0")
			h.Set("Pragma", "no-cache")
			h.Set("X-Frame-Options", "DENY")
		} else if p == "/miniapp" || p == "/app" || p == "/app.html" {
			h.Set("Content-Security-Policy", "frame-ancestors 'self' https://web.telegram.org https://*.telegram.org")
		} else {
			h.Set("X-Frame-Options", "DENY")
			h.Set("Content-Security-Policy", "frame-ancestors 'none'")
		}

		// Compress text/HTML/JSON/SVG responses for clients supporting gzip (skip binary downloads)
		skipGzip := strings.HasPrefix(p, "/api/backup/") ||
			strings.HasPrefix(p, "/api/ssl/download") ||
			strings.HasPrefix(p, "/api/bot/welcome-photo") ||
			strings.HasPrefix(p, "/api/bot/qr-") ||
			strings.HasPrefix(p, "/api/bot/avatar") ||
			strings.HasSuffix(p, ".png") || strings.HasSuffix(p, ".jpg") || strings.HasSuffix(p, ".zip")
		if !skipGzip && strings.Contains(r.Header.Get("Accept-Encoding"), "gzip") {
			h.Add("Vary", "Accept-Encoding")
			gzw := &gzipResponseWriter{ResponseWriter: w}
			defer gzw.Close()
			next.ServeHTTP(gzw, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, 200, map[string]any{"ok": true, "version": version.Current})
}

// SignQuickAppURL generates an HTTPS redirect URL for Telegram inline buttons so custom VPN schemes
// (v2rayng://, hiddify://, streisand://, v2box://, happ://) work inside Telegram without 400 Bad Request.
func (s *Server) handleQuickAppRedirect(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	app := strings.ToLower(strings.TrimSpace(q.Get("app")))
	sub := strings.TrimSpace(q.Get("sub"))
	name := strings.TrimSpace(q.Get("name"))
	sig := strings.ToLower(strings.TrimSpace(q.Get("sig")))
	if app == "" || sub == "" || sig == "" {
		http.Error(w, "invalid parameters", http.StatusBadRequest)
		return
	}
	if !strings.HasPrefix(strings.ToLower(sub), "http://") && !strings.HasPrefix(strings.ToLower(sub), "https://") {
		http.Error(w, "invalid subscription URL", http.StatusBadRequest)
		return
	}
	mac := hmac.New(sha256.New, s.store.SignKey())
	mac.Write([]byte("quickapp:" + app + "|" + sub + "|" + name))
	want := hex.EncodeToString(mac.Sum(nil))[:24]
	if !hmac.Equal([]byte(want), []byte(sig)) {
		http.Error(w, "invalid signature", http.StatusForbidden)
		return
	}
	encSub := url.QueryEscape(sub)
	encName := url.PathEscape(name)
	var deepLink, altLink, appTitle, extraTip string
	switch app {
	case "v2box":
		appTitle = "V2Box"
		deepLink = "v2box://install-sub?url=" + encSub + "&name=" + encName
		altLink = "v2box://install-sub?url=" + sub + "&name=" + encName
		extraTip = "در برخی نسخه‌های V2Box (به‌خصوص اندروید) می‌توانید روی «کپی لینک اشتراک» بزنید و داخل برنامه از تب Configs ➔ دکمه + ➔ Add Subscription لینک را وارد کنید."
	case "incy":
		appTitle = "Incy"
		deepLink = "incy://add/" + sub
		altLink = "incy://import/" + sub
	case "v2rayng":
		appTitle = "v2rayNG"
		deepLink = "v2rayng://install-sub?url=" + encSub + "&name=" + encName + "#" + encName
		altLink = "v2rayng://install-config?url=" + encSub
	case "npv":
		appTitle = "NPV Tunnel"
		deepLink = "npvtunnel://import/" + sub
		altLink = "napsternetv://import?url=" + encSub
		extraTip = "در برخی نسخه‌های NPV Tunnel می‌توانید لینک اشتراک زیر را کپی کرده و در برنامه از بخش Configs ➔ + ➔ Add Subscription وارد کنید."
	case "v2raytun":
		appTitle = "v2RayTun"
		deepLink = "v2raytun://import/" + encSub
		altLink = "v2raytun://import/" + sub
	case "hiddify":
		appTitle = "Hiddify"
		deepLink = "hiddify://import/" + sub + "#" + encName
	case "streisand":
		appTitle = "Streisand"
		deepLink = "streisand://import/" + sub
	case "happ":
		appTitle = "Happ"
		deepLink = "happ://add/" + sub
	default:
		http.Error(w, "unsupported app", http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	escDeep := html.EscapeString(deepLink)
	escSub := html.EscapeString(sub)
	escTitle := html.EscapeString(appTitle)
	altHTML := ""
	if altLink != "" {
		altHTML = fmt.Sprintf(`<a class="btn sec" href="%s">روش جایگزین باز کردن در %s</a>`, html.EscapeString(altLink), escTitle)
	}
	tipHTML := ""
	if extraTip != "" {
		tipHTML = fmt.Sprintf(`<p class="tip">%s</p>`, html.EscapeString(extraTip))
	}
	_, _ = fmt.Fprintf(w, `<!DOCTYPE html><html lang="fa" dir="rtl"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><meta http-equiv="refresh" content="0;url=%s"><title>افزودن به %s</title><style>body{font-family:system-ui,-apple-system,sans-serif;background:#091426;color:#e2e8f0;display:flex;align-items:center;justify-content:center;min-height:100vh;margin:0;padding:16px;text-align:center}.card{background:#0f1d34;border:1px solid #1e3a5f;border-radius:18px;padding:24px;max-width:390px;width:100%%;box-shadow:0 12px 36px rgba(0,0,0,.45)}h3{margin:0 0 8px;font-size:19px}p{margin:6px 0;font-size:13.5px;color:#94a3b8;line-height:1.6}.tip{background:#122544;border:1px solid #1e4b82;border-radius:10px;padding:9px 11px;font-size:12px;color:#bfdbfe;margin-top:12px}.btn{display:block;width:100%%;box-sizing:border-box;margin-top:10px;padding:12px 16px;border-radius:11px;background:#1e88e5;color:#fff;text-decoration:none;font-weight:700;border:0;cursor:pointer;font-size:14px}.btn.sec{background:#1e293b;color:#cbd5e1;border:1px solid #334155;font-size:13px}.btn.cp{background:#0f766e}.subbox{margin-top:12px;padding:9px;border-radius:10px;background:#07101f;border:1px solid #1e293b;font-family:monospace;font-size:11.5px;color:#93c5fd;word-break:break-all;direction:ltr;text-align:left}</style></head><body><div class="card"><h3>در حال باز کردن %s...</h3><p>اگر برنامه به‌صورت خودکار باز نشد روی دکمه زیر بزنید:</p><a class="btn" href="%s">باز کردن در %s</a>%s<button type="button" class="btn cp" onclick="copySub()">کپی لینک اشتراک</button><div class="subbox" id="sub-txt">%s</div>%s</div><script>function copySub(){var t=document.getElementById('sub-txt').textContent;if(navigator.clipboard){navigator.clipboard.writeText(t).then(function(){alert('لینک اشتراک کپی شد');}).catch(fb);}else{fb();}function fb(){var a=document.createElement('textarea');a.value=t;document.body.appendChild(a);a.select();try{document.execCommand('copy');alert('لینک اشتراک کپی شد');}catch(e){}a.remove();}}setTimeout(function(){window.location.href=%q;},120);</script></body></html>`, escDeep, escTitle, escTitle, escDeep, escTitle, altHTML, escSub, tipHTML, deepLink)
}

func (s *Server) handleLogout(w http.ResponseWriter, r *http.Request) {
	user := r.Header.Get("X-MB-User")
	if user != "" && !strings.HasPrefix(user, "tg:") {
		_ = s.store.RevokeAdminSessions(user)
		s.store.AddAuditLog(s.resolveBotID(r), user, "auth.logout", "All web sessions revoked", r.RemoteAddr)
	}
	writeJSON(w, 200, map[string]any{"ok": true, "message": "خروج انجام شد و تمام نشست‌های قبلی باطل شدند."})
}

// ── Auth, Role & Multi-Bot Tenant Context Helpers ──

type authClaims struct {
	U  string `json:"u"`
	R  string `json:"r"`
	B  int64  `json:"b"`
	V  int    `json:"v"`
	E  int64  `json:"e"`
	TG int64  `json:"tg,omitempty"`
}

func (s *Server) signToken(user, role string, botID int64, ver int) string {
	b, _ := json.Marshal(authClaims{U: user, R: role, B: botID, V: ver, E: time.Now().Add(7 * 24 * time.Hour).Unix()})
	p := base64.RawURLEncoding.EncodeToString(b)
	mac := hmac.New(sha256.New, s.store.SignKey())
	mac.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) signMiniAppToken(tgID int64, role string, botID int64) string {
	user := "tg:" + strconv.FormatInt(tgID, 10)
	b, _ := json.Marshal(authClaims{U: user, R: role, B: botID, V: 1, E: time.Now().Add(24 * time.Hour).Unix(), TG: tgID})
	p := base64.RawURLEncoding.EncodeToString(b)
	mac := hmac.New(sha256.New, s.store.SignKey())
	mac.Write([]byte(p))
	return p + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

func (s *Server) verifyToken(tok string) (string, string, int64, bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 2 {
		return "", "", 0, false
	}
	mac := hmac.New(sha256.New, s.store.SignKey())
	mac.Write([]byte(parts[0]))
	want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(want), []byte(parts[1])) {
		return "", "", 0, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return "", "", 0, false
	}
	var c authClaims
	if json.Unmarshal(raw, &c) != nil || c.E < time.Now().Unix() {
		return "", "", 0, false
	}
	if c.TG > 0 && strings.HasPrefix(c.U, "tg:") {
		_, isSuper, allowed := s.resolveTelegramMiniAppAdmin(c.B, c.TG)
		if !allowed {
			return "", "", 0, false
		}
		role := "bot_admin"
		if isSuper {
			if bi, berr := s.store.GetBot(c.B, false); berr == nil && bi != nil && bi.IsMaster {
				role = "superadmin"
			} else if c.B == 1 {
				role = "superadmin"
			}
		}
		return c.U, role, c.B, true
	}
	ver, role, botID, ok := s.store.AdminTokenInfo(c.U)
	if !ok || ver != c.V {
		return "", "", 0, false
	}
	return c.U, role, botID, true
}

func (s *Server) auth(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		authHdr := strings.TrimSpace(r.Header.Get("Authorization"))
		tok := ""
		if len(authHdr) > 7 && strings.EqualFold(authHdr[:7], "Bearer ") {
			tok = strings.TrimSpace(authHdr[7:])
		}
		user, role, assignedBotID, ok := s.verifyToken(tok)
		if !ok {
			writeJSON(w, http.StatusUnauthorized, map[string]any{"ok": false, "error": "unauthorized"})
			return
		}
		// Enforce multi-bot access for non-superadmin users immediately so revoked/orphaned sub-bot admins never fall back to Master Bot #1
		if role != "superadmin" {
			if strings.HasPrefix(user, "tg:") {
				if assignedBotID <= 0 {
					fail(w, http.StatusForbidden, "no bot assigned to this admin")
					return
				}
			} else {
				allowed := s.store.GetAdminAllowedBotIDs(user)
				if len(allowed) == 0 {
					fail(w, http.StatusForbidden, "no active bot access assigned to this account")
					return
				}
			}
		}
		r.Header.Set("X-MB-User", user)
		r.Header.Set("X-MB-Role", role)
		r.Header.Set("X-MB-Assigned-Bot", strconv.FormatInt(assignedBotID, 10))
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

// authBotAdmin allows superadmin OR bot_admin (each scoped to their own bot via resolveBotID).
func (s *Server) authBotAdmin(next http.HandlerFunc) http.HandlerFunc {
	return s.auth(func(w http.ResponseWriter, r *http.Request) {
		role := r.Header.Get("X-MB-Role")
		if role != "superadmin" && role != "bot_admin" {
			fail(w, http.StatusForbidden, "bot admin or superadmin privileges required")
			return
		}
		next(w, r)
	})
}

// resolveBotID enforces strict tenant isolation:
// - Sub-bot admins are ALWAYS locked to their assigned bot_id.
// - Superadmins can switch context via X-Bot-ID header or ?bot_id= query param (defaults to Master Bot #1).
func (s *Server) resolveBotID(r *http.Request) int64 {
	role := r.Header.Get("X-MB-Role")
	user := r.Header.Get("X-MB-User")
	reqStr := strings.TrimSpace(r.Header.Get("X-Bot-ID"))
	if reqStr == "" {
		reqStr = strings.TrimSpace(r.URL.Query().Get("bot_id"))
	}
	reqID, _ := strconv.ParseInt(reqStr, 10, 64)

	if role != "superadmin" {
		if strings.HasPrefix(user, "tg:") {
			assigned, _ := strconv.ParseInt(r.Header.Get("X-MB-Assigned-Bot"), 10, 64)
			if assigned > 0 {
				return assigned
			}
			return 0
		}
		allowed := s.store.GetAdminAllowedBotIDs(user)
		if reqID > 0 {
			for _, id := range allowed {
				if id == reqID {
					return reqID
				}
			}
		}
		if len(allowed) > 0 {
			return allowed[0]
		}
		// Never fall back to Master Bot #1 for unauthorized/orphaned non-superadmin accounts
		return 0
	}
	if reqID > 0 {
		if _, err := s.store.GetBot(reqID, false); err == nil {
			return reqID
		}
	}
	return s.store.GetDefaultBotID()
}

func clientIPKey(r *http.Request) string {
	remoteHost := strings.TrimSpace(r.RemoteAddr)
	if host, _, err := net.SplitHostPort(remoteHost); err == nil && host != "" {
		remoteHost = host
	}
	parsedRemote := net.ParseIP(remoteHost)
	if parsedRemote != nil && (parsedRemote.IsLoopback() || parsedRemote.IsPrivate()) {
		if realIP := strings.TrimSpace(r.Header.Get("CF-Connecting-IP")); realIP != "" && net.ParseIP(realIP) != nil {
			return realIP
		}
		if realIP := strings.TrimSpace(r.Header.Get("X-Real-IP")); realIP != "" && net.ParseIP(realIP) != nil {
			return realIP
		}
		// Use the RIGHTMOST non-private IP in X-Forwarded-For (set by our trusted reverse proxy, not spoofable leftmost IP)
		if xff := strings.TrimSpace(r.Header.Get("X-Forwarded-For")); xff != "" {
			parts := strings.Split(xff, ",")
			for i := len(parts) - 1; i >= 0; i-- {
				cand := strings.TrimSpace(parts[i])
				if ip := net.ParseIP(cand); ip != nil && !ip.IsLoopback() && !ip.IsPrivate() {
					return cand
				}
			}
		}
	}
	return remoteHost
}

func (s *Server) checkRateLimit(remoteAddr string) bool {
	return s.checkRateLimitBucket("default", remoteAddr, 12, 15*time.Minute)
}

func (s *Server) checkRateLimitBucket(bucket, remoteAddr string, maxHits int, window time.Duration) bool {
	ip := remoteAddr
	if h, _, err := net.SplitHostPort(strings.TrimSpace(remoteAddr)); err == nil && h != "" {
		ip = h
	}
	key := bucket + ":" + ip
	s.rlMu.Lock()
	defer s.rlMu.Unlock()
	now := time.Now()
	if now.Sub(s.rlLastPrune) > time.Minute || len(s.rl) > 2048 {
		for k, ts := range s.rl {
			var kept []time.Time
			for _, t := range ts {
				if now.Sub(t) < 15*time.Minute {
					kept = append(kept, t)
				}
			}
			if len(kept) == 0 {
				delete(s.rl, k)
			} else {
				s.rl[k] = kept
			}
		}
		if len(s.rl) > 4096 {
			s.rl = map[string][]time.Time{}
		}
		s.rlLastPrune = now
	}
	var kept []time.Time
	for _, t := range s.rl[key] {
		if now.Sub(t) < window {
			kept = append(kept, t)
		}
	}
	if len(kept) >= maxHits {
		s.rl[key] = kept
		return false
	}
	s.rl[key] = append(kept, now)
	return true
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func escapeHTML(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", "\"", "&quot;").Replace(s)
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

func readOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil {
		return true
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4<<20)
	if err := json.NewDecoder(r.Body).Decode(dst); err != nil && !errors.Is(err, io.EOF) {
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
	st := s.store.GetBotSettings(1)
	writeJSON(w, 200, map[string]any{
		"ok":           true,
		"version":      version.Current,
		"commit":       version.Commit,
		"short_commit": version.ShortCommit(),
		"setup_done":   s.store.HasAdmin(),
		"brand_name":   st.BrandName,
		"language":     st.Language,
	})
}

func (s *Server) handleSetup(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimitBucket("setup", clientIPKey(r), 10, 15*time.Minute) {
		fail(w, http.StatusTooManyRequests, "too many setup attempts; wait 15 minutes")
		return
	}
	s.setupMu.Lock()
	defer s.setupMu.Unlock()
	if s.store.HasAdmin() {
		fail(w, http.StatusForbidden, "initial setup is already complete")
		return
	}
	var req struct {
		Username      string `json:"username"`
		Password      string `json:"password"`
		BrandName     string `json:"brand_name"`
		RecoveryEmail string `json:"recovery_email"`
		RecoveryTGID  int64  `json:"recovery_tg_id"`
		SecQ1         string `json:"sec_q1"`
		SecA1         string `json:"sec_a1"`
		SecQ2         string `json:"sec_q2"`
		SecA2         string `json:"sec_a2"`
		BotToken      string `json:"bot_token"`
		AdminTGIDs    string `json:"admin_tg_ids"`
		SocksProxy    string   `json:"socks_proxy"`
		SupportUser   string   `json:"support_user"`
		LiteMode      bool     `json:"lite_mode"`
		LiteFeatures  []string `json:"lite_features"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if err := s.store.CreateAdminWithRole(req.Username, req.Password, "superadmin", 0); err != nil {
		fail(w, http.StatusBadRequest, err.Error())
		return
	}
	recTG := req.RecoveryTGID
	if recTG == 0 && strings.TrimSpace(req.AdminTGIDs) != "" {
		for _, part := range strings.FieldsFunc(req.AdminTGIDs, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == ';' }) {
			if tid, perr := strconv.ParseInt(strings.TrimSpace(part), 10, 64); perr == nil && tid > 0 {
				recTG = tid
				break
			}
		}
	}
	_ = s.store.UpdateAdminRecovery(req.Username, req.RecoveryEmail, recTG, req.SecQ1, req.SecA1, req.SecQ2, req.SecA2)
	st := s.store.GetBotSettings(1)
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
				_ = s.store.UpsertTGAdmin(1, db.TGAdmin{
					BotID: 1, TelegramID: tid, Name: "SuperAdmin", SuperAdmin: true,
					CanPayments: true, CanOrders: true, CanUsers: true, CanBroadcast: true, Enabled: true,
				})
			}
		}
	}
	_ = s.store.SaveBotSettings(1, st)
	if req.LiteMode || len(req.LiteFeatures) > 0 {
		_ = s.store.SetBotLiteConfig(1, req.LiteMode, req.LiteFeatures)
	}
	if st.BotEnabled && st.BotToken != "" {
		s.bots.ReloadBot(1)
	}
	tok := s.signToken(strings.TrimSpace(req.Username), "superadmin", 0, 1)
	writeJSON(w, 200, map[string]any{"ok": true, "token": tok, "username": strings.TrimSpace(req.Username), "role": "superadmin", "bot_id": 1})
}

func (s *Server) handleLogin(w http.ResponseWriter, r *http.Request) {
	ipKey := clientIPKey(r)
	if !s.checkRateLimitBucket("login_ip", ipKey, 12, 15*time.Minute) {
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
	uname := strings.TrimSpace(req.Username)
	if uname != "" && !s.checkRateLimitBucket("login_user", strings.ToLower(uname), 12, 15*time.Minute) {
		fail(w, http.StatusTooManyRequests, "too many login attempts for this account; wait 15 minutes")
		return
	}
	ver, role, botID, ok := s.store.VerifyAdmin(uname, req.Password)
	if !ok {
		s.store.AddAuditLog(1, uname, "auth.login_failed", "Invalid credentials from "+ipKey, r.RemoteAddr)
		fail(w, http.StatusUnauthorized, "invalid username or password")
		return
	}
	activeBot := botID
	if role != "superadmin" {
		allowed := s.store.GetAdminAllowedBotIDs(uname)
		if len(allowed) == 0 {
			fail(w, http.StatusForbidden, "no active bot access assigned to this account")
			return
		}
		activeBot = allowed[0]
	} else if activeBot <= 0 {
		activeBot = s.store.GetDefaultBotID()
	}
	tok := s.signToken(uname, role, activeBot, ver)
	s.store.AddAuditLog(activeBot, uname, "auth.login", "Web dashboard login ("+role+")", r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "token": tok, "username": uname, "role": role, "bot_id": activeBot})
}

func (s *Server) handleOverview(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	stats := s.store.GetDashboardStats(botID)
	srvs, _ := s.store.ListServers(botID, false)
	ords, _ := s.store.ListOrders(botID, 0, 8)
	pays, _ := s.store.ListPayments(botID, "waiting", 8)
	botInfo, _ := s.store.GetBot(botID, false)
	writeJSON(w, 200, map[string]any{
		"ok":                 true,
		"version":            version.Current,
		"commit":             version.Commit,
		"short_commit":       version.ShortCommit(),
		"current_user":       r.Header.Get("X-MB-User"),
		"current_role":       r.Header.Get("X-MB-Role"),
		"active_bot_id":      botID,
		"active_bot":         botInfo,
		"needs_first_server": stats.ServersTotal == 0,
		"stats":              stats,
		"bot":                s.bots.Status(botID),
		"servers":            srvs,
		"recent_orders":      ords,
		"waiting_payments":   pays,
	})
}
