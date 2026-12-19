package controllers

import (
	"math"
	"strings"
	"time"
	"truerp/models"
	"truerp/tax"
	"truerp/utils"

	"github.com/google/uuid"
)

// ---------------------------------------------------------------------------
// VAT returns. A period's documents are aggregated once into a vatLedger;
// each country then lays the ledger out in its own return form:
//   AE  FTA VAT-201            SA  ZATCA VAT return
//   BH  NBR VAT return         OM  Tax Authority VAT return
// ---------------------------------------------------------------------------

type VATReturnBox struct {
	Box        string  `json:"box"`
	Label      string  `json:"label"`
	Amount     float64 `json:"amount"`
	VAT        float64 `json:"vat"`
	Adjustment float64 `json:"adjustment"`
}

type VATReturn struct {
	Country   string `json:"country"`
	Form      string `json:"form"`
	Currency  string `json:"currency"`
	VATNumber string `json:"vat_number"`
	From      string `json:"from"`
	To        string `json:"to"`
	// Section titles as printed on the country's form.
	SalesTitle    string         `json:"sales_title"`
	ExpensesTitle string         `json:"expenses_title"`
	SummaryTitle  string         `json:"summary_title"`
	Sales         []VATReturnBox `json:"sales"`
	Expenses      []VATReturnBox `json:"expenses"`
	// Summary holds the net-tax boxes (UAE 12–14, KSA 13–16, …).
	Summary        []VATReturnBox `json:"summary"`
	DueTax         float64        `json:"due_tax"`
	RecoverableTax float64        `json:"recoverable_tax"`
	Payable        float64        `json:"payable"` // negative = refundable
	Notes          []string       `json:"notes"`
}

// vatAmt is a value/VAT pair plus the (negative) adjustment from returns.
type vatAmt struct {
	Amount, VAT       float64
	AdjAmount, AdjVAT float64
}

func (a vatAmt) netAmount() float64 { return a.Amount + a.AdjAmount }
func (a vatAmt) netVAT() float64    { return a.VAT + a.AdjVAT }

func (a *vatAmt) add(b vatAmt) {
	a.Amount += b.Amount
	a.VAT += b.VAT
	a.AdjAmount += b.AdjAmount
	a.AdjVAT += b.AdjVAT
}

// vatLedger is everything a VAT return needs for one period.
type vatLedger struct {
	// Standard-rated sales by place of supply (UAE emirate; "" elsewhere),
	// including additional charges. Reverse-charge sales are included here
	// with zero VAT and also totalled in RCSales.
	StdByRegion map[string]*vatAmt
	RCSales     vatAmt // standard-rated sales on which the buyer self-accounts
	Zero        vatAmt // zero-rated domestic supplies
	Export      vatAmt // zero-rated exports
	Exempt      vatAmt

	PurchStd    vatAmt // standard-rated purchases, net of purchase returns
	PurchRC     vatAmt // reverse-charge purchases; VAT is self-assessed
	PurchZero   vatAmt
	PurchExempt vatAmt
}

func (l *vatLedger) stdTotal() vatAmt {
	var t vatAmt
	for _, a := range l.StdByRegion {
		t.add(*a)
	}
	return t
}

type vatSalesAgg struct {
	Region   string  `gorm:"column:region"`
	Category string  `gorm:"column:category"`
	Reverse  bool    `gorm:"column:reverse"`
	Taxable  float64 `gorm:"column:taxable"`
	VAT      float64 `gorm:"column:vat"`
}

