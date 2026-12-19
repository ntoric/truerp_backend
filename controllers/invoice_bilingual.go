package controllers

import (
	"html"
	"strings"
	"truerp/arabic"
	"truerp/models"

	"github.com/go-pdf/fpdf"
)

// invoiceArabicLabels holds the Arabic for every fixed label printed on a
// bilingual invoice, keyed by its English text. Vowel marks are left out:
// invoices are written without them, and the PDF engine cannot place them.
var invoiceArabicLabels = map[string]string{
	// Headings
	"TAX INVOICE":            "فاتورة ضريبية",
	"EXPORT INVOICE":         "فاتورة تصدير",
	"BILL OF SUPPLY":         "فاتورة توريد",
	"INVOICE":                "فاتورة",
	"ORIGINAL FOR RECIPIENT": "أصل للمستلم",
	"BILL TO":                "فاتورة إلى",
	"SHIP TO":                "الشحن إلى",
	"BANK DETAILS":           "تفاصيل البنك",
	"PAYMENT QR CODE":        "رمز الدفع",
	"E-INVOICE QR CODE":      "رمز الفاتورة الإلكترونية",
	"TERMS AND CONDITIONS":   "الشروط والأحكام",
	"LOYALTY POINTS":         "نقاط الولاء",
	"LOYALTY CASHBACK":       "الاسترداد النقدي",
	"AUTHORISED SIGNATORY":   "المفوض بالتوقيع",
	// Seller / buyer details
	"Invoice No.":      "رقم الفاتورة",
	"Invoice Date":     "تاريخ الفاتورة",
	"Due Date":         "تاريخ الاستحقاق",
	"TRN":              "الرقم الضريبي",
	"VAT No.":          "الرقم الضريبي",
	"VATIN":            "الرقم الضريبي",
	"VAT Account No.":  "الرقم الضريبي",
	"Email":            "البريد الإلكتروني",
	"MOBILE":           "الجوال",
	"Place of Supply":  "مكان التوريد",
	"Reverse Charge":   "الاحتساب العكسي",
	"Original Inv":     "الفاتورة الأصلية",
	"Original Invoice": "الفاتورة الأصلية",
	"Name":             "الاسم",
	"Account No":       "رقم الحساب",
	"Bank":             "البنك",
	"Payment":          "الدفع",
	"Yes":              "نعم",
	"No":               "لا",
	// Item table
	"ITEMS":    "الصنف",
	"HSN/SAC":  "الرمز",
	"QTY.":     "الكمية",
	"MRP":      "سعر التجزئة",
	"RATE":     "السعر",
	"GROSS":    "الإجمالي",
	"DISC%":    "خصم %",
	"TAXABLE":  "قبل الضريبة",
	"VAT%":     "النسبة",
	"VAT":      "الضريبة",
	"AMOUNT":   "المبلغ",
	"SUBTOTAL": "المجموع الفرعي",
	// Totals
	"Discount":                "الخصم",
	"Total excl. VAT":         "الإجمالي قبل الضريبة",
	"Loyalty Discount":        "خصم الولاء",
	"Loyalty Cashback":        "الاسترداد النقدي",
	"Round Off":               "التقريب",
	"Total Amount":            "المبلغ الإجمالي",
	"Received Amount":         "المبلغ المستلم",
	"Balance":                 "الرصيد المستحق",
	"Previous Balance":        "الرصيد السابق",
	"Current Balance":         "الرصيد الحالي",
	"Total Amount (in words)": "المبلغ الإجمالي كتابة",
}

// arabicLabel returns the Arabic for an English label. VAT rate labels such
// as "VAT (5%)" are matched on their stem so the rate is kept.
func arabicLabel(en string) string {
	if ar, ok := invoiceArabicLabels[en]; ok {
		return ar
	}
	if strings.HasPrefix(en, "VAT (") && strings.HasSuffix(en, ")") {
		return "ضريبة القيمة المضافة " + strings.TrimPrefix(en, "VAT ")
	}
	if strings.HasPrefix(en, "Loyalty Discount (") {
		return invoiceArabicLabels["Loyalty Discount"]
	}
	return ""
}

// invoiceIsBilingual decides whether an invoice prints English and Arabic.
// "auto" turns it on where Arabic is required on tax invoices (Saudi
// Arabia, ZATCA); every other store stays English unless it opts in.
func invoiceIsBilingual(custom models.InvoiceTemplateCustomization, tv invoiceTaxView) bool {
	switch custom.InvoiceLanguage {
	case models.InvoiceLanguageBilingual:
		return true
	case models.InvoiceLanguageEnglish:
		return false
	}
	return tv.IsVAT && strings.EqualFold(tv.Country, "SA")
}

// biHTML renders a label for the HTML invoice: English alone, or English
// with the Arabic beside it (sep " ") or under it (sep "<br>"). The browser
// does the Arabic shaping.
func biHTML(en string, bilingual bool, sep string) string {
	out := html.EscapeString(en)
	if !bilingual {
		return out
	}
	if ar := arabicLabel(en); ar != "" {
		out += sep + `<span class="ar" dir="rtl" lang="ar">` + html.EscapeString(ar) + `</span>`
	}
	return out
}

// pdfFontArabic is the family name the embedded Arabic-capable font is
// registered under.
const pdfFontArabic = "DejaVuAr"

// invoicePDFText draws invoice text with fpdf. In English mode it behaves
// exactly like the original renderer (core Arial, Latin-1). In bilingual
// mode every string goes through the Arabic shaper and bidi reordering, and
// an embedded Unicode font is used for the whole document.
type invoicePDFText struct {
	pdf       *fpdf.Fpdf
	bilingual bool
}

