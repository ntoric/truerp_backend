package controllers

import (
	"net/http"
	"sort"
	"strings"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const defaultShopAppUnavailableMessage = "Ordering in the app is not available right now. Please check back later."

// getOrCreateShopAppSettings returns the singleton buyer-app settings row.
func getOrCreateShopAppSettings(db *gorm.DB) (models.ShopAppSettings, error) {
	var s models.ShopAppSettings
	if err := db.Order("created_at asc").First(&s).Error; err == nil {
		return s, nil
	}
	s = models.ShopAppSettings{ID: uuid.New(), UnavailableMessage: defaultShopAppUnavailableMessage}
	return s, db.Create(&s).Error
}

func shopAppStoreIDs(db *gorm.DB) ([]uuid.UUID, error) {
	var rows []models.ShopAppStore
	if err := db.Order("sort_order asc, created_at asc").Find(&rows).Error; err != nil {
		return nil, err
	}
	ids := make([]uuid.UUID, 0, len(rows))
	for _, r := range rows {
		ids = append(ids, r.StoreID)
	}
	return ids, nil
}

// shopAppStore is a store as the super admin sees it when configuring the app.
type shopAppStore struct {
	StoreID   uuid.UUID `json:"store_id"`
	Name      string    `json:"name"`
	Code      string    `json:"code"`
	City      string    `json:"city"`
	IsActive  bool      `json:"is_active"`
	Included  bool      `json:"included"`
	SortOrder int       `json:"sort_order"`
	// Shop fields are empty when the store has never opened its B2B shop.
	ShopSlug    string `json:"shop_slug"`
	ShopName    string `json:"shop_name"`
	ShopEnabled bool   `json:"shop_enabled"`
	LogoURL     string `json:"logo_url"`
	Location    string `json:"location"`
	// Available is true when buyers would actually see this store in the app.
	Available bool `json:"available"`
}

func loadShopAppStores(db *gorm.DB) ([]shopAppStore, error) {
	var stores []models.Store
	if err := db.Order("name asc").Find(&stores).Error; err != nil {
		return nil, err
	}
	owners := make([]uuid.UUID, 0, len(stores))
	for _, s := range stores {
		owners = append(owners, s.OwnerUserID)
	}
	shopByOwner := map[uuid.UUID]models.B2BShopSettings{}
	businessByOwner := map[uuid.UUID]models.Business{}
	if len(owners) > 0 {
		var shops []models.B2BShopSettings
		db.Where("user_id IN ?", owners).Find(&shops)
		for _, s := range shops {
			shopByOwner[s.UserID] = s
		}
		var businesses []models.Business
		db.Where("user_id IN ?", owners).Find(&businesses)
		for _, b := range businesses {
			businessByOwner[b.UserID] = b
		}
	}
	ids, err := shopAppStoreIDs(db)
	if err != nil {
		return nil, err
	}
	order := map[uuid.UUID]int{}
	for i, id := range ids {
		order[id] = i
	}

	out := make([]shopAppStore, 0, len(stores))
	for _, s := range stores {
		row := shopAppStore{StoreID: s.ID, Name: s.Name, Code: s.Code, City: s.City, IsActive: s.IsActive, SortOrder: len(ids)}
		if idx, ok := order[s.ID]; ok {
			row.Included, row.SortOrder = true, idx
		}
		if shop, ok := shopByOwner[s.OwnerUserID]; ok {
			row.ShopSlug, row.ShopEnabled = shop.Slug, shop.IsEnabled
			biz := businessByOwner[s.OwnerUserID]
			row.ShopName = firstNonEmpty(shop.ShopName, biz.Name, s.Name)
			row.LogoURL = biz.LogoURL
			row.Location = strings.Trim(strings.Join([]string{biz.City, biz.State}, ", "), ", ")
		}
		row.Available = row.Included && s.IsActive && row.ShopEnabled && row.ShopSlug != ""
		out = append(out, row)
	}
	// Included stores first, in app order; the rest alphabetically.
	sort.SliceStable(out, func(i, j int) bool { return out[i].SortOrder < out[j].SortOrder })
	return out, nil
}

// GetShopAppSettings returns the buyer-app configuration and every store
// with whether it can be offered (super admin).
func GetShopAppSettings(c *gin.Context) {
	settings, err := getOrCreateShopAppSettings(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load app settings"})
		return
	}
	stores, err := loadShopAppStores(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load stores"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"settings": settings, "stores": stores})
}

type shopAppSettingsInput struct {
	IsEnabled          bool        `json:"is_enabled"`
	AllowStoreSwitch   bool        `json:"allow_store_switch"`
	DefaultStoreID     *uuid.UUID  `json:"default_store_id"`
	UnavailableMessage string      `json:"unavailable_message"`
	StoreIDs           []uuid.UUID `json:"store_ids"`
}

// UpdateShopAppSettings saves the buyer-app configuration (super admin).
// store_ids is the ordered list of stores offered in the app.
func UpdateShopAppSettings(c *gin.Context) {
	var in shopAppSettingsInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid settings"})
		return
	}

	seen := map[uuid.UUID]bool{}
	ids := make([]uuid.UUID, 0, len(in.StoreIDs))
	for _, id := range in.StoreIDs {
		if id != uuid.Nil && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) > 0 {
		var count int64
		utils.DB.Model(&models.Store{}).Where("id IN ?", ids).Count(&count)
		if int(count) != len(ids) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "One or more selected stores no longer exist"})
			return
		}
	}
	if in.DefaultStoreID != nil && !seen[*in.DefaultStoreID] {
		c.JSON(http.StatusBadRequest, gin.H{"error": "The default store must be one of the stores in the app"})
		return
	}
	if in.IsEnabled && len(ids) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Add at least one store before enabling the app"})
		return
	}
	if in.DefaultStoreID == nil && len(ids) > 0 {
		first := ids[0]
		in.DefaultStoreID = &first
	}

	var saved models.ShopAppSettings
	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		s, err := getOrCreateShopAppSettings(tx)
		if err != nil {
			return err
		}
		s.IsEnabled = in.IsEnabled
		s.AllowStoreSwitch = in.AllowStoreSwitch
		s.DefaultStoreID = in.DefaultStoreID
		s.UnavailableMessage = truncate(strings.TrimSpace(in.UnavailableMessage), 500)
		if err := tx.Save(&s).Error; err != nil {
			return err
		}
		if err := tx.Where("1 = 1").Delete(&models.ShopAppStore{}).Error; err != nil {
			return err
		}
		for i, id := range ids {
			if err := tx.Create(&models.ShopAppStore{ID: uuid.New(), StoreID: id, SortOrder: i}).Error; err != nil {
				return err
			}
		}
		saved = s
		return nil
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save app settings"})
		return
	}
	stores, _ := loadShopAppStores(utils.DB)
	c.JSON(http.StatusOK, gin.H{"settings": saved, "stores": stores})
}

