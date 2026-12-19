package controllers

import (
	"archive/zip"
	"bytes"
	"fmt"
	"log"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"
	"truerp/models"
	"truerp/tax"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// orderByInvoiceNumber orders by numeric-aware invoice number (INV-9 before
// INV-10) using a length+value ordering that works on both SQLite and Postgres.
func orderByInvoiceNumber(query *gorm.DB, dir string) *gorm.DB {
	return query.Order("length(invoice_number) " + dir).Order("invoice_number " + dir)
}

func GetInvoices(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	status := c.Query("status")
	partyID := c.Query("party_id")
	search := strings.TrimSpace(c.Query("search"))

	syncOverdueInvoices(userID)

	query := utils.DB.Model(&models.Invoice{}).Where("user_id = ?", userID)

	// Filter by status
	if status != "" {
		query = query.Where("status = ?", status)
	}
	// Filter by party
	if partyID != "" {
		query = query.Where("party_id = ?", partyID)
	}
	// Filter by payment method (cash, upi, card, …)
	query = filterInvoicesByPaymentMode(query, c.Query("payment_mode"))
	// Date range (day-inclusive: timestamps later on the `to` day still match)
	if from := c.Query("from"); from != "" {
		query = query.Where(utils.SQLDateGTE("date"), from)
	}
	if to := c.Query("to"); to != "" {
		query = query.Where(utils.SQLDateLTE("date"), to)
	}
	// Search invoice number or party name (case-insensitive on both dialects)
	if search != "" {
		like := "%" + strings.ToLower(search) + "%"
		query = query.Where(
			"LOWER(invoices.invoice_number) LIKE ? OR invoices.party_id IN (SELECT id FROM parties WHERE LOWER(name) LIKE ?)",
			like, like,
		)
	}

	dir := "DESC"
	if strings.EqualFold(c.Query("order"), "asc") {
		dir = "ASC"
	}
	switch c.Query("sort") {
	case "date":
		query = orderByInvoiceNumber(query.Order("date "+dir), dir)
	case "status":
		query = orderByInvoiceNumber(query.Order("status "+dir), dir)
	case "total_amount":
		query = orderByInvoiceNumber(query.Order("total_amount "+dir), dir)
	default:
		query = orderByInvoiceNumber(query, dir)
	}

	invoices := make([]models.Invoice, 0)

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
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch invoices"})
			return
		}

		pageQuery := query.Preload("Party")
		if perPage > 0 {
			pageQuery = pageQuery.Limit(perPage).Offset((page - 1) * perPage)
		}
		if err := pageQuery.Find(&invoices).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch invoices"})
			return
		}

		attachInvoicePaymentSplitsList(utils.DB, invoices)
		c.JSON(http.StatusOK, gin.H{
			"invoices": invoices,
			"total":    total,
			"page":     page,
			"per_page": perPage,
		})
		return
	}

	// Legacy unpaginated response for screens that consume the whole list.
	if err := query.Preload("Party").Find(&invoices).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch invoices"})
		return
	}

	attachInvoicePaymentSplitsList(utils.DB, invoices)
	c.JSON(http.StatusOK, invoices)
}

func GetInvoice(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	fmt.Printf("[DEBUG] GetInvoice - UserID: %s, ID: %s\n", userID, id)

	var invoice models.Invoice
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).
		Preload("Party").
		Preload("Items").
		Preload("Items.Product").
		First(&invoice).Error; err != nil {
		fmt.Printf("[DEBUG] GetInvoice - Invoice not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice not found"})
		return
	}

	attachInvoicePaymentSplits(utils.DB, &invoice)
	c.JSON(http.StatusOK, invoice)
}

