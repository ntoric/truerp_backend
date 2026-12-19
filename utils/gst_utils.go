package utils

import (
	"regexp"
	"strings"
)

// Indian state codes for GST
var StateCodes = map[string]string{
	"01": "Jammu and Kashmir",
	"02": "Himachal Pradesh",
	"03": "Punjab",
	"04": "Chandigarh",
	"05": "Uttarakhand",
	"06": "Haryana",
	"07": "Delhi",
	"08": "Rajasthan",
	"09": "Uttar Pradesh",
	"10": "Bihar",
	"11": "Sikkim",
	"12": "Arunachal Pradesh",
	"13": "Nagaland",
	"14": "Manipur",
	"15": "Mizoram",
	"16": "Tripura",
	"17": "Meghalaya",
	"18": "Assam",
	"19": "West Bengal",
	"20": "Jharkhand",
	"21": "Odisha",
	"22": "Chhattisgarh",
	"23": "Madhya Pradesh",
	"24": "Gujarat",
	"25": "Daman and Diu",
	"26": "Dadra and Nagar Haveli",
	"27": "Maharashtra",
	"28": "Andhra Pradesh",
	"29": "Karnataka",
	"30": "Goa",
	"31": "Lakshadweep",
	"32": "Kerala",
	"33": "Tamil Nadu",
	"34": "Puducherry",
	"35": "Andaman and Nicobar Islands",
	"36": "Telangana",
	"37": "Andhra Pradesh (New)",
	"38": "Ladakh",
}

// ValidateGSTIN validates a GSTIN (Goods and Services Tax Identification Number)
// Format: 2 character state code + 10 digit PAN + 1 character entity code + 1 alphanumeric character + 1 check digit
// Example: 27ABCDE1234F1Z5
func ValidateGSTIN(gstin string) bool {
	if gstin == "" {
		return false
	}

	// Remove any spaces and convert to uppercase
	gstin = strings.ToUpper(strings.TrimSpace(gstin))

	// Check length (should be 15 characters)
	if len(gstin) != 15 {
		return false
	}

	// Check if all characters are alphanumeric
	matched, _ := regexp.MatchString(`^[0-9A-Z]{15}$`, gstin)
	if !matched {
		return false
	}

	// Validate state code (first 2 characters)
	stateCode := gstin[0:2]
	if _, valid := StateCodes[stateCode]; !valid {
		return false
	}

	// Validate PAN (characters 3-12) - should be 10 characters following PAN format
	pan := gstin[2:12]
	if !validatePAN(pan) {
		return false
	}

	// 13th character: registration number for this PAN in the state (1-9, A-Z).
	if c := gstin[12]; c == '0' {
		return false
	}

	// 14th character is "Z" by default; 15th is the check digit.
	return calculateCheckDigit(gstin[0:14]) == gstin[14:15]
}

// validatePAN validates the PAN portion of GSTIN
func validatePAN(pan string) bool {
	// PAN format: 5 letters + 4 digits + 1 letter
	matched, _ := regexp.MatchString(`^[A-Z]{5}[0-9]{4}[A-Z]$`, pan)
	return matched
}

const gstinCharset = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZ"

// calculateCheckDigit computes the GSTIN check character with the official
// mod-36 algorithm: weights alternate 1, 2; each product contributes its
// quotient and remainder by 36.
func calculateCheckDigit(first14 string) string {
	sum := 0
	for i, ch := range first14 {
		v := strings.IndexRune(gstinCharset, ch)
		if v < 0 {
			return ""
		}
		factor := 1
		if i%2 == 1 {
			factor = 2
		}
		p := v * factor
		sum += p/36 + p%36
	}
	return string(gstinCharset[(36-sum%36)%36])
}

// GetStateCodeFromGSTIN extracts the state code from GSTIN
func GetStateCodeFromGSTIN(gstin string) string {
	if len(gstin) >= 2 {
		return gstin[0:2]
	}
	return ""
}

// GetStateNameFromCode returns the state name for a given state code
func GetStateNameFromCode(code string) string {
	if name, exists := StateCodes[code]; exists {
		return name
	}
	return ""
}

// DeterminePlaceOfSupply determines the place of supply based on buyer and seller state codes
// Returns the state code of the place of supply
func DeterminePlaceOfSupply(buyerStateCode, sellerStateCode string) string {
	// If buyer state is valid, place of supply is buyer's state
	if _, valid := StateCodes[buyerStateCode]; valid {
		return buyerStateCode
	}

	// Fallback to seller's state
	if _, valid := StateCodes[sellerStateCode]; valid {
		return sellerStateCode
	}

	// Default to seller's state code
	return sellerStateCode
}

// IsInterStateTransaction determines if a transaction is inter-state
func IsInterStateTransaction(buyerStateCode, sellerStateCode string) bool {
	return buyerStateCode != sellerStateCode
}

// GetTaxType returns the tax type based on whether transaction is inter-state or intra-state
// Returns "IGST" for inter-state, "CGST_SGST" for intra-state
func GetTaxType(buyerStateCode, sellerStateCode string) string {
	if IsInterStateTransaction(buyerStateCode, sellerStateCode) {
		return "IGST"
	}
	return "CGST_SGST"
}

// CalculateGST calculates GST based on taxable value, tax rate, and tax type
// Returns (CGST, SGST, IGST, TotalTax)
func CalculateGST(taxableValue, taxRate float64, taxType string) (float64, float64, float64, float64) {
	totalTax := taxableValue * (taxRate / 100)

	if taxType == "IGST" {
		return 0, 0, totalTax, totalTax
	}

	// Split equally between CGST and SGST for intra-state
	cgst := totalTax / 2
	sgst := totalTax / 2

	return cgst, sgst, 0, totalTax
}

// FormatGSTIN formats GSTIN in standard format (e.g., 27ABCDE1234F1Z5)
func FormatGSTIN(gstin string) string {
	gstin = strings.ToUpper(strings.TrimSpace(gstin))

	// Add spaces for readability (optional)
	if len(gstin) == 15 {
		return gstin[0:2] + gstin[2:12] + gstin[12:13] + gstin[13:14] + gstin[14:15]
	}

	return gstin
}

// MaskGSTIN masks GSTIN for display purposes (shows first 2 and last 4 characters)
// Example: 27******1Z5
func MaskGSTIN(gstin string) string {
	if len(gstin) != 15 {
		return gstin
	}
	return gstin[0:2] + "********" + gstin[11:15]
}
