package controllers

import (
	"errors"
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Stock consumption records stock used in-house rather than sold (kitchen or
// raw-material use, samples, damage, staff use). Each line is a stock entry
// of type "consumption" with a negative quantity, so it flows through the
// stock ledger, snapshots and Stock Movement like any other outflow.

const consumptionEntryType = "consumption"

type consumptionInputItem struct {
	ProductID uuid.UUID `json:"product_id" binding:"required"`
	BatchNo   string    `json:"batch_no"`
	Quantity  float64   `json:"quantity" binding:"required"`
}

type consumptionInput struct {
	OutletID  uuid.UUID              `json:"outlet_id" binding:"required"`
	EntryDate string                 `json:"entry_date"`
	Purpose   string                 `json:"purpose"`
	Notes     string                 `json:"notes"`
	Items     []consumptionInputItem `json:"items" binding:"required"`
}

type consumptionError struct{ msg string }

func (e consumptionError) Error() string { return e.msg }

// consumptionEntryDate keeps today's entries at the current time and pins a
// back-dated entry to midday in the business timezone so it lands on that day.
func consumptionEntryDate(userID uuid.UUID, ymd string) (time.Time, error) {
	now, loc := NowInUserTimezone(userID)
	if strings.TrimSpace(ymd) == "" || ymd == now.Format("2006-01-02") {
		return now, nil
	}
	d, err := time.ParseInLocation("2006-01-02", ymd, loc)
	if err != nil {
		return time.Time{}, errors.New("Invalid entry_date (expected YYYY-MM-DD)")
	}
	if d.After(now) {
		return time.Time{}, errors.New("Consumption can't be recorded for a future date")
	}
	return d.Add(12 * time.Hour), nil
}

func CreateStockConsumption(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)

	var input consumptionInput
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	input.Purpose = strings.TrimSpace(input.Purpose)
	input.Notes = strings.TrimSpace(input.Notes)
	if input.Purpose == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Purpose is required"})
		return
	}
	if len(input.Purpose) > 100 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Purpose is too long"})
		return
	}
	if len(input.Items) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Add at least one item"})
		return
	}
	entryDate, err := consumptionEntryDate(userID, input.EntryDate)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var warehouse models.Warehouse
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, input.OutletID).First(&warehouse).Error; err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Warehouse not found"})
		return
	}

	// Merge repeated product+batch lines so the stock check sees the total.
	type lineKey struct {
		ProductID uuid.UUID
		BatchNo   string
	}
	qtyByLine := make(map[lineKey]float64)
	order := make([]lineKey, 0, len(input.Items))
	for _, it := range input.Items {
		if it.Quantity <= 0 || math.IsNaN(it.Quantity) || math.IsInf(it.Quantity, 0) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Quantities must be greater than zero"})
			return
		}
		k := lineKey{it.ProductID, strings.TrimSpace(it.BatchNo)}
		if _, seen := qtyByLine[k]; !seen {
			order = append(order, k)
		}
		qtyByLine[k] += it.Quantity
	}

	voucherID := uuid.New()
	approvedAt := time.Now()
	created := make([]models.StockEntry, 0, len(order))

	err = utils.DB.Transaction(func(tx *gorm.DB) error {
		for _, k := range order {
			qty := qtyByLine[k]
			var product models.Product
			if err := tx.Where("user_id = ? AND id = ?", userID, k.ProductID).First(&product).Error; err != nil {
				return consumptionError{"Product not found"}
			}
			if product.ItemType == "service" {
				return consumptionError{fmt.Sprintf("%s is a service and has no stock", product.Name)}
			}

			label := product.Name
			if k.BatchNo != "" {
				label += " (batch " + k.BatchNo + ")"
			}
			var stock models.InventoryStock
			if err := tx.Where("user_id = ? AND product_id = ? AND outlet_id = ? AND batch_no = ?",
				userID, k.ProductID, input.OutletID, k.BatchNo).First(&stock).Error; err != nil {
				return consumptionError{fmt.Sprintf("No stock of %s in %s", label, warehouse.Name)}
			}
			if qty > stock.AvailableQty+1e-9 {
				return consumptionError{fmt.Sprintf("Only %s of %s is available in %s",
					strconv.FormatFloat(math.Max(stock.AvailableQty, 0), 'f', -1, 64), label, warehouse.Name)}
			}

			cost := stock.AverageCost
			if cost <= 0 {
				cost = product.PurchasePrice
			}
			pid := k.ProductID
			entry := models.StockEntry{
				ID:             uuid.New(),
				UserID:         userID,
				ItemName:       product.Name,
				ProductID:      &pid,
				OutletID:       input.OutletID,
				EntryType:      consumptionEntryType,
				Quantity:       -qty,
				CostPrice:      cost,
				BatchNo:        k.BatchNo,
				ItemCode:       product.ItemCode,
				MfgDate:        stock.MfgDate,
				ExpDate:        stock.ExpDate,
				ReferenceID:    voucherID,
				ReferenceType:  consumptionEntryType,
				Notes:          input.Notes,
				Purpose:        input.Purpose,
				ApprovalStatus: "approved",
				ApprovedBy:     &userID,
				ApprovedAt:     &approvedAt,
				EntryDate:      entryDate,
			}
			if err := tx.Create(&entry).Error; err != nil {
				return err
			}
			updateInventoryStock(userID, pid, input.OutletID, consumptionEntryType, -qty, 0, k.BatchNo, nil, nil, tx)
			created = append(created, entry)
		}
		return nil
	})
	if err != nil {
		var ce consumptionError
		if errors.As(err, &ce) {
			c.JSON(http.StatusBadRequest, gin.H{"error": ce.msg})
			return
		}
		fmt.Printf("[DEBUG] CreateStockConsumption - error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to record consumption"})
		return
	}

	c.JSON(http.StatusCreated, gin.H{"reference_id": voucherID, "entries": len(created)})
}