func CreateInvoice(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName = name.(string)
	}

	var input struct {
		InvoiceNumber         string                    `json:"invoice_number"`
		InvoiceType           string                    `json:"invoice_type"`
		PartyID               uuid.UUID                 `json:"party_id"`
		CustomerID            uuid.UUID                 `json:"customer_id"`
		Date                  time.Time                 `json:"date" binding:"required"`
		DueDate               *models.FlexibleTime      `json:"due_date"`
		PaymentTerms          int                       `json:"payment_terms"`
		Status                string                    `json:"status"`
		PaymentMode           string                    `json:"payment_mode"`
		AmountPaid            float64                   `json:"amount_paid"`
		ReceivedAmount        float64                   `json:"received_amount"`
		PaymentSplits         []models.PaymentSplit     `json:"payment_splits"`
		BankAccountID         *uuid.UUID                `json:"bank_account_id"`
		Notes                 string                    `json:"notes"`
		Terms                 string                    `json:"terms"`
		IsInterState          bool                      `json:"is_inter_state"`
		PlaceOfSupply         string                    `json:"place_of_supply"`
		ReverseCharge         bool                      `json:"reverse_charge"`
		ShippingAddress       string                    `json:"shipping_address"`
		OriginalInvoiceNumber string                    `json:"original_invoice_number"`
		OriginalInvoiceDate   *models.FlexibleTime      `json:"original_invoice_date"`
		EWayBillRequired      bool                      `json:"eway_bill_required"`
		InvoiceDiscount       float64                   `json:"invoice_discount"`
		AdditionalCharges     float64                   `json:"additional_charges"`
		AdditionalChargeItems []models.AdditionalCharge `json:"additional_charge_items"`
		LoyaltyPointsRedeemed int64                     `json:"loyalty_points_redeemed"`
		LoyaltyCashRedeemed   float64                   `json:"loyalty_cash_redeemed"`
		IsPOS                 bool                      `json:"is_pos"`
		ClientSaleID          *uuid.UUID                `json:"client_sale_id"`
		PosSessionID          *uuid.UUID                `json:"pos_session_id"`
		SessionOpeningCash    float64                   `json:"session_opening_cash"`
		Party                 *posPartySnapshot         `json:"party"`
		Signature             string                    `json:"signature"`
		PDFTemplate           string                    `json:"pdf_template"`
		CustomFields          map[string]interface{}    `json:"custom_fields"`
		Items                 []struct {
			ProductID   *uuid.UUID           `json:"product_id"`
			Description string               `json:"description"`
			Quantity    models.FlexibleFloat `json:"quantity"`
			UnitPrice   models.FlexibleFloat `json:"unit_price"`
			Discount    models.FlexibleFloat `json:"discount"`
			TaxRate     models.FlexibleFloat `json:"tax_rate"`
			CessRate    models.FlexibleFloat `json:"cess_rate"`
			TaxCategory string               `json:"tax_category"`
			Unit        string               `json:"unit"`
			HSNCode     string               `json:"hsn_code"`
			BatchNo     string               `json:"batch_no"`
			ExpDate     *models.FlexibleTime `json:"exp_date"`
		} `json:"items" binding:"required,min=1"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		fmt.Printf("[DEBUG] CreateInvoice - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	for i, item := range input.Items {
		if msg := invoiceItemQuantityError(i, item.Description, item.Quantity.Float64()); msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": msg})
			return
		}
	}

	if input.ClientSaleID == nil || *input.ClientSaleID == uuid.Nil {
		if headerID := parseOptionalUUID(c.GetHeader("Idempotency-Key")); headerID != uuid.Nil {
			input.ClientSaleID = &headerID
		}
	}
	if input.ClientSaleID != nil && *input.ClientSaleID != uuid.Nil {
		if existing, ok := findInvoiceByClientSaleID(userID, *input.ClientSaleID); ok {
			c.JSON(http.StatusOK, existing)
			return
		}
	}

	if !input.IsPOS {
		if !requirePermission(c, "You don't have permission to create sales invoices", "invoices.create") {
			return
		}
		if isBackdated(userID, input.Date) && !requirePermission(c, "You don't have permission to bill on a past date", "invoices.backdate") {
			return
		}
	}
	// POS bills at the price its offline cache had, which may be older than the
	// current one, so the POS screen itself has no price editing.
	if !input.IsPOS && !utils.Can(c, "invoices.change_price") {
		for _, item := range input.Items {
			if !savedUnitPrice(userID, item.ProductID, item.UnitPrice.Float64(), nil) {
				requirePermission(c, "You don't have permission to change item prices", "invoices.change_price")
				return
			}
		}
	}
	hasDiscount := input.InvoiceDiscount > 0
	for _, item := range input.Items {
		hasDiscount = hasDiscount || item.Discount.Float64() > 0
	}
	if hasDiscount && !requirePermission(c, "You don't have permission to give discounts", "invoices.discount") {
		return
	}
	if (input.LoyaltyPointsRedeemed > 0 || input.LoyaltyCashRedeemed > 0) &&
		!requirePermission(c, "You don't have permission to redeem loyalty points", "loyalty.redeem") {
		return
	}

	if msg := checkMaxInvoiceDiscount(c, input.InvoiceDiscount, 0); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}

	if input.PartyID == uuid.Nil {
		input.PartyID = input.CustomerID
	}
	if input.PartyID == uuid.Nil && input.Party == nil && !input.IsPOS {
		c.JSON(http.StatusBadRequest, gin.H{"error": "party_id is required"})
		return
	}

	party, err := resolvePOSParty(userID, input.PartyID, input.Party)
	if err != nil {
		fmt.Printf("[DEBUG] CreateInvoice - Party resolve error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid party"})
		return
	}
	input.PartyID = party.ID

	if err := validateCustomFields(userID, input.CustomFields); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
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

	input.InvoiceNumber = allocateUniqueInvoiceNumber(userID, input.InvoiceNumber)

	if input.AmountPaid == 0 && input.ReceivedAmount > 0 {
		input.AmountPaid = input.ReceivedAmount
	}

	resolvedBankAccount, err := resolveBankAccountForPaymentMode(userID, input.PaymentMode, input.BankAccountID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account for payment method"})
		return
	}

	fmt.Printf("[DEBUG] CreateInvoice - UserID: %s, InvoiceNumber: %s, PartyID: %s, Items: %d\n", userID, input.InvoiceNumber, input.PartyID, len(input.Items))

	resolvedSessionID := resolvePOSSessionID(userID, input.PosSessionID, input.SessionOpeningCash)

	// The business's tax regime (none / GST / VAT) decides place of supply,
	// inter-state treatment and document type; see resolveSalesTax.
	salesTx, err := resolveSalesTax(userID, party, input.PlaceOfSupply, input.IsInterState, input.ReverseCharge, input.InvoiceType)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	placeOfSupply := salesTx.PlaceOfSupply
	input.IsInterState = salesTx.Ctx.InterState

	invoice := models.Invoice{
		ID:                    uuid.New(),
		UserID:                userID,
		InvoiceNumber:         input.InvoiceNumber,
		InvoiceType:           salesTx.InvoiceType,
		TaxRegime:             salesTx.Regime,
		Currency:              salesTx.Currency,
		PartyID:               input.PartyID,
		Date:                  input.Date,
		DueDate:               input.DueDate.Ptr(),
		PaymentTerms:          input.PaymentTerms,
		Status:                input.Status,
		PaymentMode:           input.PaymentMode,
		AmountPaid:            input.AmountPaid,
		BankAccountID:         resolvedBankAccount,
		Notes:                 input.Notes,
		Terms:                 input.Terms,
		IsInterState:          input.IsInterState,
		PlaceOfSupply:         placeOfSupply,
		ReverseCharge:         input.ReverseCharge,
		ShippingAddress:       input.ShippingAddress,
		OriginalInvoiceNumber: input.OriginalInvoiceNumber,
		OriginalInvoiceDate:   input.OriginalInvoiceDate.Ptr(),
		EWayBillRequired:      input.EWayBillRequired,
		InvoiceDiscount:       input.InvoiceDiscount,
		AdditionalCharges:     input.AdditionalCharges,
		AdditionalChargeItems: chargeItems,
		Signature:             input.Signature,
		PDFTemplate:           input.PDFTemplate,
		CustomFields:          encodeCustomFieldsMap(input.CustomFields),
		IsPOS:                 input.IsPOS,
		ClientSaleID:          input.ClientSaleID,
		PosSessionID:          resolvedSessionID,
	}

	if invoice.Status == "" {
		invoice.Status = "draft"
	}

	// Calculate totals. Under the default "none" regime billing stays
	// tax-free (line tax rates are ignored); GST/VAT businesses are taxed by
	// the engine. VAT categories come from the line, else the product.
	productIDs := make([]*uuid.UUID, 0, len(input.Items))
	for _, item := range input.Items {
		productIDs = append(productIDs, item.ProductID)
	}
	productTaxCategories := loadProductTaxCategories(userID, salesTx.Regime, productIDs)
	taxLines := make([]tax.Line, 0, len(input.Items))
	for _, item := range input.Items {
		taxLines = append(taxLines, tax.Line{
			Quantity:    item.Quantity.Float64(),
			UnitPrice:   item.UnitPrice.Float64(),
			DiscountPct: item.Discount.Float64(),
			TaxRate:     item.TaxRate.Float64(),
			CessRate:    item.CessRate.Float64(),
			Category:    lineTaxCategory(item.TaxCategory, item.ProductID, productTaxCategories),
		})
	}
	// ComputeDocument keeps the historical "discount/charges after tax"
	// arithmetic for none/GST; VAT taxes the discounted consideration.
	taxed := tax.ComputeDocument(salesTx.Ctx, taxLines, input.InvoiceDiscount, input.AdditionalCharges)
	for i, item := range input.Items {
		invItem := models.InvoiceItem{
			ID:          uuid.New(),
			ProductID:   item.ProductID,
			Description: item.Description,
			Quantity:    taxLines[i].Quantity,
			Unit:        item.Unit,
			UnitPrice:   taxLines[i].UnitPrice,
			Discount:    taxLines[i].DiscountPct,
			HSNCode:     item.HSNCode,
			BatchNo:     strings.TrimSpace(item.BatchNo),
			ExpDate:     item.ExpDate.Ptr(),
		}
		applyTaxLine(&invItem, taxed.Lines[i])
		invoice.Items = append(invoice.Items, invItem)
	}
	subTotal, discountTotal, taxTotal := taxed.SubTotal, taxed.DiscountTotal, taxed.TaxTotal
	cgstTotal, sgstTotal, igstTotal, cessTotal := taxed.CGSTTotal, taxed.SGSTTotal, taxed.IGSTTotal, taxed.CessTotal

	total := taxed.GrandTotal
	preLoyaltyTotal := total

	loyaltySettings, _ := GetOrCreateLoyaltySettings(userID)
	var loyaltyDiscount float64
	if IsCashLoyalty(loyaltySettings) {
		// Cash mode: redemption is a ₹ amount from the cashback wallet.
		input.LoyaltyPointsRedeemed = 0
		if input.LoyaltyCashRedeemed > 0 {
			var redeemErr error
			loyaltyDiscount, redeemErr = ComputeLoyaltyCashRedemption(loyaltySettings, &party, total, input.LoyaltyCashRedeemed)
			if redeemErr != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": redeemErr.Error()})
				return
			}
			total -= loyaltyDiscount
		}
		input.LoyaltyCashRedeemed = loyaltyDiscount
	} else if input.LoyaltyPointsRedeemed > 0 {
		input.LoyaltyCashRedeemed = 0
		var redeemErr error
		loyaltyDiscount, redeemErr = ComputeLoyaltyRedemption(loyaltySettings, &party, total, input.LoyaltyPointsRedeemed)
		if redeemErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": redeemErr.Error()})
			return
		}
		total -= loyaltyDiscount
	}

	roundedTotal := math.Round(total*100) / 100
	roundOff := roundedTotal - total
	if salesTx.Regime == string(tax.RegimeVAT) {
		// GCC invoices carry exact fils/baisa; no whole-unit POS rounding.
		roundedTotal = roundDocumentTotal(total, salesTx.Regime, salesTx.Currency, false)
		roundOff = roundedTotal - total
	} else if input.IsPOS {
		roundedTotal = math.Round(total)
		if roundedTotal < 0 {
			roundedTotal = 0
		}
		roundOff = roundedTotal - total
	}

	invoice.SubTotal = subTotal
	invoice.DiscountTotal = discountTotal
	invoice.InvoiceDiscount = input.InvoiceDiscount
	invoice.AdditionalCharges = input.AdditionalCharges
	invoice.LoyaltyPointsRedeemed = input.LoyaltyPointsRedeemed
	invoice.LoyaltyCashRedeemed = input.LoyaltyCashRedeemed
	invoice.LoyaltyDiscount = loyaltyDiscount
	invoice.TaxTotal = taxTotal
	invoice.CGSTTotal = cgstTotal
	invoice.SGSTTotal = sgstTotal
	invoice.IGSTTotal = igstTotal
	invoice.CessTotal = cessTotal
	invoice.RoundOff = roundOff
	invoice.TotalAmount = roundedTotal

	if invoice.Status == "paid" {
		invoice.AmountPaid = invoice.TotalAmount
	} else if loyaltyDiscount > 0 && input.AmountPaid > 0 {
		// Cash received was often entered against the pre-loyalty total — reduce by loyalty discount.
		if input.AmountPaid+0.01 >= preLoyaltyTotal {
			invoice.AmountPaid = input.AmountPaid - loyaltyDiscount
		}
		if invoice.AmountPaid > invoice.TotalAmount {
			invoice.AmountPaid = invoice.TotalAmount
		}
		if invoice.AmountPaid < 0 {
			invoice.AmountPaid = 0
		}
	} else if invoice.AmountPaid == 0 && input.ReceivedAmount > 0 {
		invoice.AmountPaid = input.ReceivedAmount
		if invoice.AmountPaid > invoice.TotalAmount {
			invoice.AmountPaid = invoice.TotalAmount
		}
	} else if invoice.AmountPaid > invoice.TotalAmount {
		invoice.AmountPaid = invoice.TotalAmount
	}

	if err := finalizeInvoicePaymentSplits(userID, &invoice, input.PaymentSplits, input.PaymentMode, input.BankAccountID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account for payment method"})
		return
	}

	normalizeInvoicePaymentStatus(&invoice)

	if err := utils.DB.Create(&invoice).Error; err != nil {
		fmt.Printf("[DEBUG] CreateInvoice - DB create error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create invoice"})
		return
	}

	recordInvoiceStatusHistory(invoice.ID, userID, "", invoice.Status, "Invoice created", userName)

	if err := utils.DB.Transaction(func(tx *gorm.DB) error {
		return applyLoyaltyForInvoice(tx, userID, &party, &invoice, loyaltySettings, input.LoyaltyPointsRedeemed)
	}); err != nil {
		utils.DB.Delete(&invoice)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	applyInvoiceSaleStock(userID, &invoice)

	if err := postInvoiceAccounting(utils.DB, userID, &invoice); err != nil {
		fmt.Printf("[DEBUG] CreateInvoice - accounting error: %v\n", err)
	}

	if invoice.AmountPaid > 0 {
		notes := fmt.Sprintf("Auto-created from sales invoice %s", invoice.InvoiceNumber)
		if invoice.IsPOS {
			notes = fmt.Sprintf("Auto-created from POS sale %s", invoice.InvoiceNumber)
		}
		// Wrap in a transaction so a failure mid-write can't leave a
		// payment-in row without its matching cash/bank transaction.
		if err := utils.DB.Transaction(func(tx *gorm.DB) error {
			return createLinkedSalePaymentIn(tx, userID, &invoice, invoice.AmountPaid, invoice.Date, notes)
		}); err != nil {
			fmt.Printf("[DEBUG] CreateInvoice - payment in error: %v\n", err)
		}
	}

	if input.IsPOS && resolvedSessionID != nil {
		utils.DB.Model(&models.POSSession{}).
			Where("user_id = ? AND id = ? AND status = ?", userID, *resolvedSessionID, "open").
			Updates(map[string]interface{}{
				"total_sales":    gorm.Expr("total_sales + ?", invoice.TotalAmount),
				"total_invoices": gorm.Expr("total_invoices + 1"),
			})
	}

	fmt.Printf("[DEBUG] CreateInvoice - Invoice created successfully: %s\n", invoice.ID)

	// Update party balance. Atomic increment — the linked payment-in above
	// already subtracted AmountPaid, so an absolute set from the stale
	// party.Balance snapshot would silently erase it.
	utils.DB.Model(&party).Update("balance", gorm.Expr("balance + ?", invoicePartyDebit(&invoice)))

	// Log invoice creation
	CreateAuditLog(
		userID,
		userName,
		"create",
		"invoice",
		&invoice.ID,
		invoice.InvoiceNumber,
		fmt.Sprintf("Created invoice: %s for %s - Amount: %.2f", invoice.InvoiceNumber, party.Name, invoice.TotalAmount),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"party_id":     input.PartyID,
			"party_name":   party.Name,
			"total_amount": invoice.TotalAmount,
			"status":       invoice.Status,
		},
		"success",
		"",
	)

	attachInvoicePaymentSplits(utils.DB, &invoice)

	// Store-configured WhatsApp purchase summary + invoice PDF (async).
	queueInvoiceWhatsApp(userID, &invoice)
	// Store-configured Telegram invoice to customer + owner alert (async).
	queueInvoiceTelegram(userID, &invoice)
	// Saudi VAT: stamp the e-invoice now (for its QR), submit to ZATCA async.
	queueZatcaForInvoice(userID, invoice.ID)

	c.JSON(http.StatusCreated, invoice)
}

func UpdateInvoice(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName = name.(string)
	}
	id := c.Param("id")

	fmt.Printf("[DEBUG] UpdateInvoice - UserID: %s, ID: %s\n", userID, id)

	var invoice models.Invoice
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Items").First(&invoice).Error; err != nil {
		fmt.Printf("[DEBUG] UpdateInvoice - Invoice not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice not found"})
		return
	}
	if invoice.Status == "cancelled" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "A cancelled invoice cannot be edited"})
		return
	}
	if msg := zatcaLockedInvoiceError(invoice.ID); msg != "" {
		c.JSON(http.StatusConflict, gin.H{"error": msg})
		return
	}

	var input struct {
		InvoiceNumber         string                    `json:"invoice_number"`
		PartyID               uuid.UUID                 `json:"party_id"`
		CustomerID            uuid.UUID                 `json:"customer_id"`
		Date                  time.Time                 `json:"date"`
		DueDate               *models.FlexibleTime      `json:"due_date"`
		PaymentTerms          int                       `json:"payment_terms"`
		Status                string                    `json:"status"`
		IsInterState          bool                      `json:"is_inter_state"`
		PlaceOfSupply         string                    `json:"place_of_supply"`
		ReverseCharge         *bool                     `json:"reverse_charge"`
		ShippingAddress       *string                   `json:"shipping_address"`
		OriginalInvoiceNumber *string                   `json:"original_invoice_number"`
		OriginalInvoiceDate   *models.FlexibleTime      `json:"original_invoice_date"`
		PaymentMode           string                    `json:"payment_mode"`
		AmountPaid            float64                   `json:"amount_paid"`
		PaymentSplits         []models.PaymentSplit     `json:"payment_splits"`
		BankAccountID         *uuid.UUID                `json:"bank_account_id"`
		Notes                 string                    `json:"notes"`
		Terms                 string                    `json:"terms"`
		InvoiceDiscount       float64                   `json:"invoice_discount"`
		AdditionalCharges     float64                   `json:"additional_charges"`
		AdditionalChargeItems []models.AdditionalCharge `json:"additional_charge_items"`
		Signature             string                    `json:"signature"`
		PDFTemplate           string                    `json:"pdf_template"`
		CustomFields          map[string]interface{}    `json:"custom_fields"`
		Items                 []struct {
			ProductID   *uuid.UUID           `json:"product_id"`
			Description string               `json:"description"`
			Quantity    models.FlexibleFloat `json:"quantity"`
			UnitPrice   models.FlexibleFloat `json:"unit_price"`
			Discount    models.FlexibleFloat `json:"discount"`
			TaxRate     models.FlexibleFloat `json:"tax_rate"`
			CessRate    models.FlexibleFloat `json:"cess_rate"`
			TaxCategory string               `json:"tax_category"`
			Unit        string               `json:"unit"`
			HSNCode     string               `json:"hsn_code"`
			BatchNo     string               `json:"batch_no"`
			ExpDate     *models.FlexibleTime `json:"exp_date"`
		} `json:"items"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		fmt.Printf("[DEBUG] UpdateInvoice - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	for i, item := range input.Items {
		if msg := invoiceItemQuantityError(i, item.Description, item.Quantity.Float64()); msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": msg})
			return
		}
	}

	if input.Status == "cancelled" && !requirePermission(c, "You don't have permission to cancel invoices", "invoices.cancel") {
		return
	}
	if !input.Date.IsZero() && input.Date.Format("2006-01-02") != invoice.Date.Format("2006-01-02") &&
		isBackdated(userID, input.Date) && !requirePermission(c, "You don't have permission to bill on a past date", "invoices.backdate") {
		return
	}
	if !utils.Can(c, "invoices.change_price") {
		for _, item := range input.Items {
			if !savedUnitPrice(userID, item.ProductID, item.UnitPrice.Float64(), invoice.Items) {
				requirePermission(c, "You don't have permission to change item prices", "invoices.change_price")
				return
			}
		}
	}
	oldMaxDiscount := 0.0
	for _, item := range invoice.Items {
		oldMaxDiscount = math.Max(oldMaxDiscount, item.Discount)
	}
	addsDiscount := input.InvoiceDiscount > invoice.InvoiceDiscount
	for _, item := range input.Items {
		addsDiscount = addsDiscount || item.Discount.Float64() > oldMaxDiscount
	}
	if addsDiscount && !requirePermission(c, "You don't have permission to give discounts", "invoices.discount") {
		return
	}

	if msg := checkMaxInvoiceDiscount(c, input.InvoiceDiscount, invoice.InvoiceDiscount); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}

	if input.PartyID == uuid.Nil && input.CustomerID != uuid.Nil {
		input.PartyID = input.CustomerID
	}

	invoiceNumber := strings.TrimSpace(input.InvoiceNumber)
	if invoiceNumber == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invoice number is required"})
		return
	}
	if invoiceNumberInUse(userID, invoiceNumber, invoice.ID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invoice number already exists"})
		return
	}

	if err := validateUserBankAccount(userID, input.BankAccountID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account"})
		return
	}

	resolvedBankAccount, err := resolveBankAccountForPaymentMode(userID, input.PaymentMode, input.BankAccountID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account for payment method"})
		return
	}

	attachInvoicePaymentSplits(utils.DB, &invoice)
	previousInvoice := invoiceCashSnapshot(invoice)
	previousStatus := invoice.Status
	previousTotal := invoice.TotalAmount

	// Reverse previously applied sale stock before rewriting items
	reverseInvoiceSaleStock(userID, invoice.ID)

	if input.CustomFields != nil {
		if err := validateCustomFields(userID, input.CustomFields); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		invoice.CustomFields = encodeCustomFieldsMap(input.CustomFields)
	}

	chargeItems, err := models.NormalizeAdditionalCharges(input.AdditionalChargeItems)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if input.PDFTemplate != "" {
		invoice.PDFTemplate = input.PDFTemplate
	}

	// Update invoice fields
	invoice.InvoiceNumber = invoiceNumber
	invoice.PartyID = input.PartyID
	invoice.Date = input.Date
	invoice.DueDate = input.DueDate.Ptr()
	invoice.PaymentTerms = input.PaymentTerms
	invoice.Status = input.Status
	invoice.IsInterState = input.IsInterState
	invoice.PaymentMode = input.PaymentMode
	invoice.AmountPaid = input.AmountPaid
	invoice.BankAccountID = resolvedBankAccount
	invoice.Notes = input.Notes
	invoice.Terms = input.Terms
	invoice.InvoiceDiscount = input.InvoiceDiscount
	// GST detail fields are only overwritten when the request carries them so
	// edits from clients that don't send these keys keep the stored values.
	if input.PlaceOfSupply != "" {
		invoice.PlaceOfSupply = strings.TrimSpace(input.PlaceOfSupply)
	}
	if input.ReverseCharge != nil {
		invoice.ReverseCharge = *input.ReverseCharge
	}
	if input.ShippingAddress != nil {
		invoice.ShippingAddress = *input.ShippingAddress
	}
	if input.OriginalInvoiceNumber != nil {
		invoice.OriginalInvoiceNumber = *input.OriginalInvoiceNumber
	}
	if input.OriginalInvoiceDate != nil {
		invoice.OriginalInvoiceDate = input.OriginalInvoiceDate.Ptr()
	}
	if input.AdditionalChargeItems != nil {
		// Labelled rows are authoritative; keep the aggregate in sync.
		if len(chargeItems) == 0 {
			invoice.AdditionalChargeItems = nil
		} else {
			invoice.AdditionalChargeItems = chargeItems
		}
		invoice.AdditionalCharges = models.SumAdditionalCharges(chargeItems)
	} else {
		invoice.AdditionalCharges = input.AdditionalCharges
	}
	invoice.Signature = input.Signature

	// Delete old items and recreate
	utils.DB.Where("invoice_id = ?", invoice.ID).Delete(&models.InvoiceItem{})

	// Re-tax under the regime the invoice was issued with (see
	// resolveSalesTaxFor); legacy invoices stay tax-free.
	var updParty models.Party
	utils.DB.Where("user_id = ? AND id = ?", userID, invoice.PartyID).First(&updParty)
	salesTx, err := resolveSalesTaxFor(userID, invoice.TaxRegime, updParty, invoice.PlaceOfSupply, invoice.IsInterState, invoice.ReverseCharge, invoice.InvoiceType)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	invoice.TaxRegime = salesTx.Regime
	invoice.Currency = salesTx.Currency
	invoice.PlaceOfSupply = salesTx.PlaceOfSupply
	invoice.IsInterState = salesTx.Ctx.InterState
	invoice.InvoiceType = salesTx.InvoiceType

	productIDs := make([]*uuid.UUID, 0, len(input.Items))
	for _, item := range input.Items {
		productIDs = append(productIDs, item.ProductID)
	}
	productTaxCategories := loadProductTaxCategories(userID, salesTx.Regime, productIDs)
	taxLines := make([]tax.Line, 0, len(input.Items))
	for _, item := range input.Items {
		taxLines = append(taxLines, tax.Line{
			Quantity:    item.Quantity.Float64(),
			UnitPrice:   item.UnitPrice.Float64(),
			DiscountPct: item.Discount.Float64(),
			TaxRate:     item.TaxRate.Float64(),
			CessRate:    item.CessRate.Float64(),
			Category:    lineTaxCategory(item.TaxCategory, item.ProductID, productTaxCategories),
		})
	}
	taxed := tax.ComputeDocument(salesTx.Ctx, taxLines, invoice.InvoiceDiscount, invoice.AdditionalCharges)
	invoice.Items = nil
	for i, item := range input.Items {
		invItem := models.InvoiceItem{
			ID:          uuid.New(),
			InvoiceID:   invoice.ID,
			ProductID:   item.ProductID,
			Description: item.Description,
			Quantity:    taxLines[i].Quantity,
			Unit:        item.Unit,
			UnitPrice:   taxLines[i].UnitPrice,
			Discount:    taxLines[i].DiscountPct,
			HSNCode:     item.HSNCode,
			BatchNo:     strings.TrimSpace(item.BatchNo),
			ExpDate:     item.ExpDate.Ptr(),
		}
		applyTaxLine(&invItem, taxed.Lines[i])
		invoice.Items = append(invoice.Items, invItem)
	}

	invoice.SubTotal = taxed.SubTotal
	invoice.DiscountTotal = taxed.DiscountTotal
	invoice.CGSTTotal = taxed.CGSTTotal
	invoice.SGSTTotal = taxed.SGSTTotal
	invoice.IGSTTotal = taxed.IGSTTotal
	invoice.CessTotal = taxed.CessTotal
	invoice.TaxTotal = taxed.TaxTotal

	totalBeforeRound := taxed.GrandTotal
	rounded := roundDocumentTotal(totalBeforeRound, invoice.TaxRegime, invoice.Currency, true)
	invoice.RoundOff = rounded - totalBeforeRound
	invoice.TotalAmount = rounded

	if invoice.Status == "paid" {
		invoice.AmountPaid = invoice.TotalAmount
	}
	if err := finalizeInvoicePaymentSplits(userID, &invoice, input.PaymentSplits, input.PaymentMode, input.BankAccountID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid bank account for payment method"})
		return
	}
	normalizeInvoicePaymentStatus(&invoice)

	// A PUT can also flip the invoice to cancelled (PATCH /status is the
	// preferred path because it collects a reason); stamp it the same way
	// so reports and previews can tell who cancelled and when.
	if previousStatus != "cancelled" && invoice.Status == "cancelled" && invoice.CancelledAt == nil {
		now := time.Now()
		invoice.CancelledAt = &now
		invoice.CancelledBy = userName
	}

	if err := utils.DB.Save(&invoice).Error; err != nil {
		fmt.Printf("[DEBUG] UpdateInvoice - DB update error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update invoice"})
		return
	}

	applyInvoiceSaleStock(userID, &invoice)

	// A status flip to cancelled reverses the linked payments the same way
	// PATCH /status does; resyncing on top would rewrite the rows that were
	// just cancelled.
	if previousStatus != "cancelled" && invoice.Status == "cancelled" {
		if err := cancelLinkedInvoicePayments(userID, &invoice, invoice.CancelReason, userName); err != nil {
			fmt.Printf("[DEBUG] UpdateInvoice - cancel payments error: %v\n", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Invoice updated but failed to cancel linked payments"})
			return
		}
		invoice.AmountPaid = 0
		if err := syncInvoiceLoyaltyOnStatusChange(utils.DB, userID, &invoice, previousStatus); err != nil {
			fmt.Printf("[DEBUG] UpdateInvoice - loyalty reversal error: %v\n", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Invoice cancelled but failed to reverse loyalty"})
			return
		}
	} else if err := resyncLinkedInvoicePayments(utils.DB, userID, &previousInvoice, &invoice); err != nil {
		fmt.Printf("[DEBUG] UpdateInvoice - payment resync error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Invoice updated but failed to update cash/bank"})
		return
	}

	// Keep the party balance in step with the invoice's debit leg: the total
	// may have changed, the invoice may have moved parties, or it may have
	// been cancelled/reinstated.
	prevDebit := previousTotal
	if previousStatus == "cancelled" {
		prevDebit = 0
	}
	newDebit := invoicePartyDebit(&invoice)
	if err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if previousInvoice.PartyID == invoice.PartyID {
			return adjustPartyBalance(tx, userID, invoice.PartyID, newDebit-prevDebit)
		}
		if err := adjustPartyBalance(tx, userID, previousInvoice.PartyID, -prevDebit); err != nil {
			return err
		}
		return adjustPartyBalance(tx, userID, invoice.PartyID, newDebit)
	}); err != nil {
		fmt.Printf("[DEBUG] UpdateInvoice - party balance error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Invoice updated but failed to update party balance"})
		return
	}

	fmt.Printf("[DEBUG] UpdateInvoice - Invoice updated successfully: %s\n", id)

	if previousStatus != invoice.Status {
		recordInvoiceStatusHistory(invoice.ID, userID, previousStatus, invoice.Status, "Invoice updated", userName)
	}

	// Log invoice update
	CreateAuditLog(
		userID,
		userName,
		"update",
		"invoice",
		&invoice.ID,
		invoice.InvoiceNumber,
		fmt.Sprintf("Updated invoice: %s - Status changed to %s", invoice.InvoiceNumber, input.Status),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"status":       input.Status,
			"amount_paid":  input.AmountPaid,
			"payment_mode": input.PaymentMode,
		},
		"success",
		"",
	)

	attachInvoicePaymentSplits(utils.DB, &invoice)
	c.JSON(http.StatusOK, invoice)
}

