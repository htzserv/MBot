package db

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"time"
)

func genBindToken() (string, error) {
	b := make([]byte, 8)
	if _, err := io.ReadFull(rand.Reader, b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// GetOrCreateServiceBindToken reuses an existing unexpired, unclaimed bind token
// for the same order or (server_id, client_email), or creates a new 7-day token.
func (s *Store) GetOrCreateServiceBindToken(bt *ServiceBindToken) (*ServiceBindToken, error) {
	if bt == nil {
		return nil, errors.New("bind token payload is nil")
	}
	botID := normBotID(bt.BotID)
	now := time.Now().Unix()
	exp := now + 7*86400
	email := strings.TrimSpace(bt.ClientEmail)

	s.mu.Lock()
	defer s.mu.Unlock()

	var existing ServiceBindToken
	found := false
	if bt.OrderID > 0 {
		err := s.db.QueryRow(`SELECT id, bot_id, token, order_id, server_id, client_email, client_uuid, sub_id, sub_url,
			expires_at_service, product_name, created_by_tg_id, created_by_admin_id,
			claimed_by_tg_id, claimed_order_id, claimed_at, token_expires_at, created_at
			FROM service_bind_tokens
			WHERE bot_id=? AND order_id=? AND claimed_by_tg_id=0 AND token_expires_at>?
			ORDER BY id DESC LIMIT 1`, botID, bt.OrderID, now).
			Scan(&existing.ID, &existing.BotID, &existing.Token, &existing.OrderID, &existing.ServerID,
				&existing.ClientEmail, &existing.ClientUUID, &existing.SubID, &existing.SubURL,
				&existing.ExpiresAtService, &existing.ProductName, &existing.CreatedByTGID, &existing.CreatedByAdminID,
				&existing.ClaimedByTGID, &existing.ClaimedOrderID, &existing.ClaimedAt, &existing.TokenExpiresAt, &existing.CreatedAt)
		if err == nil {
			found = true
		}
	}
	if !found && email != "" {
		err := s.db.QueryRow(`SELECT id, bot_id, token, order_id, server_id, client_email, client_uuid, sub_id, sub_url,
			expires_at_service, product_name, created_by_tg_id, created_by_admin_id,
			claimed_by_tg_id, claimed_order_id, claimed_at, token_expires_at, created_at
			FROM service_bind_tokens
			WHERE bot_id=? AND server_id=? AND LOWER(client_email)=LOWER(?) AND claimed_by_tg_id=0 AND token_expires_at>?
			ORDER BY id DESC LIMIT 1`, botID, bt.ServerID, email, now).
			Scan(&existing.ID, &existing.BotID, &existing.Token, &existing.OrderID, &existing.ServerID,
				&existing.ClientEmail, &existing.ClientUUID, &existing.SubID, &existing.SubURL,
				&existing.ExpiresAtService, &existing.ProductName, &existing.CreatedByTGID, &existing.CreatedByAdminID,
				&existing.ClaimedByTGID, &existing.ClaimedOrderID, &existing.ClaimedAt, &existing.TokenExpiresAt, &existing.CreatedAt)
		if err == nil {
			found = true
		}
	}

	if found {
		if _, err := s.db.Exec(`UPDATE service_bind_tokens
			SET client_uuid=?, sub_id=?, sub_url=?, expires_at_service=?, product_name=?, token_expires_at=?, created_by_tg_id=?, created_by_admin_id=?
			WHERE id=?`,
			bt.ClientUUID, bt.SubID, bt.SubURL, bt.ExpiresAtService, bt.ProductName, exp, bt.CreatedByTGID, bt.CreatedByAdminID, existing.ID); err != nil {
			return nil, err
		}
		existing.ClientUUID = bt.ClientUUID
		existing.SubID = bt.SubID
		existing.SubURL = bt.SubURL
		existing.ExpiresAtService = bt.ExpiresAtService
		existing.ProductName = bt.ProductName
		existing.TokenExpiresAt = exp
		existing.CreatedByTGID = bt.CreatedByTGID
		existing.CreatedByAdminID = bt.CreatedByAdminID
		return &existing, nil
	}

	tok, err := genBindToken()
	if err != nil {
		return nil, err
	}
	res, err := s.db.Exec(`INSERT INTO service_bind_tokens(
		bot_id, token, order_id, server_id, client_email, client_uuid, sub_id, sub_url,
		expires_at_service, product_name, created_by_tg_id, created_by_admin_id,
		claimed_by_tg_id, claimed_order_id, claimed_at, token_expires_at, created_at
	) VALUES(?,?,?,?,?,?,?,?,?,?,?,?,0,0,0,?,?)`,
		botID, tok, bt.OrderID, bt.ServerID, email, bt.ClientUUID, bt.SubID, bt.SubURL,
		bt.ExpiresAtService, bt.ProductName, bt.CreatedByTGID, bt.CreatedByAdminID, exp, now)
	if err != nil {
		return nil, err
	}
	id, _ := res.LastInsertId()
	out := *bt
	out.ID = id
	out.BotID = botID
	out.Token = tok
	out.ClientEmail = email
	out.ClaimedByTGID = 0
	out.ClaimedOrderID = 0
	out.ClaimedAt = 0
	out.TokenExpiresAt = exp
	out.CreatedAt = now
	return &out, nil
}

func (s *Store) GetServiceBindToken(botID int64, token string) (*ServiceBindToken, error) {
	botID = normBotID(botID)
	token = strings.TrimSpace(token)
	if token == "" {
		return nil, errors.New("empty bind token")
	}
	var out ServiceBindToken
	err := s.db.QueryRow(`SELECT id, bot_id, token, order_id, server_id, client_email, client_uuid, sub_id, sub_url,
		expires_at_service, product_name, created_by_tg_id, created_by_admin_id,
		claimed_by_tg_id, claimed_order_id, claimed_at, token_expires_at, created_at
		FROM service_bind_tokens WHERE bot_id=? AND token=?`, botID, token).
		Scan(&out.ID, &out.BotID, &out.Token, &out.OrderID, &out.ServerID,
			&out.ClientEmail, &out.ClientUUID, &out.SubID, &out.SubURL,
			&out.ExpiresAtService, &out.ProductName, &out.CreatedByTGID, &out.CreatedByAdminID,
			&out.ClaimedByTGID, &out.ClaimedOrderID, &out.ClaimedAt, &out.TokenExpiresAt, &out.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &out, nil
}

func (s *Store) ClaimServiceBindToken(botID int64, token string, claimedByTGID, claimedOrderID int64) (bool, error) {
	if claimedByTGID <= 0 {
		return false, errors.New("invalid claiming telegram id")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now().Unix()
	res, err := s.db.Exec(`UPDATE service_bind_tokens
		SET claimed_by_tg_id=?, claimed_order_id=?, claimed_at=?
		WHERE bot_id=? AND token=? AND claimed_by_tg_id=0 AND (token_expires_at = 0 OR token_expires_at >= ?)`,
		claimedByTGID, claimedOrderID, now, normBotID(botID), strings.TrimSpace(token), now)
	if err != nil {
		return false, err
	}
	aff, err := res.RowsAffected()
	return aff > 0, err
}

// ReleaseServiceBindToken unclaims a token if subsequent order creation/reassignment failed.
func (s *Store) ReleaseServiceBindToken(botID int64, token string, claimedByTGID int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, _ = s.db.Exec(`UPDATE service_bind_tokens SET claimed_by_tg_id=0, claimed_order_id=0, claimed_at=0
		WHERE bot_id=? AND token=? AND claimed_by_tg_id=? AND claimed_order_id=0`,
		normBotID(botID), strings.TrimSpace(token), claimedByTGID)
}

func (s *Store) SetServiceBindTokenOrder(botID int64, token string, claimedByTGID, claimedOrderID int64) error {
	_, err := s.db.Exec(`UPDATE service_bind_tokens
		SET claimed_order_id=?
		WHERE bot_id=? AND token=? AND claimed_by_tg_id=?`,
		claimedOrderID, normBotID(botID), strings.TrimSpace(token), claimedByTGID)
	return err
}

func (s *Store) ReassignOrderOwner(botID, orderID, newUserID int64) error {
	_, err := s.db.Exec(`UPDATE orders
		SET user_id=?, status=CASE WHEN status='' THEN 'active' ELSE status END
		WHERE id=? AND bot_id=?`, newUserID, orderID, normBotID(botID))
	return err
}

func (s *Store) FindOrderByServerEmail(botID, serverID int64, clientEmail string) (*Order, error) {
	botID = normBotID(botID)
	email := strings.TrimSpace(clientEmail)
	if email == "" {
		return nil, errors.New("empty client email")
	}
	var o Order
	err := s.db.QueryRow(`SELECT o.id, o.bot_id, o.order_code, o.user_id, COALESCE(u.username,''), o.product_id, o.product_name, o.product_kind, o.server_id,
		o.amount_irr, o.amount_usd, o.status, o.client_email, o.client_uuid, o.sub_id, o.sub_url, o.delivered_data, o.expires_at, o.created_at
		FROM orders o LEFT JOIN users u ON u.bot_id = o.bot_id AND u.id = o.user_id
		WHERE o.bot_id=? AND o.server_id=? AND LOWER(o.client_email)=LOWER(?)
		ORDER BY o.id DESC LIMIT 1`, botID, serverID, email).
		Scan(&o.ID, &o.BotID, &o.OrderCode, &o.UserID, &o.Username, &o.ProductID, &o.ProductName, &o.ProductKind, &o.ServerID,
			&o.AmountIRR, &o.AmountUSD, &o.Status, &o.ClientEmail, &o.ClientUUID, &o.SubID, &o.SubURL, &o.DeliveredData, &o.ExpiresAt, &o.CreatedAt)
	if err != nil {
		return nil, err
	}
	return &o, nil
}

func (s *Store) UpdateOrderLiveSync(botID, id, userID int64, clientUUID, subID, subURL string, expiresAt int64, status string) error {
	if strings.TrimSpace(status) == "" {
		status = "active"
	}
	_, err := s.db.Exec(`UPDATE orders
		SET user_id=?, client_uuid=?, sub_id=?, sub_url=?, expires_at=?, status=?
		WHERE id=? AND bot_id=?`,
		userID, clientUUID, subID, subURL, expiresAt, status, id, normBotID(botID))
	return err
}
