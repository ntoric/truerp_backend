package controllers

import (
	"bytes"
	"os"
	"strings"
	"testing"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/google/uuid"
)

func saudiVATInvoice(userID uuid.UUID) models.Invoice {
	return models.Invoice{
		UserID:        userID,
		InvoiceNumber: "INV-1042",
		InvoiceType:   "tax_invoice",
		TaxRegime:     "vat",
		Currency:      "SAR",
		Date:          time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC),
		Status:        "paid",
		SubTotal:      1150,
		TaxTotal:      150,
		TotalAmount:   1150,
		AmountPaid:    1150,
		Party: models.Party{
			Name:    "شركة الأمل للتجارة",
			Address: "طريق الملك فهد، حي العليا",
			City:    "الرياض",
			TRN:     "310123456700003",
		},
		Items: []models.InvoiceItem{
			{Description: "قهوة عربية 500 جرام", Quantity: 4, Unit: "PCS", UnitPrice: 150, TaxRate: 15, TaxAmount: 90, Total: 690},
			{Description: "Dates Premium Box (تمر)", Quantity: 2, Unit: "BOX", UnitPrice: 200, TaxRate: 15, TaxAmount: 60, Total: 460},
		},
	}
}

func saveInvoiceLanguage(t *testing.T, userID uuid.UUID, lang string) {
	t.Helper()
	custom := utils.DefaultInvoiceTemplateCustomization()
	custom.InvoiceLanguage = lang
	utils.DB.Where("user_id = ?", userID).Delete(&models.InvoiceSettings{})
	if err := utils.DB.Create(&models.InvoiceSettings{ID: uuid.New(), UserID: userID, Template: "classic",
		ShowBankDetails: true, ShowTerms: true, Customization: utils.EncodeInvoiceTemplateCustomization(custom)}).Error; err != nil {
		t.Fatalf("invoice settings: %v", err)
	}
}

// pdfEmbedsArabicFont reports whether the PDF carries the embedded DejaVu
// font, which is only loaded for bilingual invoices.
func pdfEmbedsArabicFont(pdf []byte) bool { return bytes.Contains(pdf, []byte("/FontFile2")) }

func TestBilingualInvoicePDFForSaudiVAT(t *testing.T) {
	db, userID := setupTaxTestDB(t)
	if err := db.Create(&models.TaxSettings{ID: uuid.New(), UserID: userID, Regime: "vat", Country: "SA", VATNumber: "300000000000003"}).Error; err != nil {
		t.Fatalf("tax settings: %v", err)
	}
	biz := &models.Business{Name: "مؤسسة النخيل", Address: "Olaya Street", City: "Riyadh", Phone: "0501234567"}
	invoice := saudiVATInvoice(userID)

	// auto: Saudi VAT invoices print English + Arabic.
	saveInvoiceLanguage(t, userID, models.InvoiceLanguageAuto)
	out, err := buildInvoiceDocumentPDF(invoice, biz, models.PrintSettings{FontSize: 12})
	if err != nil {
		t.Fatalf("bilingual PDF: %v", err)
	}
	if p := os.Getenv("TRUERP_BILINGUAL_PDF_OUT"); p != "" {
		_ = os.WriteFile(p, out, 0o644)
	}
	if !bytes.HasPrefix(out, []byte("%PDF-")) || !pdfEmbedsArabicFont(out) {
		t.Fatalf("expected a PDF with the embedded Arabic font (%d bytes)", len(out))
	}

	// English only when the store opts out.
	saveInvoiceLanguage(t, userID, models.InvoiceLanguageEnglish)
	out, err = buildInvoiceDocumentPDF(invoice, biz, models.PrintSettings{FontSize: 12})
	if err != nil {
		t.Fatalf("english PDF: %v", err)
	}
	if pdfEmbedsArabicFont(out) {
		t.Fatalf("english-only invoice should not embed the Arabic font")
	}
}

func TestInvoiceLanguageResolution(t *testing.T) {
	custom := utils.DefaultInvoiceTemplateCustomization()
	if custom.InvoiceLanguage != models.InvoiceLanguageAuto {
		t.Fatalf("default language = %q, want auto", custom.InvoiceLanguage)
	}
	sa := invoiceTaxView{IsVAT: true, Country: "SA"}
	ae := invoiceTaxView{IsVAT: true, Country: "AE"}
	gst := invoiceTaxView{}
	if !invoiceIsBilingual(custom, sa) || invoiceIsBilingual(custom, ae) || invoiceIsBilingual(custom, gst) {
		t.Fatalf("auto: want bilingual for SA only")
	}
	custom.InvoiceLanguage = models.InvoiceLanguageBilingual
	if !invoiceIsBilingual(custom, ae) {
		t.Fatalf("en_ar should force bilingual for UAE")
	}
	custom.InvoiceLanguage = models.InvoiceLanguageEnglish
	if invoiceIsBilingual(custom, sa) {
		t.Fatalf("en should switch Arabic off even for SA")
	}
	// Settings saved before the option existed, or with junk, mean auto.
	if got := utils.ParseInvoiceTemplateCustomization(`{"invoice_language":"fr"}`).InvoiceLanguage; got != models.InvoiceLanguageAuto {
		t.Fatalf("unknown language parsed as %q", got)
	}
}

func TestInvoiceWordsArabic(t *testing.T) {
	sa := invoiceTaxView{IsVAT: true, Currency: "SAR"}
	if got, want := sa.wordsArabic(1150.5), "فقط ألف ومائة وخمسون ريال سعودي وخمسون هللة لا غير"; got != want {
		t.Fatalf("SAR words = %q, want %q", got, want)
	}
	om := invoiceTaxView{IsVAT: true, Currency: "OMR"}
	if got, want := om.wordsArabic(2.125), "فقط اثنان ريال عماني ومائة وخمسة وعشرون بيسة لا غير"; got != want {
		t.Fatalf("OMR words = %q, want %q", got, want)
	}
}

func TestIndianGSTInvoiceStaysEnglish(t *testing.T) {
	setupTaxTestDB(t)
	out, err := buildInvoiceDocumentPDF(gstTestInvoice(), gstTestBusiness(), models.PrintSettings{})
	if err != nil {
		t.Fatalf("gst PDF: %v", err)
	}
	if pdfEmbedsArabicFont(out) {
		t.Fatalf("GST invoice must not switch to the bilingual layout")
	}
}

func TestBilingualInvoiceHTMLLabels(t *testing.T) {
	custom := utils.DefaultInvoiceTemplateCustomization()
	custom.InvoiceLanguage = models.InvoiceLanguageBilingual
	inv := gstTestInvoice()
	out := InvoicePDFHTMLWithOptions(inv, invoicePDFOptions{
		Business: gstTestBusiness(),
		Settings: models.InvoiceSettings{Customization: utils.EncodeInvoiceTemplateCustomization(custom)},
	})
	for _, want := range []string{"أصل للمستلم", "رقم الفاتورة", "المبلغ الإجمالي", `dir="rtl"`, "فقط ألف ومائة وثمانون روبية هندية لا غير"} {
		if !strings.Contains(out, want) {
			t.Errorf("bilingual HTML missing %q", want)
		}
	}
	custom.InvoiceLanguage = models.InvoiceLanguageEnglish
	out = InvoicePDFHTMLWithOptions(inv, invoicePDFOptions{
		Business: gstTestBusiness(),
		Settings: models.InvoiceSettings{Customization: utils.EncodeInvoiceTemplateCustomization(custom)},
	})
	if strings.Contains(out, "فاتورة") {
		t.Errorf("english HTML should have no Arabic labels")
	}
}
