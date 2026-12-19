package arabic

import (
	"math"
	"strings"
)

var (
	arOnes     = []string{"", "واحد", "اثنان", "ثلاثة", "أربعة", "خمسة", "ستة", "سبعة", "ثمانية", "تسعة", "عشرة"}
	arTens     = []string{"", "عشرة", "عشرون", "ثلاثون", "أربعون", "خمسون", "ستون", "سبعون", "ثمانون", "تسعون"}
	arHundreds = []string{"", "مائة", "مئتان", "ثلاثمائة", "أربعمائة", "خمسمائة", "ستمائة", "سبعمائة", "ثمانمائة", "تسعمائة"}
)

// and joins number parts with the Arabic conjunction, written attached to
// the following word: "مائة وخمسون".
func and(parts []string) string { return strings.Join(parts, " و") }

func below100(n int64) string {
	switch {
	case n <= 0:
		return ""
	case n <= 10:
		return arOnes[n]
	case n == 11:
		return "أحد عشر"
	case n == 12:
		return "اثنا عشر"
	case n < 20:
		return arOnes[n-10] + " عشر"
	}
	if n%10 == 0 {
		return arTens[n/10]
	}
	return arOnes[n%10] + " و" + arTens[n/10]
}

func below1000(n int64) string {
	var parts []string
	if h := n / 100; h > 0 {
		parts = append(parts, arHundreds[h])
	}
	if r := below100(n % 100); r != "" {
		parts = append(parts, r)
	}
	return and(parts)
}

// scaleWords counts c (1–999) of a scale word with Arabic agreement:
// one → singular, two → dual, 3–10 → plural, 11 and above → singular.
func scaleWords(c int64, one, two, plural string) string {
	last := c % 100
	switch {
	case c == 1:
		return one
	case c == 2:
		return two
	case c > 100 && (last == 1 || last == 2):
		// 101 000 → "مائة وألف", 102 000 → "مائة وألفان"
		w := one
		if last == 2 {
			w = two
		}
		return below1000(c-last) + " و" + w
	case last >= 3 && last <= 10:
		return below1000(c) + " " + plural
	default:
		return below1000(c) + " " + one
	}
}

// NumberWords spells a non-negative whole number in Arabic (masculine
// counted noun, as used with riyal, dirham and dinar): 1150 → "ألف ومائة
// وخمسون".
func NumberWords(n int64) string {
	if n <= 0 {
		return "صفر"
	}
	var parts []string
	for _, s := range []struct {
		div              int64
		one, two, plural string
	}{
		{1_000_000_000, "مليار", "ملياران", "مليارات"},
		{1_000_000, "مليون", "مليونان", "ملايين"},
		{1_000, "ألف", "ألفان", "آلاف"},
	} {
		if c := n / s.div; c > 0 {
			if c >= 1000 {
				// Beyond the largest scale: spell the count recursively.
				parts = append(parts, NumberWords(c)+" "+s.one)
			} else {
				parts = append(parts, scaleWords(c, s.one, s.two, s.plural))
			}
			n %= s.div
		}
	}
	if r := below1000(n); r != "" {
		parts = append(parts, r)
	}
	return and(parts)
}

// AmountWords spells an amount in the form used on Gulf invoices:
// "فقط ألف ومائة وخمسون ريال سعودي وخمسون هللة لا غير".
func AmountWords(amount float64, minorPerMajor int64, major, minor string) string {
	if minorPerMajor <= 0 {
		minorPerMajor = 100
	}
	scaled := int64(math.Round(math.Abs(amount) * float64(minorPerMajor)))
	maj, min := scaled/minorPerMajor, scaled%minorPerMajor
	var parts []string
	if maj > 0 || min == 0 {
		parts = append(parts, NumberWords(maj)+" "+major)
	}
	if min > 0 {
		parts = append(parts, NumberWords(min)+" "+minor)
	}
	return "فقط " + and(parts) + " لا غير"
}
