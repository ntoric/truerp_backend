package routes

import (
	"encoding/json"
	"net/http"
	"testing"
	"truerp/models"

	"github.com/gin-gonic/gin"
)

func TestBulkCreateExpenseCategories(t *testing.T) {
	f := newPermFixture(t)
	f.grant("expense_categories.manage")

	if w := f.call("POST /expense-categories", gin.H{"name": "Rent"}); w.Code != http.StatusCreated {
		t.Fatalf("seed category: %d %s", w.Code, w.Body.String())
	}

	w := f.call("POST /expense-categories/bulk/create", gin.H{"categories": []gin.H{
		{"name": " Fuel ", "description": " Vehicle fuel "},
		{"name": "rent"},
		{"name": "Courier", "is_active": false},
		{"name": "FUEL"},
		{"name": ""},
	}})
	if w.Code != http.StatusCreated {
		t.Fatalf("bulk create: %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Created      []models.ExpenseCategory `json:"created"`
		Skipped      []struct{ Name, Reason string }
		CreatedCount int `json:"created_count"`
		SkippedCount int `json:"skipped_count"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out.CreatedCount != 2 || out.SkippedCount != 2 {
		t.Fatalf("want 2 created / 2 skipped, got %+v", out)
	}
	if out.Created[0].Name != "Fuel" || out.Created[0].Description != "Vehicle fuel" {
		t.Errorf("not trimmed: %+v", out.Created[0])
	}
	if out.Created[1].IsActive {
		t.Error("Courier should come back inactive")
	}
	if out.Skipped[0].Reason != "Already exists" || out.Skipped[1].Reason != "Duplicate in list" {
		t.Errorf("skip reasons: %+v", out.Skipped)
	}

	var courier models.ExpenseCategory
	if err := f.db.Where("name = ?", "Courier").First(&courier).Error; err != nil {
		t.Fatal(err)
	}
	if courier.IsActive {
		t.Error("Courier should be stored inactive")
	}
	for _, name := range []string{"Fuel", "Courier"} {
		var n int64
		f.db.Model(&models.Account{}).
			Where("user_id = ? AND account_type = 'expense' AND name = ?", courier.UserID, name).
			Count(&n)
		if n != 1 {
			t.Errorf("%s: want 1 expense ledger account, got %d", name, n)
		}
	}

	if w := f.call("POST /expense-categories/bulk/create", gin.H{"categories": []gin.H{}}); w.Code != http.StatusBadRequest {
		t.Errorf("empty list: want 400, got %d", w.Code)
	}

	f.grant("expenses.read")
	if w := f.call("POST /expense-categories/bulk/create", gin.H{"categories": []gin.H{{"name": "X"}}}); w.Code != http.StatusForbidden {
		t.Errorf("without expense_categories.manage: want 403, got %d", w.Code)
	}
}
