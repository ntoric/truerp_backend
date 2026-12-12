package controllers

import (
	"fmt"
	"net/http"
	"sort"
	"strings"
	"testing"
	"time"
	"truerp/models"

	"github.com/google/uuid"
	"gorm.io/gorm"
)

// seedGroupCustomers creates n customers C01..Cnn with distinct mobiles.
func seedGroupCustomers(t *testing.T, db *gorm.DB, store uuid.UUID, n int) []models.Party {
	t.Helper()
	out := make([]models.Party, n)
	for i := range out {
		out[i] = models.Party{ID: uuid.New(), UserID: store, Name: fmt.Sprintf("C%02d", i+1), PartyType: "customer",
			Phone: fmt.Sprintf("90000000%02d", i+1), IsActive: true}
		if err := db.Create(&out[i]).Error; err != nil {
			t.Fatal(err)
		}
	}
	return out
}

func smsRecipients(sms *[]sentRecord) []string {
	var out []string
	for _, s := range *sms {
		out = append(out, s.To)
	}
	sort.Strings(out)
	return out
}

func phonesOf(parties ...models.Party) []string {
	var out []string
	for _, p := range parties {
		out = append(out, "91"+p.Phone)
	}
	sort.Strings(out)
	return out
}

type groupState struct {
	batches     []map[string]interface{}
	alwaysID    string
	assignments map[string]interface{}
	unassigned  float64
}

func listGroups(t *testing.T, store uuid.UUID) groupState {
	t.Helper()
	code, out := callMarketing(t, ListMarketingAudienceGroups, http.MethodGet, store, "", nil)
	if code != http.StatusOK {
		t.Fatalf("list groups = %d %v", code, out)
	}
	var st groupState
	for _, g := range out["groups"].([]interface{}) {
		st.batches = append(st.batches, g.(map[string]interface{}))
	}
	st.alwaysID = out["always"].(map[string]interface{})["id"].(string)
	st.assignments = out["assignments"].(map[string]interface{})
	st.unassigned = out["unassigned_customers"].(float64)
	return st
}

