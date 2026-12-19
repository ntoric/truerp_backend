package controllers

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type GSTSummary struct {
	Period         string  `json:"period"`
	TotalSales     float64 `json:"total_sales"`
	TotalPurchases float64 `json:"total_purchases"`
	CGST           float64 `json:"cgst"`
	SGST           float64 `json:"sgst"`
	IGST           float64 `json:"igst"`
	TotalTax       float64 `json:"total_tax"`
	Liability      float64 `json:"liability"`
}

func GetGSTSummary(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	period := c.Query("period")

	if period == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "period is required (format: YYYY-MM)"})
		return
	}

	year, month, _ := time.Now().Date()
	var startDate, endDate time.Time
	if _, err := fmt.Sscanf(period, "%d-%d", &year, &month); err == nil {
		startDate = time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
		endDate = startDate.AddDate(0, 1, -1)
	}

	var salesResult struct {
		CGST         float64
		SGST         float64
		IGST         float64
		TotalSales   float64
		TaxableValue float64
		Exempted     float64
		NilRated     float64
	}
	utils.DB.Model(&models.Invoice{}).
		Where("user_id = ? AND date >= ? AND date <= ? AND status != 'cancelled'", userID, startDate, endDate).
		Select(`
			COALESCE(SUM(cgst_total), 0) as cgst,
			COALESCE(SUM(sgst_total), 0) as sgst,
			COALESCE(SUM(igst_total), 0) as igst,
			COALESCE(SUM(total_amount), 0) as total_sales,
			COALESCE(SUM(CASE WHEN tax_rate > 0 THEN sub_total - discount_total ELSE 0 END), 0) as taxable_value,
			COALESCE(SUM(CASE WHEN tax_rate = 0 AND is_inter_state = false THEN sub_total ELSE 0 END), 0) as exempted,
			COALESCE(SUM(CASE WHEN tax_rate = 0 AND is_inter_state = true THEN sub_total ELSE 0 END), 0) as nil_rated
		`).
		Scan(&salesResult)

	var purchaseResult struct {
		CGST           float64
		SGST           float64
		IGST           float64
		TotalPurchases float64
		TaxableValue   float64
	}
	utils.DB.Model(&models.PurchaseReceipt{}).
		Where("user_id = ? AND receipt_date >= ? AND receipt_date <= ? AND status = 'submitted'", userID, startDate, endDate).
		Select(`
			COALESCE(SUM(tax_total * 0.5), 0) as cgst,
			COALESCE(SUM(tax_total * 0.5), 0) as sgst,
			COALESCE(SUM(tax_total), 0) as igst,
			COALESCE(SUM(total_amount), 0) as total_purchases,
			COALESCE(SUM(sub_total), 0) as taxable_value
		`).
		Scan(&purchaseResult)

	// Input tax credit is the tax on the period's purchases (the same source
	// as the tax module's summary); there is no separate ITC register.
	itcResult := struct{ CGSTAvailable, SGSTAvailable, IGSTAvailable float64 }{
		purchaseResult.CGST, purchaseResult.SGST, purchaseResult.IGST,
	}

	summary := GSTSummary{
		Period:         period,
		TotalSales:     salesResult.TotalSales,
		TotalPurchases: purchaseResult.TotalPurchases,
		CGST:           salesResult.CGST - purchaseResult.CGST,
		SGST:           salesResult.SGST - purchaseResult.SGST,
		IGST:           salesResult.IGST - purchaseResult.IGST,
		TotalTax:       (salesResult.CGST + salesResult.SGST + salesResult.IGST) - (purchaseResult.CGST + purchaseResult.SGST + purchaseResult.IGST),
		Liability:      (salesResult.CGST + salesResult.SGST + salesResult.IGST) - (purchaseResult.CGST + purchaseResult.SGST + purchaseResult.IGST),
	}

	c.JSON(http.StatusOK, gin.H{
		"summary": summary,
		"details": gin.H{
			"sales": gin.H{
				"total_sales":   salesResult.TotalSales,
				"taxable_value": salesResult.TaxableValue,
				"exempted":      salesResult.Exempted,
				"nil_rated":     salesResult.NilRated,
				"cgst":          salesResult.CGST,
				"sgst":          salesResult.SGST,
				"igst":          salesResult.IGST,
			},
			"purchases": gin.H{
				"total_purchases": purchaseResult.TotalPurchases,
				"taxable_value":   purchaseResult.TaxableValue,
				"cgst":            purchaseResult.CGST,
				"sgst":            purchaseResult.SGST,
				"igst":            purchaseResult.IGST,
			},
			"itc": gin.H{
				"cgst_available": itcResult.CGSTAvailable,
				"sgst_available": itcResult.SGSTAvailable,
				"igst_available": itcResult.IGSTAvailable,
				"total_itc":      itcResult.CGSTAvailable + itcResult.SGSTAvailable + itcResult.IGSTAvailable,
			},
		},
	})
}

