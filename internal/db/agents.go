package db

import (
	"crypto/rand"
	"encoding/json"
	"errors"
	"math/big"
	"sort"
	"strings"
	"time"
)

// AgentProfile holds per-reseller overrides: catalog & pricing, client username naming,
// server & inbound access, and post-delivery service card options.
type AgentProfile struct {
	// 1. Catalog, Categories & Custom Pricing
	UseCustomCatalog   bool                               `json:"use_custom_catalog,omitempty"`
	AllowAllProducts   bool                               `json:"allow_all_products,omitempty"`
	AllowedCategoryIDs []int64                            `json:"allowed_category_ids,omitempty"`
	ProductRules       map[string]UserCategoryProductRule `json:"product_rules,omitempty"`
	AllowCustomPlan    *bool                              `json:"allow_custom_plan,omitempty"`
	PricePerGBIRR      *int64                             `json:"price_per_gb_irr,omitempty"`
	PricePerDayIRR     *int64                             `json:"price_per_day_irr,omitempty"`

	// 2. Per-Reseller Username / Naming Policy
	ClientCreateMode string `json:"client_create_mode,omitempty"` // ""=inherit | auto | ask | ask_or_auto
	UsernamePattern  string `json:"username_pattern,omitempty"`   // ""=inherit | prefix_uid_rand | prefix_rand | prefix_seq | tg_user_seq | custom_user | custom_user_rand | custom_tpl
	UsernamePrefix   string `json:"username_prefix,omitempty"`
	UsernameSuffix   string `json:"username_suffix,omitempty"`
	UsernameSep      string `json:"username_sep,omitempty"` // ""=inherit | "_" | "-" | "none"
	UsernameRandLen  int    `json:"username_rand_len,omitempty"`
	UsernameRandType string `json:"username_rand_type,omitempty"`
	UsernameTemplate string `json:"username_template,omitempty"`

	// 3. Server & Inbound Access Control
	ServerID   int64  `json:"server_id,omitempty"`   // 0 = inherit
	InboundIDs string `json:"inbound_ids,omitempty"` // "" = inherit, or CSV e.g. "1,3"

	// 4. Post-Delivery Bot Options (after user/service delivery)
	ConfigDeliveryMode     string `json:"config_delivery_mode,omitempty"` // ""=inherit | sub_only | configs_only | both
	DefaultIPLimit         *int   `json:"default_ip_limit,omitempty"`
	ClientCanRenew         *bool  `json:"client_can_renew,omitempty"`
	ClientCanAddVolume     *bool  `json:"client_can_add_volume,omitempty"`
	ClientCanAddTime       *bool  `json:"client_can_add_time,omitempty"`
	ClientCanRevokeSub     *bool  `json:"client_can_revoke_sub,omitempty"`
	ClientCanResetTraffic  *bool  `json:"client_can_reset_traffic,omitempty"`
	ClientCanViewConfigs   *bool  `json:"client_can_view_configs,omitempty"`
	ClientCanDeleteService *bool  `json:"client_can_delete_service,omitempty"`
	QuickAppEnabled        *bool  `json:"quick_app_enabled,omitempty"`
	ShowQR                 *bool  `json:"show_qr,omitempty"`
}

// Agent is a reseller / partner account. Mode: "discount" | "commission" | "both".
// An agent is bound to a Telegram user either by admin (telegram_id preset) or when the user enters the agent code.
type Agent struct {
	ID                int64        `json:"id"`
	BotID             int64        `json:"bot_id"`
	Name              string       `json:"name"`
	Code              string       `json:"code"`
	TelegramID        int64        `json:"telegram_id"`
	Mode              string       `json:"mode"`
	DiscountPercent   int          `json:"discount_percent"`
	CommissionPercent int          `json:"commission_percent"`
	CanReport         bool         `json:"can_report"`
	CanInvite         bool         `json:"can_invite"`
	Enabled           bool         `json:"enabled"`
	Profile           AgentProfile `json:"profile"`
	CreatedAt         int64        `json:"created_at"`
	// Computed stats
	Referrals int   `json:"referrals"`
	SalesIRR  int64 `json:"sales_irr"`
	Earnings  int64 `json:"earnings_irr"`
	Rank      int   `json:"rank"`
}

