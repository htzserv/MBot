package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/version"
)

type tgMiniAppUser struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

// verifyTelegramInitData validates Telegram WebApp initData cryptographically using HMAC-SHA256
// strictly following https://core.telegram.org/bots/webapps#validating-data-received-via-the-mini-app
func verifyTelegramInitData(rawInitData, botToken string) (*tgMiniAppUser, bool) {
	rawInitData = strings.TrimSpace(rawInitData)
	rawInitData = strings.TrimPrefix(rawInitData, "#")
	rawInitData = strings.TrimPrefix(rawInitData, "?")
	botToken = strings.TrimSpace(botToken)
	if rawInitData == "" || botToken == "" {
		return nil, false
	}
	// If caller passed the full Telegram fragment containing tgWebAppData=..., unwrap it cleanly.
	if strings.Contains(rawInitData, "tgWebAppData=") {
		if outer, oerr := url.ParseQuery(rawInitData); oerr == nil {
			if inner := strings.TrimSpace(outer.Get("tgWebAppData")); inner != "" {
				rawInitData = inner
			}
		}
	}
	vals, err := url.ParseQuery(rawInitData)
	if err != nil {
		return nil, false
	}
	gotHash := strings.ToLower(strings.TrimSpace(vals.Get("hash")))
	if gotHash == "" {
		return nil, false
	}
	adStr := strings.TrimSpace(vals.Get("auth_date"))
	if adStr == "" {
		return nil, false
	}
	ad, aerr := strconv.ParseInt(adStr, 10, 64)
	if aerr != nil || ad <= 0 {
		return nil, false
	}
	age := time.Since(time.Unix(ad, 0))
	if age > 24*time.Hour || age < -5*time.Minute {
		return nil, false
	}

	keys := make([]string, 0, len(vals))
	for k := range vals {
		if k == "hash" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+vals.Get(k))
	}
	dataCheckString := strings.Join(lines, "\n")

	secretMAC := hmac.New(sha256.New, []byte("WebAppData"))
	secretMAC.Write([]byte(botToken))
	secretKey := secretMAC.Sum(nil)

	checkMAC := hmac.New(sha256.New, secretKey)
	checkMAC.Write([]byte(dataCheckString))
	wantHash := hex.EncodeToString(checkMAC.Sum(nil))
	if !hmac.Equal([]byte(wantHash), []byte(gotHash)) {
		return nil, false
	}

	userRaw := strings.TrimSpace(vals.Get("user"))
	if userRaw == "" {
		return nil, false
	}
	var u tgMiniAppUser
	if json.Unmarshal([]byte(userRaw), &u) != nil || u.ID <= 0 {
		return nil, false
	}
	return &u, true
}

func parseAdminIDCSV(raw string) map[int64]bool {
	out := map[int64]bool{}
	for _, f := range strings.FieldsFunc(raw, func(r rune) bool {
		return r == ',' || r == ' ' || r == '\n' || r == ';' || r == '\t'
	}) {
		if id, err := strconv.ParseInt(strings.TrimSpace(f), 10, 64); err == nil && id > 0 {
			out[id] = true
		}
	}
	return out
}

// resolveTelegramMiniAppAdmin strictly authorizes ONLY Owners (Master Admins) and enabled Bot Admins
// for the Telegram Mini App. Non-admin reseller operators and regular customers are denied.
// Returns (displayName, isSuperAdmin, allowed).
func (s *Server) resolveTelegramMiniAppAdmin(botID, tgID int64) (string, bool, bool) {
	if botID <= 0 || tgID <= 0 {
		return "", false, false
	}
	st := s.store.GetBotSettings(botID)
	if parseAdminIDCSV(st.AdminIDs)[tgID] {
		return "Owner", true, true
	}
	if a, ok := s.store.GetTGAdmin(botID, tgID); ok {
		if !a.Enabled {
			return "", false, false
		}
		return a.Name, a.SuperAdmin, true
	}
	if op, ok := s.store.GetAdminBotOperatorByTG(botID, tgID); ok {
		if !op.Enabled || !op.SuperAdmin {
			return "", false, false
		}
		return op.Name, true, true
	}
	return "", false, false
}

