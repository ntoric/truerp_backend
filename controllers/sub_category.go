package controllers

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Sub-categories are Category rows with a parent, one level deep. A product
// stores both names: Category is always the top-level one (so reports,
// promotions and filters by category keep covering the whole group) and
// SubCategory the optional child.

// topLevelCategorySQL matches categories without a live parent. A child whose
// parent was deleted before sub-categories were protected counts as top-level.
const topLevelCategorySQL = "(categories.parent_id IS NULL OR categories.parent_id NOT IN (SELECT id FROM categories WHERE user_id = ? AND deleted_at IS NULL))"

// categoryRuleError is a rule violation to show to the user as is.
type categoryRuleError struct {
	status int
	msg    string
}

func (e *categoryRuleError) Error() string { return e.msg }

func findTopLevelCategory(db *gorm.DB, userID uuid.UUID, name string) (*models.Category, error) {
	var cats []models.Category
	err := db.Where("user_id = ? AND LOWER(name) = LOWER(?)", userID, strings.TrimSpace(name)).
		Where(topLevelCategorySQL, userID).
		Order("created_at").Limit(1).Find(&cats).Error
	if err != nil || len(cats) == 0 {
		return nil, err
	}
	return &cats[0], nil
}

// subCategoriesNamed returns the sub-categories called name, with Parent
// loaded; category narrows them to that top-level category when not blank.
func subCategoriesNamed(db *gorm.DB, userID uuid.UUID, category, name string) ([]models.Category, error) {
	var rows []models.Category
	if err := db.Preload("Parent").
		Where("user_id = ? AND parent_id IS NOT NULL AND LOWER(name) = LOWER(?)", userID, strings.TrimSpace(name)).
		Order("created_at").Find(&rows).Error; err != nil {
		return nil, err
	}
	out := rows[:0]
	for _, r := range rows {
		if r.Parent == nil {
			continue
		}
		if category == "" || strings.EqualFold(strings.TrimSpace(r.Parent.Name), strings.TrimSpace(category)) {
			out = append(out, r)
		}
	}
	return out, nil
}

// resolveProductCategory checks the category/sub-category pair chosen for a
// product. A sub-category must exist under the category. Clients that only
// know categories may send a sub-category's name as the category; when that is
// unambiguous it is split into the pair.
func resolveProductCategory(db *gorm.DB, userID uuid.UUID, category, sub string) (string, string, error) {
	category = utils.ResolveCategoryName(category)
	sub = strings.TrimSpace(sub)
	if sub != "" {
		matches, err := subCategoriesNamed(db, userID, category, sub)
		if err != nil {
			return "", "", err
		}
		if len(matches) == 0 {
			return "", "", &categoryRuleError{400, fmt.Sprintf("%q is not a sub-category of %q", sub, category)}
		}
		return matches[0].Parent.Name, matches[0].Name, nil
	}
	top, err := findTopLevelCategory(db, userID, category)
	if err != nil || top != nil {
		return category, "", err
	}
	matches, err := subCategoriesNamed(db, userID, "", category)
	if err != nil {
		return "", "", err
	}
	if len(matches) == 1 {
		return matches[0].Parent.Name, matches[0].Name, nil
	}
	return category, "", nil
}

// respondProductCategoryError answers a resolveProductCategory failure.
func respondProductCategoryError(c *gin.Context, err error) {
	var rule *categoryRuleError
	if errors.As(err, &rule) {
		c.JSON(rule.status, gin.H{"error": rule.msg, "fields": gin.H{"sub_category": rule.msg}})
		return
	}
	c.JSON(500, gin.H{"error": "Failed to check the product category"})
}

