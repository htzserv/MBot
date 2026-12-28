package db

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"math"
	"math/big"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/crypto/bcrypt"
	_ "modernc.org/sqlite"
)

type Store struct {
	db      *sql.DB
	dataDir string
	dbPath  string
	keyPath string
	encKey  []byte
	signKey []byte
	mu      sync.Mutex
}

func deriveSubKey(master []byte, purpose string) []byte {
	mac := hmac.New(sha256.New, master)
	_, _ = mac.Write([]byte(purpose))
	return mac.Sum(nil)
}

func escapeLike(q string) string {
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return r.Replace(q)
}

func Open(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0750); err != nil {
		return nil, err
	}
	keyPath := filepath.Join(dataDir, ".secret.key")
	key, err := loadOrCreateKey(keyPath)
	if err != nil {
		return nil, err
	}
	dbPath := filepath.Join(dataDir, "mbot.db")
	dsn := dbPath + "?_pragma=journal_mode(WAL)&_pragma=synchronous(NORMAL)&_pragma=busy_timeout(8000)&_pragma=foreign_keys(ON)"
	sqlDB, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	sqlDB.SetMaxOpenConns(1)
	s := &Store{
		db:      sqlDB,
		dataDir: dataDir,
		dbPath:  dbPath,
		keyPath: keyPath,
		encKey:  key,
		signKey: deriveSubKey(key, "mbot-session-hmac-v1"),
	}
	if err := s.migrate(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return s, nil
}

func loadOrCreateKey(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil {
		if len(b) < 32 {
			return nil, fmt.Errorf("secret key file %s exists but is corrupted/truncated (%d bytes); refusing to overwrite", path, len(b))
		}
		if dec, derr := hex.DecodeString(strings.TrimSpace(string(b))); derr == nil && len(dec) == 32 {
			return dec, nil
		}
		h := sha256.Sum256(b)
		return h[:], nil
	} else if !os.IsNotExist(err) {
		return nil, err
	}
	raw := make([]byte, 32)
	if _, err := io.ReadFull(rand.Reader, raw); err != nil {
		return nil, err
	}
	if err := os.WriteFile(path, []byte(hex.EncodeToString(raw)), 0600); err != nil {
		return nil, err
	}
	return raw, nil
}

func (s *Store) Close() error { return s.db.Close() }
func (s *Store) SignKey() []byte {
	out := make([]byte, len(s.signKey))
	copy(out, s.signKey)
	return out
}
func (s *Store) DataDir() string { return s.dataDir }
func (s *Store) DBPath() string  { return s.dbPath }

func (s *Store) Encrypt(plain string) string {
	if plain == "" {
		return ""
	}
	block, err := aes.NewCipher(s.encKey)
	if err != nil {
		log.Printf("[db] CRITICAL: aes.NewCipher failed: %v", err)
		return ""
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		log.Printf("[db] CRITICAL: cipher.NewGCM failed: %v", err)
		return ""
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		log.Printf("[db] CRITICAL: CSPRNG nonce failed: %v", err)
		return ""
	}
	out := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return "enc:" + base64.StdEncoding.EncodeToString(out)
}

