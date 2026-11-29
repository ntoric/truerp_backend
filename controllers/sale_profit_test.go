package controllers

import (
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestSaleProfit(t *testing.T) {
	db := setupBillwiseProfitTestDB(t)
	userID := uuid.New()
	partyID := uuid.New()
	widget, gadget := uuid.New(), uuid.New()
	mustCreate := func(v interface{}) {
		t.Helper()
		if err := db.Create(v).Error; err != nil {
			t.Fatalf("create %T: %v", v, err)
		}
	}
	near := func(a, b float64) bool { return math.Abs(a-b) < 0.01 }

	mustCreate(&models.Party{ID: partyID, UserID: userID, Name: "Acme", PartyType: "customer"})
	mustCreate(&models.Product{ID: widget, UserID: userID, Name: "Widget", SKU: "W1", PurchasePrice: 100})
	mustCreate(&models.Product{ID: gadget, UserID: userID, Name: "Gadget", SKU: "G1", PurchasePrice: 40})

	// INV-1: widget 3 × 200 (sale 600, cost 300), gadget 4 × 50 (sale 200,
	// cost 160), a free-text service line 200 (no cost), ₹100 invoice discount.
	inv1 := models.Invoice{
		ID: uuid.New(), UserID: userID, PartyID: partyID, InvoiceNumber: "INV-1",
		Date: day(2026, 3, 5), Status: "paid", InvoiceDiscount: 100,
		Items: []models.InvoiceItem{
			{ID: uuid.New(), ProductID: &widget, Description: "Widget", Quantity: 3, UnitPrice: 200},
			{ID: uuid.New(), ProductID: &gadget, Description: "Gadget", Quantity: 4, UnitPrice: 50},
			{ID: uuid.New(), Description: "Installation", Quantity: 1, UnitPrice: 200},
		},
	}
	mustCreate(&inv1)
	// INV-2: widget 1 × 250 with 20% line discount → sale 200, cost 100.
	inv2 := models.Invoice{
		ID: uuid.New(), UserID: userID, PartyID: partyID, InvoiceNumber: "INV-2",
		Date: day(2026, 3, 9), Status: "sent",
		Items: []models.InvoiceItem{
			{ID: uuid.New(), ProductID: &widget, Description: "Widget", Quantity: 1, UnitPrice: 250, Discount: 20},
		},
	}
	mustCreate(&inv2)
	// One gadget returned from INV-1 → reverses sale 50, cost 40.
	mustCreate(&models.SalesReturn{
		ID: uuid.New(), UserID: userID, PartyID: partyID, InvoiceID: inv1.ID,
		ReturnNumber: "SR-1", Date: day(2026, 3, 12), Status: "processed",
		Items: []models.SalesReturnItem{
			{ID: uuid.New(), InvoiceItemID: inv1.Items[1].ID, ProductID: &gadget, Description: "Gadget", Quantity: 1, UnitPrice: 50},
		},
	})

	report, err := loadProductProfitReport(userID, productProfitParams{
		period: "custom", startDate: "2026-03-01", endDate: "2026-03-31", sortKey: "profit_desc",
	})
	if err != nil {
		t.Fatalf("loadProductProfitReport: %v", err)
	}
	if report.ProductCount != 3 || report.BillCount != 2 {
		t.Fatalf("products=%d bills=%d, want 3 and 2", report.ProductCount, report.BillCount)
	}
	byName := map[string]ProductProfitRow{}
	for _, r := range report.Products {
		byName[r.ProductName] = r
	}

	// Widget: sale 800, discount share 100×600/1000 = 60, cost 400 → 340.
	w := byName["Widget"]
	if w.BillCount != 2 || !near(w.QuantitySold, 4) || !near(w.SaleAmount, 800) ||
		!near(w.DiscountShare, 60) || !near(w.CostAmount, 400) || !near(w.Profit, 340) {
		t.Fatalf("widget row = %+v", w)
	}
	// Gadget: sale 200 − share 20 − return 50 = 130; cost 160 − 40 = 120 → 10.
	g := byName["Gadget"]
	if !near(g.ReturnsQuantity, 1) || !near(g.ReturnsAmount, 50) || !near(g.CostAmount, 120) || !near(g.Profit, 10) {
		t.Fatalf("gadget row = %+v", g)
	}
	// Free-text line: 200 − share 20 = 180, no product id.
	s := byName["Installation"]
	if s.ProductID != nil || !near(s.Profit, 180) {
		t.Fatalf("service row = %+v", s)
	}
	if report.Products[0].ProductName != "Widget" {
		t.Fatalf("sorted first = %s, want Widget", report.Products[0].ProductName)
	}

	// Totals reconcile with the bill-wise report.
	billwise, err := loadBillwiseProfitReport(userID, "custom", "", "2026-03-01", "2026-03-31", "", "", "newest")
	if err != nil {
		t.Fatalf("billwise: %v", err)
	}
	if !near(report.Profit, billwise.Profit) || !near(report.Profit, 530) {
		t.Fatalf("product total profit %v, billwise %v, want 530", report.Profit, billwise.Profit)
	}

	// product_id filter + limit.
	only, err := loadProductProfitReport(userID, productProfitParams{
		period: "custom", startDate: "2026-03-01", endDate: "2026-03-31", productID: gadget.String(), limit: 5,
	})
	if err != nil || only.ProductCount != 1 || only.BillCount != 1 || !near(only.Profit, 10) {
		t.Fatalf("gadget-only report = %+v, err %v", only, err)
	}
	top, _ := loadProductProfitReport(userID, productProfitParams{
		period: "custom", startDate: "2026-03-01", endDate: "2026-03-31", limit: 1,
	})
	if len(top.Products) != 1 || !top.Truncated || !near(top.Profit, 530) {
		t.Fatalf("limited report = %+v", top)
	}

	// Single-invoice endpoint, looked up by number and by search-style id.
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/invoice-profit/:id", func(c *gin.Context) { c.Set("user_id", userID); GetInvoiceProfit(c) })
	for _, ref := range []string{"INV-1", "invoice:" + inv1.ID.String()} {
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/invoice-profit/"+ref, nil))
		if w.Code != http.StatusOK {
			t.Fatalf("%s: status %d %s", ref, w.Code, w.Body)
		}
		var bill models.BillwiseProfitBill
		if err := json.Unmarshal(w.Body.Bytes(), &bill); err != nil {
			t.Fatal(err)
		}
		// 1000 − 100 discount − 50 return − (460 − 40) cost = 430.
		if len(bill.Items) != 3 || !near(bill.Profit, 430) || !near(bill.Items[0].Profit, 300) ||
			bill.Items[0].ProductID == nil || !near(bill.Items[0].MarginPct, 50) {
			t.Fatalf("%s: bill = %+v", ref, bill)
		}
	}
	w404 := httptest.NewRecorder()
	r.ServeHTTP(w404, httptest.NewRequest(http.MethodGet, "/invoice-profit/NOPE", nil))
	if w404.Code != http.StatusNotFound {
		t.Fatalf("missing invoice status = %d, want 404", w404.Code)
	}
}
