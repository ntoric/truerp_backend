package controllers

import (
	"bytes"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/go-pdf/fpdf"
	"github.com/google/uuid"
	"github.com/tealeg/xlsx/v3"
)

// Top selling items: the products that sold the most in a period, ranked by
// net sale amount or by net quantity. Sales are counted with the same rules
// as the bill-wise and product-wise profit reports so the figures reconcile:
//   - every non-cancelled sales invoice dated in the period,
//   - line value = qty × unit price × (1 − line discount %), excl. tax,
//   - invoice-level discounts apportioned to lines by sale value,
//   - sales returns and credit notes linked to those invoices reversed.
// No cost or profit figure is exposed, so the report needs only reports.read.

// topSellingLimit is how many items the report lists.
const topSellingLimit = 25

// TopSellingItem is one ranked product.
type TopSellingItem struct {
	Rank            int        `json:"rank"`
	ProductID       *uuid.UUID `json:"product_id,omitempty"` // nil for free-text lines
	ProductName     string     `json:"product_name"`
	SKU             string     `json:"sku"`
	Category        string     `json:"category"`
	Unit            string     `json:"unit"`
	BillCount       int        `json:"bill_count"`
	QuantitySold    float64    `json:"quantity_sold"`    // gross, before returns
	ReturnsQuantity float64    `json:"returns_quantity"` // returned via sales returns / credit notes
	NetQuantity     float64    `json:"net_quantity"`     // sold − returned
	SaleAmount      float64    `json:"sale_amount"`      // after line discounts, excl. tax
	Discount        float64    `json:"discount"`         // apportioned invoice-level discount
	ReturnsAmount   float64    `json:"returns_amount"`   // sale value of returns
	NetAmount       float64    `json:"net_amount"`       // sale − discount − returns
	AvgSellingPrice float64    `json:"avg_selling_price"`
	SharePct        float64    `json:"share_pct"` // of the ranked metric across all items sold
}

// TopSellingItemsReport lists the top items for a period.
type TopSellingItemsReport struct {
	BusinessName string `json:"business_name"`
	Period       string `json:"period"`
	StartDate    string `json:"start_date"`
	EndDate      string `json:"end_date"`
	Label        string `json:"label"`
	By           string `json:"by"` // amount | quantity
	Limit        int    `json:"limit"`

	// Across every item sold in the period, not just the listed ones.
	BillCount   int     `json:"bill_count"`
	ItemCount   int     `json:"item_count"`
	NetQuantity float64 `json:"net_quantity"`
	NetAmount   float64 `json:"net_amount"`

	// Across the listed items only.
	TopNetQuantity float64 `json:"top_net_quantity"`
	TopNetAmount   float64 `json:"top_net_amount"`
	TopSharePct    float64 `json:"top_share_pct"` // listed items' share of the ranked metric

	Items []TopSellingItem `json:"items"`
}

func normalizeTopSellingBy(by string) string {
	if strings.EqualFold(strings.TrimSpace(by), "quantity") || strings.EqualFold(strings.TrimSpace(by), "qty") {
		return "quantity"
	}
	return "amount"
}

func topSellingMetric(it TopSellingItem, by string) float64 {
	if by == "quantity" {
		return it.NetQuantity
	}
	return it.NetAmount
}

// rankTopSellingItems orders items by the chosen metric (ties broken by the
// other metric, then name), drops those with nothing sold net, and numbers them.
func rankTopSellingItems(items []TopSellingItem, by string) []TopSellingItem {
	out := make([]TopSellingItem, 0, len(items))
	for _, it := range items {
		if topSellingMetric(it, by) > 0 {
			out = append(out, it)
		}
	}
	other := "quantity"
	if by == "quantity" {
		other = "amount"
	}
	sort.SliceStable(out, func(i, j int) bool {
		a, b := out[i], out[j]
		if ma, mb := topSellingMetric(a, by), topSellingMetric(b, by); ma != mb {
			return ma > mb
		}
		if oa, ob := topSellingMetric(a, other), topSellingMetric(b, other); oa != ob {
			return oa > ob
		}
		return strings.ToLower(a.ProductName) < strings.ToLower(b.ProductName)
	})
	for i := range out {
		out[i].Rank = i + 1
	}
	return out
}

