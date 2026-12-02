package controllers

import (
	"sort"
	"testing"
	"time"
	"truerp/models"

	"github.com/google/uuid"
)

type expiredStockResp struct {
	Data []struct {
		BatchNo string `json:"batch_no"`
	} `json:"data"`
	Total   int64 `json:"total"`
	Summary struct {
		Batches    int64    `json:"batches"`
		Products   int64    `json:"products"`
		TotalQty   float64  `json:"total_qty"`
		TotalValue *float64 `json:"total_value"`
	} `json:"summary"`
}

func batchNos(r expiredStockResp) []string {
	out := make([]string, 0, len(r.Data))
	for _, d := range r.Data {
		out = append(out, d.BatchNo)
	}
	sort.Strings(out)
	return out
}

// expiry_status splits batches at today's calendar date: a batch expiring
// today is still "expiring", and in_stock drops empty batches.
func TestInventoryStocksExpiryStatus(t *testing.T) {
	db := setupProfitLossTestDB(t)
	if err := db.AutoMigrate(&models.Warehouse{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	userID := uuid.New()
	productA, productB := uuid.New(), uuid.New()
	outletID := uuid.New()
	db.Create(&models.Product{ID: productA, UserID: userID, Name: "Syrup", SKU: "S1"})
	db.Create(&models.Product{ID: productB, UserID: userID, Name: "Tablet", SKU: "T1"})
	db.Create(&models.Warehouse{ID: outletID, UserID: userID, Name: "Main", Code: "MAIN"})

	now, _ := NowInUserTimezone(userID)
	today := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
	at := func(days int) *time.Time { d := today.AddDate(0, 0, days); return &d }

	stocks := []models.InventoryStock{
		{ProductID: productA, BatchNo: "OLD", ExpDate: at(-40), Quantity: 5, AverageCost: 10},
		{ProductID: productB, BatchNo: "YDAY", ExpDate: at(-1), Quantity: 2, AverageCost: 50},
		{ProductID: productA, BatchNo: "EMPTY", ExpDate: at(-3), Quantity: 0, AverageCost: 10},
		{ProductID: productA, BatchNo: "TODAY", ExpDate: at(0), Quantity: 4, AverageCost: 10},
		{ProductID: productB, BatchNo: "SOON", ExpDate: at(10), Quantity: 1, AverageCost: 50},
		{ProductID: productB, BatchNo: "LATER", ExpDate: at(60), Quantity: 1, AverageCost: 50},
		{ProductID: productA, BatchNo: "NOEXP", Quantity: 9, AverageCost: 10},
	}
	for i := range stocks {
		s := stocks[i]
		s.ID = uuid.New()
		s.UserID = userID
		s.OutletID = outletID
		if err := db.Create(&s).Error; err != nil {
			t.Fatalf("stock: %v", err)
		}
	}

	var expired expiredStockResp
	callMovementHandler(t, GetInventoryStocks, userID, "expiry_status=expired&in_stock=true&page=1&per_page=50&include_summary=true", &expired)
	if got := batchNos(expired); len(got) != 2 || got[0] != "OLD" || got[1] != "YDAY" {
		t.Fatalf("expired batches = %v, want [OLD YDAY]", got)
	}
	if expired.Summary.Batches != 2 || expired.Summary.Products != 2 || !approxEq(expired.Summary.TotalQty, 7) {
		t.Fatalf("expired summary = %+v", expired.Summary)
	}
	if expired.Summary.TotalValue == nil || !approxEq(*expired.Summary.TotalValue, 150) {
		t.Fatalf("expired value = %v, want 150", expired.Summary.TotalValue)
	}

	var expiring expiredStockResp
	callMovementHandler(t, GetInventoryStocks, userID, "expiry_status=expiring&expiring_within_days=30&in_stock=true&page=1&per_page=50", &expiring)
	if got := batchNos(expiring); len(got) != 2 || got[0] != "SOON" || got[1] != "TODAY" {
		t.Fatalf("expiring batches = %v, want [SOON TODAY]", got)
	}

	var withEmpty expiredStockResp
	callMovementHandler(t, GetInventoryStocks, userID, "expiry_status=expired&page=1&per_page=50", &withEmpty)
	if withEmpty.Total != 3 {
		t.Fatalf("expired without in_stock = %d, want 3", withEmpty.Total)
	}
}
