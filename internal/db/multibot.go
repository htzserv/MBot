package db

import (
	"crypto/subtle"
	"encoding/json"
	"errors"
	"strings"
	"time"
)

// ── Bots (Master + Multi-Tenant Sub-Bots) ──

func (s *Store) enrichBotInstance(bi *BotInstance, tokEnc, setEnc string, withToken bool) {
	tok := s.Decrypt(tokEnc)
	bi.HasToken = strings.TrimSpace(tok) != ""
	if withToken {
		bi.BotToken = tok
	}
	if setEnc != "" {
		var st Settings
		if json.Unmarshal([]byte(s.Decrypt(setEnc)), &st) == nil {
			if st.BrandName != "" {
				bi.BrandName = st.BrandName
			}
			bi.AdminTGIDs = st.AdminIDs
			bi.LiteMode = st.LiteMode
			bi.LiteFeatures = st.LiteFeatures
		}
	}
	if bi.BrandName == "" {
		bi.BrandName = bi.Name
	}
	bi.WebAdminIDs = []int64{}
	bi.WebAdminNames = []string{}
	if rows, err := s.db.Query(`SELECT a.id, a.username FROM bot_web_admins bwa INNER JOIN admins a ON a.id = bwa.admin_id WHERE bwa.bot_id=? AND a.role <> 'superadmin' ORDER BY a.id ASC`, bi.ID); err == nil {
		defer rows.Close()
		for rows.Next() {
			var aid int64
			var uname string
			if rows.Scan(&aid, &uname) == nil {
				bi.WebAdminIDs = append(bi.WebAdminIDs, aid)
				bi.WebAdminNames = append(bi.WebAdminNames, uname)
			}
		}
	}
	if len(bi.WebAdminNames) > 0 {
		bi.OwnerAdminID = bi.WebAdminIDs[0]
		bi.OwnerUser = strings.Join(bi.WebAdminNames, ", ")
	}
}

func (s *Store) SetBotWebAdmins(botID int64, adminIDs []int64) {
	botID = normBotID(botID)
	_, _ = s.db.Exec("DELETE FROM bot_web_admins WHERE bot_id=?", botID)
	var first int64
	for _, aid := range adminIDs {
		if aid <= 0 {
			continue
		}
		var role string
		if err := s.db.QueryRow("SELECT role FROM admins WHERE id=?", aid).Scan(&role); err != nil || role == "superadmin" {
			continue
		}
		_, _ = s.db.Exec("INSERT OR IGNORE INTO bot_web_admins(bot_id, admin_id) VALUES(?,?)", botID, aid)
		_, _ = s.db.Exec("UPDATE admins SET bot_id=? WHERE id=? AND bot_id<=0", botID, aid)
		if first == 0 {
			first = aid
		}
	}
	_, _ = s.db.Exec("UPDATE bots SET owner_admin_id=? WHERE id=?", first, botID)
}

func (s *Store) ListBots(withTokens bool) ([]BotInstance, error) {
	rows, err := s.db.Query(`SELECT b.id, b.name, b.is_master, b.owner_admin_id, COALESCE(a.username,''), b.bot_token_enc, b.bot_username, b.enabled, b.settings_enc, b.created_at,
		(SELECT COUNT(*) FROM servers_3xui sv WHERE sv.bot_id = b.id),
		(SELECT COUNT(*) FROM users u WHERE u.bot_id = b.id)
		FROM bots b LEFT JOIN admins a ON a.id = b.owner_admin_id ORDER BY b.id ASC`)
	if err != nil {
		return nil, err
	}
	type rawBot struct {
		bi     BotInstance
		tokEnc string
		setEnc string
	}
	var rawList []rawBot
	for rows.Next() {
		var rb rawBot
		var isM, en int
		if rows.Scan(&rb.bi.ID, &rb.bi.Name, &isM, &rb.bi.OwnerAdminID, &rb.bi.OwnerUser, &rb.tokEnc, &rb.bi.BotUsername, &en, &rb.setEnc, &rb.bi.CreatedAt, &rb.bi.ServersCount, &rb.bi.UsersCount) == nil {
			rb.bi.IsMaster = isM == 1
			rb.bi.Enabled = en == 1
			rawList = append(rawList, rb)
		}
	}
	rows.Close()
	out := make([]BotInstance, 0, len(rawList))
	for i := range rawList {
		s.enrichBotInstance(&rawList[i].bi, rawList[i].tokEnc, rawList[i].setEnc, withTokens)
		out = append(out, rawList[i].bi)
	}
	return out, nil
}

