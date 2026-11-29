package controllers

import (
	"fmt"
	"net/http"

	"truerp/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// calendarRange scopes query to rows whose column falls on or between two
// calendar days (inclusive). from/to accept YYYY-MM-DD or RFC 3339; either
// may be empty. Comparing a timestamp column with a bare date would treat
// "to" as midnight and drop everything later that day.
func calendarRange(c *gin.Context, query *gorm.DB, column, fromParam, toParam string) (*gorm.DB, bool) {
	for _, p := range []struct {
		param, op string
	}{{fromParam, utils.SQLDateGTE(column)}, {toParam, utils.SQLDateLTE(column)}} {
		raw := c.Query(p.param)
		if raw == "" {
			continue
		}
		day, err := parseAttendanceDate(raw)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("%s must be a date (YYYY-MM-DD)", p.param)})
			return nil, false
		}
		query = query.Where(p.op, day.Format("2006-01-02"))
	}
	return query, true
}
