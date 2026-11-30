package controllers

import (
	"archive/zip"
	"bytes"
	"errors"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// The next run of a statement schedule: who gets a statement, what it will
// look like, and per-party overrides that apply to that run only.

const (
	maxStatementZipParties    = 100
	statementPreviewChunkSize = 200
)

var telegramChatIDPattern = regexp.MustCompile(`^-?[0-9]{1,20}$`)

// upcomingStatementRun is the run a schedule does next. A paused schedule
// answers with the run it would do if resumed now; nil = nothing left to run.
func upcomingStatementRun(s models.PartyStatementSchedule, now time.Time) *time.Time {
	if s.IsEnabled && s.NextRunAt != nil {
		return s.NextRunAt
	}
	loc, _ := ConfiguredLocationForUser(s.UserID)
	return nextStatementRun(s, now, loc)
}

func statementRunKey(at time.Time) string { return at.UTC().Format(time.RFC3339) }

// upcomingStatementRunKey is "" when the schedule has no run left.
func upcomingStatementRunKey(s models.PartyStatementSchedule, now time.Time) string {
	if at := upcomingStatementRun(s, now); at != nil {
		return statementRunKey(*at)
	}
	return ""
}

func loadStatementRunOverrides(scheduleID uuid.UUID, runKey string) (map[uuid.UUID]*models.PartyStatementRunOverride, error) {
	out := map[uuid.UUID]*models.PartyStatementRunOverride{}
	if runKey == "" {
		return out, nil
	}
	var rows []models.PartyStatementRunOverride
	if err := utils.DB.Where("schedule_id = ? AND run_key = ?", scheduleID, runKey).
		Order("created_at ASC").Find(&rows).Error; err != nil {
		return nil, err
	}
	for i := range rows {
		out[rows[i].PartyID] = &rows[i]
	}
	return out, nil
}

// applyStatementOverride puts the overridden details on the in-memory party
// copy the statement is rendered from; nothing is saved.
func applyStatementOverride(p *models.Party, ov *models.PartyStatementRunOverride) {
	if ov == nil {
		return
	}
	if ov.PartyName != "" {
		p.Name = ov.PartyName
	}
	if ov.Address != "" {
		// The override is the whole address.
		p.Address, p.City, p.State, p.Pincode = ov.Address, "", "", ""
	}
	if ov.GSTIN != "" {
		p.GSTIN = ov.GSTIN
	}
}

func overrideRecipient(ov *models.PartyStatementRunOverride, channel string) string {
	if ov == nil || ov.Channel != channel {
		return ""
	}
	return ov.Recipient
}

func overridePeriod(ov *models.PartyStatementRunOverride, from, to string) (string, string) {
	if ov != nil && ov.FromDate != "" && ov.ToDate != "" {
		return ov.FromDate, ov.ToDate
	}
	return from, to
}

// statementRun is a schedule's upcoming run, resolved.
type statementRun struct {
	Schedule  models.PartyStatementSchedule
	At        time.Time
	Key       string
	From, To  string
	Overrides map[uuid.UUID]*models.PartyStatementRunOverride
}

func resolveUpcomingStatementRun(s models.PartyStatementSchedule) (*statementRun, error) {
	at := upcomingStatementRun(s, time.Now())
	if at == nil {
		return nil, errors.New("this schedule has no upcoming run. Edit it to pick a new date")
	}
	loc, _ := ConfiguredLocationForUser(s.UserID)
	from, to, err := resolveStatementPeriod(s.Period, s.PeriodDays, at.In(loc), s.FromDate, s.ToDate)
	if err != nil {
		return nil, err
	}
	run := &statementRun{Schedule: s, At: *at, Key: statementRunKey(*at), From: from, To: to}
	if run.Overrides, err = loadStatementRunOverrides(s.ID, run.Key); err != nil {
		return nil, errors.New("failed to load overrides")
	}
	return run, nil
}

// loadOwnStatementRun loads the schedule in the URL and its upcoming run. A
// run_key the caller was looking at must still be the upcoming one.
func loadOwnStatementRun(c *gin.Context, seenKey string) (*statementRun, bool) {
	s, ok := loadOwnSchedule(c)
	if !ok {
		return nil, false
	}
	run, err := resolveUpcomingStatementRun(*s)
	if err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return nil, false
	}
	if seenKey != "" && seenKey != run.Key {
		c.JSON(http.StatusConflict, gin.H{"error": "This run has already started or the schedule changed. Refresh to see the next run."})
		return nil, false
	}
	return run, true
}

// isRunRecipient reports whether the party is among the run's recipients.
func (run *statementRun) isRunRecipient(partyID uuid.UUID) bool {
	var n int64
	scheduleRecipientQuery(run.Schedule).Where("id = ?", partyID).Count(&n)
	return n > 0
}

