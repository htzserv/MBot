package db

import (
	"archive/zip"
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"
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

func TestBotBackupV3FullFidelityAndRemapping(t *testing.T) {
	dir1 := t.TempDir()
	st1, err := Open(dir1)
	if err != nil {
		t.Fatalf("Open dir1: %v", err)
	}
	defer st1.Close()

	// Seed server, category, product, operator, user (with wheel fields), order, payment, coupon+use, giftcard, activity, bind token, sms dedup, audit log
	srvID, err := st1.AddServer(&Server3XUI{
		BotID: 1, Name: "NL-1", PanelURL: "https://nl1.example.com:2053",
		AuthMode: "password", Username: "u1", Password: "p1!", APIToken: "tok1", Enabled: true,
	})
	if err != nil {
		t.Fatalf("AddServer: %v", err)
	}
	st1.UpdateBotUsername(1, "my_shop_bot")
	s := st1.GetBotSettings(1)
	s.BrandName = "V3Shop"
	s.BotToken = "99999:V3-TOKEN"
	s.CustomPlanServerID = srvID
	s.TrialServerID = srvID
	if err := st1.SaveBotSettings(1, s); err != nil {
		t.Fatalf("SaveBotSettings: %v", err)
	}
	_ = st1.SetSettingRaw("order_seq_1", "420")
	_ = st1.SetSettingRaw("detected_ops_groups_bot_1", `[{"chat_id":-100123,"title":"Ops"}]`)
	_ = os.WriteFile(filepath.Join(dir1, "welcome_banner.img"), []byte("LEGACY-BANNER"), 0640)

	catID, err := st1.AddCategory(&Category{BotID: 1, Name: "VIP", Enabled: true})
	if err != nil {
		t.Fatalf("AddCategory: %v", err)
	}
	prodID, err := st1.AddProduct(&Product{
		BotID: 1, CategoryID: catID, Name: "30GB", Kind: "vpn_3xui", ServerID: srvID,
		TrafficGB: 30, DurationDays: 30, PriceIRR: 150000, Enabled: true,
	})
	if err != nil {
		t.Fatalf("AddProduct: %v", err)
	}
	opID, _, err := st1.CreateAdminBotOperator(&AdminBotOperator{
		BotID: 1, Name: "ResellerA", TelegramID: 777001, AssignedServerID: srvID, BillingMode: "prepaid", BalanceIRR: 500000,
	})
	if err != nil {
		t.Fatalf("CreateAdminBotOperator: %v", err)
	}
	if _, err := st1.UpsertUser(1, 555001, "alice", "Alice", "fa"); err != nil {
		t.Fatalf("UpsertUser: %v", err)
	}
	if _, err := st1.db.Exec(`UPDATE users SET last_wheel_at=1700001234, wheel_spins_used=3 WHERE bot_id=1 AND id=555001`); err != nil {
		t.Fatalf("update wheel: %v", err)
	}
	ordID, err := st1.CreateOrder(&Order{
		BotID: 1, OrderCode: "ORD-V3-001", UserID: 555001, ProductID: prodID, ProductName: "30GB",
		ProductKind: "vpn_3xui", ServerID: srvID, AmountIRR: 150000, Status: "active",
		ClientEmail: "alice_1", CreatedByAdminID: opID,
	})
	if err != nil {
		t.Fatalf("CreateOrder: %v", err)
	}
	payID, err := st1.CreatePayment(&Payment{
		BotID: 1, RefCode: "PAY-V3-001", UserID: 555001, OrderID: ordID, Method: "card", AmountIRR: 150000, Status: "paid",
	})
	if err != nil {
		t.Fatalf("CreatePayment: %v", err)
	}
	cpnID, err := st1.CreateCoupon(&Coupon{
		BotID: 1, Code: "WELCOME20", Kind: "percent", Value: 20, MaxUses: 10, UsedCount: 1, Enabled: true,
	})
	if err != nil {
		t.Fatalf("CreateCoupon: %v", err)
	}
	if _, err := st1.db.Exec(`INSERT INTO coupon_uses(coupon_id,user_id,order_id,created_at) VALUES(?,?,?,1700000000)`, cpnID, 555001, ordID); err != nil {
		t.Fatalf("insert coupon_uses: %v", err)
	}
	if _, err := st1.db.Exec(`INSERT INTO admin_activities(bot_id,admin_id,admin_tg_id,admin_name,action,target_email,server_id,server_name,volume_gb,days,cost_irr,note,created_at) VALUES(1,?,777001,'ResellerA','create_user','alice_1',?,'NL-1',30,30,150000,'ok',1700000100)`, opID, srvID); err != nil {
		t.Fatalf("insert admin_activities: %v", err)
	}
	if _, err := st1.db.Exec(`INSERT INTO gift_cards(bot_id,code,amount_irr,target_category_id,target_product_id,created_at) VALUES(1,'GIFT-V3-1',50000,?,?,1700000200)`, catID, prodID); err != nil {
		t.Fatalf("insert gift_cards: %v", err)
	}
	if _, err := st1.GetOrCreateServiceBindToken(&ServiceBindToken{
		BotID: 1, OrderID: ordID, ServerID: srvID, ClientEmail: "alice_1", CreatedByAdminID: opID,
	}); err != nil {
		t.Fatalf("GetOrCreateServiceBindToken: %v", err)
	}
	if _, err := st1.db.Exec(`INSERT INTO sms_webhook_dedup(dedup_key,bot_id,payment_id,created_at) VALUES('sms_key_1',1,?,1700000300)`, payID); err != nil {
		t.Fatalf("insert sms_webhook_dedup: %v", err)
	}
	st1.AddAuditLog(1, "admin", "test_action", "v3_detail", "127.0.0.1")

	// Export ZIP (verifies JSON + legacy banner fallback)
	botZip, err := st1.BuildBotBackupZip(1)
	if err != nil {
		t.Fatalf("BuildBotBackupZip: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(botZip), int64(len(botZip)))
	if err != nil {
		t.Fatalf("zip.NewReader: %v", err)
	}
	var botJSON []byte
	hasBanner := false
	for _, zf := range zr.File {
		rc, _ := zf.Open()
		b, _ := io.ReadAll(rc)
		rc.Close()
		if zf.Name == "mbot-bot1-backup.json" {
			botJSON = b
		}
		if zf.Name == "assets/welcome_banner_1.img" && string(b) == "LEGACY-BANNER" {
			hasBanner = true
		}
	}
	if len(botJSON) == 0 || !hasBanner {
		t.Fatalf("bot zip missing json or legacy banner fallback (json=%d banner=%v)", len(botJSON), hasBanner)
	}

	// Restore into a second store where bot #2 has dummy rows first so EVERY auto-increment ID shifts!
	dir2 := t.TempDir()
	st2, err := Open(dir2)
	if err != nil {
		t.Fatalf("Open dir2: %v", err)
	}
	defer st2.Close()

	// Create dummy rows on bot #2 to advance sqlite sequences
	subID, err := st2.CreateSubBot("Dummy", "", "Dummy", "", 0)
	if err != nil {
		t.Fatalf("CreateSubBot: %v", err)
	}
	_, _ = st2.AddServer(&Server3XUI{BotID: subID, Name: "DummySrv", PanelURL: "https://dummy.local", Enabled: true})
	dCat, _ := st2.AddCategory(&Category{BotID: subID, Name: "DummyCat", Enabled: true})
	_, _ = st2.AddProduct(&Product{BotID: subID, CategoryID: dCat, Name: "DummyProd", Kind: "manual_service", Enabled: true})
	_, _, _ = st2.CreateAdminBotOperator(&AdminBotOperator{BotID: subID, Name: "DummyOp", TelegramID: 111111})

	counts, err := st2.RestoreBotBackupJSON(1, botJSON)
	if err != nil {
		t.Fatalf("RestoreBotBackupJSON: %v", err)
	}
	if counts["coupon_uses"] != 1 || counts["admin_activities"] < 2 || counts["bind_tokens"] != 1 || counts["sms_dedup"] != 1 || counts["audit_logs"] < 1 {
		t.Fatalf("unexpected v3 restore counts: %+v", counts)
	}

	// Verify shifted IDs were remapped across ALL references!
	srvs2, _ := st2.ListServers(1, true)
	if len(srvs2) != 1 || srvs2[0].ID == srvID {
		t.Fatalf("expected shifted server ID, got %+v (orig=%d)", srvs2, srvID)
	}
	newSrvID := srvs2[0].ID
	s2 := st2.GetBotSettings(1)
	if s2.CustomPlanServerID != newSrvID || s2.TrialServerID != newSrvID {
		t.Fatalf("settings server IDs not remapped: custom=%d trial=%d want=%d", s2.CustomPlanServerID, s2.TrialServerID, newSrvID)
	}
	if botMeta, _ := st2.GetBot(1, false); botMeta == nil || botMeta.BotUsername != "my_shop_bot" {
		t.Fatalf("bot_username not restored: %+v", botMeta)
	}
	if st2.GetSettingRaw("order_seq_1") != "420" {
		t.Fatalf("order_seq_1 not restored: %q", st2.GetSettingRaw("order_seq_1"))
	}
	if st2.GetSettingRaw("detected_ops_groups_bot_1") == "" {
		t.Fatalf("detected_ops_groups_bot_1 not restored")
	}

	var lastWheel int64
	var wheelSpins int
	if err := st2.db.QueryRow(`SELECT last_wheel_at, wheel_spins_used FROM users WHERE bot_id=1 AND id=555001`).Scan(&lastWheel, &wheelSpins); err != nil {
		t.Fatalf("scan user wheel: %v", err)
	}
	if lastWheel != 1700001234 || wheelSpins != 3 {
		t.Fatalf("user wheel fields lost: last=%d spins=%d", lastWheel, wheelSpins)
	}

	ops2, _ := st2.ListAdminBotOperators(1)
	if len(ops2) != 1 || ops2[0].AssignedServerID != newSrvID {
		t.Fatalf("operator not restored/remapped: %+v", ops2)
	}
	newOpID := ops2[0].ID
	var ordAdminID int64
	if err := st2.db.QueryRow(`SELECT created_by_admin_id FROM orders WHERE bot_id=1 AND order_code='ORD-V3-001'`).Scan(&ordAdminID); err != nil {
		t.Fatalf("scan order admin: %v", err)
	}
	if ordAdminID != newOpID {
		t.Fatalf("order.created_by_admin_id not remapped: got %d want %d", ordAdminID, newOpID)
	}

	gcs, _ := st2.ListGiftCards(1)
	cats2, _ := st2.ListCategories(1, false)
	prods2, _ := st2.ListProducts(1, 0, false)
	if len(gcs) != 1 || len(cats2) != 1 || len(prods2) != 1 || gcs[0].TargetCategoryID != cats2[0].ID || gcs[0].TargetProductID != prods2[0].ID {
		t.Fatalf("gift card category/product remap failed: gc=%+v cat=%+v prod=%+v", gcs, cats2, prods2)
	}
}

func makeTestPEM(t *testing.T) ([]byte, []byte) {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "shop.example.com"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		DNSNames:     []string{"shop.example.com"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("CreateCertificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(priv)
	if err != nil {
		t.Fatalf("MarshalECPrivateKey: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}

func TestFullBackupApplyAndSecurityGuards(t *testing.T) {
	dir1 := t.TempDir()
	st1, err := Open(dir1)
	if err != nil {
		t.Fatalf("Open dir1: %v", err)
	}
	_ = st1.CreateAdmin("superadmin", "Pass123456!")
	_ = st1.SetSettingRaw("listen_port", "8443")
	_ = st1.SetSettingRaw("ssl_domain", "shop.example.com")
	s := st1.GetBotSettings(1)
	s.BotToken = "777:FULL-BACKUP-SECRET"
	_ = st1.SaveBotSettings(1, s)
	_, _ = st1.AddServer(&Server3XUI{BotID: 1, Name: "FR-1", PanelURL: "https://fr1.example.com", Username: "u", Password: "secret-password!", Enabled: true})
	certPEM, keyPEM := makeTestPEM(t)
	_ = os.WriteFile(filepath.Join(dir1, "tls.crt"), certPEM, 0600)
	_ = os.WriteFile(filepath.Join(dir1, "tls.key"), keyPEM, 0600)
	// Minimal PNG signature so http.DetectContentType recognizes image/png
	pngStub := []byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d, 'I', 'H', 'D', 'R'}
	_ = os.WriteFile(filepath.Join(dir1, "welcome_banner_1.img"), pngStub, 0640)
	_ = os.WriteFile(filepath.Join(dir1, ".hwid"), []byte("hwid-1"), 0600)

	zipBytes, sum, err := st1.BuildFullBackupZip("0.8.0", "testsha")
	if err != nil {
		t.Fatalf("BuildFullBackupZip: %v", err)
	}
	if sum.SHA256DB == "" || sum.SHA256Key == "" || sum.ListenPort != "8443" {
		t.Fatalf("unexpected manifest metadata: %+v", sum)
	}
	rawDB1, err := st1.ReadConsistentDBBytes()
	if err != nil {
		t.Fatalf("ReadConsistentDBBytes: %v", err)
	}
	st1.Close()

	// 1. Apply onto a fresh directory with a DIFFERENT key and stale assets
	dir2 := t.TempDir()
	stInit, err := Open(dir2)
	if err != nil {
		t.Fatalf("Open dir2: %v", err)
	}
	stInit.Close()
	_ = os.WriteFile(filepath.Join(dir2, "welcome_banner_99.img"), []byte("STALE"), 0640)

	// Inspect raw .db against DIFFERENT .secret.key -> KeyMatchesDB must be false and ApplyFullBackupToDir must reject!
	insRaw, err := InspectFullBackupBytes(rawDB1, filepath.Join(dir2, ".secret.key"))
	if err != nil {
		t.Fatalf("InspectFullBackupBytes(rawDB): %v", err)
	}
	if insRaw.KeyMatchesDB {
		t.Fatalf("expected raw .db with mismatched .secret.key to report KeyMatchesDB=false")
	}
	if _, err := ApplyFullBackupToDir(dir2, rawDB1, nil); err == nil {
		t.Fatalf("expected ApplyFullBackupToDir to reject raw .db with mismatched .secret.key")
	}

	// Apply full ZIP onto dir2
	hookCalled := false
	res, err := ApplyFullBackupToDir(dir2, zipBytes, func() error { hookCalled = true; return nil })
	if err != nil {
		t.Fatalf("ApplyFullBackupToDir: %v", err)
	}
	if !hookCalled || res.RestoredPort != "8443" || !res.RestoredHTTPS || res.RestoredDom != "shop.example.com" {
		t.Fatalf("unexpected restore result: %+v hook=%v", res, hookCalled)
	}
	if _, err := os.Stat(filepath.Join(dir2, "welcome_banner_99.img")); !os.IsNotExist(err) {
		t.Fatalf("expected stale welcome_banner_99.img to be removed")
	}

	// Reopen dir2 and verify all decrypted secrets work seamlessly
	st2, err := Open(dir2)
	if err != nil {
		t.Fatalf("Reopen dir2: %v", err)
	}
	if got := st2.GetBotSettings(1).BotToken; got != "777:FULL-BACKUP-SECRET" {
		t.Fatalf("restored bot token mismatch: %q", got)
	}
	srvs2, _ := st2.ListServers(1, true)
	if len(srvs2) != 1 || srvs2[0].Password != "secret-password!" {
		t.Fatalf("restored server password mismatch: %+v", srvs2)
	}

	// 2. Build a non-SSL backup and restore onto dir2 -> stale tls.crt/tls.key must be removed!
	_ = os.Remove(filepath.Join(dir2, "tls.crt"))
	_ = os.Remove(filepath.Join(dir2, "tls.key"))
	noSSLZip, _, err := st2.BuildFullBackupZipOpts("0.8.0", "nossl", false)
	if err != nil {
		t.Fatalf("BuildFullBackupZipOpts(false): %v", err)
	}
	st2.Close()

	// Plant stale certs back before restoring non-SSL ZIP
	_ = os.WriteFile(filepath.Join(dir2, "tls.crt"), certPEM, 0600)
	_ = os.WriteFile(filepath.Join(dir2, "tls.key"), keyPEM, 0600)
	resNoSSL, err := ApplyFullBackupToDir(dir2, noSSLZip, nil)
	if err != nil {
		t.Fatalf("ApplyFullBackupToDir(noSSL): %v", err)
	}
	if resNoSSL.RestoredHTTPS {
		t.Fatalf("expected RestoredHTTPS=false for non-SSL restore")
	}
	if _, err := os.Stat(filepath.Join(dir2, "tls.crt")); !os.IsNotExist(err) {
		t.Fatalf("expected stale tls.crt to be removed on non-SSL full restore")
	}
}
