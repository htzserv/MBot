package fulfill

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/xui"
)

type Notifier func(chatID int64, htmlText string)

type Service struct {
	Store      *db.Store
	Notify     Notifier
	DeliverVPN func(orderID int64)
}

func (s *Service) notifyUser(uid int64, msg string) {
	if s.Notify != nil && uid != 0 && msg != "" {
		s.Notify(uid, msg)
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

// RewardReferrer credits affiliate commission if referral program is enabled and buyer has a referrer.
func (s *Service) RewardReferrer(buyerID, amountIRR int64) {
	st := s.Store.GetSettings()
	if !st.ReferralEnabled || st.ReferralPercent <= 0 || amountIRR <= 0 {
		return
	}
	u, err := s.Store.GetUser(buyerID)
	if err != nil || u.ReferredBy <= 0 || u.ReferredBy == buyerID {
		return
	}
	comm := (amountIRR * int64(st.ReferralPercent)) / 100
	if comm <= 0 {
		return
	}
	newBal, err := s.Store.CreditReferralCommission(u.ReferredBy, comm)
	if err == nil {
		s.notifyUser(u.ReferredBy, fmt.Sprintf(
			"◎ <b>پورسانت دعوت از دوستان واریز شد</b>\n────────────────────\n▪ مبلغ پورسانت: <b>%d تومان</b> (%d%%)\n▪ موجودی فعلی کیف پول: <b>%d تومان</b>",
			comm, st.ReferralPercent, newBal,
		))
	}
}

// ProvisionTrial creates a free 3X-UI trial account (MB + hours) for a user.
func (s *Service) ProvisionTrial(userID int64) (*db.Order, error) {
	st := s.Store.GetSettings()
	if !st.TrialEnabled {
		return nil, fmt.Errorf("اکانت تست رایگان در حال حاضر غیرفعال است")
	}
	srvID := st.TrialServerID
	if srvID <= 0 {
		srvs, _ := s.Store.ListServers(false)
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
	if err := s.Store.IncrementTrialUsed(userID, st.TrialMaxPerUsr); err != nil {
		return nil, fmt.Errorf("شما قبلاً از سهمیه اکانت تست رایگان خود استفاده کرده‌اید")
	}
	srv, err := s.Store.GetServer(srvID, true)
	if err != nil {
		return nil, fmt.Errorf("سرور اکانت تست یافت نشد")
	}
	inbIDs := ParseInboundIDs("", srv.InboundsJSON)
	if len(inbIDs) == 0 {
		return nil, fmt.Errorf("هیچ اینباندی روی سرور %s انتخاب نشده است", srv.Name)
	}
	cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
	email := fmt.Sprintf("trial_%d_%d", userID, time.Now().Unix()%10000)
	totalBytes := int64(st.TrialTrafficMB) * 1024 * 1024
	dur := time.Duration(st.TrialHours) * time.Hour
	created, err := cli.AddClientToInboundsCustom(inbIDs, email, totalBytes, dur, 1, "MBot Free Trial")
	if err != nil {
		return nil, err
	}
	subBase := strings.TrimRight(srv.SubBaseURL, "/")
	if subBase == "" {
		subBase = strings.TrimRight(srv.PanelURL, "/") + "/sub"
	}
	subURL := subBase + "/" + created.SubID
	ord := &db.Order{
		OrderCode:     fmt.Sprintf("TRL-%d", time.Now().Unix()%100000),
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

// RenewOrder extends an existing 3X-UI order with its product's full traffic & duration.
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

// FulfillOrder delivers a paid order and notifies the customer.
func (s *Service) FulfillOrder(orderID int64) (*db.Order, error) {
	return s.FulfillOrderOpts(orderID, true)
}

// FulfillOrderOpts delivers a paid order; pass sendNotify=false when the caller renders the card directly.
func (s *Service) FulfillOrderOpts(orderID int64, sendNotify bool) (*db.Order, error) {
	ord, err := s.Store.GetOrder(orderID)
	if err != nil {
		return nil, err
	}
	prod, err := s.Store.GetProduct(ord.ProductID)
	if err != nil {
		return nil, err
	}

	switch prod.Kind {
	case "vpn_3xui":
		srv, err := s.Store.GetServer(prod.ServerID, true)
		if err != nil {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", "3x-ui server not found", 0)
			return nil, fmt.Errorf("3x-ui server #%d not found", prod.ServerID)
		}
		inbIDs := ParseInboundIDs(prod.InboundIDs, srv.InboundsJSON)
		if len(inbIDs) == 0 {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", "no inbounds configured", 0)
			return nil, fmt.Errorf("no inbounds configured on %s", srv.Name)
		}
		cli := xui.NewClientWithMode(srv.PanelURL, srv.AuthMode, srv.Username, srv.Password, srv.APIToken, "")
		email := fmt.Sprintf("mb_%d_%d", ord.UserID, ord.ID)
		note := fmt.Sprintf("MBot #%s", ord.OrderCode)
		created, err := cli.AddClientToInbounds(inbIDs, email, prod.TrafficGB, prod.DurationDays, prod.IPLimit, note)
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
				s.DeliverVPN(ord.ID)
			} else {
				s.notifyUser(ord.UserID, fmt.Sprintf(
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
			s.notifyUser(ord.UserID, fmt.Sprintf(
				"✓ <b>سفارش دیجیتال شما تحویل داده شد</b>\n────────────────────\n▪ کد سفارش: <code>%s</code>\n▪ محصول: <b>%s</b>\n\n<pre>%s</pre>",
				ord.OrderCode, prod.Name, payload,
			))
		}
		return updated, nil

	default:
		_ = s.Store.UpdateOrderDelivery(ord.ID, "pending", "", "", "", "", "Awaiting admin fulfillment", 0)
		updated, _ := s.Store.GetOrder(ord.ID)
		if sendNotify {
			s.notifyUser(ord.UserID, fmt.Sprintf(
				"✓ <b>پرداخت سفارش شما تایید شد</b>\n────────────────────\n▪ کد سفارش: <code>%s</code>\n▪ محصول: <b>%s</b>\n▪ وضعیت: در صف تحویل توسط پشتیبانی",
				ord.OrderCode, prod.Name,
			))
		}
		return updated, nil
	}
}

// SettlePayment atomically marks a payment as paid, rewards referrer, and fulfills or credits wallet.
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
		s.RewardReferrer(pay.UserID, pay.AmountIRR)
	}
	if pay.OrderID > 0 {
		if _, ferr := s.FulfillOrder(pay.OrderID); ferr != nil {
			if pay.AmountIRR > 0 {
				_, _ = s.Store.AdjustUserBalance(pay.UserID, pay.AmountIRR)
			}
			s.notifyUser(pay.UserID, fmt.Sprintf(
				"! <b>پرداخت تایید شد اما تحویل خودکار با خطا مواجه شد</b>\nمبلغ به کیف پول شما برگشت داده شد. خطا: <code>%s</code>",
				ferr.Error(),
			))
			return pay, ferr
		}
		return pay, nil
	}
	if pay.AmountIRR > 0 {
		newBal, _ := s.Store.AdjustUserBalance(pay.UserID, pay.AmountIRR)
		s.notifyUser(pay.UserID, fmt.Sprintf(
			"✓ <b>کیف پول شما شارژ شد</b>\n────────────────────\n▪ مبلغ: <b>%d تومان</b>\n▪ موجودی فعلی: <b>%d تومان</b>\n▪ کد پیگیری: <code>%s</code>",
			pay.AmountIRR, newBal, pay.RefCode,
		))
	}
	return pay, nil
}
