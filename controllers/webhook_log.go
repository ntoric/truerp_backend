package controllers

// Inbound webhook logging and the Developer Settings webhook monitor.
//
// Wrap a public webhook route with WebhookLogger("<source>") and every request
// to it is recorded in WebhookLog: masked URL, redacted headers, the body
// (encrypted at rest), the response and its timing. The handler adds what it
// did with noteWebhook (store, provider, outcome, summary).

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	"truerp/models"
	"truerp/pii"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	webhookBodyReadLimit  = 1 << 20  // what handlers may read (matches their own limits)
	webhookBodyStoreLimit = 64 << 10 // what is kept in the log
	webhookRespStoreLimit = 2 << 10
	webhookDefaultKeep    = 30 // days

	webhookCtxStore    = "webhook_log_store"
	webhookCtxProvider = "webhook_log_provider"
	webhookCtxOutcome  = "webhook_log_outcome"
	webhookCtxSummary  = "webhook_log_summary"
	webhookCtxError    = "webhook_log_error"
)

// webhookLogSync makes the logger write before the request returns (tests).
var webhookLogSync = false

// Headers whose values are credentials and never stored.
var webhookSecretHeaders = map[string]bool{
	"authorization": true, "proxy-authorization": true, "cookie": true, "set-cookie": true,
	"x-api-key": true, "api-key": true, "x-auth-token": true,
}

// Query parameters whose values are secrets.
var webhookSecretParams = map[string]bool{
	"hub.verify_token": true, "token": true, "key": true, "api_key": true, "secret": true,
}

// noteWebhook tells the logger what the handler did with the request. Empty
// arguments leave the earlier value in place.
func noteWebhook(c *gin.Context, store *uuid.UUID, provider, outcome, summary string) {
	if store != nil {
		id := *store
		c.Set(webhookCtxStore, id)
	}
	if provider != "" {
		c.Set(webhookCtxProvider, provider)
	}
	if outcome != "" {
		c.Set(webhookCtxOutcome, outcome)
	}
	if summary != "" {
		c.Set(webhookCtxSummary, summary)
	}
}

// noteWebhookError records an error message for the logged request.
func noteWebhookError(c *gin.Context, msg string) {
	if prev := c.GetString(webhookCtxError); prev != "" {
		msg = prev + "; " + msg
	}
	c.Set(webhookCtxError, msg)
}

type webhookResponseRecorder struct {
	gin.ResponseWriter
	buf bytes.Buffer
}

func (w *webhookResponseRecorder) Write(b []byte) (int, error) {
	if room := webhookRespStoreLimit - w.buf.Len(); room > 0 {
		if len(b) < room {
			room = len(b)
		}
		w.buf.Write(b[:room])
	}
	return w.ResponseWriter.Write(b)
}

func (w *webhookResponseRecorder) WriteString(s string) (int, error) {
	return w.Write([]byte(s))
}

// WebhookLogger records every request to the route it wraps.
func WebhookLogger(source string) gin.HandlerFunc {
	return func(c *gin.Context) {
		start := time.Now()

		var body []byte
		if c.Request.Body != nil {
			// Read one byte past the handler limit so an oversize body still
			// reaches the handler (and its own limit) whole.
			body, _ = io.ReadAll(io.LimitReader(c.Request.Body, webhookBodyReadLimit+1))
			c.Request.Body = io.NopCloser(io.MultiReader(bytes.NewReader(body), c.Request.Body))
		}

		rec := &webhookResponseRecorder{ResponseWriter: c.Writer}
		c.Writer = rec

		defer func() {
			// Log panics too; gin's recovery (outside us) writes the 500.
			p := recover()
			entry := buildWebhookLog(c, source, body, rec, time.Since(start), p)
			if webhookLogSync {
				saveWebhookLog(entry)
			} else {
				go saveWebhookLog(entry)
			}
			if p != nil {
				panic(p)
			}
		}()
		c.Next()
	}
}

