package models

import (
	"time"

	"github.com/google/uuid"
)

// MarketingAudienceGroup is a named set of a store's parties that campaigns
// can target (Marketing → Audience groups).
//
// Kind "batch": an ordinary group. Groups don't overlap: a party is in at
// most one group, so sending one campaign per batch (e.g. Batch A on Monday,
// Batch B on Thursday) never messages anyone twice.
//
// Kind "always": the store's single "always include" list. Its parties are
// added to every campaign (unless the campaign opts out), and since they
// can't be in a batch too they are never messaged twice by batch campaigns.
type MarketingAudienceGroup struct {
	ID          uuid.UUID  `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID      uuid.UUID  `json:"user_id" gorm:"type:uuid;not null;index"`
	StoreID     *uuid.UUID `json:"store_id,omitempty" gorm:"type:uuid;index"`
	Name        string     `json:"name" gorm:"not null"`
	Description string     `json:"description"`
	// Kind: batch, always.
	Kind      string    `json:"kind" gorm:"default:'batch';index"`
	SortOrder int       `json:"sort_order" gorm:"default:0"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`

	// MemberCount is filled by the API (active parties only).
	MemberCount int `json:"member_count" gorm:"-"`
}

// MarketingAudienceMember puts one party in one audience group. The unique
// (user_id, party_id) index is what keeps groups from overlapping.
type MarketingAudienceMember struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	UserID    uuid.UUID `json:"user_id" gorm:"type:uuid;not null;uniqueIndex:idx_mkt_audience_member_party"`
	PartyID   uuid.UUID `json:"party_id" gorm:"type:uuid;not null;uniqueIndex:idx_mkt_audience_member_party"`
	GroupID   uuid.UUID `json:"group_id" gorm:"type:uuid;not null;index"`
	CreatedAt time.Time `json:"created_at"`
}
