package api

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/htzserv/MBot/internal/db"
)

func validUserCategoryTier(raw string) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "normal", "admin", "seller":
		return strings.ToLower(strings.TrimSpace(raw)), true
	default:
		return "", false
	}
}

func tierLabelFA(tier string) string {
	switch tier {
	case "admin":
		return "ادمین"
	case "seller":
		return "فروشنده"
	default:
		return "کاربر عادی"
	}
}

func normalizedUserCategoriesMap(st db.Settings) map[string]db.UserCategoryConfig {
	out := map[string]db.UserCategoryConfig{}
	for _, tier := range []string{"normal", "admin", "seller"} {
		if st.UserCategories != nil {
			if cfg, ok := st.UserCategories[tier]; ok {
				if cfg.ProductRules == nil {
					cfg.ProductRules = map[string]db.UserCategoryProductRule{}
				}
				out[tier] = cfg
				continue
			}
		}
		out[tier] = db.UserCategoryConfig{
			Enabled:          false,
			AllowAllProducts: true,
			ProductRules:     map[string]db.UserCategoryProductRule{},
		}
	}
	return out
}

func (s *Server) handleGetUserCategories(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	st := s.store.GetBotSettings(botID)
	cats := normalizedUserCategoriesMap(st)
	prods, _ := s.store.ListProducts(botID, 0, false)
	prodCats, _ := s.store.ListCategories(botID, false)
	users, _, _ := s.store.ListUsers(botID, "", 500, 0)

	// Build sets for auto-detection preview
	adminSet := parseAdminIDCSV(st.AdminIDs)
	if tgAdms, err := s.store.ListTGAdmins(botID); err == nil {
		for _, a := range tgAdms {
			if a.Enabled && a.TelegramID > 0 {
				adminSet[a.TelegramID] = true
			}
		}
	}
	sellerSet := map[int64]bool{}
	if ops, err := s.store.ListAdminBotOperators(botID); err == nil {
		for _, op := range ops {
			if !op.Enabled || op.TelegramID <= 0 {
				continue
			}
			if op.SuperAdmin {
				adminSet[op.TelegramID] = true
			} else {
				sellerSet[op.TelegramID] = true
			}
		}
	}
	if ags, err := s.store.ListAgents(botID); err == nil {
		for _, ag := range ags {
			if ag.Enabled && ag.TelegramID > 0 {
				sellerSet[ag.TelegramID] = true
			}
		}
	}

	type userWithCat struct {
		ID                int64  `json:"id"`
		Username          string `json:"username"`
		FullName          string `json:"full_name"`
		BalanceIRR        int64  `json:"balance_irr"`
		UserCategory      string `json:"user_category"`
		EffectiveCategory string `json:"effective_category"`
		CategorySource    string `json:"category_source"` // explicit | auto_admin | auto_seller | auto_normal
	}

	counts := map[string]int{"normal": 0, "admin": 0, "seller": 0}
	uList := make([]userWithCat, 0, len(users))
	for _, u := range users {
		eff := db.NormalizeUserCategory(u.UserCategory)
		src := "explicit"
		if eff == "" {
			if adminSet[u.ID] {
				eff = "admin"
				src = "auto_admin"
			} else if sellerSet[u.ID] {
				eff = "seller"
				src = "auto_seller"
			} else {
				eff = "normal"
				src = "auto_normal"
			}
		}
		counts[eff]++
		uList = append(uList, userWithCat{
			ID:                u.ID,
			Username:          u.Username,
			FullName:          u.FullName,
			BalanceIRR:        u.BalanceIRR,
			UserCategory:      db.NormalizeUserCategory(u.UserCategory),
			EffectiveCategory: eff,
			CategorySource:    src,
		})
	}

	writeJSON(w, 200, map[string]any{
		"ok":                 true,
		"categories":         cats,
		"products":           prods,
		"product_categories": prodCats,
		"users":              uList,
		"tier_counts":        counts,
		"default_rates": map[string]any{
			"price_per_gb_irr":      st.PricePerGBIRR,
			"price_per_day_irr":     st.PricePerDayIRR,
			"allow_custom_volume":   st.AllowCustomVolume,
			"allow_custom_duration": st.AllowCustomDuration,
		},
	})
}

