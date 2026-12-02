package controllers

import (
	"testing"
	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func cancelBillRequest(t *testing.T, userID, billID uuid.UUID, reason string) int {
	t.Helper()
	c, rec := postJSONContext("POST", "/purchase/bills/"+billID.String()+"/cancel", map[string]interface{}{"reason": reason})
	c.Params = gin.Params{{Key: "id", Value: billID.String()}}
	c.Set("user_id", userID)
	c.Set("user_name", "tester")
	CancelPurchaseBill(c)
	return rec.Code
}

func migrateCancelBillTables(t *testing.T, db *gorm.DB) {
	t.Helper()
	if err := db.AutoMigrate(&models.StockEntry{}, &models.PurchaseReturn{}, &models.DebitNote{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
}

func TestCancelPurchaseBillReversesPaymentsAndPayable(t *testing.T) {
	db := openPaymentCashLedgerTestDB(t)
	migrateCancelBillTables(t, db)
	userID := uuid.New()
	party := seedCashLedgerVendor(t, db, userID)
	bill := seedUnpaidBill(t, db, userID, party.ID, 1000)
	// The seeded bill skips the create flow, so book its payable by hand.
	if err := db.Model(&party).Update("balance", -1000).Error; err != nil {
		t.Fatal(err)
	}

	if rec, _ := postPaymentOutForBill(t, userID, party.ID, bill.ID, 400); rec.Code != 201 {
		t.Fatalf("payment status = %d: %s", rec.Code, rec.Body.String())
	}

	if code := cancelBillRequest(t, userID, bill.ID, ""); code != 400 {
		t.Fatalf("cancel without reason = %d, want 400", code)
	}
	if code := cancelBillRequest(t, userID, bill.ID, "Wrong vendor"); code != 200 {
		t.Fatalf("cancel = %d, want 200", code)
	}

	got := reloadBill(t, db, bill.ID)
	if got.Status != "cancelled" || got.PaidAmount != 0 || got.BalanceDue != 0 {
		t.Fatalf("bill after cancel: status=%s paid=%.2f due=%.2f", got.Status, got.PaidAmount, got.BalanceDue)
	}
	if got.CancelReason != "Wrong vendor" || got.CancelledBy != "tester" || got.CancelledAt == nil {
		t.Fatalf("cancel stamp missing: %+v", got)
	}

	var po models.PaymentOut
	if err := db.Where("purchase_bill_id = ?", bill.ID).First(&po).Error; err != nil {
		t.Fatalf("payment out should be kept: %v", err)
	}
	if po.Status != "cancelled" {
		t.Fatalf("payment out status = %q, want cancelled", po.Status)
	}
	if cash := sumSignedCashMovements(db, userID, nil, ""); cash != 0 {
		t.Fatalf("cash after cancel = %.2f, want 0", cash)
	}

	var reloadedParty models.Party
	db.First(&reloadedParty, "id = ?", party.ID)
	if reloadedParty.Balance != 0 {
		t.Fatalf("party balance = %.2f, want 0", reloadedParty.Balance)
	}

	if code := cancelBillRequest(t, userID, bill.ID, "again"); code != 400 {
		t.Fatalf("second cancel = %d, want 400", code)
	}
	if rec, _ := postPaymentOutForBill(t, userID, party.ID, bill.ID, 100); rec.Code != 400 {
		t.Fatalf("payment on cancelled bill = %d, want 400", rec.Code)
	}
}

func TestCancelPurchaseBillBlockedByReturn(t *testing.T) {
	db := openPaymentCashLedgerTestDB(t)
	migrateCancelBillTables(t, db)
	userID := uuid.New()
	party := seedCashLedgerVendor(t, db, userID)
	bill := seedUnpaidBill(t, db, userID, party.ID, 500)
	pr := models.PurchaseReturn{ID: uuid.New(), UserID: userID, PartyID: party.ID, PurchaseBillID: bill.ID, ReturnNumber: "PR-1", Status: "processed"}
	if err := db.Create(&pr).Error; err != nil {
		t.Fatal(err)
	}

	if code := cancelBillRequest(t, userID, bill.ID, "dup"); code != 400 {
		t.Fatalf("cancel with return = %d, want 400", code)
	}
	if got := reloadBill(t, db, bill.ID); got.Status != "unpaid" {
		t.Fatalf("bill status = %s, want unpaid", got.Status)
	}
}
