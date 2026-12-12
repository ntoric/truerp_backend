package controllers

// Marketing → Audience groups: named batches of a store's parties that
// campaigns can target, plus the store's "always include" list.
//
//   - Batches don't overlap: a party is in at most one group (unique
//     (user_id, party_id) on marketing_audience_members). A store that sends a
//     promotion twice a week can split its customers into Batch A and Batch B
//     and send each campaign to one of them; a store that messages a different
//     batch every day can split them into 30 batches and run a daily repeating
//     campaign that rotates through them.
//   - The "always include" list (kind "always") holds parties that get every
//     campaign. Being a group itself, its parties can't also be in a batch, so
//     a batch campaign never messages them twice; adding a party to it takes
//     the party out of its batch.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

const (
	mktGroupKindBatch  = "batch"
	mktGroupKindAlways = "always"

	mktMaxSplitGroups = 100
)

// ---------------------------------------------------------------------------
// Helpers used by campaigns
// ---------------------------------------------------------------------------

func campaignGroupIDs(camp *models.MarketingCampaign) []uuid.UUID {
	var ids []uuid.UUID
	if strings.TrimSpace(camp.AudienceGroupIDs) != "" {
		_ = json.Unmarshal([]byte(camp.AudienceGroupIDs), &ids)
	}
	return ids
}

// validMarketingGroupIDs de-duplicates ids (keeping their order) and checks
// each is a batch group of the store.
func validMarketingGroupIDs(userID uuid.UUID, ids []uuid.UUID) ([]uuid.UUID, error) {
	seen := map[uuid.UUID]bool{}
	out := make([]uuid.UUID, 0, len(ids))
	for _, id := range ids {
		if id != uuid.Nil && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, errors.New("Pick at least one audience group")
	}
	var n int64
	utils.DB.Model(&models.MarketingAudienceGroup{}).
		Where("user_id = ? AND kind = ? AND id IN ?", userID, mktGroupKindBatch, out).Count(&n)
	if int(n) != len(out) {
		return nil, errors.New("One of the selected audience groups no longer exists")
	}
	return out, nil
}

// marketingAlwaysIncludeParties lists the active parties on the store's
// "always include" list.
func marketingAlwaysIncludeParties(userID uuid.UUID) ([]models.Party, error) {
	var parties []models.Party
	err := marketingActiveParties(userID).
		Where("id IN (?)", utils.DB.Table("marketing_audience_members AS m").
			Select("m.party_id").
			Joins("JOIN marketing_audience_groups AS g ON g.id = m.group_id").
			Where("m.user_id = ? AND g.kind = ?", userID, mktGroupKindAlways)).
		Order("name ASC").Find(&parties).Error
	return parties, err
}

// nextRotationGroup picks the group a rotating series' next run goes to and
// advances the series' rotation. Groups deleted since the series was saved are
// skipped. ok is false when the series doesn't rotate.
func nextRotationGroup(series *models.MarketingCampaign) (models.MarketingAudienceGroup, bool) {
	var none models.MarketingAudienceGroup
	if !series.RotateGroups || series.AudienceType != mktAudienceGroups {
		return none, false
	}
	ids := campaignGroupIDs(series)
	if len(ids) == 0 {
		return none, false
	}
	var groups []models.MarketingAudienceGroup
	utils.DB.Where("user_id = ? AND kind = ? AND id IN ?", series.UserID, mktGroupKindBatch, ids).Find(&groups)
	byID := map[uuid.UUID]models.MarketingAudienceGroup{}
	for _, g := range groups {
		byID[g.ID] = g
	}
	ordered := make([]models.MarketingAudienceGroup, 0, len(ids))
	for _, id := range ids {
		if g, ok := byID[id]; ok {
			ordered = append(ordered, g)
		}
	}
	if len(ordered) == 0 {
		return none, false
	}
	g := ordered[series.RotationIndex%len(ordered)]
	utils.DB.Model(&models.MarketingCampaign{}).Where("id = ?", series.ID).
		UpdateColumn("rotation_index", gorm.Expr("rotation_index + 1"))
	series.RotationIndex++
	return g, true
}

// ---------------------------------------------------------------------------
// Store helpers
// ---------------------------------------------------------------------------

