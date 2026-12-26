package bot

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
	"github.com/htzserv/MBot/internal/netutil"
)

type TelegramBotProfile struct {
	BotID            int64               `json:"bot_id"`
	TelegramID       int64               `json:"telegram_id"`
	Username         string              `json:"username"`
	DisplayName      string              `json:"display_name"`
	Description      string              `json:"description"`
	ShortDescription string              `json:"short_description"`
	Commands         []db.BotCommandItem `json:"commands"`
	HasAvatar        bool                `json:"has_avatar"`
}

var cleanCmdRe = regexp.MustCompile(`[^a-z0-9_]+`)

func (b *Bot) resolveBotCommands(st db.Settings) []map[string]string {
	if st.LiteMode {
		liteCmds := []map[string]string{
			{"command": "start", "description": "شروع و منوی اصلی"},
		}
		addLite := func(feat, cmd, desc string) {
			if liteActionAllowed(feat, st) {
				liteCmds = append(liteCmds, map[string]string{"command": cmd, "description": desc})
			}
		}
		addLite("shop", "shop", "خرید سرویس")
		addLite("lookup", "lookup", "استعلام وضعیت سرویس")
		addLite("orders", "orders", "سرویس‌های من")
		addLite("wallet", "wallet", "کیف پول")
		addLite("profile", "profile", "اطلاعات کاربری")
		addLite("support", "support", "پشتیبانی")
		addLite("help", "help", "راهنما و آموزش")
		addLite("status", "status", "وضعیت سرورها")
		addLite("rules", "rules", "قوانین")
		addLite("lang", "lang", "تغییر زبان")
		return liteCmds
	}
	src := st.BotCommands
	if len(src) == 0 {
		src = db.DefaultBotCommands()
	}
	out := make([]map[string]string, 0, len(src))
	seen := map[string]bool{}
	for _, it := range src {
		cmd := strings.ToLower(strings.TrimPrefix(strings.TrimSpace(it.Command), "/"))
		cmd = cleanCmdRe.ReplaceAllString(cmd, "")
		if len(cmd) > 32 {
			cmd = cmd[:32]
		}
		desc := strings.TrimSpace(it.Description)
		if cmd == "" || desc == "" || seen[cmd] {
			continue
		}
		if len([]rune(desc)) > 256 {
			desc = string([]rune(desc)[:256])
		}
		seen[cmd] = true
		out = append(out, map[string]string{"command": cmd, "description": desc})
		if len(out) >= 100 {
			break
		}
	}
	if len(out) == 0 {
		for _, it := range db.DefaultBotCommands() {
			out = append(out, map[string]string{"command": it.Command, "description": it.Description})
		}
	}
	return out
}

// FetchProfile pulls live name, username, description, short bio, commands & avatar presence directly from Telegram.
func (b *Bot) FetchProfile() (*TelegramBotProfile, error) {
	st := b.settings()
	tok := strings.TrimSpace(st.BotToken)
	if tok == "" {
		return nil, fmt.Errorf("توکن ربات تنظیم نشده است")
	}

	meRes, _, err := b.tgAPI(tok, "getMe", nil, 10*time.Second)
	if err != nil {
		return nil, fmt.Errorf("getMe: %w", err)
	}
	prof := &TelegramBotProfile{
		BotID:    b.botID,
		Commands: []db.BotCommandItem{},
	}
	if rm, ok := meRes["result"].(map[string]any); ok {
		if idf, ok := rm["id"].(float64); ok {
			prof.TelegramID = int64(idf)
		}
		prof.Username, _ = rm["username"].(string)
		prof.DisplayName, _ = rm["first_name"].(string)
	}
	if prof.Username != "" {
		b.store.UpdateBotUsername(b.botID, prof.Username)
	}

	if res, _, err := b.tgAPI(tok, "getMyName", map[string]any{}, 10*time.Second); err == nil {
		if rm, ok := res["result"].(map[string]any); ok {
			if nm, _ := rm["name"].(string); nm != "" {
				prof.DisplayName = nm
			}
		}
	}
	if res, _, err := b.tgAPI(tok, "getMyDescription", map[string]any{}, 10*time.Second); err == nil {
		if rm, ok := res["result"].(map[string]any); ok {
			prof.Description, _ = rm["description"].(string)
		}
	}
	if res, _, err := b.tgAPI(tok, "getMyShortDescription", map[string]any{}, 10*time.Second); err == nil {
		if rm, ok := res["result"].(map[string]any); ok {
			prof.ShortDescription, _ = rm["short_description"].(string)
		}
	}
	if res, _, err := b.tgAPI(tok, "getMyCommands", map[string]any{}, 10*time.Second); err == nil {
		if arr, ok := res["result"].([]any); ok {
			for _, item := range arr {
				if m, ok := item.(map[string]any); ok {
					c, _ := m["command"].(string)
					d, _ := m["description"].(string)
					if c != "" {
						prof.Commands = append(prof.Commands, db.BotCommandItem{Command: c, Description: d})
					}
				}
			}
		}
	}
	if prof.TelegramID > 0 {
		if res, _, err := b.tgAPI(tok, "getUserProfilePhotos", map[string]any{"user_id": prof.TelegramID, "limit": 1}, 8*time.Second); err == nil {
			if rm, ok := res["result"].(map[string]any); ok {
				if tot, ok := rm["total_count"].(float64); ok && tot > 0 {
					prof.HasAvatar = true
				}
			}
		}
	}
	return prof, nil
}

