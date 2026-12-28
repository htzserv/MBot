package fulfill

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"math"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/mlicense"
	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/xui"
)

type Notifier func(botID, chatID int64, htmlText string)

type Service struct {
	Store      *db.Store
	Notify     Notifier
	DeliverVPN func(botID, orderID int64)
	LogTopic   func(botID int64, topicKey, htmlText string)

	ordMuGuard sync.Mutex
	ordLocks   map[int64]*sync.Mutex
}

func (s *Service) lockOrder(orderID int64) func() {
	s.ordMuGuard.Lock()
	if s.ordLocks == nil {
		s.ordLocks = map[int64]*sync.Mutex{}
	}
	if len(s.ordLocks) > 4096 {
		s.ordLocks = map[int64]*sync.Mutex{}
	}
	m, ok := s.ordLocks[orderID]
	if !ok {
		m = &sync.Mutex{}
		s.ordLocks[orderID] = m
	}
	s.ordMuGuard.Unlock()
	m.Lock()
	return m.Unlock
}

func (s *Service) resolveOrderIPLimit(botID, productID int64) int {
	if productID > 0 {
		if prod, err := s.Store.GetProduct(productID); err == nil && prod != nil && prod.IPLimit > 0 {
			return prod.IPLimit
		}
	}
	st := s.Store.GetBotSettings(botID)
	if st.DefaultIPLimit > 0 {
		return st.DefaultIPLimit
	}
	return 0
}

var cleanNameRe = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func randHex4() string {
	b := make([]byte, 2)
	_, _ = io.ReadFull(rand.Reader, b)
	return hex.EncodeToString(b)
}

func randToken(length int, kind string) string {
	if length < 3 {
		length = 4
	}
	if length > 12 {
		length = 12
	}
	var alphabet string
	switch strings.ToLower(strings.TrimSpace(kind)) {
	case "digits":
		alphabet = "0123456789"
	case "letters":
		alphabet = "abcdefghjkmnpqrstuvwxyz"
	case "alnum":
		alphabet = "abcdefghjkmnpqrstuvwxyz23456789"
	default: // hex
		alphabet = "0123456789abcdef"
	}
	raw := make([]byte, length)
	_, _ = io.ReadFull(rand.Reader, raw)
	out := make([]byte, length)
	n := byte(len(alphabet))
	for i, b := range raw {
		out[i] = alphabet[b%n]
	}
	return string(out)
}

func normSep(sep string) string {
	switch sep {
	case "-", "", ".":
		return sep
	default:
		return "_"
	}
}

func cleanToken(s string, maxLen int) string {
	c := strings.Trim(cleanNameRe.ReplaceAllString(strings.TrimSpace(s), ""), "_-.")
	if maxLen > 0 && len(c) > maxLen {
		c = c[:maxLen]
	}
	return c
}

func joinParts(sep string, parts ...string) string {
	var kept []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			kept = append(kept, p)
		}
	}
	return strings.Join(kept, sep)
}

func renderUsernameTemplate(tpl, pfx, sfx, actor, custom string, tgID, seq int64, rTok string) string {
	if strings.TrimSpace(tpl) == "" {
		return ""
	}
	dateStr := time.Now().Format("060102")
	numStr := fmt.Sprintf("%03d", seq)
	idStr := fmt.Sprintf("%d", tgID)
	if tgID <= 0 {
		idStr = rTok
	}
	rep := strings.NewReplacer(
		"{prefix}", pfx,
		"{suffix}", sfx,
		"{user}", actor,
		"{admin}", actor,
		"{custom}", custom,
		"{tg_id}", idStr,
		"{num}", numStr,
		"{rand}", rTok,
		"{date}", dateStr,
	)
	return cleanToken(rep.Replace(tpl), 42)
}

func (s *Service) notifyUser(botID, uid int64, msg string) {
	if s.Notify != nil && uid != 0 && msg != "" {
		s.Notify(botID, uid, msg)
	}
}

func (s *Service) logTopic(botID int64, key, msg string) {
	if s.LogTopic != nil && key != "" && msg != "" {
		s.LogTopic(botID, key, msg)
	}
}

func (s *Service) userLabel(botID, uid int64) string {
	if uid <= 0 {
		return "سیستم"
	}
	if u, err := s.Store.GetUser(botID, uid); err == nil && u != nil {
		name := strings.TrimSpace(u.FullName)
		if name == "" {
			name = fmt.Sprintf("کاربر %d", uid)
		}
		if strings.TrimSpace(u.Username) != "" {
			return fmt.Sprintf("%s (@%s · <code>%d</code>)", html.EscapeString(name), html.EscapeString(strings.TrimPrefix(u.Username, "@")), uid)
		}
		return fmt.Sprintf("%s (<code>%d</code>)", html.EscapeString(name), uid)
	}
	return fmt.Sprintf("<code>%d</code>", uid)
}

func ParseInboundIDs(csv string, serverInboundsJSON string) []int {
	var out []int
	seen := map[int]bool{}
	if strings.TrimSpace(csv) != "" {
		for _, part := range strings.Split(csv, ",") {
			if v, err := strconv.Atoi(strings.TrimSpace(part)); err == nil && v > 0 && !seen[v] {
				seen[v] = true
				out = append(out, v)
			}
		}
	}
	if len(out) > 0 {
		return out
	}
	var list []xui.InboundInfo
	if json.Unmarshal([]byte(serverInboundsJSON), &list) == nil {
		for _, inb := range list {
			if inb.ID > 0 && !seen[inb.ID] {
				seen[inb.ID] = true
				out = append(out, inb.ID)
			}
		}
	}
	return out
}

// GenerateClientEmail builds a 3X-UI client email using the Client User Creation settings
// (with per-reseller AgentProfile naming overrides when the buyer is an active Agent).
func (s *Service) GenerateClientEmail(botID, userID, orderID int64, customName string) string {
	st := s.Store.GetBotSettings(botID)
	if ag := s.Store.GetAgentByTelegram(botID, userID); ag != nil {
		ap := ag.Profile
		if strings.TrimSpace(ap.UsernamePrefix) != "" {
			st.UsernamePrefix = ap.UsernamePrefix
		}
		if strings.TrimSpace(ap.UsernameSuffix) != "" {
			st.UsernameSuffix = ap.UsernameSuffix
		}
		if strings.TrimSpace(ap.UsernamePattern) != "" {
			st.UsernamePattern = ap.UsernamePattern
		}
		if ap.UsernameSep == "none" {
			st.UsernameSep = ""
		} else if strings.TrimSpace(ap.UsernameSep) != "" {
			st.UsernameSep = ap.UsernameSep
		}
		if ap.UsernameRandLen >= 3 && ap.UsernameRandLen <= 12 {
			st.UsernameRandLen = ap.UsernameRandLen
		}
		if strings.TrimSpace(ap.UsernameRandType) != "" {
			st.UsernameRandType = ap.UsernameRandType
		}
		if strings.TrimSpace(ap.UsernameTemplate) != "" {
			st.UsernameTemplate = ap.UsernameTemplate
		}
	}
	pfx := cleanToken(st.UsernamePrefix, 16)
	if pfx == "" {
		pfx = "mb"
	}
	sfx := cleanToken(st.UsernameSuffix, 12)
	sep := normSep(st.UsernameSep)
	rLen := st.UsernameRandLen
	if rLen < 3 || rLen > 12 {
		rLen = 4
	}
	rTok := randToken(rLen, st.UsernameRandType)
	customClean := cleanToken(customName, 24)

	actor := fmt.Sprintf("u%d", userID)
	if u, err := s.Store.GetUser(botID, userID); err == nil && u.Username != "" {
		if c := cleanToken(u.Username, 18); c != "" {
			actor = c
		}
	}

	switch st.UsernamePattern {
	case "custom_tpl":
		seq := int64(0)
		if strings.Contains(st.UsernameTemplate, "{num}") {
			seq = s.Store.NextOrderSequence(botID)
		}
		baseActor := actor
		if customClean != "" {
			baseActor = customClean
		}
		if res := renderUsernameTemplate(st.UsernameTemplate, pfx, sfx, baseActor, customClean, userID, seq, rTok); res != "" {
			return res
		}
		return joinParts(sep, pfx, rTok, sfx)
	case "prefix_rand":
		if customClean != "" {
			return joinParts(sep, pfx, customClean, rTok, sfx)
		}
		return joinParts(sep, pfx, rTok, sfx)
	case "prefix_seq":
		seq := fmt.Sprintf("%03d", s.Store.NextOrderSequence(botID))
		if customClean != "" {
			return joinParts(sep, pfx, customClean, seq, sfx)
		}
		return joinParts(sep, pfx, seq, sfx)
	case "tg_user_seq":
		seq := fmt.Sprintf("%d", s.Store.NextOrderSequence(botID))
		return joinParts(sep, actor, seq, sfx)
	case "custom_user":
		if customClean != "" {
			return joinParts(sep, pfx, customClean, sfx)
		}
		return joinParts(sep, pfx, fmt.Sprintf("%d", userID), rTok, sfx)
	case "custom_user_rand":
		if customClean != "" {
			return joinParts(sep, pfx, customClean, rTok, sfx)
		}
		return joinParts(sep, pfx, fmt.Sprintf("%d", userID), rTok, sfx)
	default: // prefix_uid_rand
		if customClean != "" {
			return joinParts(sep, pfx, customClean, sfx)
		}
		return joinParts(sep, pfx, fmt.Sprintf("%d", userID), rTok, sfx)
	}
}

