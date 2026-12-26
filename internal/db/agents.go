package db

import (
	"crypto/rand"
	"errors"
	"math/big"
	"sort"
	"strings"
	"time"
)

// Agent is a reseller / partner account. Mode: "discount" | "commission" | "both".
// An agent is bound to a Telegram user either by admin (telegram_id preset) or when the user enters the agent code.
type Agent struct {
	ID                int64  `json:"id"`
	BotID             int64  `json:"bot_id"`
	Name              string `json:"name"`
	Code              string `json:"code"`
	TelegramID        int64  `json:"telegram_id"`
	Mode              string `json:"mode"`
	DiscountPercent   int    `json:"discount_percent"`
	CommissionPercent int    `json:"commission_percent"`
	CanReport         bool   `json:"can_report"`
	CanInvite         bool   `json:"can_invite"`
	Enabled           bool   `json:"enabled"`
	CreatedAt         int64  `json:"created_at"`
	// Computed stats
	Referrals int   `json:"referrals"`
	SalesIRR  int64 `json:"sales_irr"`
	Earnings  int64 `json:"earnings_irr"`
	Rank      int   `json:"rank"`
}

func (a *Agent) HasDiscount() bool   { return a.Mode == "discount" || a.Mode == "both" }
func (a *Agent) HasCommission() bool { return a.Mode == "commission" || a.Mode == "both" }

const agentCols = "id, bot_id, name, code, telegram_id, mode, discount_percent, commission_percent, can_report, can_invite, enabled, created_at"

func scanAgent(sc interface{ Scan(...any) error }) (*Agent, error) {
	var a Agent
	var cr, ci, en int
	if err := sc.Scan(&a.ID, &a.BotID, &a.Name, &a.Code, &a.TelegramID, &a.Mode, &a.DiscountPercent, &a.CommissionPercent, &cr, &ci, &en, &a.CreatedAt); err != nil {
		return nil, err
	}
	a.CanReport, a.CanInvite, a.Enabled = cr == 1, ci == 1, en == 1
	return &a, nil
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
	res, err := s.db.Exec(`INSERT INTO agents(bot_id, name, code, telegram_id, mode, discount_percent, commission_percent, can_report, can_invite, enabled, created_at) VALUES(?,?,?,?,?,?,?,?,?,?,?)`,
		a.BotID, a.Name, a.Code, a.TelegramID, a.Mode, a.DiscountPercent, a.CommissionPercent, b2i(a.CanReport), b2i(a.CanInvite), b2i(a.Enabled), time.Now().Unix())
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
	_, err := s.db.Exec(`UPDATE agents SET name=?, code=?, telegram_id=?, mode=?, discount_percent=?, commission_percent=?, can_report=?, can_invite=?, enabled=? WHERE id=? AND bot_id=?`,
		a.Name, a.Code, a.TelegramID, a.Mode, a.DiscountPercent, a.CommissionPercent, b2i(a.CanReport), b2i(a.CanInvite), b2i(a.Enabled), a.ID, a.BotID)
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
