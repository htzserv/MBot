package db

import (
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"io"
	"math"
	"strings"
	"time"
)

func genAdminActCode() string {
	b := make([]byte, 8)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "ADM-ERR-" + hex.EncodeToString([]byte{byte(time.Now().UnixNano())})
	}
	h := strings.ToUpper(hex.EncodeToString(b))
	return "ADM-" + h[:4] + "-" + h[4:8] + "-" + h[8:12] + "-" + h[12:]
}

func normBillingMode(m string) string {
	if strings.EqualFold(strings.TrimSpace(m), "prepaid") {
		return "prepaid"
	}
	return "standard"
}

const adminOpSelectCols = `id, bot_id, name, COALESCE(panel_name,''), COALESCE(panel_url,''), COALESCE(assigned_server_id,0),
	telegram_id, email, COALESCE(web_admin_id,0), activation_code, auto_open, COALESCE(billing_mode,'standard'), COALESCE(balance_irr,0),
	COALESCE(price_per_gb_irr,5000), COALESCE(price_per_day_irr,2000), COALESCE(base_create_fee_irr,0),
	super_admin, can_create_users, can_manage_clients,
	COALESCE(can_add_volume,1), COALESCE(can_add_days,1), COALESCE(can_reset_traffic,1), COALESCE(can_rotate_creds,1), COALESCE(can_delete_clients,1),
	can_payments, can_orders, can_users, can_broadcast, enabled, COALESCE(lite_mode,0), created_at`

type rowScanner interface {
	Scan(dest ...any) error
}

func scanAdminOp(rs rowScanner) (AdminBotOperator, error) {
	var op AdminBotOperator
	var ao, sa, cc, cm, cav, cad, crt, crc, cdc, cp, co, cu, cb, en, lm int
	err := rs.Scan(
		&op.ID, &op.BotID, &op.Name, &op.PanelName, &op.PanelURL, &op.AssignedServerID,
		&op.TelegramID, &op.Email, &op.WebAdminID, &op.ActivationCode, &ao, &op.BillingMode, &op.BalanceIRR,
		&op.PricePerGBIRR, &op.PricePerDayIRR, &op.BaseCreateFeeIRR,
		&sa, &cc, &cm, &cav, &cad, &crt, &crc, &cdc,
		&cp, &co, &cu, &cb, &en, &lm, &op.CreatedAt,
	)
	if err != nil {
		return op, err
	}
	op.BillingMode = normBillingMode(op.BillingMode)
	op.AutoOpen = ao == 1
	op.SuperAdmin = sa == 1
	op.CanCreateUsers = cc == 1
	op.CanManageClients = cm == 1
	op.CanAddVolume = cav == 1
	op.CanAddDays = cad == 1
	op.CanResetTraffic = crt == 1
	op.CanRotateCreds = crc == 1
	op.CanDeleteClients = cdc == 1
	op.CanPayments = cp == 1
	op.CanOrders = co == 1
	op.CanUsers = cu == 1
	op.CanBroadcast = cb == 1
	op.Enabled = en == 1
	op.LiteMode = lm == 1
	return op, nil
}

func (s *Store) enrichAdminOpMeta(op *AdminBotOperator) {
	_ = s.db.QueryRow("SELECT COALESCE(name,''), COALESCE(bot_username,'') FROM bots WHERE id=?", op.BotID).Scan(&op.BotName, &op.BotUsername)
	if op.AssignedServerID > 0 {
		_ = s.db.QueryRow("SELECT COALESCE(name,'') FROM servers_3xui WHERE id=?", op.AssignedServerID).Scan(&op.AssignedServerName)
	}
	if op.WebAdminID > 0 {
		_ = s.db.QueryRow("SELECT COALESCE(username,'') FROM admins WHERE id=?", op.WebAdminID).Scan(&op.WebUsername)
	}
	cutoff7d := time.Now().AddDate(0, 0, -7).Unix()
	_ = s.db.QueryRow("SELECT COUNT(*) FROM admin_activities WHERE bot_id=? AND admin_id=? AND action='create_user' AND created_at>=?", op.BotID, op.ID, cutoff7d).Scan(&op.UsersCreated7d)
	_ = s.db.QueryRow("SELECT COUNT(*) FROM admin_activities WHERE bot_id=? AND admin_id=? AND action IN ('renew','add_days') AND created_at>=?", op.BotID, op.ID, cutoff7d).Scan(&op.Renewals7d)
	_ = s.db.QueryRow("SELECT COALESCE(SUM(volume_gb),0) FROM admin_activities WHERE bot_id=? AND admin_id=? AND action IN ('create_user','add_volume') AND volume_gb>0 AND created_at>=?", op.BotID, op.ID, cutoff7d).Scan(&op.AssignedGB7d)
}