// DeleteStockConsumption removes one consumption line and puts its stock back.
func DeleteStockConsumption(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	id := c.Param("id")

	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		var entry models.StockEntry
		if err := tx.Where("user_id = ? AND id = ? AND entry_type = ?", userID, id, consumptionEntryType).
			First(&entry).Error; err != nil {
			return consumptionError{"Consumption entry not found"}
		}
		if err := tx.Delete(&entry).Error; err != nil {
			return err
		}
		if entry.ProductID != nil {
			updateInventoryStock(userID, *entry.ProductID, entry.OutletID, "adjustment", math.Abs(entry.Quantity), 0,
				entry.BatchNo, nil, nil, tx)
		}
		return nil
	})
	if err != nil {
		var ce consumptionError
		if errors.As(err, &ce) {
			c.JSON(http.StatusNotFound, gin.H{"error": ce.msg})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete consumption entry"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Consumption entry deleted"})
}

// consumptionDateRange reads from_date / to_date, defaulting to this month
// so far in the business timezone.
func consumptionDateRange(c *gin.Context, userID uuid.UUID) (string, string, error) {
	now, _ := NowInUserTimezone(userID)
	from := strings.TrimSpace(c.Query("from_date"))
	to := strings.TrimSpace(c.Query("to_date"))
	if from == "" {
		from = now.Format("2006-01") + "-01"
	}
	if to == "" {
		to = now.Format("2006-01-02")
	}
	if _, err := time.Parse("2006-01-02", from); err != nil {
		return "", "", errors.New("Invalid from_date (expected YYYY-MM-DD)")
	}
	if _, err := time.Parse("2006-01-02", to); err != nil {
		return "", "", errors.New("Invalid to_date (expected YYYY-MM-DD)")
	}
	if to < from {
		return "", "", errors.New("to_date must be on or after from_date")
	}
	return from, to, nil
}

