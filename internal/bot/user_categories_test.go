package bot

import (
	"testing"

	"github.com/htzserv/MBot/internal/db"
)

func i64p(v int64) *int64 { return &v }

func TestUserCategoriesVisibilityAndPricing(t *testing.T) {
	b := &Bot{botID: 1}
	p1 := &db.Product{ID: 10, BotID: 1, Name: "VPN 30GB", PriceIRR: 150000, PriceUSD: "2", Enabled: true}
	p2 := &db.Product{ID: 20, BotID: 1, Name: "VPN 100GB", PriceIRR: 400000, PriceUSD: "5", Enabled: true}

	st := db.Settings{
		AdminIDs:            "9001",
		AllowCustomVolume:   true,
		AllowCustomDuration: true,
		PricePerGBIRR:       5000,
		PricePerDayIRR:      2000,
		UserCategories: map[string]db.UserCategoryConfig{
			"normal": {
				Enabled:          true,
				AllowAllProducts: true,
				ProductRules: map[string]db.UserCategoryProductRule{
					"20": {Enabled: false},
				},
			},
			"seller": {
				Enabled:          true,
				AllowAllProducts: false,
				DiscountPercent:  15,
				PricePerGBIRR:    i64p(3000),
				ProductRules: map[string]db.UserCategoryProductRule{
					"10": {Enabled: true, PriceIRR: i64p(95000), PriceUSD: "1.2"},
					"20": {Enabled: true},
				},
			},
			"admin": {
				Enabled:          true,
				AllowAllProducts: true,
				AllowCustomPlan:  db.BoolPtr(true),
				ProductRules: map[string]db.UserCategoryProductRule{
					"10": {Enabled: true, PriceIRR: i64p(0)},
				},
			},
		},
	}

	normalUser := &db.User{ID: 1001, BotID: 1}
	sellerUser := &db.User{ID: 2002, BotID: 1, UserCategory: "seller"}
	adminUser := &db.User{ID: 9001, BotID: 1}

	if got := b.resolveUserCategory(normalUser, st); got != "normal" {
		t.Fatalf("normal user tier = %q, want normal", got)
	}
	if got := b.resolveUserCategory(sellerUser, st); got != "seller" {
		t.Fatalf("seller user tier = %q, want seller", got)
	}
	if got := b.resolveUserCategory(adminUser, st); got != "admin" {
		t.Fatalf("admin user tier = %q, want admin", got)
	}

	// Visibility
	if !b.isProductAllowedForUser(normalUser, p1, st) {
		t.Fatal("expected p1 allowed for normal user")
	}
	if b.isProductAllowedForUser(normalUser, p2, st) {
		t.Fatal("expected p2 blocked for normal user")
	}
	if !b.isProductAllowedForUser(sellerUser, p1, st) || !b.isProductAllowedForUser(sellerUser, p2, st) {
		t.Fatal("expected p1 & p2 allowed for seller")
	}
	p3 := &db.Product{ID: 30, BotID: 1, Name: "Unlisted", PriceIRR: 100000, Enabled: true}
	if b.isProductAllowedForUser(sellerUser, p3, st) {
		t.Fatal("expected p3 blocked for seller when AllowAllProducts=false")
	}

	// Custom price vs fallback discount
	price, usd, _ := b.userProductPrice(sellerUser, p1, st)
	if price != 95000 || usd != "1.2" {
		t.Fatalf("seller p1 price=(%d,%s), want (95000,1.2)", price, usd)
	}
	price2, _, _ := b.userProductPrice(sellerUser, p2, st)
	if price2 != 340000 { // 400000 - 15%
		t.Fatalf("seller p2 price=%d, want 340000", price2)
	}
	adminPrice, _, _ := b.userProductPrice(adminUser, p1, st)
	if adminPrice != 0 {
		t.Fatalf("admin p1 price=%d, want 0", adminPrice)
	}

	// Custom plan rates for seller: 3000/GB (explicit) + 2000/day with 15% discount (=1700/day)
	if tot := b.userCustomPlanTotal(sellerUser, 10, 10, st); tot != 10*3000+10*1700 {
		t.Fatalf("seller custom plan total=%d, want %d", tot, 10*3000+10*1700)
	}
}
