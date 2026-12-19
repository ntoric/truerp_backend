package controllers

import (
	"encoding/json"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
	"truerp/models"
	"truerp/utils"
	"truerp/zatca"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// setupSaudiBusiness configures Saudi VAT and the ZATCA seller details.
func setupSaudiBusiness(t *testing.T) (*gorm.DB, uuid.UUID) {
	t.Helper()
	t.Setenv("ENCRYPTION_KEY", "0123456789abcdef0123456789abcdef")
	db, userID := setupTaxTestDB(t)
	if rec := saveTaxSettings(t, userID, map[string]any{"regime": "vat", "country": "SA", "vat_number": "399999999900003"}); rec.Code != http.StatusOK {
		t.Fatalf("tax settings: %s", rec.Body.String())
	}
	rec := taxRequest(t, userID, http.MethodPut, "/api/v1/zatca/settings", map[string]any{
		"seller_name": "Maximum Speed Tech Supply LTD", "id_scheme": "CRN", "id_number": "1010010000",
		"street": "Prince Sultan", "building_number": "2322", "district": "Al-Murabba", "city": "Riyadh", "postal_code": "23333",
		"common_name": "TST-886431145-399999999900003", "branch_name": "Riyadh Branch", "environment": "developer",
		"industry": "Supply activities",
	}, UpdateZatcaSettings)
	if rec.Code != http.StatusOK {
		t.Fatalf("zatca settings: %s", rec.Body.String())
	}
	return db, userID
}

func waitZatcaStatus(t *testing.T, db *gorm.DB, where string, arg any, statuses ...string) models.ZatcaDocument {
	t.Helper()
	deadline := time.Now().Add(60 * time.Second)
	var d models.ZatcaDocument
	for time.Now().Before(deadline) {
		if db.Where(where, arg).First(&d).Error == nil {
			for _, s := range statuses {
				if d.Status == s {
					return d
				}
			}
			if d.Status == zatcaRejected || d.Status == zatcaFailed {
				t.Fatalf("document %s %s: %s %s", d.Number, d.Status, d.LastError, d.Messages)
			}
		}
		time.Sleep(300 * time.Millisecond)
	}
	t.Fatalf("document (%s) did not reach %v; last status %q", where, statuses, d.Status)
	return d
}

func TestZatcaSettingsValidationAndPhase1QR(t *testing.T) {
	db, userID := setupSaudiBusiness(t)
	// Onboarding validates the national address and OTP before calling ZATCA.
	if rec := taxRequest(t, userID, http.MethodPost, "/", map[string]any{"otp": "12"}, OnboardZatca); rec.Code != http.StatusBadRequest {
		t.Fatalf("bad OTP: %d", rec.Code)
	}
	db.Model(&models.ZatcaSettings{}).Where("user_id = ?", userID).Update("postal_code", "123")
	if rec := taxRequest(t, userID, http.MethodPost, "/", map[string]any{"otp": "123345"}, OnboardZatca); rec.Code != http.StatusBadRequest ||
		!strings.Contains(rec.Body.String(), "Postal code") {
		t.Fatalf("postal code check: %d %s", rec.Code, rec.Body.String())
	}

	// Not onboarded: invoices are not stamped, but print the Phase 1 QR.
	party := mustParty(t, db, userID, models.Party{Name: "Walk-in"})
	inv, rec := createInvoiceForTest(t, userID, map[string]any{"party_id": party.ID, "items": []map[string]any{{"description": "Pen", "quantity": 2, "unit_price": 50}}})
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create: %s", rec.Body.String())
	}
	var n int64
	db.Model(&models.ZatcaDocument{}).Count(&n)
	if n != 0 {
		t.Fatal("no document may be issued before onboarding")
	}
	f, err := zatca.DecodeQR(invoiceZatcaQR(inv))
	if err != nil || string(f[1]) != "Maximum Speed Tech Supply LTD" || string(f[2]) != "399999999900003" || string(f[4]) != "115.00" || string(f[5]) != "15.00" {
		t.Fatalf("phase 1 QR: %v %v", f, err)
	}
}