func (s *Store) GetBot(id int64, withToken bool) (*BotInstance, error) {
	var bi BotInstance
	var isM, en int
	var tokEnc, setEnc string
	err := s.db.QueryRow(`SELECT b.id, b.name, b.is_master, b.owner_admin_id, COALESCE(a.username,''), b.bot_token_enc, b.bot_username, b.enabled, b.settings_enc, b.created_at,
		(SELECT COUNT(*) FROM servers_3xui sv WHERE sv.bot_id = b.id),
		(SELECT COUNT(*) FROM users u WHERE u.bot_id = b.id)
		FROM bots b LEFT JOIN admins a ON a.id = b.owner_admin_id WHERE b.id=?`, normBotID(id)).
		Scan(&bi.ID, &bi.Name, &isM, &bi.OwnerAdminID, &bi.OwnerUser, &tokEnc, &bi.BotUsername, &en, &setEnc, &bi.CreatedAt, &bi.ServersCount, &bi.UsersCount)
	if err != nil {
		return nil, err
	}
	bi.IsMaster = isM == 1
	bi.Enabled = en == 1
	s.enrichBotInstance(&bi, tokEnc, setEnc, withToken)
	return &bi, nil
}

func (s *Store) CreateSubBot(name, botToken, brandName, adminTGIDs string, ownerAdminID int64) (int64, error) {
	var ids []int64
	if ownerAdminID > 0 {
		ids = []int64{ownerAdminID}
	}
	return s.CreateBotWithAdmins(name, botToken, brandName, adminTGIDs, ids)
}

func (s *Store) CreateBotWithAdmins(name, botToken, brandName, adminTGIDs string, webAdminIDs []int64) (int64, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return 0, errors.New("نام ربات الزامی است")
	}
	st := defaultSettings()
	baseSt := s.GetBotSettings(s.GetDefaultBotID())
	st.SocksProxy = baseSt.SocksProxy
	st.UseProxyTelegram = baseSt.UseProxyTelegram
	st.UseProxyGitHub = baseSt.UseProxyGitHub
	st.PublicURL = baseSt.PublicURL
	if strings.TrimSpace(brandName) != "" {
		st.BrandName = strings.TrimSpace(brandName)
	} else {
		st.BrandName = name
	}
	st.BotToken = strings.TrimSpace(botToken)
	st.BotEnabled = st.BotToken != ""
	st.AdminIDs = strings.TrimSpace(adminTGIDs)
	b, _ := json.Marshal(st)

	var primaryOwner int64
	if len(webAdminIDs) > 0 {
		primaryOwner = webAdminIDs[0]
	}
	res, err := s.db.Exec(`INSERT INTO bots(name, is_master, owner_admin_id, bot_token_enc, bot_username, enabled, settings_enc, created_at)
		VALUES(?, 0, ?, ?, '', ?, ?, ?)`,
		name, primaryOwner, s.Encrypt(st.BotToken), b2i(st.BotEnabled), s.Encrypt(string(b)), time.Now().Unix())
	if err != nil {
		return 0, err
	}
	newID, _ := res.LastInsertId()
	s.SetBotWebAdmins(newID, webAdminIDs)
	return newID, nil
}

