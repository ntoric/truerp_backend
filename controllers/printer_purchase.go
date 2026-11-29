package controllers

import (
	"fmt"
	"strings"
	"text/template"
	"truerp/models"
	"truerp/utils"

	"github.com/google/uuid"
)

// generatePurchaseBillThermal renders a purchase invoice as a thermal receipt.
func generatePurchaseBillThermal(userID uuid.UUID, billID uuid.UUID, printSize string, storeID *uuid.UUID) (string, int, string) {
	var bill models.PurchaseBill
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, billID).
		Preload("Party").
		Preload("Items").
		First(&bill).Error; err != nil {
		return "", 0, ""
	}

	business := resolveSellerBusiness(userID, storeID)

	printSize = normalizeThermalPrintSize(printSize)
	width := thermalWidthMM(printSize)
	content := renderPurchaseBillThermal(bill, business, printSize)
	return content, width, thermalLogoURL(userID, business, printSize)
}

func renderPurchaseBillThermal(bill models.PurchaseBill, business models.Business, printSize string) string {
	printSize = normalizeThermalPrintSize(printSize)
	data := preparePurchaseBillData(bill, business, printSize)

	tmplStr := templateNarrow
	if isWideThermal(printSize) {
		tmplStr = templateWide
	}
	tmpl, err := template.New("thermal").Parse(tmplStr)
	if err != nil {
		return ""
	}
	var builder strings.Builder
	if err := tmpl.Execute(&builder, data); err != nil {
		return ""
	}
	return strings.TrimRight(builder.String(), "\n") + "\n"
}

func preparePurchaseBillData(bill models.PurchaseBill, business models.Business, printSize string) InvoiceTemplateData {
	cols := thermalCols(printSize)
	wide := isWideThermal(printSize)
	sepStrong := thermalSep(cols, '=')
	sepWeak := thermalSep(cols, '-')

	header := buildThermalBusinessHeader(business, cols, "PURCHASE INVOICE")

	docInfo := formatLabelValue("Bill No.", bill.BillNumber, cols)
	docInfo += "\n" + formatLabelValue("Date", bill.BillDate.Format("02-01-2006"), cols)
	if bill.DueDate != nil {
		docInfo += "\n" + formatLabelValue("Due", bill.DueDate.Format("02-01-2006"), cols)
	}

	partyInfo := "Supplier: " + truncateString(bill.Party.Name, cols-10)
	if bill.Party.Address != "" {
		for _, line := range wrapThermalText(bill.Party.Address, cols) {
			partyInfo += "\n" + line
		}
	}
	if bill.Party.Phone != "" {
		partyInfo += "\n" + truncateString("Ph: "+bill.Party.Phone, cols)
	}
	if bill.Party.GSTIN != "" {
		partyInfo += "\n" + truncateString("GSTIN: "+bill.Party.GSTIN, cols)
	}

	items := make([]ItemTemplateData, len(bill.Items))
	maxDescLen := thermalDescLen(printSize)
	for i, item := range bill.Items {
		qty := formatThermalQuantity(item.Quantity, item.Unit)
		rate := fmt.Sprintf("%.2f", item.UnitPrice)
		total := fmt.Sprintf("%.2f", item.Total)
		entry := ItemTemplateData{
			Description: truncateString(item.Description, maxDescLen),
			Qty:         qty,
			Rate:        rate,
			Total:       total,
		}
		if wide {
			entry.ItemLine = formatWideItemLine(item.Description, qty, rate, total, cols)
		} else {
			entry.ItemLine = formatStackedItemLine(qty, rate, total, cols)
		}
		items[i] = entry
	}

	itemsHeader := ""
	if wide {
		itemsHeader = formatWideItemsHeader(cols)
	}

	var totalLines []string
	totalLines = append(totalLines, formatLabelValue("Sub Total", fmt.Sprintf("%.2f", bill.SubTotal), cols))
	if bill.InvoiceDiscount > 0 {
		totalLines = append(totalLines, formatLabelValue("Inv Disc", fmt.Sprintf("-%.2f", bill.InvoiceDiscount), cols))
	}
	if bill.TaxTotal > 0 {
		totalLines = append(totalLines, formatLabelValue("Tax", fmt.Sprintf("%.2f", bill.TaxTotal), cols))
	}
	for _, charge := range additionalChargeRows(bill.AdditionalChargeItems, bill.AdditionalCharges) {
		totalLines = append(totalLines, formatLabelValue(truncateString(charge.Label, 12), fmt.Sprintf("%.2f", charge.Amount), cols))
	}
	totalLines = append(totalLines, sepWeak)
	totalLines = append(totalLines, formatLabelValue("TOTAL", fmt.Sprintf("%.2f", bill.TotalAmount), cols))
	attachPurchaseBillPaymentSplits(utils.DB, &bill)
	if label := formatPaymentSplitsLabel(bill.PaymentSplits, bill.PaymentMode); label != "" {
		totalLines = append(totalLines, formatLabelValue("Payment", label, cols))
	}
	if bill.PaidAmount > 0 {
		totalLines = append(totalLines, formatLabelValue("Paid", fmt.Sprintf("%.2f", bill.PaidAmount), cols))
	}
	if bill.BalanceDue > 0.009 {
		totalLines = append(totalLines, formatLabelValue("Balance", fmt.Sprintf("%.2f", bill.BalanceDue), cols))
	}
	totals := strings.Join(totalLines, "\n")

	taxDetails := ""
	if wide && strings.TrimSpace(bill.Notes) != "" {
		taxDetails = strings.Join(wrapThermalText("Notes: "+bill.Notes, cols), "\n")
	}

	footer := formatLabelValue("Status", strings.ToUpper(bill.Status), cols)
	terms := strings.Join(wrapThermalText("Purchase record", cols), "\n")

	return InvoiceTemplateData{
		Header:       header,
		SepStrong:    sepStrong,
		SepWeak:      sepWeak,
		DocumentInfo: docInfo,
		PartyInfo:    partyInfo,
		Items:        items,
		ItemsHeader:  itemsHeader,
		Totals:       totals,
		TaxDetails:   taxDetails,
		Footer:       footer,
		Terms:        terms,
	}
}
