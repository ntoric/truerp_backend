package controllers

import (
	"net/http"
	"testing"
	"time"
	"truerp/models"

	"github.com/google/uuid"
)

// seedGCCPeriod creates one period of VAT activity:
//
//	sales:     standard 1000, zero-rated 200, export 300, exempt 100,
//	           domestic reverse-charge sale 500 (buyer self-accounts)
//	purchases: standard 400, reverse-charge import of services 1000
func seedGCCPeriod(t *testing.T, country, vatNumber string) (uuid.UUID, VATReturn) {
	t.Helper()
	db, userID := setupTaxTestDB(t)
	if rec := saveTaxSettings(t, userID, map[string]any{"regime": "vat", "country": country, "vat_number": vatNumber}); rec.Code != http.StatusOK {
		t.Fatalf("settings: %s", rec.Body.String())
	}
	party := mustParty(t, db, userID, models.Party{Name: "Customer"})
	vendor := mustParty(t, db, userID, models.Party{Name: "Supplier", PartyType: "vendor"})
	line := func(price float64, cat string) map[string]any {
		return map[string]any{"description": "Item " + cat, "quantity": 1, "unit_price": price, "tax_category": cat}
	}
	createInvoiceForTest(t, userID, map[string]any{"party_id": party.ID, "items": []map[string]any{
		line(1000, "standard"), line(200, "zero_rated"), line(300, "export"), line(100, "exempt"),
	}})
	createInvoiceForTest(t, userID, map[string]any{"party_id": party.ID, "reverse_charge": true, "items": []map[string]any{line(500, "standard")}})
	bill := func(reverse bool, price float64) {
		rec := taxRequest(t, userID, http.MethodPost, "/api/v1/purchase/bills", map[string]any{
			"party_id": vendor.ID, "bill_number": uuid.NewString()[:8], "bill_date": time.Now().UTC().Format(time.RFC3339),
			"status": "unpaid", "reverse_charge": reverse, "total_amount": price,
			"items": []map[string]any{{"description": "Stock", "quantity": 1, "unit_price": price}},
		}, CreatePurchaseBill)
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("bill: %s", rec.Body.String())
		}
	}
	bill(false, 400)
	bill(true, 1000)
	start := time.Now().UTC().AddDate(0, 0, -1)
	return userID, computeVATReturn(userID, loadTaxSettings(userID), start, start.AddDate(0, 0, 3))
}

func checkBoxes(t *testing.T, r VATReturn, want map[string][2]float64) {
	t.Helper()
	got := map[string]VATReturnBox{}
	for _, b := range append(append(r.Sales, r.Expenses...), r.Summary...) {
		if _, dup := got[b.Box]; !dup {
			got[b.Box] = b
		}
	}
	for box, w := range want {
		b, ok := got[box]
		if !ok {
			t.Errorf("%s: box %s missing", r.Form, box)
			continue
		}
		if !approx(b.Amount, w[0]) || !approx(b.VAT, w[1]) {
			t.Errorf("%s box %s (%s) = %v / %v, want %v / %v", r.Form, box, b.Label, b.Amount, b.VAT, w[0], w[1])
		}
	}
}

func TestKSAVATReturn(t *testing.T) {
	_, r := seedGCCPeriod(t, "SA", "300000000000003")
	if r.Form != "ZATCA VAT return" || r.Currency != "SAR" {
		t.Fatalf("form %q currency %q", r.Form, r.Currency)
	}
	checkBoxes(t, r, map[string][2]float64{
		"1": {1500, 150}, // 1000 @15% + 500 reverse-charge sale (no VAT)
		"3": {200, 0}, "4": {300, 0}, "5": {100, 0},
		"6":  {2100, 150},
		"7":  {400, 60},
		"9":  {1000, 150}, // self-assessed, due and recoverable
		"12": {1400, 210},
		"13": {0, 90}, "16": {0, 90},
	})
	if !approx(r.DueTax, 300) || !approx(r.RecoverableTax, 210) || !approx(r.Payable, 90) {
		t.Fatalf("net: due %v recoverable %v payable %v", r.DueTax, r.RecoverableTax, r.Payable)
	}
}

func TestBahrainVATReturn(t *testing.T) {
	_, r := seedGCCPeriod(t, "BH", "200000000000001")
	if r.Currency != "BHD" {
		t.Fatalf("currency %q", r.Currency)
	}
	checkBoxes(t, r, map[string][2]float64{
		"1": {1000, 100},
		"3": {500, 0}, // domestic reverse-charge sale has its own box
		"4": {200, 0}, "5": {300, 0}, "6": {100, 0},
		"7":  {2100, 100},
		"8":  {400, 40},
		"10": {1000, 100},
		"13": {1400, 140},
		"17": {0, 60},
	})
}

func TestOmanVATReturn(t *testing.T) {
	_, r := seedGCCPeriod(t, "OM", "OM1234567890")
	if r.Currency != "OMR" {
		t.Fatalf("currency %q", r.Currency)
	}
	checkBoxes(t, r, map[string][2]float64{
		"1(a)": {1000, 50},
		"1(b)": {200, 0},
		"1(c)": {100, 0},
		"1(d)": {500, 0},
		"2(b)": {1000, 50},
		"3(a)": {300, 0},
		"5(a)": {0, 100},
		"6(e)": {1400, 70},
		"7(c)": {0, 30},
	})
}
