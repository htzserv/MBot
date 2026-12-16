package api

import (
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/htzserv/MBot/internal/payment"
)

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	users, total, err := s.store.ListUsers(q, 50, 0)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "users": users, "total": total})
}

func (s *Server) handleAdjustBalance(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Delta int64 `json:"delta"`
	}
	if !readJSON(w, r, &req) || req.Delta == 0 {
		return
	}
	bal, err := s.store.AdjustUserBalance(id, req.Delta)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "balance_irr": bal})
}

func (s *Server) handleToggleBlock(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	u, err := s.store.GetUser(id)
	if err != nil {
		fail(w, 404, "user not found")
		return
	}
	next := !u.Blocked
	_ = s.store.SetUserBlocked(id, next)
	writeJSON(w, 200, map[string]any{"ok": true, "blocked": next})
}

func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) {
	ords, err := s.store.ListOrders(0, 80)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "orders": ords})
}

func (s *Server) handleManualDeliverOrder(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		DeliveredData string `json:"delivered_data"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	ord, err := s.store.GetOrder(id)
	if err != nil {
		fail(w, 404, "order not found")
		return
	}
	data := strings.TrimSpace(req.DeliveredData)
	if data == "" {
		fail(w, 400, "delivery data is required")
		return
	}
	_ = s.store.UpdateOrderDelivery(id, "delivered", ord.ClientEmail, ord.ClientUUID, ord.SubID, ord.SubURL, data, ord.ExpiresAt)
	s.bot.SendMessage(ord.UserID, fmt.Sprintf("✓ <b>سفارش %s تحویل داده شد</b>\n────────────────────\n<pre>%s</pre>", ord.OrderCode, data))
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleListPayments(w http.ResponseWriter, r *http.Request) {
	st := r.URL.Query().Get("status")
	pays, err := s.store.ListPayments(st, 80)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "payments": pays})
}

func (s *Server) handleApprovePayment(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	pay, err := s.fulfiller.SettlePayment(id, "Approved via Web Dashboard")
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "payment": pay})
}

func (s *Server) handleRejectPayment(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	pay, _ := s.store.GetPayment(id)
	_ = s.store.RejectPayment(id, strings.TrimSpace(req.Note))
	if pay != nil {
		s.bot.SendMessage(pay.UserID, fmt.Sprintf("× پرداخت شما با کد <code>%s</code> توسط مدیریت رد شد.", pay.RefCode))
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// POST /api/payments/nowpayments-ipn (Signed HMAC-SHA512 webhook from NOWPayments)
func (s *Server) handleNOWPaymentsIPN(w http.ResponseWriter, r *http.Request) {
	st := s.store.GetSettings()
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		fail(w, 400, "read error")
		return
	}
	sig := r.Header.Get("x-nowpayments-sig")
	if !payment.VerifyNOWPaymentsIPN(raw, sig, st.NOWPaymentsIPNSecret) {
		fail(w, 403, "invalid IPN signature")
		return
	}
	var payload struct {
		PaymentStatus string `json:"payment_status"`
		OrderID       string `json:"order_id"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.OrderID == "" {
		fail(w, 400, "invalid IPN payload")
		return
	}
	if payload.PaymentStatus == "finished" || payload.PaymentStatus == "confirmed" {
		if pay, err := s.store.GetPaymentByRef(payload.OrderID); err == nil {
			_, _ = s.fulfiller.SettlePayment(pay.ID, "NOWPayments IPN: "+payload.PaymentStatus)
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

// POST /api/payments/sms-webhook (Optional Bank SMS Auto-Approve bridge for Card-to-Card)
func (s *Server) handleBankSMSWebhook(w http.ResponseWriter, r *http.Request) {
	st := s.store.GetSettings()
	key := strings.TrimSpace(r.Header.Get("X-SMS-Key"))
	if key == "" {
		key = strings.TrimSpace(r.URL.Query().Get("key"))
	}
	if st.SMSWebhookKey == "" || subtle.ConstantTimeCompare([]byte(key), []byte(st.SMSWebhookKey)) != 1 {
		fail(w, 403, "invalid SMS webhook key")
		return
	}
	var req struct {
		Text       string `json:"text"`
		AmountIRR  int64  `json:"amount_irr"`
		Sender     string `json:"sender"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	amt := req.AmountIRR
	if amt <= 0 && req.Text != "" {
		parsed, ok := payment.ParseBankSMSDepositToman(req.Text)
		if !ok {
			writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "reason": "not a deposit SMS"})
			return
		}
		amt = parsed
	}
	if !st.SMSAutoApprove {
		writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "parsed_amount_irr": amt, "reason": "auto-approve disabled"})
		return
	}
	pay, err := s.store.FindMatchingWaitingCardPayment(amt, 45*60)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "parsed_amount_irr": amt})
		return
	}
	_, serr := s.fulfiller.SettlePayment(pay.ID, "Auto-approved via Bank SMS")
	writeJSON(w, 200, map[string]any{"ok": serr == nil, "matched": true, "ref_code": pay.RefCode, "amount_irr": amt})
}
