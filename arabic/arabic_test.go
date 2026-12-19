package arabic

import (
	"testing"
)

func runes(rs ...rune) string { return string(rs) }

func TestShapeContextualForms(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		// ف(initial) ا(final) ت(initial) و(final) ر(isolated) ة(isolated)
		{"faatura", "فاتورة", runes(0xFED3, 0xFE8E, 0xFE97, 0xFEEE, 0xFEAD, 0xFE93)},
		// lam-alef becomes one ligature; meem after alef starts again (isolated)
		{"salaam", "السلام", runes(0xFE8D, 0xFEDF, 0xFEB4, 0xFEFC, 0xFEE1)},
		{"lam-alef alone", "لا", runes(0xFEFB)},
		// ب(initial) ن(medial) ك(final)
		{"bank", "بنك", runes(0xFE91, 0xFEE8, 0xFEDA)},
		{"harakat dropped", "بَنْك", runes(0xFE91, 0xFEE8, 0xFEDA)},
		{"latin untouched", "Invoice 12", "Invoice 12"},
	}
	for _, c := range cases {
		if got := Shape(c.in); got != c.want {
			t.Errorf("%s: Shape(%q) = %U, want %U", c.name, c.in, []rune(got), []rune(c.want))
		}
	}
}

func TestVisualOrdering(t *testing.T) {
	faatura := runes(0xFE93, 0xFEAD, 0xFEEE, 0xFE97, 0xFE8E, 0xFED3) // فاتورة, drawn right to left
	cases := []struct {
		name, in, want string
	}{
		{"pure arabic reversed", "فاتورة", faatura},
		{"latin unchanged", "Total: AED 105.00", "Total: AED 105.00"},
		// English first: the Arabic word is reversed in place.
		{"english then arabic", "Invoice فاتورة", "Invoice " + faatura},
		// Arabic paragraph with a number: digits keep their order and sit on
		// the left (end of the right-to-left line).
		{"arabic then number", "فاتورة 105.50", "105.50 " + faatura},
		{"percent stays with number", "فاتورة 15%", "15% " + faatura},
		// Brackets in right-to-left text are mirrored.
		{"mirrored brackets", "(فاتورة)", "(" + faatura + ")"},
		{"two lines independent", "فاتورة\nTAX", faatura + "\nTAX"},
	}
	for _, c := range cases {
		if got := Visual(c.in); got != c.want {
			t.Errorf("%s: Visual(%q) = %q (%U), want %q", c.name, c.in, got, []rune(got), c.want)
		}
	}
}

func TestVisualArabicWithLatinRun(t *testing.T) {
	// "شركة ABC للتجارة" — Arabic paragraph containing a Latin brand: the
	// brand keeps its own order, the Arabic words swap sides.
	got := Visual("شركة ABC للتجارة")
	want := Visual("للتجارة") + " ABC " + Visual("شركة")
	if got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
}

func TestIsRTLParagraph(t *testing.T) {
	if !IsRTLParagraph("  123 فاتورة") {
		t.Error("expected RTL for arabic-first text")
	}
	if IsRTLParagraph("Invoice فاتورة") {
		t.Error("expected LTR for latin-first text")
	}
}

func TestFontsEmbedded(t *testing.T) {
	if len(FontRegular) < 100_000 || len(FontBold) < 100_000 {
		t.Fatalf("embedded fonts missing: %d / %d bytes", len(FontRegular), len(FontBold))
	}
}
