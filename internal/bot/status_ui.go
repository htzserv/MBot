package bot

import (
	"fmt"
	"strings"

	"github.com/htzserv/MBot/internal/db"
)

// showServerStatus shows live server health (from the 5-minute health check) to customers.
func (b *Bot) showServerStatus(token string, u *db.User, msgID int64, st db.Settings) {
	srvs, _ := b.store.ListServers(b.botID, false)
	var sb strings.Builder
	sb.WriteString("<b>📡 وضعیت زنده سرورها</b>\n────────────────────\n")
	shown := 0
	for _, s := range srvs {
		if !s.Enabled {
			continue
		}
		shown++
		if s.Status == "offline" {
			sb.WriteString(fmt.Sprintf("🔴 %s — <b>اختلال</b>\n", esc(s.Name)))
		} else {
			sb.WriteString(fmt.Sprintf("🟢 %s — <b>آنلاین</b>\n", esc(s.Name)))
		}
	}
	if shown == 0 {
		sb.WriteString("سروری ثبت نشده است.")
	}
	sb.WriteString("\n<i>بروزرسانی خودکار هر ۵ دقیقه</i>")
	var kb [][]map[string]string
	if url := strings.TrimSpace(st.StatusPageURL); url != "" {
		kb = append(kb, []map[string]string{ubtn("▸ صفحه کامل وضعیت", url)})
	}
	kb = append(kb, []map[string]string{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")})
	b.render(token, u.ID, msgID, sb.String(), kb)
}
