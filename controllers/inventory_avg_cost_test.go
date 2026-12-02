package controllers

import (
	"math"
	"testing"
	"truerp/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

func liveStock(t *testing.T, db *gorm.DB, userID, productID, outletID uuid.UUID) models.InventoryStock {
	t.Helper()
	var s models.InventoryStock
	if err := db.Where("user_id = ? AND product_id = ? AND outlet_id = ?", userID, productID, outletID).First(&s).Error; err != nil {
		t.Fatalf("load stock: %v", err)
	}
	return s
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

// A sales return carries the selling price, so it must restore quantity
// without re-rating the weighted average cost.
func TestUpdateInventoryStockReturnKeepsAverageCost(t *testing.T) {
	db := setupProfitLossTestDB(t)
	userID, productID, outletID := uuid.New(), uuid.New(), uuid.New()

	updateInventoryStock(userID, productID, outletID, "purchase", 10, 100, "", nil, nil)
	updateInventoryStock(userID, productID, outletID, "sale", 4, 0, "", nil, nil)
	updateInventoryStock(userID, productID, outletID, "return", 2, 250, "", nil, nil)

	s := liveStock(t, db, userID, productID, outletID)
	if !near(s.Quantity, 8) || !near(s.AverageCost, 100) {
		t.Fatalf("after return: qty %v avg %v, want 8 @ 100", s.Quantity, s.AverageCost)
	}
}

// A return that creates the stock row must not seed the cost with the
// selling price either.
func TestUpdateInventoryStockReturnNewRowHasNoCost(t *testing.T) {
	db := setupProfitLossTestDB(t)
	userID, productID, outletID := uuid.New(), uuid.New(), uuid.New()

	updateInventoryStock(userID, productID, outletID, "return", 3, 250, "", nil, nil)

	s := liveStock(t, db, userID, productID, outletID)
	if !near(s.Quantity, 3) || !near(s.AverageCost, 0) {
		t.Fatalf("return-created row: qty %v avg %v, want 3 @ 0", s.Quantity, s.AverageCost)
	}
}

// Restocking a negative position must take the new lot's cost, not blend it
// against the deficit (which used to double the unit cost here).
func TestUpdateInventoryStockPurchaseOverNegativePosition(t *testing.T) {
	db := setupProfitLossTestDB(t)
	userID, productID, outletID := uuid.New(), uuid.New(), uuid.New()

	updateInventoryStock(userID, productID, outletID, "purchase", 5, 80, "", nil, nil)
	updateInventoryStock(userID, productID, outletID, "sale", 10, 0, "", nil, nil) // -5 on hand
	updateInventoryStock(userID, productID, outletID, "purchase", 10, 100, "", nil, nil)

	s := liveStock(t, db, userID, productID, outletID)
	if !near(s.Quantity, 5) || !near(s.AverageCost, 100) {
		t.Fatalf("after restock: qty %v avg %v, want 5 @ 100", s.Quantity, s.AverageCost)
	}
}

// Normal weighted average still blends.
func TestUpdateInventoryStockWeightedAverage(t *testing.T) {
	db := setupProfitLossTestDB(t)
	userID, productID, outletID := uuid.New(), uuid.New(), uuid.New()

	updateInventoryStock(userID, productID, outletID, "purchase", 10, 100, "", nil, nil)
	updateInventoryStock(userID, productID, outletID, "purchase", 10, 200, "", nil, nil)

	s := liveStock(t, db, userID, productID, outletID)
	if !near(s.Quantity, 20) || !near(s.AverageCost, 150) {
		t.Fatalf("blend: qty %v avg %v, want 20 @ 150", s.Quantity, s.AverageCost)
	}
}