func buildWebhookLog(c *gin.Context, source string, body []byte, rec *webhookResponseRecorder, took time.Duration, panicked interface{}) *models.WebhookLog {
	status := rec.Status()
	if panicked != nil {
		status = http.StatusInternalServerError
	}
	entry := &models.WebhookLog{
		ID:          uuid.New(),
		Source:      source,
		Provider:    c.GetString(webhookCtxProvider),
		Method:      c.Request.Method,
		Path:        maskWebhookPath(c),
		Query:       maskWebhookQuery(c.Request.URL.RawQuery),
		ContentType: c.ContentType(),
		RemoteIP:    c.ClientIP(),
		UserAgent:   truncateRunes(c.Request.UserAgent(), 300),
		Headers:     pii.String(redactWebhookHeaders(c.Request.Header)),
		BodySize:    len(body),
		StatusCode:  status,
		Response:    rec.buf.String(),
		DurationMs:  took.Milliseconds(),
		Outcome:     c.GetString(webhookCtxOutcome),
		Summary:     truncateRunes(c.GetString(webhookCtxSummary), 500),
		Error:       c.GetString(webhookCtxError),
		CreatedAt:   time.Now(),
	}
	if len(body) > webhookBodyStoreLimit {
		body = body[:webhookBodyStoreLimit]
		entry.BodyTruncated = true
	}
	entry.Body = pii.String(body)
	if v, ok := c.Get(webhookCtxStore); ok {
		if id, ok := v.(uuid.UUID); ok && id != uuid.Nil {
			entry.UserID = &id
		}
	}
	if panicked != nil {
		entry.Error = strings.TrimPrefix(entry.Error+"; ", "; ") + "panic: " + truncateRunes(toString(panicked), 300)
		if entry.Outcome == "" {
			entry.Outcome = "error"
		}
	}
	if entry.Outcome == "" {
		switch {
		case status >= 500:
			entry.Outcome = "error"
		case status >= 400:
			entry.Outcome = "rejected"
		default:
			entry.Outcome = "received"
		}
	}
	return entry
}

