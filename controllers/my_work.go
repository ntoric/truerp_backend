package controllers

import (
	"errors"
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

// Self-service for staff ("My Work"): everything here is about the staff record
// linked to the signed-in user. The record always comes from the session, never
// from the request, and responses are built field by field so that internal
// notes, account ids and identity numbers stay out of them.

// openShiftWindow is how long after checking in someone can still check out,
// so shifts that end after midnight work.
const openShiftWindow = 16 * time.Hour

// myWorkNow is replaced in tests.
var myWorkNow = time.Now

type myAttendance struct {
	ID           uuid.UUID  `json:"id"`
	Date         string     `json:"date"`
	Status       string     `json:"status"`
	CheckInTime  *time.Time `json:"check_in_time"`
	CheckOutTime *time.Time `json:"check_out_time"`
	WorkHours    float64    `json:"work_hours"`
}

func toMyAttendance(a *models.Attendance) *myAttendance {
	if a == nil {
		return nil
	}
	return &myAttendance{a.ID, a.Date.Format("2006-01-02"), a.Status, a.CheckInTime, a.CheckOutTime, a.WorkHours}
}

// myStaff loads the caller's staff record in the active store.
func myStaff(c *gin.Context) (staff models.Staff, linked bool, err error) {
	err = utils.DB.Where("user_id = ? AND login_user_id = ?", c.MustGet("user_id"), actorUserID(c)).First(&staff).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return staff, false, nil
	}
	return staff, err == nil, err
}

// requireMyStaff is myStaff, answering the request when there is no record.
func requireMyStaff(c *gin.Context) (models.Staff, bool) {
	staff, linked, err := myStaff(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load your staff record"})
		return staff, false
	}
	if !linked {
		c.JSON(http.StatusNotFound, gin.H{
			"error": "Your login isn't linked to a staff record. Ask your administrator to link it.",
			"code":  "staff_not_linked",
		})
		return staff, false
	}
	return staff, true
}

// myWorkClock is the current time in the store's timezone, so that the server
// decides which day is being marked.
func myWorkClock(userID uuid.UUID) time.Time {
	return myWorkNow().In(dailyProfitUserLocation(userID))
}

func myAttendanceOn(db *gorm.DB, staff models.Staff, day string) (*models.Attendance, error) {
	var rows []models.Attendance
	err := attendanceOnDate(db.Where("user_id = ? AND staff_id = ?", staff.UserID, staff.ID), day).
		Order("updated_at DESC, created_at DESC").Limit(1).Find(&rows).Error
	if err != nil || len(rows) == 0 {
		return nil, err
	}
	return &rows[0], nil
}

// myOpenShift is the latest check-in that can still be checked out.
func myOpenShift(db *gorm.DB, staff models.Staff, now time.Time) (*models.Attendance, error) {
	var rows []models.Attendance
	err := attendanceBetweenDates(db.Where("user_id = ? AND staff_id = ?", staff.UserID, staff.ID),
		now.AddDate(0, 0, -1).Format("2006-01-02"), now.Format("2006-01-02")).
		Order("date DESC, updated_at DESC").Find(&rows).Error
	if err != nil {
		return nil, err
	}
	for i := range rows {
		a := &rows[i]
		working := a.Status == "present" || a.Status == "half_day"
		if working && a.CheckInTime != nil && a.CheckOutTime == nil && now.Sub(*a.CheckInTime) < openShiftWindow {
			return a, nil
		}
	}
	return nil, nil
}

// GetMyWork tells the page who the caller is as staff and what it may show.
// GET /my-work
func GetMyWork(c *gin.Context) {
	staff, linked, err := myStaff(c)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load your staff record"})
		return
	}
	can := gin.H{}
	for _, section := range []string{"attendance", "mark", "salary", "payroll", "advances", "request"} {
		can[section] = utils.Can(c, "my_work."+section)
	}
	if !linked {
		c.JSON(http.StatusOK, gin.H{"linked": false, "can": can})
		return
	}
	now := myWorkClock(staff.UserID)
	resp := gin.H{
		"linked": true,
		"can":    can,
		"today":  now.Format("2006-01-02"),
		"staff": gin.H{
			"name": staff.Name, "phone": staff.Phone, "email": staff.Email, "designation": staff.Designation,
			"department": staff.Department, "joining_date": staff.JoiningDate, "is_active": staff.IsActive,
		},
	}
	if utils.Can(c, "my_work.attendance", "my_work.mark") {
		marked, err := myAttendanceOn(utils.DB, staff, now.Format("2006-01-02"))
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load attendance"})
			return
		}
		open, err := myOpenShift(utils.DB, staff, now)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load attendance"})
			return
		}
		resp["attendance"], resp["open_shift"] = toMyAttendance(marked), toMyAttendance(open)
	}
	c.JSON(http.StatusOK, resp)
}