type statementRunParty struct {
	PartyID   uuid.UUID `json:"party_id"`
	Name      string    `json:"name"`
	PartyType string    `json:"party_type"`
	Phone     string    `json:"phone"`
	Address   string    `json:"address"`
	GSTIN     string    `json:"gstin"`
	// Contact is the party's own number / chat ID on the schedule's channel;
	// Recipient is where this run will actually send ("" = nowhere).
	Contact        string  `json:"contact"`
	Recipient      string  `json:"recipient"`
	FromDate       string  `json:"from_date"`
	ToDate         string  `json:"to_date"`
	OpeningBalance float64 `json:"opening_balance"`
	ClosingBalance float64 `json:"closing_balance"`
	// Status: will_send, excluded, skipped, zero_balance, no_contact.
	Status   string                            `json:"status"`
	Override *models.PartyStatementRunOverride `json:"override"`
}

// GetPartyStatementSchedulePreview lists the parties of the schedule's next
// run with their figures as of now and whether each will be sent.
func GetPartyStatementSchedulePreview(c *gin.Context) {
	run, ok := loadOwnStatementRun(c, "")
	if !ok {
		return
	}
	s := run.Schedule
	ids, err := scheduleRecipients(s)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load parties"})
		return
	}
	wa, _ := loadWhatsAppInvoiceSettings(s.UserID)
	excluded := excludedStatementParties(s.UserID)
	rows := make([]statementRunParty, 0, len(ids))
	counts := map[string]int{}

	for start := 0; start < len(ids); start += statementPreviewChunkSize {
		chunk := ids[start:min(start+statementPreviewChunkSize, len(ids))]
		var parties []models.Party
		if err := utils.DB.Where("user_id = ? AND id IN ?", s.UserID, chunk).Order("name ASC").Find(&parties).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load parties"})
			return
		}
		docs, err := loadPartyLedgerRowsBatch(s.UserID, chunk, time.Now())
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load balances"})
			return
		}
		for _, p := range parties {
			ov := run.Overrides[p.ID]
			from, to := overridePeriod(ov, run.From, run.To)
			opening, inRange := splitPartyLedgerRows(p, docs[p.ID], from, to)
			closing := opening
			for _, r := range inRange {
				closing += r.Debit - r.Credit
			}
			row := statementRunParty{
				PartyID: p.ID, Name: p.Name, PartyType: p.PartyType, Phone: p.Phone, GSTIN: p.GSTIN,
				Address:  joinNonEmpty(", ", p.Address, p.City, joinNonEmpty(" - ", p.State, p.Pincode)),
				FromDate: from, ToDate: to,
				OpeningBalance: roundMoney(opening), ClosingBalance: roundMoney(closing),
				Override: ov,
			}
			custom := overrideRecipient(ov, s.Channel)
			if s.Channel == partyStatementChannelTelegram {
				row.Contact = strings.TrimSpace(p.TelegramChatID)
				row.Recipient = row.Contact
				if custom != "" {
					row.Recipient = custom
				}
			} else {
				row.Contact = p.Phone
				raw := p.Phone
				if custom != "" {
					raw = custom
				}
				row.Recipient = normalizeWhatsAppNumber(raw, wa.CountryCode)
			}
			// Same order the run itself decides in.
			switch {
			case excluded[p.ID]:
				row.Status = "excluded"
			case ov != nil && ov.Skip:
				row.Status = "skipped"
			case !s.IncludeZeroBalance && math.Abs(closing) < 0.005:
				row.Status = "zero_balance"
			case row.Recipient == "":
				row.Status = "no_contact"
			default:
				row.Status = "will_send"
			}
			counts[row.Status]++
			rows = append(rows, row)
		}
	}
	c.JSON(http.StatusOK, gin.H{
		"run_key": run.Key, "run_at": run.At, "is_enabled": s.IsEnabled,
		"channel": s.Channel, "channel_error": partyStatementChannelReadyError(s.UserID, s.Channel),
		"from_date": run.From, "to_date": run.To,
		"parties": rows, "counts": counts,
	})
}

type statementOverrideInput struct {
	RunKey    string `json:"run_key"`
	Skip      bool   `json:"skip"`
	Recipient string `json:"recipient"`
	PartyName string `json:"party_name"`
	Address   string `json:"address"`
	GSTIN     string `json:"gstin"`
	FromDate  string `json:"from_date"`
	ToDate    string `json:"to_date"`
}

func (in *statementOverrideInput) clean(userID uuid.UUID, channel string) error {
	for _, f := range []struct {
		v     *string
		label string
		max   int
	}{
		{&in.Recipient, "Recipient", 30}, {&in.PartyName, "Name", 200}, {&in.Address, "Address", 500},
		{&in.GSTIN, "GSTIN", 20}, {&in.FromDate, "From date", 10}, {&in.ToDate, "To date", 10},
	} {
		*f.v = strings.Join(strings.Fields(*f.v), " ")
		if len([]rune(*f.v)) > f.max {
			return fmt.Errorf("%s must be at most %d characters", f.label, f.max)
		}
	}
	if in.FromDate != "" || in.ToDate != "" {
		if _, _, err := parseStatementRange(in.FromDate, in.ToDate); err != nil {
			return err
		}
	}
	if in.Recipient != "" {
		if channel == partyStatementChannelTelegram {
			if !telegramChatIDPattern.MatchString(in.Recipient) {
				return errors.New("Telegram chat ID must be a number")
			}
		} else {
			wa, _ := loadWhatsAppInvoiceSettings(userID)
			if normalizeWhatsAppNumber(in.Recipient, wa.CountryCode) == "" {
				return errors.New("enter a valid mobile number (10 digits, or with country code)")
			}
		}
	}
	return nil
}

