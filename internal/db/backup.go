package db

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

type BotBackupPackage struct {
	FormatVersion     int                `json:"format_version"`
	ExportedAt        int64              `json:"exported_at"`
	SourceBotID       int64              `json:"source_bot_id"`
	BotName           string             `json:"bot_name"`
	BotUsername       string             `json:"bot_username,omitempty"`
	Settings          Settings           `json:"settings"`
	Servers           []Server3XUI       `json:"servers"`
	Categories        []Category         `json:"categories"`
	UserGroups        []UserGroup        `json:"user_groups"`
	Presets           []Preset           `json:"presets"`
	Products          []Product          `json:"products"`
	StockItems        []StockItem        `json:"stock_items"`
	Users             []User             `json:"users"`
	Orders            []Order            `json:"orders"`
	Payments          []Payment          `json:"payments"`
	Coupons           []Coupon           `json:"coupons"`
	CouponUses        []CouponUse        `json:"coupon_uses,omitempty"`
	Tickets           []Ticket           `json:"tickets"`
	TGAdmins          []TGAdmin          `json:"tg_admins"`
	AdminOps          []AdminBotOperator `json:"admin_ops"`
	AdminActivities   []AdminActivity    `json:"admin_activities,omitempty"`
	GiftCards         []GiftCard         `json:"gift_cards"`
	Tutorials         []Tutorial         `json:"tutorials"`
	Agents            []Agent            `json:"agents,omitempty"`
	BindTokens        []ServiceBindToken `json:"bind_tokens,omitempty"`
	SMSDedup          []SMSWebhookDedup  `json:"sms_dedup,omitempty"`
	AuditLogs         []AuditLog         `json:"audit_logs,omitempty"`
	OrderSeq          int64              `json:"order_seq,omitempty"`
	DetectedOpsGroups string             `json:"detected_ops_groups,omitempty"`
	LastAutoBotBackup int64              `json:"last_auto_bot_backup,omitempty"`
	LastNightlyReport string             `json:"last_nightly_report,omitempty"`
}

func (s *Store) ExportBotBackupJSON(botID int64) ([]byte, error) {
	return s.exportBotBackupJSON(botID, true)
}

