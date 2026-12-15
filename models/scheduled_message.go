package models

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ScheduledMessage is a custom message (payment reminder, meeting reminder,
// greeting, notice…) that a store sends on a schedule to its customers,
// vendors, staff, app users or extra contacts over WhatsApp, Telegram, email
// and SMS, using the store's existing connections (Settings → Customer
// Messaging → Scheduled messages).
//
// Rows are keyed by UserID, the store owner resolved from X-Store-ID, so a
// schedule belongs to exactly one store. StoreID is kept for the store's
// display details and its app users.
type ScheduledMessage struct {
	ID      uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID  uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index"`
	StoreID *uuid.UUID `json:"store_id,omitempty" gorm:"type:uuid;index"`

	Name string `json:"name" gorm:"not null"`
	// Channels is a comma-separated subset of whatsapp,telegram,email,sms.
	Channels string `json:"channels"`

	// Message is the common text (Telegram, SMS, email fallback and the
	// {{message}} placeholder of the WhatsApp template).
	Message      string `json:"message" gorm:"type:text"`
	SMSMessage   string `json:"sms_message" gorm:"type:text"`
	EmailSubject string `json:"email_subject"`
	EmailBody    string `json:"email_body" gorm:"type:text"`
	// WhatsApp business-initiated messages must use an approved template.
	WATemplateName string `json:"wa_template_name"`
	WALanguage     string `json:"wa_language" gorm:"default:'en'"`
	// WAVariables is a JSON array; entry i fills body variable {{i+1}}.
	WAVariables string `json:"wa_variables" gorm:"type:text"`

	// PartyAudience: none, all_customers, all_vendors, all_parties, category,
	// customers_due (customers who owe the store), vendors_due (vendors the
	// store owes), specific.
	PartyAudience string `json:"party_audience" gorm:"default:'none'"`
	PartyCategory string `json:"party_category"`
	PartyIDs      string `json:"party_ids" gorm:"type:text"` // JSON array (specific)
	// AllStaff sends to every active staff member; StaffIDs (JSON array)
	// picks some of them.
	AllStaff bool   `json:"all_staff" gorm:"default:false"`
	StaffIDs string `json:"staff_ids" gorm:"type:text"`
	// UserIDs (JSON array) are app users of the store (login accounts).
	UserIDs string `json:"user_ids" gorm:"type:text"`
	// ExtraContacts: one per line, "contact" or "Name, contact" where contact
	// is a mobile number, an email address or tg:<telegram chat id>.
	ExtraContacts string `json:"extra_contacts" gorm:"type:text"`

	// Frequency: once, daily, weekly, monthly. Times are wall-clock in the
	// store's configured timezone (Developer Settings), server-local otherwise.
	Frequency string     `json:"frequency" gorm:"default:'once'"`
	RunAt     *time.Time `json:"run_at"`                           // once
	SendTime  string     `json:"send_time" gorm:"default:'09:00'"` // HH:MM (repeating)
	Weekdays  string     `json:"weekdays"`                         // weekly: comma-separated 0 (Sun) … 6 (Sat)
	MonthDay  int        `json:"month_day" gorm:"default:1"`       // monthly: 1–31, clamped to the month's last day
	StartDate string     `json:"start_date"`                       // YYYY-MM-DD, optional (repeating)
	EndDate   string     `json:"end_date"`                         // YYYY-MM-DD, inclusive, optional (repeating)

	// Status: active, paused, completed (a one-time message that was sent or a
	// series past its end date).
	Status    string     `json:"status" gorm:"default:'active';index"`
	NextRunAt *time.Time `json:"next_run_at" gorm:"index"`
	// Running is claimed atomically while a run is in progress so the
	// scheduler and "Send now" never send the same run twice.
	Running bool `json:"running" gorm:"default:false"`

	LastRunAt   *time.Time     `json:"last_run_at"`
	LastStatus  string         `json:"last_status"` // sent, partial, failed
	LastError   string         `json:"last_error" gorm:"type:text"`
	LastSent    int            `json:"last_sent" gorm:"default:0"`
	LastFailed  int            `json:"last_failed" gorm:"default:0"`
	LastSkipped int            `json:"last_skipped" gorm:"default:0"`
	RunCount    int            `json:"run_count" gorm:"default:0"`
	CreatedByID *uuid.UUID     `json:"created_by_id,omitempty" gorm:"type:uuid"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	DeletedAt   gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// ScheduledMessageDelivery records one send attempt of a scheduled message's
// run to one recipient on one channel.
type ScheduledMessageDelivery struct {
	ID         uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	ScheduleID uuid.UUID `json:"schedule_id" gorm:"type:uuid;not null;index"`
	RunID      uuid.UUID `json:"run_id" gorm:"type:uuid;index"`
	UserID     uuid.UUID `json:"user_id" gorm:"type:uuid;not null;index"`
	// RecipientKind: party, staff, user, contact.
	RecipientKind string `json:"recipient_kind"`
	RecipientName string `json:"recipient_name"`
	Channel       string `json:"channel" gorm:"index"`
	Recipient     string `json:"recipient"`
	// Status: sent, failed, skipped.
	Status    string    `json:"status" gorm:"index"`
	Error     string    `json:"error" gorm:"type:text"`
	MessageID string    `json:"message_id"`
	CreatedAt time.Time `json:"created_at" gorm:"index"`
}
