package controllers

import (
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
	"truerp/models"
	"truerp/pii"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

type storeInput struct {
	Name          string     `json:"name"`
	Code          string     `json:"code"`
	Description   string     `json:"description"`
	Address       string     `json:"address"`
	City          string     `json:"city"`
	State         string     `json:"state"`
	Pincode       string     `json:"pincode"`
	Phone         string     `json:"phone"`
	Email         string     `json:"email"`
	GSTIN         string     `json:"gstin"`
	PAN           pii.String `json:"pan"`
	StateCode     string     `json:"state_code"`
	BankName      pii.String `json:"bank_name"`
	AccountNumber pii.String `json:"account_number"`
	IFSCCode      pii.String `json:"ifsc_code"`
	UPIID         pii.String `json:"upi_id"`
	IsActive      *bool      `json:"is_active"`
	ForceUpdate   *bool      `json:"force_update"`
}

type storeUserInput struct {
	Name     string `json:"name"`
	Email    string `json:"email"`
	Password string `json:"password"`
	Phone    string `json:"phone"`
	Role     string `json:"role"`
}

func storeValidationError(c *gin.Context, fields map[string]string) {
	c.JSON(http.StatusBadRequest, gin.H{
		"error":  utils.FirstFieldMessage(fields),
		"fields": fields,
	})
}

func storeUserResponse(u models.User) gin.H {
	resp := userPublicResponse(u)
	if u.StoreID != nil {
		resp["store_id"] = u.StoreID
	}
	resp["store_ids"] = utils.AssignedStoreIDs(utils.DB, u.ID, u.StoreID)
	return resp
}

func createStoreOwnerUser(tx *gorm.DB, storeName string) (models.User, error) {
	ownerID := uuid.New()
	email := fmt.Sprintf("store-owner-%s@internal.local", ownerID.String())
	hashed, err := bcrypt.GenerateFromPassword([]byte(uuid.New().String()), bcrypt.DefaultCost)
	if err != nil {
		return models.User{}, err
	}
	owner := models.User{
		ID:           ownerID,
		Name:         storeName + " Owner",
		Email:        email,
		Password:     string(hashed),
		Role:         "owner",
		IsStoreOwner: true,
		IsActive:     true,
	}
	if err := tx.Create(&owner).Error; err != nil {
		return models.User{}, err
	}
	if err := EnsureDefaultChartOfAccounts(tx, owner.ID); err != nil {
		return models.User{}, err
	}
	business := models.Business{
		ID:     uuid.New(),
		UserID: owner.ID,
		Name:   storeName,
	}
	if err := tx.Create(&business).Error; err != nil {
		return models.User{}, err
	}
	utils.EnsureDefaultRoles(tx, owner.ID)
	if err := utils.EnsureDefaultCategories(tx, owner.ID); err != nil {
		return models.User{}, err
	}
	if err := utils.EnsureDefaultVendor(tx, owner.ID); err != nil {
		return models.User{}, err
	}
	return owner, nil
}

func createStoreRecord(tx *gorm.DB, form utils.NormalizedStoreForm, ownerID uuid.UUID, isActive, forceUpdate *bool) (models.Store, error) {
	baseCode := form.Code
	if baseCode == "" {
		baseCode = utils.NormalizeStoreCode("", form.Name)
	}
	code := utils.UniqueStoreCode(tx, baseCode)
	store := models.Store{
		ID:          uuid.New(),
		Name:        form.Name,
		Code:        code,
		Description: form.Description,
		Address:     form.Address,
		City:        form.City,
		State:       form.State,
		Pincode:     form.Pincode,
		Phone:       form.Phone,
		Email:       form.Email,
		OwnerUserID: ownerID,
		IsActive:    true,
	}
	if isActive != nil {
		store.IsActive = *isActive
	}
	if forceUpdate != nil {
		store.ForceUpdate = *forceUpdate
	}
	if err := tx.Create(&store).Error; err != nil {
		return models.Store{}, err
	}
	if err := tx.Model(&models.User{}).Where("id = ?", ownerID).Updates(map[string]interface{}{
		"store_id":       store.ID,
		"is_store_owner": true,
	}).Error; err != nil {
		return models.Store{}, err
	}
	return store, nil
}

// EnsureStoresMigrated creates Store rows for existing owner/super_admin businesses.
func EnsureStoresMigrated() {
	var owners []models.User
	if err := utils.DB.Where("role IN ? AND is_store_owner = ?", []string{"owner", "super_admin"}, false).Find(&owners).Error; err != nil {
		return
	}
	for _, owner := range owners {
		var existing models.Store
		if err := utils.DB.Where("owner_user_id = ?", owner.ID).First(&existing).Error; err == nil {
			if owner.StoreID == nil {
				utils.DB.Model(&owner).Update("store_id", existing.ID)
			}
			continue
		}

		var business models.Business
		name := owner.Name + "'s Store"
		if err := utils.DB.Where("user_id = ?", owner.ID).First(&business).Error; err == nil && strings.TrimSpace(business.Name) != "" {
			name = business.Name
		}
		code := utils.UniqueStoreCode(utils.DB, utils.NormalizeStoreCode("", name))
		store := models.Store{
			ID:          uuid.New(),
			Name:        name,
			Code:        code,
			Address:     business.Address,
			City:        business.City,
			State:       business.State,
			Pincode:     business.Pincode,
			Phone:       business.Phone,
			Email:       business.Email,
			OwnerUserID: owner.ID,
			IsActive:    true,
		}
		if err := utils.DB.Create(&store).Error; err != nil {
			continue
		}
		utils.DB.Model(&owner).Updates(map[string]interface{}{
			"store_id": store.ID,
		})

		// Assign orphan non-super-admin users without a store to the first migrated store.
		if utils.IsSuperAdminRole(owner.Role) {
			utils.DB.Model(&models.User{}).
				Where("store_id IS NULL AND role NOT IN ? AND is_store_owner = ?", []string{"owner", "super_admin"}, false).
				Update("store_id", store.ID)
		}
	}
}

func ListStores(c *gin.Context) {
	actor, err := loadActor(c)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if !utils.IsSuperAdminRole(actor.Role) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Super admin access required"})
		return
	}

	var stores []models.Store
	if err := utils.DB.Order("name ASC").Find(&stores).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to list stores"})
		return
	}
	out := make([]gin.H, 0, len(stores))
	for _, s := range stores {
		item := gin.H(utils.StorePublicJSON(s))
		var userCount int64
		usersAssignedToStoreQuery(s.ID).Count(&userCount)
		item["user_count"] = userCount
		out = append(out, item)
	}
	c.JSON(http.StatusOK, out)
}

