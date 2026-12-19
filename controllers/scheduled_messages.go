package controllers

// Settings → Customer Messaging → Scheduled messages: custom messages
// (payment reminders, meeting / delivery reminders, greetings, notices) that a
// store sends once or on a repeating schedule to its customers, vendors,
// staff, app users or extra contacts, over WhatsApp, Telegram, email and SMS.
//
// Nothing here has its own credentials: delivery goes through the marketing
// campaign sender (marketing_campaigns.go), i.e. the store's WhatsApp gateway,
// Telegram bot, SMTP and SMS provider. Unlike campaigns these are
// transactional / operational messages, so marketing opt-outs do not apply and
// the Campaigns page switch does not gate them.
//
// Rows are keyed by user_id (the store owner resolved from X-Store-ID).

import (
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

const (
	smFreqOnce    = "once"
	smFreqDaily   = "daily"
	smFreqWeekly  = "weekly"
	smFreqMonthly = "monthly"

	smStatusActive    = "active"
	smStatusPaused    = "paused"
	smStatusCompleted = "completed"

	smKindParty   = "party"
	smKindStaff   = "staff"
	smKindUser    = "user"
	smKindContact = "contact"

	smMaxExtraContacts = 200
	// smLookaheadDays bounds the search for the next run (a monthly schedule
	// always matches within ~31 days; a year covers start dates in the future).
	smLookaheadDays = 400
)

var smPartyAudiences = map[string]bool{
	"none": true, "all_customers": true, "all_vendors": true, "all_parties": true,
	"category": true, "customers_due": true, "vendors_due": true, "specific": true,
}

var smFrequencies = map[string]bool{smFreqOnce: true, smFreqDaily: true, smFreqWeekly: true, smFreqMonthly: true}

var smTimeRe = regexp.MustCompile(`^([01]\d|2[0-3]):([0-5]\d)$`)

var scheduledMessagePlaceholders = []marketingPlaceholder{
	{"name", "Recipient name"},
	{"first_name", "Recipient first name"},
	{"store_name", "Store name"},
	{"store_phone", "Store phone"},
	{"balance", "Party balance amount (customers / vendors)"},
	{"currency", "Currency (₹, AED, …)"},
	{"today", "Today's date"},
	{"message", "The common message (for WhatsApp template variables)"},
}

// scheduledMessageRunAsync starts a manual "send now" run in the background;
// tests replace it to run inline.
var scheduledMessageRunAsync = func(id, runID uuid.UUID) { go runScheduledMessage(id, runID) }

// ---------------------------------------------------------------------------
// Input / validation
// ---------------------------------------------------------------------------

type scheduledMessageInput struct {
	Name           string      `json:"name"`
	Channels       []string    `json:"channels"`
	Message        string      `json:"message"`
	SMSMessage     string      `json:"sms_message"`
	EmailSubject   string      `json:"email_subject"`
	EmailBody      string      `json:"email_body"`
	WATemplateName string      `json:"wa_template_name"`
	WALanguage     string      `json:"wa_language"`
	WAVariables    []string    `json:"wa_variables"`
	PartyAudience  string      `json:"party_audience"`
	PartyCategory  string      `json:"party_category"`
	PartyIDs       []uuid.UUID `json:"party_ids"`
	AllStaff       bool        `json:"all_staff"`
	StaffIDs       []uuid.UUID `json:"staff_ids"`
	UserIDs        []uuid.UUID `json:"user_ids"`
	ExtraContacts  string      `json:"extra_contacts"`
	Frequency      string      `json:"frequency"`
	RunAt          *time.Time  `json:"run_at"`
	SendTime       string      `json:"send_time"`
	Weekdays       []int       `json:"weekdays"`
	MonthDay       int         `json:"month_day"`
	StartDate      string      `json:"start_date"`
	EndDate        string      `json:"end_date"`
	// Active false saves the schedule paused.
	Active *bool `json:"active"`
}

func smJSONIDs(ids []uuid.UUID) string {
	if len(ids) == 0 {
		return "[]"
	}
	seen := map[uuid.UUID]bool{}
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id != uuid.Nil && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	b, _ := json.Marshal(out)
	return string(b)
}

func smParseIDs(s string) []uuid.UUID {
	var ids []uuid.UUID
	if strings.TrimSpace(s) != "" {
		_ = json.Unmarshal([]byte(s), &ids)
	}
	return ids
}

func smValidDate(s string) bool {
	_, err := time.Parse("2006-01-02", s)
	return err == nil
}

// smCampaign builds the transient campaign the marketing sender delivers.
func smCampaign(m *models.ScheduledMessage) *models.MarketingCampaign {
	return &models.MarketingCampaign{
		UserID: m.UserID, StoreID: m.StoreID, Name: m.Name, Channels: m.Channels,
		Message: m.Message, SMSMessage: m.SMSMessage, EmailSubject: m.EmailSubject, EmailBody: m.EmailBody,
		WATemplateName: m.WATemplateName, WALanguage: m.WALanguage, WAVariables: m.WAVariables,
	}
}

// apply validates the input and copies it onto m. It does not touch the
// schedule state (status / next run); see scheduleNextRun.
func (in scheduledMessageInput) apply(m *models.ScheduledMessage) error {
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return errors.New("Name is required")
	}

	seen := map[string]bool{}
	var channels []string
	for _, ch := range in.Channels {
		ch = strings.ToLower(strings.TrimSpace(ch))
		if _, ok := marketingChannelLabels[ch]; !ok {
			return fmt.Errorf("unknown channel %q", ch)
		}
		if !seen[ch] {
			seen[ch] = true
			channels = append(channels, ch)
		}
	}
	if len(channels) == 0 {
		return errors.New("Pick at least one channel")
	}

	audience := strings.TrimSpace(in.PartyAudience)
	if audience == "" {
		audience = "none"
	}
	if !smPartyAudiences[audience] {
		return fmt.Errorf("unknown party audience %q", audience)
	}
	if audience == "category" && strings.TrimSpace(in.PartyCategory) == "" {
		return errors.New("Pick a party category")
	}
	if audience == "specific" && len(in.PartyIDs) == 0 {
		return errors.New("Pick at least one party")
	}
	contacts, err := parseScheduledExtraContacts(in.ExtraContacts)
	if err != nil {
		return err
	}
	if audience == "none" && !in.AllStaff && len(in.StaffIDs) == 0 && len(in.UserIDs) == 0 && len(contacts) == 0 {
		return errors.New("Pick at least one recipient: parties, staff, users or extra contacts")
	}

	if len(in.WAVariables) > mktMaxWAVariables {
		return fmt.Errorf("A WhatsApp template can map at most %d variables", mktMaxWAVariables)
	}
	vars := make([]string, len(in.WAVariables))
	for i, v := range in.WAVariables {
		vars[i] = strings.TrimSpace(v)
	}
	varsJSON, _ := json.Marshal(vars)
	lang := strings.TrimSpace(in.WALanguage)
	if lang == "" {
		lang = "en"
	}

	freq := strings.TrimSpace(in.Frequency)
	if freq == "" {
		freq = smFreqOnce
	}
	if !smFrequencies[freq] {
		return fmt.Errorf("unknown frequency %q", freq)
	}
	sendTime := strings.TrimSpace(in.SendTime)
	if sendTime == "" {
		sendTime = "09:00"
	}
	weekdays := ""
	monthDay := in.MonthDay
	if monthDay == 0 {
		monthDay = 1
	}
	startDate, endDate := strings.TrimSpace(in.StartDate), strings.TrimSpace(in.EndDate)
	if freq == smFreqOnce {
		if in.RunAt == nil {
			return errors.New("Pick the date and time to send")
		}
		startDate, endDate = "", ""
	} else {
		if !smTimeRe.MatchString(sendTime) {
			return errors.New("Send time must be HH:MM (24h)")
		}
		if startDate != "" && !smValidDate(startDate) {
			return errors.New("Start date must be YYYY-MM-DD")
		}
		if endDate != "" && !smValidDate(endDate) {
			return errors.New("End date must be YYYY-MM-DD")
		}
		if startDate != "" && endDate != "" && endDate < startDate {
			return errors.New("End date is before the start date")
		}
		switch freq {
		case smFreqWeekly:
			days := map[int]bool{}
			for _, d := range in.Weekdays {
				if d < 0 || d > 6 {
					return errors.New("Weekdays must be 0 (Sunday) to 6 (Saturday)")
				}
				days[d] = true
			}
			if len(days) == 0 {
				return errors.New("Pick at least one day of the week")
			}
			list := make([]string, 0, len(days))
			for d := 0; d <= 6; d++ {
				if days[d] {
					list = append(list, strconv.Itoa(d))
				}
			}
			weekdays = strings.Join(list, ",")
		case smFreqMonthly:
			if monthDay < 1 || monthDay > 31 {
				return errors.New("Day of month must be 1 to 31")
			}
		}
	}

	m.Name = name
	m.Channels = strings.Join(channels, ",")
	m.Message = strings.TrimSpace(in.Message)
	m.SMSMessage = strings.TrimSpace(in.SMSMessage)
	m.EmailSubject = strings.TrimSpace(in.EmailSubject)
	m.EmailBody = strings.TrimSpace(in.EmailBody)
	m.WATemplateName = strings.TrimSpace(in.WATemplateName)
	m.WALanguage = lang
	m.WAVariables = string(varsJSON)
	m.PartyAudience = audience
	m.PartyCategory = strings.TrimSpace(in.PartyCategory)
	m.PartyIDs = "[]"
	if audience == "specific" {
		m.PartyIDs = smJSONIDs(in.PartyIDs)
	}
	m.AllStaff = in.AllStaff
	m.StaffIDs = "[]"
	if !in.AllStaff {
		m.StaffIDs = smJSONIDs(in.StaffIDs)
	}
	m.UserIDs = smJSONIDs(in.UserIDs)
	m.ExtraContacts = strings.TrimSpace(in.ExtraContacts)
	m.Frequency = freq
	m.RunAt = in.RunAt
	if freq != smFreqOnce {
		m.RunAt = nil
	}
	m.SendTime = sendTime
	m.Weekdays = weekdays
	m.MonthDay = monthDay
	m.StartDate = startDate
	m.EndDate = endDate

	// Per-channel content (same rules as campaigns).
	camp := smCampaign(m)
	for _, ch := range channels {
		if msg := marketingContentError(camp, ch); msg != "" {
			return errors.New(msg)
		}
	}
	return nil
}

