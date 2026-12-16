package payment

import "testing"

func TestParseBankSMSDepositToman(t *testing.T) {
	amt, ok := ParseBankSMSDepositToman("بانک ملت\nواریز: ۱,۵۰۰,۰۰۰ ریال\nمانده: ۵,۰۰۰,۰۰۰")
	if !ok || amt != 150000 {
		t.Fatalf("expected 150000 toman, got %d (ok=%v)", amt, ok)
	}
	if _, ok := ParseBankSMSDepositToman("برداشت: 500,000 ریال"); ok {
		t.Fatal("expected withdrawal SMS to be ignored")
	}
}