func TestMarketingAudienceGroupsBatchesAndAlwaysInclude(t *testing.T) {
	db := setupMarketingTestDB(t)
	_, sms := stubMarketingTransports(t)
	store := uuid.New()
	connectAllMarketingChannels(t, db, store)
	cs := seedGroupCustomers(t, db, store, 6)
	db.Create(&models.Party{ID: uuid.New(), UserID: store, Name: "Vendor", PartyType: "vendor", Phone: "9100000001", IsActive: true})

	st := listGroups(t, store)
	if len(st.batches) != 0 || st.unassigned != 6 {
		t.Fatalf("initial = %+v", st)
	}

	// C01 is a VIP on the always-include list.
	vip := cs[0]
	code, out := callMarketing(t, AddMarketingAudienceMembers, http.MethodPost, store, st.alwaysID, map[string]interface{}{"party_ids": []uuid.UUID{vip.ID}})
	if code != 200 || out["added"].(float64) != 1 {
		t.Fatalf("add always = %d %v", code, out)
	}

	// Split the remaining customers into two batches; the VIP is left out.
	code, out = callMarketing(t, SplitMarketingAudience, http.MethodPost, store, "", map[string]interface{}{"count": 2})
	if code != http.StatusCreated || out["assigned"].(float64) != 5 {
		t.Fatalf("split = %d %v", code, out)
	}
	st = listGroups(t, store)
	if len(st.batches) != 2 || st.batches[0]["name"] != "Batch 1" || st.batches[0]["member_count"].(float64) != 3 || st.batches[1]["member_count"].(float64) != 2 || st.unassigned != 0 {
		t.Fatalf("after split = %+v", st)
	}
	b1, b2 := st.batches[0]["id"].(string), st.batches[1]["id"].(string)
	if st.assignments[vip.ID.String()] != st.alwaysID {
		t.Fatalf("vip moved into a batch: %v", st.assignments)
	}
	// Round robin by name: C02,C04,C06 → Batch 1; C03,C05 → Batch 2.
	for i, p := range cs[1:] {
		want := b1
		if i%2 == 1 {
			want = b2
		}
		if st.assignments[p.ID.String()] != want {
			t.Fatalf("%s in %v, want %s", p.Name, st.assignments[p.ID.String()], want)
		}
	}
	// Splitting again with the same prefix is refused.
	if code, _ := callMarketing(t, SplitMarketingAudience, http.MethodPost, store, "", map[string]interface{}{"count": 2}); code != http.StatusBadRequest {
		t.Fatalf("duplicate split = %d", code)
	}

	// A VIP can't be added to a batch (they'd be messaged twice).
	code, out = callMarketing(t, AddMarketingAudienceMembers, http.MethodPost, store, b1, map[string]interface{}{"party_ids": []uuid.UUID{vip.ID}})
	if code != 200 || out["skipped_always_include"].(float64) != 1 || out["added"].(float64) != 0 {
		t.Fatalf("vip to batch = %d %v", code, out)
	}

	// Campaign to Batch 1: its members plus the VIP, never Batch 2.
	input := map[string]interface{}{
		"name": "Promo A", "channels": []string{"sms"}, "message": "Sale",
		"audience_type": "groups", "audience_group_ids": []string{b1},
	}
	code, prev := callMarketing(t, PreviewMarketingAudience, http.MethodPost, store, "", input)
	if code != 200 || prev["total"].(float64) != 4 || prev["always_included"].(float64) != 1 {
		t.Fatalf("preview = %d %v", code, prev)
	}
	code, out = callMarketing(t, CreateMarketingCampaign, http.MethodPost, store, "", input)
	if code != http.StatusCreated {
		t.Fatalf("create = %d %v", code, out)
	}
	campID := uuid.MustParse(out["id"].(string))
	claimMarketingCampaign(campID, mktStatusDraft)
	runMarketingCampaign(campID)
	if got, want := smsRecipients(sms), phonesOf(vip, cs[1], cs[3], cs[5]); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("batch 1 sms = %v, want %v", got, want)
	}

	// skip_always_include leaves the VIP out.
	*sms = nil
	input["name"], input["audience_group_ids"], input["skip_always_include"] = "Promo B", []string{b2}, true
	_, out = callMarketing(t, CreateMarketingCampaign, http.MethodPost, store, "", input)
	campB := uuid.MustParse(out["id"].(string))
	claimMarketingCampaign(campB, mktStatusDraft)
	runMarketingCampaign(campB)
	if got, want := smsRecipients(sms), phonesOf(cs[2], cs[4]); strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("batch 2 sms = %v, want %v", got, want)
	}

	// Always include applies to other audiences too, without duplicates.
	*sms = nil
	_, out = callMarketing(t, CreateMarketingCampaign, http.MethodPost, store, "", map[string]interface{}{
		"name": "Vendors", "channels": []string{"sms"}, "message": "Hi", "audience_type": "all_vendors",
	})
	campV := uuid.MustParse(out["id"].(string))
	claimMarketingCampaign(campV, mktStatusDraft)
	runMarketingCampaign(campV)
	if got := smsRecipients(sms); strings.Join(got, ",") != "919000000001,919100000001" {
		t.Fatalf("vendors + vip sms = %v", got)
	}

	// Moving between batches, and onto the always-include list.
	code, out = callMarketing(t, AddMarketingAudienceMembers, http.MethodPost, store, b2, map[string]interface{}{"party_ids": []uuid.UUID{cs[1].ID}})
	if code != 200 || out["moved"].(float64) != 1 {
		t.Fatalf("move = %d %v", code, out)
	}
	code, out = callMarketing(t, AddMarketingAudienceMembers, http.MethodPost, store, st.alwaysID, map[string]interface{}{"party_ids": []uuid.UUID{cs[2].ID}})
	if code != 200 || out["moved"].(float64) != 1 {
		t.Fatalf("to always = %d %v", code, out)
	}
	st = listGroups(t, store)
	if st.assignments[cs[1].ID.String()] != b2 || st.assignments[cs[2].ID.String()] != st.alwaysID {
		t.Fatalf("assignments = %v", st.assignments)
	}

	// A customer added later is unassigned until distributed to the smaller batch.
	late := models.Party{ID: uuid.New(), UserID: store, Name: "Late", PartyType: "customer", Phone: "9000000099", IsActive: true}
	db.Create(&late)
	st = listGroups(t, store)
	if st.unassigned != 1 {
		t.Fatalf("unassigned = %v", st.unassigned)
	}
	// Batch 1: C04,C06 (2). Batch 2: C02,C05 (2) → tie goes to Batch 1.
	code, out = callMarketing(t, DistributeMarketingAudience, http.MethodPost, store, "", map[string]interface{}{})
	if code != 200 || out["assigned"].(float64) != 1 {
		t.Fatalf("distribute = %d %v", code, out)
	}
	st = listGroups(t, store)
	if st.assignments[late.ID.String()] != b1 || st.unassigned != 0 {
		t.Fatalf("late in %v (unassigned %v)", st.assignments[late.ID.String()], st.unassigned)
	}

	// A group used by an unsent campaign can't be deleted; an unused one can.
	callMarketing(t, CreateMarketingCampaign, http.MethodPost, store, "", map[string]interface{}{
		"name": "Draft", "channels": []string{"sms"}, "message": "x", "audience_type": "groups", "audience_group_ids": []string{b2},
	})
	if code, out := callMarketing(t, DeleteMarketingAudienceGroup, http.MethodDelete, store, b2, nil); code != http.StatusBadRequest || !strings.Contains(out["error"].(string), "Draft") {
		t.Fatalf("delete used = %d %v", code, out)
	}
	if code, _ := callMarketing(t, DeleteMarketingAudienceGroup, http.MethodDelete, store, st.alwaysID, nil); code != http.StatusBadRequest {
		t.Fatalf("delete always = %d", code)
	}
	if code, _ := callMarketing(t, DeleteMarketingAudienceGroup, http.MethodDelete, store, b1, nil); code != 200 {
		t.Fatalf("delete b1 = %d", code)
	}
	var n int64
	db.Model(&models.MarketingAudienceMember{}).Where("group_id = ?", b1).Count(&n)
	if n != 0 {
		t.Fatalf("members left after delete = %d", n)
	}

	// Another store can't target this store's groups.
	if code, _ := callMarketing(t, CreateMarketingCampaign, http.MethodPost, uuid.New(), "", map[string]interface{}{
		"name": "X", "channels": []string{"sms"}, "message": "x", "audience_type": "groups", "audience_group_ids": []string{b2},
	}); code != http.StatusBadRequest {
		t.Fatalf("cross-store group = %d", code)
	}
}

