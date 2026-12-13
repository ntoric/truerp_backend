package controllers

import (
	"net/http"
	"strings"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const paymentMethodInitialInvestment = "initial_investment"

// paymentMethodUnpaid marks a bill saved with nothing received/paid; it never
// maps to a cash or bank account.
const paymentMethodUnpaid = "unpaid"

var standardPaymentMethods = []struct {
	Key   string `json:"payment_method"`
	Label string `json:"label"`
}{
	{Key: "cash", Label: "Cash"},
	{Key: "upi", Label: "UPI"},
	{Key: "card", Label: "Card"},
	{Key: "bank_transfer", Label: "Bank Transfer"},
	{Key: "cheque", Label: "Cheque"},
	{Key: paymentMethodInitialInvestment, Label: "Initial Investment"},
}

func normalizePaymentMethod(mode string) string {
	m := strings.ToLower(strings.TrimSpace(mode))
	if m == "" {
		return "cash"
	}
	return m
}

func isInitialInvestmentPayment(mode string) bool {
	return normalizePaymentMethod(mode) == paymentMethodInitialInvestment
}

func isUnpaidPaymentMode(mode string) bool {
	return normalizePaymentMethod(mode) == paymentMethodUnpaid
}

func resolveBankAccountForPaymentMode(userID uuid.UUID, paymentMode string, explicit *uuid.UUID) (*uuid.UUID, error) {
	return resolveBankAccountForPaymentModeDB(utils.DB, userID, paymentMode, explicit)
}

// resolveBankAccountForPaymentModeDB is resolveBankAccountForPaymentMode on a
// caller-supplied handle. Pass the open transaction when resolving inside one:
// reading through the global pool there would run on a second connection,
// which SQLite blocks on the transaction's write lock (Postgres would also
// miss rows the transaction has not committed yet).
func resolveBankAccountForPaymentModeDB(db *gorm.DB, userID uuid.UUID, paymentMode string, explicit *uuid.UUID) (*uuid.UUID, error) {
	// Opening stock / capital contributions must never hit cash or bank, and
	// an unpaid bill has no money movement to route.
	if isInitialInvestmentPayment(paymentMode) || isUnpaidPaymentMode(paymentMode) {
		return nil, nil
	}

	if db == nil {
		// Unit tests without a global DB: trust the explicit account and skip
		// the mapping/primary lookups.
		return explicit, nil
	}

	if explicit != nil {
		if err := validateUserBankAccountDB(db, userID, explicit); err != nil {
			return nil, err
		}
		return explicit, nil
	}

	mode := normalizePaymentMethod(paymentMode)
	var mapping models.PaymentMethodAccountMap
	if err := db.Where("user_id = ? AND payment_method = ?", userID, mode).First(&mapping).Error; err == nil {
		if mapping.BankAccountID != nil {
			if err := validateUserBankAccountDB(db, userID, mapping.BankAccountID); err != nil {
				return nil, err
			}
		}
		return mapping.BankAccountID, nil
	}

	if mode == "cash" {
		return nil, nil
	}

	var primary models.BankAccount
	if err := db.Where("user_id = ? AND is_primary = ? AND is_active = ?", userID, true, true).First(&primary).Error; err == nil {
		id := primary.ID
		return &id, nil
	}
	return nil, nil
}

func GetPaymentMethodMappings(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var saved []models.PaymentMethodAccountMap
	utils.DB.Where("user_id = ?", userID).Find(&saved)

	savedByMethod := make(map[string]*uuid.UUID, len(saved))
	for _, row := range saved {
		id := row.BankAccountID
		savedByMethod[row.PaymentMethod] = id
	}

	// Configured distinguishes a saved row from a default one: both can carry
	// a nil account, but a saved nil means "Cash in hand" while an unsaved
	// method falls back to the primary bank (resolveBankAccountForPaymentMode).
	type mappingRow struct {
		PaymentMethod string     `json:"payment_method"`
		Label         string     `json:"label"`
		BankAccountID *uuid.UUID `json:"bank_account_id"`
		Configured    bool       `json:"configured"`
	}

	rows := make([]mappingRow, 0, len(standardPaymentMethods))
	for _, method := range standardPaymentMethods {
		accountID, ok := savedByMethod[method.Key]
		if !ok {
			rows = append(rows, mappingRow{
				PaymentMethod: method.Key,
				Label:         method.Label,
				BankAccountID: nil,
			})
			continue
		}
		rows = append(rows, mappingRow{
			PaymentMethod: method.Key,
			Label:         method.Label,
			BankAccountID: accountID,
			Configured:    true,
		})
	}

	c.JSON(http.StatusOK, gin.H{"mappings": rows})
}

func UpdatePaymentMethodMappings(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		Mappings []struct {
			PaymentMethod string     `json:"payment_method" binding:"required"`
			BankAccountID *uuid.UUID `json:"bank_account_id"`
		} `json:"mappings" binding:"required"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	allowed := make(map[string]bool, len(standardPaymentMethods))
	for _, m := range standardPaymentMethods {
		allowed[m.Key] = true
	}

	tx := utils.DB.Begin()
	for _, row := range input.Mappings {
		mode := normalizePaymentMethod(row.PaymentMethod)
		if !allowed[mode] {
			tx.Rollback()
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid payment method: " + row.PaymentMethod})
			return
		}
		if err := validateUserBankAccount(userID, row.BankAccountID); err != nil {
			tx.Rollback()
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account for " + mode})
			return
		}

		var existing models.PaymentMethodAccountMap
		err := tx.Where("user_id = ? AND payment_method = ?", userID, mode).First(&existing).Error
		if err != nil {
			create := models.PaymentMethodAccountMap{
				ID:            uuid.New(),
				UserID:        userID,
				PaymentMethod: mode,
				BankAccountID: row.BankAccountID,
			}
			if err := tx.Create(&create).Error; err != nil {
				tx.Rollback()
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save payment method mapping"})
				return
			}
			continue
		}

		if err := tx.Model(&existing).Updates(map[string]interface{}{
			"bank_account_id": row.BankAccountID,
		}).Error; err != nil {
			tx.Rollback()
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update payment method mapping"})
			return
		}
	}
	tx.Commit()

	GetPaymentMethodMappings(c)
}