func toString(v interface{}) string {
	if err, ok := v.(error); ok {
		return err.Error()
	}
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func saveWebhookLog(entry *models.WebhookLog) {
	if utils.DB == nil {
		return
	}
	if err := utils.DB.Create(entry).Error; err != nil {
		log.Printf("[webhooks] failed to log %s %s: %v", entry.Method, entry.Path, err)
	}
}

// maskWebhookPath rebuilds the URL with every route parameter shortened to
// its last 4 characters: the token in a webhook URL is its only credential.
func maskWebhookPath(c *gin.Context) string {
	path := c.Request.URL.Path
	for _, p := range c.Params {
		if len(p.Value) >= 8 {
			path = strings.Replace(path, p.Value, "…"+p.Value[len(p.Value)-4:], 1)
		}
	}
	return path
}

func maskWebhookQuery(raw string) string {
	if raw == "" {
		return ""
	}
	q, err := url.ParseQuery(raw)
	if err != nil {
		return ""
	}
	for k := range q {
		if webhookSecretParams[strings.ToLower(k)] {
			q[k] = []string{"[redacted]"}
		}
	}
	return q.Encode()
}

func redactWebhookHeaders(h http.Header) string {
	out := make(map[string]string, len(h))
	for k, v := range h {
		if webhookSecretHeaders[strings.ToLower(k)] {
			out[k] = "[redacted]"
			continue
		}
		out[k] = truncateRunes(strings.Join(v, ", "), 1000)
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}

// ---------------------------------------------------------------------------
// Retention

func webhookLogKeepDays() int {
	if n, err := strconv.Atoi(strings.TrimSpace(os.Getenv("WEBHOOK_LOG_RETENTION_DAYS"))); err == nil && n > 0 {
		return n
	}
	return webhookDefaultKeep
}

// StartWebhookLogPruner deletes webhook logs older than the retention period
// (WEBHOOK_LOG_RETENTION_DAYS, default 30) shortly after start and then daily.
func StartWebhookLogPruner() {
	go func() {
		time.Sleep(2 * time.Minute)
		for {
			pruneWebhookLogs()
			time.Sleep(24 * time.Hour)
		}
	}()
}

func pruneWebhookLogs() {
	if utils.DB == nil {
		return
	}
	cutoff := time.Now().AddDate(0, 0, -webhookLogKeepDays())
	res := utils.DB.Where("created_at < ?", cutoff).Delete(&models.WebhookLog{})
	if res.Error != nil {
		log.Printf("[webhooks] pruning old logs failed: %v", res.Error)
	} else if res.RowsAffected > 0 {
		log.Printf("[webhooks] pruned %d logs older than %s", res.RowsAffected, cutoff.Format("2006-01-02"))
	}
}

// ---------------------------------------------------------------------------
// Developer Settings API (super admin)

// webhookStoreNames maps store-scope owner ids to store names.
func webhookStoreNames(ids []uuid.UUID) map[uuid.UUID]string {
	out := map[uuid.UUID]string{}
	if len(ids) == 0 {
		return out
	}
	var stores []models.Store
	utils.DB.Select("name", "owner_user_id").Where("owner_user_id IN ?", ids).Find(&stores)
	for _, s := range stores {
		out[s.OwnerUserID] = s.Name
	}
	return out
}

type webhookLogFilter struct {
	Source, Outcome, Status, Store, Query string
	From, To                              *time.Time
}

func parseWebhookLogFilter(c *gin.Context) webhookLogFilter {
	f := webhookLogFilter{
		Source:  strings.TrimSpace(c.Query("source")),
		Outcome: strings.TrimSpace(c.Query("outcome")),
		Status:  strings.TrimSpace(c.Query("status")),
		Store:   strings.TrimSpace(c.Query("store")),
		Query:   strings.TrimSpace(c.Query("q")),
	}
	if t, err := time.Parse(time.RFC3339, c.Query("from")); err == nil {
		f.From = &t
	}
	if t, err := time.Parse(time.RFC3339, c.Query("to")); err == nil {
		f.To = &t
	}
	return f
}

func (f webhookLogFilter) apply() *gorm.DB {
	q := utils.DB.Model(&models.WebhookLog{})
	if f.Source != "" {
		q = q.Where("source = ?", f.Source)
	}
	if f.Outcome != "" {
		q = q.Where("outcome = ?", f.Outcome)
	}
	switch f.Status {
	case "2xx":
		q = q.Where("status_code >= 200 AND status_code < 300")
	case "4xx":
		q = q.Where("status_code >= 400 AND status_code < 500")
	case "5xx":
		q = q.Where("status_code >= 500")
	case "failed":
		q = q.Where("status_code >= 400")
	}
	if f.Store == "none" {
		q = q.Where("user_id IS NULL")
	} else if id, err := uuid.Parse(f.Store); err == nil {
		q = q.Where("user_id = ?", id)
	}
	if f.Query != "" {
		like := "%" + strings.ToLower(f.Query) + "%"
		q = q.Where("LOWER(summary) LIKE ? OR LOWER(path) LIKE ? OR LOWER(remote_ip) LIKE ? OR LOWER(error) LIKE ? OR LOWER(provider) LIKE ?",
			like, like, like, like, like)
	}
	if f.From != nil {
		q = q.Where("created_at >= ?", *f.From)
	}
	if f.To != nil {
		q = q.Where("created_at <= ?", *f.To)
	}
	return q
}

// ListWebhookLogs pages through logged webhooks, newest first. Bodies and
// headers are left out; GetWebhookLog returns them.
//
//	GET /api/v1/developer-settings/webhooks/logs?source=&outcome=&status=2xx|4xx|5xx|failed&store=<owner id>|none&q=&from=&to=&page=&limit=
func ListWebhookLogs(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	limit, _ := strconv.Atoi(c.DefaultQuery("limit", "50"))
	if page < 1 {
		page = 1
	}
	if limit < 1 || limit > 200 {
		limit = 50
	}
	f := parseWebhookLogFilter(c)

	var total int64
	if err := f.apply().Count(&total).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load webhook logs"})
		return
	}
	var logs []models.WebhookLog
	if err := f.apply().Omit("headers", "body").
		Order("created_at DESC").Offset((page - 1) * limit).Limit(limit).
		Find(&logs).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load webhook logs"})
		return
	}

	var ids []uuid.UUID
	for _, l := range logs {
		if l.UserID != nil {
			ids = append(ids, *l.UserID)
		}
	}
	names := webhookStoreNames(ids)
	items := make([]gin.H, 0, len(logs))
	for _, l := range logs {
		items = append(items, webhookLogJSON(l, names, false))
	}
	c.JSON(http.StatusOK, gin.H{"items": items, "total": total, "page": page, "limit": limit,
		"retention_days": webhookLogKeepDays()})
}

func webhookLogJSON(l models.WebhookLog, names map[uuid.UUID]string, full bool) gin.H {
	out := gin.H{
		"id": l.ID, "source": l.Source, "provider": l.Provider, "method": l.Method,
		"path": l.Path, "query": l.Query, "content_type": l.ContentType,
		"remote_ip": l.RemoteIP, "user_agent": l.UserAgent, "body_size": l.BodySize,
		"body_truncated": l.BodyTruncated, "status_code": l.StatusCode,
		"duration_ms": l.DurationMs, "outcome": l.Outcome, "summary": l.Summary,
		"error": l.Error, "created_at": l.CreatedAt, "store_id": l.UserID, "store_name": "",
	}
	if l.UserID != nil {
		out["store_name"] = names[*l.UserID]
	}
	if full {
		var headers map[string]string
		_ = json.Unmarshal([]byte(l.Headers), &headers)
		out["headers"] = headers
		out["body"] = string(l.Body)
		out["response"] = l.Response
	}
	return out
}

