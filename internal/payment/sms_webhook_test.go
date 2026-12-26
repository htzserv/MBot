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
	// OTP / dynamic password SMS must NEVER be treated as a deposit
	if _, ok := ParseBankSMSDepositToman("دریافت رمز پویا: 123456\nمبلغ: 1,500,000 ریال"); ok {
		t.Fatal("expected OTP SMS to be rejected")
	}
	// Plus-prefixed bank deposit SMS (Mellat/Saman/BluBank)
	amt2, ok2 := ParseBankSMSDepositToman("بانک سامان\nواریز +2,500,000 ریال\nمانده فعلی حساب: 9,000,000")
	if !ok2 || amt2 != 250000 {
		t.Fatalf("expected 250000 toman for +prefixed deposit, got %d (ok=%v)", amt2, ok2)
	}
	// Date right after keyword must not be parsed as amount
	if _, ok := ParseBankSMSDepositToman("واریز 1403/10/05\nمانده فعلی حساب: 5,000,000 ریال"); ok {
		t.Fatal("expected date/balance-only SMS to be rejected")
	}
	// Explicit Toman unit
	amt3, ok3 := ParseBankSMSDepositToman("واریز مبلغ 120,000 تومان به حساب شما")
	if !ok3 || amt3 != 120000 {
		t.Fatalf("expected 120000 toman, got %d (ok=%v)", amt3, ok3)
	}
}
