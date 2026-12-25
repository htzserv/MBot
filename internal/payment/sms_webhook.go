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
		"ي", "ی", "ك", "ک",
		"٬", ",", "،", ",", "٫", ".",
	)
	smsDepositAmtRe = regexp.MustCompile(`(?i)(?:مبلغ|واریز|بستانکار|افزایش|credit|deposit)\s*[:：]?\s*([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{4,12})`)
	smsCommaAmtRe   = regexp.MustCompile(`\b([0-9]{1,3}(?:,[0-9]{3})+)\b`)
	smsIRRRe        = regexp.MustCompile(`\b(?:irr|rial)\b`)
	smsTomanRe      = regexp.MustCompile(`\btoman\b`)
	smsBalanceKwRe  = regexp.MustCompile(`(?:مانده|موجودی|balance)\s*[:：]?\s*$`)
	smsDepositKws   = []string{"واریز", "بستانکار", "افزایش", "دریافت", "credit", "deposit"}
	smsWithdrawKws  = []string{"برداشت", "خرید", "کسر", "بدهکار", "انتقال از", "پرداخت قبض", "debit", "withdraw"}
)

// ParseBankSMSDepositToman extracts a deposit amount in Toman from an Iranian bank SMS text.
//   - Rejects withdrawal/debit SMS and ambiguous messages containing both deposit and withdraw keywords.
//   - Handles mixed Arabic/Persian digits & letters, comma/Arabic thousands separators.
//   - If both "تومان" and "ریال" appear, prefers the explicit amount unit near the matched value;
//     otherwise follows Iranian banking convention (defaults to Rial -> divides by 10 unless "تومان" is present).
func ParseBankSMSDepositToman(text string) (int64, bool) {
	norm := persianDigits.Replace(text)
	low := strings.ToLower(norm)

	hasDeposit := false
	for _, kw := range smsDepositKws {
		if strings.Contains(low, kw) {
			hasDeposit = true
			break
		}
	}
	hasWithdraw := false
	for _, kw := range smsWithdrawKws {
		if strings.Contains(low, kw) {
			hasWithdraw = true
			break
		}
	}
	if hasWithdraw {
		// Reject withdrawals and ambiguous dual-keyword messages (e.g. "برداشت برای واریز")
		return 0, false
	}
	if !hasDeposit {
		return 0, false
	}

	var rawNum string
	matchEnd := -1
	if loc := smsDepositAmtRe.FindStringSubmatchIndex(low); len(loc) == 4 {
		rawNum = low[loc[2]:loc[3]]
		matchEnd = loc[3]
	} else {
		// Fallback to formatted comma-separated numbers, skipping account balance amounts (e.g. "مانده: 5,000,000").
		for _, loc := range smsCommaAmtRe.FindAllStringSubmatchIndex(low, -1) {
			prefixStart := loc[0] - 24
			if prefixStart < 0 {
				prefixStart = 0
			}
			if smsBalanceKwRe.MatchString(low[prefixStart:loc[0]]) {
				continue
			}
			rawNum = low[loc[2]:loc[3]]
			matchEnd = loc[3]
			break
		}
	}
	if rawNum == "" {
		return 0, false
	}
	cleanNum := strings.ReplaceAll(rawNum, ",", "")
	amt, err := strconv.ParseInt(cleanNum, 10, 64)
	if err != nil || amt <= 0 {
		return 0, false
	}

	isToman := strings.Contains(low, "تومان") || strings.Contains(low, "تومن") || smsTomanRe.MatchString(low)
	isRial := strings.Contains(low, "ریال") || smsIRRRe.MatchString(low)

	if isToman && isRial && matchEnd > 0 {
		// Inspect the window immediately after the matched number to determine its exact unit
		end := matchEnd + 24
		if end > len(low) {
			end = len(low)
		}
		after := low[matchEnd:end]
		idxT := strings.Index(after, "تومان")
		if idxT < 0 {
			idxT = strings.Index(after, "toman")
		}
		idxR := strings.Index(after, "ریال")
		if idxR < 0 {
			idxR = strings.Index(after, "rial")
		}
		if idxT >= 0 && (idxR < 0 || idxT < idxR) {
			isRial = false
		} else if idxR >= 0 && (idxT < 0 || idxR < idxT) {
			isToman = false
		}
	}

	if isToman && !isRial {
		return amt, amt > 0
	}
	// Iranian bank SMS defaults to Rial -> convert to Toman
	amt = amt / 10
	return amt, amt > 0
}