func GetGSTR1(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	period := c.Query("period")

	if period == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "period is required"})
		return
	}

	year, month, _ := time.Now().Date()
	var startDate, endDate time.Time
	if _, err := fmt.Sscanf(period, "%d-%d", &year, &month); err == nil {
		startDate = time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
		endDate = startDate.AddDate(0, 1, -1)
	}

	var invoices []models.Invoice
	utils.DB.Where("user_id = ? AND date >= ? AND date <= ? AND status != 'cancelled'", userID, startDate, endDate).
		Preload("Party").Preload("Items").Find(&invoices)

	type GSTR1Record struct {
		InvoiceNumber string  `json:"invoice_number"`
		InvoiceDate   string  `json:"invoice_date"`
		PartyName     string  `json:"party_name"`
		GSTIN         string  `json:"party_gstin"`
		PlaceOfSupply string  `json:"place_of_supply"`
		InvoiceValue  float64 `json:"invoice_value"`
		TaxableValue  float64 `json:"taxable_value"`
		CGST          float64 `json:"cgst"`
		SGST          float64 `json:"sgst"`
		IGST          float64 `json:"igst"`
		InvoiceType   string  `json:"invoice_type"`
	}

	var records []GSTR1Record
	for _, inv := range invoices {
		records = append(records, GSTR1Record{
			InvoiceNumber: inv.InvoiceNumber,
			InvoiceDate:   inv.Date.Format("02-01-2006"),
			PartyName:     inv.Party.Name,
			GSTIN:         inv.Party.GSTIN,
			PlaceOfSupply: inv.Party.State,
			InvoiceValue:  inv.TotalAmount,
			TaxableValue:  inv.SubTotal - inv.DiscountTotal,
			CGST:          inv.CGSTTotal,
			SGST:          inv.SGSTTotal,
			IGST:          inv.IGSTTotal,
			InvoiceType:   inv.InvoiceType,
		})
	}

	c.JSON(http.StatusOK, gin.H{"period": period, "data": records})
}

func GetGSTR2(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	period := c.Query("period")

	if period == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "period is required"})
		return
	}

	year, month, _ := time.Now().Date()
	var startDate, endDate time.Time
	if _, err := fmt.Sscanf(period, "%d-%d", &year, &month); err == nil {
		startDate = time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
		endDate = startDate.AddDate(0, 1, -1)
	}

	var receipts []models.PurchaseReceipt
	utils.DB.Where("user_id = ? AND receipt_date >= ? AND receipt_date <= ? AND status = 'submitted'", userID, startDate, endDate).
		Preload("Party").Preload("Items").Find(&receipts)

	type GSTR2Record struct {
		BillNumber   string  `json:"bill_number"`
		ReceiptDate  string  `json:"receipt_date"`
		PartyName    string  `json:"party_name"`
		GSTIN        string  `json:"party_gstin"`
		InvoiceValue float64 `json:"invoice_value"`
		TaxableValue float64 `json:"taxable_value"`
		CGST         float64 `json:"cgst"`
		SGST         float64 `json:"sgst"`
		IGST         float64 `json:"igst"`
	}

	var records []GSTR2Record
	for _, rec := range receipts {
		records = append(records, GSTR2Record{
			BillNumber:   rec.ReceiptNumber,
			ReceiptDate:  rec.ReceiptDate.Format("02-01-2006"),
			PartyName:    rec.Party.Name,
			GSTIN:        rec.Party.GSTIN,
			InvoiceValue: rec.TotalAmount,
			TaxableValue: rec.SubTotal,
			CGST:         rec.TaxTotal * 0.5,
			SGST:         rec.TaxTotal * 0.5,
			IGST:         rec.TaxTotal,
		})
	}

	c.JSON(http.StatusOK, gin.H{"period": period, "data": records})
}

