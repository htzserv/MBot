package bot

import (
	"strconv"
	"strings"

	"github.com/htzserv/MBot/internal/db"
)

func userCategoryLabelFA(tier string) string {
	switch tier {
	case "admin":
		return "ادمین"
	case "seller":
		return "فروشنده"
	default:
		return "کاربر عادی"
	}
}

// resolveUserCategory determines which of the 3 user categories (normal | admin | seller)
// applies to a Telegram user. Explicit assignment on the user takes priority; otherwise
// bot admins resolve to "admin", agents / non-superadmin operators to "seller", and everyone else to "normal".
func (b *Bot) resolveUserCategory(u *db.User, st db.Settings) string {
	if u != nil {
		if explicit := db.NormalizeUserCategory(u.UserCategory); explicit != "" {
			return explicit
		}
		if u.ID > 0 {
			if parseAdmins(st.AdminIDs)[u.ID] {
				return "admin"
			}
			if b.store != nil {
				if op, ok := b.store.GetAdminBotOperatorByTG(b.botID, u.ID); ok && op.Enabled {
					if op.SuperAdmin {
						return "admin"
					}
					return "seller"
				}
				if a, ok := b.store.GetTGAdmin(b.botID, u.ID); ok && a.Enabled {
					return "admin"
				}
				if ag := b.store.GetAgentByTelegram(b.botID, u.ID); ag != nil {
					return "seller"
				}
			}
		}
	}
	return "normal"
}

func (b *Bot) activeUserCategoryConfig(u *db.User, st db.Settings) (string, db.UserCategoryConfig, bool) {
	tier := b.resolveUserCategory(u, st)
	if st.UserCategories == nil {
		return tier, db.UserCategoryConfig{}, false
	}
	cfg, ok := st.UserCategories[tier]
	if !ok || !cfg.Enabled {
		return tier, db.UserCategoryConfig{}, false
	}
	return tier, cfg, true
}

func (b *Bot) activeAgentForUser(u *db.User) *db.Agent {
	if b.store == nil || u == nil || u.ID <= 0 {
		return nil
	}
	return b.store.GetAgentByTelegram(b.botID, u.ID)
}

