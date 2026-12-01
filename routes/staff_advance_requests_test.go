package routes

import (
	"encoding/json"
	"strings"
	"testing"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestAdvanceRequests(t *testing.T) {
	f := newPermFixture(t)
	uid := f.store.OwnerUserID
	mine := models.Staff{ID: uuid.New(), UserID: uid, Name: "Ravi", IsActive: true, LoginUserID: &f.user.ID}
	other := models.Staff{ID: uuid.New(), UserID: uid, Name: "Asha", IsActive: true}
	bank := models.BankAccount{ID: uuid.New(), UserID: uid, AccountName: "SBI", Balance: 5000, IsActive: true}
	for _, m := range []interface{}{&mine, &other, &bank} {
		if err := f.db.Create(m).Error; err != nil {
			t.Fatal(err)
		}
	}
	// call returns the decoded answer after checking its status.
	call := func(route string, body interface{}, want int) map[string]interface{} {
		t.Helper()
		w := f.call(route, body)
		if w.Code != want {
			t.Fatalf("%s = %d, want %d: %s", route, w.Code, want, w.Body.String())
		}
		m := map[string]interface{}{}
		_ = json.Unmarshal(w.Body.Bytes(), &m)
		return m
	}
	seed := func(staff models.Staff, amount float64) string {
		r := models.StaffAdvanceRequest{ID: uuid.New(), UserID: staff.UserID, StaffID: staff.ID, Amount: amount, Reason: "rent", Status: "pending"}
		if err := f.db.Create(&r).Error; err != nil {
			t.Fatal(err)
		}
		return r.ID.String()
	}
	load := func(id string) (r models.StaffAdvanceRequest) { f.db.First(&r, "id = ?", id); return }
	count := func(m interface{}) (n int64) { f.db.Model(m).Where("user_id = ?", uid).Count(&n); return }
	const review = "POST /staff/advance-requests/"

	// Asking: for oneself only, one at a time.
	f.grant("my_work.request")
	const ask = "POST /my-work/advance-requests"
	for _, bad := range []gin.H{{"amount": 0, "reason": "x"}, {"amount": -5, "reason": "x"}, {"amount": 0.001, "reason": "x"},
		{"amount": 5, "reason": " "}, {"amount": 5, "reason": strings.Repeat("x", 501)}} {
		call(ask, bad, 400)
	}
	req := call(ask, gin.H{"amount": 2000, "reason": " Rent ", "staff_id": other.ID, "status": "approved"}, 201)
	id := req["id"].(string)
	if r := load(id); r.StaffID != mine.ID || r.Status != "pending" || r.Reason != "Rent" {
		t.Fatalf("created %+v", r)
	}
	call(ask, gin.H{"amount": 10, "reason": "again"}, 409)
	theirs := seed(other, 300)
	call("POST /my-work/advance-requests/"+theirs+"/withdraw", gin.H{}, 404)
	if list := call("GET /my-work/advance-requests", nil, 200)["requests"].([]interface{}); len(list) != 1 {
		t.Fatalf("own list = %v", list)
	}
	call("GET /staff/advance-requests", nil, 403)
	call(review+theirs+"/approve", gin.H{}, 403)
	call(review+theirs+"/reject", gin.H{"note": "x"}, 403)
	call("POST /my-work/advance-requests/"+id+"/withdraw", gin.H{}, 200)
	call("POST /my-work/advance-requests/"+id+"/withdraw", gin.H{}, 409)
	id = call(ask, gin.H{"amount": 2000, "reason": "Rent"}, 201)["id"].(string)

	// Reviewing.
	f.grant("payroll.advances")
	call(ask, gin.H{"amount": 10, "reason": "x"}, 403)
	if list := call("GET /staff/advance-requests?status=pending", nil, 200)["requests"].([]interface{}); len(list) != 2 {
		t.Fatalf("list = %v", list)
	}
	// Not one's own, unless a super admin.
	call(review+id+"/approve", gin.H{}, 403)
	call(review+id+"/reject", gin.H{"note": "x"}, 403)

	stranger := models.Staff{ID: uuid.New(), UserID: uuid.New(), Name: "Elsewhere", IsActive: true}
	f.db.Create(&stranger)
	foreign := seed(stranger, 100)
	call(review+foreign+"/approve", gin.H{}, 404)
	call(review+foreign+"/reject", gin.H{"note": "x"}, 404)

	for _, bad := range []gin.H{{"amount": 301}, {"amount": 0}, {"amount": -1}, {"advance_date": "soon"}, {"bank_account_id": uuid.New()}} {
		call(review+theirs+"/approve", bad, 400)
	}
	if load(theirs).Status != "pending" || count(&models.StaffAdvancePayment{}) != 0 {
		t.Fatal("a refused approval changed something")
	}
	call(review+theirs+"/approve", gin.H{"amount": 250, "advance_date": "2026-01-05", "bank_account_id": bank.ID, "note": "half now"}, 200)
	var adv models.StaffAdvancePayment
	r := load(theirs)
	if err := f.db.First(&adv, "id = ?", r.AdvanceID).Error; err != nil {
		t.Fatal(err)
	}
	if r.Status != "approved" || r.ApprovedAmount != 250 || r.ReviewedAt == nil || *r.ReviewedByID != f.user.ID {
		t.Errorf("request = %+v", r)
	}
	if adv.Amount != 250 || adv.PendingAmount != 250 || adv.Status != "pending" || adv.StaffID != other.ID || adv.ExpenseID == nil ||
		adv.AdvanceDate.Format("2006-01-02") != "2026-01-05" {
		t.Errorf("advance = %+v", adv)
	}
	f.db.First(&bank, "id = ?", bank.ID)
	if bank.Balance != 4750 {
		t.Errorf("bank balance = %v", bank.Balance)
	}
	// Deciding again pays nothing more.
	call(review+theirs+"/approve", gin.H{}, 409)
	call(review+theirs+"/reject", gin.H{"note": "x"}, 409)
	if n := count(&models.StaffAdvancePayment{}); n != 1 {
		t.Fatalf("%d advances", n)
	}

	rejected := seed(other, 300)
	call(review+rejected+"/reject", gin.H{"note": "  "}, 400)
	call(review+rejected+"/reject", gin.H{"note": "Too soon"}, 200)
	call(review+rejected+"/approve", gin.H{}, 409)
	if r := load(rejected); r.Status != "rejected" || r.ReviewNote != "Too soon" || r.AdvanceID != nil {
		t.Errorf("rejected = %+v", r)
	}

	// A deleted staff member can't be paid; the request stays open to reject.
	gone := seed(other, 300)
	f.db.Delete(&other)
	call(review+gone+"/approve", gin.H{}, 409)
	if load(gone).Status != "pending" || count(&models.Expense{}) != 1 {
		t.Error("a failed approval was not rolled back")
	}
	if !strings.Contains(f.call("GET /staff/advance-requests", nil).Body.String(), "Asha") {
		t.Error("deleted staff lost their name")
	}
	call(review+gone+"/reject", gin.H{"note": "Left"}, 200)

	f.grant("my_work.request")
	f.db.Model(&models.StaffAdvanceRequest{}).Where("id = ?", id).Update("status", "rejected")
	f.db.Model(&mine).Update("is_active", false)
	call(ask, gin.H{"amount": 10, "reason": "x"}, 409)

	// The owner may decide on their own request.
	f.db.Model(&mine).Updates(map[string]interface{}{"is_active": true, "login_user_id": uid})
	own := seed(mine, 100)
	f.token, _ = utils.GenerateToken(uid, "O", "o@x.test", "owner", &f.store.ID)
	call(review+own+"/approve", gin.H{}, 200)
}
