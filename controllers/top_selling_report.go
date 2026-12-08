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
//   - amount:   net sale amount,
//   - quantity: net quantity sold,
//   - unit:     net quantity within each unit of measure (pcs, kg, ltr, …),
//     so items are only compared with items counted the same way.
//
// Sales are counted with the same rules as the bill-wise and product-wise
// profit reports so the figures reconcile:
//   - every non-cancelled sales invoice dated in the period,
//   - line value = qty × unit price × (1 − line discount %), excl. tax,
//   - invoice-level discounts apportioned to lines by sale value,
//   - sales returns and credit notes linked to those invoices reversed.
//
// No cost or profit figure is exposed, so the report needs only reports.read.

// topSellingLimit is how many items the report lists (per unit when by=unit).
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
	SharePct        float64    `json:"share_pct"` // of the ranked metric across all items sold (in the unit, when by=unit)
}

// TopSellingUnitGroup is the top items sold in one unit of measure.
type TopSellingUnitGroup struct {
	Unit           string           `json:"unit"` // "" for items without a unit
	ItemCount      int              `json:"item_count"`
	NetQuantity    float64          `json:"net_quantity"`
	NetAmount      float64          `json:"net_amount"`
	AmountSharePct float64          `json:"amount_share_pct"` // of net sales across all units
	TopNetQuantity float64          `json:"top_net_quantity"`
	TopNetAmount   float64          `json:"top_net_amount"`
	TopSharePct    float64          `json:"top_share_pct"` // listed items' share of the unit's net quantity
	Items          []TopSellingItem `json:"items"`
}

// TopSellingItemsReport lists the top items for a period.
type TopSellingItemsReport struct {
	BusinessName string `json:"business_name"`
	Period       string `json:"period"`
	StartDate    string `json:"start_date"`
	EndDate      string `json:"end_date"`
	Label        string `json:"label"`
	By           string `json:"by"` // amount | quantity | unit
	Limit        int    `json:"limit"`

	// Across every item sold in the period, not just the listed ones.
	BillCount   int     `json:"bill_count"`
	ItemCount   int     `json:"item_count"`
	NetQuantity float64 `json:"net_quantity"`
	NetAmount   float64 `json:"net_amount"`

	// Across the listed items only (by=amount|quantity).
	TopNetQuantity float64 `json:"top_net_quantity"`
	TopNetAmount   float64 `json:"top_net_amount"`
	TopSharePct    float64 `json:"top_share_pct"` // listed items' share of the ranked metric

	Items []TopSellingItem `json:"items"`
	// One entry per unit of measure, by net sales (by=unit).
	Groups []TopSellingUnitGroup `json:"groups"`
}

func normalizeTopSellingBy(by string) string {
	switch strings.ToLower(strings.TrimSpace(by)) {
	case "quantity", "qty":
		return "quantity"
	case "unit", "units":
		return "unit"
	}
	return "amount"
}

