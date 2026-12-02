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

func TestCustomRoles(t *testing.T) {
	db := openUserStoresTestDB(t)
	if err := db.AutoMigrate(&models.Role{}, &models.Permission{}, &models.UserRole{}, &models.AuditLog{}, &models.Business{}); err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	storeA := createTestStore(t, db, "a")
	storeB := createTestStore(t, db, "b")
	super := createTestUser(t, db, "super_admin", nil)
	admin := createTestUser(t, db, "admin", &storeA.ID)
	utils.EnsureDefaultRoles(db, storeA.OwnerUserID)
	var perms []models.Permission
	db.Limit(2).Find(&perms)

	call := func(h gin.HandlerFunc, actor models.User, store models.Store, id string, body interface{}, want int) []byte {
		t.Helper()
		raw, _ := json.Marshal(body)
		w := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(w)
		c.Request = httptest.NewRequest(http.MethodPost, "/?all=true", bytes.NewReader(raw))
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

	// Create: super admin only, unique and unreserved names, valid permissions.
	body := gin.H{"name": " Store  Keeper ", "permissions": []uuid.UUID{perms[0].ID, perms[1].ID}}
	call(CreateRole, admin, storeA, "", body, 403)
	var role models.Role
	json.Unmarshal(call(CreateRole, super, storeA, "", body, 201), &role)
	if role.Name != "Store Keeper" || role.SystemKey != "" || len(role.Permissions) != 2 {
		t.Fatalf("role = %+v", role)
	}
	call(CreateRole, super, storeB, "", gin.H{"name": "store keeper"}, 409)
	call(CreateRole, super, storeA, "", gin.H{"name": "super admin"}, 409)
	call(CreateRole, super, storeA, "", gin.H{"name": "Bad", "permissions": []uuid.UUID{uuid.New()}}, 400)

	// Visible and editable from another store; that store's built-ins stay separate.
	var listed []models.Role
	json.Unmarshal(call(GetRoles, super, storeB, "", nil, 200), &listed)
	if len(listed) != 6 {
		t.Fatalf("listed %d roles, want 5 built-in + 1 custom", len(listed))
	}
	call(UpdateRole, super, storeB, role.ID.String(), gin.H{"name": "Keeper", "permissions": []uuid.UUID{}}, 200)
	if n := db.Model(&role).Association("Permissions").Count(); n != 0 {
		t.Fatalf("permissions after clearing = %d", n)
	}

	// Assign on create; a store admin can't, and built-ins aren't assignable this way.
	newUser := gin.H{"name": "Ravi Kumar", "email": "ravi@example.com", "password": "Secret123!", "phone": "9876543210",
		"custom_role_ids": []uuid.UUID{role.ID}, "store_id": storeA.ID}
	call(CreateBusinessUser, admin, storeA, "", newUser, 403)
	type userResp struct {
		ID          string          `json:"id"`
		Role        string          `json:"role"`
		Roles       []string        `json:"roles"`
		CustomRoles []customRoleRef `json:"custom_roles"`
	}
	var u userResp
	json.Unmarshal(call(CreateBusinessUser, super, storeA, "", newUser, 201), &u)
	if u.Role != "staff" || len(u.Roles) != 0 || len(u.CustomRoles) != 1 || u.CustomRoles[0].Name != "Keeper" {
		t.Fatalf("created user = %+v", u)
	}
	var builtIn models.Role
	db.First(&builtIn, "user_id = ? AND system_key = 'super_admin'", storeA.OwnerUserID)

	// Several roles at once: the most privileged built-in becomes users.role.
	var second models.Role
	json.Unmarshal(call(CreateRole, super, storeA, "", gin.H{"name": "Auditor"}, 201), &second)
	update := func(actor models.User, body gin.H, want int) userResp {
		t.Helper()
		var r userResp
		json.Unmarshal(call(UpdateBusinessUser, actor, storeA, u.ID, body, want), &r)
		return r
	}
	check := func(r userResp, role string, builtin, custom int) {
		t.Helper()
		if r.Role != role || len(r.Roles) != builtin || len(r.CustomRoles) != custom {
			t.Fatalf("user = %+v, want %s with %d built-in and %d custom", r, role, builtin, custom)
		}
	}
	both := []uuid.UUID{role.ID, second.ID, role.ID}
	check(update(super, gin.H{"roles": []string{"staff", "manager", "accountant"}, "custom_role_ids": both}, 200), "manager", 3, 2)
	// Sending one list leaves the other alone.
	check(update(super, gin.H{"roles": []string{"staff", "accountant"}}, 200), "accountant", 2, 2)
	check(update(super, gin.H{"custom_role_ids": []uuid.UUID{role.ID}}, 200), "accountant", 2, 1)
	// "Staff plus custom" is distinct from "custom only".
	check(update(super, gin.H{"roles": []string{"staff"}}, 200), "staff", 1, 1)
	check(update(super, gin.H{"roles": []string{}}, 200), "staff", 0, 1)

	// Store admins keep roles they can't assign, but can't add them.
	update(super, gin.H{"roles": []string{"accountant"}}, 200)
	check(update(admin, gin.H{"roles": []string{"accountant", "staff"}, "custom_role_ids": []uuid.UUID{role.ID}}, 200), "accountant", 2, 1)
	update(admin, gin.H{"roles": []string{"manager"}}, 403)
	update(admin, gin.H{"custom_role_ids": []uuid.UUID{second.ID}}, 403)

	// Invalid sets and protected accounts.
	update(super, gin.H{"roles": []string{}, "custom_role_ids": []string{}}, 400)
	update(super, gin.H{"roles": []string{"super_admin"}}, 400)
	update(super, gin.H{"custom_role_ids": []uuid.UUID{builtIn.ID}}, 400)
	call(UpdateBusinessUser, super, storeA, super.ID.String(), gin.H{"roles": []string{"staff"}}, 403)

	// Profile exposes every role.
	var target models.User
	db.First(&target, "id = ?", u.ID)
	var profile userResp
	json.Unmarshal(call(GetProfile, target, storeA, "", nil, 200), &profile)
	check(profile, "accountant", 2, 1)

	// Unrelated edits keep the role, and it can't be deleted while in use.
	call(UpdateBusinessUser, super, storeA, u.ID, gin.H{"name": "Ravi K"}, 200)
	call(DeleteRole, super, storeA, role.ID.String(), nil, 409)

	// Switching to a built-in role releases it.
	check(update(super, gin.H{"role": "manager"}, 200), "manager", 1, 0)
	call(DeleteRole, super, storeA, role.ID.String(), nil, 200)
	call(DeleteRole, super, storeA, builtIn.ID.String(), nil, 400)
}