// GenerateAdminClientEmail builds a 3X-UI client email using the independent Admin (Seller) User Creation settings.
func (s *Service) GenerateAdminClientEmail(botID, adminTGID int64, adminName, customName string) string {
	st := s.Store.GetBotSettings(botID)
	customClean := cleanToken(customName, 28)
	pfx := cleanToken(st.AdminUsernamePrefix, 16)
	sfx := cleanToken(st.AdminUsernameSuffix, 12)
	sep := normSep(st.AdminUsernameSep)
	rLen := st.AdminUsernameRandLen
	if rLen < 3 || rLen > 12 {
		rLen = 4
	}
	rTok := randToken(rLen, st.AdminUsernameRandType)
	admClean := cleanToken(adminName, 14)
	if admClean == "" {
		admClean = "adm"
	}

	if customClean != "" {
		if st.AdminUsernamePattern == "custom_tpl" && strings.Contains(st.AdminUsernameTemplate, "{custom}") {
			seq := int64(0)
			if strings.Contains(st.AdminUsernameTemplate, "{num}") {
				seq = s.Store.NextOrderSequence(botID)
			}
			if res := renderUsernameTemplate(st.AdminUsernameTemplate, pfx, sfx, admClean, customClean, adminTGID, seq, rTok); res != "" {
				return res
			}
		}
		return customClean
	}

	if pfx == "" {
		pfx = "adm"
	}
	switch strings.TrimSpace(st.AdminUsernamePattern) {
	case "custom_tpl":
		seq := int64(0)
		if strings.Contains(st.AdminUsernameTemplate, "{num}") {
			seq = s.Store.NextOrderSequence(botID)
		}
		if res := renderUsernameTemplate(st.AdminUsernameTemplate, pfx, sfx, admClean, "", adminTGID, seq, rTok); res != "" {
			return res
		}
		return joinParts(sep, pfx, rTok, sfx)
	case "prefix_seq":
		seq := fmt.Sprintf("%03d", s.Store.NextOrderSequence(botID))
		return joinParts(sep, pfx, seq, sfx)
	case "admin_seq":
		seq := fmt.Sprintf("%03d", s.Store.NextOrderSequence(botID))
		return joinParts(sep, admClean, seq, sfx)
	case "admin_rand":
		return joinParts(sep, admClean, rTok, sfx)
	case "prefix_uid_rand":
		idStr := fmt.Sprintf("%d", adminTGID)
		if adminTGID <= 0 {
			idStr = "web"
		}
		return joinParts(sep, pfx, idStr, rTok, sfx)
	default: // prefix_rand
		return joinParts(sep, pfx, rTok, sfx)
	}
}

func (s *Service) RewardReferrer(botID, buyerID, amountIRR int64) {
	st := s.Store.GetBotSettings(botID)
	if amountIRR <= 0 {
		return
	}
	u, err := s.Store.GetUser(botID, buyerID)
	if err != nil || u.ReferredBy <= 0 || u.ReferredBy == buyerID {
		return
	}
	percent := st.ReferralPercent
	if !st.ReferralEnabled {
		percent = 0
	}
	// Registered agents earn their own commission rate (or none, when discount-only).
	if ag := s.Store.GetAgentByTelegram(botID, u.ReferredBy); ag != nil {
		if ag.CanInvite && ag.HasCommission() {
			percent = ag.CommissionPercent
		} else {
			percent = 0
		}
	}
	if percent <= 0 {
		return
	}
	comm := (amountIRR * int64(percent)) / 100
	if comm <= 0 {
		return
	}
	newBal, err := s.Store.CreditReferralCommission(botID, u.ReferredBy, comm)
	if err == nil {
		s.notifyUser(botID, u.ReferredBy, fmt.Sprintf(
			"◎ <b>پورسانت دعوت از دوستان واریز شد</b>\n────────────────────\n▪ مبلغ پورسانت: <b>%d تومان</b> (%d%%)\n▪ موجودی فعلی کیف پول: <b>%d تومان</b>",
			comm, percent, newBal,
		))
		s.logTopic(botID, "referrals", fmt.Sprintf(
			"🎁 <b>پورسانت دعوت واریز شد</b>\n────────────────────\n▪ معرف: %s\n▪ خریدار: %s\n▪ مبلغ خرید: <b>%d تومان</b>\n▪ پورسانت (%d%%): <b>+%d تومان</b>\n▪ موجودی جدید معرف: <b>%d تومان</b>",
			s.userLabel(botID, u.ReferredBy), s.userLabel(botID, buyerID), amountIRR, percent, comm, newBal,
		))
	}
}

func (s *Service) ProvisionTrial(botID, userID int64) (*db.Order, error) {
	st := s.Store.GetBotSettings(botID)
	if !st.TrialEnabled {
		return nil, fmt.Errorf("اکانت تست رایگان در حال حاضر غیرفعال است")
	}
	srvID := st.TrialServerID
	if srvID <= 0 {
		srvs, _ := s.Store.ListServers(botID, false)
		for _, sv := range srvs {
			if sv.Enabled {
				srvID = sv.ID
				break
			}
		}
	}
	if srvID <= 0 {
		return nil, fmt.Errorf("هیچ سرور فعالی برای اکانت تست تنظیم نشده است")
	}
	if err := s.Store.IncrementTrialUsed(botID, userID, st.TrialMaxPerUsr); err != nil {
		s.logTopic(botID, "errors", fmt.Sprintf(
			"⭕ <b>تلاش ناموفق دریافت اکانت تست</b>\n────────────────────\n▪ کاربر: %s\n▪ علت: سهمیه اکانت تست قبلاً مصرف شده است",
			s.userLabel(botID, userID),
		))
		return nil, fmt.Errorf("شما قبلاً از سهمیه اکانت تست رایگان خود استفاده کرده‌اید")
	}
	srv, err := s.Store.GetServer(srvID, true)
	if err != nil || srv.BotID != botID {
		s.Store.DecrementTrialUsed(botID, userID)
		return nil, fmt.Errorf("سرور اکانت تست یافت نشد")
	}
	inbIDs := ParseInboundIDs("", srv.InboundsJSON)
	if len(inbIDs) == 0 {
		s.Store.DecrementTrialUsed(botID, userID)
		return nil, fmt.Errorf("هیچ اینباندی روی سرور %s انتخاب نشده است", srv.Name)
	}
	email := fmt.Sprintf("trial_%d_%s", userID, randHex4())
	totalBytes := int64(st.TrialTrafficMB) * 1024 * 1024
	dur := time.Duration(st.TrialHours) * time.Hour
	var created *xui.CreatedClient
	err = s.xuiCall(botID, srv, func(cli *xui.Client) error {
		var e error
		created, e = cli.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, 0, 0, "MBot Free Trial")
		return e
	})
	if err != nil {
		s.Store.DecrementTrialUsed(botID, userID)
		s.logTopic(botID, "errors", fmt.Sprintf(
			"❌ <b>خطا در ساخت اکانت تست روی 3X-UI</b>\n────────────────────\n▪ کاربر: %s\n▪ سرور: <b>%s</b>\n▪ خطا: <code>%s</code>",
			s.userLabel(botID, userID), html.EscapeString(srv.Name), html.EscapeString(err.Error()),
		))
		return nil, err
	}
	subBase := strings.TrimRight(srv.SubBaseURL, "/")
	if subBase == "" {
		subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
	}
	subURL := subBase + "/" + created.SubID
	ord := &db.Order{
		BotID:         botID,
		OrderCode:     fmt.Sprintf("TRL-%s%s", strings.ToUpper(randHex4()), strings.ToUpper(randHex4())),
		UserID:        userID,
		ProductID:     0,
		ProductName:   fmt.Sprintf("تست رایگان (%dMB · %dh)", st.TrialTrafficMB, st.TrialHours),
		ProductKind:   "vpn_3xui",
		ServerID:      srv.ID,
		AmountIRR:     0,
		AmountUSD:     "0",
		Status:        "active",
		ClientEmail:   created.Email,
		ClientUUID:    created.UUID,
		SubID:         created.SubID,
		SubURL:        subURL,
		DeliveredData: fmt.Sprintf("Trial Subscription: %s", subURL),
		ExpiresAt:     created.ExpiresAt,
	}
	oid, err := s.Store.CreateOrder(ord)
	if err != nil {
		s.Store.DecrementTrialUsed(botID, userID)
		_ = s.xuiCall(botID, srv, func(cli *xui.Client) error {
			return cli.DeleteClient(inbIDs, created.UUID, created.Email)
		})
		return nil, err
	}
	s.logTopic(botID, "trials", fmt.Sprintf(
		"🔑 <b>جزئیات ساخت اکانت تست جدید</b>\n────────────────────\n▪ کاربر: %s\n▪ سرور: <b>%s</b>\n▪ نام کانفیگ: <code>%s</code>\n▪ حجم: <b>%d MB</b> | مدت: <b>%d ساعت</b>\n▪ کد سفارش: <code>%s</code>",
		s.userLabel(botID, userID), html.EscapeString(srv.Name), html.EscapeString(created.Email), st.TrialTrafficMB, st.TrialHours, html.EscapeString(ord.OrderCode),
	))
	return s.Store.GetOrder(oid)
}

