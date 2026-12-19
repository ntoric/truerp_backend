package controllers

import (
	"encoding/csv"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
	"truerp/models"
	"truerp/services"
	"truerp/tax"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

type invoiceImportLine struct {
	rowNum          int
	invoiceNumber   string
	date            time.Time
	partyName       string
	dueDate         *time.Time
	status          string
	paymentMode     string
	amountPaid      float64
	isInterState    bool
	notes           string
	itemDescription string
	quantity        float64
	unit            string
	unitPrice       float64
	discount        float64
	taxRate         float64
	taxCategory     string // optional VAT category column
}

// invoiceImportDefaults holds optional default values applied when a CSV cell
// is blank. Populated from form fields on the import request.
type invoiceImportDefaults struct {
	status  string
	unit    string
	taxRate float64
}

func ImportInvoicesCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	userName := ""
	if name, exists := c.Get("user_name"); exists {
		userName = name.(string)
	}

	file, err := c.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No file uploaded"})
		return
	}

	src, err := file.Open()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to open file"})
		return
	}
	defer src.Close()
	content, err := io.ReadAll(src)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to read file"})
		return
	}

	// Optional defaults applied when the CSV cell is blank.
	def := invoiceImportDefaults{
		status:  strings.TrimSpace(c.PostForm("default_status")),
		unit:    strings.TrimSpace(c.PostForm("default_unit")),
		taxRate: parseFloat(c.PostForm("default_tax_rate")),
	}

	result, errs, perr := importInvoicesRows(userID, userName, content, def, c.ClientIP(), c.GetHeader("User-Agent"), nil)
	if perr != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": perr.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"imported": result["imported"], "errors": errs})
}

func importInvoicesRows(userID uuid.UUID, userName string, content []byte, def invoiceImportDefaults, clientIP, userAgent string, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	reader := csv.NewReader(strings.NewReader(string(content)))
	reader.FieldsPerRecord = -1
	reader.LazyQuotes = true
	records, err := reader.ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read CSV: %w", err)
	}

	if len(records) < 2 {
		return nil, nil, fmt.Errorf("CSV file is empty or has no data")
	}

	headers := records[0]
	dataRows := records[1:]

	groups := make(map[string][]invoiceImportLine)
	groupOrder := []string{}
	var errors []string

	for i, record := range dataRows {
		if progress != nil {
			progress(i+1, len(dataRows), 0)
		}
		rowNum := i + 2
		if len(record) == 0 || strings.TrimSpace(strings.Join(record, "")) == "" {
			continue
		}

		line, parseErr := parseInvoiceImportRow(rowNum, record, headers, def)
		if parseErr != nil {
			errors = append(errors, parseErr.Error())
			continue
		}

		groupKey := line.invoiceNumber
		if groupKey == "" {
			groupKey = fmt.Sprintf("__auto_%d__", rowNum)
		}

		if _, exists := groups[groupKey]; !exists {
			groupOrder = append(groupOrder, groupKey)
		}
		groups[groupKey] = append(groups[groupKey], line)
	}

	importedCount := 0
	for _, groupKey := range groupOrder {
		lines := groups[groupKey]
		if len(lines) == 0 {
			continue
		}

		if err := createImportedInvoice(userID, userName, lines, clientIP, userAgent); err != nil {
			errors = append(errors, fmt.Sprintf("Invoice %s: %v", displayInvoiceImportKey(groupKey, lines[0]), err))
			continue
		}
		importedCount++
	}

	return map[string]interface{}{"imported": importedCount}, errors, nil
}

