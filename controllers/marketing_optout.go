package controllers

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// WhatsApp marketing opt-out ("Type STOP to unsubscribe").
//
// A customer who replies STOP (or taps the template's "Stop promotions"
// quick-reply button) to a store's WhatsApp number is recorded in
// MarketingOptOut and skipped by every later campaign on WhatsApp. Replying
// START subscribes them again. Invoices, statements and other transactional
// messages are not affected.
//
// Replies reach the backend in one of three ways:
//   - the store's inbound webhook, /api/v1/public/whatsapp-webhook/<token>,
//     set as the callback URL in Meta (or Fast2SMS) or as Twilio's "When a
//     message comes in" URL;
//   - the customer agent (Goosebot) calling the set_my_promotions tool, for
//     stores whose WhatsApp number is connected to the bot;
//   - staff adding or removing a number in Marketing → Channels.

const (
	optOutSourceReply    = "whatsapp_reply"
	optOutSourceCustomer = "customer_agent"
	optOutSourceManual   = "manual"

	optOutReason = "unsubscribed from WhatsApp marketing"
)

type marketingReplyIntent int

const (
	replyNone marketingReplyIntent = iota
	replyOptOut
	replyOptIn
)

// Whole-message keywords only, so "don't stop sending offers" or "cancel my
// order" never unsubscribe anyone. Includes the quick-reply button texts of
// the built-in templates (lib/marketing.ts).
var (
	optOutKeywords = map[string]bool{
		"STOP": true, "STOP ALL": true, "STOPALL": true, "UNSUBSCRIBE": true,
		"STOP PROMOTIONS": true, "STOP PROMOTION": true, "STOP MESSAGES": true,
		"OPT OUT": true, "OPTOUT": true, "OPT-OUT": true,
		"प्रचार बंद करें": true, "बंद करें": true, "बंद": true,
	}
	optInKeywords = map[string]bool{
		"START": true, "UNSTOP": true, "SUBSCRIBE": true, "RESUBSCRIBE": true,
		"START PROMOTIONS": true, "OPT IN": true, "OPTIN": true,
	}
)

// normalizeReplyKeyword upper-cases the text, collapses whitespace and trims
// punctuation and emoji around it ("Stop." → "STOP").
func normalizeReplyKeyword(s string) string {
	s = strings.Join(strings.Fields(strings.ToUpper(s)), " ")
	return strings.TrimFunc(s, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && !unicode.IsMark(r)
	})
}

func classifyMarketingReply(texts ...string) (marketingReplyIntent, string) {
	for _, t := range texts {
		k := normalizeReplyKeyword(t)
		switch {
		case k == "":
		case optOutKeywords[k]:
			return replyOptOut, k
		case optInKeywords[k]:
			return replyOptIn, k
		}
	}
	return replyNone, ""
}

// partyForNumber finds the store's party with this WhatsApp number (for the
// opt-out list's name column). Nil when none or more than one match.
func partyForNumber(userID uuid.UUID, number string) *models.Party {
	var parties []models.Party
	utils.DB.Select("id", "name", "phone").Where("user_id = ? AND phone <> ''", userID).Find(&parties)
	var hit *models.Party
	for i := range parties {
		if phonesMatch(parties[i].Phone, number) {
			if hit != nil {
				return nil
			}
			hit = &parties[i]
		}
	}
	return hit
}

// recordMarketingOptOut adds the number to the store's WhatsApp opt-out list.
// Already opted out = no change (created false).
func recordMarketingOptOut(userID uuid.UUID, number, source, keyword string, party *models.Party) (models.MarketingOptOut, bool, error) {
	var row models.MarketingOptOut
	err := utils.DB.Where("user_id = ? AND channel = ? AND recipient = ?", userID, mktChannelWhatsApp, number).First(&row).Error
	if err == nil {
		return row, false, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return row, false, err
	}
	if party == nil {
		party = partyForNumber(userID, number)
	}
	row = models.MarketingOptOut{
		ID: uuid.New(), UserID: userID, Channel: mktChannelWhatsApp, Recipient: number,
		Source: source, Keyword: truncateWALog(keyword, 100), CreatedAt: time.Now(),
	}
	if party != nil {
		row.PartyID, row.PartyName = &party.ID, party.Name
	}
	if err := utils.DB.Create(&row).Error; err != nil {
		// Lost a race with a concurrent STOP: the row exists now.
		if utils.DB.Where("user_id = ? AND channel = ? AND recipient = ?", userID, mktChannelWhatsApp, number).First(&row).Error == nil {
			return row, false, nil
		}
		return row, false, err
	}
	return row, true, nil
}

