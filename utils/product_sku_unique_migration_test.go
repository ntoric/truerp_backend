package utils

import (
	"testing"
	"truerp/models"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// A deleted product's SKU must be reusable, while two live products still
// cannot share one. Starts from the legacy global unique index to cover the
// upgrade path.
func TestMigrateProductSKUUniqueLiveAllowsReuseAfterDelete(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&models.Product{}, &models.ProductVariant{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	if err := db.Exec(`CREATE UNIQUE INDEX idx_products_sku ON products(sku)`).Error; err != nil {
		t.Fatalf("create legacy index: %v", err)
	}
	if err := db.Exec(`CREATE UNIQUE INDEX idx_product_variants_variant_sku ON product_variants(variant_sku)`).Error; err != nil {
		t.Fatalf("create legacy variant index: %v", err)
	}

	migrateProductSKUUniqueLive(db)

	userID := uuid.New()
	newProduct := func() models.Product {
		return models.Product{ID: uuid.New(), UserID: userID, Name: "Apple", SKU: "APPLE", ItemCode: "A1"}
	}

	first := newProduct()
	if err := db.Create(&first).Error; err != nil {
		t.Fatalf("create first: %v", err)
	}
	dup := newProduct()
	if err := db.Create(&dup).Error; err == nil {
		t.Fatalf("expected duplicate live SKU to fail")
	}
	if err := db.Delete(&first).Error; err != nil {
		t.Fatalf("delete first: %v", err)
	}
	again := newProduct()
	if err := db.Create(&again).Error; err != nil {
		t.Fatalf("recreate after delete: %v", err)
	}

	v1 := models.ProductVariant{ID: uuid.New(), ProductID: again.ID, UserID: userID, VariantName: "Red", VariantSKU: "APPLE-RED"}
	if err := db.Create(&v1).Error; err != nil {
		t.Fatalf("create variant: %v", err)
	}
	db.Delete(&v1)
	v2 := models.ProductVariant{ID: uuid.New(), ProductID: again.ID, UserID: userID, VariantName: "Red", VariantSKU: "APPLE-RED"}
	if err := db.Create(&v2).Error; err != nil {
		t.Fatalf("recreate variant after delete: %v", err)
	}
}