// ProvisionCustomPlan provisions a custom volume/duration 3X-UI client chosen by the user.
func (s *Service) ProvisionCustomPlan(botID, userID int64, gb, days int, customName string, priceIRR int64) (*db.Order, error) {
	st := s.Store.GetBotSettings(botID)
	ag := s.Store.GetAgentByTelegram(botID, userID)
	srvID := st.CustomPlanServerID
	if ag != nil && ag.Profile.ServerID > 0 {
		srvID = ag.Profile.ServerID
	}
	if srvID <= 0 {
		srvs, _ := s.Store.ListServers(botID, false)
		for _, sv := range srvs {
			if sv.Enabled {
				srvID = sv.ID
				break
			}
		}
	}
	if srvID <= 0 {
		return nil, fmt.Errorf("هیچ سرور فعالی برای ساخت سرویس دلخواه یافت نشد")
	}
	srv, err := s.Store.GetServer(srvID, true)
	if err != nil || srv.BotID != botID {
		return nil, fmt.Errorf("سرور انتخاب‌شده یافت نشد")
	}
	inbCSV := ""
	if ag != nil && strings.TrimSpace(ag.Profile.InboundIDs) != "" {
		inbCSV = ag.Profile.InboundIDs
	}
	inbIDs := ParseInboundIDs(inbCSV, srv.InboundsJSON)
	if len(inbIDs) == 0 {
		return nil, fmt.Errorf("هیچ اینباندی روی سرور %s تنظیم نشده است", srv.Name)
	}
	ord := &db.Order{
		BotID:       botID,
		OrderCode:   "CST-" + strings.ToUpper(randHex4()+randHex4()),
		UserID:      userID,
		ProductID:   0,
		ProductName: fmt.Sprintf("سرویس دلخواه (%dGB · %d روز)", gb, days),
		ProductKind: "vpn_3xui",
		ServerID:    srv.ID,
		AmountIRR:   priceIRR,
		AmountUSD:   "0",
		Status:      "pending",
	}
	oid, err := s.Store.CreateOrder(ord)
	if err != nil {
		return nil, err
	}
	if gb < 0 || gb > 10000 || days < 0 || days > 3650 {
		return nil, fmt.Errorf("مقادیر حجم یا مدت خارج از بازه مجاز است")
	}
	email := s.GenerateClientEmail(botID, userID, oid, customName)
	var totalBytes int64
	if gb > 0 {
		totalBytes = int64(gb) * 1024 * 1024 * 1024
	}
	var dur time.Duration
	if days > 0 {
		dur = time.Duration(days) * 24 * time.Hour
	}
	ipLim := st.DefaultIPLimit
	if ag != nil && ag.Profile.DefaultIPLimit != nil && *ag.Profile.DefaultIPLimit >= 0 {
		ipLim = *ag.Profile.DefaultIPLimit
	}
	if ipLim < 0 {
		ipLim = 0
	}
	resetDays := xui.ResetDaysFromPolicy(st.TrafficResetPolicy)
	var created *xui.CreatedClient
	err = s.xuiCall(botID, srv, func(cli *xui.Client) error {
		var e error
		created, e = cli.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, ipLim, resetDays, "MBot Custom #"+ord.OrderCode)
		return e
	})
	if err != nil {
		_ = s.Store.UpdateOrderDelivery(oid, "failed", email, "", "", "", err.Error(), 0)
		s.logTopic(botID, "errors", fmt.Sprintf(
			"❌ <b>خطا در ساخت سرویس دلخواه</b>\n────────────────────\n▪ کاربر: %s\n▪ سرور: <b>%s</b> | کد: <code>%s</code>\n▪ خطا: <code>%s</code>",
			s.userLabel(botID, userID), html.EscapeString(srv.Name), html.EscapeString(ord.OrderCode), html.EscapeString(err.Error()),
		))
		return nil, err
	}
	subBase := strings.TrimRight(srv.SubBaseURL, "/")
	if subBase == "" {
		subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
	}
	subURL := subBase + "/" + created.SubID
	summary := fmt.Sprintf("Subscription: %s\nUUID: %s\nServer: %s", subURL, created.UUID, srv.Name)
	if uerr := s.Store.UpdateOrderDelivery(oid, "active", created.Email, created.UUID, created.SubID, subURL, summary, created.ExpiresAt); uerr != nil {
		_ = s.xuiCall(botID, srv, func(cli *xui.Client) error {
			return cli.DeleteClient(inbIDs, created.UUID, created.Email)
		})
		_ = s.Store.UpdateOrderDelivery(oid, "failed", created.Email, "", "", "", uerr.Error(), 0)
		return nil, fmt.Errorf("خطا در ذخیره سفارش دلخواه: %w", uerr)
	}
	s.logTopic(botID, "purchases", fmt.Sprintf(
		"🛍️ <b>جزئیات ساخت اکانت دلخواه جدید</b>\n────────────────────\n▪ کاربر: %s\n▪ سرویس: <b>%s</b>\n▪ سرور: <b>%s</b> | کانفیگ: <code>%s</code>\n▪ مبلغ: <b>%d تومان</b> | کد: <code>%s</code>",
		s.userLabel(botID, userID), html.EscapeString(ord.ProductName), html.EscapeString(srv.Name), html.EscapeString(created.Email), priceIRR, html.EscapeString(ord.OrderCode),
	))
	return s.Store.GetOrder(oid)
}

func (s *Service) RenewOrder(orderID int64) (*db.Order, error) {
	unlock := s.lockOrder(orderID)
	defer unlock()
	ord, err := s.Store.GetOrder(orderID)
	if err != nil {
		return nil, err
	}
	if ord.ProductKind != "vpn_3xui" || ord.ClientUUID == "" || ord.ServerID <= 0 {
		return nil, fmt.Errorf("این سفارش قابلیت تمدید خودکار ندارد")
	}
	prod, err := s.Store.GetProduct(ord.ProductID)
	if err != nil {
		return nil, fmt.Errorf("محصول اصلی برای تمدید یافت نشد")
	}
	srv, err := s.Store.GetServer(ord.ServerID, true)
	if err != nil {
		return nil, fmt.Errorf("سرور 3X-UI یافت نشد")
	}
	inbCSV := prod.InboundIDs
	if ag := s.Store.GetAgentByTelegram(ord.BotID, ord.UserID); ag != nil && strings.TrimSpace(ag.Profile.InboundIDs) != "" {
		inbCSV = ag.Profile.InboundIDs
	}
	inbIDs := ParseInboundIDs(inbCSV, srv.InboundsJSON)
	ipLim := s.resolveOrderIPLimit(ord.BotID, ord.ProductID)
	var newExp int64
	err = s.xuiCall(ord.BotID, srv, func(cli *xui.Client) error {
		var e error
		newExp, e = cli.RenewClient(inbIDs, ord.ClientUUID, ord.ClientEmail, ord.SubID, prod.TrafficGB, prod.DurationDays, ipLim, "MBot Renew #"+ord.OrderCode)
		return e
	})
	if err != nil {
		return nil, err
	}
	if uerr := s.Store.UpdateOrderExpiry(ord.ID, newExp); uerr != nil {
		return nil, fmt.Errorf("تمدید در پنل انجام شد اما ذخیره تاریخ جدید ناموفق بود: %w", uerr)
	}
	s.logTopic(ord.BotID, "services", fmt.Sprintf(
		"📌 <b>تمدید سرویس ثبت شد</b>\n────────────────────\n▪ کاربر: %s\n▪ سرویس: <b>%s</b> (<code>%s</code>)\n▪ سرور: <b>%s</b> | پلن: <b>%dGB · %d روز</b>",
		s.userLabel(ord.BotID, ord.UserID), html.EscapeString(ord.ProductName), html.EscapeString(ord.ClientEmail), html.EscapeString(srv.Name), prod.TrafficGB, prod.DurationDays,
	))
	return s.Store.GetOrder(ord.ID)
}

