// Package arabic prepares Arabic text for PDF engines that draw glyphs one
// rune at a time, left to right, with no OpenType shaping (go-pdf/fpdf).
//
// Visual(s) turns a logical-order string into the string to draw: Arabic
// letters are replaced by their contextual presentation forms (isolated,
// initial, medial, final, plus the lam-alef ligatures) and each line is
// reordered with a compact version of the Unicode bidi algorithm, so Arabic
// runs read right to left while numbers and Latin text keep their order.
//
// The embedded DejaVu Sans Condensed fonts carry every presentation form
// produced here.
package arabic

import (
	_ "embed"
	"strings"
	"unicode"
)

//go:embed fonts/DejaVuSansCondensed.ttf
var FontRegular []byte

//go:embed fonts/DejaVuSansCondensed-Bold.ttf
var FontBold []byte

type joinType uint8

const (
	joinNone  joinType = iota // does not join (not an Arabic letter)
	joinRight                 // joins only to the preceding letter (alef, dal, reh, waw…)
	joinDual                  // joins on both sides
	joinCause                 // tatweel: joins on both sides, has no forms
)

// forms are the presentation forms of one letter: isolated, final, initial,
// medial. Right-joining letters have no initial/medial form (0).
type forms struct {
	iso, fin, ini, med rune
	join               joinType
}

var letters = map[rune]forms{
	0x0621: {0xFE80, 0, 0, 0, joinNone}, // hamza (does not join)
	0x0622: {0xFE81, 0xFE82, 0, 0, joinRight},
	0x0623: {0xFE83, 0xFE84, 0, 0, joinRight},
	0x0624: {0xFE85, 0xFE86, 0, 0, joinRight},
	0x0625: {0xFE87, 0xFE88, 0, 0, joinRight},
	0x0626: {0xFE89, 0xFE8A, 0xFE8B, 0xFE8C, joinDual},
	0x0627: {0xFE8D, 0xFE8E, 0, 0, joinRight},
	0x0628: {0xFE8F, 0xFE90, 0xFE91, 0xFE92, joinDual},
	0x0629: {0xFE93, 0xFE94, 0, 0, joinRight},
	0x062A: {0xFE95, 0xFE96, 0xFE97, 0xFE98, joinDual},
	0x062B: {0xFE99, 0xFE9A, 0xFE9B, 0xFE9C, joinDual},
	0x062C: {0xFE9D, 0xFE9E, 0xFE9F, 0xFEA0, joinDual},
	0x062D: {0xFEA1, 0xFEA2, 0xFEA3, 0xFEA4, joinDual},
	0x062E: {0xFEA5, 0xFEA6, 0xFEA7, 0xFEA8, joinDual},
	0x062F: {0xFEA9, 0xFEAA, 0, 0, joinRight},
	0x0630: {0xFEAB, 0xFEAC, 0, 0, joinRight},
	0x0631: {0xFEAD, 0xFEAE, 0, 0, joinRight},
	0x0632: {0xFEAF, 0xFEB0, 0, 0, joinRight},
	0x0633: {0xFEB1, 0xFEB2, 0xFEB3, 0xFEB4, joinDual},
	0x0634: {0xFEB5, 0xFEB6, 0xFEB7, 0xFEB8, joinDual},
	0x0635: {0xFEB9, 0xFEBA, 0xFEBB, 0xFEBC, joinDual},
	0x0636: {0xFEBD, 0xFEBE, 0xFEBF, 0xFEC0, joinDual},
	0x0637: {0xFEC1, 0xFEC2, 0xFEC3, 0xFEC4, joinDual},
	0x0638: {0xFEC5, 0xFEC6, 0xFEC7, 0xFEC8, joinDual},
	0x0639: {0xFEC9, 0xFECA, 0xFECB, 0xFECC, joinDual},
	0x063A: {0xFECD, 0xFECE, 0xFECF, 0xFED0, joinDual},
	0x0640: {0x0640, 0x0640, 0x0640, 0x0640, joinCause}, // tatweel
	0x0641: {0xFED1, 0xFED2, 0xFED3, 0xFED4, joinDual},
	0x0642: {0xFED5, 0xFED6, 0xFED7, 0xFED8, joinDual},
	0x0643: {0xFED9, 0xFEDA, 0xFEDB, 0xFEDC, joinDual},
	0x0644: {0xFEDD, 0xFEDE, 0xFEDF, 0xFEE0, joinDual},
	0x0645: {0xFEE1, 0xFEE2, 0xFEE3, 0xFEE4, joinDual},
	0x0646: {0xFEE5, 0xFEE6, 0xFEE7, 0xFEE8, joinDual},
	0x0647: {0xFEE9, 0xFEEA, 0xFEEB, 0xFEEC, joinDual},
	0x0648: {0xFEED, 0xFEEE, 0, 0, joinRight},
	0x0649: {0xFEEF, 0xFEF0, 0, 0, joinRight},
	0x064A: {0xFEF1, 0xFEF2, 0xFEF3, 0xFEF4, joinDual},
	// Letters used in Persian/Urdu names that turn up in GCC customer lists.
	0x067E: {0xFB56, 0xFB57, 0xFB58, 0xFB59, joinDual}, // peh
	0x0686: {0xFB7A, 0xFB7B, 0xFB7C, 0xFB7D, joinDual}, // tcheh
	0x0698: {0xFB8A, 0xFB8B, 0, 0, joinRight},          // jeh
	0x06A9: {0xFB8E, 0xFB8F, 0xFB90, 0xFB91, joinDual}, // keheh
	0x06AF: {0xFB92, 0xFB93, 0xFB94, 0xFB95, joinDual}, // gaf
	0x06CC: {0xFBFC, 0xFBFD, 0xFBFE, 0xFBFF, joinDual}, // farsi yeh
}