// productFilterSubquery narrows to products by category and a name / SKU /
// item code search; nil when neither filter is set.
func productFilterSubquery(userID uuid.UUID, category, search string) *gorm.DB {
	category = strings.TrimSpace(category)
	search = strings.TrimSpace(search)
	if (category == "" || category == "all") && search == "" {
		return nil
	}
	q := utils.DB.Model(&models.Product{}).Unscoped().Select("id").Where("user_id = ?", userID)
	if category != "" && category != "all" {
		q = q.Where("category = ?", category)
	}
	if search != "" {
		like := "%" + strings.ToLower(search) + "%"
		q = q.Where(utils.SQLCompactLike("name")+" OR LOWER(sku) LIKE ? OR LOWER(item_code) LIKE ?",
			utils.CompactLikePattern(search), like, like)
	}
	return q
}

type StockConsumptionRow struct {
	ID          uuid.UUID `json:"id"`
	ReferenceID uuid.UUID `json:"reference_id"`
	EntryDate   time.Time `json:"entry_date"`
	ProductID   uuid.UUID `json:"product_id"`
	ProductName string    `json:"product_name"`
	SKU         string    `json:"sku"`
	ItemCode    string    `json:"item_code"`
	Unit        string    `json:"unit"`
	Category    string    `json:"category"`
	OutletID    uuid.UUID `json:"outlet_id"`
	OutletName  string    `json:"outlet_name"`
	BatchNo     string    `json:"batch_no"`
	Quantity    float64   `json:"quantity"`
	UnitCost    *float64  `json:"unit_cost,omitempty"`
	Value       *float64  `json:"value,omitempty"`
	Purpose     string    `json:"purpose"`
	Notes       string    `json:"notes"`
}

type consumptionPurposeTotal struct {
	Purpose string   `json:"purpose"`
	Entries int64    `json:"entries"`
	Qty     float64  `json:"qty"`
	Value   *float64 `json:"value,omitempty"`
}