func (s *Store) UpdateBotMeta(id int64, name, brandName, botToken, adminTGIDs string, webAdminIDs []int64, hasWebAdminsField bool, enabled bool) error {
	id = normBotID(id)
	st := s.GetBotSettings(id)
	if strings.TrimSpace(botToken) != "" {
		st.BotToken = strings.TrimSpace(botToken)
	}
	if strings.TrimSpace(brandName) != "" {
		st.BrandName = strings.TrimSpace(brandName)
	}
	if adminTGIDs != "__KEEP__" {
		st.AdminIDs = strings.TrimSpace(adminTGIDs)
	}
	st.BotEnabled = enabled
	b, _ := json.Marshal(st)
	enc := s.Encrypt(string(b))
	if strings.TrimSpace(name) == "" {
		name = st.BrandName
	}
	_, err := s.db.Exec("UPDATE bots SET name=?, bot_token_enc=?, enabled=?, settings_enc=? WHERE id=?",
		strings.TrimSpace(name), s.Encrypt(st.BotToken), b2i(enabled), enc, id)
	if err != nil {
		return err
	}
	if id == 1 {
		_ = s.SetSettingRaw("app_settings_json", enc)
	}
	if hasWebAdminsField {
		s.SetBotWebAdmins(id, webAdminIDs)
	}
	return nil
}

// SetBotLiteConfig configures Lite vs Full mode and allowed Lite features for a bot.
// When liteMode is enabled with an empty feature list, it defaults to DefaultLiteFeatures() (shop + lookup, Persian-only).
func (s *Store) SetBotLiteConfig(botID int64, liteMode bool, liteFeatures []string) error {
	botID = normBotID(botID)
	st := s.GetBotSettings(botID)
	st.LiteMode = liteMode
	if liteMode {
		clean := make([]string, 0, len(liteFeatures))
		seen := map[string]bool{}
		hasLang := false
		for _, f := range liteFeatures {
			k := strings.ToLower(strings.TrimSpace(f))
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			if k == "lang" {
				hasLang = true
			}
			clean = append(clean, k)
		}
		if len(clean) == 0 {
			clean = DefaultLiteFeatures()
		}
		st.LiteFeatures = clean
		if !hasLang {
			st.Language = "fa"
			st.ShowLang = BoolPtr(false)
		}
	} else if liteFeatures != nil {
		clean := make([]string, 0, len(liteFeatures))
		seen := map[string]bool{}
		for _, f := range liteFeatures {
			k := strings.ToLower(strings.TrimSpace(f))
			if k == "" || seen[k] {
				continue
			}
			seen[k] = true
			clean = append(clean, k)
		}
		st.LiteFeatures = clean
	}
	return s.SaveBotSettings(botID, st)
}

func (s *Store) UpdateBotUsername(id int64, username string) {
	_, _ = s.db.Exec("UPDATE bots SET bot_username=? WHERE id=?", strings.TrimSpace(username), normBotID(id))
}

