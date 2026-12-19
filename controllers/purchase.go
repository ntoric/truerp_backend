package controllers

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
	"truerp/models"
	"truerp/tax"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/go-pdf/fpdf"
	"github.com/google/uuid"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
)

func GetPurchaseOrders(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var orders []models.PurchaseOrder
	query := utils.DB.Where("user_id = ?", userID).Preload("Party")

	if partyID := c.Query("party_id"); partyID != "" {
		query = query.Where("party_id = ?", partyID)
	}
	if status := c.Query("status"); status != "" {
		query = query.Where("status = ?", status)
	}
	if fromDate := c.Query("from_date"); fromDate != "" {
		query = query.Where("order_date >= ?", fromDate)
	}
	if toDate := c.Query("to_date"); toDate != "" {
		query = query.Where("order_date <= ?", toDate)
	}

	if err := query.Order("order_date DESC").Find(&orders).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch orders"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": orders})
}

func GetPurchaseOrder(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var order models.PurchaseOrder
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Party").Preload("Items").First(&order).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found"})
		return
	}

	c.JSON(http.StatusOK, order)
}

func CreatePurchaseOrder(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		PartyID      uuid.UUID  `json:"party_id" binding:"required"`
		OrderDate    time.Time  `json:"order_date" binding:"required"`
		ExpectedDate *time.Time `json:"expected_date"`
		Notes        string     `json:"notes"`
		Terms        string     `json:"terms"`
		Items        []struct {
			Description string  `json:"description" binding:"required"`
			Quantity    float64 `json:"quantity" binding:"required,gt=0"`
			UnitPrice   float64 `json:"unit_price" binding:"required"`
			TaxRate     float64 `json:"tax_rate"`
		} `json:"items" binding:"required,min=1"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var count int64
	utils.DB.Model(&models.PurchaseOrder{}).Where("user_id = ?", userID).Count(&count)

	order := models.PurchaseOrder{
		ID:           uuid.New(),
		UserID:       userID,
		PartyID:      input.PartyID,
		OrderNumber:  fmt.Sprintf("PO-%04d", count+1),
		Status:       "draft",
		OrderDate:    input.OrderDate,
		ExpectedDate: input.ExpectedDate,
		Notes:        input.Notes,
		Terms:        input.Terms,
	}

	var subTotal, taxTotal float64
	for _, item := range input.Items {
		taxAmount := item.UnitPrice * item.Quantity * (item.TaxRate / 100)
		total := item.UnitPrice*item.Quantity + taxAmount

		order.Items = append(order.Items, models.PurchaseOrderItem{
			ID:          uuid.New(),
			OrderID:     order.ID,
			Description: item.Description,
			Quantity:    item.Quantity,
			UnitPrice:   item.UnitPrice,
			TaxRate:     item.TaxRate,
			TaxAmount:   taxAmount,
			Total:       total,
		})

		subTotal += item.UnitPrice * item.Quantity
		taxTotal += taxAmount
	}

	order.SubTotal = subTotal
	order.TaxTotal = taxTotal
	order.TotalAmount = subTotal + taxTotal

	if err := utils.DB.Create(&order).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create order"})
		return
	}

	c.JSON(http.StatusCreated, order)
}

func UpdatePurchaseOrder(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var order models.PurchaseOrder
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&order).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found"})
		return
	}

	if order.Status != "draft" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Cannot edit submitted order"})
		return
	}

	var input struct {
		ExpectedDate *time.Time `json:"expected_date"`
		Notes        string     `json:"notes"`
		Terms        string     `json:"terms"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	updates := map[string]interface{}{
		"expected_date": input.ExpectedDate,
		"notes":         input.Notes,
		"terms":         input.Terms,
	}

	if err := utils.DB.Model(&order).Updates(updates).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update order"})
		return
	}

	c.JSON(http.StatusOK, order)
}

func SubmitPurchaseOrder(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var order models.PurchaseOrder
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&order).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found"})
		return
	}

	if order.Status != "draft" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Order already submitted"})
		return
	}

	order.Status = "submitted"
	utils.DB.Save(&order)

	c.JSON(http.StatusOK, order)
}

func DeletePurchaseOrder(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var order models.PurchaseOrder
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&order).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Order not found"})
		return
	}

	if order.Status != "draft" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Cannot delete submitted order"})
		return
	}

	utils.DB.Delete(&order)
	c.JSON(http.StatusOK, gin.H{"message": "Order deleted"})
}

func GetPurchaseReceipts(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var receipts []models.PurchaseReceipt
	query := utils.DB.Where("user_id = ?", userID).Preload("Party")

	if partyID := c.Query("party_id"); partyID != "" {
		query = query.Where("party_id = ?", partyID)
	}
	if status := c.Query("status"); status != "" {
		query = query.Where("status = ?", status)
	}

	if err := query.Order("receipt_date DESC").Find(&receipts).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch receipts"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": receipts})
}

func GetPurchaseReceipt(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var receipt models.PurchaseReceipt
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Party").Preload("Items").First(&receipt).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Receipt not found"})
		return
	}

	c.JSON(http.StatusOK, receipt)
}

