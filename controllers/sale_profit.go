package controllers

import (
	"fmt"
	"math"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Profit on products sold through sales invoices. Both endpoints use the same
// conventions as the bill-wise profit report so the numbers reconcile:
//   - line sale value = qty × unit price × (1 − line discount %), excl. tax,
//   - unit cost = the product's current purchase price,
//   - sales returns and credit notes linked to the invoice (any date) reverse
//     their sale value and cost.

// GetInvoiceProfit returns the per-line and overall profit of one sale.
// :id is the invoice UUID or its invoice number.
func GetInvoiceProfit(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	ref := strings.TrimPrefix(strings.TrimSpace(c.Param("id")), "invoice:") // search-style ids

	q := utils.DB.Where("user_id = ?", userID).Preload("Items").Preload("Party")
	if id, err := uuid.Parse(ref); err == nil {
		q = q.Where("id = ?", id)
	} else {
		q = q.Where("invoice_number = ?", ref)
	}
	var inv models.Invoice
	if err := q.First(&inv).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Invoice not found"})
		return
	}

	returns := loadBillwiseReturns(userID, []uuid.UUID{inv.ID})
	c.JSON(http.StatusOK, buildBillwiseBill(inv, loadProductCosts(userID), returns[inv.ID]))
}

// ProductProfitRow is one product's profit over the sales in a period.
type ProductProfitRow struct {
	ProductID       *uuid.UUID `json:"product_id,omitempty"` // nil for free-text lines
	ProductName     string     `json:"product_name"`
	BillCount       int        `json:"bill_count"`        // invoices it appears on
	QuantitySold    float64    `json:"quantity_sold"`     // gross, before returns
	SaleAmount      float64    `json:"sale_amount"`       // after line discounts, excl. tax
	DiscountShare   float64    `json:"discount_share"`    // invoice-level discount apportioned by sale value
	ReturnsQuantity float64    `json:"returns_quantity"`  // returned via sales returns / credit notes
	ReturnsAmount   float64    `json:"returns_amount"`    // sale value of those returns
	CostPrice       float64    `json:"cost_price"`        // current purchase price per unit
	CostAmount      float64    `json:"cost_amount"`       // cost of units sold, net of returned units
	Profit          float64    `json:"profit"`            // sale − discount share − returns − cost
	MarginPct       float64    `json:"margin_pct"`        // profit / net sale
	AvgSellingPrice float64    `json:"avg_selling_price"` // sale_amount / quantity_sold
}

// ProductProfitReport is product-wise profit over an inclusive date range.
type ProductProfitReport struct {
	Period        string             `json:"period"`
	StartDate     string             `json:"start_date"`
	EndDate       string             `json:"end_date"`
	Label         string             `json:"label"`
	BillCount     int                `json:"bill_count"`
	ProductCount  int                `json:"product_count"`
	SaleAmount    float64            `json:"sale_amount"`
	Discount      float64            `json:"discount"`
	ReturnsAmount float64            `json:"returns_amount"`
	CostAmount    float64            `json:"cost_amount"`
	Profit        float64            `json:"profit"`
	MarginPct     float64            `json:"margin_pct"`
	Products      []ProductProfitRow `json:"products"`
	Truncated     bool               `json:"truncated,omitempty"` // more products than limit
}

type productProfitParams struct {
	period, anchor, startDate, endDate  string
	partyID, productID, search, sortKey string
	limit                               int
}

// productKey groups lines by product, or by description for free-text lines.
func productKey(productID *uuid.UUID, description string) string {
	if productID != nil {
		return productID.String()
	}
	return "desc:" + strings.ToLower(strings.TrimSpace(description))
}

type productReturns struct {
	Qty, SaleValue, Cost float64
}

