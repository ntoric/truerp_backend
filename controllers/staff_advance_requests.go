package controllers

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

// Salary advance requests. Staff ask from My Work, for themselves only; whoever
// manages advances approves, which pays the advance out exactly like one given
// from the staff page, or rejects with a note.

const maxAdvanceRequestText = 500

func cleanAdvanceRequestText(s string) (string, bool) {
	s = strings.TrimSpace(s)
	return s, len([]rune(s)) <= maxAdvanceRequestText
}

// advanceRequestJSON leaves out account ids and the internal notes of the advance.
func advanceRequestJSON(r *models.StaffAdvanceRequest) gin.H {
	out := gin.H{
		"id": r.ID, "amount": r.Amount, "reason": r.Reason, "status": r.Status, "created_at": r.CreatedAt,
		"approved_amount": r.ApprovedAmount, "review_note": r.ReviewNote,
		"reviewed_by": r.ReviewedByName, "reviewed_at": r.ReviewedAt,
	}
	if r.Advance != nil {
		out["advance"] = gin.H{
			"advance_number": r.Advance.AdvanceNumber, "advance_date": r.Advance.AdvanceDate,
			"status": r.Advance.Status, "pending_amount": r.Advance.PendingAmount,
		}
	}
	return out
}

// advanceRequestResult answers a request after its transaction.
func advanceRequestResult(c *gin.Context, err error, failure string, code int, body gin.H) bool {
	var refused errMyWorkRefused
	switch {
	case errors.As(err, &refused):
		c.JSON(http.StatusConflict, gin.H{"error": refused.Error()})
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": failure})
	default:
		c.JSON(code, body)
		return true
	}
	return false
}

// closeAdvanceRequest moves a pending request on. The condition is part of the
// update, so of two simultaneous decisions only one takes effect.
func closeAdvanceRequest(tx *gorm.DB, id uuid.UUID, values map[string]interface{}) error {
	res := tx.Model(&models.StaffAdvanceRequest{}).Where("id = ? AND status = ?", id, "pending").Updates(values)
	if res.Error == nil && res.RowsAffected == 0 {
		return errMyWorkRefused("This request is no longer pending. Refresh to see its current status.")
	}
	return res.Error
}

// GetMyAdvanceRequests lists the caller's own requests.
// GET /my-work/advance-requests
func GetMyAdvanceRequests(c *gin.Context) {
	staff, ok := requireMyStaff(c)
	if !ok {
		return
	}
	var rows []models.StaffAdvanceRequest
	if err := utils.DB.Where("user_id = ? AND staff_id = ?", staff.UserID, staff.ID).
		Preload("Advance").Order("created_at DESC").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load your requests"})
		return
	}
	out := make([]gin.H, 0, len(rows))
	for i := range rows {
		out = append(out, advanceRequestJSON(&rows[i]))
	}
	c.JSON(http.StatusOK, gin.H{"requests": out})
}