// ---------------------------------------------------------------------------
// Schedule
// ---------------------------------------------------------------------------

// nextScheduledRun is the first send time strictly after `after`, or nil when
// the schedule has no more runs. Repeating schedules are wall-clock times in
// loc, so a 09:00 daily message stays at 09:00 across DST changes.
func nextScheduledRun(m *models.ScheduledMessage, after time.Time, loc *time.Location) *time.Time {
	if m.Frequency == smFreqOnce || m.Frequency == "" {
		if m.RunAt != nil && m.RunAt.After(after) {
			t := *m.RunAt
			return &t
		}
		return nil
	}
	parts := smTimeRe.FindStringSubmatch(m.SendTime)
	if parts == nil {
		return nil
	}
	hh, _ := strconv.Atoi(parts[1])
	mm, _ := strconv.Atoi(parts[2])

	base := after.In(loc)
	day := time.Date(base.Year(), base.Month(), base.Day(), 0, 0, 0, 0, loc)
	if m.StartDate != "" {
		if s, err := time.ParseInLocation("2006-01-02", m.StartDate, loc); err == nil && s.After(day) {
			day = s
		}
	}
	var end time.Time
	hasEnd := false
	if m.EndDate != "" {
		if e, err := time.ParseInLocation("2006-01-02", m.EndDate, loc); err == nil {
			end, hasEnd = e, true
		}
	}
	weekdays := map[int]bool{}
	for _, s := range strings.Split(m.Weekdays, ",") {
		if d, err := strconv.Atoi(strings.TrimSpace(s)); err == nil {
			weekdays[d] = true
		}
	}

	for i := 0; i <= smLookaheadDays; i++ {
		d := day.AddDate(0, 0, i)
		if hasEnd && d.After(end) {
			return nil
		}
		switch m.Frequency {
		case smFreqWeekly:
			if !weekdays[int(d.Weekday())] {
				continue
			}
		case smFreqMonthly:
			last := time.Date(d.Year(), d.Month()+1, 0, 0, 0, 0, 0, loc).Day()
			want := m.MonthDay
			if want > last {
				want = last
			}
			if d.Day() != want {
				continue
			}
		}
		t := time.Date(d.Year(), d.Month(), d.Day(), hh, mm, 0, 0, loc)
		if t.After(after) {
			return &t
		}
	}
	return nil
}

