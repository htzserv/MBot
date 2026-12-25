package bot

import (
	"fmt"
	"log"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
)

// starsFor converts a toman amount to Telegram Stars (rounded up, min 1).
func starsFor(irr, pricePerStar int64) int64 {
	if pricePerStar <= 0 {
		return 0
	}
	n := (irr + pricePerStar - 1) / pricePerStar
	if n < 1 {
		n = 1
	}
	return n
}

// startStarsPayment creates a pending order + payment and sends a Telegram Stars (XTR) invoice.
func (b *Bot) startStarsPayment(token string, u *db.User, msgID, pid int64, customName string, st db.Settings) {
	if !st.StarsEnabled || st.StarsPriceIRR <= 0 {
		return
	}
	p, err := b.store.GetProduct(pid)
	if err != nil || p.BotID != b.botID {
		return
	}
	finalIRR, ac := b.effectivePrice(u, p)
	if finalIRR <= 0 {
		b.buyWithWallet(token, u, msgID, pid, customName)
		return
	}
	clientEmail := ""
	if customName != "" && p.Kind == "vpn_3xui" {
		clientEmail = b.fulfiller.GenerateClientEmail(b.botID, u.ID, 0, customName)
	}
	oid, err := b.store.CreateOrder(&db.Order{
		BotID:       b.botID,
		OrderCode:   randCode("ORD-"),
		UserID:      u.ID,
		ProductID:   p.ID,
		ProductName: p.Name,
		ProductKind: p.Kind,
		ServerID:    p.ServerID,
		AmountIRR:   finalIRR,
		AmountUSD:   p.PriceUSD,
		ClientEmail: clientEmail,
		Status:      "pending",
	})
	if err != nil {
		return
	}
	if ac != nil {
		_ = b.store.ConsumeCoupon(ac.CouponID, u.ID, oid)
		b.setCoupon(u.ID, nil)
	}
	stars := starsFor(finalIRR, st.StarsPriceIRR)
	ref := b.store.NewInvoiceCode()
	if ref == "" {
		ref = randCode("STR-")
	}
	if _, err := b.store.CreatePayment(&db.Payment{
		BotID:      b.botID,
		RefCode:    ref,
		UserID:     u.ID,
		OrderID:    oid,
		Method:     "stars",
		AmountIRR:  finalIRR,
		Status:     "pending",
		ExternalID: fmt.Sprintf("stars:%d", stars),
	}); err != nil {
		return
	}
	title := truncateRunes(p.Name, 32)
	if strings.TrimSpace(title) == "" {
		title = "Order"
	}
	_, ok, err := b.tgAPI(token, "sendInvoice", map[string]any{
		"chat_id":     u.ID,
		"title":       title,
		"description": truncateRunes("خرید "+p.Name+" - فاکتور "+ref, 250),
		"payload":     ref,
		"currency":    "XTR",
		"prices":      []map[string]any{{"label": truncateRunes(p.Name, 30), "amount": stars}},
	}, 20*time.Second)
	if err != nil || !ok {
		log.Printf("[bot#%d] sendInvoice stars failed: %v", b.botID, err)
		b.render(token, u.ID, msgID, "✕ ساخت فاکتور استارز ناموفق بود. لطفاً روش دیگری انتخاب کنید.", [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
		return
	}
	b.render(token, u.ID, msgID, fmt.Sprintf("⭐ فاکتور <code>%s</code> به مبلغ <b>%d استارز</b> برای شما ارسال شد. با دکمه «پرداخت» داخل فاکتور، پرداخت را انجام دهید.", esc(ref), stars), [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
}

func (b *Bot) handlePreCheckout(token string, pcq map[string]any) {
	id, _ := pcq["id"].(string)
	payload, _ := pcq["invoice_payload"].(string)
	cur, _ := pcq["currency"].(string)
	total, _ := pcq["total_amount"].(float64)
	okAns := false
	errMsg := "فاکتور نامعتبر یا منقضی است."
	if cur == "XTR" {
		if pay, err := b.store.GetPaymentByRef(payload); err == nil && pay.BotID == b.botID && pay.Method == "stars" && pay.Status == "pending" &&
			pay.ExternalID == fmt.Sprintf("stars:%d", int64(total)) {
			okAns = true
		}
	}
	req := map[string]any{"pre_checkout_query_id": id, "ok": okAns}
	if !okAns {
		req["error_message"] = errMsg
	}
	_, _, _ = b.tgAPI(token, "answerPreCheckoutQuery", req, 10*time.Second)
}

func (b *Bot) handleStarsPaid(token string, msg, sp map[string]any) {
	payload, _ := sp["invoice_payload"].(string)
	cur, _ := sp["currency"].(string)
	total, _ := sp["total_amount"].(float64)
	if cur != "XTR" {
		return
	}
	pay, err := b.store.GetPaymentByRef(payload)
	if err != nil || pay.BotID != b.botID || pay.Method != "stars" {
		return
	}
	if pay.ExternalID != fmt.Sprintf("stars:%d", int64(total)) {
		log.Printf("[bot#%d] stars amount mismatch ref=%s", b.botID, payload)
		return
	}
	chargeID, _ := sp["telegram_payment_charge_id"].(string)
	if _, err := b.fulfiller.SettlePayment(pay.ID, "Telegram Stars charge "+chargeID); err != nil {
		log.Printf("[bot#%d] stars settle failed ref=%s: %v", b.botID, payload, err)
		if pay.UserID > 0 {
			b.sendKB(token, pay.UserID, fmt.Sprintf("! <b>پرداخت استارز دریافت شد اما تحویل با خطا مواجه شد</b>\nکد فاکتور: <code>%s</code>\nدر صورت کسر وجه، با پشتیبانی در ارتباط باشید.", esc(payload)), nil)
		}
		b.LogOpsTopic("errors", fmt.Sprintf("❌ <b>خطا در تسویه پرداخت استارز</b>\n▪ کاربر: <code>%d</code> | فاکتور: <code>%s</code>\n▪ خطا: <code>%s</code>", pay.UserID, esc(payload), esc(err.Error())))
	}
}