// GetMyAttendance lists the caller's attendance with totals for the range.
// GET /my-work/attendance?start_date=&end_date=
func GetMyAttendance(c *gin.Context) {
	staff, ok := requireMyStaff(c)
	if !ok {
		return
	}
	query, ok := calendarRange(c, utils.DB.Where("user_id = ? AND staff_id = ?", staff.UserID, staff.ID), "date", "start_date", "end_date")
	if !ok {
		return
	}
	var rows []models.Attendance
	if err := query.Order("date DESC, updated_at DESC").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load attendance"})
		return
	}
	records := make([]*myAttendance, 0, len(rows))
	counts := map[string]int{"present": 0, "absent": 0, "half_day": 0, "paid_leave": 0, "weekly_off": 0}
	var hours, payable float64
	for i := range rows {
		records = append(records, toMyAttendance(&rows[i]))
		counts[rows[i].Status]++
		hours += rows[i].WorkHours
		payable += payableWeight(rows[i].Status)
	}
	c.JSON(http.StatusOK, gin.H{
		"records": records,
		"summary": gin.H{"counts": counts, "work_hours": hours, "payable_days": payable},
	})
}

// errMyWorkRefused carries a message for the caller out of a transaction.
type errMyWorkRefused string

func (e errMyWorkRefused) Error() string { return string(e) }

// changeMyAttendance runs change with the staff row locked, so that a double
// tap can't create two records for a day (payroll would pay both).
func changeMyAttendance(c *gin.Context, change func(tx *gorm.DB, staff models.Staff, now time.Time) (*models.Attendance, error)) {
	staff, ok := requireMyStaff(c)
	if !ok {
		return
	}
	var saved *models.Attendance
	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Clauses(clause.Locking{Strength: "UPDATE"}).First(&staff, "id = ?", staff.ID).Error; err != nil {
			return err
		}
		if !staff.IsActive {
			return errMyWorkRefused("Your staff record is inactive. Ask your administrator.")
		}
		var err error
		saved, err = change(tx, staff, myWorkClock(staff.UserID))
		return err
	})
	var refused errMyWorkRefused
	switch {
	case errors.As(err, &refused):
		c.JSON(http.StatusConflict, gin.H{"error": refused.Error()})
	case err != nil:
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save attendance"})
	default:
		c.JSON(http.StatusOK, toMyAttendance(saved))
	}
}