func (s *Store) exportBotBackupJSON(botID int64, pretty bool) ([]byte, error) {
	botID = normBotID(botID)
	bi, err := s.GetBot(botID, false)
	if err != nil {
		return nil, fmt.Errorf("ربات #%d یافت نشد", botID)
	}
	pkg := BotBackupPackage{
		FormatVersion:     3,
		ExportedAt:        time.Now().Unix(),
		SourceBotID:       botID,
		BotName:           bi.Name,
		BotUsername:       bi.BotUsername,
		Settings:          s.GetBotSettings(botID),
		DetectedOpsGroups: s.GetSettingRaw(fmt.Sprintf("detected_ops_groups_bot_%d", botID)),
		LastNightlyReport: s.GetSettingRaw(fmt.Sprintf("last_nightly_report_bot_%d", botID)),
	}
	if v, perr := strconv.ParseInt(strings.TrimSpace(s.GetSettingRaw(fmt.Sprintf("order_seq_%d", botID))), 10, 64); perr == nil && v > 0 {
		pkg.OrderSeq = v
	}
	if v, perr := strconv.ParseInt(strings.TrimSpace(s.GetSettingRaw(fmt.Sprintf("last_auto_bot_backup_%d", botID))), 10, 64); perr == nil && v > 0 {
		pkg.LastAutoBotBackup = v
	}

	if pkg.Servers, err = s.ListServers(botID, true); err != nil {
		return nil, fmt.Errorf("export servers: %w", err)
	}
	if pkg.Categories, err = s.ListCategories(botID, false); err != nil {
		return nil, fmt.Errorf("export categories: %w", err)
	}
	if pkg.UserGroups, err = s.ListUserGroups(botID); err != nil {
		return nil, fmt.Errorf("export user groups: %w", err)
	}
	if pkg.Presets, err = s.ListPresets(botID); err != nil {
		return nil, fmt.Errorf("export presets: %w", err)
	}
	if pkg.Products, err = s.ListProducts(botID, 0, false); err != nil {
		return nil, fmt.Errorf("export products: %w", err)
	}

	// Stock items
	pkg.StockItems = []StockItem{}
	sRows, serr := s.db.Query(`SELECT si.id, si.product_id, si.payload_enc, si.note, si.sold, si.order_id, si.sold_to_user, si.created_at, si.sold_at
		FROM stock_items si INNER JOIN products p ON p.id = si.product_id WHERE p.bot_id = ? ORDER BY si.id ASC`, botID)
	if serr != nil {
		return nil, fmt.Errorf("export stock items: %w", serr)
	}
	for sRows.Next() {
		var it StockItem
		var pEnc string
		var soldInt int
		if err := sRows.Scan(&it.ID, &it.ProductID, &pEnc, &it.Note, &soldInt, &it.OrderID, &it.SoldToUser, &it.CreatedAt, &it.SoldAt); err != nil {
			sRows.Close()
			return nil, fmt.Errorf("scan stock item: %w", err)
		}
		it.Payload = s.Decrypt(pEnc)
		it.Sold = soldInt == 1
		pkg.StockItems = append(pkg.StockItems, it)
	}
	sRows.Close()

	// All users (including lucky wheel state)
	pkg.Users = []User{}
	uRows, uerr := s.db.Query(`SELECT u.id, u.bot_id, u.username, u.full_name, u.balance_irr, u.blocked, COALESCE(u.lite_mode,0), u.lang, COALESCE(u.lang_chosen,0), u.group_id, COALESCE(g.name,''), COALESCE(u.user_category,''), COALESCE(u.rules_accepted,0), COALESCE(u.trial_used,0), COALESCE(u.referred_by,0), COALESCE(u.referral_earnings_irr,0), COALESCE(u.last_wheel_at,0), COALESCE(u.wheel_spins_used,0), u.created_at, u.last_seen_at
		FROM users u LEFT JOIN user_groups g ON g.id = u.group_id AND g.bot_id = u.bot_id WHERE u.bot_id = ? ORDER BY u.uid ASC`, botID)
	if uerr != nil {
		return nil, fmt.Errorf("export users: %w", uerr)
	}
	for uRows.Next() {
		var u User
		var blk, lm, lc, ra int
		if err := uRows.Scan(&u.ID, &u.BotID, &u.Username, &u.FullName, &u.BalanceIRR, &blk, &lm, &u.Lang, &lc, &u.GroupID, &u.GroupName, &u.UserCategory, &ra, &u.TrialUsed, &u.ReferredBy, &u.ReferralEarningsIRR, &u.LastWheelAt, &u.WheelSpinsUsed, &u.CreatedAt, &u.LastSeenAt); err != nil {
			uRows.Close()
			return nil, fmt.Errorf("scan user: %w", err)
		}
		u.Blocked = blk == 1
		u.LiteMode = lm == 1
		u.LangChosen = lc == 1
		u.RulesAccepted = ra == 1
		pkg.Users = append(pkg.Users, u)
	}
	uRows.Close()

	// All orders (chronological ASC order)
	pkg.Orders = []Order{}
	oRows, oerr := s.db.Query(`SELECT o.id, o.bot_id, o.order_code, o.user_id, COALESCE(u.username,''), o.product_id, o.product_name, o.product_kind, o.server_id,
		o.amount_irr, o.amount_usd, o.status, o.client_email, o.client_uuid, o.sub_id, o.sub_url, o.delivered_data, o.expires_at, COALESCE(o.expiry_notified,0), COALESCE(o.expiry_notified_day,0), COALESCE(o.traffic_notified,0), COALESCE(o.created_by_admin_id,0), o.created_at
		FROM orders o LEFT JOIN users u ON u.bot_id = o.bot_id AND u.id = o.user_id WHERE o.bot_id = ? ORDER BY o.id ASC`, botID)
	if oerr != nil {
		return nil, fmt.Errorf("export orders: %w", oerr)
	}
	for oRows.Next() {
		var o Order
		var expN int
		if err := oRows.Scan(&o.ID, &o.BotID, &o.OrderCode, &o.UserID, &o.Username, &o.ProductID, &o.ProductName, &o.ProductKind, &o.ServerID,
			&o.AmountIRR, &o.AmountUSD, &o.Status, &o.ClientEmail, &o.ClientUUID, &o.SubID, &o.SubURL, &o.DeliveredData, &o.ExpiresAt, &expN, &o.ExpiryNotifiedDay, &o.TrafficNotified, &o.CreatedByAdminID, &o.CreatedAt); err != nil {
			oRows.Close()
			return nil, fmt.Errorf("scan order: %w", err)
		}
		o.ExpiryNotified = expN == 1
		pkg.Orders = append(pkg.Orders, o)
	}
	oRows.Close()

	// All payments
	pkg.Payments = []Payment{}
	pRows, perr := s.db.Query(`SELECT p.id, p.bot_id, p.ref_code, p.user_id, COALESCE(u.username,''), p.order_id, p.method, p.amount_irr, p.amount_usd, p.status, p.external_id, p.pay_url, p.receipt_note, COALESCE(p.receipt_file_id,''), COALESCE(p.receipt_type,''), COALESCE(p.admin_msg_refs,''), p.admin_note, p.created_at, p.updated_at
		FROM payments p LEFT JOIN users u ON u.bot_id = p.bot_id AND u.id = p.user_id WHERE p.bot_id = ? ORDER BY p.id ASC`, botID)
	if perr != nil {
		return nil, fmt.Errorf("export payments: %w", perr)
	}
	for pRows.Next() {
		var p Payment
		if err := pRows.Scan(&p.ID, &p.BotID, &p.RefCode, &p.UserID, &p.Username, &p.OrderID, &p.Method, &p.AmountIRR, &p.AmountUSD, &p.Status, &p.ExternalID, &p.PayURL, &p.ReceiptNote, &p.ReceiptFileID, &p.ReceiptType, &p.AdminMsgRefs, &p.AdminNote, &p.CreatedAt, &p.UpdatedAt); err != nil {
			pRows.Close()
			return nil, fmt.Errorf("scan payment: %w", err)
		}
		pkg.Payments = append(pkg.Payments, p)
	}
	pRows.Close()

	// Coupons & CouponUses
	if pkg.Coupons, err = s.ListCoupons(botID); err != nil {
		return nil, fmt.Errorf("export coupons: %w", err)
	}
	pkg.CouponUses = []CouponUse{}
	cuRows, cuerr := s.db.Query(`SELECT cu.id, cu.coupon_id, cu.user_id, cu.order_id, cu.created_at
		FROM coupon_uses cu INNER JOIN coupons c ON c.id = cu.coupon_id WHERE c.bot_id = ? ORDER BY cu.id ASC`, botID)
	if cuerr != nil {
		return nil, fmt.Errorf("export coupon_uses: %w", cuerr)
	}
	for cuRows.Next() {
		var cu CouponUse
		if err := cuRows.Scan(&cu.ID, &cu.CouponID, &cu.UserID, &cu.OrderID, &cu.CreatedAt); err != nil {
			cuRows.Close()
			return nil, fmt.Errorf("scan coupon_use: %w", err)
		}
		pkg.CouponUses = append(pkg.CouponUses, cu)
	}
	cuRows.Close()

	// Tickets
	pkg.Tickets = []Ticket{}
	tRows, terr := s.db.Query(`SELECT t.id, t.bot_id, t.user_id, COALESCE(u.username,''), COALESCE(u.full_name,''), t.subject, t.message, t.admin_reply, t.status, COALESCE(t.group_chat_id,0), COALESCE(t.group_msg_id,0), t.created_at, t.updated_at
		FROM tickets t LEFT JOIN users u ON u.bot_id = t.bot_id AND u.id = t.user_id WHERE t.bot_id = ? ORDER BY t.id ASC`, botID)
	if terr != nil {
		return nil, fmt.Errorf("export tickets: %w", terr)
	}
	for tRows.Next() {
		var t Ticket
		if err := tRows.Scan(&t.ID, &t.BotID, &t.UserID, &t.Username, &t.FullName, &t.Subject, &t.Message, &t.AdminReply, &t.Status, &t.GroupChatID, &t.GroupMsgID, &t.CreatedAt, &t.UpdatedAt); err != nil {
			tRows.Close()
			return nil, fmt.Errorf("scan ticket: %w", err)
		}
		pkg.Tickets = append(pkg.Tickets, t)
	}
	tRows.Close()

	// TG Admins, Admin Bot Operators & Activities
	if pkg.TGAdmins, err = s.ListTGAdmins(botID); err != nil {
		return nil, fmt.Errorf("export tg_admins: %w", err)
	}
	if pkg.AdminOps, err = s.ListAdminBotOperators(botID); err != nil {
		return nil, fmt.Errorf("export admin_ops: %w", err)
	}
	pkg.AdminActivities = []AdminActivity{}
	aaRows, aaerr := s.db.Query(`SELECT id, bot_id, admin_id, admin_tg_id, admin_name, action, target_email, server_id, server_name, volume_gb, days, cost_irr, note, created_at
		FROM admin_activities WHERE bot_id = ? ORDER BY id ASC`, botID)
	if aaerr != nil {
		return nil, fmt.Errorf("export admin_activities: %w", aaerr)
	}
	for aaRows.Next() {
		var a AdminActivity
		if err := aaRows.Scan(&a.ID, &a.BotID, &a.AdminID, &a.AdminTGID, &a.AdminName, &a.Action, &a.TargetEmail, &a.ServerID, &a.ServerName, &a.VolumeGB, &a.Days, &a.CostIRR, &a.Note, &a.CreatedAt); err != nil {
			aaRows.Close()
			return nil, fmt.Errorf("scan admin_activity: %w", err)
		}
		pkg.AdminActivities = append(pkg.AdminActivities, a)
	}
	aaRows.Close()

	// Gift Cards
	pkg.GiftCards = []GiftCard{}
	gRows, gerr := s.db.Query(`SELECT id, bot_id, code, amount_irr, note, card_title, target_user_id, target_category_id, target_product_id, used, used_by, used_at, created_at FROM gift_cards WHERE bot_id = ? ORDER BY id ASC`, botID)
	if gerr != nil {
		return nil, fmt.Errorf("export gift_cards: %w", gerr)
	}
	for gRows.Next() {
		var g GiftCard
		var uInt int
		if err := gRows.Scan(&g.ID, &g.BotID, &g.Code, &g.AmountIRR, &g.Note, &g.CardTitle, &g.TargetUserID, &g.TargetCategoryID, &g.TargetProductID, &uInt, &g.UsedBy, &g.UsedAt, &g.CreatedAt); err != nil {
			gRows.Close()
			return nil, fmt.Errorf("scan gift_card: %w", err)
		}
		g.Used = uInt == 1
		pkg.GiftCards = append(pkg.GiftCards, g)
	}
	gRows.Close()

	// Tutorials & Agents
	if pkg.Tutorials, err = s.ListTutorials(botID, "", false); err != nil {
		return nil, fmt.Errorf("export tutorials: %w", err)
	}
	if pkg.Agents, err = s.ListAgents(botID); err != nil {
		return nil, fmt.Errorf("export agents: %w", err)
	}

	// Service bind tokens (inline @ binding)
	pkg.BindTokens = []ServiceBindToken{}
	btRows, bterr := s.db.Query(`SELECT id, bot_id, token, order_id, server_id, client_email, client_uuid, sub_id, sub_url,
		expires_at_service, product_name, created_by_tg_id, created_by_admin_id,
		claimed_by_tg_id, claimed_order_id, claimed_at, token_expires_at, created_at
		FROM service_bind_tokens WHERE bot_id = ? ORDER BY id ASC`, botID)
	if bterr != nil {
		return nil, fmt.Errorf("export bind_tokens: %w", bterr)
	}
	for btRows.Next() {
		var bt ServiceBindToken
		if err := btRows.Scan(&bt.ID, &bt.BotID, &bt.Token, &bt.OrderID, &bt.ServerID, &bt.ClientEmail, &bt.ClientUUID, &bt.SubID, &bt.SubURL,
			&bt.ExpiresAtService, &bt.ProductName, &bt.CreatedByTGID, &bt.CreatedByAdminID,
			&bt.ClaimedByTGID, &bt.ClaimedOrderID, &bt.ClaimedAt, &bt.TokenExpiresAt, &bt.CreatedAt); err != nil {
			btRows.Close()
			return nil, fmt.Errorf("scan bind_token: %w", err)
		}
		pkg.BindTokens = append(pkg.BindTokens, bt)
	}
	btRows.Close()

	// SMS webhook dedup keys
	pkg.SMSDedup = []SMSWebhookDedup{}
	sdRows, sderr := s.db.Query(`SELECT dedup_key, bot_id, payment_id, created_at FROM sms_webhook_dedup WHERE bot_id = ? ORDER BY created_at ASC`, botID)
	if sderr != nil {
		return nil, fmt.Errorf("export sms_dedup: %w", sderr)
	}
	for sdRows.Next() {
		var sd SMSWebhookDedup
		if err := sdRows.Scan(&sd.DedupKey, &sd.BotID, &sd.PaymentID, &sd.CreatedAt); err != nil {
			sdRows.Close()
			return nil, fmt.Errorf("scan sms_dedup: %w", err)
		}
		pkg.SMSDedup = append(pkg.SMSDedup, sd)
	}
	sdRows.Close()

	// Audit logs (scoped to this bot, capped at latest 5000 rows to avoid bloat)
	pkg.AuditLogs = []AuditLog{}
	alRows, alerr := s.db.Query(`SELECT id, bot_id, actor, action, detail, ip, created_at FROM audit_logs WHERE bot_id = ? ORDER BY id DESC LIMIT 5000`, botID)
	if alerr != nil {
		return nil, fmt.Errorf("export audit_logs: %w", alerr)
	}
	for alRows.Next() {
		var al AuditLog
		if err := alRows.Scan(&al.ID, &al.BotID, &al.Actor, &al.Action, &al.Detail, &al.IP, &al.CreatedAt); err != nil {
			alRows.Close()
			return nil, fmt.Errorf("scan audit_log: %w", err)
		}
		pkg.AuditLogs = append(pkg.AuditLogs, al)
	}
	alRows.Close()
	// Reverse audit logs into ascending chronological order
	for i, j := 0, len(pkg.AuditLogs)-1; i < j; i, j = i+1, j-1 {
		pkg.AuditLogs[i], pkg.AuditLogs[j] = pkg.AuditLogs[j], pkg.AuditLogs[i]
	}

	if pretty {
		return json.MarshalIndent(pkg, "", "  ")
	}
	return json.Marshal(pkg)
}

