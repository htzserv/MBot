package db

import (
	"errors"
	"strings"
	"time"
)

func normTutorialCategory(cat string) string {
	switch strings.ToLower(strings.TrimSpace(cat)) {
	case "android", "اندروید":
		return "android"
	case "ios", "iphone", "آیفون":
		return "ios"
	case "windows", "win", "ویندوز":
		return "windows"
	case "mac", "macos", "مک":
		return "mac"
	case "linux", "لینوکس":
		return "linux"
	default:
		return "general"
	}
}

func normTutorialMediaType(mt string) string {
	switch strings.ToLower(strings.TrimSpace(mt)) {
	case "photo", "video", "document":
		return strings.ToLower(strings.TrimSpace(mt))
	default:
		return ""
	}
}

func (s *Store) ListTutorials(botID int64, category string, onlyEnabled bool) ([]Tutorial, error) {
	botID = normBotID(botID)
	q := `SELECT id, bot_id, title, category, body, media_type, media_file_id, video_url, button_label, COALESCE(custom_emoji_id,''), sort_order, enabled, created_at, updated_at
		FROM tutorials WHERE bot_id = ?`
	args := []any{botID}
	if strings.TrimSpace(category) != "" {
		q += " AND category = ?"
		args = append(args, normTutorialCategory(category))
	}
	if onlyEnabled {
		q += " AND enabled = 1"
	}
	q += " ORDER BY sort_order ASC, id ASC"
	rows, err := s.db.Query(q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Tutorial{}
	for rows.Next() {
		var t Tutorial
		var en int
		if rows.Scan(&t.ID, &t.BotID, &t.Title, &t.Category, &t.Body, &t.MediaType, &t.MediaFileID, &t.VideoURL, &t.ButtonLabel, &t.CustomEmojiID, &t.SortOrder, &en, &t.CreatedAt, &t.UpdatedAt) == nil {
			t.Enabled = en == 1
			out = append(out, t)
		}
	}
	return out, nil
}

func (s *Store) GetTutorial(id int64) (*Tutorial, error) {
	var t Tutorial
	var en int
	err := s.db.QueryRow(`SELECT id, bot_id, title, category, body, media_type, media_file_id, video_url, button_label, COALESCE(custom_emoji_id,''), sort_order, enabled, created_at, updated_at
		FROM tutorials WHERE id = ?`, id).
		Scan(&t.ID, &t.BotID, &t.Title, &t.Category, &t.Body, &t.MediaType, &t.MediaFileID, &t.VideoURL, &t.ButtonLabel, &t.CustomEmojiID, &t.SortOrder, &en, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return nil, err
	}
	t.Enabled = en == 1
	return &t, nil
}

func validateTutorialURL(raw string) (string, error) {
	u := strings.TrimSpace(raw)
	if u == "" {
		return "", nil
	}
	low := strings.ToLower(u)
	if !strings.HasPrefix(low, "https://") && !strings.HasPrefix(low, "http://") {
		return "", errors.New("لینک آموزش باید با https:// یا http:// شروع شود")
	}
	return u, nil
}

func (s *Store) CreateTutorial(t *Tutorial) (int64, error) {
	if t == nil || strings.TrimSpace(t.Title) == "" {
		return 0, errors.New("عنوان آموزش الزامی است")
	}
	vURL, err := validateTutorialURL(t.VideoURL)
	if err != nil {
		return 0, err
	}
	now := time.Now().Unix()
	cat := normTutorialCategory(t.Category)
	mt := normTutorialMediaType(t.MediaType)
	res, err := s.db.Exec(`INSERT INTO tutorials(bot_id, title, category, body, media_type, media_file_id, video_url, button_label, custom_emoji_id, sort_order, enabled, created_at, updated_at)
		VALUES(?,?,?,?,?,?,?,?,?,?,?,?,?)`,
		normBotID(t.BotID),
		strings.TrimSpace(t.Title),
		cat,
		strings.TrimSpace(t.Body),
		mt,
		strings.TrimSpace(t.MediaFileID),
		vURL,
		strings.TrimSpace(t.ButtonLabel),
		strings.TrimSpace(t.CustomEmojiID),
		t.SortOrder,
		b2i(t.Enabled),
		now,
		now,
	)
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

func (s *Store) UpdateTutorial(t *Tutorial) error {
	if t == nil || t.ID <= 0 || strings.TrimSpace(t.Title) == "" {
		return errors.New("شناسه یا عنوان آموزش نامعتبر است")
	}
	vURL, err := validateTutorialURL(t.VideoURL)
	if err != nil {
		return err
	}
	now := time.Now().Unix()
	_, err = s.db.Exec(`UPDATE tutorials
		SET title=?, category=?, body=?, media_type=?, media_file_id=?, video_url=?, button_label=?, custom_emoji_id=?, sort_order=?, enabled=?, updated_at=?
		WHERE id=? AND bot_id=?`,
		strings.TrimSpace(t.Title),
		normTutorialCategory(t.Category),
		strings.TrimSpace(t.Body),
		normTutorialMediaType(t.MediaType),
		strings.TrimSpace(t.MediaFileID),
		vURL,
		strings.TrimSpace(t.ButtonLabel),
		strings.TrimSpace(t.CustomEmojiID),
		t.SortOrder,
		b2i(t.Enabled),
		now,
		t.ID,
		normBotID(t.BotID),
	)
	return err
}

func (s *Store) ToggleTutorial(botID, id int64) (bool, error) {
	botID = normBotID(botID)
	var cur int
	if err := s.db.QueryRow("SELECT enabled FROM tutorials WHERE id=? AND bot_id=?", id, botID).Scan(&cur); err != nil {
		return false, err
	}
	next := 1
	if cur == 1 {
		next = 0
	}
	_, err := s.db.Exec("UPDATE tutorials SET enabled=?, updated_at=? WHERE id=? AND bot_id=?", next, time.Now().Unix(), id, botID)
	return next == 1, err
}

func (s *Store) DeleteTutorial(botID, id int64) error {
	_, err := s.db.Exec("DELETE FROM tutorials WHERE id=? AND bot_id=?", id, normBotID(botID))
	return err
}

// ── Ticket <-> Ops Forum Topic Mapping ──

func (s *Store) SetTicketGroupMsg(ticketID, chatID, msgID int64) error {
	if ticketID <= 0 || chatID == 0 || msgID <= 0 {
		return nil
	}
	_, err := s.db.Exec("UPDATE tickets SET group_chat_id=?, group_msg_id=?, updated_at=? WHERE id=?",
		chatID, msgID, time.Now().Unix(), ticketID)
	return err
}

func (s *Store) GetTicketByGroupMsg(botID, chatID, msgID int64) (*Ticket, error) {
	var t Ticket
	err := s.db.QueryRow(`SELECT t.id, t.bot_id, t.user_id, COALESCE(u.username,''), COALESCE(u.full_name,''), t.subject, t.message, t.admin_reply, t.status, COALESCE(t.group_chat_id,0), COALESCE(t.group_msg_id,0), t.created_at, t.updated_at
		FROM tickets t LEFT JOIN users u ON u.bot_id = t.bot_id AND u.id = t.user_id
		WHERE t.bot_id=? AND t.group_chat_id=? AND t.group_msg_id=? LIMIT 1`,
		normBotID(botID), chatID, msgID).
		Scan(&t.ID, &t.BotID, &t.UserID, &t.Username, &t.FullName, &t.Subject, &t.Message, &t.AdminReply, &t.Status, &t.GroupChatID, &t.GroupMsgID, &t.CreatedAt, &t.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &t, nil
}
