package utils

import (
	"context"
	"strings"
	"testing"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

type catalogTestProduct struct {
	ID     uuid.UUID `gorm:"type:uuid;primaryKey"`
	UserID uuid.UUID `gorm:"type:uuid"`
	Name   string
}

func (catalogTestProduct) TableName() string { return "products" }

type catalogTestParty struct {
	ID     uuid.UUID `gorm:"type:uuid;primaryKey"`
	UserID uuid.UUID `gorm:"type:uuid"`
}

func (catalogTestParty) TableName() string { return "parties" }

func setupCatalogVersionDB(t *testing.T) *gorm.DB {
	t.Helper()
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory"), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&catalogTestProduct{}, &catalogTestParty{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	RegisterCatalogVersionHooks(db)
	t.Cleanup(UseInMemoryCatalogVersions())
	return db
}

func versionOf(t *testing.T, userID uuid.UUID) string {
	t.Helper()
	v, ok := CatalogVersion(context.Background(), userID)
	if !ok {
		t.Fatal("CatalogVersion unavailable")
	}
	return v
}

func TestCatalogVersionDisabledWithoutStore(t *testing.T) {
	restore := UseInMemoryCatalogVersions()
	setCatalogVersionStore(nil)
	defer restore()
	if _, ok := CatalogVersion(context.Background(), uuid.New()); ok {
		t.Fatal("CatalogVersion must be unavailable without Redis")
	}
}

func TestCatalogVersionStableWithoutWrites(t *testing.T) {
	setupCatalogVersionDB(t)
	user := uuid.New()
	if a, b := versionOf(t, user), versionOf(t, user); a != b {
		t.Fatalf("version changed without a write: %s -> %s", a, b)
	}
}

func TestCatalogWritesInvalidateOnlyTheirStore(t *testing.T) {
	db := setupCatalogVersionDB(t)
	owner, other := uuid.New(), uuid.New()
	product := catalogTestProduct{ID: uuid.New(), UserID: owner, Name: "Dates"}

	steps := []struct {
		name  string
		write func() error
	}{
		{"create", func() error { return db.Create(&product).Error }},
		{"save loaded row", func() error { return db.Model(&product).Update("name", "Ajwa dates").Error }},
		{"update by user_id condition", func() error {
			return db.Model(&catalogTestProduct{}).Where("user_id = ? AND id = ?", owner, product.ID).Update("name", "Medjool").Error
		}},
		{"delete by user_id condition", func() error {
			return db.Where("user_id = ? AND id = ?", owner, product.ID).Delete(&catalogTestProduct{}).Error
		}},
	}
	for _, step := range steps {
		t.Run(step.name, func(t *testing.T) {
			ownerBefore, otherBefore := versionOf(t, owner), versionOf(t, other)
			if err := step.write(); err != nil {
				t.Fatal(err)
			}
			if versionOf(t, owner) == ownerBefore {
				t.Fatal("owner's catalog version was not invalidated")
			}
			if versionOf(t, other) != otherBefore {
				t.Fatal("another store's catalog version changed")
			}
		})
	}
}

func TestCatalogWriteWithUnknownStoreInvalidatesAll(t *testing.T) {
	db := setupCatalogVersionDB(t)
	a, b := uuid.New(), uuid.New()
	aBefore, bBefore := versionOf(t, a), versionOf(t, b)
	if err := db.Exec(`UPDATE products SET name = name || '' WHERE name = ?`, "x").Error; err != nil {
		t.Fatal(err)
	}
	if versionOf(t, a) == aBefore || versionOf(t, b) == bBefore {
		t.Fatal("a raw write to products must invalidate every store")
	}
}

func TestNonCatalogWritesKeepVersions(t *testing.T) {
	db := setupCatalogVersionDB(t)
	user := uuid.New()
	before := versionOf(t, user)
	if err := db.Create(&catalogTestParty{ID: uuid.New(), UserID: user}).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Exec(`UPDATE parties SET user_id = user_id`).Error; err != nil {
		t.Fatal(err)
	}
	if versionOf(t, user) != before {
		t.Fatal("writes to other tables must not invalidate the catalog")
	}
}

func TestRawCatalogWriteDetection(t *testing.T) {
	cases := map[string]bool{
		`UPDATE products SET gst_enabled = false WHERE tax_rate <= 0`: true,
		`update "inventory_stocks" set available_qty = 0`:             true,
		`INSERT INTO products (id) VALUES (?)`:                        true,
		`DELETE FROM public.products WHERE id = ?`:                    true,
		`SELECT * FROM products`:                                      false,
		`UPDATE product_units SET name = ?`:                           false,
		`UPDATE invoices SET notes = 'products'`:                      false,
	}
	for sql, want := range cases {
		if got := rawCatalogWrite.MatchString(sql); got != want {
			t.Errorf("%q: got %v, want %v", sql, got, want)
		}
	}
}

func TestRedisURLErrorsAreRedacted(t *testing.T) {
	for _, raw := range []string{
		"redis://:s3cretPW@ho st:6379/0",
		"redis://admin:s3cretPW@host:6379/x",
	} {
		msg := redactURLSecret(`parse "`+raw+`": invalid character " " in host name`, raw)
		if strings.Contains(msg, "s3cretPW") {
			t.Errorf("password leaked: %s", msg)
		}
	}
}
