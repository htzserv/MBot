package db

import (
	"crypto/rand"
	"encoding/hex"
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
		return true
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	// Opportunistically prune old keys (> 14 days)
	_, _ = s.db.Exec("DELETE FROM sms_webhook_dedup WHERE created_at < ?", now-14*86400)
	res, err := s.db.Exec("INSERT OR IGNORE INTO sms_webhook_dedup(dedup_key, bot_id, payment_id, created_at) VALUES(?,?,?,?)",
		dedupKey, normBotID(botID), paymentID, now)
	if err != nil {
		return false
	}
	n, _ := res.RowsAffected()
	return n > 0
}

// SnapshotToFile creates a consistent, WAL-safe SQLite snapshot via VACUUM INTO.
func (s *Store) SnapshotToFile(dst string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_ = os.Remove(dst)
	q := "VACUUM INTO '" + strings.ReplaceAll(dst, "'", "''") + "'"
	_, err := s.db.Exec(q)
	return err
}

// ReadConsistentDBBytes returns a consistent snapshot of the live SQLite database bytes (WAL-safe).
func (s *Store) ReadConsistentDBBytes() ([]byte, error) {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	tmp := filepath.Join(os.TempDir(), "mbot-snap-"+hex.EncodeToString(b)+".db")
	defer os.Remove(tmp)
	if err := s.SnapshotToFile(tmp); err != nil {
		// Fallback: flush WAL checkpoint then read directly
		_, _ = s.db.Exec("PRAGMA wal_checkpoint(FULL)")
		return os.ReadFile(s.dbPath)
	}
	return os.ReadFile(tmp)
}

func (s *Store) UpdatePaymentReceiptMedia(id int64, note, fileID, receiptType, status string) error {
	_, err := s.db.Exec("UPDATE payments SET receipt_note=?, receipt_file_id=?, receipt_type=?, status=?, updated_at=? WHERE id=?",
		note, strings.TrimSpace(fileID), strings.TrimSpace(receiptType), status, time.Now().Unix(), id)
	return err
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

// CountPaidOrders counts a user's successful (non-pending, non-failed) paid orders.
func (s *Store) CountPaidOrders(botID, userID int64) int {
	var n int
	_ = s.db.QueryRow(`SELECT COUNT(*) FROM orders WHERE bot_id=? AND user_id=? AND amount_irr>0
		AND status NOT IN ('pending','failed','canceled','cancelled','rejected')`, normBotID(botID), userID).Scan(&n)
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
