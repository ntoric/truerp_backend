package controllers

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

func recordSalePaymentIn(tx *gorm.DB, userID uuid.UUID, accountID *uuid.UUID, amount float64, date time.Time, reference, description string) error {
	if amount <= 0 {
		return nil
	}
	if accountID != nil {
		var account models.BankAccount
		if err := tx.Where("user_id = ? AND id = ? AND is_active = ?", userID, *accountID, true).First(&account).Error; err != nil {
			return err
		}
		account.Balance += amount
		if err := tx.Save(&account).Error; err != nil {
			return err
		}
	}
	transaction := models.CashTransaction{
		ID:              uuid.New(),
		UserID:          userID,
		AccountID:       accountID,
		TransactionType: "add",
		Amount:          amount,
		Date:            date,
		Description:     description,
		Reference:       reference,
		IsLinked:        true,
	}
	if err := tx.Create(&transaction).Error; err != nil {
		return err
	}
	return postSalePaymentAccounting(tx, userID, transaction.ID, accountID, amount, date, reference, description)
}

func recordPurchasePaymentOut(tx *gorm.DB, userID uuid.UUID, accountID *uuid.UUID, amount float64, date time.Time, reference, description string) error {
	if amount <= 0 {
		return nil
	}
	if accountID != nil {
		var account models.BankAccount
		if err := tx.Where("user_id = ? AND id = ? AND is_active = ?", userID, *accountID, true).First(&account).Error; err != nil {
			return err
		}
		account.Balance -= amount
		if err := tx.Save(&account).Error; err != nil {
			return err
		}
	}
	transaction := models.CashTransaction{
		ID:              uuid.New(),
		UserID:          userID,
		AccountID:       accountID,
		TransactionType: "reduce",
		Amount:          amount,
		Date:            date,
		Description:     description,
		Reference:       reference,
		IsLinked:        true,
	}
	if err := tx.Create(&transaction).Error; err != nil {
		return err
	}
	return postPurchasePaymentAccounting(tx, userID, transaction.ID, accountID, amount, date, reference, description)
}

// recordPaymentCashTxn writes the linked cash/bank ledger row for a standalone
// payment-in (direction "in", transaction type "add") or payment-out
// (direction "out", type "reduce") and adjusts the bank account balance. No
// journal is posted on the transaction — the GL entry lives on the payment's
// *_record reference (postStandalonePaymentInAccounting /
// postStandalonePaymentOutAccounting).
func recordPaymentCashTxn(tx *gorm.DB, userID uuid.UUID, accountID *uuid.UUID, direction string, amount float64, date time.Time, reference, description string) error {
	if amount <= 0 {
		return nil
	}
	txnType := "add"
	delta := amount
	if direction == "out" {
		txnType = "reduce"
		delta = -amount
	}
	if err := adjustBankAccountBalance(tx, userID, accountID, delta, false); err != nil {
		return err
	}
	return tx.Create(&models.CashTransaction{
		ID:              uuid.New(),
		UserID:          userID,
		AccountID:       accountID,
		TransactionType: txnType,
		Amount:          amount,
		Date:            date,
		Description:     description,
		Reference:       reference,
		IsLinked:        true,
	}).Error
}

// paymentOutCashRef is the reference written on the linked cash reduce
// transaction for a standalone payment out — its payment-out number, or a
// deterministic fallback so the row can still be located when no number was
// supplied.
func paymentOutCashRef(paymentOut *models.PaymentOut) string {
	if n := strings.TrimSpace(paymentOut.PaymentOutNumber); n != "" {
		return n
	}
	return "POUT-" + paymentOut.ID.String()
}

// findPaymentCashTransactions locates the linked cash ledger rows written for
// a payment by its reference or by the "Payment <dir> <num> [for …]"
// description convention. direction is "in" (add) or "out" (reduce).
func findPaymentCashTransactions(tx *gorm.DB, userID uuid.UUID, direction, ref string) ([]models.CashTransaction, error) {
	var txns []models.CashTransaction
	ref = strings.TrimSpace(ref)
	if ref == "" {
		return txns, nil
	}
	txnType := "add"
	if direction == "out" {
		txnType = "reduce"
	}
	desc := fmt.Sprintf("Payment %s %s", direction, ref)
	err := tx.Where(
		"user_id = ? AND transaction_type = ? AND is_linked = ? AND (reference = ? OR description = ? OR description LIKE ?)",
		userID, txnType, true, ref, desc, desc+" for %",
	).Order("created_at ASC").Find(&txns).Error
	return txns, err
}

// createLinkedSalePaymentIn records Payment row(s) for a sales invoice payment
// and posts cash/bank + AR reduction. Invoice amount_paid/status must already be set.
// When invoice.PaymentSplits is set, one Payment + cash transaction is created per split.
func createLinkedSalePaymentIn(tx *gorm.DB, userID uuid.UUID, invoice *models.Invoice, amount float64, date time.Time, notes string) error {
	return createLinkedSalePaymentInInternal(tx, userID, invoice, amount, date, notes, true)
}

// createLinkedSalePaymentInMigration behaves like createLinkedSalePaymentIn but
// leaves the party balance unchanged — migrations import party balances from
// the party balance file instead of deriving them from transactions.
func createLinkedSalePaymentInMigration(tx *gorm.DB, userID uuid.UUID, invoice *models.Invoice, amount float64, date time.Time, notes string) error {
	return createLinkedSalePaymentInInternal(tx, userID, invoice, amount, date, notes, false)
}

func createLinkedSalePaymentInInternal(tx *gorm.DB, userID uuid.UUID, invoice *models.Invoice, amount float64, date time.Time, notes string, adjustPartyBalance bool) error {
	if amount <= 0 || invoice == nil {
		return nil
	}
	resolved, err := resolveInvoicePaymentSplitsDB(tx, userID, invoice.PaymentSplits, invoice.PaymentMode, amount)
	if err != nil {
		return err
	}
	for _, split := range resolved {
		if err := createLinkedSalePaymentInWithModeInternal(tx, userID, invoice, split.Amount, split.Mode, split.BankAccountID, date, notes, adjustPartyBalance); err != nil {
			return err
		}
	}
	return nil
}