func loadTopSellingItemsReport(userID uuid.UUID, period, anchor, startDate, endDate, by string) (TopSellingItemsReport, error) {
	by = normalizeTopSellingBy(by)
	sales, err := loadProductProfitReport(userID, productProfitParams{
		period: period, anchor: anchor, startDate: startDate, endDate: endDate, sortKey: "name",
	})
	if err != nil {
		return TopSellingItemsReport{}, err
	}

	report := TopSellingItemsReport{
		Period:    sales.Period,
		StartDate: sales.StartDate,
		EndDate:   sales.EndDate,
		Label:     sales.Label,
		By:        by,
		Limit:     topSellingLimit,
		BillCount: sales.BillCount,
		Items:     []TopSellingItem{},
	}
	var business models.Business
	if err := utils.DB.Where("user_id = ?", userID).First(&business).Error; err == nil {
		report.BusinessName = business.Name
	}

	items := make([]TopSellingItem, 0, len(sales.Products))
	for _, p := range sales.Products {
		it := TopSellingItem{
			ProductID:       p.ProductID,
			ProductName:     p.ProductName,
			BillCount:       p.BillCount,
			QuantitySold:    p.QuantitySold,
			ReturnsQuantity: p.ReturnsQuantity,
			NetQuantity:     round2(p.QuantitySold - p.ReturnsQuantity),
			SaleAmount:      p.SaleAmount,
			Discount:        p.DiscountShare,
			ReturnsAmount:   p.ReturnsAmount,
			NetAmount:       round2(p.SaleAmount - p.DiscountShare - p.ReturnsAmount),
		}
		if it.NetQuantity > 0 {
			it.AvgSellingPrice = round2(it.NetAmount / it.NetQuantity)
		}
		items = append(items, it)
		report.NetQuantity += it.NetQuantity
		report.NetAmount += it.NetAmount
	}
	report.NetQuantity = round2(report.NetQuantity)
	report.NetAmount = round2(report.NetAmount)

	ranked := rankTopSellingItems(items, by)
	report.ItemCount = len(ranked)
	if len(ranked) > topSellingLimit {
		ranked = ranked[:topSellingLimit]
	}

	// SKU, category and unit for the listed products.
	ids := make([]uuid.UUID, 0, len(ranked))
	for _, it := range ranked {
		if it.ProductID != nil {
			ids = append(ids, *it.ProductID)
		}
	}
	meta := map[uuid.UUID]models.Product{}
	if len(ids) > 0 {
		var products []models.Product
		utils.DB.Where("user_id = ? AND id IN ?", userID, ids).
			Select("id", "sku", "category", "unit").Find(&products)
		for _, p := range products {
			meta[p.ID] = p
		}
	}

	total := report.NetAmount
	if by == "quantity" {
		total = report.NetQuantity
	}
	for i := range ranked {
		it := &ranked[i]
		if it.ProductID != nil {
			m := meta[*it.ProductID]
			it.SKU, it.Category, it.Unit = m.SKU, m.Category, m.Unit
		}
		if total > 0 {
			it.SharePct = round2(topSellingMetric(*it, by) / total * 100)
		}
		report.TopNetQuantity += it.NetQuantity
		report.TopNetAmount += it.NetAmount
	}
	report.TopNetQuantity = round2(report.TopNetQuantity)
	report.TopNetAmount = round2(report.TopNetAmount)
	if total > 0 {
		top := report.TopNetAmount
		if by == "quantity" {
			top = report.TopNetQuantity
		}
		report.TopSharePct = round2(top / total * 100)
	}
	report.Items = ranked
	return report, nil
}

