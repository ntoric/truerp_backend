package controllers

import (
	"net/http"
	"strings"
	"time"
	"truerp/models"
	"truerp/tax"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Statuses that never count toward tax: drafts were never issued and
// cancelled documents were withdrawn.
var nonTaxableStatuses = []string{"draft", "cancelled"}

// taxPeriod parses from/to (YYYY-MM-DD, inclusive) or period (YYYY-MM);
// the default is the current calendar month. end is exclusive.
func taxPeriod(c *gin.Context) (time.Time, time.Time, string) {
	now := time.Now()
	start := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	end := start.AddDate(0, 1, 0)
	if p := strings.TrimSpace(c.Query("period")); p != "" {
		if t, err := time.Parse("2006-01", p); err == nil {
			start, end = t, t.AddDate(0, 1, 0)
		}
	}
	if f, err := time.Parse("2006-01-02", c.Query("from")); err == nil {
		start = f
	}
	if t, err := time.Parse("2006-01-02", c.Query("to")); err == nil {
		end = t.AddDate(0, 0, 1)
	}
	if !end.After(start) {
		return start, end, "to must not be before from"
	}
	return start, end, ""
}

// SQL fragment for a sales line's taxable value: line total minus its tax
// (tax_amount on new rows, CGST+SGST+IGST on legacy rows) and cess.
const itemTaxableSQL = "(invoice_items.total - invoice_items.cess_amount - CASE WHEN invoice_items.tax_amount > 0 THEN invoice_items.tax_amount ELSE invoice_items.cgst + invoice_items.sgst + invoice_items.igst END)"

// purchase line taxable value before tax.
const purchaseTaxableSQL = "(purchase_bill_items.quantity * purchase_bill_items.unit_price * (1 - purchase_bill_items.discount / 100))"

// ---------------------------------------------------------------------------
// VAT return (UAE FTA VAT-201 layout; other GCC countries get the same boxes
// as a generic summary until their own forms are added).
// ---------------------------------------------------------------------------

type VATReturnBox struct {
	Box        string  `json:"box"`
	Label      string  `json:"label"`
	Amount     float64 `json:"amount"`
	VAT        float64 `json:"vat"`
	Adjustment float64 `json:"adjustment"`
}

type VATReturn struct {
	Country        string         `json:"country"`
	Form           string         `json:"form"`
	Currency       string         `json:"currency"`
	VATNumber      string         `json:"vat_number"`
	From           string         `json:"from"`
	To             string         `json:"to"`
	Sales          []VATReturnBox `json:"sales"`
	Expenses       []VATReturnBox `json:"expenses"`
	DueTax         float64        `json:"due_tax"`         // box 12
	RecoverableTax float64        `json:"recoverable_tax"` // box 13
	Payable        float64        `json:"payable"`         // box 14 (negative = refundable)
	Notes          []string       `json:"notes"`
}

type vatSalesAgg struct {
	Region   string  `gorm:"column:region"`
	Category string  `gorm:"column:category"`
	Taxable  float64 `gorm:"column:taxable"`
	VAT      float64 `gorm:"column:vat"`
}

// computeVATReturn builds the VAT return for [start, end).
func computeVATReturn(userID uuid.UUID, s models.TaxSettings, start, end time.Time) VATReturn {
	profile, _ := tax.ProfileFor(s.Country)
	dec := tax.CurrencyDecimals(profile.Currency)
	r := VATReturn{
		Country: s.Country, Form: profile.ReturnForm, Currency: profile.Currency, VATNumber: s.VATNumber,
		From: start.Format("2006-01-02"), To: end.AddDate(0, 0, -1).Format("2006-01-02"),
	}
	if r.Form == "" {
		r.Form = "VAT summary"
	}

	// --- outward supplies, by region and category -------------------------
	var sales []vatSalesAgg
	utils.DB.Table("invoice_items").
		Select("invoices.place_of_supply AS region, invoice_items.tax_category AS category, SUM("+itemTaxableSQL+") AS taxable, SUM(invoice_items.tax_amount) AS vat").
		Joins("JOIN invoices ON invoices.id = invoice_items.invoice_id").
		Where("invoices.user_id = ? AND invoices.tax_regime = ? AND invoices.date >= ? AND invoices.date < ? AND invoices.status NOT IN ? AND invoices.deleted_at IS NULL",
			userID, string(tax.RegimeVAT), start, end, nonTaxableStatuses).
		Group("invoices.place_of_supply, invoice_items.tax_category").
		Scan(&sales)

	// Additional charges are standard-rated: their VAT is the invoice tax not
	// carried by any line.
	var charges []struct {
		Region  string  `gorm:"column:region"`
		Amount  float64 `gorm:"column:amount"`
		VAT     float64 `gorm:"column:vat"`
		LineVAT float64 `gorm:"column:line_vat"`
	}
	utils.DB.Table("invoices").
		Select("invoices.place_of_supply AS region, SUM(invoices.additional_charges) AS amount, SUM(invoices.tax_total) AS vat, SUM((SELECT COALESCE(SUM(ii.tax_amount),0) FROM invoice_items ii WHERE ii.invoice_id = invoices.id)) AS line_vat").
		Where("invoices.user_id = ? AND invoices.tax_regime = ? AND invoices.date >= ? AND invoices.date < ? AND invoices.status NOT IN ? AND invoices.deleted_at IS NULL AND invoices.additional_charges > 0",
			userID, string(tax.RegimeVAT), start, end, nonTaxableStatuses).
		Group("invoices.place_of_supply").
		Scan(&charges)

	// Sales returns reduce the box of the original supply.
	var returns []vatSalesAgg
	utils.DB.Table("sales_return_items").
		Select("invoices.place_of_supply AS region, invoice_items.tax_category AS category, SUM(sales_return_items.quantity * sales_return_items.unit_price) AS taxable, SUM(sales_return_items.total - sales_return_items.quantity * sales_return_items.unit_price) AS vat").
		Joins("JOIN sales_returns ON sales_returns.id = sales_return_items.return_id").
		Joins("JOIN invoices ON invoices.id = sales_returns.invoice_id").
		Joins("LEFT JOIN invoice_items ON invoice_items.id = sales_return_items.invoice_item_id").
		Where("sales_returns.user_id = ? AND invoices.tax_regime = ? AND sales_returns.date >= ? AND sales_returns.date < ? AND sales_returns.status = ? AND sales_returns.deleted_at IS NULL",
			userID, string(tax.RegimeVAT), start, end, "processed").
		Group("invoices.place_of_supply, invoice_items.tax_category").
		Scan(&returns)

	type amt struct{ amount, vat, adj, adjVAT float64 }
	byRegion := map[string]*amt{}
	region := func(code string) *amt {
		code = strings.ToUpper(strings.TrimSpace(code))
		if len(profile.Regions) > 0 && !profile.HasRegion(code) {
			code = strings.ToUpper(s.Region) // unknown place of supply: establishment
		}
		if byRegion[code] == nil {
			byRegion[code] = &amt{}
		}
		return byRegion[code]
	}
	var zero, exempt amt
	for _, row := range sales {
		switch tax.NormalizeCategory(row.Category) {
		case tax.CategoryZeroRated:
			zero.amount += row.Taxable
		case tax.CategoryExempt:
			exempt.amount += row.Taxable
		case tax.CategoryOutOfScope:
			// outside the scope of VAT: not reported
		default:
			a := region(row.Region)
			a.amount += row.Taxable
			a.vat += row.VAT
		}
	}
	for _, ch := range charges {
		a := region(ch.Region)
		chargeVAT := ch.VAT - ch.LineVAT
		if chargeVAT > 0 {
			a.amount += ch.Amount
			a.vat += chargeVAT
		}
	}
	for _, row := range returns {
		switch tax.NormalizeCategory(row.Category) {
		case tax.CategoryZeroRated:
			zero.adj -= row.Taxable
		case tax.CategoryExempt:
			exempt.adj -= row.Taxable
		case tax.CategoryOutOfScope:
		default:
			a := region(row.Region)
			a.adj -= row.Taxable
			a.adjVAT -= row.VAT
		}
	}

	var totalAmount, totalVAT, totalAdj float64
	addSales := func(box, label string, a amt) {
		b := VATReturnBox{Box: box, Label: label,
			Amount: tax.RoundTo(a.amount+a.adj, dec), VAT: tax.RoundTo(a.vat+a.adjVAT, dec), Adjustment: tax.RoundTo(a.adjVAT, dec)}
		r.Sales = append(r.Sales, b)
		totalAmount += b.Amount
		totalVAT += b.VAT
		totalAdj += b.Adjustment
	}
	if len(profile.Regions) > 0 {
		for i, reg := range profile.Regions {
			a := amt{}
			if p := byRegion[reg.Code]; p != nil {
				a = *p
			}
			addSales("1"+string(rune('a'+i)), "Standard rated supplies in "+reg.Name, a)
		}
	} else {
		a := amt{}
		for _, p := range byRegion {
			a.amount += p.amount
			a.vat += p.vat
			a.adj += p.adj
			a.adjVAT += p.adjVAT
		}
		addSales("1", "Standard rated supplies", a)
	}
	addSales("2", "Tax refunds provided to tourists", amt{})

	// --- inward supplies ----------------------------------------------------
	type purchaseAgg struct {
		Reverse  bool    `gorm:"column:reverse"`
		Category string  `gorm:"column:category"`
		Taxable  float64 `gorm:"column:taxable"`
		VAT      float64 `gorm:"column:vat"`
		RCVAT    float64 `gorm:"column:rc_vat"`
	}
	var purchases []purchaseAgg
	utils.DB.Table("purchase_bill_items").
		Select("purchase_bills.reverse_charge AS reverse, purchase_bill_items.tax_category AS category, SUM("+purchaseTaxableSQL+") AS taxable, SUM(purchase_bill_items.tax_amount) AS vat, SUM("+purchaseTaxableSQL+" * purchase_bill_items.tax_rate / 100) AS rc_vat").
		Joins("JOIN purchase_bills ON purchase_bills.id = purchase_bill_items.bill_id").
		Where("purchase_bills.user_id = ? AND purchase_bills.tax_regime = ? AND purchase_bills.bill_date >= ? AND purchase_bills.bill_date < ? AND purchase_bills.status NOT IN ? AND purchase_bills.deleted_at IS NULL",
			userID, string(tax.RegimeVAT), start, end, nonTaxableStatuses).
		Group("purchase_bills.reverse_charge, purchase_bill_items.tax_category").
		Scan(&purchases)

	var purchaseReturns struct {
		Taxable float64 `gorm:"column:taxable"`
		VAT     float64 `gorm:"column:vat"`
	}
	utils.DB.Table("purchase_return_items").
		Select("SUM(purchase_return_items.quantity * purchase_return_items.unit_price) AS taxable, SUM(purchase_return_items.total - purchase_return_items.quantity * purchase_return_items.unit_price) AS vat").
		Joins("JOIN purchase_returns ON purchase_returns.id = purchase_return_items.return_id").
		Joins("JOIN purchase_bills ON purchase_bills.id = purchase_returns.purchase_bill_id").
		Where("purchase_returns.user_id = ? AND purchase_bills.tax_regime = ? AND purchase_bills.reverse_charge = ? AND purchase_returns.date >= ? AND purchase_returns.date < ? AND purchase_returns.status = ? AND purchase_returns.deleted_at IS NULL AND purchase_return_items.tax_rate > 0",
			userID, string(tax.RegimeVAT), false, start, end, "processed").
		Scan(&purchaseReturns)

	var stdAmount, stdVAT, rcAmount, rcVAT float64
	for _, p := range purchases {
		cat := tax.NormalizeCategory(p.Category)
		if cat == tax.CategoryZeroRated || cat == tax.CategoryExempt || cat == tax.CategoryOutOfScope {
			continue
		}
		if p.Reverse {
			rcAmount += p.Taxable
			rcVAT += p.RCVAT
		} else {
			stdAmount += p.Taxable
			stdVAT += p.VAT
		}
	}
	stdAmount -= purchaseReturns.Taxable
	stdVAT -= purchaseReturns.VAT

	rc := VATReturnBox{Box: "3", Label: "Supplies subject to the reverse charge provisions", Amount: tax.RoundTo(rcAmount, dec), VAT: tax.RoundTo(rcVAT, dec)}
	r.Sales = append(r.Sales, rc)
	totalAmount += rc.Amount
	totalVAT += rc.VAT
	addSales("4", "Zero rated supplies", amt{amount: zero.amount, adj: zero.adj})
	addSales("5", "Supplies of goods and services which are exempt", amt{amount: exempt.amount, adj: exempt.adj})
	addSales("6", "Goods imported into the "+profile.Name, amt{})
	addSales("7", "Adjustments to goods imported", amt{})
	r.Sales = append(r.Sales, VATReturnBox{Box: "8", Label: "Totals", Amount: tax.RoundTo(totalAmount, dec), VAT: tax.RoundTo(totalVAT, dec), Adjustment: tax.RoundTo(totalAdj, dec)})

	b9 := VATReturnBox{Box: "9", Label: "Standard rated expenses", Amount: tax.RoundTo(stdAmount, dec), VAT: tax.RoundTo(stdVAT, dec), Adjustment: tax.RoundTo(-purchaseReturns.VAT, dec)}
	b10 := VATReturnBox{Box: "10", Label: "Supplies subject to the reverse charge provisions", Amount: rc.Amount, VAT: rc.VAT}
	r.Expenses = []VATReturnBox{b9, b10, {Box: "11", Label: "Totals", Amount: tax.RoundTo(b9.Amount+b10.Amount, dec), VAT: tax.RoundTo(b9.VAT+b10.VAT, dec), Adjustment: b9.Adjustment}}

	r.DueTax = tax.RoundTo(totalVAT, dec)
	r.RecoverableTax = tax.RoundTo(b9.VAT+b10.VAT, dec)
	r.Payable = tax.RoundTo(r.DueTax-r.RecoverableTax, dec)
	r.Notes = []string{
		"Only documents issued while VAT was enabled are included; drafts and cancelled documents are excluded.",
		"Reverse-charge purchases are reported in boxes 3 and 10. Move imported goods to box 6 when filing if they were customs-cleared imports.",
		"Tourist refunds (box 2) and import adjustments (box 7) are not tracked and are reported as zero.",
	}
	return r
}

// GetVATReturn returns the VAT return for a period.
func GetVATReturn(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	s := loadTaxSettings(userID)
	if tax.ParseRegime(s.Regime) != tax.RegimeVAT && c.Query("force") != "true" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "VAT is not enabled for this business. Enable it in Tax settings."})
		return
	}
	start, end, msg := taxPeriod(c)
	if msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, computeVATReturn(userID, s, start, end))
}

