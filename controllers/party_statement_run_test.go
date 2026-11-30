package controllers

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

type nextRunView struct {
	RunKey  string              `json:"run_key"`
	Parties []statementRunParty `json:"parties"`
	Counts  map[string]int      `json:"counts"`
}

func TestStatementNextRunOverrides(t *testing.T) {
	var mu sync.Mutex
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		mu.Lock()
		sent = append(sent, string(b))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"messages":[{"id":"wamid.N"}]}`))
	}))
	defer srv.Close()
	userID, rahul := seedStatementFixture(t, srv.URL)
	if err := utils.DB.AutoMigrate(&models.PartyStatementSchedule{}, &models.PartyStatementRunOverride{}, &models.PartyStatementExclusion{}); err != nil {
		t.Fatal(err)
	}
	mk := func(name, phone string, opening float64) models.Party {
		p := models.Party{ID: uuid.New(), UserID: userID, Name: name, Phone: phone, PartyType: "customer", OpeningBalance: opening}
		if err := utils.DB.Create(&p).Error; err != nil {
			t.Fatal(err)
		}
		return p
	}
	held, settled, noPhone, barred := mk("Held", "9876500001", 50), mk("Settled", "9876500002", 0), mk("No phone", "", 70), mk("Barred", "9876500003", 90)
	utils.DB.Create(&models.PartyStatementExclusion{ID: uuid.New(), UserID: userID, PartyID: barred.ID})

	due := time.Date(2099, 11, 1, 10, 0, 0, 0, time.UTC)
	s := models.PartyStatementSchedule{ID: uuid.New(), UserID: userID, Name: "M", IsEnabled: true, Channel: "whatsapp",
		Frequency: "once", RunDate: "2099-11-01", SendTime: "10:00", Period: "custom", FromDate: "2026-10-01", ToDate: "2026-10-31",
		PartyType: "customer", NextRunAt: &due}
	utils.DB.Select("*").Create(&s)

	call := func(as uuid.UUID, h gin.HandlerFunc, method, body string, pid uuid.UUID) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(rec)
		c.Request = httptest.NewRequest(method, "/x", strings.NewReader(body))
		c.Params = gin.Params{{Key: "sid", Value: s.ID.String()}, {Key: "pid", Value: pid.String()}}
		c.Set("user_id", as)
		h(c)
		return rec
	}
	preview := func() (v nextRunView, by map[uuid.UUID]statementRunParty) {
		rec := call(userID, GetPartyStatementSchedulePreview, "GET", "", uuid.Nil)
		if rec.Code != 200 {
			t.Fatalf("preview: %d %s", rec.Code, rec.Body)
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &v)
		by = map[uuid.UUID]statementRunParty{}
		for _, p := range v.Parties {
			by[p.PartyID] = p
		}
		return
	}

	v, by := preview()
	for id, want := range map[uuid.UUID]string{rahul.ID: "will_send", held.ID: "will_send", settled.ID: "zero_balance", noPhone.ID: "no_contact", barred.ID: "excluded"} {
		if by[id].Status != want {
			t.Errorf("%s status = %s, want %s", by[id].Name, by[id].Status, want)
		}
	}
	if r := by[rahul.ID]; r.OpeningBalance != 2500 || r.ClosingBalance != 4000 {
		t.Errorf("figures = %v → %v", r.OpeningBalance, r.ClosingBalance)
	}

	save := func(as, pid uuid.UUID, fields string) int {
		return call(as, SavePartyStatementOverride, "PUT", `{"run_key":"`+v.RunKey+`"`+fields+`}`, pid).Code
	}
	for name, c := range map[string][2]int{
		"bad phone":   {save(userID, rahul.ID, `,"recipient":"123"`), 400},
		"half period": {save(userID, rahul.ID, `,"from_date":"2026-10-01"`), 400},
		"other store": {save(uuid.New(), rahul.ID, `,"skip":true`), 404},
		"not in run":  {save(userID, uuid.New(), `,"skip":true`), 404},
		"stale run":   {call(userID, SavePartyStatementOverride, "PUT", `{"run_key":"2020-01-01T00:00:00Z"}`, rahul.ID).Code, 409},
		"hold back":   {save(userID, held.ID, `,"skip":true`), 200},
		"add number":  {save(userID, noPhone.ID, `,"recipient":"90000 00077"`), 200},
		"first edit":  {save(userID, rahul.ID, `,"party_name":"Old"`), 200},
	} {
		if c[0] != c[1] {
			t.Errorf("%s: status %d, want %d", name, c[0], c[1])
		}
	}
	// Saving again replaces the earlier override.
	if code := save(userID, rahul.ID, `,"recipient":"9000000088","party_name":"Rahul Accounts","from_date":"2026-09-01","to_date":"2026-10-31"`); code != 200 {
		t.Fatalf("save: %d", code)
	}
	_, by = preview()
	if by[held.ID].Status != "skipped" || by[noPhone.ID].Status != "will_send" || by[rahul.ID].Recipient != "919000000088" ||
		by[rahul.ID].OpeningBalance != 1000 || by[rahul.ID].Name != "Rahul Traders" {
		t.Fatalf("overridden preview = %+v", by)
	}

	// Preview PDF and ZIP use the override.
	rec := call(userID, GetPartyStatementSchedulePDF, "GET", "", rahul.ID)
	if rec.Code != 200 || !bytes.HasPrefix(rec.Body.Bytes(), []byte("%PDF")) || !strings.Contains(rec.Header().Get("Content-Disposition"), "Rahul_Accounts_2026-09-01") {
		t.Fatalf("pdf: %d %v", rec.Code, rec.Header())
	}
	rec = call(userID, DownloadPartyStatementScheduleZip, "POST", `{"party_ids":["`+rahul.ID.String()+`","`+held.ID.String()+`"]}`, uuid.Nil)
	if zr, err := zip.NewReader(bytes.NewReader(rec.Body.Bytes()), int64(rec.Body.Len())); err != nil || len(zr.File) != 2 {
		t.Fatalf("zip: %d %v", rec.Code, err)
	}
	if rec := call(uuid.New(), GetPartyStatementSchedulePDF, "GET", "", rahul.ID); rec.Code != 404 {
		t.Fatalf("other store's pdf: %d", rec.Code)
	}

	// Moving the run (an edit) keeps its overrides.
	body := `{"name":"M","frequency":"once","run_date":"2099-11-02","send_time":"11:00","period":"custom","from_date":"2026-10-01","to_date":"2026-10-31","filters":{"party_type":"customer"}}`
	if rec := call(userID, UpdatePartyStatementSchedule, "PUT", body, uuid.Nil); rec.Code != 200 {
		t.Fatalf("update: %d %s", rec.Code, rec.Body)
	}
	if _, by = preview(); by[held.ID].Status != "skipped" {
		t.Fatal("editing the schedule dropped the overrides")
	}

	// The scheduled run applies them.
	processDuePartyStatementSchedules(time.Date(2099, 11, 3, 0, 0, 0, 0, time.UTC))
	waitFor(t, func() bool { return !partyStatementBulkRunning(userID) })
	mu.Lock()
	all := strings.Join(sent, "\n")
	n := len(sent)
	mu.Unlock()
	if n != 2 || !strings.Contains(all, "919000000088") || !strings.Contains(all, "Rahul Accounts") ||
		!strings.Contains(all, "01-09-2026") || !strings.Contains(all, "919000000077") {
		t.Fatalf("sent %d: %s", n, all)
	}
	utils.DB.First(&s, "id = ?", s.ID)
	if !strings.Contains(s.LastRunSummary, "1 skipped for this run") {
		t.Errorf("summary = %q", s.LastRunSummary)
	}

	// The link in the message serves the overridden statement, even after
	// the override is removed.
	utils.DB.Where("schedule_id = ?", s.ID).Delete(&models.PartyStatementRunOverride{})
	var msg string
	for _, m := range sent {
		if strings.Contains(m, "919000000088") {
			msg = m
		}
	}
	token := strings.SplitN(strings.SplitN(msg, publicPartyStatementPDFPath, 2)[1], `"`, 2)[0]
	rec = httptest.NewRecorder()
	c, _ := gin.CreateTestContext(rec)
	c.Request = httptest.NewRequest("GET", "/x", nil)
	c.Params = gin.Params{{Key: "token", Value: token}}
	PublicPartyStatementPDF(c)
	if rec.Code != 200 || !strings.Contains(rec.Header().Get("Content-Disposition"), "Rahul_Accounts_2026-09-01") {
		t.Fatalf("public link: %d %v", rec.Code, rec.Header())
	}
	var p models.Party
	utils.DB.First(&p, "id = ?", rahul.ID)
	if p.Name != "Rahul Traders" || p.Phone != "98765 43210" {
		t.Errorf("party record changed: %+v", p)
	}
}