func GetGSTR3B(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	period := c.Query("period")

	if period == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "period is required"})
		return
	}

	year, month, _ := time.Now().Date()
	var startDate, endDate time.Time
	if _, err := fmt.Sscanf(period, "%d-%d", &year, &month); err == nil {
		startDate = time.Date(year, month, 1, 0, 0, 0, 0, time.UTC)
		endDate = startDate.AddDate(0, 1, -1)
	}

	type GSTR3B struct {
		Period            string  `json:"period"`
		TotalTaxLiability float64 `json:"total_tax_liability"`
		IGSTLiability     float64 `json:"igst_liability"`
		CGSTLiability     float64 `json:"cgst_liability"`
		SGSTLiability     float64 `json:"sgst_liability"`
		TotalITC          float64 `json:"total_itc"`
		TaxPayable        float64 `json:"tax_payable"`
	}

	var gstr3bResult struct {
		CGST float64
		SGST float64
		IGST float64
	}
	utils.DB.Model(&models.Invoice{}).
		Where("user_id = ? AND date >= ? AND date <= ? AND status != 'cancelled'", userID, startDate, endDate).
		Select("COALESCE(SUM(cgst_total), 0) as cgst, COALESCE(SUM(sgst_total), 0) as sgst, COALESCE(SUM(igst_total), 0) as igst").
		Scan(&gstr3bResult)

	summary := GSTR3B{
		Period:            period,
		CGSTLiability:     gstr3bResult.CGST,
		SGSTLiability:     gstr3bResult.SGST,
		IGSTLiability:     gstr3bResult.IGST,
		TotalTaxLiability: gstr3bResult.CGST + gstr3bResult.SGST + gstr3bResult.IGST,
		TaxPayable:        gstr3bResult.CGST + gstr3bResult.SGST + gstr3bResult.IGST,
	}

	c.JSON(http.StatusOK, summary)
}

type EInvoiceRequest struct {
	InvoiceID uuid.UUID `json:"invoice_id" binding:"required"`
}

type EInvoiceResponse struct {
	IRN         string    `json:"irn"`
	InvoiceID   uuid.UUID `json:"invoice_id"`
	Status      string    `json:"status"`
	QRCode      string    `json:"qr_code"`
	EWBNumber   string    `json:"ewb_number,omitempty"`
	GeneratedAt time.Time `json:"generated_at"`
}

func GenerateEInvoice(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input EInvoiceRequest
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var invoice models.Invoice
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, input.InvoiceID).First(&invoice).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice not found"})
		return
	}

	if invoice.TotalAmount < 10000 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "E-invoice not required for amounts below ₹10,000"})
		return
	}

	now := time.Now()
	irn := generateIRN(invoice.InvoiceNumber, invoice.TotalAmount)

	if err := utils.DB.Model(&invoice).Updates(map[string]interface{}{
		"irn":                    irn,
		"e_invoice_status":       "generated",
		"e_invoice_generated_at": now,
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save e-invoice"})
		return
	}

	response := EInvoiceResponse{
		IRN:         irn,
		InvoiceID:   invoice.ID,
		Status:      "Generated",
		QRCode:      "IRN:" + irn,
		GeneratedAt: now,
	}

	c.JSON(http.StatusOK, response)
}

