package db

import (
	"errors"
	"strings"
	"time"
)

// ── Coupons (Scoped by bot_id) ──

func (s *Store) ListCoupons(botID int64) ([]Coupon, error) {
	rows, err := s.db.Query("SELECT id, bot_id, code, kind, value, max_uses, used_count, expires_at, enabled, created_at FROM coupons WHERE bot_id=? ORDER BY id DESC", normBotID(botID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Coupon{}
	for rows.Next() {
		var c Coupon
		var en int
		if rows.Scan(&c.ID, &c.BotID, &c.Code, &c.Kind, &c.Value, &c.MaxUses, &c.UsedCount, &c.ExpiresAt, &en, &c.CreatedAt) == nil {
			c.Enabled = en == 1
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *Store) CreateCoupon(c *Coupon) (int64, error) {
	c.BotID = normBotID(c.BotID)
	c.Code = strings.ToUpper(strings.TrimSpace(c.Code))
	if c.Code == "" || c.Value <= 0 {
		return 0, errors.New("coupon code and positive value are required")
	}
	if c.Kind != "fixed" {
		c.Kind = "percent"
		if c.Value > 100 {
			c.Value = 100
		}
	}
	res, err := s.db.Exec("INSERT INTO coupons(bot_id, code, kind, value, max_uses, used_count, expires_at, enabled, created_at) VALUES(?,?,?,?,?,0,?,?,?)",
		c.BotID, c.Code, c.Kind, c.Value, c.MaxUses, c.ExpiresAt, b2i(c.Enabled), time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) ToggleCoupon(botID, id int64) (bool, error) {
	var en int
	if err := s.db.QueryRow("SELECT enabled FROM coupons WHERE id=? AND bot_id=?", id, normBotID(botID)).Scan(&en); err != nil {
		return false, err
	}
	next := 1
	if en == 1 {
		next = 0
	}
	_, err := s.db.Exec("UPDATE coupons SET enabled=? WHERE id=? AND bot_id=?", next, id, normBotID(botID))
	return next == 1, err
}

func (s *Store) DeleteCoupon(botID, id int64) error {
	bid := normBotID(botID)
	_, _ = s.db.Exec("DELETE FROM coupon_uses WHERE coupon_id IN (SELECT id FROM coupons WHERE id=? AND bot_id=?)", id, bid)
	_, err := s.db.Exec("DELETE FROM coupons WHERE id=? AND bot_id=?", id, bid)
	return err
}

func (s *Store) ValidateCoupon(botID int64, code string, userID, origPriceIRR int64) (*Coupon, int64, error) {
	botID = normBotID(botID)
	code = strings.ToUpper(strings.TrimSpace(code))
	var c Coupon
	var en int
	err := s.db.QueryRow("SELECT id, bot_id, code, kind, value, max_uses, used_count, expires_at, enabled, created_at FROM coupons WHERE bot_id=? AND code=?", botID, code).
		Scan(&c.ID, &c.BotID, &c.Code, &c.Kind, &c.Value, &c.MaxUses, &c.UsedCount, &c.ExpiresAt, &en, &c.CreatedAt)
	if err != nil {
		return nil, origPriceIRR, errors.New("کد تخفیف یافت نشد")
	}
	c.Enabled = en == 1
	if !c.Enabled {
		return nil, origPriceIRR, errors.New("این کد تخفیف غیرفعال شده است")
	}
	if c.ExpiresAt > 0 && time.Now().Unix() > c.ExpiresAt {
		return nil, origPriceIRR, errors.New("مهلت استفاده از این کد تخفیف تمام شده است")
	}
	if c.MaxUses > 0 && c.UsedCount >= c.MaxUses {
		return nil, origPriceIRR, errors.New("ظرفیت استفاده از این کد تخفیف تکمیل شده است")
	}
	var usedByUser int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM coupon_uses WHERE coupon_id=? AND user_id=?", c.ID, userID).Scan(&usedByUser)
	if usedByUser > 0 {
		return nil, origPriceIRR, errors.New("شما قبلاً از این کد تخفیف استفاده کرده‌اید")
	}
	finalPrice := origPriceIRR
	if c.Value <= 0 {
		return nil, origPriceIRR, errors.New("مقدار کد تخفیف نامعتبر است")
	}
	if c.Kind == "percent" {
		pct := c.Value
		if pct > 100 {
			pct = 100
		}
		disc := (origPriceIRR / 100) * pct + ((origPriceIRR % 100) * pct) / 100
		finalPrice = origPriceIRR - disc
	} else {
		finalPrice = origPriceIRR - c.Value
	}
	if finalPrice < 0 {
		finalPrice = 0
	}
	return &c, finalPrice, nil
}

func (s *Store) ConsumeCoupon(couponID, userID, orderID int64) error {
	if couponID <= 0 {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	var usedByUser int
	if err := tx.QueryRow("SELECT COUNT(*) FROM coupon_uses WHERE coupon_id=? AND user_id=?", couponID, userID).Scan(&usedByUser); err != nil {
		_ = tx.Rollback()
		return err
	}
	if usedByUser > 0 {
		_ = tx.Rollback()
		return errors.New("شما قبلاً از این کد تخفیف استفاده کرده‌اید")
	}
	res, err := tx.Exec("UPDATE coupons SET used_count = used_count + 1 WHERE id=? AND enabled=1 AND (max_uses <= 0 OR used_count < max_uses) AND (expires_at = 0 OR expires_at >= ?)", couponID, now)
	if err != nil {
		_ = tx.Rollback()
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		_ = tx.Rollback()
		return errors.New("coupon expired or usage limit reached")
	}
	if _, err := tx.Exec("INSERT INTO coupon_uses(coupon_id, user_id, order_id, created_at) VALUES(?,?,?,?)",
		couponID, userID, orderID, now); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Store) RefundCoupon(couponID, userID, orderID int64) {
	if couponID <= 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return
	}
	res, err := tx.Exec("DELETE FROM coupon_uses WHERE coupon_id=? AND user_id=? AND order_id=?", couponID, userID, orderID)
	if err != nil {
		_ = tx.Rollback()
		return
	}
	if n, _ := res.RowsAffected(); n > 0 {
		if _, err := tx.Exec("UPDATE coupons SET used_count = CASE WHEN used_count >= ? THEN used_count - ? ELSE 0 END WHERE id=?", n, n, couponID); err != nil {
			_ = tx.Rollback()
			return
		}
	}
	_ = tx.Commit()
}

// ── Support Tickets (Scoped by bot_id) ──

func (s *Store) CreateTicket(botID, userID int64, subject, message string) (int64, error) {
	now := time.Now().Unix()
	res, err := s.db.Exec("INSERT INTO tickets(bot_id, user_id, subject, message, admin_reply, status, created_at, updated_at) VALUES(?,?,?,?,'','open',?,?)",
		normBotID(botID), userID, strings.TrimSpace(subject), strings.TrimSpace(message), now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) ListTickets(botID int64, status string, limit int) ([]Ticket, error) {
	botID = normBotID(botID)
	if limit <= 0 || limit > 200 {
		limit = 60
	}
	q := `SELECT t.id, t.bot_id, t.user_id, COALESCE(u.username,''), COALESCE(u.full_name,''), t.subject, t.message, t.admin_reply, t.status, COALESCE(t.group_chat_id,0), COALESCE(t.group_msg_id,0), t.created_at, t.updated_at
		FROM tickets t LEFT JOIN users u ON u.bot_id = t.bot_id AND u.id = t.user_id WHERE t.bot_id = ?`
	args := []any{botID}
	if status != "" {
		q += " AND t.status = ?"
		args = append(args, status)
	}
	q += " ORDER BY t.id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Ticket{}
	for rows.Next() {
		var t Ticket
		if rows.Scan(&t.ID, &t.BotID, &t.UserID, &t.Username, &t.FullName, &t.Subject, &t.Message, &t.AdminReply, &t.Status, &t.GroupChatID, &t.GroupMsgID, &t.CreatedAt, &t.UpdatedAt) == nil {
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *Store) GetTicket(id int64) (*Ticket, error) {
	var t Ticket
	err := s.db.QueryRow(`SELECT t.id, t.bot_id, t.user_id, COALESCE(u.username,''), COALESCE(u.full_name,''), t.subject, t.message, t.admin_reply, t.status, COALESCE(t.group_chat_id,0), COALESCE(t.group_msg_id,0), t.created_at, t.updated_at
		FROM tickets t LEFT JOIN users u ON u.bot_id = t.bot_id AND u.id = t.user_id WHERE t.id=?`, id).
		Scan(&t.ID, &t.BotID, &t.UserID, &t.Username, &t.FullName, &t.Subject, &t.Message, &t.AdminReply, &t.Status, &t.GroupChatID, &t.GroupMsgID, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &t, nil
}

func (s *Store) ReplyTicket(id int64, reply, status string) error {
	if status == "" {
		status = "answered"
	}
	_, err := s.db.Exec("UPDATE tickets SET admin_reply=?, status=?, updated_at=? WHERE id=?",
		strings.TrimSpace(reply), status, time.Now().Unix(), id)
	return err
}

// ── Expiry Reminder & Renewal Helpers ──

func (s *Store) ListOrdersExpiringSoon(withinSec int64) ([]Order, error) {
	now := time.Now().Unix()
	until := now + withinSec
	rows, err := s.db.Query(`SELECT id, bot_id, order_code, user_id, product_id, product_name, product_kind, server_id, amount_irr, status, client_email, client_uuid, sub_id, sub_url, expires_at, COALESCE(expiry_notified_day,0), COALESCE(traffic_notified,0)
		FROM orders WHERE status='active' AND product_kind IN ('vpn_3xui','mlicense') AND COALESCE(expiry_notified,0)=0 AND expires_at > ? AND expires_at <= ? ORDER BY expires_at ASC LIMIT 1000`, now, until)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Order{}
	for rows.Next() {
		var o Order
		if rows.Scan(&o.ID, &o.BotID, &o.OrderCode, &o.UserID, &o.ProductID, &o.ProductName, &o.ProductKind, &o.ServerID, &o.AmountIRR, &o.Status, &o.ClientEmail, &o.ClientUUID, &o.SubID, &o.SubURL, &o.ExpiresAt, &o.ExpiryNotifiedDay, &o.TrafficNotified) == nil {
			out = append(out, o)
		}
	}
	return out, nil
}

func (s *Store) ListActiveVPNOrdersByServer(serverID int64) ([]Order, error) {
	rows, err := s.db.Query(`SELECT id, bot_id, order_code, user_id, product_id, product_name, product_kind, server_id, amount_irr, status, client_email, client_uuid, sub_id, sub_url, expires_at, COALESCE(expiry_notified_day,0), COALESCE(traffic_notified,0)
		FROM orders WHERE status='active' AND product_kind='vpn_3xui' AND server_id=? AND user_id > 0 AND (expires_at = 0 OR expires_at > ?) LIMIT 2000`, serverID, time.Now().Unix())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Order{}
	for rows.Next() {
		var o Order
		if rows.Scan(&o.ID, &o.BotID, &o.OrderCode, &o.UserID, &o.ProductID, &o.ProductName, &o.ProductKind, &o.ServerID, &o.AmountIRR, &o.Status, &o.ClientEmail, &o.ClientUUID, &o.SubID, &o.SubURL, &o.ExpiresAt, &o.ExpiryNotifiedDay, &o.TrafficNotified) == nil {
			out = append(out, o)
		}
	}
	return out, nil
}

func (s *Store) MarkOrderExpiryNotified(id int64) error {
	_, err := s.db.Exec("UPDATE orders SET expiry_notified=1 WHERE id=?", id)
	return err
}

func (s *Store) MarkOrderExpiryDayNotified(id int64, day int) error {
	done := 0
	if day <= 1 {
		done = 1
	}
	_, err := s.db.Exec("UPDATE orders SET expiry_notified_day=?, expiry_notified=? WHERE id=?", day, done, id)
	return err
}

func (s *Store) SetOrderTrafficNotified(id int64, level int) error {
	_, err := s.db.Exec("UPDATE orders SET traffic_notified=? WHERE id=?", level, id)
	return err
}

func (s *Store) UpdateOrderExpiry(id int64, newExpiresAt int64) error {
	_, err := s.db.Exec("UPDATE orders SET expires_at=?, expiry_notified=0, expiry_notified_day=0, traffic_notified=0, status='active' WHERE id=?", newExpiresAt, id)
	return err
}