type appVersionReport struct {
	Version string `json:"version"`
}

// ReportAppVersion records the Tauri desktop app version for the caller's
// resolved store (set by AuthRequired from X-Store-ID / the user's store).
// Older servers return 404, which newer clients ignore — and older clients
// simply never call it, so the feature is backward compatible both ways.
func ReportAppVersion(c *gin.Context) {
	var req appVersionReport
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data"})
		return
	}
	version := strings.TrimSpace(req.Version)
	if version == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "version is required"})
		return
	}
	if len(version) > 64 {
		version = version[:64]
	}

	raw, ok := c.Get("store_id")
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No active store"})
		return
	}
	storeID, ok := raw.(uuid.UUID)
	if !ok || storeID == uuid.Nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No active store"})
		return
	}

	if err := utils.DB.Model(&models.Store{}).Where("id = ?", storeID).Updates(map[string]interface{}{
		"app_version":         version,
		"app_version_seen_at": time.Now(),
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to record app version"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "ok"})
}

func GetStore(c *gin.Context) {
	actor, err := loadActor(c)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if !utils.IsSuperAdminRole(actor.Role) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Super admin access required"})
		return
	}

	storeID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid store id"})
		return
	}
	store, err := utils.FindStoreByID(utils.DB, storeID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Store not found"})
		return
	}
	c.JSON(http.StatusOK, utils.StorePublicJSON(store))
}

func CreateStore(c *gin.Context) {
	actor, err := loadActor(c)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if !utils.IsSuperAdminRole(actor.Role) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Super admin access required"})
		return
	}

	var input storeInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data", "fields": gin.H{"_form": "Invalid request data"}})
		return
	}
	form, fieldErrs := utils.ValidateStoreForm(utils.StoreFormInput{
		Name: input.Name, Code: input.Code, Description: input.Description,
		Address: input.Address, City: input.City, State: input.State,
		Pincode: input.Pincode, Phone: input.Phone, Email: input.Email,
	}, true)
	if len(fieldErrs) > 0 {
		storeValidationError(c, fieldErrs)
		return
	}
	if form.Code != "" {
		var clash models.Store
		if err := utils.DB.Where("code = ?", form.Code).First(&clash).Error; err == nil {
			storeValidationError(c, map[string]string{"code": "Store code already in use"})
			return
		}
	}

	var store models.Store
	err = utils.DB.Transaction(func(tx *gorm.DB) error {
		owner, ownerErr := createStoreOwnerUser(tx, form.Name)
		if ownerErr != nil {
			return ownerErr
		}
		created, createErr := createStoreRecord(tx, form, owner.ID, input.IsActive, input.ForceUpdate)
		if createErr != nil {
			return createErr
		}
		store = created
		return nil
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create store"})
		return
	}

	CreateAuditLog(
		actor.ID,
		actor.Name,
		"create",
		"store",
		&store.ID,
		store.Name,
		"Created store",
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		utils.StorePublicJSON(store),
		"success",
		"",
	)

	c.JSON(http.StatusCreated, utils.StorePublicJSON(store))
}

