package controllers

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

// Staff chat access: owners, managers and staff use TruERP from WhatsApp or
// Telegram through an agent platform (Goosebot + the TruERP MCP server).
//
// A phone number alone is never enough to act as a staff member. Instead:
//
//  1. The staff member, logged in to TruERP, creates a one-time link code
//     (POST /api/v1/chat-access/codes) and picks what the chat may do:
//     read, write (read + create/change) or admin (super admins only).
//  2. They send the code to the bot. The agent, authenticated with an OAuth
//     client whose only scope is "staff_chat", redeems it together with the
//     chat's channel-verified identity (POST /api/v1/oauth/staff-link).
//     That proves both who owns the account and who owns the chat.
//  3. For each conversation the agent exchanges its token plus the verified
//     identity for a 15-minute token for that user (POST
//     /api/v1/oauth/staff-token). The token carries the user's current role
//     and store, so every existing permission check applies, capped at the
//     access level they chose. Deactivating the user, removing them from the
//     store or deleting the link stops access within 15 minutes.
//
// Stores can turn chat access off in Developer Settings → Pages & Menus. Then
// no codes or tokens are issued for the store; links are kept, so chats work
// again when it is turned back on.
//
// A staff_chat token by itself can't call any staff endpoint.

const (
	chatAccessPageKey = "/settings/chat-access"
	chatAccessOffText = "Chat access is turned off for this store. Ask your administrator to enable it."

	staffChatScope    = "staff_chat"
	staffChatTokenTTL = 15 * time.Minute
	staffLinkCodeTTL  = 10 * time.Minute
	// No 0/O, 1/I/L: codes are typed on phones.
	staffLinkAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"
)

var staffChatAccessScope = map[string]string{"read": "read", "write": "read write", "admin": "admin"}

func hashLinkCode(code string) string {
	norm := strings.ToUpper(strings.NewReplacer("-", "", " ", "").Replace(strings.TrimSpace(code)))
	sum := sha256.Sum256([]byte("staff-chat-link:" + norm))
	return hex.EncodeToString(sum[:])
}

func newLinkCode() (string, error) {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	out := make([]byte, 0, 9)
	for i, x := range b {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, staffLinkAlphabet[int(x)%len(staffLinkAlphabet)])
	}
	return string(out), nil
}

// ---------------------------------------------------------------------------
// Logged-in users: link codes and their links
// ---------------------------------------------------------------------------

// CreateStaffChatLinkCode issues a one-time code (10 minutes) the current user
// sends to the bot to link their chat. Only first-party sessions may do this,
// so a chat or other OAuth connection can't mint further links.
//
//	POST /api/v1/chat-access/codes  {"access": "read" | "write" | "admin"}
func CreateStaffChatLinkCode(c *gin.Context) {
	if c.GetString("oauth_scope") != "" {
		c.JSON(http.StatusForbidden, gin.H{"error": "Create chat link codes from the TruERP app, not from an API connection"})
		return
	}
	var input struct {
		Access string `json:"access"`
	}
	_ = c.ShouldBindJSON(&input)
	access := strings.ToLower(strings.TrimSpace(input.Access))
	if access == "" {
		access = "read"
	}
	if _, ok := staffChatAccessScope[access]; !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "access must be read, write or admin"})
		return
	}
	if access == "admin" && !utils.IsSuperAdminRole(c.GetString("role")) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Only owners and super admins can link a chat with admin access"})
		return
	}
	storeID, ok := currentStoreID(c)
	if !ok {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Select a store first"})
		return
	}
	if !pageFeatureEnabledForStore(&storeID, chatAccessPageKey) {
		c.JSON(http.StatusForbidden, gin.H{"error": chatAccessOffText})
		return
	}
	userID := actorUserID(c)
	code, err := newLinkCode()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not create a code"})
		return
	}
	expires := time.Now().Add(staffLinkCodeTTL)
	err = utils.DB.Transaction(func(tx *gorm.DB) error {
		// One open code per user; a new one replaces the old.
		if err := tx.Where("user_id = ? AND used_at IS NULL", userID).Delete(&models.StaffChatLinkCode{}).Error; err != nil {
			return err
		}
		return tx.Create(&models.StaffChatLinkCode{CodeHash: hashLinkCode(code), UserID: userID, StoreID: storeID, Access: access, ExpiresAt: expires}).Error
	})
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not save the code"})
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, gin.H{
		"code":         code,
		"access":       access,
		"expires_at":   expires,
		"expires_in":   int(staffLinkCodeTTL.Seconds()),
		"instructions": "Send \"link " + code + "\" to the business's WhatsApp or Telegram assistant within 10 minutes.",
	})
}

type staffChatLinkView struct {
	models.StaffChatLink
	UserName  string `json:"user_name"`
	UserEmail string `json:"user_email"`
	UserRole  string `json:"user_role"`
}