func DeleteInvoice(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName = name.(string)
	}
	id := c.Param("id")

	fmt.Printf("[DEBUG] DeleteInvoice - UserID: %s, ID: %s\n", userID, id)

	var invoice models.Invoice
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&invoice).Error; err != nil {
		fmt.Printf("[DEBUG] DeleteInvoice - Invoice not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice not found"})
		return
	}
	if msg := zatcaLockedInvoiceError(invoice.ID); msg != "" {
		c.JSON(http.StatusConflict, gin.H{"error": msg})
		return
	}

	var linkedCreditNotes int64
	utils.DB.Model(&models.CreditNote{}).Where("user_id = ? AND invoice_id = ?", userID, invoice.ID).Count(&linkedCreditNotes)
	if linkedCreditNotes > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Cannot delete invoice with linked credit notes"})
		return
	}

	var linkedSalesReturns int64
	utils.DB.Model(&models.SalesReturn{}).
		Where("user_id = ? AND (invoice_id = ? OR settle_invoice_id = ?)", userID, invoice.ID, invoice.ID).
		Count(&linkedSalesReturns)
	if linkedSalesReturns > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Cannot delete invoice with linked sales returns"})
		return
	}

	var linkedPaymentOuts int64
	utils.DB.Model(&models.PaymentOut{}).Where("user_id = ? AND invoice_id = ?", userID, invoice.ID).Count(&linkedPaymentOuts)
	if linkedPaymentOuts > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Cannot delete invoice with linked payment outs"})
		return
	}

	var party models.Party
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, invoice.PartyID).First(&party).Error; err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invoice party not found"})
		return
	}

	// Restore sold stock quantities; the invoice's stock ledger entries are
	// removed inside the transaction below — keeping them would leave live
	// stock above what the ledger explains and inflate the snapshot baseline.
	restoreInvoiceSaleStockQuantities(userID, invoice.ID)

	tx := utils.DB.Begin()
	if err := reverseLinkedInvoicePayments(tx, userID, &invoice); err != nil {
		tx.Rollback()
		fmt.Printf("[DEBUG] DeleteInvoice - payment reversal error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to reverse linked payments"})
		return
	}
	if err := reverseInvoiceAccounting(tx, userID, invoice.ID); err != nil {
		tx.Rollback()
		fmt.Printf("[DEBUG] DeleteInvoice - accounting reversal error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to reverse accounting entries"})
		return
	}
	// No-op when cancellation already reversed it (ledger net is 0).
	if err := reverseLoyaltyForInvoice(tx, userID, &party, &invoice, "deletion"); err != nil {
		tx.Rollback()
		fmt.Printf("[DEBUG] DeleteInvoice - loyalty reversal error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to reverse loyalty points"})
		return
	}
	if err := tx.Model(&party).Update("balance", gorm.Expr("balance - ?", invoicePartyDebit(&invoice))).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update party balance"})
		return
	}
	// The invoice's stock entries must die with it — they were generated by
	// this invoice, so deleting it while keeping them orphans the ledger.
	if err := tx.Where(
		"user_id = ? AND reference_id = ? AND reference_type = ?",
		userID, invoice.ID, "invoice",
	).Delete(&models.StockEntry{}).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to remove stock entries"})
		return
	}
	if err := tx.Delete(&invoice).Error; err != nil {
		tx.Rollback()
		fmt.Printf("[DEBUG] DeleteInvoice - DB delete error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete invoice"})
		return
	}
	if err := tx.Commit().Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete invoice"})
		return
	}

	fmt.Printf("[DEBUG] DeleteInvoice - Invoice deleted successfully: %s\n", id)

	CreateAuditLog(
		userID,
		userName,
		"delete",
		"invoice",
		&invoice.ID,
		invoice.InvoiceNumber,
		fmt.Sprintf("Deleted invoice: %s - Amount: %.2f", invoice.InvoiceNumber, invoice.TotalAmount),
		c.ClientIP(),
		c.GetHeader("User-Agent"),
		map[string]interface{}{
			"total_amount": invoice.TotalAmount,
			"amount_paid":  invoice.AmountPaid,
			"status":       invoice.Status,
			"is_pos":       invoice.IsPOS,
		},
		"success",
		"",
	)

	c.JSON(http.StatusOK, gin.H{"message": "Invoice deleted successfully"})
}

