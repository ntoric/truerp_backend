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

// OAuth access tokens are limited by their scope; first-party session tokens
// (no scope claim) keep the user's full access.
func TestOAuthScopeEnforcement(t *testing.T) {
	gin.SetMode(gin.TestMode)
	db := openStoreSwitchTestDB(t)
	store := createSwitchTestStore(t, db, "Main")
	user := models.User{ID: uuid.New(), Name: "Admin", Email: "scope-admin@test.local", Password: "x", Role: "super_admin", IsActive: true}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}
	_ = store

	r := gin.New()
	api := r.Group("/api/v1", AuthRequired())
	ok := func(c *gin.Context) { c.JSON(http.StatusOK, gin.H{"ok": true}) }
	api.GET("/things", ok)
	api.POST("/things", ok)
	api.DELETE("/things", ok)
	api.POST("/hsn/search", ok)
	api.GET("/admin-only", SuperAdminRequired(), ok)
	api.GET("/oauth/userinfo", ok)

	token := func(scope string) string {
		var s string
		var err error
		if scope == "" {
			s, err = utils.GenerateToken(user.ID, user.Name, user.Email, user.Role, nil)
		} else {
			s, err = utils.GenerateOAuthToken(user.ID, user.Name, user.Email, user.Role, nil, "client-1", scope)
		}
		if err != nil {
			t.Fatal(err)
		}
		return s
	}

	cases := []struct {
		method, path, scope string
		want                int
	}{
		{"GET", "/api/v1/things", "read", 200},
		{"POST", "/api/v1/things", "read", 403},
		{"DELETE", "/api/v1/things", "read", 403},
		{"POST", "/api/v1/hsn/search", "read", 200}, // read-only computation
		{"POST", "/api/v1/things", "read write", 200},
		{"POST", "/api/v1/things", "erp", 200},
		{"GET", "/api/v1/admin-only", "read write", 403},
		{"GET", "/api/v1/admin-only", "admin", 200},
		{"GET", "/api/v1/things", "customer", 403}, // customer agents never reach staff endpoints
		{"POST", "/api/v1/hsn/search", "customer", 403},
		{"GET", "/api/v1/admin-only", "customer", 403},
		{"GET", "/api/v1/oauth/userinfo", "customer", 200}, // identity of the token itself
		{"GET", "/api/v1/things", "staff_chat", 403},       // staff chat agents only act via per-user tokens
		{"GET", "/api/v1/admin-only", "staff_chat", 403},
		{"GET", "/api/v1/oauth/userinfo", "staff_chat", 200},
		{"POST", "/api/v1/things", "", 200}, // session token
		{"GET", "/api/v1/admin-only", "", 200},
	}
	for _, tc := range cases {
		w := httptest.NewRecorder()
		req, _ := http.NewRequest(tc.method, tc.path, nil)
		req.Header.Set("Authorization", "Bearer "+token(tc.scope))
		r.ServeHTTP(w, req)
		if w.Code != tc.want {
			t.Errorf("%s %s scope=%q: got %d, want %d (%s)", tc.method, tc.path, tc.scope, w.Code, tc.want, w.Body.String())
		}
	}
}