func CancelEInvoice(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		InvoiceID    uuid.UUID `json:"invoice_id" binding:"required"`
		CancelReason string    `json:"cancel_reason" binding:"required"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var invoice models.Invoice
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, input.InvoiceID).First(&invoice).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice not found"})
		return
	}

	if invoice.IRN == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No e-invoice found for this invoice"})
		return
	}

	now := time.Now()
	if err := utils.DB.Model(&invoice).Updates(map[string]interface{}{
		"e_invoice_status": "cancelled",
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to cancel e-invoice"})
		return
	}

	response := EInvoiceResponse{
		IRN:         invoice.IRN,
		InvoiceID:   input.InvoiceID,
		Status:      "Cancelled",
		GeneratedAt: now,
	}

	c.JSON(http.StatusOK, response)
}

type EWayBillRequest struct {
	InvoiceID   uuid.UUID `json:"invoice_id" binding:"required"`
	Transporter string    `json:"transporter"`
	VehicleNo   string    `json:"vehicle_no"`
	Distance    int       `json:"distance"`
}

type EWayBillResponse struct {
	EWBNumber   string    `json:"ewb_number"`
	InvoiceID   uuid.UUID `json:"invoice_id"`
	Status      string    `json:"status"`
	ValidUntil  time.Time `json:"valid_until"`
	GeneratedAt time.Time `json:"generated_at"`
}

func GenerateEWayBill(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input EWayBillRequest
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var invoice models.Invoice
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, input.InvoiceID).First(&invoice).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice not found"})
		return
	}

	now := time.Now()
	validUntil := now.AddDate(0, 0, 8)
	ewbNumber := generateEWBNumber()

	if err := utils.DB.Model(&invoice).Updates(map[string]interface{}{
		"eway_bill_number":      ewbNumber,
		"eway_bill_status":      "generated",
		"eway_bill_valid_until": validUntil,
		"eway_bill_required":    true,
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save e-way bill"})
		return
	}

	response := EWayBillResponse{
		EWBNumber:   ewbNumber,
		InvoiceID:   input.InvoiceID,
		Status:      "Generated",
		ValidUntil:  validUntil,
		GeneratedAt: now,
	}

	c.JSON(http.StatusOK, response)
}

func CancelEWayBill(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		EWBNo        string `json:"ewb_no" binding:"required"`
		CancelReason string `json:"cancel_reason" binding:"required"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var invoice models.Invoice
	if err := utils.DB.Where("user_id = ? AND eway_bill_number = ?", userID, input.EWBNo).First(&invoice).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "E-way bill not found"})
		return
	}

	if err := utils.DB.Model(&invoice).Updates(map[string]interface{}{
		"eway_bill_status": "cancelled",
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to cancel e-way bill"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"status": "Cancelled", "ewb_number": input.EWBNo})
}

func GetEInvoiceHistory(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var invoices []models.Invoice
	if err := utils.DB.Where("user_id = ? AND irn != '' AND e_invoice_status IN ?", userID, []string{"generated", "cancelled"}).
		Order("updated_at DESC").
		Find(&invoices).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch e-invoice history"})
		return
	}

	history := make([]gin.H, 0, len(invoices))
	for _, inv := range invoices {
		status := "Generated"
		if inv.EInvoiceStatus == "cancelled" {
			status = "Cancelled"
		}
		generatedAt := inv.UpdatedAt
		if inv.EInvoiceGeneratedAt != nil {
			generatedAt = *inv.EInvoiceGeneratedAt
		}
		history = append(history, gin.H{
			"irn":            inv.IRN,
			"invoice_id":     inv.ID,
			"invoice_number": inv.InvoiceNumber,
			"status":         status,
			"generated_at":   generatedAt,
		})
	}

	c.JSON(http.StatusOK, history)
}

func GetEWayBillHistory(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var invoices []models.Invoice
	if err := utils.DB.Where("user_id = ? AND eway_bill_number != '' AND eway_bill_status IN ?", userID, []string{"generated", "cancelled"}).
		Order("updated_at DESC").
		Find(&invoices).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch e-way bill history"})
		return
	}

	history := make([]gin.H, 0, len(invoices))
	for _, inv := range invoices {
		status := "Generated"
		if inv.EWayBillStatus == "cancelled" {
			status = "Cancelled"
		}
		validUntil := inv.UpdatedAt.AddDate(0, 0, 8)
		if inv.EWayBillValidUntil != nil {
			validUntil = *inv.EWayBillValidUntil
		}
		history = append(history, gin.H{
			"ewb_number":     inv.EWayBillNumber,
			"invoice_id":     inv.ID,
			"invoice_number": inv.InvoiceNumber,
			"status":         status,
			"valid_until":    validUntil,
		})
	}

	c.JSON(http.StatusOK, history)
}