// A repeating schedule's overrides stop after the run they were made for, and
// a WhatsApp number is not used once the schedule moves to Telegram.
func TestStatementOverrideScope(t *testing.T) {
	userID, rahul := seedStatementFixture(t, "http://unused.test")
	if err := utils.DB.AutoMigrate(&models.PartyStatementSchedule{}, &models.PartyStatementRunOverride{}); err != nil {
		t.Fatal(err)
	}
	s := models.PartyStatementSchedule{ID: uuid.New(), UserID: userID, Frequency: "daily", SendTime: "10:00"}
	day := time.Date(2099, 11, 1, 10, 0, 0, 0, time.FixedZone("IST", 19800))
	ov := models.PartyStatementRunOverride{ID: uuid.New(), UserID: userID, ScheduleID: s.ID, PartyID: rahul.ID,
		RunKey: statementRunKey(day), Channel: "whatsapp", Recipient: "9000000088"}
	utils.DB.Create(&ov)
	if m, err := loadStatementRunOverrides(s.ID, statementRunKey(day.UTC())); err != nil || m[rahul.ID] == nil {
		t.Fatalf("this run: %v %v", m, err)
	}
	if m, _ := loadStatementRunOverrides(s.ID, statementRunKey(day.AddDate(0, 0, 1))); len(m) != 0 {
		t.Fatal("override leaked into the next run")
	}
	if overrideRecipient(&ov, "whatsapp") == "" || overrideRecipient(&ov, "telegram") != "" {
		t.Fatal("recipient must only apply on its own channel")
	}
}
