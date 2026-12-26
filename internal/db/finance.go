package db

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// RecordSMSDedup inserts a webhook deduplication key atomically.
// Returns true if this is a brand-new event, false if it was already processed.
func (s *Store) RecordSMSDedup(dedupKey string, botID, paymentID int64) bool {
	dedupKey = strings.TrimSpace(dedupKey)
	if dedupKey == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	if now%17 == 0 {
		_, _ = s.db.Exec("DELETE FROM sms_webhook_dedup WHERE created_at < ?", now-30*86400)
	}
	res, err := s.db.Exec("INSERT OR IGNORE INTO sms_webhook_dedup(dedup_key, bot_id, payment_id, created_at) VALUES(?,?,?,?)",
		dedupKey, normBotID(botID), paymentID, now)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// SnapshotToFile creates a consistent, WAL-safe SQLite snapshot via parameterized VACUUM INTO.
func (s *Store) SnapshotToFile(dst string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = os.Remove(dst)
	_, err := s.db.Exec("VACUUM INTO ?", dst)
	return err
}

// ReadConsistentDBBytes returns a consistent snapshot of the live SQLite database bytes (WAL-safe).
func (s *Store) ReadConsistentDBBytes() ([]byte, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return nil, err
	}
	// Stage snapshot inside private dataDir (not world-readable /tmp)
	tmp := filepath.Join(s.dataDir, ".mbot-snap-"+hex.EncodeToString(b)+".db")
	defer os.Remove(tmp)
	if err := s.SnapshotToFile(tmp); err != nil {
		// Safe WAL fallback under store mutex
		s.mu.Lock()
		defer s.mu.Unlock()
		var busy, logPages, ckpt int
		if cerr := s.db.QueryRow("PRAGMA wal_checkpoint(TRUNCATE)").Scan(&busy, &logPages, &ckpt); cerr != nil || busy != 0 {
			return nil, errors.New("database snapshot failed and WAL checkpoint is busy")
		}
		return os.ReadFile(s.dbPath)
	}
	_ = os.Chmod(tmp, 0600)
	return os.ReadFile(tmp)
}

func (s *Store) UpdatePaymentReceiptMedia(id int64, note, fileID, receiptType, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec("UPDATE payments SET receipt_note=?, receipt_file_id=?, receipt_type=?, status=?, updated_at=? WHERE id=? AND status IN ('pending','waiting')",
		note, strings.TrimSpace(fileID), strings.TrimSpace(receiptType), status, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("payment is no longer awaiting receipt")
	}
	return nil
}

func (s *Store) UpdatePaymentAdminMsgRefs(id int64, refsJSON string) error {
	_, err := s.db.Exec("UPDATE payments SET admin_msg_refs=?, updated_at=? WHERE id=?", refsJSON, time.Now().Unix(), id)
	return err
}

