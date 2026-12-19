package controllers

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/gin-gonic/gin/binding"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// partyFilterQuery builds the list query shared by GetParties and the bulk
// endpoints so "all matching" bulk actions target the same rows the user sees.
// balance narrows by outstanding direction: "to_collect" (balance > 0) or
// "to_pay" (balance < 0), matching the arrows shown in the list.
func partyFilterQuery(userID uuid.UUID, search, category, partyType, balance string) *gorm.DB {
	query := utils.DB.Model(&models.Party{}).Where("user_id = ?", userID)

	if search != "" {
		like := "%" + strings.ToLower(search) + "%"
		query = query.Where("LOWER(name) LIKE ? OR LOWER(phone) LIKE ? OR LOWER(email) LIKE ? OR LOWER(category) LIKE ?", like, like, like, like)
	}
	if category != "" {
		query = query.Where("category = ?", category)
	}
	if partyType != "" {
		query = query.Where("party_type = ?", partyType)
	}
	switch balance {
	case "to_collect":
		query = query.Where("balance > 0")
	case "to_pay":
		query = query.Where("balance < 0")
	}
	return query
}

// PartyBulkFilters lets bulk endpoints apply to every row matching the list
// filters instead of an explicit id list.
type PartyBulkFilters struct {
	Search    string `json:"search"`
	Category  string `json:"category"`
	PartyType string `json:"party_type"`
	Balance   string `json:"balance"`
}

func GetParties(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	search := c.Query("search")
	category := c.Query("category")
	partyType := c.Query("party_type")
	balance := c.Query("balance")
	if !mayFilterByBalance(c, balance) {
		return
	}

	fmt.Printf("[DEBUG] GetParties - UserID: %s, Search: %s, Category: %s, PartyType: %s\n", userID, search, category, partyType)

	if partyType == "" || partyType == "vendor" {
		_ = utils.EnsureDefaultVendor(utils.DB, userID)
	}

	var parties []models.Party
	query := partyFilterQuery(userID, search, category, partyType, balance).Order("name ASC")
	parties = make([]models.Party, 0)

	// Paginated mode (opt-in via page/per_page); per_page <= 0 returns every
	// matching row. Unparameterized callers keep the legacy plain array.
	if c.Query("page") != "" || c.Query("per_page") != "" {
		page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
		if page < 1 {
			page = 1
		}
		perPage, _ := strconv.Atoi(c.DefaultQuery("per_page", "25"))

		var total int64
		if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch parties"})
			return
		}

		pageQuery := query
		if perPage > 0 {
			pageQuery = pageQuery.Limit(perPage).Offset((page - 1) * perPage)
		}
		if err := pageQuery.Find(&parties).Error; err != nil {
			fmt.Printf("[DEBUG] GetParties - DB error: %v\n", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch parties"})
			return
		}

		// The category filter dropdown needs every category, not just the ones
		// on the current page.
		categories := make([]string, 0)
		utils.DB.Model(&models.Party{}).
			Where("user_id = ? AND category <> ''", userID).
			Distinct().Pluck("category", &categories)

		fmt.Printf("[DEBUG] GetParties - Page %d, %d of %d parties\n", page, len(parties), total)
		c.JSON(http.StatusOK, gin.H{
			"parties":    parties,
			"total":      total,
			"page":       page,
			"per_page":   perPage,
			"categories": categories,
		})
		return
	}

	if err := query.Find(&parties).Error; err != nil {
		fmt.Printf("[DEBUG] GetParties - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch parties"})
		return
	}

	fmt.Printf("[DEBUG] GetParties - Found %d parties\n", len(parties))
	c.JSON(http.StatusOK, parties)
}

