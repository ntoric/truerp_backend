package controllers

import (
	"encoding/json"
	"testing"
	"time"
	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Regression tests for purchase bills saved through the create form, which
// autosaves a draft (POST, then PUTs) before the final save. Drafts must not
// move money, and the final save must post the payment to the chosen bank.

type draftBillFixture struct {
	db       *gorm.DB
	userID   uuid.UUID
	party    models.Party
	bank     models.BankAccount
	clientID uuid.UUID
}

func newDraftBillFixture(t *testing.T) draftBillFixture {
	t.Helper()
	db := openPaymentCashLedgerTestDB(t)
	if err := db.AutoMigrate(&models.PurchaseBillItem{}, &models.StockEntry{}, &models.Warehouse{}, &models.Product{}, &models.InventoryStock{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	userID := uuid.New()
	bank := models.BankAccount{ID: uuid.New(), UserID: userID, AccountName: "ASHRAF", IsActive: true}
	if err := db.Create(&bank).Error; err != nil {
		t.Fatalf("create bank: %v", err)
	}
	return draftBillFixture{db: db, userID: userID, party: seedCashLedgerVendor(t, db, userID), bank: bank, clientID: uuid.New()}
}

// body mirrors the web form payload: the default Cash tender while the bill
// is being typed, then UPI from the chosen bank account.
func (f draftBillFixture) body(status, mode string, total float64, withBank bool) map[string]interface{} {
	var bank interface{}
	if withBank {
		bank = f.bank.ID.String()
	}
	return map[string]interface{}{
		"party_id":        f.party.ID.String(),
		"bill_number":     "PINV-DRAFT-1",
		"bill_date":       time.Now().UTC().Format(time.RFC3339),
		"total_amount":    total,
		"paid_amount":     total,
		"balance_due":     0,
		"payment_mode":    mode,
		"bank_account_id": bank,
		"payment_splits":  []map[string]interface{}{{"mode": mode, "amount": total, "bank_account_id": bank}},
		"status":          status,
		"client_bill_id":  f.clientID.String(),
		"items": []map[string]interface{}{
			{"description": "Dates", "quantity": 1, "unit_price": total, "tax_rate": 0},
		},
	}
}

func (f draftBillFixture) save(t *testing.T, id *uuid.UUID, body map[string]interface{}) (int, models.PurchaseBill) {
	t.Helper()
	method, path := "POST", "/purchase/bills"
	if id != nil {
		method, path = "PUT", "/purchase/bills/"+id.String()
	}
	c, rec := postJSONContext(method, path, body)
	c.Set("user_id", f.userID)
	c.Set("user_name", "tester")
	if id != nil {
		c.Params = gin.Params{{Key: "id", Value: id.String()}}
		UpdatePurchaseBill(c)
	} else {
		CreatePurchaseBill(c)
	}
	var bill models.PurchaseBill
	_ = json.Unmarshal(rec.Body.Bytes(), &bill)
	if rec.Code >= 300 {
		t.Fatalf("%s %s = %d: %s", method, path, rec.Code, rec.Body.String())
	}
	return rec.Code, bill
}

func (f draftBillFixture) assertMoney(t *testing.T, step string, wantBank, wantCash float64, wantPaymentOuts int64) {
	t.Helper()
	bankID := f.bank.ID
	if got := sumSignedCashMovements(f.db, f.userID, &bankID, ""); got != wantBank {
		t.Fatalf("%s: bank movement = %.2f, want %.2f", step, got, wantBank)
	}
	if got := sumSignedCashMovements(f.db, f.userID, nil, ""); got != wantCash {
		t.Fatalf("%s: cash movement = %.2f, want %.2f", step, got, wantCash)
	}
	var n int64
	f.db.Model(&models.PaymentOut{}).Where("user_id = ?", f.userID).Count(&n)
	if n != wantPaymentOuts {
		t.Fatalf("%s: payment outs = %d, want %d", step, n, wantPaymentOuts)
	}
}

func TestPurchaseDraftAutosaveMovesNoMoneyUntilFinalSave(t *testing.T) {
	f := newDraftBillFixture(t)

	_, draft := f.save(t, nil, f.body("draft", "cash", 500, false))
	f.assertMoney(t, "draft POST", 0, 0, 0)

	// Autosaves while lines are added: still the default Cash tender.
	f.save(t, &draft.ID, f.body("draft", "cash", 800, false))
	f.save(t, &draft.ID, f.body("draft", "cash", 1000, false))
	f.assertMoney(t, "draft autosave PUTs", 0, 0, 0)

	// The user picks UPI from the bank and saves.
	_, saved := f.save(t, &draft.ID, f.body("paid", "upi", 1000, true))
	if saved.Status != "paid" {
		t.Fatalf("status = %q, want paid", saved.Status)
	}
	f.assertMoney(t, "final PUT", -1000, 0, 1)

	var party models.Party
	f.db.First(&party, "id = ?", f.party.ID)
	if party.Balance != 0 {
		t.Fatalf("party balance = %.2f, want 0 for a fully paid bill", party.Balance)
	}
}

func TestPurchaseBillBackToDraftReversesPayment(t *testing.T) {
	f := newDraftBillFixture(t)
	_, bill := f.save(t, nil, f.body("paid", "upi", 1000, true))
	f.assertMoney(t, "paid POST", -1000, 0, 1)

	f.save(t, &bill.ID, f.body("draft", "upi", 1000, true))
	f.assertMoney(t, "back to draft", 0, 0, 0)
}

func TestPurchaseFinalPOSTMatchingDraftAppliesSave(t *testing.T) {
	f := newDraftBillFixture(t)
	// The draft POST landed but its response was lost, so the form saves
	// with POST again using the same client_bill_id.
	_, draft := f.save(t, nil, f.body("draft", "cash", 1000, false))

	_, saved := f.save(t, nil, f.body("paid", "upi", 1000, true))
	if saved.ID != draft.ID {
		t.Fatalf("final POST created bill %s, want the draft %s updated", saved.ID, draft.ID)
	}
	if saved.Status != "paid" {
		t.Fatalf("status = %q, want paid", saved.Status)
	}
	f.assertMoney(t, "final POST", -1000, 0, 1)

	// A plain retry of the final save is still idempotent.
	f.save(t, nil, f.body("paid", "upi", 1000, true))
	f.assertMoney(t, "retried POST", -1000, 0, 1)
	var n int64
	f.db.Model(&models.PurchaseBill{}).Where("user_id = ?", f.userID).Count(&n)
	if n != 1 {
		t.Fatalf("bills = %d, want 1", n)
	}
}
