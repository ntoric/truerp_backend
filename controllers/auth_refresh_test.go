package controllers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestRefreshToken(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file::memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	prev := utils.DB
	utils.DB = db
	t.Cleanup(func() { utils.DB = prev })
	if err := db.AutoMigrate(&models.User{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	gin.SetMode(gin.TestMode)

	storeID := uuid.New()
	user := models.User{ID: uuid.New(), Name: "Owner", Email: "o-" + uuid.NewString() + "@test.local",
		Password: "x", Role: "owner", StoreID: &storeID, IsActive: true}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}

	call := func(extra func(c *gin.Context)) *httptest.ResponseRecorder {
		r := gin.New()
		r.POST("/refresh", func(c *gin.Context) {
			c.Set("actor_user_id", user.ID)
			c.Set("role", user.Role)
			if extra != nil {
				extra(c)
			}
			RefreshToken(c)
		})
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/refresh", nil))
		return w
	}

	w := call(nil)
	if w.Code != http.StatusOK {
		t.Fatalf("refresh: got %d %s", w.Code, w.Body.String())
	}
	var body struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	claims, err := utils.ParseToken(body.Token)
	if err != nil {
		t.Fatalf("new token invalid: %v", err)
	}
	if claims.UserID != user.ID || claims.StoreID == nil || *claims.StoreID != storeID || claims.Scope != "" {
		t.Fatalf("unexpected claims: %+v", claims)
	}
	if left := time.Until(claims.ExpiresAt.Time); left < utils.SessionTokenTTL()-time.Minute {
		t.Fatalf("token not renewed for a full lifetime: %s left", left)
	}

	if w := call(func(c *gin.Context) { c.Set("oauth_scope", "read") }); w.Code != http.StatusForbidden {
		t.Fatalf("oauth token refresh: got %d, want 403", w.Code)
	}

	db.Model(&user).Update("is_active", false)
	if w := call(nil); w.Code != http.StatusForbidden {
		t.Fatalf("deactivated user: got %d, want 403", w.Code)
	}
}
