package utils

import (
	"strings"
	"sync"
	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Access is what one user may do in one store.
type Access struct {
	All   bool
	perms map[string]bool
}

// NewAccess builds an Access holding exactly the given permissions.
func NewAccess(keys ...string) Access {
	a := Access{perms: map[string]bool{}}
	for _, k := range keys {
		a.perms[k] = true
	}
	return a
}

// CanAny reports whether at least one of the permissions is held.
func (a Access) CanAny(keys ...string) bool {
	if a.All {
		return true
	}
	for _, k := range keys {
		if a.perms[k] {
			return true
		}
	}
	return false
}

// Keys lists the held permissions in catalog order.
func (a Access) Keys() []string {
	out := []string{}
	for _, d := range permissionCatalog {
		if a.CanAny(d.Key) {
			out = append(out, d.Key)
		}
	}
	return out
}

// IsPermissionKey reports whether key is in the permission catalog.
func IsPermissionKey(key string) bool {
	_, ok := catalogByKey[key]
	return ok
}

var ensureRolesMu sync.Mutex

// LoadAccess combines the permissions of every active role the user holds:
// built-in roles as configured for the store owned by ownerID, plus custom
// roles. It reads the database on every call so that role
// edits apply immediately.
func LoadAccess(db *gorm.DB, userID, ownerID uuid.UUID) (Access, error) {
	var user models.User
	if err := db.Select("id", "role", "builtin_roles").First(&user, "id = ?", userID).Error; err != nil {
		return Access{}, err
	}
	if IsSuperAdminRole(user.Role) {
		return Access{All: true}, nil
	}

	count := func() (n int64, err error) {
		err = db.Model(&models.Role{}).Where("user_id = ? AND system_key <> ''", ownerID).Count(&n).Error
		return
	}
	n, err := count()
	if err != nil {
		return Access{}, err
	}
	// Stores whose roles page was never opened may not have roles yet.
	if n == 0 {
		ensureRolesMu.Lock()
		if n, err = count(); err == nil && n == 0 {
			EnsureDefaultRoles(db, ownerID)
		}
		ensureRolesMu.Unlock()
	}
	// users.role is "staff" for people who hold only custom roles; they get
	// those roles' permissions and nothing from Staff.
	var customIDs []uuid.UUID
	if err := db.Model(&models.UserRole{}).
		Joins("JOIN roles ON roles.id = user_roles.role_id AND roles.deleted_at IS NULL AND roles.is_active = ?", true).
		Where("user_roles.user_id = ?", userID).
		Pluck("user_roles.role_id", &customIDs).Error; err != nil {
		return Access{}, err
	}
	var assigned int64
	if err := db.Model(&models.UserRole{}).Where("user_id = ?", userID).Count(&assigned).Error; err != nil {
		return Access{}, err
	}
	var builtin []string
	switch {
	case user.BuiltinRoles != "":
		builtin = strings.Split(user.BuiltinRoles, ",")
	case assigned == 0 || user.Role != RoleKeyStaff:
		builtin = []string{user.Role}
	}

	var roleIDs []uuid.UUID
	if len(builtin) > 0 {
		if err := db.Model(&models.Role{}).
			Where("user_id = ? AND system_key IN ? AND is_active = ?", ownerID, builtin, true).
			Pluck("id", &roleIDs).Error; err != nil {
			return Access{}, err
		}
	}
	roleIDs = append(roleIDs, customIDs...)
	if len(roleIDs) == 0 {
		return NewAccess(), nil
	}

	var keys []string
	err = db.Table("permissions").
		Joins("JOIN role_permissions ON role_permissions.permission_id = permissions.id").
		Where("role_permissions.role_id IN ?", roleIDs).
		Distinct().Pluck("permissions.name", &keys).Error
	if err != nil {
		return Access{}, err
	}
	return NewAccess(keys...), nil
}

const accessContextKey = "access"

// SetAccess stores the caller's access on the request.
func SetAccess(c *gin.Context, a Access) { c.Set(accessContextKey, a) }

// Can reports whether the caller holds at least one of the permissions, for
// checks that depend on the request body. AuthRequired always sets the access;
// without it (server-internal calls) there is no caller to restrict.
func Can(c *gin.Context, keys ...string) bool {
	v, ok := c.Get(accessContextKey)
	if !ok {
		return true
	}
	a, _ := v.(Access)
	return a.CanAny(keys...)
}
