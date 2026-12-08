package controllers

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"truerp/models"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func TestClassifyMarketingReply(t *testing.T) {
	cases := map[string]marketingReplyIntent{
		"STOP": replyOptOut, " stop. ": replyOptOut, "Stop promotions": replyOptOut,
		"UNSUBSCRIBE": replyOptOut, "stop all": replyOptOut, "प्रचार बंद करें": replyOptOut,
		"START": replyOptIn, "start": replyOptIn, "Subscribe": replyOptIn,
		"please don't stop the offers": replyNone, "cancel my order": replyNone, "": replyNone, "hi": replyNone,
	}
	for in, want := range cases {
		if got, _ := classifyMarketingReply(in); got != want {
			t.Errorf("classify(%q) = %v, want %v", in, got, want)
		}
	}
}

// postWebhook calls the inbound webhook like a gateway would.
func postWebhook(t *testing.T, token, contentType, body string) *httptest.ResponseRecorder {
	t.Helper()
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodPost, "/api/v1/public/whatsapp-webhook/"+token, strings.NewReader(body))
	c.Request.Header.Set("Content-Type", contentType)
	c.Params = gin.Params{{Key: "token", Value: token}}
	WhatsAppWebhookReceive(c)
	return w
}

func optOutCount(db *gorm.DB, userID uuid.UUID) int64 {
	var n int64
	db.Model(&models.MarketingOptOut{}).Where("user_id = ?", userID).Count(&n)
	return n
}