// CreateMyAdvanceRequest asks for a salary advance. One can be pending at a time.
// POST /my-work/advance-requests {"amount": 2000, "reason": "..."}
func CreateMyAdvanceRequest(c *gin.Context) {
	var input struct {
		Amount float64 `json:"amount"`
		Reason string  `json:"reason"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data"})
		return
	}
	amount := math.Round(input.Amount*100) / 100
	reason, fits := cleanAdvanceRequestText(input.Reason)
	switch {
	case amount <= 0:
		c.JSON(http.StatusBadRequest, gin.H{"error": "Amount must be greater than 0"})
		return
	case reason == "":
		c.JSON(http.StatusBadRequest, gin.H{"error": "Enter a reason for the advance"})
		return
	case !fits:
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Keep the reason within %d characters", maxAdvanceRequestText)})
		return
	}
	staff, ok := requireMyStaff(c)
	if !ok {
		return
	}
	req := models.StaffAdvanceRequest{
		ID: uuid.New(), UserID: staff.UserID, StaffID: staff.ID, Amount: amount, Reason: reason, Status: "pending",
	}
	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		// Locked so that a double tap can't create two.
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&staff, "id = ?", staff.ID).Error; err != nil {
			return err
		}
		if !staff.IsActive {
			return errMyWorkRefused("Your staff record is inactive. Ask your administrator.")
		}
		var pending int64
		if err := tx.Model(&models.StaffAdvanceRequest{}).
			Where("user_id = ? AND staff_id = ? AND status = ?", staff.UserID, staff.ID, "pending").Count(&pending).Error; err != nil {
			return err
		}
		if pending > 0 {
			return errMyWorkRefused("You already have a request waiting for a decision. Withdraw it to send a new one.")
		}
		return tx.Create(&req).Error
	})
	advanceRequestResult(c, err, "Failed to send your request", http.StatusCreated, advanceRequestJSON(&req))
}

// WithdrawMyAdvanceRequest takes back a request nobody has decided on yet.
// POST /my-work/advance-requests/:id/withdraw
func WithdrawMyAdvanceRequest(c *gin.Context) {
	staff, ok := requireMyStaff(c)
	if !ok {
		return
	}
	id, err := uuid.Parse(c.Param("id"))
	var req models.StaffAdvanceRequest
	if err != nil || utils.DB.Where("user_id = ? AND staff_id = ? AND id = ?", staff.UserID, staff.ID, id).First(&req).Error != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Request not found"})
		return
	}
	err = closeAdvanceRequest(utils.DB, req.ID, map[string]interface{}{"status": "withdrawn"})
	advanceRequestResult(c, err, "Failed to withdraw your request", http.StatusOK, gin.H{"id": req.ID, "status": "withdrawn"})
}

// GetAdvanceRequests lists every staff member's requests.
// GET /staff/advance-requests
func GetAdvanceRequests(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	query := utils.DB.Where("user_id = ?", userID)
	if status := c.Query("status"); status != "" {
		query = query.Where("status = ?", status)
	}
	var rows []models.StaffAdvanceRequest
	// Past requests of deleted staff keep their name.
	err := query.Preload("Staff", func(db *gorm.DB) *gorm.DB { return db.Unscoped() }).
		Preload("Advance").Order("created_at DESC").Find(&rows).Error
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load advance requests"})
		return
	}
	out := make([]gin.H, 0, len(rows))
	for i := range rows {
		r := advanceRequestJSON(&rows[i])
		r["staff"] = gin.H{
			"id": rows[i].StaffID, "name": rows[i].Staff.Name, "designation": rows[i].Staff.Designation,
			"deleted": rows[i].Staff.DeletedAt.Valid,
		}
		r["can_review"] = canReviewAdvanceOf(c, rows[i].Staff)
		out = append(out, r)
	}
	// The store's date, which the approval form starts from.
	c.JSON(http.StatusOK, gin.H{"requests": out, "today": myWorkClock(userID).Format("2006-01-02")})
}

// canReviewAdvanceOf: nobody decides on their own request, except super admins,
// who may have no one above them.
func canReviewAdvanceOf(c *gin.Context, staff models.Staff) bool {
	if staff.LoginUserID == nil || *staff.LoginUserID != actorUserID(c) {
		return true
	}
	role, _ := c.Get("role")
	name, _ := role.(string)
	return utils.IsSuperAdminRole(name)
}

// loadAdvanceRequestToReview answers the request itself when it returns false.
func loadAdvanceRequestToReview(c *gin.Context) (req models.StaffAdvanceRequest, ok bool) {
	if !canManageStaffAdvance(c) {
		c.JSON(http.StatusForbidden, gin.H{"error": "You don't have permission to review advance requests"})
		return req, false
	}
	id, err := uuid.Parse(c.Param("id"))
	if err != nil || utils.DB.Where("user_id = ? AND id = ?", c.MustGet("user_id"), id).
		Preload("Staff", func(db *gorm.DB) *gorm.DB { return db.Unscoped() }).First(&req).Error != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Request not found"})
		return req, false
	}
	if !canReviewAdvanceOf(c, req.Staff) {
		c.JSON(http.StatusForbidden, gin.H{"error": "You can't review your own request. Ask another administrator."})
		return req, false
	}
	return req, true
}

func advanceReview(c *gin.Context, status, note string) map[string]interface{} {
	return map[string]interface{}{
		"status": status, "review_note": note, "reviewed_by_id": actorUserID(c),
		"reviewed_by_name": c.GetString("user_name"), "reviewed_at": time.Now(),
	}
}

func auditAdvanceReview(c *gin.Context, req models.StaffAdvanceRequest, action, text string, details map[string]interface{}) {
	CreateAuditLog(req.UserID, c.GetString("user_name"), action, "staff_advance_request", &req.ID, req.Staff.Name,
		text, c.ClientIP(), c.GetHeader("User-Agent"), details, "success", "")
}

// ApproveAdvanceRequest pays the advance out and closes the request, together.
// The amount can be lowered; left out, what was asked for is paid.
// POST /staff/advance-requests/:id/approve
func ApproveAdvanceRequest(c *gin.Context) {
	var input struct {
		Amount        *float64   `json:"amount"`
		AdvanceDate   string     `json:"advance_date"`
		BankAccountID *uuid.UUID `json:"bank_account_id"` // nil = cash in-hand
		Note          string     `json:"note"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data"})
		return
	}
	req, ok := loadAdvanceRequestToReview(c)
	if !ok {
		return
	}
	amount := req.Amount
	if input.Amount != nil {
		amount = math.Round(*input.Amount*100) / 100
	}
	if amount <= 0 || amount > req.Amount {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Amount must be more than 0 and no more than was requested"})
		return
	}
	note, fits := cleanAdvanceRequestText(input.Note)
	if !fits {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Keep the note within %d characters", maxAdvanceRequestText)})
		return
	}
	if input.AdvanceDate == "" {
		input.AdvanceDate = myWorkClock(req.UserID).Format("2006-01-02")
	}
	date, err := parseAttendanceDate(input.AdvanceDate)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Enter a valid payment date"})
		return
	}
	if err := validateUserBankAccount(req.UserID, input.BankAccountID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account"})
		return
	}
	mode := "cash"
	if input.BankAccountID != nil {
		mode = "bank_transfer"
	}
	advance := models.StaffAdvancePayment{
		ID: uuid.New(), UserID: req.UserID, StaffID: req.StaffID, Amount: amount, Reason: req.Reason,
		AdvanceDate: date, PaymentMode: mode, BankAccountID: input.BankAccountID, Notes: note,
	}
	err = utils.DB.Transaction(func(tx *gorm.DB) error {
		values := advanceReview(c, "approved", note)
		values["approved_amount"] = amount
		if err := closeAdvanceRequest(tx, req.ID, values); err != nil {
			return err
		}
		var staff models.Staff
		err := tx.Where("user_id = ? AND id = ?", req.UserID, req.StaffID).First(&staff).Error
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return errMyWorkRefused("This staff record has been deleted, so the advance can't be paid. Reject the request instead.")
		}
		if err != nil {
			return err
		}
		if err := payStaffAdvance(tx, &advance, staff.Name); err != nil {
			return err
		}
		// Only now: the column references the advance.
		return tx.Model(&models.StaffAdvanceRequest{}).Where("id = ?", req.ID).Update("advance_id", advance.ID).Error
	})
	if advanceRequestResult(c, err, "Failed to approve the request", http.StatusOK, gin.H{
		"id": req.ID, "status": "approved", "approved_amount": amount, "advance_id": advance.ID, "advance_number": advance.AdvanceNumber,
	}) {
		auditAdvanceReview(c, req, "approve", fmt.Sprintf("Approved advance request of %s: %s", req.Staff.Name, advance.AdvanceNumber),
			map[string]interface{}{"requested": req.Amount, "approved": amount, "advance_id": advance.ID, "note": note})
	}
}

// RejectAdvanceRequest turns a request down; the note is shown to the staff member.
// POST /staff/advance-requests/:id/reject {"note": "..."}
func RejectAdvanceRequest(c *gin.Context) {
	var input struct {
		Note string `json:"note"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data"})
		return
	}
	note, fits := cleanAdvanceRequestText(input.Note)
	if note == "" || !fits {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Enter a note of up to %d characters saying why it is rejected", maxAdvanceRequestText)})
		return
	}
	req, ok := loadAdvanceRequestToReview(c)
	if !ok {
		return
	}
	err := closeAdvanceRequest(utils.DB, req.ID, advanceReview(c, "rejected", note))
	if advanceRequestResult(c, err, "Failed to reject the request", http.StatusOK, gin.H{"id": req.ID, "status": "rejected"}) {
		auditAdvanceReview(c, req, "reject", fmt.Sprintf("Rejected advance request of %s", req.Staff.Name),
			map[string]interface{}{"requested": req.Amount, "note": note})
	}
}
