package api

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/htzserv/MBot/internal/payment"
)

func (s *Server) handleListUsers(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("q")
	users, total, err := s.store.ListUsers(s.resolveBotID(r), q, 50, 0)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "users": users, "total": total})
}

func (s *Server) handleGetUser(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok { return }
	u, err := s.store.GetUser(botID, id)
	if err != nil { fail(w, 404, "user not found"); return }
	ords, _ := s.store.ListOrders(botID, id, 50)
	writeJSON(w, 200, map[string]any{"ok": true, "user": u, "orders": ords})
}

func (s *Server) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok { return }
	var req struct {
		FullName   string `json:"full_name"`
		Username   string `json:"username"`
		BalanceIRR int64  `json:"balance_irr"`
		GroupID    int64  `json:"group_id"`
		TrialUsed  int    `json:"trial_used"`
		Blocked    bool   `json:"blocked"`
	}
	if !readJSON(w, r, &req) { return }
	if err := s.store.UpdateUser(botID, id, req.FullName, req.Username, req.BalanceIRR, req.GroupID, req.TrialUsed, req.Blocked); err != nil {
		fail(w, 500, err.Error()); return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "user.update", fmt.Sprintf("User %d (bal=%d T, grp=%d)", id, req.BalanceIRR, req.GroupID), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "اطلاعات کاربر بروزرسانی شد."})
}

func (s *Server) handleDeleteUser(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok { return }
	removeXUI := r.URL.Query().Get("remove_xui") != "0"
	if err := s.fulfiller.DeleteUserAndServices(botID, id, removeXUI); err != nil {
		fail(w, 500, err.Error()); return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "user.delete", fmt.Sprintf("Deleted user %d (xui=%v)", id, removeXUI), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "کاربر و سرویس‌های مرتبط حذف شدند."})
}

func (s *Server) handleDeleteOrder(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok { return }
	if err := s.fulfiller.DeleteOrderService(botID, id); err != nil {
		fail(w, 400, err.Error()); return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "order.delete", fmt.Sprintf("Deleted order #%d", id), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "message": "سرویس از 3X-UI و دیتابیس حذف شد."})
}