// loadVATLedger aggregates VAT documents issued in [start, end).
func loadVATLedger(userID uuid.UUID, s models.TaxSettings, start, end time.Time) *vatLedger {
	profile, _ := tax.ProfileFor(s.Country)
	l := &vatLedger{StdByRegion: map[string]*vatAmt{}}
	region := func(code string) *vatAmt {
		code = strings.ToUpper(strings.TrimSpace(code))
		if len(profile.Regions) == 0 {
			code = ""
		} else if !profile.HasRegion(code) {
			code = strings.ToUpper(s.Region) // unknown place of supply: establishment
		}
		if l.StdByRegion[code] == nil {
			l.StdByRegion[code] = &vatAmt{}
		}
		return l.StdByRegion[code]
	}

	// --- outward supplies ----------------------------------------------------
	var sales []vatSalesAgg
	utils.DB.Table("invoice_items").
		Select("invoices.place_of_supply AS region, invoice_items.tax_category AS category, invoices.reverse_charge AS reverse, SUM("+itemTaxableSQL+") AS taxable, SUM(invoice_items.tax_amount) AS vat").
		Joins("JOIN invoices ON invoices.id = invoice_items.invoice_id").
		Where("invoices.user_id = ? AND invoices.tax_regime = ? AND invoices.date >= ? AND invoices.date < ? AND invoices.status NOT IN ? AND invoices.deleted_at IS NULL",
			userID, string(tax.RegimeVAT), start, end, nonTaxableStatuses).
		Group("invoices.place_of_supply, invoice_items.tax_category, invoices.reverse_charge").
		Scan(&sales)

	// Additional charges are standard-rated: their VAT is the invoice tax not
	// carried by any line. The same difference carries KSA's per-document
	// rounding residual, so every invoice is included, not only those with
	// charges.
	var charges []struct {
		Region  string  `gorm:"column:region"`
		Amount  float64 `gorm:"column:amount"`
		VAT     float64 `gorm:"column:vat"`
		LineVAT float64 `gorm:"column:line_vat"`
	}
	utils.DB.Table("invoices").
		Select("invoices.place_of_supply AS region, SUM(invoices.additional_charges) AS amount, SUM(invoices.tax_total) AS vat, SUM((SELECT COALESCE(SUM(ii.tax_amount),0) FROM invoice_items ii WHERE ii.invoice_id = invoices.id)) AS line_vat").
		Where("invoices.user_id = ? AND invoices.tax_regime = ? AND invoices.date >= ? AND invoices.date < ? AND invoices.status NOT IN ? AND invoices.deleted_at IS NULL",
			userID, string(tax.RegimeVAT), start, end, nonTaxableStatuses).
		Group("invoices.place_of_supply").
		Scan(&charges)

	// Sales returns reduce the box of the original supply.
	var returns []vatSalesAgg
	utils.DB.Table("sales_return_items").
		Select("invoices.place_of_supply AS region, invoice_items.tax_category AS category, invoices.reverse_charge AS reverse, SUM(sales_return_items.quantity * sales_return_items.unit_price) AS taxable, SUM(sales_return_items.total - sales_return_items.quantity * sales_return_items.unit_price) AS vat").
		Joins("JOIN sales_returns ON sales_returns.id = sales_return_items.return_id").
		Joins("JOIN invoices ON invoices.id = sales_returns.invoice_id").
		Joins("LEFT JOIN invoice_items ON invoice_items.id = sales_return_items.invoice_item_id").
		Where("sales_returns.user_id = ? AND invoices.tax_regime = ? AND sales_returns.date >= ? AND sales_returns.date < ? AND sales_returns.status = ? AND sales_returns.deleted_at IS NULL",
			userID, string(tax.RegimeVAT), start, end, "processed").
		Group("invoices.place_of_supply, invoice_items.tax_category, invoices.reverse_charge").
		Scan(&returns)

	apply := func(row vatSalesAgg, sign float64, adj bool) {
		v := vatAmt{Amount: row.Taxable, VAT: row.VAT}
		if adj {
			v = vatAmt{AdjAmount: sign * row.Taxable, AdjVAT: sign * row.VAT}
		}
		switch tax.NormalizeCategory(row.Category) {
		case tax.CategoryZeroRated:
			l.Zero.add(v)
		case tax.CategoryExport:
			l.Export.add(v)
		case tax.CategoryExempt:
			l.Exempt.add(v)
		case tax.CategoryOutOfScope:
			// outside the scope of VAT: not reported
		default:
			region(row.Region).add(v)
			if row.Reverse {
				l.RCSales.add(v)
			}
		}
	}
	for _, row := range sales {
		apply(row, 1, false)
	}
	for _, ch := range charges {
		chargeVAT := ch.VAT - ch.LineVAT
		if ch.Amount > 0 || math.Abs(chargeVAT) > 0.0005 {
			region(ch.Region).add(vatAmt{Amount: ch.Amount, VAT: chargeVAT})
		}
	}
	for _, row := range returns {
		apply(row, -1, true)
	}

	// --- inward supplies -----------------------------------------------------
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
	for _, p := range purchases {
		switch tax.NormalizeCategory(p.Category) {
		case tax.CategoryZeroRated, tax.CategoryExport:
			l.PurchZero.add(vatAmt{Amount: p.Taxable})
		case tax.CategoryExempt:
			l.PurchExempt.add(vatAmt{Amount: p.Taxable})
		case tax.CategoryOutOfScope:
		default:
			if p.Reverse {
				l.PurchRC.add(vatAmt{Amount: p.Taxable, VAT: p.RCVAT})
			} else {
				l.PurchStd.add(vatAmt{Amount: p.Taxable, VAT: p.VAT})
			}
		}
	}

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
	l.PurchStd.AdjAmount -= purchaseReturns.Taxable
	l.PurchStd.AdjVAT -= purchaseReturns.VAT
	return l
}

