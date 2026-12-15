package controllers

import (
	"fmt"
	"net/http"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// roleManager is someone allowed to manage roles: a super admin, or anyone
// whose roles in the current store include roles.manage. Everyone but a super
// admin is held to what they can do themselves, so managing roles can't be
// used to gain access.
type roleManager struct {
	actor      models.User
	superAdmin bool
	access     utils.Access // in the current store
	ownerID    uuid.UUID    // owner of the current store's built-in roles
}

// requireRoleManager loads the caller, or refuses the request.
func requireRoleManager(c *gin.Context) (*roleManager, bool) {
	actor, err := loadActor(c)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return nil, false
	}
	ownerID, _ := c.MustGet("user_id").(uuid.UUID)
	m := &roleManager{actor: actor, ownerID: ownerID, superAdmin: utils.IsSuperAdminRole(actor.Role)}
	if m.superAdmin {
		m.access = utils.Access{All: true}
		return m, true
	}
	if m.access, err = utils.LoadAccess(utils.DB, actor.ID, ownerID); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to check permissions"})
		return nil, false
	}
	if !m.access.CanAny("roles.manage") {
		c.JSON(http.StatusForbidden, gin.H{"error": "You don't have permission to manage roles"})
		return nil, false
	}
	return m, true
}

// canGrant reports whether m may add p to a role or take it away.
func (m *roleManager) canGrant(p models.Permission) bool {
	if utils.IsReservedPermission(p.Name) {
		return false
	}
	if m.superAdmin {
		return true
	}
	return !utils.IsSuperAdminOnly(p) && m.access.CanAny(p.Name)
}

// canEdit reports whether m may change, switch off or delete the role: never
// Super Admin's for anyone else, and only roles granting nothing m lacks.
func (m *roleManager) canEdit(role models.Role) bool {
	if m.superAdmin {
		return true
	}
	if role.SystemKey == utils.RoleKeySuperAdmin {
		return false
	}
	for _, p := range role.Permissions {
		if !utils.IsReservedPermission(p.Name) && !m.access.CanAny(p.Name) {
			return false
		}
	}
	return true
}

// resolveGrants returns a role's new permissions: those requested that m may
// grant, plus current ones m may not change, which stay as they are. Asking
// for a permission m may not grant, that the role doesn't have, is refused.
func (m *roleManager) resolveGrants(current, requested []models.Permission) ([]models.Permission, error) {
	has := map[uuid.UUID]bool{}
	for _, p := range current {
		has[p.ID] = true
	}
	out := []models.Permission{}
	want := map[uuid.UUID]bool{}
	for _, p := range requested {
		if want[p.ID] {
			continue
		}
		want[p.ID] = true
		if !m.canGrant(p) && !has[p.ID] {
			return nil, &roleError{http.StatusForbidden, fmt.Sprintf("You can't give the %q permission to a role", permissionLabel(p))}
		}
		out = append(out, p)
	}
	for _, p := range current {
		if !want[p.ID] && !m.canGrant(p) {
			out = append(out, p)
		}
	}
	return out, nil
}

func permissionLabel(p models.Permission) string {
	if p.Label != "" {
		return p.Label
	}
	return p.Name
}

// roleView is a role as the roles page shows it.
type roleView struct {
	models.Role
	Editable bool `json:"editable"`
}

// permissionView is a permission as the roles page shows it.
type permissionView struct {
	models.Permission
	SuperAdminOnly bool `json:"super_admin_only"`
	// Grantable: the caller may add it to a role or take it away.
	Grantable bool `json:"grantable"`
}

// canAssignCustomRoles reports whether actor may give people custom roles in
// the current store: super admins, and those who manage roles. What the roles
// grant is still checked against the actor's own access (grantsWithin).
func canAssignCustomRoles(c *gin.Context, actor models.User) bool {
	if utils.IsSuperAdminRole(actor.Role) {
		return true
	}
	ownerID, ok := c.Get("user_id")
	if !ok {
		return false
	}
	id, _ := ownerID.(uuid.UUID)
	access, err := utils.LoadAccess(utils.DB, actor.ID, id)
	return err == nil && access.CanAny("roles.manage")
}

// SetAdminRoleManagement switches on or off, for one store, whether people
// with the built-in Admin role may manage roles and permissions there. Super
// admins only (see routes).
func SetAdminRoleManagement(c *gin.Context) {
	storeID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid store id"})
		return
	}
	var input struct {
		Enabled *bool `json:"enabled"`
	}
	if err := c.ShouldBindJSON(&input); err != nil || input.Enabled == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "enabled must be true or false"})
		return
	}
	var store models.Store
	if err := utils.DB.First(&store, "id = ?", storeID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Store not found"})
		return
	}
	if err := utils.DB.Model(&store).Update("admin_role_management", *input.Enabled).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update store"})
		return
	}
	c.JSON(http.StatusOK, utils.StorePublicJSON(store))
}
