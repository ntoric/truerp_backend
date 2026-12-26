package models

import (
	"time"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// ObservabilitySettings is a system-wide singleton configuring OpenTelemetry
// export to SigNoz (or any OTLP collector). The row only exists once the
// settings have been saved from Developer Settings; until then the OTEL_*
// environment variables apply. Secret fields are stored encrypted via
// utils.Encrypt and never serialized (json:"-"); the Has* flags tell the UI
// whether one is configured.
type ObservabilitySettings struct {
	ID          uuid.UUID `json:"id" gorm:"type:uuid;primary_key;default:(uuid_generate_v4())"`
	IsEnabled   bool      `json:"is_enabled"`
	Endpoint    string    `json:"endpoint"`
	Protocol    string    `json:"protocol"` // grpc | http
	Insecure    bool      `json:"insecure"`
	ServiceName string    `json:"service_name"`
	Environment string    `json:"environment"`
	SampleRatio float64   `json:"sample_ratio"` // 0..1
	// Bools deliberately have no gorm default: a default would turn an
	// explicit false into true on Create.
	ExportTraces  bool `json:"export_traces"`
	ExportMetrics bool `json:"export_metrics"`
	ExportLogs    bool `json:"export_logs"`

	IngestionKey string `json:"-" gorm:"column:ingestion_key;type:text"` // encrypted; sent as signoz-ingestion-key
	Headers      string `json:"-" gorm:"column:headers;type:text"`       // encrypted; "k1=v1,k2=v2"

	HasIngestionKey bool `json:"has_ingestion_key" gorm:"-"`
	HasHeaders      bool `json:"has_headers" gorm:"-"`

	CreatedAt time.Time      `json:"created_at"`
	UpdatedAt time.Time      `json:"updated_at"`
	DeletedAt gorm.DeletedAt `json:"-" gorm:"index"`
}