// GetStockConsumptions lists consumption lines for a date range with totals.
func GetStockConsumptions(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	from, to, err := consumptionDateRange(c, userID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	canSeeCost := utils.Can(c, "products.cost_price")

	query := utils.DB.Model(&models.StockEntry{}).
		Where("user_id = ? AND entry_type = ? AND product_id IS NOT NULL", userID, consumptionEntryType).
		Where(utils.SQLDateGTE("entry_date"), from).
		Where(utils.SQLDateLTE("entry_date"), to)
	if v := strings.TrimSpace(c.Query("product_id")); v != "" && v != "all" {
		query = query.Where("product_id = ?", v)
	}
	if v := strings.TrimSpace(c.Query("outlet_id")); v != "" && v != "all" {
		query = query.Where("outlet_id = ?", v)
	}
	if v := strings.TrimSpace(c.Query("purpose")); v != "" && v != "all" {
		query = query.Where("purpose = ?", v)
	}
	if sub := productFilterSubquery(userID, c.Query("category"), ""); sub != nil {
		query = query.Where("product_id IN (?)", sub)
	}
	if search := strings.TrimSpace(c.Query("search")); search != "" {
		like := "%" + strings.ToLower(search) + "%"
		query = query.Where("product_id IN (?) OR LOWER(notes) LIKE ? OR LOWER(batch_no) LIKE ?",
			productFilterSubquery(userID, "", search), like, like)
	}

	var total int64
	if err := query.Session(&gorm.Session{}).Count(&total).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch consumption"})
		return
	}

	// Totals over every matching line, split by purpose.
	var byPurpose []struct {
		Purpose  string
		Entries  int64
		Qty      float64
		Value    float64
		Products int64
	}
	if err := query.Session(&gorm.Session{}).
		Select("COALESCE(purpose, '') AS purpose, COUNT(*) AS entries, COALESCE(SUM(-quantity), 0) AS qty, COALESCE(SUM(-quantity * cost_price), 0) AS value").
		Group("COALESCE(purpose, '')").
		Scan(&byPurpose).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch consumption"})
		return
	}
	var products int64
	query.Session(&gorm.Session{}).Distinct("product_id").Count(&products)

	purposes := make([]consumptionPurposeTotal, 0, len(byPurpose))
	var totalQty, totalValue float64
	for _, p := range byPurpose {
		totalQty += p.Qty
		totalValue += p.Value
		row := consumptionPurposeTotal{Purpose: p.Purpose, Entries: p.Entries, Qty: p.Qty}
		if canSeeCost {
			v := p.Value
			row.Value = &v
		}
		purposes = append(purposes, row)
	}
	sort.Slice(purposes, func(i, j int) bool { return purposes[i].Qty > purposes[j].Qty })

	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}
	perPage, _ := strconv.Atoi(c.DefaultQuery("per_page", "50"))
	findQuery := query.Order("entry_date DESC, created_at DESC")
	if perPage > 0 {
		findQuery = findQuery.Limit(perPage).Offset((page - 1) * perPage)
	}
	var entries []models.StockEntry
	if err := findQuery.Find(&entries).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch consumption"})
		return
	}

	productIDs := make([]uuid.UUID, 0, len(entries))
	outletIDs := make([]uuid.UUID, 0, len(entries))
	for _, e := range entries {
		productIDs = append(productIDs, *e.ProductID)
		outletIDs = append(outletIDs, e.OutletID)
	}
	productMap := make(map[uuid.UUID]models.Product)
	if len(productIDs) > 0 {
		var ps []models.Product
		utils.DB.Unscoped().Select("id", "name", "sku", "item_code", "unit", "category").
			Where("user_id = ? AND id IN ?", userID, productIDs).Find(&ps)
		for _, p := range ps {
			productMap[p.ID] = p
		}
	}
	outletNames := fetchWarehouseNames(outletIDs)

	rows := make([]StockConsumptionRow, 0, len(entries))
	for _, e := range entries {
		p := productMap[*e.ProductID]
		name := p.Name
		if name == "" {
			name = e.ItemName
		}
		row := StockConsumptionRow{
			ID:          e.ID,
			ReferenceID: e.ReferenceID,
			EntryDate:   e.EntryDate,
			ProductID:   *e.ProductID,
			ProductName: name,
			SKU:         p.SKU,
			ItemCode:    p.ItemCode,
			Unit:        p.Unit,
			Category:    p.Category,
			OutletID:    e.OutletID,
			OutletName:  outletNames[e.OutletID],
			BatchNo:     e.BatchNo,
			Quantity:    math.Abs(e.Quantity),
			Purpose:     e.Purpose,
			Notes:       e.Notes,
		}
		if canSeeCost {
			cost := e.CostPrice
			value := math.Abs(e.Quantity) * cost
			row.UnitCost = &cost
			row.Value = &value
		}
		rows = append(rows, row)
	}

	summary := gin.H{
		"entries":    total,
		"products":   products,
		"total_qty":  totalQty,
		"by_purpose": purposes,
	}
	if canSeeCost {
		summary["total_value"] = totalValue
	}
	c.JSON(http.StatusOK, gin.H{
		"start_date": from,
		"end_date":   to,
		"data":       rows,
		"total":      total,
		"page":       page,
		"per_page":   perPage,
		"summary":    summary,
	})
}

// GetConsumptionPurposes returns purposes already used, most used first, so
// the form can offer them alongside the defaults.
func GetConsumptionPurposes(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var rows []struct {
		Purpose string
		N       int64
	}
	utils.DB.Model(&models.StockEntry{}).
		Select("purpose, COUNT(*) AS n").
		Where("user_id = ? AND entry_type = ? AND COALESCE(purpose, '') <> ''", userID, consumptionEntryType).
		Group("purpose").Order("n DESC").Limit(50).Scan(&rows)
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		out = append(out, r.Purpose)
	}
	c.JSON(http.StatusOK, gin.H{"purposes": out})
}

