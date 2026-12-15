package middleware

import (
	"errors"
	"log"
	"net/http"
	"strings"
	"truerp/models"
	"truerp/services/audit"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/gorm"
)

func AuthRequired() gin.HandlerFunc {
	return func(c *gin.Context) {
		authHeader := c.GetHeader("Authorization")
		if authHeader == "" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Authorization header required"})
			c.Abort()
			return
		}

		parts := strings.SplitN(authHeader, " ", 2)
		if len(parts) != 2 || strings.ToLower(parts[0]) != "bearer" {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid authorization header format"})
			c.Abort()
			return
		}

		claims, err := utils.ParseToken(parts[1])
		if err != nil {
			c.JSON(http.StatusUnauthorized, gin.H{"error": "Invalid or expired token"})
			c.Abort()
			return
		}

		// OAuth-issued tokens carry a scope: "read" allows only safe methods,
		// mutations need "write" (or "admin"/"erp"). First-party session
		// tokens have no scope and keep the user's full access.
		// userinfo only describes the token itself, so any valid OAuth token
		// (including customer-agent tokens) may read it.
		if claims.Scope != "" && c.Request.URL.Path == "/api/v1/oauth/userinfo" {
			c.Set("oauth_scope", claims.Scope)
			c.Set("oauth_client_id", claims.ClientID)
		} else if claims.Scope != "" {
			c.Set("oauth_scope", claims.Scope)
			c.Set("oauth_client_id", claims.ClientID)
			readLike := oauthReadOnlyPOSTs[c.Request.URL.Path] && c.Request.Method == http.MethodPost
			switch {
			case readLike, c.Request.Method == http.MethodGet, c.Request.Method == http.MethodHead, c.Request.Method == http.MethodOptions:
				if !utils.HasOAuthScope(claims.Scope, "read") {
					insufficientScope(c, "read")
					return
				}
			default:
				if !utils.HasOAuthScope(claims.Scope, "write") {
					insufficientScope(c, "write")
					return
				}
			}
		}

		actorID := claims.UserID
		c.Set("actor_user_id", actorID)
		c.Set("user_name", claims.UserName)
		c.Set("email", claims.Email)
		c.Set("role", claims.Role)

		var actorFlags models.User
		if err := utils.DB.Select("id", "must_change_password", "is_active").First(&actorFlags, "id = ?", actorID).Error; err != nil {
			abortUserLookup(c, err)
			return
		}
		if !actorFlags.IsActive {
			c.JSON(http.StatusForbidden, gin.H{"error": "Account is deactivated"})
			c.Abort()
			return
		}
		c.Set("must_change_password", actorFlags.MustChangePassword)
		if actorFlags.MustChangePassword && !isPasswordChangeAllowedPath(c) {
			c.JSON(http.StatusForbidden, gin.H{
				"error":                    "You must change your password before continuing",
				"requires_password_change": true,
			})
			c.Abort()
			return
		}

		scopeUserID := actorID
		var activeStoreID *uuid.UUID

		if utils.IsSuperAdminRole(claims.Role) {
			headerStore := strings.TrimSpace(c.GetHeader("X-Store-ID"))
			resolved := false
			if headerStore != "" {
				if storeUUID, parseErr := uuid.Parse(headerStore); parseErr == nil {
					if store, storeErr := utils.FindStoreByID(utils.DB, storeUUID); storeErr == nil && store.IsActive {
						scopeUserID = store.OwnerUserID
						activeStoreID = &store.ID
						resolved = true
					}
				}
			}
			if !resolved && claims.StoreID != nil && *claims.StoreID != uuid.Nil {
				if store, storeErr := utils.FindStoreByID(utils.DB, *claims.StoreID); storeErr == nil && store.IsActive {
					scopeUserID = store.OwnerUserID
					activeStoreID = &store.ID
					resolved = true
				}
			}
			if !resolved {
				// Fall back to the first active store so backoffice data stays store-scoped.
				var first models.Store
				if err := utils.DB.Where("is_active = ?", true).Order("name ASC").First(&first).Error; err == nil {
					scopeUserID = first.OwnerUserID
					activeStoreID = &first.ID
				}
			}
		} else {
			var actor models.User
			if err := utils.DB.Select("id", "store_id", "is_store_owner").First(&actor, "id = ?", actorID).Error; err != nil {
				abortUserLookup(c, err)
				return
			}
			storeID := actor.StoreID
			if storeID == nil && claims.StoreID != nil {
				storeID = claims.StoreID
			}
			resolved := false
			headerStore := strings.TrimSpace(c.GetHeader("X-Store-ID"))
			if headerStore != "" {
				if storeUUID, parseErr := uuid.Parse(headerStore); parseErr == nil && (storeID == nil || *storeID != storeUUID) {
					// Users with multiple assigned stores may switch between
					// them — but only into stores they are assigned to.
					for _, id := range utils.AssignedStoreIDs(utils.DB, actor.ID, actor.StoreID) {
						if id != storeUUID {
							continue
						}
						if store, storeErr := utils.FindStoreByID(utils.DB, storeUUID); storeErr == nil && store.IsActive {
							scopeUserID = store.OwnerUserID
							activeStoreID = &store.ID
							resolved = true
						}
						break
					}
				}
			}
			if !resolved {
				if storeID == nil {
					c.JSON(http.StatusForbidden, gin.H{"error": "No store assigned. Contact your administrator."})
					c.Abort()
					return
				}
				store, storeErr := utils.FindStoreByID(utils.DB, *storeID)
				if storeErr != nil {
					c.JSON(http.StatusForbidden, gin.H{"error": "Assigned store not found"})
					c.Abort()
					return
				}
				if !store.IsActive {
					c.JSON(http.StatusForbidden, gin.H{"error": "Assigned store is inactive"})
					c.Abort()
					return
				}
				scopeUserID = store.OwnerUserID
				activeStoreID = &store.ID
			}
		}

		c.Set("user_id", scopeUserID)
		if activeStoreID != nil {
			c.Set("store_id", *activeStoreID)
			// Help clients replace a stale X-Store-ID (e.g. after DB recreate).
			c.Header("X-Active-Store-ID", activeStoreID.String())
		}

		if !enforcePermissions(c, actorID, scopeUserID, claims.Role) {
			return
		}

		// Bind the authenticated actor to this request's goroutine so the
		// async audit hooks can attribute every DB write it performs.
		requestID := strings.TrimSpace(c.GetHeader("X-Request-ID"))
		if requestID == "" {
			requestID = uuid.New().String()
		}
		c.Set("request_id", requestID)
		c.Header("X-Request-ID", requestID)
		unbind := audit.BindActor(&audit.Actor{
			UserID:    actorID,
			UserName:  claims.UserName,
			ScopeID:   scopeUserID,
			IPAddress: c.ClientIP(),
			UserAgent: c.GetHeader("User-Agent"),
			RequestID: requestID,
		})
		defer unbind()

		access, _ := utils.GetAccess(c)
		finish := maskFields(c, access)
		c.Next()
		finish()
	}
}

