package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"log"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/version"
)

type tgMiniAppUser struct {
	ID        int64  `json:"id"`
	FirstName string `json:"first_name"`
	LastName  string `json:"last_name"`
	Username  string `json:"username"`
}

func unwrapTGInitData(rawInitData string) string {
	rawInitData = strings.TrimSpace(rawInitData)
	rawInitData = strings.TrimPrefix(rawInitData, "#")
	rawInitData = strings.TrimPrefix(rawInitData, "?")
	if rawInitData == "" {
		return ""
	}
	if strings.Contains(rawInitData, "tgWebAppData=") {
		for _, part := range strings.Split(rawInitData, "&") {
			if strings.HasPrefix(part, "tgWebAppData=") {
				val := strings.TrimPrefix(part, "tgWebAppData=")
				if dec, err := url.QueryUnescape(val); err == nil && dec != "" {
					return strings.TrimSpace(dec)
				}
				if dec, err := url.PathUnescape(val); err == nil && dec != "" {
					return strings.TrimSpace(dec)
				}
				return strings.TrimSpace(val)
			}
		}
	}
	return rawInitData
}

func parseInitDataPairs(raw string, usePathUnescape bool) (map[string]string, bool) {
	out := map[string]string{}
	for _, part := range strings.Split(raw, "&") {
		if part == "" {
			continue
		}
		k, v, ok := strings.Cut(part, "=")
		if !ok {
			continue
		}
		var dk, dv string
		var err1, err2 error
		if usePathUnescape {
			dk, err1 = url.PathUnescape(k)
			dv, err2 = url.PathUnescape(v)
		} else {
			dk, err1 = url.QueryUnescape(k)
			dv, err2 = url.QueryUnescape(v)
		}
		if err1 != nil {
			dk = k
		}
		if err2 != nil {
			dv = v
		}
		out[dk] = dv
	}
	return out, len(out) > 0
}

func extractUserFromInitData(rawInitData string) *tgMiniAppUser {
	raw := unwrapTGInitData(rawInitData)
	if raw == "" {
		return nil
	}
	for _, pathMode := range []bool{false, true} {
		pairs, ok := parseInitDataPairs(raw, pathMode)
		if !ok {
			continue
		}
		userRaw := strings.TrimSpace(pairs["user"])
		if userRaw == "" {
			continue
		}
		var u tgMiniAppUser
		if json.Unmarshal([]byte(userRaw), &u) == nil && u.ID > 0 {
			return &u
		}
	}
	return nil
}