func createLinkedSalePaymentInWithMode(tx *gorm.DB, userID uuid.UUID, invoice *models.Invoice, amount float64, mode string, accountID *uuid.UUID, date time.Time, notes string) error {
	return createLinkedSalePaymentInWithModeInternal(tx, userID, invoice, amount, mode, accountID, date, notes, true)
}

// createLinkedSalePaymentInWithModeMigration behaves like
// createLinkedSalePaymentInWithMode but leaves the party balance unchanged —
// migrations import party balances separately.
func createLinkedSalePaymentInWithModeMigration(tx *gorm.DB, userID uuid.UUID, invoice *models.Invoice, amount float64, mode string, accountID *uuid.UUID, date time.Time, notes string) error {
	return createLinkedSalePaymentInWithModeInternal(tx, userID, invoice, amount, mode, accountID, date, notes, false)
}

func createLinkedSalePaymentInWithModeInternal(tx *gorm.DB, userID uuid.UUID, invoice *models.Invoice, amount float64, mode string, accountID *uuid.UUID, date time.Time, notes string, adjustPartyBalance bool) error {
	if amount <= 0 || invoice == nil {
		return nil
	}

	number := allocateUniquePaymentInNumber(tx, userID, "")

	mode = normalizePaymentMethod(mode)
	if mode == "" {
		mode = "cash"
	}

	invoiceID := invoice.ID
	payment := models.Payment{
		ID:              uuid.New(),
		UserID:          userID,
		InvoiceID:       &invoiceID,
		PartyID:         invoice.PartyID,
		AmountReceived:  amount,
		PaymentInNumber: number,
		Mode:            mode,
		BankAccountID:   accountID,
		Date:            date,
		Reference:       invoice.InvoiceNumber,
		Notes:           notes,
	}
	if err := tx.Create(&payment).Error; err != nil {
		return err
	}

	switch {
	case isInitialInvestmentPayment(mode):
		if err := postStandalonePaymentInAccounting(tx, userID, &payment, amount); err != nil {
			return err
		}
	case isCreditSettlementPayment(mode):
		// Credit-note settlements move no money: the payment row exists only
		// to document the credit applied to the invoice.
	default:
		desc := salePaymentDescription(invoice)
		if err := recordSalePaymentIn(tx, userID, accountID, amount, date, invoice.InvoiceNumber, desc); err != nil {
			return err
		}
	}

	if adjustPartyBalance {
		var party models.Party
		if err := tx.Where("user_id = ? AND id = ?", userID, invoice.PartyID).First(&party).Error; err == nil {
			if err := tx.Model(&party).Update("balance", party.Balance-amount).Error; err != nil {
				return err
			}
		}
	}

	return nil
}

func salePaymentDescription(invoice *models.Invoice) string {
	if invoice != nil && invoice.IsPOS {
		return fmt.Sprintf("POS sale %s", invoice.InvoiceNumber)
	}
	if invoice == nil {
		return "Sales invoice"
	}
	return fmt.Sprintf("Sales invoice %s", invoice.InvoiceNumber)
}

func findInvoiceCashTransactions(tx *gorm.DB, userID uuid.UUID, invoiceNumber string) ([]models.CashTransaction, error) {
	var txns []models.CashTransaction
	invoiceNumber = strings.TrimSpace(invoiceNumber)
	if invoiceNumber == "" {
		return txns, nil
	}
	err := tx.Where(
		"user_id = ? AND transaction_type = ? AND (reference = ? OR description IN ?)",
		userID,
		"add",
		invoiceNumber,
		[]string{
			fmt.Sprintf("Sales invoice %s", invoiceNumber),
			fmt.Sprintf("POS sale %s", invoiceNumber),
		},
	).Order("created_at ASC").Find(&txns).Error
	return txns, err
}

func mergeCashTransactions(groups ...[]models.CashTransaction) []models.CashTransaction {
	seen := make(map[uuid.UUID]bool)
	out := make([]models.CashTransaction, 0)
	for _, group := range groups {
		for _, txn := range group {
			if seen[txn.ID] {
				continue
			}
			seen[txn.ID] = true
			out = append(out, txn)
		}
	}
	return out
}

func bankAccountIDValue(id *uuid.UUID) interface{} {
	if id == nil {
		return nil
	}
	return *id
}

// cashTxnSignedSumSQL nets cash/bank movements: money in is positive, money out
// (reduce, expense, payroll, transfer_out) is negative.
const cashTxnSignedSumSQL = "COALESCE(SUM(CASE WHEN transaction_type IN ('add', 'transfer_in') THEN amount ELSE -amount END), 0)"

func sumSignedCashMovements(db *gorm.DB, userID uuid.UUID, accountID *uuid.UUID, endDate string) float64 {
	var total float64
	q := db.Model(&models.CashTransaction{}).Where("user_id = ?", userID)
	if accountID == nil {
		q = q.Where("account_id IS NULL")
	} else {
		q = q.Where("account_id = ?", *accountID)
	}
	q = q.Where("deleted_at IS NULL")
	if endDate != "" {
		q = q.Where(utils.SQLDateLTE("date"), endDate)
	}
	// "? AS total" forces GORM to treat the aggregate as an expression instead of column names.
	if err := q.Select("? AS total", gorm.Expr(cashTxnSignedSumSQL)).Scan(&total).Error; err != nil {
		return 0
	}
	return total
}