// FetchAvatarBytes downloads the bot's current Telegram profile photo (if set via @BotFather).
func (b *Bot) FetchAvatarBytes() ([]byte, string, error) {
	st := b.settings()
	tok := strings.TrimSpace(st.BotToken)
	if tok == "" {
		return nil, "", fmt.Errorf("bot token empty")
	}
	meRes, _, err := b.tgAPI(tok, "getMe", nil, 10*time.Second)
	if err != nil {
		return nil, "", err
	}
	var tgID int64
	if rm, ok := meRes["result"].(map[string]any); ok {
		if idf, ok := rm["id"].(float64); ok {
			tgID = int64(idf)
		}
	}
	if tgID <= 0 {
		return nil, "", fmt.Errorf("bot id unavailable")
	}
	phRes, _, err := b.tgAPI(tok, "getUserProfilePhotos", map[string]any{"user_id": tgID, "limit": 1}, 10*time.Second)
	if err != nil {
		return nil, "", err
	}
	var fileID string
	if rm, ok := phRes["result"].(map[string]any); ok {
		if photos, ok := rm["photos"].([]any); ok && len(photos) > 0 {
			if sizes, ok := photos[0].([]any); ok && len(sizes) > 0 {
				// Pick highest resolution photo size
				if last, ok := sizes[len(sizes)-1].(map[string]any); ok {
					fileID, _ = last["file_id"].(string)
				}
			}
		}
	}
	if fileID == "" {
		return nil, "", fmt.Errorf("no avatar set")
	}
	fRes, _, err := b.tgAPI(tok, "getFile", map[string]any{"file_id": fileID}, 10*time.Second)
	if err != nil {
		return nil, "", err
	}
	var filePath string
	if rm, ok := fRes["result"].(map[string]any); ok {
		filePath, _ = rm["file_path"].(string)
	}
	if filePath == "" {
		return nil, "", fmt.Errorf("file_path missing")
	}
	fileURL := fmt.Sprintf("https://api.telegram.org/file/bot%s/%s", tok, filePath)
	download := func(proxy string) ([]byte, error) {
		hc := netutil.MakeHTTPClient(15*time.Second, proxy, false)
		resp, err := hc.Get(fileURL)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		if resp.StatusCode != 200 {
			return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	}
	var data []byte
	if px := b.activeProxy(st); px != "" {
		data, err = download(px)
	}
	if len(data) == 0 {
		data, err = download("")
	}
	if err != nil || len(data) == 0 {
		msg := "empty response"
		if err != nil {
			msg = netutil.RedactSecrets(err.Error(), tok)
		}
		return nil, "", fmt.Errorf("avatar download failed: %s", msg)
	}
	return data, http.DetectContentType(data), nil
}

// SyncProfile updates the bot's Telegram Display Name, Pre-Start Description, Short Bio & Slash Commands.
func (b *Bot) SyncProfile() error {
	st := b.settings()
	tok := strings.TrimSpace(st.BotToken)
	if tok == "" {
		return fmt.Errorf("توکن ربات خالی است")
	}
	var errs []string
	if nm := strings.TrimSpace(st.BotDisplayName); nm != "" {
		if len([]rune(nm)) > 64 {
			nm = string([]rune(nm)[:64])
		}
		if _, _, err := b.tgAPI(tok, "setMyName", map[string]any{"name": nm}, 12*time.Second); err != nil {
			errs = append(errs, "setMyName: "+err.Error())
		}
	}
	if desc := strings.TrimSpace(st.BotDescription); desc != "" {
		if len([]rune(desc)) > 512 {
			desc = string([]rune(desc)[:512])
		}
		if _, _, err := b.tgAPI(tok, "setMyDescription", map[string]any{"description": desc}, 12*time.Second); err != nil {
			errs = append(errs, "setMyDescription: "+err.Error())
		}
	}
	if about := strings.TrimSpace(st.BotShortAbout); about != "" {
		if len([]rune(about)) > 120 {
			about = string([]rune(about)[:120])
		}
		if _, _, err := b.tgAPI(tok, "setMyShortDescription", map[string]any{"short_description": about}, 12*time.Second); err != nil {
			errs = append(errs, "setMyShortDescription: "+err.Error())
		}
	}
	if _, _, err := b.tgAPI(tok, "setMyCommands", map[string]any{"commands": b.resolveBotCommands(st)}, 12*time.Second); err != nil {
		errs = append(errs, "setMyCommands: "+err.Error())
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, " | "))
	}
	return nil
}
