package controllers

import (
	"fmt"
	"net/http"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Customer-facing agents (WhatsApp / Telegram bots on Goosebot, via the MCP
// server) act for ONE customer at a time. They never get staff access:
//
//  1. The agent platform authenticates with an OAuth client whose only scope
//     is "customer" (client_credentials, bound to a service user and store).
//     Such a token cannot call any staff endpoint (AuthRequired needs read).
//  2. For each conversation it exchanges that token plus the customer's
//     channel-verified identity — the WhatsApp sender's phone, a Telegram
//     contact the user shared about themselves, or the Telegram account the
//     customer linked through the store's own bot — for a short-lived portal
//     token for that single party (POST /api/v1/oauth/customer-token).
//  3. Every portal endpoint filters by the party in that token, so even a
//     manipulated model can only ever see that customer's own records.
//
// Verifying the identity is the agent platform's job: it must pass only
// values the messaging channel itself vouches for, never text the user typed.

const (
	customerScope       = "customer"
	customerTokenTTL    = 15 * time.Minute
	minPhoneMatchDigits = 10
)

// phonesMatch compares phone numbers by digits. A national number matches the
// same number with a country code (9876543210 == +91 98765 43210).
func phonesMatch(a, b string) bool {
	da, db := normalizePhone(a), normalizePhone(b)
	if da == "" || db == "" {
		return false
	}
	if da == db {
		return len(da) >= 7
	}
	short, long := da, db
	if len(short) > len(long) {
		short, long = long, short
	}
	return len(short) >= minPhoneMatchDigits && len(long)-len(short) <= 3 && strings.HasSuffix(long, short)
}

// customerAgentClient validates the bearer token of a customer agent and
// returns its client and the store owner (scope) user its parties belong to.
func customerAgentClient(c *gin.Context) (*models.OAuthClient, uuid.UUID, bool) {
	client, store, ok := agentClient(c, customerScope)
	if !ok {
		return nil, uuid.Nil, false
	}
	return client, store.OwnerUserID, true
}

// agentClient validates the bearer token of an agent platform client whose
// only scope is the given agent scope ("customer" or "staff_chat"), and
// returns the client and its store.
func agentClient(c *gin.Context, agentScope string) (*models.OAuthClient, *models.Store, bool) {
	authHeader := c.GetHeader("Authorization")
	parts := strings.SplitN(authHeader, " ", 2)
	if len(parts) != 2 || !strings.EqualFold(parts[0], "bearer") {
		c.Header("WWW-Authenticate", `Bearer realm="truerp", scope="`+agentScope+`"`)
		oauthError(c, http.StatusUnauthorized, "invalid_token", "Bearer token required")
		return nil, nil, false
	}
	claims, err := utils.ParseToken(strings.TrimSpace(parts[1]))
	if err != nil || claims.ClientID == "" {
		oauthError(c, http.StatusUnauthorized, "invalid_token", "Invalid or expired token")
		return nil, nil, false
	}
	if !hasExactScope(claims.Scope, agentScope) {
		c.Header("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+agentScope+`"`)
		oauthError(c, http.StatusForbidden, "insufficient_scope", "This token does not grant the '"+agentScope+"' scope")
		return nil, nil, false
	}
	var client models.OAuthClient
	if err := utils.DB.Where("client_id = ?", claims.ClientID).First(&client).Error; err != nil {
		oauthError(c, http.StatusUnauthorized, "invalid_token", "The OAuth client for this token no longer exists")
		return nil, nil, false
	}
	if client.UserID == nil || *client.UserID != claims.UserID {
		oauthError(c, http.StatusForbidden, "access_denied", "The client is not bound to this token's user")
		return nil, nil, false
	}
	var user models.User
	if err := utils.DB.Select("id", "store_id", "is_active").First(&user, "id = ?", claims.UserID).Error; err != nil || !user.IsActive {
		oauthError(c, http.StatusForbidden, "access_denied", "The service user is inactive")
		return nil, nil, false
	}
	storeID := client.StoreID
	if storeID == nil || *storeID == uuid.Nil {
		storeID = user.StoreID
	}
	if storeID == nil || *storeID == uuid.Nil {
		oauthError(c, http.StatusForbidden, "access_denied", "Bind the OAuth client (or its user) to a store")
		return nil, nil, false
	}
	store, err := utils.FindStoreByID(utils.DB, *storeID)
	if err != nil || !store.IsActive {
		oauthError(c, http.StatusForbidden, "access_denied", "The store is missing or inactive")
		return nil, nil, false
	}
	return &client, &store, true
}

func hasExactScope(scope, want string) bool {
	for _, s := range strings.Fields(scope) {
		if s == want {
			return true
		}
	}
	return false
}

// CustomerAgentToken exchanges a customer-agent token plus a channel-verified
// identity for a short-lived portal token scoped to that one customer.
//
//	POST /api/v1/oauth/customer-token
//	{"phone": "+919876543210"}          WhatsApp sender / Telegram shared own contact
//	{"telegram_user_id": "123456789"}   Telegram account linked via the store's bot
func CustomerAgentToken(c *gin.Context) {
	client, scopeUserID, ok := customerAgentClient(c)
	if !ok {
		return
	}
	var input struct {
		Phone          string `json:"phone"`
		TelegramUserID string `json:"telegram_user_id"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		oauthError(c, http.StatusBadRequest, "invalid_request", "Body must be JSON with phone or telegram_user_id")
		return
	}
	phone := strings.TrimSpace(input.Phone)
	tg := strings.TrimSpace(input.TelegramUserID)
	if (phone == "") == (tg == "") {
		oauthError(c, http.StatusBadRequest, "invalid_request", "Send exactly one of phone or telegram_user_id")
		return
	}

	var candidates []models.Party
	matchedBy := ""
	q := utils.DB.Select("id", "name", "phone", "party_type", "telegram_chat_id").
		Where("user_id = ? AND party_type <> ?", scopeUserID, "vendor")
	if tg != "" {
		if normalizePhone(tg) != tg || len(tg) < 3 {
			oauthError(c, http.StatusBadRequest, "invalid_request", "telegram_user_id must be the numeric Telegram user id")
			return
		}
		matchedBy = "telegram"
		q.Where("telegram_chat_id = ?", tg).Find(&candidates)
	} else {
		if len(normalizePhone(phone)) < 7 {
			oauthError(c, http.StatusBadRequest, "invalid_request", "phone is not a valid number")
			return
		}
		matchedBy = "phone"
		var all []models.Party
		q.Where("phone <> ''").Find(&all)
		for _, p := range all {
			if phonesMatch(p.Phone, phone) {
				candidates = append(candidates, p)
			}
		}
	}

	switch len(candidates) {
	case 0:
		c.JSON(http.StatusNotFound, gin.H{
			"error":             "customer_not_found",
			"error_description": fmt.Sprintf("No customer in this store matches the verified %s", matchedBy),
		})
		return
	case 1:
	default:
		c.JSON(http.StatusConflict, gin.H{
			"error":             "customer_ambiguous",
			"error_description": fmt.Sprintf("%d customers share this %s; the store must fix the duplicates before the assistant can identify the customer", len(candidates), matchedBy),
			"count":             len(candidates),
		})
		return
	}

	party := candidates[0]
	token, err := utils.GeneratePortalTokenFor(scopeUserID, party.ID, party.Name, party.Phone, client.ClientID, customerTokenTTL)
	if err != nil {
		oauthError(c, http.StatusInternalServerError, "server_error", "Failed to create customer token")
		return
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusOK, gin.H{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   int(customerTokenTTL.Seconds()),
		"matched_by":   matchedBy,
		"customer":     gin.H{"id": party.ID, "name": party.Name},
	})
}
