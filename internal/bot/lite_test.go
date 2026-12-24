package bot

import (
	"testing"

	"github.com/htzserv/MBot/internal/db"
)

func TestLiteModeDefaultsAndCustomFeatures(t *testing.T) {
	// Default base Lite Mode: ONLY shop + lookup (Persian-only, lang OFF)
	baseSt := db.Settings{LiteMode: true}
	if !liteActionAllowed("shop", baseSt) {
		t.Fatal("expected shop allowed by default in Lite Mode")
	}
	if !liteActionAllowed("lookup", baseSt) {
		t.Fatal("expected lookup allowed by default in Lite Mode")
	}
	for _, off := range []string{"orders", "wallet", "trial", "support", "help", "rules", "force_join", "lang", "wheel", "referral"} {
		if liteActionAllowed(off, baseSt) {
			t.Fatalf("expected %q disabled by default in Lite Mode", off)
		}
	}

	// Custom Lite Mode features
	customSt := db.Settings{LiteMode: true, LiteFeatures: []string{"shop", "lookup", "support", "wallet"}}
	if !liteActionAllowed("support", customSt) || !liteActionAllowed("wallet", customSt) {
		t.Fatal("expected explicitly enabled support & wallet to be allowed")
	}
	if liteActionAllowed("lang", customSt) || liteActionAllowed("wheel", customSt) {
		t.Fatal("expected non-selected features to stay disabled")
	}

	// Callback feature mapping
	cases := map[string]string{
		"mb:shop":          "shop",
		"mb:cat:3":         "shop",
		"mb:prod:5":        "shop",
		"mb:lookup":        "lookup",
		"mb:orders":        "orders",
		"mb:ord:12":        "orders",
		"mb:wallet":        "wallet",
		"mb:topup:card":    "wallet",
		"mb:lang:pick":     "lang",
		"mb:wheel":         "wheel",
		"mb:home":          "",
		"mb:pay:check:10":  "",
	}
	for cb, want := range cases {
		if got := liteCallbackFeature(cb); got != want {
			t.Fatalf("liteCallbackFeature(%q) = %q, want %q", cb, got, want)
		}
	}
}
