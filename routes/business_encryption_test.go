package routes

import (
	"bytes"
	"log"
	"strings"
	"testing"
	"truerp/models"
	"truerp/pii"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestBusinessAndStoreDetailsAreStoredEncrypted(t *testing.T) {
	t.Setenv(pii.KeyEnv, "first-key-0123456789-0123456789-0123456789")
	f := newPermFixture(t)
	f.db.Create(&models.Business{ID: uuid.New(), UserID: f.store.OwnerUserID, Name: "M"})
	f.grantExcept("none")
	stored := func(table string, want map[string]string) {
		t.Helper()
		for c, v := range want {
			var raw string
			f.db.Raw("SELECT " + c + " FROM " + table).Scan(&raw)
			if got, current, err := pii.Decrypt(raw); !pii.IsEncrypted(raw) || got != v || !current || err != nil {
				t.Errorf("%s.%s = %q (%q, %v, %v)", table, c, raw, got, current, err)
			}
		}
	}
	shown := func(want map[string]string) {
		t.Helper()
		body := f.call("GET /business", nil).Body.String()
		for c, v := range want {
			if !strings.Contains(body, `"`+c+`":"`+v+`"`) {
				t.Errorf("%s not shown: %s", c, body)
			}
		}
	}
	details := func(n string) map[string]string {
		return map[string]string{"pan": "ABCDE123" + n + "F", "bank_name": "SBI" + n, "account_number": "12345" + n, "ifsc_code": "SBIN000" + n, "upi_id": "shop" + n + "@upi"}
	}
	form := func(d map[string]string) gin.H {
		b := gin.H{"name": "Main", "code": "MAIN", "phone": "9876543210", "address": "12 MG Road", "city": "Pune", "state": "MH", "pincode": "411001", "email": "m@x.test"}
		for c, v := range d {
			b[c] = v
		}
		return b
	}
	// Settings > Business writes the active store.
	if w := f.call("PUT /business", form(details("1"))); w.Code != 200 {
		t.Fatalf("business = %d %s", w.Code, w.Body.String())
	}
	stored("stores", details("1"))
	shown(details("1"))

	// So does the Stores page, for super admins.
	root := models.User{ID: uuid.New(), Name: "R", Email: "r@x.test", Password: "x", Role: "super_admin", StoreID: &f.store.ID, IsActive: true}
	f.db.Create(&root)
	staffToken := f.token
	f.token, _ = utils.GenerateToken(root.ID, root.Name, root.Email, root.Role, root.StoreID)
	if w := f.call("PUT /stores/"+f.store.ID.String(), form(details("2"))); w.Code != 200 {
		t.Fatalf("store = %d %s", w.Code, w.Body.String())
	}
	f.token = staffToken
	stored("stores", details("2"))
	shown(details("2"))

	// Rows from before encryption, in both tables.
	for _, table := range []string{"stores", "businesses"} {
		for c, v := range details("3") {
			f.db.Exec("UPDATE "+table+" SET "+c+" = ?", v)
		}
	}
	shown(details("3"))
	var sql bytes.Buffer
	logging := f.db.Session(&gorm.Session{Logger: logger.New(log.New(&sql, "", 0), logger.Config{LogLevel: logger.Info})})
	if err := utils.EncryptStoredDetails(logging); err != nil {
		t.Fatal(err)
	}
	if sql.Len() > 0 {
		t.Errorf("the migration logs its SQL: %s", sql.String())
	}
	stored("stores", details("3"))
	stored("businesses", details("3"))
	shown(details("3"))
}