// ensureAlwaysGroup returns the store's "always include" group, creating it
// on first use.
func ensureAlwaysGroup(userID uuid.UUID, storeID *uuid.UUID) (models.MarketingAudienceGroup, error) {
	var g models.MarketingAudienceGroup
	err := utils.DB.Where("user_id = ? AND kind = ?", userID, mktGroupKindAlways).Order("created_at ASC").First(&g).Error
	if err == nil {
		return g, nil
	}
	if !errors.Is(err, gorm.ErrRecordNotFound) {
		return g, err
	}
	g = models.MarketingAudienceGroup{
		ID: uuid.New(), UserID: userID, StoreID: storeID, Kind: mktGroupKindAlways,
		Name: "Always include", Description: "Added to every campaign; never part of a batch",
	}
	return g, utils.DB.Create(&g).Error
}

// marketingGroupCounts counts each group's active members.
func marketingGroupCounts(userID uuid.UUID) map[uuid.UUID]int {
	type row struct {
		GroupID uuid.UUID
		N       int
	}
	var rows []row
	utils.DB.Table("marketing_audience_members AS m").
		Select("m.group_id AS group_id, COUNT(*) AS n").
		Joins("JOIN parties AS p ON p.id = m.party_id AND p.deleted_at IS NULL AND (p.is_active = ? OR p.is_active IS NULL)", true).
		Where("m.user_id = ?", userID).
		Group("m.group_id").Scan(&rows)
	out := map[uuid.UUID]int{}
	for _, r := range rows {
		out[r.GroupID] = r.N
	}
	return out
}

func loadMarketingGroup(c *gin.Context) (models.MarketingAudienceGroup, bool) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var g models.MarketingAudienceGroup
	if err := utils.DB.Where("user_id = ? AND id = ?", userID, c.Param("id")).First(&g).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Audience group not found"})
		return g, false
	}
	return g, true
}

func groupNameTaken(userID uuid.UUID, name string, except uuid.UUID) bool {
	var n int64
	utils.DB.Model(&models.MarketingAudienceGroup{}).
		Where("user_id = ? AND LOWER(name) = ? AND id <> ?", userID, strings.ToLower(name), except).Count(&n)
	return n > 0
}

func nextGroupSortOrder(db *gorm.DB, userID uuid.UUID) int {
	var max struct{ M int }
	db.Model(&models.MarketingAudienceGroup{}).Select("COALESCE(MAX(sort_order), 0) AS m").
		Where("user_id = ?", userID).Scan(&max)
	return max.M + 1
}

// eligibleSplitParties are the active parties an auto-split or distribute
// may place: customers (or every party), optionally of one category, never
// on the "always include" list, and (unless includeAssigned) not yet in any
// group. Ordered by name.
func eligibleSplitParties(userID uuid.UUID, partyType, category string, includeAssigned bool) ([]models.Party, error) {
	q := marketingActiveParties(userID)
	if partyType != "all" {
		q = q.Where("party_type = ?", "customer")
	}
	if category != "" {
		q = q.Where("category = ?", category)
	}
	members := utils.DB.Table("marketing_audience_members AS m").Select("m.party_id").Where("m.user_id = ?", userID)
	if includeAssigned {
		members = members.Joins("JOIN marketing_audience_groups AS g ON g.id = m.group_id").
			Where("g.kind = ?", mktGroupKindAlways)
	}
	q = q.Where("id NOT IN (?)", members)
	var parties []models.Party
	err := q.Select("id", "name").Order("name ASC").Order("id ASC").Find(&parties).Error
	return parties, err
}

// assignMarketingMember puts a party in a group (moving it from any other).
// Returns "added", "moved" or "unchanged".
func assignMarketingMember(tx *gorm.DB, userID, groupID, partyID uuid.UUID) (string, error) {
	var m models.MarketingAudienceMember
	err := tx.Where("user_id = ? AND party_id = ?", userID, partyID).First(&m).Error
	switch {
	case err == nil && m.GroupID == groupID:
		return "unchanged", nil
	case err == nil:
		return "moved", tx.Model(&m).Update("group_id", groupID).Error
	case errors.Is(err, gorm.ErrRecordNotFound):
		return "added", tx.Create(&models.MarketingAudienceMember{
			ID: uuid.New(), UserID: userID, PartyID: partyID, GroupID: groupID, CreatedAt: time.Now(),
		}).Error
	default:
		return "", err
	}
}

// ---------------------------------------------------------------------------
// HTTP handlers
// ---------------------------------------------------------------------------