func CreatePurchaseReceipt(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		PurchaseOrderID *uuid.UUID `json:"purchase_order_id"`
		PartyID         uuid.UUID  `json:"party_id" binding:"required"`
		ReceiptDate     time.Time  `json:"receipt_date" binding:"required"`
		Notes           string     `json:"notes"`
		Items           []struct {
			Description string               `json:"description" binding:"required"`
			Quantity    float64              `json:"quantity" binding:"required,gt=0"`
			UnitPrice   float64              `json:"unit_price" binding:"required"`
			TaxRate     float64              `json:"tax_rate"`
			BatchNo     string               `json:"batch_no"`
			MfgDate     *models.FlexibleTime `json:"mfg_date"`
			ExpDate     *models.FlexibleTime `json:"exp_date"`
		} `json:"items" binding:"required,min=1"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var count int64
	utils.DB.Model(&models.PurchaseReceipt{}).Where("user_id = ?", userID).Count(&count)

	receipt := models.PurchaseReceipt{
		ID:              uuid.New(),
		UserID:          userID,
		PurchaseOrderID: input.PurchaseOrderID,
		PartyID:         input.PartyID,
		ReceiptNumber:   fmt.Sprintf("GRN-%04d", count+1),
		Status:          "draft",
		ReceiptDate:     input.ReceiptDate,
		Notes:           input.Notes,
	}

	var subTotal, taxTotal float64
	for _, item := range input.Items {
		taxAmount := item.UnitPrice * item.Quantity * (item.TaxRate / 100)
		total := item.UnitPrice*item.Quantity + taxAmount

		receipt.Items = append(receipt.Items, models.PurchaseReceiptItem{
			ID:          uuid.New(),
			ReceiptID:   receipt.ID,
			Description: item.Description,
			Quantity:    item.Quantity,
			UnitPrice:   item.UnitPrice,
			TaxRate:     item.TaxRate,
			TaxAmount:   taxAmount,
			Total:       total,
			BatchNo:     item.BatchNo,
			MfgDate:     item.MfgDate.Ptr(),
			ExpDate:     item.ExpDate.Ptr(),
		})

		subTotal += item.UnitPrice * item.Quantity
		taxTotal += taxAmount
	}

	receipt.SubTotal = subTotal
	receipt.TaxTotal = taxTotal
	receipt.TotalAmount = subTotal + taxTotal

	if err := utils.DB.Create(&receipt).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create receipt"})
		return
	}

	c.JSON(http.StatusCreated, receipt)
}

func SubmitPurchaseReceipt(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var receipt models.PurchaseReceipt
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Items").First(&receipt).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Receipt not found"})
		return
	}

	if receipt.Status != "draft" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Receipt already submitted"})
		return
	}

	for _, item := range receipt.Items {
		entry := models.StockEntry{
			ID:         uuid.New(),
			UserID:     userID,
			ItemName:   item.Description,
			EntryType:  "purchase",
			Quantity:   item.Quantity,
			BalanceQty: 0,
			CostPrice:  item.UnitPrice,
			BatchNo:    item.BatchNo,
			MfgDate:    item.MfgDate,
			ExpDate:    item.ExpDate,
			EntryDate:  receipt.ReceiptDate,
		}
		utils.DB.Create(&entry)
	}

	receipt.Status = "submitted"
	utils.DB.Save(&receipt)

	c.JSON(http.StatusOK, receipt)
}

func GetPurchaseBills(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	search := strings.TrimSpace(c.Query("search"))

	query := utils.DB.Model(&models.PurchaseBill{}).Where("user_id = ?", userID)

	if partyID := c.Query("party_id"); partyID != "" {
		query = query.Where("party_id = ?", partyID)
	}
	if status := c.Query("status"); status != "" {
		query = query.Where("status = ?", status)
	}
	// payable=true limits to bills that still owe money: not fully paid and
	// with a positive balance (derived from total - paid in case balance_due
	// is stale on older rows).
	if payable := c.Query("payable"); payable == "true" || payable == "1" {
		query = query.Where("status NOT IN ?", []string{"paid", "draft", "cancelled"}).
			Where("(balance_due > 0 OR total_amount - COALESCE(paid_amount, 0) > 0)")
	}
	if fromDate := c.Query("from_date"); fromDate != "" {
		query = query.Where(utils.SQLDateGTE("bill_date"), fromDate)
	}
	if toDate := c.Query("to_date"); toDate != "" {
		query = query.Where(utils.SQLDateLTE("bill_date"), toDate)
	}
	// Search bill number or party name (case-insensitive on both dialects)
	if search != "" {
		like := "%" + strings.ToLower(search) + "%"
		query = query.Where(
			"LOWER(purchase_bills.bill_number) LIKE ? OR purchase_bills.party_id IN (SELECT id FROM parties WHERE LOWER(name) LIKE ?)",
			like, like,
		)
	}

	dir := "DESC"
	if strings.EqualFold(c.Query("order"), "asc") {
		dir = "ASC"
	}
	switch c.Query("sort") {
	case "bill_number":
		// Natural-ish ordering so BILL-9 sorts before BILL-10 on both dialects.
		query = query.Order("length(bill_number) " + dir).Order("bill_number " + dir)
	case "status":
		query = query.Order("status " + dir).Order("bill_date " + dir + ", created_at " + dir)
	case "total_amount":
		query = query.Order("total_amount " + dir).Order("bill_date " + dir + ", created_at " + dir)
	case "bill_date":
		query = query.Order("bill_date " + dir + ", created_at " + dir)
	default:
		query = query.Order("bill_date DESC, created_at DESC")
	}

	bills := make([]models.PurchaseBill, 0)

	// Paginated mode (opt-in via page/per_page) returns an envelope so large
	// ledgers don't need to serialize the whole table per request.
	// per_page <= 0 returns every matching row (used by CSV export).
	if c.Query("page") != "" || c.Query("per_page") != "" {
		page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
		if page < 1 {
			page = 1
		}
		perPage, _ := strconv.Atoi(c.DefaultQuery("per_page", "25"))

		var total int64
		if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch bills"})
			return
		}

		pageQuery := query.Preload("Party")
		if perPage > 0 {
			pageQuery = pageQuery.Limit(perPage).Offset((page - 1) * perPage)
		}
		if err := pageQuery.Find(&bills).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch bills"})
			return
		}

		c.JSON(http.StatusOK, gin.H{
			"bills":    bills,
			"total":    total,
			"page":     page,
			"per_page": perPage,
		})
		return
	}

	// Legacy unpaginated response for screens that consume the whole list.
	if err := query.Preload("Party").Find(&bills).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch bills"})
		return
	}

	c.JSON(http.StatusOK, bills)
}

func CreatePurchaseBill(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		PurchaseReceiptID     *uuid.UUID                `json:"purchase_receipt_id"`
		PartyID               uuid.UUID                 `json:"party_id" binding:"required"`
		BillNumber            string                    `json:"bill_number" binding:"required"`
		BillDate              time.Time                 `json:"bill_date" binding:"required"`
		DueDate               *time.Time                `json:"due_date"`
		WarehouseID           *uuid.UUID                `json:"warehouse_id"`
		TotalAmount           float64                   `json:"total_amount"` // 0 allowed (esp. drafts / zero-priced lines)
		PaidAmount            float64                   `json:"paid_amount"`
		BalanceDue            float64                   `json:"balance_due"`
		PaymentMode           string                    `json:"payment_mode"`
		BankAccountID         *uuid.UUID                `json:"bank_account_id"`
		PaymentSplits         []models.PaymentSplit     `json:"payment_splits"`
		Status                string                    `json:"status"`
		Notes                 string                    `json:"notes"`
		Signature             string                    `json:"signature"`
		TaxExempt             bool                      `json:"tax_exempt"`
		ReverseCharge         bool                      `json:"reverse_charge"`
		InvoiceDiscount       float64                   `json:"invoice_discount"`
		AdditionalCharges     float64                   `json:"additional_charges"`
		AdditionalChargeItems []models.AdditionalCharge `json:"additional_charge_items"`
		ClientBillID          *uuid.UUID                `json:"client_bill_id"`
		Items                 []struct {
			ProductID     *uuid.UUID           `json:"product_id"`
			ItemCode      string               `json:"item_code"`
			Description   string               `json:"description" binding:"required"`
			Quantity      models.FlexibleFloat `json:"quantity" binding:"required"`
			Unit          string               `json:"unit"`
			UnitPrice     models.FlexibleFloat `json:"unit_price"`
			Discount      models.FlexibleFloat `json:"discount"`
			TaxRate       models.FlexibleFloat `json:"tax_rate"`
			TaxCategory   string               `json:"tax_category"`
			MRP           models.FlexibleFloat `json:"mrp"`
			SalePrice     models.FlexibleFloat `json:"sale_price"`
			HSNCode       string               `json:"hsn_code"`
			BatchNo       string               `json:"batch_no"`
			MfgDate       *models.FlexibleTime `json:"mfg_date"`
			ExpDate       *models.FlexibleTime `json:"exp_date"`
			IsNewItem     bool                 `json:"is_new_item"`
			Category      string               `json:"category"`
			ClientItemRef *string              `json:"client_item_ref"`
		} `json:"items" binding:"required,min=1"`
	}

	// Keep the raw body: an idempotent hit on a draft replays it as an update.
	rawBody, err := io.ReadAll(c.Request.Body)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request body"})
		return
	}
	c.Request.Body = io.NopCloser(bytes.NewReader(rawBody))
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Idempotency: a retry with the same client_bill_id (or Idempotency-Key
	// header) returns the already-saved bill instead of creating a duplicate.
	// This guards against network drops after the bill was successfully saved
	// but before the client received the response.
	if input.ClientBillID == nil || *input.ClientBillID == uuid.Nil {
		if headerID := parseOptionalUUID(c.GetHeader("Idempotency-Key")); headerID != uuid.Nil {
			input.ClientBillID = &headerID
		}
	}
	if input.ClientBillID != nil && *input.ClientBillID != uuid.Nil {
		if existing, ok := findPurchaseBillByClientBillID(userID, *input.ClientBillID); ok {
			// The match is the form's own autosaved draft (its POST landed
			// but the client never learned the id, e.g. a timed-out
			// response). Returning it as-is would report success while the
			// bill stays a draft with no payment — apply this save to it.
			if existing.Status == "draft" {
				c.Request.Body = io.NopCloser(bytes.NewReader(rawBody))
				c.Params = append(c.Params, gin.Param{Key: "id", Value: existing.ID.String()})
				UpdatePurchaseBill(c)
				return
			}
			attachPurchaseBillPaymentSplits(utils.DB, existing)
			c.JSON(http.StatusOK, existing)
			return
		}
	}

	chargeItems, err := models.NormalizeAdditionalCharges(input.AdditionalChargeItems)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if len(chargeItems) > 0 {
		// Labelled rows are authoritative; keep the aggregate in sync.
		input.AdditionalCharges = models.SumAdditionalCharges(chargeItems)
	}

	status := input.Status
	if status == "" {
		status = "unpaid"
	}
	if status == "cancelled" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "A new purchase bill cannot be created as cancelled"})
		return
	}

	// Draft bills may omit batch numbers so line items can be autosaved while editing.
	if status != "draft" {
		for _, item := range input.Items {
			if err := validateBatchedProductRequiresBatch(userID, item.ProductID, item.BatchNo, item.Description); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
		}
	}

	if err := validateUserBankAccount(userID, input.BankAccountID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account"})
		return
	}

	warehouseID := input.WarehouseID
	if warehouseID == nil || *warehouseID == uuid.Nil {
		defaultWH := resolveDefaultWarehouseID(userID)
		if defaultWH != uuid.Nil {
			warehouseID = &defaultWH
		}
	} else {
		var warehouse models.Warehouse
		if err := utils.DB.Where("user_id = ? AND id = ?", userID, *warehouseID).First(&warehouse).Error; err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid warehouse"})
			return
		}
	}

	bill := models.PurchaseBill{
		ID:                    uuid.New(),
		UserID:                userID,
		PurchaseReceiptID:     input.PurchaseReceiptID,
		PartyID:               input.PartyID,
		VendorID:              &input.PartyID,
		BillNumber:            input.BillNumber,
		BillDate:              input.BillDate,
		DueDate:               input.DueDate,
		WarehouseID:           warehouseID,
		StockStatus:           "none",
		Status:                status,
		TaxExempt:             input.TaxExempt,
		InvoiceDiscount:       input.InvoiceDiscount,
		AdditionalCharges:     input.AdditionalCharges,
		AdditionalChargeItems: chargeItems,
		ClientBillID:          input.ClientBillID,
		TotalAmount:           input.TotalAmount,
		PaidAmount:            input.PaidAmount,
		BalanceDue: func() float64 {
			due := input.TotalAmount - input.PaidAmount
			if due < 0 {
				return 0
			}
			return due
		}(),
		PaymentMode:   input.PaymentMode,
		BankAccountID: input.BankAccountID,
		Notes:         input.Notes,
		Signature:     input.Signature,
	}

	// Resolve the paid amount into per-tender splits; for a paid bill the
	// splits always cover the full total. Sets bill.PaymentSplits,
	// PaidAmount, PaymentMode and BankAccountID.
	if err := finalizePurchaseBillPaymentSplits(userID, &bill, input.PaymentSplits, input.PaymentMode, input.BankAccountID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account for payment method"})
		return
	}
	if due := bill.TotalAmount - bill.PaidAmount; due > 0 {
		bill.BalanceDue = due
	} else {
		bill.BalanceDue = 0
	}

	purchaseCtx, purchaseSettings := purchaseTaxContext(userID, input.ReverseCharge)
	bill.TaxRegime = purchaseSettings.Regime
	bill.Currency = tax.CurrencyFor(tax.ParseRegime(purchaseSettings.Regime), purchaseSettings.Country)
	bill.ReverseCharge = input.ReverseCharge
	var subTotal, taxTotal float64
	for _, item := range input.Items {
		qty := item.Quantity.Float64()
		unitPrice := item.UnitPrice.Float64()
		discount := item.Discount.Float64()
		if qty <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Item quantity must be greater than 0"})
			return
		}

		lr := purchaseLineTax(purchaseCtx, input.TaxExempt, qty, unitPrice, discount, item.TaxRate.Float64(), item.TaxCategory)
		itemTotal, taxRate, taxAmount, total := lr.Gross, lr.TaxRate, lr.Tax, lr.Total

		bill.Items = append(bill.Items, models.PurchaseBillItem{
			ID:            uuid.New(),
			BillID:        bill.ID,
			ProductID:     item.ProductID,
			ItemCode:      item.ItemCode,
			Description:   item.Description,
			Quantity:      qty,
			Unit:          item.Unit,
			UnitPrice:     unitPrice,
			Discount:      discount,
			TaxRate:       taxRate,
			TaxAmount:     taxAmount,
			TaxCategory:   lr.Category,
			Total:         total,
			MRP:           item.MRP.Float64(),
			SalePrice:     item.SalePrice.Float64(),
			HSNCode:       item.HSNCode,
			BatchNo:       item.BatchNo,
			MfgDate:       item.MfgDate.Ptr(),
			ExpDate:       item.ExpDate.Ptr(),
			IsNewItem:     item.IsNewItem,
			Category:      item.Category,
			ClientItemRef: item.ClientItemRef,
		})

		subTotal += itemTotal
		taxTotal += taxAmount
	}

	bill.SubTotal = subTotal
	bill.TaxTotal = taxTotal

	// Wrap bill + accounting + payment + stock in a single transaction so a
	// failure in any step rolls back the whole save (no orphan products or
	// half-saved bills when the network drops mid-save).
	if err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&bill).Error; err != nil {
			return err
		}

		if bill.Status != "draft" {
			if err := postPurchaseBillAccounting(tx, userID, &bill); err != nil {
				return err
			}

			// A bill increases what we owe the party: negative delta (payable).
			// The linked payment out below adds back the paid portion, leaving
			// the party balance at -(total - paid) = -balance_due.
			if err := adjustPartyBalance(tx, userID, bill.PartyID, -bill.TotalAmount); err != nil {
				return err
			}

			// Full invoice amount is purchase expense (Dr Purchases / Cr AP).
			// Paid amount auto-creates Payment Out and reduces AP; unpaid remains Accounts Payable.
			if bill.PaidAmount > 0 {
				notes := fmt.Sprintf("Auto-created from purchase bill %s", bill.BillNumber)
				if err := createLinkedPurchasePaymentOut(tx, userID, &bill, bill.PaidAmount, bill.BillDate, notes); err != nil {
					return err
				}
			}
		}

		if err := createPendingPurchaseStockEntriesTx(tx, userID, &bill); err != nil {
			return err
		}
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create bill"})
		return
	}

	c.JSON(http.StatusCreated, bill)
}

// findPurchaseBillByClientBillID returns an already-saved bill matching the
// frontend-supplied client_bill_id, enabling idempotent retries of bill
// creation. Mirrors findInvoiceByClientSaleID.
func findPurchaseBillByClientBillID(userID uuid.UUID, clientBillID uuid.UUID) (*models.PurchaseBill, bool) {
	if clientBillID == uuid.Nil {
		return nil, false
	}
	var bill models.PurchaseBill
	err := utils.DB.Where("user_id = ? AND client_bill_id = ?", userID, clientBillID).
		Preload("Party").
		Preload("Items").
		First(&bill).Error
	if err != nil {
		return nil, false
	}
	return &bill, true
}

func GetPurchaseBill(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var bill models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Party").Preload("Items").First(&bill).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Bill not found"})
		return
	}

	attachPurchaseBillPaymentSplits(utils.DB, &bill)
	c.JSON(http.StatusOK, bill)
}

// purchaseInvoiceDir returns the directory where local purchase invoice PDFs
// are stored. Defaults to "<local_storage_path>/purchase-invoices" but can be
// overridden with the PURCHASE_INVOICE_DIR environment variable.
func purchaseInvoiceDir() string {
	if dir := os.Getenv("PURCHASE_INVOICE_DIR"); dir != "" {
		return dir
	}
	base := os.Getenv("LOCAL_STORAGE_PATH")
	if base == "" {
		base = "uploads"
	}
	return filepath.Join(base, "purchase-invoices")
}

// sanitizeInvoiceName replaces characters that are unsafe in filenames with
// underscores, matching the naming convention used when placing invoice
// PDFs in the directory (e.g. "MARKET PURCHASE_Purchase_128.pdf" →
// "MARKET_PURCHASE_Purchase_128.pdf").
func sanitizeInvoiceName(name string) string {
	r := strings.NewReplacer(" ", "_", "/", "_", "\\", "_", ":", "_", "*", "_", "?", "_", "\"", "_", "<", "_", ">", "_", "|", "_")
	return r.Replace(name)
}

// findPurchaseInvoiceFile searches the invoice directory for a PDF matching
// the bill's party name and purchase number. The expected filename pattern is
// "<PartyName>_Purchase_<PurchaseNo>.pdf" (e.g.
// "MARKET_PURCHASE_Purchase_128.pdf"). The match is case-insensitive.
func findPurchaseInvoiceFile(bill *models.PurchaseBill) (string, bool) {
	dir := purchaseInvoiceDir()

	// Extract the raw purchase number from the bill number. Bill numbers are
	// stored as "P-0128" but the invoice files use the raw number ("128").
	purchaseNo := bill.BillNumber
	if strings.HasPrefix(purchaseNo, "P-") {
		purchaseNo = strings.TrimPrefix(purchaseNo, "P-")
		// Strip leading zeros for matching.
		purchaseNo = strings.TrimLeft(purchaseNo, "0")
		if purchaseNo == "" {
			purchaseNo = "0"
		}
	}

	partyName := ""
	if bill.Party.Name != "" {
		partyName = bill.Party.Name
	}

	// Build the expected filename.
	pattern := fmt.Sprintf("%s_Purchase_%s", sanitizeInvoiceName(partyName), purchaseNo)

	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", false
	}

	// Case-insensitive match on the base name (without extension).
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		ext := filepath.Ext(name)
		if !strings.EqualFold(ext, ".pdf") {
			continue
		}
		base := strings.TrimSuffix(name, ext)
		if strings.EqualFold(base, pattern) {
			return filepath.Join(dir, name), true
		}
	}
	return "", false
}

// GetPurchaseBillInvoiceFile serves the local invoice PDF for a purchase bill
// if one exists in the invoice directory. Returns JSON with the file URL when
// found, or the available fallbacks (source_url) when not.
//
// GET /api/v1/purchase/bills/:id/invoice-file
func GetPurchaseBillInvoiceFile(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var bill models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Party").First(&bill).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Bill not found"})
		return
	}

	// 1. Check the local invoice directory.
	if filePath, ok := findPurchaseInvoiceFile(&bill); ok {
		c.JSON(http.StatusOK, gin.H{
			"found":     true,
			"source":    "local",
			"file_url":  fmt.Sprintf("/purchase/bills/%s/invoice-file/serve", id),
			"file_name": filepath.Base(filePath),
		})
		return
	}

	// 2. Fall back to the myBillBook source URL.
	if bill.SourceURL != "" {
		c.JSON(http.StatusOK, gin.H{
			"found":      true,
			"source":     "mybillbook",
			"source_url": bill.SourceURL,
		})
		return
	}

	// 3. No invoice available.
	c.JSON(http.StatusOK, gin.H{
		"found": false,
		"error": "No invoice file found. Place a PDF named \"" + sanitizeInvoiceName(bill.Party.Name) + "_Purchase_" + strings.TrimPrefix(bill.BillNumber, "P-") + ".pdf\" in the invoice directory.",
	})
}

// ServePurchaseBillInvoiceFile streams the local invoice PDF file.
//
// GET /api/v1/purchase/bills/:id/invoice-file/serve
func ServePurchaseBillInvoiceFile(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var bill models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Party").First(&bill).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Bill not found"})
		return
	}

	filePath, ok := findPurchaseInvoiceFile(&bill)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice file not found"})
		return
	}

	c.Header("Content-Type", "application/pdf")
	c.Header("Content-Disposition", fmt.Sprintf("inline; filename=\"%s\"", filepath.Base(filePath)))
	c.File(filePath)
}

func UpdatePurchaseBill(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var bill models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&bill).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Bill not found"})
		return
	}
	if bill.Status == "cancelled" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "A cancelled purchase bill cannot be edited"})
		return
	}
	// Rebuild the tender breakdown from linked payment outs (falling back to
	// the stored splits) so a missing payment_splits in the update body keeps
	// the existing methods and the mark-as-paid shortcut replays them.
	attachPurchaseBillPaymentSplits(utils.DB, &bill)

	var input struct {
		PartyID               uuid.UUID                 `json:"party_id"`
		BillNumber            string                    `json:"bill_number"`
		BillDate              time.Time                 `json:"bill_date"`
		DueDate               *time.Time                `json:"due_date"`
		WarehouseID           *uuid.UUID                `json:"warehouse_id"`
		TotalAmount           float64                   `json:"total_amount"`
		PaidAmount            float64                   `json:"paid_amount"`
		BalanceDue            float64                   `json:"balance_due"`
		PaymentMode           string                    `json:"payment_mode"`
		BankAccountID         *uuid.UUID                `json:"bank_account_id"`
		PaymentSplits         []models.PaymentSplit     `json:"payment_splits"`
		Status                string                    `json:"status"`
		Notes                 string                    `json:"notes"`
		Signature             string                    `json:"signature"`
		TaxExempt             bool                      `json:"tax_exempt"`
		ReverseCharge         bool                      `json:"reverse_charge"`
		InvoiceDiscount       float64                   `json:"invoice_discount"`
		AdditionalCharges     float64                   `json:"additional_charges"`
		AdditionalChargeItems []models.AdditionalCharge `json:"additional_charge_items"`
		Items                 []struct {
			ProductID     *uuid.UUID           `json:"product_id"`
			ItemCode      string               `json:"item_code"`
			Description   string               `json:"description"`
			Quantity      models.FlexibleFloat `json:"quantity"`
			Unit          string               `json:"unit"`
			UnitPrice     models.FlexibleFloat `json:"unit_price"`
			Discount      models.FlexibleFloat `json:"discount"`
			TaxRate       models.FlexibleFloat `json:"tax_rate"`
			TaxCategory   string               `json:"tax_category"`
			MRP           models.FlexibleFloat `json:"mrp"`
			SalePrice     models.FlexibleFloat `json:"sale_price"`
			HSNCode       string               `json:"hsn_code"`
			BatchNo       string               `json:"batch_no"`
			MfgDate       *models.FlexibleTime `json:"mfg_date"`
			ExpDate       *models.FlexibleTime `json:"exp_date"`
			IsNewItem     bool                 `json:"is_new_item"`
			Category      string               `json:"category"`
			ClientItemRef *string              `json:"client_item_ref"`
		} `json:"items"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Cancelling has its own endpoint that reverses stock, payments and the
	// payable; a plain edit must not flip the status behind its back.
	if input.Status == "cancelled" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Use the cancel action to cancel a purchase bill"})
		return
	}

	chargeItems, err := models.NormalizeAdditionalCharges(input.AdditionalChargeItems)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Draft bills may omit batch numbers so line items can be autosaved while editing.
	if input.Status != "draft" {
		for _, item := range input.Items {
			if err := validateBatchedProductRequiresBatch(userID, item.ProductID, item.BatchNo, item.Description); err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
		}
	}

	// Status-only "mark as paid" from the list page (no items / totals in body).
	if input.Status == "paid" && len(input.Items) == 0 && input.TotalAmount == 0 && bill.TotalAmount > 0 {
		previousBillNumber := bill.BillNumber
		previousPartyID := bill.PartyID
		bill.Status = "paid"
		bill.PaidAmount = bill.TotalAmount
		bill.BalanceDue = 0
		if err := utils.DB.Model(&bill).Updates(map[string]interface{}{
			"status":      "paid",
			"paid_amount": bill.TotalAmount,
			"balance_due": 0,
		}).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update bill"})
			return
		}
		// Reverse existing linked payment outs, then create a single fresh one.
		reversalBill := models.PurchaseBill{
			ID:         bill.ID,
			PartyID:    previousPartyID,
			BillNumber: previousBillNumber,
		}
		if err := reverseLinkedPurchasePaymentOuts(utils.DB, userID, &reversalBill); err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Bill updated but failed to reverse existing payment outs"})
			return
		}
		if bill.PaidAmount > 0 {
			notes := fmt.Sprintf("Auto-created from purchase bill %s (mark paid)", bill.BillNumber)
			if err := createLinkedPurchasePaymentOut(utils.DB, userID, &bill, bill.PaidAmount, bill.BillDate, notes); err != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Bill updated but failed to create payment out"})
				return
			}
		}
		attachPurchaseBillPaymentSplits(utils.DB, &bill)
		c.JSON(http.StatusOK, bill)
		return
	}

	if err := validateUserBankAccount(userID, input.BankAccountID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account"})
		return
	}

	previousBillNumber := bill.BillNumber
	previousPartyID := bill.PartyID
	previousStatus := bill.Status
	previousTotal := bill.TotalAmount

	warehouseID := input.WarehouseID
	if warehouseID == nil || *warehouseID == uuid.Nil {
		if bill.WarehouseID != nil {
			warehouseID = bill.WarehouseID
		} else {
			defaultWH := resolveDefaultWarehouseID(userID)
			if defaultWH != uuid.Nil {
				warehouseID = &defaultWH
			}
		}
	} else {
		var warehouse models.Warehouse
		if err := utils.DB.Where("user_id = ? AND id = ?", userID, *warehouseID).First(&warehouse).Error; err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid warehouse"})
			return
		}
	}

	// Update bill fields
	bill.PartyID = input.PartyID
	bill.VendorID = &input.PartyID
	bill.BillNumber = input.BillNumber
	bill.BillDate = input.BillDate
	bill.DueDate = input.DueDate
	bill.WarehouseID = warehouseID
	bill.TotalAmount = input.TotalAmount
	bill.PaidAmount = input.PaidAmount
	if due := input.TotalAmount - input.PaidAmount; due > 0 {
		bill.BalanceDue = due
	} else {
		bill.BalanceDue = 0
	}
	bill.PaymentMode = input.PaymentMode
	bill.BankAccountID = input.BankAccountID
	bill.Status = input.Status
	bill.Notes = input.Notes
	bill.Signature = input.Signature
	bill.TaxExempt = input.TaxExempt
	bill.InvoiceDiscount = input.InvoiceDiscount
	if input.AdditionalChargeItems != nil {
		// Labelled rows are authoritative; keep the aggregate in sync.
		if len(chargeItems) == 0 {
			bill.AdditionalChargeItems = nil
		} else {
			bill.AdditionalChargeItems = chargeItems
		}
		bill.AdditionalCharges = models.SumAdditionalCharges(chargeItems)
	} else {
		bill.AdditionalCharges = input.AdditionalCharges
	}

	// Resolve the paid amount into per-tender splits (one PaymentOut per
	// split is written below); a "paid" bill always splits the full total.
	if err := finalizePurchaseBillPaymentSplits(userID, &bill, input.PaymentSplits, input.PaymentMode, input.BankAccountID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account for payment method"})
		return
	}
	if due := bill.TotalAmount - bill.PaidAmount; due > 0 {
		bill.BalanceDue = due
	} else {
		bill.BalanceDue = 0
	}

	// Validate quantities before opening the transaction so a bad payload
	// cannot hold a row lock or leave the bill with no lines.
	for _, item := range input.Items {
		if item.Quantity.Float64() <= 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Item quantity must be greater than 0"})
			return
		}
	}

	// Wrap lock + item replace + stock reset + bill save + payment reversal
	// in a single transaction. Item delete used to run outside this tx, so
	// overlapping draft-autosave and Save PUTs could each insert a full copy
	// of the lines (duplicate purchase_bill_items).
	if err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := lockPurchaseBillRow(tx, userID, bill.ID); err != nil {
			return err
		}

		// Capture existing client_item_ref -> product_id mapping BEFORE deleting
		// old items. On a retry after a lost response, the frontend still sends
		// is_new_item=true with no product_id for lines whose product was already
		// created on the previous (unacknowledged) save. Restoring the product_id
		// here prevents ensureProductForAdhocItem from creating a duplicate.
		var existingItems []models.PurchaseBillItem
		if err := tx.Where("bill_id = ?", bill.ID).Find(&existingItems).Error; err != nil {
			return err
		}
		productIDByRef := make(map[string]uuid.UUID)
		for _, ei := range existingItems {
			if ei.ClientItemRef != nil && ei.ProductID != nil {
				productIDByRef[*ei.ClientItemRef] = *ei.ProductID
			}
		}

		// Edits keep the regime the bill was entered under.
		purchaseCtx, _ := purchaseTaxContext(userID, input.ReverseCharge)
		if tax.ParseRegime(bill.TaxRegime) != tax.ParseRegime(string(purchaseCtx.Regime)) {
			if tax.ParseRegime(bill.TaxRegime) == tax.RegimeVAT {
				purchaseCtx.Regime = tax.RegimeVAT
			} else {
				purchaseCtx = tax.Context{Regime: tax.RegimeGST, GSTScheme: tax.GSTRegular, ReverseCharge: input.ReverseCharge}
			}
		}
		bill.ReverseCharge = input.ReverseCharge
		var subTotal, taxTotal float64
		bill.Items = nil
		for _, item := range input.Items {
			qty := item.Quantity.Float64()
			unitPrice := item.UnitPrice.Float64()
			discount := item.Discount.Float64()

			lr := purchaseLineTax(purchaseCtx, input.TaxExempt, qty, unitPrice, discount, item.TaxRate.Float64(), item.TaxCategory)
			itemTotal, taxRate, taxAmount, total := lr.Gross, lr.TaxRate, lr.Tax, lr.Total

			// Restore product_id for new-item lines whose product was already
			// created on a previous save (matched by client_item_ref). This keeps
			// the line linked to the same product instead of creating a duplicate.
			resolvedProductID := item.ProductID
			isNewItem := item.IsNewItem
			if isNewItem && resolvedProductID == nil && item.ClientItemRef != nil {
				if existingPID, ok := productIDByRef[*item.ClientItemRef]; ok {
					resolvedProductID = &existingPID
					isNewItem = false
				}
			}

			bill.Items = append(bill.Items, models.PurchaseBillItem{
				ID:            uuid.New(),
				BillID:        bill.ID,
				ProductID:     resolvedProductID,
				ItemCode:      item.ItemCode,
				Description:   item.Description,
				Quantity:      qty,
				Unit:          item.Unit,
				UnitPrice:     unitPrice,
				Discount:      discount,
				TaxRate:       taxRate,
				TaxAmount:     taxAmount,
				TaxCategory:   lr.Category,
				Total:         total,
				MRP:           item.MRP.Float64(),
				SalePrice:     item.SalePrice.Float64(),
				HSNCode:       item.HSNCode,
				BatchNo:       item.BatchNo,
				MfgDate:       item.MfgDate.Ptr(),
				ExpDate:       item.ExpDate.Ptr(),
				IsNewItem:     isNewItem,
				Category:      item.Category,
				ClientItemRef: item.ClientItemRef,
			})

			subTotal += itemTotal
			taxTotal += taxAmount
		}

		bill.SubTotal = subTotal
		bill.TaxTotal = taxTotal

		// Reset linked stock entries so edits re-apply inventory immediately
		if err := removePurchaseStockEntriesTx(tx, userID, bill.ID); err != nil {
			return err
		}

		if err := tx.Omit("Items").Save(&bill).Error; err != nil {
			return err
		}
		if err := replacePurchaseBillItemsTx(tx, bill.ID, bill.Items); err != nil {
			return err
		}

		// Reverse all existing linked payment outs using the previous bill state,
		// then create fresh payment outs for the new paid amount (if > 0).
		// A draft moves no money — like CreatePurchaseBill, it only keeps the
		// chosen splits on the bill until it is saved for real. Without this,
		// every draft autosave paid the bill from the form's default tender
		// (Cash) and the chosen bank was only hit on the final save.
		reversalBill := models.PurchaseBill{
			ID:         bill.ID,
			PartyID:    previousPartyID,
			BillNumber: previousBillNumber,
		}
		if err := reverseLinkedPurchasePaymentOuts(tx, userID, &reversalBill); err != nil {
			return err
		}
		if bill.PaidAmount > 0 && bill.Status != "draft" {
			notes := fmt.Sprintf("Auto-created from purchase bill %s (payment update)", bill.BillNumber)
			if err := createLinkedPurchasePaymentOut(tx, userID, &bill, bill.PaidAmount, bill.BillDate, notes); err != nil {
				return err
			}
		}

		// Keep the GL journal in sync with the edited bill: reverse the old
		// Dr Purchases / Cr AP posting and re-post with the new totals.
		if err := reverseAccountingByRef(tx, userID, "purchase_bill", bill.ID); err != nil {
			return err
		}
		if bill.Status != "draft" {
			if err := postPurchaseBillAccounting(tx, userID, &bill); err != nil {
				return err
			}
		}

		// A non-draft bill contributes -TotalAmount to the party balance
		// (payable). Delta-adjust when the party is unchanged; move the whole
		// effect when the bill was reassigned to a different party.
		oldDocDelta := 0.0
		if previousStatus != "draft" {
			oldDocDelta = -previousTotal
		}
		newDocDelta := 0.0
		if bill.Status != "draft" {
			newDocDelta = -bill.TotalAmount
		}
		if previousPartyID == bill.PartyID {
			if err := adjustPartyBalance(tx, userID, bill.PartyID, newDocDelta-oldDocDelta); err != nil {
				return err
			}
		} else {
			if err := adjustPartyBalance(tx, userID, previousPartyID, -oldDocDelta); err != nil {
				return err
			}
			if err := adjustPartyBalance(tx, userID, bill.PartyID, newDocDelta); err != nil {
				return err
			}
		}

		if err := createPendingPurchaseStockEntriesTx(tx, userID, &bill); err != nil {
			return err
		}
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update bill"})
		return
	}

	c.JSON(http.StatusOK, bill)
}

