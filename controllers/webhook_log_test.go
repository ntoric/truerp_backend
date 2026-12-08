package controllers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestWebhookLoggerRecordsWhatsAppWebhooks(t *testing.T) {
	db := setupMarketingTestDB(t)
	if err := db.AutoMigrate(&models.WebhookLog{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	webhookLogSync = true
	t.Cleanup(func() { webhookLogSync = false })
	stubMarketingTransports(t)

	store := uuid.New()
	connectAllMarketingChannels(t, db, store)
	db.Create(&models.Store{ID: uuid.New(), Name: "Sharma Stores", Code: "SHARMA", OwnerUserID: store})
	_, inbound := callMarketing(t, GetWhatsAppInboundSettings, http.MethodGet, store, "", nil)
	token := inbound["verify_token"].(string)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.GET("/wh/:token", WebhookLogger("whatsapp"), WhatsAppWebhookVerify)
	r.POST("/wh/:token", WebhookLogger("whatsapp"), WhatsAppWebhookReceive)
	r.GET("/logs", ListWebhookLogs)
	r.GET("/logs/:id", GetWebhookLog)
	r.GET("/stats", GetWebhookStats)
	r.DELETE("/logs", DeleteWebhookLogs)
	do := func(method, path, ct, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		req := httptest.NewRequest(method, path, strings.NewReader(body))
		if ct != "" {
			req.Header.Set("Content-Type", ct)
		}
		req.Header.Set("Authorization", "Bearer secret-value")
		r.ServeHTTP(w, req)
		return w
	}

	do(http.MethodGet, "/wh/"+token+"?hub.mode=subscribe&hub.verify_token="+token+"&hub.challenge=7", "", "")
	do(http.MethodPost, "/wh/"+token, "application/json", `{"from":"919876543210","body":"STOP"}`)
	do(http.MethodPost, "/wh/"+token, "application/json", `{"from":"919876543210","body":"hello"}`)
	// Twilio form body must still reach the handler after the logger read it.
	form := url.Values{"From": {"whatsapp:+919876543210"}, "Body": {"START"}}
	if w := do(http.MethodPost, "/wh/"+token, "application/x-www-form-urlencoded", form.Encode()); !strings.Contains(w.Body.String(), "subscribed again") {
		t.Fatalf("twilio reply = %q", w.Body.String())
	}
	do(http.MethodPost, "/wh/"+strings.Repeat("b", 48), "application/json", `{}`)

	var logs []models.WebhookLog
	db.Order("created_at ASC").Find(&logs)
	if len(logs) != 5 {
		t.Fatalf("logged %d webhooks, want 5", len(logs))
	}
	wantOutcomes := []string{"verified", "opt_out", "ignored", "opt_in", "unknown_token"}
	for i, l := range logs {
		if l.Outcome != wantOutcomes[i] {
			t.Errorf("log %d outcome = %q, want %q (%s)", i, l.Outcome, wantOutcomes[i], l.Summary)
		}
		if strings.Contains(l.Path, token) || strings.Contains(l.Query, token) {
			t.Errorf("log %d leaks the token: %s?%s", i, l.Path, l.Query)
		}
		if strings.Contains(string(l.Headers), "secret-value") {
			t.Errorf("log %d stores the Authorization header", i)
		}
	}
	if logs[1].UserID == nil || *logs[1].UserID != store || !strings.Contains(logs[1].Summary, "…3210 opted out (STOP)") ||
		string(logs[1].Body) != `{"from":"919876543210","body":"STOP"}` || logs[1].StatusCode != 200 {
		t.Fatalf("opt-out log = %+v", logs[1])
	}
	if logs[3].Provider != "twilio" || !strings.Contains(logs[3].Response, "<Response>") {
		t.Fatalf("twilio log = %+v", logs[3])
	}
	if logs[4].UserID != nil || logs[4].StatusCode != 404 {
		t.Fatalf("unknown-token log = %+v", logs[4])
	}
	// The body is encrypted at rest.
	var raw string
	db.Raw("SELECT body FROM webhook_logs WHERE id = ?", logs[1].ID).Scan(&raw)
	if strings.Contains(raw, "919876543210") {
		t.Fatalf("body stored in plaintext: %q", raw)
	}

	// List: filters and store names; no bodies.
	var list struct {
		Items []map[string]interface{} `json:"items"`
		Total int                      `json:"total"`
	}
	json.Unmarshal(do(http.MethodGet, "/logs?status=failed", "", "").Body.Bytes(), &list)
	if list.Total != 1 || list.Items[0]["outcome"] != "unknown_token" {
		t.Fatalf("failed filter = %+v", list)
	}
	json.Unmarshal(do(http.MethodGet, "/logs?store="+store.String()+"&q=opted", "", "").Body.Bytes(), &list)
	if list.Total != 2 || list.Items[0]["store_name"] != "Sharma Stores" || list.Items[0]["body"] != nil {
		t.Fatalf("store+search filter = %+v", list)
	}

	// Detail returns the decrypted body and headers.
	var detail map[string]interface{}
	json.Unmarshal(do(http.MethodGet, "/logs/"+logs[1].ID.String(), "", "").Body.Bytes(), &detail)
	if detail["body"] != `{"from":"919876543210","body":"STOP"}` || detail["headers"].(map[string]interface{})["Authorization"] != "[redacted]" {
		t.Fatalf("detail = %+v", detail)
	}

	// Stats.
	var stats map[string]interface{}
	json.Unmarshal(do(http.MethodGet, "/stats?range=1h", "", "").Body.Bytes(), &stats)
	if stats["total"].(float64) != 5 || stats["failed"].(float64) != 1 || stats["unresolved"].(float64) != 1 ||
		stats["by_outcome"].(map[string]interface{})["opt_out"].(float64) != 1 || len(stats["by_store"].([]interface{})) != 1 {
		t.Fatalf("stats = %+v", stats)
	}
	var sum float64
	for _, p := range stats["series"].([]interface{}) {
		sum += p.(map[string]interface{})["total"].(float64)
	}
	if sum != 5 {
		t.Fatalf("series total = %v", sum)
	}

	// Endpoints: the store's full URL, with its activity.
	r.GET("/endpoints", ListWebhookEndpoints)
	var eps struct {
		Endpoints []map[string]interface{} `json:"endpoints"`
	}
	json.Unmarshal(do(http.MethodGet, "/endpoints", "", "").Body.Bytes(), &eps)
	if len(eps.Endpoints) != 1 {
		t.Fatalf("endpoints = %+v", eps)
	}
	ep := eps.Endpoints[0]
	if !strings.HasSuffix(ep["webhook_url"].(string), "/api/v1/public/whatsapp-webhook/"+token) ||
		ep["store_name"] != "Sharma Stores" || ep["verify_token"] != token ||
		ep["received_24h"].(float64) != 4 || ep["last_received_at"] == nil {
		t.Fatalf("endpoint = %+v", ep)
	}

	// Purge with a filter, then everything.
	var del map[string]interface{}
	json.Unmarshal(do(http.MethodDelete, "/logs?outcome=unknown_token", "", "").Body.Bytes(), &del)
	if del["deleted"].(float64) != 1 {
		t.Fatalf("filtered purge = %+v", del)
	}
	json.Unmarshal(do(http.MethodDelete, "/logs", "", "").Body.Bytes(), &del)
	if del["deleted"].(float64) != 4 {
		t.Fatalf("full purge = %+v", del)
	}
}
