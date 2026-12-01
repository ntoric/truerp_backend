package utils

import (
	"testing"
	"truerp/models"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func openRBACTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&models.Role{}, &models.Permission{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func rolePermNames(t *testing.T, db *gorm.DB, ownerID uuid.UUID, systemKey string) map[string]bool {
	t.Helper()
	var role models.Role
	if err := db.Where("user_id = ? AND system_key = ?", ownerID, systemKey).Preload("Permissions").First(&role).Error; err != nil {
		t.Fatalf("load role %s: %v", systemKey, err)
	}
	out := map[string]bool{}
	for _, p := range role.Permissions {
		out[p.Name] = true
	}
	return out
}

func templateNames(roleKey string) map[string]bool {
	out := map[string]bool{}
	for _, d := range permissionCatalog {
		if templateHas(d, roleKey) {
			out[d.Key] = true
		}
	}
	return out
}

func TestPermissionCatalogIsWellFormed(t *testing.T) {
	seen := map[string]bool{}
	for _, d := range permissionCatalog {
		if seen[d.Key] {
			t.Errorf("duplicate permission key %q", d.Key)
		}
		seen[d.Key] = true
		if _, action := splitPermKey(d.Key); action == "" {
			t.Errorf("permission %q is not resource.action", d.Key)
		}
		if d.Module == "" || d.Label == "" || d.Description == "" {
			t.Errorf("permission %q is missing module, label or description", d.Key)
		}
	}
	for _, k := range legacyPermissionKeys {
		if !seen[k] {
			t.Errorf("legacy permission %q was dropped from the catalog", k)
		}
	}
}

func TestEnsureDefaultRolesFreshInstall(t *testing.T) {
	db := openRBACTestDB(t)
	SeedPermissions(db)
	owner := uuid.New()
	EnsureDefaultRoles(db, owner)
	EnsureDefaultRoles(db, owner) // idempotent

	var count int64
	db.Model(&models.Role{}).Where("user_id = ?", owner).Count(&count)
	if count != int64(len(defaultRoleTemplates)) {
		t.Fatalf("roles = %d, want %d", count, len(defaultRoleTemplates))
	}
	for _, tpl := range defaultRoleTemplates {
		got := rolePermNames(t, db, owner, tpl.Key)
		want := templateNames(tpl.Key)
		if len(got) != len(want) {
			t.Errorf("%s has %d permissions, want %d", tpl.Key, len(got), len(want))
		}
	}
	if sa := rolePermNames(t, db, owner, RoleKeySuperAdmin); len(sa) != len(permissionCatalog) {
		t.Errorf("super admin has %d permissions, want all %d", len(sa), len(permissionCatalog))
	}
	staff := rolePermNames(t, db, owner, RoleKeyStaff)
	if !staff["invoices.create"] || staff["invoices.delete"] || staff["products.cost_price"] {
		t.Errorf("unexpected staff permissions: %v", staff)
	}
}

func TestEnsureDefaultRolesUpgradesLegacyRoles(t *testing.T) {
	db := openRBACTestDB(t)
	owner := uuid.New()

	// Recreate the pre-expansion state: 21 permissions and three roles
	// with no system key.
	legacy := map[string]models.Permission{}
	for _, k := range legacyPermissionKeys {
		res, act := splitPermKey(k)
		p := models.Permission{ID: uuid.New(), Name: k, Resource: res, Action: act, Description: "old"}
		db.Create(&p)
		legacy[k] = p
	}
	mkRole := func(name string, keys map[string]bool) models.Role {
		role := models.Role{ID: uuid.New(), UserID: owner, Name: name, IsActive: true}
		db.Create(&role)
		var perms []models.Permission
		for k := range keys {
			perms = append(perms, legacy[k])
		}
		db.Model(&role).Association("Permissions").Append(&perms)
		return role
	}
	mkRole("Super Admin", legacyRoleKeys(RoleKeySuperAdmin))
	mkRole("Staff", legacyRoleKeys(RoleKeyStaff)) // untouched seed
	customAdmin := legacyRoleKeys(RoleKeyAdmin)
	delete(customAdmin, "invoices.delete") // owner customised this one
	mkRole("Admin", customAdmin)
	mkRole("Delivery boys", map[string]bool{"invoices.read": true})

	SeedPermissions(db) // startup
	EnsureDefaultRoles(db, owner)
	EnsureDefaultRoles(db, owner)

	var count int64
	db.Model(&models.Role{}).Where("user_id = ?", owner).Count(&count)
	if count != int64(len(defaultRoleTemplates))+1 {
		t.Fatalf("roles = %d, want %d (no duplicates)", count, len(defaultRoleTemplates)+1)
	}

	var p models.Permission
	db.Where("name = ?", "invoices.read").First(&p)
	if p.Label != "View sales invoices" || p.Module != "Sales invoices" {
		t.Errorf("legacy permission not relabelled: %+v", p)
	}

	staff := rolePermNames(t, db, owner, RoleKeyStaff)
	if want := templateNames(RoleKeyStaff); len(staff) != len(want) || staff["audit.read"] {
		t.Errorf("untouched legacy Staff role should match new template; got %d perms", len(staff))
	}

	admin := rolePermNames(t, db, owner, RoleKeyAdmin)
	if admin["invoices.delete"] {
		t.Error("customised Admin role regained a permission the owner removed")
	}
	if !admin["purchases.create"] || !admin["invoices.cancel"] {
		t.Error("customised Admin role did not gain new permissions")
	}

	if sa := rolePermNames(t, db, owner, RoleKeySuperAdmin); len(sa) != len(permissionCatalog) {
		t.Errorf("super admin has %d permissions, want %d", len(sa), len(permissionCatalog))
	}

	var custom models.Role
	db.Where("user_id = ? AND name = ?", owner, "Delivery boys").Preload("Permissions").First(&custom)
	if custom.SystemKey != "" || len(custom.Permissions) != 1 {
		t.Errorf("custom role was modified: %+v", custom)
	}
}

func TestSeedPermissionsGrantsNewPermissionsToSystemRoles(t *testing.T) {
	db := openRBACTestDB(t)
	SeedPermissions(db)
	owner := uuid.New()
	EnsureDefaultRoles(db, owner)

	// Simulate a permission added in a later release.
	var p models.Permission
	db.Where("name = ?", "invoices.backdate").First(&p)
	db.Exec("DELETE FROM role_permissions WHERE permission_id = ?", p.ID)
	db.Delete(&p)

	SeedPermissions(db)

	if !rolePermNames(t, db, owner, RoleKeyManager)["invoices.backdate"] {
		t.Error("manager did not receive the new permission")
	}
	if rolePermNames(t, db, owner, RoleKeyStaff)["invoices.backdate"] {
		t.Error("staff received a permission outside its template")
	}
}

func TestSeedPermissionsSplit(t *testing.T) {
	db := openRBACTestDB(t)
	SeedPermissions(db)
	owner := uuid.New()
	EnsureDefaultRoles(db, owner)

	// Before the split: the manager lost cost prices and a custom role has them.
	var old, split models.Permission
	db.Where("name = ?", "products.cost_price").First(&old)
	db.Where("name = ?", "pos.cost_price").First(&split)
	db.Exec("DELETE FROM role_permissions WHERE permission_id = ?", split.ID)
	db.Delete(&split)
	var manager models.Role
	db.First(&manager, "user_id = ? AND system_key = ?", owner, RoleKeyManager)
	db.Model(&manager).Association("Permissions").Delete(&old)
	custom := models.Role{ID: uuid.New(), UserID: owner, Name: "Senior cashier", IsActive: true}
	db.Create(&custom)
	db.Model(&custom).Association("Permissions").Append(&old)

	SeedPermissions(db)

	has := func(id uuid.UUID) bool {
		var n int64
		db.Table("role_permissions").Joins("JOIN permissions ON permissions.id = role_permissions.permission_id").
			Where("role_id = ? AND permissions.name = ?", id, "pos.cost_price").Count(&n)
		return n == 1
	}
	if has(manager.ID) {
		t.Error("manager gained pos.cost_price")
	}
	if !has(custom.ID) || !rolePermNames(t, db, owner, RoleKeyAdmin)["pos.cost_price"] {
		t.Error("a role with cost prices lost them in the POS")
	}
}

func TestSeedPermissionsMyWork(t *testing.T) {
	db := openRBACTestDB(t)
	SeedPermissions(db)
	owner := uuid.New()
	EnsureDefaultRoles(db, owner)
	db.Exec("DELETE FROM role_permissions WHERE permission_id IN (SELECT id FROM permissions WHERE resource = 'my_work')")
	db.Exec("DELETE FROM permissions WHERE resource = 'my_work'")
	count := map[string]int64{"HR": 6, "Driver": 0}
	for name, keys := range map[string][]string{"HR": {"users.create", "users.update"}, "Driver": {"parties.read"}} {
		role := models.Role{ID: uuid.New(), UserID: owner, Name: name, IsActive: true}
		db.Create(&role)
		var perms []models.Permission
		db.Find(&perms, "name IN ?", keys)
		db.Model(&role).Association("Permissions").Append(&perms)
	}

	SeedPermissions(db)

	for name, want := range count {
		var n int64
		db.Table("role_permissions").Joins("JOIN permissions ON permissions.id = role_permissions.permission_id").
			Joins("JOIN roles ON roles.id = role_permissions.role_id").
			Where("roles.name = ? AND permissions.resource = 'my_work'", name).Count(&n)
		if n != want {
			t.Errorf("%s has %d My Work permissions, want %d", name, n, want)
		}
	}
	if !rolePermNames(t, db, owner, RoleKeyStaff)["my_work.mark"] {
		t.Error("staff can't mark their attendance after the upgrade")
	}
}
