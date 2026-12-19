package payment

import (
	"regexp"
	"strconv"
	"strings"
)

var (
	persianDigits = strings.NewReplacer(
		"۰", "0", "۱", "1", "۲", "2", "۳", "3", "۴", "4",
		"۵", "5", "۶", "6", "۷", "7", "۸", "8", "۹", "9",
		"٠", "0", "١", "1", "٢", "2", "٣", "3", "٤", "4",
		"٥", "5", "٦", "6", "٧", "7", "٨", "8", "٩", "9",
		",", "", "٬", "",
	)
	smsDepositAmtRe = regexp.MustCompile(`(?i)(?:واریز|انتقال|مبلغ|بستانکار|credit|\+)\s*[:：]?\s*([0-9]{4,12})`)
	smsAnyNumRe     = regexp.MustCompile(`\b([0-9]{5,12})\b`)
)

// ParseBankSMSDepositToman extracts a deposit amount in Toman from an Iranian bank SMS text.
// If the SMS mentions "ریال" or "rial", it automatically divides by 10 to convert to Toman.
func ParseBankSMSDepositToman(text string) (int64, bool) {
	norm := persianDigits.Replace(text)
	low := strings.ToLower(norm)
	// Ignore withdrawal / debit alerts
	for _, kw := range []string{"برداشت", "خرید", "کسر", "انتقال از", "پرداخت قبض", "debit", "withdraw"} {
		if strings.Contains(low, kw) && !strings.Contains(low, "واریز") && !strings.Contains(low, "بستانکار") {
			return 0, false
		}
	}
	var numStr string
	if m := smsDepositAmtRe.FindStringSubmatch(norm); len(m) == 2 {
		numStr = m[1]
	} else if strings.Contains(low, "واریز") || strings.Contains(low, "بستانکار") {
		if m := smsAnyNumRe.FindStringSubmatch(norm); len(m) == 2 {
			numStr = m[1]
		}
	}
	if numStr == "" {
		return 0, false
	}
	amt, err := strconv.ParseInt(numStr, 10, 64)
	if err != nil || amt <= 0 {
		return 0, false
	}
	if strings.Contains(low, "ریال") || strings.Contains(low, "rial") {
		amt = amt / 10
	}
	return amt, amt > 0
}
