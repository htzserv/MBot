package payment

import (
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"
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
	// Supports optional '+' sign and enforces trailing boundary (not followed by digits or '/' date separator).
	smsDepositAmtRe = regexp.MustCompile(`(?i)(?:مبلغ|واریز|بستانکار|افزایش|credit|deposit)\s*[:：]?\s*\+?\s*([0-9]{1,3}(?:,[0-9]{3})+|[0-9]{4,12})(?:[^0-9/,]|$)`)
	smsCommaAmtRe   = regexp.MustCompile(`\+?([0-9]{1,3}(?:,[0-9]{3})+)(?:[^0-9/,]|$)`)
	smsIRRRe        = regexp.MustCompile(`\b(?:irr|rial)\b`)
	smsTomanRe      = regexp.MustCompile(`\btoman\b`)
	smsBalanceKwRe  = regexp.MustCompile(`(?:مانده|موجودی|balance)[^0-9\n]{0,24}$`)
	smsDepositKws   = []string{"واریز", "بستانکار", "افزایش", "دریافت", "deposit"}
	smsCreditWordRe = regexp.MustCompile(`\bcredit\b`)
	smsWithdrawKws  = []string{
		"برداشت", "خرید", "کسر", "بدهکار", "انتقال از", "پرداخت قبض", "انتقال وجه", "کارت به کارت",
		"رمز پویا", "رمز دوم", "یکبار مصرف", "یک‌بار مصرف", "پویا", "credit card", "otp",
		"debit", "withdraw",
	}
)

// runeWindowBefore returns up to maxRunes runes immediately preceding byteIdx without splitting UTF-8 sequences.
func runeWindowBefore(s string, byteIdx, maxRunes int) string {
	if byteIdx > len(s) {
		byteIdx = len(s)
	}
	start := byteIdx
	for n := 0; n < maxRunes && start > 0; n++ {
		_, size := utf8.DecodeLastRuneInString(s[:start])
		if size <= 0 {
			break
		}
		start -= size
	}
	return s[start:byteIdx]
}

// runeWindowAfter returns up to maxRunes runes immediately following byteIdx without splitting UTF-8 sequences.
func runeWindowAfter(s string, byteIdx, maxRunes int) string {
	if byteIdx < 0 {
		byteIdx = 0
	}
	if byteIdx >= len(s) {
		return ""
	}
	end := byteIdx
	for n := 0; n < maxRunes && end < len(s); n++ {
		_, size := utf8.DecodeRuneInString(s[end:])
		if size <= 0 {
			break
		}
		end += size
	}
	return s[byteIdx:end]
}

// ParseBankSMSDepositToman extracts a deposit amount in Toman from an Iranian bank SMS text.
//   - Rejects withdrawal/debit SMS, OTP/dynamic password SMS, and ambiguous messages.
//   - Handles mixed Arabic/Persian digits & letters, '+' prefix, and comma thousands separators.
//   - Uses UTF-8 rune-safe windows around the matched amount to skip balance fields and identify currency unit.
func ParseBankSMSDepositToman(text string) (int64, bool) {
	norm := persianDigits.Replace(text)
	low := strings.ToLower(norm)

	for _, kw := range smsWithdrawKws {
		if strings.Contains(low, kw) {
			return 0, false
		}
	}
	hasDeposit := smsCreditWordRe.MatchString(low)
	if !hasDeposit {
		for _, kw := range smsDepositKws {
			if strings.Contains(low, kw) {
				hasDeposit = true
				break
			}
		}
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
		// Fallback to formatted comma-separated numbers, skipping account balance amounts (e.g. "مانده فعلی حساب: 5,000,000").
		for _, loc := range smsCommaAmtRe.FindAllStringSubmatchIndex(low, -1) {
			prefix := runeWindowBefore(low, loc[0], 36)
			if smsBalanceKwRe.MatchString(prefix) {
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

	// Inspect the immediate window after the matched amount first so a sender memo cannot flip Rial -> Toman (10x amplification).
	after := runeWindowAfter(low, matchEnd, 20)
	afterToman := strings.Contains(after, "تومان") || strings.Contains(after, "تومن") || smsTomanRe.MatchString(after)
	afterRial := strings.Contains(after, "ریال") || smsIRRRe.MatchString(after)

	if afterRial && !afterToman {
		amt = amt / 10
		return amt, amt > 0
	}
	if afterToman && !afterRial {
		return amt, amt > 0
	}
	if afterToman && afterRial {
		idxT := firstIndexAny(after, "تومان", "تومن", "toman")
		idxR := firstIndexAny(after, "ریال", "rial", "irr")
		if idxT >= 0 && (idxR < 0 || idxT < idxR) {
			return amt, amt > 0
		}
		amt = amt / 10
		return amt, amt > 0
	}

	// If no explicit unit appeared immediately next to the amount, default to Iranian bank Rial convention
	// unless the message explicitly uses Toman and never mentions Rial (and has no memo/sharh line).
	isToman := strings.Contains(low, "تومان") || strings.Contains(low, "تومن") || smsTomanRe.MatchString(low)
	isRial := strings.Contains(low, "ریال") || smsIRRRe.MatchString(low)
	if isToman && !isRial {
		return amt, amt > 0
	}
	amt = amt / 10
	return amt, amt > 0
}

func firstIndexAny(s string, subs ...string) int {
	best := -1
	for _, sub := range subs {
		if idx := strings.Index(s, sub); idx >= 0 && (best < 0 || idx < best) {
			best = idx
		}
	}
	return best
}
