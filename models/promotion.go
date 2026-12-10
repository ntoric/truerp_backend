package models

import (
	"database/sql/driver"
	"encoding/json"
	"fmt"
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Promotion is a scheduled promotional discount the biller is offered while
// billing (sales invoice form and POS). It never applies itself: billing
// screens list the promotions that are live for the bill's date and the biller
// applies the ones they want, which fills the ordinary line discount (product
// scope) or invoice discount (invoice scope).
//
// Scope "product" targets lines: every product (ApplyTo "all"), chosen
// products (ProductIDs) or chosen categories (Categories). Scope "invoice"
// discounts the whole bill once it reaches MinAmount.
//
// DiscountType: "percent" (DiscountValue % off), "flat" (DiscountValue off —
// per unit for product scope, off the bill for invoice scope) or
// "fixed_price" (product scope only: each unit sells at DiscountValue).
//
// Schedule: the promotion runs between StartDate and EndDate (either may be
// empty for an open end). Recurrence narrows the days inside that period:
// "none" every day, "weekly" only on Weekdays (0 = Sunday … 6 = Saturday),
// "monthly" only on MonthDays (1–31; 31 also matches the last day of shorter
// months). Months (1–12), when set, limits it to those months of the year,
// and StartTime/EndTime ("HH:MM", local) to a time window within the day.
type Promotion struct {
	ID            uuid.UUID      `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID        uuid.UUID      `json:"user_id" gorm:"type:uuid;not null;index"`
	Name          string         `json:"name" gorm:"not null"`
	Description   string         `json:"description"`
	Scope         string         `json:"scope" gorm:"default:'product'"` // product, invoice
	ApplyTo       string         `json:"apply_to" gorm:"default:'all'"`  // all, products, categories (product scope)
	ProductIDs    StringList     `json:"product_ids" gorm:"type:text"`
	Categories    StringList     `json:"categories" gorm:"type:text"`
	DiscountType  string         `json:"discount_type" gorm:"default:'percent'"` // percent, flat, fixed_price
	DiscountValue float64        `json:"discount_value" gorm:"default:0"`
	MinQuantity   float64        `json:"min_quantity" gorm:"default:0"`  // product scope: minimum line quantity
	MinAmount     float64        `json:"min_amount" gorm:"default:0"`    // invoice scope: minimum bill amount
	MaxDiscount   float64        `json:"max_discount" gorm:"default:0"`  // cap per bill/line, 0 = none
	StartDate     string         `json:"start_date"`                     // YYYY-MM-DD, empty = no start
	EndDate       string         `json:"end_date"`                       // YYYY-MM-DD, empty = no end
	Recurrence    string         `json:"recurrence" gorm:"default:'none'"` // none, weekly, monthly
	Weekdays      IntList        `json:"weekdays" gorm:"type:text"`
	MonthDays     IntList        `json:"month_days" gorm:"type:text"`
	Months        IntList        `json:"months" gorm:"type:text"`
	StartTime     string         `json:"start_time"` // HH:MM, empty = all day
	EndTime       string         `json:"end_time"`   // HH:MM
	IsActive      bool           `json:"is_active" gorm:"default:true"`
	CreatedAt     time.Time      `json:"created_at"`
	UpdatedAt     time.Time      `json:"updated_at"`
	DeletedAt     gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// StringList is stored as a JSON array in a text column.
type StringList []string

func (l StringList) Value() (driver.Value, error) {
	if l == nil {
		return "[]", nil
	}
	b, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func (l *StringList) Scan(value interface{}) error {
	raw, err := jsonColumnBytes(value)
	if err != nil {
		return fmt.Errorf("cannot scan %T into StringList", value)
	}
	if len(raw) == 0 {
		*l = StringList{}
		return nil
	}
	return json.Unmarshal(raw, l)
}

// IntList is stored as a JSON array in a text column.
type IntList []int

func (l IntList) Value() (driver.Value, error) {
	if l == nil {
		return "[]", nil
	}
	b, err := json.Marshal(l)
	if err != nil {
		return nil, err
	}
	return string(b), nil
}

func (l *IntList) Scan(value interface{}) error {
	raw, err := jsonColumnBytes(value)
	if err != nil {
		return fmt.Errorf("cannot scan %T into IntList", value)
	}
	if len(raw) == 0 {
		*l = IntList{}
		return nil
	}
	return json.Unmarshal(raw, l)
}

func jsonColumnBytes(value interface{}) ([]byte, error) {
	switch v := value.(type) {
	case nil:
		return nil, nil
	case string:
		return []byte(v), nil
	case []byte:
		return v, nil
	default:
		return nil, fmt.Errorf("unsupported type %T", value)
	}
}
