package controllers

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// CancelSalesReturn marks a sales return as cancelled while keeping it on
// record. For a processed return it undoes everything processing did: the
// restocked goods come back out, refund payment outs are cancelled (restoring
// cash/bank), and for a credit-settled return the customer's credit is taken
// back, the credit applied to the invoice is removed and the credit note is
// cancelled. Cancellation is final.
func CancelSalesReturn(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := actorName(c)
	id := c.Param("id")

	reason, ok := paymentCancellationRequested(c)
	if !ok {
		return
	}

	var salesReturn models.SalesReturn
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&salesReturn).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Sales return not found"})
		return
	}
	if salesReturn.Status == "cancelled" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Sales return is already cancelled"})
		return
	}

	prevStatus := salesReturn.Status
	setSalesReturnRefund(&salesReturn)
	now := time.Now()
	paymentReason := fmt.Sprintf("Sales return %s cancelled: %s", salesReturn.ReturnNumber, reason)

	if err := utils.DB.Transaction(func(tx *gorm.DB) error {
		var creditNoteIDs []uuid.UUID
		if err := tx.Model(&models.CreditNote{}).
			Where("user_id = ? AND sales_return_id = ?", userID, salesReturn.ID).
			Pluck("id", &creditNoteIDs).Error; err != nil {
			return err
		}

		// Refunds paid out against the return (or its credit note) go first:
		// reversePaymentOutEffects reads the return's refund mode to decide
		// whether the party balance moved, so the return must still be live.
		paymentQuery := tx.Where("user_id = ? AND COALESCE(status, '') != ?", userID, "cancelled")
		if len(creditNoteIDs) > 0 {
			paymentQuery = paymentQuery.Where("sales_return_id = ? OR credit_note_id IN ?", salesReturn.ID, creditNoteIDs)
		} else {
			paymentQuery = paymentQuery.Where("sales_return_id = ?", salesReturn.ID)
		}
		var paymentOuts []models.PaymentOut
		if err := paymentQuery.Find(&paymentOuts).Error; err != nil {
			return err
		}
		if err := cancelPaymentOutsTx(tx, userID, paymentOuts, paymentReason, userName, now); err != nil {
			return err
		}

		if prevStatus == "processed" {
			if err := removeSalesReturnStockTx(tx, userID, salesReturn.ID); err != nil {
				return err
			}
			if salesReturn.RefundAmount > 0 && !refundSettlesInMoney(salesReturn.RefundMode) {
				if err := reverseSalesReturnCreditTx(tx, userID, &salesReturn, paymentReason, userName, now); err != nil {
					return err
				}
			}
		}

		if len(creditNoteIDs) > 0 {
			if err := tx.Model(&models.CreditNote{}).
				Where("user_id = ? AND id IN ? AND COALESCE(status, '') != ?", userID, creditNoteIDs, "cancelled").
				Updates(map[string]interface{}{
					"status":        "cancelled",
					"cancel_reason": paymentReason,
					"cancelled_at":  now,
					"cancelled_by":  userName,
				}).Error; err != nil {
				return err
			}
		}

		res := tx.Model(&models.SalesReturn{}).
			Where("user_id = ? AND id = ?", userID, salesReturn.ID).
			Updates(map[string]interface{}{
				"status":        "cancelled",
				"cancel_reason": reason,
				"cancelled_at":  now,
				"cancelled_by":  userName,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.New("sales return not updated")
		}
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to cancel sales return"})
		return
	}

	CreateAuditLog(
		userID,
		userName,
		"cancel",
		"sales_return",
		&salesReturn.ID,
		salesReturn.ReturnNumber,
		fmt.Sprintf("Cancelled sales return: %.2f - %s", salesReturn.RefundAmount, reason),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"amount":          salesReturn.Amount,
			"refund_amount":   salesReturn.RefundAmount,
			"refund_mode":     salesReturn.RefundMode,
			"previous_status": prevStatus,
			"cancel_reason":   reason,
		},
		"success",
		"",
	)

	var updated models.SalesReturn
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, salesReturn.ID).
		Preload("Party").Preload("Invoice").Preload("SettleInvoice").Preload("Items").
		First(&updated).Error; err != nil {
		c.JSON(http.StatusOK, gin.H{"message": "Sales return cancelled"})
		return
	}
	setSalesReturnRefund(&updated)
	c.JSON(http.StatusOK, updated)
}

