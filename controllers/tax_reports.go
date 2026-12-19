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
		l := loadVATLedger(userID, s, start, end)
		p, _ := tax.ProfileFor(s.Country)
		dec := tax.CurrencyDecimals(p.Currency)
		std := l.stdTotal()
		out.Label = p.TaxLabel
		out.Taxable = tax.RoundTo(std.netAmount()+l.Zero.netAmount()+l.Export.netAmount()+l.Exempt.netAmount(), dec)
		out.Output = tax.RoundTo(std.netVAT(), dec)
		out.SalesReturns = tax.RoundTo(-std.AdjVAT, dec)
		out.ReverseCharge = tax.RoundTo(l.PurchRC.netVAT(), dec)
		out.Purchases = tax.RoundTo(l.PurchStd.netAmount()+l.PurchRC.netAmount(), dec)
		out.Input = vr.RecoverableTax
		out.PurchaseReturn = tax.RoundTo(-l.PurchStd.AdjVAT, dec)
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
