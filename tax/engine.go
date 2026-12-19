package tax

import "math"

// Context is everything the engine needs to know about the seller and the
// transaction. Build it with controllers.loadTaxContext.
type Context struct {
	Regime Regime

	// GST
	GSTScheme  string // regular | composition
	InterState bool

	// VAT
	Country        string
	DefaultVATRate float64 // used for standard-rated lines that carry no rate

	// ReverseCharge: the recipient accounts for the tax, so none is charged
	// on the document (still reported on the VAT return).
	ReverseCharge bool
}

// ChargesTax reports whether documents under this context carry tax.
func (c Context) ChargesTax() bool {
	switch c.Regime {
	case RegimeGST:
		return c.GSTScheme != GSTComposition
	case RegimeVAT:
		return true
	default:
		return false
	}
}

// IsComposition reports a GST composition dealer.
func (c Context) IsComposition() bool {
	return c.Regime == RegimeGST && c.GSTScheme == GSTComposition
}

// Line is one document line as entered. Prices are tax-exclusive.
type Line struct {
	Quantity    float64
	UnitPrice   float64
	DiscountPct float64 // percent of gross
	TaxRate     float64 // percent
	CessRate    float64 // percent (GST only)
	Category    string  // VAT category; empty = derived from rate
}

// LineResult is a computed line.
type LineResult struct {
	Gross    float64 `json:"gross"`
	Discount float64 `json:"discount"`
	Taxable  float64 `json:"taxable"`
	TaxRate  float64 `json:"tax_rate"`
	Category string  `json:"category,omitempty"`
	Tax      float64 `json:"tax"` // total tax excluding cess
	CGST     float64 `json:"cgst"`
	SGST     float64 `json:"sgst"`
	IGST     float64 `json:"igst"`
	CessRate float64 `json:"cess_rate"`
	Cess     float64 `json:"cess"`
	Total    float64 `json:"total"` // taxable + tax + cess
}

// Result is a computed document.
type Result struct {
	Lines         []LineResult `json:"lines"`
	SubTotal      float64      `json:"sub_total"` // sum of gross
	DiscountTotal float64      `json:"discount_total"`
	TaxableTotal  float64      `json:"taxable_total"`
	TaxTotal      float64      `json:"tax_total"` // excludes cess
	CGSTTotal     float64      `json:"cgst_total"`
	SGSTTotal     float64      `json:"sgst_total"`
	IGSTTotal     float64      `json:"igst_total"`
	CessTotal     float64      `json:"cess_total"`
	Total         float64      `json:"total"` // before document-level discount/charges/round-off
}

// Compute applies ctx's regime to the lines.
func Compute(ctx Context, lines []Line) Result {
	var res Result
	res.Lines = make([]LineResult, 0, len(lines))
	for _, l := range lines {
		lr := computeLine(ctx, l)
		res.Lines = append(res.Lines, lr)
		res.SubTotal += lr.Gross
		res.DiscountTotal += lr.Discount
		res.TaxableTotal += lr.Taxable
		res.TaxTotal += lr.Tax
		res.CGSTTotal += lr.CGST
		res.SGSTTotal += lr.SGST
		res.IGSTTotal += lr.IGST
		res.CessTotal += lr.Cess
		res.Total += lr.Total
	}
	return res
}

