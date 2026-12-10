package controllers

import (
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// promotionInput is the create/update body for a promotion.
type promotionInput struct {
	Name          string   `json:"name"`
	Description   string   `json:"description"`
	Scope         string   `json:"scope"`
	ApplyTo       string   `json:"apply_to"`
	ProductIDs    []string `json:"product_ids"`
	Categories    []string `json:"categories"`
	DiscountType  string   `json:"discount_type"`
	DiscountValue float64  `json:"discount_value"`
	MinQuantity   float64  `json:"min_quantity"`
	MinAmount     float64  `json:"min_amount"`
	MaxDiscount   float64  `json:"max_discount"`
	StartDate     string   `json:"start_date"`
	EndDate       string   `json:"end_date"`
	Recurrence    string   `json:"recurrence"`
	Weekdays      []int    `json:"weekdays"`
	MonthDays     []int    `json:"month_days"`
	Months        []int    `json:"months"`
	StartTime     string   `json:"start_time"`
	EndTime       string   `json:"end_time"`
	IsActive      *bool    `json:"is_active"`
}

// promotionResponse adds whether the promotion is running right now (store
// timezone) to the stored row.
type promotionResponse struct {
	models.Promotion
	LiveNow bool `json:"live_now"`
}

var hhmmPattern = regexp.MustCompile(`^([01]\d|2[0-3]):[0-5]\d$`)

func uniqueInts(values []int, lo, hi int) []int {
	seen := map[int]bool{}
	out := make([]int, 0, len(values))
	for _, v := range values {
		if v < lo || v > hi || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	sort.Ints(out)
	return out
}

func uniqueStrings(values []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || seen[v] {
			continue
		}
		seen[v] = true
		out = append(out, v)
	}
	return out
}

// buildPromotion validates input and returns the normalized promotion fields,
// or a user-facing error message.
func buildPromotion(in promotionInput) (models.Promotion, string) {
	p := models.Promotion{
		Name:          strings.TrimSpace(in.Name),
		Description:   strings.TrimSpace(in.Description),
		Scope:         in.Scope,
		ApplyTo:       in.ApplyTo,
		DiscountType:  in.DiscountType,
		DiscountValue: in.DiscountValue,
		MinQuantity:   max(0, in.MinQuantity),
		MinAmount:     max(0, in.MinAmount),
		MaxDiscount:   max(0, in.MaxDiscount),
		StartDate:     strings.TrimSpace(in.StartDate),
		EndDate:       strings.TrimSpace(in.EndDate),
		Recurrence:    in.Recurrence,
		StartTime:     strings.TrimSpace(in.StartTime),
		EndTime:       strings.TrimSpace(in.EndTime),
		IsActive:      in.IsActive == nil || *in.IsActive,
	}
	if p.Name == "" {
		return p, "Promotion name is required"
	}
	if p.Scope != "invoice" {
		p.Scope = "product"
	}
	switch p.DiscountType {
	case "percent", "flat", "fixed_price":
	default:
		return p, "Discount type must be percent, flat or fixed_price"
	}
	if p.Scope == "invoice" && p.DiscountType == "fixed_price" {
		return p, "Discounted unit price only applies to product promotions"
	}
	if p.DiscountType == "fixed_price" {
		if p.DiscountValue < 0 {
			return p, "Discounted price cannot be negative"
		}
	} else if p.DiscountValue <= 0 {
		return p, "Discount value must be greater than 0"
	}
	if p.DiscountType == "percent" && p.DiscountValue > 100 {
		return p, "Discount percent cannot exceed 100"
	}

	if p.Scope == "product" {
		switch p.ApplyTo {
		case "products":
			p.ProductIDs = uniqueStrings(in.ProductIDs)
			if len(p.ProductIDs) == 0 {
				return p, "Select at least one product"
			}
			for _, id := range p.ProductIDs {
				if _, err := uuid.Parse(id); err != nil {
					return p, "Invalid product selected"
				}
			}
		case "categories":
			p.Categories = uniqueStrings(in.Categories)
			if len(p.Categories) == 0 {
				return p, "Select at least one category"
			}
		default:
			p.ApplyTo = "all"
		}
		p.MinAmount = 0
	} else {
		p.ApplyTo = "all"
		p.MinQuantity = 0
	}
	if p.ProductIDs == nil {
		p.ProductIDs = models.StringList{}
	}
	if p.Categories == nil {
		p.Categories = models.StringList{}
	}

	for _, d := range []string{p.StartDate, p.EndDate} {
		if d == "" {
			continue
		}
		if _, err := time.Parse("2006-01-02", d); err != nil {
			return p, "Dates must be in YYYY-MM-DD format"
		}
	}
	if p.StartDate != "" && p.EndDate != "" && p.EndDate < p.StartDate {
		return p, "End date cannot be before the start date"
	}

	p.Weekdays = models.IntList{}
	p.MonthDays = models.IntList{}
	switch p.Recurrence {
	case "weekly":
		p.Weekdays = uniqueInts(in.Weekdays, 0, 6)
		if len(p.Weekdays) == 0 {
			return p, "Pick at least one day of the week"
		}
	case "monthly":
		p.MonthDays = uniqueInts(in.MonthDays, 1, 31)
		if len(p.MonthDays) == 0 {
			return p, "Pick at least one day of the month"
		}
	default:
		p.Recurrence = "none"
	}
	p.Months = uniqueInts(in.Months, 1, 12)

	if (p.StartTime == "") != (p.EndTime == "") {
		return p, "Set both a start and end time, or neither"
	}
	if p.StartTime != "" {
		if !hhmmPattern.MatchString(p.StartTime) || !hhmmPattern.MatchString(p.EndTime) {
			return p, "Times must be in HH:MM format"
		}
		if p.StartTime == p.EndTime {
			return p, "Start and end time cannot be the same"
		}
	}
	return p, ""
}

// PromotionLiveAt reports whether p runs at t (t already in the store's
// timezone). Mirrors promotionLiveAt in frontend/lib/promotions.ts.
func PromotionLiveAt(p models.Promotion, t time.Time) bool {
	if !p.IsActive {
		return false
	}
	day := t.Format("2006-01-02")
	if p.StartDate != "" && day < p.StartDate {
		return false
	}
	if p.EndDate != "" && day > p.EndDate {
		return false
	}
	if len(p.Months) > 0 && !containsInt(p.Months, int(t.Month())) {
		return false
	}
	switch p.Recurrence {
	case "weekly":
		if !containsInt(p.Weekdays, int(t.Weekday())) {
			return false
		}
	case "monthly":
		dom := t.Day()
		lastDay := time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, t.Location()).Day()
		matched := false
		for _, d := range p.MonthDays {
			// A day past the month's end (e.g. 31 in April) means its last day.
			if d == dom || (d > lastDay && dom == lastDay) {
				matched = true
				break
			}
		}
		if !matched {
			return false
		}
	}
	if p.StartTime != "" && p.EndTime != "" {
		now := t.Format("15:04")
		if p.StartTime < p.EndTime {
			if now < p.StartTime || now >= p.EndTime {
				return false
			}
		} else if now < p.StartTime && now >= p.EndTime {
			// Overnight window, e.g. 22:00–02:00.
			return false
		}
	}
	return true
}