func GetNextInvoiceNumber(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	c.JSON(http.StatusOK, gin.H{"invoice_number": allocateUniqueInvoiceNumber(userID, "")})
}

// filterInvoicesByPaymentMode narrows an invoices query to those settled
// (fully or partly) with the given payment method. It mirrors
// attachInvoicePaymentSplitsList: active payment records are the source of
// truth, and the invoice's own payment_mode is the fallback for invoices
// whose payment was recorded without a Payment row. A blank mode on either
// side counts as cash. "unpaid" matches invoices with nothing received.
func filterInvoicesByPaymentMode(db *gorm.DB, mode string) *gorm.DB {
	mode = strings.ToLower(strings.TrimSpace(mode))
	if mode == "" {
		return db
	}
	const activePayments = `SELECT 1 FROM payments p WHERE p.invoice_id = invoices.id
		AND COALESCE(p.status, '') != 'cancelled' AND p.deleted_at IS NULL
		AND (COALESCE(p.amount_received, 0) - COALESCE(p.payment_in_discount, 0)) > 0.009`
	if mode == paymentMethodUnpaid {
		return db.Where("COALESCE(invoices.amount_paid, 0) <= 0.009 AND NOT EXISTS ("+activePayments+")")
	}
	normalized := func(col string) string {
		return "COALESCE(NULLIF(LOWER(TRIM(COALESCE(" + col + ", ''))), ''), 'cash')"
	}
	return db.Where(
		"EXISTS ("+activePayments+" AND "+normalized("p.mode")+" = ?)"+
			" OR (NOT EXISTS ("+activePayments+") AND COALESCE(invoices.amount_paid, 0) > 0.009 AND "+normalized("invoices.payment_mode")+" = ?)",
		mode, mode,
	)
}

