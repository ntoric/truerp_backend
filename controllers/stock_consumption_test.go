package controllers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func postConsumption(t *testing.T, userID uuid.UUID, body interface{}) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	raw, _ := json.Marshal(body)
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodPost, "/inventory/consumptions", bytes.NewReader(raw))
	c.Request.Header.Set("Content-Type", "application/json")
	c.Set("user_id", userID)
	CreateStockConsumption(c)
	return rec
}

func deleteConsumption(t *testing.T, userID uuid.UUID, id uuid.UUID) int {
	t.Helper()
	rec := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest(http.MethodDelete, "/inventory/consumptions/"+id.String(), nil)
	c.Params = gin.Params{{Key: "id", Value: id.String()}}
	c.Set("user_id", userID)
	DeleteStockConsumption(c)
	return rec.Code
}

type consumptionListResp struct {
	Data []struct {
		ID       uuid.UUID `json:"id"`
		Quantity float64   `json:"quantity"`
		Purpose  string    `json:"purpose"`
		Value    *float64  `json:"value"`
	} `json:"data"`
	Total   int64 `json:"total"`
	Summary struct {
		Entries    int64    `json:"entries"`
		TotalQty   float64  `json:"total_qty"`
		TotalValue *float64 `json:"total_value"`
		ByPurpose  []struct {
			Purpose string  `json:"purpose"`
			Qty     float64 `json:"qty"`
		} `json:"by_purpose"`
	} `json:"summary"`
}

type usageResp struct {
	Data []struct {
		ProductID       uuid.UUID `json:"product_id"`
		SoldQty         float64   `json:"sold_qty"`
		ReturnedQty     float64   `json:"returned_qty"`
		ConsumedQty     float64   `json:"consumed_qty"`
		OtherOutQty     float64   `json:"other_out_qty"`
		UsageQty        float64   `json:"usage_qty"`
		AvgDailyUsage   float64   `json:"avg_daily_usage"`
		CurrentStock    float64   `json:"current_stock"`
		DaysOfStockLeft *float64  `json:"days_of_stock_left"`
	} `json:"data"`
	Total int `json:"total"`
}

