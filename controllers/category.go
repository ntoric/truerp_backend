package controllers

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func GetCategories(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	parentID := c.Query("parent_id")
	active := c.Query("is_active")

	fmt.Printf("[DEBUG] GetCategories - UserID: %s, ParentID: %s, Active: %s\n", userID, parentID, active)

	_ = utils.EnsureDefaultCategories(utils.DB, userID)

	var categories []models.Category
	query := utils.DB.Model(&models.Category{}).Where("user_id = ?", userID)

	if parentID == "none" {
		query = query.Where(topLevelCategorySQL, userID)
	} else if parentID != "" {
		query = query.Where("parent_id = ?", parentID)
	}

	if active != "" {
		query = query.Where("is_active = ?", active == "true")
	}

	if search := c.Query("search"); search != "" {
		like := "%" + strings.ToLower(search) + "%"
		query = query.Where("LOWER(name) LIKE ? OR LOWER(description) LIKE ?", like, like)
	}

	// Paginated mode (opt-in via page/per_page); per_page <= 0 returns every
	// matching row. Unparameterized callers keep the legacy array shape.
	paginated := c.Query("page") != "" || c.Query("per_page") != ""
	var total int64
	page, perPage := 1, 0
	if paginated {
		page, _ = strconv.Atoi(c.DefaultQuery("page", "1"))
		if page < 1 {
			page = 1
		}
		perPage, _ = strconv.Atoi(c.DefaultQuery("per_page", "25"))

		if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
			fmt.Printf("[DEBUG] GetCategories - count error: %v\n", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch categories"})
			return
		}
	}

	findQuery := query
	if c.Query("sort") == "tree" {
		// Each category followed by its sub-categories.
		findQuery = findQuery.Preload("Parent").
			Order("LOWER(COALESCE((SELECT p.name FROM categories p WHERE p.id = categories.parent_id AND p.deleted_at IS NULL), categories.name))").
			Order("COALESCE(categories.parent_id, categories.id)").
			Order("CASE WHEN categories.parent_id IS NULL THEN 0 ELSE 1 END")
	}
	findQuery = findQuery.Order("name ASC").Order("id")
	if paginated && perPage > 0 {
		findQuery = findQuery.Limit(perPage).Offset((page - 1) * perPage)
	}
	if err := findQuery.Find(&categories).Error; err != nil {
		fmt.Printf("[DEBUG] GetCategories - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch categories"})
		return
	}

	fmt.Printf("[DEBUG] GetCategories - Found %d categories\n", len(categories))
	if paginated {
		c.JSON(http.StatusOK, gin.H{
			"categories": categories,
			"total":      total,
			"page":       page,
			"per_page":   perPage,
		})
		return
	}
	c.JSON(http.StatusOK, categories)
}

func GetCategory(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	fmt.Printf("[DEBUG] GetCategory - UserID: %s, ID: %s\n", userID, id)

	var category models.Category
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Parent").First(&category).Error; err != nil {
		fmt.Printf("[DEBUG] GetCategory - Category not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Category not found"})
		return
	}

	c.JSON(http.StatusOK, category)
}

func CreateCategory(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		Name        string     `json:"name" binding:"required"`
		Description string     `json:"description"`
		ParentID    *uuid.UUID `json:"parent_id"`
		IsActive    *bool      `json:"is_active"` // omitted = active
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		fmt.Printf("[DEBUG] CreateCategory - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	fmt.Printf("[DEBUG] CreateCategory - UserID: %s, Name: %s\n", userID, input.Name)

	if input.Name = strings.TrimSpace(input.Name); input.Name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Category name is required"})
		return
	}
	if input.ParentID != nil {
		parent, err := checkCategoryParent(utils.DB, userID, nil, *input.ParentID)
		if err == nil {
			err = checkSubCategoryName(utils.DB, userID, nil, parent, input.Name)
		}
		if err != nil {
			respondCategoryError(c, err, "Failed to create category")
			return
		}
	}

	category := models.Category{
		ID:          uuid.New(),
		UserID:      userID,
		Name:        input.Name,
		Description: input.Description,
		ParentID:    input.ParentID,
		IsActive:    input.IsActive == nil || *input.IsActive,
	}

	if err := utils.DB.Create(&category).Error; err != nil {
		fmt.Printf("[DEBUG] CreateCategory - DB create error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create category"})
		return
	}
	// GORM skips a zero-value field that has a column default, so an
	// inactive category would be stored active (and Create reads the default
	// back into the struct); set it explicitly.
	if input.IsActive != nil && !*input.IsActive {
		if err := utils.DB.Model(&category).Update("is_active", false).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create category"})
			return
		}
	}

	fmt.Printf("[DEBUG] CreateCategory - Category created successfully: %s\n", category.ID)
	c.JSON(http.StatusCreated, category)
}

