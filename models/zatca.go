package models

import (
	"time"

	"github.com/google/uuid"
)

// ZatcaSettings is a Saudi business's FATOORA (ZATCA e-invoicing) setup:
// the seller's national address, its e-invoicing unit (EGS) identity, the
// cryptographic stamp credentials and the invoice hash chain. One row per
// business owner.
type ZatcaSettings struct {
	ID     uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex"`

	// Enabled: sign and submit documents (Phase 2). When off, Saudi invoices
	// still print the Phase 1 QR code.
	Enabled     bool   `json:"enabled" gorm:"default:false"`
	Environment string `json:"environment" gorm:"default:'developer'"` // developer | simulation | production

	// Seller (as printed on the e-invoice). VAT number comes from TaxSettings.
	SellerName     string `json:"seller_name"`
	IDScheme       string `json:"id_scheme" gorm:"default:'CRN'"` // CRN, MOM, MLS, SAG, 700, OTH
	IDNumber       string `json:"id_number"`                      // commercial registration etc.
	Street         string `json:"street"`
	BuildingNumber string `json:"building_number"` // 4 digits
	District       string `json:"district"`
	City           string `json:"city"`
	PostalCode     string `json:"postal_code"` // 5 digits

	// EGS unit identity (CSR).
	CommonName   string `json:"common_name"`
	SerialNumber string `json:"serial_number"` // 1-TruERP|2-<version>|3-<uuid>
	BranchName   string `json:"branch_name"`
	InvoiceTypes string `json:"invoice_types" gorm:"default:'1100'"`
	Industry     string `json:"industry"`

	// Exemption reason codes (VATEX-SA-…) for 0% lines, by VAT category.
	ZeroRatedCode string `json:"zero_rated_code" gorm:"default:'VATEX-SA-35'"`
	ExportCode    string `json:"export_code" gorm:"default:'VATEX-SA-32'"`
	ExemptCode    string `json:"exempt_code" gorm:"default:'VATEX-SA-29'"`

	// Onboarding state.
	Status       string     `json:"status" gorm:"default:'not_onboarded'"` // not_onboarded | onboarded | failed
	StatusDetail string     `json:"status_detail" gorm:"type:text"`
	OnboardedAt  *time.Time `json:"onboarded_at,omitempty"`
	CertExpiry   *time.Time `json:"cert_expiry,omitempty"`

	// Secrets: never serialized.
	PrivateKeyEnc       string `json:"-" gorm:"column:private_key_enc;type:text"`
	ComplianceRequestID string `json:"-"`
	ComplianceToken     string `json:"-" gorm:"type:text"`
	ComplianceSecretEnc string `json:"-" gorm:"type:text"`
	ProductionToken     string `json:"-" gorm:"type:text"`
	ProductionSecretEnc string `json:"-" gorm:"type:text"`

	// Hash chain: last invoice counter value and hash issued by this unit.
	ICV int64  `json:"icv" gorm:"default:0"`
	PIH string `json:"-" gorm:"type:text"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ZatcaDocument is one e-invoice (invoice or credit note) issued to ZATCA:
// the signed XML, its place in the hash chain and its submission status.
type ZatcaDocument struct {
	ID            uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index"`
	InvoiceID     *uuid.UUID `json:"invoice_id,omitempty" gorm:"type:uuid;index"`
	SalesReturnID *uuid.UUID `json:"sales_return_id,omitempty" gorm:"type:uuid;index"`
	Number        string     `json:"number"`
	DocType       string     `json:"doc_type"` // 388 invoice, 381 credit note, 383 debit note
	Simplified    bool       `json:"simplified"`
	UUID          string     `json:"uuid" gorm:"index"`
	ICV           int64      `json:"icv" gorm:"index"`
	PIH           string     `json:"-" gorm:"type:text"`
	Hash          string     `json:"hash" gorm:"type:text"`
	XML           string     `json:"-" gorm:"type:text"`
	ClearedXML    string     `json:"-" gorm:"type:text"`
	QR            string     `json:"qr" gorm:"type:text"`
	Total         float64    `json:"total"`
	VAT           float64    `json:"vat"`
	// Status: pending | reported | cleared | rejected | failed
	Status      string     `json:"status" gorm:"default:'pending';index"`
	Messages    string     `json:"messages" gorm:"type:text"` // JSON list of ZATCA validation messages
	Attempts    int        `json:"attempts" gorm:"default:0"`
	LastError   string     `json:"last_error" gorm:"type:text"`
	SubmittedAt *time.Time `json:"submitted_at,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}