// sumSignedCashMovementsInRange nets cash/bank movements inside [startDate, endDate].
// scope selects "cash" (account_id NULL), "bank" (any account), or "" for both.
func sumSignedCashMovementsInRange(db *gorm.DB, userID uuid.UUID, scope, startDate, endDate string) float64 {
	var total float64
	q := db.Model(&models.CashTransaction{}).Where("user_id = ?", userID)
	switch scope {
	case "cash":
		q = q.Where("account_id IS NULL")
	case "bank":
		q = q.Where("account_id IS NOT NULL")
	}
	q = q.Where("deleted_at IS NULL")
	if startDate != "" {
		q = q.Where(utils.SQLDateGTE("date"), startDate)
	}
	if endDate != "" {
		q = q.Where(utils.SQLDateLTE("date"), endDate)
	}
	if err := q.Select("? AS total", gorm.Expr(cashTxnSignedSumSQL)).Scan(&total).Error; err != nil {
		return 0
	}
	return total
}

func applyLedgerBalancesToAccounts(db *gorm.DB, userID uuid.UUID, accounts []models.BankAccount, endDate string) {
	for i := range accounts {
		accountID := accounts[i].ID
		accounts[i].Balance = accounts[i].OpeningBalance + sumSignedCashMovements(db, userID, &accountID, endDate)
	}
}

func sumInitialInvestmentCapital(db *gorm.DB, userID uuid.UUID, startDate, endDate string) float64 {
	var total float64
	// Opening stock and other purchases settled as owner's capital.
	q := db.Model(&models.PaymentOut{}).
		Where("user_id = ? AND LOWER(TRIM(COALESCE(mode, ''))) = ? AND COALESCE(status, '') != 'cancelled'", userID, paymentMethodInitialInvestment)
	if startDate != "" {
		q = q.Where(utils.SQLDateGTE("date"), startDate)
	}
	if endDate != "" {
		q = q.Where(utils.SQLDateLTE("date"), endDate)
	}
	err := q.Select("? AS total", gorm.Expr("COALESCE(SUM(amount_paid - COALESCE(payment_out_discount, 0)), 0)")).
		Scan(&total).Error
	if err != nil {
		return 0
	}
	return total
}

// buildCashBankSummary reports balances as of endDate (empty = current) and
// scopes flow stats (initial investment, unlinked, net changes) to [startDate, endDate].
func buildCashBankSummary(db *gorm.DB, userID uuid.UUID, accounts []models.BankAccount, startDate, endDate string) models.CashBankSummary {
	applyLedgerBalancesToAccounts(db, userID, accounts, endDate)

	cashInHand := sumSignedCashMovements(db, userID, nil, endDate)

	totalBankBalance := 0.0
	for _, acc := range accounts {
		totalBankBalance += acc.Balance
	}

	unlinkedQuery := func() *gorm.DB {
		q := db.Model(&models.CashTransaction{}).
			Where("user_id = ? AND is_linked = ?", userID, false)
		if startDate != "" {
			q = q.Where(utils.SQLDateGTE("date"), startDate)
		}
		if endDate != "" {
			q = q.Where(utils.SQLDateLTE("date"), endDate)
		}
		return q
	}

	var unlinkedCount int64
	var unlinkedAmount float64
	unlinkedQuery().Count(&unlinkedCount)
	unlinkedQuery().
		Select("? AS total", gorm.Expr("COALESCE(SUM(amount), 0)")).
		Scan(&unlinkedAmount)

	summary := models.CashBankSummary{
		TotalBalance:      totalBankBalance + cashInHand,
		CashInHand:        cashInHand,
		InitialInvestment: sumInitialInvestmentCapital(db, userID, startDate, endDate),
		BankAccounts:      accounts,
		UnlinkedCount:     unlinkedCount,
		UnlinkedAmount:    unlinkedAmount,
	}

	if startDate != "" || endDate != "" {
		summary.CashNetChange = sumSignedCashMovementsInRange(db, userID, "cash", startDate, endDate)
		summary.BankNetChange = sumSignedCashMovementsInRange(db, userID, "bank", startDate, endDate)
	}

	return summary
}

func adjustBankAccountBalance(tx *gorm.DB, userID uuid.UUID, accountID *uuid.UUID, delta float64, requireActive bool) error {
	if accountID == nil || delta == 0 {
		return nil
	}
	var account models.BankAccount
	query := tx.Where("user_id = ? AND id = ?", userID, *accountID)
	if requireActive {
		query = query.Where("is_active = ?", true)
	}
	if err := query.First(&account).Error; err != nil {
		if !requireActive && errors.Is(err, gorm.ErrRecordNotFound) {
			return nil
		}
		return err
	}
	account.Balance += delta
	return tx.Save(&account).Error
}

// refundSettlesInMoney reports whether a return's refund mode moves cash/bank
// immediately instead of staying as a credit on the party balance. Empty and
// unknown modes stay on the credit path, matching pre-refund-mode records.
func refundSettlesInMoney(mode string) bool {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "cash", "bank", "upi", "card", "cheque", "bank_transfer", "original_payment":
		return true
	}
	return false
}

// resolveRefundBankAccount picks the account a money-settled refund moves
// through. original_payment follows the linked document's settlement
// account/mode; other money modes use the payment-method mapping (or the
// primary bank). Nil means cash in hand.
func resolveRefundBankAccount(userID uuid.UUID, refundMode, linkedPaymentMode string, linkedAccountID *uuid.UUID) *uuid.UUID {
	mode := normalizePaymentMethod(refundMode)
	if mode == "original_payment" {
		id, err := resolveBankAccountForPaymentMode(userID, linkedPaymentMode, linkedAccountID)
		if err == nil {
			return id
		}
		mode = "bank_transfer"
	}
	id, _ := resolveBankAccountForPaymentMode(userID, mode, nil)
	return id
}