func computeLine(ctx Context, l Line) LineResult {
	gross := l.Quantity * l.UnitPrice
	discount := gross * (l.DiscountPct / 100)
	lr := LineResult{Gross: gross, Discount: discount, Taxable: gross - discount}

	switch ctx.Regime {
	case RegimeGST:
		if ctx.GSTScheme == GSTComposition {
			// Composition dealers may not collect tax (incl. cess) from buyers.
			break
		}
		lr.TaxRate = ClampRate(l.TaxRate)
		lr.CessRate = ClampRate(l.CessRate)
		if ctx.ReverseCharge {
			break // rate is recorded; the recipient pays
		}
		lr.Tax = lr.Taxable * lr.TaxRate / 100
		lr.Cess = lr.Taxable * lr.CessRate / 100
		if ctx.InterState {
			lr.IGST = lr.Tax
		} else {
			lr.CGST = lr.Tax / 2
			lr.SGST = lr.Tax / 2
		}

	case RegimeVAT:
		lr.Category, lr.TaxRate = vatCategoryAndRate(ctx, l)
		if ctx.ReverseCharge {
			break
		}
		// VAT is rounded per line to the currency's minor unit.
		lr.Tax = RoundTo(lr.Taxable*lr.TaxRate/100, CurrencyDecimals(CurrencyFor(RegimeVAT, ctx.Country)))

	default:
		// Tax-free billing (historical behaviour): the line's tax rate is
		// ignored but cess, when entered, still applies.
		lr.CessRate = ClampRate(l.CessRate)
		lr.Cess = lr.Taxable * lr.CessRate / 100
	}

	lr.Total = lr.Taxable + lr.Tax + lr.Cess
	return lr
}

// vatCategoryAndRate resolves a line's VAT category and rate.
//
// GCC VAT has a single standard rate per country, so the line's own tax rate
// is NOT trusted: product catalogues often still carry GST slabs (18%, 28%)
// that would be wrong as VAT. A line is:
//   - 0% when its category is zero-rated, exempt or out of scope;
//   - otherwise standard-rated at the business's VAT rate (default: the
//     country's standard rate, UAE 5%).
func vatCategoryAndRate(ctx Context, l Line) (string, float64) {
	cat := NormalizeCategory(l.Category)
	switch cat {
	case CategoryZeroRated, CategoryExport, CategoryExempt, CategoryOutOfScope:
		return cat, 0
	}
	return CategoryStandard, StandardVATRate(ctx)
}

// StandardVATRate is the configured VAT rate, falling back to the country's.
func StandardVATRate(ctx Context) float64 {
	if ctx.DefaultVATRate > 0 {
		return ClampRate(ctx.DefaultVATRate)
	}
	if p, ok := ProfileFor(ctx.Country); ok {
		return p.StandardRate
	}
	return 0
}

// ClampRate keeps a percentage within [0, 100].
func ClampRate(r float64) float64 {
	if math.IsNaN(r) || r < 0 {
		return 0
	}
	if r > 100 {
		return 100
	}
	return r
}

// RoundTo rounds half away from zero to n decimals.
func RoundTo(v float64, n int) float64 {
	p := math.Pow10(n)
	return math.Round(v*p) / p
}

// DocResult is a computed document including document-level adjustments.
type DocResult struct {
	Result
	// DocDiscount is the invoice-level discount. Under VAT it has already
	// been apportioned into the lines' taxable values; otherwise the caller
	// subtracts it after tax, as before.
	DocDiscount float64 `json:"doc_discount"`
	// Charges are additional charges (freight, packing). Under VAT they are
	// standard-rated and ChargesTax is included in TaxTotal.
	Charges    float64 `json:"charges"`
	ChargesTax float64 `json:"charges_tax"`
	// GrandTotal is the document total before round-off and loyalty.
	GrandTotal float64 `json:"grand_total"`
}