func containsInt(list []int, v int) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

func toPromotionResponses(userID uuid.UUID, rows []models.Promotion) []promotionResponse {
	now, _ := NowInUserTimezone(userID)
	out := make([]promotionResponse, 0, len(rows))
	for _, p := range rows {
		out = append(out, promotionResponse{Promotion: p, LiveNow: PromotionLiveAt(p, now)})
	}
	return out
}

// ListPromotions returns the store's promotions. ?active=true keeps only
// enabled ones whose period has not ended (what billing screens and the
// offline POS cache need); ?live=true keeps only those running right now.
func ListPromotions(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	query := utils.DB.Where("user_id = ?", userID)
	if c.Query("active") == "true" || c.Query("live") == "true" {
		now, _ := NowInUserTimezone(userID)
		query = query.Where("is_active = ?", true).
			Where("(end_date IS NULL OR end_date = '' OR end_date >= ?)", now.Format("2006-01-02"))
	}
	var rows []models.Promotion
	if err := query.Order("created_at desc").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load promotions"})
		return
	}
	out := toPromotionResponses(userID, rows)
	if c.Query("live") == "true" {
		live := out[:0]
		for _, p := range out {
			if p.LiveNow {
				live = append(live, p)
			}
		}
		out = live
	}
	c.JSON(http.StatusOK, gin.H{"promotions": out})
}

// CreatePromotion adds a promotion.
func CreatePromotion(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var in promotionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	p, msg := buildPromotion(in)
	if msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	p.ID = uuid.New()
	p.UserID = userID
	wantActive := p.IsActive
	if err := utils.DB.Create(&p).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create promotion"})
		return
	}
	// GORM skips zero values of default-tagged columns on INSERT (and backfills
	// the default into the struct), so write an explicit "off" afterwards.
	if !wantActive {
		if err := utils.DB.Model(&p).Update("is_active", false).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create promotion"})
			return
		}
		p.IsActive = false
	}
	c.JSON(http.StatusCreated, toPromotionResponses(userID, []models.Promotion{p})[0])
}

// UpdatePromotion replaces a promotion's settings.
func UpdatePromotion(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var existing models.Promotion
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, c.Param("id")).First(&existing).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "Promotion not found"})
		} else {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load promotion"})
		}
		return
	}
	var in promotionInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if in.IsActive == nil {
		in.IsActive = &existing.IsActive
	}
	p, msg := buildPromotion(in)
	if msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	p.ID = existing.ID
	p.UserID = userID
	p.CreatedAt = existing.CreatedAt
	if err := utils.DB.Model(&existing).Select("*").Omit("id", "user_id", "created_at", "deleted_at").Updates(&p).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update promotion"})
		return
	}
	utils.DB.Where("id = ?", p.ID).First(&p)
	c.JSON(http.StatusOK, toPromotionResponses(userID, []models.Promotion{p})[0])
}

// DeletePromotion removes a promotion.
func DeletePromotion(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	res := utils.DB.Where("user_id = ? AND id = ?", userID, c.Param("id")).Delete(&models.Promotion{})
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete promotion"})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Promotion not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Promotion deleted"})
}