func TestMarketingDailySeriesRotatesBatches(t *testing.T) {
	db := setupMarketingTestDB(t)
	_, sms := stubMarketingTransports(t)
	store := uuid.New()
	connectAllMarketingChannels(t, db, store)
	cs := seedGroupCustomers(t, db, store, 4)

	callMarketing(t, SplitMarketingAudience, http.MethodPost, store, "", map[string]interface{}{"count": 2, "name_prefix": "Day"})
	st := listGroups(t, store)
	d1, d2 := st.batches[0]["id"].(string), st.batches[1]["id"].(string)

	code, out := callMarketing(t, CreateMarketingCampaign, http.MethodPost, store, "", map[string]interface{}{
		"name": "Daily deal", "channels": []string{"sms"}, "message": "Deal",
		"audience_type": "groups", "audience_group_ids": []string{d1, d2}, "rotate_groups": true,
		"recurrence": "daily", "scheduled_at": time.Now().Add(2 * time.Minute),
	})
	if code != http.StatusCreated || out["rotate_groups"] != true || out["recurrence"] != "daily" {
		t.Fatalf("create = %d %v", code, out)
	}
	seriesID := out["id"].(string)

	// Day 1 → C01,C03; day 2 → C02,C04; day 3 → C01,C03 again.
	want := [][]string{phonesOf(cs[0], cs[2]), phonesOf(cs[1], cs[3]), phonesOf(cs[0], cs[2])}
	names := []string{"Day 1", "Day 2", "Day 1"}
	for run := 0; run < 3; run++ {
		*sms = nil
		db.Model(&models.MarketingCampaign{}).Where("id = ?", seriesID).Update("scheduled_at", time.Now().Add(-time.Second))
		processDueMarketingCampaigns()
		if got := smsRecipients(sms); strings.Join(got, ",") != strings.Join(want[run], ",") {
			t.Fatalf("run %d sms = %v, want %v", run+1, got, want[run])
		}
	}
	var runs []models.MarketingCampaign
	db.Where("parent_id = ?", seriesID).Order("created_at ASC").Find(&runs)
	if len(runs) != 3 {
		t.Fatalf("runs = %d", len(runs))
	}
	for i, r := range runs {
		if !strings.HasSuffix(r.Name, "· "+names[i]) || r.RotateGroups {
			t.Fatalf("run %d = %q rotate=%v", i+1, r.Name, r.RotateGroups)
		}
	}
	var series models.MarketingCampaign
	db.First(&series, "id = ?", seriesID)
	if series.RotationIndex != 3 || series.Status != mktStatusScheduled {
		t.Fatalf("series rotation=%d status=%s", series.RotationIndex, series.Status)
	}

	// Rotation is dropped for one-time campaigns.
	_, out = callMarketing(t, CreateMarketingCampaign, http.MethodPost, store, "", map[string]interface{}{
		"name": "Once", "channels": []string{"sms"}, "message": "x",
		"audience_type": "groups", "audience_group_ids": []string{d1, d2}, "rotate_groups": true,
	})
	if out["rotate_groups"] != false {
		t.Fatalf("one-time rotate = %v", out["rotate_groups"])
	}
}

