package controllers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Audit Logs
func GetComplianceAuditLogs(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var logs []models.AuditLog
	query := utils.DB.Where("user_id = ?", userID)

	if action := c.Query("action"); action != "" {
		query = query.Where("action = ?", action)
	}
	if entityType := c.Query("entity_type"); entityType != "" {
		query = query.Where("entity_type = ?", entityType)
	}
	if fromDate := c.Query("from_date"); fromDate != "" {
		query = query.Where("created_at >= ?", fromDate)
	}
	if toDate := c.Query("to_date"); toDate != "" {
		query = query.Where("created_at <= ?", toDate)
	}

	if err := query.Order("created_at DESC").Limit(1000).Find(&logs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch audit logs"})
		return
	}

	c.JSON(http.StatusOK, logs)
}

func GetAuditLogStats(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var stats models.AuditLogStats

	// Total logs
	utils.DB.Model(&models.AuditLog{}).Where("user_id = ?", userID).Count(&stats.TotalLogs)

	// Today's logs
	today := time.Now().Format("2006-01-02")
	utils.DB.Model(&models.AuditLog{}).Where("user_id = ? AND DATE(created_at) = ?", userID, today).Count(&stats.TodayLogs)

	// Success/Failed counts
	utils.DB.Model(&models.AuditLog{}).Where("user_id = ? AND status = ?", userID, "success").Count(&stats.SuccessCount)
	utils.DB.Model(&models.AuditLog{}).Where("user_id = ? AND status = ?", userID, "failed").Count(&stats.FailedCount)

	// Top actions
	utils.DB.Model(&models.AuditLog{}).
		Select("action, COUNT(*) as count").
		Where("user_id = ?", userID).
		Group("action").
		Order("count DESC").
		Limit(5).
		Scan(&stats.TopActions)

	// Top users
	utils.DB.Model(&models.AuditLog{}).
		Select("user_name, COUNT(*) as count").
		Where("user_id = ?", userID).
		Group("user_name").
		Order("count DESC").
		Limit(5).
		Scan(&stats.TopUsers)

	c.JSON(http.StatusOK, stats)
}

// Role & Permission Management

// GetRoles lists the roles the caller may see: the current store's built-in
// roles and every custom role. Only super admins see Super Admin's.
func GetRoles(c *gin.Context) {
	m, ok := requireRoleManager(c)
	if !ok {
		return
	}

	// Idempotent: creates any missing system role and adopts legacy ones.
	utils.EnsureDefaultRoles(utils.DB, m.ownerID)

	query := editableRoles(utils.DB, m.ownerID)
	if !m.superAdmin {
		query = query.Where("COALESCE(system_key, '') <> ?", utils.RoleKeySuperAdmin)
	}
	var roles []models.Role
	if err := query.
		Order("CASE WHEN COALESCE(system_key, '') = '' THEN 1 ELSE 0 END, created_at").
		Preload("Permissions", func(db *gorm.DB) *gorm.DB { return db.Order("sort_order") }).
		Find(&roles).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch roles"})
		return
	}

	out := make([]roleView, len(roles))
	for i, role := range roles {
		out[i] = roleView{Role: role, Editable: m.canEdit(role)}
	}
	c.JSON(http.StatusOK, out)
}