func lockPurchaseBillRow(tx *gorm.DB, userID, billID uuid.UUID) error {
	q := tx.Model(&models.PurchaseBill{}).Where("user_id = ? AND id = ?", userID, billID)
	if utils.IsPostgres() {
		var row models.PurchaseBill
		return q.Clauses(clause.Locking{Strength: "UPDATE"}).First(&row).Error
	}
	// SQLite does not honor SELECT FOR UPDATE. Touch the row so this
	// transaction takes the write lock before replacing line items.
	res := q.UpdateColumn("updated_at", time.Now())
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// replacePurchaseBillItemsTx deletes all lines for a bill and inserts the
// replacement set in the same transaction. Callers must already hold a lock
// on the parent bill (see lockPurchaseBillRow) so concurrent PUTs serialize
// as replace-not-append.
func replacePurchaseBillItemsTx(tx *gorm.DB, billID uuid.UUID, items []models.PurchaseBillItem) error {
	if err := tx.Where("bill_id = ?", billID).Delete(&models.PurchaseBillItem{}).Error; err != nil {
		return err
	}
	if len(items) == 0 {
		return nil
	}
	return tx.Create(&items).Error
}

func DeletePurchaseBill(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var bill models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&bill).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Bill not found"})
		return
	}

	if bill.Status == "paid" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Cannot delete paid bill"})
		return
	}

	if err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := removePurchaseStockEntriesTx(tx, userID, bill.ID); err != nil {
			return err
		}

		// Restore cash/bank + AP and party balance for any payments made
		// against this bill (partial bills can carry payment outs).
		if err := reverseLinkedPurchasePaymentOuts(tx, userID, &bill); err != nil {
			return err
		}

		// Undo the Dr Purchases / Cr AP journal posted at creation.
		if err := reverseAccountingByRef(tx, userID, "purchase_bill", bill.ID); err != nil {
			return err
		}

		// Restore the payable a non-draft bill had added to the party. A
		// cancelled bill already gave it back when it was cancelled.
		if bill.Status != "draft" && bill.Status != "cancelled" {
			if err := adjustPartyBalance(tx, userID, bill.PartyID, bill.TotalAmount); err != nil {
				return err
			}
		}

		return tx.Delete(&bill).Error
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete bill"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"message": "Bill deleted"})
}