// ComputeDocument computes a whole document.
//
// GST and the tax-free default keep TruERP's historical arithmetic: tax on
// line values, then grand total = lines − invoice discount + charges.
//
// VAT taxes the actual consideration: the invoice discount is apportioned to
// lines by taxable value before VAT, and additional charges are
// standard-rated. Line Taxable/Tax/Total reflect the apportioned discount.
func ComputeDocument(ctx Context, lines []Line, docDiscount, charges float64) DocResult {
	if ctx.Regime != RegimeVAT {
		r := Compute(ctx, lines)
		return DocResult{Result: r, DocDiscount: docDiscount, Charges: charges,
			GrandTotal: r.Total - docDiscount + charges}
	}

	r := Compute(ctx, lines)
	decimals := CurrencyDecimals(CurrencyFor(RegimeVAT, ctx.Country))
	if docDiscount > 0 && r.TaxableTotal > 0 {
		if docDiscount > r.TaxableTotal {
			docDiscount = r.TaxableTotal
		}
		var res Result
		res.Lines = make([]LineResult, len(r.Lines))
		allocated := 0.0
		last := -1
		for i := range r.Lines {
			if r.Lines[i].Taxable > 0 {
				last = i
			}
		}
		for i, lr := range r.Lines {
			share := 0.0
			if lr.Taxable > 0 {
				if i == last {
					share = docDiscount - allocated // remainder avoids drift
				} else {
					share = RoundTo(docDiscount*lr.Taxable/r.TaxableTotal, decimals)
				}
				allocated += share
			}
			lr.Taxable -= share
			if !ctx.ReverseCharge {
				lr.Tax = RoundTo(lr.Taxable*lr.TaxRate/100, decimals)
			}
			lr.Total = lr.Taxable + lr.Tax + lr.Cess
			res.Lines[i] = lr
			res.SubTotal += lr.Gross
			res.DiscountTotal += lr.Discount
			res.TaxableTotal += lr.Taxable
			res.TaxTotal += lr.Tax
			res.CessTotal += lr.Cess
			res.Total += lr.Total
		}
		r = res
	}

	out := DocResult{Result: r, DocDiscount: docDiscount, Charges: charges}
	if charges > 0 && !ctx.ReverseCharge {
		out.ChargesTax = RoundTo(charges*StandardVATRate(ctx)/100, decimals)
	}
	out.TaxTotal += out.ChargesTax
	out.GrandTotal = r.Total + charges + out.ChargesTax
	if p, ok := ProfileFor(ctx.Country); ok && p.DocumentVATRounding {
		return roundPerDocument(ctx, out, decimals)
	}
	return out
}

// roundPerDocument applies KSA rounding: line values are rounded to the
// minor unit, and VAT is rounded once per rate on the document's taxable
// total (lines plus charges), as ZATCA validates it. Line VAT stays the
// rounded line amount (BR-KSA-50) and may not sum exactly to the total.
func roundPerDocument(ctx Context, d DocResult, decimals int) DocResult {
	byRate := map[float64]float64{}
	var res Result
	res.Lines = make([]LineResult, len(d.Lines))
	for i, lr := range d.Lines {
		lr.Taxable = RoundTo(lr.Taxable, decimals)
		if !ctx.ReverseCharge {
			lr.Tax = RoundTo(lr.Taxable*lr.TaxRate/100, decimals)
		}
		lr.Total = lr.Taxable + lr.Tax + lr.Cess
		res.Lines[i] = lr
		res.SubTotal += lr.Gross
		res.DiscountTotal += lr.Discount
		res.TaxableTotal += lr.Taxable
		res.CessTotal += lr.Cess
		res.Total += lr.Total
		if lr.TaxRate > 0 {
			byRate[lr.TaxRate] += lr.Taxable
		}
	}
	charges := RoundTo(d.Charges, decimals)
	if charges > 0 {
		byRate[StandardVATRate(ctx)] += charges
	}
	if !ctx.ReverseCharge {
		for rate, taxable := range byRate {
			res.TaxTotal += RoundTo(taxable*rate/100, decimals)
		}
	}
	res.TaxTotal = RoundTo(res.TaxTotal, decimals)
	var lineTax float64
	for _, lr := range res.Lines {
		lineTax += lr.Tax
	}
	out := DocResult{Result: res, DocDiscount: d.DocDiscount, Charges: charges}
	out.ChargesTax = RoundTo(res.TaxTotal-lineTax, decimals)
	out.GrandTotal = RoundTo(res.TaxableTotal+charges+res.TaxTotal+res.CessTotal, decimals)
	return out
}
