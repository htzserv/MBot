package db

import "testing"

func TestCreateSubBotWithLiteConfig(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	id, err := st.CreateBotWithAdmins("LiteShop", "123456:FAKE-TOKEN", "LiteBrand", "111222", nil)
	if err != nil || id <= 0 {
		t.Fatalf("CreateBotWithAdmins: id=%d err=%v", id, err)
	}
	// Enable Lite Mode with empty slice -> should default to base ["shop", "lookup"] & Persian-only
	if err := st.SetBotLiteConfig(id, true, nil); err != nil {
		t.Fatalf("SetBotLiteConfig: %v", err)
	}
	bi, err := st.GetBot(id, false)
	if err != nil {
		t.Fatalf("GetBot: %v", err)
	}
	if !bi.LiteMode {
		t.Fatal("expected bi.LiteMode=true")
	}
	if len(bi.LiteFeatures) != 2 || bi.LiteFeatures[0] != "shop" || bi.LiteFeatures[1] != "lookup" {
		t.Fatalf("expected default lite features [shop lookup], got %v", bi.LiteFeatures)
	}
	bs := st.GetBotSettings(id)
	if bs.Language != "fa" || BoolVal(bs.ShowLang, true) {
		t.Fatalf("expected Persian-only lock in base Lite Mode, got lang=%q show_lang=%v", bs.Language, BoolVal(bs.ShowLang, true))
	}

	// Switch to custom Lite features then back to Full
	if err := st.SetBotLiteConfig(id, true, []string{"shop", "lookup", "support"}); err != nil {
		t.Fatalf("SetBotLiteConfig custom: %v", err)
	}
	bi2, _ := st.GetBot(id, false)
	if len(bi2.LiteFeatures) != 3 {
		t.Fatalf("expected 3 custom lite features, got %v", bi2.LiteFeatures)
	}
	if err := st.SetBotLiteConfig(id, false, nil); err != nil {
		t.Fatalf("SetBotLiteConfig full: %v", err)
	}
	bi3, _ := st.GetBot(id, false)
	if bi3.LiteMode {
		t.Fatal("expected bi3.LiteMode=false after switching to Full")
	}
}