// ---------------------------------------------------------------------------
// Regime-agnostic tax summary: output tax − input tax = net payable.
// ---------------------------------------------------------------------------

type TaxSummary struct {
	Regime   string  `json:"regime"`
	Label    string  `json:"label"`
	Currency string  `json:"currency"`
	From     string  `json:"from"`
	To       string  `json:"to"`
	Taxable  float64 `json:"taxable_sales"`
	Output   float64 `json:"output_tax"`
	// Components break output tax down (CGST/SGST/IGST/Cess or VAT).
	Components     map[string]float64 `json:"components"`
	SalesReturns   float64            `json:"sales_returns_tax"`
	Purchases      float64            `json:"taxable_purchases"`
	Input          float64            `json:"input_tax"`
	PurchaseReturn float64            `json:"purchase_returns_tax"`
	ReverseCharge  float64            `json:"reverse_charge_tax"`
	// Composition: liability on turnover at the composition rate; no ITC.
	CompositionRate float64  `json:"composition_rate,omitempty"`
	CompositionTax  float64  `json:"composition_tax,omitempty"`
	NetPayable      float64  `json:"net_payable"`
	Notes           []string `json:"notes,omitempty"`
}

// GetTaxSummary summarises tax for a period under the business's regime.
func GetTaxSummary(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	start, end, msg := taxPeriod(c)
	if msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	c.JSON(http.StatusOK, computeTaxSummary(userID, loadTaxSettings(userID), start, end))
}