// scheduleNextRun sets NextRunAt / Status after the schedule was edited.
func scheduleNextRun(m *models.ScheduledMessage, active bool) error {
	loc, _ := ConfiguredLocationForUser(m.UserID)
	next := nextScheduledRun(m, time.Now(), loc)
	if next == nil {
		if m.Frequency == smFreqOnce {
			return errors.New("The send time is in the past. Pick a future date and time, or use “Send now”.")
		}
		return errors.New("This schedule has no future run (check the end date)")
	}
	m.NextRunAt = next
	if active {
		m.Status = smStatusActive
	} else {
		m.Status = smStatusPaused
	}
	return nil
}

// ---------------------------------------------------------------------------
// Recipients
// ---------------------------------------------------------------------------

type smRecipient struct {
	Kind     string
	ID       *uuid.UUID
	Name     string
	Phone    string
	Email    string
	Telegram string
	Balance  *float64
}

var smEmailRe = regexp.MustCompile(`^[^\s@,;]+@[^\s@,;]+\.[^\s@,;]+$`)

// parseScheduledExtraContacts reads one contact per line: "contact" or
// "Name, contact" where contact is a mobile number, an email address or
// tg:<chat id>. Blank lines are ignored.
func parseScheduledExtraContacts(raw string) ([]smRecipient, error) {
	var out []smRecipient
	for i, line := range strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, contact := "", line
		if idx := strings.LastIndex(line, ","); idx >= 0 {
			name, contact = strings.TrimSpace(line[:idx]), strings.TrimSpace(line[idx+1:])
		}
		r := smRecipient{Kind: smKindContact, Name: name}
		lower := strings.ToLower(contact)
		switch {
		case strings.HasPrefix(lower, "tg:"):
			id := strings.TrimSpace(contact[3:])
			if _, err := strconv.ParseInt(id, 10, 64); err != nil || id == "" {
				return nil, fmt.Errorf("Extra contacts line %d: Telegram chat ID must be a number (tg:123456789)", i+1)
			}
			r.Telegram = id
		case strings.Contains(contact, "@"):
			if !smEmailRe.MatchString(contact) {
				return nil, fmt.Errorf("Extra contacts line %d: %q is not a valid email address", i+1, contact)
			}
			r.Email = contact
		default:
			if n := len(onlyDigits(contact)); n < 7 || n > 15 {
				return nil, fmt.Errorf("Extra contacts line %d: %q is not a mobile number, email or tg:<chat id>", i+1, contact)
			}
			r.Phone = contact
		}
		if r.Name == "" {
			r.Name = contact
		}
		out = append(out, r)
		if len(out) > smMaxExtraContacts {
			return nil, fmt.Errorf("At most %d extra contacts", smMaxExtraContacts)
		}
	}
	return out, nil
}