// ensureProductSubCategory is resolveProductCategory for imports: a missing
// category or sub-category is created instead of rejected. Rows without a
// sub-category are left alone.
func ensureProductSubCategory(db *gorm.DB, userID uuid.UUID, category, sub string) (string, string, error) {
	category = utils.ResolveCategoryName(category)
	sub = strings.TrimSpace(sub)
	if sub == "" {
		return category, "", nil
	}
	matches, err := subCategoriesNamed(db, userID, category, sub)
	if err != nil {
		return "", "", err
	}
	if len(matches) > 0 {
		return matches[0].Parent.Name, matches[0].Name, nil
	}
	parent, err := findTopLevelCategory(db, userID, category)
	if err != nil {
		return "", "", err
	}
	if parent == nil {
		parent = &models.Category{ID: uuid.New(), UserID: userID, Name: category, IsActive: true}
		if err := db.Create(parent).Error; err != nil {
			return "", "", err
		}
	}
	child := models.Category{ID: uuid.New(), UserID: userID, Name: sub, ParentID: &parent.ID, IsActive: true}
	if err := db.Create(&child).Error; err != nil {
		return "", "", err
	}
	return parent.Name, child.Name, nil
}

// checkCategoryParent loads the parent chosen for a category and enforces the
// single level of nesting. id is nil when the category is being created.
func checkCategoryParent(db *gorm.DB, userID uuid.UUID, id *uuid.UUID, parentID uuid.UUID) (*models.Category, error) {
	if id != nil && *id == parentID {
		return nil, &categoryRuleError{400, "A category cannot be its own parent"}
	}
	var parents []models.Category
	if err := db.Preload("Parent").Where("user_id = ? AND id = ?", userID, parentID).Limit(1).Find(&parents).Error; err != nil {
		return nil, err
	}
	if len(parents) == 0 {
		return nil, &categoryRuleError{400, "Parent category not found"}
	}
	if parents[0].Parent != nil {
		return nil, &categoryRuleError{400, fmt.Sprintf("%q is a sub-category and cannot have sub-categories of its own", parents[0].Name)}
	}
	if id != nil {
		var children int64
		if err := db.Model(&models.Category{}).Where("user_id = ? AND parent_id = ?", userID, *id).Count(&children).Error; err != nil {
			return nil, err
		}
		if children > 0 {
			return nil, &categoryRuleError{400, "This category has sub-categories, so it cannot become a sub-category itself"}
		}
	}
	return &parents[0], nil
}

// checkSubCategoryName rejects a second sub-category of the same name under
// one parent; products refer to sub-categories by name.
func checkSubCategoryName(db *gorm.DB, userID uuid.UUID, id *uuid.UUID, parent *models.Category, name string) error {
	q := db.Model(&models.Category{}).
		Where("user_id = ? AND parent_id = ? AND LOWER(name) = LOWER(?)", userID, parent.ID, name)
	if id != nil {
		q = q.Where("id <> ?", *id)
	}
	var n int64
	if err := q.Count(&n).Error; err != nil {
		return err
	}
	if n > 0 {
		return &categoryRuleError{409, fmt.Sprintf("%q already has a sub-category named %q", parent.Name, name)}
	}
	return nil
}

func respondCategoryError(c *gin.Context, err error, fallback string) {
	var rule *categoryRuleError
	if errors.As(err, &rule) {
		c.JSON(rule.status, gin.H{"error": rule.msg})
		return
	}
	fmt.Printf("[DEBUG] category error: %v\n", err)
	c.JSON(500, gin.H{"error": fallback})
}

// productsInCategory selects the products filed under cat: everything in a
// top-level category, or just the sub-category's own. cat.Parent must be
// loaded.
func productsInCategory(db *gorm.DB, userID uuid.UUID, cat models.Category) *gorm.DB {
	q := db.Model(&models.Product{}).Where("user_id = ?", userID)
	if cat.Parent != nil {
		return q.Where("category = ? AND sub_category = ?", cat.Parent.Name, cat.Name)
	}
	return q.Where("category = ?", cat.Name)
}

// setCategoryActive switches a category, its sub-categories and all of their
// products on or off. cat.Parent must be loaded.
func setCategoryActive(tx *gorm.DB, userID uuid.UUID, cat models.Category, active bool) error {
	if err := tx.Model(&models.Category{}).
		Where("user_id = ? AND (id = ? OR parent_id = ?)", userID, cat.ID, cat.ID).
		Update("is_active", active).Error; err != nil {
		return err
	}
	return productsInCategory(tx, userID, cat).Update("is_active", active).Error
}