// AddOrderVolume adds extra GB onto an existing active 3X-UI order.
func (s *Service) AddOrderVolume(orderID int64, addGB int) (*db.Order, error) {
	if addGB <= 0 || addGB > 10000 {
		return nil, fmt.Errorf("مقدار حجم اضافی خارج از بازه مجاز است")
	}
	unlock := s.lockOrder(orderID)
	defer unlock()
	ord, err := s.Store.GetOrder(orderID)
	if err != nil {
		return nil, err
	}
	if ord.Status != "active" {
		return nil, fmt.Errorf("افزایش حجم فقط برای سرویس‌های فعال ممکن است")
	}
	srv, err := s.Store.GetServer(ord.ServerID, true)
	if err != nil {
		return nil, fmt.Errorf("سرور 3X-UI یافت نشد")
	}
	inbIDs := ParseInboundIDs("", srv.InboundsJSON)
	if ord.ProductID > 0 {
		if prod, perr := s.Store.GetProduct(ord.ProductID); perr == nil {
			inbIDs = ParseInboundIDs(prod.InboundIDs, srv.InboundsJSON)
		}
	}
	var curTotal int64
	var curExpMs int64 = ord.ExpiresAt * 1000
	var tr *xui.ClientTraffic
	terr := s.xuiCall(ord.BotID, srv, func(cli *xui.Client) error {
		var e error
		tr, e = cli.GetClientTraffic(ord.ClientEmail)
		return e
	})
	if terr != nil || tr == nil {
		return nil, fmt.Errorf("خطا در خواندن حجم فعلی از 3X-UI (عملیات متوقف شد تا حجم قبلی پاک نشود): %w", terr)
	}
	curTotal = tr.Total
	if curTotal <= 0 {
		return nil, fmt.Errorf("این سرویس نامحدود است و نیازی به افزودن حجم ندارد")
	}
	if tr.ExpiryTime > 0 {
		curExpMs = tr.ExpiryTime
	}
	addBytes := int64(addGB) * 1024 * 1024 * 1024
	if curTotal > math.MaxInt64-addBytes {
		return nil, fmt.Errorf("مقدار حجم بیش از سقف مجاز است")
	}
	newTotal := curTotal + addBytes
	st := s.Store.GetBotSettings(ord.BotID)
	ipLim := s.resolveOrderIPLimit(ord.BotID, ord.ProductID)
	if err := s.xuiCall(ord.BotID, srv, func(cli *xui.Client) error {
		return cli.ModifyClientParams(inbIDs, ord.ClientUUID, ord.ClientEmail, ord.SubID, newTotal, curExpMs, ipLim, xui.ResetDaysFromPolicy(st.TrafficResetPolicy), false, "MBot +"+strconv.Itoa(addGB)+"GB")
	}); err != nil {
		return nil, err
	}
	_ = s.Store.SetOrderTrafficNotified(ord.ID, 0)
	s.logTopic(ord.BotID, "services", fmt.Sprintf(
		"📌 <b>افزایش حجم سرویس ثبت شد</b>\n────────────────────\n▪ کاربر: %s\n▪ کانفیگ: <code>%s</code> | سرور: <b>%s</b>\n▪ حجم اضافه‌شده: <b>+%d GB</b>",
		s.userLabel(ord.BotID, ord.UserID), html.EscapeString(ord.ClientEmail), html.EscapeString(srv.Name), addGB,
	))
	return s.Store.GetOrder(ord.ID)
}

// AddOrderDays adds extra days onto an existing active 3X-UI order.
func (s *Service) AddOrderDays(orderID int64, addDays int) (*db.Order, error) {
	if addDays <= 0 || addDays > 3650 {
		return nil, fmt.Errorf("تعداد روز اضافی خارج از بازه مجاز است")
	}
	unlock := s.lockOrder(orderID)
	defer unlock()
	ord, err := s.Store.GetOrder(orderID)
	if err != nil {
		return nil, err
	}
	if ord.Status != "active" && ord.Status != "expired" {
		return nil, fmt.Errorf("افزایش زمان برای این وضعیت سفارش مجاز نیست")
	}
	srv, err := s.Store.GetServer(ord.ServerID, true)
	if err != nil {
		return nil, fmt.Errorf("سرور 3X-UI یافت نشد")
	}
	inbIDs := ParseInboundIDs("", srv.InboundsJSON)
	if ord.ProductID > 0 {
		if prod, perr := s.Store.GetProduct(ord.ProductID); perr == nil {
			inbIDs = ParseInboundIDs(prod.InboundIDs, srv.InboundsJSON)
		}
	}
	var curTotal int64 = -1
	baseTime := time.Now()
	if ord.ExpiresAt > baseTime.Unix() {
		baseTime = time.Unix(ord.ExpiresAt, 0)
	}
	var tr *xui.ClientTraffic
	terr := s.xuiCall(ord.BotID, srv, func(cli *xui.Client) error {
		var e error
		tr, e = cli.GetClientTraffic(ord.ClientEmail)
		return e
	})
	if terr != nil || tr == nil {
		return nil, fmt.Errorf("خطا در خواندن وضعیت فعلی سرویس از 3X-UI: %w", terr)
	}
	curTotal = tr.Total
	if tr.ExpiryTime > baseTime.Unix()*1000 {
		baseTime = time.Unix(tr.ExpiryTime/1000, 0)
	}
	newExp := baseTime.Add(time.Duration(addDays) * 24 * time.Hour).Unix()
	st := s.Store.GetBotSettings(ord.BotID)
	ipLim := s.resolveOrderIPLimit(ord.BotID, ord.ProductID)
	if err := s.xuiCall(ord.BotID, srv, func(cli *xui.Client) error {
		return cli.ModifyClientParams(inbIDs, ord.ClientUUID, ord.ClientEmail, ord.SubID, curTotal, newExp*1000, ipLim, xui.ResetDaysFromPolicy(st.TrafficResetPolicy), false, "MBot +"+strconv.Itoa(addDays)+"d")
	}); err != nil {
		return nil, err
	}
	if uerr := s.Store.UpdateOrderExpiry(ord.ID, newExp); uerr != nil {
		return nil, fmt.Errorf("زمان در پنل اضافه شد اما ذخیره تاریخ جدید ناموفق بود: %w", uerr)
	}
	s.logTopic(ord.BotID, "services", fmt.Sprintf(
		"📌 <b>افزایش زمان سرویس ثبت شد</b>\n────────────────────\n▪ کاربر: %s\n▪ کانفیگ: <code>%s</code> | سرور: <b>%s</b>\n▪ زمان اضافه‌شده: <b>+%d روز</b>",
		s.userLabel(ord.BotID, ord.UserID), html.EscapeString(ord.ClientEmail), html.EscapeString(srv.Name), addDays,
	))
	return s.Store.GetOrder(ord.ID)
}

