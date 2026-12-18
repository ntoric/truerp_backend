package controllers

import (
	"testing"
	"time"
	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func runReturnAction(t *testing.T, handler gin.HandlerFunc, path string, id, userID uuid.UUID, body interface{}) int {
	t.Helper()
	c, rec := createContext(path, body)
	c.Params = gin.Params{{Key: "id", Value: id.String()}}
	c.Set("user_id", userID)
	c.Set("user_name", "Tester")
	handler(c)
	return rec.Code
}

func processSalesReturnForTest(t *testing.T, sr models.SalesReturn, userID uuid.UUID) {
	t.Helper()
	c, rec := processContext("/sales-returns/"+sr.ID.String()+"/process", sr.ID.String())
	c.Set("user_id", userID)
	ProcessSalesReturn(c)
	if rec.Code != 200 {
		t.Fatalf("process status = %d: %s", rec.Code, rec.Body.String())
	}
}

func processPurchaseReturnForTest(t *testing.T, pr models.PurchaseReturn, userID uuid.UUID) {
	t.Helper()
	c, rec := processContext("/purchase-returns/"+pr.ID.String()+"/process", pr.ID.String())
	c.Set("user_id", userID)
	ProcessPurchaseReturn(c)
	if rec.Code != 200 {
		t.Fatalf("process status = %d: %s", rec.Code, rec.Body.String())
	}
}

func stockQty(t *testing.T, db *gorm.DB, userID, productID uuid.UUID) float64 {
	t.Helper()
	var total float64
	db.Model(&models.InventoryStock{}).Where("user_id = ? AND product_id = ?", userID, productID).
		Select("COALESCE(SUM(quantity), 0)").Scan(&total)
	return total
}

func TestCancelSalesReturnCreditReversesEverything(t *testing.T) {
	db := openReturnBalanceTestDB(t)
	userID := uuid.New()

	party := models.Party{ID: uuid.New(), UserID: userID, Name: "Customer", PartyType: "customer", Balance: 1000}
	product := models.Product{ID: uuid.New(), UserID: userID, Name: "Widget"}
	invoice := models.Invoice{ID: uuid.New(), UserID: userID, PartyID: party.ID, InvoiceNumber: "INV-0001", TotalAmount: 300, Status: "sent"}
	for _, row := range []interface{}{&party, &product, &invoice} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	sr := models.SalesReturn{
		ID: uuid.New(), UserID: userID, PartyID: party.ID, InvoiceID: invoice.ID,
		ReturnNumber: "SR-0001", Date: time.Now(), Amount: 300, Status: "draft", RefundMode: "credit_note",
		Items: []models.SalesReturnItem{{ID: uuid.New(), ProductID: &product.ID, Description: "Widget", Quantity: 2, UnitPrice: 150, Total: 300}},
	}
	if err := db.Create(&sr).Error; err != nil {
		t.Fatalf("create return: %v", err)
	}
	processSalesReturnForTest(t, sr, userID)
	if got := stockQty(t, db, userID, product.ID); got != 2 {
		t.Fatalf("stock after process = %v, want 2", got)
	}

	path := "/sales-returns/" + sr.ID.String() + "/cancel"
	if code := runReturnAction(t, CancelSalesReturn, path, sr.ID, userID, map[string]string{}); code != 400 {
		t.Fatalf("cancel without reason = %d, want 400", code)
	}
	if code := runReturnAction(t, CancelSalesReturn, path, sr.ID, userID, map[string]string{"reason": "Entered by mistake"}); code != 200 {
		t.Fatalf("cancel = %d, want 200", code)
	}

	if got := reloadPartyBalance(t, db, party.ID); got != 1000 {
		t.Fatalf("party balance = %.2f, want 1000", got)
	}
	var inv models.Invoice
	db.First(&inv, "id = ?", invoice.ID)
	if inv.AmountPaid != 0 || inv.Status == "partial" || inv.Status == "paid" {
		t.Fatalf("invoice = paid %.2f status %s, want unpaid", inv.AmountPaid, inv.Status)
	}
	if got := stockQty(t, db, userID, product.ID); got != 0 {
		t.Fatalf("stock after cancel = %v, want 0", got)
	}
	var entries int64
	db.Model(&models.StockEntry{}).Where("reference_id = ?", sr.ID).Count(&entries)
	if entries != 0 {
		t.Fatalf("stock entries = %d, want 0", entries)
	}
	var cn models.CreditNote
	db.Where("sales_return_id = ?", sr.ID).First(&cn)
	if cn.Status != "cancelled" {
		t.Fatalf("credit note status = %s, want cancelled", cn.Status)
	}
	var activeCreditPayments int64
	db.Model(&models.Payment{}).Where("invoice_id = ? AND mode = ? AND status != ?", invoice.ID, "credit_note", "cancelled").Count(&activeCreditPayments)
	if activeCreditPayments != 0 {
		t.Fatalf("active credit-note payments = %d, want 0", activeCreditPayments)
	}
	var reloaded models.SalesReturn
	db.First(&reloaded, "id = ?", sr.ID)
	if reloaded.Status != "cancelled" || reloaded.CancelReason != "Entered by mistake" || reloaded.CancelledBy != "Tester" || reloaded.CancelledAt == nil {
		t.Fatalf("return = %+v, want cancelled with reason", reloaded)
	}

	if code := runReturnAction(t, CancelSalesReturn, path, sr.ID, userID, map[string]string{"reason": "again"}); code != 400 {
		t.Fatalf("second cancel = %d, want 400", code)
	}
}

func TestCancelSalesReturnCashRefundCancelsPaymentOut(t *testing.T) {
	db := openReturnBalanceTestDB(t)
	userID := uuid.New()

	party := models.Party{ID: uuid.New(), UserID: userID, Name: "Customer", PartyType: "customer", Balance: 1000}
	if err := db.Create(&party).Error; err != nil {
		t.Fatalf("create party: %v", err)
	}
	sr := models.SalesReturn{
		ID: uuid.New(), UserID: userID, PartyID: party.ID,
		ReturnNumber: "SR-0002", Date: time.Now(), Amount: 300, Status: "draft", RefundMode: "cash",
		Items: []models.SalesReturnItem{{ID: uuid.New(), Description: "Widget", Quantity: 2, UnitPrice: 150, Total: 300}},
	}
	if err := db.Create(&sr).Error; err != nil {
		t.Fatalf("create return: %v", err)
	}
	processSalesReturnForTest(t, sr, userID)

	var cashBefore int64
	db.Model(&models.CashTransaction{}).Where("user_id = ?", userID).Count(&cashBefore)
	if cashBefore == 0 {
		t.Fatal("expected a cash transaction after processing")
	}

	if code := runReturnAction(t, CancelSalesReturn, "/sales-returns/x/cancel", sr.ID, userID, map[string]string{"reason": "Wrong customer"}); code != 200 {
		t.Fatalf("cancel = %d, want 200", code)
	}
	var po models.PaymentOut
	db.Where("sales_return_id = ?", sr.ID).First(&po)
	if po.Status != "cancelled" {
		t.Fatalf("payment out status = %q, want cancelled", po.Status)
	}
	var cashAfter int64
	db.Model(&models.CashTransaction{}).Where("user_id = ?", userID).Count(&cashAfter)
	if cashAfter != 0 {
		t.Fatalf("cash transactions = %d, want 0", cashAfter)
	}
	if got := reloadPartyBalance(t, db, party.ID); got != 1000 {
		t.Fatalf("party balance = %.2f, want 1000", got)
	}
}

func TestCancelPurchaseReturnCreditRestoresBillAndPayable(t *testing.T) {
	db := openReturnBalanceTestDB(t)
	userID := uuid.New()

	vendor := models.Party{ID: uuid.New(), UserID: userID, Name: "Vendor", PartyType: "vendor", Balance: -5000}
	bill := models.PurchaseBill{ID: uuid.New(), UserID: userID, PartyID: vendor.ID, BillNumber: "PB-0001", Status: "unpaid", TotalAmount: 5000, BalanceDue: 5000}
	for _, row := range []interface{}{&vendor, &bill} {
		if err := db.Create(row).Error; err != nil {
			t.Fatalf("seed: %v", err)
		}
	}
	pr := models.PurchaseReturn{
		ID: uuid.New(), UserID: userID, PartyID: vendor.ID, PurchaseBillID: bill.ID,
		ReturnNumber: "PR-0001", Date: time.Now(), Amount: 1200, Status: "draft", RefundMode: "credit_note",
		Items: []models.PurchaseReturnItem{{ID: uuid.New(), Description: "Raw material", Quantity: 10, UnitPrice: 120, Total: 1200}},
	}
	if err := db.Create(&pr).Error; err != nil {
		t.Fatalf("create return: %v", err)
	}
	processPurchaseReturnForTest(t, pr, userID)

	if code := runReturnAction(t, CancelPurchaseReturn, "/purchase-returns/x/cancel", pr.ID, userID, map[string]string{"reason": "Vendor refused"}); code != 200 {
		t.Fatalf("cancel = %d, want 200", code)
	}
	if got := reloadPartyBalance(t, db, vendor.ID); got != -5000 {
		t.Fatalf("vendor balance = %.2f, want -5000", got)
	}
	var reloadedBill models.PurchaseBill
	db.First(&reloadedBill, "id = ?", bill.ID)
	if reloadedBill.PaidAmount != 0 || reloadedBill.BalanceDue != 5000 || reloadedBill.Status != "unpaid" {
		t.Fatalf("bill = paid %.2f due %.2f status %s, want unpaid 5000", reloadedBill.PaidAmount, reloadedBill.BalanceDue, reloadedBill.Status)
	}
	var dn models.DebitNote
	db.Where("purchase_return_id = ?", pr.ID).First(&dn)
	if dn.Status != "cancelled" {
		t.Fatalf("debit note status = %s, want cancelled", dn.Status)
	}
	var entries int64
	db.Model(&models.StockEntry{}).Where("user_id = ?", userID).Count(&entries)
	if entries != 0 {
		t.Fatalf("stock entries = %d, want 0", entries)
	}
	var reloaded models.PurchaseReturn
	db.First(&reloaded, "id = ?", pr.ID)
	if reloaded.Status != "cancelled" || reloaded.CancelReason != "Vendor refused" {
		t.Fatalf("return = %+v, want cancelled", reloaded)
	}
}

func TestCancelPurchaseReturnCashRefundReversesCash(t *testing.T) {
	db := openReturnBalanceTestDB(t)
	userID := uuid.New()

	vendor := models.Party{ID: uuid.New(), UserID: userID, Name: "Vendor", PartyType: "vendor", Balance: -5000}
	if err := db.Create(&vendor).Error; err != nil {
		t.Fatalf("create vendor: %v", err)
	}
	pr := models.PurchaseReturn{
		ID: uuid.New(), UserID: userID, PartyID: vendor.ID,
		ReturnNumber: "PR-0002", Date: time.Now(), Amount: 1200, Status: "draft", RefundMode: "cash",
		Items: []models.PurchaseReturnItem{{ID: uuid.New(), Description: "Raw material", Quantity: 10, UnitPrice: 120, Total: 1200}},
	}
	if err := db.Create(&pr).Error; err != nil {
		t.Fatalf("create return: %v", err)
	}
	processPurchaseReturnForTest(t, pr, userID)

	if code := runReturnAction(t, CancelPurchaseReturn, "/purchase-returns/x/cancel", pr.ID, userID, map[string]string{"reason": "Duplicate"}); code != 200 {
		t.Fatalf("cancel = %d, want 200", code)
	}
	var cash int64
	db.Model(&models.CashTransaction{}).Where("user_id = ?", userID).Count(&cash)
	if cash != 0 {
		t.Fatalf("cash transactions = %d, want 0", cash)
	}
	if got := reloadPartyBalance(t, db, vendor.ID); got != -5000 {
		t.Fatalf("vendor balance = %.2f, want -5000", got)
	}
}

func TestCancelDraftReturnOnlyFlipsStatus(t *testing.T) {
	db := openReturnBalanceTestDB(t)
	userID := uuid.New()

	party := models.Party{ID: uuid.New(), UserID: userID, Name: "Customer", PartyType: "customer", Balance: 1000}
	if err := db.Create(&party).Error; err != nil {
		t.Fatalf("create party: %v", err)
	}
	sr := models.SalesReturn{ID: uuid.New(), UserID: userID, PartyID: party.ID, ReturnNumber: "SR-0003", Date: time.Now(), Amount: 300, Status: "draft", RefundMode: "credit_note"}
	if err := db.Create(&sr).Error; err != nil {
		t.Fatalf("create return: %v", err)
	}
	if code := runReturnAction(t, CancelSalesReturn, "/sales-returns/x/cancel", sr.ID, userID, map[string]string{"reason": "Not needed"}); code != 200 {
		t.Fatalf("cancel = %d, want 200", code)
	}
	if got := reloadPartyBalance(t, db, party.ID); got != 1000 {
		t.Fatalf("party balance = %.2f, want 1000", got)
	}
}