func (a *Agent) HasDiscount() bool   { return a.Mode == "discount" || a.Mode == "both" }
func (a *Agent) HasCommission() bool { return a.Mode == "commission" || a.Mode == "both" }

const agentCols = "id, bot_id, name, code, telegram_id, mode, discount_percent, commission_percent, can_report, can_invite, enabled, COALESCE(profile_json,'{}'), created_at"

func scanAgent(sc interface{ Scan(...any) error }) (*Agent, error) {
	var a Agent
	var cr, ci, en int
	var profJSON string
	if err := sc.Scan(&a.ID, &a.BotID, &a.Name, &a.Code, &a.TelegramID, &a.Mode, &a.DiscountPercent, &a.CommissionPercent, &cr, &ci, &en, &profJSON, &a.CreatedAt); err != nil {
		return nil, err
	}
	a.CanReport, a.CanInvite, a.Enabled = cr == 1, ci == 1, en == 1
	if strings.TrimSpace(profJSON) != "" {
		_ = json.Unmarshal([]byte(profJSON), &a.Profile)
	}
	if a.Profile.ProductRules == nil {
		a.Profile.ProductRules = map[string]UserCategoryProductRule{}
	}
	return &a, nil
}

func marshalAgentProfile(p AgentProfile) string {
	b, err := json.Marshal(p)
	if err != nil {
		return "{}"
	}
	return string(b)
}

func normAgent(a *Agent) error {
	a.Name = strings.TrimSpace(a.Name)
	a.Code = strings.ToUpper(strings.TrimSpace(a.Code))
	if a.Mode != "discount" && a.Mode != "commission" && a.Mode != "both" {
		a.Mode = "both"
	}
	if a.DiscountPercent < 0 || a.DiscountPercent > 100 || a.CommissionPercent < 0 || a.CommissionPercent > 100 {
		return errors.New("درصد باید بین ۰ تا ۱۰۰ باشد")
	}
	if a.Name == "" {
		return errors.New("نام نماینده الزامی است")
	}
	return nil
}

// NewAgentCode generates a random unused agent code like AG-7K2Q9X.
func (s *Store) NewAgentCode(botID int64) string {
	const al = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"
	for i := 0; i < 30; i++ {
		b := make([]byte, 6)
		ok := true
		for j := range b {
			n, err := rand.Int(rand.Reader, big.NewInt(int64(len(al))))
			if err != nil {
				ok = false
				break
			}
			b[j] = al[n.Int64()]
		}
		if !ok {
			continue
		}
		code := "AG-" + string(b)
		if _, err := s.GetAgentByCode(botID, code); err != nil {
			return code
		}
	}
	return ""
}