// CancelPurchaseReturn marks a purchase return as cancelled while keeping it
// on record. For a processed return it undoes everything processing did: the
// stock entries are removed, a money refund's incoming cash/bank row is
// reversed, and for a credit-settled return the vendor payable is restored,
// the credit applied to the bill is taken back and the debit note is
// cancelled. Cancellation is final.
func CancelPurchaseReturn(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := actorName(c)
	id := c.Param("id")

	reason, ok := paymentCancellationRequested(c)
	if !ok {
		return
	}

	var purchaseReturn models.PurchaseReturn
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Items").First(&purchaseReturn).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Purchase return not found"})
		return
	}
	if purchaseReturn.Status == "cancelled" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Purchase return is already cancelled"})
		return
	}

	prevStatus := purchaseReturn.Status
	now := time.Now()
	noteReason := fmt.Sprintf("Purchase return %s cancelled: %s", purchaseReturn.ReturnNumber, reason)

	if err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if prevStatus == "processed" {
			if err := removePurchaseReturnStockTx(tx, userID, &purchaseReturn); err != nil {
				return err
			}
			if purchaseReturn.Amount > 0 {
				if refundSettlesInMoney(purchaseReturn.RefundMode) {
					if err := reversePurchaseReturnRefundTx(tx, userID, &purchaseReturn); err != nil {
						return err
					}
				} else if err := reversePurchaseReturnCreditTx(tx, userID, &purchaseReturn); err != nil {
					return err
				}
			}
		}

		if err := tx.Model(&models.DebitNote{}).
			Where("user_id = ? AND purchase_return_id = ? AND COALESCE(status, '') != ?", userID, purchaseReturn.ID, "cancelled").
			Updates(map[string]interface{}{
				"status":        "cancelled",
				"cancel_reason": noteReason,
				"cancelled_at":  now,
				"cancelled_by":  userName,
			}).Error; err != nil {
			return err
		}

		res := tx.Model(&models.PurchaseReturn{}).
			Where("user_id = ? AND id = ?", userID, purchaseReturn.ID).
			Updates(map[string]interface{}{
				"status":        "cancelled",
				"cancel_reason": reason,
				"cancelled_at":  now,
				"cancelled_by":  userName,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.New("purchase return not updated")
		}
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to cancel purchase return"})
		return
	}

	CreateAuditLog(
		userID,
		userName,
		"cancel",
		"purchase_return",
		&purchaseReturn.ID,
		purchaseReturn.ReturnNumber,
		fmt.Sprintf("Cancelled purchase return: %.2f - %s", purchaseReturn.Amount, reason),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"amount":          purchaseReturn.Amount,
			"refund_mode":     purchaseReturn.RefundMode,
			"previous_status": prevStatus,
			"cancel_reason":   reason,
		},
		"success",
		"",
	)

	var updated models.PurchaseReturn
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, purchaseReturn.ID).
		Preload("Party").Preload("PurchaseBill").Preload("Items").
		First(&updated).Error; err != nil {
		c.JSON(http.StatusOK, gin.H{"message": "Purchase return cancelled"})
		return
	}
	c.JSON(http.StatusOK, updated)
}

// cancelPaymentOutsTx reverses each payment out's cash/bank, GL and balance
// effects and keeps the row as cancelled.
func cancelPaymentOutsTx(tx *gorm.DB, userID uuid.UUID, paymentOuts []models.PaymentOut, reason, actor string, now time.Time) error {
	for i := range paymentOuts {
		po := paymentOuts[i]
		if err := reversePaymentOutEffects(tx, userID, &po); err != nil {
			return err
		}
		if err := tx.Model(&po).Updates(map[string]interface{}{
			"status":        "cancelled",
			"cancel_reason": reason,
			"cancelled_at":  now,
			"cancelled_by":  actor,
		}).Error; err != nil {
			return err
		}
	}
	return nil
}

// removeSalesReturnStockTx takes back out the stock a processed sales return
// put on hand and removes its stock entries.
func removeSalesReturnStockTx(tx *gorm.DB, userID, returnID uuid.UUID) error {
	var entries []models.StockEntry
	if err := tx.Where("user_id = ? AND reference_id = ? AND reference_type = ?", userID, returnID, "sales_return").
		Find(&entries).Error; err != nil {
		return err
	}
	for _, entry := range entries {
		if stockEntryIsApproved(entry.ApprovalStatus) && entry.ProductID != nil && *entry.ProductID != uuid.Nil && entry.OutletID != uuid.Nil {
			updateInventoryStock(userID, *entry.ProductID, entry.OutletID, "adjustment", -entry.Quantity, 0, entry.BatchNo, nil, nil, tx)
		}
		if err := tx.Delete(&entry).Error; err != nil {
			return err
		}
	}
	return nil
}

// reverseSalesReturnCreditTx undoes a credit-settled sales return: the
// customer's balance gets the credit back and every credit-note payment the
// return applied to an invoice is cancelled, reopening that invoice's
// outstanding amount. Those payments moved no cash and no party balance, so
// only the invoice side is reversed for them.
func reverseSalesReturnCreditTx(tx *gorm.DB, userID uuid.UUID, salesReturn *models.SalesReturn, reason, actor string, now time.Time) error {
	if err := adjustPartyBalance(tx, userID, salesReturn.PartyID, salesReturn.RefundAmount); err != nil {
		return err
	}

	suffix := "applied from sales return " + salesReturn.ReturnNumber
	var payments []models.Payment
	if err := tx.Where(
		"user_id = ? AND party_id = ? AND mode = ? AND COALESCE(status, '') != ? AND (notes = ? OR notes LIKE ?)",
		userID, salesReturn.PartyID, "credit_note", "cancelled", "Credit note "+suffix, "Credit note % "+suffix,
	).Find(&payments).Error; err != nil {
		return err
	}
	for i := range payments {
		p := payments[i]
		if p.InvoiceID != nil {
			var invoice models.Invoice
			if err := tx.Where("user_id = ? AND id = ?", userID, *p.InvoiceID).First(&invoice).Error; err == nil {
				newPaid := math.Max(invoice.AmountPaid-p.AmountReceived, 0)
				if err := tx.Model(&invoice).Updates(map[string]interface{}{
					"amount_paid": newPaid,
					"status":      invoiceStatusForPaidAmount(invoice, newPaid),
				}).Error; err != nil {
					return err
				}
			}
		}
		if err := tx.Model(&p).Updates(map[string]interface{}{
			"status":        "cancelled",
			"cancel_reason": reason,
			"cancelled_at":  now,
			"cancelled_by":  actor,
		}).Error; err != nil {
			return err
		}
	}
	return nil
}