func SearchHSNCodes(c *gin.Context) {
	search := strings.ToUpper(c.Query("search"))
	useAI := c.Query("use_ai") == "true"

	fmt.Printf("[DEBUG] SearchHSNCodes - search: %s, useAI: %v\n", search, useAI)

	// If AI search is requested, ask the store's AI provider
	if useAI {
		searchHSNWithAI(c, search)
		return
	}

	// Read HSN codes from CSV file
	file, err := os.Open("HSN_DATASET.csv")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to open HSN dataset"})
		return
	}
	defer file.Close()

	reader := csv.NewReader(file)
	records, err := reader.ReadAll()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read HSN dataset"})
		return
	}

	type HSNCode struct {
		Code        string  `json:"code"`
		Description string  `json:"description"`
		CGSTRate    float64 `json:"cgst_rate"`
		SGSTRate    float64 `json:"sgst_rate"`
		IGSTRate    float64 `json:"igst_rate"`
	}

	var hsnCodes []HSNCode
	// Skip header row
	for i := 1; i < len(records); i++ {
		if len(records[i]) >= 2 {
			hsnCodes = append(hsnCodes, HSNCode{
				Code:        records[i][0],
				Description: records[i][1],
				CGSTRate:    9,  // Default rate
				SGSTRate:    9,  // Default rate
				IGSTRate:    18, // Default rate
			})
		}
	}

	var results []interface{}
	if search == "" {
		// Return first 100 results if no search
		limit := 100
		if len(hsnCodes) < limit {
			limit = len(hsnCodes)
		}
		results = make([]interface{}, limit)
		for i := 0; i < limit; i++ {
			results[i] = hsnCodes[i]
		}
	} else {
		for _, code := range hsnCodes {
			if strings.Contains(code.Code, search) || strings.Contains(strings.ToUpper(code.Description), search) {
				results = append(results, code)
				if len(results) >= 10 {
					break
				}
			}
		}
	}

	c.JSON(http.StatusOK, results)
}