// RevokeOrderSub rotates the SubID on 3X-UI and updates the order's subscription link.
func (s *Service) RevokeOrderSub(orderID int64) (*db.Order, error) {
	unlock := s.lockOrder(orderID)
	defer unlock()
	ord, err := s.Store.GetOrder(orderID)
	if err != nil {
		return nil, err
	}
	if ord.Status != "active" {
		return nil, fmt.Errorf("لغو لینک فقط برای سرویس‌های فعال امکان‌پذیر است")
	}
	nowSec := time.Now().Unix()
	if ord.ExpiresAt > 0 && nowSec >= ord.ExpiresAt {
		return nil, fmt.Errorf("این سرویس منقضی شده است؛ ابتدا آن را تمدید کنید")
	}
	srv, err := s.Store.GetServer(ord.ServerID, true)
	if err != nil {
		return nil, fmt.Errorf("سرور 3X-UI یافت نشد")
	}
	inbIDs := ParseInboundIDs("", srv.InboundsJSON)
	if ord.ProductID > 0 {
		if prod, perr := s.Store.GetProduct(ord.ProductID); perr == nil {
			inbIDs = ParseInboundIDs(prod.InboundIDs, srv.InboundsJSON)
		}
	}
	var curTotal int64 = -1
	var curExpMs int64 = ord.ExpiresAt * 1000
	var tr *xui.ClientTraffic
	terr := s.xuiCall(ord.BotID, srv, func(cli *xui.Client) error {
		var e error
		tr, e = cli.GetClientTraffic(ord.ClientEmail)
		return e
	})
	if terr != nil || tr == nil {
		return nil, fmt.Errorf("خطا در خواندن وضعیت فعلی سرویس از 3X-UI: %w", terr)
	}
	if tr.ExpiryTime > 0 {
		if time.Now().UnixMilli() >= tr.ExpiryTime {
			return nil, fmt.Errorf("زمان این سرویس به پایان رسیده است؛ ابتدا آن را تمدید کنید")
		}
		curExpMs = tr.ExpiryTime
	}
	if tr.Total > 0 {
		rem := tr.Total - (tr.Up + tr.Down)
		if rem <= 0 {
			// NEVER pass totalGB=0 for an exhausted finite plan (0 means unlimited in 3X-UI!)
			return nil, fmt.Errorf("حجم این سرویس به پایان رسیده است؛ برای استفاده مجدد حجم اضافه یا تمدید کنید")
		}
		// Bearer mode updates in-place (keeping Up+Down), so preserve tr.Total; classic mode recreates with Up+Down=0, so pass remaining bytes.
		isBearer := strings.EqualFold(srv.AuthMode, "token") || (strings.TrimSpace(srv.APIToken) != "" && !strings.EqualFold(srv.AuthMode, "password"))
		if isBearer {
			curTotal = tr.Total
		} else {
			curTotal = rem
		}
	} else {
		curTotal = 0
	}
	ipLim := s.resolveOrderIPLimit(ord.BotID, ord.ProductID)
	// Rotate BOTH UUID and SubID so previously issued configs stop working.
	var newUUID, newSubID string
	err = s.xuiCall(ord.BotID, srv, func(cli *xui.Client) error {
		var e error
		newUUID, newSubID, e = cli.RotateClientCredentials(inbIDs, ord.ClientUUID, ord.ClientEmail, curTotal, curExpMs, ipLim, -1, true, "MBot RevokeSub")
		return e
	})
	if err != nil {
		return nil, err
	}
	subBase := strings.TrimRight(srv.SubBaseURL, "/")
	if subBase == "" {
		subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
	}
	if uerr := s.Store.UpdateOrderCredentials(ord.ID, newUUID, newSubID, subBase+"/"+newSubID); uerr != nil {
		return nil, fmt.Errorf("خطا در ذخیره اطلاعات جدید سفارش: %w", uerr)
	}
	s.logTopic(ord.BotID, "services", fmt.Sprintf(
		"📌 <b>جزئیات تغییر لینک اشتراک ثبت شد</b>\n────────────────────\n▪ کاربر: %s\n▪ کانفیگ: <code>%s</code> | سرور: <b>%s</b>\n▪ کد سفارش: <code>%s</code>",
		s.userLabel(ord.BotID, ord.UserID), html.EscapeString(ord.ClientEmail), html.EscapeString(srv.Name), html.EscapeString(ord.OrderCode),
	))
	return s.Store.GetOrder(ord.ID)
}

// ResetOrderTraffic resets consumed traffic bytes for an order on 3X-UI.
func (s *Service) ResetOrderTraffic(orderID int64) (*db.Order, error) {
	ord, err := s.Store.GetOrder(orderID)
	if err != nil {
		return nil, err
	}
	srv, err := s.Store.GetServer(ord.ServerID, true)
	if err != nil {
		return nil, fmt.Errorf("سرور 3X-UI یافت نشد")
	}
	inbIDs := ParseInboundIDs("", srv.InboundsJSON)
	if ord.ProductID > 0 {
		if prod, perr := s.Store.GetProduct(ord.ProductID); perr == nil {
			inbIDs = ParseInboundIDs(prod.InboundIDs, srv.InboundsJSON)
		}
	}
	if err := s.xuiCall(ord.BotID, srv, func(cli *xui.Client) error {
		return cli.ModifyClientParams(inbIDs, ord.ClientUUID, ord.ClientEmail, "", -1, -1, 0, -1, true, "MBot ResetTraffic")
	}); err != nil {
		return nil, err
	}
	s.logTopic(ord.BotID, "services", fmt.Sprintf(
		"📌 <b>ریست ترافیک سرویس انجام شد</b>\n────────────────────\n▪ کاربر: %s\n▪ کانفیگ: <code>%s</code> | سرور: <b>%s</b>",
		s.userLabel(ord.BotID, ord.UserID), html.EscapeString(ord.ClientEmail), html.EscapeString(srv.Name),
	))
	return s.Store.GetOrder(ord.ID)
}

func (s *Service) FulfillOrder(orderID int64) (*db.Order, error) {
	return s.FulfillOrderOpts(orderID, true, "")
}

func (s *Service) FulfillOrderOpts(orderID int64, sendNotify bool, customName string) (*db.Order, error) {
	out, err := s.fulfillOrderOpts(orderID, sendNotify, customName)
	if err == nil && out != nil && sendNotify {
		s.notifyWheelEarned(out)
	}
	return out, err
}

// notifyWheelEarned tells the user when a completed purchase earned them a wheel spin.
func (s *Service) notifyWheelEarned(ord *db.Order) {
	st := s.Store.GetBotSettings(ord.BotID)
	if !st.WheelEnabled || !st.WheelPurchaseMode || ord.AmountIRR <= 0 {
		return
	}
	every := st.WheelEveryPurchases
	if every <= 0 {
		every = 2
	}
	paid := s.Store.CountPaidOrders(ord.BotID, ord.UserID)
	if paid > 0 && paid%every == 0 && s.Store.WheelSpinsAvailable(ord.BotID, ord.UserID, every) > 0 {
		s.notifyUser(ord.BotID, ord.UserID, "🎡 <b>تبریک!</b> یک شانس چرخش گردونه شانس هدیه گرفتید. از منوی اصلی «گردونه شانس» را بزنید.")
	}
}