func GetPurchaseBillStats(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var stats struct {
		TotalPurchase float64 `json:"total_purchase"`
		Paid          float64 `json:"paid"`
		Unpaid        float64 `json:"unpaid"`
	}

	// Fresh queries each time — reusing one GORM chain stacked status
	// filters and under-counted paid/unpaid (especially partial bills).
	// Exclude drafts and cancelled bills from financial stats so incomplete or
	// voided bills don't inflate totals.
	qTotal := utils.DB.Model(&models.PurchaseBill{}).Where("user_id = ? AND status NOT IN ?", userID, []string{"draft", "cancelled"})
	qPaid := utils.DB.Model(&models.PurchaseBill{}).Where("user_id = ? AND status NOT IN ?", userID, []string{"draft", "cancelled"})
	qUnpaid := utils.DB.Model(&models.PurchaseBill{}).Where("user_id = ? AND status NOT IN ?", userID, []string{"draft", "cancelled"})

	if fromDate := c.Query("from_date"); fromDate != "" {
		gte := utils.SQLDateGTE("bill_date")
		qTotal = qTotal.Where(gte, fromDate)
		qPaid = qPaid.Where(gte, fromDate)
		qUnpaid = qUnpaid.Where(gte, fromDate)
	}
	if toDate := c.Query("to_date"); toDate != "" {
		lte := utils.SQLDateLTE("bill_date")
		qTotal = qTotal.Where(lte, toDate)
		qPaid = qPaid.Where(lte, toDate)
		qUnpaid = qUnpaid.Where(lte, toDate)
	}
	if partyID := c.Query("party_id"); partyID != "" {
		qTotal = qTotal.Where("party_id = ?", partyID)
		qPaid = qPaid.Where("party_id = ?", partyID)
		qUnpaid = qUnpaid.Where("party_id = ?", partyID)
	}

	qTotal.Select("COALESCE(SUM(total_amount), 0)").Scan(&stats.TotalPurchase)
	// Include partial payments, not only fully paid bills.
	qPaid.Select("COALESCE(SUM(paid_amount), 0)").Scan(&stats.Paid)
	// Remaining balance from amounts (reliable even if balance_due is stale).
	qUnpaid.Select("COALESCE(SUM(CASE WHEN total_amount > paid_amount THEN total_amount - paid_amount ELSE 0 END), 0)").Scan(&stats.Unpaid)

	c.JSON(http.StatusOK, stats)
}