func adjustPartyBalance(tx *gorm.DB, userID, partyID uuid.UUID, delta float64) error {
	if delta == 0 {
		return nil
	}
	var party models.Party
	if err := tx.Where("user_id = ? AND id = ?", userID, partyID).First(&party).Error; err != nil {
		return err
	}
	return tx.Model(&party).Update("balance", party.Balance+delta).Error
}

// invoicePartyDebit is the receivable leg an invoice contributes to the party
// balance; a cancelled invoice contributes nothing.
func invoicePartyDebit(invoice *models.Invoice) float64 {
	if invoice.Status == "cancelled" {
		return 0
	}
	return invoice.TotalAmount
}

func reverseCashAddTransaction(tx *gorm.DB, userID uuid.UUID, txn models.CashTransaction) error {
	if err := adjustBankAccountBalance(tx, userID, txn.AccountID, -txn.Amount, false); err != nil {
		return err
	}
	if err := reverseAccountingByRef(tx, userID, "payment_in", txn.ID); err != nil {
		return err
	}
	return tx.Delete(&txn).Error
}

func updateInvoiceCashTransaction(tx *gorm.DB, userID uuid.UUID, txn *models.CashTransaction, invoice *models.Invoice, amount float64) error {
	if txn == nil || invoice == nil {
		return nil
	}
	if err := adjustBankAccountBalance(tx, userID, txn.AccountID, -txn.Amount, false); err != nil {
		return err
	}
	if err := reverseAccountingByRef(tx, userID, "payment_in", txn.ID); err != nil {
		return err
	}

	desc := salePaymentDescription(invoice)
	if err := tx.Model(txn).
		Select("account_id", "amount", "date", "description", "reference", "is_linked", "transaction_type").
		Updates(map[string]interface{}{
			"account_id":       bankAccountIDValue(invoice.BankAccountID),
			"amount":           amount,
			"date":             invoice.Date,
			"description":      desc,
			"reference":        invoice.InvoiceNumber,
			"is_linked":        true,
			"transaction_type": "add",
		}).Error; err != nil {
		return err
	}

	if err := adjustBankAccountBalance(tx, userID, invoice.BankAccountID, amount, true); err != nil {
		return err
	}
	return postSalePaymentAccounting(tx, userID, txn.ID, invoice.BankAccountID, amount, invoice.Date, invoice.InvoiceNumber, desc)
}

func updateInvoicePaymentRecord(tx *gorm.DB, userID uuid.UUID, payment *models.Payment, invoice *models.Invoice, amount float64) error {
	if payment == nil || invoice == nil {
		return nil
	}
	if err := reverseAccountingByRef(tx, userID, "payment_in_record", payment.ID); err != nil {
		return err
	}
	mode := invoice.PaymentMode
	if mode == "" {
		mode = "cash"
	}
	invoiceID := invoice.ID
	return tx.Model(payment).Updates(map[string]interface{}{
		"amount_received":     amount,
		"payment_in_discount": 0,
		"mode":                mode,
		"date":                invoice.Date,
		"reference":           invoice.InvoiceNumber,
		"party_id":            invoice.PartyID,
		"invoice_id":          invoiceID,
		"notes":               linkedSalePaymentNotes(invoice),
	}).Error
}

func createInvoicePaymentRecord(tx *gorm.DB, userID uuid.UUID, invoice *models.Invoice, amount float64) error {
	if amount <= 0 || invoice == nil {
		return nil
	}
	mode := invoice.PaymentMode
	if mode == "" {
		mode = "cash"
	}
	invoiceID := invoice.ID
	payment := models.Payment{
		ID:              uuid.New(),
		UserID:          userID,
		InvoiceID:       &invoiceID,
		PartyID:         invoice.PartyID,
		AmountReceived:  amount,
		PaymentInNumber: allocateUniquePaymentInNumber(tx, userID, ""),
		Mode:            mode,
		Date:            invoice.Date,
		Reference:       invoice.InvoiceNumber,
		Notes:           linkedSalePaymentNotes(invoice),
	}
	return tx.Create(&payment).Error
}

// isCreditSettlementPayment reports whether a payment mode represents a
// credit-note application rather than money received. Such payments have
// no cash/bank ledger row and never post a journal.
func isCreditSettlementPayment(mode string) bool {
	return normalizePaymentMethod(mode) == "credit_note"
}

func invoicePaymentsTotal(payments []models.Payment) float64 {
	var total float64
	for _, payment := range payments {
		// Credit-note settlements never reduced the party balance — the
		// return did that — so they must not be added back on reversal.
		if isCreditSettlementPayment(payment.Mode) {
			continue
		}
		total += payment.AmountReceived - payment.PaymentInDiscount
	}
	return total
}

func cashTransactionsTotal(txns []models.CashTransaction) float64 {
	var total float64
	for _, txn := range txns {
		total += txn.Amount
	}
	return total
}

// reverseLinkedInvoicePayments removes payment-ins created for a sales invoice and
// restores cash/bank balances plus linked GL postings.
func reverseLinkedInvoicePayments(tx *gorm.DB, userID uuid.UUID, invoice *models.Invoice, extraInvoiceNumbers ...string) error {
	if invoice == nil {
		return nil
	}

	// Cancelled payments were already reversed when cancelled — leave them
	// on file and out of the reversal set.
	var payments []models.Payment
	if err := tx.Where("user_id = ? AND invoice_id = ? AND COALESCE(status, '') != ?", userID, invoice.ID, "cancelled").Find(&payments).Error; err != nil {
		return err
	}
	totalPaid := invoicePaymentsTotal(payments)

	numbers := []string{strings.TrimSpace(invoice.InvoiceNumber)}
	for _, number := range extraInvoiceNumbers {
		number = strings.TrimSpace(number)
		if number == "" {
			continue
		}
		duplicate := false
		for _, existing := range numbers {
			if existing == number {
				duplicate = true
				break
			}
		}
		if !duplicate {
			numbers = append(numbers, number)
		}
	}

	var txns []models.CashTransaction
	for _, number := range numbers {
		found, err := findInvoiceCashTransactions(tx, userID, number)
		if err != nil {
			return err
		}
		txns = mergeCashTransactions(txns, found)
	}

	for _, txn := range txns {
		if err := reverseCashAddTransaction(tx, userID, txn); err != nil {
			return err
		}
	}

	for _, payment := range payments {
		if err := reverseAccountingByRef(tx, userID, "payment_in_record", payment.ID); err != nil {
			return err
		}
		if err := tx.Delete(&payment).Error; err != nil {
			return err
		}
	}

	if totalPaid > 0 {
		if err := adjustPartyBalance(tx, userID, invoice.PartyID, totalPaid); err != nil {
			return err
		}
	}

	return nil
}