// ListStaffChatLinks lists the current user's linked chats. Owners and super
// admins can pass ?all=true to see every link in the active store.
func ListStaffChatLinks(c *gin.Context) {
	q := utils.DB.Table("staff_chat_links AS l").
		Select("l.*, u.name AS user_name, u.email AS user_email, u.role AS user_role").
		Joins("LEFT JOIN users u ON u.id = l.user_id").
		Order("l.created_at DESC")
	if c.Query("all") == "true" && utils.IsSuperAdminRole(c.GetString("role")) {
		storeID, _ := currentStoreID(c)
		q = q.Where("l.store_id = ?", storeID)
	} else {
		q = q.Where("l.user_id = ?", actorUserID(c))
	}
	rows := []staffChatLinkView{}
	if err := q.Scan(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not load linked chats"})
		return
	}
	for i := range rows {
		rows[i].Identity = maskIdentity(rows[i].Channel, rows[i].Identity)
	}
	c.JSON(http.StatusOK, gin.H{"links": rows})
}

// DeleteStaffChatLink unlinks a chat: the user's own, or (owners and super
// admins) any link in the active store.
func DeleteStaffChatLink(c *gin.Context) {
	id, err := uuid.Parse(c.Param("id"))
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid id"})
		return
	}
	var link models.StaffChatLink
	if err := utils.DB.First(&link, "id = ?", id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Link not found"})
		return
	}
	storeID, _ := currentStoreID(c)
	own := link.UserID == actorUserID(c)
	admin := utils.IsSuperAdminRole(c.GetString("role")) && link.StoreID == storeID
	if !own && !admin {
		c.JSON(http.StatusNotFound, gin.H{"error": "Link not found"})
		return
	}
	utils.DB.Delete(&link)
	c.JSON(http.StatusOK, gin.H{"message": "Chat unlinked. Access stops within 15 minutes."})
}

func maskIdentity(channel, id string) string {
	if channel == "phone" && len(id) > 4 {
		return strings.Repeat("•", len(id)-4) + id[len(id)-4:]
	}
	return id
}

// ---------------------------------------------------------------------------
// Agent platform (staff_chat-scope client)
// ---------------------------------------------------------------------------

type chatIdentity struct {
	TelegramUserID string `json:"telegram_user_id"`
	Phone          string `json:"phone"`
	Code           string `json:"code"`
}

// candidates returns the identity's (channel, value) pairs, Telegram first.
func (in chatIdentity) candidates() ([][2]string, string) {
	var out [][2]string
	if tg := strings.TrimSpace(in.TelegramUserID); tg != "" {
		if normalizePhone(tg) != tg || len(tg) < 3 {
			return nil, "telegram_user_id must be the numeric Telegram user id"
		}
		out = append(out, [2]string{"telegram", tg})
	}
	if p := normalizePhone(in.Phone); p != "" {
		if len(p) < 7 {
			return nil, "phone is not a valid number"
		}
		out = append(out, [2]string{"phone", p})
	}
	if len(out) == 0 {
		return nil, "Send telegram_user_id and/or phone"
	}
	return out, ""
}

func findStaffChatLink(clientID string, ids [][2]string) *models.StaffChatLink {
	for _, id := range ids {
		var links []models.StaffChatLink
		utils.DB.Where("client_id = ? AND channel = ?", clientID, id[0]).Find(&links)
		for i := range links {
			if (id[0] == "telegram" && links[i].Identity == id[1]) || (id[0] == "phone" && phonesMatch(links[i].Identity, id[1])) {
				return &links[i]
			}
		}
	}
	return nil
}

// StaffChatLinkRedeem links the chat's verified identity to the user who
// created the code.
//
//	POST /api/v1/oauth/staff-link  {"code": "ABCD-EFGH", "telegram_user_id": "...", "phone": "+91..."}
func StaffChatLinkRedeem(c *gin.Context) {
	client, _, ok := agentClient(c, staffChatScope)
	if !ok {
		return
	}
	var in chatIdentity
	if err := c.ShouldBindJSON(&in); err != nil || strings.TrimSpace(in.Code) == "" {
		oauthError(c, http.StatusBadRequest, "invalid_request", "Send code plus telegram_user_id and/or phone")
		return
	}
	ids, msg := in.candidates()
	if msg != "" {
		oauthError(c, http.StatusBadRequest, "invalid_request", msg)
		return
	}
	var code models.StaffChatLinkCode
	if err := utils.DB.Where("code_hash = ? AND used_at IS NULL AND expires_at > ?", hashLinkCode(in.Code), time.Now()).First(&code).Error; err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_code", "error_description": "That link code is wrong, already used or expired. Create a new one in TruERP (Profile → Chat access)."})
		return
	}
	if client.StoreID != nil && *client.StoreID != uuid.Nil && *client.StoreID != code.StoreID {
		c.JSON(http.StatusForbidden, gin.H{"error": "wrong_store", "error_description": "This assistant belongs to another store. Create the code while that store is selected."})
		return
	}
	if !pageFeatureEnabledForStore(&code.StoreID, chatAccessPageKey) {
		c.JSON(http.StatusForbidden, gin.H{"error": "chat_access_disabled", "error_description": chatAccessOffText})
		return
	}
	var user models.User
	if err := utils.DB.First(&user, "id = ?", code.UserID).Error; err != nil || !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "access_denied", "error_description": "The account that created this code is inactive"})
		return
	}
	// Prefer the Telegram id (stable even if the number changes).
	channel, identity := ids[0][0], ids[0][1]
	now := time.Now()
	link := models.StaffChatLink{UserID: user.ID, StoreID: code.StoreID, ClientID: client.ClientID, Channel: channel, Identity: identity, Access: code.Access}
	err := utils.DB.Transaction(func(tx *gorm.DB) error {
		res := tx.Model(&models.StaffChatLinkCode{}).Where("id = ? AND used_at IS NULL", code.ID).Update("used_at", now)
		if res.Error != nil {
			return res.Error
		}
		if res.RowsAffected != 1 {
			return gorm.ErrRecordNotFound // redeemed concurrently
		}
		// A chat belongs to one account per assistant: replace any old link.
		if err := tx.Where("client_id = ? AND channel = ? AND identity = ?", client.ClientID, channel, identity).Delete(&models.StaffChatLink{}).Error; err != nil {
			return err
		}
		return tx.Create(&link).Error
	})
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "invalid_code", "error_description": "That link code was already used. Create a new one."})
		return
	}
	c.JSON(http.StatusOK, gin.H{
		"linked":    true,
		"linked_by": channel,
		"access":    link.Access,
		"user":      gin.H{"id": user.ID, "name": user.Name, "role": user.Role},
	})
}

