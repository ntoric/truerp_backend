package controllers

import (
	"fmt"
	"math"
	"testing"
	"truerp/models"

	"github.com/google/uuid"
)

func TestTopSellingItemsReport(t *testing.T) {
	db := setupBillwiseProfitTestDB(t)
	userID := uuid.New()
	partyID := uuid.New()
	db.Create(&models.Party{ID: partyID, UserID: userID, Name: "Acme", PartyType: "customer"})

	pricey := uuid.New() // few units, high value
	bulk := uuid.New()   // many units, low value
	db.Create(&models.Product{ID: pricey, UserID: userID, Name: "Laptop", SKU: "LP", Category: "Electronics", Unit: "pcs"})
	db.Create(&models.Product{ID: bulk, UserID: userID, Name: "Pen", SKU: "PN", Category: "Stationery", Unit: "pcs"})

	// INV-1: 2 laptops @ 1000 + 100 pens @ 5 (sale 2500), ₹250 invoice discount
	// → laptops carry 200, pens 50.
	inv1 := models.Invoice{
		ID: uuid.New(), UserID: userID, PartyID: partyID, InvoiceNumber: "INV-1",
		Date: day(2026, 3, 5), Status: "paid", InvoiceDiscount: 250,
		Items: []models.InvoiceItem{
			{ID: uuid.New(), ProductID: &pricey, Description: "Laptop", Quantity: 2, UnitPrice: 1000},
			{ID: uuid.New(), ProductID: &bulk, Description: "Pen", Quantity: 100, UnitPrice: 5},
		},
	}
	db.Create(&inv1)
	// 10 pens returned → pens net 90 units, 500 − 50 − 50 = 400.
	db.Create(&models.SalesReturn{
		ID: uuid.New(), UserID: userID, PartyID: partyID, InvoiceID: inv1.ID,
		ReturnNumber: "SR-1", Date: day(2026, 3, 6), Status: "processed",
		Items: []models.SalesReturnItem{
			{ID: uuid.New(), InvoiceItemID: inv1.Items[1].ID, ProductID: &bulk, Description: "Pen", Quantity: 10, UnitPrice: 5},
		},
	})
	// Free-text line, and a cancelled invoice that must not count.
	db.Create(&models.Invoice{
		ID: uuid.New(), UserID: userID, PartyID: partyID, InvoiceNumber: "INV-2",
		Date: day(2026, 3, 9), Status: "sent",
		Items: []models.InvoiceItem{{ID: uuid.New(), Description: "Installation", Quantity: 1, UnitPrice: 300}},
	})
	db.Create(&models.Invoice{
		ID: uuid.New(), UserID: userID, PartyID: partyID, InvoiceNumber: "INV-3",
		Date: day(2026, 3, 10), Status: "cancelled",
		Items: []models.InvoiceItem{{ID: uuid.New(), ProductID: &pricey, Description: "Laptop", Quantity: 50, UnitPrice: 1000}},
	})

	byAmount, err := loadTopSellingItemsReport(userID, "monthly", "2026-03-15", "", "", "amount")
	if err != nil {
		t.Fatal(err)
	}
	if byAmount.ItemCount != 3 || len(byAmount.Items) != 3 || byAmount.BillCount != 2 {
		t.Fatalf("counts: items=%d listed=%d bills=%d", byAmount.ItemCount, len(byAmount.Items), byAmount.BillCount)
	}
	wantOrder := []string{"Laptop", "Pen", "Installation"}
	for i, name := range wantOrder {
		if byAmount.Items[i].ProductName != name || byAmount.Items[i].Rank != i+1 {
			t.Fatalf("by amount #%d = %s (rank %d), want %s", i+1, byAmount.Items[i].ProductName, byAmount.Items[i].Rank, name)
		}
	}
	laptop, pen := byAmount.Items[0], byAmount.Items[1]
	if laptop.NetAmount != 1800 || laptop.Discount != 200 || laptop.Category != "Electronics" || laptop.Unit != "pcs" {
		t.Fatalf("laptop = %+v", laptop)
	}
	if pen.NetQuantity != 90 || pen.ReturnsQuantity != 10 || pen.NetAmount != 400 {
		t.Fatalf("pen = %+v", pen)
	}
	if byAmount.NetAmount != 2500 || math.Abs(laptop.SharePct-72) > 0.01 || byAmount.TopSharePct != 100 {
		t.Fatalf("totals: net=%.2f laptop share=%.2f top share=%.2f", byAmount.NetAmount, laptop.SharePct, byAmount.TopSharePct)
	}

	byQty, err := loadTopSellingItemsReport(userID, "monthly", "2026-03-15", "", "", "quantity")
	if err != nil {
		t.Fatal(err)
	}
	if byQty.By != "quantity" || byQty.Items[0].ProductName != "Pen" || byQty.Items[1].ProductName != "Laptop" {
		t.Fatalf("by quantity order: %s, %s", byQty.Items[0].ProductName, byQty.Items[1].ProductName)
	}
	if byQty.NetQuantity != 93 {
		t.Fatalf("net quantity = %.2f, want 93", byQty.NetQuantity)
	}
}

func TestTopSellingItemsLimitedTo25(t *testing.T) {
	db := setupBillwiseProfitTestDB(t)
	userID := uuid.New()
	partyID := uuid.New()
	db.Create(&models.Party{ID: partyID, UserID: userID, Name: "Acme", PartyType: "customer"})

	var items []models.InvoiceItem
	for i := 1; i <= 30; i++ {
		id := uuid.New()
		name := fmt.Sprintf("Item %02d", i)
		db.Create(&models.Product{ID: id, UserID: userID, Name: name})
		items = append(items, models.InvoiceItem{ID: uuid.New(), ProductID: &id, Description: name, Quantity: float64(i), UnitPrice: 10})
	}
	db.Create(&models.Invoice{
		ID: uuid.New(), UserID: userID, PartyID: partyID, InvoiceNumber: "INV-1",
		Date: day(2026, 3, 5), Status: "paid", Items: items,
	})

	r, err := loadTopSellingItemsReport(userID, "monthly", "2026-03-15", "", "", "quantity")
	if err != nil {
		t.Fatal(err)
	}
	if r.ItemCount != 30 || len(r.Items) != topSellingLimit {
		t.Fatalf("item_count=%d listed=%d", r.ItemCount, len(r.Items))
	}
	if r.Items[0].ProductName != "Item 30" || r.Items[24].ProductName != "Item 06" {
		t.Fatalf("first=%s last=%s", r.Items[0].ProductName, r.Items[24].ProductName)
	}
	if r.NetQuantity != 465 || r.TopNetQuantity != 450 {
		t.Fatalf("net=%.2f top=%.2f", r.NetQuantity, r.TopNetQuantity)
	}
}
