package db

import (
	"database/sql"
	"path/filepath"
	"testing"
	"time"
)

func TestLegacyUsersMigrationPreservesLangChosenAndWheelColumns(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "mbot.db")

	// Seed a legacy `users` table without bot_id / lang_chosen / wheel columns
	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("sql.Open: %v", err)
	}
	_, err = rawDB.Exec(`CREATE TABLE users (
		id INTEGER PRIMARY KEY,
		username TEXT NOT NULL DEFAULT '',
		full_name TEXT NOT NULL DEFAULT '',
		balance_irr INTEGER NOT NULL DEFAULT 0,
		blocked INTEGER NOT NULL DEFAULT 0,
		lang TEXT NOT NULL DEFAULT 'fa',
		rules_accepted INTEGER NOT NULL DEFAULT 0,
		trial_used INTEGER NOT NULL DEFAULT 0,
		referred_by INTEGER NOT NULL DEFAULT 0,
		referral_earnings_irr INTEGER NOT NULL DEFAULT 0,
		created_at INTEGER NOT NULL,
		last_seen_at INTEGER NOT NULL
	);`)
	if err != nil {
		t.Fatalf("create legacy users: %v", err)
	}
	now := time.Now().Unix()
	if _, err := rawDB.Exec(`INSERT INTO users(id, username, full_name, balance_irr, blocked, lang, rules_accepted, trial_used, referred_by, referral_earnings_irr, created_at, last_seen_at)
		VALUES(1001, 'alice', 'Alice', 50000, 0, 'fa', 1, 0, 0, 0, ?, ?)`, now, now); err != nil {
		t.Fatalf("seed legacy user: %v", err)
	}
	_ = rawDB.Close()

	// Opening Store must migrate cleanly on the VERY FIRST run without no such column errors
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open after legacy seed: %v", err)
	}
	defer st.Close()

	u, err := st.GetUser(1, 1001)
	if err != nil {
		t.Fatalf("GetUser after migration: %v", err)
	}
	if u.Username != "alice" || u.BalanceIRR != 50000 || !u.RulesAccepted || u.LangChosen {
		t.Fatalf("unexpected migrated user: %+v", u)
	}
	if err := st.SetUserLang(1, 1001, "en"); err != nil {
		t.Fatalf("SetUserLang after migration: %v", err)
	}
	u2, err := st.GetUser(1, 1001)
	if err != nil || !u2.LangChosen || u2.Lang != "en" {
		t.Fatalf("expected LangChosen=true, Lang=en, got %+v (err=%v)", u2, err)
	}
}

func TestCreateCardPaymentUniqueAndAtomicWalletTopup(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	if _, err := st.UpsertUser(1, 42, "bob", "Bob", "fa"); err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}

	seen := map[int64]bool{}
	var firstID int64
	var firstAmt int64
	for i := 0; i < 5; i++ {
		ref := st.NewInvoiceCode()
		id, amt, err := st.CreateCardPaymentUnique(&Payment{
			BotID:     1,
			RefCode:   ref,
			UserID:    42,
			OrderID:   0,
			Method:    "card_to_card",
			AmountIRR: 100000,
			Status:    "pending",
		}, true, 45*60)
		if err != nil {
			t.Fatalf("CreateCardPaymentUnique #%d: %v", i, err)
		}
		if amt <= 100000 || amt > 100999 {
			t.Fatalf("expected unique offset amount in (100000, 100999], got %d", amt)
		}
		if seen[amt] {
			t.Fatalf("duplicate unique card amount generated: %d", amt)
		}
		seen[amt] = true
		if i == 0 {
			firstID = id
			firstAmt = amt
		}
	}

	// FindMatchingWaitingCardPayment must uniquely match firstAmt
	matched, err := st.FindMatchingWaitingCardPayment(1, firstAmt, 45*60)
	if err != nil || matched.ID != firstID {
		t.Fatalf("expected unique match for %d -> id=%d, got %+v err=%v", firstAmt, firstID, matched, err)
	}

	// ClaimWalletTopupPaid must atomically mark paid and credit balance once
	claimed, newBal, err := st.ClaimWalletTopupPaid(firstID, "Auto SMS")
	if err != nil || !claimed || newBal != firstAmt {
		t.Fatalf("ClaimWalletTopupPaid #1: claimed=%v newBal=%d err=%v", claimed, newBal, err)
	}
	claimed2, _, err2 := st.ClaimWalletTopupPaid(firstID, "Auto SMS duplicate")
	if err2 != nil || claimed2 {
		t.Fatalf("ClaimWalletTopupPaid #2 should be idempotent no-op: claimed=%v err=%v", claimed2, err2)
	}
	u, err := st.GetUser(1, 42)
	if err != nil || u.BalanceIRR != firstAmt {
		t.Fatalf("expected user balance %d, got %+v err=%v", firstAmt, u, err)
	}

	// SMS dedup lifecycle: Has -> Record -> Has -> Delete -> Record
	key := "mlid:1:98765"
	if st.HasSMSDedup(key) {
		t.Fatal("expected key not present initially")
	}
	if !st.RecordSMSDedup(key, 1, firstID) {
		t.Fatal("expected first RecordSMSDedup to succeed")
	}
	if !st.HasSMSDedup(key) {
		t.Fatal("expected HasSMSDedup true after record")
	}
	if st.RecordSMSDedup(key, 1, firstID) {
		t.Fatal("expected duplicate RecordSMSDedup to return false")
	}
	st.DeleteSMSDedup(key)
	if st.HasSMSDedup(key) {
		t.Fatal("expected key deleted")
	}
	if !st.RecordSMSDedup(key, 1, firstID) {
		t.Fatal("expected RecordSMSDedup after DeleteSMSDedup to succeed")
	}
}
