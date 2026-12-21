package controllers

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"truerp/models"
	"truerp/services"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/tealeg/xlsx/v3"
	"gorm.io/gorm"
)

// fetchWarehouseNames returns a map of warehouse ID to name for the given
// outlet IDs, deduplicating them before issuing the query.
func fetchWarehouseNames(outletIDs []uuid.UUID) map[uuid.UUID]string {
	warehouseMap := make(map[uuid.UUID]string)
	seen := make(map[uuid.UUID]struct{}, len(outletIDs))
	uniqueIDs := make([]uuid.UUID, 0, len(outletIDs))
	for _, id := range outletIDs {
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}
	if len(uniqueIDs) == 0 {
		return warehouseMap
	}
	var warehouses []models.Warehouse
	utils.DB.Where("id IN ?", uniqueIDs).Find(&warehouses)
	for _, wh := range warehouses {
		warehouseMap[wh.ID] = wh.Name
	}
	return warehouseMap
}

type StockBalance struct {
	ProductID   uuid.UUID `json:"product_id"`
	ProductName string    `json:"product_name"`
	SKU         string    `json:"sku"`
	StockQty    float64   `json:"stock_qty"`
	CostPrice   float64   `json:"cost_price"`
	Value       float64   `json:"value"`
	OutletID    uuid.UUID `json:"outlet_id"`
	OutletName  string    `json:"outlet_name"`
}

func GetStockBalance(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	outletID := c.Query("outlet_id")

	fmt.Printf("[DEBUG] GetStockBalance - UserID: %s, OutletID: %s\n", userID, outletID)

	var stocks []models.InventoryStock
	query := utils.DB.Where("user_id = ?", userID)

	if outletID != "" {
		query = query.Where("outlet_id = ?", outletID)
	}
	if category := c.Query("category"); category != "" && category != "all" {
		query = query.Where("product_id IN (SELECT id FROM products WHERE user_id = ? AND category = ?)", userID, category)
	}

	if err := query.Find(&stocks).Error; err != nil {
		fmt.Printf("[DEBUG] GetStockBalance - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch stock balance"})
		return
	}

	fmt.Printf("[DEBUG] GetStockBalance - Found %d stock rows (before consolidation)\n", len(stocks))

	// Fetch referenced products and outlet names with deduped IDs.
	productIDSet := make(map[uuid.UUID]struct{})
	var outletIDs []uuid.UUID
	for _, stock := range stocks {
		productIDSet[stock.ProductID] = struct{}{}
		outletIDs = append(outletIDs, stock.OutletID)
	}
	warehouseMap := fetchWarehouseNames(outletIDs)

	productMap := make(map[uuid.UUID]models.Product, len(productIDSet))
	if len(productIDSet) > 0 {
		productIDs := make([]uuid.UUID, 0, len(productIDSet))
		for id := range productIDSet {
			productIDs = append(productIDs, id)
		}
		var products []models.Product
		if err := utils.DB.Where("id IN ?", productIDs).Find(&products).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch stock balance"})
			return
		}
		for _, p := range products {
			productMap[p.ID] = p
		}
	}

	// Consolidate batches into one row per product + outlet.
	type balanceKey struct {
		ProductID uuid.UUID
		OutletID  uuid.UUID
	}
	balanceMap := make(map[balanceKey]*StockBalance)
	for _, stock := range stocks {
		// Skip stock rows whose product was deleted (soft-deleted products are
		// absent from productMap); they would otherwise render as blank rows.
		if _, ok := productMap[stock.ProductID]; !ok {
			continue
		}
		key := balanceKey{ProductID: stock.ProductID, OutletID: stock.OutletID}
		lineValue := stock.Quantity * stock.AverageCost
		if existing, ok := balanceMap[key]; ok {
			existing.StockQty += stock.Quantity
			existing.Value += lineValue
			if existing.StockQty > 0 {
				existing.CostPrice = existing.Value / existing.StockQty
			}
			continue
		}
		balanceMap[key] = &StockBalance{
			ProductID:   stock.ProductID,
			ProductName: productMap[stock.ProductID].Name,
			SKU:         productMap[stock.ProductID].SKU,
			StockQty:    stock.Quantity,
			CostPrice:   stock.AverageCost,
			Value:       lineValue,
			OutletID:    stock.OutletID,
			OutletName:  warehouseMap[stock.OutletID],
		}
	}

	balances := make([]StockBalance, 0, len(balanceMap))
	for _, balance := range balanceMap {
		balances = append(balances, *balance)
	}

	if search := strings.TrimSpace(c.Query("search")); search != "" {
		needle := strings.ToLower(search)
		filtered := balances[:0]
		for _, balance := range balances {
			if strings.Contains(strings.ToLower(balance.ProductName), needle) ||
				strings.Contains(strings.ToLower(balance.SKU), needle) {
				filtered = append(filtered, balance)
			}
		}
		balances = filtered
	}

	sort.Slice(balances, func(i, j int) bool {
		if balances[i].ProductName != balances[j].ProductName {
			return balances[i].ProductName < balances[j].ProductName
		}
		return balances[i].OutletName < balances[j].OutletName
	})

	// Paginated mode (opt-in via page/per_page); per_page <= 0 returns every
	// matching row. Unparameterized callers keep the legacy {data: [...]} shape.
	paginated := c.Query("page") != "" || c.Query("per_page") != ""
	if paginated {
		page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
		if page < 1 {
			page = 1
		}
		perPage, _ := strconv.Atoi(c.DefaultQuery("per_page", "25"))

		total := len(balances)
		if perPage > 0 {
			start := (page - 1) * perPage
			if start >= total {
				balances = balances[:0]
			} else {
				end := start + perPage
				if end > total {
					end = total
				}
				balances = balances[start:end]
			}
		}

		fmt.Printf("[DEBUG] GetStockBalance - Returning %d of %d consolidated balances\n", len(balances), total)
		c.JSON(http.StatusOK, gin.H{
			"data":     balances,
			"total":    total,
			"page":     page,
			"per_page": perPage,
		})
		return
	}

	fmt.Printf("[DEBUG] GetStockBalance - Returning %d consolidated balances\n", len(balances))
	c.JSON(http.StatusOK, gin.H{"data": balances})
}

// GetInventoryStats returns the aggregate figures behind the inventory stat
// widgets: stock value, units, distinct products/outlets, and the count of
// consolidated low-stock alerts (product + outlet pairs at or below min_stock).
func GetInventoryStats(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var stats struct {
		TotalValue   float64 `json:"total_value"`
		TotalQty     float64 `json:"total_qty"`
		ProductCount int64   `json:"product_count"`
		OutletCount  int64   `json:"outlet_count"`
	}
	if err := utils.DB.Raw(`
		SELECT COALESCE(SUM(quantity * average_cost), 0) AS total_value,
			COALESCE(SUM(quantity), 0) AS total_qty,
			COUNT(DISTINCT product_id) AS product_count,
			COUNT(DISTINCT outlet_id) AS outlet_count
		FROM inventory_stocks WHERE user_id = ?
	`, userID).Scan(&stats).Error; err != nil {
		fmt.Printf("[DEBUG] GetInventoryStats - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch inventory stats"})
		return
	}

	// Value the stock the same way the Stock Report and P&L closing stock do:
	// from the materialized snapshots, whose weighted average is rebuilt from
	// the ledger (sales returns excluded, purchase-price fallback for uncosted
	// stock). The latest snapshot per product+outlet is used — not "as of
	// today" — so future-dated entries stay counted, matching live quantities.
	// Falls back to the live inventory_stocks figures when snapshots are
	// unavailable.
	if utils.DB.Migrator().HasTable(&models.StockDailySnapshot{}) {
		ensureStockSnapshots(userID)
		stats.TotalQty, stats.TotalValue = overallPositionAsOf(userID, "9999-12-31")
	}

	var lowStockCount int64
	// Same consolidation rule as GetLowStockAlerts: one row per product + outlet.
	if err := utils.DB.Raw(`
		SELECT COUNT(*) FROM (
			SELECT p.id
			FROM products p
			INNER JOIN inventory_stocks s ON p.id = s.product_id
			WHERE p.user_id = ? AND p.deleted_at IS NULL AND p.low_stock_alert = true
			GROUP BY p.id, p.min_stock, s.outlet_id
			HAVING SUM(s.quantity) <= p.min_stock
		) consolidated
	`, userID).Scan(&lowStockCount).Error; err != nil {
		fmt.Printf("[DEBUG] GetInventoryStats - low stock count error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch inventory stats"})
		return
	}

	c.JSON(http.StatusOK, gin.H{
		"total_value":     stats.TotalValue,
		"total_qty":       stats.TotalQty,
		"product_count":   stats.ProductCount,
		"outlet_count":    stats.OutletCount,
		"low_stock_count": lowStockCount,
	})
}

func GetStockEntries(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	productID := c.Query("product_id")
	entryType := c.Query("entry_type")
	outletID := c.Query("outlet_id")
	approvalStatus := c.Query("approval_status")
	fromDate := c.Query("from_date")
	toDate := c.Query("to_date")

	fmt.Printf("[DEBUG] GetStockEntries - UserID: %s, ProductID: %s, EntryType: %s, OutletID: %s\n", userID, productID, entryType, outletID)

	var entries []models.StockEntry
	query := utils.DB.Model(&models.StockEntry{}).Where("user_id = ?", userID)

	if productID != "" {
		query = query.Where("product_id = ?", productID)
	}

	if entryType != "" {
		query = query.Where("entry_type = ?", entryType)
	}

	if outletID != "" {
		query = query.Where("outlet_id = ?", outletID)
	}

	if category := c.Query("category"); category != "" && category != "all" {
		query = query.Where("stock_entries.product_id IN (SELECT id FROM products WHERE user_id = ? AND category = ?)", userID, category)
	}

	if approvalStatus != "" {
		if approvalStatus == "approved" {
			query = query.Where("approval_status = ? OR approval_status = ? OR approval_status IS NULL", "approved", "")
		} else {
			query = query.Where("approval_status = ?", approvalStatus)
		}
	}

	if fromDate != "" {
		query = query.Where(utils.SQLDateGTE("entry_date"), fromDate)
	}
	if toDate != "" {
		query = query.Where(utils.SQLDateLTE("entry_date"), toDate)
	}

	if search := strings.TrimSpace(c.Query("search")); search != "" {
		like := "%" + strings.ToLower(search) + "%"
		compact := utils.CompactLikePattern(search)
		query = query.Where(
			utils.SQLCompactLike("stock_entries.item_name")+" OR LOWER(stock_entries.item_code) LIKE ? OR LOWER(stock_entries.batch_no) LIKE ? OR stock_entries.product_id IN (SELECT id FROM products WHERE "+utils.SQLCompactLike("name")+" OR LOWER(sku) LIKE ?)",
			compact, like, like, compact, like,
		)
	}
	query = query.Order("entry_date DESC")

	// Paginated mode (opt-in via page/per_page); per_page <= 0 returns every
	// matching row. Unparameterized callers keep the legacy {data: [...]} shape.
	paginated := c.Query("page") != "" || c.Query("per_page") != ""
	var total int64
	page, perPage := 1, 0
	if paginated {
		page, _ = strconv.Atoi(c.DefaultQuery("page", "1"))
		if page < 1 {
			page = 1
		}
		perPage, _ = strconv.Atoi(c.DefaultQuery("per_page", "25"))

		if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
			fmt.Printf("[DEBUG] GetStockEntries - count error: %v\n", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch entries"})
			return
		}
	}

	findQuery := query.Preload("Product")
	if paginated && perPage > 0 {
		findQuery = findQuery.Limit(perPage).Offset((page - 1) * perPage)
	}
	if err := findQuery.Find(&entries).Error; err != nil {
		fmt.Printf("[DEBUG] GetStockEntries - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch entries"})
		return
	}

	fmt.Printf("[DEBUG] GetStockEntries - Found %d entries\n", len(entries))

	// Fetch outlet names
	var outletIDs []uuid.UUID
	for _, entry := range entries {
		outletIDs = append(outletIDs, entry.OutletID)
	}
	warehouseMap := fetchWarehouseNames(outletIDs)

	// Add outlet names to entries
	type StockEntryWithDetails struct {
		models.StockEntry
		OutletName string `json:"outlet_name"`
	}
	entriesWithDetails := make([]StockEntryWithDetails, 0, len(entries))
	for _, entry := range entries {
		entriesWithDetails = append(entriesWithDetails, StockEntryWithDetails{
			StockEntry: entry,
			OutletName: warehouseMap[entry.OutletID],
		})
	}

	if paginated {
		c.JSON(http.StatusOK, gin.H{
			"data":     entriesWithDetails,
			"total":    total,
			"page":     page,
			"per_page": perPage,
		})
		return
	}
	c.JSON(http.StatusOK, gin.H{"data": entriesWithDetails})
}

