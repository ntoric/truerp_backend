package utils

import (
	"testing"
	"truerp/models"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

func TestMigrateBankAccountSinglePrimaryKeepsOneAndBlocksSecond(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file:"+uuid.NewString()+"?mode=memory&cache=shared"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&models.BankAccount{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	userID := uuid.New()
	seed := func(name string, primary bool) models.BankAccount {
		acc := models.BankAccount{ID: uuid.New(), UserID: userID, AccountName: name, IsActive: true, IsPrimary: primary}
		if err := db.Create(&acc).Error; err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return acc
	}
	primaries := func() []uuid.UUID {
		var ids []uuid.UUID
		db.Unscoped().Model(&models.BankAccount{}).Where("user_id = ? AND is_primary = ?", userID, true).Pluck("id", &ids)
		return ids
	}

	older := seed("Older", true)
	newer := seed("Newer", true)
	db.Model(&older).UpdateColumn("updated_at", gorm.Expr("datetime('now', '-1 day')"))
	deleted := seed("Deleted", true)
	db.Delete(&deleted)

	migrateBankAccountSinglePrimary(db)

	if ids := primaries(); len(ids) != 1 || ids[0] != newer.ID {
		t.Fatalf("primaries after migration = %v, want only the most recently updated %s", ids, newer.ID)
	}
	if err := db.Model(&older).Update("is_primary", true).Error; err == nil {
		t.Fatal("unique index allowed a second live primary")
	}
	// Unmark-then-mark (what SetPrimaryBankAccount does) still works.
	if err := db.Model(&newer).Update("is_primary", false).Error; err != nil {
		t.Fatal(err)
	}
	if err := db.Model(&older).Update("is_primary", true).Error; err != nil {
		t.Fatalf("switching primary failed: %v", err)
	}
	// Running again on clean data is a no-op.
	migrateBankAccountSinglePrimary(db)
	if ids := primaries(); len(ids) != 1 || ids[0] != older.ID {
		t.Fatalf("re-run changed primaries: %v", ids)
	}
}