func (s *Store) ListAdminBotOperators(botID int64) ([]AdminBotOperator, error) {
	var rows *sql.Rows
	var err error
	if botID > 0 {
		rows, err = s.db.Query("SELECT "+adminOpSelectCols+" FROM admin_bot_users WHERE bot_id=? ORDER BY id DESC", botID)
	} else {
		rows, err = s.db.Query("SELECT "+adminOpSelectCols+" FROM admin_bot_users ORDER BY bot_id ASC, id DESC")
	}
	if err != nil {
		return nil, err
	}
	out := []AdminBotOperator{}
	for rows.Next() {
		op, err := scanAdminOp(rows)
		if err != nil {
			continue
		}
		out = append(out, op)
	}
	rows.Close()
	for i := range out {
		s.enrichAdminOpMeta(&out[i])
	}
	return out, nil
}

func (s *Store) GetAdminBotOperatorByID(botID, id int64) (*AdminBotOperator, error) {
	op, err := scanAdminOp(s.db.QueryRow("SELECT "+adminOpSelectCols+" FROM admin_bot_users WHERE bot_id=? AND id=? LIMIT 1", normBotID(botID), id))
	if err != nil {
		return nil, err
	}
	s.enrichAdminOpMeta(&op)
	return &op, nil
}

func (s *Store) GetAdminBotOperatorAny(id int64) (*AdminBotOperator, error) {
	op, err := scanAdminOp(s.db.QueryRow("SELECT "+adminOpSelectCols+" FROM admin_bot_users WHERE id=? LIMIT 1", id))
	if err != nil {
		return nil, err
	}
	s.enrichAdminOpMeta(&op)
	return &op, nil
}

func (s *Store) GetAdminBotOperatorByTG(botID, tgID int64) (*AdminBotOperator, bool) {
	if tgID <= 0 {
		return nil, false
	}
	op, err := scanAdminOp(s.db.QueryRow("SELECT "+adminOpSelectCols+" FROM admin_bot_users WHERE bot_id=? AND telegram_id=? LIMIT 1", normBotID(botID), tgID))
	if err != nil {
		return nil, false
	}
	return &op, true
}