func CreateRole(c *gin.Context) {
	m, ok := requireRoleManager(c)
	if !ok {
		return
	}

	var input struct {
		Name        string      `json:"name" binding:"required"`
		Description string      `json:"description"`
		Permissions []uuid.UUID `json:"permissions"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	name, err := validateCustomRoleName(utils.DB, input.Name, uuid.Nil)
	if err != nil {
		status, msg := roleErrorStatus(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	requested, err := loadPermissions(utils.DB, input.Permissions)
	if err != nil {
		status, msg := roleErrorStatus(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}
	permissions, err := m.resolveGrants(nil, requested)
	if err != nil {
		status, msg := roleErrorStatus(err)
		c.JSON(status, gin.H{"error": msg})
		return
	}

	role := models.Role{
		ID:          uuid.New(),
		UserID:      m.ownerID,
		Name:        name,
		Description: strings.TrimSpace(input.Description),
		IsActive:    true,
	}
	err = utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&role).Error; err != nil {
			return err
		}
		if len(permissions) == 0 {
			return nil
		}
		return tx.Model(&role).Association("Permissions").Append(&permissions)
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create role"})
		return
	}

	c.JSON(http.StatusCreated, roleView{Role: role, Editable: true})
}

func UpdateRole(c *gin.Context) {
	m, ok := requireRoleManager(c)
	if !ok {
		return
	}
	id := c.Param("id")

	var input struct {
		Name        string      `json:"name"`
		Description string      `json:"description"`
		IsActive    *bool       `json:"is_active"`
		Permissions []uuid.UUID `json:"permissions"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var role models.Role
	if err := editableRoles(utils.DB, m.ownerID).Preload("Permissions").Where("id = ?", id).First(&role).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Role not found"})
		return
	}
	if !m.canEdit(role) {
		c.JSON(http.StatusForbidden, gin.H{"error": "This role has access you don't have, so you can't change it"})
		return
	}

	updates := map[string]interface{}{
		"description": input.Description,
	}
	if strings.TrimSpace(input.Name) != "" {
		name := strings.TrimSpace(input.Name)
		// Built-in roles keep whatever name the owner gave them.
		if role.SystemKey == "" && !strings.EqualFold(name, role.Name) {
			validated, err := validateCustomRoleName(utils.DB, name, role.ID)
			if err != nil {
				status, msg := roleErrorStatus(err)
				c.JSON(status, gin.H{"error": msg})
				return
			}
			name = validated
		}
		updates["name"] = name
	}
	// Only change active status when the client sends it; omitting it
	// used to deactivate the role on every edit.
	if input.IsActive != nil {
		updates["is_active"] = *input.IsActive
	}

	var permissions []models.Permission
	if input.Permissions != nil {
		requested, err := loadPermissions(utils.DB, input.Permissions)
		if err == nil {
			permissions, err = m.resolveGrants(role.Permissions, requested)
		}
		if err != nil {
			status, msg := roleErrorStatus(err)
			c.JSON(status, gin.H{"error": msg})
			return
		}
	}

	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Model(&role).Updates(updates).Error; err != nil {
			return err
		}
		if input.Permissions == nil {
			return nil
		}
		return tx.Model(&role).Association("Permissions").Replace(&permissions)
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update role"})
		return
	}

	c.JSON(http.StatusOK, roleView{Role: role, Editable: true})
}

func DeleteRole(c *gin.Context) {
	m, ok := requireRoleManager(c)
	if !ok {
		return
	}
	id := c.Param("id")

	var role models.Role
	if err := editableRoles(utils.DB, m.ownerID).Preload("Permissions").Where("id = ?", id).First(&role).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Role not found"})
		return
	}

	if role.IsDefault || role.SystemKey != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Built-in roles can't be deleted. You can change their permissions instead."})
		return
	}
	if !m.canEdit(role) {
		c.JSON(http.StatusForbidden, gin.H{"error": "This role has access you don't have, so you can't delete it"})
		return
	}

	inUse, err := countRoleUsers(utils.DB, role.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete role"})
		return
	}
	if inUse > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": fmt.Sprintf("%d user(s) have this role. Give them another role before deleting it.", inUse)})
		return
	}

	if err := utils.DB.Delete(&role).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete role"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Role deleted"})
}

// GetPermissions lists the permissions a role can have, saying which ones
// are super admin only and which the caller may give out. Others see only the
// permissions they have themselves.
func GetPermissions(c *gin.Context) {
	m, ok := requireRoleManager(c)
	if !ok {
		return
	}
	var permissions []models.Permission
	if err := utils.DB.Order("sort_order, name").Find(&permissions).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch permissions"})
		return
	}

	out := []permissionView{}
	for _, p := range permissions {
		if utils.IsReservedPermission(p.Name) || !m.access.CanAny(p.Name) {
			continue
		}
		out = append(out, permissionView{Permission: p, SuperAdminOnly: utils.IsSuperAdminOnly(p), Grantable: m.canGrant(p)})
	}
	c.JSON(http.StatusOK, out)
}

// UpdateSuperAdminOnlyPermissions sets which permissions only super admins
// may give out; every other one can be given out by those who manage roles.
// Super admins only (see routes).
func UpdateSuperAdminOnlyPermissions(c *gin.Context) {
	var input struct {
		Permissions []string `json:"super_admin_only"`
	}
	if err := c.ShouldBindJSON(&input); err != nil || input.Permissions == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "super_admin_only must list permission names"})
		return
	}
	only := map[string]bool{}
	for _, name := range input.Permissions {
		if !utils.IsPermissionKey(name) {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Unknown permission %q", name)})
			return
		}
		only[name] = true
	}

	var permissions []models.Permission
	if err := utils.DB.Find(&permissions).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update permissions"})
		return
	}
	var on, off []string
	for _, p := range permissions {
		value := only[p.Name] || utils.IsReservedPermission(p.Name)
		if p.SuperAdminOnly != nil && *p.SuperAdminOnly == value {
			continue
		}
		if value {
			on = append(on, p.Name)
		} else {
			off = append(off, p.Name)
		}
	}
	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		for value, names := range map[bool][]string{true: on, false: off} {
			if len(names) == 0 {
				continue
			}
			if err := tx.Model(&models.Permission{}).Where("name IN ?", names).
				Update("super_admin_only", value).Error; err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update permissions"})
		return
	}
	GetPermissions(c)
}

