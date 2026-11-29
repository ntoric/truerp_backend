package controllers

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func updateAdvanceRequest(t *testing.T, userID, advanceID uuid.UUID, role, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.PUT("/advances/:id", func(c *gin.Context) {
		c.Set("user_id", userID)
		c.Set("user_name", "Tester")
		c.Set("role", role)
		UpdateStaffAdvancePayment(c)
	})
	w := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPut, "/advances/"+advanceID.String(), strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	return w
}

const editAdvanceBody = `{"amount":3500,"advance_date":"2026-08-12T00:00:00Z","reason":"Medical","payment_mode":"cash"}`

func TestUpdateStaffAdvanceRepostsExpense(t *testing.T) {
	db := openAdvanceTestDB(t)
	userID := uuid.New()
	advance := seedAdvanceWithExpense(t, db, userID)
	if err := db.Create(&models.Staff{ID: advance.StaffID, UserID: userID, Name: "Ravi"}).Error; err != nil {
		t.Fatalf("create staff: %v", err)
	}

	w := updateAdvanceRequest(t, userID, advance.ID, "manager", editAdvanceBody)
	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var got models.StaffAdvancePayment
	db.First(&got, "id = ?", advance.ID)
	if got.Amount != 3500 || got.PendingAmount != 3500 || got.Reason != "Medical" || got.ExpenseID == nil || got.AdvanceDate.Day() != 12 {
		t.Fatalf("unexpected advance after edit: %+v", got)
	}

	var expenses []models.Expense
	db.Where("user_id = ?", userID).Find(&expenses)
	if len(expenses) != 1 || expenses[0].Amount != 3500 || expenses[0].ID != *got.ExpenseID {
		t.Fatalf("expected one re-posted expense of 3500, got %+v", expenses)
	}
	var cash []models.CashTransaction
	db.Where("user_id = ?", userID).Find(&cash)
	if len(cash) != 1 || cash[0].Amount != 3500 {
		t.Fatalf("expected one cash entry of 3500, got %+v", cash)
	}
	if p := pendingAdvances(userID, advance.StaffID); p != 3500 {
		t.Fatalf("pending advance = %v, want 3500", p)
	}
}

func TestUpdateStaffAdvanceRules(t *testing.T) {
	db := openAdvanceTestDB(t)
	userID := uuid.New()
	advance := seedAdvanceWithExpense(t, db, userID)
	db.Create(&models.Staff{ID: advance.StaffID, UserID: userID, Name: "Ravi"})

	if w := updateAdvanceRequest(t, userID, advance.ID, "staff", editAdvanceBody); w.Code != http.StatusForbidden {
		t.Fatalf("staff role: expected 403, got %d", w.Code)
	}
	if w := updateAdvanceRequest(t, userID, advance.ID, "admin", `{"amount":0,"advance_date":"2026-08-12T00:00:00Z"}`); w.Code != http.StatusBadRequest {
		t.Fatalf("zero amount: expected 400, got %d", w.Code)
	}

	// Partly recovered manually.
	db.Model(&advance).Updates(map[string]interface{}{"recovered_amount": 500, "pending_amount": 1500, "status": "partial"})
	if w := updateAdvanceRequest(t, userID, advance.ID, "owner", editAdvanceBody); w.Code != http.StatusBadRequest {
		t.Fatalf("partly recovered: expected 400, got %d", w.Code)
	}

	// Recovered through payroll.
	payrollID := uuid.New()
	db.Model(&advance).Updates(map[string]interface{}{"recovered_amount": 0, "pending_amount": 2000, "status": "pending", "recovered_by_payroll_id": payrollID})
	if w := updateAdvanceRequest(t, userID, advance.ID, "owner", editAdvanceBody); w.Code != http.StatusBadRequest {
		t.Fatalf("payroll recovered: expected 400, got %d", w.Code)
	}

	// Cancelled.
	db.Model(&advance).Updates(map[string]interface{}{"recovered_by_payroll_id": nil, "status": "cancelled"})
	if w := updateAdvanceRequest(t, userID, advance.ID, "owner", editAdvanceBody); w.Code != http.StatusBadRequest {
		t.Fatalf("cancelled: expected 400, got %d", w.Code)
	}
}
