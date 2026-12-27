package bot

import (
	"fmt"
	"sync"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/fulfill"
)

type Manager struct {
	store     *db.Store
	fulfiller *fulfill.Service

	mu   sync.Mutex
	bots map[int64]*Bot
}

func NewManager(store *db.Store, fulfiller *fulfill.Service) *Manager {
	return &Manager{
		store:     store,
		fulfiller: fulfiller,
		bots:      map[int64]*Bot{},
	}
}

func (m *Manager) getExisting(botID int64) *Bot {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	m.mu.Lock()
	b, ok := m.bots[botID]
	m.mu.Unlock()
	if ok && b != nil {
		return b
	}
	// Never resurrect a deleted bot from passive calls; verify it still exists in DB.
	if _, err := m.store.GetBot(botID, false); err != nil {
		return nil
	}
	return m.getOrCreate(botID)
}

func (m *Manager) getOrCreate(botID int64) *Bot {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if b, ok := m.bots[botID]; ok {
		return b
	}
	b := New(botID, m.store, m.fulfiller)
	m.bots[botID] = b
	b.Start()
	return b
}

func (m *Manager) StartAll() {
	list, err := m.store.ListBots(false)
	if err != nil || len(list) == 0 {
		m.getOrCreate(1)
		return
	}
	for _, bi := range list {
		m.getOrCreate(bi.ID)
	}
}

func (m *Manager) ReloadBot(botID int64) {
	if b := m.getExisting(botID); b != nil {
		b.Reload()
	}
}

func (m *Manager) StopBot(botID int64) {
	m.mu.Lock()
	b, ok := m.bots[botID]
	if ok {
		delete(m.bots, botID)
	}
	m.mu.Unlock()
	if ok && b != nil {
		b.Stop()
	}
}

func (m *Manager) StopAll() {
	m.mu.Lock()
	all := make([]*Bot, 0, len(m.bots))
	for id, b := range m.bots {
		all = append(all, b)
		delete(m.bots, id)
	}
	m.mu.Unlock()
	for _, b := range all {
		b.Stop()
	}
}

func (m *Manager) Status(botID int64) BotStatus {
	if b := m.getExisting(botID); b != nil {
		return b.Status()
	}
	return BotStatus{BotID: botID}
}

func (m *Manager) ListStatuses() map[int64]BotStatus {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make(map[int64]BotStatus, len(m.bots))
	for id, b := range m.bots {
		out[id] = b.Status()
	}
	return out
}

func (m *Manager) SendMessage(botID, chatID int64, html string) {
	if b := m.getExisting(botID); b != nil {
		b.SendMessage(chatID, html)
	}
}

func (m *Manager) NotifySuperAdmins(botID int64, html string) {
	if b := m.getExisting(botID); b != nil {
		b.NotifySuperAdmins(html)
	}
}

func (m *Manager) DeliverOrderCard(botID, orderID int64) {
	if b := m.getExisting(botID); b != nil {
		b.DeliverOrderCard(orderID)
	}
}

func (m *Manager) TestConnection(botID int64, token string, targetChatID int64) (string, bool, error) {
	b := m.getExisting(botID)
	if b == nil {
		return "", false, fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.TestConnection(token, targetChatID)
}

func (m *Manager) Broadcast(botID int64, html string) (int, error) {
	b := m.getExisting(botID)
	if b == nil {
		return 0, fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.Broadcast(html)
}

func (m *Manager) SyncProfile(botID int64) error {
	b := m.getExisting(botID)
	if b == nil {
		return fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.SyncProfile()
}

func (m *Manager) FetchProfile(botID int64) (*TelegramBotProfile, error) {
	b := m.getExisting(botID)
	if b == nil {
		return nil, fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.FetchProfile()
}

func (m *Manager) FetchAvatarBytes(botID int64) ([]byte, string, error) {
	b := m.getExisting(botID)
	if b == nil {
		return nil, "", fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.FetchAvatarBytes()
}

func (m *Manager) SendDatabaseBackup(botID int64, reason string) error {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	b := m.getExisting(botID)
	if b == nil {
		return fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.SendDatabaseBackup(reason)
}

func (m *Manager) SendBotJSONBackup(botID int64, reason string) error {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	b := m.getExisting(botID)
	if b == nil {
		return fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.SendBotJSONBackup(reason)
}

func (m *Manager) SetupOpsGroupTopics(botID, chatID int64, forceRecreate bool) (*OpsGroupResult, error) {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	b := m.getExisting(botID)
	if b == nil {
		return nil, fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.SetupOpsGroupTopics(chatID, forceRecreate)
}

func (m *Manager) TestOpsGroupTopics(botID int64) error {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	b := m.getExisting(botID)
	if b == nil {
		return fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.TestOpsGroupTopics()
}

func (m *Manager) NotifyTicketReply(botID int64, tk *db.Ticket, reply string) {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	if b := m.getExisting(botID); b != nil {
		b.NotifyTicketReply(tk, reply)
	}
}

func (m *Manager) ListDetectedGroups(botID int64, refresh bool) []DetectedOpsGroup {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	b := m.getExisting(botID)
	if b == nil {
		return nil
	}
	return b.ListDetectedGroups(refresh)
}

func (m *Manager) RemoveDetectedGroup(botID, chatID int64) {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	if b := m.getExisting(botID); b != nil {
		b.removeDetectedGroup(chatID)
	}
}

func (m *Manager) OpsGroupAddURL(botID int64) string {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	b := m.getExisting(botID)
	if b == nil {
		return ""
	}
	return b.opsGroupAddURL()
}

func (m *Manager) LogOpsTopic(botID int64, topicKey, html string) {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	if b := m.getExisting(botID); b != nil {
		b.LogOpsTopic(topicKey, html)
	}
}

func (m *Manager) SyncCommandsAsync(botID int64) {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	if b := m.getExisting(botID); b != nil {
		b.SyncCommandsAsync()
	}
}

func (m *Manager) PushMenuPreview(botID, chatID int64, scope string) error {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	b := m.getExisting(botID)
	if b == nil {
		return fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.PushMenuPreview(chatID, scope)
}

func (m *Manager) RemoveKeyboardForChat(botID, chatID int64) error {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	b := m.getExisting(botID)
	if b == nil {
		return fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.RemoveKeyboardForChat(chatID)
}

func (m *Manager) RemoveKeyboardForAll(botID int64) (int, error) {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	b := m.getExisting(botID)
	if b == nil {
		return 0, fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.RemoveKeyboardForAll()
}

func (m *Manager) SendGiftCardPhoto(botID, chatID int64, filename string, imgBytes []byte, caption, giftCode string) error {
	if botID <= 0 {
		botID = m.store.GetDefaultBotID()
	}
	b := m.getExisting(botID)
	if b == nil {
		return fmt.Errorf("bot #%d unavailable", botID)
	}
	return b.SendGiftCardPhoto(chatID, filename, imgBytes, caption, giftCode)
}