// topSellingMetric is what items are ranked on: amount for by=amount, net
// quantity otherwise (by=unit ranks on quantity within a unit).
func topSellingMetric(it TopSellingItem, by string) float64 {
	if by == "amount" {
		return it.NetAmount
	}
	return it.NetQuantity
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
	other := "amount"
	if by == "amount" {
		other = "quantity"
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

// topSellingList ranks items, keeps the top topSellingLimit and sets each
// one's share of total. It returns the list and its qty / amount / share.
func topSellingList(items []TopSellingItem, by string, total float64) (list []TopSellingItem, ranked int, topQty, topAmt, topShare float64) {
	list = rankTopSellingItems(items, by)
	ranked = len(list)
	if len(list) > topSellingLimit {
		list = list[:topSellingLimit]
	}
	for i := range list {
		if total > 0 {
			list[i].SharePct = round2(topSellingMetric(list[i], by) / total * 100)
		}
		topQty += list[i].NetQuantity
		topAmt += list[i].NetAmount
	}
	topQty, topAmt = round2(topQty), round2(topAmt)
	if total > 0 {
		top := topAmt
		if by != "amount" {
			top = topQty
		}
		topShare = round2(top / total * 100)
	}
	return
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
		Groups:    []TopSellingUnitGroup{},
	}
	var business models.Business
	if err := utils.DB.Where("user_id = ?", userID).First(&business).Error; err == nil {
		report.BusinessName = business.Name
	}

	// SKU, category and unit of every product sold.
	ids := make([]uuid.UUID, 0, len(sales.Products))
	for _, p := range sales.Products {
		if p.ProductID != nil {
			ids = append(ids, *p.ProductID)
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
		if p.ProductID != nil {
			m := meta[*p.ProductID]
			it.SKU, it.Category, it.Unit = m.SKU, m.Category, strings.TrimSpace(m.Unit)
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

	if by != "unit" {
		total := report.NetAmount
		if by == "quantity" {
			total = report.NetQuantity
		}
		report.Items, report.ItemCount, report.TopNetQuantity, report.TopNetAmount, report.TopSharePct =
			topSellingList(items, by, total)
		return report, nil
	}

	// by=unit: one top list per unit of measure, units matched case-insensitively.
	byUnit := map[string][]TopSellingItem{}
	label := map[string]string{}
	for _, it := range items {
		k := strings.ToLower(it.Unit)
		if _, ok := label[k]; !ok {
			label[k] = it.Unit
		}
		byUnit[k] = append(byUnit[k], it)
	}
	for k, unitItems := range byUnit {
		g := TopSellingUnitGroup{Unit: label[k]}
		for _, it := range unitItems {
			g.NetQuantity += it.NetQuantity
			g.NetAmount += it.NetAmount
		}
		g.NetQuantity, g.NetAmount = round2(g.NetQuantity), round2(g.NetAmount)
		g.Items, g.ItemCount, g.TopNetQuantity, g.TopNetAmount, g.TopSharePct =
			topSellingList(unitItems, by, g.NetQuantity)
		if g.ItemCount == 0 {
			continue
		}
		for i := range g.Items {
			g.Items[i].Unit = g.Unit
		}
		if report.NetAmount > 0 {
			g.AmountSharePct = round2(g.NetAmount / report.NetAmount * 100)
		}
		report.ItemCount += g.ItemCount
		report.Groups = append(report.Groups, g)
	}
	sort.SliceStable(report.Groups, func(i, j int) bool {
		a, b := report.Groups[i], report.Groups[j]
		if a.NetAmount != b.NetAmount {
			return a.NetAmount > b.NetAmount
		}
		return strings.ToLower(a.Unit) < strings.ToLower(b.Unit)
	})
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
// by net sale amount (by=amount, default), net quantity (by=quantity), or net
// quantity within each unit of measure (by=unit, top 25 per unit).
func GetTopSellingItemsReport(c *gin.Context) {
	if report, ok := topSellingFromRequest(c); ok {
		c.JSON(http.StatusOK, report)
	}
}

func topSellingTitle(by string) string {
	switch by {
	case "quantity":
		return "Top Selling Items by Quantity"
	case "unit":
		return "Top Selling Items by Unit"
	}
	return "Top Selling Items by Amount"
}

func topSellingUnitLabel(unit string) string {
	if unit == "" {
		return "No unit"
	}
	return unit
}

func topSellingFileName(report TopSellingItemsReport, ext string) string {
	return fmt.Sprintf("top_selling_items_by_%s_%s_%s.%s", report.By, report.StartDate, report.EndDate, ext)
}

const topSellingNote = "Non-cancelled sales invoices in the period. Amounts exclude tax, are after line and invoice discounts, and net of sales returns and credit notes against those invoices."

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
	writeLabelled := func(label string, v float64) {
		row := sheet.AddRow()
		row.AddCell().SetValue(label)
		writeNum(row, v)
	}
	writeTable := func(items []TopSellingItem, topQty, topAmt, topShare float64) {
		header := sheet.AddRow()
		for _, h := range []string{"Rank", "Item", "SKU", "Category", "Unit", "Bills", "Qty Sold", "Qty Returned", "Net Qty",
			"Sale Amount (INR)", "Discount (INR)", "Returns (INR)", "Net Amount (INR)", "Avg Price (INR)", "Share %"} {
			cell := header.AddCell()
			cell.SetValue(h)
			cell.GetStyle().Font.Bold = true
		}
		for _, it := range items {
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
		label.SetValue(fmt.Sprintf("Total (top %d)", len(items)))
		label.GetStyle().Font.Bold = true
		for i := 0; i < 6; i++ {
			totalRow.AddCell()
		}
		writeNum(totalRow, topQty).GetStyle().Font.Bold = true
		for i := 0; i < 3; i++ {
			totalRow.AddCell()
		}
		writeNum(totalRow, topAmt).GetStyle().Font.Bold = true
		totalRow.AddCell()
		writeNum(totalRow, topShare).GetStyle().Font.Bold = true
	}

	writeRow(topSellingTitle(report.By))
	if report.BusinessName != "" {
		writeRow("Business", report.BusinessName)
	}
	writeRow("Period", report.Label)
	writeRow("Range", report.StartDate+" to "+report.EndDate)
	writeRow("Items sold", fmt.Sprintf("%d", report.ItemCount))
	writeRow("Bills", fmt.Sprintf("%d", report.BillCount))
	writeLabelled("Net sales (INR, all items)", report.NetAmount)

	if report.By == "unit" {
		writeRow("Units", fmt.Sprintf("%d", len(report.Groups)))
		for _, g := range report.Groups {
			writeRow("")
			title := sheet.AddRow().AddCell()
			title.SetValue(fmt.Sprintf("Unit: %s", topSellingUnitLabel(g.Unit)))
			title.GetStyle().Font.Bold = true
			writeRow("Items sold", fmt.Sprintf("%d", g.ItemCount))
			writeLabelled("Net quantity", g.NetQuantity)
			writeLabelled("Net sales (INR)", g.NetAmount)
			writeLabelled("Share of net sales (%)", g.AmountSharePct)
			writeTable(g.Items, g.TopNetQuantity, g.TopNetAmount, g.TopSharePct)
		}
	} else {
		writeLabelled("Net quantity (all items)", report.NetQuantity)
		writeLabelled(fmt.Sprintf("Top %d share of %s (%%)", report.Limit, report.By), report.TopSharePct)
		writeRow("")
		writeTable(report.Items, report.TopNetQuantity, report.TopNetAmount, report.TopSharePct)
	}

	writeRow("")
	writeRow("Note", topSellingNote)
	if report.By == "unit" {
		writeRow("Note", "Items are ranked by net quantity within their unit; share % is of the unit's net quantity.")
	}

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
	if report.By == "unit" {
		pdf.CellFormat(0, 6, fmt.Sprintf("Items sold: %d  |  Bills: %d  |  Net sales: %.2f  |  Units: %d",
			report.ItemCount, report.BillCount, report.NetAmount, len(report.Groups)), "", 1, "L", false, 0, "")
	} else {
		pdf.CellFormat(0, 6, fmt.Sprintf(
			"Items sold: %d  |  Bills: %d  |  Net sales: %.2f  |  Net qty: %.2f  |  Top %d share: %.2f%%",
			report.ItemCount, report.BillCount, report.NetAmount, report.NetQuantity, report.Limit, report.TopSharePct,
		), "", 1, "L", false, 0, "")
	}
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
	span := func(from, to int) float64 {
		w := 0.0
		for i := from; i <= to; i++ {
			w += cols[i].w
		}
		return usable * w
	}

	drawTable := func(items []TopSellingItem, topQty, topAmt, topShare float64) {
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
		for _, it := range items {
			name := it.ProductName
			if it.Unit != "" && report.By != "unit" {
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
		pdf.CellFormat(span(0, 5), 7, fmt.Sprintf("Total (top %d)", len(items)), "1", 0, "L", true, 0, "")
		pdf.CellFormat(usable*cols[6].w, 7, fmt.Sprintf("%.2f", topQty), "1", 0, "R", true, 0, "")
		pdf.CellFormat(span(7, 8), 7, "", "1", 0, "R", true, 0, "")
		pdf.CellFormat(usable*cols[9].w, 7, fmt.Sprintf("%.2f", topAmt), "1", 0, "R", true, 0, "")
		pdf.CellFormat(usable*cols[10].w, 7, fmt.Sprintf("%.2f", topShare), "1", 1, "R", true, 0, "")
	}

	if report.By == "unit" {
		for i, g := range report.Groups {
			if i > 0 {
				pdf.Ln(6)
			}
			pdf.SetFont("Arial", "B", 11)
			pdf.SetTextColor(37, 99, 235)
			pdf.CellFormat(0, 7, sanitizePDFText(fmt.Sprintf("Unit: %s", topSellingUnitLabel(g.Unit))), "", 1, "L", false, 0, "")
			pdf.SetFont("Arial", "", 9)
			pdf.SetTextColor(80, 80, 80)
			pdf.CellFormat(0, 5, fmt.Sprintf("Items sold: %d  |  Net qty: %.2f  |  Net sales: %.2f (%.2f%% of sales)",
				g.ItemCount, g.NetQuantity, g.NetAmount, g.AmountSharePct), "", 1, "L", false, 0, "")
			pdf.Ln(1)
			drawTable(g.Items, g.TopNetQuantity, g.TopNetAmount, g.TopSharePct)
		}
	} else {
		drawTable(report.Items, report.TopNetQuantity, report.TopNetAmount, report.TopSharePct)
	}

	note := topSellingNote + " Share % is of all items sold in the period."
	if report.By == "unit" {
		note = topSellingNote + " Items are ranked by net quantity within their unit; share % is of the unit's net quantity."
	}
	pdf.Ln(8)
	pdf.SetFont("Arial", "I", 8)
	pdf.SetTextColor(140, 140, 140)
	pdf.MultiCell(0, 4.5, sanitizePDFText(note+" Generated from TruERP."), "", "L", false)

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