// GetWebhookLog returns one logged webhook with its headers, body and response.
//
//	GET /api/v1/developer-settings/webhooks/logs/:id
func GetWebhookLog(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid log id"})
		return
	}
	var l models.WebhookLog
	if err := utils.DB.First(&l, "id = ?", id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Webhook log not found"})
		return
	}
	var names map[uuid.UUID]string
	if l.UserID != nil {
		names = webhookStoreNames([]uuid.UUID{*l.UserID})
	}
	c.JSON(http.StatusOK, webhookLogJSON(l, names, true))
}

// DeleteWebhookLogs clears logs: all of them, those matching the list filters,
// or those older than ?before=<RFC3339>.
//
//	DELETE /api/v1/developer-settings/webhooks/logs
func DeleteWebhookLogs(c *gin.Context) {
	f := parseWebhookLogFilter(c)
	if t, err := time.Parse(time.RFC3339, c.Query("before")); err == nil {
		f.To = &t
	}
	res := f.apply().Where("1 = 1").Delete(&models.WebhookLog{})
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to clear webhook logs"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"deleted": res.RowsAffected})
}

type webhookStatRow struct {
	UserID     *uuid.UUID
	Source     string
	Provider   string
	Outcome    string
	StatusCode int
	DurationMs int64
	CreatedAt  time.Time
}

// statsRowCap bounds the rows aggregated for one stats request.
const statsRowCap = 200000

// GetWebhookStats aggregates logged webhooks over a window: totals, failure
// rate, latency, breakdowns by source/provider/outcome/status/store and a
// time series for the chart.
//
//	GET /api/v1/developer-settings/webhooks/stats?range=1h|24h|7d|30d&source=
func GetWebhookStats(c *gin.Context) {
	var window, bucket time.Duration
	switch c.DefaultQuery("range", "24h") {
	case "1h":
		window, bucket = time.Hour, 5*time.Minute
	case "7d":
		window, bucket = 7*24*time.Hour, 6*time.Hour
	case "30d":
		window, bucket = 30*24*time.Hour, 24*time.Hour
	default:
		window, bucket = 24*time.Hour, time.Hour
	}
	now := time.Now()
	since := now.Add(-window)

	q := utils.DB.Model(&models.WebhookLog{}).
		Select("user_id", "source", "provider", "outcome", "status_code", "duration_ms", "created_at").
		Where("created_at >= ?", since)
	if s := strings.TrimSpace(c.Query("source")); s != "" {
		q = q.Where("source = ?", s)
	}
	var rows []webhookStatRow
	if err := q.Order("created_at DESC").Limit(statsRowCap).Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load webhook stats"})
		return
	}

	// Buckets aligned to the bucket size, oldest first.
	start := since.Truncate(bucket)
	nBuckets := int(now.Sub(start)/bucket) + 1
	type point struct {
		At     time.Time `json:"at"`
		Total  int       `json:"total"`
		Failed int       `json:"failed"`
	}
	series := make([]point, nBuckets)
	for i := range series {
		series[i].At = start.Add(time.Duration(i) * bucket)
	}

	type storeAgg struct {
		count, failed int
		last          time.Time
	}
	bySource, byProvider, byOutcome, byStatus := map[string]int{}, map[string]int{}, map[string]int{}, map[string]int{}
	byStore := map[uuid.UUID]*storeAgg{}
	unresolved := 0
	failed := 0
	durations := make([]int64, 0, len(rows))
	var sumDur int64
	var last *time.Time
	for i, r := range rows {
		if i == 0 {
			t := r.CreatedAt
			last = &t
		}
		isFail := r.StatusCode >= 400
		if isFail {
			failed++
		}
		bySource[r.Source]++
		if r.Provider != "" {
			byProvider[r.Provider]++
		}
		byOutcome[r.Outcome]++
		byStatus[strconv.Itoa(r.StatusCode/100)+"xx"]++
		durations = append(durations, r.DurationMs)
		sumDur += r.DurationMs
		if r.UserID == nil {
			unresolved++
		} else {
			a := byStore[*r.UserID]
			if a == nil {
				a = &storeAgg{}
				byStore[*r.UserID] = a
			}
			a.count++
			if isFail {
				a.failed++
			}
			if r.CreatedAt.After(a.last) {
				a.last = r.CreatedAt
			}
		}
		if idx := int(r.CreatedAt.Sub(start) / bucket); idx >= 0 && idx < nBuckets {
			series[idx].Total++
			if isFail {
				series[idx].Failed++
			}
		}
	}

	sort.Slice(durations, func(i, j int) bool { return durations[i] < durations[j] })
	pct := func(p float64) int64 {
		if len(durations) == 0 {
			return 0
		}
		return durations[int(float64(len(durations)-1)*p)]
	}
	avg := int64(0)
	if len(rows) > 0 {
		avg = sumDur / int64(len(rows))
	}

	ids := make([]uuid.UUID, 0, len(byStore))
	for id := range byStore {
		ids = append(ids, id)
	}
	names := webhookStoreNames(ids)
	stores := make([]gin.H, 0, len(byStore))
	for id, a := range byStore {
		stores = append(stores, gin.H{"store_id": id, "store_name": names[id], "count": a.count,
			"failed": a.failed, "last_at": a.last})
	}
	sort.Slice(stores, func(i, j int) bool { return stores[i]["count"].(int) > stores[j]["count"].(int) })

	c.JSON(http.StatusOK, gin.H{
		"range": c.DefaultQuery("range", "24h"), "since": since, "bucket_seconds": int(bucket.Seconds()),
		"total": len(rows), "failed": failed, "unresolved": unresolved, "capped": len(rows) >= statsRowCap,
		"last_received_at": last,
		"latency_ms":       gin.H{"avg": avg, "p50": pct(0.5), "p95": pct(0.95), "max": pct(1)},
		"by_source":        bySource, "by_provider": byProvider, "by_outcome": byOutcome, "by_status": byStatus,
		"by_store": stores, "series": series, "retention_days": webhookLogKeepDays(),
	})
}