func (s *Service) fulfillOrderOpts(orderID int64, sendNotify bool, customName string) (*db.Order, error) {
	ord, err := s.Store.GetOrder(orderID)
	if err != nil {
		return nil, err
	}
	prod, err := s.Store.GetProduct(ord.ProductID)
	if err != nil {
		return nil, err
	}
	st := s.Store.GetBotSettings(ord.BotID)

	switch prod.Kind {
	case "vpn_3xui":
		if ord.Status == "active" && ord.ClientUUID != "" {
			return ord, nil
		}
		if claimed, cerr := s.Store.ClaimOrderForFulfillment(ord.ID); cerr != nil {
			return nil, cerr
		} else if !claimed {
			if fresh, ferr := s.Store.GetOrder(ord.ID); ferr == nil {
				if fresh.Status == "active" || fresh.Status == "delivered" {
					return fresh, nil
				}
				return fresh, fmt.Errorf("سفارش در وضعیت %s قرار دارد", fresh.Status)
			}
			return ord, fmt.Errorf("سفارش قابل تحویل نیست")
		}
		ag := s.Store.GetAgentByTelegram(ord.BotID, ord.UserID)
		var srv *db.Server3XUI
		if ag != nil && ag.Profile.ServerID > 0 {
			srv, err = s.Store.GetServer(ag.Profile.ServerID, true)
		} else if prod.ServerID > 0 {
			srv, err = s.Store.GetServer(prod.ServerID, true)
		} else {
			srv, err = s.Store.PickLeastLoadedServer(ord.BotID)
		}
		if err != nil {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", "3x-ui server not found", 0)
			return nil, fmt.Errorf("no available 3x-ui server: %w", err)
		}
		_ = s.Store.UpdateOrderServerID(ord.ID, srv.ID)
		inbCSV := prod.InboundIDs
		if ag != nil && strings.TrimSpace(ag.Profile.InboundIDs) != "" {
			inbCSV = ag.Profile.InboundIDs
		}
		inbIDs := ParseInboundIDs(inbCSV, srv.InboundsJSON)
		if len(inbIDs) == 0 {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", "no inbounds configured", 0)
			return nil, fmt.Errorf("no inbounds configured on %s", srv.Name)
		}
		email := ord.ClientEmail
		if email == "" {
			email = s.GenerateClientEmail(ord.BotID, ord.UserID, ord.ID, customName)
		}
		note := fmt.Sprintf("MBot #%s", ord.OrderCode)
		var totalBytes int64
		if prod.TrafficGB > 0 {
			totalBytes = int64(prod.TrafficGB) * 1024 * 1024 * 1024
		}
		var dur time.Duration
		if prod.DurationDays > 0 {
			dur = time.Duration(prod.DurationDays) * 24 * time.Hour
		}
		ipLim := prod.IPLimit
		if ag != nil && ag.Profile.DefaultIPLimit != nil && *ag.Profile.DefaultIPLimit >= 0 {
			ipLim = *ag.Profile.DefaultIPLimit
		}
		if ipLim < 0 {
			ipLim = 0
		}
		resetDays := xui.ResetDaysFromPolicy(st.TrafficResetPolicy)
		var created *xui.CreatedClient
		err = s.xuiCall(ord.BotID, srv, func(cli *xui.Client) error {
			var e error
			created, e = cli.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, ipLim, resetDays, note)
			return e
		})
		if err != nil {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", email, "", "", "", err.Error(), 0)
			s.logTopic(ord.BotID, "errors", fmt.Sprintf(
				"❌ <b>خطا در تحویل سفارش VPN</b>\n────────────────────\n▪ کاربر: %s\n▪ محصول: <b>%s</b> | سرور: <b>%s</b>\n▪ کد سفارش: <code>%s</code>\n▪ خطا: <code>%s</code>",
				s.userLabel(ord.BotID, ord.UserID), html.EscapeString(prod.Name), html.EscapeString(srv.Name), html.EscapeString(ord.OrderCode), html.EscapeString(err.Error()),
			))
			return nil, err
		}
		subBase := strings.TrimRight(srv.SubBaseURL, "/")
		if subBase == "" {
			subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
		}
		subURL := subBase + "/" + created.SubID
		summary := fmt.Sprintf("Subscription: %s\nUUID: %s\nServer: %s", subURL, created.UUID, srv.Name)
		if uerr := s.Store.UpdateOrderDelivery(ord.ID, "active", created.Email, created.UUID, created.SubID, subURL, summary, created.ExpiresAt); uerr != nil {
			_ = s.xuiCall(ord.BotID, srv, func(cli *xui.Client) error {
				return cli.DeleteClient(inbIDs, created.UUID, created.Email)
			})
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", created.Email, "", "", "", uerr.Error(), 0)
			return nil, fmt.Errorf("failed to persist VPN order delivery: %w", uerr)
		}
		updated, _ := s.Store.GetOrder(ord.ID)
		s.logTopic(ord.BotID, "purchases", fmt.Sprintf(
			"🛍️ <b>جزئیات ساخت اکانت جدید</b>\n────────────────────\n▪ کاربر: %s\n▪ محصول: <b>%s</b>\n▪ سرور: <b>%s</b> | کانفیگ: <code>%s</code>\n▪ مبلغ: <b>%d تومان</b> | کد: <code>%s</code>",
			s.userLabel(ord.BotID, ord.UserID), html.EscapeString(prod.Name), html.EscapeString(srv.Name), html.EscapeString(created.Email), ord.AmountIRR, html.EscapeString(ord.OrderCode),
		))
		if sendNotify {
			if s.DeliverVPN != nil {
				s.DeliverVPN(ord.BotID, ord.ID)
			} else {
				s.notifyUser(ord.BotID, ord.UserID, fmt.Sprintf(
					"✓ <b>سرویس شما آماده و فعال شد</b>\n────────────────────\n▪ کد سفارش: <code>%s</code>\n▪ محصول: <b>%s</b>\n▪ لینک اشتراک (Sub):\n<code>%s</code>",
					html.EscapeString(ord.OrderCode), html.EscapeString(prod.Name), html.EscapeString(subURL),
				))
			}
		}
		return updated, nil

	case "mlicense":
		if ord.Status == "active" && ord.SubID != "" && ord.ClientUUID != "" {
			return ord, nil
		}
		if claimed, cerr := s.Store.ClaimOrderForFulfillment(ord.ID); cerr != nil {
			return nil, cerr
		} else if !claimed {
			if fresh, ferr := s.Store.GetOrder(ord.ID); ferr == nil {
				if fresh.Status == "active" || fresh.Status == "delivered" {
					return fresh, nil
				}
				return fresh, fmt.Errorf("سفارش در وضعیت %s قرار دارد", fresh.Status)
			}
			return ord, fmt.Errorf("سفارش قابل تحویل نیست")
		}
		proxy := ""
		if st.UseProxyTelegram {
			proxy = st.SocksProxy
		}
		mlc := mlicense.NewClient(st.MLicenseURL, st.MLicenseAPIKey, proxy)
		if !mlc.Configured() {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", "MLicense API not configured", 0)
			return nil, fmt.Errorf("اتصال به سرور MLicense تنظیم نشده است")
		}
		plan := mlicense.ParsePlanConfig(prod.MLicensePlanJSON, prod.DurationDays)
		custName := fmt.Sprintf("TG-%d (%s)", ord.UserID, ord.OrderCode)
		contact := fmt.Sprintf("bot:%d uid:%d", ord.BotID, ord.UserID)
		if u, uerr := s.Store.GetUser(ord.BotID, ord.UserID); uerr == nil && u != nil {
			if strings.TrimSpace(u.FullName) != "" {
				custName = u.FullName
			}
			if strings.TrimSpace(u.Username) != "" {
				contact = "@" + u.Username + " (" + strconv.FormatInt(ord.UserID, 10) + ")"
			}
		}
		lic, lerr := mlc.CreateLicense(custName, contact, plan)
		if lerr != nil {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", lerr.Error(), 0)
			s.logTopic(ord.BotID, "errors", fmt.Sprintf(
				"❌ <b>خطا در صدور لایسنس MLicense</b>\n────────────────────\n▪ کاربر: %s\n▪ محصول: <b>%s</b> | کد: <code>%s</code>\n▪ خطا: <code>%s</code>",
				s.userLabel(ord.BotID, ord.UserID), html.EscapeString(prod.Name), html.EscapeString(ord.OrderCode), html.EscapeString(lerr.Error()),
			))
			return nil, lerr
		}
		sealed, serr := mlc.GetSealedToken(lic.ID)
		if serr != nil {
			sealed = lic.Token
		}
		licIDStr := strconv.FormatInt(lic.ID, 10)
		if uerr := s.Store.UpdateOrderDelivery(ord.ID, "active", lic.PlanName, lic.Token, licIDStr, "", sealed, lic.ExpiresAt); uerr != nil {
			_ = mlc.LockLicense(lic.ID, true, "delivery persist rollback")
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", uerr.Error(), 0)
			return nil, fmt.Errorf("failed to persist MLicense order delivery: %w", uerr)
		}
		updated, _ := s.Store.GetOrder(ord.ID)
		s.logTopic(ord.BotID, "purchases", fmt.Sprintf(
			"🛍️ <b>صدور لایسنس MLicense جدید</b>\n────────────────────\n▪ کاربر: %s\n▪ محصول: <b>%s</b> | پلن: <code>%s</code>\n▪ مبلغ: <b>%d تومان</b> | کد: <code>%s</code>",
			s.userLabel(ord.BotID, ord.UserID), html.EscapeString(prod.Name), html.EscapeString(lic.PlanName), ord.AmountIRR, html.EscapeString(ord.OrderCode),
		))
		if sendNotify {
			expTxt := "دائمی"
			if lic.ExpiresAt > 0 {
				expTxt = time.Unix(lic.ExpiresAt, 0).Format("2006-01-02")
			}
			s.notifyUser(ord.BotID, ord.UserID, fmt.Sprintf(
				"✓ <b>لایسنس MLicense شما صادر و فعال شد</b>\n────────────────────\n▪ کد سفارش: <code>%s</code>\n▪ محصول: <b>%s</b>\n▪ پلن: <code>%s</code> | انقضا: <b>%s</b>\n▪ توکن لایسنس:\n<code>%s</code>\n▪ کد فعال‌سازی تک‌خطی (MCL2):\n<pre>%s</pre>",
				html.EscapeString(ord.OrderCode), html.EscapeString(prod.Name), html.EscapeString(lic.PlanName),
				expTxt, html.EscapeString(lic.Token), html.EscapeString(sealed),
			))
		}
		return updated, nil

	case "digital_stock":
		if ord.Status == "delivered" && ord.DeliveredData != "" {
			return ord, nil
		}
		if claimed, cerr := s.Store.ClaimOrderForFulfillment(ord.ID); cerr != nil {
			return nil, cerr
		} else if !claimed {
			if fresh, ferr := s.Store.GetOrder(ord.ID); ferr == nil {
				if fresh.Status == "active" || fresh.Status == "delivered" {
					return fresh, nil
				}
				return fresh, fmt.Errorf("سفارش در وضعیت %s قرار دارد", fresh.Status)
			}
			return ord, fmt.Errorf("سفارش قابل تحویل نیست")
		}
		payload, err := s.Store.ClaimOneStockItem(prod.ID, ord.ID, ord.UserID)
		if err != nil {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", "out of stock", 0)
			s.logTopic(ord.BotID, "errors", fmt.Sprintf(
				"❌ <b>خطای اتمام موجودی محصول دیجیتال</b>\n────────────────────\n▪ کاربر: %s\n▪ محصول: <b>%s</b> | کد: <code>%s</code>",
				s.userLabel(ord.BotID, ord.UserID), html.EscapeString(prod.Name), html.EscapeString(ord.OrderCode),
			))
			return nil, err
		}
		if uerr := s.Store.UpdateOrderDelivery(ord.ID, "delivered", "", "", "", "", payload, 0); uerr != nil {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", uerr.Error(), 0)
			return nil, fmt.Errorf("failed to persist digital stock order delivery: %w", uerr)
		}
		updated, _ := s.Store.GetOrder(ord.ID)
		s.logTopic(ord.BotID, "purchases", fmt.Sprintf(
			"🛍️ <b>تحویل محصول دیجیتال جدید</b>\n────────────────────\n▪ کاربر: %s\n▪ محصول: <b>%s</b>\n▪ مبلغ: <b>%d تومان</b> | کد: <code>%s</code>",
			s.userLabel(ord.BotID, ord.UserID), html.EscapeString(prod.Name), ord.AmountIRR, html.EscapeString(ord.OrderCode),
		))
		if sendNotify {
			s.notifyUser(ord.BotID, ord.UserID, fmt.Sprintf(
				"✓ <b>سفارش دیجیتال شما تحویل داده شد</b>\n────────────────────\n▪ کد سفارش: <code>%s</code>\n▪ محصول: <b>%s</b>\n\n<pre>%s</pre>",
				html.EscapeString(ord.OrderCode), html.EscapeString(prod.Name), html.EscapeString(payload),
			))
		}
		return updated, nil

	default:
		if claimed, cerr := s.Store.ClaimOrderForFulfillment(ord.ID); cerr != nil {
			return nil, cerr
		} else if !claimed {
			if fresh, ferr := s.Store.GetOrder(ord.ID); ferr == nil {
				return fresh, nil
			}
			return ord, nil
		}
		_ = s.Store.UpdateOrderDelivery(ord.ID, "pending", "", "", "", "", "Awaiting admin fulfillment", 0)
		updated, _ := s.Store.GetOrder(ord.ID)
		if sendNotify {
			s.notifyUser(ord.BotID, ord.UserID, fmt.Sprintf(
				"✓ <b>پرداخت سفارش شما تایید شد</b>\n────────────────────\n▪ کد سفارش: <code>%s</code>\n▪ محصول: <b>%s</b>\n▪ وضعیت: در صف تحویل توسط پشتیبانی",
				html.EscapeString(ord.OrderCode), html.EscapeString(prod.Name),
			))
		}
		return updated, nil
	}
}

