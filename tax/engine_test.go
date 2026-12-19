package tax

import (
	"math"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestNoneRegimeIsTaxFreeButKeepsCess(t *testing.T) {
	r := Compute(Context{Regime: RegimeNone}, []Line{{Quantity: 2, UnitPrice: 50, DiscountPct: 10, TaxRate: 18, CessRate: 1}})
	l := r.Lines[0]
	if !near(l.Taxable, 90) || l.Tax != 0 || l.TaxRate != 0 {
		t.Fatalf("none regime must ignore tax rate: %+v", l)
	}
	if !near(l.Cess, 0.9) || !near(l.Total, 90.9) {
		t.Fatalf("none regime keeps cess as before: %+v", l)
	}
}

func TestGSTIntraStateSplitsCGSTSGST(t *testing.T) {
	r := Compute(Context{Regime: RegimeGST, GSTScheme: GSTRegular}, []Line{{Quantity: 1, UnitPrice: 1000, TaxRate: 18}})
	if !near(r.CGSTTotal, 90) || !near(r.SGSTTotal, 90) || r.IGSTTotal != 0 || !near(r.Total, 1180) {
		t.Fatalf("unexpected intra-state GST: %+v", r)
	}
}

func TestGSTInterStateUsesIGST(t *testing.T) {
	r := Compute(Context{Regime: RegimeGST, GSTScheme: GSTRegular, InterState: true}, []Line{{Quantity: 1, UnitPrice: 1000, TaxRate: 5, CessRate: 12}})
	if !near(r.IGSTTotal, 50) || r.CGSTTotal != 0 || !near(r.CessTotal, 120) || !near(r.Total, 1170) {
		t.Fatalf("unexpected inter-state GST: %+v", r)
	}
}

func TestGSTCompositionCollectsNoTax(t *testing.T) {
	ctx := Context{Regime: RegimeGST, GSTScheme: GSTComposition}
	r := Compute(ctx, []Line{{Quantity: 1, UnitPrice: 100, TaxRate: 18, CessRate: 5}})
	if r.TaxTotal != 0 || r.CessTotal != 0 || !near(r.Total, 100) || ctx.ChargesTax() {
		t.Fatalf("composition must not charge tax: %+v", r)
	}
}

func TestUAEVATStandardRateIgnoresGSTSlab(t *testing.T) {
	ctx := Context{Regime: RegimeVAT, Country: "AE"}
	r := Compute(ctx, []Line{
		{Quantity: 3, UnitPrice: 33.33, TaxRate: 18}, // GST slab left on product
		{Quantity: 1, UnitPrice: 200, Category: "zero_rated"},
		{Quantity: 1, UnitPrice: 50, Category: "exempt"},
	})
	if r.Lines[0].TaxRate != 5 || r.Lines[0].Category != CategoryStandard {
		t.Fatalf("standard line must use 5%%: %+v", r.Lines[0])
	}
	// 99.99 * 5% = 4.9995 -> 5.00 (rounded per line to fils)
	if !near(r.Lines[0].Tax, 5) {
		t.Fatalf("per-line rounding: got %v", r.Lines[0].Tax)
	}
	if r.Lines[1].Tax != 0 || r.Lines[1].Category != CategoryZeroRated || r.Lines[2].Category != CategoryExempt {
		t.Fatalf("zero/exempt lines: %+v %+v", r.Lines[1], r.Lines[2])
	}
	if r.CGSTTotal+r.SGSTTotal+r.IGSTTotal != 0 || !near(r.TaxTotal, 5) {
		t.Fatalf("VAT must not populate GST components: %+v", r)
	}
}

func TestVATOverrideRateAndReverseCharge(t *testing.T) {
	r := Compute(Context{Regime: RegimeVAT, Country: "SA"}, []Line{{Quantity: 1, UnitPrice: 100}})
	if !near(r.TaxTotal, 15) {
		t.Fatalf("Saudi standard rate 15%%: %+v", r)
	}
	rc := Compute(Context{Regime: RegimeVAT, Country: "AE", ReverseCharge: true}, []Line{{Quantity: 1, UnitPrice: 100}})
	if rc.TaxTotal != 0 || rc.Lines[0].TaxRate != 5 {
		t.Fatalf("reverse charge records rate but charges nothing: %+v", rc.Lines[0])
	}
}

func TestOmanUsesThreeDecimals(t *testing.T) {
	r := Compute(Context{Regime: RegimeVAT, Country: "OM"}, []Line{{Quantity: 1, UnitPrice: 1.2345}})
	if !near(r.TaxTotal, 0.062) { // 0.061725 -> 0.062 baisa
		t.Fatalf("OMR rounding: %v", r.TaxTotal)
	}
}

func TestTRNValidation(t *testing.T) {
	ae, _ := ProfileFor("ae")
	if !ae.ValidNumber("100123456700003") || ae.ValidNumber("200123456700003") || ae.ValidNumber("10012345") {
		t.Fatal("UAE TRN format check failed")
	}
	sa, _ := ProfileFor("SA")
	if !sa.ValidNumber("300000000000003") || sa.ValidNumber("300000000000001") {
		t.Fatal("Saudi VAT number format check failed")
	}
}

func TestParseRegimeDefaultsToNone(t *testing.T) {
	if ParseRegime("VAT") != RegimeVAT || ParseRegime("") != RegimeNone || ParseRegime("sales_tax") != RegimeNone {
		t.Fatal("ParseRegime")
	}
}

func TestComputeDocumentNonVATKeepsLegacyArithmetic(t *testing.T) {
	d := ComputeDocument(Context{Regime: RegimeGST, GSTScheme: GSTRegular}, []Line{{Quantity: 1, UnitPrice: 100, TaxRate: 18}}, 10, 5)
	// tax on 100, then -10 +5 after tax
	if !near(d.TaxTotal, 18) || !near(d.GrandTotal, 113) {
		t.Fatalf("legacy GST arithmetic changed: %+v", d)
	}
	n := ComputeDocument(Context{Regime: RegimeNone}, []Line{{Quantity: 1, UnitPrice: 100, TaxRate: 18}}, 10, 5)
	if n.TaxTotal != 0 || !near(n.GrandTotal, 95) {
		t.Fatalf("none regime changed: %+v", n)
	}
}

func TestComputeDocumentVATDiscountBeforeTaxAndTaxedCharges(t *testing.T) {
	ctx := Context{Regime: RegimeVAT, Country: "AE"}
	d := ComputeDocument(ctx, []Line{
		{Quantity: 1, UnitPrice: 300},
		{Quantity: 1, UnitPrice: 100, Category: "zero_rated"},
	}, 40, 20)
	// discount 40 apportioned 30/10 -> taxable 270 & 90; VAT 13.50 on 270.
	if !near(d.Lines[0].Taxable, 270) || !near(d.Lines[1].Taxable, 90) {
		t.Fatalf("apportionment: %+v", d.Lines)
	}
	if !near(d.Lines[0].Tax, 13.5) || d.Lines[1].Tax != 0 {
		t.Fatalf("line VAT: %+v", d.Lines)
	}
	// charges 20 + 1.00 VAT
	if !near(d.ChargesTax, 1) || !near(d.TaxTotal, 14.5) || !near(d.GrandTotal, 270+13.5+90+20+1) {
		t.Fatalf("document totals: %+v", d)
	}
}

func TestComputeDocumentVATDiscountRemainderHasNoDrift(t *testing.T) {
	d := ComputeDocument(Context{Regime: RegimeVAT, Country: "AE"}, []Line{
		{Quantity: 1, UnitPrice: 10}, {Quantity: 1, UnitPrice: 10}, {Quantity: 1, UnitPrice: 10},
	}, 10, 0)
	if !near(d.TaxableTotal, 20) {
		t.Fatalf("discount must be fully allocated: %v", d.TaxableTotal)
	}
}

func TestExportCategoryIsZeroRated(t *testing.T) {
	r := Compute(Context{Regime: RegimeVAT, Country: "SA"}, []Line{{Quantity: 1, UnitPrice: 100, Category: "exports"}})
	if r.TaxTotal != 0 || r.Lines[0].Category != CategoryExport {
		t.Fatalf("export line: %+v", r.Lines[0])
	}
}

func TestKSARoundsVATPerDocument(t *testing.T) {
	ctx := Context{Regime: RegimeVAT, Country: "SA"}
	// Three lines of 0.10: per-line VAT is 0.02 each (0.015 rounded up) = 0.06,
	// but ZATCA rounds the category total: 0.30 × 15% = 0.045 → 0.05.
	d := ComputeDocument(ctx, []Line{{Quantity: 1, UnitPrice: 0.1}, {Quantity: 1, UnitPrice: 0.1}, {Quantity: 1, UnitPrice: 0.1}}, 0, 0)
	if !near(d.TaxTotal, 0.05) || !near(d.GrandTotal, 0.35) || !near(d.Lines[0].Tax, 0.02) {
		t.Fatalf("KSA rounding: tax %v total %v line %v", d.TaxTotal, d.GrandTotal, d.Lines[0].Tax)
	}
	ae := ComputeDocument(Context{Regime: RegimeVAT, Country: "AE"}, []Line{{Quantity: 1, UnitPrice: 0.1}, {Quantity: 1, UnitPrice: 0.1}, {Quantity: 1, UnitPrice: 0.1}}, 0, 0)
	if !near(ae.TaxTotal, 0.03) { // UAE keeps per-line rounding: 3 × 0.005 → 0.01
		t.Fatalf("UAE rounding changed: %v", ae.TaxTotal)
	}
}
