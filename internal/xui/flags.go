package xui

import (
	"strings"
	"sync"
	"time"
)

type SubInspectResult struct {
	Flags       []string
	ConfigCount int
	CheckedAt   time.Time
}

var (
	flagCacheMu sync.Mutex
	flagCache   = map[string]SubInspectResult{}
)

type countryRule struct {
	flag     string
	keywords []string
}

var countryRules = []countryRule{
	{"🇩🇪", []string{"germany", "deutschland", "frankfurt", "falkenstein", "nuremberg", "munich", "berlin", "hetzner", "آلمان", "المان", "فرانکفورت"}},
	{"🇳🇱", []string{"netherlands", "holland", "amsterdam", "rotterdam", "هلند", "آمستردام"}},
	{"🇫🇮", []string{"finland", "helsinki", "فنلاند", "هلسینکی"}},
	{"🇺🇸", []string{"united states", "usa", "america", "new york", "los angeles", "ashburn", "dallas", "miami", "seattle", "chicago", "virginia", "silicon", "آمریکا", "امریکا"}},
	{"🇬🇧", []string{"united kingdom", "britain", "england", "london", "manchester", "انگلیس", "لندن", "بریتانیا"}},
	{"🇹🇷", []string{"turkey", "turkiye", "istanbul", "ankara", "izmir", "ترکیه", "استانبول"}},
	{"🇫🇷", []string{"france", "paris", "gravelines", "marseille", "strasbourg", "فرانسه", "پاریس"}},
	{"🇦🇪", []string{"uae", "emirates", "dubai", "abudhabi", "امارات", "دبی"}},
	{"🇦🇹", []string{"austria", "vienna", "اتریش", "وین"}},
	{"🇨🇭", []string{"switzerland", "zurich", "geneva", "سوئیس", "سوییس", "زوریخ"}},
	{"🇸🇪", []string{"sweden", "stockholm", "سوئد", "استکهلم"}},
	{"🇨🇦", []string{"canada", "toronto", "montreal", "vancouver", "کانادا", "تورنتو"}},
	{"🇸🇬", []string{"singapore", "سنگاپور"}},
	{"🇯🇵", []string{"japan", "tokyo", "osaka", "ژاپن", "توکیو"}},
	{"🇵🇱", []string{"poland", "warsaw", "لهستان", "ورشو"}},
	{"🇮🇹", []string{"italy", "milan", "rome", "ایتالیا", "میلان"}},
	{"🇪🇸", []string{"spain", "madrid", "barcelona", "اسپانیا", "مادرید"}},
	{"🇷🇺", []string{"russia", "moscow", "روسیه", "مسکو"}},
	{"🇮🇷", []string{"iran", "tehran", "ایران", "تهران"}},
	{"🇭🇰", []string{"hong kong", "hongkong", "هنگ کنگ", "هنگ‌کنگ"}},
	{"🇰🇷", []string{"korea", "seoul", "کره"}},
	{"🇦🇺", []string{"australia", "sydney", "melbourne", "استرالیا", "سیدنی"}},
	{"🇮🇳", []string{"india", "mumbai", "bangalore", "هند"}},
	{"🇧🇷", []string{"brazil", "sao paulo", "برزیل"}},
	{"🇷🇴", []string{"romania", "bucharest", "رومانی"}},
	{"🇨🇿", []string{"czech", "prague", "چک", "پراگ"}},
	{"🇮🇪", []string{"ireland", "dublin", "ایرلند", "دوبلین"}},
	{"🇳🇴", []string{"norway", "oslo", "نروژ"}},
	{"🇧🇪", []string{"belgium", "brussels", "بلژیک"}},
	{"🇧🇭", []string{"bahrain", "بحرین"}},
	{"🇶🇦", []string{"qatar", "doha", "قطر"}},
	{"🇦🇲", []string{"armenia", "yerevan", "ارمنستان"}},
	{"🇬🇪", []string{"georgia", "tbilisi", "گرجستان"}},
	{"🇦🇿", []string{"azerbaijan", "baku", "آذربایجان"}},
	{"🇰🇿", []string{"kazakhstan", "almaty", "قزاقستان"}},
	{"🇺🇦", []string{"ukraine", "kyiv", "اوکراین"}},
	{"🇧🇬", []string{"bulgaria", "sofia", "بلغارستان"}},
	{"🇭🇺", []string{"hungary", "budapest", "مجارستان"}},
	{"🇪🇪", []string{"estonia", "tallinn", "استونی"}},
	{"🇱🇻", []string{"latvia", "riga", "لتونی"}},
	{"🇱🇹", []string{"lithuania", "vilnius", "لیتوانی"}},
	{"🇲🇩", []string{"moldova", "مولداوی"}},
	{"🇨🇾", []string{"cyprus", "قبرس"}},
}

