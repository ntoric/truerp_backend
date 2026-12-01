package controllers

import (
	"fmt"
	"net/http"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func GetStaffAdvancePayments(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var advances []models.StaffAdvancePayment
	query := utils.DB.Where("user_id = ?", userID).Preload("Staff").Preload("BankAccount")

	if staffID := c.Query("staff_id"); staffID != "" {
		query = query.Where("staff_id = ?", staffID)
	}

	if status := c.Query("status"); status != "" {
		query = query.Where("status = ?", status)
	}

	query, ok := calendarRange(c, query, "advance_date", "from", "to")
	if !ok {
		return
	}

	if search := c.Query("search"); search != "" {
		like := "%" + strings.ToLower(search) + "%"
		query = query.Where("LOWER(reason) LIKE ? OR LOWER(advance_number) LIKE ?", like, like)
	}

	if err := query.Order("advance_date DESC, created_at DESC").Find(&advances).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch advance payments"})
		return
	}

	c.JSON(http.StatusOK, advances)
}

func GetStaffAdvancePayment(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var advance models.StaffAdvancePayment
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Staff").Preload("BankAccount").First(&advance).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Advance payment not found"})
		return
	}

	c.JSON(http.StatusOK, advance)
}

func CreateStaffAdvancePayment(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName = name.(string)
	}

	var input struct {
		StaffID              uuid.UUID  `json:"staff_id" binding:"required"`
		Amount               float64    `json:"amount" binding:"required"`
		Reason               string     `json:"reason"`
		AdvanceDate          time.Time  `json:"advance_date" binding:"required"`
		ExpectedRecoveryDate *time.Time `json:"expected_recovery_date"`
		PaymentMode          string     `json:"payment_mode"`
		BankAccountID        *uuid.UUID `json:"bank_account_id"`
		Reference            string     `json:"reference"`
		Notes                string     `json:"notes"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if input.Amount <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Amount must be greater than 0"})
		return
	}
	if err := validateUserBankAccount(userID, input.BankAccountID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account"})
		return
	}
	paymentMode := input.PaymentMode
	if paymentMode == "" {
		if input.BankAccountID == nil {
			paymentMode = "cash"
		} else {
			paymentMode = "bank_transfer"
		}
	}

	// Validate staff exists
	var staff models.Staff
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, input.StaffID).First(&staff).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Staff not found"})
		return
	}

	advance := models.StaffAdvancePayment{
		ID:                   uuid.New(),
		UserID:               userID,
		StaffID:              input.StaffID,
		Amount:               input.Amount,
		Reason:               input.Reason,
		AdvanceDate:          input.AdvanceDate,
		ExpectedRecoveryDate: input.ExpectedRecoveryDate,
		PaymentMode:          paymentMode,
		BankAccountID:        input.BankAccountID,
		Reference:            input.Reference,
		Notes:                input.Notes,
	}

	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		return payStaffAdvance(tx, &advance, staff.Name)
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create advance payment"})
		return
	}
	utils.DB.Preload("BankAccount").First(&advance, advance.ID)

	// Log advance payment creation
	CreateAuditLog(
		userID,
		userName,
		"create",
		"staff_advance",
		&advance.ID,
		advance.AdvanceNumber,
		fmt.Sprintf("Created staff advance: %s - %s for %s", advance.AdvanceNumber, input.Reason, staff.Name),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"staff_id": input.StaffID,
			"amount":   input.Amount,
			"reason":   input.Reason,
		},
		"success",
		"",
	)

	c.JSON(http.StatusCreated, advance)
}

// payStaffAdvance numbers and saves a new advance, and records its payout.
func payStaffAdvance(tx *gorm.DB, advance *models.StaffAdvancePayment, staffName string) error {
	var count int64
	if err := tx.Model(&models.StaffAdvancePayment{}).Where("user_id = ?", advance.UserID).Count(&count).Error; err != nil {
		return err
	}
	advance.AdvanceNumber = fmt.Sprintf("ADV-%04d", count+1)
	advance.PendingAmount = advance.Amount
	advance.Status = "pending"
	if err := tx.Create(advance).Error; err != nil {
		return err
	}
	return applyStaffAdvanceExpense(tx, advance.UserID, advance, staffName)
}

// applyStaffAdvanceExpense records the advance payout as a Staff Advance expense,
// deducts it from the chosen bank account or cash in-hand, and posts the expense to the general ledger.
func applyStaffAdvanceExpense(tx *gorm.DB, userID uuid.UUID, advance *models.StaffAdvancePayment, staffName string) error {
	if advance.Amount <= 0 {
		return nil
	}
	desc := fmt.Sprintf("Advance salary %s — %s", advance.AdvanceNumber, staffName)
	expense := models.Expense{
		ID:            uuid.New(),
		UserID:        userID,
		ExpenseNumber: nextExpenseNumber(tx, userID),
		Category:      "Staff Advance",
		Description:   desc,
		Amount:        advance.Amount,
		SubTotal:      advance.Amount,
		Date:          advance.AdvanceDate,
		Vendor:        staffName,
		PaymentMode:   advance.PaymentMode,
		BankAccountID: advance.BankAccountID,
		Notes:         advance.Notes,
	}
	if err := tx.Create(&expense).Error; err != nil {
		return err
	}
	item := models.ExpenseItem{
		ID:          uuid.New(),
		ExpenseID:   expense.ID,
		Description: desc,
		Quantity:    1,
		UnitPrice:   advance.Amount,
		Total:       advance.Amount,
	}
	if err := tx.Create(&item).Error; err != nil {
		return err
	}
	if err := recordExpenseCashOut(tx, userID, advance.BankAccountID, advance.Amount, advance.AdvanceDate, expense.ExpenseNumber, desc); err != nil {
		return err
	}
	if err := postExpenseAccounting(tx, userID, &expense); err != nil {
		return err
	}
	advance.ExpenseID = &expense.ID
	return tx.Model(advance).Update("expense_id", expense.ID).Error
}

// reverseStaffAdvanceExpense undoes the Staff Advance expense created for an
// advance payout: the cash/bank entry, the ledger posting and the expense itself.
func reverseStaffAdvanceExpense(tx *gorm.DB, userID uuid.UUID, advance *models.StaffAdvancePayment) error {
	if advance.ExpenseID == nil {
		return nil
	}
	var expense models.Expense
	if err := tx.Where("user_id = ? AND id = ?", userID, *advance.ExpenseID).First(&expense).Error; err != nil {
		if err == gorm.ErrRecordNotFound {
			return nil
		}
		return err
	}
	if err := reverseExpenseCashOut(tx, userID, expense.ExpenseNumber); err != nil {
		return err
	}
	if err := reverseAccountingByRef(tx, userID, "expense", expense.ID); err != nil {
		return err
	}
	if err := tx.Where("expense_id = ?", expense.ID).Delete(&models.ExpenseItem{}).Error; err != nil {
		return err
	}
	return tx.Delete(&expense).Error
}

// canManageStaffAdvance reports whether the caller may edit or cancel advances.
func canManageStaffAdvance(c *gin.Context) bool {
	if access, enforced := utils.GetAccess(c); enforced {
		return access.CanAny("payroll.advances")
	}
	role, _ := c.Get("role")
	switch role {
	case "owner", "super_admin", "admin", "manager":
		return true
	}
	return false
}

// isStaffAdvanceRecovered reports whether any part of the advance has been
// recovered, manually or through payroll. Such advances are locked.
func isStaffAdvanceRecovered(advance *models.StaffAdvancePayment) bool {
	return advance.RecoveredAmount > 0 || advance.RecoveredByPayrollID != nil ||
		advance.Status == "recovered" || advance.Status == "partial"
}

// CancelStaffAdvance voids an advance salary that has not been recovered yet.
// The payout expense and its cash/bank entry are reversed, and the advance is
// kept as "cancelled" (rather than deleted) so the history stays auditable.
func CancelStaffAdvance(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName, _ = name.(string)
	}
	if !canManageStaffAdvance(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "You don't have permission to cancel an advance salary"})
		return
	}
	id := c.Param("id")

	var input struct {
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&input)
	reason := strings.TrimSpace(input.Reason)
	if reason == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Reason is required to cancel an advance"})
		return
	}

	var advance models.StaffAdvancePayment
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&advance).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Advance payment not found"})
		return
	}
	if advance.Status == "cancelled" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Advance is already cancelled"})
		return
	}
	if isStaffAdvanceRecovered(&advance) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "This advance has already been (partly) recovered and cannot be cancelled"})
		return
	}

	now := time.Now()
	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := reverseStaffAdvanceExpense(tx, userID, &advance); err != nil {
			return err
		}
		return tx.Model(&advance).Updates(map[string]interface{}{
			"status":         "cancelled",
			"pending_amount": 0,
			"expense_id":     nil,
			"cancel_reason":  reason,
			"cancelled_at":   now,
			"cancelled_by":   userName,
		}).Error
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to cancel advance payment"})
		return
	}

	CreateAuditLog(
		userID,
		userName,
		"cancel",
		"staff_advance",
		&advance.ID,
		advance.AdvanceNumber,
		fmt.Sprintf("Cancelled staff advance: %s", advance.AdvanceNumber),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"amount": advance.Amount,
			"reason": reason,
		},
		"success",
		"",
	)

	utils.DB.Preload("BankAccount").First(&advance, advance.ID)
	c.JSON(http.StatusOK, advance)
}

// UpdateStaffAdvancePayment edits an advance that has not been recovered yet.
// Only the payout details (amount, date, account, reason, notes) can change;
// the old Staff Advance expense and its cash/bank entry are reversed and
// re-posted with the new values so balances and the ledger stay correct.
func UpdateStaffAdvancePayment(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName, _ = name.(string)
	}
	if !canManageStaffAdvance(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "You don't have permission to edit an advance salary"})
		return
	}
	id := c.Param("id")

	var input struct {
		Amount               float64    `json:"amount" binding:"required"`
		Reason               string     `json:"reason"`
		AdvanceDate          time.Time  `json:"advance_date" binding:"required"`
		ExpectedRecoveryDate *time.Time `json:"expected_recovery_date"`
		PaymentMode          string     `json:"payment_mode"`
		BankAccountID        *uuid.UUID `json:"bank_account_id"`
		Reference            string     `json:"reference"`
		Notes                string     `json:"notes"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if input.Amount <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Amount must be greater than 0"})
		return
	}
	if err := validateUserBankAccount(userID, input.BankAccountID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account"})
		return
	}
	paymentMode := input.PaymentMode
	if paymentMode == "" {
		if input.BankAccountID == nil {
			paymentMode = "cash"
		} else {
			paymentMode = "bank_transfer"
		}
	}

	var advance models.StaffAdvancePayment
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&advance).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Advance payment not found"})
		return
	}
	if advance.Status == "cancelled" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "A cancelled advance cannot be edited"})
		return
	}
	if isStaffAdvanceRecovered(&advance) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "This advance has already been (partly) recovered and cannot be edited"})
		return
	}

	var staff models.Staff
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, advance.StaffID).First(&staff).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Staff not found"})
		return
	}

	before := map[string]interface{}{
		"amount":       advance.Amount,
		"advance_date": advance.AdvanceDate,
		"payment_mode": advance.PaymentMode,
	}

	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := reverseStaffAdvanceExpense(tx, userID, &advance); err != nil {
			return err
		}
		if err := tx.Model(&advance).Updates(map[string]interface{}{
			"amount":                 input.Amount,
			"pending_amount":         input.Amount,
			"reason":                 input.Reason,
			"advance_date":           input.AdvanceDate,
			"expected_recovery_date": input.ExpectedRecoveryDate,
			"payment_mode":           paymentMode,
			"bank_account_id":        input.BankAccountID,
			"reference":              input.Reference,
			"notes":                  input.Notes,
			"expense_id":             nil,
		}).Error; err != nil {
			return err
		}
		if err := tx.First(&advance, advance.ID).Error; err != nil {
			return err
		}
		return applyStaffAdvanceExpense(tx, userID, &advance, staff.Name)
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update advance payment"})
		return
	}

	CreateAuditLog(
		userID,
		userName,
		"update",
		"staff_advance",
		&advance.ID,
		advance.AdvanceNumber,
		fmt.Sprintf("Updated staff advance: %s", advance.AdvanceNumber),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"before":       before,
			"amount":       input.Amount,
			"advance_date": input.AdvanceDate,
			"payment_mode": paymentMode,
		},
		"success",
		"",
	)

	utils.DB.Preload("BankAccount").First(&advance, advance.ID)
	c.JSON(http.StatusOK, advance)
}

