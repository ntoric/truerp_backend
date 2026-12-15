package controllers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestAdminRoleManagement(t *testing.T) {
	db := openUserStoresTestDB(t)
	if err := db.AutoMigrate(&models.Role{}, &models.Permission{}, &models.UserRole{}, &models.AuditLog{}, &models.Business{}); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	store := createTestStore(t, db, "a")
	super := createTestUser(t, db, "super_admin", nil)
	admin := createTestUser(t, db, "admin", &store.ID)
	utils.EnsureDefaultRoles(db, store.OwnerUserID)

	call := func(h gin.HandlerFunc, actor models.User, id string, body interface{}, want int) []byte {
		t.Helper()
		raw, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/", bytes.NewReader(raw))
		c.Set("actor_user_id", actor.ID)
		c.Set("user_id", store.OwnerUserID)
		c.Set("store_id", store.ID)
		c.Params = gin.Params{{Key: "id", Value: id}}
		h(c)
		if c.Writer.Status() != want {
			t.Fatalf("status %d, want %d: %s", c.Writer.Status(), want, w.Body.String())
		}
		return w.Body.Bytes()
	}
	perm := func(name string) models.Permission {
		t.Helper()
		var p models.Permission
		if err := db.First(&p, "name = ?", name).Error; err != nil {
			t.Fatalf("permission %s: %v", name, err)
		}
		return p
	}
	ids := func(names ...string) []uuid.UUID {
		out := []uuid.UUID{}
		for _, n := range names {
			out = append(out, perm(n).ID)
		}
		return out
	}
	builtin := func(key string) models.Role {
		var r models.Role
		db.Preload("Permissions").First(&r, "user_id = ? AND system_key = ?", store.OwnerUserID, key)
		return r
	}
	roleHas := func(roleID uuid.UUID, name string) bool {
		var r models.Role
		db.Preload("Permissions").First(&r, "id = ?", roleID)
		for _, p := range r.Permissions {
			if p.Name == name {
				return true
			}
		}
		return false
	}

	// Defaults: what no built-in role gets is super admin only.
	for name, want := range map[string]bool{"roles.manage": true, "users.delete": true, "invoices.read": false, "users.create": false} {
		if got := utils.IsSuperAdminOnly(perm(name)); got != want {
			t.Errorf("%s super admin only = %v, want %v", name, got, want)
		}
	}

	// Admins manage roles only in stores where a super admin switched it on.
	call(GetRoles, admin, "", nil, 403)
	setStore := func(st models.Store, on bool) {
		t.Helper()
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		raw, _ := json.Marshal(gin.H{"enabled": on})
		c.Request = httptest.NewRequest(http.MethodPut, "/", bytes.NewReader(raw))
		c.Params = gin.Params{{Key: "id", Value: st.ID.String()}}
		SetAdminRoleManagement(c)
		if w.Code != 200 {
			t.Fatalf("switch: %d %s", w.Code, w.Body.String())
		}
	}
	other := createTestStore(t, db, "b")
	utils.EnsureDefaultRoles(db, other.OwnerUserID)
	setStore(other, true)
	call(GetRoles, admin, "", nil, 403) // switched on elsewhere only
	setStore(store, true)
	if a, _ := utils.LoadAccess(db, admin.ID, store.OwnerUserID); !a.CanAny("roles.manage") {
		t.Fatal("switch on: admin lacks roles.manage")
	}
	staff := createTestUser(t, db, "staff", &store.ID)
	if a, _ := utils.LoadAccess(db, staff.ID, store.OwnerUserID); a.CanAny("roles.manage") {
		t.Fatal("switch on: staff got roles.manage")
	}

	// Admins don't have invoices.delete here, and invoices.cancel is locked.
	adminRole := builtin(utils.RoleKeyAdmin)
	keep := []uuid.UUID{}
	for _, p := range adminRole.Permissions {
		if p.Name != "invoices.delete" {
			keep = append(keep, p.ID)
		}
	}
	call(UpdateRole, super, adminRole.ID.String(), gin.H{"permissions": keep}, 200)
	call(UpdateSuperAdminOnlyPermissions, super, "", gin.H{"super_admin_only": []string{"users.delete", "invoices.cancel"}}, 200)
	call(UpdateSuperAdminOnlyPermissions, super, "", gin.H{"super_admin_only": []string{"nope"}}, 400)

	type permResp struct {
		Name           string `json:"name"`
		SuperAdminOnly bool   `json:"super_admin_only"`
		Grantable      bool   `json:"grantable"`
	}
	permsFor := func(actor models.User) map[string]permResp {
		var list []permResp
		json.Unmarshal(call(GetPermissions, actor, "", nil, 200), &list)
		out := map[string]permResp{}
		for _, p := range list {
			out[p.Name] = p
		}
		return out
	}
	got := permsFor(admin)
	for _, name := range []string{"stores.manage", "roles.manage", "invoices.delete", "users.delete"} {
		if _, ok := got[name]; ok {
			t.Errorf("admin is shown %s", name)
		}
	}
	for name, want := range map[string]bool{"invoices.read": true, "invoices.cancel": false} {
		if p, ok := got[name]; !ok || p.Grantable != want {
			t.Errorf("admin may grant %s = %v (listed %v), want %v", name, p.Grantable, ok, want)
		}
	}
	if _, ok := permsFor(super)["roles.manage"]; ok {
		t.Error("roles.manage offered for roles")
	}

	// Admins don't see Super Admin's role and can't change it.
	var listed []roleView
	json.Unmarshal(call(GetRoles, admin, "", nil, 200), &listed)
	for _, r := range listed {
		if r.SystemKey == utils.RoleKeySuperAdmin {
			t.Error("admin sees the Super Admin role")
		}
	}
	call(UpdateRole, admin, builtin(utils.RoleKeySuperAdmin).ID.String(), gin.H{"description": "x"}, 403)

	// Creating: only permissions the admin may grant; never roles.manage.
	var clerk models.Role
	json.Unmarshal(call(CreateRole, admin, "", gin.H{"name": "Clerk", "permissions": ids("invoices.read")}, 201), &clerk)
	call(CreateRole, admin, "", gin.H{"name": "Boss", "permissions": ids("invoices.cancel")}, 403)
	call(CreateRole, admin, "", gin.H{"name": "Boss", "permissions": ids("invoices.delete")}, 403)
	call(CreateRole, super, "", gin.H{"name": "Boss", "permissions": ids("roles.manage")}, 403)
	call(CreateRole, super, "", gin.H{"name": "Boss", "permissions": ids("stores.manage")}, 403)

	// Editing keeps what the admin may not change.
	var lead models.Role
	json.Unmarshal(call(CreateRole, super, "", gin.H{"name": "Lead", "permissions": ids("invoices.cancel", "invoices.read")}, 201), &lead)
	call(UpdateRole, admin, lead.ID.String(), gin.H{"name": "Lead", "permissions": ids("products.read")}, 200)
	if !roleHas(lead.ID, "invoices.cancel") || roleHas(lead.ID, "invoices.read") || !roleHas(lead.ID, "products.read") {
		t.Error("admin edit didn't keep invoices.cancel or apply the rest")
	}

	// Roles with access the admin lacks can't be changed or deleted by them.
	var deleter models.Role
	json.Unmarshal(call(CreateRole, super, "", gin.H{"name": "Deleter", "permissions": ids("invoices.delete")}, 201), &deleter)
	call(UpdateRole, admin, deleter.ID.String(), gin.H{"is_active": false}, 403)
	call(DeleteRole, admin, deleter.ID.String(), nil, 403)
	json.Unmarshal(call(GetRoles, admin, "", nil, 200), &listed)
	for _, r := range listed {
		if r.ID == deleter.ID && r.Editable || r.ID == clerk.ID && !r.Editable {
			t.Errorf("%s editable = %v", r.Name, r.Editable)
		}
	}

	// Those who manage roles can also give people custom roles.
	call(CreateBusinessUser, admin, "", gin.H{"name": "Ravi Kumar", "email": "ravi@example.com", "password": "Secret123!",
		"phone": "9876543210", "custom_role_ids": []uuid.UUID{clerk.ID}, "store_id": store.ID}, 201)

	// Switching it off takes it away at once.
	setStore(store, false)
	call(GetRoles, admin, "", nil, 403)
	call(CreateBusinessUser, admin, "", gin.H{"name": "Asha Rao", "email": "asha@example.com", "password": "Secret123!",
		"phone": "9876543211", "custom_role_ids": []uuid.UUID{clerk.ID}, "store_id": store.ID}, 403)
}