func TestWhatsAppWebhookOptOutAndCampaignSkip(t *testing.T) {
	db := setupMarketingTestDB(t)
	wa := newFakeWhatsApp(t)
	stubMarketingTransports(t)
	store := uuid.New()
	other := uuid.New()
	connectAllMarketingChannels(t, db, store)
	db.Create(&models.Business{ID: uuid.New(), UserID: store, Name: "Sharma Stores"})
	asha := models.Party{ID: uuid.New(), UserID: store, Name: "Asha Rao", PartyType: "customer", Phone: "98765 43210", IsActive: true}
	ravi := models.Party{ID: uuid.New(), UserID: store, Name: "Ravi", PartyType: "customer", Phone: "9000000002", IsActive: true}
	db.Create(&asha)
	db.Create(&ravi)

	// Staff fetch the webhook URL: creates the token.
	code, inbound := callMarketing(t, GetWhatsAppInboundSettings, http.MethodGet, store, "", nil)
	if code != 200 || inbound["configured"] != true {
		t.Fatalf("inbound settings = %d %v", code, inbound)
	}
	token := inbound["verify_token"].(string)
	if !strings.HasSuffix(inbound["webhook_url"].(string), "/api/v1/public/whatsapp-webhook/"+token) {
		t.Fatalf("webhook url = %v", inbound["webhook_url"])
	}
	// Store without WhatsApp settings: not configured.
	if _, o := callMarketing(t, GetWhatsAppInboundSettings, http.MethodGet, other, "", nil); o["configured"] != false {
		t.Fatalf("other store = %v", o)
	}

	// Meta verification handshake.
	gin.SetMode(gin.TestMode)
	w := httptest.NewRecorder()
	c, _ := gin.CreateTestContext(w)
	c.Request = httptest.NewRequest(http.MethodGet, "/?hub.mode=subscribe&hub.verify_token="+token+"&hub.challenge=42", nil)
	c.Params = gin.Params{{Key: "token", Value: token}}
	WhatsAppWebhookVerify(c)
	if w.Code != 200 || w.Body.String() != "42" {
		t.Fatalf("verify = %d %q", w.Code, w.Body.String())
	}

	// Unknown token is rejected.
	if w := postWebhook(t, strings.Repeat("a", 48), "application/json", `{"from":"919876543210","body":"STOP"}`); w.Code != 404 {
		t.Fatalf("bad token = %d", w.Code)
	}

	// Fast2SMS flat webhook: a delivery status (no body) does nothing.
	if w := postWebhook(t, token, "application/json", `{"webhook_type":"status","from":"","mobile":"919876543210","status":"delivered","body":"@{{body}}"}`); w.Code != 200 {
		t.Fatalf("status webhook = %d", w.Code)
	}
	// An ordinary message does nothing.
	postWebhook(t, token, "application/json", `{"webhook_type":"message","from":"919876543210","message_type":"text","body":"Is the shop open today?"}`)
	if n := optOutCount(db, store); n != 0 {
		t.Fatalf("opt-outs after chat = %d", n)
	}
	// STOP from Asha opts her out (twice = still one row), named after her party.
	for i := 0; i < 2; i++ {
		if w := postWebhook(t, token, "application/json", `{"webhook_type":"message","from":"919876543210","message_type":"text","body":"STOP"}`); w.Code != 200 {
			t.Fatalf("stop webhook = %d", w.Code)
		}
	}
	var row models.MarketingOptOut
	if err := db.Where("user_id = ?", store).First(&row).Error; err != nil || row.Recipient != "919876543210" ||
		row.PartyName != "Asha Rao" || row.Source != optOutSourceReply || optOutCount(db, store) != 1 {
		t.Fatalf("opt-out row = %+v (%v), count %d", row, err, optOutCount(db, store))
	}

	// Meta format: Ravi taps the "Stop promotions" quick-reply button.
	meta := `{"entry":[{"changes":[{"value":{"messages":[{"from":"919000000002","type":"button","button":{"text":"Stop promotions","payload":"Stop promotions"}}]}}]}]}`
	postWebhook(t, token, "application/json", meta)
	if n := optOutCount(db, store); n != 2 {
		t.Fatalf("opt-outs after Meta button = %d", n)
	}
	// Twilio: Ravi replies START, gets a TwiML confirmation and is back in.
	form := url.Values{"From": {"whatsapp:+919000000002"}, "Body": {"START"}}
	w = postWebhook(t, token, "application/x-www-form-urlencoded", form.Encode())
	if !strings.Contains(w.Body.String(), "<Message>You are subscribed again") {
		t.Fatalf("twilio reply = %q", w.Body.String())
	}
	if n := optOutCount(db, store); n != 1 {
		t.Fatalf("opt-outs after START = %d", n)
	}
	if n := optOutCount(db, other); n != 0 {
		t.Fatalf("other store got opt-outs: %d", n)
	}

	// Campaign: Asha is skipped on WhatsApp, Ravi gets it.
	input := map[string]interface{}{
		"name": "Offer", "channels": []string{"whatsapp"},
		"wa_template_name": "offer", "wa_language": "en", "wa_variables": []string{"{{customer_name}}"},
		"audience_type": "all_customers",
	}
	_, prev := callMarketing(t, PreviewMarketingAudience, http.MethodPost, store, "", input)
	if prev["reachable"].(map[string]interface{})["whatsapp"].(float64) != 1 || prev["unsubscribed"].(map[string]interface{})["whatsapp"].(float64) != 1 {
		t.Fatalf("preview = %v", prev)
	}
	_, out := callMarketing(t, CreateMarketingCampaign, http.MethodPost, store, "", input)
	campID := uuid.MustParse(out["id"].(string))
	time.Sleep(50 * time.Millisecond)
	wa.mu.Lock()
	wa.payloads = nil
	wa.mu.Unlock()
	claimMarketingCampaign(campID, mktStatusDraft)
	runMarketingCampaign(campID)

	var camp models.MarketingCampaign
	db.First(&camp, "id = ?", campID)
	if camp.SentCount != 1 || camp.SkippedCount != 1 {
		t.Fatalf("campaign sent %d skipped %d (%s)", camp.SentCount, camp.SkippedCount, camp.LastError)
	}
	var templates int
	for _, p := range wa.payloads {
		if p["type"] == "template" {
			templates++
			if p["to"] != "919000000002" {
				t.Fatalf("sent to opted-out number: %v", p)
			}
		}
	}
	if templates != 1 {
		t.Fatalf("template sends = %d", templates)
	}
	var d models.MarketingCampaignDelivery
	db.Where("campaign_id = ? AND party_id = ?", campID, asha.ID).First(&d)
	if d.Status != "skipped" || d.Error != optOutReason {
		t.Fatalf("asha delivery = %+v", d)
	}

	// Staff resubscribe Asha from the list, and unsubscribe Ravi by party.
	code, list := callMarketing(t, ListMarketingOptOuts, http.MethodGet, store, "", nil)
	if code != 200 || list["total"].(float64) != 1 {
		t.Fatalf("list = %d %v", code, list)
	}
	if code, _ := callMarketing(t, DeleteMarketingOptOut, http.MethodDelete, other, row.ID.String(), nil); code != 404 {
		t.Fatalf("cross-store delete = %d", code)
	}
	if code, _ := callMarketing(t, DeleteMarketingOptOut, http.MethodDelete, store, row.ID.String(), nil); code != 200 {
		t.Fatalf("delete = %d", code)
	}
	if code, o := callMarketing(t, AddMarketingOptOut, http.MethodPost, store, "", map[string]interface{}{"party_id": ravi.ID}); code != 200 || o["recipient"] != "919000000002" || o["source"] != optOutSourceManual {
		t.Fatalf("add = %d %v", code, o)
	}
	if code, _ := callMarketing(t, AddMarketingOptOut, http.MethodPost, store, "", map[string]interface{}{"phone": "12"}); code != 400 {
		t.Fatalf("bad phone = %d", code)
	}
}
