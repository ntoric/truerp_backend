package controllers

import (
	"net/http"
	"strings"
	"testing"
	"time"
	"truerp/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

func setupScheduledMessageTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := setupMarketingTestDB(t)
	if err := db.AutoMigrate(&models.ScheduledMessage{}, &models.ScheduledMessageDelivery{}, &models.Staff{}, &models.UserStore{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	return db
}

func TestNextScheduledRun(t *testing.T) {
	loc, _ := time.LoadLocation("Asia/Kolkata")
	at := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04", s, loc)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	cases := []struct {
		name  string
		m     models.ScheduledMessage
		after string
		want  string // "" = no run
	}{
		{"daily later today", models.ScheduledMessage{Frequency: "daily", SendTime: "09:00"}, "2026-12-15 08:00", "2026-12-15 09:00"},
		{"daily past time rolls over", models.ScheduledMessage{Frequency: "daily", SendTime: "09:00"}, "2026-12-15 09:00", "2026-12-16 09:00"},
		{"daily honours start", models.ScheduledMessage{Frequency: "daily", SendTime: "09:00", StartDate: "2026-12-20"}, "2026-12-15 10:00", "2026-12-20 09:00"},
		{"daily past end", models.ScheduledMessage{Frequency: "daily", SendTime: "09:00", EndDate: "2026-12-15"}, "2026-12-15 10:00", ""},
		{"weekly mon+fri", models.ScheduledMessage{Frequency: "weekly", SendTime: "18:30", Weekdays: "1,5"}, "2026-12-15 10:00", "2026-12-18 18:30"}, // Tue → Fri
		{"monthly clamps to month end", models.ScheduledMessage{Frequency: "monthly", SendTime: "10:00", MonthDay: 31}, "2027-02-01 00:00", "2027-02-28 10:00"},
		{"monthly next month", models.ScheduledMessage{Frequency: "monthly", SendTime: "10:00", MonthDay: 5}, "2026-12-15 00:00", "2027-01-05 10:00"},
	}
	for _, tc := range cases {
		got := nextScheduledRun(&tc.m, at(tc.after), loc)
		switch {
		case tc.want == "" && got != nil:
			t.Errorf("%s: got %v, want none", tc.name, got)
		case tc.want != "" && (got == nil || !got.Equal(at(tc.want))):
			t.Errorf("%s: got %v, want %s", tc.name, got, tc.want)
		}
	}
	future := at("2026-12-20 11:00")
	once := models.ScheduledMessage{Frequency: "once", RunAt: &future}
	if got := nextScheduledRun(&once, at("2026-12-15 00:00"), loc); got == nil || !got.Equal(future) {
		t.Errorf("once future = %v", got)
	}
	if got := nextScheduledRun(&once, future, loc); got != nil {
		t.Errorf("once after its time = %v", got)
	}
}

func TestParseScheduledExtraContacts(t *testing.T) {
	got, err := parseScheduledExtraContacts("Ravi Kumar, 98765 43210\n\naccounts@shop.in\ntg:12345")
	if err != nil || len(got) != 3 {
		t.Fatalf("parse = %v %v", got, err)
	}
	if got[0].Name != "Ravi Kumar" || got[0].Phone != "98765 43210" || got[1].Email != "accounts@shop.in" || got[2].Telegram != "12345" {
		t.Fatalf("parsed = %+v", got)
	}
	for _, bad := range []string{"not a contact", "x@y", "tg:abc"} {
		if _, err := parseScheduledExtraContacts(bad); err == nil {
			t.Errorf("%q should be rejected", bad)
		}
	}
}

func TestScheduledMessageSendsToPartiesStaffAndContacts(t *testing.T) {
	db := setupScheduledMessageTestDB(t)
	wa := newFakeWhatsApp(t)
	tg := newFakeTelegram(t)
	emails, sms := stubMarketingTransports(t)
	store := uuid.New()
	other := uuid.New()
	connectAllMarketingChannels(t, db, store)
	db.Create(&models.Business{ID: uuid.New(), UserID: store, Name: "Sharma Stores", Phone: "9800011111"})
	db.Create(&models.User{ID: store, Name: "Owner", Email: "owner@test.in", Phone: "9000000009", Password: "x"})

	db.Create(&models.Party{ID: uuid.New(), UserID: store, Name: "Asha Rao", PartyType: "customer", Phone: "9876543210", Email: "asha@test.in", TelegramChatID: "5001", Balance: 1250, IsActive: true})
	db.Create(&models.Party{ID: uuid.New(), UserID: store, Name: "Paid Up", PartyType: "customer", Phone: "9876500000", Balance: 0, IsActive: true})
	db.Create(&models.Party{ID: uuid.New(), UserID: other, Name: "Other", PartyType: "customer", Phone: "9111111111", Balance: 50, IsActive: true})
	staff := models.Staff{ID: uuid.New(), UserID: store, Name: "Meena", Phone: "9000000002", IsActive: true}
	db.Create(&staff)

	input := map[string]interface{}{
		"name": "Payment reminder", "channels": []string{"whatsapp", "telegram", "email", "sms"},
		"message":          "Hi {{first_name}}, your balance with {{store_name}} is Rs {{balance}}.",
		"email_subject":    "Reminder from {{store_name}}",
		"wa_template_name": "custom_reminder", "wa_language": "en",
		"wa_variables":   []string{"{{name}}", "{{store_name}}", "{{message}}", "{{store_phone}}"},
		"party_audience": "customers_due", "staff_ids": []string{staff.ID.String()},
		"user_ids":       []string{store.String()}, "extra_contacts": "Accounts, accounts@shop.in",
		"frequency":      "daily", "send_time": "09:00",
	}
	code, out := callMarketing(t, CreateScheduledMessage, http.MethodPost, store, "", input)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %v", code, out)
	}
	if out["status"] != smStatusActive || out["next_run_at"] == nil {
		t.Fatalf("created = %v", out)
	}
	id := uuid.MustParse(out["id"].(string))

	// Preview: Asha (due), Meena, Owner, Accounts.
	code, prev := callMarketing(t, PreviewScheduledMessage, http.MethodPost, store, "", input)
	if code != 200 || prev["total"].(float64) != 4 {
		t.Fatalf("preview = %d %v", code, prev)
	}

	// Make it due and let the scheduler pick it up.
	past := time.Now().Add(-time.Minute)
	db.Model(&models.ScheduledMessage{}).Where("id = ?", id).Update("next_run_at", past)
	processDueScheduledMessages()

	var m models.ScheduledMessage
	db.First(&m, "id = ?", id)
	// WA: Asha, Meena, Owner. TG: Asha. Email: Asha, Owner, Accounts. SMS: Asha, Meena, Owner.
	if m.Running || m.LastStatus != mktStatusSent || m.LastSent != 10 || m.RunCount != 1 || m.Status != smStatusActive {
		t.Fatalf("after run = running %v status %s/%s sent %d failed %d skipped %d runs %d (%s)",
			m.Running, m.Status, m.LastStatus, m.LastSent, m.LastFailed, m.LastSkipped, m.RunCount, m.LastError)
	}
	if m.NextRunAt == nil || !m.NextRunAt.After(time.Now()) {
		t.Fatalf("next run not advanced: %v", m.NextRunAt)
	}
	if len(wa.payloads) != 3 {
		t.Fatalf("whatsapp = %d", len(wa.payloads))
	}
	params := wa.payloads[0]["template"].(map[string]interface{})["components"].([]interface{})[0].(map[string]interface{})["parameters"].([]interface{})
	if params[2].(map[string]interface{})["text"] != "Hi Asha, your balance with Sharma Stores is Rs 1,250.00." {
		t.Fatalf("wa {{message}} = %v", params[2])
	}
	if len(tg.messages) != 1 || len(*emails) != 3 || len(*sms) != 3 {
		t.Fatalf("tg %d emails %d sms %d", len(tg.messages), len(*emails), len(*sms))
	}
	if (*emails)[0].Subject != "Reminder from Sharma Stores" || strings.Contains((*emails)[0].Body, "customer of") {
		t.Fatalf("email = %+v", (*emails)[0])
	}

	// Not due again right away.
	processDueScheduledMessages()
	db.First(&m, "id = ?", id)
	if m.RunCount != 1 {
		t.Fatalf("ran twice: %d", m.RunCount)
	}

	// Other store can't touch it.
	if code, _ := callMarketing(t, DeleteScheduledMessage, http.MethodDelete, other, id.String(), nil); code != http.StatusNotFound {
		t.Fatalf("cross-store delete = %d", code)
	}
	// Pause.
	if code, _ := callMarketing(t, SetScheduledMessageActive, http.MethodPut, store, id.String(), map[string]bool{"active": false}); code != 200 {
		t.Fatalf("pause = %d", code)
	}
	db.First(&m, "id = ?", id)
	if m.Status != smStatusPaused {
		t.Fatalf("status = %s", m.Status)
	}
}

