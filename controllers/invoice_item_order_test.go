package controllers

import (
	"strings"
	"testing"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

// Items must come back in the order they were entered, for the app preview
// and for the thermal print alike.
func TestInvoiceItemsKeepEntryOrder(t *testing.T) {
	db, err := gorm.Open(sqlite.Open("file::memory:"), &gorm.Config{Logger: logger.Default.LogMode(logger.Silent)})
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	if err := db.AutoMigrate(&models.Party{}, &models.Invoice{}, &models.InvoiceItem{}, &models.Business{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	prev := utils.DB
	utils.DB = db
	t.Cleanup(func() { utils.DB = prev })

	userID := uuid.New()
	party := models.Party{ID: uuid.New(), UserID: userID, Name: "Walk-in", PartyType: "customer"}
	db.Create(&party)

	names := []string{"Zeta Soap", "Alpha Rice", "Mango Juice", "Beta Oil"}
	inv := models.Invoice{ID: uuid.New(), UserID: userID, InvoiceNumber: "INV-1", PartyID: party.ID, Date: time.Now(), Status: "paid"}
	for _, n := range names {
		inv.Items = append(inv.Items, models.InvoiceItem{ID: uuid.New(), Description: n, Quantity: 1, UnitPrice: 10, Total: 10})
	}
	if err := db.Create(&inv).Error; err != nil {
		t.Fatalf("create invoice: %v", err)
	}

	// Scramble physical row order: rewrite every item with the same
	// timestamp so only LineNo can restore the order.
	same := time.Now()
	db.Model(&models.InvoiceItem{}).Where("invoice_id = ?", inv.ID).Update("created_at", same)

	var loaded models.Invoice
	if err := db.Preload("Items", func(tx *gorm.DB) *gorm.DB { return tx.Order("description ASC") }).
		First(&loaded, "id = ?", inv.ID).Error; err != nil {
		t.Fatalf("load: %v", err)
	}
	for i, it := range loaded.Items {
		if it.Description != names[i] {
			t.Fatalf("item %d = %q, want %q", i, it.Description, names[i])
		}
	}

	content, _, _ := generateInvoiceThermal(userID, inv.ID, "80mm", nil)
	last := -1
	for _, n := range names {
		idx := strings.Index(content, n)
		if idx < 0 || idx < last {
			t.Fatalf("thermal print has %q out of order:\n%s", n, content)
		}
		last = idx
	}
}