func TestMarketingAudienceBatchSizeAndFilledGroup(t *testing.T) {
	db := setupMarketingTestDB(t)
	store := uuid.New()
	cs := seedGroupCustomers(t, db, store, 7)

	// New batch filled with 2 parties: the first two alphabetically.
	code, out := callMarketing(t, CreateMarketingAudienceGroup, http.MethodPost, store, "", map[string]interface{}{"name": "VIP trial", "fill_count": 2})
	if code != http.StatusCreated || out["added"].(float64) != 2 {
		t.Fatalf("create filled = %d %v", code, out)
	}
	vipID := out["group"].(map[string]interface{})["id"].(string)
	st := listGroups(t, store)
	if st.assignments[cs[0].ID.String()] != vipID || st.assignments[cs[1].ID.String()] != vipID || st.unassigned != 5 {
		t.Fatalf("filled group = %+v", st)
	}

	// Remaining 5 in batches of 2: sizes 2, 2, 1, filled in order.
	code, out = callMarketing(t, SplitMarketingAudience, http.MethodPost, store, "", map[string]interface{}{"batch_size": 2})
	if code != http.StatusCreated || out["assigned"].(float64) != 5 || len(out["groups"].([]interface{})) != 3 {
		t.Fatalf("split by size = %d %v", code, out)
	}
	st = listGroups(t, store)
	var sizes []float64
	for _, g := range st.batches[1:] {
		sizes = append(sizes, g["member_count"].(float64))
	}
	if fmt.Sprint(sizes) != "[2 2 1]" {
		t.Fatalf("batch sizes = %v", sizes)
	}
	b1 := st.batches[1]["id"].(string)
	if st.assignments[cs[2].ID.String()] != b1 || st.assignments[cs[3].ID.String()] != b1 {
		t.Fatalf("batch 1 should hold C03, C04: %v", st.assignments)
	}

	// Nothing left to fill or split.
	if code, _ := callMarketing(t, CreateMarketingAudienceGroup, http.MethodPost, store, "", map[string]interface{}{"name": "Empty", "fill_count": 3}); code != http.StatusBadRequest {
		t.Fatalf("fill with none free = %d", code)
	}
	// More than 100 batches is refused.
	db.Exec("DELETE FROM marketing_audience_members")
	seedGroupCustomers(t, db, store, 100) // 107 customers in all
	if code, out := callMarketing(t, SplitMarketingAudience, http.MethodPost, store, "", map[string]interface{}{"batch_size": 1, "name_prefix": "One"}); code != http.StatusBadRequest || !strings.Contains(out["error"].(string), "107 parties") {
		t.Fatalf("split of 107 by 1 = %d %v", code, out)
	}
}