func (s *Service) SettlePayment(payID int64, note string) (*db.Payment, error) {
	pay, err := s.Store.GetPayment(payID)
	if err != nil {
		return nil, err
	}
	if pay.Status == "paid" {
		return pay, nil
	}

	// Wallet top-up (order_id == 0): atomically mark payment paid and credit balance in one transaction.
	// Referral commission is awarded once on actual purchases (direct order payments or wallet purchases),
	// never twice (top-up + spend).
	if pay.OrderID == 0 {
		claimed, newBal, err := s.Store.ClaimWalletTopupPaid(payID, note)
		if err != nil {
			s.logTopic(pay.BotID, "errors", fmt.Sprintf(
				"❌ <b>خطا در ثبت شارژ کیف پول</b>\n────────────────────\n▪ کاربر: %s\n▪ کد پرداخت: <code>%s</code> | مبلغ: <b>%d تومان</b>\n▪ خطا: <code>%s</code>",
				s.userLabel(pay.BotID, pay.UserID), html.EscapeString(pay.RefCode), pay.AmountIRR, html.EscapeString(err.Error()),
			))
			return pay, err
		}
		if fresh, gerr := s.Store.GetPayment(payID); gerr == nil && fresh != nil {
			pay = fresh
		}
		if !claimed {
			return pay, nil
		}
		if pay.AmountIRR > 0 {
			s.notifyUser(pay.BotID, pay.UserID, fmt.Sprintf(
				"✓ <b>کیف پول شما شارژ شد</b>\n────────────────────\n▪ مبلغ: <b>%d تومان</b>\n▪ موجودی فعلی: <b>%d تومان</b>\n▪ کد پیگیری: <code>%s</code>",
				pay.AmountIRR, newBal, html.EscapeString(pay.RefCode),
			))
			s.logTopic(pay.BotID, "finance", fmt.Sprintf(
				"💰 <b>افزایش اعتبار کیف پول تایید شد</b>\n────────────────────\n▪ کاربر: %s\n▪ مبلغ: <b>+%d تومان</b> | موجودی جدید: <b>%d تومان</b>\n▪ روش: <code>%s</code> | کد: <code>%s</code>\n▪ شرح: <i>%s</i>",
				s.userLabel(pay.BotID, pay.UserID), pay.AmountIRR, newBal, html.EscapeString(pay.Method), html.EscapeString(pay.RefCode), html.EscapeString(note),
			))
		}
		return pay, nil
	}

	claimed, err := s.Store.ClaimPaymentPaid(payID, note)
	if err != nil {
		return nil, err
	}
	if fresh, gerr := s.Store.GetPayment(payID); gerr == nil && fresh != nil {
		pay = fresh
	}
	if !claimed {
		return pay, nil
	}
	if _, ferr := s.FulfillOrder(pay.OrderID); ferr != nil {
		refundNote := "مبلغ به کیف پول شما برگشت داده شد."
		if pay.AmountIRR > 0 {
			if _, rerr := s.Store.RefundFailedOrderPayment(pay.ID, pay.OrderID, pay.BotID, pay.UserID, pay.AmountIRR, "Auto-refund: fulfillment failed"); rerr != nil {
				refundNote = "لطفاً برای بازگشت وجه با پشتیبانی تماس بگیرید."
				s.logTopic(pay.BotID, "errors", fmt.Sprintf(
					"🚨 <b>خطای بحرانی بازگشت وجه به کیف پول</b>\n▪ کاربر: %s | کد: <code>%s</code> | مبلغ: <b>%d تومان</b>\n▪ خطا: <code>%s</code>",
					s.userLabel(pay.BotID, pay.UserID), html.EscapeString(pay.RefCode), pay.AmountIRR, html.EscapeString(rerr.Error()),
				))
			} else if fresh, gerr := s.Store.GetPayment(payID); gerr == nil && fresh != nil {
				pay = fresh
			}
		}
		s.notifyUser(pay.BotID, pay.UserID, fmt.Sprintf(
			"! <b>پرداخت تایید شد اما تحویل خودکار با خطا مواجه شد</b>\n%s خطا: <code>%s</code>",
			refundNote, html.EscapeString(ferr.Error()),
		))
		s.logTopic(pay.BotID, "errors", fmt.Sprintf(
			"❌ <b>خطا در تحویل سفارش پس از تایید پرداخت</b>\n────────────────────\n▪ کاربر: %s\n▪ کد پرداخت: <code>%s</code> | مبلغ: <b>%d تومان</b>\n▪ خطا: <code>%s</code>",
			s.userLabel(pay.BotID, pay.UserID), html.EscapeString(pay.RefCode), pay.AmountIRR, html.EscapeString(ferr.Error()),
		))
		return pay, ferr
	}
	s.logTopic(pay.BotID, "finance", fmt.Sprintf(
		"💰 <b>پرداخت سفارش تایید شد</b>\n────────────────────\n▪ کاربر: %s\n▪ مبلغ: <b>%d تومان</b> | روش: <code>%s</code>\n▪ کد پیگیری: <code>%s</code>\n▪ شرح: <i>%s</i>",
		s.userLabel(pay.BotID, pay.UserID), pay.AmountIRR, html.EscapeString(pay.Method), html.EscapeString(pay.RefCode), html.EscapeString(note),
	))
	commBase := pay.AmountIRR
	if ord, oerr := s.Store.GetOrder(pay.OrderID); oerr == nil && ord != nil && ord.AmountIRR > 0 {
		commBase = ord.AmountIRR
	}
	if commBase > 0 {
		s.RewardReferrer(pay.BotID, pay.UserID, commBase)
	}
	return pay, nil
}

