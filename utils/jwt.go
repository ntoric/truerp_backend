package utils

import (
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"log"
	"os"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
)

var jwtSecret = []byte("truerp-super-secret-key-change-in-production")

func SetJWTSecret(secret string) {
	jwtSecret = []byte(secret)
}

// sessionTokenTTL is how long a first-party login token stays valid. Clients
// renew it through POST /auth/refresh while it is still valid.
var sessionTokenTTL = 24 * time.Hour

// ConfigureSessionTokenTTL sets the login token lifetime from SESSION_TOKEN_TTL
// (a Go duration such as "720h"), falling back to defaultTTL.
func ConfigureSessionTokenTTL(defaultTTL time.Duration) {
	ttl := defaultTTL
	if raw := strings.TrimSpace(os.Getenv("SESSION_TOKEN_TTL")); raw != "" {
		if parsed, err := time.ParseDuration(raw); err == nil && parsed > 0 {
			ttl = parsed
		} else {
			log.Printf("WARNING: invalid SESSION_TOKEN_TTL %q; using %s", raw, defaultTTL)
		}
	}
	if ttl > 0 {
		sessionTokenTTL = ttl
	}
}

// SessionTokenTTL reports the current login token lifetime.
func SessionTokenTTL() time.Duration {
	return sessionTokenTTL
}

type Claims struct {
	UserID   uuid.UUID  `json:"user_id"`
	PartyID  uuid.UUID  `json:"party_id,omitempty"`
	StoreID  *uuid.UUID `json:"store_id,omitempty"`
	UserName string     `json:"user_name"`
	Email    string     `json:"email"`
	Role     string     `json:"role"`
	// Scope is set only on OAuth-issued access tokens (space-separated, e.g.
	// "read write"). Empty means a first-party session token with the user's
	// full access. Enforced in middleware.AuthRequired.
	Scope string `json:"scope,omitempty"`
	// ClientID is the OAuth client an access token was issued to.
	ClientID string `json:"client_id,omitempty"`
	jwt.RegisteredClaims
}

// OAuthAccessTokenTTL is the lifetime of OAuth-issued access tokens. Clients
// renew them with the refresh_token (or client_credentials) grant.
const OAuthAccessTokenTTL = time.Hour

// GenerateOAuthToken issues a short-lived access token bound to an OAuth
// client and a granted scope.
func GenerateOAuthToken(userID uuid.UUID, userName, email, role string, storeID *uuid.UUID, clientID, scope string) (string, error) {
	return GenerateOAuthTokenTTL(userID, userName, email, role, storeID, clientID, scope, OAuthAccessTokenTTL)
}

// GenerateOAuthTokenTTL is GenerateOAuthToken with a custom lifetime.
func GenerateOAuthTokenTTL(userID uuid.UUID, userName, email, role string, storeID *uuid.UUID, clientID, scope string, ttl time.Duration) (string, error) {
	claims := Claims{
		UserID:   userID,
		StoreID:  storeID,
		UserName: userName,
		Email:    email,
		Role:     role,
		Scope:    scope,
		ClientID: clientID,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			ID:        uuid.NewString(),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(jwtSecret)
}

// HasOAuthScope reports whether a space-separated scope string grants want.
// "erp" is the legacy full-access scope and implies read and write; "admin"
// implies write; "write" implies read.
func HasOAuthScope(scope, want string) bool {
	for _, s := range strings.Fields(scope) {
		switch {
		case s == want:
			return true
		case s == "erp" && (want == "read" || want == "write"):
			return true
		case s == "admin" && (want == "read" || want == "write"):
			return true
		case s == "write" && want == "read":
			return true
		}
	}
	return false
}

func GenerateToken(userID uuid.UUID, userName, email, role string, storeID *uuid.UUID) (string, error) {
	claims := Claims{
		UserID:   userID,
		StoreID:  storeID,
		UserName: userName,
		Email:    email,
		Role:     role,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(sessionTokenTTL)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(jwtSecret)
}

// GeneratePortalTokenFor issues a customer-portal token for one party with a
// custom lifetime, recording the OAuth client (agent) it was issued through.
func GeneratePortalTokenFor(userID, partyID uuid.UUID, partyName, phone, clientID string, ttl time.Duration) (string, error) {
	claims := Claims{
		UserID:   userID,
		PartyID:  partyID,
		UserName: partyName,
		Email:    phone,
		Role:     "portal",
		ClientID: clientID,
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(ttl)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
			ID:        uuid.NewString(),
		},
	}
	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(jwtSecret)
}

func GeneratePortalToken(userID, partyID uuid.UUID, partyName, phone string) (string, error) {
	claims := Claims{
		UserID:   userID,
		PartyID:  partyID,
		UserName: partyName,
		Email:    phone,
		Role:     "portal",
		RegisteredClaims: jwt.RegisteredClaims{
			ExpiresAt: jwt.NewNumericDate(time.Now().Add(7 * 24 * time.Hour)),
			IssuedAt:  jwt.NewNumericDate(time.Now()),
		},
	}

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, claims)
	return token.SignedString(jwtSecret)
}

func ParseToken(tokenString string) (*Claims, error) {
	token, err := jwt.ParseWithClaims(tokenString, &Claims{}, func(token *jwt.Token) (interface{}, error) {
		return jwtSecret, nil
	})
	if err != nil {
		return nil, err
	}

	if claims, ok := token.Claims.(*Claims); ok && token.Valid {
		return claims, nil
	}
	return nil, errors.New("invalid token claims")
}

// SignHMAC returns an HMAC-SHA256 of data keyed by the server secret and a
// purpose label, for short unguessable public links (e.g. invoice PDFs).
func SignHMAC(purpose string, data []byte) []byte {
	mac := hmac.New(sha256.New, append(append([]byte{}, jwtSecret...), []byte("|"+purpose)...))
	mac.Write(data)
	return mac.Sum(nil)
}
