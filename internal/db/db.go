package db

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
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
	mu      sync.Mutex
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
	dsn := dbPath + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(8000)&_pragma=foreign_keys(ON)"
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
	}
	if err := s.migrate(); err != nil {
		_ = sqlDB.Close()
		return nil, err
	}
	return s, nil
}

func loadOrCreateKey(path string) ([]byte, error) {
	if b, err := os.ReadFile(path); err == nil && len(b) >= 32 {
		if dec, derr := hex.DecodeString(strings.TrimSpace(string(b))); derr == nil && len(dec) == 32 {
			return dec, nil
		}
		h := sha256.Sum256(b)
		return h[:], nil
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

func (s *Store) Close() error    { return s.db.Close() }
func (s *Store) SignKey() []byte { return s.encKey }
func (s *Store) DataDir() string { return s.dataDir }
func (s *Store) DBPath() string  { return s.dbPath }

func (s *Store) Encrypt(plain string) string {
	if plain == "" {
		return ""
	}
	block, err := aes.NewCipher(s.encKey)
	if err != nil {
		return plain
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return plain
	}
	nonce := make([]byte, gcm.NonceSize())
	if _, err := io.ReadFull(rand.Reader, nonce); err != nil {
		return plain
	}
	out := gcm.Seal(nonce, nonce, []byte(plain), nil)
	return "enc:" + base64.StdEncoding.EncodeToString(out)
}

func (s *Store) Decrypt(val string) string {
	if !strings.HasPrefix(val, "enc:") {
		return val
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(val, "enc:"))
	if err != nil {
		return ""
	}
	block, err := aes.NewCipher(s.encKey)
	if err != nil {
		return ""
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil || len(raw) < gcm.NonceSize() {
		return ""
	}
	plain, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	if err != nil {
		return ""
	}
	return string(plain)
}

func (s *Store) migrate() error {
	stmts := []string{
		`CREATE TABLE IF NOT EXISTS admins (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			username TEXT UNIQUE NOT NULL,
			password_hash TEXT NOT NULL,
			token_ver INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS settings (
			k TEXT PRIMARY KEY,
			v TEXT NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS servers_3xui (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT UNIQUE NOT NULL,
			panel_url TEXT NOT NULL,
			sub_base_url TEXT NOT NULL DEFAULT '',
			username TEXT NOT NULL DEFAULT '',
			password_enc TEXT NOT NULL DEFAULT '',
			api_token_enc TEXT NOT NULL DEFAULT '',
			inbounds_json TEXT NOT NULL DEFAULT '[]',
			enabled INTEGER NOT NULL DEFAULT 1,
			status TEXT NOT NULL DEFAULT 'unknown',
			last_error TEXT NOT NULL DEFAULT '',
			last_checked_at INTEGER NOT NULL DEFAULT 0,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS categories (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			name TEXT NOT NULL,
			description TEXT NOT NULL DEFAULT '',
			sort_order INTEGER NOT NULL DEFAULT 0,
			enabled INTEGER NOT NULL DEFAULT 1,
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS products (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			category_id INTEGER NOT NULL DEFAULT 0,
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
			id INTEGER PRIMARY KEY,
			username TEXT NOT NULL DEFAULT '',
			full_name TEXT NOT NULL DEFAULT '',
			balance_irr INTEGER NOT NULL DEFAULT 0,
			blocked INTEGER NOT NULL DEFAULT 0,
			lang TEXT NOT NULL DEFAULT 'fa',
			created_at INTEGER NOT NULL,
			last_seen_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS orders (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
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
			created_at INTEGER NOT NULL
		);`,
		`CREATE TABLE IF NOT EXISTS payments (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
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
		`CREATE INDEX IF NOT EXISTS idx_stock_prod_sold ON stock_items(product_id, sold);`,
		`CREATE INDEX IF NOT EXISTS idx_orders_user ON orders(user_id, created_at);`,
		`CREATE INDEX IF NOT EXISTS idx_payments_status ON payments(status, created_at);`,
	}
	for _, q := range stmts {
		if _, err := s.db.Exec(q); err != nil {
			return fmt.Errorf("migrate failed: %w", err)
		}
	}
	return nil
}

// ── Admin Auth ──

func (s *Store) HasAdmin() bool {
	var c int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM admins").Scan(&c)
	return c > 0
}

func (s *Store) CreateAdmin(username, password string) error {
	username = strings.TrimSpace(username)
	if username == "" || len(password) < 6 {
		return errors.New("username required and password must be at least 6 characters")
	}
	hash, err := bcrypt.GenerateFromPassword([]byte(password), 11)
	if err != nil {
		return err
	}
	_, err = s.db.Exec("INSERT INTO admins(username, password_hash, token_ver, created_at) VALUES(?,?,1,?)",
		username, string(hash), time.Now().Unix())
	return err
}

func (s *Store) VerifyAdmin(username, password string) (int, bool) {
	var hash string
	var ver int
	err := s.db.QueryRow("SELECT password_hash, token_ver FROM admins WHERE username = ?", strings.TrimSpace(username)).Scan(&hash, &ver)
	if err != nil {
		return 0, false
	}
	if bcrypt.CompareHashAndPassword([]byte(hash), []byte(password)) != nil {
		return 0, false
	}
	return ver, true
}

func (s *Store) AdminTokenVersion(username string) (int, bool) {
	var ver int
	err := s.db.QueryRow("SELECT token_ver FROM admins WHERE username = ?", username).Scan(&ver)
	return ver, err == nil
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

// ── Settings ──

func (s *Store) GetSettingRaw(k string) string {
	var v string
	_ = s.db.QueryRow("SELECT v FROM settings WHERE k = ?", k).Scan(&v)
	return v
}

func (s *Store) SetSettingRaw(k, v string) error {
	_, err := s.db.Exec("INSERT INTO settings(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v", k, v)
	return err
}

func (s *Store) GetSettings() Settings {
	st := Settings{
		BrandName:          "MBot Store",
		Language:           "fa",
		CardEnabled:        true,
		CryptoPayCurrency:  "usdttrc20",
		ManualCryptoNetwork: "TRC20",
		USDToIRRRate:       75000,
		SocksProxy:         "127.0.0.1:10808",
		UseProxyTelegram:   true,
		UseProxyGitHub:     true,
		UpdaterRepo:        "htzserv/MBot",
	}
	raw := s.GetSettingRaw("app_settings_json")
	if raw != "" {
		dec := s.Decrypt(raw)
		_ = json.Unmarshal([]byte(dec), &st)
	}
	if st.SMSWebhookKey == "" {
		b := make([]byte, 16)
		_, _ = io.ReadFull(rand.Reader, b)
		st.SMSWebhookKey = hex.EncodeToString(b)
		_ = s.SaveSettings(st)
	}
	if st.UpdaterRepo == "" {
		st.UpdaterRepo = "htzserv/MBot"
	}
	if st.USDToIRRRate <= 0 {
		st.USDToIRRRate = 75000
	}
	if st.Language != "en" && st.Language != "fa" {
		st.Language = "fa"
	}
	return st
}

func (s *Store) SaveSettings(st Settings) error {
	b, err := json.Marshal(st)
	if err != nil {
		return err
	}
	return s.SetSettingRaw("app_settings_json", s.Encrypt(string(b)))
}

// ── 3X-UI Servers ──

func (s *Store) ListServers(withSecrets bool) ([]Server3XUI, error) {
	rows, err := s.db.Query(`SELECT id, name, panel_url, sub_base_url, username, password_enc, api_token_enc, inbounds_json, enabled, status, last_error, last_checked_at, created_at FROM servers_3xui ORDER BY id DESC`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Server3XUI{}
	for rows.Next() {
		var r Server3XUI
		var en int
		var pEnc, tEnc string
		if err := rows.Scan(&r.ID, &r.Name, &r.PanelURL, &r.SubBaseURL, &r.Username, &pEnc, &tEnc, &r.InboundsJSON, &en, &r.Status, &r.LastError, &r.LastCheckedAt, &r.CreatedAt); err != nil {
			continue
		}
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
	var en int
	var pEnc, tEnc string
	err := s.db.QueryRow(`SELECT id, name, panel_url, sub_base_url, username, password_enc, api_token_enc, inbounds_json, enabled, status, last_error, last_checked_at, created_at FROM servers_3xui WHERE id = ?`, id).
		Scan(&r.ID, &r.Name, &r.PanelURL, &r.SubBaseURL, &r.Username, &pEnc, &tEnc, &r.InboundsJSON, &en, &r.Status, &r.LastError, &r.LastCheckedAt, &r.CreatedAt)
	if err != nil {
		return nil, err
	}
	r.Enabled = en == 1
	if withSecrets {
		r.Password = s.Decrypt(pEnc)
		r.APIToken = s.Decrypt(tEnc)
	}
	return &r, nil
}

func (s *Store) AddServer(srv *Server3XUI) (int64, error) {
	now := time.Now().Unix()
	en := 0
	if srv.Enabled {
		en = 1
	}
	res, err := s.db.Exec(`INSERT INTO servers_3xui(name, panel_url, sub_base_url, username, password_enc, api_token_enc, inbounds_json, enabled, status, last_error, last_checked_at, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		srv.Name, strings.TrimRight(srv.PanelURL, "/"), strings.TrimRight(srv.SubBaseURL, "/"),
		srv.Username, s.Encrypt(srv.Password), s.Encrypt(srv.APIToken),
		srv.InboundsJSON, en, srv.Status, srv.LastError, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateServer(srv *Server3XUI) error {
	en := 0
	if srv.Enabled {
		en = 1
	}
	if srv.Password != "" || srv.APIToken != "" {
		_, err := s.db.Exec(`UPDATE servers_3xui SET name=?, panel_url=?, sub_base_url=?, username=?, password_enc=?, api_token_enc=?, inbounds_json=?, enabled=? WHERE id=?`,
			srv.Name, strings.TrimRight(srv.PanelURL, "/"), strings.TrimRight(srv.SubBaseURL, "/"),
			srv.Username, s.Encrypt(srv.Password), s.Encrypt(srv.APIToken), srv.InboundsJSON, en, srv.ID)
		return err
	}
	_, err := s.db.Exec(`UPDATE servers_3xui SET name=?, panel_url=?, sub_base_url=?, username=?, inbounds_json=?, enabled=? WHERE id=?`,
		srv.Name, strings.TrimRight(srv.PanelURL, "/"), strings.TrimRight(srv.SubBaseURL, "/"),
		srv.Username, srv.InboundsJSON, en, srv.ID)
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
	v := 0
	if next {
		v = 1
	}
	_, err = s.db.Exec("UPDATE servers_3xui SET enabled=? WHERE id=?", v, id)
	return next, err
}

func (s *Store) DeleteServer(id int64) error {
	_, err := s.db.Exec("DELETE FROM servers_3xui WHERE id=?", id)
	return err
}

// ── Categories ──

func (s *Store) ListCategories(onlyEnabled bool) ([]Category, error) {
	q := "SELECT id, name, description, sort_order, enabled, created_at FROM categories"
	if onlyEnabled {
		q += " WHERE enabled = 1"
	}
	q += " ORDER BY sort_order ASC, id ASC"
	rows, err := s.db.Query(q)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Category{}
	for rows.Next() {
		var c Category
		var en int
		if err := rows.Scan(&c.ID, &c.Name, &c.Description, &c.SortOrder, &en, &c.CreatedAt); err == nil {
			c.Enabled = en == 1
			out = append(out, c)
		}
	}
	return out, nil
}

func (s *Store) AddCategory(c *Category) (int64, error) {
	en := 1
	if !c.Enabled {
		en = 0
	}
	res, err := s.db.Exec("INSERT INTO categories(name, description, sort_order, enabled, created_at) VALUES(?,?,?,?,?)",
		c.Name, c.Description, c.SortOrder, en, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) DeleteCategory(id int64) error {
	_, err := s.db.Exec("DELETE FROM categories WHERE id=?", id)
	return err
}

// ── Products & Digital Stock ──

func (s *Store) ListProducts(categoryID int64, onlyEnabled bool) ([]Product, error) {
	q := `SELECT p.id, p.category_id, COALESCE(c.name,''), p.name, p.description, p.kind, p.server_id, COALESCE(sv.name,''),
	      p.inbound_ids, p.traffic_gb, p.duration_days, p.ip_limit, p.price_irr, p.price_usd, p.enabled, p.sort_order, p.created_at,
	      (SELECT COUNT(*) FROM stock_items si WHERE si.product_id = p.id AND si.sold = 0) AS stock_avail
	      FROM products p
	      LEFT JOIN categories c ON c.id = p.category_id
	      LEFT JOIN servers_3xui sv ON sv.id = p.server_id WHERE 1=1`
	var args []any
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
		if err := rows.Scan(&p.ID, &p.CategoryID, &p.CategoryName, &p.Name, &p.Description, &p.Kind, &p.ServerID, &p.ServerName,
			&p.InboundIDs, &p.TrafficGB, &p.DurationDays, &p.IPLimit, &p.PriceIRR, &p.PriceUSD, &en, &p.SortOrder, &p.CreatedAt, &p.StockAvail); err == nil {
			p.Enabled = en == 1
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *Store) GetProduct(id int64) (*Product, error) {
	var p Product
	var en int
	err := s.db.QueryRow(`SELECT p.id, p.category_id, COALESCE(c.name,''), p.name, p.description, p.kind, p.server_id, COALESCE(sv.name,''),
	      p.inbound_ids, p.traffic_gb, p.duration_days, p.ip_limit, p.price_irr, p.price_usd, p.enabled, p.sort_order, p.created_at,
	      (SELECT COUNT(*) FROM stock_items si WHERE si.product_id = p.id AND si.sold = 0)
	      FROM products p
	      LEFT JOIN categories c ON c.id = p.category_id
	      LEFT JOIN servers_3xui sv ON sv.id = p.server_id WHERE p.id = ?`, id).
		Scan(&p.ID, &p.CategoryID, &p.CategoryName, &p.Name, &p.Description, &p.Kind, &p.ServerID, &p.ServerName,
			&p.InboundIDs, &p.TrafficGB, &p.DurationDays, &p.IPLimit, &p.PriceIRR, &p.PriceUSD, &en, &p.SortOrder, &p.CreatedAt, &p.StockAvail)
	if err != nil {
		return nil, err
	}
	p.Enabled = en == 1
	return &p, nil
}

func (s *Store) AddProduct(p *Product) (int64, error) {
	en := 1
	if !p.Enabled {
		en = 0
	}
	res, err := s.db.Exec(`INSERT INTO products(category_id, name, description, kind, server_id, inbound_ids, traffic_gb, duration_days, ip_limit, price_irr, price_usd, enabled, sort_order, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.CategoryID, p.Name, p.Description, p.Kind, p.ServerID, p.InboundIDs, p.TrafficGB, p.DurationDays, p.IPLimit, p.PriceIRR, p.PriceUSD, en, p.SortOrder, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateProduct(p *Product) error {
	en := 0
	if p.Enabled {
		en = 1
	}
	_, err := s.db.Exec(`UPDATE products SET category_id=?, name=?, description=?, kind=?, server_id=?, inbound_ids=?, traffic_gb=?, duration_days=?, ip_limit=?, price_irr=?, price_usd=?, enabled=?, sort_order=? WHERE id=?`,
		p.CategoryID, p.Name, p.Description, p.Kind, p.ServerID, p.InboundIDs, p.TrafficGB, p.DurationDays, p.IPLimit, p.PriceIRR, p.PriceUSD, en, p.SortOrder, p.ID)
	return err
}

func (s *Store) DeleteProduct(id int64) error {
	_, _ = s.db.Exec("DELETE FROM stock_items WHERE product_id=? AND sold=0", id)
	_, err := s.db.Exec("DELETE FROM products WHERE id=?", id)
	return err
}

func (s *Store) AddStockItemsBulk(productID int64, lines []string, note string) (int, error) {
	now := time.Now().Unix()
	added := 0
	for _, ln := range lines {
		ln = strings.TrimSpace(ln)
		if ln == "" {
			continue
		}
		if _, err := s.db.Exec("INSERT INTO stock_items(product_id, payload_enc, note, sold, created_at) VALUES(?,?,?,0,?)",
			productID, s.Encrypt(ln), note, now); err == nil {
			added++
		}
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
		if err := rows.Scan(&it.ID, &it.ProductID, &enc, &it.Note, &sold, &it.OrderID, &it.SoldToUser, &it.CreatedAt, &it.SoldAt); err == nil {
			it.Payload = s.Decrypt(enc)
			it.Sold = sold == 1
			out = append(out, it)
		}
	}
	return out, nil
}

func (s *Store) DeleteStockItem(id int64) error {
	_, err := s.db.Exec("DELETE FROM stock_items WHERE id=? AND sold=0", id)
	return err
}

// ClaimOneStockItem atomically pops one unsold digital stock item for an order.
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

// ── Users ──

func (s *Store) UpsertUser(id int64, username, fullName, defaultLang string) (*User, error) {
	now := time.Now().Unix()
	if defaultLang != "en" {
		defaultLang = "fa"
	}
	_, err := s.db.Exec(`INSERT INTO users(id, username, full_name, balance_irr, blocked, lang, created_at, last_seen_at)
		VALUES(?,?,?,0,0,?,?,?)
		ON CONFLICT(id) DO UPDATE SET username=excluded.username, full_name=excluded.full_name, last_seen_at=excluded.last_seen_at`,
		id, username, fullName, defaultLang, now, now)
	if err != nil {
		return nil, err
	}
	return s.GetUser(id)
}

func (s *Store) GetUser(id int64) (*User, error) {
	var u User
	var blk int
	err := s.db.QueryRow(`SELECT id, username, full_name, balance_irr, blocked, lang, created_at, last_seen_at,
		(SELECT COUNT(*) FROM orders o WHERE o.user_id = users.id) FROM users WHERE id = ?`, id).
		Scan(&u.ID, &u.Username, &u.FullName, &u.BalanceIRR, &blk, &u.Lang, &u.CreatedAt, &u.LastSeenAt, &u.OrderCount)
	if err != nil {
		return nil, err
	}
	u.Blocked = blk == 1
	return &u, nil
}

func (s *Store) ListUsers(query string, limit, offset int) ([]User, int, error) {
	if limit <= 0 || limit > 100 {
		limit = 30
	}
	where := ""
	var args []any
	if q := strings.TrimSpace(query); q != "" {
		where = " WHERE CAST(id AS TEXT) LIKE ? OR username LIKE ? OR full_name LIKE ?"
		pat := "%" + q + "%"
		args = []any{pat, pat, pat}
	}
	var total int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM users"+where, args...).Scan(&total)
	qArgs := append(append([]any{}, args...), limit, offset)
	rows, err := s.db.Query(`SELECT id, username, full_name, balance_irr, blocked, lang, created_at, last_seen_at,
		(SELECT COUNT(*) FROM orders o WHERE o.user_id = users.id) FROM users`+where+` ORDER BY created_at DESC LIMIT ? OFFSET ?`, qArgs...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []User{}
	for rows.Next() {
		var u User
		var blk int
		if err := rows.Scan(&u.ID, &u.Username, &u.FullName, &u.BalanceIRR, &blk, &u.Lang, &u.CreatedAt, &u.LastSeenAt, &u.OrderCount); err == nil {
			u.Blocked = blk == 1
			out = append(out, u)
		}
	}
	return out, total, nil
}

func (s *Store) AdjustUserBalance(id, delta int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var bal int64
	if err := s.db.QueryRow("SELECT balance_irr FROM users WHERE id=?", id).Scan(&bal); err != nil {
		return 0, err
	}
	next := bal + delta
	if next < 0 {
		next = 0
	}
	_, err := s.db.Exec("UPDATE users SET balance_irr=? WHERE id=?", next, id)
	return next, err
}

func (s *Store) DeductUserBalanceAtomic(id, cost int64) (int64, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var bal int64
	if err := s.db.QueryRow("SELECT balance_irr FROM users WHERE id=?", id).Scan(&bal); err != nil {
		return 0, err
	}
	if bal < cost {
		return bal, errors.New("insufficient wallet balance")
	}
	next := bal - cost
	_, err := s.db.Exec("UPDATE users SET balance_irr=? WHERE id=?", next, id)
	return next, err
}

func (s *Store) SetUserBlocked(id int64, blocked bool) error {
	v := 0
	if blocked {
		v = 1
	}
	_, err := s.db.Exec("UPDATE users SET blocked=? WHERE id=?", v, id)
	return err
}

func (s *Store) SetUserLang(id int64, lang string) error {
	if lang != "en" {
		lang = "fa"
	}
	_, err := s.db.Exec("UPDATE users SET lang=? WHERE id=?", lang, id)
	return err
}

// ── Orders ──

func (s *Store) CreateOrder(o *Order) (int64, error) {
	res, err := s.db.Exec(`INSERT INTO orders(order_code, user_id, product_id, product_name, product_kind, server_id, amount_irr, amount_usd, status, client_email, client_uuid, sub_id, sub_url, delivered_data, expires_at, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		o.OrderCode, o.UserID, o.ProductID, o.ProductName, o.ProductKind, o.ServerID, o.AmountIRR, o.AmountUSD,
		o.Status, o.ClientEmail, o.ClientUUID, o.SubID, o.SubURL, o.DeliveredData, o.ExpiresAt, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateOrderDelivery(id int64, status, email, uuid, subID, subURL, deliveredData string, expiresAt int64) error {
	_, err := s.db.Exec(`UPDATE orders SET status=?, client_email=?, client_uuid=?, sub_id=?, sub_url=?, delivered_data=?, expires_at=? WHERE id=?`,
		status, email, uuid, subID, subURL, deliveredData, expiresAt, id)
	return err
}

func (s *Store) GetOrder(id int64) (*Order, error) {
	var o Order
	err := s.db.QueryRow(`SELECT o.id, o.order_code, o.user_id, COALESCE(u.username,''), o.product_id, o.product_name, o.product_kind, o.server_id,
		o.amount_irr, o.amount_usd, o.status, o.client_email, o.client_uuid, o.sub_id, o.sub_url, o.delivered_data, o.expires_at, o.created_at
		FROM orders o LEFT JOIN users u ON u.id = o.user_id WHERE o.id = ?`, id).
		Scan(&o.ID, &o.OrderCode, &o.UserID, &o.Username, &o.ProductID, &o.ProductName, &o.ProductKind, &o.ServerID,
			&o.AmountIRR, &o.AmountUSD, &o.Status, &o.ClientEmail, &o.ClientUUID, &o.SubID, &o.SubURL, &o.DeliveredData, &o.ExpiresAt, &o.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &o, nil
}

func (s *Store) ListOrders(userID int64, limit int) ([]Order, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT o.id, o.order_code, o.user_id, COALESCE(u.username,''), o.product_id, o.product_name, o.product_kind, o.server_id,
		o.amount_irr, o.amount_usd, o.status, o.client_email, o.client_uuid, o.sub_id, o.sub_url, o.delivered_data, o.expires_at, o.created_at
		FROM orders o LEFT JOIN users u ON u.id = o.user_id`
	var args []any
	if userID > 0 {
		q += " WHERE o.user_id = ?"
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
		if err := rows.Scan(&o.ID, &o.OrderCode, &o.UserID, &o.Username, &o.ProductID, &o.ProductName, &o.ProductKind, &o.ServerID,
			&o.AmountIRR, &o.AmountUSD, &o.Status, &o.ClientEmail, &o.ClientUUID, &o.SubID, &o.SubURL, &o.DeliveredData, &o.ExpiresAt, &o.CreatedAt); err == nil {
			out = append(out, o)
		}
	}
	return out, nil
}

// ── Payments ──

func (s *Store) CreatePayment(p *Payment) (int64, error) {
	now := time.Now().Unix()
	res, err := s.db.Exec(`INSERT INTO payments(ref_code, user_id, order_id, method, amount_irr, amount_usd, status, external_id, pay_url, receipt_note, admin_note, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.RefCode, p.UserID, p.OrderID, p.Method, p.AmountIRR, p.AmountUSD, p.Status, p.ExternalID, p.PayURL, p.ReceiptNote, p.AdminNote, now, now)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) GetPayment(id int64) (*Payment, error) {
	var p Payment
	err := s.db.QueryRow(`SELECT p.id, p.ref_code, p.user_id, COALESCE(u.username,''), p.order_id, p.method, p.amount_irr, p.amount_usd, p.status, p.external_id, p.pay_url, p.receipt_note, p.admin_note, p.created_at, p.updated_at
		FROM payments p LEFT JOIN users u ON u.id = p.user_id WHERE p.id = ?`, id).
		Scan(&p.ID, &p.RefCode, &p.UserID, &p.Username, &p.OrderID, &p.Method, &p.AmountIRR, &p.AmountUSD, &p.Status, &p.ExternalID, &p.PayURL, &p.ReceiptNote, &p.AdminNote, &p.CreatedAt, &p.UpdatedAt)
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

func (s *Store) ListPayments(status string, limit int) ([]Payment, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	q := `SELECT p.id, p.ref_code, p.user_id, COALESCE(u.username,''), p.order_id, p.method, p.amount_irr, p.amount_usd, p.status, p.external_id, p.pay_url, p.receipt_note, p.admin_note, p.created_at, p.updated_at
		FROM payments p LEFT JOIN users u ON u.id = p.user_id`
	var args []any
	if status != "" {
		q += " WHERE p.status = ?"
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
		if err := rows.Scan(&p.ID, &p.RefCode, &p.UserID, &p.Username, &p.OrderID, &p.Method, &p.AmountIRR, &p.AmountUSD, &p.Status, &p.ExternalID, &p.PayURL, &p.ReceiptNote, &p.AdminNote, &p.CreatedAt, &p.UpdatedAt); err == nil {
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *Store) UpdatePaymentReceipt(id int64, note, status string) error {
	_, err := s.db.Exec("UPDATE payments SET receipt_note=?, status=?, updated_at=? WHERE id=?", note, status, time.Now().Unix(), id)
	return err
}

// ClaimPaymentPaid atomically transitions a non-paid payment to "paid" to guarantee idempotency.
func (s *Store) ClaimPaymentPaid(id int64, adminNote string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	res, err := s.db.Exec("UPDATE payments SET status='paid', admin_note=?, updated_at=? WHERE id=? AND status <> 'paid'", adminNote, time.Now().Unix(), id)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}

func (s *Store) RejectPayment(id int64, adminNote string) error {
	_, err := s.db.Exec("UPDATE payments SET status='rejected', admin_note=?, updated_at=? WHERE id=? AND status <> 'paid'", adminNote, time.Now().Unix(), id)
	return err
}

// FindMatchingWaitingCardPayment matches a unique waiting card-to-card payment by exact Toman amount within recent window.
func (s *Store) FindMatchingWaitingCardPayment(amountIRR int64, maxAgeSec int64) (*Payment, error) {
	cutoff := time.Now().Unix() - maxAgeSec
	rows, err := s.db.Query("SELECT id FROM payments WHERE method='card_to_card' AND status IN ('pending','waiting') AND amount_irr=? AND created_at>=? ORDER BY id DESC LIMIT 2", amountIRR, cutoff)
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

// ── Dashboard Stats ──

type DashboardStats struct {
	ServersTotal   int   `json:"servers_total"`
	ServersOnline  int   `json:"servers_online"`
	UsersTotal     int   `json:"users_total"`
	OrdersActive   int   `json:"orders_active"`
	PaymentsWait   int   `json:"payments_wait"`
	RevenueIRR     int64 `json:"revenue_irr"`
	StockAvailable int   `json:"stock_available"`
}

func (s *Store) GetDashboardStats() DashboardStats {
	var st DashboardStats
	_ = s.db.QueryRow("SELECT COUNT(*) FROM servers_3xui").Scan(&st.ServersTotal)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM servers_3xui WHERE enabled=1 AND status='online'").Scan(&st.ServersOnline)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM users").Scan(&st.UsersTotal)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM orders WHERE status IN ('active','delivered')").Scan(&st.OrdersActive)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM payments WHERE status='waiting'").Scan(&st.PaymentsWait)
	_ = s.db.QueryRow("SELECT COALESCE(SUM(amount_irr),0) FROM payments WHERE status='paid'").Scan(&st.RevenueIRR)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM stock_items WHERE sold=0").Scan(&st.StockAvailable)
	return st
}
