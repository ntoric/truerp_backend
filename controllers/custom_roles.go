package controllers

import (
	"errors"
	"net/http"
	"strings"
	"truerp/models"
	"truerp/utils"
	"unicode/utf8"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// customRoleBase is the users.role value stored for someone holding a custom
// role: every hard-coded role check then treats them as the least privileged
// built-in role.
const customRoleBase = utils.RoleKeyStaff

// roleError is a client-facing failure with its HTTP status.
type roleError struct {
	status int
	msg    string
}

func (e *roleError) Error() string { return e.msg }

func roleErrorStatus(err error) (int, string) {
	var re *roleError
	if errors.As(err, &re) {
		return re.status, re.msg
	}
	return http.StatusInternalServerError, "Failed to save role"
}

// customRoles selects roles created by super admins. Unlike built-in roles,
// which each store owner has a copy of, custom roles are shared by all stores
// because users can be assigned to several. Rows named like a built-in role
// are legacy seeds that haven't been adopted by EnsureDefaultRoles yet.
func customRoles(db *gorm.DB) *gorm.DB {
	return db.Model(&models.Role{}).
		Where("COALESCE(system_key, '') = '' AND LOWER(TRIM(name)) NOT IN ?", utils.ReservedRoleNames())
}

// editableRoles selects custom roles plus the scope owner's built-in roles.
func editableRoles(db *gorm.DB, ownerID uuid.UUID) *gorm.DB {
	return db.Model(&models.Role{}).Where(
		"(user_id = ? OR (COALESCE(system_key, '') = '' AND LOWER(TRIM(name)) NOT IN ?))",
		ownerID, utils.ReservedRoleNames())
}

// validateCustomRoleName returns the trimmed name if no other role uses it.
func validateCustomRoleName(db *gorm.DB, raw string, excludeID uuid.UUID) (string, error) {
	name := strings.Join(strings.Fields(raw), " ")
	if n := utf8.RuneCountInString(name); n < 2 || n > 50 {
		return "", &roleError{http.StatusBadRequest, "Role name must be 2 to 50 characters"}
	}
	lower := strings.ToLower(name)
	for _, reserved := range utils.ReservedRoleNames() {
		if lower == reserved {
			return "", &roleError{http.StatusConflict, "This name is used by a built-in role. Choose a different name."}
		}
	}
	var count int64
	if err := db.Model(&models.Role{}).
		Where("LOWER(TRIM(name)) = ? AND id <> ?", lower, excludeID).
		Count(&count).Error; err != nil {
		return "", err
	}
	if count > 0 {
		return "", &roleError{http.StatusConflict, "A role with this name already exists"}
	}
	return name, nil
}

// loadPermissions resolves permission ids, rejecting unknown ones.
func loadPermissions(db *gorm.DB, ids []uuid.UUID) ([]models.Permission, error) {
	perms := []models.Permission{}
	unique := map[uuid.UUID]bool{}
	for _, id := range ids {
		unique[id] = true
	}
	if len(unique) == 0 {
		return perms, nil
	}
	if err := db.Where("id IN ?", ids).Find(&perms).Error; err != nil {
		return nil, err
	}
	if len(perms) != len(unique) {
		return nil, &roleError{http.StatusBadRequest, "One or more permissions are invalid"}
	}
	return perms, nil
}

// findAssignableCustomRole resolves a custom_role_id sent by actor.
func findAssignableCustomRole(db *gorm.DB, actor models.User, raw string) (*models.Role, error) {
	if !utils.IsSuperAdminRole(actor.Role) {
		return nil, &roleError{http.StatusForbidden, "Only super admins can assign custom roles"}
	}
	id, err := uuid.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, &roleError{http.StatusBadRequest, "Invalid role"}
	}
	var role models.Role
	err = customRoles(db).Where("id = ? AND is_active = ?", id, true).First(&role).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, &roleError{http.StatusBadRequest, "Role not found or inactive"}
	}
	if err != nil {
		return nil, err
	}
	return &role, nil
}

// setCustomRole replaces the user's custom role; nil removes it.
func setCustomRole(tx *gorm.DB, userID uuid.UUID, role *models.Role) error {
	if err := tx.Where("user_id = ?", userID).Delete(&models.UserRole{}).Error; err != nil {
		return err
	}
	if role == nil {
		return nil
	}
	return tx.Omit("Role").Create(&models.UserRole{ID: uuid.New(), UserID: userID, RoleID: role.ID}).Error
}

type customRoleRow struct {
	UserID uuid.UUID
	RoleID uuid.UUID
	Name   string
}

// customRolesByUser maps user ids to their (non-deleted) custom role.
func customRolesByUser(db *gorm.DB, userIDs ...uuid.UUID) map[uuid.UUID]customRoleRow {
	out := map[uuid.UUID]customRoleRow{}
	if len(userIDs) == 0 {
		return out
	}
	var rows []customRoleRow
	db.Table("user_roles").
		Select("user_roles.user_id, user_roles.role_id, roles.name").
		Joins("JOIN roles ON roles.id = user_roles.role_id AND roles.deleted_at IS NULL").
		Where("user_roles.user_id IN ?", userIDs).
		Scan(&rows)
	for _, r := range rows {
		out[r.UserID] = r
	}
	return out
}

func addCustomRole(resp map[string]interface{}, rows map[uuid.UUID]customRoleRow, userID uuid.UUID) {
	if r, ok := rows[userID]; ok {
		resp["custom_role_id"] = r.RoleID
		resp["custom_role_name"] = r.Name
	}
}

// countRoleUsers counts existing users who hold the role.
func countRoleUsers(db *gorm.DB, roleID uuid.UUID) (int64, error) {
	var count int64
	err := db.Table("user_roles").
		Joins("JOIN users ON users.id = user_roles.user_id AND users.deleted_at IS NULL").
		Where("user_roles.role_id = ?", roleID).
		Count(&count).Error
	return count, err
}