// computeVATReturn builds the VAT return for [start, end) in the layout of
// the business's VAT country.
func computeVATReturn(userID uuid.UUID, s models.TaxSettings, start, end time.Time) VATReturn {
	profile, _ := tax.ProfileFor(s.Country)
	r := VATReturn{
		Country: s.Country, Form: profile.ReturnForm, Currency: profile.Currency, VATNumber: s.VATNumber,
		From: start.Format("2006-01-02"), To: end.AddDate(0, 0, -1).Format("2006-01-02"),
	}
	l := loadVATLedger(userID, s, start, end)
	b := &boxWriter{dec: tax.CurrencyDecimals(profile.Currency)}
	switch strings.ToUpper(s.Country) {
	case "SA":
		layoutKSA(&r, l, b)
	case "BH":
		layoutBahrain(&r, l, b)
	case "OM":
		layoutOman(&r, l, b)
	default:
		layoutUAE(&r, l, b, profile)
	}
	if r.Form == "" {
		r.Form = "VAT return"
	}
	r.Notes = append([]string{"Only documents issued while VAT was enabled are included; drafts and cancelled documents are excluded."}, r.Notes...)
	return r
}

// boxWriter rounds boxes to the currency's minor unit.
type boxWriter struct{ dec int }

func (w *boxWriter) box(id, label string, a vatAmt) VATReturnBox {
	return VATReturnBox{Box: id, Label: label,
		Amount:     tax.RoundTo(a.netAmount(), w.dec),
		VAT:        tax.RoundTo(a.netVAT(), w.dec),
		Adjustment: tax.RoundTo(a.AdjVAT, w.dec)}
}

func (w *boxWriter) zero(id, label string) VATReturnBox { return VATReturnBox{Box: id, Label: label} }

func (w *boxWriter) total(id, label string, boxes []VATReturnBox) VATReturnBox {
	t := VATReturnBox{Box: id, Label: label}
	for _, b := range boxes {
		t.Amount += b.Amount
		t.VAT += b.VAT
		t.Adjustment += b.Adjustment
	}
	t.Amount, t.VAT, t.Adjustment = tax.RoundTo(t.Amount, w.dec), tax.RoundTo(t.VAT, w.dec), tax.RoundTo(t.Adjustment, w.dec)
	return t
}

func (w *boxWriter) net(r *VATReturn, due, recoverable float64) {
	r.DueTax = tax.RoundTo(due, w.dec)
	r.RecoverableTax = tax.RoundTo(recoverable, w.dec)
	r.Payable = tax.RoundTo(r.DueTax-r.RecoverableTax, w.dec)
}

// layoutUAE: FTA VAT-201.
func layoutUAE(r *VATReturn, l *vatLedger, w *boxWriter, profile tax.Profile) {
	r.SalesTitle, r.ExpensesTitle, r.SummaryTitle = "VAT on sales and all other outputs", "VAT on expenses and all other inputs", "Net VAT due"
	var sales []VATReturnBox
	if len(profile.Regions) > 0 {
		for i, reg := range profile.Regions {
			a := vatAmt{}
			if p := l.StdByRegion[reg.Code]; p != nil {
				a = *p
			}
			sales = append(sales, w.box("1"+string(rune('a'+i)), "Standard rated supplies in "+reg.Name, a))
		}
	} else {
		sales = append(sales, w.box("1", "Standard rated supplies", l.stdTotal()))
	}
	zero := l.Zero
	zero.add(l.Export) // VAT-201 box 4 covers exports too
	sales = append(sales,
		w.zero("2", "Tax refunds provided to tourists"),
		w.box("3", "Supplies subject to the reverse charge provisions", l.PurchRC),
		w.box("4", "Zero rated supplies", zero),
		w.box("5", "Supplies of goods and services which are exempt", l.Exempt),
		w.zero("6", "Goods imported into the "+profile.Name),
		w.zero("7", "Adjustments to goods imported"),
	)
	r.Sales = append(sales, w.total("8", "Totals", sales))

	b9 := w.box("9", "Standard rated expenses", l.PurchStd)
	b10 := w.box("10", "Supplies subject to the reverse charge provisions", l.PurchRC)
	r.Expenses = []VATReturnBox{b9, b10, w.total("11", "Totals", []VATReturnBox{b9, b10})}

	w.net(r, r.Sales[len(r.Sales)-1].VAT, b9.VAT+b10.VAT)
	r.Summary = []VATReturnBox{
		{Box: "12", Label: "Total value of due tax for the period", VAT: r.DueTax},
		{Box: "13", Label: "Total value of recoverable tax for the period", VAT: r.RecoverableTax},
		{Box: "14", Label: "Payable tax for the period", VAT: r.Payable},
	}
	r.Notes = []string{
		"Reverse-charge purchases are reported in boxes 3 and 10. Move imported goods to box 6 when filing if they were customs-cleared imports.",
		"Tourist refunds (box 2) and import adjustments (box 7) are not tracked and are reported as zero.",
	}
}