// ListMarketingAudienceGroups returns the store's batches, its "always
// include" group, which group each party is in, and how many customers are
// in no group yet (e.g. added after the last split).
func ListMarketingAudienceGroups(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var storeID *uuid.UUID
	if id, ok := currentStoreID(c); ok {
		storeID = &id
	}
	always, err := ensureAlwaysGroup(userID, storeID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load audience groups"})
		return
	}
	groups := make([]models.MarketingAudienceGroup, 0)
	if err := utils.DB.Where("user_id = ? AND kind = ?", userID, mktGroupKindBatch).
		Order("sort_order ASC").Order("created_at ASC").Find(&groups).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load audience groups"})
		return
	}
	counts := marketingGroupCounts(userID)
	for i := range groups {
		groups[i].MemberCount = counts[groups[i].ID]
	}
	always.MemberCount = counts[always.ID]

	type assignment struct {
		PartyID uuid.UUID
		GroupID uuid.UUID
	}
	var rows []assignment
	utils.DB.Model(&models.MarketingAudienceMember{}).Select("party_id", "group_id").Where("user_id = ?", userID).Scan(&rows)
	assignments := make(map[string]string, len(rows))
	for _, r := range rows {
		assignments[r.PartyID.String()] = r.GroupID.String()
	}

	var unassigned int64
	marketingActiveParties(userID).Where("party_type = ?", "customer").
		Where("id NOT IN (?)", utils.DB.Model(&models.MarketingAudienceMember{}).Select("party_id").Where("user_id = ?", userID)).
		Count(&unassigned)

	c.JSON(http.StatusOK, gin.H{
		"groups": groups, "always": always, "assignments": assignments, "unassigned_customers": unassigned,
	})
}

type marketingGroupInput struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// FillCount (create only) fills the new batch with up to this many
	// parties that are in no group yet (alphabetically), of PartyType
	// (customer by default, or all) and Category when set.
	FillCount int    `json:"fill_count"`
	PartyType string `json:"party_type"`
	Category  string `json:"category"`
}

func CreateMarketingAudienceGroup(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var in marketingGroupInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Group name is required"})
		return
	}
	if groupNameTaken(userID, name, uuid.Nil) {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("A group named %q already exists", name)})
		return
	}
	if in.FillCount < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Number of parties can't be negative"})
		return
	}
	var fill []models.Party
	if in.FillCount > 0 {
		var err error
		fill, err = eligibleSplitParties(userID, in.PartyType, strings.TrimSpace(in.Category), false)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load parties"})
			return
		}
		if len(fill) == 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "No parties to add: every matching party is already in a group or on the always-include list"})
			return
		}
		if len(fill) > in.FillCount {
			fill = fill[:in.FillCount]
		}
	}
	g := models.MarketingAudienceGroup{
		ID: uuid.New(), UserID: userID, Kind: mktGroupKindBatch, Name: name,
		Description: strings.TrimSpace(in.Description), SortOrder: nextGroupSortOrder(utils.DB, userID),
	}
	if id, ok := currentStoreID(c); ok {
		g.StoreID = &id
	}
	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&g).Error; err != nil {
			return err
		}
		for _, p := range fill {
			if _, err := assignMarketingMember(tx, userID, g.ID, p.ID); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save group"})
		return
	}
	g.MemberCount = len(fill)
	// requested vs. added: fewer are added when fewer parties are free.
	c.JSON(http.StatusCreated, gin.H{"group": g, "requested": in.FillCount, "added": len(fill)})
}

func UpdateMarketingAudienceGroup(c *gin.Context) {
	g, ok := loadMarketingGroup(c)
	if !ok {
		return
	}
	var in marketingGroupInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Group name is required"})
		return
	}
	if groupNameTaken(g.UserID, name, g.ID) {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("A group named %q already exists", name)})
		return
	}
	g.Name, g.Description = name, strings.TrimSpace(in.Description)
	if err := utils.DB.Model(&g).Updates(map[string]interface{}{"name": g.Name, "description": g.Description}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to save group"})
		return
	}
	g.MemberCount = marketingGroupCounts(g.UserID)[g.ID]
	c.JSON(http.StatusOK, g)
}

// campaignsUsingGroup lists draft / scheduled campaigns that target a group.
func campaignsUsingGroup(userID, groupID uuid.UUID) []string {
	var camps []models.MarketingCampaign
	utils.DB.Select("id", "name", "audience_group_ids").
		Where("user_id = ? AND audience_type = ? AND status IN ? AND audience_group_ids LIKE ?",
			userID, mktAudienceGroups, []string{mktStatusDraft, mktStatusScheduled}, "%"+groupID.String()+"%").
		Find(&camps)
	names := make([]string, 0, len(camps))
	for i := range camps {
		for _, id := range campaignGroupIDs(&camps[i]) {
			if id == groupID {
				names = append(names, camps[i].Name)
				break
			}
		}
	}
	return names
}