func invoiceCashSnapshot(invoice models.Invoice) models.Invoice {
	return models.Invoice{
		ID:            invoice.ID,
		PartyID:       invoice.PartyID,
		InvoiceNumber: invoice.InvoiceNumber,
		AmountPaid:    invoice.AmountPaid,
		PaymentMode:   invoice.PaymentMode,
		BankAccountID: invoice.BankAccountID,
		Date:          invoice.Date,
		IsPOS:         invoice.IsPOS,
		PaymentSplits: copyPaymentSplits(invoice.PaymentSplits),
	}
}

func invoiceCashLedgerNeedsResync(previous, current *models.Invoice) bool {
	if previous == nil || current == nil {
		return false
	}
	if math.Abs(previous.AmountPaid-current.AmountPaid) > 0.009 {
		return true
	}
	if normalizePaymentMethod(previous.PaymentMode) != normalizePaymentMethod(current.PaymentMode) {
		return true
	}
	if !bankAccountIDsEqual(previous.BankAccountID, current.BankAccountID) {
		return true
	}
	if previous.InvoiceNumber != current.InvoiceNumber {
		return true
	}
	if previous.PartyID != current.PartyID {
		return true
	}
	if previous.Date.Format("2006-01-02") != current.Date.Format("2006-01-02") {
		return true
	}
	if current.PaymentSplits != nil && !paymentSplitsEqual(previous.PaymentSplits, current.PaymentSplits) {
		return true
	}
	return false
}

func linkedSalePaymentNotes(invoice *models.Invoice) string {
	if invoice == nil {
		return "Auto-created from sales invoice"
	}
	if invoice.IsPOS {
		return fmt.Sprintf("Auto-created from POS sale %s", invoice.InvoiceNumber)
	}
	return fmt.Sprintf("Auto-created from sales invoice %s", invoice.InvoiceNumber)
}

func rewriteLinkedInvoicePayments(tx *gorm.DB, userID uuid.UUID, previous, current *models.Invoice) error {
	if previous == nil || current == nil {
		return nil
	}

	resolved, err := ledgerSplitsForInvoice(tx, userID, previous, current)
	if err != nil {
		return err
	}

	reversal := *current
	reversal.PartyID = previous.PartyID
	if err := reverseLinkedInvoicePayments(tx, userID, &reversal, previous.InvoiceNumber); err != nil {
		return err
	}

	if current.AmountPaid <= 0 || len(resolved) == 0 {
		return nil
	}

	notes := linkedSalePaymentNotes(current)
	for _, split := range resolved {
		if err := createLinkedSalePaymentInWithMode(tx, userID, current, split.Amount, split.Mode, split.BankAccountID, current.Date, notes); err != nil {
			return err
		}
	}
	return nil
}

// cancelLinkedInvoicePayments marks every non-cancelled payment-in linked to
// an invoice as cancelled and reverses its effects — GL journal, the linked
// cash/bank ledger row, the invoice's paid amount, and the party balance.
// The payment rows stay on file for reference; the cash transactions they
// created are derived rows and are removed outright. Used when an invoice is
// cancelled so its payments stop counting alongside it.
func cancelLinkedInvoicePayments(userID uuid.UUID, invoice *models.Invoice, reason, actor string) error {
	var payments []models.Payment
	if err := utils.DB.Where(
		"user_id = ? AND invoice_id = ? AND COALESCE(status, '') != ?",
		userID, invoice.ID, "cancelled",
	).Find(&payments).Error; err != nil {
		return err
	}

	return utils.DB.Transaction(func(tx *gorm.DB) error {
		now := time.Now()
		cancelReason := fmt.Sprintf("Invoice %s cancelled", invoice.InvoiceNumber)
		if trimmed := strings.TrimSpace(reason); trimmed != "" {
			cancelReason = fmt.Sprintf("%s: %s", cancelReason, trimmed)
		}
		for i := range payments {
			payment := payments[i]
			if err := reversePaymentEffects(tx, userID, &payment); err != nil {
				return err
			}
			if err := tx.Model(&payment).Updates(map[string]interface{}{
				"status":        "cancelled",
				"cancel_reason": cancelReason,
				"cancelled_at":  now,
				"cancelled_by":  actor,
			}).Error; err != nil {
				return err
			}
		}

		// Sweep any remaining cash rows posted against the invoice number so
		// nothing for this invoice keeps counting in cash/bank.
		txns, err := findInvoiceCashTransactions(tx, userID, invoice.InvoiceNumber)
		if err != nil {
			return err
		}
		for _, txn := range txns {
			if err := reverseCashAddTransaction(tx, userID, txn); err != nil {
				return err
			}
		}
		return nil
	})
}

// resyncLinkedInvoicePayments updates existing cash/bank transactions and payment-in
// rows for an invoice when the amount, method, or destination account changes.
func resyncLinkedInvoicePayments(db *gorm.DB, userID uuid.UUID, previous, current *models.Invoice) error {
	if !invoiceCashLedgerNeedsResync(previous, current) {
		return nil
	}
	return db.Transaction(func(tx *gorm.DB) error {
		return rewriteLinkedInvoicePayments(tx, userID, previous, current)
	})
}