func GeneratePurchaseBillPDF(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var bill models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).
		Preload("Party").
		Preload("Items").
		First(&bill).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Purchase bill not found"})
		return
	}
	m := moneyForDoc(bill.Currency, userID)
	vendorIDLabel, vendorID := partyTaxID(m, bill.Party.GSTIN, bill.Party.TRN)

	html := fmt.Sprintf(`<!DOCTYPE html>
<html>
<head>
	<meta charset="UTF-8">
	<title>Purchase Invoice - %s</title>
	<style>
		body { font-family: Arial, sans-serif; margin: 0; padding: 20px; color: #333; }
		.header { display: flex; justify-content: space-between; margin-bottom: 30px; }
		.title { font-size: 24px; font-weight: bold; color: #2563eb; }
		.invoice-number { font-size: 18px; color: #666; }
		.section { margin-bottom: 20px; }
		.section-title { font-size: 14px; font-weight: bold; color: #666; margin-bottom: 10px; }
		.info-grid { display: grid; grid-template-columns: 1fr 1fr; gap: 10px; }
		.info-item { margin-bottom: 5px; }
		.info-label { font-weight: bold; color: #666; }
		table { width: 100%%; border-collapse: collapse; margin-top: 10px; }
		th, td { border: 1px solid #ddd; padding: 10px; text-align: left; }
		th { background-color: #f3f4f6; font-weight: bold; }
		.totals { margin-top: 20px; text-align: right; }
		.total-row { display: flex; justify-content: flex-end; margin-bottom: 5px; }
		.total-label { width: 150px; font-weight: bold; }
		.total-value { width: 100px; }
		.grand-total { font-size: 18px; font-weight: bold; color: #2563eb; }
		.footer { margin-top: 40px; padding-top: 20px; border-top: 1px solid #ddd; }
		.status { display: inline-block; padding: 5px 10px; border-radius: 4px; font-size: 12px; font-weight: bold; text-transform: uppercase; }
		.status-unpaid { background-color: #fee2e2; color: #991b1b; }
		.status-paid { background-color: #d1fae5; color: #065f46; }
		.status-partial { background-color: #fef3c7; color: #92400e; }
		@media print { body { margin: 0; padding: 10px; } }
	</style>
</head>
<body>
	<div class="header">
		<div>
			<div class="title">PURCHASE INVOICE</div>
			<div class="invoice-number">%s</div>
		</div>
		<div>
			<span class="status status-%s">%s</span>
		</div>
	</div>
	<div class="section">
		<div class="section-title">Vendor</div>
		<div class="info-item">
			<strong>%s</strong><br>
			%s<br>
			%s<br>
			%s: %s
		</div>
	</div>
	<div class="section">
		<div class="section-title">Invoice Details</div>
		<div class="info-grid">
			<div class="info-item"><span class="info-label">Bill Date:</span> %s</div>
			<div class="info-item"><span class="info-label">Due Date:</span> %s</div>
			<div class="info-item"><span class="info-label">Status:</span> %s</div>
			<div class="info-item"><span class="info-label">Balance Due:</span> %s</div>
		</div>
	</div>
	<div class="section">
		<div class="section-title">Items</div>
		<table>
			<thead>
				<tr>
					<th>Description</th>
					<th>Quantity</th>
					<th>Unit</th>
					<th>Unit Price</th>
					<th>Tax %%</th>
					<th>Total</th>
				</tr>
			</thead>
			<tbody>%s</tbody>
		</table>
	</div>
	<div class="totals">
		<div class="total-row"><span class="total-label">Sub Total:</span><span class="total-value">%s</span></div>
		<div class="total-row"><span class="total-label">Tax Total:</span><span class="total-value">%s</span></div>
		%s
		<div class="total-row grand-total"><span class="total-label">Grand Total:</span><span class="total-value">%s</span></div>
		<div class="total-row"><span class="total-label">Paid Amount:</span><span class="total-value">%s</span></div>
	</div>
	<div class="footer">
		<div class="section-title">Notes</div>
		<div class="terms">%s</div>
	</div>
	%s
	<script>window.onload = function() { window.print(); };</script>
</body>
</html>`,
		bill.BillNumber,
		bill.BillNumber,
		bill.Status,
		strings.ToUpper(bill.Status),
		bill.Party.Name,
		bill.Party.Address,
		fmt.Sprintf("%s, %s - %s", bill.Party.City, bill.Party.State, bill.Party.Pincode),
		vendorIDLabel, vendorID,
		bill.BillDate.Format("02-01-2006"),
		func() string {
			if bill.DueDate != nil {
				return bill.DueDate.Format("02-01-2006")
			}
			return "N/A"
		}(),
		strings.ToUpper(bill.Status),
		m.Text(bill.BalanceDue),
		func() string {
			var rows string
			for _, item := range bill.Items {
				rows += fmt.Sprintf(`<tr>
					<td>%s</td>
					<td>%.2f</td>
					<td>%s</td>
					<td>%s</td>
					<td>%.2f%%</td>
					<td>%s</td>
				</tr>`, item.Description, item.Quantity, item.Unit, m.Text(item.UnitPrice), item.TaxRate, m.Text(item.Total))
			}
			return rows
		}(),
		m.Text(bill.SubTotal),
		m.Text(bill.TaxTotal),
		func() string {
			var sb strings.Builder
			if bill.InvoiceDiscount > 0 {
				sb.WriteString(fmt.Sprintf(`<div class="total-row"><span class="total-label">Discount:</span><span class="total-value">-%s</span></div>`, m.Text(bill.InvoiceDiscount)))
			}
			sb.WriteString(additionalChargeRowsHTML(bill.AdditionalChargeItems, bill.AdditionalCharges, m))
			return sb.String()
		}(),
		m.Text(bill.TotalAmount),
		m.Text(bill.PaidAmount),
		bill.Notes,
		signatureBlockHTML(bill.Signature),
	)

	c.Header("Content-Type", "text/html")
	c.String(http.StatusOK, html)
}