func UpdateStore(c *gin.Context) {
	actor, err := loadActor(c)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if !utils.IsSuperAdminRole(actor.Role) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Super admin access required"})
		return
	}

	storeID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid store id"})
		return
	}
	var store models.Store
	if err := utils.DB.First(&store, "id = ?", storeID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Store not found"})
		return
	}

	var input storeInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data", "fields": gin.H{"_form": "Invalid request data"}})
		return
	}
	form, fieldErrs := utils.ValidateStoreForm(utils.StoreFormInput{
		Name: input.Name, Code: input.Code, Description: input.Description,
		Address: input.Address, City: input.City, State: input.State,
		Pincode: input.Pincode, Phone: input.Phone, Email: input.Email,
	}, true)
	if len(fieldErrs) > 0 {
		storeValidationError(c, fieldErrs)
		return
	}
	if form.Code != "" {
		var clash models.Store
		if err := utils.DB.Where("code = ? AND id <> ?", form.Code, store.ID).First(&clash).Error; err == nil {
			storeValidationError(c, map[string]string{"code": "Store code already in use"})
			return
		}
	}

	updates := map[string]interface{}{
		"name":           form.Name,
		"description":    form.Description,
		"address":        form.Address,
		"city":           form.City,
		"state":          form.State,
		"pincode":        form.Pincode,
		"phone":          form.Phone,
		"email":          form.Email,
		"gstin":          input.GSTIN,
		"pan":            input.PAN,
		"state_code":     input.StateCode,
		"bank_name":      input.BankName,
		"account_number": input.AccountNumber,
		"ifsc_code":      input.IFSCCode,
		"upi_id":         input.UPIID,
	}
	if form.Code != "" {
		updates["code"] = form.Code
	}
	if input.IsActive != nil {
		updates["is_active"] = *input.IsActive
	}
	if input.ForceUpdate != nil {
		updates["force_update"] = *input.ForceUpdate
	}

	if err := utils.DB.Model(&store).Updates(updates).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update store"})
		return
	}
	utils.DB.First(&store, "id = ?", storeID)

	// Keep business name in sync for store-scoped settings.
	utils.DB.Model(&models.Business{}).Where("user_id = ?", store.OwnerUserID).Update("name", store.Name)

	c.JSON(http.StatusOK, utils.StorePublicJSON(store))
}

func DeleteStore(c *gin.Context) {
	actor, err := loadActor(c)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if !utils.IsSuperAdminRole(actor.Role) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Super admin access required"})
		return
	}

	storeID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid store id"})
		return
	}
	var store models.Store
	if err := utils.DB.First(&store, "id = ?", storeID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Store not found"})
		return
	}

	var userCount int64
	usersAssignedToStoreQuery(store.ID).Count(&userCount)
	if userCount > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Remove or reassign store users before deleting the store"})
		return
	}

	if err := utils.DB.Delete(&store).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete store"})
		return
	}
	// Drop any extra assignments pointing at the removed store.
	utils.DB.Where("store_id = ?", store.ID).Delete(&models.UserStore{})

	CreateAuditLog(
		actor.ID,
		actor.Name,
		"delete",
		"store",
		&store.ID,
		store.Name,
		"Deleted store",
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		nil,
		"success",
		"",
	)

	c.JSON(http.StatusOK, gin.H{"message": "Store deleted successfully"})
}

var validStoreResetScopes = []string{
	"sales",
	"purchases",
	"products",
	"parties",
	"expenses",
	"accounting",
	"pos",
	"staff",
	"settings",
	"audit",
}

// retiredStoreResetScopes are scopes whose data no longer exists ("gst":
// the legacy tax periods, ITC and filing registers, replaced by the tax
// module). They are ignored rather than refused.
var retiredStoreResetScopes = map[string]bool{"gst": true}

type storeResetRequest struct {
	Scopes []string `json:"scopes"`
}

type storeResetScopes map[string]bool

func (s storeResetScopes) has(scope string) bool {
	return s[scope]
}

func parseStoreResetScopes(c *gin.Context) (storeResetScopes, error) {
	var req storeResetRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		return nil, fmt.Errorf("invalid request body")
	}
	if len(req.Scopes) == 0 {
		return nil, fmt.Errorf("select at least one data category to reset")
	}

	scopes := make(storeResetScopes)
	valid := make(map[string]bool, len(validStoreResetScopes))
	for _, scope := range validStoreResetScopes {
		valid[scope] = true
	}
	for _, scope := range req.Scopes {
		scope = strings.TrimSpace(strings.ToLower(scope))
		if scope == "" {
			continue
		}
		if retiredStoreResetScopes[scope] {
			continue // accepted from older clients; nothing left to reset
		}
		if !valid[scope] {
			return nil, fmt.Errorf("unknown reset scope: %s", scope)
		}
		scopes[scope] = true
	}
	if len(scopes) == 0 {
		return nil, fmt.Errorf("select at least one data category to reset")
	}
	return scopes, nil
}

