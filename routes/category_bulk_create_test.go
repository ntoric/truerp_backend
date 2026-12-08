package routes

import (
	"encoding/json"
	"net/http"
	"testing"
	"truerp/models"

	"github.com/gin-gonic/gin"
)

func TestBulkCreateCategories(t *testing.T) {
	f := newPermFixture(t)
	f.grant("categories.manage")

	if w := f.call("POST /categories", gin.H{"name": "Dairy"}); w.Code != http.StatusCreated {
		t.Fatalf("seed category: %d %s", w.Code, w.Body.String())
	}

	no := false
	w := f.call("POST /categories/bulk/create", gin.H{"categories": []gin.H{
		{"name": "  Snacks  ", "description": " Chips "},
		{"name": "dairy"},
		{"name": "Beverages", "is_active": no},
		{"name": "snacks"},
		{"name": "   "},
	}})
	if w.Code != http.StatusCreated {
		t.Fatalf("bulk create: %d %s", w.Code, w.Body.String())
	}
	var out struct {
		Created      []models.Category `json:"created"`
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
	if out.Created[0].Name != "Snacks" || out.Created[0].Description != "Chips" {
		t.Errorf("names not trimmed: %+v", out.Created[0])
	}
	if out.Skipped[0].Reason != "Already exists" || out.Skipped[1].Reason != "Duplicate in list" {
		t.Errorf("skip reasons: %+v", out.Skipped)
	}

	var bev models.Category
	if err := f.db.Where("name = ?", "Beverages").First(&bev).Error; err != nil {
		t.Fatal(err)
	}
	if bev.IsActive {
		t.Error("Beverages should be stored inactive")
	}
	var dairy int64
	f.db.Model(&models.Category{}).Where("user_id = ? AND LOWER(name) = 'dairy'", bev.UserID).Count(&dairy)
	if dairy != 1 {
		t.Errorf("dairy duplicated: %d rows", dairy)
	}

	if w := f.call("POST /categories/bulk/create", gin.H{"categories": []gin.H{}}); w.Code != http.StatusBadRequest {
		t.Errorf("empty list: want 400, got %d", w.Code)
	}

	f.grant("products.read")
	if w := f.call("POST /categories/bulk/create", gin.H{"categories": []gin.H{{"name": "X"}}}); w.Code != http.StatusForbidden {
		t.Errorf("without categories.manage: want 403, got %d", w.Code)
	}
}