func searchHSNWithAI(c *gin.Context, search string) {
	fmt.Printf("[DEBUG] searchHSNWithAI - search: %s\n", search)

	userID, exists := c.Get("user_id")
	if !exists {
		fmt.Printf("[DEBUG] searchHSNWithAI - user_id not found in context\n")
		c.JSON(http.StatusUnauthorized, gin.H{"error": "User not authenticated"})
		return
	}

	userIDStr, ok := userID.(uuid.UUID)
	if !ok {
		fmt.Printf("[DEBUG] searchHSNWithAI - user_id is not uuid.UUID, got type: %T\n", userID)
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid user ID format"})
		return
	}

	fmt.Printf("[DEBUG] searchHSNWithAI - userID: %s\n", userIDStr)

	// Get business settings to check if AI is enabled and get API key
	var business models.Business
	if err := utils.DB.Where("user_id = ?", userIDStr).First(&business).Error; err != nil {
		fmt.Printf("[DEBUG] searchHSNWithAI - Business settings not found: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Business settings not found"})
		return
	}

	fmt.Printf("[DEBUG] searchHSNWithAI - EnableAIHSNSearch: %v, AI provider: %s\n", business.EnableAIHSNSearch, normalizeAIProvider(business.AIProvider))

	if !business.EnableAIHSNSearch {
		c.JSON(http.StatusBadRequest, gin.H{"error": "AI HSN search is not enabled"})
		return
	}

	cfg, err := activeAIConfig(business)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	fmt.Printf("[DEBUG] searchHSNWithAI - Calling %s (%s) for search: %s\n", cfg.label(), cfg.model(), search)

	// Ask the AI provider with a strict JSON response requirement
	prompt := fmt.Sprintf(`You are a HSN code expert. Find the most appropriate HSN code for: "%s".

IMPORTANT: Return ONLY a valid JSON object. No markdown, no explanations, no extra text.

If you find a matching HSN code, return this exact format:
{
  "status": "success",
  "code": "HSN_CODE",
  "description": "Description",
  "cgst_rate": 9,
  "sgst_rate": 9,
  "igst_rate": 18
}

If you cannot find a matching HSN code or there's an error, return this exact format:
{
  "status": "error",
  "error": "Error message describing why you couldn't find it"
}

Return ONLY the JSON, nothing else.`, search)

	text, err := aiGenerate(c.Request.Context(), cfg, prompt, nil)
	if err != nil {
		fmt.Printf("[DEBUG] searchHSNWithAI - AI call failed: %v\n", err)
		c.JSON(http.StatusBadGateway, gin.H{"error": err.Error()})
		return
	}
	fmt.Printf("[DEBUG] searchHSNWithAI - Raw AI response text: %s\n", text)

	// Try to extract JSON from the text (in case AI added markdown)
	text = extractJSON(text)
	fmt.Printf("[DEBUG] searchHSNWithAI - Extracted JSON: %s\n", text)

	// Parse the JSON response from the AI provider
	var aiResponse struct {
		Status      string  `json:"status"`
		Code        string  `json:"code,omitempty"`
		Description string  `json:"description,omitempty"`
		CGSTRate    float64 `json:"cgst_rate,omitempty"`
		SGSTRate    float64 `json:"sgst_rate,omitempty"`
		IGSTRate    float64 `json:"igst_rate,omitempty"`
		Error       string  `json:"error,omitempty"`
	}

	if err := json.Unmarshal([]byte(text), &aiResponse); err != nil {
		fmt.Printf("[DEBUG] searchHSNWithAI - Failed to parse AI result as JSON: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to parse " + cfg.label() + " result as JSON"})
		return
	}

	// Check if AI returned an error
	if aiResponse.Status == "error" {
		fmt.Printf("[DEBUG] searchHSNWithAI - AI returned error: %s\n", aiResponse.Error)
		c.JSON(http.StatusNotFound, gin.H{"error": aiResponse.Error})
		return
	}

	// Validate required fields for success response
	if aiResponse.Code == "" {
		fmt.Printf("[DEBUG] searchHSNWithAI - Invalid response: missing HSN code\n")
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Invalid response: missing HSN code"})
		return
	}

	fmt.Printf("[DEBUG] searchHSNWithAI - Successfully found HSN code: %s - %s\n", aiResponse.Code, aiResponse.Description)

	result := struct {
		Code        string  `json:"code"`
		Description string  `json:"description"`
		CGSTRate    float64 `json:"cgst_rate"`
		SGSTRate    float64 `json:"sgst_rate"`
		IGSTRate    float64 `json:"igst_rate"`
	}{
		Code:        aiResponse.Code,
		Description: aiResponse.Description,
		CGSTRate:    aiResponse.CGSTRate,
		SGSTRate:    aiResponse.SGSTRate,
		IGSTRate:    aiResponse.IGSTRate,
	}

	c.JSON(http.StatusOK, []interface{}{result})
}

// extractJSON extracts JSON from a string that might contain markdown or other text
func extractJSON(text string) string {
	// Try to find JSON object boundaries
	startIdx := strings.Index(text, "{")
	endIdx := strings.LastIndex(text, "}")

	if startIdx != -1 && endIdx != -1 && endIdx > startIdx {
		return text[startIdx : endIdx+1]
	}

	return text
}

func generateIRN(invoiceNum string, amount float64) string {
	raw := uuid.New().String() + uuid.New().String()
	return strings.ReplaceAll(raw, "-", "")
}

func generateEWBNumber() string {
	return fmt.Sprintf("29%010d", time.Now().UnixNano()%1e10)
}

// parsePeriod parses period string in YYYY-MM format
func parsePeriod(period string) (int, time.Month, error) {
	var year int
	var month int
	_, err := fmt.Sscanf(period, "%d-%d", &year, &month)
	if err != nil {
		return 0, 0, err
	}
	return year, time.Month(month), nil
}
