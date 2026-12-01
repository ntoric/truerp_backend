package routes

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

var myWorkAll = []string{"my_work.attendance", "my_work.mark", "my_work.salary", "my_work.payroll", "my_work.advances"}

func TestMyWork(t *testing.T) {
	f := newPermFixture(t)
	uid := f.store.OwnerUserID
	mine := models.Staff{ID: uuid.New(), UserID: uid, Name: "Ravi", Salary: 9000, SalaryType: "monthly", IsActive: true,
		BankName: "SBI", AccountNumber: "1234567890", AadharNumber: "999988887777", Notes: "internal-note"}
	other := models.Staff{ID: uuid.New(), UserID: uid, Name: "Asha", Salary: 77777, SalaryType: "monthly", IsActive: true}
	f.db.Create(&mine)
	f.db.Create(&other)
	day := time.Now().UTC()
	for _, s := range []models.Staff{mine, other} {
		pid := uuid.New()
		rows := []interface{}{
			&models.Payroll{ID: pid, UserID: uid, StaffID: s.ID, PaymentNumber: "PAY-" + s.Name, PaymentDate: day, StartDate: day, EndDate: day,
				NetSalary: 5000, PaidAmount: 2000, Status: "partial", Notes: "internal-note"},
			&models.PayrollPayment{ID: uuid.New(), UserID: uid, PayrollID: pid, PaymentNumber: "PP-" + s.Name, Amount: 2000, PaymentDate: day},
			&models.StaffAdvancePayment{ID: uuid.New(), UserID: uid, StaffID: s.ID, AdvanceNumber: "ADV-" + s.Name, Amount: 700, PendingAmount: 500,
				RecoveredAmount: 200, AdvanceDate: day, Status: "partial", Notes: "internal-note"},
			&models.StaffDeduction{ID: uuid.New(), UserID: uid, StaffID: s.ID, DeductionNumber: "DED-" + s.Name, DeductionType: "penalty", DeductionDate: day},
			&models.StaffExtraAmount{ID: uuid.New(), UserID: uid, StaffID: s.ID, ExtraNumber: "EX-" + s.Name, Direction: "add", EntryDate: day},
			&models.Attendance{ID: uuid.New(), UserID: uid, StaffID: s.ID, Date: time.Date(2026, 1, 5, 0, 0, 0, 0, time.UTC), Status: "present", WorkHours: 8, Notes: "internal-note"},
		}
		for _, r := range rows {
			if err := f.db.Create(r).Error; err != nil {
				t.Fatal(err)
			}
		}
	}
	get := func(path string, want int) (map[string]interface{}, string) {
		t.Helper()
		w := f.call("GET "+path, nil)
		if w.Code != want {
			t.Fatalf("GET %s = %d %s", path, w.Code, w.Body.String())
		}
		m := map[string]interface{}{}
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return m, w.Body.String()
	}

	f.grant(myWorkAll...)
	if m, _ := get("/my-work", 200); m["linked"] != false {
		t.Fatalf("unlinked: %v", m)
	}
	get("/my-work/salary", 404)
	if w := f.call("POST /my-work/attendance", gin.H{"status": "present"}); w.Code != 404 {
		t.Fatalf("unlinked mark = %d", w.Code)
	}

	// Linking shows someone's pay, so editing staff alone isn't enough.
	link := "PUT /staff/" + mine.ID.String() + "/login"
	f.grant("staff.update", "users.update")
	if w := f.call(link, gin.H{"user_id": f.user.ID}); w.Code != 403 {
		t.Fatalf("link without staff.salary = %d", w.Code)
	}
	f.grant("staff.update", "staff.salary")
	stranger := models.User{ID: uuid.New(), Name: "S", Email: "s@x.test", Password: "x", Role: "staff", IsActive: true}
	f.db.Create(&stranger)
	for who, want := range map[uuid.UUID]int{stranger.ID: 400, f.user.ID: 200} {
		if w := f.call(link, gin.H{"user_id": who}); w.Code != want {
			t.Fatalf("link = %d, want %d: %s", w.Code, want, w.Body.String())
		}
	}
	if w := f.call("PUT /staff/"+other.ID.String()+"/login", gin.H{"user_id": f.user.ID}); w.Code != 409 {
		t.Fatalf("second link = %d", w.Code)
	}
	if err := f.db.Model(&other).Update("login_user_id", f.user.ID).Error; err == nil {
		t.Fatal("the database allows two records per account")
	}
	if w := f.call("GET /staff/login-accounts", nil); w.Code != 200 || !strings.Contains(w.Body.String(), "Ravi") {
		t.Fatalf("accounts = %d %s", w.Code, w.Body.String())
	}
	// Saving the staff form keeps the link, and can't set one.
	f.call("PUT /staff/"+mine.ID.String(), gin.H{"name": "Ravi", "salary": 9000, "salary_type": "monthly", "is_active": true,
		"bank_name": "SBI", "account_number": "1234567890", "login_user_id": stranger.ID})

	f.grant(myWorkAll...)
	if m, _ := get("/my-work", 200); m["linked"] != true {
		t.Fatalf("linked: %v", m)
	}
	salary, _ := get("/my-work/salary", 200)
	if salary["salary"] != 9000.0 || salary["account_number"] != "••••7890" {
		t.Errorf("salary = %v", salary)
	}
	if pay, _ := get("/my-work/payroll", 200); pay["total_paid"] != 2000.0 || pay["total_due"] != 3000.0 {
		t.Errorf("payroll = %v", pay)
	}
	if adv, _ := get("/my-work/advances", 200); adv["summary"].(map[string]interface{})["pending"] != 500.0 {
		t.Errorf("advances = %v", adv)
	}
	// Nothing about anyone else, whatever the request asks for.
	for _, p := range []string{"", "/attendance", "/salary", "/payroll", "/advances"} {
		_, body := get("/my-work"+p+"?staff_id="+other.ID.String(), 200)
		for _, leak := range []string{"Asha", other.ID.String(), "77777", "internal-note", "999988887777", "1234567890"} {
			if strings.Contains(body, leak) {
				t.Errorf("/my-work%s shows %q: %s", p, leak, body)
			}
		}
	}

	// Cancelled payrolls count for nothing.
	f.db.Model(&models.Payroll{}).Where("staff_id = ?", mine.ID).Update("status", "cancelled")
	if pay, _ := get("/my-work/payroll", 200); pay["total_paid"] != 0.0 || pay["total_due"] != 0.0 {
		t.Errorf("cancelled payroll = %v", pay)
	}

	// Own permissions open nothing else.
	for _, r := range []string{"GET /attendance", "GET /staff", "GET /payroll", "GET /staff/advances", "POST /attendance", "GET /staff/login-accounts"} {
		if w := f.call(r, nil); w.Code != 403 {
			t.Errorf("%s = %d, want 403", r, w.Code)
		}
	}
}

