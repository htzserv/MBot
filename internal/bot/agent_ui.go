package bot

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/htzserv/MBot/internal/db"
)

func agentModeLabel(a *db.Agent) string {
	switch a.Mode {
	case "discount":
		return fmt.Sprintf("تخفیف خرید %d%%", a.DiscountPercent)
	case "commission":
		return fmt.Sprintf("پورسانت %d%% از فروش زیرمجموعه‌ها", a.CommissionPercent)
	}
	return fmt.Sprintf("تخفیف خرید %d%% + پورسانت %d%%", a.DiscountPercent, a.CommissionPercent)
}

// showAgentEntry: agents see their panel; others are asked for an agent code.
func (b *Bot) showAgentEntry(token string, u *db.User, msgID int64, st db.Settings) {
	if ag := b.store.GetAgentByTelegram(b.botID, u.ID); ag != nil {
		b.showAgentPanel(token, u, msgID, ag, st)
		return
	}
	b.setState(u.ID, &tgState{Step: "agent_code", MenuMsgID: msgID})
	b.render(token, u.ID, msgID, "<b>🤝 ورود نمایندگان</b>\n────────────────────\nکد نمایندگی که از مدیریت دریافت کرده‌اید را ارسال کنید:",
		[][]map[string]string{{btn("× انصراف", "mb:home")}})
}

func (b *Bot) handleAgentCode(token string, u *db.User, userMsgID int64, active *tgState, text string, st db.Settings) {
	b.deleteMsg(token, u.ID, userMsgID)
	if !b.allowBotAction(u.ID, "agent_code", 5, 10*time.Minute) {
		b.setState(u.ID, nil)
		b.render(token, u.ID, active.MenuMsgID, "✕ تعداد تلاش‌های نامعتبر بیش از حد مجاز است. لطفاً چند دقیقه دیگر دوباره تلاش کنید.", [][]map[string]string{{btn("‹ منوی اصلی", "mb:home")}})
		return
	}
	ag, err := b.store.BindAgent(b.botID, strings.TrimSpace(text), u.ID)
	if err != nil {
		b.render(token, u.ID, active.MenuMsgID, "✕ "+esc(err.Error())+"\n\nکد دیگری ارسال کنید یا انصراف دهید:", [][]map[string]string{{btn("× انصراف", "mb:home")}})
		return
	}
	b.setState(u.ID, nil)
	b.LogOpsTopic("referrals", fmt.Sprintf("🤝 <b>نماینده فعال شد</b>\n▪ نام: <b>%s</b> | کد: <code>%s</code>\n▪ کاربر: <b>%s</b> (<code>%d</code>)", esc(ag.Name), esc(ag.Code), esc(u.FullName), u.ID))
	b.showAgentPanel(token, u, active.MenuMsgID, ag, st)
}

func (b *Bot) showAgentPanel(token string, u *db.User, msgID int64, ag *db.Agent, st db.Settings) {
	colOn := db.BoolVal(st.ColoredButtons, true)
	var sb strings.Builder
	sb.WriteString(fmt.Sprintf("<b>🤝 پنل نماینده — %s</b>\n────────────────────\n", esc(ag.Name)))
	sb.WriteString(fmt.Sprintf("▪ امتیاز شما: <b>%s</b>\n", esc(agentModeLabel(ag))))
	if ag.CanReport || ag.CanInvite {
		list, _ := b.store.ListAgents(b.botID)
		for _, a := range list {
			if a.ID == ag.ID {
				sb.WriteString(fmt.Sprintf("▪ زیرمجموعه‌ها: <b>%d</b>\n▪ مجموع فروش زیرمجموعه‌ها: <b>%d تومان</b>\n▪ پورسانت دریافتی: <b>%d تومان</b>\n▪ رتبه شما: <b>%d از %d</b>\n", a.Referrals, a.SalesIRR, a.Earnings, a.Rank, len(list)))
				break
			}
		}
	}
	sb.WriteString(fmt.Sprintf("▪ موجودی کیف پول: <b>%d تومان</b>", u.BalanceIRR))
	kb := [][]map[string]string{{btnS("🛒 خرید با قیمت نماینده", "mb:shop", "primary", colOn)}}
	if ag.CanInvite {
		kb = append(kb, []map[string]string{btn("🔗 لینک دعوت اختصاصی من", "mb:ref")})
	}
	if ag.CanReport {
		kb = append(kb, []map[string]string{btn("🏆 رتبه‌بندی نماینده‌ها", "mb:agent:top")})
	}
	kb = append(kb, []map[string]string{btn(b.btRaw(st, "back_to_menu_btn"), "mb:home")})
	b.render(token, u.ID, msgID, sb.String(), kb)
}

func (b *Bot) showAgentTop(token string, u *db.User, msgID int64, ag *db.Agent, st db.Settings) {
	list, _ := b.store.ListAgents(b.botID)
	// Sort a copy by Rank ascending (preserving ties instead of overwriting slots).
	byRank := make([]db.Agent, len(list))
	copy(byRank, list)
	sort.Slice(byRank, func(i, j int) bool {
		ri, rj := byRank[i].Rank, byRank[j].Rank
		if ri <= 0 {
			ri = 1 << 30
		}
		if rj <= 0 {
			rj = 1 << 30
		}
		if ri != rj {
			return ri < rj
		}
		if byRank[i].SalesIRR != byRank[j].SalesIRR {
			return byRank[i].SalesIRR > byRank[j].SalesIRR
		}
		return byRank[i].ID < byRank[j].ID
	})
	var sb strings.Builder
	sb.WriteString("<b>🏆 رتبه‌بندی نماینده‌ها</b>\n────────────────────\n")
	for i, a := range byRank {
		if i >= 10 {
			break
		}
		if a.ID == 0 {
			continue
		}
		mark := ""
		if a.ID == ag.ID {
			mark = " ⬅️"
		}
		rankNum := a.Rank
		if rankNum <= 0 {
			rankNum = i + 1
		}
		sb.WriteString(fmt.Sprintf("%d. %s — <b>%d تومان</b> (%d مشتری)%s\n", rankNum, esc(a.Name), a.SalesIRR, a.Referrals, mark))
	}
	b.render(token, u.ID, msgID, sb.String(), [][]map[string]string{{btn("‹ پنل نماینده", "mb:agent")}})
}
