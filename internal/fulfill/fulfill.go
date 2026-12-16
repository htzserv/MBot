package fulfill

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/netutil"
	"github.com/htzserv/MBot/internal/xui"
)

type Notifier func(chatID int64, htmlText string)

type Service struct {
	Store  *db.Store
	Notify Notifier
}

func (s *Service) effectiveProxy() string {
	st := s.Store.GetSettings()
	if st.SocksProxy != "" && netutil.IsProxyReachable(st.SocksProxy) {
		return st.SocksProxy
	}
	return ""
}

func (s *Service) notifyUser(uid int64, msg string) {
	if s.Notify != nil && uid != 0 && msg != "" {
		s.Notify(uid, msg)
	}
}

func parseInboundIDs(csv string, serverInboundsJSON string) []int {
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

// FulfillOrder delivers a paid order according to its product kind:
// - vpn_3xui: creates client on 3x-ui server and sends subscription link
// - digital_stock: claims 1 item from stock_items (datacenter account / license / ready VPS) and sends it
// - manual_service: marks pending admin fulfillment and notifies user
func (s *Service) FulfillOrder(orderID int64) (*db.Order, error) {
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
		inbIDs := parseInboundIDs(prod.InboundIDs, srv.InboundsJSON)
		if len(inbIDs) == 0 {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", "no inbounds configured", 0)
			return nil, fmt.Errorf("no inbounds configured on %s", srv.Name)
		}
		cli := xui.NewClient(srv.PanelURL, srv.Username, srv.Password, srv.APIToken, "")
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
		s.notifyUser(ord.UserID, fmt.Sprintf(
			"✓ <b>سرویس شما آماده و فعال شد</b>\n────────────────────\n▪ کد سفارش: <code>%s</code>\n▪ محصول: <b>%s</b>\n▪ لینک اشتراک (Sub):\n<code>%s</code>",
			ord.OrderCode, prod.Name, subURL,
		))
		return updated, nil

	case "digital_stock":
		payload, err := s.Store.ClaimOneStockItem(prod.ID, ord.ID, ord.UserID)
		if err != nil {
			_ = s.Store.UpdateOrderDelivery(ord.ID, "failed", "", "", "", "", "out of stock", 0)
			return nil, err
		}
		_ = s.Store.UpdateOrderDelivery(ord.ID, "delivered", "", "", "", "", payload, 0)
		updated, _ := s.Store.GetOrder(ord.ID)
		s.notifyUser(ord.UserID, fmt.Sprintf(
			"✓ <b>سفارش دیجیتال شما تحویل داده شد</b>\n────────────────────\n▪ کد سفارش: <code>%s</code>\n▪ محصول: <b>%s</b>\n\n<pre>%s</pre>",
			ord.OrderCode, prod.Name, payload,
		))
		return updated, nil

	default:
		_ = s.Store.UpdateOrderDelivery(ord.ID, "pending", "", "", "", "", "Awaiting admin fulfillment", 0)
		updated, _ := s.Store.GetOrder(ord.ID)
		s.notifyUser(ord.UserID, fmt.Sprintf(
			"✓ <b>پرداخت سفارش شما تایید شد</b>\n────────────────────\n▪ کد سفارش: <code>%s</code>\n▪ محصول: <b>%s</b>\n▪ وضعیت: در صف تحویل توسط پشتیبانی",
			ord.OrderCode, prod.Name,
		))
		return updated, nil
	}
}

// SettlePayment atomically marks a payment as paid and either credits the wallet or fulfills the linked order.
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
		return pay, nil // already paid (idempotent)
	}
	if pay.OrderID > 0 {
		if _, ferr := s.FulfillOrder(pay.OrderID); ferr != nil {
			// Refund to wallet if fulfillment fails so customer never loses money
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
	// Wallet top-up
	if pay.AmountIRR > 0 {
		newBal, _ := s.Store.AdjustUserBalance(pay.UserID, pay.AmountIRR)
		s.notifyUser(pay.UserID, fmt.Sprintf(
			"✓ <b>کیف پول شما شارژ شد</b>\n────────────────────\n▪ مبلغ: <b>%d تومان</b>\n▪ موجودی فعلی: <b>%d تومان</b>\n▪ کد پیگیری: <code>%s</code>",
			pay.AmountIRR, newBal, pay.RefCode,
		))
	}
	return pay, nil
}