// scheduledMessageStoreID is the store whose app users the message may target.
func scheduledMessageStoreID(m *models.ScheduledMessage) (uuid.UUID, bool) {
	if m.StoreID != nil && *m.StoreID != uuid.Nil {
		return *m.StoreID, true
	}
	if s, err := utils.FindStoreByOwnerUserID(utils.DB, m.UserID); err == nil {
		return s.ID, true
	}
	return uuid.Nil, false
}

// scheduledMessageStoreUsers lists the owner and the app users of the store.
func scheduledMessageStoreUsers(ownerID uuid.UUID, storeID uuid.UUID, hasStore bool) []models.User {
	var users []models.User
	var owner models.User
	if utils.DB.Select("id", "name", "email", "phone").First(&owner, "id = ?", ownerID).Error == nil {
		users = append(users, owner)
	}
	if hasStore {
		var rest []models.User
		usersAssignedToStoreQuery(storeID).Select("id", "name", "email", "phone").Order("name ASC").Find(&rest)
		for _, u := range rest {
			if u.ID != ownerID {
				users = append(users, u)
			}
		}
	}
	return users
}

// scheduledMessageRecipients resolves everyone the message goes to: parties,
// staff, app users, then extra contacts, in that order.
func scheduledMessageRecipients(m *models.ScheduledMessage) ([]smRecipient, error) {
	var out []smRecipient

	if m.PartyAudience != "" && m.PartyAudience != "none" {
		q := marketingActiveParties(m.UserID)
		switch m.PartyAudience {
		case "all_customers":
			q = q.Where("party_type = ?", "customer")
		case "all_vendors":
			q = q.Where("party_type = ?", "vendor")
		case "all_parties":
		case "category":
			q = q.Where("category = ?", m.PartyCategory)
		case "customers_due":
			q = q.Where("party_type = ? AND balance > ?", "customer", 0.005)
		case "vendors_due":
			q = q.Where("party_type = ? AND balance < ?", "vendor", -0.005)
		case "specific":
			ids := smParseIDs(m.PartyIDs)
			if len(ids) == 0 {
				q = nil
			} else {
				q = q.Where("id IN ?", ids)
			}
		default:
			return nil, fmt.Errorf("unknown party audience %q", m.PartyAudience)
		}
		if q != nil {
			var parties []models.Party
			if err := q.Order("name ASC").Find(&parties).Error; err != nil {
				return nil, err
			}
			for i := range parties {
				p := parties[i]
				bal := p.Balance
				out = append(out, smRecipient{
					Kind: smKindParty, ID: &p.ID, Name: p.Name, Phone: p.Phone, Email: p.Email,
					Telegram: strings.TrimSpace(p.TelegramChatID), Balance: &bal,
				})
			}
		}
	}

	staffIDs := smParseIDs(m.StaffIDs)
	if m.AllStaff || len(staffIDs) > 0 {
		q := utils.DB.Model(&models.Staff{}).Where("user_id = ?", m.UserID).
			Where("is_active = ? OR is_active IS NULL", true)
		if !m.AllStaff {
			q = q.Where("id IN ?", staffIDs)
		}
		var staff []models.Staff
		if err := q.Order("name ASC").Find(&staff).Error; err != nil {
			return nil, err
		}
		for i := range staff {
			s := staff[i]
			out = append(out, smRecipient{Kind: smKindStaff, ID: &s.ID, Name: s.Name, Phone: s.Phone, Email: s.Email})
		}
	}

	if userIDs := smParseIDs(m.UserIDs); len(userIDs) > 0 {
		storeID, hasStore := scheduledMessageStoreID(m)
		allowed := map[uuid.UUID]models.User{}
		for _, u := range scheduledMessageStoreUsers(m.UserID, storeID, hasStore) {
			allowed[u.ID] = u
		}
		for _, id := range userIDs {
			// Only the store's own users, even if an ID was tampered with.
			if u, ok := allowed[id]; ok {
				uid := u.ID
				out = append(out, smRecipient{Kind: smKindUser, ID: &uid, Name: u.Name, Phone: u.Phone, Email: u.Email})
			}
		}
	}

	contacts, _ := parseScheduledExtraContacts(m.ExtraContacts)
	out = append(out, contacts...)
	return out, nil
}