// TestZatcaEndToEndSandbox drives TruERP's own flow against the ZATCA
// developer portal: onboarding through the API, B2C and B2B invoices from
// CreateInvoice (reported / cleared) and a credit note from a sales return.
// Opt in with ZATCA_SANDBOX=1.
func TestZatcaEndToEndSandbox(t *testing.T) {
	if os.Getenv("ZATCA_SANDBOX") != "1" {
		t.Skip("set ZATCA_SANDBOX=1 to run against the ZATCA developer portal")
	}
	db, userID := setupSaudiBusiness(t)
	rec := taxRequest(t, userID, http.MethodPost, "/", map[string]any{"otp": "123345"}, OnboardZatca)
	if rec.Code != http.StatusOK {
		t.Fatalf("onboard: %d %s", rec.Code, rec.Body.String())
	}

	walkIn := mustParty(t, db, userID, models.Party{Name: "Walk-in customer"})
	b2b := mustParty(t, db, userID, models.Party{Name: "Fatoora Samples LTD", TRN: "399999999800003", Address: "Salah Al-Din",
		BuildingNumber: "1111", District: "Al-Murooj", City: "Riyadh", Pincode: "12222"})
	medicine := models.Product{ID: uuid.New(), UserID: userID, Name: "Medicine", SKU: uuid.NewString(), TaxCategory: "zero_rated"}
	db.Create(&medicine)

	// B2C: discount, zero-rated product, delivery charge.
	simple, rec := createInvoiceForTest(t, userID, map[string]any{
		"party_id": walkIn.ID, "invoice_discount": 7.5, "payment_mode": "cash",
		"additional_charge_items": []map[string]any{{"label": "Delivery", "amount": 10}},
		"items": []map[string]any{
			{"description": "Notebook", "quantity": 3, "unit_price": 12.99, "discount": 5},
			{"description": "Medicine", "product_id": medicine.ID, "quantity": 1, "unit_price": 40},
		},
	})
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create B2C: %s", rec.Body.String())
	}
	d1 := waitZatcaStatus(t, db, "invoice_id = ?", simple.ID, zatcaReported)
	if !d1.Simplified || d1.ICV != 1 || d1.PIH != zatca.InitialPIH || d1.LastError != "" {
		t.Fatalf("B2C doc: simplified=%v icv=%d err=%q", d1.Simplified, d1.ICV, d1.LastError)
	}
	if d1.Total != simple.TotalAmount {
		t.Fatalf("ZATCA total %v differs from invoice %v", d1.Total, simple.TotalAmount)
	}

	// B2B: cleared, chained to the first document.
	std, rec := createInvoiceForTest(t, userID, map[string]any{
		"party_id": b2b.ID, "payment_mode": "bank",
		"items": []map[string]any{{"description": "Laptop", "quantity": 2, "unit_price": 3499.5}},
	})
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("create B2B: %s", rec.Body.String())
	}
	d2 := waitZatcaStatus(t, db, "invoice_id = ?", std.ID, zatcaCleared)
	if d2.Simplified || d2.ICV != 2 || d2.PIH != d1.Hash {
		t.Fatalf("B2B doc: simplified=%v icv=%d chained=%v", d2.Simplified, d2.ICV, d2.PIH == d1.Hash)
	}
	var stored models.ZatcaDocument
	db.First(&stored, "id = ?", d2.ID)
	if stored.ClearedXML == "" || stored.QR == "" {
		t.Fatal("cleared invoice must keep ZATCA's XML and QR")
	}

	// Issued invoices are locked: corrections go through credit notes.
	upd := taxRequest(t, userID, http.MethodPut, "/", map[string]any{"party_id": walkIn.ID, "date": time.Now().UTC().Format(time.RFC3339),
		"items": []map[string]any{{"description": "x", "quantity": 1, "unit_price": 1}}}, UpdateInvoice, gin.Param{Key: "id", Value: simple.ID.String()})
	if upd.Code != http.StatusConflict {
		t.Fatalf("edit of an issued invoice: %d", upd.Code)
	}

	// Sales return → credit note.
	var notebook models.InvoiceItem
	for _, it := range simple.Items {
		if it.Description == "Notebook" {
			notebook = it
		}
	}
	rec = taxRequest(t, userID, http.MethodPost, "/", map[string]any{
		"party_id": walkIn.ID, "invoice_id": simple.ID, "date": time.Now().UTC().Format(time.RFC3339), "reason": "Damaged", "refund_mode": "cash",
		"items": []map[string]any{{"invoice_item_id": notebook.ID, "description": "Notebook", "quantity": 1, "unit_price": 12.34, "tax_rate": 15}},
	}, CreateSalesReturn)
	if rec.Code != http.StatusCreated && rec.Code != http.StatusOK {
		t.Fatalf("sales return: %s", rec.Body.String())
	}
	var ret models.SalesReturn
	json.Unmarshal(rec.Body.Bytes(), &ret)
	if rec := taxRequest(t, userID, http.MethodPost, "/", nil, ProcessSalesReturn, gin.Param{Key: "id", Value: ret.ID.String()}); rec.Code != http.StatusOK {
		t.Fatalf("process return: %s", rec.Body.String())
	}
	d3 := waitZatcaStatus(t, db, "sales_return_id = ?", ret.ID, zatcaReported)
	if d3.DocType != zatca.TypeCreditNote || d3.ICV != 3 || d3.PIH != d2.Hash {
		t.Fatalf("credit note: type %s icv %d", d3.DocType, d3.ICV)
	}

	var z models.ZatcaSettings
	utils.DB.Where("user_id = ?", userID).First(&z)
	if z.ICV != 3 || z.PIH != d3.Hash {
		t.Fatalf("chain head: icv %d", z.ICV)
	}
}
