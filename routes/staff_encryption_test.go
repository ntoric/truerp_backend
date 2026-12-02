package routes

import (
	"encoding/json"
	"strings"
	"testing"
	"truerp/models"
	"truerp/pii"
	"truerp/utils"

	"github.com/gin-gonic/gin"
)

var staffPII = map[string]string{"account_number": "12345678901", "ifsc_code": "SBIN0001234", "aadhar_number": "999988887777", "pan_number": "ABCDE1234F"}

func TestStaffDetailsAreStoredEncrypted(t *testing.T) {
	t.Setenv(pii.KeyEnv, "first-key-0123456789-0123456789-0123456789")
	f := newPermFixture(t)
	f.grantExcept("none")
	raw := func() map[string]string {
		t.Helper()
		row := map[string]interface{}{}
		if err := f.db.Table("staffs").Take(&row).Error; err != nil {
			t.Fatal(err)
		}
		out := map[string]string{}
		for c := range staffPII {
			out[c], _ = row[c].(string)
		}
		return out
	}
	stored := func(step string, want map[string]string) {
		t.Helper()
		for c, v := range raw() {
			plain, current, err := pii.Decrypt(v)
			if !strings.HasPrefix(v, "enc:v1:") || plain != want[c] || !current || err != nil {
				t.Errorf("%s: %s stored as %q (%q, current=%v, %v)", step, c, v, plain, current, err)
			}
		}
	}
	shown := func(step, body string, want map[string]string) {
		t.Helper()
		for c, v := range want {
			if !strings.Contains(body, `"`+c+`":"`+v+`"`) {
				t.Errorf("%s: %s not shown: %s", step, c, body)
			}
		}
		if strings.Contains(body, "enc:v1") {
			t.Errorf("%s shows ciphertext: %s", step, body)
		}
	}
	form := gin.H{"name": "Ravi", "salary": 9000, "salary_type": "monthly", "is_active": true}
	for c, v := range staffPII {
		form[c] = v
	}
	w := f.call("POST /staff", form)
	shown("create", w.Body.String(), staffPII)
	stored("create", staffPII)
	var created struct{ ID string }
	_ = json.Unmarshal(w.Body.Bytes(), &created)

	changed := map[string]string{"account_number": "55555555", "ifsc_code": "HDFC0000001", "aadhar_number": "111122223333", "pan_number": "ZZZZZ9999Z"}
	for c, v := range changed {
		form[c] = v
	}
	shown("update", f.call("PUT /staff/"+created.ID, form).Body.String(), changed)
	stored("update", changed)
	shown("get", f.call("GET /staff/"+created.ID, nil).Body.String(), changed)
	shown("list", f.call("GET /staff", nil).Body.String(), changed)
	f.call("POST /staff/bulk/update-status", gin.H{"ids": []string{created.ID}, "is_active": true})
	stored("bulk status", changed)

	// Masking for people without staff.salary still applies, and their saves
	// leave the numbers alone.
	f.grantExcept("staff.salary")
	body := f.call("GET /staff/"+created.ID, nil).Body.String()
	for _, v := range changed {
		if strings.Contains(body, v) {
			t.Errorf("shown without staff.salary: %s", body)
		}
	}
	f.call("PUT /staff/"+created.ID, gin.H{"name": "Ravi", "is_active": true})
	stored("masked save", changed)

	// Rows from before encryption, deleted ones included, and blank values.
	set := func(column, value string) {
		f.db.Exec("UPDATE staffs SET "+column+" = ?", value)
	}
	for c, v := range staffPII {
		set(c, v)
	}
	var staff models.Staff
	if err := f.db.First(&staff).Error; err != nil || staff.PANNumber != "ABCDE1234F" {
		t.Fatalf("plaintext row: %v %v", staff.PANNumber, err)
	}
	f.db.Delete(&staff)
	f.db.Create(&models.Staff{ID: f.user.ID, UserID: staff.UserID, Name: "Blank"})
	f.db.Exec("UPDATE staffs SET pan_number = NULL WHERE name = 'Blank'")
	migrate := func() {
		t.Helper()
		if err := utils.EncryptStoredDetails(f.db); err != nil {
			t.Fatal(err)
		}
	}
	migrate()
	var blank string
	f.db.Raw("SELECT COALESCE(account_number, '') || COALESCE(pan_number, '') FROM staffs WHERE name = 'Blank'").Scan(&blank)
	if blank != "" {
		t.Errorf("blank values became %q", blank)
	}
	f.db.Exec("DELETE FROM staffs WHERE name = 'Blank'")
	f.db.Unscoped().Model(&models.Staff{}).Where("1 = 1").UpdateColumn("deleted_at", nil)
	stored("migration", staffPII)
	before := raw()
	migrate()
	for c, v := range raw() {
		if v != before[c] {
			t.Errorf("a second run rewrote %s", c)
		}
	}

	// A new key needs the old one; then everything moves to it.
	t.Setenv(pii.KeyEnv, "second-key-0123456789-0123456789-0123456789")
	if err := utils.EncryptStoredDetails(f.db); err == nil {
		t.Error("started without the key")
	}
	for c, v := range raw() {
		if v != before[c] {
			t.Errorf("a failed run changed %s", c)
		}
	}
	t.Setenv(pii.OldKeysEnv, "first-key-0123456789-0123456789-0123456789")
	migrate()
	t.Setenv(pii.OldKeysEnv, "")
	stored("rotation", staffPII)
}