// createLinkedPurchasePaymentOut records a PaymentOut row for a purchase bill payment
// and posts cash/bank + AP reduction. Bill paid_amount/balance_due must already be updated.
func createLinkedPurchasePaymentOut(tx *gorm.DB, userID uuid.UUID, bill *models.PurchaseBill, amount float64, date time.Time, notes string) error {
	return createLinkedPurchasePaymentOutInternal(tx, userID, bill, amount, date, notes, true)
}

// createLinkedPurchasePaymentOutMigration behaves like
// createLinkedPurchasePaymentOut but leaves the party balance unchanged —
// migrations import party balances separately.
func createLinkedPurchasePaymentOutMigration(tx *gorm.DB, userID uuid.UUID, bill *models.PurchaseBill, amount float64, date time.Time, notes string) error {
	return createLinkedPurchasePaymentOutInternal(tx, userID, bill, amount, date, notes, false)
}

// createLinkedPurchasePaymentOutInternal resolves the bill's payment splits
// and writes one PaymentOut (plus cash/bank + AP movement) per split, mirroring
// createLinkedSalePaymentInInternal on the sales side.
func createLinkedPurchasePaymentOutInternal(tx *gorm.DB, userID uuid.UUID, bill *models.PurchaseBill, amount float64, date time.Time, notes string, adjustPartyBalance bool) error {
	if amount <= 0 || bill == nil {
		return nil
	}

	var resolved []resolvedPaymentSplit
	var err error
	if len(mergePaymentSplits(bill.PaymentSplits)) == 0 {
		resolved, err = resolveInvoicePaymentSplitsDB(tx, userID, nil, bill.PaymentMode, amount, bill.BankAccountID)
	} else {
		// adjustPaymentSplitsToAmount guarantees the splits sum to the paid
		// amount, topping up the last tender when the bill was short-paid.
		resolved, err = resolveInvoicePaymentSplitsDB(tx, userID, adjustPaymentSplitsToAmount(bill.PaymentSplits, amount), bill.PaymentMode, amount, bill.BankAccountID)
	}
	if err != nil {
		return err
	}

	for _, split := range resolved {
		if err := createLinkedPurchasePaymentOutWithModeInternal(tx, userID, bill, split.Amount, split.Mode, split.BankAccountID, date, notes, adjustPartyBalance); err != nil {
			return err
		}
	}
	return nil
}

func createLinkedPurchasePaymentOutWithModeInternal(tx *gorm.DB, userID uuid.UUID, bill *models.PurchaseBill, amount float64, mode string, accountID *uuid.UUID, date time.Time, notes string, adjustPartyBalance bool) error {
	if amount <= 0 || bill == nil {
		return nil
	}

	number := allocateUniquePaymentOutNumber(tx, userID, "")

	mode = normalizePaymentMethod(mode)

	billID := bill.ID
	paymentOut := models.PaymentOut{
		ID:               uuid.New(),
		UserID:           userID,
		PurchaseBillID:   &billID,
		PartyID:          bill.PartyID,
		AmountPaid:       amount,
		PaymentOutNumber: number,
		Mode:             mode,
		BankAccountID:    accountID,
		Date:             date,
		Reference:        bill.BillNumber,
		Notes:            notes,
	}
	if err := tx.Create(&paymentOut).Error; err != nil {
		return err
	}

	if isInitialInvestmentPayment(mode) {
		if err := postStandalonePaymentOutAccounting(tx, userID, &paymentOut, amount); err != nil {
			return err
		}
	} else {
		desc := fmt.Sprintf("Payment out %s for purchase %s", number, bill.BillNumber)
		if err := recordPurchasePaymentOut(tx, userID, accountID, amount, date, bill.BillNumber, desc); err != nil {
			return err
		}
	}

	// Match standalone PaymentOut behaviour: bump party balance by amount paid.
	if adjustPartyBalance {
		var party models.Party
		if err := tx.Where("user_id = ? AND id = ?", userID, bill.PartyID).First(&party).Error; err == nil {
			if err := tx.Model(&party).Update("balance", party.Balance+amount).Error; err != nil {
				return err
			}
		}
	}

	return nil
}

// reverseCashReduceTransaction restores cash/bank for a linked "reduce" cash
// transaction (used by purchase payment outs) and removes the transaction.
func reverseCashReduceTransaction(tx *gorm.DB, userID uuid.UUID, txn models.CashTransaction) error {
	if err := adjustBankAccountBalance(tx, userID, txn.AccountID, txn.Amount, false); err != nil {
		return err
	}
	if err := reverseAccountingByRef(tx, userID, "payment_out", txn.ID); err != nil {
		return err
	}
	return tx.Delete(&txn).Error
}

// reverseLinkedPurchasePaymentOuts removes PaymentOut rows created for a
// purchase bill and restores cash/bank balances plus linked GL postings.
// The bill should carry the *previous* party ID and bill number so that
// cash transactions and party balance are reversed correctly.
func reverseLinkedPurchasePaymentOuts(tx *gorm.DB, userID uuid.UUID, bill *models.PurchaseBill) error {
	if bill == nil {
		return nil
	}

	var paymentOuts []models.PaymentOut
	if err := tx.Where("user_id = ? AND purchase_bill_id = ? AND COALESCE(status, '') != ?", userID, bill.ID, "cancelled").Find(&paymentOuts).Error; err != nil {
		return err
	}
	totalPaid := 0.0
	for _, po := range paymentOuts {
		totalPaid += po.AmountPaid
	}

	// Find and reverse linked cash/bank transactions (reference = bill number, type = reduce).
	billNumber := strings.TrimSpace(bill.BillNumber)
	if billNumber != "" {
		var txns []models.CashTransaction
		if err := tx.Where(
			"user_id = ? AND transaction_type = ? AND reference = ? AND is_linked = ?",
			userID, "reduce", billNumber, true,
		).Order("created_at ASC").Find(&txns).Error; err != nil {
			return err
		}
		for _, txn := range txns {
			if err := reverseCashReduceTransaction(tx, userID, txn); err != nil {
				return err
			}
		}
	}

	// Reverse accounting and delete payment out records.
	for _, po := range paymentOuts {
		if err := reverseAccountingByRef(tx, userID, "payment_out_record", po.ID); err != nil {
			return err
		}
		if err := tx.Delete(&po).Error; err != nil {
			return err
		}
	}

	// Restore party balance (we had increased it by totalPaid when creating payment outs).
	if totalPaid > 0 {
		if err := adjustPartyBalance(tx, userID, bill.PartyID, -totalPaid); err != nil {
			return err
		}
	}

	return nil
}