// removeMarketingOptOut subscribes the number again. Returns rows removed.
func removeMarketingOptOut(userID uuid.UUID, number string) int64 {
	return utils.DB.Where("user_id = ? AND channel = ? AND recipient = ?", userID, mktChannelWhatsApp, number).
		Delete(&models.MarketingOptOut{}).RowsAffected
}

// marketingOptOutSet is the store's opted-out WhatsApp numbers (digits with
// country code, as marketingRecipient returns them).
func marketingOptOutSet(userID uuid.UUID) map[string]bool {
	var nums []string
	utils.DB.Model(&models.MarketingOptOut{}).
		Where("user_id = ? AND channel = ?", userID, mktChannelWhatsApp).Pluck("recipient", &nums)
	set := make(map[string]bool, len(nums))
	for _, n := range nums {
		set[n] = true
	}
	return set
}

func marketingOptedOut(userID uuid.UUID, number string) bool {
	var n int64
	utils.DB.Model(&models.MarketingOptOut{}).
		Where("user_id = ? AND channel = ? AND recipient = ?", userID, mktChannelWhatsApp, number).Count(&n)
	return n > 0
}

// ---------------------------------------------------------------------------
// Inbound webhook (public)
// ---------------------------------------------------------------------------

func newInboundToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

// ensureWhatsAppInboundToken returns the store's webhook token, creating it on
// first use. ok is false when the store has no WhatsApp settings saved yet.
func ensureWhatsAppInboundToken(userID uuid.UUID) (models.WhatsAppInvoiceSettings, bool) {
	s, exists := loadWhatsAppInvoiceSettings(userID)
	if !exists {
		return s, false
	}
	if s.InboundToken == "" {
		token := newInboundToken()
		res := utils.DB.Model(&models.WhatsAppInvoiceSettings{}).
			Where("id = ? AND (inbound_token = '' OR inbound_token IS NULL)", s.ID).
			Update("inbound_token", token)
		if res.Error != nil {
			return s, false
		}
		if res.RowsAffected == 0 { // set concurrently: use theirs
			utils.DB.Select("inbound_token").Where("id = ?", s.ID).First(&s)
		} else {
			s.InboundToken = token
		}
	}
	return s, true
}

func whatsAppSettingsByInboundToken(token string) (models.WhatsAppInvoiceSettings, bool) {
	var s models.WhatsAppInvoiceSettings
	if len(token) < 32 {
		return s, false
	}
	if err := utils.DB.Where("inbound_token = ?", token).First(&s).Error; err != nil {
		return s, false
	}
	// Constant-time re-check guards against collation quirks.
	return s, subtle.ConstantTimeCompare([]byte(s.InboundToken), []byte(token)) == 1
}