// StaffChatToken exchanges a staff_chat agent token plus a linked chat's
// verified identity for a 15-minute token for that staff member.
//
//	POST /api/v1/oauth/staff-token  {"telegram_user_id": "...", "phone": "+91..."}
func StaffChatToken(c *gin.Context) {
	client, _, ok := agentClient(c, staffChatScope)
	if !ok {
		return
	}
	var in chatIdentity
	if err := c.ShouldBindJSON(&in); err != nil {
		oauthError(c, http.StatusBadRequest, "invalid_request", "Body must be JSON with telegram_user_id and/or phone")
		return
	}
	ids, msg := in.candidates()
	if msg != "" {
		oauthError(c, http.StatusBadRequest, "invalid_request", msg)
		return
	}
	link := findStaffChatLink(client.ClientID, ids)
	if link == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "staff_not_linked", "error_description": "This chat isn't linked to a TruERP account"})
		return
	}
	var user models.User
	if err := utils.DB.First(&user, "id = ?", link.UserID).Error; err != nil || !user.IsActive {
		c.JSON(http.StatusForbidden, gin.H{"error": "access_denied", "error_description": "The linked TruERP account is inactive"})
		return
	}
	superAdmin := utils.IsSuperAdminRole(user.Role)
	if !superAdmin {
		assigned := false
		for _, id := range utils.AssignedStoreIDs(utils.DB, user.ID, user.StoreID) {
			if id == link.StoreID {
				assigned = true
				break
			}
		}
		if !assigned {
			c.JSON(http.StatusForbidden, gin.H{"error": "access_denied", "error_description": "The linked account no longer belongs to this store"})
			return
		}
	}
	if !pageFeatureEnabledForStore(&link.StoreID, chatAccessPageKey) {
		c.JSON(http.StatusForbidden, gin.H{"error": "chat_access_disabled", "error_description": chatAccessOffText})
		return
	}
	access := link.Access
	if access == "admin" && !superAdmin {
		access = "write" // role changed since linking
	}
	scope := staffChatAccessScope[access]
	if scope == "" {
		scope = "read"
	}
	storeID := link.StoreID
	token, err := utils.GenerateOAuthTokenTTL(user.ID, user.Name, user.Email, user.Role, &storeID, client.ClientID, scope, staffChatTokenTTL)
	if err != nil {
		oauthError(c, http.StatusInternalServerError, "server_error", "Failed to create token")
		return
	}
	now := time.Now()
	utils.DB.Model(&models.StaffChatLink{}).Where("id = ?", link.ID).Update("last_used_at", now)
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   int(staffChatTokenTTL.Seconds()),
		"scope":        scope,
		"access":       access,
		"store_id":     storeID,
		"user":         gin.H{"id": user.ID, "name": user.Name, "role": user.Role},
	})
}

// StaffChatUnlink removes this chat's links for the agent client ("unlink
// me", sent from the chat itself).
//
//	POST /api/v1/oauth/staff-unlink  {"telegram_user_id": "...", "phone": "+91..."}
func StaffChatUnlink(c *gin.Context) {
	client, _, ok := agentClient(c, staffChatScope)
	if !ok {
		return
	}
	var in chatIdentity
	_ = c.ShouldBindJSON(&in)
	ids, msg := in.candidates()
	if msg != "" {
		oauthError(c, http.StatusBadRequest, "invalid_request", msg)
		return
	}
	removed := 0
	for {
		link := findStaffChatLink(client.ClientID, ids)
		if link == nil {
			break
		}
		utils.DB.Delete(link)
		removed++
	}
	c.JSON(http.StatusOK, gin.H{"unlinked": removed > 0, "removed": removed})
}
