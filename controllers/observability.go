package controllers

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"truerp/models"
	"truerp/telemetry"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Developer Settings → Observability: OpenTelemetry export to SigNoz.
//
// The settings row is created on first save. Until then the OTEL_* env vars
// (if any) stay in effect; DELETE removes the row to fall back to them.
// Saving applies the change immediately, no restart needed.

const signozIngestionKeyHeader = "signoz-ingestion-key"

// loadObservabilitySettings returns the saved row, or (nil, nil) if none.
func loadObservabilitySettings() (*models.ObservabilitySettings, error) {
	var s models.ObservabilitySettings
	err := utils.DB.Order("created_at asc").First(&s).Error
	if errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &s, nil
}

// observabilityConfig turns a saved row into a telemetry config, decrypting
// the secrets.
func observabilityConfig(s *models.ObservabilitySettings) (telemetry.Config, error) {
	cfg := telemetry.Config{
		Enabled:     s.IsEnabled,
		Endpoint:    strings.TrimSpace(s.Endpoint),
		Protocol:    s.Protocol,
		Insecure:    s.Insecure,
		ServiceName: s.ServiceName,
		Environment: s.Environment,
		SampleRatio: s.SampleRatio,
		Traces:      s.ExportTraces,
		Metrics:     s.ExportMetrics,
		Logs:        s.ExportLogs,
		Source:      "settings",
		Headers:     map[string]string{},
	}
	if cfg.Protocol == "" {
		cfg.Protocol = telemetry.ProtocolGRPC
	}
	if s.Headers != "" {
		raw, err := utils.Decrypt(s.Headers)
		if err != nil {
			return cfg, errors.New("stored headers could not be decrypted; enter them again")
		}
		cfg.Headers = telemetry.ParseHeaders(raw)
	}
	if s.IngestionKey != "" {
		key, err := utils.Decrypt(s.IngestionKey)
		if err != nil {
			return cfg, errors.New("stored ingestion key could not be decrypted; enter it again")
		}
		cfg.Headers[signozIngestionKeyHeader] = key
	}
	return cfg, nil
}

// ApplySavedObservabilitySettings applies the saved settings at startup.
// Any problem is logged; the server keeps running either way.
func ApplySavedObservabilitySettings() {
	defer telemetry.Guard("observability settings")
	s, err := loadObservabilitySettings()
	if err != nil {
		log.Printf("[telemetry] could not load saved settings: %v", err)
		return
	}
	if s == nil {
		return
	}
	cfg, err := observabilityConfig(s)
	if err != nil {
		log.Printf("[telemetry] saved settings not applied: %v", err)
		return
	}
	if err := telemetry.Apply(cfg); err != nil {
		log.Printf("[telemetry] saved settings not applied: %v", err)
	}
}

// observabilityDefaults is what the form shows before anything is saved:
// the env configuration when present, else sensible defaults.
func observabilityDefaults() models.ObservabilitySettings {
	d := models.ObservabilitySettings{
		Protocol:      telemetry.ProtocolGRPC,
		ServiceName:   telemetry.DefaultServiceName,
		SampleRatio:   1,
		ExportTraces:  true,
		ExportMetrics: true,
		ExportLogs:    true,
	}
	if env, ok := telemetry.ConfigFromEnv(); ok {
		d.Endpoint, d.Protocol, d.Insecure = env.Endpoint, env.Protocol, env.Insecure
		d.ServiceName, d.Environment, d.SampleRatio = env.ServiceName, env.Environment, env.SampleRatio
		d.ExportLogs = env.Logs
	}
	return d
}

func observabilityResponse(s *models.ObservabilitySettings, saved bool) gin.H {
	s.HasIngestionKey = s.IngestionKey != ""
	s.HasHeaders = s.Headers != ""
	_, envConfigured := telemetry.ConfigFromEnv()
	return gin.H{
		"settings":       s,
		"saved":          saved,
		"env_configured": envConfigured,
		"status":         telemetry.CurrentStatus(),
	}
}

// GetObservabilitySettingsHandler returns the settings and live export status.
func GetObservabilitySettingsHandler(c *gin.Context) {
	s, err := loadObservabilitySettings()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load observability settings"})
		return
	}
	if s == nil {
		d := observabilityDefaults()
		c.JSON(http.StatusOK, observabilityResponse(&d, false))
		return
	}
	c.JSON(http.StatusOK, observabilityResponse(s, true))
}

type observabilityInput struct {
	IsEnabled     bool    `json:"is_enabled"`
	Endpoint      string  `json:"endpoint"`
	Protocol      string  `json:"protocol"`
	Insecure      bool    `json:"insecure"`
	ServiceName   string  `json:"service_name"`
	Environment   string  `json:"environment"`
	SampleRatio   float64 `json:"sample_ratio"`
	ExportTraces  bool    `json:"export_traces"`
	ExportMetrics bool    `json:"export_metrics"`
	ExportLogs    bool    `json:"export_logs"`

	IngestionKey      string `json:"ingestion_key"` // empty = keep
	Headers           string `json:"headers"`       // empty = keep
	ClearIngestionKey bool   `json:"clear_ingestion_key"`
	ClearHeaders      bool   `json:"clear_headers"`
}

