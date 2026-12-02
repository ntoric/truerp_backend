package controllers

import (
	"math"
	"net/http"
	"time"
	"truerp/models"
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

// savedUnitPrice reports whether an invoice line uses the product's saved
// selling price (with or without tax) or the price it already had.
func savedUnitPrice(userID uuid.UUID, productID *uuid.UUID, price float64, existing []models.InvoiceItem) bool {
	same := func(want float64) bool { return math.Abs(price-want) <= 0.02 }
	if productID == nil || *productID == uuid.Nil {
		for _, item := range existing {
			if (item.ProductID == nil || *item.ProductID == uuid.Nil) && same(item.UnitPrice) {
				return true
			}
		}
		return len(existing) == 0 // free-text lines have no saved price
	}
	for _, item := range existing {
		if item.ProductID != nil && *item.ProductID == *productID && same(item.UnitPrice) {
			return true
		}
	}
	var product models.Product
	if err := utils.DB.Select("id", "sale_price", "tax_rate").
		First(&product, "user_id = ? AND id = ?", userID, *productID).Error; err != nil {
		return false
	}
	return product.SalePrice == 0 || same(product.SalePrice) || same(product.SalePrice/(1+product.TaxRate/100))
}

// mayFilterByBalance refuses a party balance filter from callers who can't see
// balances, since the matches alone tell who owes what. It refuses rather than
// ignoring the filter so a bulk action never reaches more parties than asked.
func mayFilterByBalance(c *gin.Context, balance string) bool {
	return balance == "" || balance == "all" ||
		requirePermission(c, "You don't have permission to see party balances", "parties.balances")
}