func (in statementOverrideInput) empty() bool {
	return !in.Skip && in.Recipient == "" && in.PartyName == "" && in.Address == "" &&
		in.GSTIN == "" && in.FromDate == "" && in.ToDate == ""
}

// SavePartyStatementOverride sets one party's overrides for the next run.
// Sending nothing to override removes them.
func SavePartyStatementOverride(c *gin.Context) {
	partyID, err := uuid.Parse(c.Param("pid"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid party id"})
		return
	}
	var in statementOverrideInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if in.RunKey == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "run_key is required"})
		return
	}
	run, ok := loadOwnStatementRun(c, in.RunKey)
	if !ok {
		return
	}
	s := run.Schedule
	if !run.isRunRecipient(partyID) {
		c.JSON(http.StatusNotFound, gin.H{"error": "This party is not part of the schedule's next run"})
		return
	}
	if err := in.clean(s.UserID, s.Channel); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	row := models.PartyStatementRunOverride{
		ID: uuid.New(), UserID: s.UserID, ScheduleID: s.ID, RunKey: run.Key, PartyID: partyID,
		Skip: in.Skip, Channel: s.Channel, Recipient: in.Recipient, PartyName: in.PartyName,
		Address: in.Address, GSTIN: in.GSTIN, FromDate: in.FromDate, ToDate: in.ToDate,
	}
	err = utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("schedule_id = ? AND run_key = ? AND party_id = ?", s.ID, run.Key, partyID).
			Delete(&models.PartyStatementRunOverride{}).Error; err != nil {
			return err
		}
		if in.empty() {
			return nil
		}
		return tx.Create(&row).Error
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save changes"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Saved for the next run"})
}

// renderRunStatement renders a party's statement as the run would send it.
func (run *statementRun) renderRunStatement(partyID uuid.UUID) ([]byte, string, error) {
	pdf, ledger, err := renderPartyStatementPDFWith(run.Schedule.UserID, partyID, run.From, run.To, run.Overrides[partyID])
	if err != nil {
		return nil, "", err
	}
	return pdf, partyStatementPDFFilename(ledger.Party.Name, ledger.FromDate, ledger.ToDate), nil
}

// GetPartyStatementSchedulePDF is one party's statement for the next run.
func GetPartyStatementSchedulePDF(c *gin.Context) {
	partyID, err := uuid.Parse(c.Param("pid"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid party id"})
		return
	}
	run, ok := loadOwnStatementRun(c, c.Query("run_key"))
	if !ok {
		return
	}
	pdf, name, err := run.renderRunStatement(partyID)
	if err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": err.Error()})
		return
	}
	c.Header("Content-Disposition", fmt.Sprintf("inline; filename=%q", name))
	c.Data(http.StatusOK, "application/pdf", pdf)
}

// DownloadPartyStatementScheduleZip is the selected parties' statements for
// the next run, as a ZIP of PDFs.
func DownloadPartyStatementScheduleZip(c *gin.Context) {
	var in struct {
		RunKey   string      `json:"run_key"`
		PartyIDs []uuid.UUID `json:"party_ids"`
	}
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if len(in.PartyIDs) == 0 || len(in.PartyIDs) > maxStatementZipParties {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Select 1 to %d parties to download", maxStatementZipParties)})
		return
	}
	run, ok := loadOwnStatementRun(c, in.RunKey)
	if !ok {
		return
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	used := map[string]int{}
	for _, id := range in.PartyIDs {
		pdf, name, err := run.renderRunStatement(id)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to generate a statement: " + err.Error()})
			return
		}
		// Parties can share a name.
		used[name]++
		if n := used[name]; n > 1 {
			name = fmt.Sprintf("%s_%d.pdf", strings.TrimSuffix(name, ".pdf"), n)
		}
		w, err := zw.Create(name)
		if err == nil {
			_, err = w.Write(pdf)
		}
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to build the ZIP"})
			return
		}
	}
	if err := zw.Close(); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to build the ZIP"})
		return
	}
	c.Header("Content-Disposition", `attachment; filename="Statements.zip"`)
	c.Data(http.StatusOK, "application/zip", buf.Bytes())
}

// moveStatementRunOverrides keeps the next run's overrides when an edit moves
// that run to a different time.
func moveStatementRunOverrides(tx *gorm.DB, scheduleID uuid.UUID, fromKey, toKey string) error {
	if fromKey == "" || toKey == "" || fromKey == toKey {
		return nil
	}
	return tx.Model(&models.PartyStatementRunOverride{}).
		Where("schedule_id = ? AND run_key = ?", scheduleID, fromKey).Update("run_key", toKey).Error
}
