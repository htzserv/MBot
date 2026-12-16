package xui

import "testing"

func TestExtractFlagsFromConfigs(t *testing.T) {
	cfgs := []ParsedConfig{
		{Protocol: "vless", Host: "de1.example.com", Port: 443, Remark: "🇩🇪 Germany Reality"},
		{Protocol: "vless", Host: "nl.example.com", Port: 443, Remark: "Amsterdam-WS"},
		{Protocol: "trojan", Host: "tr.example.com", Port: 443, Remark: "سرور ترکیه 1"},
		{Protocol: "vmess", Host: "fi.example.com", Port: 443, Remark: "FI-02"},
		{Protocol: "vless", Host: "de2.example.com", Port: 443, Remark: "🇩🇪 Frankfurt 2"},
	}
	got := ExtractFlagsFromConfigs(cfgs)
	want := []string{"🇩🇪", "🇳🇱", "🇹🇷", "🇫🇮"}
	if len(got) != len(want) {
		t.Fatalf("expected %v, got %v", want, got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("idx %d: expected %s, got %s", i, want[i], got[i])
		}
	}
}