func parseInvoiceImportRow(rowNum int, record, headers []string, def invoiceImportDefaults) (invoiceImportLine, error) {
	line := invoiceImportLine{rowNum: rowNum}

	line.invoiceNumber = strings.TrimSpace(firstCSVValue(record, headers,
		"Invoice Number", "Invoice #", "Invoice No", "InvoiceNo"))
	line.partyName = strings.TrimSpace(firstCSVValue(record, headers, "Party Name", "Customer", "Customer Name"))
	if line.partyName == "" {
		return line, fmt.Errorf("Row %d: Party Name is required", rowNum)
	}

	dateStr := strings.TrimSpace(firstCSVValue(record, headers, "Date", "Invoice Date"))
	parsedDate, err := parseImportDate(dateStr)
	if err != nil {
		return line, fmt.Errorf("Row %d: %v", rowNum, err)
	}
	line.date = parsedDate

	if dueStr := strings.TrimSpace(firstCSVValue(record, headers, "Due Date", "DueDate")); dueStr != "" {
		if dueDate, err := parseImportDate(dueStr); err == nil {
			line.dueDate = &dueDate
		}
	}

	line.status = strings.ToLower(strings.TrimSpace(firstCSVValue(record, headers, "Status")))
	if line.status == "" {
		if def.status != "" {
			line.status = def.status
		} else {
			line.status = "draft"
		}
	}
	if !allowedInvoiceStatuses[line.status] {
		return line, fmt.Errorf("Row %d: Invalid status %q", rowNum, line.status)
	}

	line.paymentMode = strings.TrimSpace(firstCSVValue(record, headers, "Payment Mode", "PaymentMode"))
	line.amountPaid = parseCurrencyAmount(firstCSVValue(record, headers, "Amount Paid", "AmountPaid", "Received Amount"))
	line.isInterState = parseBool(firstCSVValue(record, headers, "Is Inter State", "Inter State", "IsInterState"))
	line.notes = strings.TrimSpace(firstCSVValue(record, headers, "Notes"))

	line.itemDescription = strings.TrimSpace(firstCSVValue(record, headers, "Item Description", "Description", "Item"))
	line.quantity = parseFloat(firstCSVValue(record, headers, "Quantity", "Qty"))
	line.unit = strings.TrimSpace(firstCSVValue(record, headers, "Unit"))
	line.unitPrice = parseCurrencyAmount(firstCSVValue(record, headers, "Unit Price", "Rate", "Price"))
	line.discount = parseFloat(firstCSVValue(record, headers, "Discount %", "Discount", "Disc %"))
	line.taxRate = parseFloat(firstCSVValue(record, headers, "Tax Rate %", "Tax Rate", "Tax %", "GST %", "VAT %"))
	line.taxCategory = firstCSVValue(record, headers, "Tax Category", "VAT Category")

	amount := parseCurrencyAmount(firstCSVValue(record, headers, "Amount", "Total Amount", "Total"))
	if line.itemDescription == "" && amount > 0 {
		line.itemDescription = "Imported item"
		line.quantity = 1
		line.unitPrice = amount
	}

	if line.itemDescription == "" {
		return line, fmt.Errorf("Row %d: Item Description or Amount is required", rowNum)
	}
	if line.quantity <= 0 {
		line.quantity = 1
	}
	if line.unit == "" {
		if def.unit != "" {
			line.unit = def.unit
		} else {
			line.unit = "pcs"
		}
	}
	if line.unitPrice <= 0 {
		return line, fmt.Errorf("Row %d: Unit Price or Amount is required", rowNum)
	}

	return line, nil
}