func topSellingFromRequest(c *gin.Context) (TopSellingItemsReport, bool) {
	userID := c.MustGet("user_id").(uuid.UUID)
	period, anchor, startDate, endDate := parseProfitLossParams(c)
	report, err := loadTopSellingItemsReport(userID, period, anchor, startDate, endDate, c.Query("by"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return report, false
	}
	return report, true
}

// GetTopSellingItemsReport returns the top 25 items sold in a period, ranked
// by net sale amount (by=amount, default) or net quantity (by=quantity).
func GetTopSellingItemsReport(c *gin.Context) {
	if report, ok := topSellingFromRequest(c); ok {
		c.JSON(http.StatusOK, report)
	}
}

func topSellingTitle(by string) string {
	if by == "quantity" {
		return "Top Selling Items by Quantity"
	}
	return "Top Selling Items by Amount"
}

func topSellingFileName(report TopSellingItemsReport, ext string) string {
	return fmt.Sprintf("top_selling_items_by_%s_%s_%s.%s", report.By, report.StartDate, report.EndDate, ext)
}

func ExportTopSellingItemsReportExcel(c *gin.Context) {
	report, ok := topSellingFromRequest(c)
	if !ok {
		return
	}

	file := xlsx.NewFile()
	sheet, err := file.AddSheet("Top Selling Items")
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create Excel sheet"})
		return
	}
	writeRow := func(cols ...string) {
		row := sheet.AddRow()
		for _, col := range cols {
			row.AddCell().SetValue(col)
		}
	}
	writeNum := func(row *xlsx.Row, v float64) *xlsx.Cell {
		cell := row.AddCell()
		cell.SetFloat(v)
		cell.SetFormat("#,##0.00")
		return cell
	}

	writeRow(topSellingTitle(report.By))
	if report.BusinessName != "" {
		writeRow("Business", report.BusinessName)
	}
	writeRow("Period", report.Label)
	writeRow("Range", report.StartDate+" to "+report.EndDate)
	writeRow("Items sold", fmt.Sprintf("%d", report.ItemCount))
	writeRow("Bills", fmt.Sprintf("%d", report.BillCount))
	for _, s := range []struct {
		label string
		v     float64
	}{
		{"Net sales (INR, all items)", report.NetAmount},
		{"Net quantity (all items)", report.NetQuantity},
		{fmt.Sprintf("Top %d share of %s (%%)", report.Limit, report.By), report.TopSharePct},
	} {
		row := sheet.AddRow()
		row.AddCell().SetValue(s.label)
		writeNum(row, s.v)
	}
	writeRow("")

	header := sheet.AddRow()
	for _, h := range []string{"Rank", "Item", "SKU", "Category", "Unit", "Bills", "Qty Sold", "Qty Returned", "Net Qty",
		"Sale Amount (INR)", "Discount (INR)", "Returns (INR)", "Net Amount (INR)", "Avg Price (INR)", "Share %"} {
		cell := header.AddCell()
		cell.SetValue(h)
		cell.GetStyle().Font.Bold = true
	}
	for _, it := range report.Items {
		row := sheet.AddRow()
		row.AddCell().SetInt(it.Rank)
		row.AddCell().SetValue(it.ProductName)
		row.AddCell().SetValue(it.SKU)
		row.AddCell().SetValue(it.Category)
		row.AddCell().SetValue(it.Unit)
		row.AddCell().SetInt(it.BillCount)
		for _, v := range []float64{it.QuantitySold, it.ReturnsQuantity, it.NetQuantity, it.SaleAmount, it.Discount,
			it.ReturnsAmount, it.NetAmount, it.AvgSellingPrice, it.SharePct} {
			writeNum(row, v)
		}
	}
	totalRow := sheet.AddRow()
	totalRow.AddCell()
	label := totalRow.AddCell()
	label.SetValue(fmt.Sprintf("Total (top %d)", len(report.Items)))
	label.GetStyle().Font.Bold = true
	for i := 0; i < 6; i++ {
		totalRow.AddCell()
	}
	writeNum(totalRow, report.TopNetQuantity).GetStyle().Font.Bold = true
	for i := 0; i < 3; i++ {
		totalRow.AddCell()
	}
	writeNum(totalRow, report.TopNetAmount).GetStyle().Font.Bold = true
	totalRow.AddCell()
	writeNum(totalRow, report.TopSharePct).GetStyle().Font.Bold = true

	writeRow("")
	writeRow("Note", "Non-cancelled sales invoices in the period. Amounts exclude tax, are after line and invoice discounts, and net of sales returns and credit notes against those invoices.")

	c.Header("Content-Type", "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", topSellingFileName(report, "xlsx")))
	if err := file.Write(c.Writer); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to write Excel file"})
	}
}

