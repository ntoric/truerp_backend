package controllers

import (
	"testing"
	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func seedBankAccount(t *testing.T, db *gorm.DB, userID uuid.UUID, name string, primary bool) models.BankAccount {
	t.Helper()
	acc := models.BankAccount{ID: uuid.New(), UserID: userID, AccountName: name, IsActive: true, IsPrimary: primary}
	if err := db.Create(&acc).Error; err != nil {
		t.Fatalf("create account %s: %v", name, err)
	}
	return acc
}

func setPrimaryRequest(t *testing.T, userID, id uuid.UUID) int {
	t.Helper()
	c, rec := postJSONContext("PUT", "/cash-bank/accounts/"+id.String()+"/set-primary", nil)
	c.Params = gin.Params{{Key: "id", Value: id.String()}}
	c.Set("user_id", userID)
	SetPrimaryBankAccount(c)
	return rec.Code
}

func primaryIDs(t *testing.T, db *gorm.DB, userID uuid.UUID, unscoped bool) []uuid.UUID {
	t.Helper()
	q := db.Model(&models.BankAccount{})
	if unscoped {
		q = q.Unscoped()
	}
	var ids []uuid.UUID
	if err := q.Where("user_id = ? AND is_primary = ?", userID, true).Pluck("id", &ids).Error; err != nil {
		t.Fatalf("load primaries: %v", err)
	}
	return ids
}

func TestSetPrimaryBankAccountUnmarksPreviousPrimary(t *testing.T) {
	db := openPaymentCashLedgerTestDB(t)
	userID := uuid.New()
	other := uuid.New()
	ashraf := seedBankAccount(t, db, userID, "ASHRAF", true)
	shanikka := seedBankAccount(t, db, userID, "SHANIKKA", false)
	otherStore := seedBankAccount(t, db, other, "Other store", true)

	if code := setPrimaryRequest(t, userID, shanikka.ID); code != 200 {
		t.Fatalf("set primary = %d", code)
	}
	if ids := primaryIDs(t, db, userID, true); len(ids) != 1 || ids[0] != shanikka.ID {
		t.Fatalf("primaries after switch = %v, want only %s (was %s)", ids, shanikka.ID, ashraf.ID)
	}
	if ids := primaryIDs(t, db, other, true); len(ids) != 1 || ids[0] != otherStore.ID {
		t.Fatalf("another store's primary changed: %v", ids)
	}
}

func TestSetPrimaryBankAccountClearsDeletedFormerPrimary(t *testing.T) {
	db := openPaymentCashLedgerTestDB(t)
	userID := uuid.New()
	old := seedBankAccount(t, db, userID, "Old", true)
	// Deleted before the fix: soft-deleted but still flagged primary.
	if err := db.Delete(&old).Error; err != nil {
		t.Fatal(err)
	}
	current := seedBankAccount(t, db, userID, "Current", false)

	if code := setPrimaryRequest(t, userID, current.ID); code != 200 {
		t.Fatalf("set primary = %d", code)
	}
	if ids := primaryIDs(t, db, userID, true); len(ids) != 1 || ids[0] != current.ID {
		t.Fatalf("primaries incl. deleted = %v, want only %s", ids, current.ID)
	}
}

func TestDeleteBankAccountClearsPrimaryFlag(t *testing.T) {
	db := openPaymentCashLedgerTestDB(t)
	userID := uuid.New()
	acc := seedBankAccount(t, db, userID, "Primary", true)

	c, rec := deleteContext("/cash-bank/accounts/"+acc.ID.String(), acc.ID.String())
	c.Set("user_id", userID)
	DeleteBankAccount(c)
	if rec.Code != 200 {
		t.Fatalf("delete = %d: %s", rec.Code, rec.Body.String())
	}
	if ids := primaryIDs(t, db, userID, true); len(ids) != 0 {
		t.Fatalf("deleted account still primary: %v", ids)
	}
}