// BuildBotBackupZip builds a complete self-contained per-bot ZIP archive containing
// the decrypted bot JSON export plus the bot's welcome banner & QR background images
// (including legacy bot #1 filenames welcome_banner.img / qr_bg.img).
func (s *Store) BuildBotBackupZip(botID int64) ([]byte, error) {
	botID = normBotID(botID)
	jsonBytes, err := s.ExportBotBackupJSON(botID)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	fw, err := zw.Create(fmt.Sprintf("mbot-bot%d-backup.json", botID))
	if err != nil {
		_ = zw.Close()
		return nil, err
	}
	if _, err := fw.Write(jsonBytes); err != nil {
		_ = zw.Close()
		return nil, err
	}

	addAsset := func(dstName string, candidates ...string) error {
		for _, cand := range candidates {
			if ab, rerr := os.ReadFile(filepath.Join(s.dataDir, cand)); rerr == nil && len(ab) > 0 {
				afw, cerr := zw.Create("assets/" + dstName)
				if cerr != nil {
					return cerr
				}
				_, werr := afw.Write(ab)
				return werr
			}
		}
		return nil
	}
	wbCands := []string{fmt.Sprintf("welcome_banner_%d.img", botID)}
	qrCands := []string{fmt.Sprintf("qr_bg_%d.img", botID)}
	if botID == 1 {
		wbCands = append(wbCands, "welcome_banner.img")
		qrCands = append(qrCands, "qr_bg.img")
	}
	if err := addAsset(fmt.Sprintf("welcome_banner_%d.img", botID), wbCands...); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := addAsset(fmt.Sprintf("qr_bg_%d.img", botID), qrCands...); err != nil {
		_ = zw.Close()
		return nil, err
	}
	if err := zw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func (s *Store) RestoreBotBackupJSON(botID int64, raw []byte) (map[string]int, error) {
	return s.RestoreBotBackupJSONWithRole(botID, raw, true)
}

func (s *Store) RestoreBotBackupJSONWithRole(botID int64, raw []byte, isSuper bool) (map[string]int, error) {
	botID = normBotID(botID)
	var pkg BotBackupPackage
	if err := json.Unmarshal(raw, &pkg); err != nil {
		return nil, errors.New("فرمت فایل بکاپ ربات (JSON) نامعتبر است")
	}
	if pkg.FormatVersion <= 0 || (pkg.BotName == "" && pkg.Settings.BrandName == "") {
		return nil, errors.New("فایل انتخاب‌شده یک بکاپ معتبر ربات MBot نیست")
	}

	prevSt := s.GetBotSettings(botID)
	isMaster := botID == 1
	if bi, berr := s.GetBot(botID, false); berr == nil && bi.IsMaster {
		isMaster = true
	}

	s.mu.Lock()
	defer s.mu.Unlock()

	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer func() {
		if tx != nil {
			_ = tx.Rollback()
		}
	}()

	wipeStmts := []string{
		"DELETE FROM stock_items WHERE product_id IN (SELECT id FROM products WHERE bot_id=?)",
		"DELETE FROM coupon_uses WHERE coupon_id IN (SELECT id FROM coupons WHERE bot_id=?)",
		"DELETE FROM admin_activities WHERE bot_id=?",
		"DELETE FROM service_bind_tokens WHERE bot_id=?",
		"DELETE FROM sms_webhook_dedup WHERE bot_id=?",
		"DELETE FROM audit_logs WHERE bot_id=?",
		"DELETE FROM agents WHERE bot_id=?",
		"DELETE FROM servers_3xui WHERE bot_id=?",
		"DELETE FROM categories WHERE bot_id=?",
		"DELETE FROM user_groups WHERE bot_id=?",
		"DELETE FROM presets WHERE bot_id=?",
		"DELETE FROM products WHERE bot_id=?",
		"DELETE FROM users WHERE bot_id=?",
		"DELETE FROM orders WHERE bot_id=?",
		"DELETE FROM payments WHERE bot_id=?",
		"DELETE FROM coupons WHERE bot_id=?",
		"DELETE FROM tickets WHERE bot_id=?",
		"DELETE FROM admin_bot_users WHERE bot_id=?",
		"DELETE FROM gift_cards WHERE bot_id=?",
		"DELETE FROM tutorials WHERE bot_id=?",
	}
	if isSuper || !isMaster {
		wipeStmts = append(wipeStmts, "DELETE FROM bot_tg_admins WHERE bot_id=?")
	}
	for _, q := range wipeStmts {
		if _, err := tx.Exec(q, botID); err != nil {
			return nil, fmt.Errorf("restore wipe failed: %w", err)
		}
	}

	counts := map[string]int{}
	srvMap := map[int64]int64{}
	catMap := map[int64]int64{}
	grpMap := map[int64]int64{}
	presetMap := map[int64]int64{}
	prodMap := map[int64]int64{}
	adminOpMap := map[int64]int64{}
	ordMap := map[int64]int64{}
	payMap := map[int64]int64{}
	couponMap := map[int64]int64{}
	now := time.Now().Unix()

	// 1. Servers (first so Settings, Presets, Products, Orders, Operators & BindTokens can remap server IDs)
	for _, sv := range pkg.Servers {
		res, err := tx.Exec(`INSERT INTO servers_3xui(bot_id, name, panel_url, sub_base_url, auth_mode, username, password_enc, api_token_enc, inbounds_json, show_qr, show_details, show_link, show_flags, enabled, status, last_error, last_checked_at, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, sv.Name, strings.TrimRight(sv.PanelURL, "/"), strings.TrimRight(sv.SubBaseURL, "/"),
			normAuthMode(sv.AuthMode), sv.Username, s.Encrypt(sv.Password), s.Encrypt(sv.APIToken),
			sv.InboundsJSON, b2i(sv.ShowQR), b2i(sv.ShowDetails), b2i(sv.ShowLink), b2i(sv.ShowFlags),
			b2i(sv.Enabled), sv.Status, sv.LastError, sv.LastCheckedAt, sv.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("restore server %q failed: %w", sv.Name, err)
		}
		if nid, _ := res.LastInsertId(); nid > 0 {
			srvMap[sv.ID] = nid
			counts["servers"]++
		}
	}

	// 2. Settings (now with remapped CustomPlanServerID & TrialServerID!)
	st := pkg.Settings
	if !isSuper {
		// Prevent non-superadmin bot_admin from overwriting global/superadmin settings via JSON backup
		st.AdminIDs = prevSt.AdminIDs
		st.SMTPHost = prevSt.SMTPHost
		st.SMTPPort = prevSt.SMTPPort
		st.SMTPUser = prevSt.SMTPUser
		st.SMTPPass = prevSt.SMTPPass
		st.SMTPFrom = prevSt.SMTPFrom
		st.UpdaterRepo = prevSt.UpdaterRepo
		st.UpdaterToken = prevSt.UpdaterToken
		st.UseProxyGitHub = prevSt.UseProxyGitHub
		st.SocksProxy = prevSt.SocksProxy
		st.MControlURL = prevSt.MControlURL
		st.MControlToken = prevSt.MControlToken
		st.MLicenseBundle = prevSt.MLicenseBundle
		st.MLicenseURL = prevSt.MLicenseURL
		st.MLicenseAPIKey = prevSt.MLicenseAPIKey
		st.MLicenseWebhookSecret = prevSt.MLicenseWebhookSecret
	}
	if st.CustomPlanServerID > 0 {
		st.CustomPlanServerID = srvMap[st.CustomPlanServerID]
	}
	if st.TrialServerID > 0 {
		st.TrialServerID = srvMap[st.TrialServerID]
	}
	normalizeSettings(&st)
	stBytes, err := json.Marshal(st)
	if err != nil {
		return nil, fmt.Errorf("marshal settings failed: %w", err)
	}
	stEnc := s.Encrypt(string(stBytes))
	if stEnc == "" {
		return nil, errors.New("خطا در رمزنگاری تنظیمات هنگام بازیابی")
	}
	bName := strings.TrimSpace(pkg.BotName)
	if bName == "" {
		bName = st.BrandName
	}
	if _, err := tx.Exec("UPDATE bots SET name=?, bot_token_enc=?, bot_username=?, enabled=?, settings_enc=? WHERE id=?",
		bName, s.Encrypt(strings.TrimSpace(st.BotToken)), strings.TrimSpace(pkg.BotUsername), b2i(st.BotEnabled), stEnc, botID); err != nil {
		return nil, fmt.Errorf("restore bot metadata failed: %w", err)
	}

	setRawTx := func(k, v string) error {
		_, e := tx.Exec("INSERT INTO settings(k, v) VALUES(?, ?) ON CONFLICT(k) DO UPDATE SET v = excluded.v", k, v)
		return e
	}
	if botID == 1 {
		if err := setRawTx("app_settings_json", stEnc); err != nil {
			return nil, fmt.Errorf("restore app_settings_json: %w", err)
		}
	}
	if pkg.OrderSeq > 0 {
		if err := setRawTx(fmt.Sprintf("order_seq_%d", botID), strconv.FormatInt(pkg.OrderSeq, 10)); err != nil {
			return nil, fmt.Errorf("restore order_seq: %w", err)
		}
	}
	if pkg.DetectedOpsGroups != "" {
		if err := setRawTx(fmt.Sprintf("detected_ops_groups_bot_%d", botID), pkg.DetectedOpsGroups); err != nil {
			return nil, fmt.Errorf("restore detected_ops_groups: %w", err)
		}
	}
	if pkg.LastAutoBotBackup > 0 {
		if err := setRawTx(fmt.Sprintf("last_auto_bot_backup_%d", botID), strconv.FormatInt(pkg.LastAutoBotBackup, 10)); err != nil {
			return nil, fmt.Errorf("restore last_auto_bot_backup: %w", err)
		}
	}
	if pkg.LastNightlyReport != "" {
		if err := setRawTx(fmt.Sprintf("last_nightly_report_bot_%d", botID), pkg.LastNightlyReport); err != nil {
			return nil, fmt.Errorf("restore last_nightly_report: %w", err)
		}
	}

	// 3. Categories
	for _, c := range pkg.Categories {
		res, err := tx.Exec("INSERT INTO categories(bot_id, name, description, custom_emoji_id, sort_order, enabled, created_at) VALUES(?,?,?,?,?,?,?)",
			botID, c.Name, c.Description, c.CustomEmojiID, c.SortOrder, b2i(c.Enabled), c.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("restore category %q failed: %w", c.Name, err)
		}
		if nid, _ := res.LastInsertId(); nid > 0 {
			catMap[c.ID] = nid
			counts["categories"]++
		}
	}

	// 4. Presets
	for _, pr := range pkg.Presets {
		res, err := tx.Exec(`INSERT INTO presets(bot_id, name, description, server_id, username_pattern, username_prefix,
			allow_custom_volume, allow_custom_duration, price_per_gb_irr, price_per_day_irr, traffic_reset_policy, config_delivery_mode, ip_limit,
			client_can_renew, client_can_add_volume, client_can_add_time, client_can_revoke_sub, client_can_reset_traffic, client_can_view_configs, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, pr.Name, pr.Description, srvMap[pr.ServerID], pr.UsernamePattern, pr.UsernamePrefix,
			b2i(pr.AllowCustomVolume), b2i(pr.AllowCustomDuration), pr.PricePerGBIRR, pr.PricePerDayIRR, pr.TrafficResetPolicy, pr.ConfigDeliveryMode, pr.IPLimit,
			b2i(pr.ClientCanRenew), b2i(pr.ClientCanAddVolume), b2i(pr.ClientCanAddTime), b2i(pr.ClientCanRevokeSub), b2i(pr.ClientCanResetTraffic), b2i(pr.ClientCanViewConfigs), pr.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("restore preset %q failed: %w", pr.Name, err)
		}
		if nid, _ := res.LastInsertId(); nid > 0 {
			presetMap[pr.ID] = nid
			counts["presets"]++
		}
	}

	// 5. User Groups
	for _, g := range pkg.UserGroups {
		res, err := tx.Exec("INSERT INTO user_groups(bot_id, name, color, discount_percent, default_preset_id, description, created_at) VALUES(?,?,?,?,?,?,?)",
			botID, g.Name, g.Color, g.DiscountPercent, presetMap[g.DefaultPresetID], g.Description, g.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("restore group %q failed: %w", g.Name, err)
		}
		if nid, _ := res.LastInsertId(); nid > 0 {
			grpMap[g.ID] = nid
			counts["groups"]++
		}
	}

	// 6. Products
	for _, p := range pkg.Products {
		res, err := tx.Exec(`INSERT INTO products(bot_id, category_id, group_id, name, description, custom_emoji_id, kind, server_id, inbound_ids, traffic_gb, duration_days, ip_limit, price_irr, price_usd, mlicense_plan_json, enabled, sort_order, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, catMap[p.CategoryID], grpMap[p.GroupID], p.Name, p.Description, p.CustomEmojiID, p.Kind, srvMap[p.ServerID], p.InboundIDs,
			p.TrafficGB, p.DurationDays, p.IPLimit, p.PriceIRR, p.PriceUSD, p.MLicensePlanJSON, b2i(p.Enabled), p.SortOrder, p.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("restore product %q failed: %w", p.Name, err)
		}
		if nid, _ := res.LastInsertId(); nid > 0 {
			prodMap[p.ID] = nid
			counts["products"]++
		}
	}

	// Remap product & category IDs inside Settings.UserCategories if present
	if len(st.UserCategories) > 0 {
		changed := false
		for tier, cfg := range st.UserCategories {
			if len(cfg.ProductRules) > 0 {
				nextRules := make(map[string]UserCategoryProductRule, len(cfg.ProductRules))
				for k, rule := range cfg.ProductRules {
					if oldID, perr := strconv.ParseInt(strings.TrimSpace(k), 10, 64); perr == nil && oldID > 0 {
						if newID := prodMap[oldID]; newID > 0 {
							nextRules[strconv.FormatInt(newID, 10)] = rule
							changed = true
						}
					}
				}
				cfg.ProductRules = nextRules
			}
			if len(cfg.AllowedCategoryIDs) > 0 {
				nextCats := make([]int64, 0, len(cfg.AllowedCategoryIDs))
				for _, oldCID := range cfg.AllowedCategoryIDs {
					if newCID := catMap[oldCID]; newCID > 0 {
						nextCats = append(nextCats, newCID)
						changed = true
					}
				}
				cfg.AllowedCategoryIDs = nextCats
			}
			st.UserCategories[tier] = cfg
		}
		if changed {
			if b2, merr := json.Marshal(st); merr == nil {
				if enc2 := s.Encrypt(string(b2)); enc2 != "" {
					_, _ = tx.Exec("UPDATE bots SET settings_enc=? WHERE id=?", enc2, botID)
					if botID == 1 {
						_ = setRawTx("app_settings_json", enc2)
					}
				}
			}
		}
	}

	// 7. Admin Bot Operators (before Orders, Activities & BindTokens so adminOpMap is ready!)
	for _, op := range pkg.AdminOps {
		code := strings.TrimSpace(op.ActivationCode)
		if code == "" {
			code = genAdminActCode()
		}
		opSuper := op.SuperAdmin
		if !isSuper {
			opSuper = false
		}
		// Never import raw web_admin_id from JSON backup to prevent cross-tenant web admin takeover.
		insertOp := func(actCode string) (int64, error) {
			res, err := tx.Exec(`INSERT INTO admin_bot_users(
				bot_id, name, panel_name, panel_url, assigned_server_id, telegram_id, email, web_admin_id, activation_code, auto_open,
				billing_mode, balance_irr, price_per_gb_irr, price_per_day_irr, base_create_fee_irr,
				super_admin, can_create_users, can_manage_clients,
				can_add_volume, can_add_days, can_reset_traffic, can_rotate_creds, can_delete_clients,
				can_payments, can_orders, can_users, can_broadcast, enabled, lite_mode, created_at)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				botID, op.Name, op.PanelName, op.PanelURL, srvMap[op.AssignedServerID], op.TelegramID, op.Email, 0, actCode, b2i(op.AutoOpen),
				normBillingMode(op.BillingMode), op.BalanceIRR, op.PricePerGBIRR, op.PricePerDayIRR, op.BaseCreateFeeIRR,
				b2i(opSuper), b2i(op.CanCreateUsers), b2i(op.CanManageClients),
				b2i(op.CanAddVolume), b2i(op.CanAddDays), b2i(op.CanResetTraffic), b2i(op.CanRotateCreds), b2i(op.CanDeleteClients),
				b2i(op.CanPayments), b2i(op.CanOrders), b2i(op.CanUsers), b2i(op.CanBroadcast), b2i(op.Enabled), b2i(op.LiteMode), op.CreatedAt)
			if err != nil {
				return 0, err
			}
			return res.LastInsertId()
		}
		nid, oerr := insertOp(code)
		if oerr != nil && strings.Contains(oerr.Error(), "UNIQUE") {
			// Activation code already exists in another bot on this panel; regenerate so operator is not lost
			nid, oerr = insertOp(genAdminActCode())
		}
		if oerr != nil {
			return nil, fmt.Errorf("restore admin operator %q failed: %w", op.Name, oerr)
		}
		if nid > 0 {
			adminOpMap[op.ID] = nid
			counts["admin_ops"]++
		}
	}

	// 8. Users (preserving last_wheel_at, wheel_spins_used & user_category)
	for _, u := range pkg.Users {
		if _, err := tx.Exec(`INSERT OR REPLACE INTO users(bot_id, id, username, full_name, balance_irr, blocked, lite_mode, lang, lang_chosen, group_id, user_category, rules_accepted, trial_used, referred_by, referral_earnings_irr, last_wheel_at, wheel_spins_used, created_at, last_seen_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, u.ID, u.Username, u.FullName, u.BalanceIRR, b2i(u.Blocked), b2i(u.LiteMode), u.Lang, b2i(u.LangChosen), grpMap[u.GroupID], NormalizeUserCategory(u.UserCategory),
			b2i(u.RulesAccepted), u.TrialUsed, u.ReferredBy, u.ReferralEarningsIRR, u.LastWheelAt, u.WheelSpinsUsed, u.CreatedAt, u.LastSeenAt); err != nil {
			return nil, fmt.Errorf("restore user %d failed: %w", u.ID, err)
		}
		counts["users"]++
	}

	// 9. Orders (remapping product_id, server_id, and created_by_admin_id!)
	for idx, o := range pkg.Orders {
		code := strings.TrimSpace(o.OrderCode)
		if code == "" {
			code = fmt.Sprintf("RST-%d-%d-%d", botID, now, idx+1)
		}
		mappedAdminID := adminOpMap[o.CreatedByAdminID]
		insertOrd := func(orderCode string) (int64, error) {
			res, err := tx.Exec(`INSERT INTO orders(bot_id, order_code, user_id, product_id, product_name, product_kind, server_id, amount_irr, amount_usd, status, client_email, client_uuid, sub_id, sub_url, delivered_data, expires_at, expiry_notified, expiry_notified_day, traffic_notified, created_by_admin_id, created_at)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				botID, orderCode, o.UserID, prodMap[o.ProductID], o.ProductName, o.ProductKind, srvMap[o.ServerID],
				o.AmountIRR, o.AmountUSD, o.Status, o.ClientEmail, o.ClientUUID, o.SubID, o.SubURL, o.DeliveredData, o.ExpiresAt, b2i(o.ExpiryNotified), o.ExpiryNotifiedDay, o.TrafficNotified, mappedAdminID, o.CreatedAt)
			if err != nil {
				return 0, err
			}
			return res.LastInsertId()
		}
		nid, oerr := insertOrd(code)
		if oerr != nil && strings.Contains(oerr.Error(), "UNIQUE") {
			// Order code collided with another bot on the same DB; preserve order with unique suffix
			nid, oerr = insertOrd(fmt.Sprintf("%s-B%d", code, botID))
		}
		if oerr != nil {
			return nil, fmt.Errorf("restore order %q failed: %w", code, oerr)
		}
		if nid > 0 {
			ordMap[o.ID] = nid
			counts["orders"]++
		}
	}

	// 10. Stock items
	for _, si := range pkg.StockItems {
		newPID := prodMap[si.ProductID]
		if newPID == 0 {
			continue
		}
		if _, err := tx.Exec("INSERT INTO stock_items(product_id, payload_enc, note, sold, order_id, sold_to_user, created_at, sold_at) VALUES(?,?,?,?,?,?,?,?)",
			newPID, s.Encrypt(si.Payload), si.Note, b2i(si.Sold), ordMap[si.OrderID], si.SoldToUser, si.CreatedAt, si.SoldAt); err != nil {
			return nil, fmt.Errorf("restore stock item failed: %w", err)
		}
		counts["stock"]++
	}

	// 11. Payments
	for idx, p := range pkg.Payments {
		mappedOrderID := int64(0)
		if p.OrderID > 0 {
			mappedOrderID = ordMap[p.OrderID]
			if mappedOrderID == 0 {
				// Skip orphaned order payment rather than converting it to a wallet top-up
				continue
			}
		}
		ref := strings.TrimSpace(p.RefCode)
		if ref == "" {
			ref = fmt.Sprintf("PAY-RST-%d-%d-%d", botID, now, idx+1)
		}
		insertPay := func(refCode string) (int64, error) {
			res, err := tx.Exec(`INSERT INTO payments(bot_id, ref_code, user_id, order_id, method, amount_irr, amount_usd, status, external_id, pay_url, receipt_note, receipt_file_id, receipt_type, admin_msg_refs, admin_note, created_at, updated_at)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
				botID, refCode, p.UserID, mappedOrderID, p.Method, p.AmountIRR, p.AmountUSD, p.Status,
				p.ExternalID, p.PayURL, p.ReceiptNote, p.ReceiptFileID, p.ReceiptType, p.AdminMsgRefs, p.AdminNote, p.CreatedAt, p.UpdatedAt)
			if err != nil {
				return 0, err
			}
			return res.LastInsertId()
		}
		nid, perr := insertPay(ref)
		if perr != nil && strings.Contains(perr.Error(), "UNIQUE") {
			nid, perr = insertPay(fmt.Sprintf("%s-B%d", ref, botID))
		}
		if perr != nil {
			return nil, fmt.Errorf("restore payment %q failed: %w", ref, perr)
		}
		if nid > 0 {
			payMap[p.ID] = nid
			counts["payments"]++
		}
	}

	// 12. Coupons & Coupon Uses
	for _, c := range pkg.Coupons {
		res, err := tx.Exec("INSERT INTO coupons(bot_id, code, kind, value, max_uses, used_count, expires_at, enabled, created_at) VALUES(?,?,?,?,?,?,?,?,?)",
			botID, c.Code, c.Kind, c.Value, c.MaxUses, c.UsedCount, c.ExpiresAt, b2i(c.Enabled), c.CreatedAt)
		if err != nil {
			return nil, fmt.Errorf("restore coupon %q failed: %w", c.Code, err)
		}
		if nid, _ := res.LastInsertId(); nid > 0 {
			couponMap[c.ID] = nid
			counts["coupons"]++
		}
	}
	for _, cu := range pkg.CouponUses {
		newCID := couponMap[cu.CouponID]
		if newCID == 0 {
			continue
		}
		if _, err := tx.Exec("INSERT OR IGNORE INTO coupon_uses(coupon_id, user_id, order_id, created_at) VALUES(?,?,?,?)",
			newCID, cu.UserID, ordMap[cu.OrderID], cu.CreatedAt); err != nil {
			return nil, fmt.Errorf("restore coupon_use failed: %w", err)
		}
		counts["coupon_uses"]++
	}

	// 13. Tickets
	for _, tk := range pkg.Tickets {
		if _, err := tx.Exec("INSERT INTO tickets(bot_id, user_id, subject, message, admin_reply, status, group_chat_id, group_msg_id, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)",
			botID, tk.UserID, tk.Subject, tk.Message, tk.AdminReply, tk.Status, tk.GroupChatID, tk.GroupMsgID, tk.CreatedAt, tk.UpdatedAt); err != nil {
			return nil, fmt.Errorf("restore ticket failed: %w", err)
		}
		counts["tickets"]++
	}

	// 14. Telegram Admins
	if isSuper || !isMaster {
		for _, a := range pkg.TGAdmins {
			sa := a.SuperAdmin
			if !isSuper {
				sa = false
			}
			if _, err := tx.Exec("INSERT OR REPLACE INTO bot_tg_admins(bot_id, telegram_id, name, super_admin, can_payments, can_orders, can_users, can_broadcast, enabled, created_at) VALUES(?,?,?,?,?,?,?,?,?,?)",
				botID, a.TelegramID, a.Name, b2i(sa), b2i(a.CanPayments), b2i(a.CanOrders), b2i(a.CanUsers), b2i(a.CanBroadcast), b2i(a.Enabled), a.CreatedAt); err != nil {
				return nil, fmt.Errorf("restore tg_admin %d failed: %w", a.TelegramID, err)
			}
			counts["tg_admins"]++
		}
	}

	// 15. Admin Activities (remapping admin_id and server_id!)
	for _, a := range pkg.AdminActivities {
		mappedAdm := a.AdminID
		if a.AdminID > 0 {
			mappedAdm = adminOpMap[a.AdminID]
		}
		mappedSrv := a.ServerID
		if a.ServerID > 0 {
			mappedSrv = srvMap[a.ServerID]
		}
		if _, err := tx.Exec(`INSERT INTO admin_activities(bot_id, admin_id, admin_tg_id, admin_name, action, target_email, server_id, server_name, volume_gb, days, cost_irr, note, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, mappedAdm, a.AdminTGID, a.AdminName, a.Action, a.TargetEmail, mappedSrv, a.ServerName, a.VolumeGB, a.Days, a.CostIRR, a.Note, a.CreatedAt); err != nil {
			return nil, fmt.Errorf("restore admin_activity failed: %w", err)
		}
		counts["admin_activities"]++
	}

	// 16. Agents (remapping profile server_id, product_rules & allowed_category_ids)
	for _, ag := range pkg.Agents {
		if strings.TrimSpace(ag.Code) == "" || strings.TrimSpace(ag.Name) == "" {
			continue
		}
		prof := ag.Profile
		if prof.ServerID > 0 {
			prof.ServerID = srvMap[prof.ServerID]
		}
		if len(prof.ProductRules) > 0 {
			nr := make(map[string]UserCategoryProductRule, len(prof.ProductRules))
			for k, rule := range prof.ProductRules {
				if oid, perr := strconv.ParseInt(strings.TrimSpace(k), 10, 64); perr == nil && oid > 0 {
					if nid := prodMap[oid]; nid > 0 {
						nr[strconv.FormatInt(nid, 10)] = rule
					}
				}
			}
			prof.ProductRules = nr
		}
		if len(prof.AllowedCategoryIDs) > 0 {
			nc := make([]int64, 0, len(prof.AllowedCategoryIDs))
			for _, oldCID := range prof.AllowedCategoryIDs {
				if newCID := catMap[oldCID]; newCID > 0 {
					nc = append(nc, newCID)
				}
			}
			prof.AllowedCategoryIDs = nc
		}
		if _, err := tx.Exec(`INSERT OR REPLACE INTO agents(bot_id, name, code, telegram_id, mode, discount_percent, commission_percent, can_report, can_invite, enabled, profile_json, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, ag.Name, strings.ToUpper(strings.TrimSpace(ag.Code)), ag.TelegramID, ag.Mode, ag.DiscountPercent, ag.CommissionPercent, b2i(ag.CanReport), b2i(ag.CanInvite), b2i(ag.Enabled), marshalAgentProfile(prof), ag.CreatedAt); err != nil {
			return nil, fmt.Errorf("restore agent %q failed: %w", ag.Name, err)
		}
		counts["agents"]++
	}

	// 17. Gift Cards (remapping target_category_id & target_product_id!)
	for _, g := range pkg.GiftCards {
		mappedCat := int64(0)
		if g.TargetCategoryID > 0 {
			mappedCat = catMap[g.TargetCategoryID]
		}
		mappedProd := int64(0)
		if g.TargetProductID > 0 {
			mappedProd = prodMap[g.TargetProductID]
		}
		insertGift := func(code string) error {
			_, err := tx.Exec("INSERT INTO gift_cards(bot_id, code, amount_irr, note, card_title, target_user_id, target_category_id, target_product_id, used, used_by, used_at, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)",
				botID, code, g.AmountIRR, g.Note, g.CardTitle, g.TargetUserID, mappedCat, mappedProd, b2i(g.Used), g.UsedBy, g.UsedAt, g.CreatedAt)
			return err
		}
		gerr := insertGift(g.Code)
		if gerr != nil && strings.Contains(gerr.Error(), "UNIQUE") {
			gerr = insertGift(fmt.Sprintf("%s-B%d", g.Code, botID))
		}
		if gerr != nil {
			return nil, fmt.Errorf("restore gift card %q failed: %w", g.Code, gerr)
		}
		counts["gift_cards"]++
	}

	// 18. Tutorials
	for _, t := range pkg.Tutorials {
		if _, err := tx.Exec(`INSERT INTO tutorials(bot_id, title, category, body, media_type, media_file_id, video_url, button_label, custom_emoji_id, sort_order, enabled, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, t.Title, normTutorialCategory(t.Category), t.Body, normTutorialMediaType(t.MediaType), t.MediaFileID,
			t.VideoURL, t.ButtonLabel, strings.TrimSpace(t.CustomEmojiID), t.SortOrder, b2i(t.Enabled), t.CreatedAt, t.UpdatedAt); err != nil {
			return nil, fmt.Errorf("restore tutorial %q failed: %w", t.Title, err)
		}
		counts["tutorials"]++
	}

	// 19. Service Bind Tokens
	for _, bt := range pkg.BindTokens {
		if strings.TrimSpace(bt.Token) == "" {
			continue
		}
		mappedOrd := int64(0)
		if bt.OrderID > 0 {
			mappedOrd = ordMap[bt.OrderID]
		}
		mappedSrv := int64(0)
		if bt.ServerID > 0 {
			mappedSrv = srvMap[bt.ServerID]
		}
		mappedAdm := int64(0)
		if bt.CreatedByAdminID > 0 {
			mappedAdm = adminOpMap[bt.CreatedByAdminID]
		}
		mappedClaimedOrd := int64(0)
		if bt.ClaimedOrderID > 0 {
			mappedClaimedOrd = ordMap[bt.ClaimedOrderID]
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO service_bind_tokens(
			bot_id, token, order_id, server_id, client_email, client_uuid, sub_id, sub_url,
			expires_at_service, product_name, created_by_tg_id, created_by_admin_id,
			claimed_by_tg_id, claimed_order_id, claimed_at, token_expires_at, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, bt.Token, mappedOrd, mappedSrv, bt.ClientEmail, bt.ClientUUID, bt.SubID, bt.SubURL,
			bt.ExpiresAtService, bt.ProductName, bt.CreatedByTGID, mappedAdm,
			bt.ClaimedByTGID, mappedClaimedOrd, bt.ClaimedAt, bt.TokenExpiresAt, bt.CreatedAt); err != nil {
			return nil, fmt.Errorf("restore service_bind_token failed: %w", err)
		}
		counts["bind_tokens"]++
	}

	// 20. SMS Webhook Dedup
	for _, sd := range pkg.SMSDedup {
		if strings.TrimSpace(sd.DedupKey) == "" {
			continue
		}
		if _, err := tx.Exec("INSERT OR IGNORE INTO sms_webhook_dedup(dedup_key, bot_id, payment_id, created_at) VALUES(?,?,?,?)",
			sd.DedupKey, botID, payMap[sd.PaymentID], sd.CreatedAt); err != nil {
			return nil, fmt.Errorf("restore sms_dedup failed: %w", err)
		}
		counts["sms_dedup"]++
	}

	// 21. Audit Logs
	for _, al := range pkg.AuditLogs {
		if _, err := tx.Exec("INSERT INTO audit_logs(bot_id, actor, action, detail, ip, created_at) VALUES(?,?,?,?,?,?)",
			botID, al.Actor, al.Action, al.Detail, al.IP, al.CreatedAt); err != nil {
			return nil, fmt.Errorf("restore audit_log failed: %w", err)
		}
		counts["audit_logs"]++
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	tx = nil
	return counts, nil
}