// address is the recipient's address on a channel, or "" with the reason.
func (r *smRecipient) address(channel, countryCode string) (string, string) {
	switch channel {
	case mktChannelWhatsApp, mktChannelSMS:
		if n := normalizeWhatsAppNumber(r.Phone, countryCode); n != "" {
			return n, ""
		}
		return "", "no valid mobile number"
	case mktChannelEmail:
		if validEmail(r.Email) {
			return strings.TrimSpace(r.Email), ""
		}
		return "", "no email address"
	case mktChannelTelegram:
		if r.Telegram != "" {
			return r.Telegram, ""
		}
		if r.Kind == smKindParty {
			return "", "not linked on Telegram"
		}
		return "", "no Telegram chat (only linked parties and tg: contacts)"
	}
	return "", "unknown channel"
}

// scheduledMessageValues builds the placeholder values for one recipient.
func scheduledMessageValues(m *models.ScheduledMessage, r *smRecipient, business *models.Business, now time.Time) map[string]string {
	name := strings.TrimSpace(r.Name)
	if name == "" {
		name = "Customer"
	}
	first := name
	if f := strings.Fields(name); len(f) > 0 {
		first = f[0]
	}
	cur := moneyForUser(business.UserID)
	balance := ""
	if r.Balance != nil {
		balance = cur.Grouped(math.Abs(*r.Balance))
	}
	values := map[string]string{
		"currency":      cur.Label(),
		"name":          name,
		"customer_name": name, // campaign-style alias
		"first_name":    first,
		"store_name":    strings.TrimSpace(business.Name),
		"store_phone":   strings.TrimSpace(business.Phone),
		"balance":       balance,
		"today":         now.Format("02 Jan 2006"),
	}
	values["message"] = renderMarketingText(m.Message, values, nil)
	return values
}

// scheduledMessageEmailHTML renders the email body: the HTML body (or the
// common message with line breaks kept) and a short store footer.
func scheduledMessageEmailHTML(m *models.ScheduledMessage, values map[string]string) string {
	var body string
	if m.EmailBody != "" {
		body = renderMarketingText(m.EmailBody, values, html.EscapeString)
	} else {
		text := renderMarketingText(html.EscapeString(m.Message), values, html.EscapeString)
		body = "<p>" + strings.ReplaceAll(strings.ReplaceAll(text, "\r\n", "\n"), "\n", "<br>") + "</p>"
	}
	var b strings.Builder
	b.WriteString(`<div style="font-family:Arial,Helvetica,sans-serif;max-width:600px;margin:0 auto;color:#1f2937;line-height:1.5">`)
	b.WriteString(body)
	if store := values["store_name"]; store != "" {
		fmt.Fprintf(&b, `<hr style="border:none;border-top:1px solid #e5e7eb;margin:24px 0 12px"><p style="font-size:12px;color:#6b7280">Sent by %s.`, html.EscapeString(store))
		if phone := values["store_phone"]; phone != "" {
			fmt.Fprintf(&b, ` Contact: %s`, html.EscapeString(phone))
		}
		b.WriteString(`</p>`)
	}
	b.WriteString(`</div>`)
	return b.String()
}

// ---------------------------------------------------------------------------
// Run
// ---------------------------------------------------------------------------

// smSend delivers to one address on one channel through the campaign sender;
// email is rendered here so it carries the reminder footer, not the
// campaign one.
func smSend(s *marketingSender, m *models.ScheduledMessage, channel, to string, values map[string]string) (string, error) {
	if channel == mktChannelEmail {
		if err := s.channelErr[channel]; err != nil {
			return "", err
		}
		subject := m.EmailSubject
		if subject == "" {
			subject = m.Name
		}
		return "", marketingEmailSender(m.UserID, to, renderMarketingText(subject, values, nil), scheduledMessageEmailHTML(m, values))
	}
	return s.send(channel, to, values)
}