func GetPartyStats(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	fmt.Printf("[DEBUG] GetPartyStats - UserID: %s\n", userID)

	var stats models.PartyStats

	var totalParties int64
	if err := utils.DB.Model(&models.Party{}).Where("user_id = ?", userID).Count(&totalParties).Error; err != nil {
		fmt.Printf("[DEBUG] GetPartyStats - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch party stats"})
		return
	}
	stats.TotalParties = totalParties

	var toCollect float64
	if err := utils.DB.Model(&models.Party{}).
		Where("user_id = ? AND party_type = ? AND balance > 0", userID, "customer").
		Select("COALESCE(SUM(balance), 0)").
		Scan(&toCollect).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch to collect amount"})
		return
	}
	stats.ToCollect = toCollect

	var toPay float64
	if err := utils.DB.Model(&models.Party{}).
		Where("user_id = ? AND party_type = ? AND balance < 0", userID, "vendor").
		Select("COALESCE(ABS(SUM(balance)), 0)").
		Scan(&toPay).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch to pay amount"})
		return
	}
	stats.ToPay = toPay
	if !utils.Can(c, "parties.balances") {
		stats.ToCollect, stats.ToPay = 0, 0
	}

	c.JSON(http.StatusOK, stats)
}

func GetParty(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	fmt.Printf("[DEBUG] GetParty - UserID: %s, ID: %s\n", userID, id)

	var party models.Party
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&party).Error; err != nil {
		fmt.Printf("[DEBUG] GetParty - Party not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Party not found"})
		return
	}

	c.JSON(http.StatusOK, party)
}

func CreateParty(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName = name.(string)
	}

	var input models.Party
	if err := c.ShouldBindJSON(&input); err != nil {
		fmt.Printf("[DEBUG] CreateParty - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	fmt.Printf("[DEBUG] CreateParty - UserID: %s, Name: %s, PartyType: %s\n", userID, input.Name, input.PartyType)

	party := models.Party{
		ID:             uuid.New(),
		UserID:         userID,
		Name:           input.Name,
		Phone:          input.Phone,
		Email:          input.Email,
		GSTIN:          input.GSTIN,
		TRN:            strings.ToUpper(strings.TrimSpace(input.TRN)),
		BuildingNumber: strings.TrimSpace(input.BuildingNumber),
		District:       strings.TrimSpace(input.District),
		Address:        input.Address,
		City:           input.City,
		State:          input.State,
		Pincode:        input.Pincode,
		StateCode:      input.StateCode,
		Category:       input.Category,
		PartyType:      input.PartyType,
		OpeningBalance: input.OpeningBalance,
		Balance:        input.OpeningBalance,
		CreditLimit:    input.CreditLimit,
		TAN:            input.TAN,
		PAN:            input.PAN,
		Notes:          input.Notes,
		IsActive:       true,
	}

	if err := utils.DB.Create(&party).Error; err != nil {
		fmt.Printf("[DEBUG] CreateParty - DB create error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create party"})
		return
	}

	fmt.Printf("[DEBUG] CreateParty - Party created successfully: %s\n", party.ID)

	// Log party creation
	CreateAuditLog(
		userID,
		userName,
		"create",
		"party",
		&party.ID,
		party.Name,
		fmt.Sprintf("Created %s: %s", party.PartyType, party.Name),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"party_type":      party.PartyType,
			"category":        party.Category,
			"opening_balance": party.OpeningBalance,
		},
		"success",
		"",
	)

	c.JSON(http.StatusCreated, party)
}

