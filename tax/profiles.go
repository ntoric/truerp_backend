// Package tax is TruERP's tax engine. It is pure (no database access) so the
// rules for every regime can be unit-tested directly; controllers load the
// business's TaxSettings, build a Context and call Compute.
//
// Regimes:
//   - none: the historical behaviour — sales are billed tax-free. Stores that
//     never open Tax settings keep billing exactly as before.
//   - gst:  India GST. Regular taxpayers charge CGST+SGST (intra-state) or
//     IGST (inter-state) plus cess; composition dealers issue bills of supply
//     and collect no tax.
//   - vat:  GCC VAT, driven by a per-country Profile (UAE first).
package tax

import (
	"regexp"
	"strings"
)

type Regime string

const (
	RegimeNone Regime = "none"
	RegimeGST  Regime = "gst"
	RegimeVAT  Regime = "vat"
)

// ParseRegime normalises a stored/client value; unknown values mean none.
func ParseRegime(s string) Regime {
	switch Regime(strings.ToLower(strings.TrimSpace(s))) {
	case RegimeGST:
		return RegimeGST
	case RegimeVAT:
		return RegimeVAT
	default:
		return RegimeNone
	}
}

// GST registration schemes.
const (
	GSTRegular     = "regular"
	GSTComposition = "composition"
)

// Composition categories and their tax rates on turnover (CGST+SGST combined),
// per Rule 7 of the CGST Rules.
var CompositionRates = map[string]float64{
	"manufacturer": 1,
	"trader":       1,
	"restaurant":   5,
	"service":      6,
}

// VAT line categories. They decide both the rate charged and which box of
// the VAT return the line is reported in.
const (
	CategoryStandard   = "standard"
	CategoryZeroRated  = "zero_rated"
	CategoryExempt     = "exempt"
	CategoryOutOfScope = "out_of_scope"
	// CategoryExport is a zero-rated export of goods or services. It is
	// charged at 0% like zero_rated, but SA/BH/OM returns report exports in
	// their own box (UAE VAT-201 reports both in box 4).
	CategoryExport = "export"
)

// IsZeroCharged reports categories that carry no VAT on the document.
func IsZeroCharged(category string) bool {
	switch NormalizeCategory(category) {
	case CategoryZeroRated, CategoryExport, CategoryExempt, CategoryOutOfScope:
		return true
	}
	return false
}

func NormalizeCategory(s string) string {
	switch strings.ToLower(strings.TrimSpace(strings.ReplaceAll(s, "-", "_"))) {
	case CategoryZeroRated, "zero", "zero_rate":
		return CategoryZeroRated
	case CategoryExempt:
		return CategoryExempt
	case CategoryOutOfScope, "outside_scope", "oos":
		return CategoryOutOfScope
	case CategoryExport, "exports", "zero_rated_export":
		return CategoryExport
	case CategoryStandard:
		return CategoryStandard
	default:
		return ""
	}
}

// Region is a sub-national area used as place of supply (UAE emirates).
type Region struct {
	Code string `json:"code"`
	Name string `json:"name"`
}

// Profile describes one country's VAT system.
type Profile struct {
	Country      string   `json:"country"` // ISO 3166-1 alpha-2
	Name         string   `json:"name"`
	Currency     string   `json:"currency"` // ISO 4217
	StandardRate float64  `json:"standard_rate"`
	TaxLabel     string   `json:"tax_label"`    // printed tax name, e.g. "VAT"
	NumberLabel  string   `json:"number_label"` // registration number label, e.g. "TRN"
	NumberHint   string   `json:"number_hint"`
	Regions      []Region `json:"regions,omitempty"`
	RegionLabel  string   `json:"region_label,omitempty"`
	ReturnForm   string   `json:"return_form,omitempty"` // e.g. "VAT-201"; empty = generic summary
	// DocumentVATRounding: VAT is rounded once per rate on the document's
	// taxable total (KSA / ZATCA BR-S-09) instead of summing rounded lines.
	DocumentVATRounding bool `json:"document_vat_rounding,omitempty"`
	numberRe            *regexp.Regexp
}

// ValidNumber checks the format of a VAT registration number.
func (p Profile) ValidNumber(n string) bool {
	n = strings.TrimSpace(n)
	if p.numberRe == nil {
		return n != ""
	}
	return p.numberRe.MatchString(n)
}

// HasRegion reports whether code is one of the profile's regions.
func (p Profile) HasRegion(code string) bool {
	for _, r := range p.Regions {
		if strings.EqualFold(r.Code, code) {
			return true
		}
	}
	return false
}

// UAE emirates, in the order of the FTA VAT-201 boxes 1a–1g.
var UAEEmirates = []Region{
	{"AUH", "Abu Dhabi"},
	{"DXB", "Dubai"},
	{"SHJ", "Sharjah"},
	{"AJM", "Ajman"},
	{"UAQ", "Umm Al Quwain"},
	{"RAK", "Ras Al Khaimah"},
	{"FUJ", "Fujairah"},
}

var profiles = map[string]Profile{
	"AE": {
		Country: "AE", Name: "United Arab Emirates", Currency: "AED", StandardRate: 5,
		TaxLabel: "VAT", NumberLabel: "TRN", NumberHint: "15 digits, starts with 100",
		Regions: UAEEmirates, RegionLabel: "Emirate", ReturnForm: "VAT-201",
		numberRe: regexp.MustCompile(`^100\d{12}$`),
	},
	"SA": {
		Country: "SA", Name: "Saudi Arabia", Currency: "SAR", StandardRate: 15,
		TaxLabel: "VAT", NumberLabel: "VAT No.", NumberHint: "15 digits, starts and ends with 3", ReturnForm: "ZATCA VAT return", DocumentVATRounding: true,
		numberRe: regexp.MustCompile(`^3\d{13}3$`),
	},
	"OM": {
		Country: "OM", Name: "Oman", Currency: "OMR", StandardRate: 5,
		TaxLabel: "VAT", NumberLabel: "VATIN", NumberHint: "OM followed by 10 digits", ReturnForm: "Oman VAT return",
		numberRe: regexp.MustCompile(`^OM\d{10}$`),
	},
	"BH": {
		Country: "BH", Name: "Bahrain", Currency: "BHD", StandardRate: 10,
		TaxLabel: "VAT", NumberLabel: "VAT Account No.", NumberHint: "15 digits", ReturnForm: "NBR VAT return",
		numberRe: regexp.MustCompile(`^\d{15}$`),
	},
}

// ProfileFor returns the VAT profile for an ISO country code.
func ProfileFor(country string) (Profile, bool) {
	p, ok := profiles[strings.ToUpper(strings.TrimSpace(country))]
	return p, ok
}

// Profiles lists every supported VAT country, UAE first.
func Profiles() []Profile {
	return []Profile{profiles["AE"], profiles["SA"], profiles["OM"], profiles["BH"]}
}

// CurrencyFor is the document currency for a regime/country.
func CurrencyFor(regime Regime, country string) string {
	if regime == RegimeVAT {
		if p, ok := ProfileFor(country); ok {
			return p.Currency
		}
	}
	return "INR"
}

// CurrencySymbol is the prefix printed before amounts.
func CurrencySymbol(currency string) string {
	switch strings.ToUpper(currency) {
	case "", "INR":
		return "₹"
	default:
		return strings.ToUpper(currency)
	}
}

// CurrencyDecimals: GCC currencies OMR and BHD use 3 decimals (baisa/fils).
func CurrencyDecimals(currency string) int {
	switch strings.ToUpper(currency) {
	case "OMR", "BHD", "KWD":
		return 3
	default:
		return 2
	}
}