func CreateStockEntry(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		ItemName      string     `json:"item_name" binding:"required"`
		ProductID     *uuid.UUID `json:"product_id"`
		OutletID      uuid.UUID  `json:"outlet_id" binding:"required"`
		EntryType     string     `json:"entry_type" binding:"required,oneof=purchase sale adjustment transfer opening"`
		Quantity      float64    `json:"quantity" binding:"required"`
		CostPrice     float64    `json:"cost_price"`
		BatchNo       string     `json:"batch_no"`
		ItemCode      string     `json:"item_code"`
		MfgDate       string     `json:"mfg_date"`
		ExpDate       string     `json:"exp_date"`
		Notes         string     `json:"notes"`
		ReferenceID   uuid.UUID  `json:"reference_id"`
		ReferenceType string     `json:"reference_type"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		fmt.Printf("[DEBUG] CreateStockEntry - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var mfgDate, expDate *time.Time
	if input.MfgDate != "" {
		if t, err := time.Parse("2006-01-02", input.MfgDate); err == nil {
			mfgDate = &t
		}
	}
	if input.ExpDate != "" {
		if t, err := time.Parse("2006-01-02", input.ExpDate); err == nil {
			expDate = &t
		}
	}

	fmt.Printf("[DEBUG] CreateStockEntry - UserID: %s, ItemName: %s, EntryType: %s, Quantity: %f\n", userID, input.ItemName, input.EntryType, input.Quantity)

	// Verify product exists if provided
	if input.ProductID != nil {
		var product models.Product
		if err := utils.DB.Where("user_id = ? AND id = ?", userID, *input.ProductID).First(&product).Error; err != nil {
			fmt.Printf("[DEBUG] CreateStockEntry - Product not found: %v\n", err)
			c.JSON(http.StatusNotFound, gin.H{"error": "Product not found"})
			return
		}
		// The cost is hidden from this caller, so the form sends 0.
		if !utils.Can(c, "products.cost_price") {
			input.CostPrice = product.PurchasePrice
		}
	}

	now := time.Now()
	entry := models.StockEntry{
		ID:             uuid.New(),
		UserID:         userID,
		ItemName:       input.ItemName,
		ProductID:      input.ProductID,
		OutletID:       input.OutletID,
		EntryType:      input.EntryType,
		Quantity:       input.Quantity,
		BalanceQty:     0,
		CostPrice:      input.CostPrice,
		BatchNo:        input.BatchNo,
		ItemCode:       input.ItemCode,
		MfgDate:        mfgDate,
		ExpDate:        expDate,
		ReferenceID:    input.ReferenceID,
		ReferenceType:  input.ReferenceType,
		Notes:          input.Notes,
		ApprovalStatus: "approved",
		ApprovedBy:     &userID,
		ApprovedAt:     &now,
		EntryDate:      now,
	}

	if err := utils.DB.Create(&entry).Error; err != nil {
		fmt.Printf("[DEBUG] CreateStockEntry - DB create error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create entry"})
		return
	}

	fmt.Printf("[DEBUG] CreateStockEntry - Entry created successfully: %s\n", entry.ID)

	// Update inventory stock if product is linked
	if input.ProductID != nil {
		updateInventoryStock(userID, *input.ProductID, input.OutletID, input.EntryType, input.Quantity, input.CostPrice, input.BatchNo, mfgDate, expDate)
	}

	c.JSON(http.StatusCreated, entry)
}

func UpdateStockEntry(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	fmt.Printf("[DEBUG] UpdateStockEntry - ID: %s, UserID: %s\n", id, userID)

	var entry models.StockEntry
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&entry).Error; err != nil {
		fmt.Printf("[DEBUG] UpdateStockEntry - Entry not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Stock entry not found"})
		return
	}

	var input struct {
		Quantity  float64 `json:"quantity"`
		CostPrice float64 `json:"cost_price"`
		BatchNo   string  `json:"batch_no"`
		ItemCode  string  `json:"item_code"`
		MfgDate   string  `json:"mfg_date"`
		ExpDate   string  `json:"exp_date"`
		Notes     string  `json:"notes"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		fmt.Printf("[DEBUG] UpdateStockEntry - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Parse date strings to time.Time
	var mfgDate, expDate *time.Time
	if input.MfgDate != "" {
		if t, err := time.Parse("2006-01-02", input.MfgDate); err == nil {
			mfgDate = &t
		}
	}
	if input.ExpDate != "" {
		if t, err := time.Parse("2006-01-02", input.ExpDate); err == nil {
			expDate = &t
		}
	}

	oldBatch := strings.TrimSpace(entry.BatchNo)
	oldQty := entry.Quantity
	newBatch := strings.TrimSpace(input.BatchNo)
	if newBatch == "" {
		newBatch = oldBatch
	}

	if !utils.Can(c, "products.cost_price") {
		input.CostPrice = entry.CostPrice
	}

	// Update the entry
	updates := map[string]interface{}{
		"quantity":   input.Quantity,
		"cost_price": input.CostPrice,
		"batch_no":   newBatch,
		"item_code":  input.ItemCode,
		"notes":      input.Notes,
	}

	// Only include dates if they are provided
	if mfgDate != nil {
		updates["mfg_date"] = mfgDate
	}
	if expDate != nil {
		updates["exp_date"] = expDate
	}

	if err := utils.DB.Model(&entry).Updates(updates).Error; err != nil {
		fmt.Printf("[DEBUG] UpdateStockEntry - DB update error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update entry"})
		return
	}

	// Only adjust available stock for already-approved entries
	if entry.ProductID != nil && stockEntryIsApproved(entry.ApprovalStatus) {
		// Reversal must not re-rate average cost — sale-type entries carry the
		// selling price in cost_price, not the stock cost.
		updateInventoryStock(userID, *entry.ProductID, entry.OutletID, "adjustment", -oldQty, 0, oldBatch, nil, nil)
		updateInventoryStock(userID, *entry.ProductID, entry.OutletID, "adjustment", input.Quantity, input.CostPrice, newBatch, mfgDate, expDate)
	}

	fmt.Printf("[DEBUG] UpdateStockEntry - Entry updated successfully: %s\n", entry.ID)
	c.JSON(http.StatusOK, entry)
}

func stockEntryIsApproved(status string) bool {
	return status == "" || status == "approved"
}

func resolveDefaultWarehouseID(userID uuid.UUID) uuid.UUID {
	var defaultWarehouse models.Warehouse
	if err := utils.DB.Where("user_id = ? AND is_default = ?", userID, true).First(&defaultWarehouse).Error; err == nil {
		return defaultWarehouse.ID
	}

	defaultWarehouse = models.Warehouse{
		ID:        uuid.New(),
		UserID:    userID,
		Name:      "Default Warehouse",
		Code:      "DEFAULT",
		IsDefault: true,
		IsActive:  true,
	}
	if err := utils.DB.Create(&defaultWarehouse).Error; err != nil {
		var fallback models.Warehouse
		if err := utils.DB.Where("user_id = ?", userID).Order("created_at ASC").First(&fallback).Error; err == nil {
			return fallback.ID
		}
		return uuid.Nil
	}
	return defaultWarehouse.ID
}

// resolveSaleWarehouseID picks the warehouse that currently holds stock for the product.
// Falls back to the user's default warehouse when no stock row exists yet.
func resolveSaleWarehouseID(userID, productID uuid.UUID) uuid.UUID {
	var stock models.InventoryStock
	if err := utils.DB.Where("user_id = ? AND product_id = ? AND available_qty > 0", userID, productID).
		Order("available_qty DESC").First(&stock).Error; err == nil && stock.OutletID != uuid.Nil {
		return stock.OutletID
	}
	if err := utils.DB.Where("user_id = ? AND product_id = ?", userID, productID).
		Order("last_updated DESC").First(&stock).Error; err == nil && stock.OutletID != uuid.Nil {
		return stock.OutletID
	}
	return resolveDefaultWarehouseID(userID)
}

// ensureProductForAdhocItem auto-creates a Product when a PurchaseBillItem has
// no product_id but has a non-empty description. When IsNewItem is true the
// line's category/prices/HSN/batch flags are used to build a full product
// record (matching what the frontend used to create via POST /products).
//
// Idempotency: before creating, it looks up an existing product for the user
// by item_code. If found, the existing product_id is reused — this prevents
// duplicate products when a previous save created the product but the
// response was lost and the client retried.
//
// On success the new/existing product_id is written back to the bill item row
// and is_new_item is cleared so a reload treats the line as a regular product.
func ensureProductForAdhocItem(tx *gorm.DB, userID uuid.UUID, item *models.PurchaseBillItem) error {
	if item.ProductID != nil {
		return nil
	}
	desc := strings.TrimSpace(item.Description)
	if desc == "" {
		return nil
	}

	// Dedup by item_code (natural key per user) — mirrors the check in
	// CreateProduct. This catches retries after a lost response even when
	// client_item_ref is absent (e.g. legacy bills).
	itemCode := strings.TrimSpace(item.ItemCode)
	if itemCode != "" {
		var existing models.Product
		if err := tx.Where("user_id = ? AND TRIM(item_code) = ?", userID, itemCode).First(&existing).Error; err == nil {
			item.ProductID = &existing.ID
			item.IsNewItem = false
			return tx.Model(item).Updates(map[string]interface{}{
				"product_id":  existing.ID,
				"is_new_item": false,
			}).Error
		}
	}

	product := models.Product{
		ID:                   uuid.New(),
		UserID:               userID,
		Name:                 desc,
		Unit:                 item.Unit,
		HSNCode:              item.HSNCode,
		TaxRate:              item.TaxRate,
		ItemCode:             item.ItemCode,
		IsActive:             true,
		PurchasePrice:        item.UnitPrice,
		SalePrice:            item.SalePrice,
		MRP:                  item.MRP,
		EnableBatching:       item.BatchNo != "",
		SalePriceWithTax:     true,
		PurchasePriceWithTax: false,
	}
	// Generate a unique SKU — Product.SKU has a uniqueIndex, so leaving it
	// empty ("") would cause the second new-item product in the same
	// transaction to fail with a duplicate-key error. Mirrors CreateProduct.
	product.SKU = utils.GenerateUniqueProductSKU(desc)
	// GenerateUniqueProductSKU checks the global DB, but within a transaction
	// a previous product with the same name may not be committed yet. Check
	// within the tx and append a short suffix if the SKU already exists here.
	var skuCount int64
	tx.Model(&models.Product{}).Where("sku = ?", product.SKU).Count(&skuCount)
	if skuCount > 0 {
		product.SKU = product.SKU + "-" + uuid.New().String()[:8]
	}
	if item.IsNewItem && strings.TrimSpace(item.Category) != "" {
		product.Category = utils.ResolveCategoryName(item.Category)
	} else {
		product.Category = utils.ResolveCategoryName("")
	}
	_ = utils.EnsureDefaultCategories(tx, userID)
	if product.Unit == "" {
		product.Unit = "PCS"
	}
	if err := utils.AssignProductPLU(userID, &product); err != nil {
		return err
	}
	if err := tx.Create(&product).Error; err != nil {
		return err
	}

	item.ProductID = &product.ID
	item.IsNewItem = false
	return tx.Model(item).Updates(map[string]interface{}{
		"product_id":  product.ID,
		"is_new_item": false,
	}).Error
}