// DeleteMarketingAudienceGroup deletes a batch (its parties become
// unassigned). Refused while a draft or scheduled campaign targets it.
func DeleteMarketingAudienceGroup(c *gin.Context) {
	g, ok := loadMarketingGroup(c)
	if !ok {
		return
	}
	if g.Kind == mktGroupKindAlways {
		c.JSON(http.StatusBadRequest, gin.H{"error": "The always-include list can't be deleted; remove its parties instead"})
		return
	}
	if names := campaignsUsingGroup(g.UserID, g.ID); len(names) > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Used by campaigns that haven't been sent: " + strings.Join(names, ", ") + ". Change their audience first."})
		return
	}
	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Where("user_id = ? AND group_id = ?", g.UserID, g.ID).Delete(&models.MarketingAudienceMember{}).Error; err != nil {
			return err
		}
		return tx.Delete(&g).Error
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete group"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"message": "Group deleted"})
}

type marketingMembersInput struct {
	PartyIDs []uuid.UUID `json:"party_ids"`
}

// AddMarketingAudienceMembers adds parties to a group. A party already in
// another batch is moved (groups don't overlap). Adding to the always-include
// list takes the party out of its batch; a party on the always-include list
// is not added to a batch (it already gets every campaign).
func AddMarketingAudienceMembers(c *gin.Context) {
	g, ok := loadMarketingGroup(c)
	if !ok {
		return
	}
	var in marketingMembersInput
	if err := c.ShouldBindJSON(&in); err != nil || len(in.PartyIDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Pick at least one party"})
		return
	}
	var valid []uuid.UUID
	utils.DB.Model(&models.Party{}).Where("user_id = ? AND id IN ?", g.UserID, in.PartyIDs).Pluck("id", &valid)

	var alwaysIDs map[uuid.UUID]bool
	if g.Kind == mktGroupKindBatch {
		alwaysIDs = map[uuid.UUID]bool{}
		var ids []uuid.UUID
		utils.DB.Table("marketing_audience_members AS m").Select("m.party_id").
			Joins("JOIN marketing_audience_groups AS gr ON gr.id = m.group_id").
			Where("m.user_id = ? AND gr.kind = ? AND m.party_id IN ?", g.UserID, mktGroupKindAlways, valid).
			Pluck("m.party_id", &ids)
		for _, id := range ids {
			alwaysIDs[id] = true
		}
	}

	added, moved, skipped := 0, 0, 0
	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		for _, pid := range valid {
			if alwaysIDs[pid] {
				skipped++
				continue
			}
			res, err := assignMarketingMember(tx, g.UserID, g.ID, pid)
			if err != nil {
				return err
			}
			switch res {
			case "added":
				added++
			case "moved":
				moved++
			}
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to add parties"})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"added": added, "moved": moved, "skipped_always_include": skipped,
		"member_count": marketingGroupCounts(g.UserID)[g.ID],
	})
}

// RemoveMarketingAudienceMembers takes parties out of a group.
func RemoveMarketingAudienceMembers(c *gin.Context) {
	g, ok := loadMarketingGroup(c)
	if !ok {
		return
	}
	var in marketingMembersInput
	if err := c.ShouldBindJSON(&in); err != nil || len(in.PartyIDs) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Pick at least one party"})
		return
	}
	res := utils.DB.Where("user_id = ? AND group_id = ? AND party_id IN ?", g.UserID, g.ID, in.PartyIDs).
		Delete(&models.MarketingAudienceMember{})
	if res.Error != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to remove parties"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"removed": res.RowsAffected, "member_count": marketingGroupCounts(g.UserID)[g.ID]})
}

type marketingSplitInput struct {
	// Count is the number of batches to create (2–100); parties are spread
	// evenly. Ignored when BatchSize is set.
	Count int `json:"count"`
	// BatchSize puts this many parties in each batch (the last one gets the
	// rest), creating as many batches as needed.
	BatchSize int `json:"batch_size"`
	// NamePrefix names them "<prefix> 1", "<prefix> 2"… (default "Batch").
	NamePrefix string `json:"name_prefix"`
	// PartyType: customer (default) or all.
	PartyType string `json:"party_type"`
	Category  string `json:"category"`
	// IncludeAssigned also moves parties already in another batch into the
	// new ones (a fresh split); otherwise only parties in no group are used.
	IncludeAssigned bool `json:"include_assigned"`
}

