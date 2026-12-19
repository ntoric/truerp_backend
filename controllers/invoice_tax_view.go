package controllers

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"truerp/models"
	"truerp/tax"
)

// invoiceTaxView is how an invoice's tax is presented on printed documents.
// It is derived from the regime snapshot stored on the invoice, so reprints
// of old documents never change when the business changes its tax settings.
type invoiceTaxView struct {
	Regime        tax.Regime
	IsVAT         bool
	TaxLabel      string // "GST" / "VAT"
	Currency      string // ISO 4217
	Symbol        string // "₹" / "AED"
	Decimals      int
	SellerIDLabel string // "GSTIN" / "TRN"
	SellerID      string
	PartyIDLabel  string // "GSTIN/UIN" / "TRN"
	Country       string
}

func invoiceTaxViewFor(inv models.Invoice, biz *models.Business) invoiceTaxView {
	regime := tax.ParseRegime(inv.TaxRegime)
	v := invoiceTaxView{Regime: regime, TaxLabel: "GST", Currency: "INR", Symbol: "₹", Decimals: 2,
		SellerIDLabel: "GSTIN", PartyIDLabel: "GSTIN/UIN"}
	if biz != nil {
		v.SellerID = biz.GSTIN
	}
	if regime != tax.RegimeVAT {
		return v
	}
	s := loadTaxSettings(inv.UserID)
	v.IsVAT = true
	v.Country = s.Country
	v.Currency = inv.Currency
	if v.Currency == "" {
		v.Currency = tax.CurrencyFor(tax.RegimeVAT, s.Country)
	}
	v.Symbol = tax.CurrencySymbol(v.Currency)
	v.Decimals = tax.CurrencyDecimals(v.Currency)
	v.TaxLabel = "VAT"
	v.SellerIDLabel = "TRN"
	v.PartyIDLabel = "TRN"
	if p, ok := tax.ProfileFor(s.Country); ok {
		v.TaxLabel = p.TaxLabel
		v.SellerIDLabel = p.NumberLabel
		v.PartyIDLabel = p.NumberLabel
	}
	v.SellerID = s.VATNumber
	return v
}

// partyID is the buyer's registration number for this regime.
func (v invoiceTaxView) partyID(p models.Party) string {
	if v.IsVAT {
		return strings.TrimSpace(p.TRN)
	}
	return strings.TrimSpace(p.GSTIN)
}

// num formats an amount with the currency's decimals (whole numbers stay
// bare for INR, matching the existing invoice style).
func (v invoiceTaxView) num(x float64) string {
	if !v.IsVAT {
		return formatINR(x)
	}
	return strconv.FormatFloat(tax.RoundTo(x, v.Decimals), 'f', v.Decimals, 64)
}

// money is num with the currency prefix, e.g. "₹ 100" / "AED 105.00".
func (v invoiceTaxView) money(x float64) string {
	return v.Symbol + " " + v.num(x)
}

// words renders the total in words for the document's currency.
func (v invoiceTaxView) words(amount float64) string {
	if !v.IsVAT {
		return amountWordsRupees(amount)
	}
	return amountWordsForCurrency(amount, v.Currency)
}

// invoiceDocumentTitleFor is the printed heading. Tax-free and composition
// invoices stay bills of supply (see invoiceDocumentTitle); invoices on which
// GST or VAT is charged are tax invoices, as the law requires.
func invoiceDocumentTitleFor(inv models.Invoice) string {
	t := strings.ToLower(strings.TrimSpace(inv.InvoiceType))
	switch tax.ParseRegime(inv.TaxRegime) {
	case tax.RegimeVAT:
		if t == "export" {
			return "EXPORT INVOICE"
		}
		return "TAX INVOICE"
	case tax.RegimeGST:
		if t == "tax_invoice" {
			return "TAX INVOICE"
		}
	}
	return invoiceDocumentTitle(inv.InvoiceType)
}

// placeOfSupplyLabel renders the place of supply for the invoice's regime.
func placeOfSupplyLabel(inv models.Invoice) string {
	if tax.ParseRegime(inv.TaxRegime) == tax.RegimeVAT {
		code := strings.ToUpper(strings.TrimSpace(inv.PlaceOfSupply))
		for _, r := range tax.UAEEmirates {
			if r.Code == code {
				return r.Name
			}
		}
		return code
	}
	return placeOfSupplyText(inv)
}

type currencyUnits struct {
	major, minor string
	minorPerMajor int64
}

var gccCurrencyUnits = map[string]currencyUnits{
	"AED": {"UAE Dirhams", "Fils", 100},
	"SAR": {"Saudi Riyals", "Halalas", 100},
	"OMR": {"Omani Rials", "Baisa", 1000},
	"BHD": {"Bahraini Dinars", "Fils", 1000},
	"QAR": {"Qatari Riyals", "Dirhams", 100},
	"KWD": {"Kuwaiti Dinars", "Fils", 1000},
	"USD": {"US Dollars", "Cents", 100},
	"EUR": {"Euros", "Cents", 100},
	"GBP": {"Pounds Sterling", "Pence", 100},
}

// numberToWordsIntl spells a whole number with the international system
// (billion, million, thousand), used for GCC currencies.
func numberToWordsIntl(n int64) string {
	if n <= 0 {
		return ""
	}
	var parts []string
	for _, scale := range []struct {
		div  int64
		name string
	}{{1_000_000_000, "Billion"}, {1_000_000, "Million"}, {1_000, "Thousand"}} {
		if q := n / scale.div; q > 0 {
			parts = append(parts, numberToWordsIntl(q)+" "+scale.name)
			n %= scale.div
		}
	}
	if hundred := n / 100; hundred > 0 {
		parts = append(parts, inrOnes[hundred]+" Hundred")
		n %= 100
	}
	if n > 0 {
		parts = append(parts, inrBelowHundred(n))
	}
	return strings.Join(parts, " ")
}

// amountWordsForCurrency: "One Hundred Five UAE Dirhams and Twenty Five Fils".
func amountWordsForCurrency(amount float64, currency string) string {
	u, ok := gccCurrencyUnits[strings.ToUpper(currency)]
	if !ok {
		return amountWordsRupees(amount)
	}
	scaled := int64(math.Round(math.Abs(amount) * float64(u.minorPerMajor)))
	major, minor := scaled/u.minorPerMajor, scaled%u.minorPerMajor
	words := numberToWordsIntl(major)
	if words == "" {
		words = "Zero"
	}
	out := fmt.Sprintf("%s %s", words, u.major)
	if minor > 0 {
		out += fmt.Sprintf(" and %s %s", numberToWordsIntl(minor), u.minor)
	}
	return out
}

// vatRateSuffix is " (5%)" when every VAT-bearing line shares one rate.
func vatRateSuffix(inv models.Invoice) string {
	rate := -1.0
	for _, it := range inv.Items {
		if it.TaxAmount == 0 {
			continue
		}
		if rate >= 0 && it.TaxRate != rate {
			return ""
		}
		rate = it.TaxRate
	}
	if rate <= 0 {
		return ""
	}
	return " (" + formatINR(rate) + "%)"
}