// RejectPaymentChecked atomically rejects a non-paid payment and returns true if a row was updated.
func (s *Store) RejectPaymentChecked(id int64, adminNote string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec("UPDATE payments SET status='rejected', admin_note=?, updated_at=? WHERE id=? AND status IN ('pending','waiting')",
		adminNote, time.Now().Unix(), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) UpdateOrderServerID(id, serverID int64) error {
	if serverID <= 0 {
		return nil
	}
	_, err := s.db.Exec("UPDATE orders SET server_id=? WHERE id=?", serverID, id)
	return err
}

// TryClaimWheelSpin atomically checks cooldown and updates last_wheel_at under s.mu.
func (s *Store) TryClaimWheelSpin(botID, userID, now, cooldownSec int64) (bool, error) {
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec("UPDATE users SET last_wheel_at=? WHERE bot_id=? AND id=? AND (COALESCE(last_wheel_at,0)=0 OR last_wheel_at + ? <= ?)",
		now, botID, userID, cooldownSec, now)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

// ListActiveUserIDsByServer returns distinct users who own an active service on the given server.
func (s *Store) ListActiveUserIDsByServer(serverID int64) []int64 {
	out := []int64{}
	rows, err := s.db.Query("SELECT DISTINCT user_id FROM orders WHERE server_id=? AND status='active'", serverID)
	if err != nil {
		return out
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

// CountPaidOrders counts a user's successful paid orders.
func (s *Store) CountPaidOrders(botID, userID int64) int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM orders WHERE bot_id=? AND user_id=? AND amount_irr>0
		AND status IN ('active','delivered')`, normBotID(botID), userID).Scan(&n)
	return n
}

// WheelSpinsAvailable returns spins earned by purchases (one per `every` paid orders) minus spins used.
func (s *Store) WheelSpinsAvailable(botID, userID int64, every int) int {
	if every <= 0 {
		every = 2
	}
	var used int
	_ = s.db.QueryRow("SELECT COALESCE(wheel_spins_used,0) FROM users WHERE bot_id=? AND id=?", normBotID(botID), userID).Scan(&used)
	avail := s.CountPaidOrders(botID, userID)/every - used
	if avail < 0 {
		return 0
	}
	return avail
}

// TryClaimWheelPurchaseSpin atomically consumes one purchase-earned spin.
func (s *Store) TryClaimWheelPurchaseSpin(botID, userID int64, every int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.WheelSpinsAvailable(botID, userID, every) <= 0 {
		return false
	}
	res, err := s.db.Exec("UPDATE users SET wheel_spins_used=COALESCE(wheel_spins_used,0)+1 WHERE bot_id=? AND id=?", normBotID(botID), userID)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

func (s *Store) ListFinanceAdminCandidates(botID int64, st Settings) []FinanceAdminCandidate {
	botID = normBotID(botID)
	selected := map[int64]bool{}
	for _, id := range st.FinanceAdminIDs {
		if id > 0 {
			selected[id] = true
		}
	}
	seen := map[int64]bool{}
	out := []FinanceAdminCandidate{}
	if ops, err := s.ListAdminBotOperators(botID); err == nil {
		for _, op := range ops {
			if !op.Enabled || op.TelegramID <= 0 || seen[op.TelegramID] {
				continue
			}
			seen[op.TelegramID] = true
			role := "اپراتور"
			if op.SuperAdmin {
				role = "سوپرادمین"
			} else if op.CanPayments {
				role = "مالی / اپراتور"
			}
			nm := strings.TrimSpace(op.Name)
			if nm == "" {
				nm = "Admin #" + strconv.FormatInt(op.TelegramID, 10)
			}
			out = append(out, FinanceAdminCandidate{
				TelegramID: op.TelegramID, Name: nm, Source: "operator", Role: role, Selected: selected[op.TelegramID],
			})
		}
	}
	if tgs, err := s.ListTGAdmins(botID); err == nil {
		for _, a := range tgs {
			if !a.Enabled || a.TelegramID <= 0 || seen[a.TelegramID] {
				continue
			}
			seen[a.TelegramID] = true
			role := "ادمین تلگرام"
			if a.SuperAdmin {
				role = "سوپرادمین"
			} else if a.CanPayments {
				role = "مالی"
			}
			nm := strings.TrimSpace(a.Name)
			if nm == "" {
				nm = "TG #" + strconv.FormatInt(a.TelegramID, 10)
			}
			out = append(out, FinanceAdminCandidate{
				TelegramID: a.TelegramID, Name: nm, Source: "tg_admin", Role: role, Selected: selected[a.TelegramID],
			})
		}
	}
	for _, f := range strings.FieldsFunc(st.AdminIDs, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == ';' }) {
		if id, err := strconv.ParseInt(strings.TrimSpace(f), 10, 64); err == nil && id > 0 && !seen[id] {
			seen[id] = true
			out = append(out, FinanceAdminCandidate{
				TelegramID: id, Name: "ادمین اصلی (" + strconv.FormatInt(id, 10) + ")", Source: "env_admin", Role: "سوپرادمین", Selected: selected[id],
			})
		}
	}
	return out
}

// HasSMSDedup checks whether a webhook deduplication key has already been recorded.
func (s *Store) HasSMSDedup(dedupKey string) bool {
	dedupKey = strings.TrimSpace(dedupKey)
	if dedupKey == "" {
		return false
	}
	var c int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM sms_webhook_dedup WHERE dedup_key=?", dedupKey).Scan(&c)
	return c > 0
}

// DeleteSMSDedup removes a deduplication key (e.g. if settlement failed so a retry can succeed).
func (s *Store) DeleteSMSDedup(dedupKey string) {
	dedupKey = strings.TrimSpace(dedupKey)
	if dedupKey == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec("DELETE FROM sms_webhook_dedup WHERE dedup_key=?", dedupKey)
}

// CreateCardPaymentUnique atomically reserves a unique payable amount (by adding a small random 1..999 Toman offset
// when uniqueOffset is true) across open card-to-card invoices within maxAgeSec and inserts the payment record.
func (s *Store) CreateCardPaymentUnique(p *Payment, uniqueOffset bool, maxAgeSec int64) (int64, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	p.BotID = normBotID(p.BotID)
	if maxAgeSec <= 0 {
		maxAgeSec = 45 * 60
	}
	if uniqueOffset && p.AmountIRR > 0 {
		cutoff := now - maxAgeSec
		used := map[int64]bool{}
		if rows, err := s.db.Query("SELECT amount_irr FROM payments WHERE bot_id=? AND method='card_to_card' AND status IN ('pending','waiting') AND created_at>=?", p.BotID, cutoff); err == nil {
			for rows.Next() {
				var amt int64
				if rows.Scan(&amt) == nil {
					used[amt] = true
				}
			}
			rows.Close()
		}
		baseAmt := p.AmountIRR
		chosen := int64(0)
		for i := 0; i < 64; i++ {
			n, rerr := rand.Int(rand.Reader, big.NewInt(999))
			if rerr != nil {
				continue
			}
			cand := baseAmt + n.Int64() + 1
			if !used[cand] {
				chosen = cand
				break
			}
		}
		if chosen == 0 {
			for off := int64(1); off <= 4999; off++ {
				if !used[baseAmt+off] {
					chosen = baseAmt + off
					break
				}
			}
		}
		if chosen > 0 {
			p.AmountIRR = chosen
		} else {
			return 0, p.AmountIRR, errors.New("در حال حاضر امکان رزرو مبلغ یکتا وجود ندارد؛ لطفاً چند دقیقه دیگر تلاش کنید")
		}
	}
	res, err := s.db.Exec(`INSERT INTO payments(bot_id, ref_code, user_id, order_id, method, amount_irr, amount_usd, status, external_id, pay_url, receipt_note, receipt_file_id, receipt_type, admin_msg_refs, admin_note, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.BotID, p.RefCode, p.UserID, p.OrderID, p.Method, p.AmountIRR, p.AmountUSD, p.Status, p.ExternalID, p.PayURL, p.ReceiptNote, p.ReceiptFileID, p.ReceiptType, p.AdminMsgRefs, p.AdminNote, now, now)
	if err != nil {
		return 0, p.AmountIRR, err
	}
	id, _ := res.LastInsertId()
	return id, p.AmountIRR, nil
}

// ClaimWalletTopupPaid atomically marks a wallet top-up payment (order_id=0) as paid and credits the user's balance
// within a single SQLite transaction so payment status and wallet balance can never diverge.
func (s *Store) ClaimWalletTopupPaid(payID int64, adminNote string) (bool, int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return false, 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	var botID, userID, orderID, amountIRR int64
	var status string
	if err := tx.QueryRow("SELECT bot_id, user_id, order_id, amount_irr, status FROM payments WHERE id=?", payID).
		Scan(&botID, &userID, &orderID, &amountIRR, &status); err != nil {
		return false, 0, err
	}
	if status != "pending" && status != "waiting" {
		return false, 0, nil
	}
	if orderID > 0 {
		return false, 0, errors.New("payment is tied to an order, not a wallet top-up")
	}
	if amountIRR <= 0 {
		return false, 0, errors.New("invalid non-positive top-up amount")
	}
	res, err := tx.Exec("UPDATE payments SET status='paid', admin_note=?, updated_at=? WHERE id=? AND status IN ('pending','waiting')",
		adminNote, time.Now().Unix(), payID)
	if err != nil {
		return false, 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return false, 0, nil
	}
	var nextBal int64
	if amountIRR > 0 {
		var curBal int64
		if err := tx.QueryRow("SELECT balance_irr FROM users WHERE bot_id=? AND id=?", normBotID(botID), userID).Scan(&curBal); err != nil {
			return false, 0, err
		}
		if amountIRR > 0 && curBal > math.MaxInt64-amountIRR {
			return false, 0, errors.New("balance overflow")
		}
		nextBal = curBal + amountIRR
		if nextBal < 0 {
			nextBal = 0
		}
		if _, err := tx.Exec("UPDATE users SET balance_irr=? WHERE bot_id=? AND id=?", nextBal, normBotID(botID), userID); err != nil {
			return false, 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return false, 0, err
	}
	committed = true
	return true, nextBal, nil
}