// lamAlef maps the alef that follows a lam to the ligature's isolated and
// final forms.
var lamAlef = map[rune][2]rune{
	0x0622: {0xFEF5, 0xFEF6},
	0x0623: {0xFEF7, 0xFEF8},
	0x0625: {0xFEF9, 0xFEFA},
	0x0627: {0xFEFB, 0xFEFC},
}

// isMark reports Arabic combining marks (harakat, superscript alef). The PDF
// engine cannot position marks over letters, so they are dropped; invoices
// are written without vowel marks anyway.
func isMark(r rune) bool {
	return (r >= 0x064B && r <= 0x065F) || r == 0x0670 || (r >= 0x06D6 && r <= 0x06ED)
}

func joinOf(r rune) joinType {
	if f, ok := letters[r]; ok {
		return f.join
	}
	return joinNone
}

// joinsForward reports whether a letter connects to the letter after it.
func joinsForward(j joinType) bool { return j == joinDual || j == joinCause }

// joinsBackward reports whether a letter connects to the letter before it.
func joinsBackward(j joinType) bool { return j == joinDual || j == joinRight || j == joinCause }

// Shape replaces Arabic letters with their contextual presentation forms.
// The result is still in logical order.
func Shape(s string) string {
	if !HasArabic(s) {
		return s
	}
	src := make([]rune, 0, len(s))
	for _, r := range s {
		if !isMark(r) {
			src = append(src, r)
		}
	}
	out := make([]rune, 0, len(src))
	for i := 0; i < len(src); i++ {
		r := src[i]
		f, ok := letters[r]
		if !ok {
			out = append(out, r)
			continue
		}
		prevJoins := i > 0 && joinsForward(joinOf(src[i-1])) && joinsBackward(f.join)
		// Lam followed by alef becomes one ligature, which joins backward only.
		if r == 0x0644 && i+1 < len(src) {
			if lig, ok := lamAlef[src[i+1]]; ok {
				if prevJoins {
					out = append(out, lig[1])
				} else {
					out = append(out, lig[0])
				}
				i++
				continue
			}
		}
		nextJoins := i+1 < len(src) && joinsForward(f.join) && joinsBackward(joinOf(src[i+1]))
		switch {
		case prevJoins && nextJoins:
			out = append(out, f.med)
		case prevJoins:
			out = append(out, f.fin)
		case nextJoins:
			out = append(out, f.ini)
		default:
			out = append(out, f.iso)
		}
	}
	return string(out)
}

// HasArabic reports whether s contains any Arabic-script rune.
func HasArabic(s string) bool {
	for _, r := range s {
		if isRTL(r) {
			return true
		}
	}
	return false
}

func isRTL(r rune) bool {
	return (r >= 0x0590 && r <= 0x08FF) || (r >= 0xFB1D && r <= 0xFDFF) || (r >= 0xFE70 && r <= 0xFEFF)
}

// Bidi classes, reduced to what invoices contain.
type class uint8

const (
	clsL  class = iota // strong left-to-right
	clsR               // strong right-to-left (Hebrew, Arabic)
	clsEN              // digit (European or Arabic-Indic)
	clsES              // + -  (number sign / separator)
	clsCS              // , . : /  (common number separator)
	clsET              // % and currency signs (number terminator)
	clsWS              // whitespace
	clsON              // other neutral
)

func classify(r rune) class {
	switch {
	case isRTL(r) && !(r >= 0x0660 && r <= 0x0669) && !(r >= 0x06F0 && r <= 0x06F9):
		if r == 0x060C { // Arabic comma
			return clsCS
		}
		return clsR
	case (r >= '0' && r <= '9') || (r >= 0x0660 && r <= 0x0669) || (r >= 0x06F0 && r <= 0x06F9):
		return clsEN
	case r == '+' || r == '-':
		return clsES
	case r == ',' || r == '.' || r == ':' || r == '/' || r == 0x00A0:
		return clsCS
	case r == '%' || r == '#' || r == '$' || r == 0x066A || unicode.Is(unicode.Sc, r):
		return clsET
	case unicode.IsSpace(r):
		return clsWS
	case unicode.IsLetter(r) || unicode.IsMark(r):
		return clsL
	default:
		return clsON
	}
}

