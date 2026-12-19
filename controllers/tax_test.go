package controllers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func setupTaxTestDB(t *testing.T) (*gorm.DB, uuid.UUID) {
	t.Helper()
	dsn := fmt.Sprintf("file:tax_%s?mode=memory&cache=shared", strings.ReplaceAll(uuid.NewString(), "-", ""))
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := utils.MigrateSchema(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	prev := utils.DB
	utils.DB = db
	t.Cleanup(func() { utils.DB = prev })

	userID := uuid.New()
	if err := db.Create(&models.Business{ID: uuid.New(), UserID: userID, Name: "Acme Trading", StateCode: "27", GSTIN: ""}).Error; err != nil {
		t.Fatalf("business: %v", err)
	}
	return db, userID
}

func taxRequest(t *testing.T, userID uuid.UUID, method, path string, body any, h gin.HandlerFunc, params ...gin.Param) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	var buf bytes.Buffer
	if body != nil {
		_ = json.NewEncoder(&buf).Encode(body)
	}
	c.Request = httptest.NewRequest(method, path, &buf)
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("user_id", userID)
	c.Set("user_name", "Tester")
	c.Params = params
	h(c)
	return rec
}

func mustParty(t *testing.T, db *gorm.DB, userID uuid.UUID, p models.Party) models.Party {
	t.Helper()
	p.ID = uuid.New()
	p.UserID = userID
	if p.PartyType == "" {
		p.PartyType = "customer"
	}
	if err := db.Create(&p).Error; err != nil {
		t.Fatalf("party: %v", err)
	}
	return p
}

func saveTaxSettings(t *testing.T, userID uuid.UUID, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return taxRequest(t, userID, http.MethodPut, "/api/v1/tax/settings", body, UpdateTaxSettings)
}

func createInvoiceForTest(t *testing.T, userID uuid.UUID, body map[string]any) (models.Invoice, *httptest.ResponseRecorder) {
	t.Helper()
	if _, ok := body["date"]; !ok {
		body["date"] = time.Now().UTC().Format(time.RFC3339)
	}
	if _, ok := body["status"]; !ok {
		body["status"] = "sent"
	}
	rec := taxRequest(t, userID, http.MethodPost, "/api/v1/invoices", body, CreateInvoice)
	var inv models.Invoice
	if rec.Code == http.StatusCreated || rec.Code == http.StatusOK {
		var stored models.Invoice
		_ = json.Unmarshal(rec.Body.Bytes(), &inv)
		utils.DB.Preload("Items").First(&stored, "id = ?", inv.ID)
		return stored, rec
	}
	return inv, rec
}

func approx(a, b float64) bool { return math.Abs(a-b) < 0.005 }

func TestDefaultRegimeKeepsTaxFreeBilling(t *testing.T) {
	db, userID := setupTaxTestDB(t)
	party := mustParty(t, db, userID, models.Party{Name: "Walk-in"})

	inv, rec := createInvoiceForTest(t, userID, map[string]any{
		"party_id": party.ID,
		"items":    []map[string]any{{"description": "Soap", "quantity": 2, "unit_price": 50, "tax_rate": 18}},
	})
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if inv.TaxTotal != 0 || inv.Items[0].TaxRate != 0 || !approx(inv.TotalAmount, 100) {
		t.Fatalf("tax-free billing changed: total=%v tax=%v rate=%v", inv.TotalAmount, inv.TaxTotal, inv.Items[0].TaxRate)
	}
	if inv.TaxRegime != "none" {
		t.Fatalf("regime snapshot = %q, want none", inv.TaxRegime)
	}
	if inv.Currency != "INR" {
		t.Fatalf("currency snapshot = %q, want INR (the default)", inv.Currency)
	}
}

