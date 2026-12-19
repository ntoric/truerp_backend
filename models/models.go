package models

import (
	"database/sql/driver"
	"fmt"
	"strings"
	"time"

	"truerp/pii"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// AdditionalCharge is a labelled extra charge/expense line shown on a
// document (invoice, quotation, purchase bill). Stored per document as a
// JSON array; the aggregate is kept in the *_additional_charges column.
type AdditionalCharge struct {
	Label  string  `json:"label"`
	Amount float64 `json:"amount"`
}

// NormalizeAdditionalCharges trims labels, defaults empty labels, drops
// zero-amount rows and rejects negative amounts.
func NormalizeAdditionalCharges(items []AdditionalCharge) ([]AdditionalCharge, error) {
	out := make([]AdditionalCharge, 0, len(items))
	for _, item := range items {
		label := strings.TrimSpace(item.Label)
		if item.Amount < 0 {
			return nil, fmt.Errorf("additional charge amount cannot be negative")
		}
		if item.Amount == 0 {
			continue
		}
		if label == "" {
			label = "Additional Charge"
		}
		out = append(out, AdditionalCharge{Label: label, Amount: item.Amount})
	}
	return out, nil
}

// SumAdditionalCharges returns the aggregate of labelled charge rows.
func SumAdditionalCharges(items []AdditionalCharge) float64 {
	total := 0.0
	for _, item := range items {
		total += item.Amount
	}
	return total
}

// FlexibleTime is a custom time type that can parse both date-only (YYYY-MM-DD) and full datetime (ISO 8601) formats
type FlexibleTime struct {
	time.Time
}

// UnmarshalJSON implements custom JSON unmarshaling for FlexibleTime
func (ft *FlexibleTime) UnmarshalJSON(data []byte) error {
	s := string(data)
	if s == "null" || s == `""` {
		return nil
	}
	s = s[1 : len(s)-1] // Remove quotes
	if s == "" {
		ft.Time = time.Time{}
		return nil
	}

	// Try parsing as date-only format (YYYY-MM-DD)
	if t, err := time.Parse("2006-01-02", s); err == nil {
		ft.Time = t
		return nil
	}

	// Try parsing as full datetime format (ISO 8601)
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		ft.Time = t
		return nil
	}

	return fmt.Errorf("cannot parse time: %s", s)
}

// MarshalJSON implements custom JSON marshaling for FlexibleTime
func (ft FlexibleTime) MarshalJSON() ([]byte, error) {
	if ft.Time.IsZero() {
		return []byte("null"), nil
	}
	return []byte(fmt.Sprintf("\"%s\"", ft.Time.Format("2006-01-02"))), nil
}

// Scan implements the sql.Scanner interface for database scanning
func (ft *FlexibleTime) Scan(value interface{}) error {
	if value == nil {
		ft.Time = time.Time{}
		return nil
	}
	if t, ok := value.(time.Time); ok {
		ft.Time = t
		return nil
	}
	return fmt.Errorf("cannot scan %T into FlexibleTime", value)
}

// Value implements the driver.Valuer interface for database storage
func (ft FlexibleTime) Value() (driver.Value, error) {
	if ft.Time.IsZero() {
		return nil, nil
	}
	return ft.Time, nil
}

// Ptr returns a *time.Time or nil when unset/zero.
func (ft *FlexibleTime) Ptr() *time.Time {
	if ft == nil || ft.Time.IsZero() {
		return nil
	}
	t := ft.Time
	return &t
}