// mergeObservabilityInput copies input onto s; secrets change only when a
// new value is given or clearing is asked for.
func mergeObservabilityInput(s *models.ObservabilitySettings, in observabilityInput) error {
	s.IsEnabled = in.IsEnabled
	s.Endpoint = strings.TrimSpace(in.Endpoint)
	s.Protocol = strings.ToLower(strings.TrimSpace(in.Protocol))
	if s.Protocol == "" {
		s.Protocol = telemetry.ProtocolGRPC
	}
	s.Insecure = in.Insecure
	s.ServiceName = strings.TrimSpace(in.ServiceName)
	if s.ServiceName == "" {
		s.ServiceName = telemetry.DefaultServiceName
	}
	s.Environment = strings.TrimSpace(in.Environment)
	s.SampleRatio = in.SampleRatio
	s.ExportTraces, s.ExportMetrics, s.ExportLogs = in.ExportTraces, in.ExportMetrics, in.ExportLogs

	var err error
	switch {
	case in.ClearIngestionKey:
		s.IngestionKey = ""
	case strings.TrimSpace(in.IngestionKey) != "":
		if s.IngestionKey, err = utils.Encrypt(strings.TrimSpace(in.IngestionKey)); err != nil {
			return errors.New("failed to encrypt ingestion key")
		}
	}
	switch {
	case in.ClearHeaders:
		s.Headers = ""
	case strings.TrimSpace(in.Headers) != "":
		if s.Headers, err = utils.Encrypt(strings.TrimSpace(in.Headers)); err != nil {
			return errors.New("failed to encrypt headers")
		}
	}
	return nil
}

// UpdateObservabilitySettingsHandler validates, saves and applies the
// settings. An invalid configuration is rejected before anything is saved.
func UpdateObservabilitySettingsHandler(c *gin.Context) {
	var in observabilityInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	existing, err := loadObservabilitySettings()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load observability settings"})
		return
	}
	s := models.ObservabilitySettings{ID: uuid.New()}
	if existing != nil {
		s = *existing
	}
	if err := mergeObservabilityInput(&s, in); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	cfg, err := observabilityConfig(&s)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if err := telemetry.Validate(cfg); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if existing == nil {
		err = utils.DB.Create(&s).Error
	} else {
		err = utils.DB.Save(&s).Error
	}
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save observability settings"})
		return
	}

	resp := observabilityResponse(&s, true)
	if err := telemetry.Apply(cfg); err != nil {
		// Saved, but the running setup was kept; tell the UI why.
		resp["apply_error"] = err.Error()
	}
	resp["status"] = telemetry.CurrentStatus()
	c.JSON(http.StatusOK, resp)
}

// ResetObservabilitySettingsHandler deletes the saved settings and goes back
// to the environment configuration (or off when there is none).
func ResetObservabilitySettingsHandler(c *gin.Context) {
	if err := utils.DB.Unscoped().Where("1 = 1").Delete(&models.ObservabilitySettings{}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to reset observability settings"})
		return
	}
	cfg, ok := telemetry.ConfigFromEnv()
	if !ok {
		cfg = telemetry.Config{Enabled: false, Source: "none"}
	}
	resp := gin.H{}
	if err := telemetry.Apply(cfg); err != nil {
		resp["apply_error"] = err.Error()
	}
	d := observabilityDefaults()
	for k, v := range observabilityResponse(&d, false) {
		resp[k] = v
	}
	c.JSON(http.StatusOK, resp)
}

// TestObservabilityConnectionHandler sends one test span using the form's
// values (blank secrets fall back to the saved ones) without applying them.
func TestObservabilityConnectionHandler(c *gin.Context) {
	var in observabilityInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	s := models.ObservabilitySettings{}
	if existing, err := loadObservabilitySettings(); err == nil && existing != nil {
		s = *existing
	}
	if err := mergeObservabilityInput(&s, in); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"success": false, "message": err.Error()})
		return
	}
	cfg, err := observabilityConfig(&s)
	if err != nil {
		c.JSON(http.StatusOK, gin.H{"success": false, "message": err.Error()})
		return
	}
	if err := telemetry.TestConnection(c.Request.Context(), cfg); err != nil {
		c.JSON(http.StatusOK, gin.H{"success": false, "message": "Collector did not accept the test span: " + err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"success": true, "message": "Connected. A test span \"truerp.observability.connection-test\" was sent as service " + cfg.ServiceName + "."})
}