func invoiceListFilters(c *gin.Context) func(*gorm.DB) *gorm.DB {
	return func(db *gorm.DB) *gorm.DB {
		if from := c.Query("from"); from != "" {
			db = db.Where(utils.SQLDateGTE("date"), from)
		}
		if to := c.Query("to"); to != "" {
			db = db.Where(utils.SQLDateLTE("date"), to)
		}
		if status := c.Query("status"); status != "" {
			db = db.Where("status = ?", status)
		}
		if partyID := c.Query("party_id"); partyID != "" {
			db = db.Where("party_id = ?", partyID)
		}
		return filterInvoicesByPaymentMode(db, c.Query("payment_mode"))
	}
}

func GetInvoiceStats(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	filters := invoiceListFilters(c)

	var stats struct {
		TotalSales float64 `json:"total_sales"`
		Paid       float64 `json:"paid"`
		Unpaid     float64 `json:"unpaid"`
		Cancelled  float64 `json:"cancelled"`
	}

	// Total Sales (excluding cancelled)
	utils.DB.Model(&models.Invoice{}).Where("user_id = ? AND status != ?", userID, "cancelled").
		Scopes(filters).
		Select("COALESCE(SUM(total_amount), 0)").Scan(&stats.TotalSales)

	// Paid
	utils.DB.Model(&models.Invoice{}).Where("user_id = ? AND status = ?", userID, "paid").
		Scopes(filters).
		Select("COALESCE(SUM(total_amount), 0)").Scan(&stats.Paid)

	// Unpaid (sent, partial, overdue — remaining balance on issued invoices)
	utils.DB.Model(&models.Invoice{}).Where("user_id = ? AND status IN ?", userID, []string{"sent", "partial", "overdue"}).
		Scopes(filters).
		Select("COALESCE(SUM(total_amount - amount_paid), 0)").Scan(&stats.Unpaid)

	// Cancelled
	utils.DB.Model(&models.Invoice{}).Where("user_id = ? AND status = ?", userID, "cancelled").
		Scopes(filters).
		Select("COALESCE(SUM(total_amount), 0)").Scan(&stats.Cancelled)

	c.JSON(http.StatusOK, stats)
}