// loadProductReturns sums, per product key, what non-cancelled sales returns
// and credit notes linked to invoiceIDs reversed.
func loadProductReturns(userID uuid.UUID, invoiceIDs []uuid.UUID) map[string]productReturns {
	out := map[string]productReturns{}
	if len(invoiceIDs) == 0 {
		return out
	}
	type row struct {
		ProductID   *uuid.UUID
		Description string
		Qty         float64
		SaleValue   float64
		Cost        float64
	}
	merge := func(rows []row) {
		for _, r := range rows {
			k := productKey(r.ProductID, r.Description)
			cur := out[k]
			cur.Qty += r.Qty
			cur.SaleValue += r.SaleValue
			cur.Cost += r.Cost
			out[k] = cur
		}
	}

	var returnRows []row
	utils.DB.Raw(`
		SELECT sri.product_id, sri.description,
			COALESCE(SUM(sri.quantity), 0) AS qty,
			COALESCE(SUM(sri.quantity * sri.unit_price), 0) AS sale_value,
			COALESCE(SUM(sri.quantity * COALESCE(p.purchase_price, 0)), 0) AS cost
		FROM sales_return_items sri
		INNER JOIN sales_returns sr ON sr.id = sri.return_id
		LEFT JOIN products p ON p.id = sri.product_id
		WHERE sr.user_id = ? AND sr.invoice_id IN ? AND sr.status != 'cancelled' AND sr.deleted_at IS NULL
		GROUP BY sri.product_id, sri.description`, userID, invoiceIDs).Scan(&returnRows)
	merge(returnRows)

	var creditRows []row
	utils.DB.Raw(`
		SELECT ii.product_id, cni.description,
			COALESCE(SUM(cni.quantity), 0) AS qty,
			COALESCE(SUM(cni.quantity * cni.unit_price), 0) AS sale_value,
			COALESCE(SUM(cni.quantity * COALESCE(p.purchase_price, 0)), 0) AS cost
		FROM credit_note_items cni
		INNER JOIN credit_notes cn ON cn.id = cni.credit_note_id
		LEFT JOIN invoice_items ii ON ii.id = cni.invoice_item_id
		LEFT JOIN products p ON p.id = ii.product_id
		WHERE cn.user_id = ? AND cn.invoice_id IN ? AND cn.status != 'cancelled' AND cn.deleted_at IS NULL
		GROUP BY ii.product_id, cni.description`, userID, invoiceIDs).Scan(&creditRows)
	merge(creditRows)

	return out
}

func loadProductProfitReport(userID uuid.UUID, p productProfitParams) (ProductProfitReport, error) {
	start, end, label, err := resolvePeriodRange(p.period, p.anchor, p.startDate, p.endDate)
	if err != nil {
		return ProductProfitReport{}, err
	}
	report := ProductProfitReport{
		Period:    strings.ToLower(strings.TrimSpace(p.period)),
		StartDate: start,
		EndDate:   end,
		Label:     label,
		Products:  []ProductProfitRow{},
	}

	q := utils.DB.Where("user_id = ? AND status != ? AND DATE(date) >= ? AND DATE(date) <= ?",
		userID, "cancelled", start, end).Preload("Items")
	if p.partyID != "" {
		pid, err := uuid.Parse(p.partyID)
		if err != nil {
			return ProductProfitReport{}, fmt.Errorf("invalid party_id")
		}
		q = q.Where("party_id = ?", pid)
	}
	var onlyProduct *uuid.UUID
	if p.productID != "" {
		pid, err := uuid.Parse(p.productID)
		if err != nil {
			return ProductProfitReport{}, fmt.Errorf("invalid product_id")
		}
		onlyProduct = &pid
	}

	var invoices []models.Invoice
	if err := q.Find(&invoices).Error; err != nil {
		return ProductProfitReport{}, err
	}

	var products []models.Product
	utils.DB.Where("user_id = ?", userID).Select("id", "name", "purchase_price").Find(&products)
	costByProduct := make(map[uuid.UUID]float64, len(products))
	nameByProduct := make(map[uuid.UUID]string, len(products))
	for _, prod := range products {
		costByProduct[prod.ID] = prod.PurchasePrice
		nameByProduct[prod.ID] = prod.Name
	}

	rows := map[string]*ProductProfitRow{}
	bills := map[string]map[uuid.UUID]bool{}
	invoiceIDs := make([]uuid.UUID, 0, len(invoices))
	for _, inv := range invoices {
		billSale := float64(0)
		for _, item := range inv.Items {
			billSale += item.Quantity * item.UnitPrice * (1.0 - item.Discount/100.0)
		}
		billDiscount := inv.InvoiceDiscount + inv.LoyaltyDiscount
		counted := false

		for _, item := range inv.Items {
			if onlyProduct != nil && (item.ProductID == nil || *item.ProductID != *onlyProduct) {
				continue
			}
			k := productKey(item.ProductID, item.Description)
			row := rows[k]
			if row == nil {
				row = &ProductProfitRow{ProductID: item.ProductID, ProductName: item.Description}
				if item.ProductID != nil {
					row.CostPrice = costByProduct[*item.ProductID]
					if n := nameByProduct[*item.ProductID]; n != "" {
						row.ProductName = n
					}
				}
				rows[k] = row
				bills[k] = map[uuid.UUID]bool{}
			}
			sale := item.Quantity * item.UnitPrice * (1.0 - item.Discount/100.0)
			row.QuantitySold += item.Quantity
			row.SaleAmount += sale
			row.CostAmount += item.Quantity * row.CostPrice
			if billSale > 0 {
				row.DiscountShare += billDiscount * sale / billSale
			}
			bills[k][inv.ID] = true
			counted = true
		}
		if counted {
			invoiceIDs = append(invoiceIDs, inv.ID)
		}
	}
	report.BillCount = len(invoiceIDs)

	returns := loadProductReturns(userID, invoiceIDs)
	for k, row := range rows {
		ret := returns[k]
		row.BillCount = len(bills[k])
		row.ReturnsQuantity = ret.Qty
		row.ReturnsAmount = ret.SaleValue
		row.CostAmount -= ret.Cost
		netSale := row.SaleAmount - row.DiscountShare - row.ReturnsAmount
		row.Profit = netSale - row.CostAmount
		if netSale > 0 {
			row.MarginPct = row.Profit / netSale * 100
		}
		if row.QuantitySold > 0 {
			row.AvgSellingPrice = row.SaleAmount / row.QuantitySold
		}
		roundRow(row)

		if needle := strings.ToLower(strings.TrimSpace(p.search)); needle != "" &&
			!strings.Contains(strings.ToLower(row.ProductName), needle) {
			continue
		}
		report.Products = append(report.Products, *row)
		report.SaleAmount += row.SaleAmount
		report.Discount += row.DiscountShare
		report.ReturnsAmount += row.ReturnsAmount
		report.CostAmount += row.CostAmount
		report.Profit += row.Profit
	}
	report.ProductCount = len(report.Products)
	if netSale := report.SaleAmount - report.Discount - report.ReturnsAmount; netSale > 0 {
		report.MarginPct = round2(report.Profit / netSale * 100)
	}
	report.SaleAmount = round2(report.SaleAmount)
	report.Discount = round2(report.Discount)
	report.ReturnsAmount = round2(report.ReturnsAmount)
	report.CostAmount = round2(report.CostAmount)
	report.Profit = round2(report.Profit)

	sortProductProfitRows(report.Products, p.sortKey)
	if p.limit > 0 && len(report.Products) > p.limit {
		report.Products = report.Products[:p.limit]
		report.Truncated = true
	}
	return report, nil
}