// abortUserLookup refuses a request whose user row could not be read. Only a
// missing user means the session is gone (401, which signs the client out); a
// busy or failing database is temporary (503), so the client keeps its session.
func abortUserLookup(c *gin.Context, err error) {
	if errors.Is(err, gorm.ErrRecordNotFound) {
		c.AbortWithStatusJSON(http.StatusUnauthorized, gin.H{"error": "User not found"})
		return
	}
	log.Printf("auth: user lookup failed: %v", err)
	c.AbortWithStatusJSON(http.StatusServiceUnavailable, gin.H{"error": "Service temporarily unavailable, please retry"})
}

func isPasswordChangeAllowedPath(c *gin.Context) bool {
	path := c.Request.URL.Path
	switch c.Request.Method {
	case http.MethodPost:
		return path == "/api/v1/auth/set-password"
	case http.MethodGet:
		return path == "/api/v1/auth/profile"
	default:
		return false
	}
}

// SensitiveRoute marks routes that permissionRules opens to a permission but
// that OAuth tokens may only reach with the "admin" scope.
func SensitiveRoute() gin.HandlerFunc {
	return func(c *gin.Context) {
		if scope := c.GetString("oauth_scope"); scope != "" && !utils.HasOAuthScope(scope, "admin") {
			insufficientScope(c, "admin")
			return
		}
		c.Next()
	}
}

// SuperAdminRequired restricts access to owner / super_admin roles.
// Must be used after AuthRequired.
func SuperAdminRequired() gin.HandlerFunc {
	return func(c *gin.Context) {
		role, _ := c.Get("role")
		roleStr, _ := role.(string)
		if !utils.IsSuperAdminRole(roleStr) {
			c.JSON(http.StatusForbidden, gin.H{"error": "Super admin access required"})
			c.Abort()
			return
		}
		// An OAuth token reaches super-admin endpoints only with "admin".
		if scope := c.GetString("oauth_scope"); scope != "" && !utils.HasOAuthScope(scope, "admin") {
			insufficientScope(c, "admin")
			return
		}
		c.Next()
	}
}

// oauthReadOnlyPOSTs are POST endpoints that only compute or look things up
// (they change no data), so a read-scoped OAuth token may call them.
var oauthReadOnlyPOSTs = map[string]bool{
	"/api/v1/invoices/check-stock":         true,
	"/api/v1/gst/validate-gstin":           true,
	"/api/v1/gst/calculate":                true,
	"/api/v1/gst/convert-price":            true,
	"/api/v1/hsn/search":                   true,
	"/api/v1/loyalty/calculate-redemption": true,
}

// insufficientScope rejects a request whose OAuth token lacks a scope
// (RFC 6750 §3.1).
func insufficientScope(c *gin.Context, need string) {
	c.Header("WWW-Authenticate", `Bearer error="insufficient_scope", scope="`+need+`"`)
	c.JSON(http.StatusForbidden, gin.H{
		"error":             "insufficient_scope",
		"error_description": "This OAuth token does not grant the '" + need + "' scope",
		"required_scope":    need,
	})
	c.Abort()
}

func CORSMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Writer.Header().Set("Access-Control-Allow-Origin", "*")
		c.Writer.Header().Set("Access-Control-Allow-Credentials", "true")
		c.Writer.Header().Set("Access-Control-Allow-Headers", "Content-Type, Content-Length, Accept-Encoding, X-CSRF-Token, Authorization, Accept, Origin, Cache-Control, X-Requested-With, X-Store-ID")
		c.Writer.Header().Set("Access-Control-Expose-Headers", "X-Active-Store-ID, Content-Disposition")
		c.Writer.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS, GET, PUT, PATCH, DELETE")

		if c.Request.Method == "OPTIONS" {
			c.AbortWithStatus(204)
			return
		}

		c.Next()
	}
}
