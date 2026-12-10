package controllers

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func at(s string) time.Time {
	t, err := time.ParseInLocation("2006-01-02 15:04", s, time.UTC)
	if err != nil {
		panic(err)
	}
	return t
}

func TestPromotionLiveAt(t *testing.T) {
	base := models.Promotion{IsActive: true, Recurrence: "none"}

	cases := []struct {
		name string
		mod  func(p *models.Promotion)
		when string
		want bool
	}{
		{"always on", func(p *models.Promotion) {}, "2026-12-09 10:00", true},
		{"inactive", func(p *models.Promotion) { p.IsActive = false }, "2026-12-09 10:00", false},
		{"before period", func(p *models.Promotion) { p.StartDate = "2026-12-10" }, "2026-12-09 10:00", false},
		{"on start day", func(p *models.Promotion) { p.StartDate = "2026-12-09" }, "2026-12-09 00:00", true},
		{"on end day", func(p *models.Promotion) { p.EndDate = "2026-12-09" }, "2026-12-09 23:59", true},
		{"after period", func(p *models.Promotion) { p.EndDate = "2026-12-08" }, "2026-12-09 10:00", false},
		// 2026-12-09 is a Wednesday (3).
		{"weekly match", func(p *models.Promotion) { p.Recurrence = "weekly"; p.Weekdays = models.IntList{3, 6} }, "2026-12-09 10:00", true},
		{"weekly miss", func(p *models.Promotion) { p.Recurrence = "weekly"; p.Weekdays = models.IntList{0, 6} }, "2026-12-09 10:00", false},
		{"monthly match", func(p *models.Promotion) { p.Recurrence = "monthly"; p.MonthDays = models.IntList{1, 9} }, "2026-12-09 10:00", true},
		{"monthly miss", func(p *models.Promotion) { p.Recurrence = "monthly"; p.MonthDays = models.IntList{1} }, "2026-12-09 10:00", false},
		{"monthly 31 on short month end", func(p *models.Promotion) { p.Recurrence = "monthly"; p.MonthDays = models.IntList{31} }, "2026-11-30 10:00", true},
		{"monthly 31 not on 29th", func(p *models.Promotion) { p.Recurrence = "monthly"; p.MonthDays = models.IntList{31} }, "2026-11-29 10:00", false},
		{"month of year match", func(p *models.Promotion) { p.Months = models.IntList{12} }, "2026-12-09 10:00", true},
		{"month of year miss", func(p *models.Promotion) { p.Months = models.IntList{1} }, "2026-12-09 10:00", false},
		{"time window in", func(p *models.Promotion) { p.StartTime = "09:00"; p.EndTime = "12:00" }, "2026-12-09 11:59", true},
		{"time window end exclusive", func(p *models.Promotion) { p.StartTime = "09:00"; p.EndTime = "12:00" }, "2026-12-09 12:00", false},
		{"overnight in", func(p *models.Promotion) { p.StartTime = "22:00"; p.EndTime = "02:00" }, "2026-12-09 01:00", true},
		{"overnight out", func(p *models.Promotion) { p.StartTime = "22:00"; p.EndTime = "02:00" }, "2026-12-09 12:00", false},
	}
	for _, tc := range cases {
		p := base
		tc.mod(&p)
		if got := PromotionLiveAt(p, at(tc.when)); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
}

func TestBuildPromotionValidation(t *testing.T) {
	ok := promotionInput{Name: "Weekend", Scope: "product", DiscountType: "percent", DiscountValue: 10,
		Recurrence: "weekly", Weekdays: []int{6, 0, 6, 9}}
	p, msg := buildPromotion(ok)
	if msg != "" {
		t.Fatalf("unexpected error: %s", msg)
	}
	if len(p.Weekdays) != 2 || p.Weekdays[0] != 0 || p.Weekdays[1] != 6 || p.ApplyTo != "all" || !p.IsActive {
		t.Fatalf("not normalized: %+v", p)
	}

	bad := []promotionInput{
		{Scope: "product", DiscountType: "percent", DiscountValue: 10},
		{Name: "x", Scope: "invoice", DiscountType: "fixed_price", DiscountValue: 10},
		{Name: "x", DiscountType: "percent", DiscountValue: 120},
		{Name: "x", DiscountType: "flat", DiscountValue: 0},
		{Name: "x", DiscountType: "flat", DiscountValue: 5, ApplyTo: "products"},
		{Name: "x", DiscountType: "flat", DiscountValue: 5, Recurrence: "weekly"},
		{Name: "x", DiscountType: "flat", DiscountValue: 5, StartDate: "2026-12-10", EndDate: "2026-12-01"},
		{Name: "x", DiscountType: "flat", DiscountValue: 5, StartTime: "09:00"},
		{Name: "x", DiscountType: "flat", DiscountValue: 5, StartTime: "9am", EndTime: "11:00"},
	}
	for i, in := range bad {
		if _, msg := buildPromotion(in); msg == "" {
			t.Errorf("case %d: expected validation error", i)
		}
	}

	// Fixed price of 0 (free item) is allowed.
	if _, msg := buildPromotion(promotionInput{Name: "Free", DiscountType: "fixed_price", DiscountValue: 0}); msg != "" {
		t.Errorf("free item rejected: %s", msg)
	}
}

func TestPromotionCRUD(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open("file::memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.AutoMigrate(&models.Business{}, &models.Promotion{}); err != nil {
		t.Fatal(err)
	}
	prev := utils.DB
	utils.DB = db
	t.Cleanup(func() { utils.DB = prev })

	userID := uuid.New()
	r := gin.New()
	r.Use(func(c *gin.Context) { c.Set("user_id", userID); c.Next() })
	r.GET("/promotions", ListPromotions)
	r.POST("/promotions", CreatePromotion)
	r.PUT("/promotions/:id", UpdatePromotion)
	r.DELETE("/promotions/:id", DeletePromotion)

	do := func(method, path, body string) (int, map[string]interface{}) {
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		var out map[string]interface{}
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	code, created := do("POST", "/promotions", `{"name":"Tue deal","scope":"product","apply_to":"categories","categories":["Snacks"],"discount_type":"fixed_price","discount_value":49,"recurrence":"weekly","weekdays":[2],"is_active":false}`)
	if code != 201 {
		t.Fatalf("create: %d %v", code, created)
	}
	id := created["id"].(string)
	if created["is_active"] != false {
		t.Fatalf("inactive flag lost: %v", created)
	}

	code, updated := do("PUT", "/promotions/"+id, `{"name":"Tue deal 2","scope":"invoice","discount_type":"percent","discount_value":5,"min_amount":500,"is_active":true}`)
	if code != 200 || updated["name"] != "Tue deal 2" || updated["scope"] != "invoice" || updated["is_active"] != true {
		t.Fatalf("update: %d %v", code, updated)
	}
	if cats := updated["categories"].([]interface{}); len(cats) != 0 {
		t.Fatalf("categories not cleared for invoice scope: %v", cats)
	}
	if updated["recurrence"] != "none" || len(updated["weekdays"].([]interface{})) != 0 {
		t.Fatalf("recurrence not reset: %v", updated)
	}

	code, list := do("GET", "/promotions?active=true", "")
	if code != 200 || len(list["promotions"].([]interface{})) != 1 {
		t.Fatalf("list: %d %v", code, list)
	}
	if live := list["promotions"].([]interface{})[0].(map[string]interface{})["live_now"]; live != true {
		t.Fatalf("expected live_now: %v", live)
	}

	if code, _ := do("DELETE", "/promotions/"+id, ""); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if code, _ := do("DELETE", "/promotions/"+id, ""); code != 404 {
		t.Fatalf("second delete: %d", code)
	}
}