// moveCategoryProducts carries products along when a category is renamed or
// moved under another parent, because they refer to it by name. Promotions
// aimed at a renamed top-level category follow too.
func moveCategoryProducts(tx *gorm.DB, userID uuid.UUID, old models.Category, name string, parent *models.Category) error {
	updates := map[string]interface{}{}
	switch {
	case parent != nil:
		updates["category"], updates["sub_category"] = parent.Name, name
	case old.Parent != nil: // promoted to top level
		updates["category"], updates["sub_category"] = name, ""
	default:
		updates["category"] = name
	}
	if err := productsInCategory(tx, userID, old).Updates(updates).Error; err != nil {
		return err
	}
	if old.Parent != nil || parent != nil {
		return nil
	}

	var promotions []models.Promotion
	if err := tx.Where("user_id = ? AND apply_to = ?", userID, "categories").Find(&promotions).Error; err != nil {
		return err
	}
	for _, p := range promotions {
		changed := false
		names := make(models.StringList, len(p.Categories))
		for i, n := range p.Categories {
			names[i] = n
			if strings.EqualFold(strings.TrimSpace(n), strings.TrimSpace(old.Name)) {
				names[i], changed = name, true
			}
		}
		if !changed {
			continue
		}
		if err := tx.Model(&models.Promotion{}).Where("user_id = ? AND id = ?", userID, p.ID).
			Update("categories", names).Error; err != nil {
			return err
		}
	}
	return nil
}

// deleteCategories removes the categories in ids. A category can only go
// together with its sub-categories; products of a deleted sub-category stay in
// the parent category.
func deleteCategories(db *gorm.DB, userID uuid.UUID, ids []uuid.UUID) error {
	return db.Transaction(func(tx *gorm.DB) error {
		var children []models.Category
		if err := tx.Preload("Parent").
			Where("user_id = ? AND parent_id IN ? AND id NOT IN ?", userID, ids, ids).
			Order("name").Limit(1).Find(&children).Error; err != nil {
			return err
		}
		if len(children) > 0 {
			parent := "This category"
			if children[0].Parent != nil {
				parent = fmt.Sprintf("%q", children[0].Parent.Name)
			}
			return &categoryRuleError{409, parent + " still has sub-categories. Delete or move them first."}
		}

		var cats []models.Category
		if err := tx.Preload("Parent").Where("user_id = ? AND id IN ?", userID, ids).Find(&cats).Error; err != nil {
			return err
		}
		for _, cat := range cats {
			if cat.Parent == nil {
				continue
			}
			if err := productsInCategory(tx, userID, cat).Update("sub_category", "").Error; err != nil {
				return err
			}
		}
		return tx.Where("user_id = ? AND id IN ?", userID, ids).Delete(&models.Category{}).Error
	})
}

// optionalUUID tells an omitted JSON field (keep the value) from an explicit
// null (clear it).
type optionalUUID struct {
	Set   bool
	Value *uuid.UUID
}

func (o *optionalUUID) UnmarshalJSON(b []byte) error {
	o.Set = true
	return json.Unmarshal(b, &o.Value)
}

// productCategoryCondition builds the SQL condition for the category and
// sub_category query parameters on the products table (prefix is its alias
// with a dot, or ""). It is empty when neither filter is set.
func productCategoryCondition(c *gin.Context, prefix string) (string, []interface{}) {
	var conds []string
	var args []interface{}
	for _, param := range []string{"category", "sub_category"} {
		if v := c.Query(param); v != "" && v != "all" {
			conds = append(conds, prefix+param+" = ?")
			args = append(args, v)
		}
	}
	return strings.Join(conds, " AND "), args
}

// filterByProductCategory applies productCategoryCondition to a query on a
// table that refers to products through column.
func filterByProductCategory(c *gin.Context, query *gorm.DB, userID uuid.UUID, column string) *gorm.DB {
	cond, args := productCategoryCondition(c, "")
	if cond == "" {
		return query
	}
	return query.Where(column+" IN (SELECT id FROM products WHERE user_id = ? AND "+cond+")", append([]interface{}{userID}, args...)...)
}
