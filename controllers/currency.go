package controllers

import (
	"strconv"
	"strings"
	"sync"
	"time"
	"truerp/tax"

	"github.com/google/uuid"
)

// money formats amounts for business-facing documents and messages in the
// business's currency. For INR (tax-free and GST stores) every method
// reproduces the exact strings TruERP printed before currencies existed
// ("₹12.50", "Rs. 12.50", Indian digit grouping), so Indian stores see no
// change; VAT stores get their country's currency ("AED 12.50").
type money struct {
	Currency string // ISO 4217
	Decimals int
}

var inrMoney = money{Currency: "INR", Decimals: 2}

// moneyForCurrency builds a formatter for a document's currency snapshot;
// an empty snapshot (legacy rows, tax-free stores) is INR.
func moneyForCurrency(currency string) money {
	currency = strings.ToUpper(strings.TrimSpace(currency))
	if currency == "" || currency == "INR" {
		return inrMoney
	}
	return money{Currency: currency, Decimals: tax.CurrencyDecimals(currency)}
}

// moneyForUser is the business's current currency (from its tax settings).
// Use it for documents that have no currency snapshot of their own
// (statements, reports, notifications, labels).
// It is cached briefly per business because bulk senders (campaigns,
// scheduled messages) call it once per recipient; saving tax settings
// clears the cache.
func moneyForUser(userID uuid.UUID) money {
	if v, ok := moneyCache.Load(userID); ok {
		if e := v.(moneyCacheEntry); time.Since(e.at) < moneyCacheTTL {
			return e.m
		}
	}
	s := loadTaxSettings(userID)
	m := moneyForCurrency(tax.CurrencyFor(tax.ParseRegime(s.Regime), s.Country))
	moneyCache.Store(userID, moneyCacheEntry{m: m, at: time.Now()})
	return m
}

type moneyCacheEntry struct {
	m  money
	at time.Time
}

const moneyCacheTTL = time.Minute

var moneyCache sync.Map // uuid.UUID -> moneyCacheEntry

// forgetMoney drops a business's cached currency (after its tax settings change).
func forgetMoney(userID uuid.UUID) { moneyCache.Delete(userID) }

// moneyForDoc prefers a document's currency snapshot, else the business's.
func moneyForDoc(currency string, userID uuid.UUID) money {
	if strings.TrimSpace(currency) != "" {
		return moneyForCurrency(currency)
	}
	return moneyForUser(userID)
}

func (m money) isINR() bool { return m.Currency == "" || m.Currency == "INR" }

// Sym is the prefix written directly before a number: "₹" or "AED ".
func (m money) Sym() string {
	if m.isINR() {
		return "₹"
	}
	return m.Currency + " "
}

// PDFSym is Sym for fpdf core fonts, which cannot draw "₹": "Rs. " or "AED ".
func (m money) PDFSym() string {
	if m.isINR() {
		return "Rs. "
	}
	return m.Currency + " "
}

// Num is the plain number with the currency's decimals ("%.2f" for INR).
func (m money) Num(v float64) string {
	return strconv.FormatFloat(tax.RoundTo(v, m.Decimals), 'f', m.Decimals, 64)
}

// Grouped is the number with digit grouping: Indian lakh/crore grouping for
// INR (formatINRAmount), international thousands grouping otherwise.
func (m money) Grouped(v float64) string {
	if m.isINR() {
		return formatINRAmount(v)
	}
	neg := v < 0
	if neg {
		v = -v
	}
	s := m.Num(v)
	intPart, frac := s, ""
	if i := strings.IndexByte(s, '.'); i >= 0 {
		intPart, frac = s[:i], s[i:]
	}
	var b strings.Builder
	for i, r := range intPart {
		if i > 0 && (len(intPart)-i)%3 == 0 {
			b.WriteByte(',')
		}
		b.WriteRune(r)
	}
	out := b.String() + frac
	if neg {
		out = "-" + out
	}
	return out
}

// Text is the amount with its symbol: "₹12.50" / "AED 12.50".
func (m money) Text(v float64) string { return m.Sym() + m.Num(v) }

// GroupedText is Text with digit grouping: "₹1,23,456.00" / "AED 123,456.00".
func (m money) GroupedText(v float64) string { return m.Sym() + m.Grouped(v) }

// PDF is the amount for fpdf: "Rs. 12.50" / "AED 12.50".
func (m money) PDF(v float64) string { return m.PDFSym() + m.Num(v) }

// Label is the bare currency marker used in field labels: "₹" / "AED".
func (m money) Label() string {
	if m.isINR() {
		return "₹"
	}
	return m.Currency
}

// partyTaxID is the party's registration number line for the document's
// currency: GSTIN for INR documents, the VAT number (e.g. TRN) otherwise.
func partyTaxID(m money, gstin, trn string) (label, value string) {
	if m.isINR() {
		return "GSTIN", gstin
	}
	for _, p := range tax.Profiles() {
		if p.Currency == m.Currency {
			return p.NumberLabel, trn
		}
	}
	return "TRN", trn
}

// currencyPlaceholder is the {currency} message value: "₹" for INR (so
// "{currency}{amount}" reads "₹1,250.00" as before) or "AED " otherwise.
func currencyPlaceholder(m money) string { return m.Sym() }

// localizeRupee swaps a literal "₹" in text built for INR (audit rule
// texts, saved message templates) for the business's currency symbol.
func localizeRupee(m money, s string) string {
	if m.isINR() {
		return s
	}
	return strings.ReplaceAll(s, "₹", m.Sym())
}