func TestScheduledMessageOnceCompletesAndValidation(t *testing.T) {
	db := setupScheduledMessageTestDB(t)
	stubMarketingTransports(t)
	store := uuid.New()
	connectAllMarketingChannels(t, db, store)

	base := map[string]interface{}{
		"name": "Stock-taking", "channels": []string{"sms"}, "message": "Stock-taking tomorrow 8am",
		"extra_contacts": "9876543210", "frequency": "once",
	}
	// Past time is refused.
	in := copyMap(base)
	in["run_at"] = time.Now().Add(-time.Hour)
	if code, _ := callMarketing(t, CreateScheduledMessage, http.MethodPost, store, "", in); code != http.StatusBadRequest {
		t.Fatalf("past once = %d", code)
	}
	// No recipients.
	in = copyMap(base)
	in["run_at"] = time.Now().Add(time.Hour)
	delete(in, "extra_contacts")
	if code, _ := callMarketing(t, CreateScheduledMessage, http.MethodPost, store, "", in); code != http.StatusBadRequest {
		t.Fatalf("no recipients = %d", code)
	}
	// WhatsApp without template.
	in = copyMap(base)
	in["run_at"] = time.Now().Add(time.Hour)
	in["channels"] = []string{"whatsapp"}
	if code, _ := callMarketing(t, CreateScheduledMessage, http.MethodPost, store, "", in); code != http.StatusBadRequest {
		t.Fatalf("wa no template = %d", code)
	}

	in = copyMap(base)
	in["run_at"] = time.Now().Add(time.Hour)
	code, out := callMarketing(t, CreateScheduledMessage, http.MethodPost, store, "", in)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %v", code, out)
	}
	id := uuid.MustParse(out["id"].(string))
	db.Model(&models.ScheduledMessage{}).Where("id = ?", id).Update("next_run_at", time.Now().Add(-time.Second))
	processDueScheduledMessages()
	var m models.ScheduledMessage
	db.First(&m, "id = ?", id)
	if m.Status != smStatusCompleted || m.NextRunAt != nil || m.LastSent != 1 {
		t.Fatalf("once after run = %s next %v sent %d (%s)", m.Status, m.NextRunAt, m.LastSent, m.LastError)
	}
}

func copyMap(m map[string]interface{}) map[string]interface{} {
	out := make(map[string]interface{}, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
