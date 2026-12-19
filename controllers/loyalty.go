package controllers

import (
	"fmt"
	"net/http"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func GetLoyaltySettings(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	settings, err := GetOrCreateLoyaltySettings(userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load loyalty settings"})
		return
	}
	settings.Categories = loadLoyaltyCategories(utils.DB, userID)
	c.JSON(http.StatusOK, settings)
}

func UpdateLoyaltySettings(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	settings, err := GetOrCreateLoyaltySettings(userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load loyalty settings"})
		return
	}
	before := *settings
	existingCats := loadLoyaltyCategories(utils.DB, userID)

	// MinMarginPercent is a pointer (shadowing the embedded field) so an
	// omitted key keeps the stored value while an explicit 0 clears it.
	var input struct {
		models.LoyaltySettings
		MinMarginPercent *float64 `json:"min_margin_percent"`
		// Categories replaces the whole category list when present; omitted
		// (older clients) leaves the stored categories untouched.
		Categories *[]models.LoyaltyCategory `json:"categories"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	settings.IsEnabled = input.IsEnabled
	if input.SpendAmount > 0 {
		settings.SpendAmount = input.SpendAmount
	}
	if input.PointsPerSpend > 0 {
		settings.PointsPerSpend = input.PointsPerSpend
	}
	if input.PointValue > 0 {
		settings.PointValue = input.PointValue
	}
	if input.MinRedeemPoints >= 0 {
		settings.MinRedeemPoints = input.MinRedeemPoints
	}
	if input.MaxRedeemPercent >= 0 && input.MaxRedeemPercent <= 100 {
		settings.MaxRedeemPercent = input.MaxRedeemPercent
	}
	switch input.RewardType {
	case LoyaltyRewardPoints, LoyaltyRewardCash:
		settings.RewardType = input.RewardType
	case "":
		// Older clients don't send reward_type — keep the stored value.
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "reward_type must be 'points' or 'cash'"})
		return
	}
	switch input.EarnBasis {
	case LoyaltyEarnOnBill, LoyaltyEarnOnMargin, LoyaltyEarnOnCategory:
		settings.EarnBasis = input.EarnBasis
	case "":
		// Older clients don't send earn_basis — keep the stored value.
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "earn_basis must be 'bill', 'margin' or 'category'"})
		return
	}
	switch input.CategoryScope {
	case LoyaltyCategoryScopeItem, LoyaltyCategoryScopeInvoice:
		settings.CategoryScope = input.CategoryScope
	case "":
	default:
		c.JSON(http.StatusBadRequest, gin.H{"error": "category_scope must be 'item' or 'invoice'"})
		return
	}
	if input.MinMarginPercent != nil {
		if *input.MinMarginPercent < 0 || *input.MinMarginPercent > 100 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "min_margin_percent must be between 0 and 100"})
			return
		}
		settings.MinMarginPercent = *input.MinMarginPercent
	}
	if input.CashbackPercent > 0 && input.CashbackPercent <= 100 {
		settings.CashbackPercent = input.CashbackPercent
	}
	if input.MinRedeemAmount >= 0 {
		settings.MinRedeemAmount = input.MinRedeemAmount
	}

	var categories []models.LoyaltyCategory
	if input.Categories != nil {
		categories, err = validateLoyaltyCategories(userID, *input.Categories, IsCashLoyalty(settings))
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		reconcileLoyaltyCategoryIDs(existingCats, categories)
	}
	if IsCategoryLoyalty(settings) {
		active := 0
		list := categories
		if input.Categories == nil {
			list = existingCats
		}
		for _, cat := range list {
			if cat.IsActive {
				active++
			}
		}
		if active == 0 && settings.IsEnabled {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Add at least one active category to earn by category"})
			return
		}
	}

	settings.Categories = nil
	if err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Save(settings).Error; err != nil {
			return err
		}
		if input.Categories != nil {
			return syncLoyaltyCategories(tx, userID, existingCats, categories)
		}
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update loyalty settings"})
		return
	}

	var entries []loyaltyAuditEntry
	if e := diffLoyaltySettings(&before, settings); e != nil {
		entries = append(entries, *e)
	}
	if input.Categories != nil {
		entries = append(entries, diffLoyaltyCategories(existingCats, categories, IsCashLoyalty(&before), IsCashLoyalty(settings))...)
	}
	writeLoyaltyAudit(c, entries)

	settings.Categories = loadLoyaltyCategories(utils.DB, userID)
	c.JSON(http.StatusOK, settings)
}

func GetLoyaltyStats(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var stats models.LoyaltyStats

	utils.DB.Model(&models.Party{}).
		Where("user_id = ? AND party_type = ? AND loyalty_excluded = ? AND (loyalty_points > 0 OR loyalty_cash > 0)", userID, "customer", false).
		Count(&stats.TotalMembers)

	utils.DB.Model(&models.Party{}).
		Where("user_id = ? AND party_type = ?", userID, "customer").
		Select("COALESCE(SUM(loyalty_cash), 0)").
		Scan(&stats.CashOutstanding)

	utils.DB.Model(&models.Party{}).
		Where("user_id = ? AND party_type = ?", userID, "customer").
		Select("COALESCE(SUM(loyalty_points), 0)").
		Scan(&stats.TotalPointsOutstanding)

	startOfMonth := time.Date(time.Now().Year(), time.Now().Month(), 1, 0, 0, 0, 0, time.Now().Location())
	utils.DB.Model(&models.LoyaltyTransaction{}).
		Where("user_id = ? AND transaction_type = ? AND created_at >= ?", userID, "earn", startOfMonth).
		Select("COALESCE(SUM(points), 0)").
		Scan(&stats.PointsEarnedThisMonth)

	var redeemed int64
	utils.DB.Model(&models.LoyaltyTransaction{}).
		Where("user_id = ? AND transaction_type = ? AND created_at >= ?", userID, "redeem", startOfMonth).
		Select("COALESCE(SUM(ABS(points)), 0)").
		Scan(&redeemed)
	stats.PointsRedeemedThisMonth = redeemed

	utils.DB.Model(&models.LoyaltyTransaction{}).
		Where("user_id = ? AND reward_type = ? AND transaction_type = ? AND created_at >= ?", userID, LoyaltyRewardCash, "earn", startOfMonth).
		Select("COALESCE(SUM(amount), 0)").
		Scan(&stats.CashEarnedThisMonth)
	utils.DB.Model(&models.LoyaltyTransaction{}).
		Where("user_id = ? AND reward_type = ? AND transaction_type = ? AND created_at >= ?", userID, LoyaltyRewardCash, "redeem", startOfMonth).
		Select("COALESCE(SUM(ABS(amount)), 0)").
		Scan(&stats.CashRedeemedThisMonth)

	c.JSON(http.StatusOK, stats)
}

func GetLoyaltyTransactions(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	partyID := c.Query("party_id")

	query := utils.DB.Where("user_id = ?", userID).Preload("Party")
	if partyID != "" {
		query = query.Where("party_id = ?", partyID)
	}

	var transactions []models.LoyaltyTransaction
	if err := query.Order("created_at DESC").Limit(200).Find(&transactions).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch transactions"})
		return
	}
	c.JSON(http.StatusOK, transactions)
}

func GetLoyaltyCustomers(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	search := c.Query("search")

	query := utils.DB.Where("user_id = ? AND party_type = ?", userID, "customer")
	if search != "" {
		like := "%" + strings.ToLower(search) + "%"
		query = query.Where("LOWER(name) LIKE ? OR LOWER(phone) LIKE ?", like, like)
	}

	var parties []models.Party
	order := "loyalty_points DESC, name ASC"
	if settings, err := GetOrCreateLoyaltySettings(userID); err == nil && IsCashLoyalty(settings) {
		order = "loyalty_cash DESC, name ASC"
	}
	if err := query.Order(order).Find(&parties).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch customers"})
		return
	}
	c.JSON(http.StatusOK, parties)
}

func GetPartyLoyaltyBalance(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	partyID, err := uuid.Parse(c.Param("party_id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid party id"})
		return
	}

	var party models.Party
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, partyID).First(&party).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Party not found"})
		return
	}

	var transactions []models.LoyaltyTransaction
	utils.DB.Where("user_id = ? AND party_id = ?", userID, partyID).
		Order("created_at DESC").
		Limit(50).
		Find(&transactions)

	settings, _ := GetOrCreateLoyaltySettings(userID)

	c.JSON(http.StatusOK, gin.H{
		"party_id":       party.ID,
		"party_name":     party.Name,
		"loyalty_points": party.LoyaltyPoints,
		"loyalty_cash":   party.LoyaltyCash,
		"settings":       settings,
		"transactions":   transactions,
	})
}

func AdjustPartyLoyalty(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	partyID, err := uuid.Parse(c.Param("party_id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid party id"})
		return
	}

	// Points adjust the points balance; Amount (₹) adjusts the cashback wallet.
	var input struct {
		Points int64   `json:"points"`
		Amount float64 `json:"amount"`
		Notes  string  `json:"notes"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if input.Points == 0 && roundMoney(input.Amount) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Adjustment cannot be zero"})
		return
	}

	var party models.Party
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, partyID).First(&party).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Party not found"})
		return
	}

	if err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if input.Points != 0 {
			if err := AdjustPartyLoyaltyPoints(tx, userID, &party, input.Points, input.Notes); err != nil {
				return err
			}
		}
		if roundMoney(input.Amount) != 0 {
			return AdjustPartyLoyaltyCash(tx, userID, &party, input.Amount, input.Notes)
		}
		return nil
	}); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	utils.DB.Where("user_id = ? AND id = ?", userID, partyID).First(&party)
	c.JSON(http.StatusOK, party)
}

