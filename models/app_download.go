package models

import (
	"time"

	"github.com/google/uuid"
)

// AppDownloadSettings configures the public Downloads page. There is a single
// row, managed by super admins; without it the page is on with default texts.
// IsEnabled has no gorm default, which would make false impossible to insert.
type AppDownloadSettings struct {
	ID        uuid.UUID `json:"-" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	IsEnabled bool      `json:"is_enabled"`
	Title     string    `json:"title" gorm:"size:120"`
	Subtitle  string    `json:"subtitle" gorm:"type:text"`
	// UnavailableMessage is shown while the page is switched off.
	UnavailableMessage string `json:"unavailable_message" gorm:"type:text"`

	// In-app update checks for the TruERP mobile app. When UpdateCheckEnabled
	// is on, the app asks GET /api/v1/app-update and offers a download if a
	// newer version exists. UpdateCheckURL points at a JSON manifest; when it
	// is empty the newest published release below is used instead.
	UpdateCheckEnabled bool   `json:"update_check_enabled"`
	UpdateCheckURL     string `json:"update_check_url" gorm:"type:text"`
	// Versions below this must update: the app's popup can't be dismissed.
	UpdateMinVersion string    `json:"update_min_version" gorm:"size:40"`
	CreatedAt        time.Time `json:"-"`
	UpdatedAt        time.Time `json:"-"`
}

// AppRelease is a version of a mobile or desktop app offered on the public
// Downloads page, as a link to a file hosted elsewhere or a store listing. For
// each app, platform and variant the newest published release is shown.
type AppRelease struct {
	ID       uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	App      string    `json:"app" gorm:"size:20;not null;uniqueIndex:idx_app_release"`      // truerp | truerp_shop
	Platform string    `json:"platform" gorm:"size:20;not null;uniqueIndex:idx_app_release"` // windows | macos | linux | android | ios
	// Variant tells builds of one platform apart, e.g. "Apple silicon". May be empty.
	Variant      string    `json:"variant" gorm:"size:40;not null;uniqueIndex:idx_app_release"`
	Version      string    `json:"version" gorm:"size:40;not null;uniqueIndex:idx_app_release"`
	DownloadURL  string    `json:"download_url" gorm:"type:text;not null"`
	FileSize     string    `json:"file_size" gorm:"size:20"`     // as displayed, e.g. "48 MB"
	Requirements string    `json:"requirements" gorm:"size:100"` // e.g. "Windows 10 or later"
	ReleaseNotes string    `json:"release_notes" gorm:"type:text"`
	IsPublished  bool      `json:"is_published"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}