// GetPublicShopAppConfig is read by the buyer app at launch (no auth). It
// lists only stores buyers can order from right now: in the app, active,
// with their B2B shop switched on. Without store switching, only the default
// store is returned.
func GetPublicShopAppConfig(c *gin.Context) {
	settings, err := getOrCreateShopAppSettings(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load app configuration"})
		return
	}
	message := firstNonEmpty(settings.UnavailableMessage, defaultShopAppUnavailableMessage)
	if !settings.IsEnabled {
		c.JSON(http.StatusOK, gin.H{"enabled": false, "message": message, "allow_store_switch": false, "stores": []gin.H{}})
		return
	}
	all, err := loadShopAppStores(utils.DB)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load app configuration"})
		return
	}

	var available []shopAppStore
	for _, s := range all {
		if s.Available {
			available = append(available, s)
		}
	}
	defaultIdx := 0
	for i, s := range available {
		if settings.DefaultStoreID != nil && s.StoreID == *settings.DefaultStoreID {
			defaultIdx = i
		}
	}
	if !settings.AllowStoreSwitch && len(available) > 0 {
		available = available[defaultIdx : defaultIdx+1]
		defaultIdx = 0
	}

	out := make([]gin.H, 0, len(available))
	for _, s := range available {
		out = append(out, gin.H{"slug": s.ShopSlug, "name": s.ShopName, "logo_url": s.LogoURL, "location": s.Location})
	}
	res := gin.H{
		"enabled":            len(out) > 0,
		"message":            message,
		"allow_store_switch": settings.AllowStoreSwitch && len(out) > 1,
		"stores":             out,
	}
	if len(out) > 0 {
		res["default_slug"] = out[defaultIdx]["slug"]
	}
	c.JSON(http.StatusOK, res)
}