func computeTaxSummary(userID uuid.UUID, s models.TaxSettings, start, end time.Time) TaxSummary {
	regime := tax.ParseRegime(s.Regime)
	out := TaxSummary{
		Regime: string(regime), Currency: tax.CurrencyFor(regime, s.Country),
		From: start.Format("2006-01-02"), To: end.AddDate(0, 0, -1).Format("2006-01-02"),
		Components: map[string]float64{},
	}

	switch regime {
	case tax.RegimeVAT:
		vr := computeVATReturn(userID, s, start, end)
		p, _ := tax.ProfileFor(s.Country)
		out.Label = p.TaxLabel
		for _, b := range vr.Sales {
			if b.Box == "8" {
				out.Taxable = b.Amount
				out.Output = b.VAT
				out.SalesReturns = -b.Adjustment
			}
			if b.Box == "3" {
				out.ReverseCharge = b.VAT
			}
		}
		for _, b := range vr.Expenses {
			if b.Box == "11" {
				out.Purchases = b.Amount
				out.Input = b.VAT
				out.PurchaseReturn = -b.Adjustment
			}
		}
		out.Components["VAT"] = out.Output
		out.NetPayable = vr.Payable
		return out

	case tax.RegimeNone:
		out.Label = "Tax"
		out.Notes = []string{"Tax is not enabled: sales are billed tax-free. Enable GST or VAT in Tax settings."}
		return out
	}

	// GST
	out.Label = "GST"
	var sales struct {
		Taxable  float64 `gorm:"column:taxable"`
		CGST     float64 `gorm:"column:cgst"`
		SGST     float64 `gorm:"column:sgst"`
		IGST     float64 `gorm:"column:igst"`
		Cess     float64 `gorm:"column:cess"`
	}
	utils.DB.Model(&models.Invoice{}).
		Select("COALESCE(SUM(sub_total - discount_total),0) AS taxable, COALESCE(SUM(cgst_total),0) AS cgst, COALESCE(SUM(sgst_total),0) AS sgst, COALESCE(SUM(igst_total),0) AS igst, COALESCE(SUM(cess_total),0) AS cess").
		Where("user_id = ? AND tax_regime = ? AND date >= ? AND date < ? AND status NOT IN ?", userID, string(tax.RegimeGST), start, end, nonTaxableStatuses).
		Scan(&sales)
	var salesRet struct {
		Tax float64 `gorm:"column:tax"`
	}
	utils.DB.Table("sales_return_items").
		Select("COALESCE(SUM(sales_return_items.total - sales_return_items.quantity * sales_return_items.unit_price),0) AS tax").
		Joins("JOIN sales_returns ON sales_returns.id = sales_return_items.return_id").
		Joins("JOIN invoices ON invoices.id = sales_returns.invoice_id").
		Where("sales_returns.user_id = ? AND invoices.tax_regime = ? AND sales_returns.date >= ? AND sales_returns.date < ? AND sales_returns.status = ? AND sales_returns.deleted_at IS NULL",
			userID, string(tax.RegimeGST), start, end, "processed").
		Scan(&salesRet)
	var purchases struct {
		Taxable float64 `gorm:"column:taxable"`
		Tax     float64 `gorm:"column:tax"`
		RC      float64 `gorm:"column:rc"`
	}
	utils.DB.Table("purchase_bill_items").
		Select("COALESCE(SUM("+purchaseTaxableSQL+"),0) AS taxable, COALESCE(SUM(purchase_bill_items.tax_amount),0) AS tax, COALESCE(SUM(CASE WHEN purchase_bills.reverse_charge THEN "+purchaseTaxableSQL+" * purchase_bill_items.tax_rate / 100 ELSE 0 END),0) AS rc").
		Joins("JOIN purchase_bills ON purchase_bills.id = purchase_bill_items.bill_id").
		Where("purchase_bills.user_id = ? AND purchase_bills.tax_regime = ? AND purchase_bills.bill_date >= ? AND purchase_bills.bill_date < ? AND purchase_bills.status NOT IN ? AND purchase_bills.deleted_at IS NULL AND purchase_bills.tax_exempt = ?",
			userID, string(tax.RegimeGST), start, end, nonTaxableStatuses, false).
		Scan(&purchases)
	var purchRet struct {
		Tax float64 `gorm:"column:tax"`
	}
	utils.DB.Table("purchase_return_items").
		Select("COALESCE(SUM(purchase_return_items.total - purchase_return_items.quantity * purchase_return_items.unit_price),0) AS tax").
		Joins("JOIN purchase_returns ON purchase_returns.id = purchase_return_items.return_id").
		Joins("JOIN purchase_bills ON purchase_bills.id = purchase_returns.purchase_bill_id").
		Where("purchase_returns.user_id = ? AND purchase_bills.tax_regime = ? AND purchase_returns.date >= ? AND purchase_returns.date < ? AND purchase_returns.status = ? AND purchase_returns.deleted_at IS NULL",
			userID, string(tax.RegimeGST), start, end, "processed").
		Scan(&purchRet)

	out.Taxable = sales.Taxable
	out.Components["CGST"] = sales.CGST
	out.Components["SGST"] = sales.SGST
	out.Components["IGST"] = sales.IGST
	out.Components["Cess"] = sales.Cess
	out.Output = sales.CGST + sales.SGST + sales.IGST + sales.Cess
	out.SalesReturns = salesRet.Tax
	out.Purchases = purchases.Taxable
	out.Input = purchases.Tax
	out.PurchaseReturn = purchRet.Tax
	out.ReverseCharge = purchases.RC

	if s.GSTScheme == tax.GSTComposition {
		// Composition tax is due only on turnover from the scheme's start
		// date (day granularity: invoice dates carry no meaningful time).
		compStart := start
		if s.CompositionFrom != nil {
			from := s.CompositionFrom.UTC()
			from = time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.UTC)
			if from.After(compStart) {
				compStart = from
			}
		}
		var turnover float64
		utils.DB.Model(&models.Invoice{}).Select("COALESCE(SUM(total_amount),0)").
			Where("user_id = ? AND tax_regime = ? AND date >= ? AND date < ? AND status NOT IN ?", userID, string(tax.RegimeGST), compStart, end, nonTaxableStatuses).
			Scan(&turnover)
		rate := tax.CompositionRates[s.CompositionCategory]
		out.CompositionRate = rate
		out.CompositionTax = tax.RoundTo(turnover*rate/100, 2)
		out.Input = 0 // composition dealers cannot claim ITC
		out.NetPayable = tax.RoundTo(out.CompositionTax+out.ReverseCharge, 2)
		out.Notes = []string{"Composition scheme: tax is paid on turnover via CMP-08 and input tax credit is not available. Reverse-charge tax is paid in cash."}
		return out
	}
	// RCM tax is paid in cash and is then claimable as ITC, so it nets to
	// zero here but is shown separately.
	out.NetPayable = tax.RoundTo((out.Output-out.SalesReturns)-(out.Input-out.PurchaseReturn), 2)
	out.Notes = []string{"Only invoices issued while GST was enabled are included. Reverse-charge tax must be paid in cash; it is claimable as ITC afterwards."}
	return out
}