func TestMyWorkMarking(t *testing.T) {
	f := newPermFixture(t)
	uid := f.store.OwnerUserID
	staff := models.Staff{ID: uuid.New(), UserID: uid, Name: "Ravi", IsActive: true, LoginUserID: &f.user.ID}
	f.db.Create(&staff)
	f.grant("my_work.mark")
	today := func() string {
		var m map[string]interface{}
		_ = json.Unmarshal(f.call("GET /my-work", nil).Body.Bytes(), &m)
		s, _ := m["today"].(string)
		return s
	}
	mark := func(status string, want int) {
		t.Helper()
		if w := f.call("POST /my-work/attendance", gin.H{"status": status, "date": "2020-01-01", "check_in_time": "2020-01-01T00:00:00Z"}); w.Code != want {
			t.Fatalf("mark %s = %d, want %d: %s", status, w.Code, want, w.Body.String())
		}
	}
	out := func(want int) {
		t.Helper()
		if w := f.call("POST /my-work/attendance/check-out", gin.H{}); w.Code != want {
			t.Fatalf("check-out = %d, want %d: %s", w.Code, want, w.Body.String())
		}
	}
	rows := func() (list []models.Attendance) { f.db.Find(&list, "staff_id = ?", staff.ID); return }
	reset := func() { f.db.Unscoped().Where("staff_id = ?", staff.ID).Delete(&models.Attendance{}) }
	seed := func(date time.Time, status string, in *time.Time) {
		f.db.Create(&models.Attendance{ID: uuid.New(), UserID: uid, StaffID: staff.ID, Date: date, Status: status, CheckInTime: in, WorkHours: 8})
	}
	day, _ := time.Parse("2006-01-02", today())

	mark("paid_leave", 400)
	mark("weekly_off", 400)
	out(409)
	mark("present", 200)
	mark("present", 409)
	mark("half_day", 409)
	list := rows()
	if len(list) != 1 || list[0].Date.Format("2006-01-02") != today() || list[0].CheckInTime == nil || time.Since(*list[0].CheckInTime) > time.Minute {
		t.Fatalf("rows = %+v", list)
	}
	in := time.Now().Add(-5 * time.Hour)
	f.db.Model(&list[0]).Update("check_in_time", in)
	out(200)
	out(409)
	mark("present", 409)
	if got := rows()[0]; got.WorkHours != 5 || got.CheckOutTime == nil {
		t.Fatalf("after check-out: %+v", got)
	}

	// What a manager marked stands; without times, checking in only adds them.
	for status, want := range map[string]int{"paid_leave": 409, "weekly_off": 409, "absent": 409, "half_day": 409, "present": 200} {
		reset()
		seed(day, status, nil)
		mark("present", want)
		if l := rows(); len(l) != 1 || l[0].Status != status {
			t.Fatalf("manager's %s became %+v", status, l)
		}
	}

	// A shift that began yesterday, and one forgotten for too long.
	reset()
	in = time.Now().Add(-8 * time.Hour)
	seed(day.AddDate(0, 0, -1), "present", &in)
	out(200)
	reset()
	in = time.Now().Add(-20 * time.Hour)
	seed(day.AddDate(0, 0, -1), "present", &in)
	out(409)

	reset()
	mark("absent", 200)
	if l := rows(); l[0].CheckInTime != nil || l[0].WorkHours != 0 {
		t.Fatalf("absent = %+v", l[0])
	}
	reset()
	f.db.Model(&staff).Update("is_active", false)
	mark("present", 409)
}
