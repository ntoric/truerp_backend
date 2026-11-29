package controllers

import (
	"encoding/json"
	"net/http"
	"testing"
	"truerp/models"
	"truerp/utils"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type shopAppFixture struct {
	acme, beta, noShop, inactive models.Store
}

func setupShopAppTest(t *testing.T) *shopAppFixture {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file::memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&models.Store{}, &models.Business{}, &models.B2BShopSettings{}, &models.ShopAppSettings{}, &models.ShopAppStore{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	prev := utils.DB
	utils.DB = db
	t.Cleanup(func() { utils.DB = prev })

	store := func(name, code string, active bool) models.Store {
		s := models.Store{ID: uuid.New(), Name: name, Code: code, OwnerUserID: uuid.New(), IsActive: true}
		mustCreate(t, db, &s)
		if !active { // gorm skips false on create because of the default tag
			db.Model(&s).Update("is_active", false)
			s.IsActive = false
		}
		return s
	}
	f := &shopAppFixture{
		acme:     store("Acme Store", "ACME", true),
		beta:     store("Beta Store", "BETA", true),
		noShop:   store("No Shop Store", "NOSHOP", true),
		inactive: store("Closed Store", "CLOSED", false),
	}
	mustCreate(t, db,
		&models.Business{ID: uuid.New(), UserID: f.acme.OwnerUserID, Name: "Acme Wholesale", City: "Pune", State: "Maharashtra", LogoURL: "https://x/logo.png"},
		&models.B2BShopSettings{ID: uuid.New(), UserID: f.acme.OwnerUserID, IsEnabled: true, Slug: "acme"},
		&models.B2BShopSettings{ID: uuid.New(), UserID: f.beta.OwnerUserID, IsEnabled: true, Slug: "beta", ShopName: "Beta Traders"},
		&models.B2BShopSettings{ID: uuid.New(), UserID: f.inactive.OwnerUserID, IsEnabled: true, Slug: "closed"},
	)
	return f
}

func putShopApp(t *testing.T, in shopAppSettingsInput) (int, map[string]any) {
	t.Helper()
	c, rec := b2bRequest(http.MethodPut, "/api/v1/shop-app/settings", in, nil)
	UpdateShopAppSettings(c)
	var out map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

type publicConfig struct {
	Enabled          bool   `json:"enabled"`
	Message          string `json:"message"`
	AllowStoreSwitch bool   `json:"allow_store_switch"`
	DefaultSlug      string `json:"default_slug"`
	Stores           []struct {
		Slug, Name, Location string
		LogoURL              string `json:"logo_url"`
	} `json:"stores"`
}

func getConfig(t *testing.T) publicConfig {
	t.Helper()
	c, rec := b2bRequest(http.MethodGet, "/api/v1/shop-app/config", nil, nil)
	GetPublicShopAppConfig(c)
	if rec.Code != http.StatusOK {
		t.Fatalf("config status %d: %s", rec.Code, rec.Body.String())
	}
	var cfg publicConfig
	if err := json.Unmarshal(rec.Body.Bytes(), &cfg); err != nil {
		t.Fatalf("decode: %v", err)
	}
	return cfg
}

func TestShopAppDisabledByDefault(t *testing.T) {
	setupShopAppTest(t)
	cfg := getConfig(t)
	if cfg.Enabled || len(cfg.Stores) != 0 || cfg.Message == "" {
		t.Fatalf("want disabled with a message, got %+v", cfg)
	}
}

func TestShopAppSettingsValidation(t *testing.T) {
	f := setupShopAppTest(t)
	if code, _ := putShopApp(t, shopAppSettingsInput{IsEnabled: true}); code != http.StatusBadRequest {
		t.Fatalf("enabling with no stores: want 400, got %d", code)
	}
	other := f.beta.ID
	if code, _ := putShopApp(t, shopAppSettingsInput{StoreIDs: []uuid.UUID{f.acme.ID}, DefaultStoreID: &other}); code != http.StatusBadRequest {
		t.Fatalf("default outside list: want 400, got %d", code)
	}
	if code, _ := putShopApp(t, shopAppSettingsInput{StoreIDs: []uuid.UUID{uuid.New()}}); code != http.StatusBadRequest {
		t.Fatalf("unknown store: want 400, got %d", code)
	}
}

func TestShopAppSingleStore(t *testing.T) {
	f := setupShopAppTest(t)
	def := f.beta.ID
	code, _ := putShopApp(t, shopAppSettingsInput{IsEnabled: true, StoreIDs: []uuid.UUID{f.acme.ID, f.beta.ID}, DefaultStoreID: &def})
	if code != http.StatusOK {
		t.Fatalf("save: %d", code)
	}
	cfg := getConfig(t)
	if !cfg.Enabled || cfg.AllowStoreSwitch || len(cfg.Stores) != 1 || cfg.DefaultSlug != "beta" || cfg.Stores[0].Name != "Beta Traders" {
		t.Fatalf("switching off should expose only the default store, got %+v", cfg)
	}
}

func TestShopAppMultiStoreFiltersUnavailable(t *testing.T) {
	f := setupShopAppTest(t)
	code, out := putShopApp(t, shopAppSettingsInput{
		IsEnabled: true, AllowStoreSwitch: true,
		StoreIDs: []uuid.UUID{f.noShop.ID, f.inactive.ID, f.beta.ID, f.acme.ID},
	})
	if code != http.StatusOK {
		t.Fatalf("save: %d %v", code, out)
	}
	cfg := getConfig(t)
	if !cfg.AllowStoreSwitch || len(cfg.Stores) != 2 {
		t.Fatalf("want beta and acme only, got %+v", cfg)
	}
	if cfg.Stores[0].Slug != "beta" || cfg.Stores[1].Slug != "acme" {
		t.Fatalf("order not kept: %+v", cfg.Stores)
	}
	if cfg.Stores[1].Location != "Pune, Maharashtra" || cfg.Stores[1].LogoURL == "" {
		t.Fatalf("branding missing: %+v", cfg.Stores[1])
	}
	// Default falls back to the first saved store (no shop) → first available.
	if cfg.DefaultSlug != "beta" {
		t.Fatalf("default slug: %q", cfg.DefaultSlug)
	}

	// Disabling a store's B2B shop drops it; one left means no switcher.
	utils.DB.Model(&models.B2BShopSettings{}).Where("slug = ?", "beta").Update("is_enabled", false)
	cfg = getConfig(t)
	if len(cfg.Stores) != 1 || cfg.AllowStoreSwitch || cfg.DefaultSlug != "acme" {
		t.Fatalf("after disabling beta: %+v", cfg)
	}

	// Admin view reports why stores aren't offered.
	c, rec := b2bRequest(http.MethodGet, "/api/v1/shop-app/settings", nil, nil)
	GetShopAppSettings(c)
	var admin struct {
		Stores []shopAppStore `json:"stores"`
	}
	_ = json.Unmarshal(rec.Body.Bytes(), &admin)
	if len(admin.Stores) != 4 || !admin.Stores[0].Included || admin.Stores[0].StoreID != f.noShop.ID || admin.Stores[0].Available {
		t.Fatalf("admin list: %+v", admin.Stores)
	}
}