func buildTopSellingItemsPDF(report TopSellingItemsReport) ([]byte, error) {
	pdf := fpdf.New("L", "mm", "A4", "")
	pdf.SetMargins(12, 16, 12)
	pdf.SetAutoPageBreak(true, 16)
	pdf.AddPage()

	pdf.SetFont("Arial", "B", 18)
	pdf.SetTextColor(37, 99, 235)
	pdf.CellFormat(0, 10, strings.ToUpper(topSellingTitle(report.By)), "", 1, "L", false, 0, "")

	pdf.SetFont("Arial", "", 11)
	pdf.SetTextColor(80, 80, 80)
	if report.BusinessName != "" {
		pdf.CellFormat(0, 6, sanitizePDFText(report.BusinessName), "", 1, "L", false, 0, "")
	}
	if report.Label != "" {
		pdf.CellFormat(0, 6, sanitizePDFText(report.Label), "", 1, "L", false, 0, "")
	}
	pdf.CellFormat(0, 6, "Range: "+report.StartDate+" to "+report.EndDate, "", 1, "L", false, 0, "")
	pdf.CellFormat(0, 6, fmt.Sprintf(
		"Items sold: %d  |  Bills: %d  |  Net sales: %.2f  |  Net qty: %.2f  |  Top %d share: %.2f%%",
		report.ItemCount, report.BillCount, report.NetAmount, report.NetQuantity, report.Limit, report.TopSharePct,
	), "", 1, "L", false, 0, "")
	pdf.Ln(4)

	pageW, _ := pdf.GetPageSize()
	leftM, _, rightM, _ := pdf.GetMargins()
	usable := pageW - leftM - rightM
	cols := []struct {
		title string
		w     float64
		align string
	}{
		{"#", 0.04, "C"}, {"Item", 0.24, "L"}, {"Category", 0.11, "L"}, {"Bills", 0.05, "R"},
		{"Qty Sold", 0.07, "R"}, {"Returned", 0.07, "R"}, {"Net Qty", 0.08, "R"},
		{"Sale Amt", 0.09, "R"}, {"Discount", 0.07, "R"}, {"Net Amount", 0.10, "R"}, {"Share %", 0.08, "R"},
	}

	pdf.SetFillColor(243, 244, 246)
	pdf.SetDrawColor(200, 200, 200)
	pdf.SetFont("Arial", "B", 8)
	pdf.SetTextColor(40, 40, 40)
	for i, col := range cols {
		ln := 0
		if i == len(cols)-1 {
			ln = 1
		}
		pdf.CellFormat(usable*col.w, 8, col.title, "1", ln, col.align, true, 0, "")
	}

	pdf.SetFont("Arial", "", 8)
	pdf.SetFillColor(255, 255, 255)
	for _, it := range report.Items {
		name := it.ProductName
		if it.Unit != "" {
			name += " (" + it.Unit + ")"
		}
		vals := []string{
			fmt.Sprintf("%d", it.Rank),
			sanitizePDFText(truncatePDF(name, 48)),
			sanitizePDFText(truncatePDF(it.Category, 20)),
			fmt.Sprintf("%d", it.BillCount),
			fmt.Sprintf("%.2f", it.QuantitySold),
			fmt.Sprintf("%.2f", it.ReturnsQuantity),
			fmt.Sprintf("%.2f", it.NetQuantity),
			fmt.Sprintf("%.2f", it.SaleAmount),
			fmt.Sprintf("%.2f", it.Discount),
			fmt.Sprintf("%.2f", it.NetAmount),
			fmt.Sprintf("%.2f", it.SharePct),
		}
		for i, col := range cols {
			ln := 0
			if i == len(cols)-1 {
				ln = 1
			}
			pdf.CellFormat(usable*col.w, 6.5, vals[i], "1", ln, col.align, true, 0, "")
		}
	}

	pdf.SetFillColor(243, 244, 246)
	pdf.SetFont("Arial", "B", 8)
	blank := func(from, to int) float64 {
		w := 0.0
		for i := from; i <= to; i++ {
			w += cols[i].w
		}
		return usable * w
	}
	pdf.CellFormat(blank(0, 5), 7, fmt.Sprintf("Total (top %d)", len(report.Items)), "1", 0, "L", true, 0, "")
	pdf.CellFormat(usable*cols[6].w, 7, fmt.Sprintf("%.2f", report.TopNetQuantity), "1", 0, "R", true, 0, "")
	pdf.CellFormat(blank(7, 8), 7, "", "1", 0, "R", true, 0, "")
	pdf.CellFormat(usable*cols[9].w, 7, fmt.Sprintf("%.2f", report.TopNetAmount), "1", 0, "R", true, 0, "")
	pdf.CellFormat(usable*cols[10].w, 7, fmt.Sprintf("%.2f", report.TopSharePct), "1", 1, "R", true, 0, "")

	pdf.Ln(8)
	pdf.SetFont("Arial", "I", 8)
	pdf.SetTextColor(140, 140, 140)
	pdf.MultiCell(0, 4.5, sanitizePDFText("Non-cancelled sales invoices in the period. Amounts exclude tax, are after line and invoice discounts, and net of sales returns and credit notes against those invoices. Share % is of all items sold in the period. Generated from TruERP."), "", "L", false)

	var buf bytes.Buffer
	if err := pdf.Output(&buf); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func ExportTopSellingItemsReportPDF(c *gin.Context) {
	report, ok := topSellingFromRequest(c)
	if !ok {
		return
	}
	pdfBytes, err := buildTopSellingItemsPDF(report)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate PDF"})
		return
	}
	c.Header("Content-Type", "application/pdf")
	c.Header("Content-Disposition", fmt.Sprintf("attachment; filename=\"%s\"", topSellingFileName(report, "pdf")))
	c.Data(http.StatusOK, "application/pdf", pdfBytes)
}
