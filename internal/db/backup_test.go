package db

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestFullAndBotBackupIncludesSSLKeysPanelsTokensAndTutorials(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	// Seed settings with bot token, card, MLicense key, Ops Group
	s := st.GetBotSettings(1)
	s.BrandName = "TestShop"
	s.BotEnabled = true
	s.BotToken = "123456:ABCDEF-SECRET-BOT-TOKEN"
	s.MLicenseURL = "https://lic.example.com"
	s.MLicenseAPIKey = "ml_super_secret_key"
	s.OpsGroupChatID = -10099887766
	s.TopicBackupID = 42
	if err := st.SaveBotSettings(1, s); err != nil {
		t.Fatalf("SaveBotSettings: %v", err)
	}
	_ = st.SetSettingRaw("ssl_domain", "bot.example.com")

	// Seed 3X-UI server with panel URL, username, password, API token
	if _, err := st.AddServer(&Server3XUI{
		BotID:      1,
		Name:       "DE-1",
		PanelURL:   "https://de1.example.com:2053/panel",
		SubBaseURL: "https://de1.example.com:2096/sub",
		AuthMode:   "password",
		Username:   "panel_admin",
		Password:   "Sup3r$ecretPass!",
		APIToken:   "xui_api_tok_987",
		Enabled:    true,
	}); err != nil {
		t.Fatalf("AddServer: %v", err)
	}

	// Seed tutorial
	if _, err := st.CreateTutorial(&Tutorial{
		BotID:       1,
		Title:       "آموزش اتصال اندروید",
		Category:    "android",
		Body:        "<b>مرحله ۱</b>",
		MediaType:   "video",
		MediaFileID: "BAACAgIAAxkBA_TEST",
		VideoURL:    "https://example.com/app.apk",
		Enabled:     true,
	}); err != nil {
		t.Fatalf("CreateTutorial: %v", err)
	}

	// Seed SSL files, certs subfolder, assets, MLicense files on disk
	_ = os.WriteFile(filepath.Join(dir, "tls.crt"), []byte("-----BEGIN CERTIFICATE-----\nTEST\n-----END CERTIFICATE-----\n"), 0600)
	_ = os.WriteFile(filepath.Join(dir, "tls.key"), []byte("-----BEGIN PRIVATE KEY-----\nTESTKEY\n-----END PRIVATE KEY-----\n"), 0600)
	_ = os.MkdirAll(filepath.Join(dir, "certs"), 0700)
	_ = os.WriteFile(filepath.Join(dir, "certs", "extra.pem"), []byte("EXTRA-CERT"), 0600)
	_ = os.WriteFile(filepath.Join(dir, "welcome_banner_1.img"), []byte("BANNER-IMG"), 0640)
	_ = os.WriteFile(filepath.Join(dir, ".hwid"), []byte("hwid-test-123"), 0600)
	_ = os.WriteFile(filepath.Join(dir, ".mlv2_lease.json"), []byte(`{"tier":"pro"}`), 0600)

	// 1. Verify BuildFullBackupZip includes EVERYTHING
	zipBytes, sum, err := st.BuildFullBackupZip("0.7.2.16", "abc1234")
	if err != nil {
		t.Fatalf("BuildFullBackupZip: %v", err)
	}
	if !sum.HasSecretKey || !sum.HasTLSCert || !sum.HasTLSKey || sum.CertFiles != 1 || sum.AssetFiles != 1 || !sum.HasHWID || !sum.HasMLV2Lease {
		t.Fatalf("unexpected full backup summary: %+v", sum)
	}
	if sum.BotsCount != 1 || sum.ServersCount != 1 || sum.TutorialsCount != 1 {
		t.Fatalf("unexpected counts in summary: %+v", sum)
	}

	zr, err := zip.NewReader(bytes.NewReader(zipBytes), int64(len(zipBytes)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	files := map[string][]byte{}
	for _, zf := range zr.File {
		rc, err := zf.Open()
		if err != nil {
			t.Fatalf("open %s: %v", zf.Name, err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		files[zf.Name] = b
	}
	for _, want := range []string{
		"mbot.db", ".secret.key", "ssl/tls.crt", "ssl/tls.key", "ssl/certs/extra.pem",
		"assets/welcome_banner_1.img", ".hwid", ".mlv2_lease.json", "bots-export/bot-1.json", "manifest.json",
	} {
		if len(files[want]) == 0 {
			t.Fatalf("missing expected entry %q in full backup ZIP", want)
		}
	}

	// Verify decrypted bot JSON inside ZIP contains real token, panel URL, username, password, API token, and tutorial
	var pkg BotBackupPackage
	if err := json.Unmarshal(files["bots-export/bot-1.json"], &pkg); err != nil {
		t.Fatalf("unmarshal bot-1.json: %v", err)
	}
	if pkg.Settings.BotToken != "123456:ABCDEF-SECRET-BOT-TOKEN" {
		t.Fatalf("bot token lost: %q", pkg.Settings.BotToken)
	}
	if pkg.Settings.MLicenseAPIKey != "ml_super_secret_key" {
		t.Fatalf("mlicense key lost: %q", pkg.Settings.MLicenseAPIKey)
	}
	if len(pkg.Servers) != 1 || pkg.Servers[0].PanelURL != "https://de1.example.com:2053/panel" ||
		pkg.Servers[0].Username != "panel_admin" || pkg.Servers[0].Password != "Sup3r$ecretPass!" || pkg.Servers[0].APIToken != "xui_api_tok_987" {
		t.Fatalf("server credentials lost: %+v", pkg.Servers)
	}
	if len(pkg.Tutorials) != 1 || pkg.Tutorials[0].MediaFileID != "BAACAgIAAxkBA_TEST" {
		t.Fatalf("tutorials lost: %+v", pkg.Tutorials)
	}

	// 2. Verify RestoreBotBackupJSON restores all credentials & tutorials into a brand-new Store (with a DIFFERENT .secret.key!)
	dir2 := t.TempDir()
	st2, err := Open(dir2)
	if err != nil {
		t.Fatalf("Open dir2: %v", err)
	}
	defer st2.Close()

	counts, err := st2.RestoreBotBackupJSON(1, files["bots-export/bot-1.json"])
	if err != nil {
		t.Fatalf("RestoreBotBackupJSON: %v", err)
	}
	if counts["servers"] != 1 || counts["tutorials"] != 1 {
		t.Fatalf("unexpected restore counts: %+v", counts)
	}
	s2 := st2.GetBotSettings(1)
	if s2.BotToken != "123456:ABCDEF-SECRET-BOT-TOKEN" || s2.OpsGroupChatID != -10099887766 || s2.TopicBackupID != 42 {
		t.Fatalf("restored settings mismatch: token=%q group=%d topic=%d", s2.BotToken, s2.OpsGroupChatID, s2.TopicBackupID)
	}
	srvs2, err := st2.ListServers(1, true)
	if err != nil || len(srvs2) != 1 || srvs2[0].PanelURL != "https://de1.example.com:2053/panel" || srvs2[0].Password != "Sup3r$ecretPass!" || srvs2[0].APIToken != "xui_api_tok_987" {
		t.Fatalf("restored server credentials mismatch: %+v (err=%v)", srvs2, err)
	}
	tuts2, err := st2.ListTutorials(1, "", false)
	if err != nil || len(tuts2) != 1 || tuts2[0].Title != "آموزش اتصال اندروید" {
		t.Fatalf("restored tutorials mismatch: %+v (err=%v)", tuts2, err)
	}
}