func CalculateLoyaltyRedemption(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var input struct {
		PartyID   uuid.UUID `json:"party_id" binding:"required"`
		Points    int64     `json:"points"`
		Amount    float64   `json:"amount"` // ₹ cashback to redeem (cash mode)
		BillTotal float64   `json:"bill_total" binding:"required"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	settings, err := GetOrCreateLoyaltySettings(userID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load settings"})
		return
	}

	var party models.Party
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, input.PartyID).First(&party).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Party not found"})
		return
	}

	if IsCashLoyalty(settings) {
		discount, err := ComputeLoyaltyCashRedemption(settings, &party, input.BillTotal, input.Amount)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		c.JSON(http.StatusOK, gin.H{
			"discount":       discount,
			"amount":         discount,
			"available_cash": party.LoyaltyCash,
		})
		return
	}

	discount, err := ComputeLoyaltyRedemption(settings, &party, input.BillTotal, input.Points)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"discount":         discount,
		"points":           input.Points,
		"available_points": party.LoyaltyPoints,
	})
}

// GetLoyaltyExcludedParties lists customers excluded from the loyalty program.
func GetLoyaltyExcludedParties(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var parties []models.Party
	if err := utils.DB.Where("user_id = ? AND party_type = ? AND loyalty_excluded = ?", userID, "customer", true).
		Order("name ASC").Find(&parties).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch excluded customers"})
		return
	}
	c.JSON(http.StatusOK, parties)
}

// SetPartyLoyaltyExclusion excludes a customer from (or re-includes them in)
// the loyalty program. Balances are left as they are.
func SetPartyLoyaltyExclusion(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	partyID, err := uuid.Parse(c.Param("party_id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid party id"})
		return
	}
	var input struct {
		Excluded *bool  `json:"excluded"`
		Reason   string `json:"reason"`
	}
	if err := c.ShouldBindJSON(&input); err != nil || input.Excluded == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "excluded (true/false) is required"})
		return
	}

	var party models.Party
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, partyID).First(&party).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Party not found"})
		return
	}
	if party.PartyType != "customer" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Only customers take part in the loyalty program"})
		return
	}
	if party.LoyaltyExcluded == *input.Excluded {
		c.JSON(http.StatusOK, party)
		return
	}
	if err := utils.DB.Model(&party).Update("loyalty_excluded", *input.Excluded).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update customer"})
		return
	}
	party.LoyaltyExcluded = *input.Excluded

	desc := "Included " + party.Name + " in the loyalty program"
	if party.LoyaltyExcluded {
		desc = "Excluded " + party.Name + " from the loyalty program"
	}
	if reason := strings.TrimSpace(input.Reason); reason != "" {
		desc += " — reason: " + reason
	}
	if party.LoyaltyPoints != 0 || party.LoyaltyCash != 0 {
		desc += fmt.Sprintf(" (balance kept: %d points, %s cashback)", party.LoyaltyPoints, moneyForUser(party.UserID).Sym()+fmtNum(party.LoyaltyCash))
	}
	LogDataChangeWithDiff(c, "update", auditEntityLoyaltyExclusion, &party.ID, party.Name, desc,
		gin.H{"loyalty_excluded": !party.LoyaltyExcluded},
		gin.H{"loyalty_excluded": party.LoyaltyExcluded, "reason": strings.TrimSpace(input.Reason)},
		gin.H{"loyalty_excluded": gin.H{"old": !party.LoyaltyExcluded, "new": party.LoyaltyExcluded}})

	c.JSON(http.StatusOK, party)
}