// runScheduledMessage sends a claimed (running) message to every recipient
// on every channel, logs one delivery row per recipient and channel, then
// records the run's outcome and releases the claim.
func runScheduledMessage(id, runID uuid.UUID) {
	var m models.ScheduledMessage
	defer func() {
		if r := recover(); r != nil {
			log.Printf("[scheduled-messages] panic running %s: %v", id, r)
			now := time.Now()
			utils.DB.Model(&models.ScheduledMessage{}).Where("id = ?", id).Updates(map[string]interface{}{
				"running": false, "last_run_at": &now, "last_status": mktStatusFailed,
				"last_error": fmt.Sprintf("internal error: %v", r),
			})
		}
	}()
	if err := utils.DB.First(&m, "id = ?", id).Error; err != nil {
		return
	}
	finish := func(status, lastErr string, sent, failed, skipped int) {
		now := time.Now()
		utils.DB.Model(&models.ScheduledMessage{}).Where("id = ?", id).Updates(map[string]interface{}{
			"running": false, "last_run_at": &now, "last_status": status,
			"last_error": truncateWALog(lastErr, 2000), "last_sent": sent, "last_failed": failed,
			"last_skipped": skipped, "run_count": m.RunCount + 1,
		})
		log.Printf("[scheduled-messages] %s (%s): %s, %d sent, %d failed, %d skipped", m.ID, m.Name, status, sent, failed, skipped)
	}

	recipients, err := scheduledMessageRecipients(&m)
	if err != nil {
		finish(mktStatusFailed, "failed to load recipients", 0, 0, 0)
		return
	}
	sender := newMarketingSender(smCampaign(&m))
	channels := campaignChannels(smCampaign(&m))
	now, _ := NowInUserTimezone(m.UserID)

	sent, failed, skipped := 0, 0, 0
	seen := map[string]map[string]bool{}
	for _, ch := range channels {
		seen[ch] = map[string]bool{}
	}
	channelErrs := map[string]string{}
	for i := range recipients {
		r := &recipients[i]
		values := scheduledMessageValues(&m, r, &sender.business, now)
		for _, ch := range channels {
			d := models.ScheduledMessageDelivery{
				ID: uuid.New(), ScheduleID: m.ID, RunID: runID, UserID: m.UserID,
				RecipientKind: r.Kind, RecipientName: r.Name, Channel: ch, CreatedAt: time.Now(),
			}
			to, why := r.address(ch, sender.cc)
			d.Recipient = to
			switch {
			case to == "":
				d.Status, d.Error = "skipped", why
				skipped++
			case seen[ch][to]:
				d.Status, d.Error = "skipped", "duplicate address (already sent in this run)"
				skipped++
			default:
				seen[ch][to] = true
				msgID, sendErr := smSend(sender, &m, ch, to, values)
				d.MessageID = msgID
				if sendErr != nil {
					d.Status, d.Error = "failed", truncateWALog(sendErr.Error(), 1000)
					failed++
					if _, ok := channelErrs[ch]; !ok {
						channelErrs[ch] = sendErr.Error()
					}
				} else {
					d.Status = "sent"
					sent++
				}
			}
			if err := utils.DB.Create(&d).Error; err != nil {
				log.Printf("[scheduled-messages] %s: failed to log delivery: %v", m.ID, err)
			}
		}
	}

	status := mktStatusSent
	var lastErr []string
	for _, ch := range channels {
		if e, ok := channelErrs[ch]; ok {
			lastErr = append(lastErr, marketingChannelLabels[ch]+": "+e)
		}
	}
	switch {
	case sent == 0 && failed == 0:
		status = mktStatusFailed
		lastErr = append(lastErr, "No recipient could be reached on the selected channels")
	case sent == 0:
		status = mktStatusFailed
	case failed > 0:
		status = mktStatusPartial
	}
	finish(status, strings.Join(lastErr, "\n"), sent, failed, skipped)
}

// ---------------------------------------------------------------------------
// Scheduler
// ---------------------------------------------------------------------------

// StartScheduledMessageScheduler sends due scheduled messages. Claims left
// by a restart are released first; the interrupted run is not repeated.
func StartScheduledMessageScheduler() {
	utils.DB.Model(&models.ScheduledMessage{}).Where("running = ?", true).Updates(map[string]interface{}{
		"running": false, "last_status": mktStatusPartial,
		"last_error": "Sending was interrupted by a server restart; recipients not in the log were not messaged",
	})
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			processDueScheduledMessages()
		}
	}()
}

func processDueScheduledMessages() {
	now := time.Now()
	var due []models.ScheduledMessage
	if err := utils.DB.Where("status = ? AND running = ? AND next_run_at IS NOT NULL AND next_run_at <= ?", smStatusActive, false, now).
		Find(&due).Error; err != nil {
		log.Printf("[scheduled-messages] scheduler: %v", err)
		return
	}
	for i := range due {
		m := &due[i]
		if runID, ok := claimScheduledRun(m, now); ok {
			runScheduledMessage(m.ID, runID)
		}
	}
}

// claimScheduledRun atomically marks a due message running and moves its
// schedule to the next run in the same update, so a crash mid-send never
// repeats the run. A schedule with no more runs is completed.
func claimScheduledRun(m *models.ScheduledMessage, now time.Time) (uuid.UUID, bool) {
	loc, _ := ConfiguredLocationForUser(m.UserID)
	after := now
	if m.NextRunAt != nil && m.NextRunAt.After(after) {
		after = *m.NextRunAt
	}
	var next *time.Time
	if m.Frequency != smFreqOnce && m.Frequency != "" {
		next = nextScheduledRun(m, after, loc)
	}
	status := smStatusActive
	if next == nil {
		status = smStatusCompleted
	}
	res := utils.DB.Model(&models.ScheduledMessage{}).
		Where("id = ? AND status = ? AND running = ? AND next_run_at <= ?", m.ID, smStatusActive, false, now).
		Updates(map[string]interface{}{"running": true, "next_run_at": next, "status": status})
	if res.Error != nil || res.RowsAffected != 1 {
		return uuid.Nil, false
	}
	return uuid.New(), true
}

// ---------------------------------------------------------------------------
// HTTP handlers
// ---------------------------------------------------------------------------

func loadScheduledMessage(c *gin.Context) (models.ScheduledMessage, bool) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var m models.ScheduledMessage
	id, err := uuid.Parse(c.Param("id"))
	if err != nil || utils.DB.Where("id = ? AND user_id = ?", id, userID).First(&m).Error != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Scheduled message not found"})
		return m, false
	}
	return m, true
}