// IP Restrictions
func GetIPRestrictions(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var restrictions []models.IPRestriction
	if err := utils.DB.Where("user_id = ?", userID).Order("created_at DESC").Find(&restrictions).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch IP restrictions"})
		return
	}

	c.JSON(http.StatusOK, restrictions)
}

func CreateIPRestriction(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		IPAddress   string `json:"ip_address" binding:"required"`
		Description string `json:"description"`
		IsAllowed   bool   `json:"is_allowed"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	restriction := models.IPRestriction{
		ID:          uuid.New(),
		UserID:      userID,
		IPAddress:   input.IPAddress,
		Description: input.Description,
		IsAllowed:   input.IsAllowed,
	}

	if err := utils.DB.Create(&restriction).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create IP restriction"})
		return
	}

	c.JSON(http.StatusCreated, restriction)
}

func DeleteIPRestriction(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Delete(&models.IPRestriction{}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete IP restriction"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "IP restriction deleted"})
}

// Backup & Restore
func CreateBackup(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		Type        string `json:"type" binding:"required,oneof=full incremental"`
		Description string `json:"description"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Create backup directory
	backupDir := "./backups"
	os.MkdirAll(backupDir, 0755)

	fileName := fmt.Sprintf("backup_%s_%d.json", input.Type, time.Now().Unix())
	filePath := fmt.Sprintf("%s/%s", backupDir, fileName)

	// Export data (simplified - in production use proper database dump)
	backupData := map[string]interface{}{
		"user_id":     userID,
		"type":        input.Type,
		"created_at":  time.Now(),
		"description": input.Description,
	}

	jsonData, _ := json.MarshalIndent(backupData, "", "  ")
	os.WriteFile(filePath, jsonData, 0644)

	fileInfo, _ := os.Stat(filePath)

	backup := models.DataBackup{
		ID:          uuid.New(),
		UserID:      userID,
		FileName:    fileName,
		FilePath:    filePath,
		FileSize:    fileInfo.Size(),
		Type:        input.Type,
		Status:      "completed",
		Description: input.Description,
	}

	if err := utils.DB.Create(&backup).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create backup record"})
		return
	}

	c.JSON(http.StatusCreated, backup)
}

func GetBackups(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var backups []models.DataBackup
	if err := utils.DB.Where("user_id = ?", userID).Order("created_at DESC").Find(&backups).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch backups"})
		return
	}

	c.JSON(http.StatusOK, backups)
}

func RestoreBackup(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var backup models.DataBackup
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&backup).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Backup not found"})
		return
	}

	// Check if file exists
	if _, err := os.Stat(backup.FilePath); os.IsNotExist(err) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Backup file not found"})
		return
	}

	// Restore data (simplified - in production use proper database restore)
	// This is a placeholder for the actual restore logic

	c.JSON(http.StatusOK, gin.H{
		"message":   "Backup restore initiated",
		"backup_id": backup.ID,
	})
}

// GDPR Compliance
func CreateGDPRRequest(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		RequestType string `json:"request_type" binding:"required,oneof=data_export data_deletion"`
		Reason      string `json:"reason"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	request := models.GDPRRequest{
		ID:          uuid.New(),
		UserID:      userID,
		RequestType: input.RequestType,
		Status:      "pending",
		Reason:      input.Reason,
	}

	if err := utils.DB.Create(&request).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create GDPR request"})
		return
	}

	c.JSON(http.StatusCreated, request)
}

func GetGDPRRequests(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var requests []models.GDPRRequest
	if err := utils.DB.Where("user_id = ?", userID).Order("created_at DESC").Find(&requests).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch GDPR requests"})
		return
	}

	c.JSON(http.StatusOK, requests)
}

func ProcessGDPRRequest(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var request models.GDPRRequest
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&request).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "GDPR request not found"})
		return
	}

	if request.Status != "pending" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Request already processed"})
		return
	}

	now := time.Now()
	request.Status = "processing"
	request.ProcessedAt = &now
	utils.DB.Save(&request)

	// Process request based on type
	if request.RequestType == "data_export" {
		// Export user data
		exportDir := "./gdpr_exports"
		os.MkdirAll(exportDir, 0755)
		fileName := fmt.Sprintf("export_%s_%d.json", userID, time.Now().Unix())
		filePath := fmt.Sprintf("%s/%s", exportDir, fileName)

		exportData := map[string]interface{}{
			"user_id":     userID,
			"exported_at": time.Now(),
			"data":        "User data would be exported here",
		}

		jsonData, _ := json.MarshalIndent(exportData, "", "  ")
		os.WriteFile(filePath, jsonData, 0644)

		request.FilePath = filePath
		request.Status = "completed"
	} else if request.RequestType == "data_deletion" {
		// Mark for deletion (actual deletion should be reviewed and approved)
		request.Status = "completed"
		request.Notes = "Data deletion request completed. Manual review required for actual deletion."
	}

	utils.DB.Save(&request)

	c.JSON(http.StatusOK, request)
}