type StockUsageRow struct {
	ProductID       uuid.UUID `json:"product_id"`
	ProductName     string    `json:"product_name"`
	SKU             string    `json:"sku"`
	ItemCode        string    `json:"item_code"`
	Unit            string    `json:"unit"`
	Category        string    `json:"category"`
	SoldQty         float64   `json:"sold_qty"`
	ReturnedQty     float64   `json:"returned_qty"`
	ConsumedQty     float64   `json:"consumed_qty"`
	OtherOutQty     float64   `json:"other_out_qty"`
	UsageQty        float64   `json:"usage_qty"`
	AvgDailyUsage   float64   `json:"avg_daily_usage"`
	CurrentStock    float64   `json:"current_stock"`
	DaysOfStockLeft *float64  `json:"days_of_stock_left"`
	ConsumedValue   *float64  `json:"consumed_value,omitempty"`
}

// GetStockUsageReport is the item-wise outflow for a date range: net sales
// (sales less sales returns) plus in-house consumption make up usage, which
// gives an average daily usage rate and how many days current stock lasts.
// Other outflows (negative adjustments, purchase returns, transfers) are shown
// separately and not counted as usage.
func GetStockUsageReport(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	from, to, err := consumptionDateRange(c, userID)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	canSeeCost := utils.Can(c, "products.cost_price")
	outletID := strings.TrimSpace(c.Query("outlet_id"))
	if outletID == "all" {
		outletID = ""
	}

	const salesReturn = "entry_type = 'return' AND (COALESCE(reference_type, '') = 'sales_return' OR quantity > 0)"
	query := utils.DB.Model(&models.StockEntry{}).
		Select(`product_id,
			COALESCE(SUM(CASE WHEN entry_type = 'sale' THEN ABS(quantity) ELSE 0 END), 0) AS sold_qty,
			COALESCE(SUM(CASE WHEN `+salesReturn+` THEN ABS(quantity) ELSE 0 END), 0) AS returned_qty,
			COALESCE(SUM(CASE WHEN entry_type = 'consumption' THEN ABS(quantity) ELSE 0 END), 0) AS consumed_qty,
			COALESCE(SUM(CASE WHEN entry_type = 'consumption' THEN ABS(quantity) * cost_price ELSE 0 END), 0) AS consumed_value,
			COALESCE(SUM(CASE WHEN quantity < 0 AND entry_type NOT IN ('sale', 'consumption') AND NOT (`+salesReturn+`) THEN -quantity ELSE 0 END), 0) AS other_out_qty`).
		Where("user_id = ? AND product_id IS NOT NULL", userID).
		Where("entry_type NOT IN ?", snapshotExcludedEntryTypes).
		Where("approval_status = 'approved' OR approval_status = '' OR approval_status IS NULL").
		Where(utils.SQLDateGTE("entry_date"), from).
		Where(utils.SQLDateLTE("entry_date"), to).
		Group("product_id")
	if outletID != "" {
		query = query.Where("outlet_id = ?", outletID)
	}
	if v := strings.TrimSpace(c.Query("product_id")); v != "" && v != "all" {
		query = query.Where("product_id = ?", v)
	}
	if sub := productFilterSubquery(userID, c.Query("category"), c.Query("search")); sub != nil {
		query = query.Where("product_id IN (?)", sub)
	}

	var agg []struct {
		ProductID     uuid.UUID
		SoldQty       float64
		ReturnedQty   float64
		ConsumedQty   float64
		ConsumedValue float64
		OtherOutQty   float64
	}
	if err := query.Scan(&agg).Error; err != nil {
		fmt.Printf("[DEBUG] GetStockUsageReport - error: %v\n", err)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to build usage report"})
		return
	}

	ids := make([]uuid.UUID, 0, len(agg))
	for _, a := range agg {
		ids = append(ids, a.ProductID)
	}
	productMap := make(map[uuid.UUID]models.Product)
	stockMap := make(map[uuid.UUID]float64)
	for _, chunk := range chunkUUIDs(ids, 1000) {
		var ps []models.Product
		utils.DB.Unscoped().Select("id", "name", "sku", "item_code", "unit", "category").
			Where("user_id = ? AND id IN ?", userID, chunk).Find(&ps)
		for _, p := range ps {
			productMap[p.ID] = p
		}
		var stocks []struct {
			ProductID uuid.UUID
			Qty       float64
		}
		sq := utils.DB.Model(&models.InventoryStock{}).
			Select("product_id, COALESCE(SUM(quantity), 0) AS qty").
			Where("user_id = ? AND product_id IN ?", userID, chunk)
		if outletID != "" {
			sq = sq.Where("outlet_id = ?", outletID)
		}
		sq.Group("product_id").Scan(&stocks)
		for _, s := range stocks {
			stockMap[s.ProductID] = s.Qty
		}
	}

	fromT, _ := time.Parse("2006-01-02", from)
	toT, _ := time.Parse("2006-01-02", to)
	days := toT.Sub(fromT).Hours()/24 + 1

	rows := make([]StockUsageRow, 0, len(agg))
	var totals struct {
		Sold, Returned, Consumed, ConsumedValue, OtherOut, Usage float64
	}
	for _, a := range agg {
		usage := a.SoldQty - a.ReturnedQty + a.ConsumedQty
		if usage <= 1e-9 && a.OtherOutQty <= 1e-9 {
			continue // only inflows in the range
		}
		p := productMap[a.ProductID]
		row := StockUsageRow{
			ProductID:    a.ProductID,
			ProductName:  p.Name,
			SKU:          p.SKU,
			ItemCode:     p.ItemCode,
			Unit:         p.Unit,
			Category:     p.Category,
			SoldQty:      a.SoldQty,
			ReturnedQty:  a.ReturnedQty,
			ConsumedQty:  a.ConsumedQty,
			OtherOutQty:  a.OtherOutQty,
			UsageQty:     usage,
			CurrentStock: stockMap[a.ProductID],
		}
		if usage > 0 {
			row.AvgDailyUsage = usage / days
			left := math.Max(row.CurrentStock, 0) / row.AvgDailyUsage
			row.DaysOfStockLeft = &left
		}
		if canSeeCost {
			v := a.ConsumedValue
			row.ConsumedValue = &v
		}
		totals.Sold += a.SoldQty
		totals.Returned += a.ReturnedQty
		totals.Consumed += a.ConsumedQty
		totals.ConsumedValue += a.ConsumedValue
		totals.OtherOut += a.OtherOutQty
		totals.Usage += usage
		rows = append(rows, row)
	}

	switch c.DefaultQuery("sort", "usage") {
	case "days_left":
		// Soonest to run out first; items with no usage go last.
		sort.SliceStable(rows, func(i, j int) bool {
			a, b := rows[i].DaysOfStockLeft, rows[j].DaysOfStockLeft
			if a == nil || b == nil {
				return a != nil
			}
			return *a < *b
		})
	case "consumed":
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].ConsumedQty > rows[j].ConsumedQty })
	case "name":
		sort.SliceStable(rows, func(i, j int) bool {
			return strings.ToLower(rows[i].ProductName) < strings.ToLower(rows[j].ProductName)
		})
	default:
		sort.SliceStable(rows, func(i, j int) bool { return rows[i].UsageQty > rows[j].UsageQty })
	}

	total := len(rows)
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	if page < 1 {
		page = 1
	}
	perPage, _ := strconv.Atoi(c.DefaultQuery("per_page", "50"))
	pageRows := rows
	if perPage > 0 {
		start := (page - 1) * perPage
		if start > total {
			start = total
		}
		end := start + perPage
		if end > total {
			end = total
		}
		pageRows = rows[start:end]
	}

	summary := gin.H{
		"items":         total,
		"days":          days,
		"sold_qty":      totals.Sold,
		"returned_qty":  totals.Returned,
		"consumed_qty":  totals.Consumed,
		"other_out_qty": totals.OtherOut,
		"usage_qty":     totals.Usage,
	}
	if canSeeCost {
		summary["consumed_value"] = totals.ConsumedValue
	}
	c.JSON(http.StatusOK, gin.H{
		"start_date": from,
		"end_date":   to,
		"data":       pageRows,
		"total":      total,
		"page":       page,
		"per_page":   perPage,
		"summary":    summary,
	})
}