// createPendingPurchaseStockEntries is the legacy entry point that runs on the
// global DB handle. Kept for any callers outside the bill save flow.
func createPendingPurchaseStockEntries(userID uuid.UUID, bill *models.PurchaseBill) error {
	return createPendingPurchaseStockEntriesTx(utils.DB, userID, bill)
}

// createPendingPurchaseStockEntriesTx is the transaction-aware variant used by
// CreatePurchaseBill / UpdatePurchaseBill so product creation, stock entries,
// and the bill row all commit or roll back together.
func createPendingPurchaseStockEntriesTx(tx *gorm.DB, userID uuid.UUID, bill *models.PurchaseBill) error {
	if bill == nil || bill.Status == "draft" {
		bill.StockStatus = "none"
		return tx.Model(bill).Update("stock_status", "none").Error
	}

	warehouseID := uuid.Nil
	if bill.WarehouseID != nil {
		warehouseID = *bill.WarehouseID
	}
	if warehouseID == uuid.Nil {
		warehouseID = resolveDefaultWarehouseID(userID)
		if warehouseID != uuid.Nil {
			bill.WarehouseID = &warehouseID
			tx.Model(bill).Update("warehouse_id", warehouseID)
		}
	}
	if warehouseID == uuid.Nil {
		bill.StockStatus = "none"
		return tx.Model(bill).Update("stock_status", "none").Error
	}

	// Auto-create products for ad-hoc line items that have no product_id.
	for i := range bill.Items {
		if err := ensureProductForAdhocItem(tx, userID, &bill.Items[i]); err != nil {
			return fmt.Errorf("failed to auto-create product for '%s': %w", bill.Items[i].Description, err)
		}
	}

	now := time.Now()
	created := 0
	for _, item := range bill.Items {
		if item.ProductID == nil || item.Quantity <= 0 {
			continue
		}

		entry := models.StockEntry{
			ID:             uuid.New(),
			UserID:         userID,
			ItemName:       item.Description,
			ProductID:      item.ProductID,
			OutletID:       warehouseID,
			EntryType:      "purchase",
			Quantity:       item.Quantity,
			CostPrice:      item.UnitPrice,
			BatchNo:        item.BatchNo,
			ItemCode:       item.ItemCode,
			MfgDate:        item.MfgDate,
			ExpDate:        item.ExpDate,
			ReferenceID:    bill.ID,
			ReferenceType:  "purchase_bill",
			Notes:          fmt.Sprintf("From purchase bill %s", bill.BillNumber),
			ApprovalStatus: "approved",
			ApprovedBy:     &userID,
			ApprovedAt:     &now,
			EntryDate:      bill.BillDate,
		}
		if err := tx.Create(&entry).Error; err != nil {
			return err
		}
		updateInventoryStock(userID, *item.ProductID, warehouseID, "purchase", item.Quantity, item.UnitPrice, item.BatchNo, item.MfgDate, item.ExpDate, tx)
		setBatchSalePrice(tx, userID, *item.ProductID, warehouseID, item.BatchNo, item.SalePrice, item.MRP)
		created++
	}

	stockStatus := "none"
	if created > 0 {
		stockStatus = "approved"
	}
	bill.StockStatus = stockStatus
	return tx.Model(bill).Update("stock_status", stockStatus).Error
}

func removePurchaseStockEntries(userID, billID uuid.UUID) error {
	return removePurchaseStockEntriesTx(utils.DB, userID, billID)
}

// removePurchaseStockEntriesTx is the transaction-aware variant used inside
// the bill save transaction so stock-entry cleanup commits/rolls back with
// the bill update.
func removePurchaseStockEntriesTx(tx *gorm.DB, userID, billID uuid.UUID) error {
	var entries []models.StockEntry
	if err := tx.Where("user_id = ? AND reference_id = ? AND reference_type = ?", userID, billID, "purchase_bill").Find(&entries).Error; err != nil {
		return err
	}

	for _, entry := range entries {
		if stockEntryIsApproved(entry.ApprovalStatus) && entry.ProductID != nil {
			// Reverse previously applied stock
			updateInventoryStock(userID, *entry.ProductID, entry.OutletID, "adjustment", -entry.Quantity, entry.CostPrice, entry.BatchNo, entry.MfgDate, entry.ExpDate, tx)
		}
		if err := tx.Delete(&entry).Error; err != nil {
			return err
		}
	}
	return nil
}

func syncPurchaseBillStockStatus(userID, billID uuid.UUID) {
	var entries []models.StockEntry
	if err := utils.DB.Where("user_id = ? AND reference_id = ? AND reference_type = ?", userID, billID, "purchase_bill").Find(&entries).Error; err != nil {
		return
	}

	status := "none"
	if len(entries) > 0 {
		pending, approved, rejected := 0, 0, 0
		for _, e := range entries {
			switch e.ApprovalStatus {
			case "pending":
				pending++
			case "rejected":
				rejected++
			default:
				approved++
			}
		}
		switch {
		case pending > 0 && (approved > 0 || rejected > 0):
			status = "partial"
		case pending > 0:
			status = "pending"
		case approved > 0 && rejected > 0:
			status = "partial"
		case approved > 0:
			status = "approved"
		case rejected > 0:
			status = "rejected"
		}
	}

	utils.DB.Model(&models.PurchaseBill{}).Where("user_id = ? AND id = ?", userID, billID).Update("stock_status", status)
}

func ApproveStockEntry(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var entry models.StockEntry
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&entry).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Stock entry not found"})
		return
	}

	if stockEntryIsApproved(entry.ApprovalStatus) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Stock entry is already approved"})
		return
	}
	if entry.ApprovalStatus == "rejected" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Rejected stock entry cannot be approved"})
		return
	}

	now := time.Now()
	updates := map[string]interface{}{
		"approval_status": "approved",
		"approved_by":     userID,
		"approved_at":     now,
	}
	if strings.HasPrefix(entry.Notes, "Pending approval from purchase bill ") {
		updates["notes"] = "From " + strings.TrimPrefix(entry.Notes, "Pending approval from ")
	}
	if err := utils.DB.Model(&entry).Updates(updates).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to approve stock entry"})
		return
	}

	if entry.ProductID != nil {
		updateInventoryStock(userID, *entry.ProductID, entry.OutletID, entry.EntryType, entry.Quantity, entry.CostPrice, entry.BatchNo, entry.MfgDate, entry.ExpDate)
	}

	if entry.ReferenceType == "purchase_bill" && entry.ReferenceID != uuid.Nil {
		syncPurchaseBillStockStatus(userID, entry.ReferenceID)
	}

	entry.ApprovalStatus = "approved"
	entry.ApprovedBy = &userID
	entry.ApprovedAt = &now
	c.JSON(http.StatusOK, entry)
}

func RejectStockEntry(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	var entry models.StockEntry
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).First(&entry).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Stock entry not found"})
		return
	}

	if stockEntryIsApproved(entry.ApprovalStatus) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Approved stock entry cannot be rejected"})
		return
	}
	if entry.ApprovalStatus == "rejected" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Stock entry is already rejected"})
		return
	}

	var input struct {
		Reason string `json:"reason"`
	}
	_ = c.ShouldBindJSON(&input)

	notes := entry.Notes
	if input.Reason != "" {
		notes = "Rejected: " + input.Reason
	} else if !strings.HasPrefix(notes, "Rejected:") {
		notes = "Rejected"
	}

	if err := utils.DB.Model(&entry).Updates(map[string]interface{}{
		"approval_status": "rejected",
		"notes":           notes,
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to reject stock entry"})
		return
	}

	if entry.ReferenceType == "purchase_bill" && entry.ReferenceID != uuid.Nil {
		syncPurchaseBillStockStatus(userID, entry.ReferenceID)
	}

	entry.ApprovalStatus = "rejected"
	entry.Notes = notes
	c.JSON(http.StatusOK, entry)
}

func ApproveAllPendingStockEntries(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		ReferenceID   string `json:"reference_id"`
		ReferenceType string `json:"reference_type"`
	}
	_ = c.ShouldBindJSON(&input)

	query := utils.DB.Where("user_id = ? AND approval_status = ?", userID, "pending")
	if input.ReferenceID != "" {
		query = query.Where("reference_id = ?", input.ReferenceID)
	}
	if input.ReferenceType != "" {
		query = query.Where("reference_type = ?", input.ReferenceType)
	}

	var entries []models.StockEntry
	if err := query.Find(&entries).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch pending entries"})
		return
	}

	now := time.Now()
	approvedCount := 0
	billIDs := map[uuid.UUID]bool{}

	for _, entry := range entries {
		if err := utils.DB.Model(&entry).Updates(map[string]interface{}{
			"approval_status": "approved",
			"approved_by":     userID,
			"approved_at":     now,
		}).Error; err != nil {
			continue
		}
		if entry.ProductID != nil {
			updateInventoryStock(userID, *entry.ProductID, entry.OutletID, entry.EntryType, entry.Quantity, entry.CostPrice, entry.BatchNo, entry.MfgDate, entry.ExpDate)
		}
		if entry.ReferenceType == "purchase_bill" && entry.ReferenceID != uuid.Nil {
			billIDs[entry.ReferenceID] = true
		}
		approvedCount++
	}

	for billID := range billIDs {
		syncPurchaseBillStockStatus(userID, billID)
	}

	c.JSON(http.StatusOK, gin.H{
		"message":        "Pending stock entries approved",
		"approved_count": approvedCount,
	})
}

// updateInventoryStock updates the InventoryStock row for a product/batch.
// The optional tx argument lets callers run the update on the same DB
// connection as an enclosing transaction — required for SQLite, where a
// second connection would deadlock waiting for the write lock the
// transaction already holds. When omitted, the global utils.DB is used.
func updateInventoryStock(userID, productID, outletID uuid.UUID, entryType string, quantity, costPrice float64, batchNo string, mfgDate, expDate *time.Time, tx ...*gorm.DB) {
	db := utils.DB
	if len(tx) > 0 && tx[0] != nil {
		db = tx[0]
	}
	batchNo = strings.TrimSpace(batchNo)
	fmt.Printf("[DEBUG] updateInventoryStock - UserID: %s, ProductID: %s, OutletID: %s, BatchNo: %q, EntryType: %s, Quantity: %f\n", userID, productID, outletID, batchNo, entryType, quantity)

	var stock models.InventoryStock
	err := db.Where(
		"user_id = ? AND product_id = ? AND outlet_id = ? AND batch_no = ?",
		userID, productID, outletID, batchNo,
	).First(&stock).Error

	if err != nil {
		fmt.Printf("[DEBUG] updateInventoryStock - Creating new stock record\n")
		initialQty := 0.0
		if quantity > 0 {
			switch entryType {
			case "opening", "purchase", "adjustment", "return":
				initialQty = quantity
			}
		}
		// Only costed inflows carry a real unit cost; a sales return's price
		// is the selling price and must not seed the average cost.
		initialCost := 0.0
		if snapshotCostedEntryTypes[entryType] {
			initialCost = costPrice
		}
		stock = models.InventoryStock{
			ID:              uuid.New(),
			UserID:          userID,
			ProductID:       productID,
			OutletID:        outletID,
			BatchNo:         batchNo,
			MfgDate:         mfgDate,
			ExpDate:         expDate,
			Quantity:        0,
			InitialQuantity: initialQty,
			ReservedQty:     0,
			AvailableQty:    0,
			AverageCost:     initialCost,
			LastUpdated:     time.Now(),
		}
	} else {
		if mfgDate != nil {
			stock.MfgDate = mfgDate
		}
		if expDate != nil {
			stock.ExpDate = expDate
		}
	}

	// Update quantity based on entry type.
	// Sale/transfer always reduce by absolute quantity so callers can pass signed or unsigned qty.
	switch entryType {
	case "purchase", "opening", "adjustment", "return":
		prevQty := stock.Quantity
		stock.Quantity += quantity
		// Update weighted average cost when costed stock comes in. Sales
		// returns are excluded: their price is the selling price, not a cost
		// (same rule as the stock snapshots' snapshotCostedEntryTypes).
		if quantity > 0 && costPrice > 0 && snapshotCostedEntryTypes[entryType] {
			if prevQty > 0 && stock.AverageCost > 0 {
				stock.AverageCost = ((stock.AverageCost * prevQty) + (costPrice * quantity)) / (prevQty + quantity)
			} else {
				// Nothing (or a deficit) on hand: the new lot sets the cost.
				// Blending against a negative position would inflate it.
				stock.AverageCost = costPrice
			}
		}
	case "sale", "transfer", "consumption":
		stock.Quantity -= math.Abs(quantity)
	}

	stock.AvailableQty = stock.Quantity - stock.ReservedQty
	stock.LastUpdated = time.Now()

	if err := db.Save(&stock).Error; err != nil {
		fmt.Printf("[DEBUG] updateInventoryStock - DB save error: %v\n", err)
	} else {
		fmt.Printf("[DEBUG] updateInventoryStock - Stock updated successfully: Batch=%q Quantity=%f, Available=%f\n", batchNo, stock.Quantity, stock.AvailableQty)
	}
}