func (s *Server) handleSaveUserCategory(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	tier, ok := validUserCategoryTier(r.PathValue("tier"))
	if !ok {
		fail(w, 400, "دسته کاربری نامعتبر است (normal / admin / seller)")
		return
	}
	var cfg db.UserCategoryConfig
	if !readJSON(w, r, &cfg) {
		return
	}
	if cfg.DiscountPercent < 0 {
		cfg.DiscountPercent = 0
	}
	if cfg.DiscountPercent > 100 {
		cfg.DiscountPercent = 100
	}
	if cfg.PricePerGBIRR != nil && *cfg.PricePerGBIRR < 0 {
		fail(w, 400, "قیمت هر گیگ نمی‌تواند منفی باشد")
		return
	}
	if cfg.PricePerDayIRR != nil && *cfg.PricePerDayIRR < 0 {
		fail(w, 400, "قیمت هر روز نمی‌تواند منفی باشد")
		return
	}

	prods, _ := s.store.ListProducts(botID, 0, false)
	validProds := map[int64]bool{}
	for _, p := range prods {
		validProds[p.ID] = true
	}
	cleanRules := map[string]db.UserCategoryProductRule{}
	for k, rule := range cfg.ProductRules {
		pid, err := strconv.ParseInt(strings.TrimSpace(k), 10, 64)
		if err != nil || pid <= 0 || !validProds[pid] {
			continue
		}
		if rule.PriceIRR != nil && *rule.PriceIRR < 0 {
			fail(w, 400, "قیمت محصول نمی‌تواند منفی باشد")
			return
		}
		rule.PriceUSD = strings.TrimSpace(rule.PriceUSD)
		cleanRules[strconv.FormatInt(pid, 10)] = rule
	}
	cfg.ProductRules = cleanRules
	cfg.Note = strings.TrimSpace(cfg.Note)

	st := s.store.GetBotSettings(botID)
	if st.UserCategories == nil {
		st.UserCategories = map[string]db.UserCategoryConfig{}
	}
	st.UserCategories[tier] = cfg
	if err := s.store.SaveBotSettings(botID, st); err != nil {
		fail(w, 500, err.Error())
		return
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "user_category.save",
		fmt.Sprintf("Saved user category %s (enabled=%v, rules=%d, disc=%d%%)", tier, cfg.Enabled, len(cfg.ProductRules), cfg.DiscountPercent),
		r.RemoteAddr)
	writeJSON(w, 200, map[string]any{
		"ok":      true,
		"tier":    tier,
		"config":  cfg,
		"message": fmt.Sprintf("تنظیمات فروش و قیمت‌گذاری دسته «%s» ذخیره شد.", tierLabelFA(tier)),
	})
}

func (s *Server) handleSetUserCategory(w http.ResponseWriter, r *http.Request) {
	botID := s.resolveBotID(r)
	uid, ok := pathID(w, r)
	if !ok {
		return
	}
	var req struct {
		UserCategory string `json:"user_category"`
	}
	if !readJSON(w, r, &req) {
		return
	}
	norm := db.NormalizeUserCategory(req.UserCategory)
	if strings.TrimSpace(req.UserCategory) != "" && norm == "" {
		fail(w, 400, "دسته کاربری نامعتبر است")
		return
	}
	if err := s.store.SetUserCategory(botID, uid, norm); err != nil {
		fail(w, 400, err.Error())
		return
	}
	lbl := "خودکار"
	if norm != "" {
		lbl = tierLabelFA(norm)
	}
	s.store.AddAuditLog(botID, r.Header.Get("X-MB-User"), "user.category",
		fmt.Sprintf("User %d category -> %s", uid, lbl), r.RemoteAddr)
	writeJSON(w, 200, map[string]any{
		"ok":            true,
		"user_category": norm,
		"message":       fmt.Sprintf("دسته کاربر #%d به «%s» تغییر یافت.", uid, lbl),
	})
}
