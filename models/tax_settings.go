package models

import (
	"time"

	"github.com/google/uuid"
)

// TaxSettings is a business's tax configuration (one row per business
// owner). A missing row, or Regime "none", keeps the historical tax-free
// billing, so existing stores are unaffected until they opt in.
type TaxSettings struct {
	ID     uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex"`

	// Regime: none | gst | vat
	Regime string `json:"regime" gorm:"default:'none'"`

	// --- GST (India). GSTIN and state come from the Business profile. ---
	GSTScheme           string     `json:"gst_scheme" gorm:"default:'regular'"` // regular | composition
	CompositionCategory string     `json:"composition_category"`                // manufacturer | trader | restaurant | service
	CompositionFrom     *time.Time `json:"composition_from,omitempty"`

	// --- VAT (GCC). ---
	Country string `json:"country"` // ISO alpha-2: AE, SA, OM, BH
	// TRN / VAT registration number printed on tax invoices.
	VATNumber string `json:"vat_number"`
	// Region is the business's establishment region (UAE emirate code) and
	// the default place of supply for VAT-201 box 1.
	Region string `json:"region"`
	// VATRate overrides the country's standard rate (0 = country default).
	VATRate float64 `json:"vat_rate" gorm:"default:0"`

	// EffectiveFrom is when the current regime started; reports before this
	// date still read the snapshot stored on each document.
	EffectiveFrom *time.Time `json:"effective_from,omitempty"`
	UpdatedBy     string     `json:"updated_by"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}