// setBatchSalePrice stamps a batch's own selling price / MRP on its stock row so
// a sale can bill the batch at that price. Only named batches with a positive
// price are stamped; the latest purchase of a batch wins.
func setBatchSalePrice(db *gorm.DB, userID, productID, outletID uuid.UUID, batchNo string, salePrice, mrp float64) {
	batchNo = strings.TrimSpace(batchNo)
	if batchNo == "" || (salePrice <= 0 && mrp <= 0) {
		return
	}
	if db == nil {
		db = utils.DB
	}
	updates := map[string]interface{}{}
	if salePrice > 0 {
		updates["sale_price"] = salePrice
	}
	if mrp > 0 {
		updates["mrp"] = mrp
	}
	if err := db.Model(&models.InventoryStock{}).
		Where("user_id = ? AND product_id = ? AND outlet_id = ? AND batch_no = ?", userID, productID, outletID, batchNo).
		Updates(updates).Error; err != nil {
		fmt.Printf("[DEBUG] setBatchSalePrice - update error: %v\n", err)
	}
}

// batchPurchasePriceKey identifies a product batch across outlets.
type batchPurchasePriceKey struct {
	ProductID uuid.UUID
	BatchNo   string
}

// latestBatchPurchasePrices returns, per product+batch, the sale price and MRP
// from the most recent non-cancelled purchase bill line that carried one. Used
// to price batches whose stock row predates batch pricing (or came in through
// an approval path that doesn't stamp it).
func latestBatchPurchasePrices(userID uuid.UUID, productIDs []uuid.UUID) map[batchPurchasePriceKey][2]float64 {
	out := make(map[batchPurchasePriceKey][2]float64)
	if len(productIDs) == 0 {
		return out
	}
	var rows []struct {
		ProductID uuid.UUID
		BatchNo   string
		SalePrice float64
		MRP       float64
	}
	utils.DB.Table("purchase_bill_items AS pbi").
		Select("pbi.product_id, pbi.batch_no, pbi.sale_price, pbi.mrp").
		Joins("JOIN purchase_bills pb ON pb.id = pbi.bill_id").
		Where("pb.user_id = ? AND pb.deleted_at IS NULL AND pb.status <> ?", userID, "cancelled").
		Where("pbi.product_id IN ? AND TRIM(COALESCE(pbi.batch_no, '')) <> '' AND (pbi.sale_price > 0 OR pbi.mrp > 0)", productIDs).
		Order("pb.bill_date ASC, pb.created_at ASC").
		Scan(&rows)
	// Ascending order: later bills overwrite earlier ones.
	for _, r := range rows {
		k := batchPurchasePriceKey{ProductID: r.ProductID, BatchNo: strings.TrimSpace(r.BatchNo)}
		prev := out[k]
		if r.SalePrice > 0 {
			prev[0] = r.SalePrice
		}
		if r.MRP > 0 {
			prev[1] = r.MRP
		}
		out[k] = prev
	}
	return out
}

// pickFEFOBatch finds the earliest-expiring batch with enough available qty.
// Falls back to the first available batch (even if qty is partial) when none cover the full qty alone.
func pickFEFOBatch(userID, productID, outletID uuid.UUID, qty float64) (models.InventoryStock, bool) {
	var stocks []models.InventoryStock
	query := utils.DB.Where("user_id = ? AND product_id = ? AND available_qty > 0", userID, productID)
	if outletID != uuid.Nil {
		query = query.Where("outlet_id = ?", outletID)
	}
	query.Order("CASE WHEN exp_date IS NULL THEN 1 ELSE 0 END ASC, exp_date ASC, available_qty DESC").Find(&stocks)

	for _, s := range stocks {
		if s.AvailableQty+1e-9 >= qty {
			return s, true
		}
	}
	if len(stocks) > 0 {
		return stocks[0], true
	}
	return models.InventoryStock{}, false
}

// validateBatchedProductRequiresBatch returns an error when the product has batching enabled but batch is empty.
func validateBatchedProductRequiresBatch(userID uuid.UUID, productID *uuid.UUID, batchNo, productLabel string) error {
	if productID == nil || *productID == uuid.Nil {
		return nil
	}
	var product models.Product
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, *productID).First(&product).Error; err != nil {
		return nil
	}
	if product.EnableBatching && strings.TrimSpace(batchNo) == "" {
		name := product.Name
		if productLabel != "" {
			name = productLabel
		}
		return fmt.Errorf("batch number is required for %s (batching enabled)", name)
	}
	return nil
}

// applyInvoiceSaleStock reduces available inventory for invoice line items linked to products.
func applyInvoiceSaleStock(userID uuid.UUID, invoice *models.Invoice) {
	if invoice == nil || invoice.Status == "cancelled" || invoice.Status == "draft" {
		return
	}

	now := time.Now()
	for i := range invoice.Items {
		item := &invoice.Items[i]
		if item.ProductID == nil || *item.ProductID == uuid.Nil || item.Quantity == 0 {
			continue
		}

		batchNo := strings.TrimSpace(item.BatchNo)

		var product models.Product
		productFound := utils.DB.Where("user_id = ? AND id = ?", userID, *item.ProductID).First(&product).Error == nil

		outletID := resolveSaleWarehouseID(userID, *item.ProductID)
		if outletID == uuid.Nil {
			fmt.Printf("[DEBUG] applyInvoiceSaleStock - No warehouse for user %s product %s\n", userID, *item.ProductID)
			if productFound {
				snapshotInvoiceItemProductState(userID, item, product.PurchasePrice)
			}
			continue
		}

		if product.EnableBatching && batchNo == "" {
			if stock, ok := pickFEFOBatch(userID, *item.ProductID, outletID, math.Abs(item.Quantity)); ok {
				batchNo = stock.BatchNo
				outletID = stock.OutletID
				item.BatchNo = batchNo
				if stock.ExpDate != nil {
					item.ExpDate = stock.ExpDate
				}
				utils.DB.Model(item).Updates(map[string]interface{}{
					"batch_no": batchNo,
					"exp_date": item.ExpDate,
				})
			}
		} else if batchNo != "" {
			var stock models.InventoryStock
			if err := utils.DB.Where(
				"user_id = ? AND product_id = ? AND batch_no = ? AND available_qty > 0",
				userID, *item.ProductID, batchNo,
			).Order("available_qty DESC").First(&stock).Error; err == nil {
				outletID = stock.OutletID
				if item.ExpDate == nil && stock.ExpDate != nil {
					item.ExpDate = stock.ExpDate
					utils.DB.Model(item).Update("exp_date", item.ExpDate)
				}
			}
		}

		qty := math.Abs(item.Quantity)
		entry := models.StockEntry{
			ID:             uuid.New(),
			UserID:         userID,
			ItemName:       item.Description,
			ProductID:      item.ProductID,
			OutletID:       outletID,
			EntryType:      "sale",
			Quantity:       -qty,
			BalanceQty:     0,
			CostPrice:      item.UnitPrice,
			BatchNo:        batchNo,
			ExpDate:        item.ExpDate,
			ReferenceID:    invoice.ID,
			ReferenceType:  "invoice",
			Notes:          fmt.Sprintf("Sale via invoice %s", invoice.InvoiceNumber),
			ApprovalStatus: "approved",
			ApprovedBy:     &userID,
			ApprovedAt:     &now,
			EntryDate:      invoice.Date,
		}
		if err := utils.DB.Create(&entry).Error; err != nil {
			fmt.Printf("[DEBUG] applyInvoiceSaleStock - Failed to create stock entry: %v\n", err)
			continue
		}
		updateInventoryStock(userID, *item.ProductID, outletID, "sale", qty, 0, batchNo, nil, item.ExpDate)
		if productFound {
			snapshotInvoiceItemProductState(userID, item, product.PurchasePrice)
		}
	}
}

// snapshotInvoiceItemProductState records the product's purchase price and the
// remaining stock balance on the invoice item at the time it was billed.
func snapshotInvoiceItemProductState(userID uuid.UUID, item *models.InvoiceItem, purchasePrice float64) {
	var balance float64
	if err := utils.DB.Model(&models.InventoryStock{}).
		Where("user_id = ? AND product_id = ?", userID, *item.ProductID).
		Select("COALESCE(SUM(quantity), 0)").
		Scan(&balance).Error; err != nil {
		fmt.Printf("[DEBUG] snapshotInvoiceItemProductState - balance query error: %v\n", err)
		return
	}
	item.PurchasePrice = &purchasePrice
	item.StockBalance = &balance
	if err := utils.DB.Model(item).Updates(map[string]interface{}{
		"purchase_price": purchasePrice,
		"stock_balance":  balance,
	}).Error; err != nil {
		fmt.Printf("[DEBUG] snapshotInvoiceItemProductState - item update error: %v\n", err)
	}
}

// restoreInvoiceSaleStockQuantities puts sold quantities back without removing stock entries.
func restoreInvoiceSaleStockQuantities(userID, invoiceID uuid.UUID) {
	var entries []models.StockEntry
	if err := utils.DB.Where(
		"user_id = ? AND reference_id = ? AND reference_type = ?",
		userID, invoiceID, "invoice",
	).Find(&entries).Error; err != nil {
		fmt.Printf("[DEBUG] restoreInvoiceSaleStockQuantities - Failed to load entries: %v\n", err)
		return
	}

	for _, entry := range entries {
		if entry.ProductID != nil && stockEntryIsApproved(entry.ApprovalStatus) {
			// Sale entries store negative quantity; -entry.Quantity restores stock.
			// Cost 0: sale entries store the selling price — restoring at it would
			// re-rate average cost to the sale price on every invoice edit/cancel.
			updateInventoryStock(userID, *entry.ProductID, entry.OutletID, "adjustment", -entry.Quantity, 0, entry.BatchNo, entry.MfgDate, entry.ExpDate)
		}
	}
}

// reverseInvoiceSaleStock restores inventory and removes stock entries (used when editing an invoice).
func reverseInvoiceSaleStock(userID, invoiceID uuid.UUID) {
	restoreInvoiceSaleStockQuantities(userID, invoiceID)
	if err := utils.DB.Where(
		"user_id = ? AND reference_id = ? AND reference_type = ?",
		userID, invoiceID, "invoice",
	).Delete(&models.StockEntry{}).Error; err != nil {
		fmt.Printf("[DEBUG] reverseInvoiceSaleStock - Failed to delete entries: %v\n", err)
	}
}