// GetScheduledMessageOptions returns what the editor needs: channel
// readiness, placeholders, the store's parties, staff and app users, party
// categories and the scheduler's timezone.
func GetScheduledMessageOptions(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	statuses := marketingChannelStatuses(userID)
	channels := make([]marketingChannelStatus, 0, len(marketingChannelOrder))
	for _, k := range marketingChannelOrder {
		channels = append(channels, statuses[k])
	}

	type partyLite struct {
		ID             uuid.UUID `json:"id"`
		Name           string    `json:"name"`
		Phone          string    `json:"phone"`
		Email          string    `json:"email"`
		PartyType      string    `json:"party_type"`
		Category       string    `json:"category"`
		Balance        float64   `json:"balance"`
		TelegramChatID string    `json:"-"`
		Telegram       bool      `json:"telegram" gorm:"-"`
	}
	var parties []partyLite
	marketingActiveParties(userID).
		Select("id", "name", "phone", "email", "party_type", "category", "balance", "telegram_chat_id").
		Order("name ASC").Scan(&parties)
	for i := range parties {
		parties[i].Telegram = strings.TrimSpace(parties[i].TelegramChatID) != ""
	}

	var categories []string
	utils.DB.Model(&models.Party{}).Where("user_id = ? AND category IS NOT NULL AND category <> ''", userID).
		Distinct("category").Order("category ASC").Pluck("category", &categories)

	type personLite struct {
		ID    uuid.UUID `json:"id"`
		Name  string    `json:"name"`
		Phone string    `json:"phone"`
		Email string    `json:"email"`
		Role  string    `json:"role,omitempty"`
	}
	var staffRows []models.Staff
	utils.DB.Where("user_id = ?", userID).Where("is_active = ? OR is_active IS NULL", true).
		Order("name ASC").Find(&staffRows)
	staff := make([]personLite, 0, len(staffRows))
	for _, s := range staffRows {
		staff = append(staff, personLite{ID: s.ID, Name: s.Name, Phone: s.Phone, Email: s.Email})
	}

	storeID, hasStore := uuid.Nil, false
	if id, ok := currentStoreID(c); ok {
		storeID, hasStore = id, true
	} else if s, err := utils.FindStoreByOwnerUserID(utils.DB, userID); err == nil {
		storeID, hasStore = s.ID, true
	}
	users := []personLite{}
	for _, u := range scheduledMessageStoreUsers(userID, storeID, hasStore) {
		role := ""
		if u.ID == userID {
			role = "Owner"
		}
		users = append(users, personLite{ID: u.ID, Name: u.Name, Phone: u.Phone, Email: u.Email, Role: role})
	}

	now, loc := NowInUserTimezone(userID)
	_, configured := ConfiguredLocationForUser(userID)
	c.JSON(http.StatusOK, gin.H{
		"channels":     channels,
		"placeholders": scheduledMessagePlaceholders,
		"parties":      parties,
		"categories":   categories,
		"staff":        staff,
		"users":        users,
		"timezone":     loc.String(),
		"timezone_set": configured,
		"now":          now.Format("2006-01-02T15:04"),
	})
}

// ListScheduledMessages lists the store's scheduled messages, next run first.
func ListScheduledMessages(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var list []models.ScheduledMessage
	if err := utils.DB.Where("user_id = ?", userID).
		Order("CASE WHEN status = 'active' THEN 0 WHEN status = 'paused' THEN 1 ELSE 2 END, next_run_at ASC, created_at DESC").
		Find(&list).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load scheduled messages"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"messages": list})
}

func bindScheduledMessage(c *gin.Context, m *models.ScheduledMessage) bool {
	var in scheduledMessageInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return false
	}
	if err := in.apply(m); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return false
	}
	active := in.Active == nil || *in.Active
	if err := scheduleNextRun(m, active); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return false
	}
	return true
}

// CreateScheduledMessage saves a new scheduled message.
func CreateScheduledMessage(c *gin.Context) {
	m := models.ScheduledMessage{ID: uuid.New(), UserID: c.MustGet("user_id").(uuid.UUID)}
	if id, ok := currentStoreID(c); ok {
		m.StoreID = &id
	}
	actor := actorUserID(c)
	m.CreatedByID = &actor
	if !bindScheduledMessage(c, &m) {
		return
	}
	if err := utils.DB.Create(&m).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save scheduled message"})
		return
	}
	c.JSON(http.StatusCreated, m)
}

// UpdateScheduledMessage edits a scheduled message; its next run is
// recomputed from now.
func UpdateScheduledMessage(c *gin.Context) {
	m, ok := loadScheduledMessage(c)
	if !ok {
		return
	}
	if m.Running {
		c.JSON(http.StatusConflict, gin.H{"error": "This message is being sent right now; try again in a moment"})
		return
	}
	if !bindScheduledMessage(c, &m) {
		return
	}
	if err := utils.DB.Save(&m).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save scheduled message"})
		return
	}
	c.JSON(http.StatusOK, m)
}

