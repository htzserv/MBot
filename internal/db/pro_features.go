package db

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
)

// ── Audit Log ──

func (s *Store) AddAuditLog(botID int64, actor, action, detail, ip string) {
	bid := normBotID(botID)
	res, err := s.db.Exec("INSERT INTO audit_logs(bot_id, actor, action, detail, ip, created_at) VALUES(?,?,?,?,?,?)",
		bid, strings.TrimSpace(actor), strings.TrimSpace(action), strings.TrimSpace(detail), strings.TrimSpace(ip), time.Now().Unix())
	if err == nil {
		if id, _ := res.LastInsertId(); id%25 == 0 {
			// Prune strictly per bot_id so a noisy sub-bot cannot evict Master Bot's audit trail
			_, _ = s.db.Exec("DELETE FROM audit_logs WHERE bot_id=? AND id NOT IN (SELECT id FROM audit_logs WHERE bot_id=? ORDER BY id DESC LIMIT 2000)", bid, bid)
		}
	}
}

func (s *Store) ListAuditLogs(botID int64, limit int) ([]AuditLog, error) {
	if limit <= 0 || limit > 200 {
		limit = 80
	}
	rows, err := s.db.Query("SELECT id, bot_id, actor, action, detail, ip, created_at FROM audit_logs WHERE bot_id=? ORDER BY id DESC LIMIT ?",
		normBotID(botID), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AuditLog{}
	for rows.Next() {
		var a AuditLog
		if rows.Scan(&a.ID, &a.BotID, &a.Actor, &a.Action, &a.Detail, &a.IP, &a.CreatedAt) == nil {
			out = append(out, a)
		}
	}
	return out, nil
}

// ── Gift Cards / Wallet Vouchers ──

func genGiftCode() (string, error) {
	b := make([]byte, 8)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	h := strings.ToUpper(hex.EncodeToString(b))
	return "GIFT-" + h[:4] + "-" + h[4:8] + "-" + h[8:12] + "-" + h[12:], nil
}

type GiftCardCreateInput struct {
	AmountIRR        int64
	Count            int
	Note             string
	CardTitle        string
	TargetUserID     int64
	TargetCategoryID int64
	TargetProductID  int64
}

func (s *Store) CreateGiftCards(botID, amountIRR int64, count int, note string) ([]GiftCard, error) {
	return s.CreateGiftCardsEx(botID, GiftCardCreateInput{
		AmountIRR: amountIRR,
		Count:     count,
		Note:      note,
	})
}

func (s *Store) CreateGiftCardsEx(botID int64, in GiftCardCreateInput) ([]GiftCard, error) {
	botID = normBotID(botID)
	if in.AmountIRR < 1000 {
		return nil, errors.New("مبلغ کارت هدیه باید حداقل ۱۰۰۰ تومان باشد")
	}
	count := in.Count
	if count <= 0 {
		count = 1
	}
	if count > 50 {
		count = 50
	}
	note := strings.TrimSpace(in.Note)
	title := strings.TrimSpace(in.CardTitle)
	targetUID := in.TargetUserID
	if targetUID < 0 {
		targetUID = 0
	}
	targetCatID := in.TargetCategoryID
	if targetCatID < 0 {
		targetCatID = 0
	}
	targetProdID := in.TargetProductID
	if targetProdID < 0 {
		targetProdID = 0
	}
	// If a specific product is selected, ensure its category is recorded too if missing
	if targetProdID > 0 && targetCatID == 0 {
		if p, err := s.GetProduct(targetProdID); err == nil && p != nil && p.BotID == botID {
			targetCatID = p.CategoryID
		}
	}
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	out := make([]GiftCard, 0, count)
	for i := 0; i < count; i++ {
		code, gerr := genGiftCode()
		if gerr != nil {
			_ = tx.Rollback()
			return nil, gerr
		}
		res, err := tx.Exec(`INSERT INTO gift_cards(bot_id, code, amount_irr, note, card_title, target_user_id, target_category_id, target_product_id, used, used_by, used_at, created_at)
			VALUES(?,?,?,?,?,?,?,?,0,0,0,?)`,
			botID, code, in.AmountIRR, note, title, targetUID, targetCatID, targetProdID, now)
		if err != nil {
			_ = tx.Rollback()
			return nil, err
		}
		id, _ := res.LastInsertId()
		out = append(out, GiftCard{
			ID:               id,
			BotID:            botID,
			Code:             code,
			AmountIRR:        in.AmountIRR,
			Note:             note,
			CardTitle:        title,
			TargetUserID:     targetUID,
			TargetCategoryID: targetCatID,
			TargetProductID:  targetProdID,
			CreatedAt:        now,
		})
	}
	if err := tx.Commit(); err != nil {
		return nil, err
	}
	return out, nil
}

func (s *Store) ListGiftCards(botID int64) ([]GiftCard, error) {
	rows, err := s.db.Query(`SELECT id, bot_id, code, amount_irr, note, card_title, target_user_id, target_category_id, target_product_id, used, used_by, used_at, created_at
		FROM gift_cards WHERE bot_id=? ORDER BY used ASC, id DESC LIMIT 150`,
		normBotID(botID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GiftCard{}
	for rows.Next() {
		var g GiftCard
		var used int
		if rows.Scan(&g.ID, &g.BotID, &g.Code, &g.AmountIRR, &g.Note, &g.CardTitle, &g.TargetUserID, &g.TargetCategoryID, &g.TargetProductID, &used, &g.UsedBy, &g.UsedAt, &g.CreatedAt) == nil {
			g.Used = used == 1
			out = append(out, g)
		}
	}
	return out, nil
}

func (s *Store) GetGiftCard(botID, id int64) (*GiftCard, error) {
	var g GiftCard
	var used int
	err := s.db.QueryRow(`SELECT id, bot_id, code, amount_irr, note, card_title, target_user_id, target_category_id, target_product_id, used, used_by, used_at, created_at
		FROM gift_cards WHERE bot_id=? AND id=?`, normBotID(botID), id).
		Scan(&g.ID, &g.BotID, &g.Code, &g.AmountIRR, &g.Note, &g.CardTitle, &g.TargetUserID, &g.TargetCategoryID, &g.TargetProductID, &used, &g.UsedBy, &g.UsedAt, &g.CreatedAt)
	if err != nil {
		return nil, err
	}
	g.Used = used == 1
	return &g, nil
}

func (s *Store) PreviewGiftCard(botID, userID int64, code string) (*GiftCard, error) {
	botID = normBotID(botID)
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return nil, errors.New("کد کارت هدیه را وارد کنید")
	}
	var g GiftCard
	var used int
	err := s.db.QueryRow(`SELECT id, bot_id, code, amount_irr, note, card_title, target_user_id, target_category_id, target_product_id, used, used_by, used_at, created_at
		FROM gift_cards WHERE bot_id=? AND code=?`, botID, code).
		Scan(&g.ID, &g.BotID, &g.Code, &g.AmountIRR, &g.Note, &g.CardTitle, &g.TargetUserID, &g.TargetCategoryID, &g.TargetProductID, &used, &g.UsedBy, &g.UsedAt, &g.CreatedAt)
	if err != nil {
		return nil, errors.New("کد کارت هدیه نامعتبر است")
	}
	g.Used = used == 1
	if g.Used {
		return nil, errors.New("این کارت هدیه قبلاً استفاده شده است")
	}
	if g.TargetUserID > 0 && g.TargetUserID != userID {
		return nil, errors.New("این کارت هدیه اختصاصی برای کاربر دیگری صادر شده است")
	}
	if g.AmountIRR <= 0 {
		return nil, errors.New("مبلغ کارت هدیه نامعتبر است")
	}
	return &g, nil
}

func (s *Store) DeleteGiftCard(botID, id int64) error {
	_, err := s.db.Exec("DELETE FROM gift_cards WHERE id=? AND bot_id=? AND used=0", id, normBotID(botID))
	return err
}

func (s *Store) RefundGiftCard(botID, giftID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec("UPDATE gift_cards SET used=0, used_by=0, used_at=0 WHERE id=? AND bot_id=?", giftID, normBotID(botID))
}

// RedeemGiftCard atomically marks a wallet gift card as used and credits the user's wallet.
func (s *Store) RedeemGiftCard(botID, userID int64, code string) (int64, int64, error) {
	botID = normBotID(botID)
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return 0, 0, errors.New("کد کارت هدیه را وارد کنید")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var id, amt, targetUID, targetCat, targetProd int64
	var used int
	err := s.db.QueryRow("SELECT id, amount_irr, target_user_id, target_category_id, target_product_id, used FROM gift_cards WHERE bot_id=? AND code=?", botID, code).
		Scan(&id, &amt, &targetUID, &targetCat, &targetProd, &used)
	if err != nil {
		return 0, 0, errors.New("کد کارت هدیه نامعتبر است")
	}
	if used == 1 {
		return 0, 0, errors.New("این کارت هدیه قبلاً استفاده شده است")
	}
	if targetUID > 0 && targetUID != userID {
		return 0, 0, errors.New("این کارت هدیه اختصاصی برای کاربر دیگری صادر شده است")
	}
	if targetProd > 0 || targetCat > 0 {
		return 0, 0, errors.New("این کارت هدیه فقط برای خرید محصول مشخص‌شده قابل استفاده است")
	}
	if amt <= 0 {
		return 0, 0, errors.New("مبلغ کارت هدیه نامعتبر است")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	res, err := tx.Exec("UPDATE gift_cards SET used=1, used_by=?, used_at=? WHERE id=? AND used=0", userID, time.Now().Unix(), id)
	if err != nil {
		return 0, 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, 0, errors.New("این کارت هدیه قبلاً استفاده شده است")
	}
	var bal int64
	if err := tx.QueryRow("SELECT balance_irr FROM users WHERE bot_id=? AND id=?", botID, userID).Scan(&bal); err != nil {
		return 0, 0, err
	}
	if bal > math.MaxInt64-amt {
		return 0, 0, errors.New("balance overflow")
	}
	nextBal := bal + amt
	if _, err := tx.Exec("UPDATE users SET balance_irr=? WHERE bot_id=? AND id=?", nextBal, botID, userID); err != nil {
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	committed = true
	return amt, nextBal, nil
}

// RedeemGiftCardForPurchase atomically consumes a product/category-restricted gift card and deducts any remaining amount from wallet.
func (s *Store) RedeemGiftCardForPurchase(botID, userID, giftID, productID, categoryID, productPrice int64) (giftAmt int64, walletPaid int64, err error) {
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	var amt, targetUID, targetCat, targetProd int64
	var used int
	err = s.db.QueryRow("SELECT amount_irr, target_user_id, target_category_id, target_product_id, used FROM gift_cards WHERE bot_id=? AND id=?", botID, giftID).
		Scan(&amt, &targetUID, &targetCat, &targetProd, &used)
	if err != nil {
		return 0, 0, errors.New("کارت هدیه یافت نشد")
	}
	if used == 1 {
		return 0, 0, errors.New("این کارت هدیه قبلاً استفاده شده است")
	}
	if targetUID > 0 && targetUID != userID {
		return 0, 0, errors.New("این کارت هدیه اختصاصی برای کاربر دیگری صادر شده است")
	}
	if targetProd > 0 && targetProd != productID {
		return 0, 0, errors.New("این کارت هدیه فقط برای محصول مشخص‌شده معتبر است")
	}
	if targetProd == 0 && targetCat > 0 && targetCat != categoryID {
		return 0, 0, errors.New("این کارت هدیه فقط برای محصولات دسته‌بندی مشخص‌شده معتبر است")
	}
	needWallet := productPrice - amt
	if needWallet < 0 {
		needWallet = 0
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	if needWallet > 0 {
		var bal int64
		if err := tx.QueryRow("SELECT balance_irr FROM users WHERE bot_id=? AND id=?", botID, userID).Scan(&bal); err != nil {
			return 0, 0, err
		}
		if bal < needWallet {
			return 0, 0, fmt.Errorf("موجودی کیف پول کافی نیست (مبلغ باقی‌مانده پس از اعمال کارت هدیه: %d تومان)", needWallet)
		}
		if _, err := tx.Exec("UPDATE users SET balance_irr=balance_irr-? WHERE bot_id=? AND id=? AND balance_irr>=?", needWallet, botID, userID, needWallet); err != nil {
			return 0, 0, err
		}
	}
	res, err := tx.Exec("UPDATE gift_cards SET used=1, used_by=?, used_at=? WHERE id=? AND used=0", userID, time.Now().Unix(), giftID)
	if err != nil {
		return 0, 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, 0, errors.New("این کارت هدیه قبلاً استفاده شده است")
	}
	if err := tx.Commit(); err != nil {
		return 0, 0, err
	}
	committed = true
	return amt, needWallet, nil
}

// ── Analytics (Last 7 Days Revenue, Orders, New Users, Payment Methods & Top Products) ──

func (s *Store) GetAnalytics(botID int64, numDays int) AnalyticsSummary {
	botID = normBotID(botID)
	if numDays <= 0 || numDays > 30 {
		numDays = 7
	}
	out := AnalyticsSummary{
		Days:         make([]DailyStat, 0, numDays),
		MethodTotals: map[string]int64{},
		TopProducts:  []map[string]any{},
	}
	now := time.Now()
	loc := now.Location()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	rangeStart := todayStart.AddDate(0, 0, -(numDays - 1))
	rangeEnd := todayStart.AddDate(0, 0, 1)

	dayIdx := map[string]*DailyStat{}
	dayOrder := make([]string, 0, numDays)
	for i := numDays - 1; i >= 0; i-- {
		d := todayStart.AddDate(0, 0, -i)
		k := d.Format("2006-01-02")
		dayOrder = append(dayOrder, k)
		dayIdx[k] = &DailyStat{Day: d.Format("01/02")}
	}
	if rows, err := s.db.Query("SELECT amount_irr, created_at FROM payments WHERE bot_id=? AND status='paid' AND created_at>=? AND created_at<?", botID, rangeStart.Unix(), rangeEnd.Unix()); err == nil {
		for rows.Next() {
			var amt, ts int64
			if rows.Scan(&amt, &ts) == nil {
				if ds := dayIdx[time.Unix(ts, 0).In(loc).Format("2006-01-02")]; ds != nil {
					ds.RevenueIRR += amt
				}
			}
		}
		rows.Close()
	}
	if rows, err := s.db.Query("SELECT created_at FROM orders WHERE bot_id=? AND created_at>=? AND created_at<?", botID, rangeStart.Unix(), rangeEnd.Unix()); err == nil {
		for rows.Next() {
			var ts int64
			if rows.Scan(&ts) == nil {
				if ds := dayIdx[time.Unix(ts, 0).In(loc).Format("2006-01-02")]; ds != nil {
					ds.Orders++
				}
			}
		}
		rows.Close()
	}
	if rows, err := s.db.Query("SELECT created_at FROM users WHERE bot_id=? AND created_at>=? AND created_at<?", botID, rangeStart.Unix(), rangeEnd.Unix()); err == nil {
		for rows.Next() {
			var ts int64
			if rows.Scan(&ts) == nil {
				if ds := dayIdx[time.Unix(ts, 0).In(loc).Format("2006-01-02")]; ds != nil {
					ds.NewUsers++
				}
			}
		}
		rows.Close()
	}
	for _, k := range dayOrder {
		ds := *dayIdx[k]
		out.Days = append(out.Days, ds)
		out.TotalRev7d += ds.RevenueIRR
		out.TotalOrders7d += ds.Orders
		out.NewUsers7d += ds.NewUsers
	}

	if rows, err := s.db.Query("SELECT method, COALESCE(SUM(amount_irr),0) FROM payments WHERE bot_id=? AND status='paid' GROUP BY method", botID); err == nil {
		defer rows.Close()
		for rows.Next() {
			var m string
			var sum int64
			if rows.Scan(&m, &sum) == nil {
				out.MethodTotals[m] = sum
			}
		}
	}

	if rows, err := s.db.Query("SELECT product_name, COUNT(*) AS cnt, COALESCE(SUM(amount_irr),0) AS rev FROM orders WHERE bot_id=? AND status IN ('active','delivered') GROUP BY product_name ORDER BY cnt DESC LIMIT 5", botID); err == nil {
		defer rows.Close()
		for rows.Next() {
			var name string
			var cnt int
			var rev int64
			if rows.Scan(&name, &cnt, &rev) == nil {
				out.TopProducts = append(out.TopProducts, map[string]any{"name": name, "count": cnt, "revenue_irr": rev})
			}
		}
	}
	return out
}

// PickLeastLoadedServer returns the enabled online 3X-UI server for botID with the fewest active orders.
func (s *Store) PickLeastLoadedServer(botID int64) (*Server3XUI, error) {
	botID = normBotID(botID)
	var id int64
	err := s.db.QueryRow(`SELECT sv.id FROM servers_3xui sv
		WHERE sv.bot_id = ? AND sv.enabled = 1
		ORDER BY (CASE WHEN sv.status = 'online' THEN 0 ELSE 1 END) ASC,
		(SELECT COUNT(*) FROM orders o WHERE o.server_id = sv.id AND o.status = 'active') ASC,
		sv.id ASC LIMIT 1`, botID).Scan(&id)
	if err != nil {
		return nil, errors.New("هیچ سرور 3X-UI فعالی یافت نشد")
	}
	return s.GetServer(id, true)
}
