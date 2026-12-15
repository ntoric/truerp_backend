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

// A missing user ends the session (401); a failing database must not, or every
// "database is locked" moment would sign the user out.
func TestAuthRequiredUserLookupErrors(t *testing.T) {
	db := openStoreSwitchTestDB(t)
	gin.SetMode(gin.TestMode)
	store := createSwitchTestStore(t, db, "home")

	probe := func(token string) int {
		r := gin.New()
		r.Use(AuthRequired())
		r.GET("/probe", func(c *gin.Context) { c.Status(http.StatusOK) })
		req := httptest.NewRequest(http.MethodGet, "/probe", nil)
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, req)
		return w.Code
	}

	ghost, err := utils.GenerateToken(uuid.New(), "Ghost", "ghost@test.local", "admin", &store.ID)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if code := probe(ghost); code != http.StatusUnauthorized {
		t.Fatalf("missing user: got %d, want 401", code)
	}

	user := models.User{ID: uuid.New(), Name: "Cashier", Email: "c-" + uuid.NewString() + "@test.local",
		Password: "x", Role: "admin", StoreID: &store.ID, IsActive: true}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	token, err := utils.GenerateToken(user.ID, user.Name, user.Email, user.Role, user.StoreID)
	if err != nil {
		t.Fatalf("token: %v", err)
	}
	if code := probe(token); code != http.StatusOK {
		t.Fatalf("valid user: got %d, want 200", code)
	}

	sqlDB, err := db.DB()
	if err != nil {
		t.Fatalf("sql db: %v", err)
	}
	_ = sqlDB.Close()
	if code := probe(token); code != http.StatusServiceUnavailable {
		t.Fatalf("database failure: got %d, want 503", code)
	}
}