func round2(v float64) float64 { return math.Round(v*100) / 100 }

func roundRow(r *ProductProfitRow) {
	r.SaleAmount = round2(r.SaleAmount)
	r.DiscountShare = round2(r.DiscountShare)
	r.ReturnsAmount = round2(r.ReturnsAmount)
	r.CostAmount = round2(r.CostAmount)
	r.Profit = round2(r.Profit)
	r.MarginPct = round2(r.MarginPct)
	r.AvgSellingPrice = round2(r.AvgSellingPrice)
}

func sortProductProfitRows(rows []ProductProfitRow, key string) {
	var less func(a, b ProductProfitRow) bool
	switch key {
	case "profit_asc":
		less = func(a, b ProductProfitRow) bool { return a.Profit < b.Profit }
	case "margin_desc":
		less = func(a, b ProductProfitRow) bool { return a.MarginPct > b.MarginPct }
	case "margin_asc":
		less = func(a, b ProductProfitRow) bool { return a.MarginPct < b.MarginPct }
	case "sale_desc":
		less = func(a, b ProductProfitRow) bool { return a.SaleAmount > b.SaleAmount }
	case "quantity_desc":
		less = func(a, b ProductProfitRow) bool { return a.QuantitySold > b.QuantitySold }
	case "name":
		less = func(a, b ProductProfitRow) bool {
			return strings.ToLower(a.ProductName) < strings.ToLower(b.ProductName)
		}
	default: // profit_desc
		less = func(a, b ProductProfitRow) bool { return a.Profit > b.Profit }
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if less(rows[i], rows[j]) != less(rows[j], rows[i]) {
			return less(rows[i], rows[j])
		}
		return rows[i].ProductName < rows[j].ProductName
	})
}

// GetProductProfitReport returns product-wise profit on sales in a period.
func GetProductProfitReport(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	period, anchor, startDate, endDate := parseProfitLossParams(c)
	p := productProfitParams{
		period: period, anchor: anchor, startDate: startDate, endDate: endDate,
		partyID:   c.Query("party_id"),
		productID: c.Query("product_id"),
		search:    c.Query("search"),
		sortKey:   c.DefaultQuery("sort", "profit_desc"),
	}
	if v := c.Query("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "limit must be a positive integer"})
			return
		}
		p.limit = n
	}

	report, err := loadProductProfitReport(userID, p)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, report)
}