func buildPurchaseBillPDF(bill *models.PurchaseBill) ([]byte, error) {
	m := moneyForDoc(bill.Currency, bill.UserID)
	pdf := fpdf.New("P", "mm", "A4", "")
	pdf.AddPage()
	pdf.SetAutoPageBreak(true, 15)

	// Header
	pdf.SetFont("Arial", "B", 20)
	pdf.SetTextColor(37, 99, 235)
	pdf.Cell(0, 10, "PURCHASE INVOICE")
	pdf.Ln(8)
	pdf.SetFont("Arial", "", 12)
	pdf.SetTextColor(100, 100, 100)
	pdf.Cell(0, 6, sanitizePDFText(bill.BillNumber))
	pdf.Ln(12)

	// Status
	pdf.SetFont("Arial", "B", 10)
	statusColors := map[string][3]int{
		"paid":    {6, 95, 70},
		"unpaid":  {153, 27, 27},
		"partial": {146, 64, 14},
	}
	color := statusColors[bill.Status]
	if color[0] == 0 && color[1] == 0 && color[2] == 0 {
		color = statusColors["unpaid"]
	}
	pdf.SetTextColor(color[0], color[1], color[2])
	pdf.Cell(0, 6, strings.ToUpper(bill.Status))
	pdf.Ln(10)

	// Vendor Section
	pdf.SetDrawColor(200, 200, 200)
	pdf.SetFillColor(243, 244, 246)
	pdf.Rect(10, pdf.GetY(), 190, 35, "DF")
	pdf.SetXY(14, pdf.GetY()+4)
	pdf.SetFont("Arial", "B", 11)
	pdf.SetTextColor(80, 80, 80)
	pdf.Cell(0, 6, "Vendor")
	pdf.Ln(6)
	pdf.SetX(14)
	pdf.SetFont("Arial", "B", 11)
	pdf.SetTextColor(30, 30, 30)
	pdf.Cell(0, 6, sanitizePDFText(bill.Party.Name))
	pdf.Ln(5)
	pdf.SetX(14)
	pdf.SetFont("Arial", "", 10)
	pdf.SetTextColor(80, 80, 80)
	if bill.Party.Address != "" {
		pdf.Cell(0, 5, sanitizePDFText(bill.Party.Address))
		pdf.Ln(5)
		pdf.SetX(14)
	}
	cityState := fmt.Sprintf("%s, %s - %s", bill.Party.City, bill.Party.State, bill.Party.Pincode)
	pdf.Cell(0, 5, sanitizePDFText(cityState))
	pdf.Ln(5)
	pdf.SetX(14)
	vendorIDLabel, vendorID := partyTaxID(m, bill.Party.GSTIN, bill.Party.TRN)
	pdf.Cell(0, 5, vendorIDLabel+": "+sanitizePDFText(vendorID))
	pdf.Ln(20)

	// Invoice Details
	pdf.SetFont("Arial", "B", 11)
	pdf.SetTextColor(80, 80, 80)
	pdf.Cell(0, 6, "Invoice Details")
	pdf.Ln(8)
	pdf.SetFont("Arial", "", 10)
	pdf.SetTextColor(60, 60, 60)
	pdf.Cell(60, 6, "Bill Date:")
	pdf.Cell(0, 6, bill.BillDate.Format("02-01-2006"))
	pdf.Ln(6)
	dueDate := "N/A"
	if bill.DueDate != nil {
		dueDate = bill.DueDate.Format("02-01-2006")
	}
	pdf.Cell(60, 6, "Due Date:")
	pdf.Cell(0, 6, dueDate)
	pdf.Ln(6)
	pdf.Cell(60, 6, "Status:")
	pdf.Cell(0, 6, strings.ToUpper(bill.Status))
	pdf.Ln(6)
	pdf.Cell(60, 6, "Balance Due:")
	pdf.Cell(0, 6, m.PDF(bill.BalanceDue))
	pdf.Ln(12)

	// Items Table
	pdf.SetFont("Arial", "B", 11)
	pdf.SetTextColor(80, 80, 80)
	pdf.Cell(0, 6, "Items")
	pdf.Ln(8)

	// Table header
	pdf.SetFillColor(243, 244, 246)
	pdf.SetDrawColor(200, 200, 200)
	pdf.SetFont("Arial", "B", 9)
	pdf.SetTextColor(50, 50, 50)
	headerY := pdf.GetY()
	pdf.Rect(10, headerY, 190, 8, "DF")
	pdf.SetXY(10, headerY+2)
	pdf.Cell(70, 4, "Description")
	pdf.Cell(20, 4, "Qty")
	pdf.Cell(20, 4, "Unit")
	pdf.Cell(25, 4, "Unit Price")
	pdf.Cell(25, 4, "Tax %")
	pdf.Cell(30, 4, "Total")
	pdf.Ln(8)

	// Table rows
	pdf.SetFont("Arial", "", 9)
	pdf.SetTextColor(60, 60, 60)
	for _, item := range bill.Items {
		rowY := pdf.GetY()
		pdf.Rect(10, rowY, 190, 7, "D")
		pdf.SetXY(10, rowY+2)
		pdf.Cell(70, 3, sanitizePDFText(item.Description))
		pdf.Cell(20, 3, fmt.Sprintf("%.2f", item.Quantity))
		pdf.Cell(20, 3, sanitizePDFText(item.Unit))
		pdf.Cell(25, 3, m.PDF(item.UnitPrice))
		pdf.Cell(25, 3, fmt.Sprintf("%.2f%%", item.TaxRate))
		pdf.Cell(30, 3, m.PDF(item.Total))
		pdf.Ln(7)
	}
	pdf.Ln(5)

	// Totals
	pdf.SetFont("Arial", "", 10)
	pdf.SetTextColor(80, 80, 80)
	pdf.Cell(140, 6, "")
	pdf.Cell(30, 6, "Sub Total:")
	pdf.Cell(0, 6, m.PDF(bill.SubTotal))
	pdf.Ln(6)
	pdf.Cell(140, 6, "")
	pdf.Cell(30, 6, "Tax Total:")
	pdf.Cell(0, 6, m.PDF(bill.TaxTotal))
	pdf.Ln(6)
	if bill.InvoiceDiscount > 0 {
		pdf.Cell(140, 6, "")
		pdf.Cell(30, 6, "Discount:")
		pdf.Cell(0, 6, "-"+m.PDF(bill.InvoiceDiscount))
		pdf.Ln(6)
	}
	for _, charge := range additionalChargeRows(bill.AdditionalChargeItems, bill.AdditionalCharges) {
		pdf.Cell(140, 6, "")
		pdf.Cell(30, 6, sanitizePDFText(truncateString(charge.Label, 18))+":")
		pdf.Cell(0, 6, m.PDF(charge.Amount))
		pdf.Ln(6)
	}
	pdf.SetFont("Arial", "B", 12)
	pdf.SetTextColor(37, 99, 235)
	pdf.Cell(140, 8, "")
	pdf.Cell(30, 8, "Grand Total:")
	pdf.Cell(0, 8, m.PDF(bill.TotalAmount))
	pdf.Ln(8)
	pdf.SetFont("Arial", "", 10)
	pdf.SetTextColor(80, 80, 80)
	pdf.Cell(140, 6, "")
	pdf.Cell(30, 6, "Paid Amount:")
	pdf.Cell(0, 6, m.PDF(bill.PaidAmount))
	pdf.Ln(12)

	// Notes
	if bill.Notes != "" {
		pdf.SetFont("Arial", "B", 10)
		pdf.SetTextColor(80, 80, 80)
		pdf.Cell(0, 6, "Notes")
		pdf.Ln(6)
		pdf.SetFont("Arial", "", 9)
		pdf.SetTextColor(100, 100, 100)
		pdf.MultiCell(190, 5, sanitizePDFText(bill.Notes), "", "L", false)
	}

	pdfDrawSignature(pdf, bill.Signature)

	// Footer
	pdf.SetY(-20)
	pdf.SetFont("Arial", "I", 8)
	pdf.SetTextColor(150, 150, 150)
	pdf.Cell(0, 10, fmt.Sprintf("Generated on %s", time.Now().Format("02-01-2006 03:04 PM")))

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func DownloadPurchaseBillPDF(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var bill models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).
		Preload("Party").
		Preload("Items").
		First(&bill).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Purchase bill not found"})
		return
	}

	pdfBytes, err := buildPurchaseBillPDF(&bill)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate purchase invoice PDF"})
		return
	}

	c.Header("Content-Type", "application/pdf")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"Purchase_Invoice_%s.pdf\"", bill.BillNumber))
	c.Data(http.StatusOK, "application/pdf", pdfBytes)
}

// DownloadPurchaseBillsPDFZip streams a ZIP containing one PDF per requested
// purchase bill. At most the user's configured bulk-download limit (default
// 25) may be requested at once; unknown ids or PDF failures are reported in a
// _skipped.csv manifest inside the ZIP.
func DownloadPurchaseBillsPDFZip(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		IDs []uuid.UUID `json:"ids" binding:"required,min=1"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	limit := bulkDownloadLimit(userID)
	if len(input.IDs) > limit {
		c.JSON(http.StatusBadRequest, gin.H{
			"error": fmt.Sprintf("You can download up to %d invoices at once", limit),
			"limit": limit,
		})
		return
	}

	// De-duplicate while preserving the requested order.
	seen := make(map[uuid.UUID]bool, len(input.IDs))
	ids := make([]uuid.UUID, 0, len(input.IDs))
	for _, id := range input.IDs {
		if seen[id] {
			continue
		}
		seen[id] = true
		ids = append(ids, id)
	}

	var bills []models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id IN ?", userID, ids).
		Preload("Party").
		Preload("Items").
		Find(&bills).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load purchase bills"})
		return
	}

	byID := make(map[uuid.UUID]*models.PurchaseBill, len(bills))
	for i := range bills {
		byID[bills[i].ID] = &bills[i]
	}

	c.Header("Content-Type", "application/zip")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="purchase-invoices_%s.zip"`, time.Now().Format("20060102-150405")))

	zw := zip.NewWriter(c.Writer)
	manifest := bytes.NewBuffer(nil)
	manifest.WriteString("bill_number,party,reason\n")
	skipped := 0
	for _, id := range ids {
		bill, ok := byID[id]
		if !ok {
			fmt.Fprintf(manifest, "%s,,%s\n", id.String(), "not found")
			skipped++
			continue
		}
		pdfBytes, err := buildPurchaseBillPDF(bill)
		if err != nil {
			fmt.Fprintf(manifest, "%s,%s,%s\n",
				sanitizeCSVField(bill.BillNumber),
				sanitizeCSVField(bill.Party.Name),
				"pdf generation failed")
			skipped++
			continue
		}
		name := sanitizeFilename(bill.BillNumber)
		if name == "" {
			name = bill.ID.String()
		}
		w, err := zw.Create(fmt.Sprintf("Purchase_Invoice_%s.pdf", name))
		if err != nil {
			fmt.Fprintf(manifest, "%s,%s,%s\n",
				sanitizeCSVField(bill.BillNumber),
				sanitizeCSVField(bill.Party.Name),
				"zip write failed")
			skipped++
			continue
		}
		if _, err := w.Write(pdfBytes); err != nil {
			fmt.Fprintf(manifest, "%s,%s,%s\n",
				sanitizeCSVField(bill.BillNumber),
				sanitizeCSVField(bill.Party.Name),
				"zip write failed")
			skipped++
		}
	}
	if skipped > 0 {
		if w, err := zw.Create("_skipped.csv"); err == nil {
			w.Write(manifest.Bytes())
		}
	}
	zw.Close()
}

type LabelConfig struct {
	PaperSize     string  `json:"paper_size"` // a4, letter, a5, 1inch, 1.5inch, 2inch, 3inch
	SheetPreset   string  `json:"sheet_preset"`
	LabelWidth    float64 `json:"label_width"` // mm
	LabelHeight   float64 `json:"label_height"`
	Cols          int     `json:"cols"`
	Rows          int     `json:"rows"`
	Margin        float64 `json:"margin"` // mm (even on all sides)
	MarginTop     float64 `json:"margin_top"`
	MarginLeft    float64 `json:"margin_left"`
	GapH          float64 `json:"gap_h"`
	GapV          float64 `json:"gap_v"`
	StartPosition int     `json:"start_position"`
}

func isThermalLabelPaperSize(size string) bool {
	switch size {
	case "1inch", "1.5inch", "2inch", "3inch":
		return true
	default:
		return false
	}
}

type LabelRequest struct {
	BillID         string             `json:"bill_id" binding:"required"`
	ItemQuantities map[string]float64 `json:"item_quantities"` // item_id -> quantity (0 skips item; default to invoice quantity if omitted)
	Config         LabelConfig        `json:"config"`
	// Format: "html" (default) or "json" for silent desktop ESC/POS printing.
	Format string `json:"format"`
	// Preview: return on-screen HTML preview (A4 sheet layout) without printing.
	Preview bool `json:"preview"`
}

