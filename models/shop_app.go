package models

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ShopAppSettings configures the buyer mobile app (TruERP Shop). There is a
// single row, managed by super admins. The app reads the resulting store
// list at launch instead of asking buyers for a shop link.
type ShopAppSettings struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	IsEnabled bool      `json:"is_enabled" gorm:"default:false"`
	// AllowStoreSwitch lets buyers move between every store in the list. When
	// off, the app shows only DefaultStoreID (or the first available store).
	AllowStoreSwitch bool       `json:"allow_store_switch" gorm:"default:false"`
	DefaultStoreID   *uuid.UUID `json:"default_store_id" gorm:"type:uuid"`
	// UnavailableMessage is shown in the app while it is switched off.
	UnavailableMessage string         `json:"unavailable_message" gorm:"type:text"`
	CreatedAt          time.Time      `json:"created_at"`
	UpdatedAt          time.Time      `json:"updated_at"`
	DeletedAt          gorm.DeletedAt `json:"deleted_at,omitempty" gorm:"index"`
}

// ShopAppStore is one store offered in the buyer app, in display order.
type ShopAppStore struct {
	ID        uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	StoreID   uuid.UUID `json:"store_id" gorm:"type:uuid;not null;uniqueIndex"`
	SortOrder int       `json:"sort_order" gorm:"default:0"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ShopAppVersion is a release of the buyer app that super admins publish by
// pasting the link of an APK hosted elsewhere (e.g. a CDN). The app offers the
// newest published version that has a link.
type ShopAppVersion struct {
	ID uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	// Version as built into the APK: "1.2.0", or "1.2.0+5" with a build number.
	Version      string    `json:"version" gorm:"size:40;not null;uniqueIndex"`
	DownloadURL  string    `json:"download_url" gorm:"type:text"`
	ReleaseNotes string    `json:"release_notes" gorm:"type:text"`
	IsPublished  bool      `json:"is_published"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}
