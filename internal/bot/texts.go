package bot

import (
	"strings"

	"github.com/htzserv/MBot/internal/db"
)

func (b *Bot) bt(st db.Settings, u *db.User, key string, extraVars ...string) string {
	tpl := db.ResolveBotText(st, key)
	var out string
	if u != nil {
		out = b.expandVars(tpl, u, st)
	} else {
		brand := st.BrandName
		if brand == "" {
			brand = "MBot Store"
		}
		out = strings.NewReplacer(
			"{brand}", esc(brand),
			"{support}", esc(st.SupportUser),
		).Replace(tpl)
	}
	if len(extraVars) >= 2 {
		out = strings.NewReplacer(extraVars...).Replace(out)
	}
	return out
}

func (b *Bot) btRaw(st db.Settings, key string) string {
	return strings.TrimSpace(db.ResolveBotText(st, key))
}

func (b *Bot) applyMsgFrame(out string, u *db.User, st db.Settings) string {
	if bul := strings.TrimSpace(st.MsgBullet); bul != "" && bul != "▪" {
		out = strings.ReplaceAll(out, "▪ ", bul+" ")
	}
	switch st.MsgFrameStyle {
	case "double":
		out = strings.ReplaceAll(out, "────────────────────", "════════════════════")
	case "dotted":
		out = strings.ReplaceAll(out, "────────────────────", "· · · · · · · · · · · ·")
	case "blockquote":
		out = "<blockquote>" + out + "</blockquote>"
	case "expandable":
		out = "<blockquote expandable>" + out + "</blockquote>"
	case "boxed":
		out = "╭────────────────────╮\n" + out + "\n╰────────────────────╯"
	}
	if ft := strings.TrimSpace(st.MessageFooter); ft != "" {
		if u != nil {
			out += "\n\n" + b.expandVars(ft, u, st)
		} else {
			out += "\n\n" + strings.ReplaceAll(ft, "{brand}", esc(st.BrandName))
		}
	}
	return out
}
