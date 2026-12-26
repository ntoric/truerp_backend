package controllers

import (
	"net/http"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func GetExpenseCategories(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	active := c.Query("is_active")

	_ = utils.EnsureDefaultCategories(utils.DB, userID)

	var categories []models.ExpenseCategory
	query := utils.DB.Where("user_id = ?", userID)

	if active != "" {
		query = query.Where("is_active = ?", active == "true")
	}

	if err := query.Order("name ASC").Find(&categories).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch expense categories"})
		return
	}

	c.JSON(http.StatusOK, categories)
}

func GetExpenseCategory(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var category models.ExpenseCategory
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&category).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Expense category not found"})
		return
	}

	c.JSON(http.StatusOK, category)
}

func CreateExpenseCategory(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		Name        string `json:"name" binding:"required"`
		Description string `json:"description"`
		IsActive    *bool  `json:"is_active"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	isActive := true
	if input.IsActive != nil {
		isActive = *input.IsActive
	}

	var existing models.ExpenseCategory
	if err := utils.DB.Where("user_id = ? AND name = ?", userID, input.Name).First(&existing).Error; err == nil {
		c.JSON(http.StatusConflict, gin.H{"error": "Expense category with this name already exists"})
		return
	}

	category := models.ExpenseCategory{
		ID:          uuid.New(),
		UserID:      userID,
		Name:        input.Name,
		Description: input.Description,
		IsActive:    isActive,
	}

	if err := utils.DB.Create(&category).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create expense category"})
		return
	}

	if _, err := utils.EnsureExpenseCategoryAccount(utils.DB, userID, category.Name); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Category created but failed to set up accounting account"})
		return
	}

	c.JSON(http.StatusCreated, category)
}

func UpdateExpenseCategory(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var input struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		IsActive    *bool  `json:"is_active"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var category models.ExpenseCategory
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&category).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Expense category not found"})
		return
	}

	oldName := category.Name
	updates := map[string]interface{}{}
	if input.Name != "" {
		updates["name"] = input.Name
	}
	if input.Description != "" || input.Name != "" {
		updates["description"] = input.Description
	}
	if input.IsActive != nil {
		updates["is_active"] = *input.IsActive
	}

	if len(updates) == 0 {
		c.JSON(http.StatusOK, category)
		return
	}

	if err := utils.DB.Model(&category).Updates(updates).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update expense category"})
		return
	}

	// Keep expense.category strings in sync when renamed
	if newName, ok := updates["name"].(string); ok && newName != oldName {
		_ = utils.DB.Model(&models.Expense{}).
			Where("user_id = ? AND category = ?", userID, oldName).
			Update("category", newName).Error
	}

	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&category).Error; err != nil {
		c.JSON(http.StatusOK, gin.H{"message": "Expense category updated"})
		return
	}

	c.JSON(http.StatusOK, category)
}

func DeleteExpenseCategory(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var category models.ExpenseCategory
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&category).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Expense category not found"})
		return
	}

	if err := utils.DB.Delete(&category).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete expense category"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Expense category deleted successfully"})
}

// BulkCreateExpenseCategories creates many expense categories, and the
// expense ledger account for each, in one transaction. Blank names are
// ignored; names that already exist (case-insensitive) or repeat within the
// request are skipped and reported back.
func BulkCreateExpenseCategories(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	items, ok := bindBulkCategories(c)
	if !ok {
		return
	}
	var existing []bulkCategoryInput
	if err := utils.DB.Model(&models.ExpenseCategory{}).
		Where("user_id = ?", userID).
		Select("name").Find(&existing).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch expense categories"})
		return
	}
	rows, skipped := planBulkCategories(existing, items)

	toCreate := make([]models.ExpenseCategory, 0, len(rows))
	for _, row := range rows {
		toCreate = append(toCreate, models.ExpenseCategory{
			ID:          uuid.New(),
			UserID:      userID,
			Name:        row.Name,
			Description: row.Description,
			IsActive:    row.active(),
		})
	}

	if len(toCreate) > 0 {
		err := utils.DB.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&toCreate).Error; err != nil {
				return err
			}
			if err := storeInactive(tx, &models.ExpenseCategory{}, userID, rows, func(i int) uuid.UUID { return toCreate[i].ID }, func(i int) { toCreate[i].IsActive = false }); err != nil {
				return err
			}
			for _, cat := range toCreate {
				if _, err := utils.EnsureExpenseCategoryAccount(tx, userID, cat.Name); err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create expense categories"})
			return
		}
	}

	respondBulkCategories(c, toCreate, len(toCreate), skipped)
}