type User struct {
	ID       uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	Name     string    `json:"name" gorm:"not null"`
	Email    string    `json:"email" gorm:"unique;not null"`
	Password string    `json:"-" gorm:"not null"`
	Phone    string    `json:"phone"`
	Role     string    `json:"role" gorm:"default:'owner'"`
	// BuiltinRoles is the comma-separated set of built-in roles held; Role is
	// the most privileged of them. Empty means just Role, or, when the user has
	// custom roles (user_roles), custom roles only.
	BuiltinRoles           string         `json:"-" gorm:"default:''"`
	StoreID                *uuid.UUID     `json:"store_id,omitempty" gorm:"type:uuid;index"`
	Store                  *Store         `json:"store,omitempty" gorm:"foreignKey:StoreID"`
	IsStoreOwner           bool           `json:"is_store_owner" gorm:"default:false"`
	TwoFactorEnabled       bool           `json:"two_factor_enabled" gorm:"default:false"`
	TotpSecret             string         `json:"-" gorm:"column:totp_secret"`
	PasswordResetTokenHash string         `json:"-" gorm:"index"`
	PasswordResetExpiresAt *time.Time     `json:"-"`
	MustChangePassword     bool           `json:"must_change_password" gorm:"default:false"`
	IsActive               bool           `json:"is_active" gorm:"default:true"`
	Business               Business       `json:"business,omitempty" gorm:"foreignKey:UserID;constraint:OnDelete:CASCADE;"`
	CreatedAt              time.Time      `json:"created_at"`
	UpdatedAt              time.Time      `json:"updated_at"`
	DeletedAt              gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// Store is a multi-tenant business unit. Operational data is scoped to OwnerUserID.
type Store struct {
	ID            uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	Name          string     `json:"name" gorm:"not null"`
	Code          string     `json:"code" gorm:"uniqueIndex;not null"`
	Description   string     `json:"description"`
	Address       string     `json:"address"`
	City          string     `json:"city"`
	State         string     `json:"state"`
	Pincode       string     `json:"pincode"`
	Phone         string     `json:"phone"`
	Email         string     `json:"email"`
	GSTIN         string     `json:"gstin"`
	PAN           pii.String `json:"pan"`
	StateCode     string     `json:"state_code"`
	BankName      pii.String `json:"bank_name"`
	AccountNumber pii.String `json:"account_number"`
	IFSCCode      pii.String `json:"ifsc_code"`
	UPIID         pii.String `json:"upi_id"`
	OwnerUserID   uuid.UUID  `json:"owner_user_id" gorm:"type:uuid;not null;uniqueIndex"`
	IsActive      bool       `json:"is_active" gorm:"default:true"`
	// When set by a super admin, desktop clients for this store automatically
	// download and install available app updates without prompting.
	ForceUpdate bool `json:"force_update" gorm:"default:false"`
	// AdminRoleManagement: people with the built-in Admin role may manage
	// roles and permissions in this store (roles.manage). Set by super admins.
	AdminRoleManagement bool `json:"admin_role_management" gorm:"default:false"`
	// Last Tauri desktop app version reported by this store's clients.
	AppVersion       string         `json:"app_version"`
	AppVersionSeenAt *time.Time     `json:"app_version_seen_at"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
	DeletedAt        gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// UserStore assigns a user to stores beyond their primary store
// (users.store_id). Each extra row lets the user switch into that
// store's data scope from the backoffice store selector.
type UserStore struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID    uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex:idx_user_stores_pair"`
	StoreID   uuid.UUID `json:"store_id" gorm:"type:uuid;not null;uniqueIndex:idx_user_stores_pair"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Business struct {
	ID              uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;uniqueIndex"`
	Name            string     `json:"name" gorm:"not null"`
	GSTIN           string     `json:"gstin"`
	PAN             pii.String `json:"pan"`
	Address         string     `json:"address"`
	City            string     `json:"city"`
	State           string     `json:"state"`
	Pincode         string     `json:"pincode"`
	Phone           string     `json:"phone"`
	Email           string     `json:"email"`
	LogoURL         string     `json:"logo_url"`
	LogoAspectRatio string     `json:"logo_aspect_ratio" gorm:"default:'square'"`
	SignatureURL    string     `json:"signature_url"`
	StateCode       string     `json:"state_code"`
	BankName        pii.String `json:"bank_name"`
	AccountNumber   pii.String `json:"account_number"`
	IFSCCode        pii.String `json:"ifsc_code"`
	UPIID           pii.String `json:"upi_id"`
	// Label printing settings
	LabelPaperSize    string  `json:"label_paper_size" gorm:"default:'A4'"`
	LabelSheetPreset  string  `json:"label_sheet_preset" gorm:"default:'48.5x25.4'"`
	LabelWidthMM      float64 `json:"label_width_mm" gorm:"default:48.5"`
	LabelHeightMM     float64 `json:"label_height_mm" gorm:"default:25.4"`
	LabelColumns      int     `json:"label_columns" gorm:"default:4"`
	LabelRows         int     `json:"label_rows" gorm:"default:11"`
	LabelMarginMM     float64 `json:"label_margin_mm" gorm:"default:5"`
	LabelMarginTopMM  float64 `json:"label_margin_top_mm" gorm:"default:8.8"`
	LabelMarginLeftMM float64 `json:"label_margin_left_mm" gorm:"default:5"`
	LabelGapHMM       float64 `json:"label_gap_h_mm" gorm:"column:label_gap_h_mm;default:2"`
	LabelGapVMM       float64 `json:"label_gap_v_mm" gorm:"column:label_gap_v_mm;default:0"`
	// AI HSN search settings
	EnableAIHSNSearch   bool `json:"enable_ai_hsn_search" gorm:"column:enable_aihsn_search;default:false"`
	EnableAIBillParsing bool `json:"enable_ai_bill_parsing" gorm:"default:false"`
	// Legacy Gemini key (plaintext). Superseded by AIProviderConfig; read as
	// a fallback for the gemini provider and cleared once a key is saved there.
	GeminiAPIKey string `json:"gemini_api_key"`
	// AIProvider is the store's active AI provider: gemini, openai,
	// anthropic, openrouter or ollama. Configured in Developer Settings.
	AIProvider string `json:"ai_provider" gorm:"column:ai_provider;default:'gemini'"`
	// POS/billing: allow selling items even when stock reaches zero or below
	AllowNegativeStock bool           `json:"allow_negative_stock" gorm:"default:false"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
	DeletedAt          gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// PaymentSplit is one tender on an invoice or purchase bill (cash, UPI,
// card, …). On sales invoices it is not stored as its own table; linked
// Payment rows are the source of truth. Purchase bills persist it as JSON
// so draft split configurations survive reloads; linked PaymentOut rows
// remain the source of truth once payments exist.
// BankAccountID pins the split to a specific bank account (purchase bills);
// when nil the account is resolved from the payment-method mapping.
type PaymentSplit struct {
	Mode          string     `json:"mode"`
	Amount        float64    `json:"amount"`
	BankAccountID *uuid.UUID `json:"bank_account_id,omitempty"`
}

type Invoice struct {
	ID                uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID            uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index;index:idx_invoices_user_status,priority:1;index:idx_invoices_user_date,priority:1;index:idx_invoices_user_party,priority:1;uniqueIndex:idx_invoice_user_client_sale"`
	InvoiceNumber     string     `json:"invoice_number" gorm:"not null;index"`
	InvoiceType       string     `json:"invoice_type" gorm:"default:'tax_invoice'"` // tax_invoice, bill_of_supply, export
	PartyID           uuid.UUID  `json:"party_id" gorm:"type:uuid;not null;index:idx_invoices_user_party,priority:2"`
	Date              time.Time  `json:"date" gorm:"not null;index:idx_invoices_user_date,priority:2"`
	DueDate           *time.Time `json:"due_date,omitempty"`
	PaymentTerms      int        `json:"payment_terms" gorm:"default:0"`                                          // Payment term in days
	Status            string     `json:"status" gorm:"default:'draft';index:idx_invoices_user_status,priority:2"` // draft, sent, paid, overdue, cancelled
	SubTotal          float64    `json:"sub_total" gorm:"default:0"`
	DiscountTotal     float64    `json:"discount_total" gorm:"default:0"`
	InvoiceDiscount   float64    `json:"invoice_discount" gorm:"default:0"` // Additional invoice-level discount
	AdditionalCharges float64    `json:"additional_charges" gorm:"default:0"`
	// AdditionalChargeItems is the labelled breakdown behind
	// AdditionalCharges (e.g. [{"label":"Freight","amount":50}]).
	AdditionalChargeItems []AdditionalCharge `json:"additional_charge_items,omitempty" gorm:"type:text;serializer:json"`
	TaxTotal              float64            `json:"tax_total" gorm:"default:0"`
	CGSTTotal             float64            `json:"cgst_total" gorm:"default:0"`
	SGSTTotal             float64            `json:"sgst_total" gorm:"default:0"`
	IGSTTotal             float64            `json:"igst_total" gorm:"default:0"`
	RoundOff              float64            `json:"round_off" gorm:"default:0"`
	TotalAmount           float64            `json:"total_amount" gorm:"default:0"`
	AmountPaid            float64            `json:"amount_paid" gorm:"default:0"`
	LoyaltyPointsRedeemed int64              `json:"loyalty_points_redeemed" gorm:"default:0"`
	LoyaltyPointsEarned   int64              `json:"loyalty_points_earned" gorm:"default:0"`
	LoyaltyDiscount       float64            `json:"loyalty_discount" gorm:"default:0"`
	// Cash-mode loyalty: ₹ cashback credited to / redeemed from the customer's
	// loyalty cash wallet on this invoice (see LoyaltySettings.RewardType).
	LoyaltyCashEarned   float64 `json:"loyalty_cash_earned" gorm:"default:0"`
	LoyaltyCashRedeemed float64 `json:"loyalty_cash_redeemed" gorm:"default:0"`
	// LoyaltyReversed is true while this invoice's earned/redeemed loyalty
	// has been reversed (it was cancelled); reinstating clears it. Guards
	// against reversing or re-applying twice.
	LoyaltyReversed bool           `json:"loyalty_reversed" gorm:"default:false"`
	PaymentMode     string         `json:"payment_mode"`
	BankAccountID   *uuid.UUID     `json:"bank_account_id,omitempty" gorm:"type:uuid;index"`
	PaymentSplits   []PaymentSplit `json:"payment_splits,omitempty" gorm:"-"`
	Notes           string         `json:"notes"`
	// SourceURL is the original external invoice link (e.g. myBillBook
	// https://mybillbook.in/csi/<id>). Populated during migration import so
	// the source document can be re-opened later. Kept out of Notes so it is
	// rendered as a link instead of note text.
	SourceURL             string         `json:"source_url" gorm:"type:text"`
	Terms                 string         `json:"terms"`
	IsInterState          bool           `json:"is_inter_state" gorm:"default:false"`
	EWayBillRequired      bool           `json:"eway_bill_required" gorm:"default:false"`
	EWayBillNumber        string         `json:"eway_bill_number"`
	EWayBillStatus        string         `json:"eway_bill_status" gorm:"default:'pending'"` // pending, generated, cancelled
	EWayBillValidUntil    *time.Time     `json:"eway_bill_valid_until,omitempty"`
	Signature             string         `json:"signature"`                                 // Base64 encoded signature
	CustomFields          string         `json:"custom_fields" gorm:"type:text"`            // JSON map of custom field key -> value
	PDFTemplate           string         `json:"pdf_template"`                              // optional per-invoice layout: classic, modern, minimal
	PlaceOfSupply         string         `json:"place_of_supply"`                           // State code for GST compliance
	ReverseCharge         bool           `json:"reverse_charge" gorm:"default:false"`       // Reverse charge mechanism
	ShippingAddress       string         `json:"shipping_address" gorm:"type:text"`         // Ship-to address when different from billing
	OriginalInvoiceNumber string         `json:"original_invoice_number"`                   // Reference to original invoice for debit/credit notes or revised documents
	OriginalInvoiceDate   *time.Time     `json:"original_invoice_date,omitempty"`           // Date of the original invoice referenced
	CessTotal             float64        `json:"cess_total" gorm:"default:0"`               // Total GST cess across line items
	// TaxRegime snapshots the business's regime when the document was saved
	// (none | gst | vat; empty on legacy rows = none/GST). PlaceOfSupply holds
	// the GST state code or, under VAT, the region (UAE emirate) code.
	TaxRegime           string         `json:"tax_regime" gorm:"default:''"`
	Currency            string         `json:"currency" gorm:"default:'INR'"`             // ISO 4217; INR unless issued under VAT
	IRN                   string         `json:"irn"`                                       // Invoice Reference Number for e-invoicing
	EInvoiceStatus        string         `json:"e_invoice_status" gorm:"default:'pending'"` // pending, generated, cancelled
	EInvoiceGeneratedAt   *time.Time     `json:"e_invoice_generated_at,omitempty"`
	IsPOS                 bool           `json:"is_pos" gorm:"default:false"`
	CancelReason          string         `json:"cancel_reason"`
	CancelledAt           *time.Time     `json:"cancelled_at,omitempty"`
	CancelledBy           string         `json:"cancelled_by"`
	ClientSaleID          *uuid.UUID     `json:"client_sale_id,omitempty" gorm:"type:uuid;index;uniqueIndex:idx_invoice_user_client_sale"`
	PosSessionID          *uuid.UUID     `json:"pos_session_id,omitempty" gorm:"type:uuid;index"`
	Party                 Party          `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	Items                 []InvoiceItem  `json:"items" gorm:"foreignKey:InvoiceID;constraint:OnDelete:CASCADE;"`
	CreatedAt             time.Time      `json:"created_at"`
	UpdatedAt             time.Time      `json:"updated_at"`
	DeletedAt             gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type InvoiceItem struct {
	ID          uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	InvoiceID   uuid.UUID  `json:"invoice_id" gorm:"type:uuid;not null;index"`
	ProductID   *uuid.UUID `json:"product_id,omitempty" gorm:"type:uuid;index"`
	Product     Product    `json:"product,omitempty" gorm:"foreignKey:ProductID"`
	Description string     `json:"description"`
	Quantity    float64    `json:"quantity" gorm:"default:1"`
	Unit        string     `json:"unit"`
	UnitPrice   float64    `json:"unit_price" gorm:"default:0"`
	Discount    float64    `json:"discount" gorm:"default:0"`
	TaxRate     float64    `json:"tax_rate" gorm:"default:0"`
	CGST        float64    `json:"cgst" gorm:"default:0"`
	SGST        float64    `json:"sgst" gorm:"default:0"`
	IGST        float64    `json:"igst" gorm:"default:0"`
	CessRate    float64    `json:"cess_rate" gorm:"default:0"`
	CessAmount  float64    `json:"cess_amount" gorm:"default:0"`
	// TaxAmount is the line's tax excluding cess (CGST+SGST+IGST, or VAT).
	TaxAmount float64 `json:"tax_amount" gorm:"default:0"`
	// TaxCategory is the VAT category: standard | zero_rated | exempt | out_of_scope.
	TaxCategory string     `json:"tax_category" gorm:"default:''"`
	Total       float64    `json:"total" gorm:"default:0"`
	HSNCode     string     `json:"hsn_code"`
	SACCode     string     `json:"sac_code"`
	BatchNo     string     `json:"batch_no"`
	ExpDate     *time.Time `json:"exp_date,omitempty"`
	// PurchasePrice snapshots the product's purchase price when the item was billed.
	PurchasePrice *float64 `json:"purchase_price,omitempty"`
	// StockBalance snapshots the product's remaining stock when the item was billed.
	StockBalance *float64 `json:"stock_balance,omitempty"`
	// LineNo is the item's 1-based position on the bill, so every view
	// (app preview, A4 print, thermal) lists items in the order entered.
	LineNo    int       `json:"line_no" gorm:"default:0"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type Payment struct {
	ID                uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID            uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index;index:idx_payments_user_date,priority:1"`
	InvoiceID         *uuid.UUID     `json:"invoice_id,omitempty" gorm:"type:uuid;index"`
	Invoice           *Invoice       `json:"invoice,omitempty" gorm:"foreignKey:InvoiceID"`
	PartyID           uuid.UUID      `json:"party_id" gorm:"type:uuid;not null;index"`
	Party             Party          `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	AmountReceived    float64        `json:"amount_received" gorm:"default:0"`
	PaymentInDiscount float64        `json:"payment_in_discount" gorm:"default:0"`
	PaymentInNumber   string         `json:"payment_in_number"`
	Mode              string         `json:"mode"`                                             // cash, upi, bank_transfer, cheque, card, initial_investment
	BankAccountID     *uuid.UUID     `json:"bank_account_id,omitempty" gorm:"type:uuid;index"` // nil = cash in-hand
	BankAccount       *BankAccount   `json:"bank_account,omitempty" gorm:"foreignKey:BankAccountID"`
	Date              time.Time      `json:"date" gorm:"index:idx_payments_user_date,priority:2"`
	Reference         string         `json:"reference"`
	Notes             string         `json:"notes"`
	Status            string         `json:"status" gorm:"default:'active';index"` // active, cancelled
	CancelReason      string         `json:"cancel_reason"`
	CancelledAt       *time.Time     `json:"cancelled_at,omitempty"`
	CancelledBy       string         `json:"cancelled_by"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
	DeletedAt         gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type PaymentOut struct {
	ID             uuid.UUID     `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID         uuid.UUID     `json:"user_id" gorm:"type:uuid;not null;index;index:idx_payment_outs_user_date,priority:1"`
	PurchaseBillID *uuid.UUID    `json:"purchase_bill_id,omitempty" gorm:"type:uuid;index"`
	PurchaseBill   *PurchaseBill `json:"purchase_bill,omitempty" gorm:"foreignKey:PurchaseBillID"`
	// SalesReturnID links a payment-out to the sales return it refunds in
	// money — created automatically when a processed return's refund
	// settles in money, or manually from the payment-out form. Such
	// payments never moved the party balance.
	SalesReturnID *uuid.UUID   `json:"sales_return_id,omitempty" gorm:"type:uuid;index"`
	SalesReturn   *SalesReturn `json:"sales_return,omitempty" gorm:"foreignKey:SalesReturnID"`
	// CreditNoteID links a payment-out to the credit note it refunds in
	// money. Unlike sales-return refunds these payments do move the party
	// balance — the issued note's credit is being paid off.
	CreditNoteID *uuid.UUID  `json:"credit_note_id,omitempty" gorm:"type:uuid;index"`
	CreditNote   *CreditNote `json:"credit_note,omitempty" gorm:"foreignKey:CreditNoteID"`
	// InvoiceID links a payment-out to the sales invoice it refunds in
	// money — the fallback for refunds when no sales return document
	// exists. Like money-settled return refunds these payments never move
	// the party balance and leave the invoice untouched.
	InvoiceID          *uuid.UUID     `json:"invoice_id,omitempty" gorm:"type:uuid;index"`
	Invoice            *Invoice       `json:"invoice,omitempty" gorm:"foreignKey:InvoiceID"`
	PartyID            uuid.UUID      `json:"party_id" gorm:"type:uuid;not null;index"`
	Party              Party          `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	AmountPaid         float64        `json:"amount_paid" gorm:"default:0"`
	PaymentOutDiscount float64        `json:"payment_out_discount" gorm:"default:0"`
	PaymentOutNumber   string         `json:"payment_out_number"`
	Mode               string         `json:"mode"`                                             // cash, upi, bank_transfer, cheque, card, initial_investment
	BankAccountID      *uuid.UUID     `json:"bank_account_id,omitempty" gorm:"type:uuid;index"` // nil = cash in-hand
	BankAccount        *BankAccount   `json:"bank_account,omitempty" gorm:"foreignKey:BankAccountID"`
	Date               time.Time      `json:"date" gorm:"index:idx_payment_outs_user_date,priority:2"`
	Reference          string         `json:"reference"`
	Notes              string         `json:"notes"`
	Status             string         `json:"status" gorm:"default:'active';index"` // active, cancelled
	CancelReason       string         `json:"cancel_reason"`
	CancelledAt        *time.Time     `json:"cancelled_at,omitempty"`
	CancelledBy        string         `json:"cancelled_by"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
	DeletedAt          gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type Expense struct {
	ID                 uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID             uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	ExpenseNumber      string         `json:"expense_number" gorm:"not null;index"`
	OriginalInvoiceNum string         `json:"original_invoice_num"`
	Category           string         `json:"category" gorm:"not null"`
	Description        string         `json:"description"`
	Amount             float64        `json:"amount" gorm:"default:0"`
	SubTotal           float64        `json:"sub_total" gorm:"default:0"`
	TaxTotal           float64        `json:"tax_total" gorm:"default:0"`
	WithGST            bool           `json:"with_gst" gorm:"default:false"`
	TaxRate            float64        `json:"tax_rate" gorm:"default:0"`
	Date               time.Time      `json:"date"`
	Vendor             string         `json:"vendor"`
	PaymentMode        string         `json:"payment_mode"`
	BankAccountID      *uuid.UUID     `json:"bank_account_id,omitempty" gorm:"type:uuid;index"`
	BankAccount        *BankAccount   `json:"bank_account,omitempty" gorm:"foreignKey:BankAccountID"`
	Notes              string         `json:"notes"`
	ReceiptURL         string         `json:"receipt_url"`
	Status             string         `json:"status" gorm:"default:'active';index"` // active, cancelled
	CancelReason       string         `json:"cancel_reason"`
	CancelledAt        *time.Time     `json:"cancelled_at,omitempty"`
	CancelledBy        string         `json:"cancelled_by"`
	Items              []ExpenseItem  `json:"items" gorm:"foreignKey:ExpenseID;constraint:OnDelete:CASCADE;"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
	DeletedAt          gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type ExpenseItem struct {
	ID          uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	ExpenseID   uuid.UUID `json:"expense_id" gorm:"type:uuid;not null;index"`
	Description string    `json:"description" gorm:"not null"`
	Quantity    float64   `json:"quantity" gorm:"default:1"`
	UnitPrice   float64   `json:"unit_price" gorm:"default:0"`
	TaxRate     float64   `json:"tax_rate" gorm:"default:0"`
	TaxAmount   float64   `json:"tax_amount" gorm:"default:0"`
	Total       float64   `json:"total" gorm:"default:0"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type DashboardStats struct {
	TotalSales       float64 `json:"total_sales"`
	TotalSalesPaid   float64 `json:"total_sales_paid"`
	TotalInvoices    int64   `json:"total_invoices"`
	TotalParties     int64   `json:"total_parties"`
	TotalCustomers   int64   `json:"total_customers"`
	TotalProducts    int64   `json:"total_products"`
	PendingAmount    float64 `json:"pending_amount"`
	TodaySales       float64 `json:"today_sales"`
	TodayInvoices    int64   `json:"today_invoices"`
	LowStockProducts int64   `json:"low_stock_products"`
	OverdueInvoices  int64   `json:"overdue_invoices"`
}

type DailyReportMetric struct {
	TotalAmount float64 `json:"total_amount"`
	Count       int64   `json:"count"`
}

// PaymentMethodTotal is payments in/out for one payment mode (cash, upi, card, …).
type PaymentMethodTotal struct {
	Method string            `json:"method"`
	Label  string            `json:"label"`
	In     DailyReportMetric `json:"in"`
	Out    DailyReportMetric `json:"out"`
}

// ExpenseLine is a single line shown in the daily/periodic report expense
// breakdown. One row is emitted per expense item; expenses with no items
// emit a single row using the expense's own description and amount.
type ExpenseLine struct {
	ID              uuid.UUID  `json:"id"`
	ItemID          *uuid.UUID `json:"item_id,omitempty"`
	ExpenseNumber   string     `json:"expense_number"`
	Category        string     `json:"category"`
	Description     string     `json:"description"`
	ItemDescription string     `json:"item_description"`
	Vendor          string     `json:"vendor"`
	Quantity        float64    `json:"quantity"`
	UnitPrice       float64    `json:"unit_price"`
	Amount          float64    `json:"amount"`
	PaymentMode     string     `json:"payment_mode"`
	Date            string     `json:"date"`
	WithGST         bool       `json:"with_gst"`
	TaxTotal        float64    `json:"tax_total"`
	SubTotal        float64    `json:"sub_total"`
}

type DailyReport struct {
	Date            string            `json:"date"`
	BusinessName    string            `json:"business_name"`
	Sales           DailyReportMetric `json:"sales"`
	Purchases       DailyReportMetric `json:"purchases"` // purchase expense = full invoice totals
	CreditNotes     DailyReportMetric `json:"credit_notes"`
	DebitNotes      DailyReportMetric `json:"debit_notes"`
	Expenses        DailyReportMetric `json:"expenses"`
	PaymentsIn      DailyReportMetric `json:"payments_in"`
	PaymentsOut     DailyReportMetric `json:"payments_out"`
	SalesReturns    DailyReportMetric `json:"sales_returns"`
	PurchaseReturns DailyReportMetric `json:"purchase_returns"`
	// ProfitDistributions is profit paid out to partners in this period.
	// Renderers should only show it when Count > 0.
	ProfitDistributions DailyReportMetric `json:"profit_distributions"`
	// ExpenseLines lists each individual expense dated in this period, for the
	// per-expense breakdown table. Empty when no expenses exist for the range.
	ExpenseLines []ExpenseLine `json:"expense_lines"`
	// PaymentsByMethod breaks PaymentsIn / PaymentsOut down by payment mode.
	PaymentsByMethod []PaymentMethodTotal `json:"payments_by_method"`
	// AccountsPayable is unpaid balance from purchase bills dated this day
	// (purchase expense − paid amount on those bills).
	AccountsPayable DailyReportMetric `json:"accounts_payable"`
	// AccountsPayableTotal is overall outstanding AP across all open purchase bills.
	AccountsPayableTotal float64 `json:"accounts_payable_total"`
	// BalanceToCollect is the unpaid balance (total − amount paid) still
	// outstanding on sales invoices dated in this period; Count is the number
	// of those invoices with a balance due.
	BalanceToCollect DailyReportMetric `json:"balance_to_collect"`
	GSTCollected         float64 `json:"gst_collected"`
	NetCashFlow          float64 `json:"net_cash_flow"`
	// DailyProfit = net sales − operating expenses (accrual, not cash flow).
	// Purchases, purchase returns and debit notes are excluded from this figure.
	DailyProfit float64 `json:"daily_profit"`
	// ProductProfit = gross margin on products sold (sale value − purchase cost), net of returns/credit notes.
	ProductProfit float64 `json:"product_profit"`
	// Loyalty summary for the period. Populated only when the loyalty program is enabled.
	Loyalty *LoyaltyReportSummary `json:"loyalty,omitempty"`
}

// LoyaltyReportSummary aggregates loyalty points earned and redeemed in a report period.
type LoyaltyReportSummary struct {
	Enabled            bool    `json:"enabled"`
	PointsEarned       int64   `json:"points_earned"`
	PointsRedeemed     int64   `json:"points_redeemed"`
	EarnTransactions   int64   `json:"earn_transactions"`
	RedeemTransactions int64   `json:"redeem_transactions"`
	RedemptionValue    float64 `json:"redemption_value"`
	RewardType         string  `json:"reward_type"`
	CashEarned         float64 `json:"cash_earned"`
	CashRedeemed       float64 `json:"cash_redeemed"`
}

// PeriodReport is a DailyReport-style summary over an arbitrary date range.
type PeriodReport struct {
	DailyReport
	Period    string `json:"period"`     // daily | weekly | monthly | yearly | custom
	StartDate string `json:"start_date"` // YYYY-MM-DD inclusive
	EndDate   string `json:"end_date"`   // YYYY-MM-DD inclusive
	Label     string `json:"label"`      // human-readable period label
}

// ProfitLossLine is one breakdown row in the Profit & Loss report — used for
// per-account other income and indirect expense lines.
type ProfitLossLine struct {
	Name   string  `json:"name"`
	Amount float64 `json:"amount"`
	Count  int64   `json:"count"`
}

// ProfitLossReport is a trading & P&L style statement over an arbitrary period.
// Gross profit = net sales − net purchases + closing stock − opening stock.
// Net profit = gross profit + other income − indirect expenses − expenses.
type ProfitLossReport struct {
	BusinessName string `json:"business_name"`
	Period       string `json:"period"`     // daily | weekly | monthly | yearly | custom
	StartDate    string `json:"start_date"` // YYYY-MM-DD inclusive
	EndDate      string `json:"end_date"`   // YYYY-MM-DD inclusive
	Label        string `json:"label"`      // human-readable period label

	Sales           DailyReportMetric `json:"sales"`
	SalesReturns    DailyReportMetric `json:"sales_returns"` // sales returns + credit notes
	Purchases       DailyReportMetric `json:"purchases"`
	PurchaseReturns DailyReportMetric `json:"purchase_returns"` // purchase returns + debit notes

	// OpeningStock is inventory value at the end of the day before StartDate;
	// ClosingStock is inventory value at the end of EndDate. Values are at
	// weighted average cost replayed from the stock_entries ledger.
	OpeningStockQty float64 `json:"opening_stock_qty"`
	OpeningStock    float64 `json:"opening_stock"`
	ClosingStockQty float64 `json:"closing_stock_qty"`
	ClosingStock    float64 `json:"closing_stock"`

	GrossProfit float64 `json:"gross_profit"`

	// OtherIncome is net credits to income GL accounts other than Sales
	// (e.g. manual journal income postings) in the period.
	OtherIncome DailyReportMetric `json:"other_income"`
	// IndirectExpenses is net debits to expense GL accounts other than
	// Purchases, excluding postings already covered by the Expense module
	// and payroll (which create Expense records), and unlinked cash & bank
	// transactions.
	IndirectExpenses DailyReportMetric `json:"indirect_expenses"`
	// Expenses is the Expense module total recorded in the period.
	Expenses DailyReportMetric `json:"expenses"`

	NetProfit float64 `json:"net_profit"`

	OtherIncomeLines     []ProfitLossLine `json:"other_income_lines"`
	IndirectExpenseLines []ProfitLossLine `json:"indirect_expense_lines"`
	// ExpenseLines lists each individual expense dated in this period, for the
	// per-expense breakdown table. Empty when no expenses exist for the range.
	ExpenseLines []ExpenseLine `json:"expense_lines"`
}

// BillwiseProfitItem is one invoice line's margin contribution inside a
// BillwiseProfitBill.
type BillwiseProfitItem struct {
	ProductID   *uuid.UUID `json:"product_id,omitempty"`
	Description string     `json:"description"`
	Quantity    float64    `json:"quantity"`
	UnitPrice   float64    `json:"unit_price"`
	DiscountPct float64    `json:"discount_pct"`
	CostPrice   float64    `json:"cost_price"`  // product purchase price used as unit cost
	SaleAmount  float64    `json:"sale_amount"` // qty × unit_price × (1 − discount/100)
	CostAmount  float64    `json:"cost_amount"` // qty × cost_price
	Profit      float64    `json:"profit"`      // sale_amount − cost_amount (before invoice-level discount/returns)
	MarginPct   float64    `json:"margin_pct"`
}

// BillwiseProfitBill is one invoice's profit row in the billwise profit report.
type BillwiseProfitBill struct {
	InvoiceID     uuid.UUID            `json:"invoice_id"`
	InvoiceNumber string               `json:"invoice_number"`
	Date          string               `json:"date"` // YYYY-MM-DD
	PartyID       uuid.UUID            `json:"party_id"`
	PartyName     string               `json:"party_name"`
	Status        string               `json:"status"`
	InvoiceTotal  float64              `json:"invoice_total"`  // grand total incl. tax, for reference
	SaleAmount    float64              `json:"sale_amount"`    // taxable sale value after line discounts
	Discount      float64              `json:"discount"`       // invoice-level + loyalty discount
	CostAmount    float64              `json:"cost_amount"`    // purchase cost of items billed
	ReturnsAmount float64              `json:"returns_amount"` // sale value reversed by sales returns / credit notes
	Profit        float64              `json:"profit"`
	MarginPct     float64              `json:"margin_pct"`
	Items         []BillwiseProfitItem `json:"items,omitempty"`
}

// BillwiseProfitReport is a per-invoice (bill-wise) profit statement over an
// arbitrary period: profit = net taxable sale value − purchase cost, net of
// linked sales returns and credit notes.
type BillwiseProfitReport struct {
	BusinessName string `json:"business_name"`
	Period       string `json:"period"`     // daily | weekly | monthly | yearly | custom
	StartDate    string `json:"start_date"` // YYYY-MM-DD inclusive
	EndDate      string `json:"end_date"`   // YYYY-MM-DD inclusive
	Label        string `json:"label"`      // human-readable period label

	BillCount     int64                `json:"bill_count"`
	SaleAmount    float64              `json:"sale_amount"`
	Discount      float64              `json:"discount"`
	ReturnsAmount float64              `json:"returns_amount"`
	CostAmount    float64              `json:"cost_amount"`
	Profit        float64              `json:"profit"`
	MarginPct     float64              `json:"margin_pct"`
	Bills         []BillwiseProfitBill `json:"bills"`
}

// DailyProfitRow is one calendar day's profit line in the daily profit report.
// SalesProfit = (Sales − SalesReturn) − (COGS − returned-item cost).
// GrossProfit = (Sales − SalesReturn) − (Purchase − PurchaseReturn) +
// ClosingStock − OpeningStock — the same trading-account convention as the
// P&L report, so stock purchases and adjustments show up here.
// NetProfit = GrossProfit − Expenses.
type DailyProfitRow struct {
	Date           string  `json:"date"` // YYYY-MM-DD
	OpeningStock   float64 `json:"opening_stock"`
	Sales          float64 `json:"sales"`
	COGS           float64 `json:"cogs"`
	SalesReturn    float64 `json:"sales_return"`
	SalesProfit    float64 `json:"sales_profit"`
	Purchase       float64 `json:"purchase"`
	PurchaseReturn float64 `json:"purchase_return"`
	ClosingStock   float64 `json:"closing_stock"`
	GrossProfit    float64 `json:"gross_profit"`
	Expenses       float64 `json:"expenses"`
	NetProfit      float64 `json:"net_profit"`
}

// DailyProfitReport is a per-day profit table over an inclusive [start, end]
// range. Rows is the server-side paginated slice of the day rows; Totals
// aggregates every day in the range (OpeningStock = first day's opening,
// ClosingStock = last day's closing).
type DailyProfitReport struct {
	BusinessName string `json:"business_name"`
	Period       string `json:"period"`
	StartDate    string `json:"start_date"`
	EndDate      string `json:"end_date"`
	Label        string `json:"label"`

	Page      int   `json:"page"`
	PerPage   int   `json:"per_page"`
	TotalDays int64 `json:"total_days"`

	Rows   []DailyProfitRow `json:"rows"`
	Totals DailyProfitRow   `json:"totals"`

	// AsyncMode is true when rows were served from the materialized
	// daily_profit_entries table (background cron mode), false when they were
	// computed live from transactions at read time.
	AsyncMode bool `json:"async_mode"`
}

// DailyProfitEntry is a materialized DailyProfitRow persisted per
// (user, date) so the report can be served without recomputing. Rows are
// maintained by the daily-profit scheduler when asynchronous updates are
// enabled in Developer Settings, and by the manual refresh endpoint.
type DailyProfitEntry struct {
	ID     uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex:idx_daily_profit_entries_user_date"`
	Date   string    `json:"date" gorm:"type:varchar(10);not null;uniqueIndex:idx_daily_profit_entries_user_date"` // YYYY-MM-DD

	OpeningStock   float64 `json:"opening_stock" gorm:"not null;default:0"`
	Sales          float64 `json:"sales" gorm:"not null;default:0"`
	COGS           float64 `json:"cogs" gorm:"not null;default:0"`
	SalesReturn    float64 `json:"sales_return" gorm:"not null;default:0"`
	SalesProfit    float64 `json:"sales_profit" gorm:"not null;default:0"`
	Purchase       float64 `json:"purchase" gorm:"not null;default:0"`
	PurchaseReturn float64 `json:"purchase_return" gorm:"not null;default:0"`
	ClosingStock   float64 `json:"closing_stock" gorm:"not null;default:0"`
	GrossProfit    float64 `json:"gross_profit" gorm:"not null;default:0"`
	Expenses       float64 `json:"expenses" gorm:"not null;default:0"`
	NetProfit      float64 `json:"net_profit" gorm:"not null;default:0"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// StockReportLine is a per-product opening → movement → closing breakdown for
// a period, valued at weighted average cost replayed from the stock ledger.
type StockReportLine struct {
	ProductID    uuid.UUID `json:"product_id"`
	ProductName  string    `json:"product_name"`
	SKU          string    `json:"sku"`
	Category     string    `json:"category"`
	Unit         string    `json:"unit"`
	OpeningQty   float64   `json:"opening_qty"`
	OpeningValue float64   `json:"opening_value"`
	InQty        float64   `json:"in_qty"`
	OutQty       float64   `json:"out_qty"`
	ClosingQty   float64   `json:"closing_qty"`
	ClosingValue float64   `json:"closing_value"`
	ChangeQty    float64   `json:"change_qty"`
	ChangeValue  float64   `json:"change_value"`
}

// StockReport summarizes opening and closing stock for an inclusive period,
// with a per-product movement breakdown in Lines.
type StockReport struct {
	BusinessName string `json:"business_name"`
	Period       string `json:"period"`     // daily | weekly | monthly | yearly | custom
	StartDate    string `json:"start_date"` // YYYY-MM-DD inclusive
	EndDate      string `json:"end_date"`   // YYYY-MM-DD inclusive
	Label        string `json:"label"`      // human-readable period label

	// OpeningStock is inventory value at the end of the day before StartDate;
	// ClosingStock is inventory value at the end of EndDate. InQty/OutQty are
	// total units moved into/out of stock within the period.
	OpeningStockQty float64 `json:"opening_stock_qty"`
	OpeningStock    float64 `json:"opening_stock"`
	InQty           float64 `json:"in_qty"`
	OutQty          float64 `json:"out_qty"`
	ClosingStockQty float64 `json:"closing_stock_qty"`
	ClosingStock    float64 `json:"closing_stock"`
	StockChangeQty  float64 `json:"stock_change_qty"`
	StockChange     float64 `json:"stock_change"`

	Lines []StockReportLine `json:"lines"`
}

type GSTReport struct {
	Month      string  `json:"month"`
	CGST       float64 `json:"cgst"`
	SGST       float64 `json:"sgst"`
	IGST       float64 `json:"igst"`
	TotalTax   float64 `json:"total_tax"`
	TotalValue float64 `json:"total_value"`
}

type Category struct {
	ID          uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID      uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Name        string         `json:"name" gorm:"not null"`
	Description string         `json:"description"`
	ParentID    *uuid.UUID     `json:"parent_id" gorm:"type:uuid"`
	Parent      *Category      `json:"parent,omitempty" gorm:"foreignKey:ParentID"`
	IsActive    bool           `json:"is_active" gorm:"default:true"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// ExpenseCategory is separate from product Category — used only for expenses.
type ExpenseCategory struct {
	ID          uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID      uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Name        string         `json:"name" gorm:"not null"`
	Description string         `json:"description"`
	IsActive    bool           `json:"is_active" gorm:"default:true"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type POSSession struct {
	ID            uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	CashierID     uuid.UUID      `json:"cashier_id" gorm:"type:uuid;not null"`
	OutletID      uuid.UUID      `json:"outlet_id" gorm:"type:uuid"`
	Status        string         `json:"status" gorm:"default:'open'"` // open, closed
	OpeningCash   float64        `json:"opening_cash" gorm:"default:0"`
	ClosingCash   float64        `json:"closing_cash" gorm:"default:0"`
	CashInTotal   float64        `json:"cash_in_total" gorm:"default:0"`
	CashOutTotal  float64        `json:"cash_out_total" gorm:"default:0"`
	TotalSales    float64        `json:"total_sales" gorm:"default:0"`
	TotalReturns  float64        `json:"total_returns" gorm:"default:0"`
	TotalInvoices int            `json:"total_invoices" gorm:"default:0"`
	Notes         string         `json:"notes"`
	OpenedAt      time.Time      `json:"opened_at"`
	ClosedAt      *time.Time     `json:"closed_at,omitempty"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type CashMovement struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	SessionID uuid.UUID `json:"session_id" gorm:"type:uuid;not null;index"`
	Type      string    `json:"type" gorm:"not null"` // cash_in, cash_out
	Amount    float64   `json:"amount" gorm:"default:0"`
	Reason    string    `json:"reason"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

type StockEntry struct {
	ID             uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID         uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index;index:idx_stock_entries_user_date,priority:1"`
	ItemName       string         `json:"item_name" gorm:"not null"`
	ProductID      *uuid.UUID     `json:"product_id" gorm:"type:uuid;index"` // Optional link to product
	Product        Product        `json:"product,omitempty" gorm:"foreignKey:ProductID"`
	OutletID       uuid.UUID      `json:"outlet_id" gorm:"type:uuid"`
	EntryType      string         `json:"entry_type" gorm:"not null"` // purchase, sale, adjustment, transfer, opening, consumption
	Quantity       float64        `json:"quantity" gorm:"default:0"`
	BalanceQty     float64        `json:"balance_qty" gorm:"default:0"`
	CostPrice      float64        `json:"cost_price" gorm:"default:0"`
	BatchNo        string         `json:"batch_no"`
	ItemCode       string         `json:"item_code"` // Item code specific to this stock entry/batch
	MfgDate        *time.Time     `json:"mfg_date,omitempty"`
	ExpDate        *time.Time     `json:"exp_date,omitempty"`
	ReferenceID    uuid.UUID      `json:"reference_id" gorm:"type:uuid"` // invoice_id, po_id, etc.
	ReferenceType  string         `json:"reference_type"`                // invoice, purchase_order, etc.
	Notes          string         `json:"notes"`
	Purpose        string         `json:"purpose,omitempty"`             // why stock was consumed (consumption entries)
	ApprovalStatus string         `json:"approval_status" gorm:"default:'approved';index"` // pending, approved, rejected
	ApprovedBy     *uuid.UUID     `json:"approved_by,omitempty" gorm:"type:uuid"`
	ApprovedAt     *time.Time     `json:"approved_at,omitempty"`
	EntryDate      time.Time      `json:"entry_date" gorm:"index:idx_stock_entries_user_date,priority:2"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	DeletedAt      gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type InventoryStock struct {
	ID              uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;uniqueIndex:idx_inventory_stock_batch"`
	ProductID       uuid.UUID  `json:"product_id" gorm:"type:uuid;not null;uniqueIndex:idx_inventory_stock_batch"`
	Product         Product    `json:"product,omitempty" gorm:"foreignKey:ProductID"`
	OutletID        uuid.UUID  `json:"outlet_id" gorm:"type:uuid;not null;uniqueIndex:idx_inventory_stock_batch"`
	BatchNo         string     `json:"batch_no" gorm:"default:'';uniqueIndex:idx_inventory_stock_batch"`
	MfgDate         *time.Time `json:"mfg_date,omitempty"`
	ExpDate         *time.Time `json:"exp_date,omitempty"`
	Quantity        float64    `json:"quantity" gorm:"default:0"`
	InitialQuantity float64    `json:"initial_quantity" gorm:"default:0"` // Qty when batch/outlet stock was first recorded
	ReservedQty     float64    `json:"reserved_qty" gorm:"default:0"`     // Reserved for orders
	AvailableQty    float64    `json:"available_qty" gorm:"default:0"`    // Quantity - Reserved
	AverageCost     float64    `json:"average_cost" gorm:"default:0"`     // Weighted average cost
	// SalePrice / MRP are the batch's own selling price and MRP, taken from the
	// purchase line that brought the batch in. 0 means "not set": billing then
	// falls back to the product's sale price. Same tax basis as Product.SalePrice.
	SalePrice   float64   `json:"sale_price" gorm:"default:0"`
	MRP         float64   `json:"mrp" gorm:"default:0"`
	LastUpdated time.Time `json:"last_updated"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
}

// StockDailySnapshot records the opening and closing stock position for a
// product at an outlet on a calendar day that had stock activity. Rows are
// materialized by rebuildStockSnapshots — reconciling the stock_entries ledger
// against live inventory_stocks — and read by the stock and P&L reports.
// Positions for quiet days are the latest snapshot on or before that day.
type StockDailySnapshot struct {
	ID           uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID       uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex:idx_stock_daily_snapshot"`
	ProductID    uuid.UUID `json:"product_id" gorm:"type:uuid;not null;uniqueIndex:idx_stock_daily_snapshot"`
	OutletID     uuid.UUID `json:"outlet_id" gorm:"type:uuid;not null;uniqueIndex:idx_stock_daily_snapshot"`
	SnapshotDate time.Time `json:"snapshot_date" gorm:"not null;uniqueIndex:idx_stock_daily_snapshot"`
	OpeningQty   float64   `json:"opening_qty" gorm:"default:0"`
	OpeningValue float64   `json:"opening_value" gorm:"default:0"`
	InQty        float64   `json:"in_qty" gorm:"default:0"`
	OutQty       float64   `json:"out_qty" gorm:"default:0"`
	ClosingQty   float64   `json:"closing_qty" gorm:"default:0"`
	ClosingValue float64   `json:"closing_value" gorm:"default:0"`
	AvgCost      float64   `json:"avg_cost" gorm:"default:0"` // weighted average cost at close of day
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// StockOpeningOverride is a superadmin-declared overall opening stock
// position: at the start of EffectiveDate the business-wide stock is Quantity
// units worth Value, and computed movements on/after that day apply on top.
// Applied at report level — the daily snapshots stay product-scoped. Used to
// correct opening stock when the ledger/baseline reconstruction is wrong
// (e.g. stock imported without a true opening entry).
type StockOpeningOverride struct {
	ID            uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	EffectiveDate time.Time      `json:"effective_date" gorm:"not null;index:idx_stock_opening_override_key"`
	Quantity      float64        `json:"quantity" gorm:"default:0"`
	Value         float64        `json:"value" gorm:"default:0"` // total stock value at cost
	Notes         string         `json:"notes"`
	CreatedBy     uuid.UUID      `json:"created_by" gorm:"type:uuid"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// DailyStockSummaryLog is the materialized business-wide stock position for
// one calendar day: the aggregate opening and closing quantity/value across
// all products and outlets, plus the day's sales, COGS, purchase, and expense
// totals (all tax-exclusive, matching the daily profit report). Rows are
// written by the daily 1AM IST scheduler — each run writes one row dated the
// previous day: its opening equals the previous log row's closing, and its
// closing is the current stock quantity and value at run time — so the table
// doubles as a frozen audit trail of day-end inventory positions. Each entry
// is store-specific: StoreID is the store that owns the data
// (stores.owner_user_id ↔ user_id is 1:1).
type DailyStockSummaryLog struct {
	ID      uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID  uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;uniqueIndex:idx_daily_stock_summary_log"`
	StoreID *uuid.UUID `json:"store_id,omitempty" gorm:"type:uuid;index"`
	Store   *Store     `json:"store,omitempty" gorm:"foreignKey:StoreID"`
	LogDate time.Time  `json:"log_date" gorm:"not null;uniqueIndex:idx_daily_stock_summary_log"` // calendar day (IST) at day start

	OpeningQty   float64 `json:"opening_qty" gorm:"not null;default:0"`
	OpeningValue float64 `json:"opening_value" gorm:"not null;default:0"`
	ClosingQty   float64 `json:"closing_qty" gorm:"not null;default:0"`
	ClosingValue float64 `json:"closing_value" gorm:"not null;default:0"`

	Sales    float64 `json:"sales" gorm:"not null;default:0"`
	COGS     float64 `json:"cogs" gorm:"not null;default:0"`
	Purchase float64 `json:"purchase" gorm:"not null;default:0"`
	Expenses float64 `json:"expenses" gorm:"not null;default:0"`

	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

func (DailyStockSummaryLog) TableName() string { return "daily_stock_summary_log" }

// StockSnapshotMeta stores the fingerprint of the stock source data used by
// the last snapshot rebuild for a user, so reports rebuild only when the
// underlying entries or inventory stocks have changed. ThroughDate is the
// latest calendar day the snapshots cover — a new day rolls the coverage
// forward even when no stock moved.
type StockSnapshotMeta struct {
	UserID      uuid.UUID `json:"user_id" gorm:"type:uuid;primaryKey"`
	Fingerprint string    `json:"fingerprint"`
	ThroughDate time.Time `json:"through_date"`
	RebuiltAt   time.Time `json:"rebuilt_at"`
}

type StockTransfer struct {
	ID            uuid.UUID           `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID           `json:"user_id" gorm:"type:uuid;not null;index;index:idx_stock_transfers_user_created,priority:1"`
	FromOutletID  uuid.UUID           `json:"from_outlet_id" gorm:"type:uuid"`
	ToOutletID    uuid.UUID           `json:"to_outlet_id" gorm:"type:uuid"`
	Status        string              `json:"status" gorm:"default:'draft'"` // draft, submitted, received, cancelled
	TotalItems    int                 `json:"total_items" gorm:"default:0"`
	TotalQuantity float64             `json:"total_quantity" gorm:"default:0"`
	Notes         string              `json:"notes"`
	SentDate      *time.Time          `json:"sent_date,omitempty"`
	ReceivedDate  *time.Time          `json:"received_date,omitempty"`
	CreatedAt     time.Time           `json:"created_at" gorm:"index:idx_stock_transfers_user_created,priority:2"`
	UpdatedAt     time.Time           `json:"updated_at"`
	DeletedAt     gorm.DeletedAt      `json:"deleted_at,omitempty" gorm:"index"`
	Items         []StockTransferItem `json:"items" gorm:"foreignKey:TransferID;constraint:OnDelete:CASCADE;"`
}

type StockTransferItem struct {
	ID               uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	TransferID       uuid.UUID `json:"transfer_id" gorm:"type:uuid;not null;index"`
	ProductID        uuid.UUID `json:"product_id" gorm:"type:uuid;not null"`
	Product          Product   `json:"product,omitempty" gorm:"foreignKey:ProductID"`
	Quantity         float64   `json:"quantity" gorm:"default:0"`
	SentQuantity     float64   `json:"sent_quantity" gorm:"default:0"`
	ReceivedQuantity float64   `json:"received_quantity" gorm:"default:0"`
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

type PurchaseOrder struct {
	ID           uuid.UUID           `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID       uuid.UUID           `json:"user_id" gorm:"type:uuid;not null;index"`
	PartyID      uuid.UUID           `json:"party_id" gorm:"type:uuid;not null"`
	Party        Party               `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	OrderNumber  string              `json:"order_number" gorm:"not null;index"`
	Status       string              `json:"status" gorm:"default:'draft'"` // draft, submitted, received, cancelled
	OrderDate    time.Time           `json:"order_date" gorm:"not null"`
	ExpectedDate *time.Time          `json:"expected_date,omitempty"`
	SubTotal     float64             `json:"sub_total" gorm:"default:0"`
	TaxTotal     float64             `json:"tax_total" gorm:"default:0"`
	TotalAmount  float64             `json:"total_amount" gorm:"default:0"`
	Notes        string              `json:"notes"`
	Terms        string              `json:"terms"`
	Items        []PurchaseOrderItem `json:"items" gorm:"foreignKey:OrderID;constraint:OnDelete:CASCADE;"`
	CreatedAt    time.Time           `json:"created_at"`
	UpdatedAt    time.Time           `json:"updated_at"`
	DeletedAt    gorm.DeletedAt      `json:"deleted_at,omitempty" gorm:"index"`
}

type PurchaseOrderItem struct {
	ID          uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	OrderID     uuid.UUID `json:"order_id" gorm:"type:uuid;not null;index"`
	Description string    `json:"description"`
	Quantity    float64   `json:"quantity" gorm:"default:1"`
	ReceivedQty float64   `json:"received_qty" gorm:"default:0"`
	UnitPrice   float64   `json:"unit_price" gorm:"default:0"`
	TaxRate     float64   `json:"tax_rate" gorm:"default:0"`
	TaxAmount   float64   `json:"tax_amount" gorm:"default:0"`
	Total       float64   `json:"total" gorm:"default:0"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type PurchaseReceipt struct {
	ID              uuid.UUID             `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID             `json:"user_id" gorm:"type:uuid;not null;index"`
	PurchaseOrderID *uuid.UUID            `json:"purchase_order_id" gorm:"type:uuid"`
	PartyID         uuid.UUID             `json:"party_id" gorm:"type:uuid;not null"`
	Party           Party                 `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	ReceiptNumber   string                `json:"receipt_number" gorm:"not null;index"`
	Status          string                `json:"status" gorm:"default:'draft'"` // draft, submitted, cancelled
	ReceiptDate     time.Time             `json:"receipt_date" gorm:"not null"`
	SubTotal        float64               `json:"sub_total" gorm:"default:0"`
	TaxTotal        float64               `json:"tax_total" gorm:"default:0"`
	TotalAmount     float64               `json:"total_amount" gorm:"default:0"`
	Notes           string                `json:"notes"`
	Items           []PurchaseReceiptItem `json:"items" gorm:"foreignKey:ReceiptID;constraint:OnDelete:CASCADE;"`
	CreatedAt       time.Time             `json:"created_at"`
	UpdatedAt       time.Time             `json:"updated_at"`
	DeletedAt       gorm.DeletedAt        `json:"deleted_at,omitempty" gorm:"index"`
}

type PurchaseReceiptItem struct {
	ID          uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	ReceiptID   uuid.UUID  `json:"receipt_id" gorm:"type:uuid;not null;index"`
	Description string     `json:"description"`
	Quantity    float64    `json:"quantity" gorm:"default:1"`
	UnitPrice   float64    `json:"unit_price" gorm:"default:0"`
	TaxRate     float64    `json:"tax_rate" gorm:"default:0"`
	TaxAmount   float64    `json:"tax_amount" gorm:"default:0"`
	Total       float64    `json:"total" gorm:"default:0"`
	BatchNo     string     `json:"batch_no"`
	MfgDate     *time.Time `json:"mfg_date,omitempty"`
	ExpDate     *time.Time `json:"exp_date,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type PurchaseBill struct {
	ID                uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID            uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index;index:idx_purchase_bills_user_status,priority:1;index:idx_purchase_bills_user_date,priority:1;index:idx_purchase_bills_user_party,priority:1"`
	PurchaseReceiptID *uuid.UUID `json:"purchase_receipt_id" gorm:"type:uuid"`
	PartyID           uuid.UUID  `json:"party_id" gorm:"type:uuid;not null;index:idx_purchase_bills_user_party,priority:2"`
	VendorID          *uuid.UUID `json:"vendor_id,omitempty" gorm:"type:uuid"` // legacy alias for party_id
	Party             Party      `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	// ClientBillID is a frontend-generated UUID that makes bill creation
	// idempotent: a retry with the same value returns the already-saved bill
	// instead of creating a duplicate. Mirrors Invoice.ClientSaleID.
	ClientBillID *uuid.UUID `json:"client_bill_id,omitempty" gorm:"type:uuid;index;uniqueIndex:idx_purchase_bill_user_client_bill"`
	BillNumber   string     `json:"bill_number" gorm:"not null;index"`
	BillDate     time.Time  `json:"bill_date" gorm:"not null;index:idx_purchase_bills_user_date,priority:2"`
	DueDate      *time.Time `json:"due_date,omitempty"`
	Status       string     `json:"status" gorm:"default:'unpaid';index:idx_purchase_bills_user_status,priority:2"` // draft, unpaid, partial, paid, cancelled
	// Cancellation stamp: a cancelled bill stays on record but no longer
	// counts toward stock, payables, cash/bank or reports.
	CancelReason      string     `json:"cancel_reason"`
	CancelledAt       *time.Time `json:"cancelled_at,omitempty"`
	CancelledBy       string     `json:"cancelled_by"`
	WarehouseID       *uuid.UUID `json:"warehouse_id,omitempty" gorm:"type:uuid;index"`
	StockStatus       string     `json:"stock_status" gorm:"default:'none'"` // none, pending, approved, rejected, partial
	SubTotal          float64    `json:"sub_total" gorm:"default:0"`
	TaxTotal          float64    `json:"tax_total" gorm:"default:0"`
	TaxExempt         bool       `json:"tax_exempt" gorm:"default:false"`
	// ReverseCharge: the supplier charged no tax and the business self-accounts
	// for it (GST RCM / VAT reverse charge, e.g. imported services).
	ReverseCharge     bool    `json:"reverse_charge" gorm:"default:false"`
	TaxRegime         string  `json:"tax_regime" gorm:"default:''"`
	Currency          string  `json:"currency" gorm:"default:'INR'"`
	InvoiceDiscount   float64    `json:"invoice_discount" gorm:"default:0"`
	AdditionalCharges float64    `json:"additional_charges" gorm:"default:0"`
	// AdditionalChargeItems is the labelled breakdown behind
	// AdditionalCharges (e.g. [{"label":"Transport","amount":200}]).
	AdditionalChargeItems []AdditionalCharge `json:"additional_charge_items,omitempty" gorm:"type:text;serializer:json"`
	TotalAmount           float64            `json:"total_amount" gorm:"default:0"`
	PaidAmount            float64            `json:"paid_amount" gorm:"default:0"`
	BalanceDue            float64            `json:"balance_due" gorm:"default:0"`
	PaymentMode           string             `json:"payment_mode"`
	BankAccountID         *uuid.UUID         `json:"bank_account_id,omitempty" gorm:"type:uuid;index"`
	// PaymentSplits is the tender breakdown behind PaidAmount (e.g. part
	// cash, part bank). Persisted as JSON so draft bills keep their split
	// configuration; for saved bills the linked PaymentOut rows are the
	// source of truth (see attachPurchaseBillPaymentSplits).
	PaymentSplits []PaymentSplit `json:"payment_splits,omitempty" gorm:"type:text;serializer:json"`
	Notes         string         `json:"notes"`
	Signature     string         `json:"signature"`
	// SourceURL is the original external bill link (e.g. myBillBook
	// https://mybillbook.in/cpp/<id>). Populated during migration import so
	// the source document can be re-opened or re-downloaded later.
	SourceURL string `json:"source_url" gorm:"type:text"`
	// SourceHTMLURL is the object-storage URL of an HTML snapshot of the
	// SourceURL page, captured once during migration. Empty when no snapshot
	// was taken (e.g. link unreachable at import time).
	SourceHTMLURL string             `json:"source_html_url" gorm:"type:text"`
	Items         []PurchaseBillItem `json:"items" gorm:"foreignKey:BillID;constraint:OnDelete:CASCADE;"`
	CreatedAt     time.Time          `json:"created_at"`
	UpdatedAt     time.Time          `json:"updated_at"`
	DeletedAt     gorm.DeletedAt     `json:"deleted_at,omitempty" gorm:"index"`
}

type PurchaseBillItem struct {
	ID          uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	BillID      uuid.UUID  `json:"bill_id" gorm:"type:uuid;not null;index"`
	ProductID   *uuid.UUID `json:"product_id,omitempty" gorm:"type:uuid;index"`
	ItemCode    string     `json:"item_code"`
	Description string     `json:"description"`
	Quantity    float64    `json:"quantity" gorm:"default:1"`
	Unit        string     `json:"unit"`
	UnitPrice   float64    `json:"unit_price" gorm:"default:0"`
	Discount    float64    `json:"discount" gorm:"default:0"`
	TaxRate     float64    `json:"tax_rate" gorm:"default:0"`
	TaxAmount   float64    `json:"tax_amount" gorm:"default:0"`
	TaxCategory string     `json:"tax_category" gorm:"default:''"` // VAT: standard | zero_rated | exempt | out_of_scope
	Total       float64    `json:"total" gorm:"default:0"`
	MRP         float64    `json:"mrp" gorm:"default:0"`
	SalePrice   float64    `json:"sale_price" gorm:"default:0"`
	HSNCode     string     `json:"hsn_code"`
	BatchNo     string     `json:"batch_no"`
	MfgDate     *time.Time `json:"mfg_date,omitempty"`
	ExpDate     *time.Time `json:"exp_date,omitempty"`
	IsNewItem   bool       `json:"is_new_item" gorm:"default:false"`
	Category    string     `json:"category"`
	// ClientItemRef is a frontend-generated UUID per new-item line that survives
	// across save/retry/reload cycles. On edit+resave, the backend uses it to
	// restore the product_id created on a previous (possibly unacknowledged)
	// save instead of creating a duplicate product.
	ClientItemRef *string   `json:"client_item_ref,omitempty" gorm:"type:varchar(36);index:idx_purchase_item_client_ref"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type Account struct {
	ID             uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID         uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Code           string         `json:"code" gorm:"not null;index"` // Account code (e.g., 1000, 1100)
	Name           string         `json:"name" gorm:"not null"`
	AccountType    string         `json:"account_type" gorm:"not null"` // asset, liability, equity, income, expense
	SubType        string         `json:"sub_type"`                     // current_asset, fixed_asset, current_liability, long_term_liability, etc.
	ParentID       *uuid.UUID     `json:"parent_id" gorm:"type:uuid"`
	Parent         *Account       `json:"parent,omitempty" gorm:"foreignKey:ParentID"`
	OpeningBalance float64        `json:"opening_balance" gorm:"default:0"`
	Balance        float64        `json:"balance" gorm:"default:0"`
	IsDefault      bool           `json:"is_default" gorm:"default:false"`
	IsActive       bool           `json:"is_active" gorm:"default:true"`
	Description    string         `json:"description"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	DeletedAt      gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type JournalEntry struct {
	ID          uuid.UUID          `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID      uuid.UUID          `json:"user_id" gorm:"type:uuid;not null;index"`
	EntryNumber string             `json:"entry_number" gorm:"not null;index"`
	EntryDate   time.Time          `json:"entry_date" gorm:"not null"`
	Description string             `json:"description"`
	TotalDebit  float64            `json:"total_debit" gorm:"default:0"`
	TotalCredit float64            `json:"total_credit" gorm:"default:0"`
	Status      string             `json:"status" gorm:"default:'draft'"` // draft, posted
	CreatedAt   time.Time          `json:"created_at"`
	UpdatedAt   time.Time          `json:"updated_at"`
	DeletedAt   gorm.DeletedAt     `json:"deleted_at,omitempty" gorm:"index"`
	Lines       []JournalEntryLine `json:"lines" gorm:"foreignKey:EntryID;constraint:OnDelete:CASCADE;"`
}

type JournalEntryLine struct {
	ID          uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	EntryID     uuid.UUID `json:"entry_id" gorm:"type:uuid;not null;index"`
	AccountID   uuid.UUID `json:"account_id" gorm:"type:uuid;not null"`
	Account     Account   `json:"account,omitempty" gorm:"foreignKey:AccountID"`
	Debit       float64   `json:"debit" gorm:"default:0"`
	Credit      float64   `json:"credit" gorm:"default:0"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type Ledger struct {
	ID              uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	AccountID       uuid.UUID `json:"account_id" gorm:"type:uuid;not null;index"`
	Account         Account   `json:"account,omitempty" gorm:"foreignKey:AccountID"`
	TransactionDate time.Time `json:"transaction_date" gorm:"not null;index"`
	TransactionType string    `json:"transaction_type"`              // journal_entry, invoice, payment, etc.
	ReferenceID     uuid.UUID `json:"reference_id" gorm:"type:uuid"` // JournalEntryID, InvoiceID, etc.
	ReferenceNumber string    `json:"reference_number"`
	Description     string    `json:"description"`
	Debit           float64   `json:"debit" gorm:"default:0"`
	Credit          float64   `json:"credit" gorm:"default:0"`
	Balance         float64   `json:"balance" gorm:"default:0"`
	CreatedAt       time.Time `json:"created_at"`
}

type BankReconciliation struct {
	ID                uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID            uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index"`
	BankAccountID     uuid.UUID  `json:"bank_account_id" gorm:"type:uuid;not null;index"`
	StatementDate     time.Time  `json:"statement_date" gorm:"not null"`
	StatementBalance  float64    `json:"statement_balance" gorm:"default:0"`
	BookBalance       float64    `json:"book_balance" gorm:"default:0"`
	Difference        float64    `json:"difference" gorm:"default:0"`
	ReconciledItems   string     `json:"reconciled_items" gorm:"type:text"`   // JSON array of reconciled item IDs
	UnreconciledItems string     `json:"unreconciled_items" gorm:"type:text"` // JSON array of unreconciled item IDs
	Notes             string     `json:"notes"`
	Status            string     `json:"status" gorm:"default:'draft'"` // draft, reconciled
	ReconciledAt      *time.Time `json:"reconciled_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

type CreditNote struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID    uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	InvoiceID uuid.UUID `json:"invoice_id" gorm:"type:uuid"`
	Invoice   *Invoice  `json:"invoice,omitempty" gorm:"foreignKey:InvoiceID"`
	PartyID   uuid.UUID `json:"party_id" gorm:"type:uuid;not null"`
	Party     Party     `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	// SalesReturnID marks credit notes issued automatically by a processed
	// sales return. Reports that sum sales returns must exclude these to
	// avoid counting the same return twice.
	SalesReturnID    *uuid.UUID       `json:"sales_return_id,omitempty" gorm:"type:uuid;index"`
	SalesReturn      *SalesReturn     `json:"sales_return,omitempty" gorm:"foreignKey:SalesReturnID"`
	CreditNoteNumber string           `json:"credit_note_number" gorm:"not null;index"`
	Reason           string           `json:"reason"`
	TotalAmount      float64          `json:"total_amount" gorm:"default:0"`
	RefundMode       string           `json:"refund_mode"`                   // cash, original_payment, credit_note
	Status           string           `json:"status" gorm:"default:'draft'"` // draft, issued, cancelled
	CancelReason     string           `json:"cancel_reason"`
	CancelledAt      *time.Time       `json:"cancelled_at,omitempty"`
	CancelledBy      string           `json:"cancelled_by"`
	Date             time.Time        `json:"date" gorm:"not null"`
	Items            []CreditNoteItem `json:"items" gorm:"foreignKey:CreditNoteID;constraint:OnDelete:CASCADE;"`
	CreatedAt        time.Time        `json:"created_at"`
	UpdatedAt        time.Time        `json:"updated_at"`
	DeletedAt        gorm.DeletedAt   `json:"deleted_at,omitempty" gorm:"index"`
}

type CreditNoteItem struct {
	ID            uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	CreditNoteID  uuid.UUID `json:"credit_note_id" gorm:"type:uuid;not null;index"`
	InvoiceItemID uuid.UUID `json:"invoice_item_id" gorm:"type:uuid"`
	Description   string    `json:"description"`
	Quantity      float64   `json:"quantity" gorm:"default:1"`
	UnitPrice     float64   `json:"unit_price" gorm:"default:0"`
	TaxRate       float64   `json:"tax_rate" gorm:"default:0"`
	Total         float64   `json:"total" gorm:"default:0"`
	Reason        string    `json:"reason"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type DebitNote struct {
	ID             uuid.UUID     `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID         uuid.UUID     `json:"user_id" gorm:"type:uuid;not null;index"`
	PurchaseBillID uuid.UUID     `json:"purchase_bill_id" gorm:"type:uuid"`
	PurchaseBill   *PurchaseBill `json:"purchase_bill,omitempty" gorm:"foreignKey:PurchaseBillID"`
	PartyID        uuid.UUID     `json:"party_id" gorm:"type:uuid;not null"`
	Party          Party         `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	// PurchaseReturnID marks debit notes issued automatically by a
	// processed purchase return, mirroring CreditNote.SalesReturnID.
	PurchaseReturnID *uuid.UUID      `json:"purchase_return_id,omitempty" gorm:"type:uuid;index"`
	DebitNoteNumber  string          `json:"debit_note_number" gorm:"not null;index"`
	Reason           string          `json:"reason"`
	TotalAmount      float64         `json:"total_amount" gorm:"default:0"`
	RefundMode       string          `json:"refund_mode"`                   // cash, original_payment, debit_note
	Status           string          `json:"status" gorm:"default:'draft'"` // draft, issued, cancelled
	CancelReason     string          `json:"cancel_reason"`
	CancelledAt      *time.Time      `json:"cancelled_at,omitempty"`
	CancelledBy      string          `json:"cancelled_by"`
	Date             time.Time       `json:"date" gorm:"not null"`
	Items            []DebitNoteItem `json:"items" gorm:"foreignKey:DebitNoteID;constraint:OnDelete:CASCADE;"`
	CreatedAt        time.Time       `json:"created_at"`
	UpdatedAt        time.Time       `json:"updated_at"`
	DeletedAt        gorm.DeletedAt  `json:"deleted_at,omitempty" gorm:"index"`
}

type DebitNoteItem struct {
	ID                 uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	DebitNoteID        uuid.UUID `json:"debit_note_id" gorm:"type:uuid;not null;index"`
	PurchaseBillItemID uuid.UUID `json:"purchase_bill_item_id" gorm:"type:uuid"`
	Description        string    `json:"description"`
	Quantity           float64   `json:"quantity" gorm:"default:1"`
	UnitPrice          float64   `json:"unit_price" gorm:"default:0"`
	TaxRate            float64   `json:"tax_rate" gorm:"default:0"`
	Total              float64   `json:"total" gorm:"default:0"`
	Reason             string    `json:"reason"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type Party struct {
	ID             uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID         uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	Name           string    `json:"name" gorm:"not null"`
	Phone          string    `json:"phone"`
	Email          string    `json:"email"`
	GSTIN          string    `json:"gstin"`
	// TRN is the party's VAT registration number (GCC). StateCode holds the
	// UAE emirate code for VAT businesses.
	TRN            string  `json:"trn"`
	// Saudi national address parts (required on ZATCA standard invoices).
	BuildingNumber string `json:"building_number"`
	District       string `json:"district"`
	Address        string    `json:"address"`
	City           string    `json:"city"`
	State          string    `json:"state"`
	Pincode        string    `json:"pincode"`
	StateCode      string    `json:"state_code"`
	Category       string    `json:"category"`
	PartyType      string    `json:"party_type" gorm:"not null"` // customer, vendor
	OpeningBalance float64   `json:"opening_balance" gorm:"default:0"`
	Balance        float64   `json:"balance" gorm:"default:0"`
	CreditLimit    float64   `json:"credit_limit" gorm:"default:0"`
	TAN            string    `json:"tan"`
	PAN            string    `json:"pan"`
	Notes          string    `json:"notes"`
	LoyaltyPoints  int64     `json:"loyalty_points" gorm:"default:0"`
	LoyaltyCash    float64   `json:"loyalty_cash" gorm:"default:0"` // ₹ cashback wallet (cash-mode loyalty)
	// LoyaltyExcluded keeps the customer out of the loyalty program: no
	// earning and no redemption. Existing balances are kept, untouched.
	LoyaltyExcluded bool `json:"loyalty_excluded" gorm:"default:false"`
	// TelegramChatID is set when the customer opens the store's Telegram bot
	// through the party's link and presses Start (see TelegramSettings).
	TelegramChatID   string         `json:"telegram_chat_id"`
	TelegramLinkedAt *time.Time     `json:"telegram_linked_at,omitempty"`
	IsActive         bool           `json:"is_active" gorm:"default:true"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
	DeletedAt        gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type LoyaltySettings struct {
	ID               uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID           uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex"`
	IsEnabled        bool      `json:"is_enabled" gorm:"default:false"`
	SpendAmount      float64   `json:"spend_amount" gorm:"default:100"`   // ₹ spent to earn points
	PointsPerSpend   int64     `json:"points_per_spend" gorm:"default:1"` // points earned per SpendAmount
	PointValue       float64   `json:"point_value" gorm:"default:1"`      // ₹ discount per point redeemed
	MinRedeemPoints  int64     `json:"min_redeem_points" gorm:"default:50"`
	MaxRedeemPercent float64   `json:"max_redeem_percent" gorm:"default:25"` // max % of bill payable with points / cashback
	// RewardType selects how customers are rewarded: "points" (earn points,
	// redeem at PointValue) or "cash" (earn CashbackPercent of the bill as ₹
	// credit, redeemed rupee-for-rupee as a discount).
	RewardType      string  `json:"reward_type" gorm:"default:'points'"`
	CashbackPercent float64 `json:"cashback_percent" gorm:"default:1"`  // % of bill credited as ₹ (cash mode)
	MinRedeemAmount float64 `json:"min_redeem_amount" gorm:"default:0"` // min ₹ cashback per redemption (cash mode)
	// EarnBasis is what the earn rate applies to: "bill" (the invoice total)
	// or "margin" (profit on eligible items: net sale − purchase cost, counting
	// only items whose margin on selling price is at least MinMarginPercent).
	// The same rates are used — points per SpendAmount, or CashbackPercent.
	// "category" ignores those rates and rewards per LoyaltyCategory instead.
	EarnBasis        string  `json:"earn_basis" gorm:"default:'bill'"`
	MinMarginPercent float64 `json:"min_margin_percent" gorm:"default:0"`
	// CategoryScope (category basis): "item" matches each invoice line to a
	// category on its own margin/profit; "invoice" matches the whole bill once.
	CategoryScope string `json:"category_scope" gorm:"default:'item'"`
	// Categories is not a column; handlers fill it from loyalty_categories.
	Categories []LoyaltyCategory `json:"categories" gorm:"-"`
	CreatedAt  time.Time         `json:"created_at"`
	UpdatedAt  time.Time         `json:"updated_at"`
	DeletedAt  gorm.DeletedAt    `json:"deleted_at,omitempty" gorm:"index"`
}

type LoyaltyTransaction struct {
	ID              uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	PartyID         uuid.UUID `json:"party_id" gorm:"type:uuid;not null;index"`
	Party           Party     `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	TransactionType string    `json:"transaction_type" gorm:"not null"` // earn, redeem, adjust, expire
	Points          int64     `json:"points" gorm:"not null"`           // positive = credit, negative = debit
	BalanceAfter    int64     `json:"balance_after" gorm:"not null"`
	// RewardType is "points" or "cash". Cash entries carry the ₹ movement in
	// Amount / AmountBalanceAfter and leave Points / BalanceAfter at 0.
	RewardType         string         `json:"reward_type" gorm:"default:'points'"`
	Amount             float64        `json:"amount" gorm:"default:0"`
	AmountBalanceAfter float64        `json:"amount_balance_after" gorm:"default:0"`
	ReferenceType      string         `json:"reference_type"` // invoice, manual
	ReferenceID        *uuid.UUID     `json:"reference_id,omitempty" gorm:"type:uuid"`
	ReferenceNumber    string         `json:"reference_number"`
	Notes              string         `json:"notes"`
	CreatedAt          time.Time      `json:"created_at"`
	DeletedAt          gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type LoyaltyStats struct {
	TotalMembers            int64   `json:"total_members"`
	TotalPointsOutstanding  int64   `json:"total_points_outstanding"`
	PointsEarnedThisMonth   int64   `json:"points_earned_this_month"`
	PointsRedeemedThisMonth int64   `json:"points_redeemed_this_month"`
	CashOutstanding         float64 `json:"cash_outstanding"`
	CashEarnedThisMonth     float64 `json:"cash_earned_this_month"`
	CashRedeemedThisMonth   float64 `json:"cash_redeemed_this_month"`
}

// LoyaltyCardDesign holds the per-store artwork configuration used when a
// store generates printable PVC loyalty cards. StoreID scopes the row to a
// store; rows with a NULL store_id are the fallback for scopes that have no
// store record. NextSerial is the running counter for the card number series
// and is only advanced inside GenerateLoyaltyCards' transaction.
type LoyaltyCardDesign struct {
	ID           uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID       uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index"`
	StoreID      *uuid.UUID `json:"store_id,omitempty" gorm:"type:uuid;index"`
	Theme        string     `json:"theme" gorm:"default:'midnight'"`
	PrimaryColor string     `json:"primary_color" gorm:"default:'#0f172a'"`
	AccentColor  string     `json:"accent_color" gorm:"default:'#f59e0b'"`
	CardPrefix   string     `json:"card_prefix" gorm:"default:'LC'"`
	CardTitle    string     `json:"card_title"`
	Tagline      string     `json:"tagline" gorm:"default:'LOYALTY REWARDS'"`
	FooterText   string     `json:"footer_text"`
	ShowLogo     bool       `json:"show_logo" gorm:"default:true"`
	ShowChip     bool       `json:"show_chip" gorm:"default:true"`
	IncludeBack  bool       `json:"include_back" gorm:"default:true"`
	BackTerms    string     `json:"back_terms"`
	// ContentJSON holds the full card content configuration (labels, texts and
	// per-element visibility) as JSON. CardTitle/Tagline/FooterText/BackTerms
	// are the legacy single-purpose fields and seed the defaults.
	ContentJSON string `json:"-" gorm:"column:content_json;type:text"`
	// Typography & artwork selections (whitelisted keys resolved client-side).
	FontFamily   string `json:"font_family" gorm:"default:'sans'"`
	NumberFont   string `json:"number_font" gorm:"default:'mono'"`
	Decor        string `json:"decor" gorm:"default:'orbits'"`
	FrontGraphic string `json:"front_graphic" gorm:"default:'none'"`
	BackGraphic  string `json:"back_graphic" gorm:"default:'none'"`
	// LayoutJSON stores per-element geometry {front:{el:{x,y,w,h,size}},back:{…}}
	// in 0.1mm viewBox units, produced by the drag/resize designer.
	LayoutJSON string         `json:"-" gorm:"column:layout_json;type:text"`
	NextSerial int64          `json:"next_serial" gorm:"default:1"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
	DeletedAt  gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// LoyaltyCard is one generated card in a store's loyalty card series. Cards
// are created in batches by GenerateLoyaltyCards; PartyID is reserved for
// assigning a card to a customer later.
type LoyaltyCard struct {
	ID         uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID     uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	StoreID    *uuid.UUID     `json:"store_id,omitempty" gorm:"type:uuid;index;uniqueIndex:idx_loyalty_cards_store_number,priority:1"`
	BatchID    uuid.UUID      `json:"batch_id" gorm:"type:uuid;not null;index"`
	CardNumber string         `json:"card_number" gorm:"not null;index;uniqueIndex:idx_loyalty_cards_store_number,priority:2"`
	Serial     int64          `json:"serial"`
	Status     string         `json:"status" gorm:"default:'active'"` // active, void
	PartyID    *uuid.UUID     `json:"party_id,omitempty" gorm:"type:uuid"`
	Party      *Party         `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	CreatedAt  time.Time      `json:"created_at"`
	DeletedAt  gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type PartyStats struct {
	TotalParties int64   `json:"total_parties"`
	ToCollect    float64 `json:"to_collect"`
	ToPay        float64 `json:"to_pay"`
}

type SalesReturn struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID    uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	PartyID   uuid.UUID `json:"party_id" gorm:"type:uuid;not null"`
	Party     Party     `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	InvoiceID uuid.UUID `json:"invoice_id" gorm:"type:uuid"`
	Invoice   Invoice   `json:"invoice,omitempty" gorm:"foreignKey:InvoiceID"`
	// SettleInvoiceID is the invoice a credit-settled refund is applied
	// against. When unset, the credit settles InvoiceID. It exists so an
	// exchange (return of invoice A's item + purchase on invoice B) can
	// credit invoice B while the credit note still references invoice A.
	SettleInvoiceID *uuid.UUID `json:"settle_invoice_id,omitempty" gorm:"type:uuid"`
	SettleInvoice   *Invoice   `json:"settle_invoice,omitempty" gorm:"foreignKey:SettleInvoiceID"`
	ReturnNumber    string     `json:"return_number" gorm:"not null;index"`
	Date            time.Time  `json:"date" gorm:"not null"`
	Amount          float64    `json:"amount" gorm:"default:0"`
	Status          string     `json:"status" gorm:"default:'draft'"` // draft, processed, cancelled
	Reason          string     `json:"reason"`
	RefundMode      string     `json:"refund_mode"` // cash, original_payment, credit_note
	Notes           string     `json:"notes"`
	// DeductionItems are labelled amounts (restocking fee, damage charges,
	// etc.) withheld from the refund; DeductionTotal is their aggregate.
	DeductionItems []AdditionalCharge `json:"deduction_items,omitempty" gorm:"type:text;serializer:json"`
	DeductionTotal float64            `json:"deduction_total" gorm:"default:0"`
	CancelReason   string             `json:"cancel_reason"`
	CancelledAt    *time.Time         `json:"cancelled_at,omitempty"`
	CancelledBy    string             `json:"cancelled_by"`
	// RefundAmount is the net amount returned to the party
	// (Amount - DeductionTotal); computed on read, not persisted.
	RefundAmount float64           `json:"refund_amount" gorm:"-"`
	Items        []SalesReturnItem `json:"items" gorm:"foreignKey:ReturnID;constraint:OnDelete:CASCADE;"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
	DeletedAt    gorm.DeletedAt    `json:"deleted_at,omitempty" gorm:"index"`
}

type SalesReturnItem struct {
	ID            uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	ReturnID      uuid.UUID  `json:"return_id" gorm:"type:uuid;not null;index"`
	InvoiceItemID uuid.UUID  `json:"invoice_item_id" gorm:"type:uuid"`
	ProductID     *uuid.UUID `json:"product_id,omitempty" gorm:"type:uuid;index"`
	Product       Product    `json:"product,omitempty" gorm:"foreignKey:ProductID"`
	Description   string     `json:"description"`
	Quantity      float64    `json:"quantity" gorm:"default:1"`
	UnitPrice     float64    `json:"unit_price" gorm:"default:0"`
	TaxRate       float64    `json:"tax_rate" gorm:"default:0"`
	Total         float64    `json:"total" gorm:"default:0"`
	Reason        string     `json:"reason"`
	BatchNo       string     `json:"batch_no"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type PurchaseReturn struct {
	ID             uuid.UUID    `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID         uuid.UUID    `json:"user_id" gorm:"type:uuid;not null;index"`
	PartyID        uuid.UUID    `json:"party_id" gorm:"type:uuid;not null"`
	Party          Party        `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	PurchaseBillID uuid.UUID    `json:"purchase_bill_id" gorm:"type:uuid"`
	PurchaseBill   PurchaseBill `json:"purchase_bill,omitempty" gorm:"foreignKey:PurchaseBillID"`
	ReturnNumber   string       `json:"return_number" gorm:"not null;index"`
	Date           time.Time    `json:"date" gorm:"not null"`
	Amount         float64      `json:"amount" gorm:"default:0"`
	Status         string       `json:"status" gorm:"default:'draft'"` // draft, processed, cancelled
	Reason         string       `json:"reason"`
	RefundMode     string       `json:"refund_mode"` // cash, original_payment, credit_note
	Notes          string       `json:"notes"`
	// BillSettledAmount is the share of a credit-settled return applied to
	// the linked bill's paid amount, so cancelling can take back exactly that.
	// Nil on returns processed before it was recorded.
	BillSettledAmount *float64             `json:"bill_settled_amount,omitempty"`
	CancelReason      string               `json:"cancel_reason"`
	CancelledAt       *time.Time           `json:"cancelled_at,omitempty"`
	CancelledBy       string               `json:"cancelled_by"`
	Items             []PurchaseReturnItem `json:"items" gorm:"foreignKey:ReturnID;constraint:OnDelete:CASCADE;"`
	CreatedAt         time.Time            `json:"created_at"`
	UpdatedAt         time.Time            `json:"updated_at"`
	DeletedAt         gorm.DeletedAt       `json:"deleted_at,omitempty" gorm:"index"`
}

type PurchaseReturnItem struct {
	ID                 uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	ReturnID           uuid.UUID `json:"return_id" gorm:"type:uuid;not null;index"`
	PurchaseBillItemID uuid.UUID `json:"purchase_bill_item_id" gorm:"type:uuid"`
	Description        string    `json:"description"`
	Quantity           float64   `json:"quantity" gorm:"default:1"`
	UnitPrice          float64   `json:"unit_price" gorm:"default:0"`
	TaxRate            float64   `json:"tax_rate" gorm:"default:0"`
	Total              float64   `json:"total" gorm:"default:0"`
	Reason             string    `json:"reason"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

type BankAccount struct {
	ID             uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID         uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	AccountName    string         `json:"account_name" gorm:"not null"`
	AccountNumber  string         `json:"account_number" gorm:"not null"`
	BankName       string         `json:"bank_name" gorm:"not null"`
	IFSCCode       string         `json:"ifsc_code"`
	AccountType    string         `json:"account_type" gorm:"default:'savings'"` // savings, current
	OpeningBalance float64        `json:"opening_balance" gorm:"default:0"`
	Balance        float64        `json:"balance" gorm:"default:0"`
	IsActive       bool           `json:"is_active" gorm:"default:true"`
	IsPrimary      bool           `json:"is_primary" gorm:"default:false"`
	Notes          string         `json:"notes"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	DeletedAt      gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type CashTransaction struct {
	ID              uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index;index:idx_cash_txns_user_date,priority:1"`
	AccountID       *uuid.UUID     `json:"account_id,omitempty" gorm:"type:uuid"`
	Account         *BankAccount   `json:"account,omitempty" gorm:"foreignKey:AccountID"`
	TransactionType string         `json:"transaction_type" gorm:"not null"` // add, reduce, transfer_in, transfer_out, payroll, expense, profit_distribution
	Amount          float64        `json:"amount" gorm:"not null"`
	Date            time.Time      `json:"date" gorm:"not null;index:idx_cash_txns_user_date,priority:2"`
	Description     string         `json:"description"`
	Reference       string         `json:"reference"`
	FromAccountID   *uuid.UUID     `json:"from_account_id,omitempty" gorm:"type:uuid"` // For transfers
	ToAccountID     *uuid.UUID     `json:"to_account_id,omitempty" gorm:"type:uuid"`   // For transfers
	IsLinked        bool           `json:"is_linked" gorm:"default:false"`             // Whether linked to invoice/payment
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	DeletedAt       gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type CashBankSummary struct {
	TotalBalance      float64       `json:"total_balance"`
	CashInHand        float64       `json:"cash_in_hand"`
	InitialInvestment float64       `json:"initial_investment"`
	BankAccounts      []BankAccount `json:"bank_accounts"`
	UnlinkedCount     int64         `json:"unlinked_count"`
	UnlinkedAmount    float64       `json:"unlinked_amount"`
	CashNetChange     float64       `json:"cash_net_change"`
	BankNetChange     float64       `json:"bank_net_change"`
}

type PaymentMethodAccountMap struct {
	ID            uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;uniqueIndex:idx_payment_method_map"`
	PaymentMethod string     `json:"payment_method" gorm:"not null;uniqueIndex:idx_payment_method_map"`
	BankAccountID *uuid.UUID `json:"bank_account_id,omitempty" gorm:"type:uuid"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

type Staff struct {
	ID     uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index;uniqueIndex:idx_staff_login,priority:1"`
	// LoginUserID is the account this person signs in with. It opens their own
	// attendance and pay under My Work; an account has one record per store.
	LoginUserID   *uuid.UUID     `json:"login_user_id,omitempty" gorm:"type:uuid;uniqueIndex:idx_staff_login,priority:2,where:login_user_id IS NOT NULL AND deleted_at IS NULL"`
	Name          string         `json:"name" gorm:"not null"`
	Phone         string         `json:"phone"`
	Email         string         `json:"email"`
	Address       string         `json:"address"`
	Designation   string         `json:"designation"`
	Department    string         `json:"department"`
	JoiningDate   *time.Time     `json:"joining_date,omitempty"`
	Salary        float64        `json:"salary" gorm:"default:0"`
	SalaryType    string         `json:"salary_type" gorm:"default:'monthly'"` // monthly, daily, hourly
	BankName      string         `json:"bank_name"`
	AccountNumber pii.String     `json:"account_number"`
	IFSCCode      pii.String     `json:"ifsc_code"`
	AadharNumber  pii.String     `json:"aadhar_number"`
	PANNumber     pii.String     `json:"pan_number"`
	IsActive      bool           `json:"is_active" gorm:"default:true"`
	Notes         string         `json:"notes"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type Attendance struct {
	ID           uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID       uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	StaffID      uuid.UUID      `json:"staff_id" gorm:"type:uuid;not null;index"`
	Staff        Staff          `json:"staff,omitempty" gorm:"foreignKey:StaffID"`
	Date         time.Time      `json:"date" gorm:"not null"`
	Status       string         `json:"status" gorm:"not null"` // present, absent, half_day, paid_leave, weekly_off
	CheckInTime  *time.Time     `json:"check_in_time,omitempty"`
	CheckOutTime *time.Time     `json:"check_out_time,omitempty"`
	WorkHours    float64        `json:"work_hours" gorm:"default:0"`
	Notes        string         `json:"notes"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DeletedAt    gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type AttendanceStats struct {
	TotalStaff int64  `json:"total_staff"`
	Present    int64  `json:"present"`
	Absent     int64  `json:"absent"`
	HalfDay    int64  `json:"half_day"`
	PaidLeave  int64  `json:"paid_leave"`
	WeeklyOff  int64  `json:"weekly_off"`
	Date       string `json:"date"`
}

type Payroll struct {
	ID            uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	StaffID       uuid.UUID `json:"staff_id" gorm:"type:uuid;not null;index"`
	Staff         Staff     `json:"staff,omitempty" gorm:"foreignKey:StaffID"`
	PaymentNumber string    `json:"payment_number" gorm:"not null;index"`
	PaymentDate   time.Time `json:"payment_date" gorm:"not null"`
	StartDate     time.Time `json:"start_date" gorm:"not null"`
	EndDate       time.Time `json:"end_date" gorm:"not null"`
	BasicSalary   float64   `json:"basic_salary" gorm:"default:0"`
	WorkingDays   int       `json:"working_days" gorm:"default:0"`
	PresentDays   int       `json:"present_days" gorm:"default:0"`
	AbsentDays    int       `json:"absent_days" gorm:"default:0"`
	HalfDays      int       `json:"half_days" gorm:"default:0"`
	PaidLeaveDays int       `json:"paid_leave_days" gorm:"default:0"`
	WeeklyOffDays int       `json:"weekly_off_days" gorm:"default:0"`
	Deductions    float64   `json:"deductions" gorm:"default:0"`
	Bonus         float64   `json:"bonus" gorm:"default:0"`
	NetSalary     float64   `json:"net_salary" gorm:"default:0"`
	// PaidAmount is the total actually paid out across Payments. Salary still
	// owed = NetSalary - PaidAmount.
	PaidAmount    float64      `json:"paid_amount" gorm:"default:0"`
	PaymentMode   string       `json:"payment_mode"`                                     // cash, bank_transfer, upi, cheque
	BankAccountID *uuid.UUID   `json:"bank_account_id,omitempty" gorm:"type:uuid;index"` // nil = cash in-hand
	BankAccount   *BankAccount `json:"bank_account,omitempty" gorm:"foreignKey:BankAccountID"`
	ExpenseID     *uuid.UUID   `json:"expense_id,omitempty" gorm:"type:uuid;index"`
	Reference     string       `json:"reference"`
	Notes         string       `json:"notes"`
	Status        string       `json:"status" gorm:"default:'paid'"` // paid, partial, pending
	// IsSettlement marks a payroll created by "pay all dues": it settles
	// accumulated dues rather than a fixed attendance period. Its payable
	// amount is computed over attendance days not covered by any other payroll,
	// and pending deductions/advances fold into it.
	IsSettlement bool             `json:"is_settlement" gorm:"default:false"`
	Payments     []PayrollPayment `json:"payments,omitempty" gorm:"foreignKey:PayrollID"`
	CreatedAt    time.Time        `json:"created_at"`
	UpdatedAt    time.Time        `json:"updated_at"`
	DeletedAt    gorm.DeletedAt   `json:"deleted_at,omitempty" gorm:"index"`
}

// PayrollPayment is one payout against a payroll. A payroll may be settled in
// several partial payments; each creates its own expense, cash-bank
// transaction and GL posting. PaymentNumber is "<payroll>/<n>" (e.g.
// "PAY-001/2") and doubles as the cash transaction reference; backfilled rows
// for payrolls paid before this table existed reuse the bare payroll number.
type PayrollPayment struct {
	ID            uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	PayrollID     uuid.UUID      `json:"payroll_id" gorm:"type:uuid;not null;index"`
	Payroll       *Payroll       `json:"payroll,omitempty" gorm:"foreignKey:PayrollID"`
	PaymentNumber string         `json:"payment_number" gorm:"not null;index"`
	Amount        float64        `json:"amount" gorm:"default:0"`
	PaymentDate   time.Time      `json:"payment_date" gorm:"not null"`
	PaymentMode   string         `json:"payment_mode"`                                     // cash, bank_transfer, upi, cheque
	BankAccountID *uuid.UUID     `json:"bank_account_id,omitempty" gorm:"type:uuid;index"` // nil = cash in-hand
	BankAccount   *BankAccount   `json:"bank_account,omitempty" gorm:"foreignKey:BankAccountID"`
	ExpenseID     *uuid.UUID     `json:"expense_id,omitempty" gorm:"type:uuid;index"`
	Reference     string         `json:"reference"`
	Notes         string         `json:"notes"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type StaffDeduction struct {
	ID                uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID            uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	StaffID           uuid.UUID      `json:"staff_id" gorm:"type:uuid;not null;index"`
	Staff             Staff          `json:"staff,omitempty" gorm:"foreignKey:StaffID"`
	DeductionNumber   string         `json:"deduction_number" gorm:"not null;index"`
	DeductionType     string         `json:"deduction_type" gorm:"not null"` // loan, penalty, advance_recovery, tax, insurance, other
	Amount            float64        `json:"amount" gorm:"default:0"`
	Description       string         `json:"description"`
	DeductionDate     time.Time      `json:"deduction_date" gorm:"not null"`
	IsRecurring       bool           `json:"is_recurring" gorm:"default:false"`
	RecurringPeriod   string         `json:"recurring_period"` // monthly, weekly, biweekly
	TotalInstallments int            `json:"total_installments" gorm:"default:0"`
	InstallmentsPaid  int            `json:"installments_paid" gorm:"default:0"`
	Status            string         `json:"status" gorm:"default:'active'"` // active, completed, cancelled
	Notes             string         `json:"notes"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
	DeletedAt         gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type StaffAdvancePayment struct {
	ID                    uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID                uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	StaffID               uuid.UUID      `json:"staff_id" gorm:"type:uuid;not null;index"`
	Staff                 Staff          `json:"staff,omitempty" gorm:"foreignKey:StaffID"`
	AdvanceNumber         string         `json:"advance_number" gorm:"not null;index"`
	Amount                float64        `json:"amount" gorm:"default:0"`
	Reason                string         `json:"reason"`
	AdvanceDate           time.Time      `json:"advance_date" gorm:"not null"`
	ExpectedRecoveryDate  *time.Time     `json:"expected_recovery_date,omitempty"`
	IsRecovered           bool           `json:"is_recovered" gorm:"default:false"`
	RecoveredAmount       float64        `json:"recovered_amount" gorm:"default:0"`
	PendingAmount         float64        `json:"pending_amount" gorm:"default:0"`
	PaymentMode           string         `json:"payment_mode"`                                     // cash, bank_transfer, upi, cheque
	BankAccountID         *uuid.UUID     `json:"bank_account_id,omitempty" gorm:"type:uuid;index"` // nil = cash in-hand
	BankAccount           *BankAccount   `json:"bank_account,omitempty" gorm:"foreignKey:BankAccountID"`
	Reference             string         `json:"reference"`
	Notes                 string         `json:"notes"`
	Status                string         `json:"status" gorm:"default:'pending'"` // pending, partial, recovered, cancelled
	ExpenseID             *uuid.UUID     `json:"expense_id,omitempty" gorm:"type:uuid;index"`
	CancelReason          string         `json:"cancel_reason,omitempty"`
	CancelledAt           *time.Time     `json:"cancelled_at,omitempty"`
	CancelledBy           string         `json:"cancelled_by,omitempty"`
	RecoveredByPayrollID  *uuid.UUID     `json:"recovered_by_payroll_id,omitempty" gorm:"type:uuid;index"`
	PayrollRecoveryAmount float64        `json:"payroll_recovery_amount" gorm:"default:0"`
	CreatedAt             time.Time      `json:"created_at"`
	UpdatedAt             time.Time      `json:"updated_at"`
	DeletedAt             gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// StaffAdvanceRequest is a staff member asking for a salary advance. Approving
// it creates the StaffAdvancePayment that pays it out.
type StaffAdvanceRequest struct {
	ID             uuid.UUID            `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID         uuid.UUID            `json:"user_id" gorm:"type:uuid;not null;index"`
	StaffID        uuid.UUID            `json:"staff_id" gorm:"type:uuid;not null;index"`
	Staff          Staff                `json:"staff,omitempty" gorm:"foreignKey:StaffID"`
	Amount         float64              `json:"amount" gorm:"not null"`
	Reason         string               `json:"reason"`
	Status         string               `json:"status" gorm:"not null;default:'pending';index"` // pending, approved, rejected, withdrawn
	ApprovedAmount float64              `json:"approved_amount" gorm:"default:0"`
	ReviewNote     string               `json:"review_note"`
	ReviewedByID   *uuid.UUID           `json:"reviewed_by_id,omitempty" gorm:"type:uuid"`
	ReviewedByName string               `json:"reviewed_by_name"`
	ReviewedAt     *time.Time           `json:"reviewed_at,omitempty"`
	AdvanceID      *uuid.UUID           `json:"advance_id,omitempty" gorm:"type:uuid;index"`
	Advance        *StaffAdvancePayment `json:"advance,omitempty" gorm:"foreignKey:AdvanceID"`
	CreatedAt      time.Time            `json:"created_at"`
	UpdatedAt      time.Time            `json:"updated_at"`
	DeletedAt      gorm.DeletedAt       `json:"deleted_at,omitempty" gorm:"index"`
}

// StaffExtraAmount is an extra amount tracked against a staff member beyond
// their regular salary. Direction "deduct" is an extra payout redeemed by the
// staff (like an advance draw) that stays due until a payroll deducts it;
// direction "add" is an extra amount owed to the staff (incentive,
// reimbursement, etc.) that stays due until a payroll adds it. An entry may
// also be paid out immediately via the redeem endpoint instead of waiting for
// payroll — "deduct" entries still stay pending for salary recovery, while
// "add" entries are settled outright by the payout.
type StaffExtraAmount struct {
	ID                 uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID             uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	StaffID            uuid.UUID      `json:"staff_id" gorm:"type:uuid;not null;index"`
	Staff              Staff          `json:"staff,omitempty" gorm:"foreignKey:StaffID"`
	ExtraNumber        string         `json:"extra_number" gorm:"not null;index"`
	Direction          string         `json:"direction" gorm:"not null"` // add, deduct
	Amount             float64        `json:"amount" gorm:"default:0"`
	Reason             string         `json:"reason"`
	EntryDate          time.Time      `json:"entry_date" gorm:"not null"`
	IsRedeemed         bool           `json:"is_redeemed" gorm:"default:false"`
	RedeemedAt         *time.Time     `json:"redeemed_at,omitempty"`
	PaymentMode        string         `json:"payment_mode"`                                     // cash, bank_transfer, upi, cheque
	BankAccountID      *uuid.UUID     `json:"bank_account_id,omitempty" gorm:"type:uuid;index"` // nil = cash in-hand
	BankAccount        *BankAccount   `json:"bank_account,omitempty" gorm:"foreignKey:BankAccountID"`
	ExpenseID          *uuid.UUID     `json:"expense_id,omitempty" gorm:"type:uuid;index"`
	Status             string         `json:"status" gorm:"default:'pending'"` // pending, settled, cancelled
	SettledByPayrollID *uuid.UUID     `json:"settled_by_payroll_id,omitempty" gorm:"type:uuid;index"`
	SettledAmount      float64        `json:"settled_amount" gorm:"default:0"`
	Reference          string         `json:"reference"`
	Notes              string         `json:"notes"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
	DeletedAt          gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type InvoiceSettings struct {
	ID              uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Template        string         `json:"template" gorm:"default:'classic'"` // classic, modern, minimal
	PrimaryColor    string         `json:"primary_color" gorm:"default:'#2563eb'"`
	SecondaryColor  string         `json:"secondary_color" gorm:"default:'#1e40af'"`
	Theme           string         `json:"theme" gorm:"default:'light'"` // light, dark
	ShowLogo        bool           `json:"show_logo" gorm:"default:true"`
	ShowSignature   bool           `json:"show_signature" gorm:"default:false"`
	ShowBankDetails bool           `json:"show_bank_details" gorm:"default:true"`
	ShowTerms       bool           `json:"show_terms" gorm:"default:true"`
	DefaultTerms    string         `json:"default_terms"`
	InvoicePrefix   string         `json:"invoice_prefix" gorm:"default:'INV'"`
	StartingNumber  int            `json:"starting_number" gorm:"default:1"`
	Customization   string         `json:"customization" gorm:"type:text"` // JSON: InvoiceTemplateCustomization
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	DeletedAt       gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type AppearanceSettings struct {
	ID         uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID     uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;uniqueIndex"`
	ColorTheme string         `json:"color_theme" gorm:"default:'crimson'"`
	CustomHex  string         `json:"custom_hex"`
	ThemeMode  string         `json:"theme_mode" gorm:"default:'light'"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
	DeletedAt  gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type PrintSettings struct {
	ID                  uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID              uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	InvoicePrintMode    string         `json:"invoice_print_mode" gorm:"default:'a4'"` // a4, thermal
	PaperSize           string         `json:"paper_size" gorm:"default:'a4'"`         // a4, letter, legal
	Orientation         string         `json:"orientation" gorm:"default:'portrait'"`  // portrait, landscape
	MarginTop           float64        `json:"margin_top" gorm:"default:0.5"`
	MarginBottom        float64        `json:"margin_bottom" gorm:"default:0.5"`
	MarginLeft          float64        `json:"margin_left" gorm:"default:0.5"`
	MarginRight         float64        `json:"margin_right" gorm:"default:0.5"`
	FontSize            int            `json:"font_size" gorm:"default:12"`
	PrintHeader         bool           `json:"print_header" gorm:"default:true"`
	PrintFooter         bool           `json:"print_footer" gorm:"default:true"`
	ThermalPrintSize    string         `json:"thermal_print_size" gorm:"default:'2inch'"` // 1inch, 1.5inch, 2inch, 3inch
	BarcodePrintMode    string         `json:"barcode_print_mode" gorm:"default:'a4'"`    // label, a4
	BarcodeLabelSize    string         `json:"barcode_label_size" gorm:"default:'2inch'"` // 1inch, 1.5inch, 2inch, 3inch (thermal label rolls)
	ThermalPrinterName  string         `json:"thermal_printer_name"`                      // OS printer name (desktop)
	DocumentPrinterName string         `json:"document_printer_name"`                     // OS printer name for A4/PDF (desktop)
	AutoPrintOnPOS      bool           `json:"auto_print_on_pos" gorm:"default:true"`
	CreatedAt           time.Time      `json:"created_at"`
	UpdatedAt           time.Time      `json:"updated_at"`
	DeletedAt           gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type WeighingScaleSettings struct {
	ID                       uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID                   uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	Enabled                  bool      `json:"enabled" gorm:"default:false"`
	Connection               string    `json:"connection" gorm:"default:'serial'"` // serial, keyboard
	Protocol                 string    `json:"protocol" gorm:"default:'generic'"`  // generic, cas, toledo, legacy_fixed
	BaudRate                 int       `json:"baud_rate" gorm:"default:9600"`
	DataBits                 int       `json:"data_bits" gorm:"default:8"`
	StopBits                 int       `json:"stop_bits" gorm:"default:1"`
	Parity                   string    `json:"parity" gorm:"default:'none'"`          // none, even, odd
	ScaleWeightUnit          string    `json:"scale_weight_unit" gorm:"default:'kg'"` // kg, g
	DecimalPlaces            int       `json:"decimal_places" gorm:"default:3"`
	MinWeight                float64   `json:"min_weight" gorm:"default:0.001"`
	TareWeight               float64   `json:"tare_weight" gorm:"default:0"`
	StableReadingsRequired   int       `json:"stable_readings_required" gorm:"default:3"`
	RequireStableWeight      bool      `json:"require_stable_weight" gorm:"default:true"`
	AutoApplyOnPos           bool      `json:"auto_apply_on_pos" gorm:"default:true"`
	AutoApplyOnInvoice       bool      `json:"auto_apply_on_invoice" gorm:"default:true"`
	CsvImportEnabled         bool      `json:"csv_import_enabled" gorm:"default:true"`
	CsvHasHeader             bool      `json:"csv_has_header" gorm:"default:true"`
	CsvDelimiter             string    `json:"csv_delimiter" gorm:"default:','"`                // comma, semicolon, tab
	CsvItemMatchField        string    `json:"csv_item_match_field" gorm:"default:'item_code'"` // auto, sku, item_code, plu
	CsvItemCodeColumn        string    `json:"csv_item_code_column"`
	CsvPluColumn             string    `json:"csv_plu_column"`
	CsvSlugColumn            string    `json:"csv_slug_column"`
	CsvNameColumn            string    `json:"csv_name_column"`
	CsvUnitColumn            string    `json:"csv_unit_column"`
	CsvPriceColumn           string    `json:"csv_price_column"`
	CsvExportWeightItemsOnly bool      `json:"csv_export_weight_items_only" gorm:"default:true"`
	// CsvExtraFields is a JSON array of optional product field keys to append to scale catalog CSV.
	CsvExtraFields       string         `json:"csv_extra_fields" gorm:"type:text;default:'[]'"`
	CsvExportPath        string         `json:"csv_export_path"`
	CsvExportFilename    string         `json:"csv_export_filename"`
	CsvWeightColumn      string         `json:"csv_weight_column,omitempty"` // legacy DB column; use csv_price_column
	BarcodeScanEnabled   bool           `json:"barcode_scan_enabled" gorm:"default:true"`
	BarcodePrefix        string         `json:"barcode_prefix" gorm:"default:'w'"`      // leading char(s), e.g. "w" → w0000112500
	BarcodePrefixStart   int            `json:"barcode_prefix_start" gorm:"default:20"` // legacy EAN range (optional fallback)
	BarcodePrefixEnd     int            `json:"barcode_prefix_end" gorm:"default:29"`
	BarcodePluDigits     int            `json:"barcode_plu_digits" gorm:"default:5"`                // item code digits after prefix
	BarcodePayloadDigits int            `json:"barcode_payload_digits" gorm:"default:5"`            // weight/price digits
	BarcodePayloadType   string         `json:"barcode_payload_type" gorm:"default:'weight_grams'"` // weight_grams, weight_kg_thousandths, price_paise
	CreatedAt            time.Time      `json:"created_at"`
	UpdatedAt            time.Time      `json:"updated_at"`
	DeletedAt            gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type Reminder struct {
	ID               uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID           uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Title            string         `json:"title" gorm:"not null"`
	Description      string         `json:"description"`
	ReminderDate     time.Time      `json:"reminder_date" gorm:"not null"`
	ReminderType     string         `json:"reminder_type" gorm:"not null"` // payment_due, invoice_overdue, tax_filing, custom
	RelatedID        *uuid.UUID     `json:"related_id" gorm:"type:uuid"`   // invoice_id, party_id, etc.
	IsCompleted      bool           `json:"is_completed" gorm:"default:false"`
	Repeat           string         `json:"repeat" gorm:"default:'once'"` // once, daily, weekly, monthly, yearly
	NextReminderDate *time.Time     `json:"next_reminder_date,omitempty"`
	CreatedAt        time.Time      `json:"created_at"`
	UpdatedAt        time.Time      `json:"updated_at"`
	DeletedAt        gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// AttendanceReminderSettings configures the daily on-screen attendance
// reminder shown in the app. The reminder fires when the wall clock in
// Timezone reaches ReminderTime ("HH:MM", 24h). An empty Timezone means
// "use the device's local timezone". RemindLaterMinutes is the snooze
// interval used by the "Remind me later" action.
type AttendanceReminderSettings struct {
	ID                 uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID             uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Enabled            bool           `json:"enabled" gorm:"default:false"`
	ReminderTime       string         `json:"reminder_time" gorm:"default:'09:00'"` // HH:MM, 24h, in Timezone
	Timezone           string         `json:"timezone"`                             // IANA name; empty = device local
	RemindLaterMinutes int            `json:"remind_later_minutes" gorm:"default:30"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
	DeletedAt          gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type Notification struct {
	ID           uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID       uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Type         string         `json:"type" gorm:"not null"` // invoice_due, payment_received, overdue, custom
	Title        string         `json:"title" gorm:"not null"`
	Message      string         `json:"message" gorm:"not null"`
	Channels     string         `json:"channels" gorm:"not null"`         // email, sms, whatsapp, internal (comma-separated)
	SentChannels string         `json:"sent_channels"`                    // Comma-separated list of channels successfully sent
	RelatedID    *uuid.UUID     `json:"related_id" gorm:"type:uuid"`      // invoice_id, party_id, etc.
	RelatedType  string         `json:"related_type"`                     // invoice, payment, party
	Priority     string         `json:"priority" gorm:"default:'normal'"` // low, normal, high, urgent
	Status       string         `json:"status" gorm:"default:'pending'"`  // pending, sent, failed
	ScheduledAt  *time.Time     `json:"scheduled_at,omitempty"`
	SentAt       *time.Time     `json:"sent_at,omitempty"`
	ReadAt       *time.Time     `json:"read_at,omitempty"`
	IsRead       bool           `json:"is_read" gorm:"default:false"`
	ErrorMessage string         `json:"error_message"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DeletedAt    gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type NotificationTemplate struct {
	ID           uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID       uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Name         string         `json:"name" gorm:"not null"`
	Type         string         `json:"type" gorm:"not null"` // invoice_due, payment_received, overdue, welcome
	Subject      string         `json:"subject"`
	Body         string         `json:"body" gorm:"type:text"`
	SMSBody      string         `json:"sms_body"`
	WhatsAppBody string         `json:"whatsapp_body"`
	IsActive     bool           `json:"is_active" gorm:"default:true"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DeletedAt    gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type NotificationPreference struct {
	ID               uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID           uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	NotificationType string    `json:"notification_type" gorm:"not null"` // invoice_due, payment_received, overdue, etc.
	IsEnabled        bool      `json:"is_enabled" gorm:"default:true"`
	EmailEnabled     bool      `json:"email_enabled" gorm:"default:true"`
	SMSEnabled       bool      `json:"sms_enabled" gorm:"default:false"`
	WhatsAppEnabled  bool      `json:"whatsapp_enabled" gorm:"default:false"`
	InternalEnabled  bool      `json:"internal_enabled" gorm:"default:true"`
	LeadDays         int       `json:"lead_days" gorm:"default:0"` // Days before due date to send
	CreatedAt        time.Time `json:"created_at"`
	UpdatedAt        time.Time `json:"updated_at"`
}

// NotificationEvent is a platform-level event definition managed by the super
// admin from the backoffice. When the event is triggered (via the admin API or
// application code calling utils.DispatchNotificationEvent), a notification is
// rendered from the templates below and fanned out to every channel enabled
// both here and in NotificationChannelConfig.
type NotificationEvent struct {
	ID          uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	Key         string    `json:"key" gorm:"uniqueIndex;not null"` // slug e.g. invoice.created
	Name        string    `json:"name" gorm:"not null"`
	Description string    `json:"description"`
	Category    string    `json:"category" gorm:"default:'custom'"` // sales, payments, inventory, system, custom
	IsActive    bool      `json:"is_active" gorm:"default:true"`

	// Per-event channel switches — the matching channel must also be enabled
	// in NotificationChannelConfig for a delivery to be attempted.
	EmailEnabled    bool `json:"email_enabled" gorm:"default:true"`
	SMSEnabled      bool `json:"sms_enabled" gorm:"default:false"`
	WhatsAppEnabled bool `json:"whatsapp_enabled" gorm:"default:false"`
	TelegramEnabled bool `json:"telegram_enabled" gorm:"default:false"`
	PushEnabled     bool `json:"push_enabled" gorm:"default:false"`
	InternalEnabled bool `json:"internal_enabled" gorm:"default:true"`

	// Static recipients (comma or newline separated). Dynamic recipients can
	// also be passed in the trigger payload (email, phone, telegram_chat_id,
	// device_tokens keys).
	RecipientEmails        string `json:"recipient_emails" gorm:"type:text"`
	RecipientPhones        string `json:"recipient_phones" gorm:"type:text"`
	RecipientTelegramChats string `json:"recipient_telegram_chats" gorm:"type:text"`
	PushDeviceTokens       string `json:"push_device_tokens" gorm:"type:text"`
	NotifyStoreOwner       bool   `json:"notify_store_owner" gorm:"default:false"` // also email/SMS the store owner in trigger data.user_id

	// Templates support {{variable}} placeholders substituted from trigger data.
	SubjectTemplate string `json:"subject_template"`
	BodyTemplate    string `json:"body_template" gorm:"type:text"`
	Variables       string `json:"variables" gorm:"type:text"` // comma-separated placeholder names, documentation only

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// NotificationChannelConfig holds the platform-wide configuration for one
// external notification channel (smtp, telegram, whatsapp, sms, push). Secrets
// are stored AES-encrypted in the secrets column as a JSON object and are never
// returned by the API.
type NotificationChannelConfig struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	Channel   string    `json:"channel" gorm:"uniqueIndex;not null"` // smtp, telegram, whatsapp, sms, push
	IsEnabled bool      `json:"is_enabled" gorm:"default:false"`
	Config    string    `json:"config" gorm:"type:text"` // JSON object of non-secret settings
	Secrets   string    `json:"-" gorm:"type:text"`      // encrypted JSON object of secret settings
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// NotificationDelivery is an audit row written for each channel send attempt
// performed by the notification dispatcher.
type NotificationDelivery struct {
	ID           uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	EventID      *uuid.UUID `json:"event_id,omitempty" gorm:"type:uuid;index"`
	EventKey     string     `json:"event_key" gorm:"index"`
	Channel      string     `json:"channel" gorm:"index"` // email, sms, whatsapp, telegram, push, internal
	Recipient    string     `json:"recipient"`
	Subject      string     `json:"subject"`
	Message      string     `json:"message" gorm:"type:text"`
	Status       string     `json:"status" gorm:"index"` // sent, failed
	ErrorMessage string     `json:"error_message"`
	CreatedAt    time.Time  `json:"created_at"`
}

// Announcement is a platform-wide message (announcement, reminder, release
// note, etc.) published by the super admin from the backoffice. Active
// announcements surface to every signed-in user as a tall toast card on the
// dashboard; the card styling is driven by Type and its height by the
// content (body length + optional image).
type Announcement struct {
	ID          uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	Title       string         `json:"title" gorm:"not null"`
	Body        string         `json:"body" gorm:"type:text"`
	Type        string         `json:"type" gorm:"not null;default:'announcement'"` // announcement, reminder, release_note, maintenance, urgent, note
	ImageURL    string         `json:"image_url"`
	LinkURL     string         `json:"link_url"`
	LinkLabel   string         `json:"link_label"`
	IsActive    bool           `json:"is_active" gorm:"default:true"`
	StartsAt    *time.Time     `json:"starts_at,omitempty"`
	EndsAt      *time.Time     `json:"ends_at,omitempty"`
	CreatedByID uuid.UUID      `json:"created_by_id" gorm:"type:uuid;index"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type CAReportSharing struct {
	ID           uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID       uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	CAEmail      string         `json:"ca_email" gorm:"not null"`
	CAName       string         `json:"ca_name"`
	AccessLevel  string         `json:"access_level" gorm:"default:'read_only'"` // read_only, full_access
	IsActive     bool           `json:"is_active" gorm:"default:true"`
	LastSharedAt *time.Time     `json:"last_shared_at,omitempty"`
	Notes        string         `json:"notes"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DeletedAt    gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type Product struct {
	ID                   uuid.UUID        `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID               uuid.UUID        `json:"user_id" gorm:"type:uuid;not null;index;index:idx_products_user_category,priority:1;index:idx_products_user_created,priority:1"`
	Name                 string           `json:"name" gorm:"not null"`
	SKU                  string           `json:"sku" gorm:"uniqueIndex"`
	ItemCode             string           `json:"item_code"`
	PLU                  string           `json:"plu"` // scale PLU — auto-assigned ascending; editable per product
	Category             string           `json:"category" gorm:"index:idx_products_user_category,priority:2"`
	PurchasePrice        float64          `json:"purchase_price" gorm:"default:0"`
	SalePrice            float64          `json:"sale_price" gorm:"default:0"`
	MRP                  float64          `json:"mrp"`
	Unit                 string           `json:"unit" gorm:"default:'PCS'"`
	MinStock             float64          `json:"min_stock" gorm:"default:0"`
	TaxRate              float64          `json:"tax_rate" gorm:"default:0"`
	GstEnabled           bool             `json:"gst_enabled" gorm:"default:false"`
	// TaxCategory is the item's VAT treatment: standard (default) |
	// zero_rated | exempt | out_of_scope. Ignored under GST.
	TaxCategory          string           `json:"tax_category" gorm:"default:''"`
	ItemType             string           `json:"item_type" gorm:"default:'product'"`
	LowStockAlert        bool             `json:"low_stock_alert" gorm:"default:true"`
	HSNCode              string           `json:"hsn_code"`
	Description          string           `json:"description"`
	Discount             string           `json:"discount" gorm:"default:''"`
	EnableBatching       bool             `json:"enable_batching" gorm:"default:false"`
	SalePriceWithTax     bool             `json:"sale_price_with_tax" gorm:"default:true"`
	PurchasePriceWithTax bool             `json:"purchase_price_with_tax" gorm:"default:true"`
	ImageUrl             string           `json:"image_url"`
	IsActive             bool             `json:"is_active" gorm:"default:true"`
	Images               []ProductImage   `json:"images,omitempty" gorm:"foreignKey:ProductID;constraint:OnDelete:CASCADE;"`
	Variants             []ProductVariant `json:"variants,omitempty" gorm:"foreignKey:ProductID;constraint:OnDelete:CASCADE;"`
	CreatedAt            time.Time        `json:"created_at" gorm:"index:idx_products_user_created,priority:2"`
	UpdatedAt            time.Time        `json:"updated_at"`
	DeletedAt            gorm.DeletedAt   `json:"deleted_at,omitempty" gorm:"index"`
}

type ProductImage struct {
	ID        uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	ProductID uuid.UUID      `json:"product_id" gorm:"type:uuid;not null;index"`
	UserID    uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	ImageURL  string         `json:"image_url" gorm:"not null"`
	AltText   string         `json:"alt_text"`
	IsPrimary bool           `json:"is_primary" gorm:"default:false"`
	SortOrder int            `json:"sort_order" gorm:"default:0"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type ProductVariant struct {
	ID             uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	ProductID      uuid.UUID      `json:"product_id" gorm:"type:uuid;not null;index"`
	UserID         uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	VariantName    string         `json:"variant_name" gorm:"not null"`
	VariantSKU     string         `json:"variant_sku" gorm:"uniqueIndex"`
	VariantBarcode string         `json:"variant_barcode"`
	Attributes     string         `json:"attributes" gorm:"type:text"` // JSON string for variant attributes (e.g., {"color": "red", "size": "M"})
	StockQty       float64        `json:"stock_qty" gorm:"default:0"`
	PurchasePrice  float64        `json:"purchase_price" gorm:"default:0"`
	SalePrice      float64        `json:"sale_price" gorm:"default:0"`
	MRP            float64        `json:"mrp"`
	IsActive       bool           `json:"is_active" gorm:"default:true"`
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	DeletedAt      gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type SerialNumber struct {
	ID           uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID       uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	ProductID    uuid.UUID      `json:"product_id" gorm:"type:uuid;not null;index"`
	SerialNumber string         `json:"serial_number" gorm:"not null;uniqueIndex"`
	Status       string         `json:"status" gorm:"default:'in_stock'"` // in_stock, sold, returned, damaged
	WarehouseID  *uuid.UUID     `json:"warehouse_id" gorm:"type:uuid"`
	BatchNo      string         `json:"batch_no"`
	MfgDate      *time.Time     `json:"mfg_date,omitempty"`
	ExpDate      *time.Time     `json:"exp_date,omitempty"`
	CostPrice    float64        `json:"cost_price" gorm:"default:0"`
	SoldDate     *time.Time     `json:"sold_date,omitempty"`
	InvoiceID    *uuid.UUID     `json:"invoice_id" gorm:"type:uuid"`
	Notes        string         `json:"notes"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DeletedAt    gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type Warehouse struct {
	ID            uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index;uniqueIndex:idx_warehouses_user_code"`
	Name          string         `json:"name" gorm:"not null"`
	Code          string         `json:"code" gorm:"not null;uniqueIndex:idx_warehouses_user_code"`
	Address       string         `json:"address"`
	City          string         `json:"city"`
	State         string         `json:"state"`
	Pincode       string         `json:"pincode"`
	ContactPerson string         `json:"contact_person"`
	ContactPhone  string         `json:"contact_phone"`
	ContactEmail  string         `json:"contact_email"`
	IsActive      bool           `json:"is_active" gorm:"default:true"`
	IsDefault     bool           `json:"is_default" gorm:"default:false"`
	Notes         string         `json:"notes"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type Draft struct {
	ID         uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID     uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	EntityType string         `json:"entity_type" gorm:"not null;index"` // product, category, invoice, purchase, sales_return, purchase_return, payment_in, payment_out
	Title      string         `json:"title" gorm:"not null"`
	Data       string         `json:"data" gorm:"type:text;not null"` // JSON string of the form data
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
	DeletedAt  gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type OfflineQueue struct {
	ID           uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID       uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Operation    string         `json:"operation" gorm:"not null"`             // create_invoice, create_payment, update_stock, etc.
	EntityType   string         `json:"entity_type" gorm:"not null"`           // invoice, payment, stock, etc.
	EntityData   string         `json:"entity_data" gorm:"type:text;not null"` // JSON string of the entity data
	Status       string         `json:"status" gorm:"default:'pending'"`       // pending, synced, failed
	ErrorMessage string         `json:"error_message"`
	RetryCount   int            `json:"retry_count" gorm:"default:0"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DeletedAt    gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type POSDraft struct {
	ID        uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID    uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	SessionID *uuid.UUID     `json:"session_id" gorm:"type:uuid;index"`
	Title     string         `json:"title" gorm:"not null"`
	CartData  string         `json:"cart_data" gorm:"type:text;not null"` // JSON string of cart items
	PartyID   *uuid.UUID     `json:"party_id" gorm:"type:uuid"`
	Notes     string         `json:"notes"`
	IsActive  bool           `json:"is_active" gorm:"default:true"` // For tab management
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type MediaFile struct {
	ID           uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID       uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	FileName     string         `json:"file_name" gorm:"not null"`
	OriginalName string         `json:"original_name" gorm:"not null"`
	FilePath     string         `json:"file_path" gorm:"not null;index"`
	FileSize     int64          `json:"file_size" gorm:"not null"`
	MimeType     string         `json:"mime_type" gorm:"not null"`
	StorageType  string         `json:"storage_type" gorm:"default:'local'"` // local, s3
	PublicURL    string         `json:"public_url" gorm:"not null"`
	EntityType   string         `json:"entity_type"` // logo, signature, invoice_attachment, etc.
	EntityID     uuid.UUID      `json:"entity_id" gorm:"type:uuid;index"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DeletedAt    gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type DeliveryChallan struct {
	ID            uuid.UUID             `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID             `json:"user_id" gorm:"type:uuid;not null;index"`
	ChallanNumber string                `json:"challan_number" gorm:"not null;index"`
	PartyID       uuid.UUID             `json:"party_id" gorm:"type:uuid;not null"`
	Party         Party                 `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	InvoiceID     *uuid.UUID            `json:"invoice_id,omitempty" gorm:"type:uuid"`
	Invoice       *Invoice              `json:"invoice,omitempty" gorm:"foreignKey:InvoiceID"`
	Date          time.Time             `json:"date" gorm:"not null"`
	DueDate       *time.Time            `json:"due_date,omitempty"`
	Status        string                `json:"status" gorm:"default:'draft'"` // draft, delivered, cancelled
	SubTotal      float64               `json:"sub_total" gorm:"default:0"`
	TotalQuantity float64               `json:"total_quantity" gorm:"default:0"`
	Notes         string                `json:"notes"`
	Terms         string                `json:"terms"`
	Signature     string                `json:"signature"` // Base64 encoded signature
	VehicleNumber string                `json:"vehicle_number"`
	TransportMode string                `json:"transport_mode"` // road, rail, air, sea
	Items         []DeliveryChallanItem `json:"items" gorm:"foreignKey:ChallanID;constraint:OnDelete:CASCADE;"`
	CreatedAt     time.Time             `json:"created_at"`
	UpdatedAt     time.Time             `json:"updated_at"`
	DeletedAt     gorm.DeletedAt        `json:"deleted_at,omitempty" gorm:"index"`
}

type DeliveryChallanItem struct {
	ID          uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	ChallanID   uuid.UUID `json:"challan_id" gorm:"type:uuid;not null;index"`
	Description string    `json:"description"`
	Quantity    float64   `json:"quantity" gorm:"default:1"`
	Unit        string    `json:"unit"`
	UnitPrice   float64   `json:"unit_price" gorm:"default:0"`
	Total       float64   `json:"total" gorm:"default:0"`
	BatchNo     string    `json:"batch_no"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type SMSMarketing struct {
	ID              uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	CampaignName    string         `json:"campaign_name" gorm:"not null"`
	Message         string         `json:"message" gorm:"not null"`
	TargetAudience  string         `json:"target_audience" gorm:"not null"` // all_customers, specific_customers, all_vendors, specific_vendors
	ScheduledDate   *time.Time     `json:"scheduled_date,omitempty"`
	SentDate        *time.Time     `json:"sent_date,omitempty"`
	Status          string         `json:"status" gorm:"default:'draft'"` // draft, scheduled, sent, failed
	TotalRecipients int            `json:"total_recipients" gorm:"default:0"`
	SentCount       int            `json:"sent_count" gorm:"default:0"`
	FailedCount     int            `json:"failed_count" gorm:"default:0"`
	Notes           string         `json:"notes"`
	Recipients      []SMSRecipient `json:"recipients,omitempty" gorm:"foreignKey:CampaignID"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	DeletedAt       gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type SMSRecipient struct {
	ID           uuid.UUID    `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	CampaignID   uuid.UUID    `json:"campaign_id" gorm:"type:uuid;not null;index"`
	Campaign     SMSMarketing `json:"campaign,omitempty" gorm:"foreignKey:CampaignID"`
	PartyID      *uuid.UUID   `json:"party_id,omitempty" gorm:"type:uuid"`
	Party        *Party       `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	PhoneNumber  string       `json:"phone_number" gorm:"not null"`
	Status       string       `json:"status" gorm:"default:'pending'"` // pending, sent, failed
	ErrorMessage string       `json:"error_message"`
	SentAt       *time.Time   `json:"sent_at,omitempty"`
	CreatedAt    time.Time    `json:"created_at"`
	UpdatedAt    time.Time    `json:"updated_at"`
}

type EmailMarketing struct {
	ID                  uuid.UUID        `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID              uuid.UUID        `json:"user_id" gorm:"type:uuid;not null;index"`
	CampaignName        string           `json:"campaign_name" gorm:"not null"`
	Subject             string           `json:"subject" gorm:"not null"`
	Body                string           `json:"body" gorm:"not null"`
	TargetAudience      string           `json:"target_audience" gorm:"not null"` // all_customers, specific_customers, all_vendors, specific_vendors
	ScheduledDate       *time.Time       `json:"scheduled_date,omitempty"`
	SentDate            *time.Time       `json:"sent_date,omitempty"`
	Status              string           `json:"status" gorm:"default:'draft'"` // draft, scheduled, sent, failed, completed
	TotalRecipients     int              `json:"total_recipients" gorm:"default:0"`
	SentCount           int              `json:"sent_count" gorm:"default:0"`
	FailedCount         int              `json:"failed_count" gorm:"default:0"`
	OpenedCount         int              `json:"opened_count" gorm:"default:0"`
	ClickedCount        int              `json:"clicked_count" gorm:"default:0"`
	IsRecurring         bool             `json:"is_recurring" gorm:"default:false"`
	RecurrenceFrequency string           `json:"recurrence_frequency" gorm:"default:''"` // daily, weekly, monthly
	RecurrenceInterval  int              `json:"recurrence_interval" gorm:"default:0"`
	RecurrenceEndDate   *time.Time       `json:"recurrence_end_date,omitempty"`
	LastSentAt          *time.Time       `json:"last_sent_at,omitempty"`
	Notes               string           `json:"notes"`
	Recipients          []EmailRecipient `json:"recipients,omitempty" gorm:"foreignKey:CampaignID"`
	CreatedAt           time.Time        `json:"created_at"`
	UpdatedAt           time.Time        `json:"updated_at"`
	DeletedAt           gorm.DeletedAt   `json:"deleted_at,omitempty" gorm:"index"`
}

type EmailRecipient struct {
	ID           uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	CampaignID   uuid.UUID      `json:"campaign_id" gorm:"type:uuid;not null;index"`
	Campaign     EmailMarketing `json:"campaign,omitempty" gorm:"foreignKey:CampaignID"`
	PartyID      *uuid.UUID     `json:"party_id,omitempty" gorm:"type:uuid"`
	Party        *Party         `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	EmailAddress string         `json:"email_address" gorm:"not null"`
	Status       string         `json:"status" gorm:"default:'pending'"` // pending, sent, failed, opened, clicked
	ErrorMessage string         `json:"error_message"`
	SentAt       *time.Time     `json:"sent_at,omitempty"`
	OpenedAt     *time.Time     `json:"opened_at,omitempty"`
	ClickedAt    *time.Time     `json:"clicked_at,omitempty"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
}

type WhatsAppMarketing struct {
	ID              uuid.UUID           `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID           `json:"user_id" gorm:"type:uuid;not null;index"`
	CampaignName    string              `json:"campaign_name" gorm:"not null"`
	Message         string              `json:"message" gorm:"not null"`
	MediaURL        string              `json:"media_url"`                       // For image/video messages
	TargetAudience  string              `json:"target_audience" gorm:"not null"` // all_customers, specific_customers, all_vendors, specific_vendors
	ScheduledDate   *time.Time          `json:"scheduled_date,omitempty"`
	SentDate        *time.Time          `json:"sent_date,omitempty"`
	Status          string              `json:"status" gorm:"default:'draft'"` // draft, scheduled, sent, failed
	TotalRecipients int                 `json:"total_recipients" gorm:"default:0"`
	SentCount       int                 `json:"sent_count" gorm:"default:0"`
	FailedCount     int                 `json:"failed_count" gorm:"default:0"`
	DeliveredCount  int                 `json:"delivered_count" gorm:"default:0"`
	ReadCount       int                 `json:"read_count" gorm:"default:0"`
	Notes           string              `json:"notes"`
	Recipients      []WhatsAppRecipient `json:"recipients,omitempty" gorm:"foreignKey:CampaignID"`
	CreatedAt       time.Time           `json:"created_at"`
	UpdatedAt       time.Time           `json:"updated_at"`
	DeletedAt       gorm.DeletedAt      `json:"deleted_at,omitempty" gorm:"index"`
}

type WhatsAppRecipient struct {
	ID           uuid.UUID         `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	CampaignID   uuid.UUID         `json:"campaign_id" gorm:"type:uuid;not null;index"`
	Campaign     WhatsAppMarketing `json:"campaign,omitempty" gorm:"foreignKey:CampaignID"`
	PartyID      *uuid.UUID        `json:"party_id,omitempty" gorm:"type:uuid"`
	Party        *Party            `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	PhoneNumber  string            `json:"phone_number" gorm:"not null"`
	Status       string            `json:"status" gorm:"default:'pending'"` // pending, sent, delivered, read, failed
	ErrorMessage string            `json:"error_message"`
	SentAt       *time.Time        `json:"sent_at,omitempty"`
	DeliveredAt  *time.Time        `json:"delivered_at,omitempty"`
	ReadAt       *time.Time        `json:"read_at,omitempty"`
	CreatedAt    time.Time         `json:"created_at"`
	UpdatedAt    time.Time         `json:"updated_at"`
}

type AuditLog struct {
	ID              uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index"` // data-scope owner (store owner / tenant)
	UserName        string     `json:"user_name"`
	ChangedByUserID *uuid.UUID `json:"changed_by_user_id,omitempty" gorm:"type:uuid;index"` // authenticated user who made the change
	ChangedByName   string     `json:"changed_by_name"`
	Action          string     `json:"action" gorm:"not null;index"`      // create, update, delete, view, login, logout, export, etc.
	EntityType      string     `json:"entity_type" gorm:"not null;index"` // invoice, payment, expense, party, etc.
	EntityID        *uuid.UUID `json:"entity_id" gorm:"type:uuid;index"`
	EntityName      string     `json:"entity_name"`                  // Human-readable name of the entity
	Description     string     `json:"description" gorm:"type:text"` // Detailed description of the action
	IPAddress       string     `json:"ip_address"`
	UserAgent       string     `json:"user_agent"`
	RequestID       string     `json:"request_id,omitempty" gorm:"index"`
	PreviousData    string     `json:"previous_data,omitempty" gorm:"type:text"` // JSON snapshot before update/delete
	NewData         string     `json:"new_data,omitempty" gorm:"type:text"`      // JSON snapshot after create/update
	Changes         string     `json:"changes" gorm:"type:text"`                 // JSON string of changes made
	Status          string     `json:"status" gorm:"default:'success'"`          // success, failed
	ErrorMessage    string     `json:"error_message"`
	CreatedAt       time.Time  `json:"created_at" gorm:"index"`
}

type AuditLogStats struct {
	TotalLogs    int64             `json:"total_logs"`
	TodayLogs    int64             `json:"today_logs"`
	SuccessCount int64             `json:"success_count"`
	FailedCount  int64             `json:"failed_count"`
	TopActions   []ActionCount     `json:"top_actions"`
	TopUsers     []UserActionCount `json:"top_users"`
}

type ActionCount struct {
	Action string `json:"action"`
	Count  int64  `json:"count"`
}

type UserActionCount struct {
	UserName string `json:"user_name"`
	Count    int64  `json:"count"`
}

type Role struct {
	ID          uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID      uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	Name        string    `json:"name" gorm:"not null"`
	Description string    `json:"description"`
	IsDefault   bool      `json:"is_default" gorm:"default:false"`
	IsActive    bool      `json:"is_active" gorm:"default:true"`
	// SystemKey links a seeded role to the user role it describes
	// (super_admin, admin, manager, accountant, staff). Empty for custom
	// roles. System roles can't be deleted and receive newly added
	// permissions from their default template automatically.
	SystemKey   string         `json:"system_key" gorm:"index"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
	Permissions []Permission   `json:"permissions,omitempty" gorm:"many2many:role_permissions;"`
}

type Permission struct {
	ID          uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	Name        string    `json:"name" gorm:"not null;uniqueIndex"`
	Resource    string    `json:"resource" gorm:"not null"` // invoices, payments, parties, etc.
	Action      string    `json:"action" gorm:"not null"`   // create, read, update, delete, export
	Module      string    `json:"module"`                   // UI grouping, e.g. "Sales invoices"
	Label       string    `json:"label"`                    // short human-readable name, e.g. "Create sales invoices"
	Description string    `json:"description"`
	SortOrder   int       `json:"sort_order" gorm:"default:0"`
	// SuperAdminOnly: only super admins may add this permission to a role or
	// take it away. NULL until SeedPermissions fills in the catalog default;
	// read it through utils.IsSuperAdminOnly.
	SuperAdminOnly *bool     `json:"-" gorm:"column:super_admin_only"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

type UserRole struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID    uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	RoleID    uuid.UUID `json:"role_id" gorm:"type:uuid;not null;index"`
	Role      Role      `json:"role,omitempty" gorm:"foreignKey:RoleID"`
	CreatedAt time.Time `json:"created_at"`
}

type IPRestriction struct {
	ID          uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID      uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	IPAddress   string         `json:"ip_address" gorm:"not null;index"`
	Description string         `json:"description"`
	IsAllowed   bool           `json:"is_allowed" gorm:"default:true"` // true for whitelist, false for blacklist
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type DataBackup struct {
	ID          uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID      uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	FileName    string    `json:"file_name" gorm:"not null"`
	FilePath    string    `json:"file_path" gorm:"not null"`
	FileSize    int64     `json:"file_size"`
	Type        string    `json:"type" gorm:"not null"`              // full, incremental
	Status      string    `json:"status" gorm:"default:'completed'"` // pending, completed, failed
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
}

type GDPRRequest struct {
	ID          uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID      uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index"`
	RequestType string     `json:"request_type" gorm:"not null"`    // data_export, data_deletion
	Status      string     `json:"status" gorm:"default:'pending'"` // pending, processing, completed, rejected
	Reason      string     `json:"reason"`
	ProcessedAt *time.Time `json:"processed_at,omitempty"`
	FilePath    string     `json:"file_path"` // For data export
	Notes       string     `json:"notes"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

// GST Compliance Models
type TaxPeriod struct {
	ID            uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Period        string         `json:"period" gorm:"not null;index"` // Format: YYYY-MM (e.g., 2024-01)
	StartDate     time.Time      `json:"start_date" gorm:"not null"`
	EndDate       time.Time      `json:"end_date" gorm:"not null"`
	Status        string         `json:"status" gorm:"default:'open'"`             // open, closed, filed
	GSTR1Status   string         `json:"gstr1_status" gorm:"default:'not_filed'"`  // not_filed, filed, late_filed
	GSTR3BStatus  string         `json:"gstr3b_status" gorm:"default:'not_filed'"` // not_filed, filed, late_filed
	GSTR1FiledAt  *time.Time     `json:"gstr1_filed_at,omitempty"`
	GSTR3BFiledAt *time.Time     `json:"gstr3b_filed_at,omitempty"`
	Notes         string         `json:"notes"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type InputTaxCredit struct {
	ID            uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	TaxPeriod     string         `json:"tax_period" gorm:"not null;index"`    // Format: YYYY-MM
	SourceID      uuid.UUID      `json:"source_id" gorm:"type:uuid;not null"` // PurchaseReceiptID, PurchaseBillID
	SourceType    string         `json:"source_type" gorm:"not null"`         // purchase_receipt, purchase_bill
	CGSTAvailable float64        `json:"cgst_available" gorm:"default:0"`
	SGSTAvailable float64        `json:"sgst_available" gorm:"default:0"`
	IGSTAvailable float64        `json:"igst_available" gorm:"default:0"`
	CGSTUtilized  float64        `json:"cgst_utilized" gorm:"default:0"`
	SGSTUtilized  float64        `json:"sgst_utilized" gorm:"default:0"`
	IGSTUtilized  float64        `json:"igst_utilized" gorm:"default:0"`
	CGSTExpired   float64        `json:"cgst_expired" gorm:"default:0"`
	SGSTExpired   float64        `json:"sgst_expired" gorm:"default:0"`
	IGSTExpired   float64        `json:"igst_expired" gorm:"default:0"`
	EligibleDate  time.Time      `json:"eligible_date"`                     // Date when ITC becomes eligible
	ExpiryDate    *time.Time     `json:"expiry_date,omitempty"`             // Date when ITC expires
	Status        string         `json:"status" gorm:"default:'available'"` // available, utilized, expired, blocked
	Notes         string         `json:"notes"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type GSTFilingStatus struct {
	ID                uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID            uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	TaxPeriod         string         `json:"tax_period" gorm:"not null;index"`
	ReturnType        string         `json:"return_type" gorm:"not null"`       // GSTR1, GSTR3B, GSTR5
	Status            string         `json:"status" gorm:"default:'not_filed'"` // not_filed, ready_to_file, filed, rejected, late_filed
	FilingDate        *time.Time     `json:"filing_date,omitempty"`
	ARN               string         `json:"arn"` // Acknowledgement Reference Number
	ReferenceNumber   string         `json:"reference_number"`
	TotalTaxLiability float64        `json:"total_tax_liability" gorm:"default:0"`
	TaxPaid           float64        `json:"tax_paid" gorm:"default:0"`
	Interest          float64        `json:"interest" gorm:"default:0"`
	Penalty           float64        `json:"penalty" gorm:"default:0"`
	TotalAmountPaid   float64        `json:"total_amount_paid" gorm:"default:0"`
	ErrorMessage      string         `json:"error_message"`
	Notes             string         `json:"notes"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
	DeletedAt         gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type GSTR1Data struct {
	ID                 uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID             uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	TaxPeriod          string         `json:"tax_period" gorm:"not null;index"`
	Section            string         `json:"section" gorm:"not null"` // B2B, B2C, B2CL, EXP, AT, etc.
	InvoiceID          uuid.UUID      `json:"invoice_id" gorm:"type:uuid"`
	InvoiceNumber      string         `json:"invoice_number"`
	InvoiceDate        time.Time      `json:"invoice_date"`
	PartyGSTIN         string         `json:"party_gstin"`
	PartyName          string         `json:"party_name"`
	PlaceOfSupply      string         `json:"place_of_supply"`
	ReverseCharge      bool           `json:"reverse_charge"`
	InvoiceType        string         `json:"invoice_type"` // Regular, SEZ, Deemed Export
	TaxableValue       float64        `json:"taxable_value"`
	CGST               float64        `json:"cgst"`
	SGST               float64        `json:"sgst"`
	IGST               float64        `json:"igst"`
	CESS               float64        `json:"cess"`
	TotalInvoiceValue  float64        `json:"total_invoice_value"`
	HSNCode            string         `json:"hsn_code"`
	Description        string         `json:"description"`
	ExportType         string         `json:"export_type"` // WPAY, WOPAY
	ShippingBillNumber string         `json:"shipping_bill_number"`
	ShippingBillDate   time.Time      `json:"shipping_bill_date"`
	PortCode           string         `json:"port_code"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
	DeletedAt          gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type GSTR3BData struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID    uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	TaxPeriod string    `json:"tax_period" gorm:"not null;index"`

	// Outward Supplies
	SuppliesTaxable      float64 `json:"supplies_taxable"`
	SuppliesNilRated     float64 `json:"supplies_nil_rated"`
	SuppliesExempted     float64 `json:"supplies_exempted"`
	SuppliesNonGST       float64 `json:"supplies_non_gst"`
	TotalOutwardSupplies float64 `json:"total_outward_supplies"`

	// Inward Supplies (Reverse Charge)
	InwardTaxable       float64 `json:"inward_taxable"`
	InwardNilRated      float64 `json:"inward_nil_rated"`
	InwardExempted      float64 `json:"inward_exempted"`
	InwardNonGST        float64 `json:"inward_non_gst"`
	TotalInwardSupplies float64 `json:"total_inward_supplies"`

	// Tax Liability
	IGSTLiability     float64 `json:"igst_liability"`
	CGSTLiability     float64 `json:"cgst_liability"`
	SGSTLiability     float64 `json:"sgst_liability"`
	CESSLiability     float64 `json:"cess_liability"`
	TotalTaxLiability float64 `json:"total_tax_liability"`

	// ITC Available
	IGSTAvailable     float64 `json:"igst_available"`
	CGSTAvailable     float64 `json:"cgst_available"`
	SGSTAvailable     float64 `json:"sgst_available"`
	CESSAvailable     float64 `json:"cess_available"`
	TotalITCAvailable float64 `json:"total_itc_available"`

	// ITC Reversal
	IGSTReversal     float64 `json:"igst_reversal"`
	CGSTReversal     float64 `json:"cgst_reversal"`
	SGSTReversal     float64 `json:"sgst_reversal"`
	CESSReversal     float64 `json:"cess_reversal"`
	TotalITCReversal float64 `json:"total_itc_reversal"`

	// Net ITC
	NetIGST     float64 `json:"net_igst"`
	NetCGST     float64 `json:"net_cgst"`
	NetSGST     float64 `json:"net_sgst"`
	NetCESS     float64 `json:"net_cess"`
	TotalNetITC float64 `json:"total_net_itc"`

	// Tax Payable
	IGSTPayable     float64 `json:"igst_payable"`
	CGSTPayable     float64 `json:"cgst_payable"`
	SGSTPayable     float64 `json:"sgst_payable"`
	CESSPayable     float64 `json:"cess_payable"`
	TotalTaxPayable float64 `json:"total_tax_payable"`

	// Cash Ledger
	OpeningBalance float64 `json:"opening_balance"`
	TaxDeposited   float64 `json:"tax_deposited"`
	TaxPaid        float64 `json:"tax_paid"`
	ClosingBalance float64 `json:"closing_balance"`

	// Interest and Late Fee
	Interest float64 `json:"interest"`
	LateFee  float64 `json:"late_fee"`
	Penalty  float64 `json:"penalty"`

	// Payment Details
	PaymentMode string `json:"payment_mode"`
}

type TaxExemption struct {
	ID            uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Name          string         `json:"name" gorm:"not null"`
	Code          string         `json:"code" gorm:"uniqueIndex"`
	Description   string         `json:"description"`
	ExemptionType string         `json:"exemption_type" gorm:"not null"` // nil_rated, exempted, non_gst
	MaxAmount     float64        `json:"max_amount"`                     // Maximum amount for exemption (0 = unlimited)
	ValidFrom     *time.Time     `json:"valid_from,omitempty"`
	ValidUntil    *time.Time     `json:"valid_until,omitempty"`
	IsApplicable  bool           `json:"is_applicable" gorm:"default:true"`
	Notes         string         `json:"notes"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type TaxRule struct {
	ID              uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Country         string         `json:"country" gorm:"not null"`
	CountryCode     string         `json:"country_code" gorm:"not null"` // ISO 3166-1 alpha-2
	State           string         `json:"state"`
	StateCode       string         `json:"state_code"`
	TaxType         string         `json:"tax_type" gorm:"not null"` // gst, vat, sales_tax, service_tax
	TaxName         string         `json:"tax_name" gorm:"not null"`
	Rate            float64        `json:"rate" gorm:"not null"`             // Tax rate percentage
	IsCompound      bool           `json:"is_compound" gorm:"default:false"` // If true, applies on top of other taxes
	ThresholdAmount float64        `json:"threshold_amount"`                 // Minimum amount for tax to apply
	HSNCode         string         `json:"hsn_code"`                         // Applicable to specific HSN codes
	Category        string         `json:"category"`                         // Applicable to specific categories
	EffectiveFrom   *time.Time     `json:"effective_from,omitempty"`
	EffectiveUntil  *time.Time     `json:"effective_until,omitempty"`
	IsActive        bool           `json:"is_active" gorm:"default:true"`
	Notes           string         `json:"notes"`
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	DeletedAt       gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type TaxRate struct {
	ID          uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID      uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Name        string         `json:"name" gorm:"not null"`
	CGSTRate    float64        `json:"cgst_rate" gorm:"default:0"`
	SGSTRate    float64        `json:"sgst_rate" gorm:"default:0"`
	IGSTRate    float64        `json:"igst_rate" gorm:"default:0"`
	CESSRate    float64        `json:"cess_rate" gorm:"default:0"`
	TotalRate   float64        `json:"total_rate" gorm:"not null"`
	IsDefault   bool           `json:"is_default" gorm:"default:false"`
	Description string         `json:"description"`
	IsActive    bool           `json:"is_active" gorm:"default:true"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type Quotation struct {
	ID                uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID            uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index"`
	QuotationNumber   string     `json:"quotation_number" gorm:"not null;index"`
	PartyID           uuid.UUID  `json:"party_id" gorm:"type:uuid;not null"`
	Date              time.Time  `json:"date" gorm:"not null"`
	ValidUntil        *time.Time `json:"valid_until,omitempty"`
	PaymentTerms      int        `json:"payment_terms" gorm:"default:0"`
	Status            string     `json:"status" gorm:"default:'draft'"`            // draft, sent, accepted, rejected, expired, converted
	ApprovalStatus    string     `json:"approval_status" gorm:"default:'pending'"` // pending, approved, rejected
	ApprovedBy        *uuid.UUID `json:"approved_by" gorm:"type:uuid"`
	ApprovedAt        *time.Time `json:"approved_at,omitempty"`
	SubTotal          float64    `json:"sub_total" gorm:"default:0"`
	DiscountTotal     float64    `json:"discount_total" gorm:"default:0"`
	QuotationDiscount float64    `json:"quotation_discount" gorm:"default:0"`
	AdditionalCharges float64    `json:"additional_charges" gorm:"default:0"`
	// AdditionalChargeItems is the labelled breakdown behind
	// AdditionalCharges.
	AdditionalChargeItems []AdditionalCharge `json:"additional_charge_items,omitempty" gorm:"type:text;serializer:json"`
	TaxTotal              float64            `json:"tax_total" gorm:"default:0"`
	CGSTTotal             float64            `json:"cgst_total" gorm:"default:0"`
	SGSTTotal             float64            `json:"sgst_total" gorm:"default:0"`
	IGSTTotal             float64            `json:"igst_total" gorm:"default:0"`
	RoundOff              float64            `json:"round_off" gorm:"default:0"`
	TotalAmount           float64            `json:"total_amount" gorm:"default:0"`
	Notes                 string             `json:"notes"`
	Terms                 string             `json:"terms"`
	IsInterState          bool               `json:"is_inter_state" gorm:"default:false"`
	PlaceOfSupply         string             `json:"place_of_supply"`
	ReverseCharge         bool               `json:"reverse_charge" gorm:"default:false"`
	TaxRegime             string             `json:"tax_regime" gorm:"default:''"`
	Currency              string             `json:"currency" gorm:"default:'INR'"`
	Signature             string             `json:"signature"`
	ConvertedToInvoiceID  *uuid.UUID         `json:"converted_to_invoice_id" gorm:"type:uuid"`
	ConvertedAt           *time.Time         `json:"converted_at,omitempty"`
	Version               int                `json:"version" gorm:"default:1"`
	Party                 Party              `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	Items                 []QuotationItem    `json:"items" gorm:"foreignKey:QuotationID;constraint:OnDelete:CASCADE;"`
	Versions              []QuotationVersion `json:"versions,omitempty" gorm:"foreignKey:QuotationID;constraint:OnDelete:CASCADE;"`
	CreatedAt             time.Time          `json:"created_at"`
	UpdatedAt             time.Time          `json:"updated_at"`
	DeletedAt             gorm.DeletedAt     `json:"deleted_at,omitempty" gorm:"index"`
}

type QuotationItem struct {
	ID          uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	QuotationID uuid.UUID  `json:"quotation_id" gorm:"type:uuid;not null;index"`
	ProductID   *uuid.UUID `json:"product_id,omitempty" gorm:"type:uuid;index"`
	Product     Product    `json:"product,omitempty" gorm:"foreignKey:ProductID"`
	Description string     `json:"description"`
	Quantity    float64    `json:"quantity" gorm:"default:1"`
	Unit        string     `json:"unit"`
	UnitPrice   float64    `json:"unit_price" gorm:"default:0"`
	Discount    float64    `json:"discount" gorm:"default:0"`
	TaxRate     float64    `json:"tax_rate" gorm:"default:0"`
	CGST        float64    `json:"cgst" gorm:"default:0"`
	SGST        float64    `json:"sgst" gorm:"default:0"`
	IGST        float64    `json:"igst" gorm:"default:0"`
	TaxAmount   float64    `json:"tax_amount" gorm:"default:0"`
	TaxCategory string     `json:"tax_category" gorm:"default:''"`
	Total       float64    `json:"total" gorm:"default:0"`
	HSNCode     string     `json:"hsn_code"`
	SACCode     string     `json:"sac_code"`
	BatchNo     string     `json:"batch_no"`
	ExpDate     *time.Time `json:"exp_date,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
}

type QuotationVersion struct {
	ID            uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	QuotationID   uuid.UUID `json:"quotation_id" gorm:"type:uuid;not null;index"`
	VersionNumber int       `json:"version_number" gorm:"not null"`
	QuotationData string    `json:"quotation_data" gorm:"type:text"` // JSON string of quotation data
	ChangeReason  string    `json:"change_reason"`
	CreatedBy     uuid.UUID `json:"created_by" gorm:"type:uuid"`
	CreatedAt     time.Time `json:"created_at"`
}

type CustomerStatement struct {
	ID              uuid.UUID              `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID              `json:"user_id" gorm:"type:uuid;not null;index"`
	PartyID         uuid.UUID              `json:"party_id" gorm:"type:uuid;not null;index"`
	StatementNumber string                 `json:"statement_number" gorm:"not null;index"`
	FromDate        time.Time              `json:"from_date" gorm:"not null"`
	ToDate          time.Time              `json:"to_date" gorm:"not null"`
	OpeningBalance  float64                `json:"opening_balance" gorm:"default:0"`
	TotalInvoices   float64                `json:"total_invoices" gorm:"default:0"`
	TotalPayments   float64                `json:"total_payments" gorm:"default:0"`
	TotalCredits    float64                `json:"total_credits" gorm:"default:0"`
	TotalDebits     float64                `json:"total_debits" gorm:"default:0"`
	ClosingBalance  float64                `json:"closing_balance" gorm:"default:0"`
	Notes           string                 `json:"notes"`
	GeneratedAt     time.Time              `json:"generated_at"`
	Party           Party                  `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	Transactions    []StatementTransaction `json:"transactions,omitempty" gorm:"foreignKey:StatementID;constraint:OnDelete:CASCADE;"`
	CreatedAt       time.Time              `json:"created_at"`
	UpdatedAt       time.Time              `json:"updated_at"`
	DeletedAt       gorm.DeletedAt         `json:"deleted_at,omitempty" gorm:"index"`
}

type StatementTransaction struct {
	ID              uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	StatementID     uuid.UUID  `json:"statement_id" gorm:"type:uuid;not null;index"`
	TransactionType string     `json:"transaction_type" gorm:"not null"` // invoice, payment, credit_note, debit_note
	ReferenceID     uuid.UUID  `json:"reference_id" gorm:"type:uuid"`    // InvoiceID, PaymentID, etc.
	ReferenceNumber string     `json:"reference_number"`
	Date            time.Time  `json:"date" gorm:"not null"`
	Description     string     `json:"description"`
	Debit           float64    `json:"debit" gorm:"default:0"`
	Credit          float64    `json:"credit" gorm:"default:0"`
	Balance         float64    `json:"balance" gorm:"default:0"`
	DueDate         *time.Time `json:"due_date,omitempty"`
	IsOverdue       bool       `json:"is_overdue" gorm:"default:false"`
	CreatedAt       time.Time  `json:"created_at"`
}

type DeveloperSettings struct {
	ID     uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`

	// Email Service Configuration
	EmailProvider  string `json:"email_provider" gorm:"default:'smtp'"` // smtp, sendgrid, ses, mailgun
	SMTPHost       string `json:"smtp_host"`
	SMTPPort       int    `json:"smtp_port"`
	SMTPUsername   string `json:"smtp_username"`
	SMTPPassword   string `json:"-" gorm:"-"`
	FromEmail      string `json:"from_email"`
	FromName       string `json:"from_name"`
	SendGridAPIKey string `json:"-" gorm:"-"`
	SESAccessKey   string `json:"-" gorm:"-"`
	SESSecretKey   string `json:"-" gorm:"-"`
	MailgunAPIKey  string `json:"-" gorm:"-"`
	MailgunDomain  string `json:"mailgun_domain"`

	// WhatsApp Service Configuration
	WhatsAppProvider          string `json:"whatsapp_provider" gorm:"column:whatsapp_provider;default:'meta'"` // meta, twilio
	WhatsAppAPIKey            string `json:"-" gorm:"-"`
	WhatsAppPhoneNumberID     string `json:"whatsapp_phone_number_id" gorm:"column:whatsapp_phone_number_id"`
	WhatsAppBusinessAccountID string `json:"whatsapp_business_account_id" gorm:"column:whatsapp_business_account_id"`

	// Twilio Configuration
	TwilioAccountSID  string `json:"twilio_account_sid" gorm:"column:twilio_account_sid"`
	TwilioAuthToken   string `json:"-" gorm:"-"`
	TwilioPhoneNumber string `json:"twilio_phone_number"`

	// SMS Service Configuration
	SMSProvider          string `json:"sms_provider" gorm:"default:'twilio'"` // twilio, msg91, textlocal, aws_sns, sendgrid
	TwilioSMSAccountSID  string `json:"twilio_sms_account_sid" gorm:"column:twilio_sms_account_sid"`
	TwilioSMSAuthToken   string `json:"-" gorm:"-"`
	TwilioSMSPhoneNumber string `json:"twilio_sms_phone_number"`
	Msg91SenderID        string `json:"msg91_sender_id"`
	Msg91AuthKey         string `json:"-" gorm:"-"`
	TextLocalSenderID    string `json:"textlocal_sender_id" gorm:"column:textlocal_sender_id"`
	TextLocalAPIKey      string `json:"-" gorm:"-"`

	// AWS SNS Configuration
	AWSAccessKey string `json:"aws_access_key"`
	AWSSecretKey string `json:"-" gorm:"-"`
	AWSRegion    string `json:"aws_region"`

	// SendGrid SMS Configuration
	SendGridSMSAPIKey string `json:"-" gorm:"-"`

	// Timezone is the IANA timezone name (e.g. "Asia/Kolkata") used to interpret
	// scheduled send times for the daily report email scheduler and other
	// time-based automations. Empty falls back to the server's local timezone.
	Timezone string `json:"timezone" gorm:"default:''"`

	// AsyncDailyProfit enables asynchronous daily-profit updates: the Daily
	// Profit Report is served from the materialized daily_profit_entries table
	// which a background cron recalculates every 2 minutes. When off, report
	// columns are computed live from transactions whenever the report is read.
	AsyncDailyProfit bool `json:"async_daily_profit" gorm:"default:false"`

	// BulkDownloadLimit caps how many invoices may be included in a single bulk
	// PDF ZIP download (sales and purchase invoice lists). Values <= 0 fall
	// back to the default of 25.
	BulkDownloadLimit int `json:"bulk_download_limit" gorm:"default:25"`

	// Encrypted fields (database storage only)
	EncryptedSMTPPassword        string `json:"-" gorm:"column:smtp_password"`
	EncryptedSendGridAPIKey      string `json:"-" gorm:"column:sendgrid_api_key"`
	EncryptedSESAccessKey        string `json:"-" gorm:"column:ses_access_key"`
	EncryptedSESSecretKey        string `json:"-" gorm:"column:ses_secret_key"`
	EncryptedMailgunAPIKey       string `json:"-" gorm:"column:mailgun_api_key"`
	EncryptedWhatsAppAPIKey      string `json:"-" gorm:"column:whatsapp_api_key"`
	EncryptedTwilioAccountSID    string `json:"-" gorm:"-"`
	EncryptedTwilioAuthToken     string `json:"-" gorm:"column:twilio_auth_token"`
	EncryptedTwilioSMSAccountSID string `json:"-" gorm:"-"`
	EncryptedTwilioSMSAuthToken  string `json:"-" gorm:"column:twilio_sms_auth_token"`
	EncryptedMsg91AuthKey        string `json:"-" gorm:"column:msg91_auth_key"`
	EncryptedTextLocalAPIKey     string `json:"-" gorm:"column:textlocal_api_key"`
	EncryptedAWSSecretKey        string `json:"-" gorm:"column:aws_secret_key"`
	EncryptedSendGridSMSAPIKey   string `json:"-" gorm:"column:sendgrid_sms_api_key"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type CustomerPortalSettings struct {
	ID                  uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID              uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;uniqueIndex"`
	IsEnabled           bool           `json:"is_enabled" gorm:"default:false"`
	Slug                string         `json:"slug" gorm:"not null;index"`
	WelcomeMessage      string         `json:"welcome_message"`
	AllowSupportTickets bool           `json:"allow_support_tickets" gorm:"default:true"`
	CreatedAt           time.Time      `json:"created_at"`
	UpdatedAt           time.Time      `json:"updated_at"`
	DeletedAt           gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type CustomerPortalAccess struct {
	ID          uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID      uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	PartyID     uuid.UUID      `json:"party_id" gorm:"type:uuid;not null;uniqueIndex:idx_portal_party"`
	Party       Party          `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	PINHash     string         `json:"-" gorm:"not null"`
	IsEnabled   bool           `json:"is_enabled" gorm:"default:true"`
	LastLoginAt *time.Time     `json:"last_login_at,omitempty"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

type SupportTicket struct {
	ID           uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID       uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	PartyID      uuid.UUID      `json:"party_id" gorm:"type:uuid;not null;index"`
	Party        Party          `json:"party,omitempty" gorm:"foreignKey:PartyID"`
	TicketNumber string         `json:"ticket_number" gorm:"not null;index"`
	Subject      string         `json:"subject" gorm:"not null"`
	Description  string         `json:"description" gorm:"type:text"`
	Status       string         `json:"status" gorm:"default:'open'"` // open, in_progress, resolved, closed
	AdminNotes   string         `json:"admin_notes" gorm:"type:text"`
	CreatedAt    time.Time      `json:"created_at"`
	UpdatedAt    time.Time      `json:"updated_at"`
	DeletedAt    gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// SupportRequest is an in-app help request from a user to the platform
// super admin. Distinct from SupportTicket, which belongs to the customer
// portal (parties raising tickets to a business).
type SupportRequest struct {
	ID            uuid.UUID             `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	RequestNumber string                `json:"request_number" gorm:"not null;index"`
	OwnerUserID   uuid.UUID             `json:"owner_user_id" gorm:"type:uuid;not null;index"` // store-owner scope of the requester
	RequesterID   uuid.UUID             `json:"requester_id" gorm:"type:uuid;not null;index"`
	Requester     *User                 `json:"requester,omitempty" gorm:"foreignKey:RequesterID"`
	StoreID       *uuid.UUID            `json:"store_id,omitempty" gorm:"type:uuid;index"`
	Store         *Store                `json:"store,omitempty" gorm:"foreignKey:StoreID"`
	Subject       string                `json:"subject" gorm:"not null"`
	Category      string                `json:"category" gorm:"default:'general'"` // general, billing, bug, feature_request, account
	Message       string                `json:"message" gorm:"type:text;not null"`
	Status        string                `json:"status" gorm:"default:'open'"` // open, in_progress, resolved, closed
	AdminNotes    string                `json:"admin_notes" gorm:"type:text"`
	Replies       []SupportRequestReply `json:"replies,omitempty" gorm:"foreignKey:SupportRequestID"`
	LastReplyAt   *time.Time            `json:"last_reply_at,omitempty"`
	ResolvedAt    *time.Time            `json:"resolved_at,omitempty"`
	CreatedAt     time.Time             `json:"created_at"`
	UpdatedAt     time.Time             `json:"updated_at"`
	DeletedAt     gorm.DeletedAt        `json:"deleted_at,omitempty" gorm:"index"`
}

type SupportRequestReply struct {
	ID               uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	SupportRequestID uuid.UUID `json:"support_request_id" gorm:"type:uuid;not null;index"`
	AuthorID         uuid.UUID `json:"author_id" gorm:"type:uuid;not null"`
	Author           *User     `json:"author,omitempty" gorm:"foreignKey:AuthorID"`
	IsAdmin          bool      `json:"is_admin" gorm:"default:false"`
	Message          string    `json:"message" gorm:"type:text;not null"`
	CreatedAt        time.Time `json:"created_at"`
}

// SupportContactSettings is a singleton row holding the public support
// contact channels shown on the in-app Support page. Editable by super admin.
type SupportContactSettings struct {
	ID             uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	SupportEmail   string         `json:"support_email"`
	WhatsAppNumber string         `json:"whatsapp_number"` // digits incl. country code, used for wa.me links
	CreatedAt      time.Time      `json:"created_at"`
	UpdatedAt      time.Time      `json:"updated_at"`
	DeletedAt      gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// SavedInvoiceTemplate stores reusable invoice line-item / terms presets.
type SavedInvoiceTemplate struct {
	ID          uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID      uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Name        string         `json:"name" gorm:"not null"`
	Description string         `json:"description"`
	Payload     string         `json:"payload" gorm:"type:text;not null"` // JSON: items, terms, notes, payment_terms, etc.
	IsDefault   bool           `json:"is_default" gorm:"default:false"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// InvoiceCustomFieldDefinition defines extra fields shown on invoice forms.
type InvoiceCustomFieldDefinition struct {
	ID         uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID     uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Label      string         `json:"label" gorm:"not null"`
	FieldKey   string         `json:"field_key" gorm:"not null;index"`
	FieldType  string         `json:"field_type" gorm:"default:'text'"` // text, number, date, boolean
	IsRequired bool           `json:"is_required" gorm:"default:false"`
	ShowOnPDF  bool           `json:"show_on_pdf" gorm:"default:true"`
	SortOrder  int            `json:"sort_order" gorm:"default:0"`
	CreatedAt  time.Time      `json:"created_at"`
	UpdatedAt  time.Time      `json:"updated_at"`
	DeletedAt  gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// InvoiceStatusHistory tracks invoice status changes over time.
type InvoiceStatusHistory struct {
	ID         uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	InvoiceID  uuid.UUID `json:"invoice_id" gorm:"type:uuid;not null;index"`
	UserID     uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	FromStatus string    `json:"from_status"`
	ToStatus   string    `json:"to_status" gorm:"not null"`
	Note       string    `json:"note"`
	ChangedBy  string    `json:"changed_by"`
	CreatedAt  time.Time `json:"created_at"`
}

// PageFeatureSettings stores which app pages/menus are enabled for a store.
// PagesJSON is a JSON object of route key -> enabled bool, e.g. {"/pos":true,"/loyalty":false}.
// StoreID scopes the row to a store; rows with a NULL store_id act as the
// global fallback (the pre-store-scoping singleton) used when the active
// store has no row of its own.
type PageFeatureSettings struct {
	ID        uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	StoreID   *uuid.UUID     `json:"store_id,omitempty" gorm:"type:uuid;uniqueIndex:idx_page_feature_store"`
	PagesJSON string         `json:"-" gorm:"column:pages_json;type:text"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// SaleDiscountSettings picks which invoice-level discount style a store uses.
// "manual" keeps the free-form amount/percent entry; "auto" computes the
// discount automatically as DiscountValue percent (discount_type="percent") or
// a flat amount (discount_type="amount") once the sale total reaches
// MinSaleAmount — the player then applies it with an explicit Apply button.
// StoreID scopes the row to a store; rows with a NULL store_id act as the
// global fallback (the pre-store-scoping singleton) used when the active
// store has no row of its own.
type SaleDiscountSettings struct {
	ID      uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	StoreID *uuid.UUID `json:"store_id,omitempty" gorm:"type:uuid;uniqueIndex:idx_sale_discount_store"`
	// IsEnabled is the master switch for discounting across the whole app.
	// When false, every discount input (line discounts, invoice-level
	// discounts, payment in/out discounts, product default discounts) is
	// hidden from the UI — only the dedicated Discount page stays reachable.
	IsEnabled     bool    `json:"is_enabled" gorm:"default:true"`
	Mode          string  `json:"mode" gorm:"default:'manual'"`           // manual, auto
	DiscountType  string  `json:"discount_type" gorm:"default:'percent'"` // percent, amount
	DiscountValue float64 `json:"discount_value" gorm:"default:0"`
	MinSaleAmount float64 `json:"min_sale_amount" gorm:"default:0"`
	// MaxDiscountAmount caps the invoice-level discount a single sale may
	// carry (manual entry and auto rule alike). 0 means no cap. Only super
	// admins can change it.
	MaxDiscountAmount float64        `json:"max_discount_amount" gorm:"default:0"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
	DeletedAt         gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// DailyReportEmailSettings stores per-user configuration for automatically
// emailing a daily/periodic report PDF export to a list of recipients.
// One row per user (UserID is unique). The scheduler reads these rows and
// sends the configured report PDF at the configured time each day.
type DailyReportEmailSettings struct {
	ID              uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex"`
	IsEnabled       bool      `json:"is_enabled" gorm:"default:false"`
	RecipientEmails string    `json:"recipient_emails" gorm:"type:text"` // comma/newline separated
	// SendTelegram also delivers the report PDF to the store's Telegram
	// owner chats (TelegramSettings.OwnerChatIDs).
	SendTelegram    bool           `json:"send_telegram" gorm:"default:false"`
	Period          string         `json:"period" gorm:"default:'daily'"`    // today, daily, weekly, monthly
	SendTime        string         `json:"send_time" gorm:"default:'09:00'"` // HH:MM (24h, server local)
	Subject         string         `json:"subject"`                          // optional custom subject
	LastSentAt      *time.Time     `json:"last_sent_at,omitempty"`           // any send (manual or scheduled)
	LastSentStatus  string         `json:"last_sent_status"`                 // success, partial, failed
	LastSentError   string         `json:"last_sent_error,omitempty"`
	LastScheduledAt *time.Time     `json:"last_scheduled_at,omitempty" gorm:"index"` // scheduler sends only
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	DeletedAt       gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// PartyBalanceReportEmailSettings stores per-user configuration for
// automatically emailing the Party Balance Report PDF (opening/closing balance
// of every party with a non-zero balance) at a scheduled time each day.
type PartyBalanceReportEmailSettings struct {
	ID              uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID          uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex"`
	IsEnabled       bool      `json:"is_enabled" gorm:"default:false"`
	RecipientEmails string    `json:"recipient_emails" gorm:"type:text"` // comma/newline separated
	// SendTelegram also delivers the report PDF to the store's Telegram
	// owner chats (TelegramSettings.OwnerChatIDs).
	SendTelegram    bool           `json:"send_telegram" gorm:"default:false"`
	ReportDay       string         `json:"report_day" gorm:"default:'today'"` // today, previous_day
	PartyType       string         `json:"party_type" gorm:"default:'all'"`   // all, customer, vendor
	SendTime        string         `json:"send_time" gorm:"default:'21:00'"`  // HH:MM (24h, configured timezone)
	Subject         string         `json:"subject"`                           // optional custom subject
	LastSentAt      *time.Time     `json:"last_sent_at,omitempty"`            // any send (manual or scheduled)
	LastSentStatus  string         `json:"last_sent_status"`                  // success, partial, failed
	LastSentError   string         `json:"last_sent_error,omitempty"`
	LastScheduledAt *time.Time     `json:"last_scheduled_at,omitempty" gorm:"index"` // scheduler sends only
	CreatedAt       time.Time      `json:"created_at"`
	UpdatedAt       time.Time      `json:"updated_at"`
	DeletedAt       gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// DBMaintenanceSettings is a system-wide singleton controlling the nightly
// database maintenance job that removes dead tuples and reduces table bloat
// (VACUUM ANALYZE on PostgreSQL; VACUUM + ANALYZE on SQLite). A single row is
// created lazily; the scheduler reloads it every minute and runs the job once
// the configured RunTime (interpreted in Asia/Kolkata, i.e. IST) has passed.
type DBMaintenanceSettings struct {
	ID                uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	IsEnabled         bool           `json:"is_enabled" gorm:"default:false"`
	RunTime           string         `json:"run_time" gorm:"default:'01:00'"` // HH:MM (24h) in Asia/Kolkata
	VacuumFull        bool           `json:"vacuum_full" gorm:"default:false"`
	LastRunAt         *time.Time     `json:"last_run_at,omitempty" gorm:"index"`
	LastRunStatus     string         `json:"last_run_status"` // success, partial, failed
	LastRunError      string         `json:"last_run_error,omitempty"`
	LastRunTables     int            `json:"last_run_tables" gorm:"default:0"`
	LastRunDurationMs int64          `json:"last_run_duration_ms" gorm:"default:0"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
	DeletedAt         gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// DBBackupSettings is a system-wide singleton controlling scheduled database
// backups and the optional upload of each produced dump to a cloud
// destination. A single row is created lazily; the scheduler reloads it every
// minute and runs a backup once the configured schedule (interpreted in
// Asia/Kolkata, i.e. IST) is due. Secret fields are stored encrypted via
// utils.Encrypt and are never serialized to the API (json:"-"); the Has* flags
// are computed per response so the UI can show "configured" placeholders.
type DBBackupSettings struct {
	ID              uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	IsEnabled       bool      `json:"is_enabled" gorm:"default:false"`
	Frequency       string    `json:"frequency" gorm:"default:'daily'"`        // daily | weekly | monthly
	RunTime         string    `json:"run_time" gorm:"default:'02:00'"`         // HH:MM (24h) in Asia/Kolkata
	Weekday         int       `json:"weekday" gorm:"default:1"`                // 0=Sun..6=Sat, weekly only
	MonthDay        int       `json:"month_day" gorm:"default:1"`              // 1-28, monthly only
	RetentionCount  int       `json:"retention_count" gorm:"default:10"`       // local backups to keep, 0 = keep all
	DestinationType string    `json:"destination_type" gorm:"default:'local'"` // local | s3 | gdrive | mega | telegram | custom

	// S3-compatible object storage (AWS S3, Cloudflare R2, MinIO, Spaces).
	S3Endpoint  string `json:"s3_endpoint"` // optional custom endpoint for S3-compatible services
	S3Region    string `json:"s3_region"`
	S3Bucket    string `json:"s3_bucket"`
	S3AccessKey string `json:"s3_access_key"`
	S3SecretKey string `json:"-" gorm:"column:s3_secret_key;type:text"` // encrypted
	S3Prefix    string `json:"s3_prefix"`                               // optional key prefix

	// Google Drive via a service-account JSON key.
	GDriveServiceAccountJSON string `json:"-" gorm:"column:gdrive_service_account_json;type:text"` // encrypted
	GDriveFolderID           string `json:"gdrive_folder_id"`                                      // optional target folder

	// Mega account credentials.
	MegaEmail    string `json:"mega_email"`
	MegaPassword string `json:"-" gorm:"column:mega_password;type:text"` // encrypted

	// Telegram bot delivery (sendDocument API).
	TelegramBotToken string `json:"-" gorm:"column:telegram_bot_token;type:text"` // encrypted
	TelegramChatID   string `json:"telegram_chat_id"`

	// Custom application endpoint: the dump is POSTed as multipart "file".
	CustomURL        string `json:"custom_url"`
	CustomHeaders    string `json:"custom_headers" gorm:"type:text"`              // JSON object of extra headers
	CustomAuthHeader string `json:"-" gorm:"column:custom_auth_header;type:text"` // encrypted Authorization value

	// Read-only flags computed in handlers (not persisted).
	HasS3Secret          bool `json:"has_s3_secret" gorm:"-"`
	HasGDriveCredentials bool `json:"has_gdrive_credentials" gorm:"-"`
	HasMegaPassword      bool `json:"has_mega_password" gorm:"-"`
	HasTelegramBotToken  bool `json:"has_telegram_bot_token" gorm:"-"`
	HasCustomAuthHeader  bool `json:"has_custom_auth_header" gorm:"-"`

	LastRunAt         *time.Time     `json:"last_run_at,omitempty" gorm:"index"`
	LastRunStatus     string         `json:"last_run_status"` // success, partial, failed
	LastRunError      string         `json:"last_run_error,omitempty"`
	LastRunFile       string         `json:"last_run_file,omitempty"`
	LastRunSizeBytes  int64          `json:"last_run_size_bytes" gorm:"default:0"`
	LastRunDurationMs int64          `json:"last_run_duration_ms" gorm:"default:0"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
	DeletedAt         gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// DBBackupRecord tracks one produced database backup: the local dump file,
// where it was uploaded, and the outcome. History is surfaced in the
// Developer Settings UI.
type DBBackupRecord struct {
	ID             uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	FileName       string    `json:"file_name"`
	FilePath       string    `json:"-" gorm:"type:text"` // local absolute path — never exposed
	SizeBytes      int64     `json:"size_bytes"`
	Trigger        string    `json:"trigger"`     // manual | scheduled
	Destination    string    `json:"destination"` // local | s3 | gdrive | mega | telegram | custom
	Status         string    `json:"status"`      // success | partial | failed
	Error          string    `json:"error,omitempty"`
	UploadDetail   string    `json:"upload_detail,omitempty" gorm:"type:text"` // human-readable upload result
	LocalAvailable bool      `json:"local_available" gorm:"-"`                 // computed: file still on disk
	CreatedAt      time.Time `json:"created_at"`
}

// MigrationJob tracks an asynchronous data-migration import (CSV or myBillBook
// ZIP). The frontend enqueues a job, then polls GET /migration/jobs/:id for
// per-row progress until the status reaches "completed" or "failed".
type MigrationJob struct {
	ID            uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index"`
	Kind          string     `json:"kind" gorm:"not null;index"`           // parties, sales, stock-summary, mybillbook, ...
	FileName      string     `json:"file_name"`                            // original uploaded file name
	Options       string     `json:"options" gorm:"type:text"`             // JSON map of form options
	Status        string     `json:"status" gorm:"default:'queued';index"` // queued, running, completed, failed
	Step          string     `json:"step"`                                 // current step label (e.g. "parties")
	CurrentRow    int        `json:"current_row" gorm:"default:0"`         // 1-based row currently being processed
	TotalRows     int        `json:"total_rows" gorm:"default:0"`          // total rows to process (0 if unknown)
	Imported      int        `json:"imported" gorm:"default:0"`            // rows successfully imported so far
	Result        string     `json:"result" gorm:"type:text"`              // JSON result payload (counts, step summary)
	ErrorCount    int        `json:"error_count" gorm:"default:0"`         // number of per-row errors
	Errors        string     `json:"errors" gorm:"type:text"`              // JSON array of per-row error strings (truncated)
	FailureReason string     `json:"failure_reason"`                       // set when status = failed
	StartedAt     *time.Time `json:"started_at,omitempty"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
}

// Partner represents a business partner who receives profit distributions.
type Partner struct {
	ID        uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID    uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Name      string         `json:"name" gorm:"not null"`
	Phone     string         `json:"phone"`
	Email     string         `json:"email"`
	Address   string         `json:"address"`
	PAN       string         `json:"pan"`
	Notes     string         `json:"notes"`
	IsActive  bool           `json:"is_active" gorm:"default:true"`
	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// ProfitDistribution records a payout of profits to a partner. The amount is
// deducted from the selected bank account (nil AccountID = cash in-hand) and a
// linked CashTransaction is written for the cash-bank ledger.
type ProfitDistribution struct {
	ID                 uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID             uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	PartnerID          uuid.UUID      `json:"partner_id" gorm:"type:uuid;not null;index"`
	Partner            *Partner       `json:"partner,omitempty" gorm:"foreignKey:PartnerID"`
	DistributionNumber string         `json:"distribution_number" gorm:"not null;index"`
	Amount             float64        `json:"amount" gorm:"not null"`
	Date               time.Time      `json:"date" gorm:"not null"`
	AccountID          *uuid.UUID     `json:"account_id,omitempty" gorm:"type:uuid;index"` // nil = cash in-hand
	Account            *BankAccount   `json:"account,omitempty" gorm:"foreignKey:AccountID"`
	Description        string         `json:"description"`
	Reference          string         `json:"reference"`
	Notes              string         `json:"notes"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
	DeletedAt          gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// WhatsAppInvoiceSettings configures the automatic "purchase summary"
// WhatsApp message (with the invoice PDF attached) sent to a customer when a
// sales invoice is created. One row per store-owner scope (user_id), so each
// store enables/configures it independently.
type WhatsAppInvoiceSettings struct {
	ID      uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID  uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex"`
	Enabled bool      `json:"enabled" gorm:"default:false"`
	// Provider is the WhatsApp gateway: "whatsapp_cloud" (Meta directly),
	// "fast2sms" (Fast2SMS's Meta-format WhatsApp API) or "twilio" (Twilio
	// Messages API with Content templates). EncryptedAPIKey holds the Meta
	// access token, the Fast2SMS API key or the Twilio Auth Token accordingly.
	Provider string `json:"provider" gorm:"default:'whatsapp_cloud'"`
	// MessageID is the approved template's name in WhatsApp Manager, or the
	// Twilio Content SID (HX...).
	MessageID string `json:"message_id"`
	// PhoneNumberID is the sender's WhatsApp Business phone number ID from
	// Meta → WhatsApp → API Setup, or the Fast2SMS WhatsApp Manager. For
	// Twilio it is the WhatsApp sender number (+14155238886) or a Messaging
	// Service SID (MG...).
	PhoneNumberID string `json:"phone_number_id"`
	// AccountSID is the Twilio Account SID (AC...); unused by other providers.
	AccountSID string `json:"account_sid"`
	// LanguageCode is the template's language (e.g. en, en_US, hi).
	LanguageCode string `json:"language_code" gorm:"default:'en'"`
	// VariableMapping is a comma-separated list of field keys; position N
	// fills template variable {{N}}. See whatsAppInvoiceFields.
	VariableMapping string `json:"variable_mapping"`
	// StoreDisplayName overrides the business/store name used by the
	// store_name field. Empty = use the store name.
	StoreDisplayName string `json:"store_display_name"`
	// TemplateBody is a copy of the approved template's body text, used only
	// for the settings-page preview. The real wording always comes from the
	// approved template; this is never sent.
	TemplateBody string `json:"template_body" gorm:"type:text"`
	// NoLoyalty* configure the alternate template sent while the store's
	// loyalty program is disabled (a template without the points lines).
	// Empty NoLoyaltyMessageID = always send the main template. Language,
	// sender and PDF settings are shared with the main template.
	NoLoyaltyMessageID       string `json:"no_loyalty_message_id"`
	NoLoyaltyVariableMapping string `json:"no_loyalty_variable_mapping"`
	NoLoyaltyTemplateBody    string `json:"no_loyalty_template_body" gorm:"type:text"`
	// AttachPDF sends the invoice PDF as the template's document header. For
	// Twilio the document comes from the Content template's media URL, whose
	// variable must be mapped to the invoice_pdf_file field.
	AttachPDF bool `json:"attach_pdf" gorm:"default:true"`
	// PublicBaseURL is this backend's internet-reachable origin (e.g.
	// https://api.example.com) used to build the PDF link WhatsApp downloads.
	PublicBaseURL string `json:"public_base_url"`
	// CountryCode is prefixed to 10-digit customer numbers.
	CountryCode   string `json:"country_code" gorm:"default:'91'"`
	SendForPOS    bool   `json:"send_for_pos" gorm:"default:true"`
	SendForNonPOS bool   `json:"send_for_non_pos" gorm:"default:true"`
	// NotifyOwnerOnInvoice sends a copy of every sale's invoice message (POS
	// and sales invoices) to OwnerPhones, independent of Enabled (the
	// customer send). Uses the same approved template.
	NotifyOwnerOnInvoice bool `json:"notify_owner_on_invoice" gorm:"default:false"`
	// OwnerPhones are the WhatsApp numbers that receive invoice copies,
	// comma separated, stored normalised (country code + number).
	OwnerPhones string `json:"owner_phones" gorm:"type:text"`
	// PDFLinkTTLMinutes is how long the signed invoice PDF link stays valid.
	// Editable by super admins only. 0 = default (60).
	PDFLinkTTLMinutes int `json:"pdf_link_ttl_minutes" gorm:"default:60"`

	EncryptedAPIKey string `json:"-" gorm:"column:api_key"`

	// InboundToken is the secret in this store's inbound WhatsApp webhook URL
	// (/api/v1/public/whatsapp-webhook/<token>) and its Meta verify token.
	// Replies such as STOP arrive there. Generated on first use.
	InboundToken string `json:"-" gorm:"index"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// WhatsAppInvoiceLog records each invoice WhatsApp send attempt.
type WhatsAppInvoiceLog struct {
	ID            uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	InvoiceID     uuid.UUID `json:"invoice_id" gorm:"type:uuid;index"`
	InvoiceNumber string    `json:"invoice_number"`
	PartyName     string    `json:"party_name"`
	Phone         string    `json:"phone"`
	Trigger       string    `json:"trigger"` // auto, manual, test, copy (owner copy of a sale)
	Status        string    `json:"status"`  // sent, failed, skipped
	RequestID     string    `json:"request_id"`
	Error         string    `json:"error" gorm:"type:text"`
	Response      string    `json:"response" gorm:"type:text"`
	CreatedAt     time.Time `json:"created_at" gorm:"index"`
}

// TelegramSettings is a store's own Telegram bot (created with @BotFather)
// used to send invoices and balance statements to customers, and invoice
// alerts and scheduled reports to the store owner. One row per store-owner
// scope (user_id). A Telegram bot cannot message anyone by phone number: a
// customer is linked once by opening t.me/<bot>?start=<party code> and
// pressing Start, which stores their chat ID on the party; owners link their
// own chat the same way with the owner link. Updates are read by polling
// getUpdates, so no public URL or webhook is needed.
type TelegramSettings struct {
	ID      uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID  uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex"`
	Enabled bool      `json:"enabled" gorm:"default:false"` // master switch for every Telegram send
	// EncryptedBotToken is the BotFather token, AES-encrypted; never returned.
	EncryptedBotToken string `json:"-" gorm:"column:bot_token;type:text"`
	BotUsername       string `json:"bot_username"` // resolved via getMe, without the @
	BotName           string `json:"bot_name"`
	// Invoice to customer, sent automatically after a sale.
	SendInvoiceToCustomer bool `json:"send_invoice_to_customer" gorm:"default:true"`
	SendForPOS            bool `json:"send_for_pos" gorm:"default:true"`
	SendForNonPOS         bool `json:"send_for_non_pos" gorm:"default:true"`
	// Store owner alerts: one message (with PDF) per new invoice to OwnerChatIDs.
	NotifyOwnerOnInvoice bool `json:"notify_owner_on_invoice" gorm:"default:false"`
	// OwnerChatIDs receive owner alerts and scheduled reports (comma separated).
	OwnerChatIDs string `json:"owner_chat_ids" gorm:"type:text"`
	// LastUpdateID is the getUpdates offset bookkeeping for the link poller.
	LastUpdateID int64  `json:"-" gorm:"default:0"`
	PollError    string `json:"poll_error" gorm:"type:text"` // last getUpdates error, shown in settings

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// TelegramMessageLog records each Telegram send attempt (party statements are
// logged in PartyStatementLog with channel "telegram" instead).
type TelegramMessageLog struct {
	ID        uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID    uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index"`
	Kind      string     `json:"kind"` // invoice_customer, invoice_owner, daily_report, party_balance_report, test
	RefID     *uuid.UUID `json:"ref_id,omitempty" gorm:"type:uuid;index"`
	Reference string     `json:"reference"` // invoice number / report name
	PartyName string     `json:"party_name"`
	ChatID    string     `json:"chat_id"`
	Trigger   string     `json:"trigger"` // auto, manual, scheduled, test
	Status    string     `json:"status"`  // sent, failed, skipped
	Error     string     `json:"error" gorm:"type:text"`
	CreatedAt time.Time  `json:"created_at" gorm:"index"`
}

// WebhookLog records one inbound webhook request (WhatsApp replies today) for
// the Developer Settings webhook monitor. Headers and body carry customer
// phone numbers and message text, so they are stored encrypted; secrets in
// the URL (the store's inbound token) are masked before saving.
type WebhookLog struct {
	ID uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	// UserID is the store scope the webhook resolved to; nil when the token
	// in the URL matched no store.
	UserID      *uuid.UUID `json:"user_id,omitempty" gorm:"type:uuid;index"`
	Source      string     `json:"source" gorm:"index"` // whatsapp
	Provider    string     `json:"provider"`            // whatsapp_cloud, fast2sms, twilio
	Method      string     `json:"method"`
	Path        string     `json:"path"`  // token masked
	Query       string     `json:"query"` // secrets masked
	ContentType string     `json:"content_type"`
	RemoteIP    string     `json:"remote_ip"`
	UserAgent   string     `json:"user_agent"`
	Headers     pii.String `json:"headers,omitempty" gorm:"type:text"` // JSON object, credentials redacted
	Body        pii.String `json:"body,omitempty" gorm:"type:text"`    // first 64 KiB
	BodySize    int        `json:"body_size"`
	// BodyTruncated is set when Body holds only the start of the request.
	BodyTruncated bool   `json:"body_truncated"`
	StatusCode    int    `json:"status_code" gorm:"index"`
	Response      string `json:"response" gorm:"type:text"` // first 2 KiB
	DurationMs    int64  `json:"duration_ms"`
	// Outcome is what the handler did: verified, opt_out, opt_in, ignored,
	// unknown_token, rejected, error…; Summary says it in a sentence.
	Outcome   string    `json:"outcome" gorm:"index"`
	Summary   string    `json:"summary"`
	Error     string    `json:"error" gorm:"type:text"`
	CreatedAt time.Time `json:"created_at" gorm:"index"`
}

// PartyStatementSettings configures sending a party's balance summary with
// the detailed periodic statement PDF (balance reminder). Channel-agnostic:
// the WhatsApp section reuses the store's WhatsApp gateway credentials from
// WhatsAppInvoiceSettings and only adds the statement's own template; Telegram
// and email get their own sections here later.
type PartyStatementSettings struct {
	ID     uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex"`
	// DefaultPeriod preselects the statement period in the send dialogs:
	// this_week, previous_week, this_month, previous_month, last_n_days,
	// this_quarter, this_fy, …
	DefaultPeriod string `json:"default_period" gorm:"default:'previous_month'"`
	// DefaultPeriodDays is N for the last_n_days period.
	DefaultPeriodDays int `json:"default_period_days" gorm:"default:30"`

	// WhatsAppMessageID is the approved statement template's name, or the
	// Twilio Content SID (HX...).
	WhatsAppMessageID string `json:"whatsapp_message_id"`
	// WhatsAppLanguageCode overrides the invoice template's language; empty =
	// use the invoice template's language.
	WhatsAppLanguageCode string `json:"whatsapp_language_code"`
	// WhatsAppVariableMapping: comma-separated statement field keys; position
	// N fills template variable {{N}}. See partyStatementFields.
	WhatsAppVariableMapping string `json:"whatsapp_variable_mapping"`
	// WhatsAppTemplateBody is a preview-only copy of the approved body.
	WhatsAppTemplateBody string `json:"whatsapp_template_body" gorm:"type:text"`
	// WhatsAppAttachPDF sends the statement PDF as the document header (for
	// Twilio, via the media URL variable mapped to statement_pdf_file).
	WhatsAppAttachPDF bool `json:"whatsapp_attach_pdf" gorm:"default:true"`

	// TelegramMessage is the text sent with the statement PDF on Telegram,
	// with {field} placeholders (see partyStatementFields). Empty = default.
	TelegramMessage string `json:"telegram_message" gorm:"type:text"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// PartyStatementLog records each party statement send attempt on any channel.
type PartyStatementLog struct {
	ID             uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID         uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	PartyID        uuid.UUID `json:"party_id" gorm:"type:uuid;index"`
	PartyName      string    `json:"party_name"`
	Channel        string    `json:"channel"`   // whatsapp, telegram
	Recipient      string    `json:"recipient"` // phone / chat id / email
	FromDate       string    `json:"from_date"`
	ToDate         string    `json:"to_date"`
	OpeningBalance float64   `json:"opening_balance"`
	ClosingBalance float64   `json:"closing_balance"`
	Trigger        string    `json:"trigger"` // manual, bulk, test
	Status         string    `json:"status"`  // sent, failed, skipped
	RequestID      string    `json:"request_id"`
	Error          string    `json:"error" gorm:"type:text"`
	Response       string    `json:"response" gorm:"type:text"`
	CreatedAt      time.Time `json:"created_at" gorm:"index"`
}

// PartyStatementExclusion marks a party that bulk sends and schedules must
// not send statements to (e.g. a disputed or settled account). A statement
// sent to that one party by hand still goes.
type PartyStatementExclusion struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID    uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex:idx_party_statement_exclusion"`
	PartyID   uuid.UUID `json:"party_id" gorm:"type:uuid;not null;uniqueIndex:idx_party_statement_exclusion"`
	CreatedAt time.Time `json:"created_at"`
}

// PartyStatementSchedule sends party balance statements automatically: once
// at a date, or daily / weekly / monthly at SendTime in Timezone (default: the store's).
// The statement period is a preset resolved relative to each run (e.g.
// previous_month on the 1st). Recipients are fixed PartyIDs or, when empty,
// every party matching the filters at run time.
type PartyStatementSchedule struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID    uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	Name      string    `json:"name"`
	IsEnabled bool      `json:"is_enabled" gorm:"default:true"`
	Channel   string    `json:"channel" gorm:"default:'whatsapp'"`

	Frequency  string `json:"frequency"`                        // once, daily, weekly, monthly
	RunDate    string `json:"run_date"`                         // once: YYYY-MM-DD
	Weekday    int    `json:"weekday"`                          // weekly: 0=Sunday … 6=Saturday
	DayOfMonth int    `json:"day_of_month"`                     // monthly: 1–28, 0 = last day
	SendTime   string `json:"send_time" gorm:"default:'10:00'"` // HH:MM (24h, in Timezone)
	Timezone   string `json:"timezone" gorm:"default:''"`       // IANA name; empty = store timezone

	Period     string `json:"period"`      // statement period preset, or custom (once only)
	PeriodDays int    `json:"period_days"` // N for last_n_days
	FromDate   string `json:"from_date"`   // custom period start
	ToDate     string `json:"to_date"`     // custom period end

	PartyIDs           string `json:"party_ids" gorm:"type:text"` // comma-separated; empty = use filters
	PartyType          string `json:"party_type"`                 // customer, vendor, "" = all
	Category           string `json:"category"`
	Balance            string `json:"balance"` // to_collect, to_pay, "" = all
	Search             string `json:"search"`
	IncludeZeroBalance bool   `json:"include_zero_balance"`

	NextRunAt      *time.Time `json:"next_run_at,omitempty" gorm:"index"`
	LastRunAt      *time.Time `json:"last_run_at,omitempty"`
	LastRunStatus  string     `json:"last_run_status"` // success, partial, failed
	LastRunSummary string     `json:"last_run_summary"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// PartyStatementRunOverride changes one party's statement for a single run of
// a schedule; the party record and later runs are untouched. Rows are never
// edited in place: saving again soft-deletes the old row and adds a new one,
// so a PDF link already sent keeps serving exactly what was sent.
type PartyStatementRunOverride struct {
	ID         uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID     uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	ScheduleID uuid.UUID `json:"schedule_id" gorm:"type:uuid;not null;index:idx_party_statement_run_override"`
	RunKey     string    `json:"run_key" gorm:"not null;index:idx_party_statement_run_override"` // the run's time, RFC 3339 UTC
	PartyID    uuid.UUID `json:"party_id" gorm:"type:uuid;not null"`

	Skip bool `json:"skip"` // send this party nothing in this run
	// Channel is what Recipient belongs to: a mobile number (whatsapp) or chat
	// ID (telegram). Recipient is ignored if the schedule changes channel.
	Channel   string `json:"channel"`
	Recipient string `json:"recipient"`
	// Details shown in the message and PDF; empty = from the party record.
	PartyName string `json:"party_name"`
	Address   string `json:"address" gorm:"type:text"`
	GSTIN     string `json:"gstin"`
	// Statement period; empty = the schedule's period.
	FromDate string `json:"from_date"`
	ToDate   string `json:"to_date"`

	CreatedAt time.Time      `json:"created_at"`
	DeletedAt gorm.DeletedAt `json:"-" gorm:"index"`
}
