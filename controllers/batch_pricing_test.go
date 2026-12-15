package controllers

import (
	"testing"
	"time"
	"truerp/models"

	"github.com/google/uuid"
)

// A purchased batch carries its own sale price / MRP on its stock row, and the
// latest purchase of that batch wins.
func TestSetBatchSalePriceStampsBatchRow(t *testing.T) {
	db := setupProfitLossTestDB(t)
	userID, productID, outletID := uuid.New(), uuid.New(), uuid.New()

	updateInventoryStock(userID, productID, outletID, "purchase", 10, 50, "B1", nil, nil)
	setBatchSalePrice(nil, userID, productID, outletID, "B1", 80, 99)
	updateInventoryStock(userID, productID, outletID, "purchase", 5, 55, "B2", nil, nil)
	setBatchSalePrice(nil, userID, productID, outletID, "B2", 90, 0)

	var b1, b2 models.InventoryStock
	db.Where("product_id = ? AND batch_no = ?", productID, "B1").First(&b1)
	db.Where("product_id = ? AND batch_no = ?", productID, "B2").First(&b2)
	if !near(b1.SalePrice, 80) || !near(b1.MRP, 99) {
		t.Fatalf("B1 price %v / mrp %v, want 80 / 99", b1.SalePrice, b1.MRP)
	}
	if !near(b2.SalePrice, 90) || !near(b2.MRP, 0) {
		t.Fatalf("B2 price %v / mrp %v, want 90 / 0", b2.SalePrice, b2.MRP)
	}

	// Re-purchase of B1 at a new price updates it; a zero price leaves it alone.
	setBatchSalePrice(nil, userID, productID, outletID, "B1", 85, 0)
	setBatchSalePrice(nil, userID, productID, outletID, "B1", 0, 0)
	db.Where("product_id = ? AND batch_no = ?", productID, "B1").First(&b1)
	if !near(b1.SalePrice, 85) || !near(b1.MRP, 99) {
		t.Fatalf("B1 after re-purchase %v / %v, want 85 / 99", b1.SalePrice, b1.MRP)
	}

	// Unbatched stock is never stamped.
	updateInventoryStock(userID, productID, outletID, "purchase", 3, 40, "", nil, nil)
	setBatchSalePrice(nil, userID, productID, outletID, "", 70, 70)
	var plain models.InventoryStock
	db.Where("product_id = ? AND batch_no = ?", productID, "").First(&plain)
	if plain.SalePrice != 0 {
		t.Fatalf("unbatched row stamped with %v", plain.SalePrice)
	}
}

// Batches without a stamped price fall back to their latest non-cancelled
// purchase bill line.
func TestLatestBatchPurchasePrices(t *testing.T) {
	db := setupProfitLossTestDB(t)
	if err := db.AutoMigrate(&models.PurchaseBillItem{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	userID, productID := uuid.New(), uuid.New()

	addBill := func(date time.Time, status, batch string, sale, mrp float64) {
		bill := models.PurchaseBill{ID: uuid.New(), UserID: userID, PartyID: uuid.New(), BillNumber: uuid.NewString(), BillDate: date, Status: status}
		if err := db.Create(&bill).Error; err != nil {
			t.Fatalf("bill: %v", err)
		}
		item := models.PurchaseBillItem{ID: uuid.New(), BillID: bill.ID, ProductID: &productID, Quantity: 1, BatchNo: batch, SalePrice: sale, MRP: mrp}
		if err := db.Create(&item).Error; err != nil {
			t.Fatalf("item: %v", err)
		}
	}
	addBill(day(2026, 1, 1), "paid", "B1", 70, 100)
	addBill(day(2026, 2, 1), "paid", "B1", 75, 0)
	addBill(day(2026, 3, 1), "cancelled", "B1", 999, 999)
	addBill(day(2026, 1, 5), "unpaid", "", 60, 60)

	got := latestBatchPurchasePrices(userID, []uuid.UUID{productID})
	p, ok := got[batchPurchasePriceKey{ProductID: productID, BatchNo: "B1"}]
	if !ok || !near(p[0], 75) || !near(p[1], 100) {
		t.Fatalf("B1 = %v (ok=%v), want [75 100]", p, ok)
	}
	if len(got) != 1 {
		t.Fatalf("got %d keys, want only B1: %v", len(got), got)
	}
}