func GetStockTransfers(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	status := c.Query("status")

	fmt.Printf("[DEBUG] GetStockTransfers - UserID: %s, Status: %s\n", userID, status)

	var transfers []models.StockTransfer
	query := utils.DB.Model(&models.StockTransfer{}).Where("user_id = ?", userID)

	if status != "" {
		query = query.Where("status = ?", status)
	}
	if fromDate := c.Query("from_date"); fromDate != "" {
		query = query.Where(utils.SQLDateGTE("created_at"), fromDate)
	}
	if toDate := c.Query("to_date"); toDate != "" {
		query = query.Where(utils.SQLDateLTE("created_at"), toDate)
	}
	query = query.Order("created_at DESC")

	// Paginated mode (opt-in via page/per_page); per_page <= 0 returns every
	// matching row. Unparameterized callers keep the legacy plain array.
	if c.Query("page") != "" || c.Query("per_page") != "" {
		page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
		if page < 1 {
			page = 1
		}
		perPage, _ := strconv.Atoi(c.DefaultQuery("per_page", "25"))

		var total int64
		if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
			fmt.Printf("[DEBUG] GetStockTransfers - count error: %v\n", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch transfers"})
			return
		}

		pageQuery := query.Preload("Items")
		if perPage > 0 {
			pageQuery = pageQuery.Limit(perPage).Offset((page - 1) * perPage)
		}
		if err := pageQuery.Find(&transfers).Error; err != nil {
			fmt.Printf("[DEBUG] GetStockTransfers - DB error: %v\n", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch transfers"})
			return
		}

		fmt.Printf("[DEBUG] GetStockTransfers - Found %d transfers (total %d)\n", len(transfers), total)
		c.JSON(http.StatusOK, gin.H{
			"data":     transfers,
			"total":    total,
			"page":     page,
			"per_page": perPage,
		})
		return
	}

	if err := query.Preload("Items").Find(&transfers).Error; err != nil {
		fmt.Printf("[DEBUG] GetStockTransfers - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch transfers"})
		return
	}

	fmt.Printf("[DEBUG] GetStockTransfers - Found %d transfers\n", len(transfers))
	c.JSON(http.StatusOK, transfers)
}

func GetStockTransfer(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	fmt.Printf("[DEBUG] GetStockTransfer - UserID: %s, ID: %s\n", userID, id)

	var transfer models.StockTransfer
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Items").First(&transfer).Error; err != nil {
		fmt.Printf("[DEBUG] GetStockTransfer - Transfer not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Transfer not found"})
		return
	}

	c.JSON(http.StatusOK, transfer)
}