// ResetStore wipes selected operational data for a store (scoped to OwnerUserID) while
// preserving the store record, users, roles, and business profile. Defaults
// (chart of accounts, categories, default vendor) are re-seeded when those scopes are reset.
func ResetStore(c *gin.Context) {
	actor, err := loadActor(c)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if !utils.IsSuperAdminRole(actor.Role) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Super admin access required"})
		return
	}

	scopes, err := parseStoreResetScopes(c)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	storeID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid store id"})
		return
	}
	var store models.Store
	if err := utils.DB.First(&store, "id = ?", storeID).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Store not found"})
		return
	}

	ownerID := store.OwnerUserID
	resetScopeList := make([]string, 0, len(scopes))
	for _, scope := range validStoreResetScopes {
		if scopes.has(scope) {
			resetScopeList = append(resetScopeList, scope)
		}
	}

	err = utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := wipeStoreOperationalData(tx, ownerID, scopes); err != nil {
			return err
		}
		if scopes.has("accounting") {
			if err := EnsureDefaultChartOfAccounts(tx, ownerID); err != nil {
				return err
			}
		}
		if scopes.has("products") {
			if err := utils.EnsureDefaultCategories(tx, ownerID); err != nil {
				return err
			}
		}
		if scopes.has("parties") {
			if err := utils.EnsureDefaultVendor(tx, ownerID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		var depErr *resetDependencyError
		if errors.As(err, &depErr) {
			c.JSON(http.StatusBadRequest, gin.H{"error": depErr.Error()})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to reset store data", "details": err.Error()})
		return
	}

	CreateAuditLog(
		actor.ID,
		actor.Name,
		"reset",
		"store",
		&store.ID,
		store.Name,
		fmt.Sprintf("Reset store data: %s", strings.Join(resetScopeList, ", ")),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		nil,
		"success",
		"",
	)

	c.JSON(http.StatusOK, gin.H{
		"message":  "Store data reset successfully",
		"store_id": store.ID,
		"scopes":   resetScopeList,
	})
}

func hardDeleteByUser(tx *gorm.DB, model interface{}, userID uuid.UUID) error {
	return tx.Unscoped().Where("user_id = ?", userID).Delete(model).Error
}

func pluckIDsByUser(tx *gorm.DB, model interface{}, userID uuid.UUID) ([]uuid.UUID, error) {
	var ids []uuid.UUID
	if err := tx.Unscoped().Model(model).Where("user_id = ?", userID).Pluck("id", &ids).Error; err != nil {
		return nil, err
	}
	return ids, nil
}

func hardDeleteByFK(tx *gorm.DB, model interface{}, fkColumn string, parentIDs []uuid.UUID) error {
	if len(parentIDs) == 0 {
		return nil
	}
	return tx.Unscoped().Where(fkColumn+" IN ?", parentIDs).Delete(model).Error
}

func wipeStoreScopeChildRows(tx *gorm.DB, ownerID uuid.UUID, parentModel interface{}, childModel interface{}, fkColumn string) error {
	parentIDs, err := pluckIDsByUser(tx, parentModel, ownerID)
	if err != nil {
		return err
	}
	return hardDeleteByFK(tx, childModel, fkColumn, parentIDs)
}

func wipeStoreScopeModels(tx *gorm.DB, ownerID uuid.UUID, models ...interface{}) error {
	for _, model := range models {
		if err := hardDeleteByUser(tx, model, ownerID); err != nil {
			return err
		}
	}
	return nil
}

// resetDependencyError marks a reset that cannot proceed because rows outside the
// selected scopes still reference the data being wiped. It maps to a 400 response.
type resetDependencyError struct{ msg string }

func (e *resetDependencyError) Error() string { return e.msg }

// tableRef describes rows that hold a NO ACTION foreign key to a parent being wiped.
type tableRef struct {
	model interface{}
	fk    string
	label string // human-readable name of the referencing records
	scope string // reset scope that removes them, "" if none
}

// ensureNoReferences returns a resetDependencyError listing every record that still
// references the parents about to be deleted, plus the scopes that would clear them.
func ensureNoReferences(tx *gorm.DB, parentIDs []uuid.UUID, refs []tableRef) error {
	if len(parentIDs) == 0 {
		return nil
	}
	var blockers []string
	needed := map[string]bool{}
	for _, ref := range refs {
		var n int64
		if err := tx.Unscoped().Model(ref.model).Where(ref.fk+" IN ?", parentIDs).Count(&n).Error; err != nil {
			return err
		}
		if n > 0 {
			blockers = append(blockers, fmt.Sprintf("%s (%d)", ref.label, n))
			if ref.scope != "" {
				needed[ref.scope] = true
			}
		}
	}
	if len(blockers) == 0 {
		return nil
	}
	msg := "Cannot reset the selected categories — data is still referenced by: " + strings.Join(blockers, ", ")
	if len(needed) > 0 {
		scopes := make([]string, 0, len(needed))
		for scope := range needed {
			scopes = append(scopes, scope)
		}
		sort.Strings(scopes)
		msg += ". Also select: " + strings.Join(scopes, ", ")
	}
	return &resetDependencyError{msg: msg}
}

// wipeStoreScopePartyRefs deletes rows that only exist as attachments to a party
// (statements, marketing recipients, portal access, loyalty history, tickets).
// Keyed by party_id so it also catches rows whose user_id does not match.
func wipeStoreScopePartyRefs(tx *gorm.DB, ownerID uuid.UUID) error {
	partyIDs, err := pluckIDsByUser(tx, &models.Party{}, ownerID)
	if err != nil {
		return err
	}
	if len(partyIDs) == 0 {
		return nil
	}

	var statementIDs []uuid.UUID
	if err := tx.Unscoped().Model(&models.CustomerStatement{}).
		Where("party_id IN ?", partyIDs).Pluck("id", &statementIDs).Error; err != nil {
		return err
	}
	if err := hardDeleteByFK(tx, &models.StatementTransaction{}, "statement_id", statementIDs); err != nil {
		return err
	}
	if err := tx.Unscoped().Where("party_id IN ?", partyIDs).Delete(&models.CustomerStatement{}).Error; err != nil {
		return err
	}

	for _, model := range []interface{}{
		&models.LoyaltyTransaction{},
		&models.CustomerPortalAccess{},
		&models.SupportTicket{},
		&models.EmailRecipient{},
		&models.SMSRecipient{},
		&models.WhatsAppRecipient{},
	} {
		if err := hardDeleteByFK(tx, model, "party_id", partyIDs); err != nil {
			return err
		}
	}
	if tx.Migrator().HasTable("telegram_recipients") {
		if err := tx.Exec(`DELETE FROM telegram_recipients WHERE party_id IN ?`, partyIDs).Error; err != nil {
			return err
		}
	}
	return nil
}

// wipeLegacyTables removes per-user rows from tables that exist only in databases
// migrated from older versions (no current GORM model).
func wipeLegacyTables(tx *gorm.DB, ownerID uuid.UUID) error {
	if tx.Migrator().HasTable("telegram_recipients") && tx.Migrator().HasTable("telegram_marketings") {
		if err := tx.Exec(
			`DELETE FROM telegram_recipients WHERE campaign_id IN (SELECT id FROM telegram_marketings WHERE user_id = ?)`,
			ownerID,
		).Error; err != nil {
			return err
		}
	}
	for _, table := range []string{"telegram_marketings", "daily_report_telegram_settings"} {
		if tx.Migrator().HasTable(table) {
			if err := tx.Exec(fmt.Sprintf(`DELETE FROM %s WHERE user_id = ?`, table), ownerID).Error; err != nil {
				return err
			}
		}
	}
	return nil
}

// wipeStoreOperationalData permanently deletes selected tenant operational rows for ownerID.
// Preserves: Store, Users, Business, Roles, UserRoles, DeveloperSettings.
// Scope blocks run in dependency order so children are removed before the rows they reference.
func wipeStoreOperationalData(tx *gorm.DB, ownerID uuid.UUID, scopes storeResetScopes) error {
	if scopes.has("sales") {
		invoiceIDs, err := pluckIDsByUser(tx, &models.Invoice{}, ownerID)
		if err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.Invoice{}, &models.InvoiceItem{}, "invoice_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.Invoice{}, &models.InvoiceStatusHistory{}, "invoice_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.SalesReturn{}, &models.SalesReturnItem{}, "return_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.CreditNote{}, &models.CreditNoteItem{}, "credit_note_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.DeliveryChallan{}, &models.DeliveryChallanItem{}, "challan_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.CustomerStatement{}, &models.StatementTransaction{}, "statement_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.Quotation{}, &models.QuotationItem{}, "quotation_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.Quotation{}, &models.QuotationVersion{}, "quotation_id"); err != nil {
			return err
		}
		// Documents referencing invoices/parties must go before invoices.
		if err := wipeStoreScopeModels(tx, ownerID,
			&models.B2BOrderItem{},
			&models.B2BOrder{},
			&models.InvoiceStatusHistory{},
			&models.Payment{},
			&models.CreditNote{},
			&models.SalesReturn{},
			&models.DeliveryChallan{},
			&models.CustomerStatement{},
			&models.Quotation{},
		); err != nil {
			return err
		}
		if err := ensureNoReferences(tx, invoiceIDs, []tableRef{
			{&models.Payment{}, "invoice_id", "payments", "Sales"},
			{&models.CreditNote{}, "invoice_id", "credit notes", "Sales"},
			{&models.SalesReturn{}, "invoice_id", "sales returns", "Sales"},
			{&models.DeliveryChallan{}, "invoice_id", "delivery challans", "Sales"},
		}); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID,
			&models.Invoice{},
			&models.SavedInvoiceTemplate{},
			&models.InvoiceSettings{},
			&models.InvoiceCustomFieldDefinition{},
		); err != nil {
			return err
		}
	}

	if scopes.has("purchases") {
		billIDs, err := pluckIDsByUser(tx, &models.PurchaseBill{}, ownerID)
		if err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.PurchaseOrder{}, &models.PurchaseOrderItem{}, "order_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.PurchaseReceipt{}, &models.PurchaseReceiptItem{}, "receipt_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.PurchaseBill{}, &models.PurchaseBillItem{}, "bill_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.PurchaseReturn{}, &models.PurchaseReturnItem{}, "return_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.DebitNote{}, &models.DebitNoteItem{}, "debit_note_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID,
			&models.PaymentOut{},
			&models.DebitNote{},
			&models.PurchaseReturn{},
		); err != nil {
			return err
		}
		if err := ensureNoReferences(tx, billIDs, []tableRef{
			{&models.PaymentOut{}, "purchase_bill_id", "payment outs", "Purchases"},
			{&models.DebitNote{}, "purchase_bill_id", "debit notes", "Purchases"},
			{&models.PurchaseReturn{}, "purchase_bill_id", "purchase returns", "Purchases"},
		}); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID,
			&models.PurchaseBill{},
			&models.PurchaseReceipt{},
			&models.PurchaseOrder{},
		); err != nil {
			return err
		}
	}

	if scopes.has("expenses") {
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.Expense{}, &models.ExpenseItem{}, "expense_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID, &models.Expense{}, &models.ExpenseCategory{}); err != nil {
			return err
		}
	}

	if scopes.has("pos") {
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.POSSession{}, &models.CashMovement{}, "session_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID, &models.POSSession{}, &models.POSDraft{}); err != nil {
			return err
		}
	}

	if scopes.has("staff") {
		staffIDs, err := pluckIDsByUser(tx, &models.Staff{}, ownerID)
		if err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID,
			&models.StaffAdvanceRequest{}, // before the advances they point to
			&models.StaffAdvancePayment{},
			&models.StaffDeduction{},
			&models.StaffExtraAmount{},
			&models.PayrollPayment{},
			&models.Payroll{},
			&models.Attendance{},
		); err != nil {
			return err
		}
		if err := ensureNoReferences(tx, staffIDs, []tableRef{
			{&models.Attendance{}, "staff_id", "attendance records", "Staff & payroll"},
			{&models.Payroll{}, "staff_id", "payroll records", "Staff & payroll"},
			{&models.StaffDeduction{}, "staff_id", "staff deductions", "Staff & payroll"},
			{&models.StaffAdvancePayment{}, "staff_id", "staff advance payments", "Staff & payroll"},
			{&models.StaffAdvanceRequest{}, "staff_id", "staff advance requests", "Staff & payroll"},
			{&models.StaffExtraAmount{}, "staff_id", "staff extra amounts", "Staff & payroll"},
		}); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID, &models.Staff{}); err != nil {
			return err
		}
	}

	if scopes.has("products") {
		productIDs, err := pluckIDsByUser(tx, &models.Product{}, ownerID)
		if err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.StockTransfer{}, &models.StockTransferItem{}, "transfer_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID, &models.StockTransfer{}); err != nil {
			return err
		}
		// Product attachments are keyed by product_id so rows whose user_id does not
		// match the owner (cross-store stock records) are still removed.
		for _, model := range []interface{}{
			&models.StockEntry{},
			&models.InventoryStock{},
			&models.StockDailySnapshot{},
			&models.ProductImage{},
			&models.ProductVariant{},
			&models.SerialNumber{},
		} {
			if err := hardDeleteByUser(tx, model, ownerID); err != nil {
				return err
			}
			if err := hardDeleteByFK(tx, model, "product_id", productIDs); err != nil {
				return err
			}
		}
		// Snapshot meta and opening overrides are keyed by user only, so they
		// can't join the product_id loop.
		if err := hardDeleteByUser(tx, &models.StockSnapshotMeta{}, ownerID); err != nil {
			return err
		}
		if err := hardDeleteByUser(tx, &models.StockOpeningOverride{}, ownerID); err != nil {
			return err
		}
		if err := hardDeleteByUser(tx, &models.B2BCatalogItem{}, ownerID); err != nil {
			return err
		}
		// Detach the product link on line items instead of failing — documents keep
		// their description/qty/price even after the catalog entry is gone.
		if len(productIDs) > 0 {
			for _, model := range []interface{}{
				&models.InvoiceItem{},
				&models.SalesReturnItem{},
				&models.QuotationItem{},
				&models.B2BOrderItem{},
			} {
				if err := tx.Unscoped().Model(model).
					Where("product_id IN ?", productIDs).
					Update("product_id", nil).Error; err != nil {
					return err
				}
			}
		}
		if err := ensureNoReferences(tx, productIDs, []tableRef{
			{&models.StockTransferItem{}, "product_id", "stock transfer items", "Products & inventory"},
			{&models.InvoiceItem{}, "product_id", "invoice items", "Sales"},
			{&models.SalesReturnItem{}, "product_id", "sales return items", "Sales"},
			{&models.QuotationItem{}, "product_id", "quotation items", "Sales"},
		}); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID,
			&models.Product{},
			&models.Warehouse{},
			&models.Category{},
		); err != nil {
			return err
		}
	}

	if scopes.has("settings") {
		// Campaign recipients carry a NO ACTION FK to their campaign — delete them first.
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.EmailMarketing{}, &models.EmailRecipient{}, "campaign_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.SMSMarketing{}, &models.SMSRecipient{}, "campaign_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.WhatsAppMarketing{}, &models.WhatsAppRecipient{}, "campaign_id"); err != nil {
			return err
		}
		if err := wipeLegacyTables(tx, ownerID); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID,
			&models.EmailMarketing{},
			&models.SMSMarketing{},
			&models.WhatsAppMarketing{},
			&models.WhatsAppInvoiceSettings{},
			&models.WhatsAppInvoiceLog{},
			&models.TelegramSettings{},
			&models.TelegramMessageLog{},
			&models.WebhookLog{},
			&models.LoyaltyTransaction{},
			&models.LoyaltySettings{},
			&models.LoyaltyCategory{},
			&models.PrintSettings{},
			&models.AppearanceSettings{},
			&models.WeighingScaleSettings{},
			&models.Reminder{},
			&models.AttendanceReminderSettings{},
			&models.Notification{},
			&models.NotificationTemplate{},
			&models.NotificationPreference{},
			&models.CAReportSharing{},
			&models.Draft{},
			&models.OfflineQueue{},
			&models.MediaFile{},
			&models.CustomerPortalAccess{},
			&models.CustomerPortalSettings{},
			&models.B2BShopSettings{},
			&models.SupportTicket{},
			&models.DataBackup{},
			&models.GDPRRequest{},
			&models.DailyReportEmailSettings{},
			&models.PartyBalanceReportEmailSettings{},
			&models.IPRestriction{},
			&models.MigrationJob{},
		); err != nil {
			return err
		}
	}

	if scopes.has("accounting") {
		// Detach bank-account links on records owned by other scopes so the wipe
		// succeeds even when Expenses/Staff are not selected.
		if err := tx.Unscoped().Model(&models.Expense{}).
			Where("user_id = ? AND bank_account_id IS NOT NULL", ownerID).
			Update("bank_account_id", nil).Error; err != nil {
			return err
		}
		if err := tx.Unscoped().Model(&models.Payroll{}).
			Where("user_id = ? AND bank_account_id IS NOT NULL", ownerID).
			Update("bank_account_id", nil).Error; err != nil {
			return err
		}
		if err := tx.Unscoped().Model(&models.PayrollPayment{}).
			Where("user_id = ? AND bank_account_id IS NOT NULL", ownerID).
			Update("bank_account_id", nil).Error; err != nil {
			return err
		}
		if err := tx.Unscoped().Model(&models.ProfitDistribution{}).
			Where("user_id = ? AND account_id IS NOT NULL", ownerID).
			Update("account_id", nil).Error; err != nil {
			return err
		}
		bankAccountIDs, err := pluckIDsByUser(tx, &models.BankAccount{}, ownerID)
		if err != nil {
			return err
		}
		accountIDs, err := pluckIDsByUser(tx, &models.Account{}, ownerID)
		if err != nil {
			return err
		}
		if err := wipeStoreScopeChildRows(tx, ownerID, &models.JournalEntry{}, &models.JournalEntryLine{}, "entry_id"); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID,
			&models.ProfitDistribution{},
			&models.Partner{},
			&models.CashTransaction{},
			&models.PaymentMethodAccountMap{},
			&models.BankReconciliation{},
			&models.Ledger{},
			&models.JournalEntry{},
		); err != nil {
			return err
		}
		if err := ensureNoReferences(tx, bankAccountIDs, []tableRef{
			{&models.CashTransaction{}, "account_id", "cash transactions", "Accounting"},
			{&models.Expense{}, "bank_account_id", "expenses", "Expenses"},
			{&models.Payroll{}, "bank_account_id", "payroll records", "Staff & payroll"},
		}); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID, &models.BankAccount{}); err != nil {
			return err
		}
		if err := ensureNoReferences(tx, accountIDs, []tableRef{
			{&models.JournalEntryLine{}, "account_id", "journal entry lines", "Accounting"},
			{&models.Ledger{}, "account_id", "ledger entries", "Accounting"},
		}); err != nil {
			return err
		}
		if err := wipeStoreScopeModels(tx, ownerID, &models.Account{}); err != nil {
			return err
		}
	}

	if scopes.has("parties") {
		partyIDs, err := pluckIDsByUser(tx, &models.Party{}, ownerID)
		if err != nil {
			return err
		}
		if err := wipeStoreScopePartyRefs(tx, ownerID); err != nil {
			return err
		}
		if err := ensureNoReferences(tx, partyIDs, []tableRef{
			{&models.Invoice{}, "party_id", "invoices", "Sales"},
			{&models.Payment{}, "party_id", "payments", "Sales"},
			{&models.CreditNote{}, "party_id", "credit notes", "Sales"},
			{&models.SalesReturn{}, "party_id", "sales returns", "Sales"},
			{&models.DeliveryChallan{}, "party_id", "delivery challans", "Sales"},
			{&models.Quotation{}, "party_id", "quotations", "Sales"},
			{&models.B2BOrder{}, "party_id", "B2B orders", "Sales"},
			{&models.CustomerStatement{}, "party_id", "customer statements", "Sales"},
			{&models.PurchaseOrder{}, "party_id", "purchase orders", "Purchases"},
			{&models.PurchaseReceipt{}, "party_id", "purchase receipts", "Purchases"},
			{&models.PurchaseBill{}, "party_id", "purchase bills", "Purchases"},
			{&models.PurchaseReturn{}, "party_id", "purchase returns", "Purchases"},
			{&models.DebitNote{}, "party_id", "debit notes", "Purchases"},
			{&models.PaymentOut{}, "party_id", "payment outs", "Purchases"},
			{&models.LoyaltyTransaction{}, "party_id", "loyalty transactions", "Settings & notifications"},
			{&models.CustomerPortalAccess{}, "party_id", "customer portal access", "Settings & notifications"},
			{&models.SupportTicket{}, "party_id", "support tickets", "Settings & notifications"},
			{&models.EmailRecipient{}, "party_id", "email campaign recipients", "Settings & notifications"},
			{&models.SMSRecipient{}, "party_id", "SMS campaign recipients", "Settings & notifications"},
			{&models.WhatsAppRecipient{}, "party_id", "WhatsApp campaign recipients", "Settings & notifications"},
		}); err != nil {
			return err
		}
		if len(partyIDs) > 0 && tx.Migrator().HasTable("telegram_recipients") {
			var n int64
			if err := tx.Table("telegram_recipients").Where("party_id IN ?", partyIDs).Count(&n).Error; err != nil {
				return err
			}
			if n > 0 {
				return &resetDependencyError{msg: fmt.Sprintf(
					"Cannot reset the selected categories — data is still referenced by: telegram campaign recipients (%d)", n)}
			}
		}
		if err := wipeStoreScopeModels(tx, ownerID, &models.Party{}); err != nil {
			return err
		}
	}

	if scopes.has("audit") {
		if err := wipeStoreScopeModels(tx, ownerID, &models.AuditLog{}); err != nil {
			return err
		}
	}

	return nil
}