func UpdateParty(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName = name.(string)
	}
	id := c.Param("id")

	fmt.Printf("[DEBUG] UpdateParty - UserID: %s, ID: %s\n", userID, id)

	var input models.Party
	if err := c.ShouldBindBodyWith(&input, binding.JSON); err != nil {
		fmt.Printf("[DEBUG] UpdateParty - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	// is_active is optional: the web edit form doesn't send it, and a missing
	// field must not deactivate the party (inactive parties are left out of
	// marketing campaigns and the B2B shop).
	var flags struct {
		IsActive *bool `json:"is_active"`
	}
	_ = c.ShouldBindBodyWith(&flags, binding.JSON)

	var party models.Party
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&party).Error; err != nil {
		fmt.Printf("[DEBUG] UpdateParty - Party not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Party not found"})
		return
	}

	updates := map[string]interface{}{
		"name":         input.Name,
		"phone":        input.Phone,
		"email":        input.Email,
		"gstin":        input.GSTIN,
		"trn":          strings.ToUpper(strings.TrimSpace(input.TRN)),
		"building_number": strings.TrimSpace(input.BuildingNumber),
		"district":        strings.TrimSpace(input.District),
		"address":      input.Address,
		"city":         input.City,
		"state":        input.State,
		"pincode":      input.Pincode,
		"state_code":   input.StateCode,
		"category":     input.Category,
		"party_type":   input.PartyType,
		"credit_limit": input.CreditLimit,
		"tan":          input.TAN,
		"pan":          input.PAN,
		"notes":        input.Notes,
	}
	if flags.IsActive != nil {
		updates["is_active"] = *flags.IsActive
	}

	// The opening balance is editable; keep balance consistent by shifting
	// it with the same delta (balance = opening + net transaction activity).
	if input.OpeningBalance != party.OpeningBalance && utils.Can(c, "parties.balances") {
		updates["opening_balance"] = input.OpeningBalance
		updates["balance"] = party.Balance + (input.OpeningBalance - party.OpeningBalance)
	}

	if err := utils.DB.Model(&party).Updates(updates).Error; err != nil {
		fmt.Printf("[DEBUG] UpdateParty - DB update error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update party"})
		return
	}

	fmt.Printf("[DEBUG] UpdateParty - Party updated successfully: %s\n", id)

	// Log party update
	CreateAuditLog(
		userID,
		userName,
		"update",
		"party",
		&party.ID,
		party.Name,
		fmt.Sprintf("Updated party: %s", party.Name),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"party_type": input.PartyType,
			"category":   input.Category,
		},
		"success",
		"",
	)

	c.JSON(http.StatusOK, party)
}

func DeleteParty(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName = name.(string)
	}
	id := c.Param("id")

	fmt.Printf("[DEBUG] DeleteParty - UserID: %s, ID: %s\n", userID, id)

	var party models.Party
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&party).Error; err != nil {
		fmt.Printf("[DEBUG] DeleteParty - Party not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Party not found"})
		return
	}

	if err := utils.DB.Delete(&party).Error; err != nil {
		fmt.Printf("[DEBUG] DeleteParty - DB delete error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete party"})
		return
	}

	fmt.Printf("[DEBUG] DeleteParty - Party deleted successfully: %s\n", id)

	// Log party deletion
	CreateAuditLog(
		userID,
		userName,
		"delete",
		"party",
		&party.ID,
		party.Name,
		fmt.Sprintf("Deleted %s: %s", party.PartyType, party.Name),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"party_type": party.PartyType,
			"balance":    party.Balance,
		},
		"success",
		"",
	)

	c.JSON(http.StatusOK, gin.H{"message": "Party deleted successfully"})
}

func BulkDeleteParties(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		IDs         []uuid.UUID      `json:"ids"`
		AllMatching bool             `json:"all_matching"`
		Filters     PartyBulkFilters `json:"filters"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var query *gorm.DB
	if input.AllMatching {
		if !mayFilterByBalance(c, input.Filters.Balance) {
			return
		}
		query = partyFilterQuery(userID, input.Filters.Search, input.Filters.Category, input.Filters.PartyType, input.Filters.Balance)
		// Never mass-delete the system default vendor.
		query = query.Where("NOT (party_type = ? AND LOWER(TRIM(name)) = ?)", "vendor", strings.ToLower(utils.DefaultVendorName))
	} else {
		if len(input.IDs) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "ids are required"})
			return
		}
		query = utils.DB.Model(&models.Party{}).Where("user_id = ? AND id IN ?", userID, input.IDs)
	}

	if err := query.Delete(&models.Party{}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete parties"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Parties deleted successfully"})
}

func BulkUpdatePartyCategory(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		IDs         []uuid.UUID      `json:"ids"`
		Category    string           `json:"category" binding:"required"`
		AllMatching bool             `json:"all_matching"`
		Filters     PartyBulkFilters `json:"filters"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var query *gorm.DB
	if input.AllMatching {
		if !mayFilterByBalance(c, input.Filters.Balance) {
			return
		}
		query = partyFilterQuery(userID, input.Filters.Search, input.Filters.Category, input.Filters.PartyType, input.Filters.Balance)
	} else {
		if len(input.IDs) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "ids are required"})
			return
		}
		query = utils.DB.Model(&models.Party{}).Where("user_id = ? AND id IN ?", userID, input.IDs)
	}

	if err := query.Update("category", input.Category).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update party categories"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Party categories updated successfully"})
}