var mirror = map[rune]rune{'(': ')', ')': '(', '[': ']', ']': '[', '{': '}', '}': '{', '<': '>', '>': '<', '«': '»', '»': '«'}

// Visual shapes s and returns it in visual (left-to-right drawing) order. The
// paragraph direction follows the first strong character, as in the Unicode
// bidi algorithm (rule P2), so "رقم الفاتورة: 12" is laid out right to left
// and "Invoice No. / رقم الفاتورة" left to right. Text without Arabic is
// returned unchanged. Lines are handled independently.
func Visual(s string) string {
	if !HasArabic(s) {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, ln := range lines {
		lines[i] = visualLine(Shape(ln))
	}
	return strings.Join(lines, "\n")
}

// IsRTLParagraph reports whether the first strong character of s is
// right-to-left, i.e. whether s should be right-aligned when printed alone.
func IsRTLParagraph(s string) bool {
	for _, r := range s {
		switch classify(r) {
		case clsR:
			return true
		case clsL:
			return false
		}
	}
	return false
}

func visualLine(s string) string {
	runes := []rune(s)
	n := len(runes)
	if n == 0 {
		return s
	}
	base := 0
	if IsRTLParagraph(s) {
		base = 1
	}
	types := make([]class, n)
	for i, r := range runes {
		types[i] = classify(r)
	}

	// W4: a single separator between two digits joins the number.
	for i := 1; i+1 < n; i++ {
		if types[i-1] == clsEN && types[i+1] == clsEN && (types[i] == clsCS || types[i] == clsES) {
			types[i] = clsEN
		}
	}
	// W5: terminators (%, currency) touching a number belong to it.
	for i := 0; i < n; i++ {
		if types[i] != clsET {
			continue
		}
		j := i
		for j < n && types[j] == clsET {
			j++
		}
		if (i > 0 && types[i-1] == clsEN) || (j < n && types[j] == clsEN) {
			for k := i; k < j; k++ {
				types[k] = clsEN
			}
		}
		i = j - 1
	}
	// W6: remaining separators and terminators are neutral.
	for i := range types {
		switch types[i] {
		case clsES, clsCS, clsET:
			types[i] = clsON
		}
	}
	// W7: digits after a left-to-right letter (or at the start of an LTR
	// paragraph) are left-to-right text.
	prevStrong := clsL
	if base == 1 {
		prevStrong = clsR
	}
	for i := range types {
		switch types[i] {
		case clsL, clsR:
			prevStrong = types[i]
		case clsEN:
			if prevStrong == clsL {
				types[i] = clsL
			}
		}
	}
	// N1/N2: neutrals between two runs of the same direction take it
	// (digits count as right-to-left here); otherwise the paragraph's.
	strongDir := func(c class) class {
		if c == clsEN {
			return clsR
		}
		return c
	}
	baseCls := clsL
	if base == 1 {
		baseCls = clsR
	}
	for i := 0; i < n; i++ {
		if types[i] != clsWS && types[i] != clsON {
			continue
		}
		j := i
		for j < n && (types[j] == clsWS || types[j] == clsON) {
			j++
		}
		before, after := baseCls, baseCls
		if i > 0 {
			before = strongDir(types[i-1])
		}
		if j < n {
			after = strongDir(types[j])
		}
		dir := baseCls
		if before == after {
			dir = before
		}
		for k := i; k < j; k++ {
			types[k] = dir
		}
		i = j - 1
	}
	// I1/I2: embedding levels.
	levels := make([]int, n)
	for i, t := range types {
		lvl := base
		if base == 0 {
			switch t {
			case clsR:
				lvl = 1
			case clsEN:
				lvl = 2
			}
		} else if t == clsL || t == clsEN {
			lvl = 2
		}
		levels[i] = lvl
	}
	// L1: trailing whitespace takes the paragraph level.
	for i := n - 1; i >= 0 && unicode.IsSpace(runes[i]); i-- {
		levels[i] = base
	}
	// L4: mirror brackets drawn right to left.
	for i, r := range runes {
		if levels[i]%2 == 1 {
			if m, ok := mirror[r]; ok {
				runes[i] = m
			}
		}
	}
	// L2: reverse every run at or above each level, highest first.
	maxLvl := 0
	for _, l := range levels {
		if l > maxLvl {
			maxLvl = l
		}
	}
	for lvl := maxLvl; lvl >= 1; lvl-- {
		for i := 0; i < n; i++ {
			if levels[i] < lvl {
				continue
			}
			j := i
			for j < n && levels[j] >= lvl {
				j++
			}
			for a, b := i, j-1; a < b; a, b = a+1, b-1 {
				runes[a], runes[b] = runes[b], runes[a]
				levels[a], levels[b] = levels[b], levels[a]
			}
			i = j
		}
	}
	return string(runes)
}