func CreateStockTransfer(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		FromOutletID uuid.UUID `json:"from_outlet_id"`
		ToOutletID   uuid.UUID `json:"to_outlet_id" binding:"required"`
		Notes        string    `json:"notes"`
		Items        []struct {
			ProductID uuid.UUID `json:"product_id" binding:"required"`
			Quantity  float64   `json:"quantity" binding:"required,gt=0"`
		} `json:"items" binding:"required,min=1"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		fmt.Printf("[DEBUG] CreateStockTransfer - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	fmt.Printf("[DEBUG] CreateStockTransfer - UserID: %s, ToOutletID: %s, Items: %d\n", userID, input.ToOutletID, len(input.Items))

	transfer := models.StockTransfer{
		ID:           uuid.New(),
		UserID:       userID,
		FromOutletID: input.FromOutletID,
		ToOutletID:   input.ToOutletID,
		Status:       "draft",
		TotalItems:   len(input.Items),
		Notes:        input.Notes,
	}

	for _, item := range input.Items {
		// Verify product exists
		var product models.Product
		if err := utils.DB.Where("user_id = ? AND id = ?", userID, item.ProductID).First(&product).Error; err == nil {
			transfer.Items = append(transfer.Items, models.StockTransferItem{
				ID:         uuid.New(),
				TransferID: transfer.ID,
				ProductID:  item.ProductID,
				Quantity:   item.Quantity,
			})
			transfer.TotalQuantity += item.Quantity
		}
	}

	if err := utils.DB.Create(&transfer).Error; err != nil {
		fmt.Printf("[DEBUG] CreateStockTransfer - DB create error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create transfer"})
		return
	}

	fmt.Printf("[DEBUG] CreateStockTransfer - Transfer created successfully: %s\n", transfer.ID)
	c.JSON(http.StatusCreated, transfer)
}

func SubmitStockTransfer(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	fmt.Printf("[DEBUG] SubmitStockTransfer - UserID: %s, ID: %s\n", userID, id)

	var transfer models.StockTransfer
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Items").First(&transfer).Error; err != nil {
		fmt.Printf("[DEBUG] SubmitStockTransfer - Transfer not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Transfer not found"})
		return
	}

	if transfer.Status != "draft" {
		fmt.Printf("[DEBUG] SubmitStockTransfer - Transfer already submitted, status: %s\n", transfer.Status)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Transfer already submitted"})
		return
	}

	now := time.Now()
	transfer.Status = "submitted"
	transfer.SentDate = &now

	for _, item := range transfer.Items {
		item.SentQuantity = item.Quantity
		utils.DB.Save(&item)
	}

	utils.DB.Save(&transfer)
	fmt.Printf("[DEBUG] SubmitStockTransfer - Transfer submitted successfully: %s\n", id)
	c.JSON(http.StatusOK, transfer)
}

func ReceiveStockTransfer(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	fmt.Printf("[DEBUG] ReceiveStockTransfer - UserID: %s, ID: %s\n", userID, id)

	var transfer models.StockTransfer
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, id).Preload("Items").First(&transfer).Error; err != nil {
		fmt.Printf("[DEBUG] ReceiveStockTransfer - Transfer not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Transfer not found"})
		return
	}

	if transfer.Status != "submitted" {
		fmt.Printf("[DEBUG] ReceiveStockTransfer - Transfer not ready for receipt, status: %s\n", transfer.Status)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Transfer not ready for receipt"})
		return
	}

	now := time.Now()
	transfer.Status = "received"
	transfer.ReceivedDate = &now

	for _, item := range transfer.Items {
		item.ReceivedQuantity = item.SentQuantity
		utils.DB.Save(&item)
	}

	utils.DB.Save(&transfer)
	fmt.Printf("[DEBUG] ReceiveStockTransfer - Transfer received successfully: %s\n", id)
	c.JSON(http.StatusOK, transfer)
}

func GetInventoryValuation(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	outletID := c.Query("outlet_id")

	fmt.Printf("[DEBUG] GetInventoryValuation - UserID: %s, OutletID: %s\n", userID, outletID)

	var stocks []models.InventoryStock
	query := utils.DB.Where("user_id = ?", userID)

	if outletID != "" {
		query = query.Where("outlet_id = ?", outletID)
	}

	if err := query.Find(&stocks).Error; err != nil {
		fmt.Printf("[DEBUG] GetInventoryValuation - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch valuation"})
		return
	}

	type ValuationResult struct {
		ProductID   uuid.UUID `json:"product_id"`
		ProductName string    `json:"product_name"`
		SKU         string    `json:"sku"`
		StockQty    float64   `json:"stock_qty"`
		CostPrice   float64   `json:"cost_price"`
		TotalValue  float64   `json:"total_value"`
		OutletID    uuid.UUID `json:"outlet_id"`
		OutletName  string    `json:"outlet_name"`
	}

	var results []ValuationResult
	var totalValue float64

	// Fetch outlet names and referenced products with deduped IDs.
	productIDSet := make(map[uuid.UUID]struct{})
	var outletIDs []uuid.UUID
	for _, stock := range stocks {
		productIDSet[stock.ProductID] = struct{}{}
		outletIDs = append(outletIDs, stock.OutletID)
	}
	warehouseMap := fetchWarehouseNames(outletIDs)

	productMap := make(map[uuid.UUID]models.Product, len(productIDSet))
	if len(productIDSet) > 0 {
		productIDs := make([]uuid.UUID, 0, len(productIDSet))
		for id := range productIDSet {
			productIDs = append(productIDs, id)
		}
		var products []models.Product
		if err := utils.DB.Where("id IN ?", productIDs).Find(&products).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch valuation"})
			return
		}
		for _, p := range products {
			productMap[p.ID] = p
		}
	}

	for _, stock := range stocks {
		itemValue := stock.Quantity * stock.AverageCost
		totalValue += itemValue
		results = append(results, ValuationResult{
			ProductID:   stock.ProductID,
			ProductName: productMap[stock.ProductID].Name,
			SKU:         productMap[stock.ProductID].SKU,
			StockQty:    stock.Quantity,
			CostPrice:   stock.AverageCost,
			TotalValue:  itemValue,
			OutletID:    stock.OutletID,
			OutletName:  warehouseMap[stock.OutletID],
		})
	}

	fmt.Printf("[DEBUG] GetInventoryValuation - Total value: %f, Items: %d\n", totalValue, len(results))
	c.JSON(http.StatusOK, gin.H{
		"items":       results,
		"total_value": totalValue,
	})
}

// Inventory Stock Management
func GetInventoryStocks(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	productID := c.Query("product_id")
	outletID := c.Query("outlet_id")
	batchNo := c.Query("batch_no")
	availableOnly := c.Query("available_only") == "true" || c.Query("available_only") == "1"
	expiringWithinDays := c.Query("expiring_within_days")

	fmt.Printf("[DEBUG] GetInventoryStocks - UserID: %s, ProductID: %s, OutletID: %s\n", userID, productID, outletID)

	var stocks []models.InventoryStock
	// Deleting a product only soft-deletes it, so its stock rows stay behind. Preload
	// skips soft-deleted products, which left those rows with a blank product; hide them.
	query := utils.DB.Model(&models.InventoryStock{}).
		Where("inventory_stocks.user_id = ?", userID).
		Where("inventory_stocks.product_id IN (SELECT id FROM products WHERE user_id = ? AND deleted_at IS NULL)", userID)

	if productID != "" {
		query = query.Where("product_id = ?", productID)
	}
	if raw := strings.TrimSpace(c.Query("product_ids")); raw != "" {
		// Comma-separated list, e.g. for loading batches of a whole product page at once.
		ids := make([]uuid.UUID, 0)
		for _, part := range strings.Split(raw, ",") {
			if id, err := uuid.Parse(strings.TrimSpace(part)); err == nil {
				ids = append(ids, id)
			}
		}
		if len(ids) == 0 {
			c.JSON(http.StatusOK, []models.InventoryStock{})
			return
		}
		query = query.Where("product_id IN ?", ids)
	}
	if outletID != "" {
		query = query.Where("outlet_id = ?", outletID)
	}
	if batchNo != "" {
		query = query.Where("batch_no = ?", batchNo)
	}
	if category := c.Query("category"); category != "" && category != "all" {
		query = query.Where("inventory_stocks.product_id IN (SELECT id FROM products WHERE user_id = ? AND category = ?)", userID, category)
	}
	if availableOnly {
		query = query.Where("available_qty > 0")
	}
	// Expiry dates are stored as calendar dates at midnight UTC, so compare
	// against the business's current calendar date expressed the same way.
	// A batch is usable through its expiry date and expired from the next day.
	nowLocal, _ := NowInUserTimezone(userID)
	today := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, time.UTC)
	switch c.Query("expiry_status") {
	case "expired":
		query = query.Where("exp_date IS NOT NULL AND exp_date < ?", today)
	case "expiring":
		days := 30
		if expiringWithinDays != "" {
			if n, err := strconv.Atoi(expiringWithinDays); err == nil && n >= 0 {
				days = n
			}
		}
		query = query.Where("exp_date IS NOT NULL AND exp_date >= ? AND exp_date <= ?", today, today.AddDate(0, 0, days))
	default:
		if expiringWithinDays != "" {
			var days int
			if _, err := fmt.Sscanf(expiringWithinDays, "%d", &days); err == nil && days >= 0 {
				cutoff := time.Now().AddDate(0, 0, days)
				query = query.Where("exp_date IS NOT NULL AND exp_date <= ?", cutoff)
			}
		}
	}
	if c.Query("in_stock") == "true" || c.Query("in_stock") == "1" {
		query = query.Where("quantity > 0")
	}
	if search := strings.TrimSpace(c.Query("search")); search != "" {
		like := "%" + strings.ToLower(search) + "%"
		compact := utils.CompactLikePattern(search)
		query = query.Where(
			"LOWER(inventory_stocks.batch_no) LIKE ? OR inventory_stocks.product_id IN (SELECT id FROM products WHERE "+utils.SQLCompactLike("name")+" OR LOWER(sku) LIKE ?)",
			like, compact, like,
		)
	}

	query = query.Order("CASE WHEN exp_date IS NULL THEN 1 ELSE 0 END ASC, exp_date ASC, batch_no ASC")

	// Paginated mode (opt-in via page/per_page); per_page <= 0 returns every
	// matching row. Unparameterized callers keep the legacy plain array.
	paginated := c.Query("page") != "" || c.Query("per_page") != ""
	var total int64
	page, perPage := 1, 0
	if paginated {
		page, _ = strconv.Atoi(c.DefaultQuery("page", "1"))
		if page < 1 {
			page = 1
		}
		perPage, _ = strconv.Atoi(c.DefaultQuery("per_page", "25"))

		if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
			fmt.Printf("[DEBUG] GetInventoryStocks - count error: %v\n", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch inventory stocks"})
			return
		}
	}

	findQuery := query.Preload("Product")
	if paginated && perPage > 0 {
		findQuery = findQuery.Limit(perPage).Offset((page - 1) * perPage)
	}
	if err := findQuery.Find(&stocks).Error; err != nil {
		fmt.Printf("[DEBUG] GetInventoryStocks - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch inventory stocks"})
		return
	}

	fmt.Printf("[DEBUG] GetInventoryStocks - Found %d stocks\n", len(stocks))

	// Backfill initial quantity from opening stock entries for legacy rows.
	type openingKey struct {
		ProductID uuid.UUID
		OutletID  uuid.UUID
		BatchNo   string
	}
	openingQtyMap := make(map[openingKey]float64)
	if len(stocks) > 0 {
		var openingRows []struct {
			ProductID uuid.UUID
			OutletID  uuid.UUID
			BatchNo   string
			TotalQty  float64
		}
		utils.DB.Model(&models.StockEntry{}).
			Select("product_id, outlet_id, batch_no, COALESCE(SUM(quantity), 0) as total_qty").
			Where("user_id = ? AND entry_type = ? AND product_id IS NOT NULL", userID, "opening").
			Group("product_id, outlet_id, batch_no").
			Scan(&openingRows)
		for _, row := range openingRows {
			openingQtyMap[openingKey{
				ProductID: row.ProductID,
				OutletID:  row.OutletID,
				BatchNo:   strings.TrimSpace(row.BatchNo),
			}] = row.TotalQty
		}
	}

	// Batches without a stamped price take it from their latest purchase line.
	var unpricedProductIDs []uuid.UUID
	seenUnpriced := make(map[uuid.UUID]bool)
	for _, stock := range stocks {
		if strings.TrimSpace(stock.BatchNo) != "" && (stock.SalePrice <= 0 || stock.MRP <= 0) && !seenUnpriced[stock.ProductID] {
			seenUnpriced[stock.ProductID] = true
			unpricedProductIDs = append(unpricedProductIDs, stock.ProductID)
		}
	}
	if len(unpricedProductIDs) > 0 {
		batchPrices := latestBatchPurchasePrices(userID, unpricedProductIDs)
		for i := range stocks {
			p, ok := batchPrices[batchPurchasePriceKey{ProductID: stocks[i].ProductID, BatchNo: strings.TrimSpace(stocks[i].BatchNo)}]
			if !ok {
				continue
			}
			if stocks[i].SalePrice <= 0 {
				stocks[i].SalePrice = p[0]
			}
			if stocks[i].MRP <= 0 {
				stocks[i].MRP = p[1]
			}
		}
	}

	// Fetch outlet names
	var outletIDs []uuid.UUID
	for _, stock := range stocks {
		outletIDs = append(outletIDs, stock.OutletID)
	}
	warehouseMap := fetchWarehouseNames(outletIDs)

	// Add outlet names to stocks
	type InventoryStockWithOutlet struct {
		models.InventoryStock
		OutletName string `json:"outlet_name"`
	}
	stocksWithOutlet := make([]InventoryStockWithOutlet, 0, len(stocks))
	for _, stock := range stocks {
		if stock.InitialQuantity == 0 {
			if qty, ok := openingQtyMap[openingKey{
				ProductID: stock.ProductID,
				OutletID:  stock.OutletID,
				BatchNo:   strings.TrimSpace(stock.BatchNo),
			}]; ok {
				stock.InitialQuantity = qty
			}
		}
		stocksWithOutlet = append(stocksWithOutlet, InventoryStockWithOutlet{
			InventoryStock: stock,
			OutletName:     warehouseMap[stock.OutletID],
		})
	}

	if paginated {
		resp := gin.H{
			"data":     stocksWithOutlet,
			"total":    total,
			"page":     page,
			"per_page": perPage,
		}
		if c.Query("include_summary") == "true" {
			var agg struct {
				TotalQty   float64
				TotalValue float64
				Products   int64
			}
			utils.DB.Model(&models.InventoryStock{}).
				Select("COALESCE(SUM(quantity), 0) AS total_qty, COALESCE(SUM(CASE WHEN quantity > 0 THEN quantity ELSE 0 END * average_cost), 0) AS total_value, COUNT(DISTINCT product_id) AS products").
				Where("id IN (?)", query.Session(&gorm.Session{}).Select("inventory_stocks.id")).
				Scan(&agg)
			summary := gin.H{
				"batches":   total,
				"products":  agg.Products,
				"total_qty": agg.TotalQty,
			}
			if utils.Can(c, "products.cost_price") {
				summary["total_value"] = agg.TotalValue
			}
			resp["summary"] = summary
		}
		c.JSON(http.StatusOK, resp)
		return
	}
	c.JSON(http.StatusOK, stocksWithOutlet)
}

func GetProductStock(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	productID := c.Param("id")

	fmt.Printf("[DEBUG] GetProductStock - UserID: %s, ProductID: %s\n", userID, productID)

	var stocks []models.InventoryStock
	if err := utils.DB.Where("user_id = ? AND product_id = ?", userID, productID).Find(&stocks).Error; err != nil {
		fmt.Printf("[DEBUG] GetProductStock - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch product stock"})
		return
	}

	c.JSON(http.StatusOK, gin.H{"data": stocks})
}

func SearchByItemCode(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	itemCode := strings.TrimSpace(c.Query("item_code"))
	if itemCode == "" {
		itemCode = strings.TrimSpace(c.Query("barcode"))
	}
	outletID := c.Query("outlet_id")

	fmt.Printf("[DEBUG] SearchByItemCode - UserID: %s, ItemCode: %s, OutletID: %s\n", userID, itemCode, outletID)

	if itemCode == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Item code is required"})
		return
	}

	itemClause, itemArgs := utils.ItemCodeLookupClause("item_code", itemCode)
	skuClause, skuArgs := utils.ItemCodeLookupClause("sku", itemCode)
	pluClause, pluArgs := utils.ItemCodeLookupClause("plu", itemCode)

	// Prefer live product.item_code so updated/generated barcodes resolve
	// even when stock entries still hold an old or empty code.
	var products []models.Product
	productQuery := utils.DB.Where(
		"user_id = ? AND ("+itemClause+" OR "+skuClause+" OR "+pluClause+")",
		append([]interface{}{userID}, append(itemArgs, append(skuArgs, pluArgs...)...)...)...,
	)
	if err := productQuery.Find(&products).Error; err != nil {
		fmt.Printf("[DEBUG] SearchByItemCode - Product lookup error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to search by item code"})
		return
	}
	if len(products) > 0 {
		results := make([]map[string]interface{}, 0, len(products))
		for _, product := range products {
			results = append(results, map[string]interface{}{
				"product_id":     product.ID,
				"product_name":   product.Name,
				"sku":            product.SKU,
				"item_code":      product.ItemCode,
				"plu":            product.PLU,
				"unit":           product.Unit,
				"purchase_price": product.PurchasePrice,
				"sale_price":     product.SalePrice,
				"tax_rate":       product.TaxRate,
				"hsn_code":       product.HSNCode,
			})
		}
		c.JSON(http.StatusOK, gin.H{"data": results})
		return
	}

	var entries []models.StockEntry
	stockClause, stockArgs := utils.ItemCodeLookupClause("item_code", itemCode)
	query := utils.DB.Where("user_id = ? AND "+stockClause, append([]interface{}{userID}, stockArgs...)...).Preload("Product")

	if outletID != "" {
		query = query.Where("outlet_id = ?", outletID)
	}

	if err := query.Find(&entries).Error; err != nil {
		fmt.Printf("[DEBUG] SearchByItemCode - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to search by item code"})
		return
	}

	fmt.Printf("[DEBUG] SearchByItemCode - Found %d entries\n", len(entries))

	if len(entries) == 0 {
		c.JSON(http.StatusOK, gin.H{"data": []map[string]interface{}{}})
		return
	}

	// Transform to product list with entry information
	results := make([]map[string]interface{}, 0)
	for _, entry := range entries {
		result := map[string]interface{}{
			"product_id":     entry.ProductID,
			"product_name":   entry.Product.Name,
			"sku":            entry.Product.SKU,
			"item_code":      entry.ItemCode,
			"outlet_id":      entry.OutletID,
			"quantity":       entry.Quantity,
			"cost_price":     entry.CostPrice,
			"batch_no":       entry.BatchNo,
			"unit":           entry.Product.Unit,
			"purchase_price": entry.Product.PurchasePrice,
			"sale_price":     entry.Product.SalePrice,
			"tax_rate":       entry.Product.TaxRate,
			"hsn_code":       entry.Product.HSNCode,
		}
		results = append(results, result)
	}

	c.JSON(http.StatusOK, gin.H{"data": results})
}

func AdjustStock(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		ItemName  string     `json:"item_name" binding:"required"`
		ProductID *uuid.UUID `json:"product_id"`
		OutletID  uuid.UUID  `json:"outlet_id" binding:"required"`
		Quantity  float64    `json:"quantity" binding:"required"`
		BatchNo   string     `json:"batch_no"`
		Reason    string     `json:"reason"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		fmt.Printf("[DEBUG] AdjustStock - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	input.Reason = strings.TrimSpace(input.Reason)
	if input.Reason == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Reason is required for stock adjustment"})
		return
	}

	fmt.Printf("[DEBUG] AdjustStock - UserID: %s, ItemName: %s, Quantity: %f\n", userID, input.ItemName, input.Quantity)

	// Verify product exists if provided
	if input.ProductID != nil {
		var product models.Product
		if err := utils.DB.Where("user_id = ? AND id = ?", userID, *input.ProductID).First(&product).Error; err != nil {
			fmt.Printf("[DEBUG] AdjustStock - Product not found: %v\n", err)
			c.JSON(http.StatusNotFound, gin.H{"error": "Product not found"})
			return
		}
	}

	batchNo := strings.TrimSpace(input.BatchNo)

	// Create stock entry
	entry := models.StockEntry{
		ID:         uuid.New(),
		UserID:     userID,
		ItemName:   input.ItemName,
		ProductID:  input.ProductID,
		OutletID:   input.OutletID,
		EntryType:  "adjustment",
		Quantity:   input.Quantity,
		BalanceQty: 0,
		BatchNo:    batchNo,
		Notes:      input.Reason,
		EntryDate:  time.Now(),
	}

	if err := utils.DB.Create(&entry).Error; err != nil {
		fmt.Printf("[DEBUG] AdjustStock - DB create error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create adjustment entry"})
		return
	}

	fmt.Printf("[DEBUG] AdjustStock - Entry created successfully: %s\n", entry.ID)

	// Update inventory stock if product is linked
	if input.ProductID != nil {
		updateInventoryStock(userID, *input.ProductID, input.OutletID, "adjustment", input.Quantity, 0, batchNo, nil, nil)
	}

	c.JSON(http.StatusCreated, entry)
}