// MarkMyAttendance marks the caller for today, at the server's time: present
// and half_day check in, absent doesn't. Leave and weekly offs are paid, so
// only whoever manages attendance can mark those; what they marked stands.
// POST /my-work/attendance {"status": "present"}
func MarkMyAttendance(c *gin.Context) {
	var input struct {
		Status string `json:"status"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data"})
		return
	}
	status := strings.ToLower(strings.TrimSpace(input.Status))
	if status != "present" && status != "half_day" && status != "absent" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "You can only mark yourself present, half day or absent"})
		return
	}
	changeMyAttendance(c, func(tx *gorm.DB, staff models.Staff, now time.Time) (*models.Attendance, error) {
		day := now.Format("2006-01-02")
		existing, err := myAttendanceOn(tx, staff, day)
		if err != nil {
			return nil, err
		}
		if existing != nil {
			working := existing.Status == "present" || existing.Status == "half_day"
			if existing.Status != status || !working || existing.CheckInTime != nil {
				return nil, errMyWorkRefused("Today is already marked as " + strings.ReplaceAll(existing.Status, "_", " ") +
					". Ask your manager if it needs to change.")
			}
			// Marked by a manager without times: only add the check-in.
			existing.CheckInTime = &now
			return existing, tx.Model(existing).Update("check_in_time", now).Error
		}
		date, err := parseAttendanceDate(day)
		if err != nil {
			return nil, err
		}
		// Hours stay 0 until checking out; payroll goes by the status.
		a := models.Attendance{
			ID: uuid.New(), UserID: staff.UserID, StaffID: staff.ID, Date: date, Status: status,
		}
		if status != "absent" {
			a.CheckInTime = &now
		}
		return &a, tx.Create(&a).Error
	})
}

// CheckOutMyAttendance ends the caller's open shift.
// POST /my-work/attendance/check-out
func CheckOutMyAttendance(c *gin.Context) {
	changeMyAttendance(c, func(tx *gorm.DB, staff models.Staff, now time.Time) (*models.Attendance, error) {
		open, err := myOpenShift(tx, staff, now)
		if err != nil {
			return nil, err
		}
		if open == nil {
			return nil, errMyWorkRefused("You have no open check-in to check out from.")
		}
		open.CheckOutTime, open.WorkHours = &now, calculateWorkHours(open.CheckInTime, &now)
		return open, tx.Model(open).Updates(map[string]interface{}{
			"check_out_time": now, "work_hours": open.WorkHours,
		}).Error
	})
}

// GetMySalary shows the caller's pay rate and what is due.
// GET /my-work/salary
func GetMySalary(c *gin.Context) {
	staff, ok := requireMyStaff(c)
	if !ok {
		return
	}
	account := strings.TrimSpace(string(staff.AccountNumber))
	if len(account) > 4 {
		account = "••••" + account[len(account)-4:]
	}
	c.JSON(http.StatusOK, gin.H{
		"salary":         staff.Salary,
		"salary_type":    staff.SalaryType,
		"bank_name":      staff.BankName,
		"account_number": account,
		"ifsc_code":      staff.IFSCCode,
		"balance":        loadStaffBalance(staff),
	})
}

// GetMyPayrolls lists the caller's payrolls with the payments made on each.
// GET /my-work/payroll
func GetMyPayrolls(c *gin.Context) {
	staff, ok := requireMyStaff(c)
	if !ok {
		return
	}
	var rows []models.Payroll
	err := utils.DB.Where("user_id = ? AND staff_id = ?", staff.UserID, staff.ID).
		Preload("Payments", func(db *gorm.DB) *gorm.DB { return db.Order("payment_date DESC, created_at DESC") }).
		Order("payment_date DESC, created_at DESC").Find(&rows).Error
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load payrolls"})
		return
	}
	payrolls := make([]gin.H, 0, len(rows))
	var totalPaid, totalDue float64
	for _, p := range rows {
		cancelled := p.Status == "cancelled"
		paid := p.PaidAmount
		if p.Status == "paid" && paid <= 0 {
			paid = p.NetSalary // paid before paid_amount existed
		}
		due := p.NetSalary - paid
		if cancelled {
			paid, due = 0, 0 // cancelling refunds every payment
		}
		if due < 0 {
			due = 0
		}
		totalPaid += paid
		totalDue += due
		payments := make([]gin.H, 0, len(p.Payments))
		for _, pay := range p.Payments {
			payments = append(payments, gin.H{
				"id": pay.ID, "payment_number": pay.PaymentNumber, "amount": pay.Amount,
				"payment_date": pay.PaymentDate, "payment_mode": pay.PaymentMode,
				"reference": pay.Reference, "refunded": cancelled,
			})
		}
		payrolls = append(payrolls, gin.H{
			"id": p.ID, "payment_number": p.PaymentNumber, "payment_date": p.PaymentDate,
			"start_date": p.StartDate, "end_date": p.EndDate, "is_settlement": p.IsSettlement,
			"basic_salary": p.BasicSalary, "working_days": p.WorkingDays, "present_days": p.PresentDays,
			"absent_days": p.AbsentDays, "half_days": p.HalfDays, "paid_leave_days": p.PaidLeaveDays,
			"weekly_off_days": p.WeeklyOffDays, "bonus": p.Bonus, "deductions": p.Deductions,
			"net_salary": p.NetSalary, "paid_amount": paid, "due_amount": due, "status": p.Status,
			"payments": payments,
		})
	}
	c.JSON(http.StatusOK, gin.H{"payrolls": payrolls, "total_paid": totalPaid, "total_due": totalDue})
}

// GetMyAdvances lists the caller's salary advances, deductions and extras.
// GET /my-work/advances
func GetMyAdvances(c *gin.Context) {
	staff, ok := requireMyStaff(c)
	if !ok {
		return
	}
	mine := func() *gorm.DB { return utils.DB.Where("user_id = ? AND staff_id = ?", staff.UserID, staff.ID) }
	var advanceRows []models.StaffAdvancePayment
	var deductionRows []models.StaffDeduction
	var extraRows []models.StaffExtraAmount
	for _, err := range []error{
		mine().Order("advance_date DESC, created_at DESC").Find(&advanceRows).Error,
		mine().Order("deduction_date DESC, created_at DESC").Find(&deductionRows).Error,
		mine().Order("entry_date DESC, created_at DESC").Find(&extraRows).Error,
	} {
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load advances"})
			return
		}
	}
	advances := make([]gin.H, 0, len(advanceRows))
	var taken, recovered, pending float64
	for _, a := range advanceRows {
		if a.Status != "cancelled" {
			taken += a.Amount
			recovered += a.RecoveredAmount
			pending += a.PendingAmount
		}
		advances = append(advances, gin.H{
			"id": a.ID, "advance_number": a.AdvanceNumber, "amount": a.Amount, "reason": a.Reason,
			"advance_date": a.AdvanceDate, "expected_recovery_date": a.ExpectedRecoveryDate,
			"recovered_amount": a.RecoveredAmount, "pending_amount": a.PendingAmount,
			"payment_mode": a.PaymentMode, "status": a.Status, "cancel_reason": a.CancelReason,
		})
	}
	deductions := make([]gin.H, 0, len(deductionRows))
	for _, d := range deductionRows {
		deductions = append(deductions, gin.H{
			"id": d.ID, "deduction_number": d.DeductionNumber, "deduction_type": d.DeductionType,
			"amount": d.Amount, "description": d.Description, "deduction_date": d.DeductionDate, "status": d.Status,
		})
	}
	extras := make([]gin.H, 0, len(extraRows))
	for _, e := range extraRows {
		extras = append(extras, gin.H{
			"id": e.ID, "extra_number": e.ExtraNumber, "direction": e.Direction, "amount": e.Amount,
			"reason": e.Reason, "entry_date": e.EntryDate, "is_redeemed": e.IsRedeemed, "status": e.Status,
		})
	}
	c.JSON(http.StatusOK, gin.H{
		"advances": advances, "deductions": deductions, "extras": extras,
		"summary": gin.H{"taken": taken, "recovered": recovered, "pending": pending},
	})
}

// linkableUsers selects the accounts of the active store that can be linked to
// a staff record, plus the caller when they are a super admin.
func linkableUsers(c *gin.Context) ([]models.User, error) {
	var users []models.User
	if storeID, ok := currentStoreID(c); ok {
		if err := usersAssignedToStoreQuery(storeID).Where("is_active = ?", true).Order("name ASC").Find(&users).Error; err != nil {
			return nil, err
		}
	}
	actor, err := loadActor(c)
	if err != nil {
		return nil, err
	}
	if utils.IsSuperAdminRole(actor.Role) {
		for _, u := range users {
			if u.ID == actor.ID {
				return users, nil
			}
		}
		users = append(users, actor)
	}
	return users, nil
}

// GetStaffLoginAccounts lists the accounts a staff record can be linked to.
// GET /staff/login-accounts
func GetStaffLoginAccounts(c *gin.Context) {
	users, err := linkableUsers(c)
	var staffs []models.Staff
	if err == nil {
		err = utils.DB.Where("user_id = ? AND login_user_id IS NOT NULL", c.MustGet("user_id")).Find(&staffs).Error
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load accounts"})
		return
	}
	linked := map[uuid.UUID]models.Staff{}
	for _, s := range staffs {
		linked[*s.LoginUserID] = s
	}
	out := make([]gin.H, 0, len(users))
	for _, u := range users {
		row := gin.H{"id": u.ID, "name": u.Name, "email": u.Email}
		if s, ok := linked[u.ID]; ok {
			row["staff_id"], row["staff_name"] = s.ID, s.Name
		}
		out = append(out, row)
	}
	c.JSON(http.StatusOK, out)
}

// SetStaffLogin links a staff record to a login account, or unlinks it. It
// shows that account the staff member's pay, so the route needs staff.salary.
// PUT /staff/:id/login {"user_id": "..." | null}
func SetStaffLogin(c *gin.Context) {
	var input struct {
		UserID *uuid.UUID `json:"user_id"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data"})
		return
	}
	ownerID := c.MustGet("user_id").(uuid.UUID)
	staffID, err := uuid.Parse(c.Param("id"))
	var staff models.Staff
	if err != nil || utils.DB.Where("user_id = ? AND id = ?", ownerID, staffID).First(&staff).Error != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Staff not found"})
		return
	}
	if input.UserID != nil {
		users, err := linkableUsers(c)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load accounts"})
			return
		}
		found := false
		for _, u := range users {
			found = found || u.ID == *input.UserID
		}
		if !found {
			c.JSON(http.StatusBadRequest, gin.H{"error": "That account doesn't belong to this store"})
			return
		}
		var other models.Staff
		if utils.DB.Where("user_id = ? AND login_user_id = ? AND id <> ?", ownerID, *input.UserID, staff.ID).First(&other).Error == nil {
			c.JSON(http.StatusConflict, gin.H{"error": "That account is already linked to " + other.Name})
			return
		}
	}
	// The unique index settles two requests linking the same account at once.
	if err := utils.DB.Model(&staff).Update("login_user_id", input.UserID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to link the account"})
		return
	}
	staff.LoginUserID = input.UserID
	c.JSON(http.StatusOK, gin.H{"id": staff.ID, "login_user_id": staff.LoginUserID})
}
