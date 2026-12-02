package middleware

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestPermissionEnforcement(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openStoreSwitchTestDB(t)
	if err := db.AutoMigrate(&models.Role{}, &models.Permission{}, &models.UserRole{}); err != nil {
		t.Fatal(err)
	}
	storeA := createSwitchTestStore(t, db, "a")
	storeB := createSwitchTestStore(t, db, "b")
	user := models.User{ID: uuid.New(), Name: "S", Email: "s@test.local", Password: "x", Role: "staff", StoreID: &storeA.ID, IsActive: true}
	db.Create(&user)
	db.Create(&models.UserStore{ID: uuid.New(), UserID: user.ID, StoreID: storeB.ID})

	r := gin.New()
	api := r.Group("/api/v1", AuthRequired())
	ok := func(c *gin.Context) { c.Status(http.StatusOK) }
	for _, p := range []string{"/dashboard/stats", "/dashboard/stock-report", "/dashboard/stock-report/pdf", "/auth/profile", "/unlisted", "/products", "/audit/logs"} {
		api.GET(p, ok)
	}
	call := func(role, path string, store *models.Store) int {
		token, _ := utils.GenerateToken(user.ID, user.Name, user.Email, role, user.StoreID)
		req := httptest.NewRequest("GET", "/api/v1"+path, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		if store != nil {
			req.Header.Set("X-Store-ID", store.ID.String())
		}
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}
	want := func(step, path string, store *models.Store, code int) {
		t.Helper()
		if got := call("staff", path, store); got != code {
			t.Errorf("%s: GET %s = %d, want %d", step, path, got, code)
		}
	}
	setPerms := func(role models.Role, keys ...string) {
		t.Helper()
		perms := []models.Permission{}
		db.Where("name IN ?", keys).Find(&perms)
		if err := db.Model(&role).Association("Permissions").Replace(&perms); err != nil {
			t.Fatal(err)
		}
	}
	staffRole := func(store models.Store) (role models.Role) {
		db.First(&role, "user_id = ? AND system_key = 'staff'", store.OwnerUserID)
		return
	}

	want("defaults", "/dashboard/stats", nil, 200) // also seeds the store's roles
	want("defaults", "/dashboard/stock-report", nil, 403)
	want("uncovered route", "/unlisted", nil, 403)

	// The reported bug: removing dashboard.read takes effect on the next request.
	setPerms(staffRole(storeA), "invoices.create", "reports.read")
	want("dashboard removed", "/dashboard/stats", nil, 403)
	want("dashboard removed", "/auth/profile", nil, 200)
	want("lookup for billing", "/products", nil, 200)
	want("view without export", "/dashboard/stock-report", nil, 200)
	want("view without export", "/dashboard/stock-report/pdf", nil, 403)
	// Built-in roles are configured per store.
	want("other store", "/dashboard/stats", &storeB, 200)

	// Roles combine; custom-only users get nothing from Staff.
	custom := models.Role{ID: uuid.New(), UserID: storeB.OwnerUserID, Name: "Viewer", IsActive: true}
	db.Create(&custom)
	setPerms(custom, "dashboard.read")
	db.Create(&models.UserRole{ID: uuid.New(), UserID: user.ID, RoleID: custom.ID})
	db.Model(&user).Update("builtin_roles", "staff")
	want("staff + custom", "/dashboard/stats", nil, 200)
	want("staff + custom", "/products", nil, 200)
	db.Model(&user).Update("builtin_roles", "")
	want("custom only", "/dashboard/stats", nil, 200)
	want("custom only", "/products", nil, 403)
	db.Model(&custom).Update("is_active", false)
	want("inactive custom role", "/dashboard/stats", nil, 403)
	want("inactive custom role doesn't fall back to staff", "/products", nil, 403)
	db.Where("user_id = ?", user.ID).Delete(&models.UserRole{})

	// Deactivated and unknown roles grant nothing.
	role := staffRole(storeB)
	db.Model(&role).Update("is_active", false)
	want("inactive role", "/dashboard/stats", &storeB, 403)

	// Tokens that don't match the database get nothing extra.
	if got := call("super_admin", "/audit/logs", nil); got != 401 {
		t.Errorf("stale super admin token = %d, want 401", got)
	}
	if got := call("portal", "/dashboard/stats", nil); got != 403 {
		t.Errorf("portal token = %d, want 403", got)
	}
}