func ReserveStock(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		ProductID uuid.UUID `json:"product_id" binding:"required"`
		OutletID  uuid.UUID `json:"outlet_id" binding:"required"`
		Quantity  float64   `json:"quantity" binding:"required"`
		BatchNo   string    `json:"batch_no"`
		Reason    string    `json:"reason"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		fmt.Printf("[DEBUG] ReserveStock - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	input.Reason = strings.TrimSpace(input.Reason)
	if input.Reason == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Reason is required for stock reservation"})
		return
	}

	fmt.Printf("[DEBUG] ReserveStock - UserID: %s, ProductID: %s, OutletID: %s, Quantity: %f\n", userID, input.ProductID, input.OutletID, input.Quantity)

	// Verify product exists
	var product models.Product
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, input.ProductID).First(&product).Error; err != nil {
		fmt.Printf("[DEBUG] ReserveStock - Product not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Product not found"})
		return
	}

	batchNo := strings.TrimSpace(input.BatchNo)
	var stock models.InventoryStock
	var err error
	if batchNo != "" {
		err = utils.DB.Where(
			"user_id = ? AND product_id = ? AND outlet_id = ? AND batch_no = ?",
			userID, input.ProductID, input.OutletID, batchNo,
		).First(&stock).Error
	} else if product.EnableBatching {
		var ok bool
		stock, ok = pickFEFOBatch(userID, input.ProductID, input.OutletID, input.Quantity)
		if !ok {
			err = fmt.Errorf("no batch stock")
		}
	} else {
		err = utils.DB.Where(
			"user_id = ? AND product_id = ? AND outlet_id = ? AND batch_no = ?",
			userID, input.ProductID, input.OutletID, "",
		).First(&stock).Error
		if err != nil {
			// Fallback: any stock row for product+outlet (legacy unbatched rows)
			err = utils.DB.Where(
				"user_id = ? AND product_id = ? AND outlet_id = ?",
				userID, input.ProductID, input.OutletID,
			).Order("available_qty DESC").First(&stock).Error
		}
	}
	if err != nil {
		fmt.Printf("[DEBUG] ReserveStock - Stock not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Stock not found for this product and outlet"})
		return
	}

	// Check if enough available stock
	if stock.AvailableQty < input.Quantity {
		fmt.Printf("[DEBUG] ReserveStock - Insufficient stock: Available=%f, Requested=%f\n", stock.AvailableQty, input.Quantity)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Insufficient available stock"})
		return
	}

	// Update reserved quantity and recompute available
	stock.ReservedQty += input.Quantity
	stock.AvailableQty = stock.Quantity - stock.ReservedQty
	stock.LastUpdated = time.Now()
	if err := utils.DB.Save(&stock).Error; err != nil {
		fmt.Printf("[DEBUG] ReserveStock - DB update error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to reserve stock"})
		return
	}

	// Create stock entry for reservation
	entry := models.StockEntry{
		ID:         uuid.New(),
		UserID:     userID,
		ItemName:   product.Name,
		ProductID:  &input.ProductID,
		OutletID:   input.OutletID,
		EntryType:  "reservation",
		Quantity:   -input.Quantity,
		BalanceQty: 0,
		CostPrice:  stock.AverageCost,
		Notes:      input.Reason,
		EntryDate:  time.Now(),
	}

	if err := utils.DB.Create(&entry).Error; err != nil {
		fmt.Printf("[DEBUG] ReserveStock - Failed to create entry: %v\n", err)
	}

	fmt.Printf("[DEBUG] ReserveStock - Stock reserved successfully\n")
	c.JSON(http.StatusOK, gin.H{"message": "Stock reserved successfully", "reserved_qty": stock.ReservedQty, "available_qty": stock.AvailableQty})
}

func ReleaseStock(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input struct {
		ProductID uuid.UUID `json:"product_id" binding:"required"`
		OutletID  uuid.UUID `json:"outlet_id" binding:"required"`
		Quantity  float64   `json:"quantity" binding:"required"`
		BatchNo   string    `json:"batch_no"`
		Reason    string    `json:"reason"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		fmt.Printf("[DEBUG] ReleaseStock - JSON bind error: %v\n", err)
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	input.Reason = strings.TrimSpace(input.Reason)
	if input.Reason == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Reason is required for stock release"})
		return
	}

	fmt.Printf("[DEBUG] ReleaseStock - UserID: %s, ProductID: %s, OutletID: %s, Quantity: %f\n", userID, input.ProductID, input.OutletID, input.Quantity)

	// Verify product exists
	var product models.Product
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, input.ProductID).First(&product).Error; err != nil {
		fmt.Printf("[DEBUG] ReleaseStock - Product not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Product not found"})
		return
	}

	batchNo := strings.TrimSpace(input.BatchNo)
	var stock models.InventoryStock
	var err error
	if batchNo != "" {
		err = utils.DB.Where(
			"user_id = ? AND product_id = ? AND outlet_id = ? AND batch_no = ?",
			userID, input.ProductID, input.OutletID, batchNo,
		).First(&stock).Error
	} else {
		err = utils.DB.Where(
			"user_id = ? AND product_id = ? AND outlet_id = ? AND reserved_qty > 0",
			userID, input.ProductID, input.OutletID,
		).Order("reserved_qty DESC").First(&stock).Error
	}
	if err != nil {
		fmt.Printf("[DEBUG] ReleaseStock - Stock not found: %v\n", err)
		c.JSON(http.StatusNotFound, gin.H{"error": "Stock not found for this product and outlet"})
		return
	}

	// Check if enough reserved stock
	if stock.ReservedQty < input.Quantity {
		fmt.Printf("[DEBUG] ReleaseStock - Insufficient reserved stock: Reserved=%f, Requested=%f\n", stock.ReservedQty, input.Quantity)
		c.JSON(http.StatusBadRequest, gin.H{"error": "Insufficient reserved stock"})
		return
	}

	// Update reserved quantity and recompute available
	stock.ReservedQty -= input.Quantity
	if stock.ReservedQty < 0 {
		stock.ReservedQty = 0
	}
	stock.AvailableQty = stock.Quantity - stock.ReservedQty
	stock.LastUpdated = time.Now()
	if err := utils.DB.Save(&stock).Error; err != nil {
		fmt.Printf("[DEBUG] ReleaseStock - DB update error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to release stock"})
		return
	}

	// Create stock entry for release
	entry := models.StockEntry{
		ID:         uuid.New(),
		UserID:     userID,
		ItemName:   product.Name,
		ProductID:  &input.ProductID,
		OutletID:   input.OutletID,
		EntryType:  "release",
		Quantity:   input.Quantity,
		BalanceQty: 0,
		CostPrice:  stock.AverageCost,
		BatchNo:    stock.BatchNo,
		Notes:      input.Reason,
		EntryDate:  time.Now(),
	}

	if err := utils.DB.Create(&entry).Error; err != nil {
		fmt.Printf("[DEBUG] ReleaseStock - Failed to create entry: %v\n", err)
	}

	fmt.Printf("[DEBUG] ReleaseStock - Stock released successfully\n")
	c.JSON(http.StatusOK, gin.H{"message": "Stock released successfully", "reserved_qty": stock.ReservedQty, "available_qty": stock.AvailableQty})
}

// countConsolidatedLowStockProducts counts distinct products where consolidated stock
// (summed across batches per outlet, matching stock balance) is at or below min_stock.
func countConsolidatedLowStockProducts(userID uuid.UUID, excludeDeleted bool) int64 {
	var count int64
	deletedFilter := ""
	if excludeDeleted {
		deletedFilter = " AND p.deleted_at IS NULL"
	}
	query := `
		SELECT COUNT(DISTINCT product_id) FROM (
			SELECT p.id AS product_id
			FROM products p
			INNER JOIN inventory_stocks s ON p.id = s.product_id
			WHERE p.user_id = ? AND p.low_stock_alert = true` + deletedFilter + `
			GROUP BY p.id, p.min_stock, s.outlet_id
			HAVING SUM(s.quantity) <= p.min_stock
		) consolidated
	`
	utils.DB.Raw(query, userID).Scan(&count)
	return count
}

func GetLowStockAlerts(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	fmt.Printf("[DEBUG] GetLowStockAlerts - UserID: %s\n", userID)

	type LowStockItem struct {
		ProductID    uuid.UUID `json:"product_id"`
		ProductName  string    `json:"product_name"`
		SKU          string    `json:"sku"`
		CurrentStock float64   `json:"current_stock"`
		MinStock     float64   `json:"min_stock"`
		OutletID     uuid.UUID `json:"outlet_id"`
		OutletName   string    `json:"outlet_name"`
	}

	results := make([]LowStockItem, 0)
	// Consolidate batches per product + outlet (same as GetStockBalance).
	baseQuery := `
		SELECT p.id as product_id, p.name as product_name, p.sku, p.min_stock, s.outlet_id,
			SUM(s.quantity) as current_stock, w.name as outlet_name
		FROM products p
		INNER JOIN inventory_stocks s ON p.id = s.product_id
		LEFT JOIN warehouses w ON s.outlet_id = w.id
		WHERE p.user_id = ? AND p.deleted_at IS NULL AND p.low_stock_alert = true
	`
	args := []interface{}{userID}
	if category := c.Query("category"); category != "" && category != "all" {
		baseQuery += " AND p.category = ?"
		args = append(args, category)
	}
	baseQuery += `
		GROUP BY p.id, p.name, p.sku, p.min_stock, s.outlet_id, w.name
		HAVING SUM(s.quantity) <= p.min_stock
	`

	// Paginated mode (opt-in via page/per_page); per_page <= 0 returns every
	// matching row. Unparameterized callers keep the legacy plain array.
	paginated := c.Query("page") != "" || c.Query("per_page") != ""
	if paginated {
		page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
		if page < 1 {
			page = 1
		}
		perPage, _ := strconv.Atoi(c.DefaultQuery("per_page", "25"))

		var total int64
		if err := utils.DB.Raw("SELECT COUNT(*) FROM ("+baseQuery+") consolidated", args...).Scan(&total).Error; err != nil {
			fmt.Printf("[DEBUG] GetLowStockAlerts - count error: %v\n", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch low stock alerts"})
			return
		}

		pageQuery := baseQuery + " ORDER BY product_name ASC, outlet_name ASC"
		pageArgs := append([]interface{}{}, args...)
		if perPage > 0 {
			pageQuery += " LIMIT ? OFFSET ?"
			pageArgs = append(pageArgs, perPage, (page-1)*perPage)
		}
		if err := utils.DB.Raw(pageQuery, pageArgs...).Scan(&results).Error; err != nil {
			fmt.Printf("[DEBUG] GetLowStockAlerts - DB error: %v\n", err)
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch low stock alerts"})
			return
		}

		fmt.Printf("[DEBUG] GetLowStockAlerts - Found %d of %d low stock alerts\n", len(results), total)
		c.JSON(http.StatusOK, gin.H{
			"data":     results,
			"total":    total,
			"page":     page,
			"per_page": perPage,
		})
		return
	}

	if err := utils.DB.Raw(baseQuery, args...).Scan(&results).Error; err != nil {
		fmt.Printf("[DEBUG] GetLowStockAlerts - DB error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch low stock alerts"})
		return
	}

	fmt.Printf("[DEBUG] GetLowStockAlerts - Found %d low stock alerts\n", len(results))
	c.JSON(http.StatusOK, results)
}

// GetInventoryItems returns all items (products and standalone stock entries) for dropdown selection
func GetInventoryItems(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	fmt.Printf("[DEBUG] GetInventoryItems - UserID: %s\n", userID)

	type InventoryItem struct {
		ID             uuid.UUID `json:"id"`
		Name           string    `json:"name"`
		SKU            string    `json:"sku"`
		Type           string    `json:"type"` // "product" or "standalone"
		IsActive       bool      `json:"is_active"`
		EnableBatching bool      `json:"enable_batching"`
		Unit           string    `json:"unit"`
	}

	items := make([]InventoryItem, 0)

	// Get all active products
	var products []models.Product
	if err := utils.DB.Where("user_id = ? AND is_active = ?", userID, true).Find(&products).Error; err != nil {
		fmt.Printf("[DEBUG] GetInventoryItems - Failed to fetch products: %v\n", err)
	} else {
		for _, p := range products {
			items = append(items, InventoryItem{
				ID:             p.ID,
				Name:           p.Name,
				SKU:            p.SKU,
				Type:           "product",
				IsActive:       p.IsActive,
				EnableBatching: p.EnableBatching,
				Unit:           p.Unit,
			})
		}
	}

	// Get standalone stock entries (entries without product_id)
	var standaloneEntries []models.StockEntry
	if err := utils.DB.Where("user_id = ? AND product_id IS NULL", userID).Group("item_name").Find(&standaloneEntries).Error; err != nil {
		fmt.Printf("[DEBUG] GetInventoryItems - Failed to fetch standalone entries: %v\n", err)
	} else {
		for _, entry := range standaloneEntries {
			items = append(items, InventoryItem{
				ID:       entry.ID,
				Name:     entry.ItemName,
				SKU:      "",
				Type:     "standalone",
				IsActive: true,
			})
		}
	}

	fmt.Printf("[DEBUG] GetInventoryItems - Found %d items\n", len(items))
	c.JSON(http.StatusOK, items)
}