func GenerateInvoicePDF(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var invoice models.Invoice
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).
		Preload("Party").
		Preload("Items").
		Preload("Items.Product").
		First(&invoice).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice not found"})
		return
	}
	attachInvoicePaymentSplits(utils.DB, &invoice)

	settings := loadPrintSettings(userID)
	storeID, _ := currentStoreID(c)
	business := resolveSellerBusiness(userID, &storeID)

	pdfBytes, err := buildInvoiceDocumentPDF(invoice, &business, settings)
	if err != nil {
		log.Printf("GenerateInvoicePDF: invoice %s: %v", invoice.ID, err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate invoice PDF"})
		return
	}

	c.Header("Content-Type", "application/pdf")
	c.Header("Content-Disposition", fmt.Sprintf("inline; filename=%q", invoiceDownloadFilename(invoice.InvoiceNumber, invoice.Party.Name, invoice.ID.String())))
	c.Data(http.StatusOK, "application/pdf", pdfBytes)
}

// DownloadInvoicesPDFZip streams a ZIP containing one PDF per requested
// invoice. At most the user's configured bulk-download limit (default 25) may
// be requested at once; unknown ids or PDF failures are reported in a
// _skipped.csv manifest inside the ZIP.
func DownloadInvoicesPDFZip(c *gin.Context) {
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

	var invoices []models.Invoice
	if err := utils.DB.Where("user_id = ? AND id IN ?", userID, ids).
		Preload("Party").
		Preload("Items").
		Preload("Items.Product").
		Find(&invoices).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load invoices"})
		return
	}
	attachInvoicePaymentSplitsList(utils.DB, invoices)

	byID := make(map[uuid.UUID]*models.Invoice, len(invoices))
	for i := range invoices {
		byID[invoices[i].ID] = &invoices[i]
	}

	settings := loadPrintSettings(userID)
	storeID, _ := currentStoreID(c)
	business := resolveSellerBusiness(userID, &storeID)

	c.Header("Content-Type", "application/zip")
	c.Header("Content-Disposition", fmt.Sprintf(`attachment; filename="invoices_%s.zip"`, time.Now().Format("20060102-150405")))

	zw := zip.NewWriter(c.Writer)
	manifest := bytes.NewBuffer(nil)
	manifest.WriteString("invoice_number,reason\n")
	skipped := 0
	for _, id := range ids {
		inv, ok := byID[id]
		if !ok {
			fmt.Fprintf(manifest, "%s,%s\n", id.String(), "not found")
			skipped++
			continue
		}
		pdfBytes, err := buildInvoiceDocumentPDF(*inv, &business, settings)
		if err != nil {
			log.Printf("DownloadInvoicesPDFZip: invoice %s: %v", inv.ID, err)
			fmt.Fprintf(manifest, "%s,%s\n", sanitizeCSVField(inv.InvoiceNumber), "pdf generation failed")
			skipped++
			continue
		}
		w, err := zw.Create(invoiceDownloadFilename(inv.InvoiceNumber, inv.Party.Name, inv.ID.String()))
		if err != nil {
			fmt.Fprintf(manifest, "%s,%s\n", sanitizeCSVField(inv.InvoiceNumber), "zip write failed")
			skipped++
			continue
		}
		if _, err := w.Write(pdfBytes); err != nil {
			fmt.Fprintf(manifest, "%s,%s\n", sanitizeCSVField(inv.InvoiceNumber), "zip write failed")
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

// invoiceItemQuantityError rejects line items whose quantity is zero or
// negative. Without this check a 0 qty line is totalled as 0 but persisted as
// 1 (InvoiceItem.Quantity has a GORM default of 1, which replaces the zero
// value on insert), so the PDF and stock deduction disagree with the total.
func invoiceItemQuantityError(index int, description string, qty float64) string {
	if qty > 0 {
		return ""
	}
	name := strings.TrimSpace(description)
	if name == "" {
		name = fmt.Sprintf("item %d", index+1)
	}
	return fmt.Sprintf("Quantity for %q must be greater than 0", name)
}
