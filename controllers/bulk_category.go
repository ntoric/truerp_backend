package controllers

import (
	"fmt"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// maxBulkCreateCategories caps one bulk-create request (product and expense
// categories alike).
const maxBulkCreateCategories = 500

type bulkCategoryInput struct {
	Name        string     `json:"name"`
	Description string     `json:"description"`
	ParentID    *uuid.UUID `json:"parent_id"` // product categories only
	IsActive    *bool      `json:"is_active"` // omitted = active
}

func (in bulkCategoryInput) active() bool { return in.IsActive == nil || *in.IsActive }

type bulkCategorySkip struct {
	Name   string `json:"name"`
	Reason string `json:"reason"`
}

// bindBulkCategories reads {"categories": [...]} and enforces the size limit,
// writing the 400 itself when the request is unusable.
func bindBulkCategories(c *gin.Context) ([]bulkCategoryInput, bool) {
	var input struct {
		Categories []bulkCategoryInput `json:"categories" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return nil, false
	}
	if len(input.Categories) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Add at least one category"})
		return nil, false
	}
	if len(input.Categories) > maxBulkCreateCategories {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("At most %d categories can be created at once", maxBulkCreateCategories)})
		return nil, false
	}
	return input.Categories, true
}

// key identifies a category by parent and case-insensitive name: the same
// sub-category name may appear under different parents.
func (in bulkCategoryInput) key() string {
	parent := ""
	if in.ParentID != nil {
		parent = in.ParentID.String()
	}
	return parent + "\x00" + strings.ToLower(strings.TrimSpace(in.Name))
}

// planBulkCategories trims names and descriptions, drops blank names, and
// splits out names that already exist or repeat in the list under the same
// parent (compared case-insensitively). Kept rows come back in request order.
func planBulkCategories(existingRows []bulkCategoryInput, items []bulkCategoryInput) ([]bulkCategoryInput, []bulkCategorySkip) {
	existing := make(map[string]bool, len(existingRows))
	for _, row := range existingRows {
		existing[row.key()] = true
	}
	seen := make(map[string]bool, len(items))
	rows := make([]bulkCategoryInput, 0, len(items))
	skipped := make([]bulkCategorySkip, 0)
	for _, item := range items {
		item.Name = strings.TrimSpace(item.Name)
		item.Description = strings.TrimSpace(item.Description)
		if item.Name == "" {
			continue
		}
		key := item.key()
		switch {
		case seen[key]:
			skipped = append(skipped, bulkCategorySkip{Name: item.Name, Reason: "Duplicate in list"})
			continue
		case existing[key]:
			seen[key] = true
			skipped = append(skipped, bulkCategorySkip{Name: item.Name, Reason: "Already exists"})
			continue
		}
		seen[key] = true
		rows = append(rows, item)
	}
	return rows, skipped
}

// storeInactive flips the rows that asked for is_active=false. GORM skips a
// zero-value field that has a column default on Create, so they were stored
// active. idOf gives row i's new ID; markInactive fixes the in-memory copy.
func storeInactive(tx *gorm.DB, model interface{}, userID uuid.UUID, rows []bulkCategoryInput, idOf func(int) uuid.UUID, markInactive func(int)) error {
	ids := make([]uuid.UUID, 0)
	for i, row := range rows {
		if !row.active() {
			ids = append(ids, idOf(i))
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if err := tx.Model(model).Where("user_id = ? AND id IN ?", userID, ids).Update("is_active", false).Error; err != nil {
		return err
	}
	for i, row := range rows {
		if !row.active() {
			markInactive(i)
		}
	}
	return nil
}

func respondBulkCategories(c *gin.Context, created interface{}, createdCount int, skipped []bulkCategorySkip) {
	c.JSON(http.StatusCreated, gin.H{
		"created":       created,
		"skipped":       skipped,
		"created_count": createdCount,
		"skipped_count": len(skipped),
	})
}