func PrintPurchaseBillLabels(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var req LabelRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var bill models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, req.BillID).Preload("Items").First(&bill).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Bill not found"})
		return
	}

	// Use the live product item code so generated/updated barcodes print and scan.
	for i := range bill.Items {
		bill.Items[i].ItemCode = resolvePurchaseLabelBarcode(bill.Items[i], userID)
		enrichPurchaseItemLabelPrices(&bill.Items[i], userID)
	}

	// Set default config if not provided
	config := req.Config
	if config.PaperSize == "" {
		config.PaperSize = "a4"
	}
	if isThermalLabelPaperSize(config.PaperSize) {
		size := getBarcodeLabelSize(config.PaperSize)
		config.LabelWidth = size.WidthMM
		config.LabelHeight = size.HeightMM
		config.Cols = 1
		config.Rows = 1
		config.Margin = 0
		config.MarginTop = 0
		config.MarginLeft = 0
	} else {
		if preset, ok := a4LabelSheetPresetByKey(config.SheetPreset); ok {
			config.PaperSize = strings.ToLower(preset.PaperSize)
			config.LabelWidth = preset.LabelWidthMM
			config.LabelHeight = preset.LabelHeightMM
			config.Cols = preset.Columns
			config.Rows = preset.Rows
			config.MarginTop = preset.MarginTopMM
			config.MarginLeft = preset.MarginLeftMM
			config.Margin = preset.MarginLeftMM
			config.GapH = preset.GapHMM
			config.GapV = preset.GapVMM
		}
		if config.LabelWidth == 0 {
			config.LabelWidth = 48.5
		}
		if config.LabelHeight == 0 {
			config.LabelHeight = 25.4
		}
		if config.Cols == 0 {
			config.Cols = 4
		}
		if config.Rows == 0 {
			config.Rows = 11
		}
		if config.Margin > 0 {
			if config.MarginTop == 0 {
				config.MarginTop = config.Margin
			}
			if config.MarginLeft == 0 {
				config.MarginLeft = config.Margin
			}
		}
		if config.MarginTop == 0 {
			config.MarginTop = 8.8
		}
		if config.MarginLeft == 0 {
			config.MarginLeft = 5
		}
		if config.SheetPreset == "" && config.GapH == 0 {
			config.GapH = 2
		}
	}

	items := collectPurchaseLabelItems(bill, req.ItemQuantities)
	if len(items) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No items available to print labels"})
		return
	}

	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = strings.ToLower(strings.TrimSpace(c.Query("format")))
	}
	if req.Preview {
		html := generateLabelsHTML(bill, req.ItemQuantities, config, true)
		c.Header("Content-Type", "text/html; charset=utf-8")
		c.String(http.StatusOK, html)
		return
	}
	if format == "json" || (isThermalLabelPaperSize(config.PaperSize) && wantsJSONResponse(c)) {
		size := getBarcodeLabelSize(config.PaperSize)
		compact := config.PaperSize == "1inch" || config.PaperSize == "1.5inch"
		payload := BarcodeLabelsResponse{
			Title:    "Labels - " + bill.BillNumber,
			Size:     size.Key,
			WidthMM:  size.WidthMM,
			HeightMM: size.HeightMM,
			Compact:  compact,
			Labels:   purchaseItemsToBarcodeLabels(items, compact, labelBrandForUser(userID)),
		}
		c.JSON(http.StatusOK, payload)
		return
	}

	// Generate labels HTML
	html := generateLabelsHTML(bill, req.ItemQuantities, config, false)

	c.Header("Content-Type", "text/html; charset=utf-8")
	c.String(http.StatusOK, html)
}

func wantsJSONResponse(c *gin.Context) bool {
	accept := strings.ToLower(c.GetHeader("Accept"))
	return strings.Contains(accept, "application/json")
}

func resolvePurchaseLabelBarcode(item models.PurchaseBillItem, userID uuid.UUID) string {
	if item.ProductID != nil {
		var product models.Product
		if err := utils.DB.Select("item_code", "sku").
			Where("user_id = ? AND id = ?", userID, *item.ProductID).
			First(&product).Error; err == nil {
			if code := strings.TrimSpace(product.ItemCode); code != "" {
				return code
			}
			if code := strings.TrimSpace(product.SKU); code != "" && strings.TrimSpace(item.ItemCode) == "" {
				return code
			}
		}
	}
	if code := strings.TrimSpace(item.ItemCode); code != "" {
		return code
	}

	var stock models.StockEntry
	var err error
	if item.ProductID != nil {
		err = utils.DB.Where("product_id = ? AND user_id = ? AND item_code != ''", item.ProductID, userID).
			Order("created_at DESC").First(&stock).Error
	} else {
		err = fmt.Errorf("no product_id")
	}
	if err != nil && item.Description != "" {
		err = utils.DB.Where("item_name = ? AND user_id = ? AND item_code != ''", item.Description, userID).
			Order("created_at DESC").First(&stock).Error
	}
	if err != nil && item.BatchNo != "" {
		err = utils.DB.Where("batch_no = ? AND user_id = ? AND item_code != ''", item.BatchNo, userID).
			Order("created_at DESC").First(&stock).Error
	}
	if err == nil {
		if code := strings.TrimSpace(stock.ItemCode); code != "" {
			return code
		}
	}

	if item.ProductID != nil {
		var product models.Product
		if err := utils.DB.Select("sku").
			Where("user_id = ? AND id = ?", userID, *item.ProductID).
			First(&product).Error; err == nil {
			if code := strings.TrimSpace(product.SKU); code != "" {
				return code
			}
		}
	}
	return "0000000000"
}

// enrichPurchaseItemLabelPrices fills missing MRP / sale price from the product catalog.
// UnitPrice is purchase cost and must never be used as MRP on labels.
func enrichPurchaseItemLabelPrices(item *models.PurchaseBillItem, userID uuid.UUID) {
	if item == nil {
		return
	}
	if item.MRP > 0 && item.SalePrice > 0 {
		return
	}

	var product models.Product
	var err error
	if item.ProductID != nil {
		err = utils.DB.Select("id", "mrp", "sale_price").
			Where("user_id = ? AND id = ?", userID, *item.ProductID).
			First(&product).Error
	}
	if err != nil && strings.TrimSpace(item.ItemCode) != "" {
		err = utils.DB.Select("id", "mrp", "sale_price").
			Where("user_id = ? AND (item_code = ? OR sku = ?)", userID, item.ItemCode, item.ItemCode).
			First(&product).Error
	}
	if err != nil && strings.TrimSpace(item.Description) != "" {
		err = utils.DB.Select("id", "mrp", "sale_price").
			Where("user_id = ? AND name = ?", userID, item.Description).
			First(&product).Error
	}
	if err != nil {
		return
	}
	if item.MRP <= 0 && product.MRP > 0 {
		item.MRP = product.MRP
	}
	if item.SalePrice <= 0 && product.SalePrice > 0 {
		item.SalePrice = product.SalePrice
	}
}

func purchaseItemsToBarcodeLabels(items []models.PurchaseBillItem, _ bool, brand string) []BarcodeLabelItemJSON {
	out := make([]BarcodeLabelItemJSON, 0, len(items))
	for _, item := range items {
		barcodeVal := strings.TrimSpace(item.ItemCode)
		if barcodeVal == "" {
			barcodeVal = "0000000000"
		}
		entry := BarcodeLabelItemJSON{
			Name:    item.Description,
			Brand:   brand,
			Barcode: barcodeVal,
			Price:   item.SalePrice,
		}
		if item.MRP > 0 {
			entry.MRP = item.MRP
		}
		out = append(out, entry)
	}
	return out
}

func collectPurchaseLabelItems(bill models.PurchaseBill, itemQuantities map[string]float64) []models.PurchaseBillItem {
	var items []models.PurchaseBillItem
	for _, item := range bill.Items {
		qtyFloat, ok := itemQuantities[item.ID.String()]
		if !ok {
			qtyFloat = item.Quantity
		}
		quantity := int(qtyFloat + 0.5) // round
		if quantity < 0 {
			quantity = 0
		}
		if quantity > 500 {
			quantity = 500
		}
		if quantity == 0 {
			continue
		}
		for i := 0; i < quantity; i++ {
			items = append(items, item)
		}
	}
	return items
}

func labelConfigToA4Layout(config LabelConfig) A4LabelSheetLayout {
	paper := strings.ToUpper(strings.TrimSpace(config.PaperSize))
	if paper == "" {
		paper = "A4"
	}
	return A4LabelSheetLayout{
		PaperSize:      paper,
		LabelWidthMM:   config.LabelWidth,
		LabelHeightMM:  config.LabelHeight,
		Columns:        config.Cols,
		Rows:           config.Rows,
		MarginTopMM:    config.MarginTop,
		MarginBottomMM: config.MarginTop,
		MarginLeftMM:   config.MarginLeft,
		MarginRightMM:  config.MarginLeft,
		GapHMM:         config.GapH,
		GapVMM:         config.GapV,
	}
}

func generateLabelsHTML(bill models.PurchaseBill, itemQuantities map[string]float64, config LabelConfig, screenPreview bool) string {
	items := collectPurchaseLabelItems(bill, itemQuantities)
	brand := labelBrandForUser(bill.UserID)
	labelMoney := moneyForUser(bill.UserID)
	if isThermalLabelPaperSize(config.PaperSize) {
		return generateThermalPurchaseLabelsHTML(bill.BillNumber, items, config.PaperSize, brand, labelMoney)
	}

	layout := labelConfigToA4Layout(config)
	a4Size := barcodeLabelSizeForA4Layout(layout)
	labelHTMLs := make([]string, 0, len(items))
	for _, item := range items {
		barcodeVal := strings.TrimSpace(item.ItemCode)
		if barcodeVal == "" {
			barcodeVal = "0000000000"
		}
		labelHTMLs = append(labelHTMLs, buildProductLabelHTML(productLabelData{
			Name:      item.Description,
			Brand:     brand,
			SKU:       item.ItemCode,
			ItemCode:  barcodeVal,
			SalePrice: item.SalePrice,
			MRP:       item.MRP,
			Money:     labelMoney,
		}, a4Size, false))
	}

	return buildA4LabelsSheetDocument("Labels - "+bill.BillNumber, labelHTMLs, layout, config.StartPosition, screenPreview)
}

func generateThermalPurchaseLabelsHTML(billNumber string, items []models.PurchaseBillItem, paperSize string, brand string, m money) string {
	size := getBarcodeLabelSize(paperSize)
	compact := paperSize == "1inch" || paperSize == "1.5inch"

	var labelsHTML strings.Builder
	for _, item := range items {
		labelsHTML.WriteString(generateThermalPurchaseLabel(item, size, compact, brand, m))
	}

	return wrapBarcodeLabelDocument("Labels - "+billNumber, barcodeLabelPageCSS(size), labelsHTML.String())
}

