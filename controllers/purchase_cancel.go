package controllers

import (
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// CancelPurchaseBill marks a purchase bill as cancelled while keeping it on
// record. It undoes everything the bill did: stock entries are reversed,
// linked payment outs are cancelled (restoring cash/bank), the Dr Purchases /
// Cr AP journal is reversed and the payable comes off the vendor's balance.
// Cancellation is final — the bill can no longer be edited, paid, returned
// against or debit-noted.
func CancelPurchaseBill(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := actorName(c)
	id := c.Param("id")

	reason, ok := paymentCancellationRequested(c)
	if !ok {
		return
	}

	var bill models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&bill).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Bill not found"})
		return
	}
	if bill.Status == "cancelled" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Purchase bill is already cancelled"})
		return
	}

	// Returns and debit notes settle against the bill; cancelling under them
	// would leave their credit pointing at a bill that no longer counts.
	var linkedReturns int64
	utils.DB.Model(&models.PurchaseReturn{}).
		Where("user_id = ? AND purchase_bill_id = ? AND COALESCE(status, '') <> ?", userID, bill.ID, "cancelled").
		Count(&linkedReturns)
	if linkedReturns > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "This bill has purchase returns. Cancel or delete them before cancelling the bill."})
		return
	}
	var linkedDebitNotes int64
	utils.DB.Model(&models.DebitNote{}).
		Where("user_id = ? AND purchase_bill_id = ? AND COALESCE(status, '') <> ?", userID, bill.ID, "cancelled").
		Count(&linkedDebitNotes)
	if linkedDebitNotes > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "This bill has debit notes. Cancel them before cancelling the bill."})
		return
	}

	prevStatus := bill.Status
	now := time.Now()
	paymentReason := fmt.Sprintf("Purchase bill %s cancelled: %s", bill.BillNumber, reason)

	if err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := removePurchaseStockEntriesTx(tx, userID, bill.ID); err != nil {
			return err
		}

		if err := cancelLinkedPurchasePaymentOuts(tx, userID, &bill, paymentReason, userName); err != nil {
			return err
		}

		if err := reverseAccountingByRef(tx, userID, "purchase_bill", bill.ID); err != nil {
			return err
		}

		// A non-draft bill added its total to the vendor's payable.
		if prevStatus != "draft" {
			if err := adjustPartyBalance(tx, userID, bill.PartyID, bill.TotalAmount); err != nil {
				return err
			}
		}

		// Cancelling payments above rewrote paid/status on the bill row, so
		// write the final state last.
		res := tx.Model(&models.PurchaseBill{}).
			Where("user_id = ? AND id = ?", userID, bill.ID).
			Updates(map[string]interface{}{
				"status":        "cancelled",
				"paid_amount":   0,
				"balance_due":   0,
				"stock_status":  "none",
				"cancel_reason": reason,
				"cancelled_at":  now,
				"cancelled_by":  userName,
			})
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected == 0 {
			return errors.New("purchase bill not updated")
		}
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to cancel purchase bill"})
		return
	}

	CreateAuditLog(
		userID,
		userName,
		"cancel",
		"purchase_bill",
		&bill.ID,
		bill.BillNumber,
		fmt.Sprintf("Cancelled purchase bill: %.2f - %s", bill.TotalAmount, reason),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"amount":          bill.TotalAmount,
			"previous_status": prevStatus,
			"cancel_reason":   reason,
		},
		"success",
		"",
	)

	var updated models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, bill.ID).Preload("Party").Preload("Items").First(&updated).Error; err != nil {
		c.JSON(http.StatusOK, gin.H{"message": "Purchase bill cancelled"})
		return
	}
	c.JSON(http.StatusOK, updated)
}

// cancelLinkedPurchasePaymentOuts cancels (rather than deletes) every active
// payment out recorded against the bill, reversing its cash/bank, GL and
// party-balance effects, then sweeps any stray linked cash rows posted under
// the bill number so nothing for the bill keeps counting.
func cancelLinkedPurchasePaymentOuts(tx *gorm.DB, userID uuid.UUID, bill *models.PurchaseBill, reason, actor string) error {
	var paymentOuts []models.PaymentOut
	if err := tx.Where(
		"user_id = ? AND purchase_bill_id = ? AND COALESCE(status, '') != ?",
		userID, bill.ID, "cancelled",
	).Find(&paymentOuts).Error; err != nil {
		return err
	}

	now := time.Now()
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

	billNumber := strings.TrimSpace(bill.BillNumber)
	if billNumber == "" {
		return nil
	}
	var txns []models.CashTransaction
	if err := tx.Where(
		"user_id = ? AND transaction_type = ? AND reference = ? AND is_linked = ?",
		userID, "reduce", billNumber, true,
	).Find(&txns).Error; err != nil {
		return err
	}
	for _, txn := range txns {
		if err := reverseCashReduceTransaction(tx, userID, txn); err != nil {
			return err
		}
	}
	return nil
}