func ListStoreUsers(c *gin.Context) {
	actor, err := loadActor(c)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if !utils.IsSuperAdminRole(actor.Role) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Super admin access required"})
		return
	}

	storeID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid store id"})
		return
	}
	if _, err := utils.FindStoreByID(utils.DB, storeID); err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Store not found"})
		return
	}

	var users []models.User
	if err := usersAssignedToStoreQuery(storeID).
		Order("created_at ASC").Find(&users).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to list store users"})
		return
	}
	out := make([]gin.H, 0, len(users))
	for _, u := range users {
		out = append(out, storeUserResponse(u))
	}
	c.JSON(http.StatusOK, out)
}

func CreateStoreUser(c *gin.Context) {
	actor, err := loadActor(c)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}
	if !utils.IsSuperAdminRole(actor.Role) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Super admin access required"})
		return
	}

	storeID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid store id"})
		return
	}
	store, err := utils.FindStoreByID(utils.DB, storeID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Store not found"})
		return
	}

	var input storeUserInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request data", "fields": gin.H{"_form": "Invalid request data"}})
		return
	}
	form, fieldErrs := utils.ValidateStoreUserForm(utils.StoreUserFormInput{
		Name: input.Name, Email: input.Email, Password: input.Password, Phone: input.Phone, Role: input.Role,
	})
	if len(fieldErrs) > 0 {
		storeValidationError(c, fieldErrs)
		return
	}

	var existing models.User
	if err := utils.DB.Where("email = ?", form.Email).First(&existing).Error; err == nil {
		c.JSON(http.StatusConflict, gin.H{
			"error":  "Email already registered",
			"fields": gin.H{"email": "Email already registered"},
		})
		return
	}

	hashed, err := bcrypt.GenerateFromPassword([]byte(form.Password), bcrypt.DefaultCost)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to hash password"})
		return
	}

	user := models.User{
		ID:       uuid.New(),
		Name:     form.Name,
		Email:    form.Email,
		Password: string(hashed),
		Phone:    form.Phone,
		Role:     form.Role,
		StoreID:  &store.ID,
		IsActive: true,
	}
	if err := utils.DB.Create(&user).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create store user"})
		return
	}

	CreateAuditLog(
		actor.ID,
		actor.Name,
		"create",
		"user",
		&user.ID,
		user.Email,
		"Created store user for "+store.Name,
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		nil,
		"success",
		"",
	)

	c.JSON(http.StatusCreated, storeUserResponse(user))
}

func MyStores(c *gin.Context) {
	actor, err := loadActor(c)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
		return
	}

	if utils.IsSuperAdminRole(actor.Role) {
		var stores []models.Store
		utils.DB.Where("is_active = ?", true).Order("name ASC").Find(&stores)
		out := make([]gin.H, 0, len(stores))
		for _, s := range stores {
			out = append(out, gin.H(utils.StorePublicJSON(s)))
		}
		c.JSON(http.StatusOK, gin.H{"stores": out, "can_switch": true})
		return
	}

	ids := utils.AssignedStoreIDs(utils.DB, actor.ID, actor.StoreID)
	if len(ids) == 0 {
		c.JSON(http.StatusOK, gin.H{"stores": []gin.H{}, "can_switch": false})
		return
	}
	var stores []models.Store
	utils.DB.Where("id IN ? AND is_active = ?", ids, true).Order("name ASC").Find(&stores)
	out := make([]gin.H, 0, len(stores))
	for _, s := range stores {
		out = append(out, gin.H(utils.StorePublicJSON(s)))
	}
	c.JSON(http.StatusOK, gin.H{"stores": out, "can_switch": len(stores) > 1})
}
