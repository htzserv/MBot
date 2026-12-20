package fulfill

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/mlicense"
	"github.com/htzserv/MBot/internal/xui"
)

type Notifier func(botID, chatID int64, htmlText string)

type Service struct {
	Store      *db.Store
	Notify     Notifier
	DeliverVPN func(botID, orderID int64)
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

// GenerateClientEmail builds a 3X-UI client email using the Client User Creation settings.
func (s *Service) GenerateClientEmail(botID, userID, orderID int64, customName string) string {
	st := s.Store.GetBotSettings(botID)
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
	if !st.ReferralEnabled || st.ReferralPercent <= 0 || amountIRR <= 0 {
		return
	}
	u, err := s.Store.GetUser(botID, buyerID)
	if err != nil || u.ReferredBy <= 0 || u.ReferredBy == buyerID {
		return
	}
	comm := (amountIRR * int64(st.ReferralPercent)) / 100
	if comm <= 0 {
		return
	}
	newBal, err := s.Store.CreditReferralCommission(botID, u.ReferredBy, comm)
	if err == nil {
		s.notifyUser(botID, u.ReferredBy, fmt.Sprintf(
			"◎ <b>پورسانت دعوت از دوستان واریز شد</b>\n────────────────────\n▪ مبلغ پورسانت: <b>%d تومان</b> (%d%%)\n▪ موجودی فعلی کیف پول: <b>%d تومان</b>",
			comm, st.ReferralPercent, newBal,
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
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	email := fmt.Sprintf("trial_%d_%s", userID, randHex4())
	totalBytes := int64(st.TrialTrafficMB) * 1024 * 1024
	dur := time.Duration(st.TrialHours) * time.Hour
	created, err := cli.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, 0, 0, "MBot Free Trial")
	if err != nil {
		s.Store.DecrementTrialUsed(botID, userID)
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
		_ = cli.DeleteClient(inbIDs, created.UUID, created.Email)
		return nil, err
	}
	return s.Store.GetOrder(oid)
}

// ProvisionCustomPlan provisions a custom volume/duration 3X-UI client chosen by the user.
func (s *Service) ProvisionCustomPlan(botID, userID int64, gb, days int, customName string, priceIRR int64) (*db.Order, error) {
	st := s.Store.GetBotSettings(botID)
	srvID := st.CustomPlanServerID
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
	inbIDs := ParseInboundIDs("", srv.InboundsJSON)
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
		s.Store.DecrementTrialUsed(botID, userID)
		_ = cli.DeleteClient(inbIDs, created.UUID, created.Email)
		return nil, err
	}
	email := s.GenerateClientEmail(botID, userID, oid, customName)
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	var totalBytes int64
	if gb > 0 {
		totalBytes = int64(gb) * 1024 * 1024 * 1024
	}
	var dur time.Duration
	if days > 0 {
		dur = time.Duration(days) * 24 * time.Hour
	}
	resetDays := xui.ResetDaysFromPolicy(st.TrafficResetPolicy)
	created, err := cli.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, 0, resetDays, "MBot Custom #"+ord.OrderCode)
	if err != nil {
		_ = s.Store.UpdateOrderDelivery(oid, "failed", email, "", "", "", err.Error(), 0)
		return nil, err
	}
	subBase := strings.TrimRight(srv.SubBaseURL, "/")
	if subBase == "" {
		subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
	}
	subURL := subBase + "/" + created.SubID
	summary := fmt.Sprintf("Subscription: %s\nUUID: %s\nServer: %s", subURL, created.UUID, srv.Name)
	_ = s.Store.UpdateOrderDelivery(oid, "active", created.Email, created.UUID, created.SubID, subURL, summary, created.ExpiresAt)
	return s.Store.GetOrder(oid)
}

func (s *Service) RenewOrder(orderID int64) (*db.Order, error) {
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
	inbIDs := ParseInboundIDs(prod.InboundIDs, srv.InboundsJSON)
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	newExp, err := cli.RenewClient(inbIDs, ord.ClientUUID, ord.ClientEmail, ord.SubID, prod.TrafficGB, prod.DurationDays, 0, "MBot Renew #"+ord.OrderCode)
	if err != nil {
		return nil, err
	}
	_ = s.Store.UpdateOrderExpiry(ord.ID, newExp)
	return s.Store.GetOrder(ord.ID)
}

// AddOrderVolume adds extra GB onto an existing active 3X-UI order.
func (s *Service) AddOrderVolume(orderID int64, addGB int) (*db.Order, error) {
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
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	var curTotal int64
	var curExpMs int64 = ord.ExpiresAt * 1000
	tr, terr := cli.GetClientTraffic(ord.ClientEmail)
	if terr != nil {
		return nil, fmt.Errorf("خطا در خواندن حجم فعلی از 3X-UI (عملیات متوقف شد تا حجم قبلی پاک نشود): %w", terr)
	}
	curTotal = tr.Total
	if curTotal <= 0 {
		return nil, fmt.Errorf("این سرویس نامحدود است و نیازی به افزودن حجم ندارد")
	}
	if tr.ExpiryTime > 0 {
		curExpMs = tr.ExpiryTime
	}
	newTotal := curTotal + int64(addGB)*1024*1024*1024
	st := s.Store.GetBotSettings(ord.BotID)
	if err := cli.ModifyClientParams(inbIDs, ord.ClientUUID, ord.ClientEmail, ord.SubID, newTotal, curExpMs, 0, xui.ResetDaysFromPolicy(st.TrafficResetPolicy), false, "MBot +"+strconv.Itoa(addGB)+"GB"); err != nil {
		return nil, err
	}
	return s.Store.GetOrder(ord.ID)
}

// AddOrderDays adds extra days onto an existing active 3X-UI order.
func (s *Service) AddOrderDays(orderID int64, addDays int) (*db.Order, error) {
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
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	baseTime := time.Now()
	if ord.ExpiresAt > baseTime.Unix() {
		baseTime = time.Unix(ord.ExpiresAt, 0)
	}
	newExp := baseTime.Add(time.Duration(addDays) * 24 * time.Hour).Unix()
	var curTotal int64 = -1
	if tr, terr := cli.GetClientTraffic(ord.ClientEmail); terr == nil {
		curTotal = tr.Total
	}
	st := s.Store.GetBotSettings(ord.BotID)
	if err := cli.ModifyClientParams(inbIDs, ord.ClientUUID, ord.ClientEmail, ord.SubID, curTotal, newExp*1000, 0, xui.ResetDaysFromPolicy(st.TrafficResetPolicy), false, "MBot +"+strconv.Itoa(addDays)+"d"); err != nil {
		return nil, err
	}
	_ = s.Store.UpdateOrderExpiry(ord.ID, newExp)
	return s.Store.GetOrder(ord.ID)
}

// RevokeOrderSub rotates the SubID on 3X-UI and updates the order's subscription link.
func (s *Service) RevokeOrderSub(orderID int64) (*db.Order, error) {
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
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	newSubID := xui.GenerateSubID()
	var curTotal int64 = -1
	var curExpMs int64 = ord.ExpiresAt * 1000
	if tr, terr := cli.GetClientTraffic(ord.ClientEmail); terr == nil {
		curTotal = tr.Total
		if tr.ExpiryTime > 0 {
			curExpMs = tr.ExpiryTime
		}
	}
	if err := cli.ModifyClientParams(inbIDs, ord.ClientUUID, ord.ClientEmail, newSubID, curTotal, curExpMs, 0, -1, false, "MBot RevokeSub"); err != nil {
		return nil, err
	}
	subBase := strings.TrimRight(srv.SubBaseURL, "/")
	if subBase == "" {
		subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
	}
	_ = s.Store.UpdateOrderSubLink(ord.ID, newSubID, subBase+"/"+newSubID)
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
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	if err := cli.ModifyClientParams(inbIDs, ord.ClientUUID, ord.ClientEmail, "", -1, -1, 0, -1, true, "MBot ResetTraffic"); err != nil {
		return nil, err
	}
	return s.Store.GetOrder(ord.ID)
}

func (s *Service) FulfillOrder(orderID int64) (*db.Order, error) {
	return s.FulfillOrderOpts(orderID, true, "")
}

func (s *Service) FulfillOrderOpts(orderID int64, sendNotify bool, customName string) (*db.Order, error) {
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
		var srv *db.Server3XUI
		if prod.ServerID > 0 {
			srv, err = s.Store.GetServer(prod.ServerID, true)
		} else {
			srv, err = s.Store.PickLeastLoadedServer(ord.BotID)
		}
		if err != nil {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", "3x-ui server not found", 0)
			return nil, fmt.Errorf("no available 3x-ui server: %w", err)
		}
		_ = s.Store.UpdateOrderServerID(ord.ID, srv.ID)
		inbIDs := ParseInboundIDs(prod.InboundIDs, srv.InboundsJSON)
		if len(inbIDs) == 0 {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", "no inbounds configured", 0)
			return nil, fmt.Errorf("no inbounds configured on %s", srv.Name)
		}
		cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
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
		ipLim := 0
		resetDays := xui.ResetDaysFromPolicy(st.TrafficResetPolicy)
		created, err := cli.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, ipLim, resetDays, note)
		if err != nil {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", email, "", "", "", err.Error(), 0)
			return nil, err
		}
		subBase := strings.TrimRight(srv.SubBaseURL, "/")
		if subBase == "" {
			subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
		}
		subURL := subBase + "/" + created.SubID
		summary := fmt.Sprintf("Subscription: %s\nUUID: %s\nServer: %s", subURL, created.UUID, srv.Name)
		_ = s.Store.UpdateOrderDelivery(ord.ID, "active", created.Email, created.UUID, created.SubID, subURL, summary, created.ExpiresAt)
		updated, _ := s.Store.GetOrder(ord.ID)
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
			return nil, lerr
		}
		sealed, serr := mlc.GetSealedToken(lic.ID)
		if serr != nil {
			sealed = lic.Token
		}
		licIDStr := strconv.FormatInt(lic.ID, 10)
		_ = s.Store.UpdateOrderDelivery(ord.ID, "active", lic.PlanName, lic.Token, licIDStr, "", sealed, lic.ExpiresAt)
		updated, _ := s.Store.GetOrder(ord.ID)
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
		payload, err := s.Store.ClaimOneStockItem(prod.ID, ord.ID, ord.UserID)
		if err != nil {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", "out of stock", 0)
			return nil, err
		}
		_ = s.Store.UpdateOrderDelivery(ord.ID, "delivered", "", "", "", "", payload, 0)
		updated, _ := s.Store.GetOrder(ord.ID)
		if sendNotify {
			s.notifyUser(ord.BotID, ord.UserID, fmt.Sprintf(
				"✓ <b>سفارش دیجیتال شما تحویل داده شد</b>\n────────────────────\n▪ کد سفارش: <code>%s</code>\n▪ محصول: <b>%s</b>\n\n<pre>%s</pre>",
				html.EscapeString(ord.OrderCode), html.EscapeString(prod.Name), html.EscapeString(payload),
			))
		}
		return updated, nil

	default:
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
	claimed, err := s.Store.ClaimPaymentPaid(payID, note)
	if err != nil {
		return nil, err
	}
	pay, err := s.Store.GetPayment(payID)
	if err != nil {
		return nil, err
	}
	if !claimed {
		return pay, nil
	}
	if pay.OrderID > 0 {
		if _, ferr := s.FulfillOrder(pay.OrderID); ferr != nil {
			if pay.AmountIRR > 0 {
				_, _ = s.Store.AdjustUserBalance(pay.BotID, pay.UserID, pay.AmountIRR)
			}
			s.notifyUser(pay.BotID, pay.UserID, fmt.Sprintf(
				"! <b>پرداخت تایید شد اما تحویل خودکار با خطا مواجه شد</b>\nمبلغ به کیف پول شما برگشت داده شد. خطا: <code>%s</code>",
				html.EscapeString(ferr.Error()),
			))
			return pay, ferr
		}
		if pay.AmountIRR > 0 {
			s.RewardReferrer(pay.BotID, pay.UserID, pay.AmountIRR)
		}
		return pay, nil
	}
	if pay.AmountIRR > 0 {
		s.RewardReferrer(pay.BotID, pay.UserID, pay.AmountIRR)
		newBal, _ := s.Store.AdjustUserBalance(pay.BotID, pay.UserID, pay.AmountIRR)
		s.notifyUser(pay.BotID, pay.UserID, fmt.Sprintf(
			"✓ <b>کیف پول شما شارژ شد</b>\n────────────────────\n▪ مبلغ: <b>%d تومان</b>\n▪ موجودی فعلی: <b>%d تومان</b>\n▪ کد پیگیری: <code>%s</code>",
			pay.AmountIRR, newBal, html.EscapeString(pay.RefCode),
		))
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
			cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
			if derr := cli.DeleteClient(inbIDs, ord.ClientUUID, ord.ClientEmail); derr != nil {
				low := strings.ToLower(derr.Error())
				if !strings.Contains(low, "not found") && !strings.Contains(low, "404") {
					return fmt.Errorf("حذف از 3X-UI ناموفق بود: %w", derr)
				}
			}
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
	_ = s.Store.UpdateOrderExpiry(ord.ID, newExp)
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
	return s.mlClientForBot(ord.BotID).ResetHWID(licID)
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
	_ = s.Store.UpdateOrderDelivery(ord.ID, "active", ord.ClientEmail, lic.Token, ord.SubID, "", sealed, ord.ExpiresAt)
	return s.Store.GetOrder(ord.ID)
}

func (s *Service) DeleteUserAndServices(botID, userID int64, removeXUI bool) error {
	if removeXUI {
		if ords, err := s.Store.ListOrders(botID, userID, 10000); err == nil {
			for _, o := range ords {
				if o.ProductKind == "vpn_3xui" {
					_ = s.DeleteOrderService(botID, o.ID)
				}
			}
		}
	}
	return s.Store.DeleteUser(botID, userID)
}