func DeleteStaffAdvancePayment(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName = name.(string)
	}
	id := c.Param("id")

	var advance models.StaffAdvancePayment
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&advance).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Advance payment not found"})
		return
	}

	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := reverseStaffAdvanceExpense(tx, userID, &advance); err != nil {
			return err
		}
		return tx.Delete(&advance).Error
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete advance payment"})
		return
	}

	// Log advance payment deletion
	CreateAuditLog(
		userID,
		userName,
		"delete",
		"staff_advance",
		&advance.ID,
		advance.AdvanceNumber,
		fmt.Sprintf("Deleted staff advance: %s", advance.AdvanceNumber),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"amount": advance.Amount,
			"reason": advance.Reason,
		},
		"success",
		"",
	)

	c.JSON(http.StatusOK, gin.H{"message": "Advance payment deleted successfully"})
}

func RecoverStaffAdvance(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName = name.(string)
	}
	id := c.Param("id")

	var input struct {
		RecoveryAmount float64 `json:"recovery_amount" binding:"required"`
		Notes          string  `json:"notes"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var advance models.StaffAdvancePayment
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&advance).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Advance payment not found"})
		return
	}

	if advance.Status == "cancelled" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "A cancelled advance cannot be recovered"})
		return
	}

	// Validate recovery amount
	if input.RecoveryAmount <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Recovery amount must be greater than 0"})
		return
	}

	if input.RecoveryAmount > advance.PendingAmount {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Recovery amount cannot exceed pending amount"})
		return
	}

	// Update recovery details
	newRecoveredAmount := advance.RecoveredAmount + input.RecoveryAmount
	newPendingAmount := advance.PendingAmount - input.RecoveryAmount
	newStatus := "partial"

	if newPendingAmount == 0 {
		newStatus = "recovered"
	}

	updates := map[string]interface{}{
		"recovered_amount": newRecoveredAmount,
		"pending_amount":   newPendingAmount,
		"status":           newStatus,
	}

	if newPendingAmount == 0 {
		updates["is_recovered"] = true
	}

	if err := utils.DB.Model(&advance).Updates(updates).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to recover advance payment"})
		return
	}

	// Log recovery
	CreateAuditLog(
		userID,
		userName,
		"update",
		"staff_advance",
		&advance.ID,
		advance.AdvanceNumber,
		fmt.Sprintf("Recovered %s from advance payment: %s", fmt.Sprintf("%.2f", input.RecoveryAmount), advance.AdvanceNumber),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"recovery_amount":   input.RecoveryAmount,
			"remaining_pending": newPendingAmount,
		},
		"success",
		"",
	)

	c.JSON(http.StatusOK, gin.H{
		"message":          "Advance payment recovered successfully",
		"recovered_amount": newRecoveredAmount,
		"pending_amount":   newPendingAmount,
		"status":           newStatus,
	})
}

func GetStaffAdvanceStats(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	staffID := c.Query("staff_id")

	var stats struct {
		TotalAdvances     float64 `json:"total_advances"`
		TotalRecovered    float64 `json:"total_recovered"`
		TotalPending      float64 `json:"total_pending"`
		PendingAdvances   int64   `json:"pending_advances"`
		RecoveredAdvances int64   `json:"recovered_advances"`
		ThisMonth         float64 `json:"this_month"`
	}

	query := utils.DB.Model(&models.StaffAdvancePayment{}).Where("user_id = ? AND status <> ?", userID, "cancelled")
	if staffID != "" {
		query = query.Where("staff_id = ?", staffID)
	}

	// Total advances
	query.Select("COALESCE(SUM(amount), 0)").Scan(&stats.TotalAdvances)

	// Total recovered and pending
	query.Select("COALESCE(SUM(recovered_amount), 0)").Scan(&stats.TotalRecovered)
	query.Select("COALESCE(SUM(pending_amount), 0)").Scan(&stats.TotalPending)

	// Pending and recovered counts
	query.Where("status = ?", "pending").Or("status = ?", "partial").Count(&stats.PendingAdvances)
	query.Where("status = ?", "recovered").Count(&stats.RecoveredAdvances)

	// This month
	now := time.Now()
	startOfMonth := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, now.Location())
	monthQuery := utils.DB.Model(&models.StaffAdvancePayment{}).Where("user_id = ? AND advance_date >= ? AND status <> ?", userID, startOfMonth, "cancelled")
	if staffID != "" {
		monthQuery = monthQuery.Where("staff_id = ?", staffID)
	}
	monthQuery.Select("COALESCE(SUM(amount), 0)").Scan(&stats.ThisMonth)

	c.JSON(http.StatusOK, stats)
}

func GetNextAdvanceNumber(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var count int64
	utils.DB.Model(&models.StaffAdvancePayment{}).Where("user_id = ?", userID).Count(&count)

	nextNum := fmt.Sprintf("ADV-%04d", count+1)
	c.JSON(http.StatusOK, gin.H{"advance_number": nextNum})
}