// removePurchaseReturnStockTx removes the stock entries a processed purchase
// return wrote, putting back any stock they took off hand. Returns processed
// before entries carried a reference are matched by their item lines.
func removePurchaseReturnStockTx(tx *gorm.DB, userID uuid.UUID, purchaseReturn *models.PurchaseReturn) error {
	var entries []models.StockEntry
	if err := tx.Where("user_id = ? AND reference_id = ? AND reference_type = ?", userID, purchaseReturn.ID, "purchase_return").
		Find(&entries).Error; err != nil {
		return err
	}
	if len(entries) == 0 {
		for _, item := range purchaseReturn.Items {
			var legacy models.StockEntry
			err := tx.Where(
				"user_id = ? AND entry_type = ? AND product_id IS NULL AND COALESCE(reference_type, '') = '' AND item_name = ? AND quantity = ? AND entry_date = ?",
				userID, "return", item.Description, -item.Quantity, purchaseReturn.Date,
			).First(&legacy).Error
			if err == nil {
				entries = append(entries, legacy)
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return err
			}
		}
	}
	for _, entry := range entries {
		if stockEntryIsApproved(entry.ApprovalStatus) && entry.ProductID != nil && *entry.ProductID != uuid.Nil && entry.OutletID != uuid.Nil {
			updateInventoryStock(userID, *entry.ProductID, entry.OutletID, "adjustment", -entry.Quantity, 0, entry.BatchNo, nil, nil, tx)
		}
		if err := tx.Delete(&entry).Error; err != nil {
			return err
		}
	}
	return nil
}

// reversePurchaseReturnRefundTx reverses the incoming cash/bank row a
// money-settled purchase return recorded.
func reversePurchaseReturnRefundTx(tx *gorm.DB, userID uuid.UUID, purchaseReturn *models.PurchaseReturn) error {
	var txns []models.CashTransaction
	if err := tx.Where(
		"user_id = ? AND transaction_type = ? AND is_linked = ? AND reference = ? AND description = ?",
		userID, "add", true, purchaseReturn.ReturnNumber, fmt.Sprintf("Purchase return %s refund", purchaseReturn.ReturnNumber),
	).Find(&txns).Error; err != nil {
		return err
	}
	for _, txn := range txns {
		if err := reverseCashAddTransaction(tx, userID, txn); err != nil {
			return err
		}
	}
	return nil
}

// reversePurchaseReturnCreditTx undoes a credit-settled purchase return: the
// vendor payable comes back and the share applied to the linked bill is taken
// off its paid amount.
func reversePurchaseReturnCreditTx(tx *gorm.DB, userID uuid.UUID, purchaseReturn *models.PurchaseReturn) error {
	if err := adjustPartyBalance(tx, userID, purchaseReturn.PartyID, -purchaseReturn.Amount); err != nil {
		return err
	}
	if purchaseReturn.PurchaseBillID == uuid.Nil {
		return nil
	}
	var bill models.PurchaseBill
	if err := tx.Where("user_id = ? AND id = ?", userID, purchaseReturn.PurchaseBillID).First(&bill).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}

	var covered float64
	if purchaseReturn.BillSettledAmount != nil {
		covered = *purchaseReturn.BillSettledAmount
	} else {
		// Older returns didn't record the settled share. Estimate it as the
		// part of the bill's paid amount not explained by live payments.
		var paidByPayments float64
		tx.Model(&models.PaymentOut{}).
			Where("user_id = ? AND purchase_bill_id = ? AND COALESCE(status, '') != ?", userID, bill.ID, "cancelled").
			Select("COALESCE(SUM(amount_paid - payment_out_discount), 0)").Scan(&paidByPayments)
		covered = math.Min(purchaseReturn.Amount, math.Max(bill.PaidAmount-paidByPayments, 0))
	}
	if covered <= 0 {
		return nil
	}

	newPaid := math.Max(bill.PaidAmount-covered, 0)
	status := "unpaid"
	if bill.TotalAmount > 0 && newPaid+0.01 >= bill.TotalAmount {
		status = "paid"
	} else if newPaid > 0 {
		status = "partial"
	}
	return tx.Model(&bill).Updates(map[string]interface{}{
		"paid_amount": newPaid,
		"balance_due": math.Max(bill.TotalAmount-newPaid, 0),
		"status":      status,
	}).Error
}