func TestTaxSettingsValidation(t *testing.T) {
	_, userID := setupTaxTestDB(t)
	cases := []struct {
		body map[string]any
		want int
	}{
		{map[string]any{"regime": "sales_tax"}, http.StatusBadRequest},
		{map[string]any{"regime": "vat", "country": "AE", "vat_number": "12345", "region": "DXB"}, http.StatusBadRequest},
		{map[string]any{"regime": "vat", "country": "AE", "vat_number": "100123456700003"}, http.StatusBadRequest}, // emirate missing
		{map[string]any{"regime": "vat", "country": "QA", "vat_number": "1"}, http.StatusBadRequest},
		{map[string]any{"regime": "gst", "gst_scheme": "composition", "composition_category": "bakery"}, http.StatusBadRequest},
		{map[string]any{"regime": "vat", "country": "AE", "vat_number": "100 1234 5670 0003", "region": "dxb"}, http.StatusOK},
	}
	for i, tc := range cases {
		if rec := saveTaxSettings(t, userID, tc.body); rec.Code != tc.want {
			t.Fatalf("case %d: got %d want %d: %s", i, rec.Code, tc.want, rec.Body.String())
		}
	}
	s := loadTaxSettings(userID)
	if s.VATNumber != "100123456700003" || s.Region != "DXB" || s.EffectiveFrom == nil {
		t.Fatalf("settings not normalised: %+v", s)
	}
}

func TestUAEVATInvoice(t *testing.T) {
	db, userID := setupTaxTestDB(t)
	if rec := saveTaxSettings(t, userID, map[string]any{"regime": "vat", "country": "AE", "vat_number": "100123456700003", "region": "DXB"}); rec.Code != http.StatusOK {
		t.Fatalf("settings: %s", rec.Body.String())
	}
	party := mustParty(t, db, userID, models.Party{Name: "Gulf Retail LLC", TRN: "100987654300003"})
	medicine := models.Product{ID: uuid.New(), UserID: userID, Name: "Medicine", SKU: uuid.NewString(), TaxCategory: "zero_rated"}
	if err := db.Create(&medicine).Error; err != nil {
		t.Fatal(err)
	}

	inv, rec := createInvoiceForTest(t, userID, map[string]any{
		"party_id":         party.ID,
		"invoice_discount": 40,
		"items": []map[string]any{
			{"description": "Laptop bag", "quantity": 1, "unit_price": 300, "tax_rate": 18}, // GST slab ignored
			{"description": "Medicine", "product_id": medicine.ID, "quantity": 1, "unit_price": 100},
		},
	})
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create: %d %s", rec.Code, rec.Body.String())
	}
	if inv.TaxRegime != "vat" || inv.Currency != "AED" || inv.PlaceOfSupply != "DXB" || inv.InvoiceType != "tax_invoice" {
		t.Fatalf("VAT snapshot wrong: regime=%s cur=%s pos=%s type=%s", inv.TaxRegime, inv.Currency, inv.PlaceOfSupply, inv.InvoiceType)
	}
	// 40 discount apportioned 30/10 -> taxable 270 + 90, VAT 13.50 on 270.
	if !approx(inv.TaxTotal, 13.5) || !approx(inv.TotalAmount, 373.5) {
		t.Fatalf("totals: tax=%v total=%v", inv.TaxTotal, inv.TotalAmount)
	}
	byDesc := map[string]models.InvoiceItem{}
	for _, it := range inv.Items {
		byDesc[it.Description] = it
	}
	if bag := byDesc["Laptop bag"]; bag.TaxRate != 5 || bag.TaxCategory != "standard" || !approx(bag.TaxAmount, 13.5) || bag.CGST != 0 {
		t.Fatalf("standard line: %+v", bag)
	}
	if med := byDesc["Medicine"]; med.TaxCategory != "zero_rated" || med.TaxAmount != 0 {
		t.Fatalf("zero-rated line from product: %+v", med)
	}

	// The printed document is a UAE tax invoice in AED with both TRNs.
	var biz models.Business
	db.Where("user_id = ?", userID).First(&biz)
	inv.Party = party
	html := InvoicePDFHTMLWithOptions(inv, invoicePDFOptions{Business: &biz, Settings: models.InvoiceSettings{}, PrintSettings: models.PrintSettings{}})
	for _, want := range []string{"TAX INVOICE", "TRN: 100123456700003", "AED 373.50", "Total excl. VAT", "Three Hundred Seventy Three UAE Dirhams and Fifty Fils"} {
		if !strings.Contains(html, want) {
			t.Errorf("invoice HTML missing %q", want)
		}
	}
	if strings.Contains(html, "CGST") || strings.Contains(html, "GSTIN") {
		t.Error("VAT invoice must not print GST labels")
	}
}

