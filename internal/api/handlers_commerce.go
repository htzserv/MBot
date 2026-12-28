package api

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/mlicense"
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
		FullName     string  `json:"full_name"`
		Username     string  `json:"username"`
		BalanceIRR   int64   `json:"balance_irr"`
		GroupID      int64   `json:"group_id"`
		TrialUsed    int     `json:"trial_used"`
		Blocked      bool    `json:"blocked"`
		LiteMode     *bool   `json:"lite_mode"`
		UserCategory *string `json:"user_category"`
	}
	if !readJSON(w, r, &req) { return }
	if req.GroupID > 0 {
		groups, _ := s.store.ListUserGroups(botID)
		found := false
		for _, g := range groups {
			if g.ID == req.GroupID {
				found = true
				break
			}
		}
		if !found {
			fail(w, 400, "invalid group_id for this bot")
			return
		}
	}
	if err := s.store.UpdateUser(botID, id, req.FullName, req.Username, req.BalanceIRR, req.GroupID, req.TrialUsed, req.Blocked); err != nil {
		fail(w, 500, err.Error()); return
	}
	if req.LiteMode != nil {
		_ = s.store.SetUserLiteMode(botID, id, *req.LiteMode)
	}
	if req.UserCategory != nil {
		_ = s.store.SetUserCategory(botID, id, *req.UserCategory)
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
		Delta      int64  `json:"delta"`
		Reset      bool   `json:"reset"`
		SetBalance *int64 `json:"set_balance"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	botID := s.resolveBotID(r)
	if req.Reset || req.SetBalance != nil {
		target := int64(0)
		if !req.Reset && req.SetBalance != nil {
			target = *req.SetBalance
		}
		bal, err := s.store.SetUserBalance(botID, id, target)
		if err != nil {
			fail(w, 404, err.Error())
			return
		}
		s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "user.balance", fmt.Sprintf("User %d set -> %d T", id, bal), r.RemoteAddr)
		if bal == 0 {
			s.bots.SendMessage(botID, id, "ℹ️ <b>ریست اعتبار کیف پول</b>\n────────────────────\n▪ موجودی کیف پول شما توسط مدیریت ریست شد.\n▪ موجودی فعلی: <b>0 تومان</b>")
		} else {
			s.bots.SendMessage(botID, id, fmt.Sprintf("ℹ️ <b>تغییر اعتبار کیف پول</b>\n────────────────────\n▪ موجودی کیف پول شما توسط مدیریت تنظیم شد.\n▪ موجودی فعلی: <b>%d تومان</b>", bal))
		}
		s.bots.LogOpsTopic(botID, "finance", fmt.Sprintf(
			"💰 <b>تنظیم/ریست موجودی کیف پول</b>\n────────────────────\n▪ کاربر: <code>%d</code>\n▪ موجودی جدید: <b>%d تومان</b>\n▪ توسط: <b>%s</b> (پنل وب)",
			id, bal, escapeHTML(r.Header.Get("X-MB-User")),
		))
		writeJSON(w, 200, map[string]any{"ok": true, "balance_irr": bal})
		return
	}
	if req.Delta == 0 {
		fail(w, 400, "delta must be non-zero")
		return
	}
	bal, err := s.store.AdjustUserBalance(botID, id, req.Delta)
	if err != nil {
		fail(w, 404, err.Error())
		return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "user.balance", fmt.Sprintf("User %d delta %+d T -> %d T", id, req.Delta, bal), r.RemoteAddr)
	if req.Delta > 0 {
		s.bots.SendMessage(botID, id, fmt.Sprintf("💰 <b>اعتبار کیف پول شما افزایش یافت</b>\n────────────────────\n▪ مبلغ شارژ: <b>+%d تومان</b>\n▪ موجودی فعلی: <b>%d تومان</b>", req.Delta, bal))
	} else {
		s.bots.SendMessage(botID, id, fmt.Sprintf("💸 <b>از اعتبار کیف پول شما کسر شد</b>\n────────────────────\n▪ مبلغ کسرشده: <b>%d تومان</b>\n▪ موجودی فعلی: <b>%d تومان</b>", -req.Delta, bal))
	}
	s.bots.LogOpsTopic(botID, "finance", fmt.Sprintf(
		"💰 <b>تغییر اعتبار کیف پول مشتری</b>\n────────────────────\n▪ کاربر: <code>%d</code>\n▪ تغییر: <b>%+d تومان</b> | موجودی جدید: <b>%d تومان</b>\n▪ توسط: <b>%s</b> (پنل وب)",
		id, req.Delta, bal, escapeHTML(r.Header.Get("X-MB-User")),
	))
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

func (s *Server) handleToggleUserLite(w http.ResponseWriter, r *http.Request) {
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
	next := !u.LiteMode
	_ = s.store.SetUserLiteMode(botID, id, next)
	writeJSON(w, 200, map[string]any{"ok": true, "lite_mode": next})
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
	if err := s.store.UpdateOrderDelivery(id, "delivered", ord.ClientEmail, ord.ClientUUID, ord.SubID, ord.SubURL, data, ord.ExpiresAt); err != nil {
		fail(w, 500, err.Error())
		return
	}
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
	if existing.Status == "paid" {
		fail(w, http.StatusBadRequest, "این تراکنش قبلاً تایید و پرداخت شده است")
		return
	}
	if existing.Status == "rejected" {
		fail(w, http.StatusBadRequest, "این تراکنش قبلاً رد شده است")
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
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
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
	rejected, err := s.store.RejectPaymentChecked(id, strings.TrimSpace(req.Note))
	if err != nil {
		fail(w, 500, err.Error())
		return
	}
	if !rejected {
		fail(w, http.StatusBadRequest, "این تراکنش قبلاً تایید یا رد شده است")
		return
	}
	s.bots.SendMessage(pay.BotID, pay.UserID, fmt.Sprintf("× پرداخت شما با کد <code>%s</code> توسط مدیریت رد شد.", escapeHTML(pay.RefCode)))
	s.bots.LogOpsTopic(pay.BotID, "finance", fmt.Sprintf(
		"💰 <b>پرداخت رد شد</b>\n────────────────────\n▪ کاربر: <code>%d</code> | مبلغ: <b>%d تومان</b>\n▪ کد: <code>%s</code> | توسط: <b>%s</b> (پنل وب)",
		pay.UserID, pay.AmountIRR, escapeHTML(pay.RefCode), escapeHTML(r.Header.Get("X-MB-User")),
	))
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleNOWPaymentsIPN(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimitBucket("nowpayments_ipn", clientIPKey(r), 60, time.Minute) {
		fail(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		fail(w, 400, "read error")
		return
	}
	var payload struct {
		PaymentStatus string  `json:"payment_status"`
		OrderID       string  `json:"order_id"`
		PriceAmount   float64 `json:"price_amount"`
		PriceCurrency string  `json:"price_currency"`
	}
	if json.Unmarshal(raw, &payload) != nil || payload.OrderID == "" {
		fail(w, 400, "invalid IPN payload")
		return
	}
	pay, err := s.store.GetPaymentByRef(payload.OrderID)
	if err != nil || pay.Method != "nowpayments" {
		// Uniform 403 prevents ref_code enumeration oracle
		fail(w, 403, "invalid IPN signature")
		return
	}
	st := s.store.GetBotSettings(pay.BotID)
	sig := r.Header.Get("x-nowpayments-sig")
	if !payment.VerifyNOWPaymentsIPN(raw, sig, st.NOWPaymentsIPNSecret) {
		fail(w, 403, "invalid IPN signature")
		return
	}
	if strings.ToLower(strings.TrimSpace(payload.PriceCurrency)) != "usd" {
		fail(w, 400, "unexpected currency")
		return
	}
	if expectedUSD, perr := strconv.ParseFloat(strings.TrimSpace(pay.AmountUSD), 64); perr == nil && expectedUSD > 0 {
		if payload.PriceAmount <= 0 || payload.PriceAmount < expectedUSD*0.97 {
			fail(w, 400, "underpaid amount")
			return
		}
	}
	if payload.PaymentStatus == "finished" || payload.PaymentStatus == "confirmed" {
		if _, serr := s.fulfiller.SettlePayment(pay.ID, "NOWPayments IPN: "+payload.PaymentStatus); serr != nil {
			fail(w, 500, serr.Error())
			return
		}
	}
	writeJSON(w, 200, map[string]any{"ok": true})
}

func (s *Server) handleBankSMSWebhook(w http.ResponseWriter, r *http.Request) {
	if !s.checkRateLimitBucket("sms_webhook", clientIPKey(r), 60, time.Minute) {
		fail(w, http.StatusTooManyRequests, "rate limit exceeded")
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil {
		fail(w, 400, "read error")
		return
	}
	// Security: reject ?key= query auth to avoid leaking webhook secrets in proxy/access logs.
	key := strings.TrimSpace(r.Header.Get("X-SMS-Key"))
	if key == "" {
		if authH := strings.TrimSpace(r.Header.Get("Authorization")); strings.HasPrefix(strings.ToLower(authH), "bearer ") {
			key = strings.TrimSpace(authH[7:])
		}
	}
	botID, st, ok := s.store.FindBotBySMSKey(key)
	sig := strings.TrimSpace(r.Header.Get("X-MLicense-Signature"))
	if !ok && sig != "" {
		if botsList, berr := s.store.ListBots(false); berr == nil {
			for _, bi := range botsList {
				cand := s.store.GetBotSettings(bi.ID)
				if cand.SMSWebhookKey != "" && mlicense.VerifyHMACSignature(raw, sig, cand.SMSWebhookKey) {
					botID, st, ok = bi.ID, cand, true
					break
				}
			}
		}
	}
	if !ok {
		fail(w, 403, "invalid SMS webhook credentials")
		return
	}
	if sig != "" && !mlicense.VerifyHMACSignature(raw, sig, st.SMSWebhookKey) {
		fail(w, 403, "invalid X-MLicense-Signature")
		return
	}
	var req struct {
		Event       string `json:"event"`
		Text        string `json:"text"`
		Body        string `json:"body"`
		AmountIRR   int64  `json:"amount_irr"`
		AmountToman int64  `json:"amount_toman"`
		AmountRial  int64  `json:"amount_rial"`
		Sender      string `json:"sender"`
		TxType      string `json:"tx_type"`
		Message     *struct {
			ID          int64  `json:"id"`
			Sender      string `json:"sender"`
			Body        string `json:"body"`
			AmountToman int64  `json:"amount_toman"`
			AmountRial  int64  `json:"amount_rial"`
			TxType      string `json:"tx_type"`
			DedupHash   string `json:"dedup_hash"`
		} `json:"message"`
	}
	if json.Unmarshal(raw, &req) != nil {
		fail(w, 400, "invalid JSON payload")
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
	var amt int64
	switch {
	case req.AmountToman > 0:
		amt = req.AmountToman
	case req.AmountRial > 0:
		amt = req.AmountRial / 10
	case req.AmountIRR > 0:
		amt = req.AmountIRR
	}
	txType := strings.ToLower(strings.TrimSpace(req.TxType))
	sender := strings.TrimSpace(req.Sender)
	var msgID int64
	var msgDedup string
	if req.Message != nil {
		msgID = req.Message.ID
		msgDedup = strings.TrimSpace(req.Message.DedupHash)
		if smsText == "" {
			smsText = strings.TrimSpace(req.Message.Body)
		}
		if sender == "" {
			sender = strings.TrimSpace(req.Message.Sender)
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
	// Strictly accept only deposit SMS when tx_type is provided (reject unknown/withdraw/debit)
	if txType != "" && txType != "deposit" {
		writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "reason": "ignored non-deposit SMS: " + txType})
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
	// Build stable deduplication key (15-minute window when sender supplies no msg ID / dedup hash)
	dedupKey := ""
	if msgDedup != "" {
		dedupKey = fmt.Sprintf("ml:%d:%s", botID, msgDedup)
	} else if msgID > 0 {
		dedupKey = fmt.Sprintf("mlid:%d:%d", botID, msgID)
	} else {
		h := sha256.Sum256([]byte(fmt.Sprintf("%d|%s|%s|%d|%d", botID, sender, smsText, amt, time.Now().Unix()/900)))
		dedupKey = "smsh:" + hex.EncodeToString(h[:16])
	}
	if s.store.HasSMSDedup(dedupKey) {
		writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "duplicate": true})
		return
	}
	// Match open invoice BEFORE recording dedup so unmatched/early SMS is not permanently lost
	pay, err := s.store.FindMatchingWaitingCardPayment(botID, amt, 45*60)
	if err != nil {
		writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "parsed_amount_irr": amt})
		return
	}
	if !s.store.RecordSMSDedup(dedupKey, botID, pay.ID) {
		writeJSON(w, 200, map[string]any{"ok": true, "matched": false, "duplicate": true})
		return
	}
	settled, serr := s.fulfiller.SettlePayment(pay.ID, "Auto-approved via Bank SMS")
	if serr != nil {
		// Release dedup key only if the payment was NOT marked paid (allows safe retry on DB error)
		if settled == nil || settled.Status != "paid" {
			s.store.DeleteSMSDedup(dedupKey)
		}
		writeJSON(w, http.StatusInternalServerError, map[string]any{"ok": false, "matched": true, "bot_id": botID, "ref_code": pay.RefCode, "amount_irr": amt, "error": serr.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"ok": true, "matched": true, "bot_id": botID, "ref_code": pay.RefCode, "amount_irr": amt})
}