func (s *Store) CreateAdminBotOperator(op *AdminBotOperator) (int64, string, error) {
	op.BotID = normBotID(op.BotID)
	op.Name = strings.TrimSpace(op.Name)
	op.Email = strings.ToLower(strings.TrimSpace(op.Email))
	op.PanelName = strings.TrimSpace(op.PanelName)
	op.PanelURL = strings.TrimRight(strings.TrimSpace(op.PanelURL), "/")
	op.BillingMode = normBillingMode(op.BillingMode)
	if op.Name == "" {
		if op.Email != "" {
			op.Name = op.Email
		} else {
			op.Name = "Admin"
		}
	}
	if op.PricePerGBIRR < 0 {
		op.PricePerGBIRR = 0
	}
	if op.PricePerDayIRR < 0 {
		op.PricePerDayIRR = 0
	}
	if op.BaseCreateFeeIRR < 0 {
		op.BaseCreateFeeIRR = 0
	}
	if op.BalanceIRR < 0 {
		op.BalanceIRR = 0
	}
	code := strings.ToUpper(strings.TrimSpace(op.ActivationCode))
	if code == "" {
		code = genAdminActCode()
	}
	if op.SuperAdmin {
		op.CanCreateUsers, op.CanManageClients = true, true
		op.CanAddVolume, op.CanAddDays, op.CanResetTraffic, op.CanRotateCreds, op.CanDeleteClients = true, true, true, true, true
		op.CanPayments, op.CanOrders, op.CanUsers, op.CanBroadcast = true, true, true, true
	}
	res, err := s.db.Exec(`INSERT INTO admin_bot_users(
		bot_id, name, panel_name, panel_url, assigned_server_id, telegram_id, email, web_admin_id, activation_code, auto_open,
		billing_mode, balance_irr, price_per_gb_irr, price_per_day_irr, base_create_fee_irr,
		super_admin, can_create_users, can_manage_clients,
		can_add_volume, can_add_days, can_reset_traffic, can_rotate_creds, can_delete_clients,
		can_payments, can_orders, can_users, can_broadcast, enabled, lite_mode, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		op.BotID, op.Name, op.PanelName, op.PanelURL, op.AssignedServerID, op.TelegramID, op.Email, op.WebAdminID, code, b2i(op.AutoOpen),
		op.BillingMode, op.BalanceIRR, op.PricePerGBIRR, op.PricePerDayIRR, op.BaseCreateFeeIRR,
		b2i(op.SuperAdmin), b2i(op.CanCreateUsers), b2i(op.CanManageClients),
		b2i(op.CanAddVolume), b2i(op.CanAddDays), b2i(op.CanResetTraffic), b2i(op.CanRotateCreds), b2i(op.CanDeleteClients),
		b2i(op.CanPayments), b2i(op.CanOrders), b2i(op.CanUsers), b2i(op.CanBroadcast), b2i(op.Enabled), b2i(op.LiteMode), time.Now().Unix())
	if err != nil {
		return 0, "", err
	}
	id, _ := res.LastInsertId()
	if op.BalanceIRR > 0 {
		s.RecordAdminActivity(AdminActivity{
			BotID: op.BotID, AdminID: id, AdminTGID: op.TelegramID, AdminName: op.Name,
			Action: "credit_charge", CostIRR: op.BalanceIRR, Note: "شارژ اولیه هنگام ساخت ادمین",
		})
	}
	return id, code, nil
}

func (s *Store) UpdateAdminBotOperator(op *AdminBotOperator) error {
	op.BotID = normBotID(op.BotID)
	op.Name = strings.TrimSpace(op.Name)
	op.Email = strings.ToLower(strings.TrimSpace(op.Email))
	op.PanelName = strings.TrimSpace(op.PanelName)
	op.PanelURL = strings.TrimRight(strings.TrimSpace(op.PanelURL), "/")
	op.BillingMode = normBillingMode(op.BillingMode)
	if op.SuperAdmin {
		op.CanCreateUsers, op.CanManageClients = true, true
		op.CanAddVolume, op.CanAddDays, op.CanResetTraffic, op.CanRotateCreds, op.CanDeleteClients = true, true, true, true, true
		op.CanPayments, op.CanOrders, op.CanUsers, op.CanBroadcast = true, true, true, true
	}
	_, err := s.db.Exec(`UPDATE admin_bot_users SET
		bot_id=?, name=?, panel_name=?, panel_url=?, assigned_server_id=?, telegram_id=?, email=?, web_admin_id=?, auto_open=?,
		billing_mode=?, price_per_gb_irr=?, price_per_day_irr=?, base_create_fee_irr=?,
		super_admin=?, can_create_users=?, can_manage_clients=?,
		can_add_volume=?, can_add_days=?, can_reset_traffic=?, can_rotate_creds=?, can_delete_clients=?,
		can_payments=?, can_orders=?, can_users=?, can_broadcast=?, enabled=?, lite_mode=?
		WHERE id=?`,
		op.BotID, op.Name, op.PanelName, op.PanelURL, op.AssignedServerID, op.TelegramID, op.Email, op.WebAdminID, b2i(op.AutoOpen),
		op.BillingMode, op.PricePerGBIRR, op.PricePerDayIRR, op.BaseCreateFeeIRR,
		b2i(op.SuperAdmin), b2i(op.CanCreateUsers), b2i(op.CanManageClients),
		b2i(op.CanAddVolume), b2i(op.CanAddDays), b2i(op.CanResetTraffic), b2i(op.CanRotateCreds), b2i(op.CanDeleteClients),
		b2i(op.CanPayments), b2i(op.CanOrders), b2i(op.CanUsers), b2i(op.CanBroadcast), b2i(op.Enabled), b2i(op.LiteMode),
		op.ID)
	return err
}

func (s *Store) ToggleAdminBotOperator(botID, id int64) (bool, error) {
	var en int
	if err := s.db.QueryRow("SELECT enabled FROM admin_bot_users WHERE id=? AND bot_id=?", id, normBotID(botID)).Scan(&en); err != nil {
		return false, err
	}
	next := 1
	if en == 1 {
		next = 0
	}
	_, err := s.db.Exec("UPDATE admin_bot_users SET enabled=? WHERE id=? AND bot_id=?", next, id, normBotID(botID))
	return next == 1, err
}

func (s *Store) DeleteAdminBotOperator(botID, id int64) error {
	botID = normBotID(botID)
	_, _ = s.db.Exec("DELETE FROM admin_activities WHERE bot_id=? AND admin_id=?", botID, id)
	_, err := s.db.Exec("DELETE FROM admin_bot_users WHERE id=? AND bot_id=?", id, botID)
	return err
}

// AdjustAdminBalance adds or deducts credit balance for an Admin Bot operator and records it in admin_activities atomically.
func (s *Store) AdjustAdminBalance(botID, adminID, deltaIRR int64, actor, note string) (int64, error) {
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
	var bal, tgID int64
	var name string
	if err := tx.QueryRow("SELECT COALESCE(balance_irr,0), telegram_id, name FROM admin_bot_users WHERE id=? AND bot_id=?", adminID, botID).Scan(&bal, &tgID, &name); err != nil {
		return 0, errors.New("ادمین یافت نشد")
	}
	if deltaIRR > 0 && bal > math.MaxInt64-deltaIRR {
		return bal, errors.New("balance overflow")
	}
	next := bal + deltaIRR
	if next < 0 {
		next = 0
	}
	if _, err := tx.Exec("UPDATE admin_bot_users SET balance_irr=? WHERE id=? AND bot_id=?", next, adminID, botID); err != nil {
		return bal, err
	}
	act := "credit_charge"
	amt := deltaIRR
	if deltaIRR < 0 {
		act = "credit_deduct"
		amt = -deltaIRR
	}
	if note == "" {
		note = "تغییر موجودی توسط " + actor
	}
	if _, err := tx.Exec(`INSERT INTO admin_activities(bot_id, admin_id, admin_tg_id, admin_name, action, target_email, server_id, server_name, volume_gb, days, cost_irr, note, created_at)
		VALUES(?,?,?,?,?,'',0,'',0,0,?,?,?)`,
		botID, adminID, tgID, name, act, amt, note, time.Now().Unix()); err != nil {
		return bal, err
	}
	if err := tx.Commit(); err != nil {
		return bal, err
	}
	committed = true
	return next, nil
}

// DeductAdminBalanceAtomic atomically checks and deducts costIRR from a prepaid admin's wallet.
func (s *Store) DeductAdminBalanceAtomic(botID, adminID, costIRR int64) (int64, error) {
	if costIRR < 0 {
		return 0, errors.New("مبلغ هزینه نامعتبر است")
	}
	botID = normBotID(botID)
	s.mu.Lock()
	defer s.mu.Unlock()
	var bal int64
	if err := s.db.QueryRow("SELECT COALESCE(balance_irr,0) FROM admin_bot_users WHERE id=? AND bot_id=?", adminID, botID).Scan(&bal); err != nil {
		return 0, errors.New("حساب ادمین یافت نشد")
	}
	if costIRR == 0 {
		return bal, nil
	}
	if bal < costIRR {
		return bal, errors.New("موجودی کیف پول ادمین کافی نیست")
	}
	next := bal - costIRR
	_, err := s.db.Exec("UPDATE admin_bot_users SET balance_irr=? WHERE id=? AND bot_id=?", next, adminID, botID)
	return next, err
}

func (s *Store) ActivateAdminOperator(botID int64, tokenOrEmail string, tgID int64) (*AdminBotOperator, error) {
	botID = normBotID(botID)
	raw := strings.TrimSpace(tokenOrEmail)
	if raw == "" || tgID <= 0 {
		return nil, errors.New("کد فعال‌سازی یا ایمیل معتبر نیست")
	}
	upCode := strings.ToUpper(raw)

	if err := func() error {
		s.mu.Lock()
		defer s.mu.Unlock()
		var id, existingTG int64
		var en int
		err := s.db.QueryRow(`SELECT id, telegram_id, enabled FROM admin_bot_users
			WHERE bot_id=? AND activation_code<>'' AND UPPER(activation_code)=? LIMIT 1`,
			botID, upCode).Scan(&id, &existingTG, &en)
		if err != nil {
			return errors.New("کد فعال‌سازی در لیست ادمین‌های این ربات یافت نشد (برای امنیت، فعال‌سازی فقط با کد یکتا مجاز است)")
		}
		if en != 1 {
			return errors.New("این حساب ادمین توسط مدیریت غیرفعال شده است")
		}
		if existingTG > 0 && existingTG != tgID {
			return errors.New("این کد/ایمیل قبلاً به یک حساب تلگرام دیگر متصل شده است")
		}
		if existingTG == 0 {
			res, uerr := s.db.Exec("UPDATE admin_bot_users SET telegram_id=? WHERE id=? AND bot_id=? AND enabled=1 AND telegram_id=0", tgID, id, botID)
			if uerr != nil {
				return uerr
			}
			if n, _ := res.RowsAffected(); n == 0 {
				return errors.New("این کد/ایمیل قبلاً به یک حساب تلگرام دیگر متصل شده است")
			}
		}
		return nil
	}(); err != nil {
		return nil, err
	}
	op, ok := s.GetAdminBotOperatorByTG(botID, tgID)
	if !ok {
		return nil, errors.New("خطا در بارگذاری دسترسی ادمین")
	}
	return op, nil
}

// ── Per-Admin Activity Ledger & Weekly/Monthly Analytics ──

func (s *Store) RecordAdminActivity(a AdminActivity) {
	a.BotID = normBotID(a.BotID)
	if a.CreatedAt == 0 {
		a.CreatedAt = time.Now().Unix()
	}
	_, _ = s.db.Exec(`INSERT INTO admin_activities(bot_id, admin_id, admin_tg_id, admin_name, action, target_email, server_id, server_name, volume_gb, days, cost_irr, note, created_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		a.BotID, a.AdminID, a.AdminTGID, strings.TrimSpace(a.AdminName), strings.TrimSpace(a.Action),
		strings.TrimSpace(a.TargetEmail), a.ServerID, strings.TrimSpace(a.ServerName),
		a.VolumeGB, a.Days, a.CostIRR, strings.TrimSpace(a.Note), a.CreatedAt)
}

func (s *Store) ListOrdersByAdmin(botID, adminID int64, limit int) ([]Order, error) {
	botID = normBotID(botID)
	if limit <= 0 || limit > 500 {
		limit = 150
	}
	rows, err := s.db.Query(`SELECT o.id, o.bot_id, o.order_code, o.user_id, COALESCE(u.username,''), o.product_id, o.product_name, o.product_kind, o.server_id,
		o.amount_irr, o.amount_usd, o.status, o.client_email, o.client_uuid, o.sub_id, o.sub_url, o.delivered_data, o.expires_at, COALESCE(o.created_by_admin_id,0), o.created_at
		FROM orders o LEFT JOIN users u ON u.bot_id = o.bot_id AND u.id = o.user_id
		WHERE o.bot_id=? AND COALESCE(o.created_by_admin_id,0)=? ORDER BY o.id DESC LIMIT ?`, botID, adminID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Order{}
	for rows.Next() {
		var o Order
		if rows.Scan(&o.ID, &o.BotID, &o.OrderCode, &o.UserID, &o.Username, &o.ProductID, &o.ProductName, &o.ProductKind, &o.ServerID,
			&o.AmountIRR, &o.AmountUSD, &o.Status, &o.ClientEmail, &o.ClientUUID, &o.SubID, &o.SubURL, &o.DeliveredData, &o.ExpiresAt, &o.CreatedByAdminID, &o.CreatedAt) == nil {
			out = append(out, o)
		}
	}
	return out, nil
}

func (s *Store) ResetAdminOperatorStats(botID, adminID int64) (int64, error) {
	botID = normBotID(botID)
	res, err := s.db.Exec("DELETE FROM admin_activities WHERE bot_id=? AND admin_id=?", botID, adminID)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

func (s *Store) GetAdminOperatorReport(botID, adminID int64, rangeDays int) (*AdminOperatorReport, error) {
	return s.GetAdminOperatorReportRange(botID, adminID, rangeDays, 0, 0)
}

func (s *Store) GetAdminOperatorReportRange(botID, adminID int64, rangeDays int, fromTs, toTs int64) (*AdminOperatorReport, error) {
	botID = normBotID(botID)
	op, err := s.GetAdminBotOperatorByID(botID, adminID)
	if err != nil {
		return nil, err
	}
	rep := &AdminOperatorReport{
		Operator:   *op,
		RangeDays:  rangeDays,
		Daily:      []AdminDailyStat{},
		Activities: []AdminActivity{},
		Orders:     []Order{},
	}

	useCustomRange := fromTs > 0 || toTs > 0
	where := "bot_id=? AND admin_id=?"
	args := []any{botID, adminID}
	if useCustomRange {
		if fromTs > 0 {
			where += " AND created_at>=?"
			args = append(args, fromTs)
		}
		if toTs > 0 {
			where += " AND created_at<=?"
			args = append(args, toTs)
		}
	} else if rangeDays > 0 {
		cutoff := time.Now().AddDate(0, 0, -rangeDays).Unix()
		where += " AND created_at>=?"
		args = append(args, cutoff)
	}

	// Compute exact aggregates over full range in SQL (not truncated by LIMIT 500)
	_ = s.db.QueryRow(`SELECT
		COALESCE(SUM(CASE WHEN action='create_user' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN action IN ('renew','add_days') THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN action='add_volume' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN action='reset_traffic' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN action='rotate_creds' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN action='delete_client' THEN 1 ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN action IN ('create_user','add_volume') AND volume_gb>0 THEN volume_gb ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN action IN ('create_user','renew','add_days') AND days>0 THEN days ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN action IN ('create_user','renew','add_days','add_volume') THEN cost_irr ELSE 0 END), 0),
		COALESCE(SUM(CASE WHEN action='credit_charge' THEN cost_irr ELSE 0 END), 0)
		FROM admin_activities WHERE `+where, args...).Scan(
		&rep.UsersCreated, &rep.RenewalsCount, &rep.AddVolumeCount, &rep.ResetsCount, &rep.RotatesCount, &rep.DeletesCount,
		&rep.TotalAssignedGB, &rep.TotalAddedDays, &rep.TotalSpentIRR, &rep.TotalChargedIRR)

	rows, err := s.db.Query(`SELECT id, bot_id, admin_id, admin_tg_id, admin_name, action, target_email, server_id, server_name, volume_gb, days, cost_irr, note, created_at
		FROM admin_activities WHERE `+where+` ORDER BY id DESC LIMIT 500`, args...)
	if err == nil {
		defer rows.Close()
		for rows.Next() {
			var a AdminActivity
			if rows.Scan(&a.ID, &a.BotID, &a.AdminID, &a.AdminTGID, &a.AdminName, &a.Action, &a.TargetEmail, &a.ServerID, &a.ServerName, &a.VolumeGB, &a.Days, &a.CostIRR, &a.Note, &a.CreatedAt) == nil {
				rep.Activities = append(rep.Activities, a)
			}
		}
	}

	// Build daily breakdown chart (supports custom from/to dates, 1d, 3d, 7d, 14d)
	now := time.Now()
	loc := now.Location()
	todayStart := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, loc)
	var startDay, endDay time.Time
	if useCustomRange {
		if fromTs > 0 {
			t0 := time.Unix(fromTs, 0).In(loc)
			startDay = time.Date(t0.Year(), t0.Month(), t0.Day(), 0, 0, 0, 0, loc)
		} else {
			startDay = todayStart.AddDate(0, 0, -6)
		}
		if toTs > 0 {
			t1 := time.Unix(toTs, 0).In(loc)
			endDay = time.Date(t1.Year(), t1.Month(), t1.Day(), 0, 0, 0, 0, loc)
		} else {
			endDay = todayStart
		}
		if endDay.Before(startDay) {
			endDay = startDay
		}
		if int(endDay.Sub(startDay).Hours()/24) > 30 {
			startDay = endDay.AddDate(0, 0, -30)
		}
	} else {
		chartDays := rangeDays
		if chartDays <= 0 {
			chartDays = 7
		} else if chartDays > 14 {
			chartDays = 14
		}
		endDay = todayStart
		startDay = todayStart.AddDate(0, 0, -(chartDays - 1))
	}
	// Single-pass query for daily chart instead of 4*N queries
	dailyMap := map[string]*AdminDailyStat{}
	for d0 := startDay; !d0.After(endDay); d0 = d0.AddDate(0, 0, 1) {
		k := d0.Format("2006-01-02")
		dailyMap[k] = &AdminDailyStat{Day: d0.Format("01/02")}
	}
	if drows, derr := s.db.Query(`SELECT action, volume_gb, cost_irr, created_at FROM admin_activities
		WHERE bot_id=? AND admin_id=? AND created_at>=? AND created_at<?`,
		botID, adminID, startDay.Unix(), endDay.AddDate(0, 0, 1).Unix()); derr == nil {
		for drows.Next() {
			var act string
			var vol, cost, ts int64
			if drows.Scan(&act, &vol, &cost, &ts) == nil {
				k := time.Unix(ts, 0).In(loc).Format("2006-01-02")
				ds := dailyMap[k]
				if ds == nil {
					continue
				}
				switch act {
				case "create_user":
					ds.Created++
					if vol > 0 {
						ds.AssignedGB += int(vol)
					}
					ds.SpentIRR += cost
				case "renew", "add_days":
					ds.Renewals++
					ds.SpentIRR += cost
				case "add_volume":
					if vol > 0 {
						ds.AssignedGB += int(vol)
					}
					ds.SpentIRR += cost
				}
			}
		}
		drows.Close()
	}
	for d0 := startDay; !d0.After(endDay); d0 = d0.AddDate(0, 0, 1) {
		rep.Daily = append(rep.Daily, *dailyMap[d0.Format("2006-01-02")])
	}

	ords, _ := s.ListOrdersByAdmin(botID, adminID, 120)
	rep.Orders = ords
	for _, o := range ords {
		if o.Status == "active" {
			rep.ActiveOrdersCnt++
		}
	}
	return rep, nil
}

// SearchOrdersAdmin searches local orders for a bot by order_code, client_email, sub_id, client_uuid or user_id.
func (s *Store) SearchOrdersAdmin(botID int64, query string, limit int) ([]Order, error) {
	botID = normBotID(botID)
	q := strings.ToLower(strings.TrimSpace(query))
	if q == "" {
		return nil, nil
	}
	if limit <= 0 || limit > 30 {
		limit = 12
	}
	pat := "%" + escapeLike(q) + "%"
	rows, err := s.db.Query(`SELECT o.id, o.bot_id, o.order_code, o.user_id, COALESCE(u.username,''), o.product_id, o.product_name, o.product_kind, o.server_id,
		o.amount_irr, o.amount_usd, o.status, o.client_email, o.client_uuid, o.sub_id, o.sub_url, o.delivered_data, o.expires_at, COALESCE(o.created_by_admin_id,0), o.created_at
		FROM orders o LEFT JOIN users u ON u.bot_id = o.bot_id AND u.id = o.user_id
		WHERE o.bot_id = ? AND (
			LOWER(o.order_code) LIKE ? ESCAPE '\' OR
			LOWER(o.client_email) LIKE ? ESCAPE '\' OR
			LOWER(o.client_uuid) LIKE ? ESCAPE '\' OR
			LOWER(o.sub_id) LIKE ? ESCAPE '\' OR
			LOWER(o.sub_url) LIKE ? ESCAPE '\' OR
			LOWER(o.delivered_data) LIKE ? ESCAPE '\' OR
			LOWER(COALESCE(u.username,'')) LIKE ? ESCAPE '\' OR
			LOWER(COALESCE(u.full_name,'')) LIKE ? ESCAPE '\' OR
			LOWER(CAST(o.user_id AS TEXT)) = ?
		) ORDER BY o.id DESC LIMIT ?`, botID, pat, pat, pat, pat, pat, pat, pat, pat, q, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Order{}
	for rows.Next() {
		var o Order
		if rows.Scan(&o.ID, &o.BotID, &o.OrderCode, &o.UserID, &o.Username, &o.ProductID, &o.ProductName, &o.ProductKind, &o.ServerID,
			&o.AmountIRR, &o.AmountUSD, &o.Status, &o.ClientEmail, &o.ClientUUID, &o.SubID, &o.SubURL, &o.DeliveredData, &o.ExpiresAt, &o.CreatedByAdminID, &o.CreatedAt) == nil {
			out = append(out, o)
		}
	}
	return out, nil
}

func (s *Store) UpdateOrderCredentials(id int64, newUUID, newSubID, newSubURL string) error {
	_, err := s.db.Exec("UPDATE orders SET client_uuid=?, sub_id=?, sub_url=? WHERE id=?", newUUID, newSubID, newSubURL, id)
	return err
}