func findProductForBulkStock(userID uuid.UUID, sku, productName, itemCode string) (*models.Product, error) {
	sku = strings.TrimSpace(sku)
	productName = strings.TrimSpace(productName)
	itemCode = strings.TrimSpace(itemCode)

	if sku != "" {
		var product models.Product
		if err := utils.DB.Where("user_id = ? AND sku = ?", userID, sku).First(&product).Error; err == nil {
			return &product, nil
		}
	}

	if itemCode != "" {
		var product models.Product
		if err := utils.DB.Where("user_id = ? AND item_code = ?", userID, itemCode).First(&product).Error; err == nil {
			return &product, nil
		}
	}

	if productName != "" {
		var product models.Product
		if err := utils.DB.Where("user_id = ? AND name = ?", userID, productName).First(&product).Error; err == nil {
			return &product, nil
		}
	}

	return nil, fmt.Errorf("product not found")
}

func findWarehouseForBulkStock(userID uuid.UUID, warehouseRef string) (*models.Warehouse, error) {
	warehouseRef = strings.TrimSpace(warehouseRef)
	if warehouseRef == "" {
		return nil, fmt.Errorf("warehouse is required")
	}

	var warehouse models.Warehouse
	if err := utils.DB.Where(
		"user_id = ? AND is_active = ? AND (code = ? OR LOWER(name) = LOWER(?))",
		userID, true, warehouseRef, warehouseRef,
	).First(&warehouse).Error; err != nil {
		return nil, fmt.Errorf("warehouse not found")
	}

	return &warehouse, nil
}

func processBulkStockRow(
	userID uuid.UUID,
	sku, productName, itemCode, warehouseRef, updateMode string,
	quantity, costPrice float64,
	batchNo, notes string,
) error {
	if sku == "" && productName == "" && itemCode == "" {
		return fmt.Errorf("SKU, product name, or item code is required")
	}

	product, err := findProductForBulkStock(userID, sku, productName, itemCode)
	if err != nil {
		return err
	}

	warehouse, err := findWarehouseForBulkStock(userID, warehouseRef)
	if err != nil {
		return err
	}

	mode := strings.ToLower(strings.TrimSpace(updateMode))
	if mode == "" {
		mode = "adjust"
	}

	adjQty := quantity
	switch mode {
	case "set":
		currentQty := 0.0
		batchKey := strings.TrimSpace(batchNo)
		var stock models.InventoryStock
		if err := utils.DB.Where(
			"user_id = ? AND product_id = ? AND outlet_id = ? AND batch_no = ?",
			userID, product.ID, warehouse.ID, batchKey,
		).First(&stock).Error; err == nil {
			currentQty = stock.Quantity
		}
		adjQty = quantity - currentQty
	case "adjust":
		if quantity == 0 {
			return fmt.Errorf("quantity cannot be zero for adjust mode")
		}
	default:
		return fmt.Errorf("invalid update mode %q (use adjust or set)", updateMode)
	}

	if adjQty == 0 {
		return nil
	}

	productID := product.ID
	entry := models.StockEntry{
		ID:        uuid.New(),
		UserID:    userID,
		ItemName:  product.Name,
		ProductID: &productID,
		OutletID:  warehouse.ID,
		EntryType: "adjustment",
		Quantity:  adjQty,
		CostPrice: costPrice,
		BatchNo:   batchNo,
		Notes:     notes,
		EntryDate: time.Now(),
	}

	if err := utils.DB.Create(&entry).Error; err != nil {
		return err
	}

	updateInventoryStock(userID, product.ID, warehouse.ID, "adjustment", adjQty, costPrice, batchNo, nil, nil)
	return nil
}

func BulkUpdateStockCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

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

	reader := csv.NewReader(src)
	records, err := reader.ReadAll()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to read CSV"})
		return
	}

	if len(records) < 2 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "CSV file is empty or has no data"})
		return
	}

	headers := records[0]
	var updatedCount int
	var errors []string

	for i, record := range records[1:] {
		if len(record) != len(headers) {
			errors = append(errors, fmt.Sprintf("Row %d: Column count mismatch", i+2))
			continue
		}

		sku := getCSVValue(record, headers, "SKU")
		productName := firstCSVValue(record, headers, "Product Name", "Name")
		itemCode := firstCSVValue(record, headers, "Item Code", "Itemcode", "Barcode")
		warehouseRef := firstCSVValue(record, headers, "Warehouse", "Outlet", "Warehouse Name", "Warehouse Code")
		updateMode := getCSVValue(record, headers, "Update Mode")
		quantity := parseFloat(getCSVValue(record, headers, "Quantity"))
		costPrice := parseFloat(firstCSVValue(record, headers, "Cost Price", "Cost"))
		batchNo := getCSVValue(record, headers, "Batch No")
		notes := firstCSVValue(record, headers, "Notes", "Reason")

		if err := processBulkStockRow(userID, sku, productName, itemCode, warehouseRef, updateMode, quantity, costPrice, batchNo, notes); err != nil {
			errors = append(errors, fmt.Sprintf("Row %d: %v", i+2, err))
			continue
		}

		updatedCount++
	}

	c.JSON(http.StatusOK, gin.H{
		"updated": updatedCount,
		"errors":  errors,
	})
}

func BulkUpdateStockExcel(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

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

	xlsxFile, err := xlsx.OpenReaderAt(src, file.Size)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to read Excel file"})
		return
	}

	sheet := xlsxFile.Sheets[0]
	if sheet == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Excel file has no sheets"})
		return
	}

	if sheet.MaxRow < 2 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Excel file is empty or has no data"})
		return
	}

	headers := make(map[int]string)
	headerRow, err := sheet.Row(0)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to read header row"})
		return
	}
	for i := 0; ; i++ {
		cell := headerRow.GetCell(i)
		if cell == nil {
			break
		}
		headers[i] = cell.String()
	}

	var updatedCount int
	var errors []string

	for i := 1; i <= sheet.MaxRow; i++ {
		row, err := sheet.Row(i)
		if err != nil {
			continue
		}

		sku := getExcelValue(row, headers, "SKU")
		productName := firstExcelValue(row, headers, "Product Name", "Name")
		itemCode := firstExcelValue(row, headers, "Item Code", "Itemcode", "Barcode")
		warehouseRef := firstExcelValue(row, headers, "Warehouse", "Outlet", "Warehouse Name", "Warehouse Code")
		updateMode := getExcelValue(row, headers, "Update Mode")
		quantity := parseFloat(getExcelValue(row, headers, "Quantity"))
		costPrice := parseFloat(firstExcelValue(row, headers, "Cost Price", "Cost"))
		batchNo := getExcelValue(row, headers, "Batch No")
		notes := firstExcelValue(row, headers, "Notes", "Reason")

		if err := processBulkStockRow(userID, sku, productName, itemCode, warehouseRef, updateMode, quantity, costPrice, batchNo, notes); err != nil {
			errors = append(errors, fmt.Sprintf("Row %d: %v", i+1, err))
			continue
		}

		updatedCount++
	}

	c.JSON(http.StatusOK, gin.H{
		"updated": updatedCount,
		"errors":  errors,
	})
}

// BulkAdjustStockCSV enqueues a bulk stock adjustment import. The CSV (item
// identifier + signed quantity) is processed in the background so large files
// don't time out the request; poll GetBulkAdjustStockJob for progress. Every
// created entry carries the note "bulk import".
func BulkAdjustStockCSV(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	outletIDStr := strings.TrimSpace(c.PostForm("outlet_id"))
	outletID, err := uuid.Parse(outletIDStr)
	if outletIDStr == "" || err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Please select a warehouse"})
		return
	}

	var warehouse models.Warehouse
	if err := utils.DB.Where("user_id = ? AND id = ? AND is_active = ?", userID, outletID, true).First(&warehouse).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Warehouse not found"})
		return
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

	jobID, err := services.EnqueueMigrationJob(utils.DB, userID, "stock-bulk-adjust", file.Filename, content, map[string]string{
		"outlet_id": warehouse.ID.String(),
	})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	c.JSON(http.StatusAccepted, gin.H{"job_id": jobID, "status": "queued"})
}

// GetBulkAdjustStockJob returns the live state of a bulk stock adjustment job
// so the frontend can poll for per-row progress.
func GetBulkAdjustStockJob(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	jobID, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid job id"})
		return
	}

	job, ok := services.GetMigrationJob(utils.DB, jobID, userID)
	if !ok {
		c.JSON(http.StatusNotFound, gin.H{"error": "job not found"})
		return
	}
	c.JSON(http.StatusOK, job)
}

// importBulkStockAdjustRows is the migration runner for "stock-bulk-adjust".
// It parses the uploaded CSV and posts one adjustment entry per row against
// the warehouse chosen at upload time, reporting progress after every row.
func importBulkStockAdjustRows(userID uuid.UUID, content []byte, outletID uuid.UUID, progress services.ProgressFunc) (map[string]interface{}, []string, error) {
	var warehouse models.Warehouse
	if err := utils.DB.Where("user_id = ? AND id = ? AND is_active = ?", userID, outletID, true).First(&warehouse).Error; err != nil {
		return nil, nil, fmt.Errorf("warehouse not found")
	}

	records, err := csv.NewReader(bytes.NewReader(content)).ReadAll()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to read CSV: %w", err)
	}
	if len(records) < 2 {
		return nil, nil, fmt.Errorf("CSV file is empty or has no data")
	}

	headers := records[0]
	// Strip BOM/whitespace so files saved from Excel still match headers.
	for i := range headers {
		headers[i] = strings.TrimSpace(strings.TrimPrefix(headers[i], "\uFEFF"))
	}

	total := len(records) - 1
	adjustedCount := 0
	var errors []string

	for i, record := range records[1:] {
		if len(record) != len(headers) {
			errors = append(errors, fmt.Sprintf("Row %d: Column count mismatch", i+2))
		} else {
			identifier := firstCSVValue(record, headers, "SKU", "Item Code", "Itemcode", "Product Code", "Product ID", "Barcode")
			quantityStr := firstCSVValue(record, headers, "Quantity", "Adjustment Quantity", "Adjustment", "Qty")

			if err := processBulkAdjustRow(userID, identifier, quantityStr, warehouse.ID); err != nil {
				errors = append(errors, fmt.Sprintf("Row %d: %v", i+2, err))
			} else {
				adjustedCount++
			}
		}
		if progress != nil {
			progress(i+1, total, adjustedCount)
		}
	}

	return map[string]interface{}{"adjusted": adjustedCount, "imported": adjustedCount}, errors, nil
}

// processBulkAdjustRow resolves the product by its unique identifier and posts
// a single adjustment entry (note: "bulk import") against the given warehouse.
func processBulkAdjustRow(userID uuid.UUID, identifier, quantityStr string, outletID uuid.UUID) error {
	identifier = strings.TrimSpace(identifier)
	if identifier == "" {
		return fmt.Errorf("SKU is required")
	}

	quantityStr = strings.TrimSpace(quantityStr)
	quantity, err := strconv.ParseFloat(quantityStr, 64)
	if quantityStr == "" || err != nil {
		return fmt.Errorf("invalid quantity %q", quantityStr)
	}
	if quantity == 0 {
		return fmt.Errorf("quantity cannot be zero")
	}

	product, err := findProductForBulkStock(userID, identifier, identifier, identifier)
	if err != nil {
		return err
	}

	productID := product.ID
	entry := models.StockEntry{
		ID:        uuid.New(),
		UserID:    userID,
		ItemName:  product.Name,
		ProductID: &productID,
		OutletID:  outletID,
		EntryType: "adjustment",
		Quantity:  quantity,
		ItemCode:  product.ItemCode,
		Notes:     "bulk import",
		EntryDate: time.Now(),
	}

	if err := utils.DB.Create(&entry).Error; err != nil {
		return err
	}

	updateInventoryStock(userID, product.ID, outletID, "adjustment", quantity, 0, "", nil, nil)
	return nil
}
