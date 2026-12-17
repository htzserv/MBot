package fulfill

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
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

// GenerateClientEmail builds a 3X-UI client email according to the bot's configured UsernamePattern & UsernamePrefix.
func (s *Service) GenerateClientEmail(botID, userID, orderID int64, customName string) string {
	st := s.Store.GetBotSettings(botID)
	pfx := strings.TrimRight(cleanNameRe.ReplaceAllString(strings.TrimSpace(st.UsernamePrefix), ""), "_-")
	if pfx == "" {
		pfx = "mb"
	}
	customClean := cleanNameRe.ReplaceAllString(strings.TrimSpace(customName), "")
	if len(customClean) > 24 {
		customClean = customClean[:24]
	}
	switch st.UsernamePattern {
	case "prefix_seq":
		return fmt.Sprintf("%s_%03d", pfx, s.Store.NextOrderSequence(botID))
	case "tg_user_seq":
		u, err := s.Store.GetUser(botID, userID)
		base := fmt.Sprintf("u%d", userID)
		if err == nil && u.Username != "" {
			if c := cleanNameRe.ReplaceAllString(u.Username, ""); c != "" {
				base = c
			}
		}
		return fmt.Sprintf("%s_%d", base, s.Store.NextOrderSequence(botID))
	case "custom_user":
		if customClean != "" {
			return fmt.Sprintf("%s_%s", pfx, customClean)
		}
		return fmt.Sprintf("%s_%d_%s", pfx, userID, randHex4())
	case "custom_user_rand":
		if customClean != "" {
			return fmt.Sprintf("%s_%s_%s", pfx, customClean, randHex4())
		}
		return fmt.Sprintf("%s_%d_%s", pfx, userID, randHex4())
	default: // prefix_uid_rand
		return fmt.Sprintf("%s_%d_%s", pfx, userID, randHex4())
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
		return nil, fmt.Errorf("سرور اکانت تست یافت نشد")
	}
	inbIDs := ParseInboundIDs("", srv.InboundsJSON)
	if len(inbIDs) == 0 {
		return nil, fmt.Errorf("هیچ اینباندی روی سرور %s انتخاب نشده است", srv.Name)
	}
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	email := fmt.Sprintf("trial_%d_%s", userID, randHex4())
	totalBytes := int64(st.TrialTrafficMB) * 1024 * 1024
	dur := time.Duration(st.TrialHours) * time.Hour
	created, err := cli.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, 1, 0, "MBot Free Trial")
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
		OrderCode:     fmt.Sprintf("TRL-%s", strings.ToUpper(randHex4())),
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
	created, err := cli.AddClientToInboundsFull(inbIDs, email, totalBytes, dur, st.DefaultIPLimit, resetDays, "MBot Custom #"+ord.OrderCode)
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
	newExp, err := cli.RenewClient(inbIDs, ord.ClientUUID, ord.ClientEmail, ord.SubID, prod.TrafficGB, prod.DurationDays, prod.IPLimit, "MBot Renew #"+ord.OrderCode)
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
	if tr.ExpiryTime > 0 {
		curExpMs = tr.ExpiryTime
	}
	newTotal := curTotal + int64(addGB)*1024*1024*1024
	st := s.Store.GetBotSettings(ord.BotID)
	if err := cli.ModifyClientParams(inbIDs, ord.ClientUUID, ord.ClientEmail, ord.SubID, newTotal, curExpMs, st.DefaultIPLimit, xui.ResetDaysFromPolicy(st.TrafficResetPolicy), false, "MBot +"+strconv.Itoa(addGB)+"GB"); err != nil {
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
	if err := cli.ModifyClientParams(inbIDs, ord.ClientUUID, ord.ClientEmail, ord.SubID, curTotal, newExp*1000, st.DefaultIPLimit, xui.ResetDaysFromPolicy(st.TrafficResetPolicy), false, "MBot +"+strconv.Itoa(addDays)+"d"); err != nil {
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
	st := s.Store.GetBotSettings(ord.BotID)
	if err := cli.ModifyClientParams(inbIDs, ord.ClientUUID, ord.ClientEmail, newSubID, curTotal, curExpMs, st.DefaultIPLimit, -1, false, "MBot RevokeSub"); err != nil {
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
		ipLim := prod.IPLimit
		if ipLim <= 0 {
			ipLim = st.DefaultIPLimit
		}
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
					ord.OrderCode, prod.Name, subURL,
				))
			}
		}
		return updated, nil

	case "digital_stock":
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
				ord.OrderCode, prod.Name, payload,
			))
		}
		return updated, nil

	default:
		_ = s.Store.UpdateOrderDelivery(ord.ID, "pending", "", "", "", "", "Awaiting admin fulfillment", 0)
		updated, _ := s.Store.GetOrder(ord.ID)
		if sendNotify {
			s.notifyUser(ord.BotID, ord.UserID, fmt.Sprintf(
				"✓ <b>پرداخت سفارش شما تایید شد</b>\n────────────────────\n▪ کد سفارش: <code>%s</code>\n▪ محصول: <b>%s</b>\n▪ وضعیت: در صف تحویل توسط پشتیبانی",
				ord.OrderCode, prod.Name,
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
	if pay.AmountIRR > 0 {
		s.RewardReferrer(pay.BotID, pay.UserID, pay.AmountIRR)
	}
	if pay.OrderID > 0 {
		if _, ferr := s.FulfillOrder(pay.OrderID); ferr != nil {
			if pay.AmountIRR > 0 {
				_, _ = s.Store.AdjustUserBalance(pay.BotID, pay.UserID, pay.AmountIRR)
			}
			s.notifyUser(pay.BotID, pay.UserID, fmt.Sprintf(
				"! <b>پرداخت تایید شد اما تحویل خودکار با خطا مواجه شد</b>\nمبلغ به کیف پول شما برگشت داده شد. خطا: <code>%s</code>",
				ferr.Error(),
			))
			return pay, ferr
		}
		return pay, nil
	}
	if pay.AmountIRR > 0 {
		newBal, _ := s.Store.AdjustUserBalance(pay.BotID, pay.UserID, pay.AmountIRR)
		s.notifyUser(pay.BotID, pay.UserID, fmt.Sprintf(
			"✓ <b>کیف پول شما شارژ شد</b>\n────────────────────\n▪ مبلغ: <b>%d تومان</b>\n▪ موجودی فعلی: <b>%d تومان</b>\n▪ کد پیگیری: <code>%s</code>",
			pay.AmountIRR, newBal, pay.RefCode,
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
			_ = cli.DeleteClient(inbIDs, ord.ClientUUID, ord.ClientEmail)
		}
	}
	return s.Store.DeleteOrder(botID, orderID)
}

func (s *Service) DeleteUserAndServices(botID, userID int64, removeXUI bool) error {
	if removeXUI {
		if ords, err := s.Store.ListOrders(botID, userID, 200); err == nil {
			for _, o := range ords {
				if o.ProductKind == "vpn_3xui" && o.Status == "active" {
					_ = s.DeleteOrderService(botID, o.ID)
				}
			}
		}
	}
	return s.Store.DeleteUser(botID, userID)
}
