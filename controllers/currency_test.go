package controllers

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"
	"truerp/models"

	"github.com/gin-gonic/gin"
)

func TestMoneyINRMatchesLegacyStrings(t *testing.T) {
	m := moneyForCurrency("")
	for _, v := range []float64{0, 12.5, 1234567.891, -500} {
		if got, want := m.Text(v), fmt.Sprintf("₹%.2f", v); got != want {
			t.Errorf("Text(%v) = %q, want legacy %q", v, got, want)
		}
		if got, want := m.PDF(v), fmt.Sprintf("Rs. %.2f", v); got != want {
			t.Errorf("PDF(%v) = %q, want legacy %q", v, got, want)
		}
		if got, want := m.Grouped(v), formatINRAmount(v); got != want {
			t.Errorf("Grouped(%v) = %q, want legacy %q", v, got, want)
		}
	}
	if localizeRupee(m, "₹100") != "₹100" {
		t.Error("INR text must be left untouched")
	}
}

func TestMoneyGCCFormats(t *testing.T) {
	aed := moneyForCurrency("AED")
	if got := aed.GroupedText(1234567.5); got != "AED 1,234,567.50" {
		t.Errorf("AED grouped = %q", got)
	}
	if got := aed.Text(-12); got != "AED -12.00" {
		t.Errorf("AED text = %q", got)
	}
	if got := aed.PDF(5); got != "AED 5.00" {
		t.Errorf("AED pdf = %q", got)
	}
	if got := moneyForCurrency("OMR").Grouped(1234.5678); got != "1,234.568" {
		t.Errorf("OMR uses 3 decimals: %q", got)
	}
	if got := localizeRupee(aed, "points per ₹100"); got != "points per AED 100" {
		t.Errorf("localizeRupee = %q", got)
	}
	if label, _ := partyTaxID(aed, "27ABCDE1234F1Z5", "100123456700003"); label != "TRN" {
		t.Errorf("AED party id label = %q", label)
	}
	if label, v := partyTaxID(inrMoney, "27ABCDE1234F1Z5", "x"); label != "GSTIN" || v != "27ABCDE1234F1Z5" {
		t.Errorf("INR party id = %q %q", label, v)
	}
}

func TestMoneyForUserFollowsTaxSettingsAndCacheResets(t *testing.T) {
	_, userID := setupTaxTestDB(t)
	if m := moneyForUser(userID); !m.isINR() {
		t.Fatalf("tax-free business must be INR, got %s", m.Currency)
	}
	// Saving settings must invalidate the cached INR value immediately.
	saveTaxSettings(t, userID, map[string]any{"regime": "vat", "country": "AE", "vat_number": "100123456700003", "region": "DXB"})
	if m := moneyForUser(userID); m.Currency != "AED" {
		t.Fatalf("after enabling UAE VAT currency = %q, want AED", m.Currency)
	}
}

// End to end: a UAE business's documents and messages carry AED, not ₹.
func TestUAEBusinessDocumentsUseAED(t *testing.T) {
	db, userID := setupTaxTestDB(t)
	saveTaxSettings(t, userID, map[string]any{"regime": "vat", "country": "AE", "vat_number": "100123456700003", "region": "DXB"})
	party := mustParty(t, db, userID, models.Party{Name: "Gulf Retail", TRN: "100987654300003"})

	// Quotation print view.
	rec := taxRequest(t, userID, http.MethodPost, "/api/v1/quotations", map[string]any{
		"party_id": party.ID, "date": time.Now().UTC().Format(time.RFC3339),
		"items": []map[string]any{{"description": "Chair", "quantity": 2, "unit_price": 100}},
	}, CreateQuotation)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("quotation: %d %s", rec.Code, rec.Body.String())
	}
	var q models.Quotation
	db.Where("user_id = ?", userID).First(&q)
	pdf := taxRequest(t, userID, http.MethodGet, "/", nil, GenerateQuotationPDF, gin.Param{Key: "id", Value: q.ID.String()})
	assertAED(t, "quotation", pdf.Body.String(), "AED 210.00")

	// Purchase bill print view (vendor TRN instead of GSTIN).
	vendor := mustParty(t, db, userID, models.Party{Name: "Supplier", PartyType: "vendor", TRN: "100555555500003"})
	rec = taxRequest(t, userID, http.MethodPost, "/api/v1/purchase/bills", map[string]any{
		"party_id": vendor.ID, "bill_number": "PB-9", "bill_date": time.Now().UTC().Format(time.RFC3339),
		"status": "unpaid", "total_amount": 105,
		"items": []map[string]any{{"description": "Stock", "quantity": 1, "unit_price": 100}},
	}, CreatePurchaseBill)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("bill: %s", rec.Body.String())
	}
	var bill models.PurchaseBill
	db.Where("user_id = ?", userID).First(&bill)
	billHTML := taxRequest(t, userID, http.MethodGet, "/", nil, GeneratePurchaseBillPDF, gin.Param{Key: "id", Value: bill.ID.String()}).Body.String()
	assertAED(t, "purchase bill", billHTML, "AED 105.00")
	if !strings.Contains(billHTML, "TRN: 100555555500003") || strings.Contains(billHTML, "GSTIN") {
		t.Error("purchase bill must show the vendor TRN, not GSTIN")
	}

	// Telegram caption and statement message (including a template saved with ₹).
	inv := models.Invoice{UserID: userID, InvoiceNumber: "INV-1", Date: time.Now(), TotalAmount: 1050, AmountPaid: 50, Currency: "AED"}
	assertAED(t, "telegram caption", telegramInvoiceCaption(userID, inv), "Balance due: AED 1,000.00")
	msg := renderTelegramStatementMessage("Due: ₹{closing_balance}", map[string]string{"currency": "AED ", "closing_balance": "1,000.00"})
	if msg != "Due: AED 1,000.00" {
		t.Errorf("saved ₹ template = %q", msg)
	}

	// Barcode label.
	label := buildProductLabelHTML(productLabelData{Name: "Pen", SalePrice: 5, MRP: 6, Money: moneyForUser(userID)}, getBarcodeLabelSize("2inch"), false)
	assertAED(t, "barcode label", label, "RRP: AED 6.00")
}

func assertAED(t *testing.T, what, out, want string) {
	t.Helper()
	if !strings.Contains(out, want) {
		t.Errorf("%s missing %q", what, want)
	}
	if strings.Contains(out, "₹") || strings.Contains(out, "Rs.") {
		t.Errorf("%s still shows rupees", what)
	}
}