func (s *Store) DecryptStrict(val string) (string, bool) {
	if !strings.HasPrefix(val, "enc:") {
		return val, true
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(val, "enc:"))
	if err != nil {
		return "", false
	}
	block, err := aes.NewCipher(s.encKey)
	if err != nil {
		return "", false
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(raw) < gcm.NonceSize() {
		return "", false
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return "", false
	}
	return string(plain), true
}

func (s *Store) Decrypt(val string) string {
	plain, ok := s.DecryptStrict(val)
	if !ok {
		return ""
	}
	return plain
}

func b2i(v bool) int {
	if v {
		return 1
	}
	return 0
}

func normBotID(botID int64) int64 {
	if botID <= 0 {
		return 1
	}
	return botID
}

func (s *Store) hasColumn(table, col string) bool {
	rows, err := s.db.Query("PRAGMA table_info(" + table + ")")
	if err != nil {
		return false
	}
	defer rows.Close()
	for rows.Next() {
		var cid int
		var name, ctype string
		var notnull int
		var dflt sql.NullString
		var pk int
		if rows.Scan(&cid, &name, &ctype, &notnull, &dflt, &pk) == nil && strings.EqualFold(name, col) {
			return true
		}
	}
	return false
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS bots (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			is_master INTEGER NOT NULL DEFAULT 0,
			owner_admin_id INTEGER NOT NULL DEFAULT 0,
			bot_token_enc TEXT NOT NULL DEFAULT '',
			bot_username TEXT NOT NULL DEFAULT '',
			enabled INTEGER NOT NULL DEFAULT 1,
			settings_enc TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS admins (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT UNIQUE NOT NULL,
			password_hash TEXT NOT NULL,
			role TEXT NOT NULL DEFAULT 'superadmin',
			bot_id INTEGER NOT NULL DEFAULT 0,
			token_ver INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS settings (
			k TEXT PRIMARY KEY,
			v TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS servers_3xui (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			name TEXT NOT NULL,
			panel_url TEXT NOT NULL,
			sub_base_url TEXT NOT NULL DEFAULT '',
			auth_mode TEXT NOT NULL DEFAULT 'auto',
			username TEXT NOT NULL DEFAULT '',
			password_enc TEXT NOT NULL DEFAULT '',
			api_token_enc TEXT NOT NULL DEFAULT '',
			inbounds_json TEXT NOT NULL DEFAULT '[]',
			show_qr INTEGER NOT NULL DEFAULT 1,
			show_details INTEGER NOT NULL DEFAULT 1,
			show_link INTEGER NOT NULL DEFAULT 1,
			show_flags INTEGER NOT NULL DEFAULT 1,
			enabled INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'unknown',
			last_error TEXT NOT NULL DEFAULT '',
			last_checked_at INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS categories (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			custom_emoji_id TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS user_groups (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			name TEXT NOT NULL,
			color TEXT NOT NULL DEFAULT 'sky',
			discount_percent INTEGER NOT NULL DEFAULT 0,
			default_preset_id INTEGER NOT NULL DEFAULT 0,
			description TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS presets (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			server_id INTEGER NOT NULL DEFAULT 0,
			username_pattern TEXT NOT NULL DEFAULT 'prefix_uid_rand',
			username_prefix TEXT NOT NULL DEFAULT 'mb',
			allow_custom_volume INTEGER NOT NULL DEFAULT 0,
			allow_custom_duration INTEGER NOT NULL DEFAULT 0,
			price_per_gb_irr INTEGER NOT NULL DEFAULT 5000,
			price_per_day_irr INTEGER NOT NULL DEFAULT 2000,
			traffic_reset_policy TEXT NOT NULL DEFAULT 'never',
			config_delivery_mode TEXT NOT NULL DEFAULT 'sub_only',
			ip_limit INTEGER NOT NULL DEFAULT 2,
			client_can_renew INTEGER NOT NULL DEFAULT 1,
			client_can_add_volume INTEGER NOT NULL DEFAULT 1,
			client_can_add_time INTEGER NOT NULL DEFAULT 1,
			client_can_revoke_sub INTEGER NOT NULL DEFAULT 1,
			client_can_reset_traffic INTEGER NOT NULL DEFAULT 0,
			client_can_view_configs INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS products (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			category_id INTEGER NOT NULL DEFAULT 0,
			group_id INTEGER NOT NULL DEFAULT 0,
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			kind TEXT NOT NULL DEFAULT 'vpn_3xui',
			server_id INTEGER NOT NULL DEFAULT 0,
			inbound_ids TEXT NOT NULL DEFAULT '',
			traffic_gb INTEGER NOT NULL DEFAULT 0,
			duration_days INTEGER NOT NULL DEFAULT 30,
			ip_limit INTEGER NOT NULL DEFAULT 0,
			price_irr INTEGER NOT NULL DEFAULT 0,
			price_usd TEXT NOT NULL DEFAULT '0',
			enabled INTEGER NOT NULL DEFAULT 1,
			sort_order INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS stock_items (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			product_id INTEGER NOT NULL,
			payload_enc TEXT NOT NULL,
			note TEXT NOT NULL DEFAULT '',
			sold INTEGER NOT NULL DEFAULT 0,
			order_id INTEGER NOT NULL DEFAULT 0,
			sold_to_user INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			sold_at INTEGER NOT NULL DEFAULT 0
		);`,
		`CREATE TABLE IF NOT EXISTS users (
			uid INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			id INTEGER NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			full_name TEXT NOT NULL DEFAULT '',
			balance_irr INTEGER NOT NULL DEFAULT 0,
			blocked INTEGER NOT NULL DEFAULT 0,
			lite_mode INTEGER NOT NULL DEFAULT 0,
			lang TEXT NOT NULL DEFAULT 'fa',
			lang_chosen INTEGER NOT NULL DEFAULT 0,
			group_id INTEGER NOT NULL DEFAULT 0,
			user_category TEXT NOT NULL DEFAULT '',
			rules_accepted INTEGER NOT NULL DEFAULT 0,
			trial_used INTEGER NOT NULL DEFAULT 0,
			referred_by INTEGER NOT NULL DEFAULT 0,
			referral_earnings_irr INTEGER NOT NULL DEFAULT 0,
			last_wheel_at INTEGER NOT NULL DEFAULT 0,
			wheel_spins_used INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			last_seen_at INTEGER NOT NULL,
			UNIQUE(bot_id, id)
		);`,
		`CREATE TABLE IF NOT EXISTS orders (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			order_code TEXT UNIQUE NOT NULL,
			user_id INTEGER NOT NULL,
			product_id INTEGER NOT NULL,
			product_name TEXT NOT NULL,
			product_kind TEXT NOT NULL,
			server_id INTEGER NOT NULL DEFAULT 0,
			amount_irr INTEGER NOT NULL DEFAULT 0,
			amount_usd TEXT NOT NULL DEFAULT '0',
			status TEXT NOT NULL DEFAULT 'pending',
			client_email TEXT NOT NULL DEFAULT '',
			client_uuid TEXT NOT NULL DEFAULT '',
			sub_id TEXT NOT NULL DEFAULT '',
			sub_url TEXT NOT NULL DEFAULT '',
			delivered_data TEXT NOT NULL DEFAULT '',
			expires_at INTEGER NOT NULL DEFAULT 0,
			expiry_notified INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS payments (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			ref_code TEXT UNIQUE NOT NULL,
			user_id INTEGER NOT NULL,
			order_id INTEGER NOT NULL DEFAULT 0,
			method TEXT NOT NULL,
			amount_irr INTEGER NOT NULL DEFAULT 0,
			amount_usd TEXT NOT NULL DEFAULT '0',
			status TEXT NOT NULL DEFAULT 'pending',
			external_id TEXT NOT NULL DEFAULT '',
			pay_url TEXT NOT NULL DEFAULT '',
			receipt_note TEXT NOT NULL DEFAULT '',
			admin_note TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS coupons (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			code TEXT NOT NULL,
			kind TEXT NOT NULL DEFAULT 'percent',
			value INTEGER NOT NULL DEFAULT 0,
			max_uses INTEGER NOT NULL DEFAULT 0,
			used_count INTEGER NOT NULL DEFAULT 0,
			expires_at INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			UNIQUE(bot_id, code)
		);`,
		`CREATE TABLE IF NOT EXISTS agents (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			name TEXT NOT NULL DEFAULT '',
			code TEXT NOT NULL,
			telegram_id INTEGER NOT NULL DEFAULT 0,
			mode TEXT NOT NULL DEFAULT 'both',
			discount_percent INTEGER NOT NULL DEFAULT 0,
			commission_percent INTEGER NOT NULL DEFAULT 0,
			can_report INTEGER NOT NULL DEFAULT 1,
			can_invite INTEGER NOT NULL DEFAULT 1,
			enabled INTEGER NOT NULL DEFAULT 1,
			profile_json TEXT NOT NULL DEFAULT '{}',
			created_at INTEGER NOT NULL,
			UNIQUE(bot_id, code)
		);`,
		`CREATE TABLE IF NOT EXISTS coupon_uses (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			coupon_id INTEGER NOT NULL,
			user_id INTEGER NOT NULL,
			order_id INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS tickets (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			user_id INTEGER NOT NULL,
			subject TEXT NOT NULL DEFAULT '',
			message TEXT NOT NULL,
			admin_reply TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT 'open',
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS bot_tg_admins (
			bot_id INTEGER NOT NULL DEFAULT 1,
			telegram_id INTEGER NOT NULL,
			name TEXT NOT NULL DEFAULT '',
			super_admin INTEGER NOT NULL DEFAULT 0,
			can_payments INTEGER NOT NULL DEFAULT 1,
			can_orders INTEGER NOT NULL DEFAULT 1,
			can_users INTEGER NOT NULL DEFAULT 0,
			can_broadcast INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			PRIMARY KEY (bot_id, telegram_id)
		);`,
		`CREATE TABLE IF NOT EXISTS audit_logs (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			actor TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			detail TEXT NOT NULL DEFAULT '',
			ip TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS gift_cards (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			code TEXT UNIQUE NOT NULL,
			amount_irr INTEGER NOT NULL DEFAULT 0,
			note TEXT NOT NULL DEFAULT '',
			card_title TEXT NOT NULL DEFAULT '',
			target_user_id INTEGER NOT NULL DEFAULT 0,
			target_category_id INTEGER NOT NULL DEFAULT 0,
			target_product_id INTEGER NOT NULL DEFAULT 0,
			used INTEGER NOT NULL DEFAULT 0,
			used_by INTEGER NOT NULL DEFAULT 0,
			used_at INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS admin_bot_users (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			name TEXT NOT NULL DEFAULT '',
			panel_name TEXT NOT NULL DEFAULT '',
			panel_url TEXT NOT NULL DEFAULT '',
			assigned_server_id INTEGER NOT NULL DEFAULT 0,
			telegram_id INTEGER NOT NULL DEFAULT 0,
			email TEXT NOT NULL DEFAULT '',
			activation_code TEXT UNIQUE NOT NULL,
			auto_open INTEGER NOT NULL DEFAULT 1,
			billing_mode TEXT NOT NULL DEFAULT 'standard',
			balance_irr INTEGER NOT NULL DEFAULT 0,
			price_per_gb_irr INTEGER NOT NULL DEFAULT 5000,
			price_per_day_irr INTEGER NOT NULL DEFAULT 2000,
			base_create_fee_irr INTEGER NOT NULL DEFAULT 0,
			super_admin INTEGER NOT NULL DEFAULT 0,
			can_create_users INTEGER NOT NULL DEFAULT 1,
			can_manage_clients INTEGER NOT NULL DEFAULT 1,
			can_add_volume INTEGER NOT NULL DEFAULT 1,
			can_add_days INTEGER NOT NULL DEFAULT 1,
			can_reset_traffic INTEGER NOT NULL DEFAULT 1,
			can_rotate_creds INTEGER NOT NULL DEFAULT 1,
			can_delete_clients INTEGER NOT NULL DEFAULT 1,
			can_payments INTEGER NOT NULL DEFAULT 1,
			can_orders INTEGER NOT NULL DEFAULT 1,
			can_users INTEGER NOT NULL DEFAULT 1,
			can_broadcast INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			lite_mode INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS bot_web_admins (
			bot_id INTEGER NOT NULL,
			admin_id INTEGER NOT NULL,
			PRIMARY KEY (bot_id, admin_id)
		);`,
		`CREATE TABLE IF NOT EXISTS admin_activities (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			admin_id INTEGER NOT NULL DEFAULT 0,
			admin_tg_id INTEGER NOT NULL DEFAULT 0,
			admin_name TEXT NOT NULL DEFAULT '',
			action TEXT NOT NULL,
			target_email TEXT NOT NULL DEFAULT '',
			server_id INTEGER NOT NULL DEFAULT 0,
			server_name TEXT NOT NULL DEFAULT '',
			volume_gb INTEGER NOT NULL DEFAULT 0,
			days INTEGER NOT NULL DEFAULT 0,
			cost_irr INTEGER NOT NULL DEFAULT 0,
			note TEXT NOT NULL DEFAULT '',
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS sms_webhook_dedup (
			dedup_key TEXT PRIMARY KEY,
			bot_id INTEGER NOT NULL DEFAULT 1,
			payment_id INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS tutorials (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			title TEXT NOT NULL,
			category TEXT NOT NULL DEFAULT 'general',
			body TEXT NOT NULL DEFAULT '',
			media_type TEXT NOT NULL DEFAULT '',
			media_file_id TEXT NOT NULL DEFAULT '',
			video_url TEXT NOT NULL DEFAULT '',
			button_label TEXT NOT NULL DEFAULT '',
			custom_emoji_id TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL,
			updated_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS service_bind_tokens (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			token TEXT NOT NULL UNIQUE,
			order_id INTEGER NOT NULL DEFAULT 0,
			server_id INTEGER NOT NULL DEFAULT 0,
			client_email TEXT NOT NULL DEFAULT '',
			client_uuid TEXT NOT NULL DEFAULT '',
			sub_id TEXT NOT NULL DEFAULT '',
			sub_url TEXT NOT NULL DEFAULT '',
			expires_at_service INTEGER NOT NULL DEFAULT 0,
			product_name TEXT NOT NULL DEFAULT '',
			created_by_tg_id INTEGER NOT NULL DEFAULT 0,
			created_by_admin_id INTEGER NOT NULL DEFAULT 0,
			claimed_by_tg_id INTEGER NOT NULL DEFAULT 0,
			claimed_order_id INTEGER NOT NULL DEFAULT 0,
			claimed_at INTEGER NOT NULL DEFAULT 0,
			token_expires_at INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE INDEX IF NOT EXISTS idx_sbt_bot_token ON service_bind_tokens(bot_id, token);`,
		`CREATE INDEX IF NOT EXISTS idx_sbt_lookup ON service_bind_tokens(bot_id, order_id, server_id, client_email);`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate failed: %w", err)
		}
	}

	// Safe incremental ALTER TABLEs for upgrades from v0.1.x / v0.2.x
	alters := []string{
		"ALTER TABLE admins ADD COLUMN role TEXT NOT NULL DEFAULT 'superadmin'",
		"ALTER TABLE admins ADD COLUMN bot_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE admins ADD COLUMN recovery_email TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE admins ADD COLUMN recovery_tg_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE admins ADD COLUMN sec_q1 TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE admins ADD COLUMN sec_a1_hash TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE admins ADD COLUMN sec_q2 TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE admins ADD COLUMN sec_a2_hash TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE servers_3xui ADD COLUMN bot_id INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE servers_3xui ADD COLUMN auth_mode TEXT NOT NULL DEFAULT 'auto'",
		"ALTER TABLE servers_3xui ADD COLUMN show_qr INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE servers_3xui ADD COLUMN show_details INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE servers_3xui ADD COLUMN show_link INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE servers_3xui ADD COLUMN show_flags INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE categories ADD COLUMN bot_id INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE gift_cards ADD COLUMN card_title TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE gift_cards ADD COLUMN target_user_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE gift_cards ADD COLUMN target_category_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE gift_cards ADD COLUMN target_product_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE categories ADD COLUMN custom_emoji_id TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE products ADD COLUMN bot_id INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE products ADD COLUMN custom_emoji_id TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE products ADD COLUMN group_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE orders ADD COLUMN bot_id INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE orders ADD COLUMN expiry_notified INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE payments ADD COLUMN bot_id INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE coupons ADD COLUMN bot_id INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE tickets ADD COLUMN bot_id INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE users ADD COLUMN last_wheel_at INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE users ADD COLUMN wheel_spins_used INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE orders ADD COLUMN created_by_admin_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE admin_bot_users ADD COLUMN panel_name TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE admin_bot_users ADD COLUMN panel_url TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE admin_bot_users ADD COLUMN assigned_server_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE admin_bot_users ADD COLUMN billing_mode TEXT NOT NULL DEFAULT 'standard'",
		"ALTER TABLE admin_bot_users ADD COLUMN balance_irr INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE admin_bot_users ADD COLUMN price_per_gb_irr INTEGER NOT NULL DEFAULT 5000",
		"ALTER TABLE admin_bot_users ADD COLUMN price_per_day_irr INTEGER NOT NULL DEFAULT 2000",
		"ALTER TABLE admin_bot_users ADD COLUMN base_create_fee_irr INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE admin_bot_users ADD COLUMN can_add_volume INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE admin_bot_users ADD COLUMN can_add_days INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE admin_bot_users ADD COLUMN can_reset_traffic INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE admin_bot_users ADD COLUMN can_rotate_creds INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE admin_bot_users ADD COLUMN can_delete_clients INTEGER NOT NULL DEFAULT 1",
		"ALTER TABLE admin_bot_users ADD COLUMN web_admin_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE users ADD COLUMN lang_chosen INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE products ADD COLUMN mlicense_plan_json TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE payments ADD COLUMN receipt_file_id TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE payments ADD COLUMN receipt_type TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE payments ADD COLUMN admin_msg_refs TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE tickets ADD COLUMN group_chat_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE tickets ADD COLUMN group_msg_id INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE orders ADD COLUMN expiry_notified_day INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE orders ADD COLUMN traffic_notified INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE users ADD COLUMN lite_mode INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE users ADD COLUMN user_category TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE admin_bot_users ADD COLUMN lite_mode INTEGER NOT NULL DEFAULT 0",
		"ALTER TABLE tutorials ADD COLUMN custom_emoji_id TEXT NOT NULL DEFAULT ''",
		"ALTER TABLE agents ADD COLUMN profile_json TEXT NOT NULL DEFAULT '{}'",
	}
	for _, q := range alters {
		_, _ = s.db.Exec(q)
	}

	// Upgrade legacy `users` table (where `id` was single PRIMARY KEY without `bot_id`) to composite UNIQUE(bot_id, id)
	if !s.hasColumn("users", "bot_id") {
		hasGroupID := s.hasColumn("users", "group_id")
		hasLangChosen := s.hasColumn("users", "lang_chosen")
		hasLastWheel := s.hasColumn("users", "last_wheel_at")
		hasWheelSpins := s.hasColumn("users", "wheel_spins_used")
		hasLiteMode := s.hasColumn("users", "lite_mode")
		selGroup := "0"
		if hasGroupID {
			selGroup = "COALESCE(group_id,0)"
		}
		selLangChosen := "0"
		if hasLangChosen {
			selLangChosen = "COALESCE(lang_chosen,0)"
		}
		selLastWheel := "0"
		if hasLastWheel {
			selLastWheel = "COALESCE(last_wheel_at,0)"
		}
		selWheelSpins := "0"
		if hasWheelSpins {
			selWheelSpins = "COALESCE(wheel_spins_used,0)"
		}
		selLiteMode := "0"
		if hasLiteMode {
			selLiteMode = "COALESCE(lite_mode,0)"
		}

		tx, terr := s.db.Begin()
		if terr != nil {
			return fmt.Errorf("begin users migration: %w", terr)
		}
		migOK := false
		defer func() {
			if !migOK {
				_ = tx.Rollback()
			}
		}()
		if _, err := tx.Exec("DROP TABLE IF EXISTS users_v3"); err != nil {
			return fmt.Errorf("drop stale users_v3: %w", err)
		}
		if _, err := tx.Exec(`CREATE TABLE users_v3 (
			uid INTEGER PRIMARY KEY AUTOINCREMENT,
			bot_id INTEGER NOT NULL DEFAULT 1,
			id INTEGER NOT NULL,
			username TEXT NOT NULL DEFAULT '',
			full_name TEXT NOT NULL DEFAULT '',
			balance_irr INTEGER NOT NULL DEFAULT 0,
			blocked INTEGER NOT NULL DEFAULT 0,
			lite_mode INTEGER NOT NULL DEFAULT 0,
			lang TEXT NOT NULL DEFAULT 'fa',
			lang_chosen INTEGER NOT NULL DEFAULT 0,
			group_id INTEGER NOT NULL DEFAULT 0,
			user_category TEXT NOT NULL DEFAULT '',
			rules_accepted INTEGER NOT NULL DEFAULT 0,
			trial_used INTEGER NOT NULL DEFAULT 0,
			referred_by INTEGER NOT NULL DEFAULT 0,
			referral_earnings_irr INTEGER NOT NULL DEFAULT 0,
			last_wheel_at INTEGER NOT NULL DEFAULT 0,
			wheel_spins_used INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL,
			last_seen_at INTEGER NOT NULL,
			UNIQUE(bot_id, id)
		)`); err != nil {
			return fmt.Errorf("create users_v3: %w", err)
		}
		copySQL := fmt.Sprintf(`INSERT OR IGNORE INTO users_v3(bot_id, id, username, full_name, balance_irr, blocked, lite_mode, lang, lang_chosen, group_id, rules_accepted, trial_used, referred_by, referral_earnings_irr, last_wheel_at, wheel_spins_used, created_at, last_seen_at)
			SELECT 1, id, username, full_name, balance_irr, blocked, %s, lang, %s, %s,
			COALESCE(rules_accepted,0), COALESCE(trial_used,0), COALESCE(referred_by,0), COALESCE(referral_earnings_irr,0), %s, %s, created_at, last_seen_at FROM users`,
			selLiteMode, selLangChosen, selGroup, selLastWheel, selWheelSpins)
		if _, err := tx.Exec(copySQL); err != nil {
			return fmt.Errorf("copy users to users_v3: %w", err)
		}
		if _, err := tx.Exec("DROP TABLE users"); err != nil {
			return fmt.Errorf("drop legacy users: %w", err)
		}
		if _, err := tx.Exec("ALTER TABLE users_v3 RENAME TO users"); err != nil {
			return fmt.Errorf("rename users_v3 to users: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("commit users migration: %w", err)
		}
		migOK = true
	} else if !s.hasColumn("users", "group_id") {
		_, _ = s.db.Exec("ALTER TABLE users ADD COLUMN group_id INTEGER NOT NULL DEFAULT 0")
	}

	// Migrate legacy tg_admins table into bot_tg_admins (bot_id = 1)
	if s.hasColumn("tg_admins", "telegram_id") {
		_, _ = s.db.Exec(`INSERT OR IGNORE INTO bot_tg_admins(bot_id, telegram_id, name, super_admin, can_payments, can_orders, can_users, can_broadcast, enabled, created_at)
			SELECT 1, telegram_id, name, super_admin, can_payments, can_orders, can_users, can_broadcast, enabled, created_at FROM tg_admins`)
	}

	// Create indexes safely after column migrations
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_stock_prod_sold ON stock_items(product_id, sold)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_orders_bot_user ON orders(bot_id, user_id, created_at)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_orders_srv_st ON orders(server_id, status)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_orders_st_kind_exp ON orders(status, product_kind, expires_at)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_orders_bot_adm ON orders(bot_id, created_by_admin_id)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_orders_bot_srv_email ON orders(bot_id, server_id, client_email)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_payments_bot_st ON payments(bot_id, status, created_at)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_payments_card_match ON payments(bot_id, method, status, amount_irr, created_at)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_tickets_bot_st ON tickets(bot_id, status, updated_at)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_tickets_bot_grp ON tickets(bot_id, group_chat_id, group_msg_id)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_users_bot_id ON users(bot_id, id)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_users_bot_ref ON users(bot_id, referred_by)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_users_bot_grp ON users(bot_id, group_id)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_adm_act_bot_adm ON admin_activities(bot_id, admin_id, created_at)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_tutorials_bot_cat ON tutorials(bot_id, category, sort_order)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_agents_bot_tg ON agents(bot_id, telegram_id)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_adm_users_bot_tg ON admin_bot_users(bot_id, telegram_id)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_sms_dedup_created ON sms_webhook_dedup(created_at)")
	_, _ = s.db.Exec("CREATE INDEX IF NOT EXISTS idx_audit_logs_bot_id ON audit_logs(bot_id, id)")
	// Deduplicate any legacy coupon_uses rows before creating unique index
	_, _ = s.db.Exec("DELETE FROM coupon_uses WHERE id NOT IN (SELECT MIN(id) FROM coupon_uses GROUP BY coupon_id, user_id)")
	_, _ = s.db.Exec("CREATE UNIQUE INDEX IF NOT EXISTS idx_coupon_uses_uniq ON coupon_uses(coupon_id, user_id)")

	// Backfill bot_web_admins from existing admins.bot_id and bots.owner_admin_id
	_, _ = s.db.Exec("INSERT OR IGNORE INTO bot_web_admins(bot_id, admin_id) SELECT bot_id, id FROM admins WHERE bot_id > 0 AND role <> 'superadmin'")
	_, _ = s.db.Exec("INSERT OR IGNORE INTO bot_web_admins(bot_id, admin_id) SELECT id, owner_admin_id FROM bots WHERE owner_admin_id > 0")
	// Ensure at least one bot exists
	s.ensureMasterBot()
	return nil
}

func (s *Store) ensureMasterBot() {
	var cnt int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM bots").Scan(&cnt)
	if cnt > 0 {
		return
	}
	legacyRaw := s.GetSettingRaw("app_settings_json")
	st := defaultSettings()
	if legacyRaw != "" {
		_ = json.Unmarshal([]byte(s.Decrypt(legacyRaw)), &st)
	}
	name := strings.TrimSpace(st.BrandName)
	if name == "" {
		name = "Master Bot"
	}
	b, _ := json.Marshal(st)
	_, _ = s.db.Exec(`INSERT INTO bots(id, name, is_master, owner_admin_id, bot_token_enc, bot_username, enabled, settings_enc, created_at)
		VALUES(1, ?, 1, 0, ?, '', ?, ?, ?)`,
		name, s.Encrypt(st.BotToken), b2i(st.BotEnabled), s.Encrypt(string(b)), time.Now().Unix())
}

// ── Admin Auth (Multi-Tenant Scoped) ──

func normalizeAdminRole(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "superadmin", "bot_admin", "operator", "support":
		return strings.ToLower(strings.TrimSpace(role))
	default:
		return "bot_admin"
	}
}

func (s *Store) HasAdmin() bool {
	var c int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM admins").Scan(&c)
	return c > 0
}

func (s *Store) CreateAdmin(username, password string) error {
	return s.CreateAdminWithRole(username, password, "superadmin", 0)
}

func (s *Store) CreateAdminWithRole(username, password, role string, botID int64) error {
	_, err := s.CreateAdminWithRoleID(username, password, role, botID)
	return err
}

func (s *Store) CreateAdminWithRoleID(username, password, role string, botID int64) (int64, error) {
	username = strings.TrimSpace(username)
	if username == "" || len(password) < 6 {
		return 0, errors.New("نام کاربری الزامی و رمز عبور باید حداقل ۶ کاراکتر باشد")
	}
	if len(password) > 72 {
		return 0, errors.New("رمز عبور نباید بیشتر از ۷۲ کاراکتر باشد")
	}
	r := normalizeAdminRole(role)
	if r == "superadmin" {
		botID = 0
	} else if botID <= 0 {
		return 0, errors.New("انتخاب ربات مجاز برای ادمین غیرکل الزامی است")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), 11)
	if err != nil {
		return 0, err
	}
	res, err := s.db.Exec("INSERT INTO admins(username, password_hash, role, bot_id, token_ver, created_at) VALUES(?,?,?,?,1,?)",
		username, string(hash), r, botID, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	id, _ := res.LastInsertId()
	if r != "superadmin" && botID > 0 {
		_, _ = s.db.Exec("INSERT OR IGNORE INTO bot_web_admins(bot_id, admin_id) VALUES(?,?)", botID, id)
	}
	return id, nil
}

func (s *Store) GetDefaultBotID() int64 {
	var id int64
	if err := s.db.QueryRow("SELECT id FROM bots ORDER BY id ASC LIMIT 1").Scan(&id); err == nil && id > 0 {
		return id
	}
	return 1
}

func (s *Store) GetAdminAllowedBotIDs(username string) []int64 {
	var admID, primaryBot int64
	var role string
	if err := s.db.QueryRow("SELECT id, role, bot_id FROM admins WHERE username=?", strings.TrimSpace(username)).Scan(&admID, &role, &primaryBot); err != nil {
		return nil
	}
	if role == "superadmin" {
		rows, err := s.db.Query("SELECT id FROM bots ORDER BY id ASC")
		if err != nil {
			return []int64{s.GetDefaultBotID()}
		}
		defer rows.Close()
		var all []int64
		for rows.Next() {
			var bid int64
			if rows.Scan(&bid) == nil {
				all = append(all, bid)
			}
		}
		return all
	}
	seen := map[int64]bool{}
	var out []int64
	if rows, err := s.db.Query("SELECT bwa.bot_id FROM bot_web_admins bwa INNER JOIN bots b ON b.id = bwa.bot_id WHERE bwa.admin_id=? ORDER BY bwa.bot_id ASC", admID); err == nil {
		defer rows.Close()
		for rows.Next() {
			var bid int64
			if rows.Scan(&bid) == nil && !seen[bid] {
				seen[bid] = true
				out = append(out, bid)
			}
		}
	}
	if len(out) == 0 && primaryBot > 0 {
		var exists int
		_ = s.db.QueryRow("SELECT COUNT(*) FROM bots WHERE id=?", primaryBot).Scan(&exists)
		if exists > 0 {
			out = append(out, primaryBot)
		}
	}
	return out
}

func (s *Store) CanAdminAccessBot(username string, botID int64) bool {
	for _, id := range s.GetAdminAllowedBotIDs(username) {
		if id == botID {
			return true
		}
	}
	return false
}

func (s *Store) VerifyAdmin(username, password string) (int, string, int64, bool) {
	var hash, role string
	var ver int
	var botID int64
	err := s.db.QueryRow("SELECT password_hash, role, bot_id, token_ver FROM admins WHERE username = ?", strings.TrimSpace(username)).Scan(&hash, &role, &botID, &ver)
	if err != nil {
		return 0, "", 0, false
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return 0, "", 0, false
	}
	role = strings.TrimSpace(role)
	if role == "" {
		return 0, "", 0, false
	}
	return ver, role, botID, true
}

func (s *Store) AdminTokenInfo(username string) (int, string, int64, bool) {
	var ver int
	var role string
	var botID int64
	err := s.db.QueryRow("SELECT token_ver, role, bot_id FROM admins WHERE username = ?", strings.TrimSpace(username)).Scan(&ver, &role, &botID)
	if err != nil {
		return 0, "", 0, false
	}
	role = strings.TrimSpace(role)
	if role == "" {
		return 0, "", 0, false
	}
	return ver, role, botID, true
}

// RevokeAdminSessions increments token_ver for username so all active web JWTs are immediately invalidated.
func (s *Store) RevokeAdminSessions(username string) error {
	_, err := s.db.Exec("UPDATE admins SET token_ver = token_ver + 1 WHERE username = ?", strings.TrimSpace(username))
	return err
}

func (s *Store) GetAdminRecoveryInfo(username string) (*WebAdmin, error) {
	var a WebAdmin
	var h1, h2 string
	err := s.db.QueryRow(`SELECT id, username, role, bot_id, COALESCE(recovery_email,''), COALESCE(recovery_tg_id,0), COALESCE(sec_q1,''), COALESCE(sec_q2,''), COALESCE(sec_a1_hash,''), COALESCE(sec_a2_hash,''), created_at FROM admins WHERE username=?`,
		strings.TrimSpace(username)).Scan(&a.ID, &a.Username, &a.Role, &a.BotID, &a.RecoveryEmail, &a.RecoveryTGID, &a.SecQ1, &a.SecQ2, &h1, &h2, &a.CreatedAt)
	if err != nil {
		return nil, err
	}
	a.HasSecQ = a.SecQ1 != "" && a.SecQ2 != "" && h1 != "" && h2 != ""
	return &a, nil
}

func (s *Store) UpdateAdminRecovery(username, email string, tgID int64, q1, a1, q2, a2 string) error {
	username = strings.TrimSpace(username)
	email = strings.TrimSpace(email)
	q1 = strings.TrimSpace(q1)
	q2 = strings.TrimSpace(q2)
	a1 = strings.ToLower(strings.TrimSpace(a1))
	a2 = strings.ToLower(strings.TrimSpace(a2))

	if a1 != "" && a2 != "" {
		if q1 == "" || q2 == "" {
			return errors.New("هر دو سوال امنیتی و پاسخ آن‌ها الزامی است")
		}
		h1, err := bcrypt.GenerateFromPassword([]byte(a1), 10)
		if err != nil {
			return err
		}
		h2, err := bcrypt.GenerateFromPassword([]byte(a2), 10)
		if err != nil {
			return err
		}
		_, err = s.db.Exec("UPDATE admins SET recovery_email=?, recovery_tg_id=?, sec_q1=?, sec_a1_hash=?, sec_q2=?, sec_a2_hash=? WHERE username=?",
			email, tgID, q1, string(h1), q2, string(h2), username)
		return err
	}
	_, err := s.db.Exec("UPDATE admins SET recovery_email=?, recovery_tg_id=? WHERE username=?", email, tgID, username)
	return err
}

func (s *Store) VerifyAdminSecurityAnswers(username, a1, a2 string) bool {
	var h1, h2 string
	err := s.db.QueryRow("SELECT COALESCE(sec_a1_hash,''), COALESCE(sec_a2_hash,'') FROM admins WHERE username=?", strings.TrimSpace(username)).Scan(&h1, &h2)
	if err != nil || h1 == "" || h2 == "" {
		return false
	}
	n1 := strings.ToLower(strings.TrimSpace(a1))
	n2 := strings.ToLower(strings.TrimSpace(a2))
	return bcrypt.CompareHashAndPassword([]byte(h1), []byte(n1)) == nil &&
		bcrypt.CompareHashAndPassword([]byte(h2), []byte(n2)) == nil
}

func (s *Store) ResetSuperAdminCredentialsCLI(newUser, newPass string) error {
	newUser = strings.TrimSpace(newUser)
	if newUser == "" || len(newPass) < 6 {
		return errors.New("username required and password must be at least 6 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPass), 11)
	if err != nil {
		return err
	}
	var id int64
	if err := s.db.QueryRow("SELECT id FROM admins WHERE role='superadmin' ORDER BY id ASC LIMIT 1").Scan(&id); err != nil {
		// No admin exists yet: create one
		_, err = s.db.Exec("INSERT INTO admins(username, password_hash, role, bot_id, token_ver, created_at) VALUES(?,?,'superadmin',0,1,?)",
			newUser, string(hash), time.Now().Unix())
		return err
	}
	_, err = s.db.Exec("UPDATE admins SET username=?, password_hash=?, token_ver=token_ver+1 WHERE id=?", newUser, string(hash), id)
	return err
}

func (s *Store) UpdateAdminPassword(username, newPass string) error {
	if len(newPass) < 6 {
		return errors.New("password must be at least 6 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(newPass), 11)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("UPDATE admins SET password_hash = ?, token_ver = token_ver + 1 WHERE username = ?", string(hash), username)
	return err
}

func (s *Store) ListWebAdmins() ([]WebAdmin, error) {
	rows, err := s.db.Query(`SELECT a.id, a.username, a.role, a.bot_id, COALESCE(b.name,''), a.created_at
		FROM admins a LEFT JOIN bots b ON b.id = a.bot_id ORDER BY a.id ASC`)
	if err != nil {
		return nil, err
	}
	out := []WebAdmin{}
	for rows.Next() {
		var a WebAdmin
		if rows.Scan(&a.ID, &a.Username, &a.Role, &a.BotID, &a.BotName, &a.CreatedAt) == nil {
			out = append(out, a)
		}
	}
	rows.Close()
	for i := range out {
		if out[i].Role != "superadmin" {
			if br, berr := s.db.Query("SELECT b.id, b.name FROM bot_web_admins bwa INNER JOIN bots b ON b.id=bwa.bot_id WHERE bwa.admin_id=? ORDER BY b.id ASC", out[i].ID); berr == nil {
				for br.Next() {
					var bid int64
					var bnm string
					if br.Scan(&bid, &bnm) == nil {
						out[i].BotIDs = append(out[i].BotIDs, bid)
						out[i].BotNames = append(out[i].BotNames, bnm)
					}
				}
				br.Close()
			}
		}
	}
	return out, nil
}

func (s *Store) UpdateWebAdmin(id int64, role string, botID int64, newPassword string) error {
	r := normalizeAdminRole(role)
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	var curRole string
	var curBotID int64
	if err := tx.QueryRow("SELECT role, bot_id FROM admins WHERE id=?", id).Scan(&curRole, &curBotID); err != nil {
		return err
	}
	if curRole == "superadmin" && r != "superadmin" {
		var cnt int
		_ = tx.QueryRow("SELECT COUNT(*) FROM admins WHERE role='superadmin'").Scan(&cnt)
		if cnt <= 1 {
			return errors.New("cannot downgrade the last superadmin")
		}
	}
	if r == "superadmin" {
		botID = 0
	}
	if strings.TrimSpace(newPassword) != "" {
		if len(newPassword) < 6 {
			return errors.New("password must be at least 6 characters")
		}
		if len(newPassword) > 72 {
			return errors.New("password must be at most 72 characters")
		}
		hash, err := bcrypt.GenerateFromPassword([]byte(newPassword), 11)
		if err != nil {
			return err
		}
		if _, err := tx.Exec("UPDATE admins SET role=?, bot_id=?, password_hash=?, token_ver=token_ver+1 WHERE id=?", r, botID, string(hash), id); err != nil {
			return err
		}
	} else {
		// Always bump token_ver on role/scope change so stale tokens cannot keep old permissions
		if _, err := tx.Exec("UPDATE admins SET role=?, bot_id=?, token_ver=token_ver+1 WHERE id=?", r, botID, id); err != nil {
			return err
		}
	}
	if r == "superadmin" {
		if _, err := tx.Exec("DELETE FROM bot_web_admins WHERE admin_id=?", id); err != nil {
			return err
		}
	} else if botID > 0 {
		if curRole == "superadmin" {
			if _, err := tx.Exec("DELETE FROM bot_web_admins WHERE admin_id=?", id); err != nil {
				return err
			}
		} else if curBotID > 0 && curBotID != botID {
			if _, err := tx.Exec("DELETE FROM bot_web_admins WHERE admin_id=? AND bot_id=?", id, curBotID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec("INSERT OR IGNORE INTO bot_web_admins(bot_id, admin_id) VALUES(?,?)", botID, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

func (s *Store) DeleteWebAdmin(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	var curRole string
	if err := tx.QueryRow("SELECT role FROM admins WHERE id=?", id).Scan(&curRole); err != nil {
		return err
	}
	if curRole == "superadmin" {
		var cnt int
		_ = tx.QueryRow("SELECT COUNT(*) FROM admins WHERE role='superadmin'").Scan(&cnt)
		if cnt <= 1 {
			return errors.New("cannot delete the last superadmin")
		}
	}
	for _, q := range []string{
		"DELETE FROM bot_web_admins WHERE admin_id=?",
		"UPDATE admin_bot_users SET web_admin_id=0 WHERE web_admin_id=?",
		"UPDATE bots SET owner_admin_id=0 WHERE owner_admin_id=?",
		"DELETE FROM admins WHERE id=?",
	} {
		if _, err := tx.Exec(q, id); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	committed = true
	return nil
}

// ── Telegram Admins (Per Bot) ──

func (s *Store) ListTGAdmins(botID int64) ([]TGAdmin, error) {
	botID = normBotID(botID)
	rows, err := s.db.Query("SELECT bot_id, telegram_id, name, super_admin, can_payments, can_orders, can_users, can_broadcast, enabled, created_at FROM bot_tg_admins WHERE bot_id=? ORDER BY super_admin DESC, created_at ASC", botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TGAdmin{}
	for rows.Next() {
		var a TGAdmin
		var sa, cp, co, cu, cb, en int
		if rows.Scan(&a.BotID, &a.TelegramID, &a.Name, &sa, &cp, &co, &cu, &cb, &en, &a.CreatedAt) == nil {
			a.SuperAdmin = sa == 1
			a.CanPayments = cp == 1
			a.CanOrders = co == 1
			a.CanUsers = cu == 1
			a.CanBroadcast = cb == 1
			a.Enabled = en == 1
			out = append(out, a)
		}
	}
	return out, nil
}

func (s *Store) GetTGAdmin(botID, tgID int64) (*TGAdmin, bool) {
	botID = normBotID(botID)
	var a TGAdmin
	var sa, cp, co, cu, cb, en int
	err := s.db.QueryRow("SELECT bot_id, telegram_id, name, super_admin, can_payments, can_orders, can_users, can_broadcast, enabled, created_at FROM bot_tg_admins WHERE bot_id=? AND telegram_id=?", botID, tgID).
		Scan(&a.BotID, &a.TelegramID, &a.Name, &sa, &cp, &co, &cu, &cb, &en, &a.CreatedAt)
	if err != nil {
		return nil, false
	}
	a.SuperAdmin = sa == 1
	a.CanPayments = cp == 1
	a.CanOrders = co == 1
	a.CanUsers = cu == 1
	a.CanBroadcast = cb == 1
	a.Enabled = en == 1
	return &a, true
}

func (s *Store) UpsertTGAdmin(botID int64, a TGAdmin) error {
	botID = normBotID(botID)
	if a.TelegramID <= 0 {
		return errors.New("valid numeric Telegram User ID is required")
	}
	if a.SuperAdmin {
		a.CanPayments, a.CanOrders, a.CanUsers, a.CanBroadcast = true, true, true, true
	}
	_, err := s.db.Exec(`INSERT INTO bot_tg_admins(bot_id, telegram_id, name, super_admin, can_payments, can_orders, can_users, can_broadcast, enabled, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?)
		ON CONFLICT(bot_id, telegram_id) DO UPDATE SET name=excluded.name, super_admin=excluded.super_admin, can_payments=excluded.can_payments, can_orders=excluded.can_orders, can_users=excluded.can_users, can_broadcast=excluded.can_broadcast, enabled=excluded.enabled`,
		botID, a.TelegramID, strings.TrimSpace(a.Name), b2i(a.SuperAdmin), b2i(a.CanPayments), b2i(a.CanOrders), b2i(a.CanUsers), b2i(a.CanBroadcast), b2i(a.Enabled), time.Now().Unix())
	return err
}

func (s *Store) DeleteTGAdmin(botID, tgID int64) error {
	_, err := s.db.Exec("DELETE FROM bot_tg_admins WHERE bot_id=? AND telegram_id=?", normBotID(botID), tgID)
	return err
}

// ── Settings (Per-Bot + Master Default Compatibility) ──

func (s *Store) GetSettingRaw(k string) string {
	var v string
	_ = s.db.QueryRow("SELECT v FROM settings WHERE k = ?", k).Scan(&v)
	return v
}

func (s *Store) SetSettingRaw(k, v string) error {
	_, err := s.db.Exec("INSERT INTO settings(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v", k, v)
	return err
}

func defaultSettings() Settings {
	return Settings{
		BrandName:             "MBot Store",
		Language:              "fa",
		AdminBotEnabled:       BoolPtr(true),
		AdminBotAutoOpen:      BoolPtr(true),
		AdminBotWelcome:       "<b>⚙️ ربات مدیریت {brand}</b>\n────────────────────\n▪ ادمین: <b>{name}</b>\n▪ از دکمه‌های زیر برای استعلام لینک، ساخت یوزر، ویرایش حجم و زمان یا مدیریت سرورها استفاده کنید:",
		MenuMode:              "reply",
		MenuLayout:            "hero3",
		InputPlaceholder:      "از منوی زیر انتخاب کنید...",
		ColoredButtons:        BoolPtr(true),
		WelcomeText:           "<b>{brand}</b>\n────────────────────\n▪ سلام <b>{name}</b> عزیز، خوش آمدید!\n▪ شناسه کاربری: <code>{id}</code>\n▪ موجودی کیف پول: <b>{balance} تومان</b>\n\nاز منوی زیر بخش مورد نظر را انتخاب کنید:",
		ProfileText:           "📉 <b>اطلاعات حساب شما</b>\n\n🧾 شناسه کاربری: <code>{id}</code>\n💰 موجودی: <b>{balance} تومان</b>\n👥 زیرمجموعه‌ها: <b>{referrals}</b>\n📦 سرویس‌های فعال: <b>{active_services}</b>",
		MsgFrameStyle:         "minimal",
		MsgBullet:             "▪",
		MsgHeaderIcon:         "◆",
		MsgEffectOrder:        "5046509860389126442",
		MsgEffectWheel:        "5046509860389126442",
		TypingAnim:            BoolPtr(true),
		HelpText:              "<b>◎ راهنمای اتصال</b>\n────────────────────\n۱. لینک اشتراک (Subscription) خود را از بخش «سرویس‌های من» کپی کنید.\n۲. در اپلیکیشن v2rayNG (اندروید)، Streisand / V2Box (آیفون) یا Hiddify (ویندوز/مک) گزینه Import from Clipboard را بزنید.\n۳. اشتراک را Update کرده و متصل شوید.",
		RulesText:             "<b>▪ قوانین و شرایط استفاده</b>\n────────────────────\n۱. استفاده از سرویس‌ها صرفاً برای دسترسی آزاد به اینترنت مجاز است.\n۲. مسئولیت نگهداری از لینک اشتراک بر عهده کاربر است.\n۳. در صورت بروز مشکل، از بخش پشتیبانی تیکت ثبت کنید.",
		MaintenanceText:       "▪ ربات در حال بروزرسانی و نگهداری فنی است. لطفاً چند دقیقه دیگر دوباره تلاش کنید.",
		QRTemplate:            "cyber_dark",
		QRPosition:            "center",
		TutorialAndroid:       "<b>▪ آموزش اتصال در اندروید (v2rayNG / Hiddify)</b>\n۱. اپلیکیشن v2rayNG یا Hiddify را نصب کنید.\n۲. لینک اشتراک را کپی کنید یا دکمه «افزودن سریع به برنامه» را بزنید.\n۳. در برنامه روی + و Import from Clipboard بزنید و متصل شوید.",
		TutorialIOS:           "<b>▪ آموزش اتصال در آیفون (Streisand / V2Box / Happ)</b>\n۱. یکی از برنامه‌های Streisand، V2Box یا Happ را از اپ‌استور نصب کنید.\n۲. دکمه «افزودن سریع به برنامه» را بزنید یا لینک اشتراک را در بخش Subscription وارد کنید.",
		TutorialWindows:       "<b>▪ آموزش اتصال در ویندوز (Hiddify / v2rayN)</b>\n۱. برنامه Hiddify Next را نصب کنید.\n۲. لینک اشتراک را کپی کرده و در برنامه New Profile → Add from Clipboard را بزنید.",
		TutorialMac:           "<b>▪ آموزش اتصال در مک‌او‌اس (Hiddify / V2Box)</b>\n۱. برنامه Hiddify یا V2Box را نصب کرده و لینک اشتراک را Import کنید.",
		InviteText:            "<b>📨 دعوت از دوستان به {brand}</b>\n────────────────────\nاین پیام را برای دوستانتان فوروارد کنید! با هر عضویت و خرید آن‌ها، <b>{percent}% پورسانت</b> به کیف پول شما اضافه می‌شود.\n\n▪ لینک اختصاصی دعوت شما (برای کپی لمس کنید):\n<code>{link}</code>",
		InviteShareText:       "سرویس پرسرعت و پایدار VPN با تحویل آنی در {brand}! با لینک من عضو شو:",
		WheelCooldownHours:    24,
		WheelPrizesText:       "پوچ (شانس مجدد فردا)|0|45\n۵٬۰۰۰ تومان شارژ کیف پول|5000|30\n۱۰٬۰۰۰ تومان شارژ کیف پول|10000|15\n۲۵٬۰۰۰ تومان شارژ کیف پول|25000|8\n۵۰٬۰۰۰ تومان جایزه ویژه|50000|2",
		BtnWheel:              "✦ گردونه شانس",
		BtnWheelStyle:         "primary",
		QuickAppEnabled:       BoolPtr(true),
		QuickAppText:          "برنامه نصب‌شده روی گوشی یا کامپیوتر خود را انتخاب کنید تا تمام سرورهای سرویس شما با یک کلیک و بدون کپی کردن دستی وارد برنامه شوند:",
		QuickAppV2rayNG:       BoolPtr(true),
		QuickAppHiddify:       BoolPtr(true),
		QuickAppStreisand:     BoolPtr(true),
		QuickAppV2Box:         BoolPtr(true),
		QuickAppHapp:          BoolPtr(true),
		QuickAppIncy:          BoolPtr(true),
		QuickAppNPV:           BoolPtr(true),
		QuickAppV2rayTun:      BoolPtr(true),
		QRSizePct:             56,
		QRPadding:             18,
		ClientCreateMode:      "auto",
		UsernamePattern:       "prefix_uid_rand",
		UsernamePrefix:        "mb",
		UsernameSuffix:        "",
		UsernameSep:           "_",
		UsernameRandLen:       4,
		UsernameRandType:      "hex",
		UsernameTemplate:      "{prefix}_{user}_{rand}",
		AdminCreateMode:       "ask_or_auto",
		AdminUsernamePattern:  "prefix_rand",
		AdminUsernamePrefix:   "adm",
		AdminUsernameSuffix:   "",
		AdminUsernameSep:      "_",
		AdminUsernameRandLen:  4,
		AdminUsernameRandType: "hex",
		AdminUsernameTemplate: "{prefix}_{admin}_{rand}",
		PricePerGBIRR:         5000,
		PricePerDayIRR:        2000,
		MinCustomGB:           5,
		MaxCustomGB:           500,
		MinCustomDays:         7,
		MaxCustomDays:         365,
		DefaultIPLimit:        2,
		TrafficResetPolicy:    "never",
		ConfigDeliveryMode:    "sub_only",
		ClientCanRenew:        BoolPtr(true),
		ClientCanAddVolume:    BoolPtr(true),
		ClientCanAddTime:      BoolPtr(true),
		ClientCanRevokeSub:    BoolPtr(true),
		ClientCanResetTraffic: BoolPtr(false),
		ClientCanViewConfigs:   BoolPtr(true),
		ClientCanDeleteService: BoolPtr(true),
		BtnShop:               "◆ خرید سرویس / محصول",
		BtnOrders:             "▪ سرویس‌های من",
		BtnWallet:             "◈ کیف پول و شارژ",
		BtnTrial:              "▸ اکانت تست رایگان",
		BtnReferral:           "◎ دعوت دوستان و درآمد",
		BtnSupport:            "≡ پشتیبانی و تیکت",
		BtnHelp:               "▫ راهنمای اتصال",
		BtnShopStyle:          "primary",
		BtnWalletStyle:        "success",
		BtnTrialStyle:         "success",
		BtnAdminStyle:         "danger",
		ShowShop:              BoolPtr(true),
		ShowOrders:            BoolPtr(true),
		ShowWallet:            BoolPtr(true),
		ShowSupport:           BoolPtr(true),
		ShowHelp:              BoolPtr(true),
		ShowCoupons:           BoolPtr(true),
		ShowLang:              BoolPtr(false),
		TrialTrafficMB:        500,
		TrialHours:            24,
		TrialMaxPerUsr:        1,
		ReferralPercent:       10,
		AlertServerHealth:     true,
		AlertExpiry24h:        true,
		CardEnabled:           true,
		CryptoPayCurrency:     "usdttrc20",
		ManualCryptoNetwork:   "TRC20",
		USDToIRRRate:          75000,
		SocksProxy:            "127.0.0.1:10808",
		UseProxyTelegram:      true,
		UseProxyGitHub:        true,
		UpdaterRepo:           "htzserv/MBot",
	}
}

func normalizeSettings(st *Settings) {
	if st.UpdaterRepo == "" {
		st.UpdaterRepo = "htzserv/MBot"
	}
	if st.USDToIRRRate <= 0 {
		st.USDToIRRRate = 75000
	}
	if st.Language != "en" && st.Language != "fa" {
		st.Language = "fa"
	}
	if st.MenuMode != "reply" && st.MenuMode != "hybrid" {
		st.MenuMode = "inline"
	}
	if st.MenuLayout != "grid2" && st.MenuLayout != "grid3" && st.MenuLayout != "hero2" && st.MenuLayout != "hero3" {
		st.MenuLayout = "hero3"
	}
	if st.ColoredButtons == nil {
		st.ColoredButtons = BoolPtr(true)
	}
	switch st.MsgFrameStyle {
	case "minimal", "double", "boxed", "blockquote", "expandable", "dotted":
	default:
		st.MsgFrameStyle = "minimal"
	}
	if strings.TrimSpace(st.MsgBullet) == "" {
		st.MsgBullet = "▪"
	}
	if strings.TrimSpace(st.MsgHeaderIcon) == "" {
		st.MsgHeaderIcon = "◆"
	}
	if st.TypingAnim == nil {
		st.TypingAnim = BoolPtr(true)
	}
	if st.AdminBotEnabled == nil {
		st.AdminBotEnabled = BoolPtr(true)
	}
	if st.AdminBotAutoOpen == nil {
		st.AdminBotAutoOpen = BoolPtr(true)
	}
	if strings.TrimSpace(st.AdminBotWelcome) == "" {
		st.AdminBotWelcome = "<b>⚙️ ربات مدیریت {brand}</b>\n────────────────────\n▪ ادمین: <b>{name}</b>\n▪ بخش مورد نظر را از منوی مدیریت انتخاب کنید:"
	}
	if st.QRPosition != "top" && st.QRPosition != "bottom" {
		st.QRPosition = "center"
	}
	if st.QRSizePct < 30 || st.QRSizePct > 82 {
		st.QRSizePct = 56
	}
	if st.QRPadding < 8 || st.QRPadding > 44 {
		st.QRPadding = 18
	}
	switch st.UsernamePattern {
	case "prefix_uid_rand", "prefix_rand", "prefix_seq", "tg_user_seq", "custom_user", "custom_user_rand", "custom_tpl":
	default:
		st.UsernamePattern = "prefix_uid_rand"
	}
	if st.CardSupportApprove == nil {
		st.CardSupportApprove = BoolPtr(true)
	}
	if strings.TrimSpace(st.MLicenseProduct) == "" {
		st.MLicenseProduct = "mbot"
	}
	if strings.TrimSpace(st.UsernamePrefix) == "" {
		st.UsernamePrefix = "mb"
	}
	if st.PricePerGBIRR <= 0 {
		st.PricePerGBIRR = 5000
	}
	if st.PricePerDayIRR <= 0 {
		st.PricePerDayIRR = 2000
	}
	if st.MinCustomGB <= 0 {
		st.MinCustomGB = 5
	}
	if st.MaxCustomGB < st.MinCustomGB {
		st.MaxCustomGB = 500
	}
	if st.MinCustomDays <= 0 {
		st.MinCustomDays = 7
	}
	if st.MaxCustomDays < st.MinCustomDays {
		st.MaxCustomDays = 365
	}
	switch st.TrafficResetPolicy {
	case "never", "daily", "weekly", "monthly":
	default:
		st.TrafficResetPolicy = "never"
	}
	switch st.ConfigDeliveryMode {
	case "sub_only", "configs_only", "both":
	default:
		st.ConfigDeliveryMode = "sub_only"
	}
	if st.ClientCanRenew == nil {
		st.ClientCanRenew = BoolPtr(true)
	}
	if st.ClientCanAddVolume == nil {
		st.ClientCanAddVolume = BoolPtr(true)
	}
	if st.ClientCanAddTime == nil {
		st.ClientCanAddTime = BoolPtr(true)
	}
	if st.ClientCanRevokeSub == nil {
		st.ClientCanRevokeSub = BoolPtr(true)
	}
	if st.ClientCanResetTraffic == nil {
		st.ClientCanResetTraffic = BoolPtr(false)
	}
	if st.ClientCanViewConfigs == nil {
		st.ClientCanViewConfigs = BoolPtr(true)
	}
	if st.ClientCanDeleteService == nil {
		st.ClientCanDeleteService = BoolPtr(true)
	}
	if st.QRTemplate == "" {
		st.QRTemplate = "cyber_dark"
	}
	if st.WheelCooldownHours <= 0 {
		st.WheelCooldownHours = 24
	}
	if st.WheelEveryPurchases <= 0 {
		st.WheelEveryPurchases = 2
	}
	if strings.TrimSpace(st.BtnWheel) == "" {
		st.BtnWheel = "✦ گردونه شانس"
	}
	if st.QuickAppEnabled == nil { st.QuickAppEnabled = BoolPtr(true) }
	if st.QuickAppV2rayNG == nil { st.QuickAppV2rayNG = BoolPtr(true) }
	if st.QuickAppHiddify == nil { st.QuickAppHiddify = BoolPtr(true) }
	if st.QuickAppStreisand == nil { st.QuickAppStreisand = BoolPtr(true) }
	if st.QuickAppV2Box == nil { st.QuickAppV2Box = BoolPtr(true) }
	if st.QuickAppHapp == nil { st.QuickAppHapp = BoolPtr(true) }
	if st.QuickAppIncy == nil { st.QuickAppIncy = BoolPtr(true) }
	if st.QuickAppNPV == nil { st.QuickAppNPV = BoolPtr(true) }
	if st.QuickAppV2rayTun == nil { st.QuickAppV2rayTun = BoolPtr(true) }
	if st.TrialMaxPerUsr <= 0 {
		st.TrialMaxPerUsr = 1
	}
	if st.TrialTrafficMB <= 0 {
		st.TrialTrafficMB = 500
	}
	if st.TrialHours <= 0 {
		st.TrialHours = 24
	}
	if st.BtnShop == "" {
		st.BtnShop = "◆ خرید سرویس / محصول"
	}
	if st.BtnOrders == "" {
		st.BtnOrders = "▪ سرویس‌های من"
	}
	if st.BtnWallet == "" {
		st.BtnWallet = "◈ کیف پول و شارژ"
	}
	if st.BtnTrial == "" {
		st.BtnTrial = "▸ اکانت تست رایگان"
	}
	if st.BtnReferral == "" {
		st.BtnReferral = "◎ دعوت دوستان و درآمد"
	}
	if st.BtnSupport == "" {
		st.BtnSupport = "≡ پشتیبانی و تیکت"
	}
	if st.BtnHelp == "" {
		st.BtnHelp = "▫ راهنمای اتصال"
	}
	if st.ShowShop == nil {
		st.ShowShop = BoolPtr(true)
	}
	if st.ShowOrders == nil {
		st.ShowOrders = BoolPtr(true)
	}
	if st.ShowWallet == nil {
		st.ShowWallet = BoolPtr(true)
	}
	if st.ShowSupport == nil {
		st.ShowSupport = BoolPtr(true)
	}
	if st.ShowHelp == nil {
		st.ShowHelp = BoolPtr(true)
	}
	if st.ShowCoupons == nil {
		st.ShowCoupons = BoolPtr(true)
	}
	if st.ShowLang == nil {
		st.ShowLang = BoolPtr(false)
	}
	if strings.TrimSpace(st.ProfileText) == "" {
		st.ProfileText = "📉 <b>اطلاعات حساب شما</b>\n\n🧾 شناسه کاربری: <code>{id}</code>\n💰 موجودی: <b>{balance} تومان</b>\n👥 زیرمجموعه‌ها: <b>{referrals}</b>\n📦 سرویس‌های فعال: <b>{active_services}</b>"
	}
	if len(st.MenuButtons) == 0 {
		st.MenuButtons = buildDefaultMenuButtons(st)
	}
	if len(st.BotCommands) == 0 {
		st.BotCommands = DefaultBotCommands()
	}
	if len(st.AdminBotButtons) == 0 {
		st.AdminBotButtons = DefaultAdminBotButtons()
	}
}

func DefaultAdminBotButtons() []MenuButton {
	return []MenuButton{
		{ID: "ab_miniapp", Label: "مینی‌اپ مدیریت ادمین", Icon: "📱", ShowIcon: true, Action: "ab_miniapp", Color: "primary", FullWidth: true, Enabled: true},
		{ID: "ab_search", Label: "جستجو / استعلام لینک و کاربر", Icon: "🔍", ShowIcon: true, Action: "ab_search", Color: "primary", FullWidth: true, Enabled: true},
		{ID: "ab_create", Label: "ساخت یوزر سریع", Icon: "➕", ShowIcon: true, Action: "ab_create", Color: "success", Enabled: true},
		{ID: "ab_clone", Label: "ساخت / کلون از لینک", Icon: "🔗", ShowIcon: true, Action: "ab_clone", Color: "primary", Enabled: true},
		{ID: "ab_list", Label: "همه کاربران پنل 3X-UI", Icon: "📋", ShowIcon: true, Action: "ab_list", Enabled: true},
		{ID: "ab_tutorials", Label: "مدیریت آموزش‌ها", Icon: "📚", ShowIcon: true, Action: "ab_tutorials", Color: "primary", Enabled: true},
		{ID: "ab_credit", Label: "افزایش اعتبار مشتریان", Icon: "💰", ShowIcon: true, Action: "ab_credit", Color: "success", Enabled: true},
		{ID: "ab_payments", Label: "تراکنش‌ها و فیش‌ها", Icon: "💳", ShowIcon: true, Action: "ab_payments", Enabled: true},
		{ID: "ab_mystats", Label: "عملکرد ۷ روزه من", Icon: "📈", ShowIcon: true, Action: "ab_mystats", Enabled: true},
		{ID: "ab_stats", Label: "وضعیت سرورها", Icon: "📊", ShowIcon: true, Action: "ab_stats", Enabled: true},
		{ID: "ab_settings", Label: "تنظیمات ربات‌ها", Icon: "⚙️", ShowIcon: true, Action: "ab_settings", Color: "primary", Enabled: true},
		{ID: "ab_backup", Label: "بکاپ فوری (.zip)", Icon: "💾", ShowIcon: true, Action: "ab_backup", AdminOnly: true, Enabled: true},
		{ID: "ab_lang", Label: "تغییر زبان / Language", Icon: "🌐", ShowIcon: true, Action: "ab_lang", FullWidth: true, Enabled: true},
	}
}

// DefaultLiteFeatures returns the base capabilities enabled in Lite Bot mode
// (Persian-only, Service Purchase + Service Lookup/Inquiry).
func DefaultLiteFeatures() []string {
	return []string{"shop", "lookup"}
}

func DefaultBotCommands() []BotCommandItem {
	return []BotCommandItem{
		{Command: "start", Description: "منوی اصلی فروشگاه"},
		{Command: "shop", Description: "خرید سرویس و محصولات"},
		{Command: "orders", Description: "سرویس‌ها و سفارش‌های من"},
		{Command: "wallet", Description: "کیف پول و شارژ حساب"},
		{Command: "profile", Description: "اطلاعات حساب کاربری"},
		{Command: "quickapp", Description: "افزودن سریع سرورها به برنامه"},
		{Command: "tutorial", Description: "آموزش اتصال"},
		{Command: "invite", Description: "دعوت از دیگران"},
		{Command: "referral", Description: "زیرمجموعه‌گیری و درآمد"},
		{Command: "wheel", Description: "گردونه شانس"},
		{Command: "rules", Description: "قوانین و شرایط استفاده"},
		{Command: "welcome", Description: "پیام خوش‌آمدگویی"},
	}
}

func stripLeadingSymbol(s string) string {
	s = strings.TrimSpace(s)
	for _, pfx := range []string{"◆ ", "▪ ", "◈ ", "▸ ", "◎ ", "✦ ", "≡ ", "▫ "} {
		if strings.HasPrefix(s, pfx) {
			return strings.TrimSpace(strings.TrimPrefix(s, pfx))
		}
	}
	return s
}

func buildDefaultMenuButtons(st *Settings) []MenuButton {
	btns := []MenuButton{
		{ID: "btn_shop", Label: stripLeadingSymbol(st.BtnShop), Icon: "🛒", ShowIcon: true, Color: st.BtnShopStyle, Action: "shop", FullWidth: true, Enabled: BoolVal(st.ShowShop, true)},
		{ID: "btn_orders", Label: stripLeadingSymbol(st.BtnOrders), Icon: "📦", ShowIcon: true, Color: st.BtnOrdersStyle, Action: "orders", Enabled: BoolVal(st.ShowOrders, true)},
		{ID: "btn_wallet", Label: stripLeadingSymbol(st.BtnWallet), Icon: "💳", ShowIcon: true, Color: st.BtnWalletStyle, Action: "wallet", Enabled: BoolVal(st.ShowWallet, true)},
		{ID: "btn_profile", Label: "اطلاعات کاربر", Icon: "📉", ShowIcon: true, Color: "cyan", Action: "profile", Enabled: true},
		{ID: "btn_card_topup", Label: "افزایش با کارت به کارت", Icon: "🏦", ShowIcon: true, Color: "success", Action: "topup_card", Enabled: st.CardEnabled},
		{ID: "btn_quickapp", Label: "افزودن سریع به برنامه", Icon: "📲", ShowIcon: true, Color: "cyan", Action: "quick_app", Enabled: BoolVal(st.QuickAppEnabled, true)},
		{ID: "btn_help", Label: stripLeadingSymbol(st.BtnHelp), Icon: "📘", ShowIcon: true, Color: st.BtnHelpStyle, Action: "help", Enabled: BoolVal(st.ShowHelp, true)},
		{ID: "btn_invite", Label: "دعوت از دیگران", Icon: "📨", ShowIcon: true, Color: "purple", Action: "invite", Enabled: true},
		{ID: "btn_ref", Label: "زیرمجموعه‌گیری", Icon: "👥", ShowIcon: true, Color: st.BtnReferralStyle, Action: "referral", Enabled: st.ReferralEnabled},
		{ID: "btn_wheel", Label: stripLeadingSymbol(st.BtnWheel), Icon: "🎡", ShowIcon: true, Color: st.BtnWheelStyle, Action: "wheel", Enabled: st.WheelEnabled},
		{ID: "btn_trial", Label: stripLeadingSymbol(st.BtnTrial), Icon: "⚡", ShowIcon: true, Color: st.BtnTrialStyle, Action: "trial", Enabled: st.TrialEnabled},
		{ID: "btn_welcome", Label: "خوش‌آمدگویی", Icon: "👋", ShowIcon: true, Color: "", Action: "welcome", Enabled: true},
		{ID: "btn_rules", Label: "قوانین", Icon: "📜", ShowIcon: true, Color: "", Action: "rules", Enabled: true},
		{ID: "btn_support", Label: stripLeadingSymbol(st.BtnSupport), Icon: "💬", ShowIcon: true, Color: st.BtnSupportStyle, Action: "support", Enabled: BoolVal(st.ShowSupport, true)},
		{ID: "btn_agent", Label: "نماینده هستم", Icon: "", ShowIcon: false, Color: "purple", Action: "agent", Enabled: true},
	}
	for i, cb := range st.CustomButtons {
		if strings.TrimSpace(cb.Label) == "" {
			continue
		}
		act := "custom_text"
		if cb.Kind == "url" {
			act = "custom_url"
		}
		btns = append(btns, MenuButton{
			ID: fmt.Sprintf("btn_c_%d", i+1), Label: strings.TrimSpace(cb.Label),
			Icon: "🔗", ShowIcon: false, Color: cb.Style, Action: act, Payload: cb.Value, Enabled: true,
		})
	}
	return btns
}

func (s *Store) GetSettings() Settings {
	return s.GetBotSettings(1)
}

func (s *Store) SaveSettings(st Settings) error {
	return s.SaveBotSettings(1, st)
}

func (s *Store) GetBotSettings(botID int64) Settings {
	botID = normBotID(botID)
	st := defaultSettings()
	var enc, tokEnc, name string
	var en int
	decryptFailed := false
	err := s.db.QueryRow("SELECT name, bot_token_enc, enabled, settings_enc FROM bots WHERE id=?", botID).Scan(&name, &tokEnc, &en, &enc)
	if err == nil {
		if enc != "" {
			if dec, ok := s.DecryptStrict(enc); ok {
				_ = json.Unmarshal([]byte(dec), &st)
			} else {
				decryptFailed = true
				log.Printf("[db] WARNING: failed to decrypt settings_enc for bot #%d (key mismatch?); refusing to overwrite", botID)
			}
		}
		if tok, ok := s.DecryptStrict(tokEnc); ok && tok != "" {
			st.BotToken = tok
		}
		st.BotEnabled = en == 1
		if st.BrandName == "" && name != "" {
			st.BrandName = name
		}
	} else if botID == 1 {
		if raw := s.GetSettingRaw("app_settings_json"); raw != "" {
			if dec, ok := s.DecryptStrict(raw); ok {
				_ = json.Unmarshal([]byte(dec), &st)
			} else {
				decryptFailed = true
			}
		}
	}
	if st.SMSWebhookKey == "" && !decryptFailed {
		func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			var enc2, tok2 string
			var en2 int
			if qerr := s.db.QueryRow("SELECT bot_token_enc, enabled, settings_enc FROM bots WHERE id=?", botID).Scan(&tok2, &en2, &enc2); qerr != nil {
				return
			}
			cur := defaultSettings()
			if enc2 != "" {
				dec2, ok := s.DecryptStrict(enc2)
				if !ok {
					return
				}
				if json.Unmarshal([]byte(dec2), &cur) != nil {
					return
				}
			}
			if tok, ok := s.DecryptStrict(tok2); ok && tok != "" {
				cur.BotToken = tok
			}
			cur.BotEnabled = en2 == 1
			if cur.SMSWebhookKey != "" {
				st.SMSWebhookKey = cur.SMSWebhookKey
				return
			}
			b := make([]byte, 16)
			if _, rerr := io.ReadFull(rand.Reader, b); rerr != nil {
				return
			}
			cur.SMSWebhookKey = hex.EncodeToString(b)
			if s.saveBotSettingsLocked(botID, cur) == nil {
				st = cur
			}
		}()
	}
	normalizeSettings(&st)
	return st
}

func (s *Store) saveBotSettingsLocked(botID int64, st Settings) error {
	botID = normBotID(botID)
	normalizeSettings(&st)
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	enc := s.Encrypt(string(b))
	if enc == "" {
		return errors.New("failed to encrypt bot settings")
	}
	tokEnc := ""
	if tok := strings.TrimSpace(st.BotToken); tok != "" {
		tokEnc = s.Encrypt(tok)
		if tokEnc == "" {
			return errors.New("failed to encrypt bot token")
		}
	}
	if botID == 1 {
		_ = s.SetSettingRaw("app_settings_json", enc)
	}
	_, err = s.db.Exec("UPDATE bots SET bot_token_enc=?, enabled=?, settings_enc=? WHERE id=?",
		tokEnc, b2i(st.BotEnabled), enc, botID)
	return err
}

func (s *Store) SaveBotSettings(botID int64, st Settings) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.saveBotSettingsLocked(botID, st)
}

// ── 3X-UI Servers (Isolated by bot_id) ──

func normAuthMode(m string) string {
	switch strings.ToLower(strings.TrimSpace(m)) {
	case "token", "password", "auto":
		return strings.ToLower(strings.TrimSpace(m))
	default:
		return "auto"
	}
}

func (s *Store) ListServers(botID int64, withSecrets bool) ([]Server3XUI, error) {
	q := `SELECT id, bot_id, name, panel_url, sub_base_url, auth_mode, username, password_enc, api_token_enc, inbounds_json, show_qr, show_details, show_link, show_flags, enabled, status, last_error, last_checked_at, created_at FROM servers_3xui`
	var args []any
	if botID > 0 {
		q += " WHERE bot_id = ?"
		args = append(args, botID)
	}
	q += " ORDER BY id DESC"
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Server3XUI{}
	for rows.Next() {
		var r Server3XUI
		var en, sQR, sDet, sLnk, sFlg int
		var pEnc, tEnc string
		if err := rows.Scan(&r.ID, &r.BotID, &r.Name, &r.PanelURL, &r.SubBaseURL, &r.AuthMode, &r.Username, &pEnc, &tEnc, &r.InboundsJSON, &sQR, &sDet, &sLnk, &sFlg, &en, &r.Status, &r.LastError, &r.LastCheckedAt, &r.CreatedAt); err != nil {
			continue
		}
		r.AuthMode = normAuthMode(r.AuthMode)
		r.ShowQR = sQR == 1
		r.ShowDetails = sDet == 1
		r.ShowLink = sLnk == 1
		r.ShowFlags = sFlg == 1
		r.Enabled = en == 1
		if withSecrets {
			r.Password = s.Decrypt(pEnc)
			r.APIToken = s.Decrypt(tEnc)
		}
		out = append(out, r)
	}
	return out, nil
}

func (s *Store) GetServer(id int64, withSecrets bool) (*Server3XUI, error) {
	var r Server3XUI
	var en, sQR, sDet, sLnk, sFlg int
	var pEnc, tEnc string
	err := s.db.QueryRow(`SELECT id, bot_id, name, panel_url, sub_base_url, auth_mode, username, password_enc, api_token_enc, inbounds_json, show_qr, show_details, show_link, show_flags, enabled, status, last_error, last_checked_at, created_at FROM servers_3xui WHERE id = ?`, id).
		Scan(&r.ID, &r.BotID, &r.Name, &r.PanelURL, &r.SubBaseURL, &r.AuthMode, &r.Username, &pEnc, &tEnc, &r.InboundsJSON, &sQR, &sDet, &sLnk, &sFlg, &en, &r.Status, &r.LastError, &r.LastCheckedAt, &r.CreatedAt)
	if err != nil {
		return nil, err
	}
	r.AuthMode = normAuthMode(r.AuthMode)
	r.ShowQR = sQR == 1
	r.ShowDetails = sDet == 1
	r.ShowLink = sLnk == 1
	r.ShowFlags = sFlg == 1
	r.Enabled = en == 1
	if withSecrets {
		r.Password = s.Decrypt(pEnc)
		r.APIToken = s.Decrypt(tEnc)
	}
	return &r, nil
}

func (s *Store) AddServer(srv *Server3XUI) (int64, error) {
	now := time.Now().Unix()
	srv.BotID = normBotID(srv.BotID)
	res, err := s.db.Exec(`INSERT INTO servers_3xui(bot_id, name, panel_url, sub_base_url, auth_mode, username, password_enc, api_token_enc, inbounds_json, show_qr, show_details, show_link, show_flags, enabled, status, last_error, last_checked_at, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		srv.BotID, srv.Name, strings.TrimRight(srv.PanelURL, "/"), strings.TrimRight(srv.SubBaseURL, "/"),
		normAuthMode(srv.AuthMode), srv.Username, s.Encrypt(srv.Password), s.Encrypt(srv.APIToken),
		srv.InboundsJSON, b2i(srv.ShowQR), b2i(srv.ShowDetails), b2i(srv.ShowLink), b2i(srv.ShowFlags),
		b2i(srv.Enabled), srv.Status, srv.LastError, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateServer(srv *Server3XUI) error {
	setCols := []string{
		"name=?", "panel_url=?", "sub_base_url=?", "auth_mode=?", "username=?",
		"inbounds_json=?", "show_qr=?", "show_details=?", "show_link=?", "show_flags=?", "enabled=?",
	}
	args := []any{
		srv.Name, strings.TrimRight(srv.PanelURL, "/"), strings.TrimRight(srv.SubBaseURL, "/"),
		normAuthMode(srv.AuthMode), srv.Username,
		srv.InboundsJSON, b2i(srv.ShowQR), b2i(srv.ShowDetails), b2i(srv.ShowLink), b2i(srv.ShowFlags), b2i(srv.Enabled),
	}
	if srv.Password != "" {
		setCols = append(setCols, "password_enc=?")
		args = append(args, s.Encrypt(srv.Password))
	}
	if srv.APIToken != "" {
		setCols = append(setCols, "api_token_enc=?")
		args = append(args, s.Encrypt(srv.APIToken))
	}
	if srv.BotID > 0 {
		args = append(args, srv.ID, srv.BotID)
		_, err := s.db.Exec("UPDATE servers_3xui SET "+strings.Join(setCols, ", ")+" WHERE id=? AND bot_id=?", args...)
		return err
	}
	args = append(args, srv.ID)
	_, err := s.db.Exec("UPDATE servers_3xui SET "+strings.Join(setCols, ", ")+" WHERE id=?", args...)
	return err
}

func (s *Store) UpdateServerStatus(id int64, status, lastErr string) error {
	_, err := s.db.Exec(`UPDATE servers_3xui SET status=?, last_error=?, last_checked_at=? WHERE id=?`, status, lastErr, time.Now().Unix(), id)
	return err
}

func (s *Store) ToggleServer(id int64) (bool, error) {
	srv, err := s.GetServer(id, false)
	if err != nil {
		return false, err
	}
	next := !srv.Enabled
	_, err = s.db.Exec("UPDATE servers_3xui SET enabled=? WHERE id=?", b2i(next), id)
	return next, err
}

func (s *Store) DeleteServer(id int64) error {
	_, err := s.db.Exec("DELETE FROM servers_3xui WHERE id=?", id)
	return err
}

// ── Categories (Isolated by bot_id) ──

func (s *Store) ListCategories(botID int64, onlyEnabled bool) ([]Category, error) {
	botID = normBotID(botID)
	q := "SELECT id, bot_id, name, description, COALESCE(custom_emoji_id,''), sort_order, enabled, created_at FROM categories WHERE bot_id = ?"
	if onlyEnabled {
		q += " AND enabled = 1"
	}
	q += " ORDER BY sort_order ASC, id ASC"
	rows, err := s.db.Query(q, botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Category{}
	for rows.Next() {
		var c Category
		var en int
		if rows.Scan(&c.ID, &c.BotID, &c.Name, &c.Description, &c.CustomEmojiID, &c.SortOrder, &en, &c.CreatedAt) == nil {
			c.Enabled = en == 1
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *Store) AddCategory(c *Category) (int64, error) {
	c.BotID = normBotID(c.BotID)
	res, err := s.db.Exec("INSERT INTO categories(bot_id, name, description, custom_emoji_id, sort_order, enabled, created_at) VALUES(?,?,?,?,?,?,?)",
		c.BotID, c.Name, c.Description, strings.TrimSpace(c.CustomEmojiID), c.SortOrder, b2i(c.Enabled), time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateCategory(c *Category) error {
	_, err := s.db.Exec("UPDATE categories SET name=?, description=?, custom_emoji_id=?, sort_order=?, enabled=? WHERE id=? AND bot_id=?",
		c.Name, c.Description, strings.TrimSpace(c.CustomEmojiID), c.SortOrder, b2i(c.Enabled), c.ID, normBotID(c.BotID))
	return err
}

func (s *Store) DeleteCategory(botID, id int64) error {
	_, err := s.db.Exec("DELETE FROM categories WHERE id=? AND bot_id=?", id, normBotID(botID))
	return err
}

// ── Products & Digital Stock (Isolated by bot_id) ──

func (s *Store) ListProducts(botID, categoryID int64, onlyEnabled bool) ([]Product, error) {
	botID = normBotID(botID)
	q := `SELECT p.id, p.bot_id, p.category_id, COALESCE(c.name,''), p.group_id, COALESCE(g.name,''), p.name, p.description, COALESCE(p.custom_emoji_id,''), p.kind, p.server_id, COALESCE(sv.name,''),
	      p.inbound_ids, p.traffic_gb, p.duration_days, p.ip_limit, p.price_irr, p.price_usd, COALESCE(p.mlicense_plan_json,''), p.enabled, p.sort_order, p.created_at,
	      (SELECT COUNT(*) FROM stock_items si WHERE si.product_id = p.id AND si.sold = 0) AS stock_avail
	      FROM products p
	      LEFT JOIN categories c ON c.id = p.category_id AND c.bot_id = p.bot_id
	      LEFT JOIN user_groups g ON g.id = p.group_id AND g.bot_id = p.bot_id
	      LEFT JOIN servers_3xui sv ON sv.id = p.server_id AND sv.bot_id = p.bot_id WHERE p.bot_id = ?`
	args := []any{botID}
	if categoryID > 0 {
		q += " AND p.category_id = ?"
		args = append(args, categoryID)
	}
	if onlyEnabled {
		q += " AND p.enabled = 1"
	}
	q += " ORDER BY p.sort_order ASC, p.id DESC"
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Product{}
	for rows.Next() {
		var p Product
		var en int
		if rows.Scan(&p.ID, &p.BotID, &p.CategoryID, &p.CategoryName, &p.GroupID, &p.GroupName, &p.Name, &p.Description, &p.CustomEmojiID, &p.Kind, &p.ServerID, &p.ServerName,
			&p.InboundIDs, &p.TrafficGB, &p.DurationDays, &p.IPLimit, &p.PriceIRR, &p.PriceUSD, &p.MLicensePlanJSON, &en, &p.SortOrder, &p.CreatedAt, &p.StockAvail) == nil {
			p.Enabled = en == 1
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *Store) GetProduct(id int64) (*Product, error) {
	var p Product
	var en int
	err := s.db.QueryRow(`SELECT p.id, p.bot_id, p.category_id, COALESCE(c.name,''), p.group_id, COALESCE(g.name,''), p.name, p.description, COALESCE(p.custom_emoji_id,''), p.kind, p.server_id, COALESCE(sv.name,''),
	      p.inbound_ids, p.traffic_gb, p.duration_days, p.ip_limit, p.price_irr, p.price_usd, COALESCE(p.mlicense_plan_json,''), p.enabled, p.sort_order, p.created_at,
	      (SELECT COUNT(*) FROM stock_items si WHERE si.product_id = p.id AND si.sold = 0)
	      FROM products p
	      LEFT JOIN categories c ON c.id = p.category_id
	      LEFT JOIN user_groups g ON g.id = p.group_id
	      LEFT JOIN servers_3xui sv ON sv.id = p.server_id WHERE p.id = ?`, id).
		Scan(&p.ID, &p.BotID, &p.CategoryID, &p.CategoryName, &p.GroupID, &p.GroupName, &p.Name, &p.Description, &p.CustomEmojiID, &p.Kind, &p.ServerID, &p.ServerName,
			&p.InboundIDs, &p.TrafficGB, &p.DurationDays, &p.IPLimit, &p.PriceIRR, &p.PriceUSD, &p.MLicensePlanJSON, &en, &p.SortOrder, &p.CreatedAt, &p.StockAvail)
	if err != nil {
		return nil, err
	}
	p.Enabled = en == 1
	return &p, nil
}

func (s *Store) AddProduct(p *Product) (int64, error) {
	p.BotID = normBotID(p.BotID)
	res, err := s.db.Exec(`INSERT INTO products(bot_id, category_id, group_id, name, description, custom_emoji_id, kind, server_id, inbound_ids, traffic_gb, duration_days, ip_limit, price_irr, price_usd, mlicense_plan_json, enabled, sort_order, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.BotID, p.CategoryID, p.GroupID, p.Name, p.Description, strings.TrimSpace(p.CustomEmojiID), p.Kind, p.ServerID, p.InboundIDs, p.TrafficGB, p.DurationDays, p.IPLimit, p.PriceIRR, p.PriceUSD, strings.TrimSpace(p.MLicensePlanJSON), b2i(p.Enabled), p.SortOrder, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateProduct(p *Product) error {
	_, err := s.db.Exec(`UPDATE products SET category_id=?, group_id=?, name=?, description=?, custom_emoji_id=?, kind=?, server_id=?, inbound_ids=?, traffic_gb=?, duration_days=?, ip_limit=?, price_irr=?, price_usd=?, mlicense_plan_json=?, enabled=?, sort_order=? WHERE id=? AND bot_id=?`,
		p.CategoryID, p.GroupID, p.Name, p.Description, strings.TrimSpace(p.CustomEmojiID), p.Kind, p.ServerID, p.InboundIDs, p.TrafficGB, p.DurationDays, p.IPLimit, p.PriceIRR, p.PriceUSD, strings.TrimSpace(p.MLicensePlanJSON), b2i(p.Enabled), p.SortOrder, p.ID, normBotID(p.BotID))
	return err
}

func (s *Store) DeleteProduct(botID, id int64) error {
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec("DELETE FROM stock_items WHERE product_id=? AND sold=0 AND EXISTS (SELECT 1 FROM products WHERE id=? AND bot_id=?)", id, id, botID); err != nil {
		_ = tx.Rollback()
		return err
	}
	if _, err := tx.Exec("DELETE FROM products WHERE id=? AND bot_id=?", id, botID); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

func (s *Store) AddStockItemsBulk(productID int64, lines []string, note string) (int, error) {
	now := time.Now().Unix()
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	added := 0
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		enc := s.Encrypt(ln)
		if enc == "" {
			_ = tx.Rollback()
			return 0, errors.New("failed to encrypt stock item")
		}
		if _, err := tx.Exec("INSERT INTO stock_items(product_id, payload_enc, note, sold, created_at) VALUES(?,?,?,0,?)",
			productID, enc, note, now); err != nil {
			_ = tx.Rollback()
			return 0, err
		}
		added++
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	return added, nil
}

func (s *Store) ListStockItems(productID int64) ([]StockItem, error) {
	rows, err := s.db.Query("SELECT id, product_id, payload_enc, note, sold, order_id, sold_to_user, created_at, sold_at FROM stock_items WHERE product_id=? ORDER BY sold ASC, id DESC LIMIT 200", productID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []StockItem{}
	for rows.Next() {
		var it StockItem
		var enc string
		var sold int
		if rows.Scan(&it.ID, &it.ProductID, &enc, &it.Note, &sold, &it.OrderID, &it.SoldToUser, &it.CreatedAt, &it.SoldAt) == nil {
			it.Payload = s.Decrypt(enc)
			it.Sold = sold == 1
			out = append(out, it)
		}
	}
	return out, nil
}

func (s *Store) DeleteStockItem(botID, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec("DELETE FROM stock_items WHERE id=? AND sold=0 AND product_id IN (SELECT id FROM products WHERE bot_id=?)", id, normBotID(botID))
	return err
}

func (s *Store) ClaimOneStockItem(productID, orderID, userID int64) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var id int64
	var enc string
	err := s.db.QueryRow("SELECT id, payload_enc FROM stock_items WHERE product_id=? AND sold=0 ORDER BY id ASC LIMIT 1", productID).Scan(&id, &enc)
	if err != nil {
		return "", errors.New("out of stock")
	}
	res, err := s.db.Exec("UPDATE stock_items SET sold=1, order_id=?, sold_to_user=?, sold_at=? WHERE id=? AND sold=0",
		orderID, userID, time.Now().Unix(), id)
	if err != nil {
		return "", err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return "", errors.New("stock race conflict")
	}
	return s.Decrypt(enc), nil
}

// ── Users (Strictly Isolated by bot_id) ──

func (s *Store) UpsertUser(botID, id int64, username, fullName, defaultLang string) (*User, error) {
	u, _, err := s.UpsertUserTracked(botID, id, username, fullName, defaultLang)
	return u, err
}

func (s *Store) UpsertUserTracked(botID, id int64, username, fullName, defaultLang string) (*User, bool, error) {
	botID = normBotID(botID)
	now := time.Now().Unix()
	if defaultLang != "en" {
		defaultLang = "fa"
	}
	s.mu.Lock()
	res, err := s.db.Exec(`INSERT OR IGNORE INTO users(bot_id, id, username, full_name, balance_irr, blocked, lang, group_id, created_at, last_seen_at)
		VALUES(?,?,?,?,0,0,?,0,?,?)`,
		botID, id, username, fullName, defaultLang, now, now)
	if err != nil {
		s.mu.Unlock()
		return nil, false, err
	}
	n, _ := res.RowsAffected()
	isNew := n > 0
	if !isNew {
		_, err = s.db.Exec(`UPDATE users SET username=?, full_name=?, last_seen_at=? WHERE bot_id=? AND id=?`,
			username, fullName, now, botID, id)
	}
	s.mu.Unlock()
	if err != nil {
		return nil, false, err
	}
	u, err := s.GetUser(botID, id)
	return u, isNew, err
}

func (s *Store) GetUser(botID, id int64) (*User, error) {
	botID = normBotID(botID)
	var u User
	var blk, lm, ra, lc int
	err := s.db.QueryRow(`SELECT u.id, u.bot_id, u.username, u.full_name, u.balance_irr, u.blocked, COALESCE(u.lite_mode,0), u.lang, COALESCE(u.lang_chosen,0), u.group_id, COALESCE(g.name,''), COALESCE(u.user_category,''), u.rules_accepted, u.trial_used, u.referred_by, u.referral_earnings_irr, u.created_at, u.last_seen_at,
		(SELECT COUNT(*) FROM orders o WHERE o.bot_id = u.bot_id AND o.user_id = u.id),
		(SELECT COUNT(*) FROM users r WHERE r.bot_id = u.bot_id AND r.referred_by = u.id)
		FROM users u LEFT JOIN user_groups g ON g.id = u.group_id AND g.bot_id = u.bot_id WHERE u.bot_id = ? AND u.id = ?`, botID, id).
		Scan(&u.ID, &u.BotID, &u.Username, &u.FullName, &u.BalanceIRR, &blk, &lm, &u.Lang, &lc, &u.GroupID, &u.GroupName, &u.UserCategory, &ra, &u.TrialUsed, &u.ReferredBy, &u.ReferralEarningsIRR, &u.CreatedAt, &u.LastSeenAt, &u.OrderCount, &u.ReferralCount)
	if err != nil {
		return nil, err
	}
	u.Blocked = blk == 1
	u.LiteMode = lm == 1
	u.RulesAccepted = ra == 1
	u.LangChosen = lc == 1
	return &u, nil
}

func (s *Store) CountUserActiveOrders(botID, userID int64) int {
	botID = normBotID(botID)
	var cnt int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM orders WHERE bot_id=? AND user_id=? AND status IN ('active','delivered')", botID, userID).Scan(&cnt)
	return cnt
}

func (s *Store) ListUsers(botID int64, query string, limit, offset int) ([]User, int, error) {
	botID = normBotID(botID)
	if limit <= 0 {
		limit = 50
	}
	if limit > 10000 {
		limit = 10000
	}
	where := " WHERE u.bot_id = ?"
	args := []any{botID}
	if q := strings.ToLower(strings.TrimSpace(query)); q != "" {
		where += ` AND (LOWER(CAST(u.id AS TEXT)) LIKE ? ESCAPE '\' OR LOWER(u.username) LIKE ? ESCAPE '\' OR LOWER(u.full_name) LIKE ? ESCAPE '\')`
		pat := "%" + escapeLike(q) + "%"
		args = append(args, pat, pat, pat)
	}
	var total int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM users u"+where, args...).Scan(&total)
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.Query(`SELECT u.id, u.bot_id, u.username, u.full_name, u.balance_irr, u.blocked, COALESCE(u.lite_mode,0), u.lang, COALESCE(u.lang_chosen,0), u.group_id, COALESCE(g.name,''), COALESCE(u.user_category,''), COALESCE(u.rules_accepted,0), COALESCE(u.trial_used,0), COALESCE(u.referred_by,0), COALESCE(u.referral_earnings_irr,0), u.created_at, u.last_seen_at,
		(SELECT COUNT(*) FROM orders o WHERE o.bot_id = u.bot_id AND o.user_id = u.id)
		FROM users u LEFT JOIN user_groups g ON g.id = u.group_id AND g.bot_id = u.bot_id`+where+` ORDER BY u.created_at DESC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		var blk, lm, lc, ra int
		if rows.Scan(&u.ID, &u.BotID, &u.Username, &u.FullName, &u.BalanceIRR, &blk, &lm, &u.Lang, &lc, &u.GroupID, &u.GroupName, &u.UserCategory, &ra, &u.TrialUsed, &u.ReferredBy, &u.ReferralEarningsIRR, &u.CreatedAt, &u.LastSeenAt, &u.OrderCount) == nil {
			u.Blocked = blk == 1
			u.LiteMode = lm == 1
			u.LangChosen = lc == 1
			u.RulesAccepted = ra == 1
			out = append(out, u)
		}
	}
	return out, total, nil
}

func (s *Store) ListAllUserIDs(botID int64) []int64 {
	rows, err := s.db.Query("SELECT id FROM users WHERE bot_id=? AND blocked = 0", normBotID(botID))
	if err != nil {
		return nil
	}
	defer rows.Close()
	var out []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			out = append(out, id)
		}
	}
	return out
}

func (s *Store) SetUserGroup(botID, userID, groupID int64) error {
	_, err := s.db.Exec("UPDATE users SET group_id=? WHERE bot_id=? AND id=?", groupID, normBotID(botID), userID)
	return err
}

func (s *Store) SetUserLang(botID, id int64, lang string) error {
	if lang != "en" {
		lang = "fa"
	}
	_, err := s.db.Exec("UPDATE users SET lang=?, lang_chosen=1 WHERE bot_id=? AND id=?", lang, normBotID(botID), id)
	return err
}

func (s *Store) AcceptUserRules(botID, id int64) error {
	_, err := s.db.Exec("UPDATE users SET rules_accepted=1 WHERE bot_id=? AND id=?", normBotID(botID), id)
	return err
}

func (s *Store) ListReferredUsers(botID, referrerID int64, limit int) ([]User, error) {
	botID = normBotID(botID)
	if limit <= 0 || limit > 30 {
		limit = 10
	}
	rows, err := s.db.Query("SELECT id, username, full_name, created_at FROM users WHERE bot_id=? AND referred_by=? ORDER BY created_at DESC LIMIT ?", botID, referrerID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		if rows.Scan(&u.ID, &u.Username, &u.FullName, &u.CreatedAt) == nil {
			out = append(out, u)
		}
	}
	return out, nil
}

func (s *Store) SetUserReferrerIfEmpty(botID, userID, referrerID int64) (bool, error) {
	botID = normBotID(botID)
	if userID <= 0 || referrerID <= 0 || userID == referrerID {
		return false, nil
	}
	var refOfRef int64
	if err := s.db.QueryRow("SELECT COALESCE(referred_by,0) FROM users WHERE bot_id=? AND id=? AND blocked=0", botID, referrerID).Scan(&refOfRef); err != nil {
		return false, nil
	}
	// Block circular / mutual referral loops (A <-> B)
	if refOfRef == userID {
		return false, nil
	}
	res, err := s.db.Exec("UPDATE users SET referred_by=? WHERE bot_id=? AND id=? AND referred_by=0", referrerID, botID, userID)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) CreditReferralCommission(botID, referrerID, amountIRR int64) (int64, error) {
	botID = normBotID(botID)
	if referrerID <= 0 || amountIRR <= 0 {
		return 0, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	var bal, earn int64
	var blocked int
	if err := s.db.QueryRow("SELECT balance_irr, referral_earnings_irr, blocked FROM users WHERE bot_id=? AND id=?", botID, referrerID).Scan(&bal, &earn, &blocked); err != nil {
		return 0, err
	}
	if blocked == 1 {
		return bal, errors.New("referrer is blocked")
	}
	if bal > math.MaxInt64-amountIRR || earn > math.MaxInt64-amountIRR {
		return bal, errors.New("balance overflow")
	}
	nextBal := bal + amountIRR
	res, err := s.db.Exec("UPDATE users SET balance_irr = ?, referral_earnings_irr = ? WHERE bot_id=? AND id=? AND blocked=0", nextBal, earn+amountIRR, botID, referrerID)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return bal, errors.New("referrer not updated")
	}
	return nextBal, nil
}

func (s *Store) IncrementTrialUsed(botID, userID int64, maxAllowed int) error {
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec("UPDATE users SET trial_used = trial_used + 1 WHERE bot_id=? AND id=? AND (? <= 0 OR trial_used < ?)", botID, userID, maxAllowed, maxAllowed)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("trial limit reached")
	}
	return nil
}

func (s *Store) DecrementTrialUsed(botID, userID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec("UPDATE users SET trial_used = CASE WHEN trial_used > 0 THEN trial_used - 1 ELSE 0 END WHERE bot_id=? AND id=?", normBotID(botID), userID)
}

func (s *Store) AdjustUserBalance(botID, id, delta int64) (int64, error) {
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	var bal int64
	if err := s.db.QueryRow("SELECT balance_irr FROM users WHERE bot_id=? AND id=?", botID, id).Scan(&bal); err != nil {
		return 0, err
	}
	if delta > 0 && bal > math.MaxInt64-delta {
		return bal, errors.New("balance overflow")
	}
	next := bal + delta
	if next < 0 {
		next = 0
	}
	_, err := s.db.Exec("UPDATE users SET balance_irr=? WHERE bot_id=? AND id=?", next, botID, id)
	return next, err
}

func (s *Store) SetUserBalance(botID, id, balance int64) (int64, error) {
	botID = normBotID(botID)
	if balance < 0 {
		balance = 0
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec("UPDATE users SET balance_irr=? WHERE bot_id=? AND id=?", balance, botID, id)
	if err != nil {
		return 0, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return 0, errors.New("user not found")
	}
	return balance, nil
}

func (s *Store) DeductUserBalanceAtomic(botID, id, cost int64) (int64, error) {
	if cost < 0 {
		return 0, errors.New("invalid negative cost")
	}
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	var bal int64
	if err := s.db.QueryRow("SELECT balance_irr FROM users WHERE bot_id=? AND id=?", botID, id).Scan(&bal); err != nil {
		return 0, err
	}
	if bal < cost {
		return bal, errors.New("insufficient wallet balance")
	}
	next := bal - cost
	_, err := s.db.Exec("UPDATE users SET balance_irr=? WHERE bot_id=? AND id=?", next, botID, id)
	return next, err
}

func (s *Store) SetUserBlocked(botID, id int64, blocked bool) error {
	_, err := s.db.Exec("UPDATE users SET blocked=? WHERE bot_id=? AND id=?", b2i(blocked), normBotID(botID), id)
	return err
}

func (s *Store) SetUserLiteMode(botID, id int64, lite bool) error {
	_, err := s.db.Exec("UPDATE users SET lite_mode=? WHERE bot_id=? AND id=?", b2i(lite), normBotID(botID), id)
	return err
}

func NormalizeUserCategory(cat string) string {
	switch strings.ToLower(strings.TrimSpace(cat)) {
	case "normal", "regular", "user", "کاربر عادی":
		return "normal"
	case "admin", "ادمین":
		return "admin"
	case "seller", "reseller", "agent", "فروشنده":
		return "seller"
	default:
		return ""
	}
}

func (s *Store) SetUserCategory(botID, id int64, cat string) error {
	botID = normBotID(botID)
	cat = NormalizeUserCategory(cat)
	if id <= 0 {
		return errors.New("شناسه کاربر نامعتبر است")
	}
	res, err := s.db.Exec("UPDATE users SET user_category=? WHERE bot_id=? AND id=?", cat, botID, id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// Allow pre-assigning a Telegram ID before their first /start
		now := time.Now().Unix()
		_, err = s.db.Exec(`INSERT OR IGNORE INTO users(bot_id, id, username, full_name, balance_irr, blocked, lite_mode, lang, lang_chosen, group_id, user_category, rules_accepted, trial_used, referred_by, referral_earnings_irr, created_at, last_seen_at)
			VALUES(?, ?, '', ?, 0, 0, 0, 'fa', 0, 0, ?, 0, 0, 0, 0, ?, ?)`,
			botID, id, fmt.Sprintf("User %d", id), cat, now, now)
		return err
	}
	return nil
}

func (s *Store) UpdateUser(botID, id int64, fullName, username string, balanceIRR int64, groupID int64, trialUsed int, blocked bool) error {
	botID = normBotID(botID)
	if balanceIRR < 0 { balanceIRR = 0 }
	if trialUsed < 0 { trialUsed = 0 }
	s.mu.Lock()
	defer s.mu.Unlock()
	_, err := s.db.Exec(`UPDATE users SET full_name=?, username=?, balance_irr=?, group_id=?, trial_used=?, blocked=? WHERE bot_id=? AND id=?`,
		strings.TrimSpace(fullName), strings.TrimPrefix(strings.TrimSpace(username), "@"),
		balanceIRR, groupID, trialUsed, b2i(blocked), botID, id)
	return err
}

func (s *Store) DeleteUser(botID, id int64) error {
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	for _, q := range []string{
		"DELETE FROM coupon_uses WHERE user_id=? AND coupon_id IN (SELECT id FROM coupons WHERE bot_id=?)",
		"DELETE FROM service_bind_tokens WHERE bot_id=? AND (claimed_by_tg_id=? OR created_by_tg_id=?)",
		"UPDATE agents SET telegram_id=0 WHERE bot_id=? AND telegram_id=?",
		"DELETE FROM bot_tg_admins WHERE bot_id=? AND telegram_id=?",
		"DELETE FROM admin_bot_users WHERE bot_id=? AND telegram_id=?",
		"UPDATE users SET referred_by=0 WHERE bot_id=? AND referred_by=?",
		"DELETE FROM orders WHERE bot_id=? AND user_id=?",
		"DELETE FROM payments WHERE bot_id=? AND user_id=?",
		"DELETE FROM tickets WHERE bot_id=? AND user_id=?",
		"DELETE FROM users WHERE bot_id=? AND id=?",
	} {
		var err error
		switch {
		case strings.HasPrefix(q, "DELETE FROM coupon_uses"):
			_, err = tx.Exec(q, id, botID)
		case strings.HasPrefix(q, "DELETE FROM service_bind_tokens"):
			_, err = tx.Exec(q, botID, id, id)
		default:
			_, err = tx.Exec(q, botID, id)
		}
		if err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	return tx.Commit()
}

func (s *Store) DeleteOrder(botID, id int64) error {
	_, err := s.db.Exec("DELETE FROM orders WHERE id=? AND bot_id=?", id, normBotID(botID))
	return err
}

func (s *Store) GetUserLastWheelAt(botID, id int64) int64 {
	var ts int64
	_ = s.db.QueryRow("SELECT COALESCE(last_wheel_at,0) FROM users WHERE bot_id=? AND id=?", normBotID(botID), id).Scan(&ts)
	return ts
}

func (s *Store) SetUserLastWheelAt(botID, id, ts int64) {
	_, _ = s.db.Exec("UPDATE users SET last_wheel_at=? WHERE bot_id=? AND id=?", ts, normBotID(botID), id)
}

// ── Orders (Isolated by bot_id) ──

func (s *Store) CreateOrder(o *Order) (int64, error) {
	o.BotID = normBotID(o.BotID)
	res, err := s.db.Exec(`INSERT INTO orders(bot_id, order_code, user_id, product_id, product_name, product_kind, server_id, amount_irr, amount_usd, status, client_email, client_uuid, sub_id, sub_url, delivered_data, expires_at, created_by_admin_id, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		o.BotID, o.OrderCode, o.UserID, o.ProductID, o.ProductName, o.ProductKind, o.ServerID, o.AmountIRR, o.AmountUSD,
		o.Status, o.ClientEmail, o.ClientUUID, o.SubID, o.SubURL, o.DeliveredData, o.ExpiresAt, o.CreatedByAdminID, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) ClaimOrderForFulfillment(id int64) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec("UPDATE orders SET status='provisioning' WHERE id=? AND status IN ('pending','failed')", id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) UpdateOrderDelivery(id int64, status, email, uuid, subID, subURL, deliveredData string, expiresAt int64) error {
	_, err := s.db.Exec(`UPDATE orders SET status=?, client_email=?, client_uuid=?, sub_id=?, sub_url=?, delivered_data=?, expires_at=? WHERE id=?`,
		status, email, uuid, subID, subURL, deliveredData, expiresAt, id)
	return err
}

func (s *Store) UpdateOrderSubLink(id int64, newSubID, newSubURL string) error {
	_, err := s.db.Exec("UPDATE orders SET sub_id=?, sub_url=? WHERE id=?", newSubID, newSubURL, id)
	return err
}

func (s *Store) GetOrder(id int64) (*Order, error) {
	var o Order
	var en int
	err := s.db.QueryRow(`SELECT o.id, o.bot_id, o.order_code, o.user_id, COALESCE(u.username,''), o.product_id, o.product_name, o.product_kind, o.server_id,
		o.amount_irr, o.amount_usd, o.status, o.client_email, o.client_uuid, o.sub_id, o.sub_url, o.delivered_data, o.expires_at,
		COALESCE(o.expiry_notified,0), COALESCE(o.expiry_notified_day,0), COALESCE(o.traffic_notified,0), COALESCE(o.created_by_admin_id,0), o.created_at
		FROM orders o LEFT JOIN users u ON u.bot_id = o.bot_id AND u.id = o.user_id WHERE o.id = ?`, id).
		Scan(&o.ID, &o.BotID, &o.OrderCode, &o.UserID, &o.Username, &o.ProductID, &o.ProductName, &o.ProductKind, &o.ServerID,
			&o.AmountIRR, &o.AmountUSD, &o.Status, &o.ClientEmail, &o.ClientUUID, &o.SubID, &o.SubURL, &o.DeliveredData, &o.ExpiresAt,
			&en, &o.ExpiryNotifiedDay, &o.TrafficNotified, &o.CreatedByAdminID, &o.CreatedAt)
	if err != nil {
		return nil, err
	}
	o.ExpiryNotified = en == 1
	return &o, nil
}

func (s *Store) ListOrders(botID, userID int64, limit int) ([]Order, error) {
	botID = normBotID(botID)
	if limit <= 0 {
		limit = 50
	}
	if limit > 10000 {
		limit = 10000
	}
	q := `SELECT o.id, o.bot_id, o.order_code, o.user_id, COALESCE(u.username,''), o.product_id, o.product_name, o.product_kind, o.server_id,
		o.amount_irr, o.amount_usd, o.status, o.client_email, o.client_uuid, o.sub_id, o.sub_url, o.delivered_data, o.expires_at, COALESCE(o.expiry_notified,0), COALESCE(o.created_by_admin_id,0), o.created_at
		FROM orders o LEFT JOIN users u ON u.bot_id = o.bot_id AND u.id = o.user_id WHERE o.bot_id = ?`
	args := []any{botID}
	if userID > 0 {
		q += " AND o.user_id = ?"
		args = append(args, userID)
	}
	q += " ORDER BY o.id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Order{}
	for rows.Next() {
		var o Order
		var expN int
		if rows.Scan(&o.ID, &o.BotID, &o.OrderCode, &o.UserID, &o.Username, &o.ProductID, &o.ProductName, &o.ProductKind, &o.ServerID,
			&o.AmountIRR, &o.AmountUSD, &o.Status, &o.ClientEmail, &o.ClientUUID, &o.SubID, &o.SubURL, &o.DeliveredData, &o.ExpiresAt, &expN, &o.CreatedByAdminID, &o.CreatedAt) == nil {
			o.ExpiryNotified = expN == 1
			out = append(out, o)
		}
	}
	return out, nil
}

func (s *Store) NextOrderSequence(botID int64) int64 {
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	key := fmt.Sprintf("order_seq_%d", botID)
	var cur int64
	if raw := s.GetSettingRaw(key); raw != "" {
		cur, _ = strconv.ParseInt(strings.TrimSpace(raw), 10, 64)
	}
	var cnt int64
	_ = s.db.QueryRow("SELECT COUNT(*) FROM orders WHERE bot_id=?", botID).Scan(&cnt)
	if cnt > cur {
		cur = cnt
	}
	next := cur + 1
	_ = s.SetSettingRaw(key, strconv.FormatInt(next, 10))
	return next
}

// ExpireOldOrders transitions active orders whose expires_at timestamp is in the past to 'expired'.
func (s *Store) ExpireOldOrders() (int64, error) {
	now := time.Now().Unix()
	res, err := s.db.Exec("UPDATE orders SET status='expired' WHERE status='active' AND expires_at > 0 AND expires_at <= ?", now)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// RefundFailedOrderPayment atomically marks a failed fulfillment's payment & order as 'refunded'
// and credits amountIRR back to the user's wallet.
func (s *Store) RefundFailedOrderPayment(payID, orderID, botID, userID, amountIRR int64, note string) (int64, error) {
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	committed := false
	defer func() {
		if !committed {
			_ = tx.Rollback()
		}
	}()
	now := time.Now().Unix()
	if payID > 0 {
		if _, err := tx.Exec("UPDATE payments SET status='refunded', admin_note=?, updated_at=? WHERE id=?", note, now, payID); err != nil {
			return 0, err
		}
	}
	if orderID > 0 {
		if _, err := tx.Exec("UPDATE orders SET status='refunded' WHERE id=?", orderID); err != nil {
			return 0, err
		}
	}
	var nextBal int64
	if amountIRR > 0 && userID > 0 {
		var curBal int64
		if err := tx.QueryRow("SELECT balance_irr FROM users WHERE bot_id=? AND id=?", botID, userID).Scan(&curBal); err != nil {
			return 0, err
		}
		if curBal > math.MaxInt64-amountIRR {
			return curBal, errors.New("balance overflow")
		}
		nextBal = curBal + amountIRR
		if _, err := tx.Exec("UPDATE users SET balance_irr=? WHERE bot_id=? AND id=?", nextBal, botID, userID); err != nil {
			return 0, err
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, err
	}
	committed = true
	return nextBal, nil
}

// ── Payments (Isolated by bot_id) ──

func (s *Store) CreatePayment(p *Payment) (int64, error) {
	now := time.Now().Unix()
	p.BotID = normBotID(p.BotID)
	res, err := s.db.Exec(`INSERT INTO payments(bot_id, ref_code, user_id, order_id, method, amount_irr, amount_usd, status, external_id, pay_url, receipt_note, receipt_file_id, receipt_type, admin_msg_refs, admin_note, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.BotID, p.RefCode, p.UserID, p.OrderID, p.Method, p.AmountIRR, p.AmountUSD, p.Status, p.ExternalID, p.PayURL, p.ReceiptNote, p.ReceiptFileID, p.ReceiptType, p.AdminMsgRefs, p.AdminNote, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// NewInvoiceCode returns a random unused 5-digit invoice number (10000-99999).
// Returns "" if no free number was found after several attempts.
func (s *Store) NewInvoiceCode() string {
	for i := 0; i < 30; i++ {
		n, err := rand.Int(rand.Reader, big.NewInt(90000))
		if err != nil {
			continue
		}
		code := strconv.FormatInt(n.Int64()+10000, 10)
		var c int
		if err := s.db.QueryRow("SELECT COUNT(*) FROM payments WHERE ref_code = ?", code).Scan(&c); err == nil && c == 0 {
			return code
		}
	}
	return ""
}

func (s *Store) GetPayment(id int64) (*Payment, error) {
	var p Payment
	err := s.db.QueryRow(`SELECT p.id, p.bot_id, p.ref_code, p.user_id, COALESCE(u.username,''), p.order_id, p.method, p.amount_irr, p.amount_usd, p.status, p.external_id, p.pay_url, p.receipt_note, COALESCE(p.receipt_file_id,''), COALESCE(p.receipt_type,''), COALESCE(p.admin_msg_refs,''), p.admin_note, p.created_at, p.updated_at
		FROM payments p LEFT JOIN users u ON u.bot_id = p.bot_id AND u.id = p.user_id WHERE p.id = ?`, id).
		Scan(&p.ID, &p.BotID, &p.RefCode, &p.UserID, &p.Username, &p.OrderID, &p.Method, &p.AmountIRR, &p.AmountUSD, &p.Status, &p.ExternalID, &p.PayURL, &p.ReceiptNote, &p.ReceiptFileID, &p.ReceiptType, &p.AdminMsgRefs, &p.AdminNote, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &p, nil
}

func (s *Store) GetPaymentByRef(ref string) (*Payment, error) {
	var id int64
	if err := s.db.QueryRow("SELECT id FROM payments WHERE ref_code = ?", ref).Scan(&id); err != nil {
		return nil, err
	}
	return s.GetPayment(id)
}

func (s *Store) ListPayments(botID int64, status string, limit int) ([]Payment, error) {
	botID = normBotID(botID)
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT p.id, p.bot_id, p.ref_code, p.user_id, COALESCE(u.username,''), p.order_id, p.method, p.amount_irr, p.amount_usd, p.status, p.external_id, p.pay_url, p.receipt_note, COALESCE(p.receipt_file_id,''), COALESCE(p.receipt_type,''), COALESCE(p.admin_msg_refs,''), p.admin_note, p.created_at, p.updated_at
		FROM payments p LEFT JOIN users u ON u.bot_id = p.bot_id AND u.id = p.user_id WHERE p.bot_id = ?`
	args := []any{botID}
	if status != "" {
		q += " AND p.status = ?"
		args = append(args, status)
	}
	q += " ORDER BY p.id DESC LIMIT ?"
	args = append(args, limit)
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Payment{}
	for rows.Next() {
		var p Payment
		if rows.Scan(&p.ID, &p.BotID, &p.RefCode, &p.UserID, &p.Username, &p.OrderID, &p.Method, &p.AmountIRR, &p.AmountUSD, &p.Status, &p.ExternalID, &p.PayURL, &p.ReceiptNote, &p.ReceiptFileID, &p.ReceiptType, &p.AdminMsgRefs, &p.AdminNote, &p.CreatedAt, &p.UpdatedAt) == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *Store) UpdatePaymentReceipt(id int64, note, status string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec("UPDATE payments SET receipt_note=?, status=?, updated_at=? WHERE id=? AND status IN ('pending','waiting')", note, status, time.Now().Unix(), id)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return errors.New("payment is no longer awaiting receipt")
	}
	return nil
}

func (s *Store) ClaimPaymentPaid(id int64, adminNote string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec("UPDATE payments SET status='paid', admin_note=?, updated_at=? WHERE id=? AND status IN ('pending','waiting')", adminNote, time.Now().Unix(), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) UpdateOrderStatus(id int64, status string) error {
	status = strings.TrimSpace(status)
	if id <= 0 || status == "" {
		return nil
	}
	_, err := s.db.Exec("UPDATE orders SET status=?, updated_at=? WHERE id=?", status, time.Now().Unix(), id)
	return err
}

func (s *Store) RejectPayment(id int64, adminNote string) error {
	_, err := s.db.Exec("UPDATE payments SET status='rejected', admin_note=?, updated_at=? WHERE id=? AND status <> 'paid'", adminNote, time.Now().Unix(), id)
	return err
}

func (s *Store) FindMatchingWaitingCardPayment(botID, amountIRR, maxAgeSec int64) (*Payment, error) {
	botID = normBotID(botID)
	cutoff := time.Now().Unix() - maxAgeSec
	rows, err := s.db.Query("SELECT id FROM payments WHERE bot_id=? AND method='card_to_card' AND status IN ('pending','waiting') AND amount_irr=? AND created_at>=? ORDER BY id DESC LIMIT 2", botID, amountIRR, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if rows.Scan(&id) == nil {
			ids = append(ids, id)
		}
	}
	if len(ids) != 1 {
		return nil, errors.New("no unique matching waiting payment")
	}
	return s.GetPayment(ids[0])
}

// ── Dashboard Stats (Scoped by bot_id) ──

type DashboardStats struct {
	ServersTotal   int   `json:"servers_total"`
	ServersOnline  int   `json:"servers_online"`
	UsersTotal     int   `json:"users_total"`
	OrdersActive   int   `json:"orders_active"`
	PaymentsWait   int   `json:"payments_wait"`
	TicketsOpen    int   `json:"tickets_open"`
	CouponsActive  int   `json:"coupons_active"`
	RevenueIRR     int64 `json:"revenue_irr"`
	StockAvailable int   `json:"stock_available"`
	BotsTotal      int   `json:"bots_total"`
}

func (s *Store) GetDashboardStats(botID int64) DashboardStats {
	botID = normBotID(botID)
	var st DashboardStats
	_ = s.db.QueryRow("SELECT COUNT(*) FROM servers_3xui WHERE bot_id=?", botID).Scan(&st.ServersTotal)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM servers_3xui WHERE bot_id=? AND enabled=1 AND status='online'", botID).Scan(&st.ServersOnline)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM users WHERE bot_id=?", botID).Scan(&st.UsersTotal)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM orders WHERE bot_id=? AND status IN ('active','delivered')", botID).Scan(&st.OrdersActive)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM payments WHERE bot_id=? AND status='waiting'", botID).Scan(&st.PaymentsWait)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM tickets WHERE bot_id=? AND status='open'", botID).Scan(&st.TicketsOpen)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM coupons WHERE bot_id=? AND enabled=1", botID).Scan(&st.CouponsActive)
	_ = s.db.QueryRow("SELECT COALESCE(SUM(amount_irr),0) FROM payments WHERE bot_id=? AND status='paid'", botID).Scan(&st.RevenueIRR)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM stock_items si INNER JOIN products p ON p.id=si.product_id WHERE p.bot_id=? AND si.sold=0", botID).Scan(&st.StockAvailable)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM bots").Scan(&st.BotsTotal)
	return st
}