// WhatsAppWebhookVerify answers Meta's webhook verification handshake. The
// verify token is the same secret as the one in the URL.
//
//	GET /api/v1/public/whatsapp-webhook/:token?hub.mode=subscribe&hub.verify_token=..&hub.challenge=..
func WhatsAppWebhookVerify(c *gin.Context) {
	token := c.Param("token")
	s, ok := whatsAppSettingsByInboundToken(token)
	if !ok {
		noteWebhook(c, nil, "", "unknown_token", "Verification for a URL token that matches no store")
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	noteWebhook(c, &s.UserID, s.Provider, "", "")
	if c.Query("hub.mode") != "subscribe" ||
		subtle.ConstantTimeCompare([]byte(c.Query("hub.verify_token")), []byte(token)) != 1 {
		noteWebhook(c, nil, "", "rejected", "Verification refused: wrong hub.mode or verify token")
		c.AbortWithStatus(http.StatusForbidden)
		return
	}
	noteWebhook(c, nil, "", "verified", "Meta webhook verification handshake answered")
	c.String(http.StatusOK, c.Query("hub.challenge"))
}

type inboundWhatsAppMessage struct {
	From  string
	Texts []string // body text, button text and payload
}

// parseMetaWebhook reads the messages of a WhatsApp Cloud API webhook.
// Status updates are ignored.
func parseMetaWebhook(body []byte) []inboundWhatsAppMessage {
	var p struct {
		Entry []struct {
			Changes []struct {
				Value struct {
					Messages []struct {
						From string `json:"from"`
						Type string `json:"type"`
						Text struct {
							Body string `json:"body"`
						} `json:"text"`
						Button struct {
							Text    string `json:"text"`
							Payload string `json:"payload"`
						} `json:"button"`
						Interactive struct {
							ButtonReply struct {
								ID    string `json:"id"`
								Title string `json:"title"`
							} `json:"button_reply"`
						} `json:"interactive"`
					} `json:"messages"`
				} `json:"value"`
			} `json:"changes"`
		} `json:"entry"`
	}
	if json.Unmarshal(body, &p) != nil {
		return nil
	}
	var out []inboundWhatsAppMessage
	for _, e := range p.Entry {
		for _, ch := range e.Changes {
			for _, m := range ch.Value.Messages {
				out = append(out, inboundWhatsAppMessage{
					From: m.From,
					Texts: []string{m.Text.Body, m.Button.Text, m.Button.Payload,
						m.Interactive.ButtonReply.Title, m.Interactive.ButtonReply.ID},
				})
			}
		}
	}
	return out
}

// parseFlatWebhook reads Fast2SMS's flat webhook body:
//
//	{"webhook_type": "...", "from": "919876543210", "message_type": "text",
//	 "body": "STOP", "caption": "", "mobile": "...", "status": "...", ...}
//
// Delivery-status callbacks carry no body text and classify as nothing.
// Placeholders the gateway left unfilled ("@{{body}}") are ignored.
func parseFlatWebhook(body []byte) []inboundWhatsAppMessage {
	var raw map[string]interface{}
	if json.Unmarshal(body, &raw) != nil {
		return nil
	}
	field := func(k string) string {
		v, _ := raw[k].(string)
		v = strings.TrimSpace(v)
		if strings.HasPrefix(v, "@{{") || strings.HasPrefix(v, "{{") {
			return ""
		}
		return v
	}
	from := field("from")
	if from == "" {
		return nil
	}
	return []inboundWhatsAppMessage{{
		From:  from,
		Texts: []string{field("body"), field("caption")},
	}}
}

// WhatsAppWebhookReceive handles inbound WhatsApp messages for one store:
// STOP-style replies opt the sender out of marketing, START opts them back in.
// Everything else is acknowledged and ignored.
//
//	POST /api/v1/public/whatsapp-webhook/:token
func WhatsAppWebhookReceive(c *gin.Context) {
	s, ok := whatsAppSettingsByInboundToken(c.Param("token"))
	if !ok {
		noteWebhook(c, nil, "", "unknown_token", "URL token matches no store")
		c.AbortWithStatus(http.StatusNotFound)
		return
	}
	twilio := strings.HasPrefix(c.ContentType(), "application/x-www-form-urlencoded")
	noteWebhook(c, &s.UserID, s.Provider, "", "")
	var msgs []inboundWhatsAppMessage
	if twilio {
		noteWebhook(c, nil, "twilio", "", "")
		msgs = []inboundWhatsAppMessage{{
			From:  strings.TrimPrefix(c.PostForm("From"), "whatsapp:"),
			Texts: []string{c.PostForm("Body"), c.PostForm("ButtonText"), c.PostForm("ButtonPayload")},
		}}
	} else {
		body, err := io.ReadAll(io.LimitReader(c.Request.Body, 1<<20))
		if err != nil {
			noteWebhook(c, nil, "", "error", "")
			noteWebhookError(c, "reading body: "+err.Error())
			c.AbortWithStatus(http.StatusBadRequest)
			return
		}
		msgs = parseMetaWebhook(body)
		if len(msgs) == 0 {
			msgs = parseFlatWebhook(body)
		}
	}

	reply := ""
	outcome := "ignored"
	var notes []string
	if len(msgs) == 0 {
		notes = append(notes, "no inbound messages (status update or unrecognised payload)")
	}
	for _, m := range msgs {
		number := normalizeWhatsAppNumber(m.From, s.CountryCode)
		if number == "" {
			notes = append(notes, "message from an unreadable number")
			continue
		}
		intent, keyword := classifyMarketingReply(m.Texts...)
		switch intent {
		case replyOptOut:
			if _, created, err := recordMarketingOptOut(s.UserID, number, optOutSourceReply, keyword, nil); err != nil {
				log.Printf("[marketing] store %s: failed to record WhatsApp opt-out: %v", s.UserID, err)
				noteWebhookError(c, "recording opt-out: "+err.Error())
				outcome = "error"
				continue
			} else if created {
				log.Printf("[marketing] store %s: WhatsApp number …%s opted out (%s)", s.UserID, lastDigits(number, 4), keyword)
				notes = append(notes, "…"+lastDigits(number, 4)+" opted out ("+keyword+")")
			} else {
				notes = append(notes, "…"+lastDigits(number, 4)+" already opted out ("+keyword+")")
			}
			if outcome != "error" {
				outcome = "opt_out"
			}
			reply = "You have been unsubscribed and will not receive promotional messages from us. Reply START to subscribe again."
		case replyOptIn:
			if removeMarketingOptOut(s.UserID, number) > 0 {
				log.Printf("[marketing] store %s: WhatsApp number …%s opted in again", s.UserID, lastDigits(number, 4))
				notes = append(notes, "…"+lastDigits(number, 4)+" opted in again")
				reply = "You are subscribed again and will receive our offers. Reply STOP to unsubscribe."
			} else {
				notes = append(notes, "…"+lastDigits(number, 4)+" sent START but was not opted out")
			}
			if outcome == "ignored" {
				outcome = "opt_in"
			}
		default:
			notes = append(notes, "message from …"+lastDigits(number, 4)+" (no keyword)")
			continue
		}
		if reply != "" && !twilio {
			go sendWhatsAppTextReply(s, number, reply)
		}
	}

	noteWebhook(c, nil, "", outcome, strings.Join(notes, "; "))

	if twilio {
		// Twilio sends the TwiML message as the reply.
		c.Header("Content-Type", "text/xml")
		if reply == "" {
			c.String(http.StatusOK, "<Response></Response>")
			return
		}
		c.String(http.StatusOK, "<Response><Message>"+xmlEscape(reply)+"</Message></Response>")
		return
	}
	c.String(http.StatusOK, "ok")
}

// sendWhatsAppTextReply confirms an opt-out/in with a free-form text, allowed
// because the customer has just messaged the store. Best effort.
func sendWhatsAppTextReply(s models.WhatsAppInvoiceSettings, to, text string) {
	secret, err := utils.Decrypt(s.EncryptedAPIKey)
	if err != nil || secret == "" || s.PhoneNumberID == "" {
		return
	}
	payload := map[string]interface{}{
		"messaging_product": "whatsapp",
		"recipient_type":    "individual",
		"to":                to,
		"type":              "text",
		"text":              map[string]interface{}{"body": text},
	}
	if _, _, err := callWhatsAppAPI(s.Provider, s.PhoneNumberID, secret, payload); err != nil {
		log.Printf("[marketing] store %s: opt-out confirmation not sent: %v", s.UserID, err)
	}
}

func xmlEscape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;", `"`, "&quot;", "'", "&apos;").Replace(s)
}

func lastDigits(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[len(s)-n:]
}

// ---------------------------------------------------------------------------
// Staff API (Marketing → Channels)
// ---------------------------------------------------------------------------

// GetWhatsAppInboundSettings returns the store's inbound webhook URL and
// verify token, creating the token on first use.
//
//	GET /api/v1/marketing/whatsapp-inbound
func GetWhatsAppInboundSettings(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	s, ok := ensureWhatsAppInboundToken(userID)
	if !ok {
		c.JSON(http.StatusOK, gin.H{"configured": false})
		return
	}
	base := whatsAppInvoicePublicBaseURL(s)
	path := "/api/v1/public/whatsapp-webhook/" + s.InboundToken
	webhookURL := path
	if base != "" {
		webhookURL = base + path
	}
	c.JSON(http.StatusOK, gin.H{
		"configured":      true,
		"provider":        normalizeWhatsAppProvider(s.Provider),
		"webhook_url":     webhookURL,
		"has_public_base": base != "",
		"verify_token":    s.InboundToken,
	})
}

// ListMarketingOptOuts lists the store's unsubscribed WhatsApp numbers.
//
//	GET /api/v1/marketing/opt-outs?search=
func ListMarketingOptOuts(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	q := utils.DB.Where("user_id = ? AND channel = ?", userID, mktChannelWhatsApp)
	if s := strings.TrimSpace(c.Query("search")); s != "" {
		like := "%" + strings.ToLower(s) + "%"
		q = q.Where("LOWER(party_name) LIKE ? OR recipient LIKE ?", like, "%"+onlyDigits(s)+"%")
	}
	var rows []models.MarketingOptOut
	if err := q.Order("created_at DESC").Limit(1000).Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load unsubscribed numbers"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"opt_outs": rows, "total": len(rows)})
}

// AddMarketingOptOut unsubscribes a number or party by hand (e.g. a customer
// who asked at the counter).
//
//	POST /api/v1/marketing/opt-outs {"phone": "..."} | {"party_id": "..."}
func AddMarketingOptOut(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var in struct {
		Phone   string     `json:"phone"`
		PartyID *uuid.UUID `json:"party_id"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	var party *models.Party
	phone := in.Phone
	if in.PartyID != nil {
		var p models.Party
		if err := utils.DB.Select("id", "name", "phone").Where("user_id = ? AND id = ?", userID, *in.PartyID).First(&p).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "Party not found"})
			return
		}
		party, phone = &p, p.Phone
	}
	number := normalizeWhatsAppNumber(phone, marketingCountryCode(userID))
	if number == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Enter a valid mobile number"})
		return
	}
	row, _, err := recordMarketingOptOut(userID, number, optOutSourceManual, "", party)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to unsubscribe the number"})
		return
	}
	c.JSON(http.StatusOK, row)
}