var isoCodeToFlag = map[string]string{
	"DE": "🇩🇪", "NL": "🇳🇱", "FI": "🇫🇮", "US": "🇺🇸", "UK": "🇬🇧", "GB": "🇬🇧",
	"TR": "🇹🇷", "FR": "🇫🇷", "AE": "🇦🇪", "AT": "🇦🇹", "CH": "🇨🇭", "SE": "🇸🇪",
	"CA": "🇨🇦", "SG": "🇸🇬", "JP": "🇯🇵", "PL": "🇵🇱", "IT": "🇮🇹", "ES": "🇪🇸",
	"RU": "🇷🇺", "IR": "🇮🇷", "HK": "🇭🇰", "KR": "🇰🇷", "AU": "🇦🇺", "IN": "🇮🇳",
	"BR": "🇧🇷", "RO": "🇷🇴", "CZ": "🇨🇿", "IE": "🇮🇪", "NO": "🇳🇴", "BE": "🇧🇪",
	"BH": "🇧🇭", "QA": "🇶🇦", "AM": "🇦🇲", "GE": "🇬🇪", "AZ": "🇦🇿", "KZ": "🇰🇿",
	"UA": "🇺🇦", "BG": "🇧🇬", "HU": "🇭🇺", "EE": "🇪🇪", "LV": "🇱🇻", "LT": "🇱🇹",
}

func isRegionalIndicator(r rune) bool {
	return r >= 0x1F1E6 && r <= 0x1F1FF
}

// extractUnicodeFlags extracts all Unicode flag emojis (pairs of Regional Indicator symbols) from s.
func extractUnicodeFlags(s string) []string {
	runes := []rune(s)
	var out []string
	for i := 0; i+1 < len(runes); i++ {
		if isRegionalIndicator(runes[i]) && isRegionalIndicator(runes[i+1]) {
			out = append(out, string(runes[i:i+2]))
			i++
		}
	}
	return out
}

// ExtractFlagsFromConfigs inspects config remarks & hostnames and returns unique country flags in order.
func ExtractFlagsFromConfigs(configs []ParsedConfig) []string {
	seen := map[string]bool{}
	var flags []string
	add := func(fl string) {
		if fl != "" && !seen[fl] {
			seen[fl] = true
			flags = append(flags, fl)
		}
	}

	for _, c := range configs {
		// 1. Direct Unicode flag emojis in remark (highest accuracy)
		direct := extractUnicodeFlags(c.Remark)
		if len(direct) > 0 {
			for _, f := range direct {
				add(f)
			}
			continue
		}

		// 2. Keyword match (English / Persian / City names) in remark + host
		hay := strings.ToLower(c.Remark + " " + c.Host)
		wordTokens := strings.FieldsFunc(hay, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9')
		})
		wordSet := make(map[string]bool, len(wordTokens))
		for _, wt := range wordTokens {
			wordSet[wt] = true
		}
		matched := false
		for _, rule := range countryRules {
			for _, kw := range rule.keywords {
				// Short 2-3 char ASCII codes like "usa"/"uae" must match whole words (avoid "usage" -> USA)
				isShortASCII := len(kw) <= 3 && kw[0] >= 'a' && kw[0] <= 'z'
				if (isShortASCII && wordSet[kw]) || (!isShortASCII && strings.Contains(hay, kw)) {
					add(rule.flag)
					matched = true
					break
				}
			}
			if matched {
				break
			}
		}
		if matched {
			continue
		}

		// 3. Standalone 2-letter ISO code tokens in remark or subdomain (e.g. "DE-1", "NL2", "de.example.com")
		tokens := strings.FieldsFunc(strings.ToUpper(c.Remark), func(r rune) bool {
			return (r < 'A' || r > 'Z')
		})
		for _, tok := range tokens {
			if fl, ok := isoCodeToFlag[tok]; ok {
				add(fl)
				matched = true
				break
			}
		}
		if !matched && c.Host != "" {
			hostParts := strings.Split(strings.ToUpper(c.Host), ".")
			if len(hostParts) >= 2 {
				if fl, ok := isoCodeToFlag[hostParts[0]]; ok {
					add(fl)
				} else if fl, ok := isoCodeToFlag[hostParts[len(hostParts)-1]]; ok {
					add(fl)
				}
			}
		}
	}
	return flags
}

// InspectSubscriptionFlags fetches a subscription URL (with 2-minute cache) and extracts country flags & config count.
func InspectSubscriptionFlags(subURL, socksProxy string, bypassCache bool) SubInspectResult {
	subURL = strings.TrimSpace(subURL)
	if subURL == "" {
		return SubInspectResult{}
	}
	if !bypassCache {
		flagCacheMu.Lock()
		if cached, ok := flagCache[subURL]; ok && time.Since(cached.CheckedAt) < 2*time.Minute {
			flagCacheMu.Unlock()
			return cached
		}
		flagCacheMu.Unlock()
	}

	body := FetchSubscriptionBody(subURL, socksProxy)
	if body == "" && socksProxy != "" {
		body = FetchSubscriptionBody(subURL, "")
	}
	_, configs := ParseSampleBlock(body)
	res := SubInspectResult{
		Flags:       ExtractFlagsFromConfigs(configs),
		ConfigCount: len(configs),
		CheckedAt:   time.Now(),
	}
	flagCacheMu.Lock()
	flagCache[subURL] = res
	if len(flagCache) > 512 {
		for k, v := range flagCache {
			if time.Since(v.CheckedAt) > 5*time.Minute {
				delete(flagCache, k)
			}
		}
		if len(flagCache) > 1024 {
			flagCache = map[string]SubInspectResult{subURL: res}
		}
	}
	flagCacheMu.Unlock()
	return res
}