func generateThermalPurchaseLabel(item models.PurchaseBillItem, size BarcodeLabelSize, compact bool, brand string, m money) string {
	_ = compact
	barcodeVal := strings.TrimSpace(item.ItemCode)
	if barcodeVal == "" {
		barcodeVal = "0000000000"
	}

	name := html.EscapeString(item.Description)
	brandCell := ""
	if strings.TrimSpace(brand) != "" {
		brandCell = fmt.Sprintf(`<div class="label-brand">%s</div>`, html.EscapeString(brand))
	}
	mrp := item.MRP
	if mrp <= 0 {
		mrp = item.SalePrice
	}
	mrpCell := ""
	if mrp > 0 {
		mrpCell = fmt.Sprintf(`<span class="product-mrp">%s: %s</span>`, labelMRPName(m), m.Text(mrp))
	}

	return fmt.Sprintf(`<div class="label">
	%s
	<div class="product-barcode">
		%s
	</div>
	<div class="product-name">%s</div>
	<div class="price-row">
		%s
		<span class="product-price">SP: %s</span>
	</div>
</div>`, brandCell,
		barcodeImageHTML(barcodeVal, size.BarcodeW, size.BarcodeH, size.MetaFontPx),
		name, mrpCell, m.Text(item.SalePrice))
}

// ParseBillWithAI uses the store's AI provider to parse a purchase bill/invoice image or PDF
func ParseBillWithAI(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	fmt.Println("[ParseBillWithAI] Received request from user:", userID)

	// Get business settings to check if AI is enabled and get API key
	var business models.Business
	if err := utils.DB.Where("user_id = ?", userID).First(&business).Error; err != nil {
		fmt.Println("[ParseBillWithAI] ERROR: Business settings not found:", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Business settings not found"})
		return
	}
	fmt.Println("[ParseBillWithAI] Business found. EnableAIBillParsing:", business.EnableAIBillParsing, "APIKey present:", business.GeminiAPIKey != "")

	if !business.EnableAIBillParsing {
		fmt.Println("[ParseBillWithAI] ERROR: AI bill parsing not enabled")
		c.JSON(http.StatusBadRequest, gin.H{"error": "AI bill parsing is not enabled. Please enable it in business settings."})
		return
	}

	cfg, err := activeAIConfig(business)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Get uploaded file
	file, err := c.FormFile("image")
	if err != nil {
		fmt.Println("[ParseBillWithAI] ERROR: No image file provided:", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "No image file provided"})
		return
	}
	fmt.Println("[ParseBillWithAI] File received:", file.Filename, "size:", file.Size, "header:", file.Header)

	// Open the file
	fileContent, err := file.Open()
	if err != nil {
		fmt.Println("[ParseBillWithAI] ERROR: Failed to open file:", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to open file"})
		return
	}
	defer fileContent.Close()

	// Read file content
	imageBytes, err := io.ReadAll(fileContent)
	if err != nil {
		fmt.Println("[ParseBillWithAI] ERROR: Failed to read file:", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read file"})
		return
	}
	fmt.Println("[ParseBillWithAI] File read successfully. Bytes:", len(imageBytes))

	// Determine MIME type
	mimeType := "image/jpeg"
	if strings.HasSuffix(strings.ToLower(file.Filename), ".png") {
		mimeType = "image/png"
	} else if strings.HasSuffix(strings.ToLower(file.Filename), ".webp") {
		mimeType = "image/webp"
	} else if strings.HasSuffix(strings.ToLower(file.Filename), ".pdf") {
		mimeType = "application/pdf"
	}

	// Ask the AI provider to read the bill
	prompt := `You are an expert at extracting data from purchase bills and invoices. Analyze this document and extract all the information.

IMPORTANT: Return ONLY a valid JSON object. No markdown, no explanations, no extra text.

Extract the following fields:
- vendor_name: Name of the vendor/supplier
- vendor_gstin: GSTIN of the vendor (if present)
- bill_number: Invoice/bill number
- bill_date: Date of the bill (format: YYYY-MM-DD)
- due_date: Due date (format: YYYY-MM-DD, if present)
- items: Array of items with:
  - description: Item description
  - quantity: Quantity
  - unit: Unit (e.g., pcs, kg, liters)
  - unit_price: Unit price
  - hsn_code: HSN code (if present)
  - tax_rate: Tax rate percentage
- subtotal: Subtotal amount
- tax_total: Total tax amount
- total_amount: Grand total
- notes: Any notes or terms (if present)

Return this exact JSON format:
{
  "status": "success",
  "data": {
    "vendor_name": "",
    "vendor_gstin": "",
    "bill_number": "",
    "bill_date": "",
    "due_date": "",
    "items": [
      {
        "description": "",
        "quantity": 0,
        "unit": "",
        "unit_price": 0,
        "hsn_code": "",
        "tax_rate": 0
      }
    ],
    "subtotal": 0,
    "tax_total": 0,
    "total_amount": 0,
    "notes": ""
  }
}

If you cannot extract the data or there's an error, return:
{
  "status": "error",
  "error": "Error message describing why you couldn't extract the data"
}

Return ONLY the JSON, nothing else.`

	fmt.Println("[ParseBillWithAI] Calling", cfg.label(), "model", cfg.model())
	text, err := aiGenerate(c.Request.Context(), cfg, prompt, &aiAttachment{
		MimeType: mimeType,
		Filename: file.Filename,
		Data:     imageBytes,
	})
	if err != nil {
		fmt.Println("[ParseBillWithAI] ERROR: AI call failed:", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	fmt.Println("[ParseBillWithAI] Raw AI text length:", len(text))

	// Try to extract JSON from the text (in case AI added markdown)
	text = extractJSON(text)
	fmt.Println("[ParseBillWithAI] Extracted JSON length:", len(text))

	// Parse the JSON response from the AI provider
	var aiResponse struct {
		Status string `json:"status"`
		Data   struct {
			VendorName  string `json:"vendor_name"`
			VendorGSTIN string `json:"vendor_gstin"`
			BillNumber  string `json:"bill_number"`
			BillDate    string `json:"bill_date"`
			DueDate     string `json:"due_date"`
			Items       []struct {
				Description string  `json:"description"`
				Quantity    float64 `json:"quantity"`
				Unit        string  `json:"unit"`
				UnitPrice   float64 `json:"unit_price"`
				HSNCode     string  `json:"hsn_code"`
				TaxRate     float64 `json:"tax_rate"`
			} `json:"items"`
			SubTotal    float64 `json:"subtotal"`
			TaxTotal    float64 `json:"tax_total"`
			TotalAmount float64 `json:"total_amount"`
			Notes       string  `json:"notes"`
		} `json:"data"`
		Error string `json:"error"`
	}

	if err := json.Unmarshal([]byte(text), &aiResponse); err != nil {
		fmt.Println("[ParseBillWithAI] ERROR: JSON unmarshal failed:", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to parse " + cfg.label() + " result as JSON", "raw_response": text})
		return
	}
	fmt.Println("[ParseBillWithAI] AI response status:", aiResponse.Status)

	// Check if AI returned an error
	if aiResponse.Status == "error" {
		c.JSON(http.StatusBadRequest, gin.H{"error": aiResponse.Error})
		return
	}

	// Return the parsed data for preview
	c.JSON(http.StatusOK, gin.H{
		"status": "success",
		"data":   aiResponse.Data,
	})
}

func GetVendorRecentProducts(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	vendorID := c.Param("vendorId")

	if vendorID == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "vendorId is required"})
		return
	}

	limit := 15

	type itemRow struct {
		ProductID   *uuid.UUID `json:"product_id"`
		Description string     `json:"description"`
		ItemCode    string     `json:"item_code"`
		HSNCode     string     `json:"hsn_code"`
		Unit        string     `json:"unit"`
		UnitPrice   float64    `json:"unit_price"`
		Quantity    float64    `json:"quantity"`
		TaxRate     float64    `json:"tax_rate"`
		Discount    float64    `json:"discount"`
		MRP         float64    `json:"mrp"`
		SalePrice   float64    `json:"sale_price"`
		BillDate    time.Time  `json:"bill_date"`
	}

	var rows []itemRow
	err := utils.DB.Table("purchase_bill_items AS pbi").
		Select("pbi.product_id, pbi.description, pbi.item_code, pbi.hsn_code, pbi.unit, pbi.unit_price, pbi.quantity, pbi.tax_rate, pbi.discount, pbi.mrp, pbi.sale_price, pb.bill_date").
		Joins("JOIN purchase_bills pb ON pb.id = pbi.bill_id").
		Where("pb.user_id = ? AND pb.party_id = ? AND pb.deleted_at IS NULL AND COALESCE(pb.status, '') <> ?", userID, vendorID, "cancelled").
		Where("pbi.product_id IS NOT NULL OR pbi.description != ''").
		Order("pb.bill_date DESC, pbi.created_at DESC").
		Scan(&rows).Error

	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch recent products"})
		return
	}

	type RecentProduct struct {
		ProductID   string  `json:"product_id"`
		Description string  `json:"description"`
		ItemCode    string  `json:"item_code"`
		HSNCode     string  `json:"hsn_code"`
		Unit        string  `json:"unit"`
		UnitPrice   float64 `json:"unit_price"`
		Quantity    float64 `json:"quantity"`
		TaxRate     float64 `json:"tax_rate"`
		Discount    float64 `json:"discount"`
		MRP         float64 `json:"mrp"`
		SalePrice   float64 `json:"sale_price"`
		Frequency   int     `json:"frequency"`
		LastDate    string  `json:"last_date"`
	}

	seen := make(map[string]int)
	var results []RecentProduct

	for _, row := range rows {
		key := ""
		if row.ProductID != nil {
			key = row.ProductID.String()
		} else {
			key = "desc:" + row.Description
		}

		if idx, ok := seen[key]; ok {
			results[idx].Frequency++
			continue
		}

		seen[key] = len(results)
		productID := ""
		if row.ProductID != nil {
			productID = row.ProductID.String()
		}
		results = append(results, RecentProduct{
			ProductID:   productID,
			Description: row.Description,
			ItemCode:    row.ItemCode,
			HSNCode:     row.HSNCode,
			Unit:        row.Unit,
			UnitPrice:   row.UnitPrice,
			Quantity:    row.Quantity,
			TaxRate:     row.TaxRate,
			Discount:    row.Discount,
			MRP:         row.MRP,
			SalePrice:   row.SalePrice,
			Frequency:   1,
			LastDate:    row.BillDate.Format("2006-01-02"),
		})

		if len(results) >= limit {
			break
		}
	}

	c.JSON(http.StatusOK, results)
}