// isProductAllowedForUser checks per-agent catalog overrides, legacy GroupID restriction,
// and the active User Category (normal/admin/seller) rules.
func (b *Bot) isProductAllowedForUser(u *db.User, p *db.Product, st db.Settings) bool {
	if p == nil || !p.Enabled {
		return false
	}
	if p.GroupID > 0 && (u == nil || u.GroupID != p.GroupID) {
		return false
	}
	// 1. Per-reseller (Agent) custom catalog override takes highest priority
	if ag := b.activeAgentForUser(u); ag != nil && ag.Profile.UseCustomCatalog {
		if ag.Profile.ProductRules != nil {
			if rule, ok := ag.Profile.ProductRules[strconv.FormatInt(p.ID, 10)]; ok {
				return rule.Enabled
			}
		}
		if len(ag.Profile.AllowedCategoryIDs) > 0 && p.CategoryID > 0 {
			matched := false
			for _, cid := range ag.Profile.AllowedCategoryIDs {
				if cid == p.CategoryID {
					matched = true
					break
				}
			}
			if !matched {
				return false
			}
		}
		return ag.Profile.AllowAllProducts
	}
	// 2. User Category (کاربر عادی / ادمین / فروشنده) rules
	_, cfg, active := b.activeUserCategoryConfig(u, st)
	if !active {
		return true
	}
	if cfg.ProductRules != nil {
		if rule, ok := cfg.ProductRules[strconv.FormatInt(p.ID, 10)]; ok {
			return rule.Enabled
		}
	}
	if len(cfg.AllowedCategoryIDs) > 0 && p.CategoryID > 0 {
		matched := false
		for _, cid := range cfg.AllowedCategoryIDs {
			if cid == p.CategoryID {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	return cfg.AllowAllProducts
}

// isCustomPlanAllowedForUser checks whether custom volume/duration plans are available to this user.
func (b *Bot) isCustomPlanAllowedForUser(u *db.User, st db.Settings) bool {
	if !st.AllowCustomVolume && !st.AllowCustomDuration {
		return false
	}
	if b.isLiteFor(u, st) && !liteActionAllowed("custom_plan", st) {
		return false
	}
	if ag := b.activeAgentForUser(u); ag != nil && ag.Profile.AllowCustomPlan != nil {
		return *ag.Profile.AllowCustomPlan
	}
	_, cfg, active := b.activeUserCategoryConfig(u, st)
	if active && cfg.AllowCustomPlan != nil {
		return *cfg.AllowCustomPlan
	}
	return true
}

// userProductPrice resolves the user's price (before manual coupon) for product p,
// checking per-reseller custom prices first, then user category prices, then discounts.
func (b *Bot) userProductPrice(u *db.User, p *db.Product, st db.Settings) (priceIRR int64, priceUSD string, tierLabel string) {
	if p == nil {
		return 0, "0", ""
	}
	priceUSD = p.PriceUSD
	if ag := b.activeAgentForUser(u); ag != nil && ag.Profile.UseCustomCatalog && ag.Profile.ProductRules != nil {
		if rule, ok := ag.Profile.ProductRules[strconv.FormatInt(p.ID, 10)]; ok {
			if strings.TrimSpace(rule.PriceUSD) != "" {
				priceUSD = strings.TrimSpace(rule.PriceUSD)
			}
			if rule.PriceIRR != nil && *rule.PriceIRR >= 0 {
				return *rule.PriceIRR, priceUSD, "نماینده " + ag.Name
			}
		}
	}
	tier, cfg, active := b.activeUserCategoryConfig(u, st)
	if active {
		if cfg.ProductRules != nil {
			if rule, ok := cfg.ProductRules[strconv.FormatInt(p.ID, 10)]; ok {
				if strings.TrimSpace(rule.PriceUSD) != "" {
					priceUSD = strings.TrimSpace(rule.PriceUSD)
				}
				if rule.PriceIRR != nil && *rule.PriceIRR >= 0 {
					return *rule.PriceIRR, priceUSD, userCategoryLabelFA(tier)
				}
			}
		}
	}
	return b.applyDiscountsWithTier(u, p.PriceIRR, st), priceUSD, userCategoryLabelFA(tier)
}

func (b *Bot) applyDiscountsWithTier(u *db.User, priceIRR int64, st db.Settings) int64 {
	if u == nil || priceIRR <= 0 {
		return priceIRR
	}
	pct := 0
	if b.store != nil {
		if u.GroupID > 0 {
			if g, err := b.store.GetUserGroup(u.GroupID); err == nil && g.BotID == b.botID && g.DiscountPercent > pct {
				pct = g.DiscountPercent
			}
		}
		if ag := b.store.GetAgentByTelegram(b.botID, u.ID); ag != nil && ag.HasDiscount() && ag.DiscountPercent > pct {
			pct = ag.DiscountPercent
		}
	}
	if _, cfg, active := b.activeUserCategoryConfig(u, st); active && cfg.DiscountPercent > pct {
		pct = cfg.DiscountPercent
	}
	if pct <= 0 {
		return priceIRR
	}
	if pct > 100 {
		pct = 100
	}
	disc := (priceIRR * int64(pct)) / 100
	if priceIRR-disc < 0 {
		return 0
	}
	return priceIRR - disc
}

// userCustomRates resolves per-GB and per-Day rates for custom plans / add volume / add days.
func (b *Bot) userCustomRates(u *db.User, st db.Settings) (perGB int64, perDay int64, customGB bool, customDay bool) {
	perGB = st.PricePerGBIRR
	perDay = st.PricePerDayIRR
	if _, cfg, active := b.activeUserCategoryConfig(u, st); active {
		if cfg.PricePerGBIRR != nil && *cfg.PricePerGBIRR >= 0 {
			perGB = *cfg.PricePerGBIRR
			customGB = true
		}
		if cfg.PricePerDayIRR != nil && *cfg.PricePerDayIRR >= 0 {
			perDay = *cfg.PricePerDayIRR
			customDay = true
		}
	}
	if ag := b.activeAgentForUser(u); ag != nil {
		if ag.Profile.PricePerGBIRR != nil && *ag.Profile.PricePerGBIRR >= 0 {
			perGB = *ag.Profile.PricePerGBIRR
			customGB = true
		}
		if ag.Profile.PricePerDayIRR != nil && *ag.Profile.PricePerDayIRR >= 0 {
			perDay = *ag.Profile.PricePerDayIRR
			customDay = true
		}
	}
	return perGB, perDay, customGB, customDay
}

// effectiveDeliverySettings overlays per-reseller (Agent) post-delivery bot options onto st.
func (b *Bot) effectiveDeliverySettings(u *db.User, st db.Settings) db.Settings {
	ag := b.activeAgentForUser(u)
	if ag == nil {
		return st
	}
	p := ag.Profile
	if strings.TrimSpace(p.ConfigDeliveryMode) != "" {
		st.ConfigDeliveryMode = strings.TrimSpace(p.ConfigDeliveryMode)
	}
	if p.ClientCanRenew != nil {
		st.ClientCanRenew = p.ClientCanRenew
	}
	if p.ClientCanAddVolume != nil {
		st.ClientCanAddVolume = p.ClientCanAddVolume
	}
	if p.ClientCanAddTime != nil {
		st.ClientCanAddTime = p.ClientCanAddTime
	}
	if p.ClientCanRevokeSub != nil {
		st.ClientCanRevokeSub = p.ClientCanRevokeSub
	}
	if p.ClientCanResetTraffic != nil {
		st.ClientCanResetTraffic = p.ClientCanResetTraffic
	}
	if p.ClientCanViewConfigs != nil {
		st.ClientCanViewConfigs = p.ClientCanViewConfigs
	}
	if p.ClientCanDeleteService != nil {
		st.ClientCanDeleteService = p.ClientCanDeleteService
	}
	if p.QuickAppEnabled != nil {
		st.QuickAppEnabled = p.QuickAppEnabled
	}
	return st
}

func (b *Bot) effectiveShowQR(u *db.User, srvShowQR bool) bool {
	if ag := b.activeAgentForUser(u); ag != nil && ag.Profile.ShowQR != nil {
		return *ag.Profile.ShowQR
	}
	return srvShowQR
}

func (b *Bot) needsCustomNameForUser(u *db.User, st db.Settings) bool {
	if ag := b.activeAgentForUser(u); ag != nil {
		if m := strings.TrimSpace(ag.Profile.ClientCreateMode); m != "" {
			return m == "ask" || m == "ask_or_auto"
		}
		if pat := strings.TrimSpace(ag.Profile.UsernamePattern); pat != "" {
			return pat == "custom_user" || pat == "custom_user_rand"
		}
	}
	return b.needsCustomName(st)
}

func (b *Bot) userCustomPlanTotal(u *db.User, gb, days int, st db.Settings) int64 {
	perGB, perDay, customGB, customDay := b.userCustomRates(u, st)
	gbPart := int64(gb) * perGB
	if !customGB {
		gbPart = b.applyDiscountsWithTier(u, gbPart, st)
	}
	dayPart := int64(days) * perDay
	if !customDay {
		dayPart = b.applyDiscountsWithTier(u, dayPart, st)
	}
	total := gbPart + dayPart
	if total < 0 {
		return 0
	}
	return total
}