func (s *Store) CreateAgent(a *Agent) (int64, error) {
	a.BotID = normBotID(a.BotID)
	if a.Code == "" {
		a.Code = s.NewAgentCode(a.BotID)
	}
	if err := normAgent(a); err != nil {
		return 0, err
	}
	res, err := s.db.Exec(`INSERT INTO agents(bot_id, name, code, telegram_id, mode, discount_percent, commission_percent, can_report, can_invite, enabled, profile_json, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.BotID, a.Name, a.Code, a.TelegramID, a.Mode, a.DiscountPercent, a.CommissionPercent, b2i(a.CanReport), b2i(a.CanInvite), b2i(a.Enabled), marshalAgentProfile(a.Profile), time.Now().Unix())
	if err != nil {
		if strings.Contains(err.Error(), "UNIQUE") {
			return 0, errors.New("این کد نماینده قبلاً ثبت شده است")
		}
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateAgent(a *Agent) error {
	a.BotID = normBotID(a.BotID)
	if err := normAgent(a); err != nil {
		return err
	}
	if a.Code == "" {
		return errors.New("کد نماینده الزامی است")
	}
	_, err := s.db.Exec(`UPDATE agents SET name=?, code=?, telegram_id=?, mode=?, discount_percent=?, commission_percent=?, can_report=?, can_invite=?, enabled=?, profile_json=? WHERE id=? AND bot_id=?`,
		a.Name, a.Code, a.TelegramID, a.Mode, a.DiscountPercent, a.CommissionPercent, b2i(a.CanReport), b2i(a.CanInvite), b2i(a.Enabled), marshalAgentProfile(a.Profile), a.ID, a.BotID)
	if err != nil && strings.Contains(err.Error(), "UNIQUE") {
		return errors.New("این کد نماینده قبلاً ثبت شده است")
	}
	return err
}

func (s *Store) DeleteAgent(botID, id int64) error {
	_, err := s.db.Exec("DELETE FROM agents WHERE id=? AND bot_id=?", id, normBotID(botID))
	return err
}

func (s *Store) GetAgentByCode(botID int64, code string) (*Agent, error) {
	return scanAgent(s.db.QueryRow("SELECT "+agentCols+" FROM agents WHERE bot_id=? AND code=?", normBotID(botID), strings.ToUpper(strings.TrimSpace(code))))
}

// GetAgentByTelegram returns the enabled agent bound to this Telegram user (nil if none).
func (s *Store) GetAgentByTelegram(botID, tgID int64) *Agent {
	if tgID <= 0 {
		return nil
	}
	a, err := scanAgent(s.db.QueryRow("SELECT "+agentCols+" FROM agents WHERE bot_id=? AND telegram_id=? AND enabled=1 LIMIT 1", normBotID(botID), tgID))
	if err != nil {
		return nil
	}
	return a
}

// BindAgent links an agent code to a Telegram user. Fails if the code is unknown, disabled,
// or already bound to someone else.
func (s *Store) BindAgent(botID int64, code string, tgID int64) (*Agent, error) {
	if tgID <= 0 {
		return nil, errors.New("شناسه تلگرام نامعتبر است")
	}
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	a, err := s.GetAgentByCode(botID, code)
	if err != nil || !a.Enabled {
		return nil, errors.New("کد نماینده نامعتبر است")
	}
	if a.TelegramID != 0 && a.TelegramID != tgID {
		return nil, errors.New("این کد نماینده به کاربر دیگری متصل شده است")
	}
	if other := s.GetAgentByTelegram(botID, tgID); other != nil && other.ID != a.ID {
		return nil, errors.New("شما قبلاً با کد نماینده دیگری ثبت شده‌اید")
	}
	if a.TelegramID == 0 {
		res, err := s.db.Exec("UPDATE agents SET telegram_id=? WHERE id=? AND bot_id=? AND telegram_id=0 AND enabled=1", tgID, a.ID, botID)
		if err != nil {
			return nil, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return nil, errors.New("این کد نماینده به کاربر دیگری متصل شده یا غیرفعال شده است")
		}
	}
	a.TelegramID = tgID
	return a, nil
}

func (s *Store) fillAgentStats(a *Agent) {
	if a.TelegramID <= 0 {
		return
	}
	_ = s.db.QueryRow("SELECT COUNT(*) FROM users WHERE bot_id=? AND referred_by=?", a.BotID, a.TelegramID).Scan(&a.Referrals)
	_ = s.db.QueryRow(`SELECT COALESCE(SUM(o.amount_irr),0) FROM orders o JOIN users u ON u.bot_id=o.bot_id AND u.id=o.user_id
		WHERE o.bot_id=? AND u.referred_by=? AND o.status IN ('active','delivered')`, a.BotID, a.TelegramID).Scan(&a.SalesIRR)
	_ = s.db.QueryRow("SELECT COALESCE(referral_earnings_irr,0) FROM users WHERE bot_id=? AND id=?", a.BotID, a.TelegramID).Scan(&a.Earnings)
}

// ListAgents returns all agents with stats, ranked by sales volume.
func (s *Store) ListAgents(botID int64) ([]Agent, error) {
	rows, err := s.db.Query("SELECT "+agentCols+" FROM agents WHERE bot_id=? ORDER BY id DESC", normBotID(botID))
	if err != nil {
		return nil, err
	}
	var out []Agent
	for rows.Next() {
		if a, e := scanAgent(rows); e == nil {
			out = append(out, *a)
		}
	}
	rows.Close()
	for i := range out {
		s.fillAgentStats(&out[i])
	}
	ranked := make([]int, len(out))
	for i := range ranked {
		ranked[i] = i
	}
	sort.SliceStable(ranked, func(x, y int) bool { return out[ranked[x]].SalesIRR > out[ranked[y]].SalesIRR })
	for pos, idx := range ranked {
		out[idx].Rank = pos + 1
	}
	if out == nil {
		out = []Agent{}
	}
	return out, nil
}