func TestEditingLegacyInvoiceAfterEnablingVATStaysTaxFree(t *testing.T) {
	db, userID := setupTaxTestDB(t)
	party := mustParty(t, db, userID, models.Party{Name: "Old Customer"})
	inv, rec := createInvoiceForTest(t, userID, map[string]any{
		"party_id": party.ID,
		"items":    []map[string]any{{"description": "Rice", "quantity": 1, "unit_price": 100}},
	})
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create: %s", rec.Body.String())
	}
	saveTaxSettings(t, userID, map[string]any{"regime": "vat", "country": "AE", "vat_number": "100123456700003", "region": "AUH"})

	upd := taxRequest(t, userID, http.MethodPut, "/api/v1/invoices/"+inv.ID.String(), map[string]any{
		"invoice_number": inv.InvoiceNumber, "party_id": party.ID, "date": inv.Date.Format(time.RFC3339), "status": "sent",
		"items": []map[string]any{{"description": "Rice", "quantity": 2, "unit_price": 100}},
	}, UpdateInvoice, gin.Param{Key: "id", Value: inv.ID.String()})
	if upd.Code != http.StatusOK {
		t.Fatalf("update: %d %s", upd.Code, upd.Body.String())
	}
	var stored models.Invoice
	db.First(&stored, "id = ?", inv.ID)
	if stored.TaxTotal != 0 || stored.TaxRegime != "none" || !approx(stored.TotalAmount, 200) {
		t.Fatalf("legacy invoice picked up VAT on edit: regime=%s tax=%v total=%v", stored.TaxRegime, stored.TaxTotal, stored.TotalAmount)
	}
}