func newInvoicePDFText(pdf *fpdf.Fpdf, bilingual bool) *invoicePDFText {
	t := &invoicePDFText{pdf: pdf, bilingual: bilingual}
	if bilingual {
		pdf.AddUTF8FontFromBytes(pdfFontArabic, "", arabic.FontRegular)
		pdf.AddUTF8FontFromBytes(pdfFontArabic, "B", arabic.FontBold)
		if pdf.Err() {
			// Fall back to English rather than failing the whole document.
			pdf.ClearError()
			t.bilingual = false
		}
	}
	return t
}

// font selects the document font; italics fall back to upright in bilingual
// mode, where only regular and bold are embedded.
func (t *invoicePDFText) font(style string, size float64) {
	if !t.bilingual {
		t.pdf.SetFont("Arial", style, size)
		return
	}
	style = strings.ReplaceAll(strings.ToUpper(style), "I", "")
	t.pdf.SetFont(pdfFontArabic, style, size)
}

// s prepares one piece of text for drawing.
func (t *invoicePDFText) s(str string) string {
	if !t.bilingual {
		return sanitizePDFText(str)
	}
	return arabic.Visual(str)
}

// ar is the drawable Arabic for an English label ("" in English mode).
func (t *invoicePDFText) ar(en string) string {
	if !t.bilingual {
		return ""
	}
	return arabic.Visual(arabicLabel(en))
}

// bi is an inline bilingual label: "Invoice No. رقم الفاتورة". Each half is
// reordered on its own so the halves stay in drawing order.
func (t *invoicePDFText) bi(en string) string {
	if a := t.ar(en); a != "" {
		return t.s(en) + "  " + a
	}
	return t.s(en)
}

// kv is "label: value" with a bilingual label; the value is reordered on
// its own so a numeric value is never pulled into the Arabic run.
func (t *invoicePDFText) kv(label, value string) string {
	return t.bi(label) + ": " + t.s(value)
}

// multi is MultiCell. In bilingual mode text is wrapped in logical order and
// each line reordered afterwards, so wrapped Arabic reads top to bottom.
func (t *invoicePDFText) multi(w, h float64, str, align string) {
	if !t.bilingual {
		t.pdf.MultiCell(w, h, sanitizePDFText(str), "", align, false)
		return
	}
	pdf := t.pdf
	x := pdf.GetX()
	if w == 0 {
		pageW, _ := pdf.GetPageSize()
		_, _, rightM, _ := pdf.GetMargins()
		w = pageW - rightM - x
	}
	for _, line := range t.wrap(str, w-2*pdf.GetCellMargin()) {
		pdf.SetX(x)
		pdf.CellFormat(w, h, line, "", 2, align, false, 0, "")
	}
	leftM, _, _, _ := pdf.GetMargins()
	pdf.SetX(leftM)
}

// wrap splits logical text into drawable lines no wider than maxW.
func (t *invoicePDFText) wrap(str string, maxW float64) []string {
	width := func(s string) float64 { return t.pdf.GetStringWidth(arabic.Visual(s)) }
	var out []string
	for _, para := range strings.Split(strings.ReplaceAll(str, "\r", ""), "\n") {
		words := strings.Fields(para)
		if len(words) == 0 {
			out = append(out, "")
			continue
		}
		cur := ""
		for _, word := range words {
			cand := word
			if cur != "" {
				cand = cur + " " + word
			}
			if cur == "" || width(cand) <= maxW {
				cur = cand
				continue
			}
			out = append(out, arabic.Visual(cur))
			cur = word
		}
		out = append(out, arabic.Visual(cur))
	}
	return out
}

// truncate shortens text to fit w millimetres, adding "..." at its logical
// end (the left edge for Arabic).
func (t *invoicePDFText) truncate(str string, w float64) string {
	if !t.bilingual {
		return truncateToWidthPDF(t.pdf, str, w)
	}
	if t.pdf.GetStringWidth(arabic.Visual(str)) <= w {
		return arabic.Visual(str)
	}
	rs := []rune(str)
	for len(rs) > 0 {
		rs = rs[:len(rs)-1]
		cand := strings.TrimSpace(string(rs)) + "..."
		if t.pdf.GetStringWidth(arabic.Visual(cand)) <= w {
			return arabic.Visual(cand)
		}
	}
	return ""
}

// arabicCurrencyUnits names each currency's major and minor unit in Arabic
// for the amount in words, with minor units per major unit.
var arabicCurrencyUnits = map[string]struct {
	major, minor string
	per          int64
}{
	"SAR": {"ريال سعودي", "هللة", 100},
	"AED": {"درهم إماراتي", "فلس", 100},
	"OMR": {"ريال عماني", "بيسة", 1000},
	"BHD": {"دينار بحريني", "فلس", 1000},
	"INR": {"روبية هندية", "بيسة", 100},
}

// wordsArabic is the total in Arabic words for the document's currency:
// "فقط ألف ومائة وخمسون ريال سعودي لا غير".
func (v invoiceTaxView) wordsArabic(amount float64) string {
	u, ok := arabicCurrencyUnits[strings.ToUpper(v.Currency)]
	if !ok {
		u = arabicCurrencyUnits["INR"]
		if v.IsVAT {
			u.major, u.minor = v.Currency, ""
		}
	}
	return arabic.AmountWords(amount, u.per, u.major, u.minor)
}
