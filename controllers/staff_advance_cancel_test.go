package controllers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func cancelAdvanceRequest(t *testing.T, userID, advanceID uuid.UUID, role string) *httptest.ResponseRecorder {
	return cancelAdvanceRequestWithBody(t, userID, advanceID, role, `{"reason":"Given by mistake"}`)
}

func cancelAdvanceRequestWithBody(t *testing.T, userID, advanceID uuid.UUID, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.POST("/advances/:id/cancel", func(c *gin.Context) {
		c.Set("user_id", userID)
		c.Set("user_name", "Tester")
		c.Set("role", role)
		CancelStaffAdvance(c)
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/advances/"+advanceID.String()+"/cancel", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

func seedAdvanceWithExpense(t *testing.T, db *gorm.DB, userID uuid.UUID) models.StaffAdvancePayment {
	t.Helper()
	advance := models.StaffAdvancePayment{
		ID:            uuid.New(),
		UserID:        userID,
		StaffID:       uuid.New(),
		AdvanceNumber: "ADV-0001",
		Amount:        2000,
		AdvanceDate:   time.Date(2026, 8, 10, 0, 0, 0, 0, time.UTC),
		PendingAmount: 2000,
		PaymentMode:   "cash",
		Status:        "pending",
	}
	if err := db.Create(&advance).Error; err != nil {
		t.Fatalf("create advance: %v", err)
	}
	if err := db.Transaction(func(tx *gorm.DB) error {
		return applyStaffAdvanceExpense(tx, userID, &advance, "Ravi")
	}); err != nil {
		t.Fatalf("apply expense: %v", err)
	}
	return advance
}

func TestCancelStaffAdvanceReversesExpense(t *testing.T) {
	db := openAdvanceTestDB(t)
	userID := uuid.New()
	advance := seedAdvanceWithExpense(t, db, userID)

	w := cancelAdvanceRequest(t, userID, advance.ID, "manager")
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var got models.StaffAdvancePayment
	db.First(&got, "id = ?", advance.ID)
	if got.Status != "cancelled" || got.PendingAmount != 0 || got.ExpenseID != nil || got.CancelReason != "Given by mistake" {
		t.Fatalf("unexpected advance after cancel: %+v", got)
	}
	var expenses int64
	db.Model(&models.Expense{}).Where("user_id = ?", userID).Count(&expenses)
	if expenses != 0 {
		t.Fatalf("expected expense reversed, found %d", expenses)
	}
	var cash int64
	db.Model(&models.CashTransaction{}).Where("user_id = ?", userID).Count(&cash)
	if cash != 0 {
		t.Fatalf("expected cash entry reversed, found %d", cash)
	}
	if p := pendingAdvances(userID, advance.StaffID); p != 0 {
		t.Fatalf("cancelled advance still pending: %v", p)
	}

	// Second cancel is rejected.
	if w := cancelAdvanceRequest(t, userID, advance.ID, "admin"); w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on re-cancel, got %d", w.Code)
	}
}

func TestCancelStaffAdvanceRules(t *testing.T) {
	db := openAdvanceTestDB(t)
	userID := uuid.New()
	advance := seedAdvanceWithExpense(t, db, userID)

	for _, body := range []string{`{}`, `{"reason":"   "}`, ``} {
		if w := cancelAdvanceRequestWithBody(t, userID, advance.ID, "admin", body); w.Code != http.StatusBadRequest {
			t.Fatalf("missing reason %q: expected 400, got %d", body, w.Code)
		}
	}

	if w := cancelAdvanceRequest(t, userID, advance.ID, "staff"); w.Code != http.StatusForbidden {
		t.Fatalf("staff role: expected 403, got %d", w.Code)
	}

	db.Model(&advance).Updates(map[string]interface{}{"recovered_amount": 500, "pending_amount": 1500, "status": "partial"})
	if w := cancelAdvanceRequest(t, userID, advance.ID, "owner"); w.Code != http.StatusBadRequest {
		t.Fatalf("partly recovered: expected 400, got %d", w.Code)
	}
}
