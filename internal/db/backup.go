package db

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type BotBackupPackage struct {
	FormatVersion int                `json:"format_version"`
	ExportedAt    int64              `json:"exported_at"`
	SourceBotID   int64              `json:"source_bot_id"`
	BotName       string             `json:"bot_name"`
	Settings      Settings           `json:"settings"`
	Servers       []Server3XUI       `json:"servers"`
	Categories    []Category         `json:"categories"`
	UserGroups    []UserGroup        `json:"user_groups"`
	Presets       []Preset           `json:"presets"`
	Products      []Product          `json:"products"`
	StockItems    []StockItem        `json:"stock_items"`
	Users         []User             `json:"users"`
	Orders        []Order            `json:"orders"`
	Payments      []Payment          `json:"payments"`
	Coupons       []Coupon           `json:"coupons"`
	Tickets       []Ticket           `json:"tickets"`
	TGAdmins      []TGAdmin          `json:"tg_admins"`
	AdminOps      []AdminBotOperator `json:"admin_ops"`
	GiftCards     []GiftCard         `json:"gift_cards"`
	Tutorials     []Tutorial         `json:"tutorials"`
	Agents        []Agent            `json:"agents,omitempty"`
}

func (s *Store) ExportBotBackupJSON(botID int64) ([]byte, error) {
	botID = normBotID(botID)
	bi, err := s.GetBot(botID, false)
	if err != nil {
		return nil, fmt.Errorf("ربات #%d یافت نشد", botID)
	}
	pkg := BotBackupPackage{
		FormatVersion: 2,
		ExportedAt:    time.Now().Unix(),
		SourceBotID:   botID,
		BotName:       bi.Name,
		Settings:      s.GetBotSettings(botID),
	}
	if pkg.Servers, err = s.ListServers(botID, true); err != nil {
		return nil, fmt.Errorf("export servers: %w", err)
	}
	pkg.Categories, _ = s.ListCategories(botID, false)
	pkg.UserGroups, _ = s.ListUserGroups(botID)
	pkg.Presets, _ = s.ListPresets(botID)
	if pkg.Products, err = s.ListProducts(botID, 0, false); err != nil {
		return nil, fmt.Errorf("export products: %w", err)
	}
	pkg.StockItems = nil
	if sRows, serr := s.db.Query(`SELECT si.id, si.product_id, si.payload_enc, si.note, si.sold, si.order_id, si.sold_to_user, si.created_at, si.sold_at
		FROM stock_items si INNER JOIN products p ON p.id = si.product_id WHERE p.bot_id = ? ORDER BY si.id ASC`, botID); serr == nil {
		for sRows.Next() {
			var it StockItem
			var pEnc string
			var soldInt int
			if sRows.Scan(&it.ID, &it.ProductID, &pEnc, &it.Note, &soldInt, &it.OrderID, &it.SoldToUser, &it.CreatedAt, &it.SoldAt) == nil {
				it.Payload = s.Decrypt(pEnc)
				it.Sold = soldInt == 1
				pkg.StockItems = append(pkg.StockItems, it)
			}
		}
		sRows.Close()
	} else {
		return nil, fmt.Errorf("export stock items: %w", serr)
	}
	// Export ALL users without the 10k pagination clamp
	pkg.Users = []User{}
	if uRows, uerr := s.db.Query(`SELECT u.id, u.bot_id, u.username, u.full_name, u.balance_irr, u.blocked, COALESCE(u.lite_mode,0), u.lang, COALESCE(u.lang_chosen,0), u.group_id, COALESCE(g.name,''), COALESCE(u.rules_accepted,0), COALESCE(u.trial_used,0), COALESCE(u.referred_by,0), COALESCE(u.referral_earnings_irr,0), u.created_at, u.last_seen_at
		FROM users u LEFT JOIN user_groups g ON g.id = u.group_id AND g.bot_id = u.bot_id WHERE u.bot_id = ? ORDER BY u.created_at DESC`, botID); uerr == nil {
		for uRows.Next() {
			var u User
			var blk, lm, lc, ra int
			if uRows.Scan(&u.ID, &u.BotID, &u.Username, &u.FullName, &u.BalanceIRR, &blk, &lm, &u.Lang, &lc, &u.GroupID, &u.GroupName, &ra, &u.TrialUsed, &u.ReferredBy, &u.ReferralEarningsIRR, &u.CreatedAt, &u.LastSeenAt) == nil {
				u.Blocked = blk == 1
				u.LiteMode = lm == 1
				u.LangChosen = lc == 1
				u.RulesAccepted = ra == 1
				pkg.Users = append(pkg.Users, u)
			}
		}
		uRows.Close()
	} else {
		return nil, fmt.Errorf("export users: %w", uerr)
	}
	// Export ALL orders without the 10k pagination clamp
	pkg.Orders = []Order{}
	if oRows, oerr := s.db.Query(`SELECT o.id, o.bot_id, o.order_code, o.user_id, COALESCE(u.username,''), o.product_id, o.product_name, o.product_kind, o.server_id,
		o.amount_irr, o.amount_usd, o.status, o.client_email, o.client_uuid, o.sub_id, o.sub_url, o.delivered_data, o.expires_at, COALESCE(o.expiry_notified,0), COALESCE(o.expiry_notified_day,0), COALESCE(o.traffic_notified,0), COALESCE(o.created_by_admin_id,0), o.created_at
		FROM orders o LEFT JOIN users u ON u.bot_id = o.bot_id AND u.id = o.user_id WHERE o.bot_id = ? ORDER BY o.id DESC`, botID); oerr == nil {
		for oRows.Next() {
			var o Order
			var expN int
			if oRows.Scan(&o.ID, &o.BotID, &o.OrderCode, &o.UserID, &o.Username, &o.ProductID, &o.ProductName, &o.ProductKind, &o.ServerID,
				&o.AmountIRR, &o.AmountUSD, &o.Status, &o.ClientEmail, &o.ClientUUID, &o.SubID, &o.SubURL, &o.DeliveredData, &o.ExpiresAt, &expN, &o.ExpiryNotifiedDay, &o.TrafficNotified, &o.CreatedByAdminID, &o.CreatedAt) == nil {
				o.ExpiryNotified = expN == 1
				pkg.Orders = append(pkg.Orders, o)
			}
		}
		oRows.Close()
	} else {
		return nil, fmt.Errorf("export orders: %w", oerr)
	}
	pkg.Payments = nil
	if pRows, perr := s.db.Query(`SELECT p.id, p.bot_id, p.ref_code, p.user_id, COALESCE(u.username,''), p.order_id, p.method, p.amount_irr, p.amount_usd, p.status, p.external_id, p.pay_url, p.receipt_note, COALESCE(p.receipt_file_id,''), COALESCE(p.receipt_type,''), COALESCE(p.admin_msg_refs,''), p.admin_note, p.created_at, p.updated_at
		FROM payments p LEFT JOIN users u ON u.bot_id = p.bot_id AND u.id = p.user_id WHERE p.bot_id = ? ORDER BY p.id DESC`, botID); perr == nil {
		for pRows.Next() {
			var p Payment
			if pRows.Scan(&p.ID, &p.BotID, &p.RefCode, &p.UserID, &p.Username, &p.OrderID, &p.Method, &p.AmountIRR, &p.AmountUSD, &p.Status, &p.ExternalID, &p.PayURL, &p.ReceiptNote, &p.ReceiptFileID, &p.ReceiptType, &p.AdminMsgRefs, &p.AdminNote, &p.CreatedAt, &p.UpdatedAt) == nil {
				pkg.Payments = append(pkg.Payments, p)
			}
		}
		pRows.Close()
	} else {
		return nil, fmt.Errorf("export payments: %w", perr)
	}
	pkg.Coupons, _ = s.ListCoupons(botID)
	pkg.Tickets = nil
	if tRows, terr := s.db.Query(`SELECT t.id, t.bot_id, t.user_id, COALESCE(u.username,''), COALESCE(u.full_name,''), t.subject, t.message, t.admin_reply, t.status, COALESCE(t.group_chat_id,0), COALESCE(t.group_msg_id,0), t.created_at, t.updated_at
		FROM tickets t LEFT JOIN users u ON u.bot_id = t.bot_id AND u.id = t.user_id WHERE t.bot_id = ? ORDER BY t.id DESC`, botID); terr == nil {
		for tRows.Next() {
			var t Ticket
			if tRows.Scan(&t.ID, &t.BotID, &t.UserID, &t.Username, &t.FullName, &t.Subject, &t.Message, &t.AdminReply, &t.Status, &t.GroupChatID, &t.GroupMsgID, &t.CreatedAt, &t.UpdatedAt) == nil {
				pkg.Tickets = append(pkg.Tickets, t)
			}
		}
		tRows.Close()
	}
	pkg.TGAdmins, _ = s.ListTGAdmins(botID)
	pkg.AdminOps, _ = s.ListAdminBotOperators(botID)
	pkg.GiftCards = nil
	if gRows, gerr := s.db.Query(`SELECT id, bot_id, code, amount_irr, note, card_title, target_user_id, target_category_id, target_product_id, used, used_by, used_at, created_at FROM gift_cards WHERE bot_id = ? ORDER BY id DESC`, botID); gerr == nil {
		for gRows.Next() {
			var g GiftCard
			var uInt int
			if gRows.Scan(&g.ID, &g.BotID, &g.Code, &g.AmountIRR, &g.Note, &g.CardTitle, &g.TargetUserID, &g.TargetCategoryID, &g.TargetProductID, &uInt, &g.UsedBy, &g.UsedAt, &g.CreatedAt) == nil {
				g.Used = uInt == 1
				pkg.GiftCards = append(pkg.GiftCards, g)
			}
		}
		gRows.Close()
	}
	pkg.Tutorials, _ = s.ListTutorials(botID, "", false)
	pkg.Agents, _ = s.ListAgents(botID)

	return json.MarshalIndent(pkg, "", "  ")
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
	ordMap := map[int64]int64{}
	now := time.Now().Unix()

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
	normalizeSettings(&st)
	stBytes, _ := json.Marshal(st)
	stEnc := s.Encrypt(string(stBytes))
	if stEnc == "" {
		return nil, errors.New("خطا در رمزنگاری تنظیمات هنگام بازیابی")
	}
	bName := strings.TrimSpace(pkg.BotName)
	if bName == "" {
		bName = st.BrandName
	}
	if _, err := tx.Exec("UPDATE bots SET name=?, bot_token_enc=?, enabled=?, settings_enc=? WHERE id=?",
		bName, s.Encrypt(strings.TrimSpace(st.BotToken)), b2i(st.BotEnabled), stEnc, botID); err != nil {
		return nil, err
	}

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

	for _, c := range pkg.Categories {
		res, err := tx.Exec("INSERT INTO categories(bot_id, name, description, custom_emoji_id, sort_order, enabled, created_at) VALUES(?,?,?,?,?,?,?)",
			botID, c.Name, c.Description, c.CustomEmojiID, c.SortOrder, b2i(c.Enabled), c.CreatedAt)
		if err == nil {
			if nid, _ := res.LastInsertId(); nid > 0 {
				catMap[c.ID] = nid
				counts["categories"]++
			}
		}
	}

	for _, pr := range pkg.Presets {
		res, err := tx.Exec(`INSERT INTO presets(bot_id, name, description, server_id, username_pattern, username_prefix,
			allow_custom_volume, allow_custom_duration, price_per_gb_irr, price_per_day_irr, traffic_reset_policy, config_delivery_mode, ip_limit,
			client_can_renew, client_can_add_volume, client_can_add_time, client_can_revoke_sub, client_can_reset_traffic, client_can_view_configs, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, pr.Name, pr.Description, srvMap[pr.ServerID], pr.UsernamePattern, pr.UsernamePrefix,
			b2i(pr.AllowCustomVolume), b2i(pr.AllowCustomDuration), pr.PricePerGBIRR, pr.PricePerDayIRR, pr.TrafficResetPolicy, pr.ConfigDeliveryMode, pr.IPLimit,
			b2i(pr.ClientCanRenew), b2i(pr.ClientCanAddVolume), b2i(pr.ClientCanAddTime), b2i(pr.ClientCanRevokeSub), b2i(pr.ClientCanResetTraffic), b2i(pr.ClientCanViewConfigs), pr.CreatedAt)
		if err == nil {
			if nid, _ := res.LastInsertId(); nid > 0 {
				presetMap[pr.ID] = nid
			}
			counts["presets"]++
		}
	}

	for _, g := range pkg.UserGroups {
		res, err := tx.Exec("INSERT INTO user_groups(bot_id, name, color, discount_percent, default_preset_id, description, created_at) VALUES(?,?,?,?,?,?,?)",
			botID, g.Name, g.Color, g.DiscountPercent, presetMap[g.DefaultPresetID], g.Description, g.CreatedAt)
		if err == nil {
			if nid, _ := res.LastInsertId(); nid > 0 {
				grpMap[g.ID] = nid
				counts["groups"]++
			}
		}
	}

	for _, p := range pkg.Products {
		res, err := tx.Exec(`INSERT INTO products(bot_id, category_id, group_id, name, description, custom_emoji_id, kind, server_id, inbound_ids, traffic_gb, duration_days, ip_limit, price_irr, price_usd, mlicense_plan_json, enabled, sort_order, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, catMap[p.CategoryID], grpMap[p.GroupID], p.Name, p.Description, p.CustomEmojiID, p.Kind, srvMap[p.ServerID], p.InboundIDs,
			p.TrafficGB, p.DurationDays, p.IPLimit, p.PriceIRR, p.PriceUSD, p.MLicensePlanJSON, b2i(p.Enabled), p.SortOrder, p.CreatedAt)
		if err == nil {
			if nid, _ := res.LastInsertId(); nid > 0 {
				prodMap[p.ID] = nid
				counts["products"]++
			}
		}
	}

	for _, u := range pkg.Users {
		_, err := tx.Exec(`INSERT OR REPLACE INTO users(bot_id, id, username, full_name, balance_irr, blocked, lite_mode, lang, lang_chosen, group_id, rules_accepted, trial_used, referred_by, referral_earnings_irr, created_at, last_seen_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, u.ID, u.Username, u.FullName, u.BalanceIRR, b2i(u.Blocked), b2i(u.LiteMode), u.Lang, b2i(u.LangChosen), grpMap[u.GroupID],
			b2i(u.RulesAccepted), u.TrialUsed, u.ReferredBy, u.ReferralEarningsIRR, u.CreatedAt, u.LastSeenAt)
		if err == nil {
			counts["users"]++
		}
	}

	for idx, o := range pkg.Orders {
		code := strings.TrimSpace(o.OrderCode)
		if code == "" {
			code = fmt.Sprintf("RST-%d-%d-%d", botID, now, idx+1)
		}
		res, err := tx.Exec(`INSERT OR IGNORE INTO orders(bot_id, order_code, user_id, product_id, product_name, product_kind, server_id, amount_irr, amount_usd, status, client_email, client_uuid, sub_id, sub_url, delivered_data, expires_at, expiry_notified, expiry_notified_day, traffic_notified, created_by_admin_id, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, code, o.UserID, prodMap[o.ProductID], o.ProductName, o.ProductKind, srvMap[o.ServerID],
			o.AmountIRR, o.AmountUSD, o.Status, o.ClientEmail, o.ClientUUID, o.SubID, o.SubURL, o.DeliveredData, o.ExpiresAt, b2i(o.ExpiryNotified), o.ExpiryNotifiedDay, o.TrafficNotified, o.CreatedByAdminID, o.CreatedAt)
		if err == nil {
			if aff, _ := res.RowsAffected(); aff > 0 {
				if nid, _ := res.LastInsertId(); nid > 0 {
					ordMap[o.ID] = nid
					counts["orders"]++
				}
			}
		}
	}

	for _, si := range pkg.StockItems {
		newPID := prodMap[si.ProductID]
		if newPID == 0 {
			continue
		}
		_, err := tx.Exec("INSERT INTO stock_items(product_id, payload_enc, note, sold, order_id, sold_to_user, created_at, sold_at) VALUES(?,?,?,?,?,?,?,?)",
			newPID, s.Encrypt(si.Payload), si.Note, b2i(si.Sold), ordMap[si.OrderID], si.SoldToUser, si.CreatedAt, si.SoldAt)
		if err == nil {
			counts["stock"]++
		}
	}

	for _, p := range pkg.Payments {
		mappedOrderID := int64(0)
		if p.OrderID > 0 {
			mappedOrderID = ordMap[p.OrderID]
			if mappedOrderID == 0 {
				// Skip orphaned order payment rather than converting it to a wallet top-up
				continue
			}
		}
		res, err := tx.Exec(`INSERT OR IGNORE INTO payments(bot_id, ref_code, user_id, order_id, method, amount_irr, amount_usd, status, external_id, pay_url, receipt_note, receipt_file_id, receipt_type, admin_msg_refs, admin_note, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, p.RefCode, p.UserID, mappedOrderID, p.Method, p.AmountIRR, p.AmountUSD, p.Status,
			p.ExternalID, p.PayURL, p.ReceiptNote, p.ReceiptFileID, p.ReceiptType, p.AdminMsgRefs, p.AdminNote, p.CreatedAt, p.UpdatedAt)
		if err != nil {
			return nil, fmt.Errorf("restore payment %q failed: %w", p.RefCode, err)
		}
		if aff, _ := res.RowsAffected(); aff > 0 {
			counts["payments"]++
		}
	}

	for _, c := range pkg.Coupons {
		_, err := tx.Exec("INSERT OR IGNORE INTO coupons(bot_id, code, kind, value, max_uses, used_count, expires_at, enabled, created_at) VALUES(?,?,?,?,?,?,?,?,?)",
			botID, c.Code, c.Kind, c.Value, c.MaxUses, c.UsedCount, c.ExpiresAt, b2i(c.Enabled), c.CreatedAt)
		if err == nil {
			counts["coupons"]++
		}
	}

	for _, tk := range pkg.Tickets {
		_, err := tx.Exec("INSERT INTO tickets(bot_id, user_id, subject, message, admin_reply, status, group_chat_id, group_msg_id, created_at, updated_at) VALUES(?,?,?,?,?,?,?,?,?,?)",
			botID, tk.UserID, tk.Subject, tk.Message, tk.AdminReply, tk.Status, tk.GroupChatID, tk.GroupMsgID, tk.CreatedAt, tk.UpdatedAt)
		if err == nil {
			counts["tickets"]++
		}
	}

	if isSuper || !isMaster {
		for _, a := range pkg.TGAdmins {
			sa := a.SuperAdmin
			if !isSuper {
				sa = false
			}
			_, err := tx.Exec("INSERT OR REPLACE INTO bot_tg_admins(bot_id, telegram_id, name, super_admin, can_payments, can_orders, can_users, can_broadcast, enabled, created_at) VALUES(?,?,?,?,?,?,?,?,?,?)",
				botID, a.TelegramID, a.Name, b2i(sa), b2i(a.CanPayments), b2i(a.CanOrders), b2i(a.CanUsers), b2i(a.CanBroadcast), b2i(a.Enabled), a.CreatedAt)
			if err == nil {
				counts["tg_admins"]++
			}
		}
	}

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
		res, err := tx.Exec(`INSERT OR IGNORE INTO admin_bot_users(
			bot_id, name, panel_name, panel_url, assigned_server_id, telegram_id, email, web_admin_id, activation_code, auto_open,
			billing_mode, balance_irr, price_per_gb_irr, price_per_day_irr, base_create_fee_irr,
			super_admin, can_create_users, can_manage_clients,
			can_add_volume, can_add_days, can_reset_traffic, can_rotate_creds, can_delete_clients,
			can_payments, can_orders, can_users, can_broadcast, enabled, lite_mode, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, op.Name, op.PanelName, op.PanelURL, srvMap[op.AssignedServerID], op.TelegramID, op.Email, 0, code, b2i(op.AutoOpen),
			normBillingMode(op.BillingMode), op.BalanceIRR, op.PricePerGBIRR, op.PricePerDayIRR, op.BaseCreateFeeIRR,
			b2i(opSuper), b2i(op.CanCreateUsers), b2i(op.CanManageClients),
			b2i(op.CanAddVolume), b2i(op.CanAddDays), b2i(op.CanResetTraffic), b2i(op.CanRotateCreds), b2i(op.CanDeleteClients),
			b2i(op.CanPayments), b2i(op.CanOrders), b2i(op.CanUsers), b2i(op.CanBroadcast), b2i(op.Enabled), b2i(op.LiteMode), op.CreatedAt)
		if err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				counts["admin_ops"]++
			}
		}
	}

	for _, ag := range pkg.Agents {
		if strings.TrimSpace(ag.Code) == "" || strings.TrimSpace(ag.Name) == "" {
			continue
		}
		res, err := tx.Exec(`INSERT OR IGNORE INTO agents(bot_id, name, code, telegram_id, mode, discount_percent, commission_percent, can_report, can_invite, enabled, created_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
			botID, ag.Name, strings.ToUpper(strings.TrimSpace(ag.Code)), ag.TelegramID, ag.Mode, ag.DiscountPercent, ag.CommissionPercent, b2i(ag.CanReport), b2i(ag.CanInvite), b2i(ag.Enabled), ag.CreatedAt)
		if err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				counts["agents"]++
			}
		}
	}

	for _, g := range pkg.GiftCards {
		res, err := tx.Exec("INSERT OR IGNORE INTO gift_cards(bot_id, code, amount_irr, note, card_title, target_user_id, target_category_id, target_product_id, used, used_by, used_at, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)",
			botID, g.Code, g.AmountIRR, g.Note, g.CardTitle, g.TargetUserID, g.TargetCategoryID, g.TargetProductID, b2i(g.Used), g.UsedBy, g.UsedAt, g.CreatedAt)
		if err == nil {
			if n, _ := res.RowsAffected(); n > 0 {
				counts["gift_cards"]++
			}
		}
	}

	for _, t := range pkg.Tutorials {
		_, err := tx.Exec(`INSERT INTO tutorials(bot_id, title, category, body, media_type, media_file_id, video_url, button_label, custom_emoji_id, sort_order, enabled, created_at, updated_at)
			VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
			botID, t.Title, normTutorialCategory(t.Category), t.Body, normTutorialMediaType(t.MediaType), t.MediaFileID,
			t.VideoURL, t.ButtonLabel, strings.TrimSpace(t.CustomEmojiID), t.SortOrder, b2i(t.Enabled), t.CreatedAt, t.UpdatedAt)
		if err != nil {
			return nil, fmt.Errorf("restore tutorial %q failed: %w", t.Title, err)
		}
		counts["tutorials"]++
	}

	if err := tx.Commit(); err != nil {
		return nil, err
	}
	tx = nil
	if botID == 1 {
		_ = s.SetSettingRaw("app_settings_json", stEnc)
	}
	return counts, nil
}