// layoutKSA: ZATCA VAT return (fields 1–16).
func layoutKSA(r *VATReturn, l *vatLedger, w *boxWriter) {
	r.SalesTitle, r.ExpensesTitle, r.SummaryTitle = "VAT on sales", "VAT on purchases", "Net VAT due"
	sales := []VATReturnBox{
		w.box("1", "Standard rated sales", l.stdTotal()),
		w.zero("2", "Private healthcare / private education / first house sales to citizens"),
		w.box("3", "Zero rated domestic sales", l.Zero),
		w.box("4", "Exports", l.Export),
		w.box("5", "Exempt sales", l.Exempt),
	}
	r.Sales = append(sales, w.total("6", "Total sales", sales))
	purchases := []VATReturnBox{
		w.box("7", "Standard rated domestic purchases", l.PurchStd),
		w.zero("8", "Imports subject to VAT paid at customs"),
		w.box("9", "Imports subject to VAT accounted for through reverse charge mechanism", l.PurchRC),
		w.box("10", "Zero rated purchases", l.PurchZero),
		w.box("11", "Exempt purchases", l.PurchExempt),
	}
	r.Expenses = append(purchases, w.total("12", "Total purchases", purchases))
	// Reverse-charge VAT is due and recoverable in the same return.
	rcVAT := l.PurchRC.netVAT()
	w.net(r, r.Sales[len(r.Sales)-1].VAT+rcVAT, r.Expenses[len(r.Expenses)-1].VAT)
	r.Summary = []VATReturnBox{
		{Box: "13", Label: "Total VAT due for current period", VAT: r.Payable},
		{Box: "14", Label: "Corrections from previous period (between ±5,000 SAR)"},
		{Box: "15", Label: "VAT credit carried forward from previous period(s)"},
		{Box: "16", Label: "Net VAT due (or reclaimed)", VAT: r.Payable},
	}
	r.Notes = []string{
		"Field 2 (state-borne sales to citizens), field 8 (imports paid at customs), field 14 corrections and field 15 credit carried forward are not tracked; enter them on the ZATCA portal if they apply.",
		"Reverse-charge purchases (field 9) are treated as imports of services; their VAT is both due and recoverable.",
	}
}