func (s *Store) DeleteSubBot(id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var isMaster int
	if err := s.db.QueryRow("SELECT is_master FROM bots WHERE id=?", id).Scan(&isMaster); err != nil {
		return errors.New("ربات مورد نظر یافت نشد")
	}
	if isMaster == 1 || id == 1 {
		return errors.New("ربات اصلی (Master) قابل حذف نیست")
	}
	var total int
	_ = s.db.QueryRow("SELECT COUNT(*) FROM bots").Scan(&total)
	if total <= 1 {
		return errors.New("حداقل یک ربات باید در سیستم وجود داشته باشد")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	stmts := []string{
		"DELETE FROM stock_items WHERE product_id IN (SELECT id FROM products WHERE bot_id=?)",
		"DELETE FROM servers_3xui WHERE bot_id=?",
		"DELETE FROM categories WHERE bot_id=?",
		"DELETE FROM products WHERE bot_id=?",
		"DELETE FROM users WHERE bot_id=?",
		"DELETE FROM orders WHERE bot_id=?",
		"DELETE FROM payments WHERE bot_id=?",
		"DELETE FROM coupon_uses WHERE coupon_id IN (SELECT id FROM coupons WHERE bot_id=?)",
		"DELETE FROM coupons WHERE bot_id=?",
		"DELETE FROM sms_webhook_dedup WHERE bot_id=?",
		"DELETE FROM tickets WHERE bot_id=?",
		"DELETE FROM tutorials WHERE bot_id=?",
		"DELETE FROM service_bind_tokens WHERE bot_id=?",
		"DELETE FROM agents WHERE bot_id=?",
		"DELETE FROM presets WHERE bot_id=?",
		"DELETE FROM user_groups WHERE bot_id=?",
		"DELETE FROM bot_tg_admins WHERE bot_id=?",
		"DELETE FROM admin_bot_users WHERE bot_id=?",
		"DELETE FROM admin_activities WHERE bot_id=?",
		"DELETE FROM gift_cards WHERE bot_id=?",
		"DELETE FROM audit_logs WHERE bot_id=?",
		"DELETE FROM bot_web_admins WHERE bot_id=?",
		"DELETE FROM bots WHERE id=?",
	}
	for _, q := range stmts {
		if _, err := tx.Exec(q, id); err != nil {
			_ = tx.Rollback()
			return err
		}
	}
	// Never reassign deleted sub-bot admins to Master Bot #1!
	// Fall back to another bot they are explicitly assigned to in bot_web_admins, or 0, and revoke active sessions.
	if _, err := tx.Exec(`UPDATE admins
		SET bot_id = COALESCE((SELECT bwa.bot_id FROM bot_web_admins bwa WHERE bwa.admin_id = admins.id ORDER BY bwa.bot_id ASC LIMIT 1), 0),
		    token_ver = token_ver + 1
		WHERE bot_id=? AND role <> 'superadmin'`, id); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// FindBotBySMSKey locates which bot owns an incoming SMS webhook key.
func (s *Store) FindBotBySMSKey(key string) (int64, Settings, bool) {
	key = strings.TrimSpace(key)
	if key == "" {
		return 0, Settings{}, false
	}
	bots, err := s.ListBots(false)
	if err != nil {
		return 0, Settings{}, false
	}
	for _, b := range bots {
		st := s.GetBotSettings(b.ID)
		if st.SMSWebhookKey != "" && len(st.SMSWebhookKey) == len(key) && subtle.ConstantTimeCompare([]byte(st.SMSWebhookKey), []byte(key)) == 1 {
			return b.ID, st, true
		}
	}
	return 0, Settings{}, false
}

// ── User Groups (Per Bot) ──

func (s *Store) ListUserGroups(botID int64) ([]UserGroup, error) {
	botID = normBotID(botID)
	rows, err := s.db.Query(`SELECT g.id, g.bot_id, g.name, g.color, g.discount_percent, g.default_preset_id, g.description, g.created_at,
		(SELECT COUNT(*) FROM users u WHERE u.bot_id = g.bot_id AND u.group_id = g.id)
		FROM user_groups g WHERE g.bot_id = ? ORDER BY g.id DESC`, botID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []UserGroup{}
	for rows.Next() {
		var g UserGroup
		if rows.Scan(&g.ID, &g.BotID, &g.Name, &g.Color, &g.DiscountPercent, &g.DefaultPresetID, &g.Description, &g.CreatedAt, &g.UserCount) == nil {
			out = append(out, g)
		}
	}
	return out, nil
}

func (s *Store) GetUserGroup(id int64) (*UserGroup, error) {
	var g UserGroup
	err := s.db.QueryRow("SELECT id, bot_id, name, color, discount_percent, default_preset_id, description, created_at FROM user_groups WHERE id=?", id).
		Scan(&g.ID, &g.BotID, &g.Name, &g.Color, &g.DiscountPercent, &g.DefaultPresetID, &g.Description, &g.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &g, nil
}

func (s *Store) CreateUserGroup(g *UserGroup) (int64, error) {
	g.BotID = normBotID(g.BotID)
	g.Name = strings.TrimSpace(g.Name)
	if g.Name == "" {
		return 0, errors.New("group name is required")
	}
	if g.Color == "" {
		g.Color = "sky"
	}
	if g.DiscountPercent < 0 {
		g.DiscountPercent = 0
	}
	if g.DiscountPercent > 90 {
		g.DiscountPercent = 90
	}
	res, err := s.db.Exec("INSERT INTO user_groups(bot_id, name, color, discount_percent, default_preset_id, description, created_at) VALUES(?,?,?,?,?,?,?)",
		g.BotID, g.Name, g.Color, g.DiscountPercent, g.DefaultPresetID, strings.TrimSpace(g.Description), time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) DeleteUserGroup(botID, id int64) error {
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	if _, err := tx.Exec("UPDATE users SET group_id=0 WHERE bot_id=? AND group_id=?", botID, id); err != nil {
		_ = tx.Rollback()
		return err
	}
	if _, err := tx.Exec("UPDATE products SET group_id=0 WHERE bot_id=? AND group_id=?", botID, id); err != nil {
		_ = tx.Rollback()
		return err
	}
	if _, err := tx.Exec("DELETE FROM user_groups WHERE id=? AND bot_id=?", id, botID); err != nil {
		_ = tx.Rollback()
		return err
	}
	return tx.Commit()
}

// ── Provisioning Presets (Per Bot) ──

func (s *Store) ListPresets(botID int64) ([]Preset, error) {
	rows, err := s.db.Query(`SELECT id, bot_id, name, description, server_id, username_pattern, username_prefix,
		allow_custom_volume, allow_custom_duration, price_per_gb_irr, price_per_day_irr, traffic_reset_policy, config_delivery_mode, ip_limit,
		client_can_renew, client_can_add_volume, client_can_add_time, client_can_revoke_sub, client_can_reset_traffic, client_can_view_configs, created_at
		FROM presets WHERE bot_id=? ORDER BY id DESC`, normBotID(botID))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Preset{}
	for rows.Next() {
		var p Preset
		var acv, acd, cr, cav, cat, crs, crt, cvc int
		if rows.Scan(&p.ID, &p.BotID, &p.Name, &p.Description, &p.ServerID, &p.UsernamePattern, &p.UsernamePrefix,
			&acv, &acd, &p.PricePerGBIRR, &p.PricePerDayIRR, &p.TrafficResetPolicy, &p.ConfigDeliveryMode, &p.IPLimit,
			&cr, &cav, &cat, &crs, &crt, &cvc, &p.CreatedAt) == nil {
			p.AllowCustomVolume = acv == 1
			p.AllowCustomDuration = acd == 1
			p.ClientCanRenew = cr == 1
			p.ClientCanAddVolume = cav == 1
			p.ClientCanAddTime = cat == 1
			p.ClientCanRevokeSub = crs == 1
			p.ClientCanResetTraffic = crt == 1
			p.ClientCanViewConfigs = cvc == 1
			out = append(out, p)
		}
	}
	return out, nil
}

func (s *Store) GetPreset(botID, id int64) (*Preset, error) {
	var p Preset
	var acv, acd, cr, cav, cat, crs, crt, cvc int
	err := s.db.QueryRow(`SELECT id, bot_id, name, description, server_id, username_pattern, username_prefix,
		allow_custom_volume, allow_custom_duration, price_per_gb_irr, price_per_day_irr, traffic_reset_policy, config_delivery_mode, ip_limit,
		client_can_renew, client_can_add_volume, client_can_add_time, client_can_revoke_sub, client_can_reset_traffic, client_can_view_configs, created_at
		FROM presets WHERE id=? AND bot_id=?`, id, normBotID(botID)).
		Scan(&p.ID, &p.BotID, &p.Name, &p.Description, &p.ServerID, &p.UsernamePattern, &p.UsernamePrefix,
			&acv, &acd, &p.PricePerGBIRR, &p.PricePerDayIRR, &p.TrafficResetPolicy, &p.ConfigDeliveryMode, &p.IPLimit,
			&cr, &cav, &cat, &crs, &crt, &cvc, &p.CreatedAt)
	if err != nil {
		return nil, err
	}
	p.AllowCustomVolume = acv == 1
	p.AllowCustomDuration = acd == 1
	p.ClientCanRenew = cr == 1
	p.ClientCanAddVolume = cav == 1
	p.ClientCanAddTime = cat == 1
	p.ClientCanRevokeSub = crs == 1
	p.ClientCanResetTraffic = crt == 1
	p.ClientCanViewConfigs = cvc == 1
	return &p, nil
}

func (s *Store) CreatePreset(p *Preset) (int64, error) {
	p.BotID = normBotID(p.BotID)
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" {
		return 0, errors.New("preset name is required")
	}
	if p.UsernamePattern == "" {
		p.UsernamePattern = "prefix_uid_rand"
	}
	if p.UsernamePrefix == "" {
		p.UsernamePrefix = "mb"
	}
	if p.TrafficResetPolicy == "" {
		p.TrafficResetPolicy = "never"
	}
	if p.ConfigDeliveryMode == "" {
		p.ConfigDeliveryMode = "sub_only"
	}
	res, err := s.db.Exec(`INSERT INTO presets(bot_id, name, description, server_id, username_pattern, username_prefix,
		allow_custom_volume, allow_custom_duration, price_per_gb_irr, price_per_day_irr, traffic_reset_policy, config_delivery_mode, ip_limit,
		client_can_renew, client_can_add_volume, client_can_add_time, client_can_revoke_sub, client_can_reset_traffic, client_can_view_configs, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		p.BotID, p.Name, strings.TrimSpace(p.Description), p.ServerID, p.UsernamePattern, strings.TrimSpace(p.UsernamePrefix),
		b2i(p.AllowCustomVolume), b2i(p.AllowCustomDuration), p.PricePerGBIRR, p.PricePerDayIRR, p.TrafficResetPolicy, p.ConfigDeliveryMode, p.IPLimit,
		b2i(p.ClientCanRenew), b2i(p.ClientCanAddVolume), b2i(p.ClientCanAddTime), b2i(p.ClientCanRevokeSub), b2i(p.ClientCanResetTraffic), b2i(p.ClientCanViewConfigs), time.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) DeletePreset(botID, id int64) error {
	_, err := s.db.Exec("DELETE FROM presets WHERE id=? AND bot_id=?", id, normBotID(botID))
	return err
}

func (s *Store) ApplyPresetToBot(botID, presetID int64) error {
	botID = normBotID(botID)
	p, err := s.GetPreset(botID, presetID)
	if err != nil {
		return err
	}
	st := s.GetBotSettings(botID)
	if p.ServerID > 0 {
		st.CustomPlanServerID = p.ServerID
	}
	st.UsernamePattern = p.UsernamePattern
	st.UsernamePrefix = p.UsernamePrefix
	st.AllowCustomVolume = p.AllowCustomVolume
	st.AllowCustomDuration = p.AllowCustomDuration
	if p.PricePerGBIRR > 0 {
		st.PricePerGBIRR = p.PricePerGBIRR
	}
	if p.PricePerDayIRR > 0 {
		st.PricePerDayIRR = p.PricePerDayIRR
	}
	st.TrafficResetPolicy = p.TrafficResetPolicy
	st.ConfigDeliveryMode = p.ConfigDeliveryMode
	st.DefaultIPLimit = p.IPLimit
	st.ClientCanRenew = BoolPtr(p.ClientCanRenew)
	st.ClientCanAddVolume = BoolPtr(p.ClientCanAddVolume)
	st.ClientCanAddTime = BoolPtr(p.ClientCanAddTime)
	st.ClientCanRevokeSub = BoolPtr(p.ClientCanRevokeSub)
	st.ClientCanResetTraffic = BoolPtr(p.ClientCanResetTraffic)
	st.ClientCanViewConfigs = BoolPtr(p.ClientCanViewConfigs)
	return s.SaveBotSettings(botID, st)
}