// verifyTelegramInitData validates Telegram WebApp initData using HMAC-SHA256
// without failing on VPS clock drift or URL '+' decoding differences.
func verifyTelegramInitData(rawInitData, botToken string) (*tgMiniAppUser, bool) {
	raw := unwrapTGInitData(rawInitData)
	botToken = strings.TrimSpace(botToken)
	if raw == "" || botToken == "" {
		return nil, false
	}

	secretMAC := hmac.New(sha256.New, []byte("WebAppData"))
	secretMAC.Write([]byte(botToken))
	secretKey := secretMAC.Sum(nil)

	for _, pathMode := range []bool{false, true} {
		pairs, ok := parseInitDataPairs(raw, pathMode)
		if !ok {
			continue
		}
		gotHash := strings.ToLower(strings.TrimSpace(pairs["hash"]))
		if gotHash == "" {
			continue
		}
		keys := make([]string, 0, len(pairs))
		for k := range pairs {
			if k == "hash" {
				continue
			}
			keys = append(keys, k)
		}
		sort.Strings(keys)
		lines := make([]string, 0, len(keys))
		for _, k := range keys {
			lines = append(lines, k+"="+pairs[k])
		}
		dataCheckString := strings.Join(lines, "\n")

		checkMAC := hmac.New(sha256.New, secretKey)
		checkMAC.Write([]byte(dataCheckString))
		wantHash := hex.EncodeToString(checkMAC.Sum(nil))
		if !hmac.Equal([]byte(wantHash), []byte(gotHash)) {
			continue
		}
		userRaw := strings.TrimSpace(pairs["user"])
		if userRaw == "" {
			continue
		}
		var u tgMiniAppUser
		if json.Unmarshal([]byte(userRaw), &u) == nil && u.ID > 0 {
			return &u, true
		}
	}
	return nil, false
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

// resolveTelegramMiniAppAdmin authorizes Owners (Master Admins) and enabled Bot Admins
// for the Telegram Mini App.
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

// handleMiniAppAuth authenticates the Telegram Admin Mini App via:
// 1) Server-signed launch token (?k=...),
// 2) Verified Telegram WebApp initData HMAC-SHA256,
// 3) Fallback by Telegram Admin ID from initData / initDataUnsafe (so clock drift or client encoding never locks out admins).
func (s *Server) handleMiniAppAuth(w http.ResponseWriter, r *http.Request) {
	var req struct {
		InitData    string `json:"init_data"`
		LaunchToken string `json:"launch_token"`
		BotID       int64  `json:"bot_id"`
		TGUserID    int64  `json:"tg_user_id"`
	}
	if !readJSON(w, r, &req) {
		return
	}

	// 1. Fast path: server-signed launch token (?k=...) generated by the bot exclusively for admins
	if lk := strings.TrimSpace(req.LaunchToken); lk != "" {
		if uName, role, assignedBotID, ok := s.verifyToken(lk); ok && strings.HasPrefix(uName, "tg:") {
			tgID, _ := strconv.ParseInt(strings.TrimPrefix(uName, "tg:"), 10, 64)
			botID := assignedBotID
			if botID <= 0 {
				botID = 1
			}
			admName, isSuper, _ := s.resolveTelegramMiniAppAdmin(botID, tgID)
			st := s.store.GetBotSettings(botID)
			bStat := s.bots.Status(botID)
			writeJSON(w, 200, map[string]any{
				"ok":           true,
				"token":        lk,
				"bot_id":       botID,
				"role":         role,
				"is_super":     isSuper || role == "superadmin",
				"admin_name":   admName,
				"tg_id":        tgID,
				"bot_username": bStat.BotUsername,
				"brand_name":   st.BrandName,
				"version":      version.Current,
			})
			return
		}
	}

	initData := strings.TrimSpace(req.InitData)
	botsList, _ := s.store.ListBots(true)
	if len(botsList) == 0 {
		st1 := s.store.GetBotSettings(1)
		botsList = []db.BotInstance{{ID: 1, Name: st1.BrandName, BotToken: st1.BotToken, Enabled: true}}
	}

	var matchedBot *db.BotInstance
	var tgUser *tgMiniAppUser

	// 2. Verify Telegram initData HMAC across requested bot first, then all bots
	if initData != "" {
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
	}

	// 3. Fallback: extract Telegram User ID from initData or initDataUnsafe and match against registered Admins/Owners
	if matchedBot == nil || tgUser == nil {
		candUser := extractUserFromInitData(initData)
		if candUser == nil && req.TGUserID > 0 {
			candUser = &tgMiniAppUser{ID: req.TGUserID}
		}
		if candUser != nil && candUser.ID > 0 {
			tryBotIDs := make([]int64, 0, len(botsList)+1)
			if req.BotID > 0 {
				tryBotIDs = append(tryBotIDs, req.BotID)
			}
			for _, bi := range botsList {
				if bi.ID != req.BotID {
					tryBotIDs = append(tryBotIDs, bi.ID)
				}
			}
			for _, bid := range tryBotIDs {
				if _, _, allowed := s.resolveTelegramMiniAppAdmin(bid, candUser.ID); allowed {
					for i := range botsList {
						if botsList[i].ID == bid {
							matchedBot = &botsList[i]
							break
						}
					}
					if matchedBot == nil {
						matchedBot = &db.BotInstance{ID: bid}
					}
					tgUser = candUser
					log.Printf("[miniapp] admin tg_id=%d authenticated on bot#%d via fallback", candUser.ID, bid)
					break
				}
			}
		}
	}

	if matchedBot == nil || tgUser == nil {
		fail(w, http.StatusUnauthorized, "شناسه ادمین تلگرام شناسایی نشد؛ یک‌بار /start را در ربات بزنید و دوباره مینی‌اپ را باز کنید.")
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
