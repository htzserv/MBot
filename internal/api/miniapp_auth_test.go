package api

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"testing"
	"time"
)

func buildSignedTGInitData(botToken string, tgID int64, authDate int64) string {
	vals := url.Values{}
	vals.Set("auth_date", fmt.Sprintf("%d", authDate))
	vals.Set("query_id", "AAHdF6IQAAAAAN0XohDhrOrc")
	vals.Set("user", fmt.Sprintf(`{"id":%d,"first_name":"Admin","username":"admin_tg"}`, tgID))

	keys := make([]string, 0, len(vals))
	for k := range vals {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	lines := make([]string, 0, len(keys))
	for _, k := range keys {
		lines = append(lines, k+"="+vals.Get(k))
	}
	dcs := strings.Join(lines, "\n")

	sm := hmac.New(sha256.New, []byte("WebAppData"))
	sm.Write([]byte(botToken))
	cm := hmac.New(sha256.New, sm.Sum(nil))
	cm.Write([]byte(dcs))
	vals.Set("hash", hex.EncodeToString(cm.Sum(nil)))
	return vals.Encode()
}

func TestVerifyTelegramInitDataDirectAndHashFragment(t *testing.T) {
	tok := "123456789:ABCDEF_TEST_BOT_TOKEN"
	now := time.Now().Unix()
	raw := buildSignedTGInitData(tok, 778899, now)

	// 1. Direct initData string
	u, ok := verifyTelegramInitData(raw, tok)
	if !ok || u == nil || u.ID != 778899 {
		t.Fatalf("expected valid user 778899, got ok=%v u=%+v", ok, u)
	}

	// 2. Full Telegram URL fragment (#tgWebAppData=...&tgWebAppVersion=7.0)
	frag := "#tgWebAppData=" + url.QueryEscape(raw) + "&tgWebAppVersion=7.10&tgWebAppPlatform=android"
	u2, ok2 := verifyTelegramInitData(frag, tok)
	if !ok2 || u2 == nil || u2.ID != 778899 {
		t.Fatalf("expected valid user from hash fragment, got ok=%v u=%+v", ok2, u2)
	}

	// 3. Wrong token must fail
	if _, ok3 := verifyTelegramInitData(raw, "999999:WRONG_TOKEN"); ok3 {
		t.Fatal("expected wrong bot token to fail verification")
	}

	// 4. Clock-drifted auth_date with valid signature must still succeed
	oldRaw := buildSignedTGInitData(tok, 778899, now-25*3600)
	if u4, ok4 := verifyTelegramInitData(oldRaw, tok); !ok4 || u4 == nil || u4.ID != 778899 {
		t.Fatalf("expected valid HMAC with clock drift to succeed, got ok=%v u=%+v", ok4, u4)
	}
}