func TestGSTRegularInterStateAndComposition(t *testing.T) {
	db, userID := setupTaxTestDB(t)
	saveTaxSettings(t, userID, map[string]any{"regime": "gst", "gst_scheme": "regular"})
	karnataka := mustParty(t, db, userID, models.Party{Name: "Bengaluru Buyer", StateCode: "29"})
	local := mustParty(t, db, userID, models.Party{Name: "Pune Buyer", StateCode: "27"})

	inter, rec := createInvoiceForTest(t, userID, map[string]any{
		"party_id": karnataka.ID,
		"items":    []map[string]any{{"description": "Shirt", "quantity": 1, "unit_price": 1000, "tax_rate": 5}},
	})
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create: %s", rec.Body.String())
	}
	if !inter.IsInterState || !approx(inter.IGSTTotal, 50) || inter.CGSTTotal != 0 || inter.InvoiceType != "tax_invoice" {
		t.Fatalf("inter-state GST: inter=%v igst=%v cgst=%v type=%s", inter.IsInterState, inter.IGSTTotal, inter.CGSTTotal, inter.InvoiceType)
	}
	intra, _ := createInvoiceForTest(t, userID, map[string]any{
		"party_id": local.ID,
		"items":    []map[string]any{{"description": "Shirt", "quantity": 1, "unit_price": 1000, "tax_rate": 18}},
	})
	if !approx(intra.CGSTTotal, 90) || !approx(intra.SGSTTotal, 90) || !approx(intra.TotalAmount, 1180) {
		t.Fatalf("intra-state GST: %+v", intra)
	}

	saveTaxSettings(t, userID, map[string]any{"regime": "gst", "gst_scheme": "composition", "composition_category": "trader"})
	if _, rec := createInvoiceForTest(t, userID, map[string]any{
		"party_id": karnataka.ID,
		"items":    []map[string]any{{"description": "Shirt", "quantity": 1, "unit_price": 100}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("composition inter-state must be refused, got %d", rec.Code)
	}
	bos, _ := createInvoiceForTest(t, userID, map[string]any{
		"party_id": local.ID,
		"items":    []map[string]any{{"description": "Shirt", "quantity": 1, "unit_price": 100, "tax_rate": 18}},
	})
	if bos.InvoiceType != "bill_of_supply" || bos.TaxTotal != 0 {
		t.Fatalf("composition must issue a tax-free bill of supply: type=%s tax=%v", bos.InvoiceType, bos.TaxTotal)
	}
}

func TestUAEVATReturn(t *testing.T) {
	db, userID := setupTaxTestDB(t)
	saveTaxSettings(t, userID, map[string]any{"regime": "vat", "country": "AE", "vat_number": "100123456700003", "region": "DXB"})
	party := mustParty(t, db, userID, models.Party{Name: "Customer"})
	vendor := mustParty(t, db, userID, models.Party{Name: "Supplier", PartyType: "vendor"})

	// Dubai standard sale 1000 (+50), Sharjah sale 200 (+10), zero-rated export 500,
	// exempt 300; a draft that must be ignored.
	createInvoiceForTest(t, userID, map[string]any{"party_id": party.ID, "items": []map[string]any{{"description": "A", "quantity": 1, "unit_price": 1000}}})
	createInvoiceForTest(t, userID, map[string]any{"party_id": party.ID, "place_of_supply": "SHJ", "items": []map[string]any{{"description": "B", "quantity": 1, "unit_price": 200}}})
	createInvoiceForTest(t, userID, map[string]any{"party_id": party.ID, "items": []map[string]any{
		{"description": "Export", "quantity": 1, "unit_price": 500, "tax_category": "zero_rated"},
		{"description": "Residential rent", "quantity": 1, "unit_price": 300, "tax_category": "exempt"},
	}})
	createInvoiceForTest(t, userID, map[string]any{"party_id": party.ID, "status": "draft", "items": []map[string]any{{"description": "Draft", "quantity": 1, "unit_price": 9999}}})

	// Purchases: standard 400 (+20 recoverable), reverse-charge import 1000 (5% self-assessed).
	bill := func(reverse bool, price float64) {
		rec := taxRequest(t, userID, http.MethodPost, "/api/v1/purchase/bills", map[string]any{
			"party_id": vendor.ID, "bill_number": uuid.NewString()[:8], "bill_date": time.Now().UTC().Format(time.RFC3339),
			"status": "unpaid", "reverse_charge": reverse, "total_amount": price,
			"items": []map[string]any{{"description": "Stock", "quantity": 1, "unit_price": price}},
		}, CreatePurchaseBill)
		if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
			t.Fatalf("bill: %d %s", rec.Code, rec.Body.String())
		}
	}
	bill(false, 400)
	bill(true, 1000)

	start := time.Now().UTC().AddDate(0, 0, -1)
	r := computeVATReturn(userID, loadTaxSettings(userID), start, start.AddDate(0, 0, 3))
	boxes := map[string]VATReturnBox{}
	for _, b := range append(r.Sales, r.Expenses...) {
		boxes[b.Box] = b
	}
	check := func(box string, amount, vat float64) {
		t.Helper()
		if b := boxes[box]; !approx(b.Amount, amount) || !approx(b.VAT, vat) {
			t.Errorf("box %s = %v / %v, want %v / %v", box, b.Amount, b.VAT, amount, vat)
		}
	}
	check("1b", 1000, 50) // Dubai
	check("1c", 200, 10)  // Sharjah
	check("1a", 0, 0)
	check("3", 1000, 50)
	check("4", 500, 0)
	check("5", 300, 0)
	check("8", 3000, 110)
	check("9", 400, 20)
	check("10", 1000, 50)
	check("11", 1400, 70)
	if !approx(r.DueTax, 110) || !approx(r.RecoverableTax, 70) || !approx(r.Payable, 40) || r.Form != "VAT-201" {
		t.Fatalf("return totals: due=%v recoverable=%v payable=%v form=%s", r.DueTax, r.RecoverableTax, r.Payable, r.Form)
	}
}

