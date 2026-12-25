package db

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"strings"
	"time"
)

// ── Audit Log ──

func (s *Store) AddAuditLog(botID int64, actor, action, detail, ip string) {
	_, _ = s.db.Exec("INSERT INTO audit_logs(bot_id, actor, action, detail, ip, created_at) VALUES(?,?,?,?,?,?)",
		normBotID(botID), strings.TrimSpace(actor), strings.TrimSpace(action), strings.TrimSpace(detail), strings.TrimSpace(ip), time.Now().Unix())
	// Keep table compact (max ~2000 rows)
	_, _ = s.db.Exec("DELETE FROM audit_logs WHERE id NOT IN (SELECT id FROM audit_logs ORDER BY id DESC LIMIT 2000)")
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

func genGiftCode() string {
	b := make([]byte, 4)
	_, _ = io.ReadFull(rand.Reader, b)
	h := strings.ToUpper(hex.EncodeToString(b))
	return "GIFT-" + h[:4] + "-" + h[4:]
}

func (s *Store) CreateGiftCards(botID, amountIRR int64, count int, note string) ([]GiftCard, error) {
	botID = normBotID(botID)
	if amountIRR < 1000 {
		return nil, errors.New("مبلغ کارت هدیه باید حداقل ۱۰۰۰ تومان باشد")
	}
	if count <= 0 {
		count = 1
	}
	if count > 50 {
		count = 50
	}
	now := time.Now().Unix()
	out := make([]GiftCard, 0, count)
	for i := 0; i < count; i++ {
		code := genGiftCode()
		res, err := s.db.Exec("INSERT INTO gift_cards(bot_id, code, amount_irr, note, used, used_by, used_at, created_at) VALUES(?,?,?,?,0,0,0,?)",
			botID, code, amountIRR, strings.TrimSpace(note), now)
		if err != nil {
			continue
		}
		id, _ := res.LastInsertId()
		out = append(out, GiftCard{ID: id, BotID: botID, Code: code, AmountIRR: amountIRR, Note: strings.TrimSpace(note), CreatedAt: now})
	}
	return out, nil
}

func (s *Store) ListGiftCards(botID int64) ([]GiftCard, error) {
	rows, err := s.db.Query("SELECT id, bot_id, code, amount_irr, note, used, used_by, used_at, created_at FROM gift_cards WHERE bot_id=? ORDER BY used ASC, id DESC LIMIT 120",
		normBotID(botID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []GiftCard{}
	for rows.Next() {
		var g GiftCard
		var used int
		if rows.Scan(&g.ID, &g.BotID, &g.Code, &g.AmountIRR, &g.Note, &used, &g.UsedBy, &g.UsedAt, &g.CreatedAt) == nil {
			g.Used = used == 1
			out = append(out, g)
		}
	}
	return out, nil
}

func (s *Store) DeleteGiftCard(botID, id int64) error {
	_, err := s.db.Exec("DELETE FROM gift_cards WHERE id=? AND bot_id=? AND used=0", id, normBotID(botID))
	return err
}

// RedeemGiftCard atomically marks a gift card as used and credits the user's wallet.
func (s *Store) RedeemGiftCard(botID, userID int64, code string) (int64, int64, error) {
	botID = normBotID(botID)
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return 0, 0, errors.New("کد کارت هدیه را وارد کنید")
	}
	s.mu.Lock()
	var id, amt int64
	var used int
	err := s.db.QueryRow("SELECT id, amount_irr, used FROM gift_cards WHERE bot_id=? AND code=?", botID, code).Scan(&id, &amt, &used)
	if err != nil {
		s.mu.Unlock()
		return 0, 0, errors.New("کد کارت هدیه نامعتبر است")
	}
	if used == 1 {
		s.mu.Unlock()
		return 0, 0, errors.New("این کارت هدیه قبلاً استفاده شده است")
	}
	tx, err := s.db.Begin()
	if err != nil {
		s.mu.Unlock()
		return 0, 0, err
	}
	res, err := tx.Exec("UPDATE gift_cards SET used=1, used_by=?, used_at=? WHERE id=? AND used=0", userID, time.Now().Unix(), id)
	if err != nil {
		_ = tx.Rollback()
		s.mu.Unlock()
		return 0, 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_ = tx.Rollback()
		s.mu.Unlock()
		return 0, 0, errors.New("این کارت هدیه قبلاً استفاده شده است")
	}
	var bal int64
	if err := tx.QueryRow("SELECT balance_irr FROM users WHERE bot_id=? AND id=?", botID, userID).Scan(&bal); err != nil {
		_ = tx.Rollback()
		s.mu.Unlock()
		return 0, 0, err
	}
	if amt > 0 && bal > math.MaxInt64-amt {
		_ = tx.Rollback()
		s.mu.Unlock()
		return 0, 0, errors.New("balance overflow")
	}
	nextBal := bal + amt
	if nextBal < 0 {
		nextBal = 0
	}
	if _, err := tx.Exec("UPDATE users SET balance_irr=? WHERE bot_id=? AND id=?", nextBal, botID, userID); err != nil {
		_ = tx.Rollback()
		s.mu.Unlock()
		return 0, 0, err
	}
	if err := tx.Commit(); err != nil {
		s.mu.Unlock()
		return 0, 0, err
	}
	s.mu.Unlock()
	return amt, nextBal, nil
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
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())

	for i := numDays - 1; i >= 0; i-- {
		dStart := todayStart.AddDate(0, 0, -i)
		dEnd := dStart.AddDate(0, 0, 1)
		ts0, ts1 := dStart.Unix(), dEnd.Unix()
		var rev int64
		var ords, usrs int
		_ = s.db.QueryRow("SELECT COALESCE(SUM(amount_irr),0) FROM payments WHERE bot_id=? AND status='paid' AND created_at>=? AND created_at<?", botID, ts0, ts1).Scan(&rev)
		_ = s.db.QueryRow("SELECT COUNT(*) FROM orders WHERE bot_id=? AND created_at>=? AND created_at<?", botID, ts0, ts1).Scan(&ords)
		_ = s.db.QueryRow("SELECT COUNT(*) FROM users WHERE bot_id=? AND created_at>=? AND created_at<?", botID, ts0, ts1).Scan(&usrs)
		out.Days = append(out.Days, DailyStat{
			Day:        dStart.Format("01/02"),
			RevenueIRR: rev,
			Orders:     ords,
			NewUsers:   usrs,
		})
		out.TotalRev7d += rev
		out.TotalOrders7d += ords
		out.NewUsers7d += usrs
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
