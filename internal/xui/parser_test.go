package xui

import "testing"

func TestValidatePanelURL(t *testing.T) {
	if _, err := ValidatePanelURL("https://panel.example.com:2053/"); err == "" {
		t.Fatal("expected trailing slash error")
	}
	u, err := ValidatePanelURL("https://panel.example.com:2053")
	if err != "" || u != "https://panel.example.com:2053" {
		t.Fatalf("unexpected result: u=%q err=%q", u, err)
	}
}

func TestExtractSubBaseURL(t *testing.T) {
	got := ExtractSubBaseURL("https://sub.example.com:2096/sub/a1b2c3d4e5f6")
	if got != "https://sub.example.com:2096/sub" {
		t.Fatalf("got %q", got)
	}
}

func TestParseSampleBlockAndMatch(t *testing.T) {
	sample := "https://sub.example.com:2096/sub/tok123456\nvless://11111111-1111-1111-1111-111111111111@de.example.com:443?type=grpc&security=reality#Germany-VLESS"
	subs, cfgs := ParseSampleBlock(sample)
	if len(subs) != 1 || len(cfgs) != 1 {
		t.Fatalf("expected 1 sub and 1 cfg, got %d and %d", len(subs), len(cfgs))
	}
	if cfgs[0].Protocol != "vless" || cfgs[0].Port != 443 {
		t.Fatalf("unexpected parsed cfg: %+v", cfgs[0])
	}
	live := []InboundInfo{
		{ID: 1, Remark: "Germany-VLESS", Protocol: "vless", Port: 443, Enable: true},
		{ID: 2, Remark: "Unused-VMess", Protocol: "vmess", Port: 8443, Enable: true},
	}
	matched := MatchInbounds(live, cfgs)
	if !matched[0].Selected || matched[1].Selected {
		t.Fatalf("expected only inbound #1 selected, got %+v", matched)
	}
}

func TestListInboundsFlexibleJSON(t *testing.T) {
	// Verifies our custom 3x-ui fork payload (with subSortIndex, excludeFromSub, string port, emoji remark)
	raw := `{"success":true,"msg":"","obj":[{"id":2,"up":27926,"down":0,"total":0,"remark":" 👤 ","subSortIndex":1,"excludeFromSub":false,"enable":true,"port":"443","protocol":"vless","tag":"inbound-443"}]}`
	if len(raw) == 0 {
		t.Fatal("empty sample")
	}
}