// recordExpenseCashOut deducts an expense from a bank account or cash in-hand.
func recordExpenseCashOut(tx *gorm.DB, userID uuid.UUID, accountID *uuid.UUID, amount float64, date time.Time, reference, description string) error {
	if amount <= 0 {
		return nil
	}
	if accountID != nil {
		var account models.BankAccount
		if err := tx.Where("user_id = ? AND id = ? AND is_active = ?", userID, *accountID, true).First(&account).Error; err != nil {
			return err
		}
		account.Balance -= amount
		if err := tx.Save(&account).Error; err != nil {
			return err
		}
	}
	transaction := models.CashTransaction{
		ID:              uuid.New(),
		UserID:          userID,
		AccountID:       accountID,
		TransactionType: "expense",
		Amount:          amount,
		Date:            date,
		Description:     description,
		Reference:       reference,
		IsLinked:        true,
	}
	return tx.Create(&transaction).Error
}

// reverseExpenseCashOut restores cash/bank for an expense referenced by expense number.
func reverseExpenseCashOut(tx *gorm.DB, userID uuid.UUID, reference string) error {
	if reference == "" {
		return nil
	}
	var transactions []models.CashTransaction
	if err := tx.Where(
		"user_id = ? AND reference = ? AND is_linked = ? AND transaction_type = ?",
		userID, reference, true, "expense",
	).Find(&transactions).Error; err != nil {
		return err
	}
	for _, txn := range transactions {
		if txn.AccountID != nil {
			var account models.BankAccount
			if err := tx.Where("user_id = ? AND id = ?", userID, *txn.AccountID).First(&account).Error; err == nil {
				account.Balance += txn.Amount
				if err := tx.Save(&account).Error; err != nil {
					return err
				}
			}
		}
		if err := tx.Delete(&txn).Error; err != nil {
			return err
		}
	}
	return nil
}

// recordPayrollCashOut deducts net salary from a bank account or cash in-hand
// and writes a linked cash-bank transaction typed as payroll.
func recordPayrollCashOut(tx *gorm.DB, userID uuid.UUID, accountID *uuid.UUID, amount float64, date time.Time, reference, description string) error {
	if amount <= 0 {
		return nil
	}
	if accountID != nil {
		var account models.BankAccount
		if err := tx.Where("user_id = ? AND id = ? AND is_active = ?", userID, *accountID, true).First(&account).Error; err != nil {
			return err
		}
		account.Balance -= amount
		if err := tx.Save(&account).Error; err != nil {
			return err
		}
	}
	transaction := models.CashTransaction{
		ID:              uuid.New(),
		UserID:          userID,
		AccountID:       accountID,
		TransactionType: "payroll",
		Amount:          amount,
		Date:            date,
		Description:     description,
		Reference:       reference,
		IsLinked:        true,
	}
	return tx.Create(&transaction).Error
}

// reversePayrollCashOut restores cash/bank for a payroll payment referenced by payment number.
func reversePayrollCashOut(tx *gorm.DB, userID uuid.UUID, reference string) error {
	if reference == "" {
		return nil
	}
	var transactions []models.CashTransaction
	// Include legacy "reduce" rows created before payroll had its own transaction type.
	if err := tx.Where(
		"user_id = ? AND reference = ? AND is_linked = ? AND transaction_type IN ?",
		userID, reference, true, []string{"payroll", "reduce"},
	).Find(&transactions).Error; err != nil {
		return err
	}
	for _, txn := range transactions {
		if txn.AccountID != nil {
			var account models.BankAccount
			if err := tx.Where("user_id = ? AND id = ?", userID, *txn.AccountID).First(&account).Error; err == nil {
				account.Balance += txn.Amount
				if err := tx.Save(&account).Error; err != nil {
					return err
				}
			}
		}
		if err := tx.Delete(&txn).Error; err != nil {
			return err
		}
	}
	return nil
}

// refundPayrollCashOut keeps the original payroll outflow rows but writes a
// compensating money-in ("add") transaction for each, so Cash & Banks shows
// the refund explicitly. Used when a payroll is cancelled.
func refundPayrollCashOut(tx *gorm.DB, userID uuid.UUID, reference, staffName string) error {
	if reference == "" {
		return nil
	}
	// Skip when a compensating refund already exists for this reference so a
	// repeated refund cannot credit the account twice.
	var refunded int64
	if err := tx.Model(&models.CashTransaction{}).Where(
		"user_id = ? AND reference = ? AND is_linked = ? AND transaction_type = ?",
		userID, reference, true, "add",
	).Count(&refunded).Error; err != nil {
		return err
	}
	if refunded > 0 {
		return nil
	}
	var transactions []models.CashTransaction
	if err := tx.Where(
		"user_id = ? AND reference = ? AND is_linked = ? AND transaction_type IN ?",
		userID, reference, true, []string{"payroll", "reduce"},
	).Find(&transactions).Error; err != nil {
		return err
	}
	for _, txn := range transactions {
		if err := adjustBankAccountBalance(tx, userID, txn.AccountID, txn.Amount, false); err != nil {
			return err
		}
		reversal := models.CashTransaction{
			ID:              uuid.New(),
			UserID:          userID,
			AccountID:       txn.AccountID,
			TransactionType: "add",
			Amount:          txn.Amount,
			Date:            time.Now(),
			Description:     fmt.Sprintf("Payroll reversal %s — %s", reference, staffName),
			Reference:       reference,
			IsLinked:        true,
		}
		if err := tx.Create(&reversal).Error; err != nil {
			return err
		}
	}
	return nil
}