func TestStockConsumptionLifecycle(t *testing.T) {
	db := setupProfitLossTestDB(t)
	if err := db.AutoMigrate(&models.Warehouse{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	userID := uuid.New()
	flour := uuid.New()
	oil := uuid.New()
	outletID := uuid.New()
	db.Create(&models.Warehouse{ID: outletID, UserID: userID, Name: "Kitchen", Code: "KIT"})
	db.Create(&models.Product{ID: flour, UserID: userID, Name: "Flour", SKU: "FL", Unit: "kg", PurchasePrice: 40})
	db.Create(&models.Product{ID: oil, UserID: userID, Name: "Oil", SKU: "OIL", Unit: "ltr", PurchasePrice: 100})
	db.Create(&models.InventoryStock{ID: uuid.New(), UserID: userID, ProductID: flour, OutletID: outletID, Quantity: 50, AvailableQty: 50, AverageCost: 42})
	db.Create(&models.InventoryStock{ID: uuid.New(), UserID: userID, ProductID: oil, OutletID: outletID, BatchNo: "B1", Quantity: 10, AvailableQty: 10, AverageCost: 110})

	now, _ := NowInUserTimezone(userID)
	today := now.Format("2006-01-02")

	// A sale earlier in the period feeds the usage report.
	fp := flour
	db.Create(&models.StockEntry{ID: uuid.New(), UserID: userID, ProductID: &fp, OutletID: outletID, ItemName: "Flour",
		EntryType: "sale", Quantity: -6, ApprovalStatus: "approved", EntryDate: now})

	// More than on hand is rejected and nothing is written.
	if rec := postConsumption(t, userID, gin.H{
		"outlet_id": outletID, "purpose": "Kitchen use",
		"items": []gin.H{{"product_id": flour, "quantity": 40}, {"product_id": oil, "batch_no": "B1", "quantity": 11}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("over-consumption status = %d: %s", rec.Code, rec.Body.String())
	}
	var n int64
	db.Model(&models.StockEntry{}).Where("entry_type = ?", "consumption").Count(&n)
	if n != 0 {
		t.Fatalf("rejected voucher left %d entries", n)
	}

	// Repeated lines merge; stock drops by the total.
	rec := postConsumption(t, userID, gin.H{
		"outlet_id": outletID, "purpose": "Kitchen use", "notes": "Lunch prep", "entry_date": today,
		"items": []gin.H{
			{"product_id": flour, "quantity": 3},
			{"product_id": flour, "quantity": 2},
			{"product_id": oil, "batch_no": "B1", "quantity": 1.5},
		},
	})
	if rec.Code != http.StatusCreated {
		t.Fatalf("create status = %d: %s", rec.Code, rec.Body.String())
	}
	if rec := postConsumption(t, userID, gin.H{
		"outlet_id": outletID, "purpose": "Damage / wastage",
		"items": []gin.H{{"product_id": flour, "quantity": 1}},
	}); rec.Code != http.StatusCreated {
		t.Fatalf("second create status = %d: %s", rec.Code, rec.Body.String())
	}

	var stock models.InventoryStock
	db.Where("product_id = ?", flour).First(&stock)
	if !approxEq(stock.Quantity, 44) || !approxEq(stock.AvailableQty, 44) {
		t.Fatalf("flour stock = %v/%v, want 44", stock.Quantity, stock.AvailableQty)
	}

	// Future dates are refused.
	tomorrow := now.AddDate(0, 0, 1).Format("2006-01-02")
	if rec := postConsumption(t, userID, gin.H{
		"outlet_id": outletID, "purpose": "Kitchen use", "entry_date": tomorrow,
		"items": []gin.H{{"product_id": flour, "quantity": 1}},
	}); rec.Code != http.StatusBadRequest {
		t.Fatalf("future date status = %d", rec.Code)
	}

	var list consumptionListResp
	callMovementHandler(t, GetStockConsumptions, userID, "from_date="+today+"&to_date="+today, &list)
	if list.Total != 3 || list.Summary.Entries != 3 || !approxEq(list.Summary.TotalQty, 7.5) {
		t.Fatalf("list = total %d, summary %+v", list.Total, list.Summary)
	}
	// 5 kg flour @42 + 1.5 l oil @110 + 1 kg flour @42
	if list.Summary.TotalValue == nil || !approxEq(*list.Summary.TotalValue, 5*42+1.5*110+42) {
		t.Fatalf("total value = %v", list.Summary.TotalValue)
	}
	if len(list.Summary.ByPurpose) != 2 || list.Summary.ByPurpose[0].Purpose != "Kitchen use" || !approxEq(list.Summary.ByPurpose[0].Qty, 6.5) {
		t.Fatalf("by purpose = %+v", list.Summary.ByPurpose)
	}

	var filtered consumptionListResp
	callMovementHandler(t, GetStockConsumptions, userID, "from_date="+today+"&to_date="+today+"&purpose=Damage+%2F+wastage", &filtered)
	if filtered.Total != 1 {
		t.Fatalf("purpose filter total = %d", filtered.Total)
	}
	var searched consumptionListResp
	callMovementHandler(t, GetStockConsumptions, userID, "from_date="+today+"&to_date="+today+"&search=oil", &searched)
	if searched.Total != 1 {
		t.Fatalf("search total = %d", searched.Total)
	}

	var usage usageResp
	callMovementHandler(t, GetStockUsageReport, userID, "from_date="+today+"&to_date="+today, &usage)
	if usage.Total != 2 || usage.Data[0].ProductID != flour {
		t.Fatalf("usage rows = %+v", usage.Data)
	}
	u := usage.Data[0]
	if !approxEq(u.SoldQty, 6) || !approxEq(u.ConsumedQty, 6) || !approxEq(u.UsageQty, 12) ||
		!approxEq(u.AvgDailyUsage, 12) || !approxEq(u.CurrentStock, 44) || u.DaysOfStockLeft == nil || !approxEq(*u.DaysOfStockLeft, 44.0/12) {
		t.Fatalf("flour usage = %+v", u)
	}

	// Deleting a line puts its stock back and drops it from the list.
	var flourLine uuid.UUID
	for _, r := range filtered.Data {
		flourLine = r.ID
	}
	if code := deleteConsumption(t, userID, flourLine); code != http.StatusOK {
		t.Fatalf("delete status = %d", code)
	}
	db.Where("product_id = ?", flour).First(&stock)
	if !approxEq(stock.Quantity, 45) {
		t.Fatalf("flour stock after delete = %v, want 45", stock.Quantity)
	}
	if code := deleteConsumption(t, userID, uuid.New()); code != http.StatusNotFound {
		t.Fatalf("delete missing status = %d", code)
	}

	// Consumption shows in Stock Movement as an outflow.
	mv := runStockMovements(t, userID, "from_date="+today+"&to_date="+today+"&type=consumption&per_page=0")
	if len(mv.Data) != 2 || mv.Data[0].TypeLabel != "Consumption" || mv.Data[0].QtyOut <= 0 {
		t.Fatalf("movement rows = %+v", mv.Data)
	}
}