func (s *Server) handleAdjustBalance(w http.ResponseWriter, r *http.Request) {
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Delta int64 `json:"delta"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	if req.Delta == 0 {
		fail(w, 400, "delta must be non-zero")
		return
	}
	bal, err := s.store.AdjustUserBalance(s.resolveBotID(r), id, req.Delta)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	s.store.AddAuditLog(s.resolveBotID(r), r.Header.Get("X-MB-User"), "user.balance", fmt.Sprintf("User %d delta %+d T -> %d T", id, req.Delta, bal), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "balance_irr": bal})
}

func (s *Server) handleToggleBlock(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	u, err := s.store.GetUser(botID, id)
	if err != nil {
		fail(w, 404, "user not found")
		return
	}
	next := !u.Blocked
	_ = s.store.SetUserBlocked(botID, id, next)
	writeJSON(w, 200, map[string]any{"ok": true, "blocked": next})
}

func (s *Server) handleListOrders(w http.ResponseWriter, r *http.Request) {
	ords, err := s.store.ListOrders(s.resolveBotID(r), 0, 80)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "orders": ords})
}

func (s *Server) handleManualDeliverOrder(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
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
	if err != nil || ord.BotID != botID {
		fail(w, 404, "order not found")
		return
	}
	data := strings.TrimSpace(req.DeliveredData)
	if data == "" {
		fail(w, 400, "delivery data is required")
		return
	}
	_ = s.store.UpdateOrderDelivery(id, "delivered", ord.ClientEmail, ord.ClientUUID, ord.SubID, ord.SubURL, data, ord.ExpiresAt)
	s.bots.SendMessage(ord.BotID, ord.UserID, fmt.Sprintf("✓ <b>سفارش %s تحویل داده شد</b>\n────────────────────\n<pre>%s</pre>", escapeHTML(ord.OrderCode), escapeHTML(data)))
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleListPayments(w http.ResponseWriter, r *http.Request) {
	st := r.URL.Query().Get("status")
	pays, err := s.store.ListPayments(s.resolveBotID(r), st, 80)
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "payments": pays})
}

func (s *Server) handleApprovePayment(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	existing, err := s.store.GetPayment(id)
	if err != nil || existing.BotID != botID {
		fail(w, 404, "payment not found")
		return
	}
	pay, err := s.fulfiller.SettlePayment(id, "Approved via Web Dashboard")
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "payment.approve", fmt.Sprintf("Ref %s (%d T)", pay.RefCode, pay.AmountIRR), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{"ok": true, "payment": pay})
}

func (s *Server) handleRejectPayment(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	id, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		Note string `json:"note"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	pay, err := s.store.GetPayment(id)
	if err != nil || pay.BotID != botID {
		fail(w, 404, "payment not found")
		return
	}
	if pay.Status == "paid" {
		fail(w, http.StatusBadRequest, "این تراکنش قبلاً تایید و پرداخت شده است")
		return
	}
	_ = s.store.RejectPayment(id, strings.TrimSpace(req.Note))
	s.bots.SendMessage(pay.BotID, pay.UserID, fmt.Sprintf("× پرداخت شما با کد <code>%s</code> توسط مدیریت رد شد.", escapeHTML(pay.RefCode)))
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleNOWPaymentsIPN(w http.ResponseWriter, r *http.Request) {
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		fail(w, 400, "read error")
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
	pay, err := s.store.GetPaymentByRef(payload.OrderID)
	if err != nil {
		fail(w, 404, "payment not found")
		return
	}
	st := s.store.GetBotSettings(pay.BotID)
	sig := r.Header.Get("x-nowpayments-sig")
	if !payment.VerifyNOWPaymentsIPN(raw, sig, st.NOWPaymentsIPNSecret) {
		fail(w, 403, "invalid IPN signature")
		return
	}
	if payload.PaymentStatus == "finished" || payload.PaymentStatus == "confirmed" {
		_, _ = s.fulfiller.SettlePayment(pay.ID, "NOWPayments IPN: "+payload.PaymentStatus)
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleBankSMSWebhook(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimSpace(r.Header.Get("X-SMS-Key"))
	if key == "" {
		key = strings.TrimSpace(r.URL.Query().Get("key"))
	}
	if key == "" {
		if authH := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(authH), "bearer ") {
			key = strings.TrimSpace(authH[7:])
		}
	}
	botID, st, ok := s.store.FindBotBySMSKey(key)
	if !ok {
		fail(w, 403, "invalid SMS webhook key")
		return
	}
	var req struct {
		Event     string `json:"event"`
		Text      string `json:"text"`
		Body      string `json:"body"`
		AmountIRR int64  `json:"amount_irr"`
		Sender    string `json:"sender"`
		TxType    string `json:"tx_type"`
		Message   *struct {
			Sender      string `json:"sender"`
			Body        string `json:"body"`
			AmountToman int64  `json:"amount_toman"`
			AmountRial  int64  `json:"amount_rial"`
			TxType      string `json:"tx_type"`
		} `json:"message"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	// Clean handshake response for MLicense "Test Webhook" button
	if strings.EqualFold(strings.TrimSpace(req.Event), "sms.test") {
		writeJSON(w, 200, map[string]any{"ok": true, "test": true, "bot_id": botID, "message": "MBot SMS webhook connected"})
		return
	}
	smsText := strings.TrimSpace(req.Text)
	if smsText == "" {
		smsText = strings.TrimSpace(req.Body)
	}
	amt := req.AmountIRR
	txType := strings.ToLower(strings.TrimSpace(req.TxType))
	if req.Message != nil {
		if smsText == "" {
			smsText = strings.TrimSpace(req.Message.Body)
		}
		if amt <= 0 {
			if req.Message.AmountToman > 0 {
				amt = req.Message.AmountToman
			} else if req.Message.AmountRial > 0 {
				amt = req.Message.AmountRial / 10
			}
		}
		if txType == "" {
			txType = strings.ToLower(strings.TrimSpace(req.Message.TxType))
		}
	}
	if txType == "withdraw" || txType == "withdrawal" || txType == "debit" {
		writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "reason": "ignored withdrawal SMS"})
		return
	}
	if amt <= 0 && smsText != "" {
		parsed, parsedOK := payment.ParseBankSMSDepositToman(smsText)
		if !parsedOK {
			writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "reason": "not a deposit SMS"})
			return
		}
		amt = parsed
	}
	if amt <= 0 {
		writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "reason": "no deposit amount found"})
		return
	}
	if !st.SMSAutoApprove {
		writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "parsed_amount_irr": amt, "reason": "auto-approve disabled"})
		return
	}
	pay, err := s.store.FindMatchingWaitingCardPayment(botID, amt, 45*60)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "parsed_amount_irr": amt})
		return
	}
	_, serr := s.fulfiller.SettlePayment(pay.ID, "Auto-approved via Bank SMS")
	writeJSON(w, 200, map[string]any{"ok": serr == nil, "matched": true, "bot_id": botID, "ref_code": pay.RefCode, "amount_irr": amt})
}
