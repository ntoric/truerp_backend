package controllers

import (
	"fmt"
	"strings"
	"truerp/tax"
)

// subscriptionCurrencies are the currencies a plan can be priced in. INR is
// the default; the rest cover the GCC markets plus common billing currencies.
var subscriptionCurrencies = []string{"INR", "AED", "SAR", "OMR", "BHD", "QAR", "KWD", "USD", "EUR", "GBP"}

// normalizeSubscriptionCurrency upper-cases a plan currency, defaulting to
// INR, and rejects codes TruERP cannot bill in.
func normalizeSubscriptionCurrency(code string) (string, error) {
	code = strings.ToUpper(strings.TrimSpace(code))
	if code == "" {
		return "INR", nil
	}
	for _, c := range subscriptionCurrencies {
		if c == code {
			return code, nil
		}
	}
	return "", fmt.Errorf("Currency must be one of %s", strings.Join(subscriptionCurrencies, ", "))
}

// subRound rounds a subscription amount to its currency's minor unit
// (2 decimals for INR — identical to roundMoney — 3 for OMR/BHD/KWD).
func subRound(currency string, v float64) float64 {
	return tax.RoundTo(v, tax.CurrencyDecimals(subCurrency(currency)))
}

// subCurrency treats rows saved without a currency as INR.
func subCurrency(currency string) string {
	if c := strings.ToUpper(strings.TrimSpace(currency)); c != "" {
		return c
	}
	return "INR"
}

// isExportCurrency: TruERP is an Indian supplier, so billing in any other
// currency is an export of services (zero-rated under LUT).
func isExportCurrency(currency string) bool { return subCurrency(currency) != "INR" }