// layoutBahrain: NBR VAT return (boxes 1–17).
func layoutBahrain(r *VATReturn, l *vatLedger, w *boxWriter) {
	r.SalesTitle, r.ExpensesTitle, r.SummaryTitle = "VAT on sales", "VAT on purchases", "Net VAT due"
	std := l.stdTotal()
	// Domestic reverse-charge sales carry no VAT and have their own box.
	std.Amount -= l.RCSales.Amount
	std.AdjAmount -= l.RCSales.AdjAmount
	sales := []VATReturnBox{
		w.box("1", "Standard rated sales", std),
		w.zero("2", "Sales to registered taxpayers in other GCC states"),
		w.box("3", "Sales subject to domestic reverse charge mechanism", vatAmt{Amount: l.RCSales.Amount, AdjAmount: l.RCSales.AdjAmount}),
		w.box("4", "Zero-rated domestic sales", l.Zero),
		w.box("5", "Exports", l.Export),
		w.box("6", "Exempt sales", l.Exempt),
	}
	r.Sales = append(sales, w.total("7", "Total sales", sales))
	purchZeroExempt := l.PurchZero
	purchZeroExempt.add(l.PurchExempt)
	purchases := []VATReturnBox{
		w.box("8", "Standard rated domestic purchases", l.PurchStd),
		w.zero("9", "Imports subject to VAT paid at customs"),
		w.box("10", "Imports subject to VAT accounted for through reverse charge mechanism", l.PurchRC),
		w.zero("11", "Purchases subject to domestic reverse charge mechanism"),
		w.box("12", "Purchases from non-registered suppliers, zero-rated / exempt purchases", purchZeroExempt),
	}
	r.Expenses = append(purchases, w.total("13", "Total purchases", purchases))
	rcVAT := l.PurchRC.netVAT()
	w.net(r, r.Sales[len(r.Sales)-1].VAT+rcVAT, r.Expenses[len(r.Expenses)-1].VAT)
	r.Summary = []VATReturnBox{
		{Box: "14", Label: "Total VAT due for current period", VAT: r.Payable},
		{Box: "15", Label: "Corrections from previous period (between ±BHD 5,000)"},
		{Box: "16", Label: "VAT credit carried forward from previous period(s)"},
		{Box: "17", Label: "Net VAT due (or reclaimed)", VAT: r.Payable},
	}
	r.Notes = []string{
		"All reverse-charge purchases are reported in box 10 (imports). Move domestic reverse-charge purchases to box 11 when filing.",
		"Boxes 2 and 9 (GCC sales, imports paid at customs) and boxes 15–16 are not tracked; enter them on the NBR portal if they apply.",
	}
}

// layoutOman: Tax Authority VAT return (sections 1–7).
func layoutOman(r *VATReturn, l *vatLedger, w *boxWriter) {
	r.SalesTitle, r.ExpensesTitle, r.SummaryTitle = "Supplies and output VAT", "Input VAT", "Tax liability"
	std := l.stdTotal()
	std.Amount -= l.RCSales.Amount
	std.AdjAmount -= l.RCSales.AdjAmount
	b1a := w.box("1(a)", "Supplies of goods / services taxed at 5%", std)
	b2b := w.box("2(b)", "Import of services (reverse charge)", l.PurchRC)
	sales := []VATReturnBox{
		b1a,
		w.box("1(b)", "Supplies of goods / services taxed at 0%", l.Zero),
		w.box("1(c)", "Supplies of goods / services tax exempt", l.Exempt),
		w.box("1(d)", "Supplies on which the purchaser pays VAT (reverse charge)", vatAmt{Amount: l.RCSales.Amount, AdjAmount: l.RCSales.AdjAmount}),
		w.zero("1(e)", "Supplies under the profit margin scheme"),
		w.zero("2(a)", "Purchases from GCC states subject to reverse charge"),
		b2b,
		w.box("3(a)", "Exports of goods and services", l.Export),
		w.zero("3(b)", "Re-export of temporarily imported goods"),
		w.zero("4(a)", "Import of goods (postponed payment)"),
	}
	outputVAT := b1a.VAT + b2b.VAT
	r.Sales = append(sales, VATReturnBox{Box: "5(a)", Label: "Total VAT due", VAT: tax.RoundTo(outputVAT, w.dec)})

	b6a := w.box("6(a)", "Purchases (except import of goods)", l.PurchStd)
	b6aRC := VATReturnBox{Box: "6(a)", Label: "Reverse-charge purchases (input credit)", Amount: b2b.Amount, VAT: b2b.VAT}
	r.Expenses = []VATReturnBox{
		b6a,
		b6aRC,
		w.zero("6(b)", "Import of goods"),
		w.zero("6(c)", "VAT on acquisition of fixed assets"),
		{Box: "6(e)", Label: "Total input VAT credit", Amount: tax.RoundTo(b6a.Amount+b6aRC.Amount, w.dec), VAT: tax.RoundTo(b6a.VAT+b6aRC.VAT, w.dec)},
	}
	w.net(r, outputVAT, b6a.VAT+b6aRC.VAT)
	r.Summary = []VATReturnBox{
		{Box: "7(a)", Label: "Total VAT due", VAT: r.DueTax},
		{Box: "7(b)", Label: "Total input VAT credit", VAT: r.RecoverableTax},
		{Box: "7(c)", Label: "Net VAT payable (or refundable)", VAT: r.Payable},
	}
	r.Notes = []string{
		"Exports of goods and services are reported together in 3(a); split them on the Tax Authority portal if required.",
		"Profit margin scheme, GCC purchases, import of goods and fixed-asset input VAT are not tracked and are reported as zero.",
	}
}