// SetScheduledMessageActive pauses or resumes a schedule.
func SetScheduledMessageActive(c *gin.Context) {
	m, ok := loadScheduledMessage(c)
	if !ok {
		return
	}
	var in struct {
		Active bool `json:"active"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	if in.Active {
		if err := scheduleNextRun(&m, true); err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
	} else {
		m.Status = smStatusPaused
	}
	if err := utils.DB.Model(&models.ScheduledMessage{}).Where("id = ?", m.ID).
		Updates(map[string]interface{}{"status": m.Status, "next_run_at": m.NextRunAt}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update"})
		return
	}
	c.JSON(http.StatusOK, m)
}

// DeleteScheduledMessage removes a schedule (its delivery log is kept).
func DeleteScheduledMessage(c *gin.Context) {
	m, ok := loadScheduledMessage(c)
	if !ok {
		return
	}
	if err := utils.DB.Delete(&m).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Deleted"})
}

// SendScheduledMessageNow sends the message to all its recipients right away
// in the background. The schedule itself is unchanged.
func SendScheduledMessageNow(c *gin.Context) {
	m, ok := loadScheduledMessage(c)
	if !ok {
		return
	}
	if errs := marketingReadyErrors(smCampaign(&m)); len(errs) > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": strings.Join(errs, "; ")})
		return
	}
	res := utils.DB.Model(&models.ScheduledMessage{}).Where("id = ? AND running = ?", m.ID, false).Update("running", true)
	if res.Error != nil || res.RowsAffected != 1 {
		c.JSON(http.StatusConflict, gin.H{"error": "This message is already being sent"})
		return
	}
	runID := uuid.New()
	scheduledMessageRunAsync(m.ID, runID)
	c.JSON(http.StatusAccepted, gin.H{"message": "Sending started", "run_id": runID})
}

// PreviewScheduledMessage counts the recipients of an unsaved message and
// how many each channel can reach.
func PreviewScheduledMessage(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var in scheduledMessageInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	m := models.ScheduledMessage{UserID: userID, PartyAudience: strings.TrimSpace(in.PartyAudience),
		PartyCategory: strings.TrimSpace(in.PartyCategory), PartyIDs: smJSONIDs(in.PartyIDs),
		AllStaff: in.AllStaff, StaffIDs: smJSONIDs(in.StaffIDs), UserIDs: smJSONIDs(in.UserIDs)}
	if id, ok := currentStoreID(c); ok {
		m.StoreID = &id
	}
	if m.PartyAudience == "" {
		m.PartyAudience = "none"
	}
	if !smPartyAudiences[m.PartyAudience] {
		c.JSON(http.StatusBadRequest, gin.H{"error": "unknown party audience"})
		return
	}
	if _, err := parseScheduledExtraContacts(in.ExtraContacts); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	m.ExtraContacts = in.ExtraContacts
	recipients, err := scheduledMessageRecipients(&m)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load recipients"})
		return
	}
	cc := marketingCountryCode(userID)
	reach := map[string]int{}
	byKind := map[string]int{}
	for _, ch := range marketingChannelOrder {
		seen := map[string]bool{}
		for i := range recipients {
			if to, _ := recipients[i].address(ch, cc); to != "" && !seen[to] {
				seen[to] = true
				reach[ch]++
			}
		}
	}
	for _, r := range recipients {
		byKind[r.Kind]++
	}
	sample := make([]string, 0, 5)
	for i := 0; i < len(recipients) && i < 5; i++ {
		sample = append(sample, recipients[i].Name)
	}

	// Next few send times, so the user sees how the schedule reads.
	var upcoming []time.Time
	probe := models.ScheduledMessage{Frequency: strings.TrimSpace(in.Frequency), RunAt: in.RunAt, SendTime: strings.TrimSpace(in.SendTime),
		MonthDay: in.MonthDay, StartDate: strings.TrimSpace(in.StartDate), EndDate: strings.TrimSpace(in.EndDate)}
	days := make([]string, 0, len(in.Weekdays))
	for _, d := range in.Weekdays {
		days = append(days, strconv.Itoa(d))
	}
	probe.Weekdays = strings.Join(days, ",")
	if probe.MonthDay == 0 {
		probe.MonthDay = 1
	}
	loc, _ := ConfiguredLocationForUser(userID)
	after := time.Now()
	for len(upcoming) < 3 {
		next := nextScheduledRun(&probe, after, loc)
		if next == nil {
			break
		}
		upcoming = append(upcoming, next.In(loc))
		after = *next
		if probe.Frequency == smFreqOnce || probe.Frequency == "" {
			break
		}
	}
	c.JSON(http.StatusOK, gin.H{"total": len(recipients), "by_kind": byKind, "reachable": reach, "sample": sample, "upcoming": upcoming})
}

// GetScheduledMessageDeliveries returns the latest delivery log rows.
func GetScheduledMessageDeliveries(c *gin.Context) {
	m, ok := loadScheduledMessage(c)
	if !ok {
		return
	}
	var rows []models.ScheduledMessageDelivery
	if err := utils.DB.Where("schedule_id = ? AND user_id = ?", m.ID, m.UserID).
		Order("created_at DESC").Limit(300).Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load the log"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"deliveries": rows, "message": m})
}