// purgeRefundedPayrollCashOut removes the original payroll outflow rows and
// their cancellation reversals when a cancelled payroll is deleted outright.
// Each removed row's signed movement is undone on the stored balance so any
// subset that still exists stays consistent with the ledger-derived balance.
func purgeRefundedPayrollCashOut(tx *gorm.DB, userID uuid.UUID, reference string) error {
	if reference == "" {
		return nil
	}
	var transactions []models.CashTransaction
	if err := tx.Where(
		"user_id = ? AND reference = ? AND is_linked = ? AND transaction_type IN ?",
		userID, reference, true, []string{"payroll", "reduce", "add"},
	).Find(&transactions).Error; err != nil {
		return err
	}
	for _, txn := range transactions {
		movement := -txn.Amount
		if txn.TransactionType == "add" || txn.TransactionType == "transfer_in" {
			movement = txn.Amount
		}
		if err := adjustBankAccountBalance(tx, userID, txn.AccountID, -movement, false); err != nil {
			return err
		}
		if err := tx.Delete(&txn).Error; err != nil {
			return err
		}
	}
	return nil
}

func validateUserBankAccount(userID uuid.UUID, accountID *uuid.UUID) error {
	return validateUserBankAccountDB(utils.DB, userID, accountID)
}

// validateUserBankAccountDB checks the account through db — pass the open
// transaction when validating inside one (see resolveBankAccountForPaymentModeDB).
func validateUserBankAccountDB(db *gorm.DB, userID uuid.UUID, accountID *uuid.UUID) error {
	if accountID == nil {
		return nil
	}
	var account models.BankAccount
	return db.Where("user_id = ? AND id = ? AND is_active = ?", userID, *accountID, true).First(&account).Error
}

const paymentInNumberPrefix = "PIN"

func paymentInNumberInUse(db *gorm.DB, userID uuid.UUID, number string) bool {
	number = strings.TrimSpace(number)
	if number == "" {
		return false
	}
	var n int64
	db.Model(&models.Payment{}).Where("user_id = ? AND payment_in_number = ?", userID, number).Count(&n)
	return n > 0
}

func parsePaymentNumberSequence(number, prefix string) int64 {
	raw := strings.TrimSpace(number)
	p := strings.TrimSpace(prefix)
	if raw == "" || p == "" {
		return 0
	}
	want := strings.ToUpper(p) + "-"
	if !strings.HasPrefix(strings.ToUpper(raw), want) {
		return 0
	}
	n, err := strconv.ParseInt(strings.TrimSpace(raw[len(want):]), 10, 64)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

func maxPaymentInSequence(db *gorm.DB, userID uuid.UUID) int64 {
	var numbers []string
	db.Model(&models.Payment{}).
		Where("user_id = ? AND payment_in_number LIKE ?", userID, paymentInNumberPrefix+"-%").
		Pluck("payment_in_number", &numbers)
	var max int64
	for _, number := range numbers {
		if seq := parsePaymentNumberSequence(number, paymentInNumberPrefix); seq > max {
			max = seq
		}
	}
	return max
}

func allocateUniquePaymentInNumber(db *gorm.DB, userID uuid.UUID, preferred string) string {
	preferred = strings.TrimSpace(preferred)
	if preferred != "" && !paymentInNumberInUse(db, userID, preferred) {
		return preferred
	}
	start := maxPaymentInSequence(db, userID) + 1
	if start < 1 {
		start = 1
	}
	for i := start; i < start+10000; i++ {
		candidate := fmt.Sprintf("%s-%04d", paymentInNumberPrefix, i)
		if !paymentInNumberInUse(db, userID, candidate) {
			return candidate
		}
	}
	return fmt.Sprintf("%s-%d", paymentInNumberPrefix, time.Now().Unix())
}

const paymentOutNumberPrefix = "POUT"

func paymentOutNumberInUse(db *gorm.DB, userID uuid.UUID, number string) bool {
	var n int64
	db.Model(&models.PaymentOut{}).Where("user_id = ? AND payment_out_number = ?", userID, number).Count(&n)
	return n > 0
}

func maxPaymentOutSequence(db *gorm.DB, userID uuid.UUID) int64 {
	var numbers []string
	db.Model(&models.PaymentOut{}).
		Where("user_id = ? AND payment_out_number LIKE ?", userID, paymentOutNumberPrefix+"-%").
		Pluck("payment_out_number", &numbers)
	var max int64
	for _, number := range numbers {
		if seq := parsePaymentNumberSequence(number, paymentOutNumberPrefix); seq > max {
			max = seq
		}
	}
	return max
}

func allocateUniquePaymentOutNumber(db *gorm.DB, userID uuid.UUID, preferred string) string {
	preferred = strings.TrimSpace(preferred)
	if preferred != "" && !paymentOutNumberInUse(db, userID, preferred) {
		return preferred
	}
	start := maxPaymentOutSequence(db, userID) + 1
	if start < 1 {
		start = 1
	}
	for i := start; i < start+10000; i++ {
		candidate := fmt.Sprintf("%s-%04d", paymentOutNumberPrefix, i)
		if !paymentOutNumberInUse(db, userID, candidate) {
			return candidate
		}
	}
	return fmt.Sprintf("%s-%d", paymentOutNumberPrefix, time.Now().Unix())
}