// ListWebhookEndpoints lists the webhook URLs gateways should call: one per
// store with WhatsApp settings saved (the token is created on first listing,
// as on the store's Marketing page), with when each last received a request.
//
//	GET /api/v1/developer-settings/webhooks/endpoints
func ListWebhookEndpoints(c *gin.Context) {
	var settings []models.WhatsAppInvoiceSettings
	if err := utils.DB.Order("created_at ASC").Find(&settings).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load webhook endpoints"})
		return
	}

	type activity struct {
		UserID uuid.UUID
		Count  int64
	}
	var recent []activity
	utils.DB.Model(&models.WebhookLog{}).
		Select("user_id, COUNT(*) AS count").
		Where("source = ? AND user_id IS NOT NULL AND created_at >= ?", "whatsapp", time.Now().Add(-24*time.Hour)).
		Group("user_id").Scan(&recent)
	last24 := map[uuid.UUID]int64{}
	for _, r := range recent {
		last24[r.UserID] = r.Count
	}

	ids := make([]uuid.UUID, 0, len(settings))
	for _, s := range settings {
		ids = append(ids, s.UserID)
	}
	names := webhookStoreNames(ids)

	out := make([]gin.H, 0, len(settings))
	for _, s := range settings {
		s, ok := ensureWhatsAppInboundToken(s.UserID)
		if !ok || s.InboundToken == "" {
			continue
		}
		base := whatsAppInvoicePublicBaseURL(s)
		path := "/api/v1/public/whatsapp-webhook/" + s.InboundToken
		item := gin.H{
			"source":           "whatsapp",
			"store_id":         s.UserID,
			"store_name":       names[s.UserID],
			"provider":         normalizeWhatsAppProvider(s.Provider),
			"enabled":          s.Enabled,
			"method":           "POST",
			"webhook_url":      base + path,
			"has_public_base":  base != "",
			"verify_token":     s.InboundToken,
			"received_24h":     last24[s.UserID],
			"last_received_at": nil,
		}
		var latest models.WebhookLog
		if err := utils.DB.Select("created_at").Where("source = ? AND user_id = ?", "whatsapp", s.UserID).
			Order("created_at DESC").Limit(1).Find(&latest).Error; err == nil && !latest.CreatedAt.IsZero() {
			item["last_received_at"] = latest.CreatedAt
		}
		out = append(out, item)
	}
	c.JSON(http.StatusOK, gin.H{"endpoints": out})
}