// handleMiniAppAuth verifies Telegram WebApp initData and issues a scoped Admin/Owner-Only session token.
func (s *Server) handleMiniAppAuth(w http.ResponseWriter, r *http.Request) {
	var req struct {
		InitData string `json:"init_data"`
		BotID    int64  `json:"bot_id"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	initData := strings.TrimSpace(req.InitData)
	if initData == "" {
		fail(w, http.StatusUnauthorized, "اطلاعات احراز هویت تلگرام ارسال نشده است؛ لطفاً مینی‌اپ را از داخل ربات تلگرام باز کنید.")
		return
	}

	botsList, _ := s.store.ListBots(true)
	if len(botsList) == 0 {
		st1 := s.store.GetBotSettings(1)
		if strings.TrimSpace(st1.BotToken) != "" {
			botsList = []db.BotInstance{{ID: 1, Name: st1.BrandName, BotToken: st1.BotToken, Enabled: true}}
		}
	}

	var matchedBot *db.BotInstance
	var tgUser *tgMiniAppUser

	if req.BotID > 0 {
		for i := range botsList {
			if botsList[i].ID == req.BotID {
				tok := strings.TrimSpace(botsList[i].BotToken)
				if tok == "" {
					tok = strings.TrimSpace(s.store.GetBotSettings(botsList[i].ID).BotToken)
				}
				if u, ok := verifyTelegramInitData(initData, tok); ok {
					matchedBot = &botsList[i]
					tgUser = u
				}
				break
			}
		}
	}
	if matchedBot == nil {
		for i := range botsList {
			tok := strings.TrimSpace(botsList[i].BotToken)
			if tok == "" {
				tok = strings.TrimSpace(s.store.GetBotSettings(botsList[i].ID).BotToken)
			}
			if tok == "" {
				continue
			}
			if u, ok := verifyTelegramInitData(initData, tok); ok {
				matchedBot = &botsList[i]
				tgUser = u
				break
			}
		}
	}

	if matchedBot == nil || tgUser == nil {
		fail(w, http.StatusUnauthorized, "امضای امنیتی تلگرام نامعتبر یا منقضی است؛ مینی‌اپ را ببندید و دوباره از ربات باز کنید.")
		return
	}

	admName, isSuper, allowed := s.resolveTelegramMiniAppAdmin(matchedBot.ID, tgUser.ID)
	if !allowed {
		fail(w, http.StatusForbidden, "دسترسی غیرمجاز — این مینی‌اپ فقط مخصوص مالک و ادمین‌های ربات است.")
		return
	}

	role := "bot_admin"
	if isSuper && matchedBot.ID == 1 {
		role = "superadmin"
	}
	if admName == "" {
		admName = strings.TrimSpace(tgUser.FirstName + " " + tgUser.LastName)
	}
	if admName == "" {
		admName = tgUser.Username
	}
	token := s.signMiniAppToken(tgUser.ID, role, matchedBot.ID)
	st := s.store.GetBotSettings(matchedBot.ID)
	bStat := s.bots.Status(matchedBot.ID)

	writeJSON(w, 200, map[string]any{
		"ok":           true,
		"token":        token,
		"bot_id":       matchedBot.ID,
		"role":         role,
		"is_super":     isSuper,
		"admin_name":   admName,
		"tg_id":        tgUser.ID,
		"bot_username": bStat.BotUsername,
		"brand_name":   st.BrandName,
		"version":      version.Current,
	})
}

// handleMiniAppBootstrap returns full dashboard state in one fast call for the unified Web App / Mini App.
func (s *Server) handleMiniAppBootstrap(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	role := r.Header.Get("X-MB-Role")
	st := s.store.GetBotSettings(botID)
	prods, _ := s.store.ListProducts(botID, 0, false)
	cats, _ := s.store.ListCategories(botID, false)
	srvs, _ := s.store.ListServers(botID, false)
	ops, _ := s.store.ListAdminBotOperators(botID)
	stats := s.store.GetDashboardStats(botID)
	ords, _ := s.store.ListOrders(botID, 0, 40)
	pays, _ := s.store.ListPayments(botID, "", 40)
	tuts, _ := s.store.ListTutorials(botID, "", false)
	coupons, _ := s.store.ListCoupons(botID)
	agents, _ := s.store.ListAgents(botID)
	groups, _ := s.store.ListUserGroups(botID)
	presets, _ := s.store.ListPresets(botID)
	tickets, _ := s.store.ListTickets(botID, "", 40)
	bStat := s.bots.Status(botID)

	isSuper := role == "superadmin"
	var botsList []db.BotInstance
	if isSuper {
		botsList, _ = s.store.ListBots(false)
	} else if bi, berr := s.store.GetBot(botID, false); berr == nil && bi != nil {
		botsList = []db.BotInstance{*bi}
	}
	writeJSON(w, 200, map[string]any{
		"ok":               true,
		"version":          version.Current,
		"commit":           version.ShortCommit(),
		"bot_id":           botID,
		"role":             role,
		"is_super":         isSuper,
		"current_user":     r.Header.Get("X-MB-User"),
		"bot_username":     bStat.BotUsername,
		"bot_online":       bStat.Connected,
		"bot_error":        bStat.LastError,
		"stats":            stats,
		"recent_orders":    ords,
		"waiting_payments": pays,
		"bots":             botsList,
		"settings":         st,
		"products":         prods,
		"categories":       cats,
		"servers":          srvs,
		"operators":        ops,
		"tutorials":        tuts,
		"coupons":          coupons,
		"agents":           agents,
		"groups":           groups,
		"presets":          presets,
		"tickets":          tickets,
	})
}
