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
	if err != nil || p.BotID != b.botID || !b.isProductAllowedForUser(u, p, st) {
		b.render(token, u.ID, msgID, b.bt(st, u, "product_unavailable"), [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
		return
	}
	if p.Kind == "digital_stock" && p.StockAvail <= 0 {
		b.render(token, u.ID, msgID, b.bt(st, u, "product_out_of_stock"), [][]map[string]string{{btn("‹ فروشگاه", "mb:shop")}})
		return
	}
	finalIRR, ac := b.effectivePrice(u, p)
	_, effUSD, _ := b.userProductPrice(u, p, st)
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
		AmountUSD:   effUSD,
		ClientEmail: clientEmail,
		Status:      "pending",
	})
	if err != nil {
		return
	}
	if ac != nil {
		if cerr := b.store.ConsumeCoupon(ac.CouponID, u.ID, oid); cerr != nil {
			_ = b.store.UpdateOrderStatus(oid, "failed")
			b.setCoupon(u.ID, nil)
			b.render(token, u.ID, msgID, "✕ کد تخفیف دیگر معتبر یا قابل استفاده نیست. لطفاً دوباره قیمت محصول را بررسی کنید.", [][]map[string]string{{btn("‹ بازگشت به محصول", fmt.Sprintf("mb:prod:%d", p.ID))}})
			return
		}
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
		if ac != nil {
			b.store.RefundCoupon(ac.CouponID, u.ID, oid)
		}
		_ = b.store.UpdateOrderStatus(oid, "failed")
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
		if ac != nil {
			b.store.RefundCoupon(ac.CouponID, u.ID, oid)
		}
		_ = b.store.UpdateOrderStatus(oid, "failed")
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
	var fromID int64
	if fm, ok := pcq["from"].(map[string]any); ok {
		if f, ok := fm["id"].(float64); ok {
			fromID = int64(f)
		}
	}
	st := b.settings()
	okAns := false
	errMsg := "فاکتور نامعتبر یا منقضی است."
	if !st.StarsEnabled || st.MaintenanceMode {
		errMsg = "پرداخت استارز در حال حاضر غیرفعال است."
	} else if cur == "XTR" && fromID > 0 {
		if pay, err := b.store.GetPaymentByRef(payload); err == nil && pay.BotID == b.botID && pay.Method == "stars" && pay.Status == "pending" &&
			pay.UserID == fromID && pay.ExternalID == fmt.Sprintf("stars:%d", int64(total)) {
			if u, uerr := b.store.GetUser(b.botID, fromID); uerr == nil && u != nil && u.Blocked {
				errMsg = "حساب کاربری شما مسدود است."
			} else {
				okAns = true
			}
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
	chargeID, _ := sp["telegram_payment_charge_id"].(string)
	if cur != "XTR" {
		return
	}
	var fromID int64
	if fm, ok := msg["from"].(map[string]any); ok {
		if f, ok := fm["id"].(float64); ok {
			fromID = int64(f)
		}
	}
	pay, err := b.store.GetPaymentByRef(payload)
	if err != nil || pay.BotID != b.botID || pay.Method != "stars" {
		log.Printf("[bot#%d] stars paid for unknown payment ref=%s charge=%s", b.botID, payload, chargeID)
		b.LogOpsTopic("errors", fmt.Sprintf("⚠️ <b>پرداخت استارز بدون فاکتور معتبر</b>\n▪ فاکتور: <code>%s</code> | Charge: <code>%s</code>", esc(payload), esc(chargeID)))
		return
	}
	if fromID > 0 && pay.UserID > 0 && fromID != pay.UserID {
		log.Printf("[bot#%d] stars payer mismatch ref=%s expected=%d got=%d charge=%s", b.botID, payload, pay.UserID, fromID, chargeID)
		b.LogOpsTopic("errors", fmt.Sprintf("⚠️ <b>عدم تطابق پرداخت‌کننده استارز</b>\n▪ فاکتور: <code>%s</code> | کاربر: <code>%d</code> != <code>%d</code> | Charge: <code>%s</code>", esc(payload), pay.UserID, fromID, esc(chargeID)))
		return
	}
	if pay.ExternalID != fmt.Sprintf("stars:%d", int64(total)) {
		log.Printf("[bot#%d] stars amount mismatch ref=%s charge=%s", b.botID, payload, chargeID)
		b.LogOpsTopic("errors", fmt.Sprintf("⚠️ <b>عدم تطابق مبلغ استارز</b>\n▪ فاکتور: <code>%s</code> | Charge: <code>%s</code>", esc(payload), esc(chargeID)))
		return
	}
	if pay.Status != "pending" && pay.Status != "waiting" {
		if pay.Status != "paid" {
			log.Printf("[bot#%d] stars paid on non-pending payment ref=%s status=%s charge=%s", b.botID, payload, pay.Status, chargeID)
			b.LogOpsTopic("errors", fmt.Sprintf("⚠️ <b>پرداخت استارز روی فاکتور غیرفعال (%s)</b>\n▪ کاربر: <code>%d</code> | فاکتور: <code>%s</code> | Charge: <code>%s</code>", esc(pay.Status), pay.UserID, esc(payload), esc(chargeID)))
		}
		return
	}
	if _, err := b.fulfiller.SettlePayment(pay.ID, "Telegram Stars charge "+chargeID); err != nil {
		log.Printf("[bot#%d] stars settle failed ref=%s charge=%s: %v", b.botID, payload, chargeID, err)
		if pay.UserID > 0 {
			b.sendKB(token, pay.UserID, fmt.Sprintf("! <b>پرداخت استارز دریافت شد اما تحویل با خطا مواجه شد</b>\nکد فاکتور: <code>%s</code>\nدر صورت کسر وجه، با پشتیبانی در ارتباط باشید.", esc(payload)), nil)
		}
		b.LogOpsTopic("errors", fmt.Sprintf("❌ <b>خطا در تسویه پرداخت استارز</b>\n▪ کاربر: <code>%d</code> | فاکتور: <code>%s</code>\n▪ Charge: <code>%s</code>\n▪ خطا: <code>%s</code>", pay.UserID, esc(payload), esc(chargeID), esc(err.Error())))
	}
}
