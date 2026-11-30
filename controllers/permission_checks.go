package controllers

import (
	"net/http"
	"time"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// requirePermission refuses the request unless the caller holds one of the
// permissions. It covers rules that depend on the request body; whole routes
// are covered by middleware/permissions.go.
func requirePermission(c *gin.Context, message string, keys ...string) bool {
	if utils.Can(c, keys...) {
		return true
	}
	c.JSON(http.StatusForbidden, gin.H{"error": message, "code": "permission_denied"})
	return false
}

// isBackdated reports whether date falls before today in the store's timezone.
func isBackdated(userID uuid.UUID, date time.Time) bool {
	now, loc := NowInUserTimezone(userID)
	// Forms send a bare date, which parses as UTC midnight: compare as written.
	if date.Location() != time.UTC || date.Hour() != 0 || date.Minute() != 0 || date.Second() != 0 {
		date = date.In(loc)
	}
	return date.Format("2006-01-02") < now.Format("2006-01-02")
}