func UpdateCategory(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	fmt.Printf("[DEBUG] UpdateCategory - UserID: %s, ID: %s\n", userID, id)

	// Omitted fields keep their value; parent_id null makes it top-level.
	var input struct {
		Name        string       `json:"name"`
		Description *string      `json:"description"`
		ParentID    optionalUUID `json:"parent_id"`
		IsActive    *bool        `json:"is_active"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		fmt.Printf("[DEBUG] UpdateCategory - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var category models.Category
	if err := utils.DB.Preload("Parent").Where("user_id = ? AND id = ?", userID, id).First(&category).Error; err != nil {
		fmt.Printf("[DEBUG] UpdateCategory - Category not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Category not found"})
		return
	}
	old := category

	name := strings.TrimSpace(input.Name)
	if name == "" {
		name = old.Name
	}
	parentID, parent := old.ParentID, old.Parent
	if input.ParentID.Set {
		parentID = input.ParentID.Value
	}
	parentChanged := (parentID == nil) != (old.ParentID == nil) ||
		(parentID != nil && *parentID != *old.ParentID)

	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if parentChanged {
			parent = nil
			if parentID != nil {
				if old.Parent == nil && strings.EqualFold(old.Name, utils.DefaultCategoryName) {
					return &categoryRuleError{http.StatusBadRequest, fmt.Sprintf("%q is the default category and cannot become a sub-category", old.Name)}
				}
				var err error
				if parent, err = checkCategoryParent(tx, userID, &old.ID, *parentID); err != nil {
					return err
				}
			}
		}
		if parent != nil && (parentChanged || name != old.Name) {
			if err := checkSubCategoryName(tx, userID, &old.ID, parent, name); err != nil {
				return err
			}
		}
		// Products are matched by the old names, so this goes before the move.
		if input.IsActive != nil && *input.IsActive != old.IsActive {
			if err := setCategoryActive(tx, userID, old, *input.IsActive); err != nil {
				return err
			}
			category.IsActive = *input.IsActive
		}
		if parentChanged || name != old.Name {
			if err := moveCategoryProducts(tx, userID, old, name, parent); err != nil {
				return err
			}
		}
		updates := map[string]interface{}{"name": name, "parent_id": parentID}
		if input.Description != nil {
			updates["description"] = *input.Description
		}
		return tx.Model(&models.Category{}).Where("user_id = ? AND id = ?", userID, old.ID).Updates(updates).Error
	})
	if err != nil {
		respondCategoryError(c, err, "Failed to update category")
		return
	}
	category.Name, category.ParentID, category.Parent = name, parentID, parent
	if input.Description != nil {
		category.Description = *input.Description
	}

	fmt.Printf("[DEBUG] UpdateCategory - Category updated successfully: %s\n", id)
	c.JSON(http.StatusOK, category)
}

func DeleteCategory(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	fmt.Printf("[DEBUG] DeleteCategory - UserID: %s, ID: %s\n", userID, id)

	var category models.Category
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&category).Error; err != nil {
		fmt.Printf("[DEBUG] DeleteCategory - Category not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Category not found"})
		return
	}

	if err := deleteCategories(utils.DB, userID, []uuid.UUID{category.ID}); err != nil {
		respondCategoryError(c, err, "Failed to delete category")
		return
	}

	fmt.Printf("[DEBUG] DeleteCategory - Category deleted successfully: %s\n", id)
	c.JSON(http.StatusOK, gin.H{"message": "Category deleted successfully"})
}

func BulkDeleteCategories(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		IDs []uuid.UUID `json:"ids" binding:"required"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := deleteCategories(utils.DB, userID, input.IDs); err != nil {
		respondCategoryError(c, err, "Failed to delete categories")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Categories deleted successfully"})
}

func BulkUpdateCategoryStatus(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		IDs      []uuid.UUID `json:"ids" binding:"required"`
		IsActive bool        `json:"is_active"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var categories []models.Category
	if err := utils.DB.Preload("Parent").Where("user_id = ? AND id IN ?", userID, input.IDs).Find(&categories).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch categories"})
		return
	}

	if len(categories) == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "No categories found"})
		return
	}

	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		for _, category := range categories {
			if err := setCategoryActive(tx, userID, category, input.IsActive); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		respondCategoryError(c, err, "Failed to update categories")
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Categories updated successfully"})
}

// BulkCreateCategories creates many categories in one transaction. Blank
// names are ignored; names that already exist (case-insensitive) or repeat
// within the request are skipped and reported back rather than failing the
// whole batch.
func BulkCreateCategories(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	items, ok := bindBulkCategories(c)
	if !ok {
		return
	}
	parentsChecked := map[uuid.UUID]bool{}
	for _, item := range items {
		if item.ParentID == nil || parentsChecked[*item.ParentID] {
			continue
		}
		if _, err := checkCategoryParent(utils.DB, userID, nil, *item.ParentID); err != nil {
			respondCategoryError(c, err, "Failed to create categories")
			return
		}
		parentsChecked[*item.ParentID] = true
	}
	var existing []bulkCategoryInput
	if err := utils.DB.Model(&models.Category{}).
		Where("user_id = ?", userID).
		Select("name", "parent_id").Find(&existing).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch categories"})
		return
	}
	rows, skipped := planBulkCategories(existing, items)

	toCreate := make([]models.Category, 0, len(rows))
	for _, row := range rows {
		toCreate = append(toCreate, models.Category{
			ID:          uuid.New(),
			UserID:      userID,
			Name:        row.Name,
			Description: row.Description,
			ParentID:    row.ParentID,
			IsActive:    row.active(),
		})
	}

	if len(toCreate) > 0 {
		err := utils.DB.Transaction(func(tx *gorm.DB) error {
			if err := tx.Create(&toCreate).Error; err != nil {
				return err
			}
			return storeInactive(tx, &models.Category{}, userID, rows, func(i int) uuid.UUID { return toCreate[i].ID }, func(i int) { toCreate[i].IsActive = false })
		})
		if err != nil {
			fmt.Printf("[DEBUG] BulkCreateCategories - DB error: %v\n", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create categories"})
			return
		}
	}

	respondBulkCategories(c, toCreate, len(toCreate), skipped)
}