// SplitMarketingAudience creates new batches from the eligible parties
// (alphabetically): Count batches filled round robin, or batches of BatchSize
// parties each. Parties on the always-include list are never placed in a batch.
func SplitMarketingAudience(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var in marketingSplitInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	if in.BatchSize < 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Parties per batch must be at least 1"})
		return
	}
	if in.BatchSize == 0 && (in.Count < 2 || in.Count > mktMaxSplitGroups) {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Number of batches must be between 2 and %d", mktMaxSplitGroups)})
		return
	}
	parties, err := eligibleSplitParties(userID, in.PartyType, strings.TrimSpace(in.Category), in.IncludeAssigned)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load parties"})
		return
	}
	if len(parties) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No parties to split: every matching party is already in a group or on the always-include list"})
		return
	}
	// batchOf gives the batch index of the i-th party.
	batchOf := func(i int) int { return i % in.Count }
	if in.BatchSize > 0 {
		in.Count = (len(parties) + in.BatchSize - 1) / in.BatchSize
		if in.Count > mktMaxSplitGroups {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("%d parties in batches of %d makes %d batches; the limit is %d. Use bigger batches.",
				len(parties), in.BatchSize, in.Count, mktMaxSplitGroups)})
			return
		}
		size := in.BatchSize
		batchOf = func(i int) int { return i / size }
	} else if len(parties) < in.Count {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Only %d parties to split; pick %d batches or fewer", len(parties), len(parties))})
		return
	}
	prefix := strings.TrimSpace(in.NamePrefix)
	if prefix == "" {
		prefix = "Batch"
	}
	names := make([]string, in.Count)
	for i := range names {
		names[i] = fmt.Sprintf("%s %d", prefix, i+1)
		if groupNameTaken(userID, names[i], uuid.Nil) {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("A group named %q already exists; use another name prefix", names[i])})
			return
		}
	}
	var storeID *uuid.UUID
	if id, ok := currentStoreID(c); ok {
		storeID = &id
	}
	groups := make([]models.MarketingAudienceGroup, in.Count)
	err = utils.DB.Transaction(func(tx *gorm.DB) error {
		order := nextGroupSortOrder(tx, userID)
		for i := range groups {
			groups[i] = models.MarketingAudienceGroup{
				ID: uuid.New(), UserID: userID, StoreID: storeID, Kind: mktGroupKindBatch,
				Name: names[i], SortOrder: order + i,
			}
			if err := tx.Create(&groups[i]).Error; err != nil {
				return err
			}
		}
		for i, p := range parties {
			g := &groups[batchOf(i)]
			if _, err := assignMarketingMember(tx, userID, g.ID, p.ID); err != nil {
				return err
			}
			g.MemberCount++
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to split the audience"})
		return
	}
	c.JSON(http.StatusCreated, gin.H{"groups": groups, "assigned": len(parties)})
}

type marketingDistributeInput struct {
	// GroupIDs to fill (default: every batch).
	GroupIDs  []uuid.UUID `json:"group_ids"`
	PartyType string      `json:"party_type"`
	Category  string      `json:"category"`
}

// DistributeMarketingAudience places parties that are in no group yet (e.g.
// customers added since the last split) into the smallest batches, keeping
// the batches even.
func DistributeMarketingAudience(c *gin.Context) {
	userID := c.MustGet("user_id").(uuid.UUID)
	var in marketingDistributeInput
	if err := c.ShouldBindJSON(&in); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid request"})
		return
	}
	q := utils.DB.Where("user_id = ? AND kind = ?", userID, mktGroupKindBatch)
	if len(in.GroupIDs) > 0 {
		q = q.Where("id IN ?", in.GroupIDs)
	}
	var groups []models.MarketingAudienceGroup
	q.Order("sort_order ASC").Order("created_at ASC").Find(&groups)
	if len(groups) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Create a batch first"})
		return
	}
	parties, err := eligibleSplitParties(userID, in.PartyType, strings.TrimSpace(in.Category), false)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load parties"})
		return
	}
	counts := marketingGroupCounts(userID)
	for i := range groups {
		groups[i].MemberCount = counts[groups[i].ID]
	}
	err = utils.DB.Transaction(func(tx *gorm.DB) error {
		for _, p := range parties {
			// Smallest batch first; ties go to the earlier batch.
			sort.SliceStable(groups, func(a, b int) bool { return groups[a].MemberCount < groups[b].MemberCount })
			if _, err := assignMarketingMember(tx, userID, groups[0].ID, p.ID); err != nil {
				return err
			}
			groups[0].MemberCount++
		}
		return nil
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to assign parties"})
		return
	}
	c.JSON(http.StatusOK, gin.H{"assigned": len(parties)})
}