func TestGSTTaxSummary(t *testing.T) {
	db, userID := setupTaxTestDB(t)
	saveTaxSettings(t, userID, map[string]any{"regime": "gst", "gst_scheme": "regular"})
	local := mustParty(t, db, userID, models.Party{Name: "Pune Buyer", StateCode: "27"})
	vendor := mustParty(t, db, userID, models.Party{Name: "Supplier", PartyType: "vendor"})
	yesterday := time.Now().UTC().AddDate(0, 0, -1).Format(time.RFC3339)
	createInvoiceForTest(t, userID, map[string]any{"party_id": local.ID, "date": yesterday, "items": []map[string]any{{"description": "A", "quantity": 1, "unit_price": 1000, "tax_rate": 18}}})
	rec := taxRequest(t, userID, http.MethodPost, "/api/v1/purchase/bills", map[string]any{
		"party_id": vendor.ID, "bill_number": "PB-1", "bill_date": time.Now().UTC().Format(time.RFC3339),
		"status": "unpaid", "total_amount": 560,
		"items": []map[string]any{{"description": "Stock", "quantity": 1, "unit_price": 500, "tax_rate": 12}},
	}, CreatePurchaseBill)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("bill: %s", rec.Body.String())
	}

	start := time.Now().UTC().AddDate(0, 0, -3)
	sum := computeTaxSummary(userID, loadTaxSettings(userID), start, start.AddDate(0, 0, 3))
	if !approx(sum.Output, 180) || !approx(sum.Components["CGST"], 90) || !approx(sum.Input, 60) || !approx(sum.NetPayable, 120) {
		t.Fatalf("GST summary: %+v", sum)
	}

	saveTaxSettings(t, userID, map[string]any{"regime": "gst", "gst_scheme": "composition", "composition_category": "trader"})
	createInvoiceForTest(t, userID, map[string]any{"party_id": local.ID, "items": []map[string]any{{"description": "B", "quantity": 1, "unit_price": 2000}}})
	comp := computeTaxSummary(userID, loadTaxSettings(userID), start, start.AddDate(0, 0, 3))
	// Only turnover from the switch date counts (yesterday's regular-scheme
	// invoice is excluded): 2000 at 1%, and no ITC.
	if comp.CompositionRate != 1 || !approx(comp.CompositionTax, 20) || comp.Input != 0 || !approx(comp.NetPayable, 20) {
		t.Fatalf("composition summary: %+v", comp)
	}
}

func TestTaxSettingsOwnGSTRegistration(t *testing.T) {
	db, userID := setupTaxTestDB(t)
	if rec := saveTaxSettings(t, userID, map[string]any{"regime": "gst", "gstin": "27AAPFU0939F1ZW"}); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad GSTIN accepted: %d", rec.Code)
	}
	rec := saveTaxSettings(t, userID, map[string]any{"regime": "gst", "gstin": " 27aapfu0939f1zv "})
	if rec.Code != http.StatusOK {
		t.Fatalf("save: %d %s", rec.Code, rec.Body.String())
	}
	var biz models.Business
	db.Where("user_id = ?", userID).First(&biz)
	if biz.GSTIN != "27AAPFU0939F1ZV" || biz.StateCode != "27" {
		t.Fatalf("business registration = %q / %q", biz.GSTIN, biz.StateCode)
	}
	var body taxSettingsResponse
	json.Unmarshal(rec.Body.Bytes(), &body)
	if body.BusinessGSTIN != "27AAPFU0939F1ZV" || body.BusinessState != "27" {
		t.Fatalf("response registration = %+v", body)
	}
}
