package controllers

import (
	"encoding/json"
	"net/http"
	"testing"
	"truerp/models"

	"github.com/google/uuid"
)

func TestSubscriptionPlanCurrencyValidation(t *testing.T) {
	setupSubscriptionTestDB(t)
	cases := []struct {
		currency string
		code     int
		want     string
	}{
		{"", http.StatusCreated, "INR"}, // INR is the default
		{"aed", http.StatusCreated, "AED"},
		{"OMR", http.StatusCreated, "OMR"},
		{"ADE", http.StatusBadRequest, ""}, // typo is refused, not stored
	}
	for _, tc := range cases {
		w := subRequest(t, AdminCreateSubscriptionPlan, http.MethodPost, "/plans", "/plans", map[string]any{
			"name": "Plan " + tc.currency, "billing_cycle": "monthly", "price": 9.9955, "currency": tc.currency,
		})
		if w.Code != tc.code {
			t.Fatalf("currency %q: status %d %s", tc.currency, w.Code, w.Body.String())
		}
		if tc.code != http.StatusCreated {
			continue
		}
		var plan models.SubscriptionPlan
		json.Unmarshal(w.Body.Bytes(), &plan)
		if plan.Currency != tc.want {
			t.Fatalf("currency %q stored as %q", tc.currency, plan.Currency)
		}
		// Prices round to the currency's minor unit: fils for OMR (3 dp).
		want := 10.0
		if tc.want == "OMR" {
			want = 9.996
		}
		if plan.Price != want {
			t.Fatalf("%s price = %v, want %v", tc.want, plan.Price, want)
		}
	}
}

func TestForeignCurrencySubscriptionInvoiceIsZeroRatedExport(t *testing.T) {
	s := models.SubscriptionBillingSettings{TaxRate: 18, StateCode: "29", GSTIN: "29ABCDE1234F1Z5"}
	cy := models.SubscriptionCycle{Amount: 1180}

	inr := computeSubInvoiceTotals(s, models.Store{StateCode: "27"}, cy, "INR")
	if inr.Export || inr.IGST != 180 || inr.Taxable != 1000 {
		t.Fatalf("INR invoice must keep GST: %+v", inr)
	}
	aed := computeSubInvoiceTotals(s, models.Store{}, cy, "AED")
	if !aed.Export || aed.TaxRate != 0 || aed.IGST+aed.CGST+aed.SGST != 0 || aed.Taxable != 1180 || aed.Total != 1180 {
		t.Fatalf("AED invoice must be a zero-rated export: %+v", aed)
	}

	// The PDF renders for a foreign-currency subscription.
	doc := subDoc{
		Settings: models.SubscriptionBillingSettings{IssuerName: "TruERP", TaxRate: 18, GSTIN: "29ABCDE1234F1Z5", LUTNumber: "AD290000000000X",
			InvoicePrefix: "INV", ReceiptPrefix: "RCT", NumberPadding: 5, ShowAmountInWords: true},
		Store: models.Store{Name: "Dubai Mart"},
		Sub:   models.StoreSubscription{PlanName: "Pro", Currency: "AED", BillingCycle: subCycleMonthly},
		Cycle: models.SubscriptionCycle{CycleNumber: 1, InvoiceNumber: "INV-2026-00001", Amount: 1180, PeriodStart: "2026-12-01", PeriodEnd: "2026-12-31"},
	}
	if pdf, err := buildSubscriptionInvoicePDF(doc); err != nil || len(pdf) == 0 {
		t.Fatalf("AED invoice PDF: %v", err)
	}
	p := &subPDF{d: doc}
	if got := p.money(1234567.5); got != "AED 1,234,567.50" {
		t.Errorf("AED money = %q", got)
	}
	if got := p.words(105.25); got != "One Hundred Five UAE Dirhams and Twenty Five Fils Only" {
		t.Errorf("AED words = %q", got)
	}
	inrDoc := &subPDF{d: subDoc{Sub: models.StoreSubscription{}}}
	if got := inrDoc.money(1234567.5); got != "Rs. "+formatINRAmount(1234567.5) {
		t.Errorf("INR money changed: %q", got)
	}
}

func TestSubscriptionOverviewTotalsPerCurrency(t *testing.T) {
	db, store := setupSubscriptionTestDB(t)
	start := storeToday(store.ID)
	makeSub(t, db, store, start, true, 1499) // INR
	other := models.Store{ID: uuid.New(), Name: "Dubai", Code: "DXB", OwnerUserID: uuid.New(), IsActive: true}
	db.Create(&other)
	aed := makeSub(t, db, other, start, true, 99)
	db.Model(&aed).Update("currency", "AED")

	w := subRequest(t, AdminSubscriptionOverview, http.MethodGet, "/overview", "/overview", nil)
	var body struct {
		MRR        float64 `json:"mrr"`
		ByCurrency []struct {
			Currency    string  `json:"currency"`
			MRR         float64 `json:"mrr"`
			Outstanding float64 `json:"outstanding"`
		} `json:"by_currency"`
	}
	json.Unmarshal(w.Body.Bytes(), &body)
	if body.MRR != 1499 {
		t.Fatalf("legacy mrr must be INR only, got %v", body.MRR)
	}
	if len(body.ByCurrency) != 2 || body.ByCurrency[0].Currency != "INR" || body.ByCurrency[1].Currency != "AED" {
		t.Fatalf("by_currency = %+v", body.ByCurrency)
	}
	if body.ByCurrency[1].MRR != 99 || body.ByCurrency[1].Outstanding != 99 || body.ByCurrency[0].Outstanding != 1499 {
		t.Fatalf("AED totals mixed with INR: %+v", body.ByCurrency)
	}
}