func createImportedInvoice(userID uuid.UUID, userName string, lines []invoiceImportLine, clientIP, userAgent string) error {
	header := lines[0]

	var party models.Party
	if err := utils.DB.Where("user_id = ? AND LOWER(name) = LOWER(?)", userID, header.partyName).First(&party).Error; err != nil {
		return fmt.Errorf("party %q not found", header.partyName)
	}

	invoiceNumber := strings.TrimSpace(header.invoiceNumber)
	if invoiceNumber == "" {
		invoiceNumber = allocateUniqueInvoiceNumber(userID, "")
	} else if invoiceNumberInUse(userID, invoiceNumber, uuid.Nil) {
		return fmt.Errorf("invoice number %q already exists", invoiceNumber)
	}

	salesTx, err := resolveSalesTax(userID, party, "", header.isInterState, false, "")
	if err != nil {
		return err
	}
	invoice := models.Invoice{
		ID:            uuid.New(),
		UserID:        userID,
		InvoiceNumber: invoiceNumber,
		InvoiceType:   "tax_invoice",
		TaxRegime:     salesTx.Regime,
		Currency:      salesTx.Currency,
		PlaceOfSupply: salesTx.PlaceOfSupply,
		PartyID:       party.ID,
		Date:          header.date,
		DueDate:       header.dueDate,
		Status:        header.status,
		PaymentMode:   header.paymentMode,
		AmountPaid:    header.amountPaid,
		Notes:         header.notes,
		IsInterState:  salesTx.Ctx.InterState,
	}
	if salesTx.Regime != string(tax.RegimeNone) {
		invoice.InvoiceType = salesTx.InvoiceType
	}

	// Under the default regime billing is tax-free (line rates ignored);
	// GST/VAT businesses are taxed by the engine.
	taxLines := make([]tax.Line, 0, len(lines))
	productIDs := make([]*uuid.UUID, 0, len(lines))
	for _, line := range lines {
		var productID *uuid.UUID
		var product models.Product
		if err := utils.DB.Where("user_id = ? AND LOWER(name) = LOWER(?)", userID, line.itemDescription).First(&product).Error; err == nil {
			productID = &product.ID
		}
		productIDs = append(productIDs, productID)
		taxLines = append(taxLines, tax.Line{Quantity: line.quantity, UnitPrice: line.unitPrice, DiscountPct: line.discount, TaxRate: line.taxRate, Category: line.taxCategory})
	}
	cats := loadProductTaxCategories(userID, salesTx.Regime, productIDs)
	for i := range taxLines {
		taxLines[i].Category = lineTaxCategory(taxLines[i].Category, productIDs[i], cats)
	}
	taxed := tax.Compute(salesTx.Ctx, taxLines)
	for i, line := range lines {
		item := models.InvoiceItem{
			ID:          uuid.New(),
			ProductID:   productIDs[i],
			Description: line.itemDescription,
			Quantity:    line.quantity,
			Unit:        line.unit,
			UnitPrice:   line.unitPrice,
			Discount:    line.discount,
		}
		applyTaxLine(&item, taxed.Lines[i])
		invoice.Items = append(invoice.Items, item)
	}

	total := taxed.SubTotal - taxed.DiscountTotal + taxed.TaxTotal + taxed.CessTotal
	roundedTotal := roundDocumentTotal(total, salesTx.Regime, salesTx.Currency, false)

	invoice.SubTotal = taxed.SubTotal
	invoice.DiscountTotal = taxed.DiscountTotal
	invoice.TaxTotal = taxed.TaxTotal
	invoice.CGSTTotal = taxed.CGSTTotal
	invoice.SGSTTotal = taxed.SGSTTotal
	invoice.IGSTTotal = taxed.IGSTTotal
	invoice.CessTotal = taxed.CessTotal
	invoice.RoundOff = roundedTotal - total
	invoice.TotalAmount = roundedTotal

	if invoice.Status == "paid" {
		invoice.AmountPaid = invoice.TotalAmount
	} else if invoice.AmountPaid > invoice.TotalAmount {
		invoice.AmountPaid = invoice.TotalAmount
	}

	normalizeInvoicePaymentStatus(&invoice)

	if err := utils.DB.Create(&invoice).Error; err != nil {
		return fmt.Errorf("failed to create invoice: %w", err)
	}

	recordInvoiceStatusHistory(invoice.ID, userID, "", invoice.Status, "Invoice imported from CSV", userName)

	applyInvoiceSaleStock(userID, &invoice)

	if err := postInvoiceAccounting(utils.DB, userID, &invoice); err != nil {
		fmt.Printf("[DEBUG] createImportedInvoice - accounting error: %v\n", err)
	}

	if invoice.AmountPaid > 0 {
		notes := fmt.Sprintf("Auto-created from sales invoice %s", invoice.InvoiceNumber)
		if err := createLinkedSalePaymentIn(utils.DB, userID, &invoice, invoice.AmountPaid, invoice.Date, notes); err != nil {
			fmt.Printf("[DEBUG] createImportedInvoice - payment in error: %v\n", err)
		}
	}

	utils.DB.Model(&party).Update("balance", gorm.Expr("balance + ?", invoice.TotalAmount))

	CreateAuditLog(
		userID,
		userName,
		"create",
		"invoice",
		&invoice.ID,
		invoice.InvoiceNumber,
		fmt.Sprintf("Imported invoice: %s for %s - Amount: %.2f", invoice.InvoiceNumber, party.Name, invoice.TotalAmount),
		clientIP,
		userAgent,
		map[string]interface{}{
			"party_id":     party.ID,
			"party_name":   party.Name,
			"total_amount": invoice.TotalAmount,
			"status":       invoice.Status,
			"source":       "csv_import",
		},
		"success",
		"",
	)

	return nil
}

func parseImportDate(value string) (time.Time, error) {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}, fmt.Errorf("date is required")
	}

	// DD/MM/YYYY is tried first because the migration import files use that
	// format. MM/DD/YYYY is kept as a fallback for unambiguous inputs, but any
	// date that can be read as day-first (e.g. 13/05/2024 or 05/06/2024) is
	// resolved as DD/MM/YYYY.
	formats := []string{
		"02/01/2006",
		"2006-01-02",
		"02 Jan 2006",
		"2 Jan 2006",
		"01/02/2006",
		"2006/01/02",
		time.RFC3339,
	}

	for _, format := range formats {
		if parsed, err := time.Parse(format, value); err == nil {
			return parsed, nil
		}
	}

	return time.Time{}, fmt.Errorf("invalid date %q", value)
}

func parseCurrencyAmount(value string) float64 {
	value = strings.TrimSpace(value)
	value = strings.ReplaceAll(value, "₹", "")
	value = strings.ReplaceAll(value, "Rs.", "")
	for _, code := range []string{"AED", "SAR", "OMR", "BHD"} {
		value = strings.ReplaceAll(value, code, "")
	}
	value = strings.ReplaceAll(value, "rs.", "")
	value = strings.ReplaceAll(value, ",", "")
	return parseFloat(value)
}

func displayInvoiceImportKey(groupKey string, line invoiceImportLine) string {
	if strings.HasPrefix(groupKey, "__auto_") {
		return fmt.Sprintf("row %d", line.rowNum)
	}
	return groupKey
}
