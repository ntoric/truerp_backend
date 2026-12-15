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

// builtinRoleRank lists assignable built-in roles, most privileged first.
var builtinRoleRank = []string{
	utils.RoleKeyAdmin, utils.RoleKeyManager, utils.RoleKeyAccountant, utils.RoleKeyStaff,
}

// customRoleRef is a custom role as shown on a user.
type customRoleRef struct {
	ID   uuid.UUID `json:"id"`
	Name string    `json:"name"`
}

// roleSet is everything assigned to one user.
type roleSet struct {
	builtin []string // in builtinRoleRank order
	custom  []uuid.UUID
}

// primary is the users.role value: the most privileged built-in role.
func (r roleSet) primary() string {
	if len(r.builtin) == 0 {
		return customRoleBase
	}
	return r.builtin[0]
}

func (r roleSet) builtinColumn() string { return strings.Join(r.builtin, ",") }

// userBuiltinRoles returns the built-in roles a user holds.
func userBuiltinRoles(u models.User, hasCustom bool) []string {
	if u.BuiltinRoles != "" && !isProtectedRole(u.Role) {
		return strings.Split(u.BuiltinRoles, ",")
	}
	if hasCustom && u.Role == customRoleBase {
		return []string{}
	}
	return []string{u.Role}
}

// resolveRoleSet validates the roles actor wants to give. Roles in held may
// always be kept; newly added ones must be assignable by the actor. Custom
// roles can be given by super admins and, when assignCustom is set, by those
// who manage roles (canAssignCustomRoles).
func resolveRoleSet(db *gorm.DB, actor models.User, builtin, customIDs []string, held roleSet, assignCustom bool) (roleSet, error) {
	var out roleSet
	superAdmin := utils.IsSuperAdminRole(actor.Role)

	heldBuiltin := map[string]bool{}
	for _, k := range held.builtin {
		heldBuiltin[k] = true
	}
	want := map[string]bool{}
	for _, raw := range builtin {
		want[strings.ToLower(strings.TrimSpace(raw))] = true
	}
	for _, k := range builtinRoleRank {
		if !want[k] {
			continue
		}
		delete(want, k)
		if !superAdmin && !heldBuiltin[k] && !isStoreAdminAssignableRole(k) {
			return out, &roleError{http.StatusForbidden, "Store admins can only assign admin or staff roles"}
		}
		out.builtin = append(out.builtin, k)
	}
	if len(want) > 0 {
		return out, &roleError{http.StatusBadRequest, "Invalid role"}
	}

	heldCustom := map[uuid.UUID]bool{}
	for _, id := range held.custom {
		heldCustom[id] = true
	}
	seen := map[uuid.UUID]bool{}
	for _, raw := range customIDs {
		id, err := uuid.Parse(strings.TrimSpace(raw))
		if err != nil {
			return out, &roleError{http.StatusBadRequest, "Invalid role"}
		}
		if seen[id] {
			continue
		}
		seen[id] = true
		if !heldCustom[id] {
			if !superAdmin && !assignCustom {
				return out, &roleError{http.StatusForbidden, "Only people who manage roles can assign custom roles"}
			}
			var count int64
			if err := customRoles(db).Where("id = ? AND is_active = ?", id, true).Count(&count).Error; err != nil {
				return out, err
			}
			if count == 0 {
				return out, &roleError{http.StatusBadRequest, "Role not found or inactive"}
			}
		}
		out.custom = append(out.custom, id)
	}

	if len(out.builtin) == 0 && len(out.custom) == 0 {
		return out, &roleError{http.StatusBadRequest, "Select at least one role"}
	}
	return out, nil
}

// setCustomRoles replaces the user's custom roles.
func setCustomRoles(tx *gorm.DB, userID uuid.UUID, roleIDs []uuid.UUID) error {
	if err := tx.Where("user_id = ?", userID).Delete(&models.UserRole{}).Error; err != nil {
		return err
	}
	for _, id := range roleIDs {
		if err := tx.Omit("Role").Create(&models.UserRole{ID: uuid.New(), UserID: userID, RoleID: id}).Error; err != nil {
			return err
		}
	}
	return nil
}

// customRolesByUser maps user ids to their (non-deleted) custom roles.
func customRolesByUser(db *gorm.DB, userIDs ...uuid.UUID) (map[uuid.UUID][]customRoleRef, error) {
	out := map[uuid.UUID][]customRoleRef{}
	if len(userIDs) == 0 {
		return out, nil
	}
	var rows []struct {
		UserID uuid.UUID
		RoleID uuid.UUID
		Name   string
	}
	err := db.Table("user_roles").
		Select("user_roles.user_id, user_roles.role_id, roles.name").
		Joins("JOIN roles ON roles.id = user_roles.role_id AND roles.deleted_at IS NULL").
		Where("user_roles.user_id IN ?", userIDs).
		Order("roles.name").
		Scan(&rows).Error
	for _, r := range rows {
		out[r.UserID] = append(out[r.UserID], customRoleRef{ID: r.RoleID, Name: r.Name})
	}
	return out, err
}

// heldRoles loads everything currently assigned to a user.
func heldRoles(db *gorm.DB, u models.User) (roleSet, error) {
	byUser, err := customRolesByUser(db, u.ID)
	if err != nil {
		return roleSet{}, err
	}
	refs := byUser[u.ID]
	set := roleSet{builtin: userBuiltinRoles(u, len(refs) > 0)}
	for _, r := range refs {
		set.custom = append(set.custom, r.ID)
	}
	return set, nil
}

// addUserRoles puts every role of the user in an API response.
func addUserRoles(resp map[string]interface{}, u models.User, refs []customRoleRef) {
	if refs == nil {
		refs = []customRoleRef{}
	}
	resp["roles"] = userBuiltinRoles(u, len(refs) > 0)
	resp["custom_roles"] = refs
}

// addRolesFor is addUserRoles for a single user. A failed lookup only drops
// the custom roles from the response.
func addRolesFor(resp map[string]interface{}, u models.User) {
	refs, _ := customRolesByUser(utils.DB, u.ID)
	addUserRoles(resp, u, refs[u.ID])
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