// DeleteMarketingOptOut subscribes the number again.
//
//	DELETE /api/v1/marketing/opt-outs/:id
func DeleteMarketingOptOut(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	res := utils.DB.Where("user_id = ? AND id = ?", userID, c.Param("id")).Delete(&models.MarketingOptOut{})
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to remove"})
		return
	}
	if res.RowsAffected == 0 {
		c.JSON(http.StatusNotFound, gin.H{"error": "Not found"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Subscribed again"})
}

// ---------------------------------------------------------------------------
// Customer (portal token: customer portal and the customer agent)
// ---------------------------------------------------------------------------

func portalPartyWhatsAppNumber(c *gin.Context) (uuid.UUID, *models.Party, string, bool) {
	userID := c.MustGet("user_id").(uuid.UUID)
	partyID := c.MustGet("party_id").(uuid.UUID)
	var p models.Party
	if err := utils.DB.Select("id", "name", "phone").Where("user_id = ? AND id = ?", userID, partyID).First(&p).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Customer not found"})
		return userID, nil, "", false
	}
	number := normalizeWhatsAppNumber(p.Phone, marketingCountryCode(userID))
	if number == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No mobile number on this customer account"})
		return userID, nil, "", false
	}
	return userID, &p, number, true
}

// PortalGetMarketingPreference reports whether the customer receives
// promotional WhatsApp messages.
//
//	GET /api/v1/portal/marketing-preference
func PortalGetMarketingPreference(c *gin.Context) {
	userID, _, number, ok := portalPartyWhatsAppNumber(c)
	if !ok {
		return
	}
	c.JSON(http.StatusOK, gin.H{"whatsapp_promotions": !marketingOptedOut(userID, number)})
}

// PortalSetMarketingPreference stops or resumes promotional WhatsApp messages
// for the customer.
//
//	PUT /api/v1/portal/marketing-preference {"whatsapp_promotions": false}
func PortalSetMarketingPreference(c *gin.Context) {
	userID, party, number, ok := portalPartyWhatsAppNumber(c)
	if !ok {
		return
	}
	var in struct {
		WhatsAppPromotions *bool `json:"whatsapp_promotions"`
	}
	if err := c.ShouldBindJSON(&in); err != nil || in.WhatsAppPromotions == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "whatsapp_promotions (true or false) is required"})
		return
	}
	if *in.WhatsAppPromotions {
		removeMarketingOptOut(userID, number)
		c.JSON(http.StatusOK, gin.H{"whatsapp_promotions": true, "message": "Subscribed to promotional WhatsApp messages again."})
		return
	}
	if _, _, err := recordMarketingOptOut(userID, number, optOutSourceCustomer, "", party); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to unsubscribe"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"whatsapp_promotions": false, "message": "Unsubscribed from promotional WhatsApp messages. Invoices and account messages will still be sent."})
}