func (s *Service) DeleteOrderService(botID, orderID int64) error {
	ord, err := s.Store.GetOrder(orderID)
	if err != nil || ord.BotID != botID {
		return fmt.Errorf("سفارش یافت نشد")
	}
	if ord.ProductKind == "vpn_3xui" && ord.ServerID > 0 && (ord.ClientEmail != "" || ord.ClientUUID != "") {
		if srv, serr := s.Store.GetServer(ord.ServerID, true); serr == nil {
			inbIDs := ParseInboundIDs("", srv.InboundsJSON)
			if ord.ProductID > 0 {
				if prod, perr := s.Store.GetProduct(ord.ProductID); perr == nil {
					inbIDs = ParseInboundIDs(prod.InboundIDs, srv.InboundsJSON)
				}
			}
			if derr := s.xuiCall(ord.BotID, srv, func(cli *xui.Client) error {
				return cli.DeleteClient(inbIDs, ord.ClientUUID, ord.ClientEmail)
			}); derr != nil {
				low := strings.ToLower(derr.Error())
				if !strings.Contains(low, "not found") && !strings.Contains(low, "404") {
					return fmt.Errorf("حذف از 3X-UI ناموفق بود: %w", derr)
				}
			}
		}
	}
	if ord.ProductKind == "mlicense" {
		if licID, perr := strconv.ParseInt(strings.TrimSpace(ord.SubID), 10, 64); perr == nil && licID > 0 {
			_ = s.mlClientForBot(ord.BotID).LockLicense(licID, true, "order deleted")
		}
	}
	return s.Store.DeleteOrder(botID, orderID)
}

func (s *Service) mlClientForBot(botID int64) *mlicense.Client {
	st := s.Store.GetBotSettings(botID)
	proxy := ""
	if st.UseProxyTelegram {
		proxy = st.SocksProxy
	}
	return mlicense.NewClient(st.MLicenseURL, st.MLicenseAPIKey, proxy)
}

func (s *Service) ExtendOrderLicense(orderID int64, days int) (*db.Order, error) {
	ord, err := s.Store.GetOrder(orderID)
	if err != nil || ord.ProductKind != "mlicense" {
		return nil, fmt.Errorf("سفارش لایسنس یافت نشد")
	}
	licID, err := strconv.ParseInt(strings.TrimSpace(ord.SubID), 10, 64)
	if err != nil || licID <= 0 {
		return nil, fmt.Errorf("شناسه لایسنس معتبر نیست")
	}
	lic, err := s.mlClientForBot(ord.BotID).ExtendLicense(licID, days)
	if err != nil {
		return nil, err
	}
	newExp := ord.ExpiresAt
	if lic != nil && lic.ExpiresAt > 0 {
		newExp = lic.ExpiresAt
	}
	if uerr := s.Store.UpdateOrderExpiry(ord.ID, newExp); uerr != nil {
		return nil, fmt.Errorf("لایسنس تمدید شد اما ذخیره تاریخ جدید ناموفق بود: %w", uerr)
	}
	s.logTopic(ord.BotID, "services", fmt.Sprintf(
		"📌 <b>تمدید لایسنس MLicense ثبت شد</b>\n────────────────────\n▪ کاربر: %s\n▪ سفارش: <code>%s</code> | مدت اضافه‌شده: <b>+%d روز</b>",
		s.userLabel(ord.BotID, ord.UserID), html.EscapeString(ord.OrderCode), days,
	))
	return s.Store.GetOrder(ord.ID)
}

func (s *Service) ResetOrderLicenseHWID(orderID int64) error {
	ord, err := s.Store.GetOrder(orderID)
	if err != nil || ord.ProductKind != "mlicense" {
		return fmt.Errorf("سفارش لایسنس یافت نشد")
	}
	licID, err := strconv.ParseInt(strings.TrimSpace(ord.SubID), 10, 64)
	if err != nil || licID <= 0 {
		return fmt.Errorf("شناسه لایسنس معتبر نیست")
	}
	if err := s.mlClientForBot(ord.BotID).ResetHWID(licID); err != nil {
		return err
	}
	s.logTopic(ord.BotID, "services", fmt.Sprintf(
		"📌 <b>ریست سخت‌افزار (HWID) لایسنس انجام شد</b>\n────────────────────\n▪ کاربر: %s\n▪ سفارش: <code>%s</code>",
		s.userLabel(ord.BotID, ord.UserID), html.EscapeString(ord.OrderCode),
	))
	return nil
}

func (s *Service) RotateOrderLicenseToken(orderID int64) (*db.Order, error) {
	ord, err := s.Store.GetOrder(orderID)
	if err != nil || ord.ProductKind != "mlicense" {
		return nil, fmt.Errorf("سفارش لایسنس یافت نشد")
	}
	licID, err := strconv.ParseInt(strings.TrimSpace(ord.SubID), 10, 64)
	if err != nil || licID <= 0 {
		return nil, fmt.Errorf("شناسه لایسنس معتبر نیست")
	}
	mlc := s.mlClientForBot(ord.BotID)
	lic, err := mlc.RotateToken(licID)
	if err != nil || lic == nil {
		return nil, fmt.Errorf("خطا در چرخش توکن: %w", err)
	}
	sealed, serr := mlc.GetSealedToken(lic.ID)
	if serr != nil {
		sealed = lic.Token
	}
	if uerr := s.Store.UpdateOrderDelivery(ord.ID, "active", ord.ClientEmail, lic.Token, ord.SubID, "", sealed, ord.ExpiresAt); uerr != nil {
		return nil, fmt.Errorf("توکن جدید صادر شد اما ذخیره آن در دیتابیس ناموفق بود: %w", uerr)
	}
	s.logTopic(ord.BotID, "services", fmt.Sprintf(
		"📌 <b>چرخش توکن لایسنس انجام شد</b>\n────────────────────\n▪ کاربر: %s\n▪ سفارش: <code>%s</code>",
		s.userLabel(ord.BotID, ord.UserID), html.EscapeString(ord.OrderCode),
	))
	return s.Store.GetOrder(ord.ID)
}

func (s *Service) DeleteUserAndServices(botID, userID int64, removeXUI bool) error {
	if removeXUI {
		ords, err := s.Store.ListOrders(botID, userID, 10000)
		if err != nil {
			return fmt.Errorf("خطا در دریافت لیست سفارش‌های کاربر: %w", err)
		}
		var failed []string
		for _, o := range ords {
			if o.ProductKind == "vpn_3xui" || o.ProductKind == "mlicense" {
				if derr := s.DeleteOrderService(botID, o.ID); derr != nil {
					failed = append(failed, fmt.Sprintf("#%d: %v", o.ID, derr))
				}
			}
		}
		if len(failed) > 0 {
			return fmt.Errorf("حذف برخی سرویس‌ها ناموفق بود (%s)", strings.Join(failed, "; "))
		}
	}
	return s.Store.DeleteUser(botID, userID)
}

func (s *Service) xuiProxy(botID int64) string {
	st := s.Store.GetBotSettings(botID)
	if strings.TrimSpace(st.SocksProxy) != "" && netutil.IsProxyReachable(st.SocksProxy) {
		return strings.TrimSpace(st.SocksProxy)
	}
	return ""
}

func (s *Service) xuiCall(botID int64, srv *db.Server3XUI, fn func(cli *xui.Client) error) error {
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	err := fn(cli)
	if err == nil {
		return nil
	}
	if px := s.xuiProxy(botID); px != "" {
		cliPx := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, px)
		if err2 := fn(cliPx); err2 == nil {
			return nil
		}
	}
	return err
}
