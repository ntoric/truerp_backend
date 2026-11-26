package controllers

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

func setupOAuthTestDB(t *testing.T) (*gorm.DB, *models.User) {
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("failed to open sqlite test db: %v", err)
	}

	err = db.AutoMigrate(
		&models.User{},
		&models.Store{},
		&models.OAuthClient{},
		&models.OAuthCode{},
		&models.OAuthRefreshToken{},
	)
	if err != nil {
		t.Fatalf("failed to automigrate oauth test models: %v", err)
	}

	utils.DB = db

	// Create test user
	hashed, _ := bcrypt.GenerateFromPassword([]byte("testpassword123"), bcrypt.DefaultCost)
	testUser := models.User{
		ID:       uuid.New(),
		Name:     "Test Admin",
		Email:    "oauth_admin@example.com",
		Password: string(hashed),
		Role:     "super_admin",
		IsActive: true,
	}
	if err := db.Create(&testUser).Error; err != nil {
		t.Fatalf("failed to create test user: %v", err)
	}

	SeedDefaultOAuthClients(db)
	return db, &testUser
}

func TestOAuthDiscovery(t *testing.T) {
	r := gin.New()
	r.GET("/.well-known/oauth-authorization-server", OAuthDiscovery)

	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodGet, "/.well-known/oauth-authorization-server", nil)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", w.Code)
	}

	var meta map[string]interface{}
	if err := json.Unmarshal(w.Body.Bytes(), &meta); err != nil {
		t.Fatalf("invalid json: %v", err)
	}

	if meta["token_endpoint"] == nil || meta["authorization_endpoint"] == nil {
		t.Fatalf("missing required oauth metadata endpoints: %v", meta)
	}
}

func TestOAuthGrants(t *testing.T) {
	_, user := setupOAuthTestDB(t)

	r := gin.New()
	r.POST("/api/v1/oauth/authorize", OAuthAuthorize)
	r.POST("/api/v1/oauth/token", OAuthToken)

	// 1. Test Password Grant
	form := url.Values{}
	form.Set("grant_type", "password")
	form.Set("client_id", "truerp-mcp-client")
	form.Set("client_secret", "truerp-mcp-secret")
	form.Set("username", user.Email)
	form.Set("password", "testpassword123")

	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/oauth/token", strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("password grant failed: status %d, body: %s", w.Code, w.Body.String())
	}

	var tokenResp map[string]interface{}
	json.Unmarshal(w.Body.Bytes(), &tokenResp)
	accessToken, ok := tokenResp["access_token"].(string)
	if !ok || accessToken == "" {
		t.Fatalf("expected access_token in response: %v", tokenResp)
	}
	refreshToken, ok := tokenResp["refresh_token"].(string)
	if !ok || refreshToken == "" {
		t.Fatalf("expected refresh_token in response: %v", tokenResp)
	}

	// 2. Test Refresh Token Grant
	rfForm := url.Values{}
	rfForm.Set("grant_type", "refresh_token")
	rfForm.Set("client_id", "truerp-mcp-client")
	rfForm.Set("client_secret", "truerp-mcp-secret")
	rfForm.Set("refresh_token", refreshToken)

	w2 := httptest.NewRecorder()
	req2, _ := http.NewRequest(http.MethodPost, "/api/v1/oauth/token", strings.NewReader(rfForm.Encode()))
	req2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ServeHTTP(w2, req2)

	if w2.Code != http.StatusOK {
		t.Fatalf("refresh_token grant failed: status %d, body: %s", w2.Code, w2.Body.String())
	}

	var rfResp map[string]interface{}
	json.Unmarshal(w2.Body.Bytes(), &rfResp)
	if rfResp["access_token"] == nil || rfResp["refresh_token"] == nil {
		t.Fatalf("expected new tokens: %v", rfResp)
	}

	// 3. Test Client Credentials Grant
	ccForm := url.Values{}
	ccForm.Set("grant_type", "client_credentials")
	ccForm.Set("client_id", "truerp-mcp-client")
	ccForm.Set("client_secret", "truerp-mcp-secret")

	// An unbound client must not get a token (it used to fall back to the
	// first super admin).
	wUnbound := httptest.NewRecorder()
	reqUnbound, _ := http.NewRequest(http.MethodPost, "/api/v1/oauth/token", strings.NewReader(ccForm.Encode()))
	reqUnbound.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ServeHTTP(wUnbound, reqUnbound)
	if wUnbound.Code == http.StatusOK {
		t.Fatalf("client_credentials for an unbound client must be refused, got 200: %s", wUnbound.Body.String())
	}

	// Bind the client to the service user, then it works.
	utils.DB.Model(&models.OAuthClient{}).Where("client_id = ?", "truerp-mcp-client").Update("user_id", user.ID)

	w3 := httptest.NewRecorder()
	req3, _ := http.NewRequest(http.MethodPost, "/api/v1/oauth/token", strings.NewReader(ccForm.Encode()))
	req3.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ServeHTTP(w3, req3)

	if w3.Code != http.StatusOK {
		t.Fatalf("client_credentials grant failed: status %d, body: %s", w3.Code, w3.Body.String())
	}

	var ccResp map[string]interface{}
	json.Unmarshal(w3.Body.Bytes(), &ccResp)
	if ccResp["access_token"] == nil {
		t.Fatalf("expected access_token: %v", ccResp)
	}

	// 4. Test Authorization Code Grant with PKCE (S256)
	codeVerifier := "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	h := sha256.Sum256([]byte(codeVerifier))
	codeChallenge := base64.RawURLEncoding.EncodeToString(h[:])

	authForm := url.Values{}
	authForm.Set("client_id", "truerp-mcp-client")
	authForm.Set("redirect_uri", "http://localhost:3000/callback")
	authForm.Set("email", user.Email)
	authForm.Set("password", "testpassword123")
	authForm.Set("code_challenge", codeChallenge)
	authForm.Set("code_challenge_method", "S256")
	authForm.Set("state", "xyzState123")

	wAuth := httptest.NewRecorder()
	reqAuth, _ := http.NewRequest(http.MethodPost, "/api/v1/oauth/authorize", strings.NewReader(authForm.Encode()))
	reqAuth.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqAuth.Header.Set("Accept", "application/json")
	r.ServeHTTP(wAuth, reqAuth)

	if wAuth.Code != http.StatusOK {
		t.Fatalf("oauth authorize failed: status %d, body: %s", wAuth.Code, wAuth.Body.String())
	}

	var authResp map[string]interface{}
	json.Unmarshal(wAuth.Body.Bytes(), &authResp)
	code, ok := authResp["code"].(string)
	if !ok || code == "" {
		t.Fatalf("expected authorization code: %v", authResp)
	}

	// Exchange Code with PKCE verifier
	tokenCodeForm := url.Values{}
	tokenCodeForm.Set("grant_type", "authorization_code")
	tokenCodeForm.Set("client_id", "truerp-mcp-client")
	tokenCodeForm.Set("client_secret", "truerp-mcp-secret")
	tokenCodeForm.Set("code", code)
	tokenCodeForm.Set("code_verifier", codeVerifier)
	tokenCodeForm.Set("redirect_uri", "http://localhost:3000/callback")

	wToken := httptest.NewRecorder()
	reqToken, _ := http.NewRequest(http.MethodPost, "/api/v1/oauth/token", strings.NewReader(tokenCodeForm.Encode()))
	reqToken.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.ServeHTTP(wToken, reqToken)

	if wToken.Code != http.StatusOK {
		t.Fatalf("code exchange failed: status %d, body: %s", wToken.Code, wToken.Body.String())
	}

	var tokenExResp map[string]interface{}
	json.Unmarshal(wToken.Body.Bytes(), &tokenExResp)
	if tokenExResp["access_token"] == nil {
		t.Fatalf("expected access_token after code exchange: %v", tokenExResp)
	}
}

func postForm(r *gin.Engine, path string, form url.Values, headers map[string]string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	r.ServeHTTP(w, req)
	return w
}

func pkcePair() (string, string) {
	verifier := "a-very-long-pkce-verifier-string-for-tests-0123456789abcdef"
	h := sha256.Sum256([]byte(verifier))
	return verifier, base64.RawURLEncoding.EncodeToString(h[:])
}

func oauthRouter() *gin.Engine {
	r := gin.New()
	r.GET("/api/v1/oauth/authorize", OAuthAuthorize)
	r.POST("/api/v1/oauth/authorize", OAuthAuthorize)
	r.POST("/api/v1/oauth/token", OAuthToken)
	r.POST("/api/v1/oauth/register", OAuthRegister)
	return r
}

func TestOAuthAuthorizeRejectsUnregisteredRedirect(t *testing.T) {
	_, user := setupOAuthTestDB(t)
	r := oauthRouter()

	_, challenge := pkcePair()
	form := url.Values{}
	form.Set("client_id", "truerp-mcp-client")
	form.Set("redirect_uri", "https://attacker.example/steal")
	form.Set("email", user.Email)
	form.Set("password", "testpassword123")
	form.Set("code_challenge", challenge)
	form.Set("code_challenge_method", "S256")
	w := postForm(r, "/api/v1/oauth/authorize", form, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for unregistered redirect_uri, got %d", w.Code)
	}
	if loc := w.Header().Get("Location"); loc != "" {
		t.Fatalf("must not redirect to an unregistered URI, got Location %s", loc)
	}
}

func TestOAuthDynamicRegistrationPublicClientFlow(t *testing.T) {
	_, user := setupOAuthTestDB(t)
	r := oauthRouter()

	// Register like ChatGPT/Claude do.
	w := httptest.NewRecorder()
	body := `{"client_name":"ChatGPT","redirect_uris":["https://chatgpt.com/connector_platform_oauth_redirect"],"token_endpoint_auth_method":"none","grant_types":["authorization_code","refresh_token"]}`
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/oauth/register", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("register failed: %d %s", w.Code, w.Body.String())
	}
	var reg map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &reg)
	clientID, _ := reg["client_id"].(string)
	if clientID == "" || reg["client_secret"] != nil {
		t.Fatalf("expected public client without secret: %v", reg)
	}

	// Dynamic clients may not use client_credentials.
	cc := url.Values{"grant_type": {"client_credentials"}, "client_id": {clientID}}
	if w := postForm(r, "/api/v1/oauth/token", cc, nil); w.Code == http.StatusOK {
		t.Fatalf("dynamic client must not use client_credentials")
	}

	// Public clients must use PKCE.
	noPKCE := url.Values{"client_id": {clientID}, "redirect_uri": {"https://chatgpt.com/connector_platform_oauth_redirect"},
		"email": {user.Email}, "password": {"testpassword123"}}
	if w := postForm(r, "/api/v1/oauth/authorize", noPKCE, map[string]string{"Accept": "application/json"}); w.Code == http.StatusOK {
		t.Fatalf("public client without PKCE must be refused")
	}

	verifier, challenge := pkcePair()
	auth := url.Values{
		"client_id": {clientID}, "redirect_uri": {"https://chatgpt.com/connector_platform_oauth_redirect"},
		"response_type": {"code"}, "state": {"s1"}, "scope": {"read write"},
		"code_challenge": {challenge}, "code_challenge_method": {"S256"},
		"email": {user.Email}, "password": {"testpassword123"},
		// Consent form: the user leaves only "read" ticked.
		"scope_choice": {"1"}, "grant_scope": {"read"}, "decision": {"allow"},
	}
	wa := postForm(r, "/api/v1/oauth/authorize", auth, nil)
	if wa.Code != http.StatusFound {
		t.Fatalf("authorize should redirect, got %d %s", wa.Code, wa.Body.String())
	}
	loc, _ := url.Parse(wa.Header().Get("Location"))
	code := loc.Query().Get("code")
	if code == "" || loc.Query().Get("state") != "s1" || loc.Host != "chatgpt.com" {
		t.Fatalf("bad redirect: %s", loc)
	}

	tok := url.Values{"grant_type": {"authorization_code"}, "client_id": {clientID}, "code": {code},
		"code_verifier": {verifier}, "redirect_uri": {"https://chatgpt.com/connector_platform_oauth_redirect"}}
	wt := postForm(r, "/api/v1/oauth/token", tok, nil)
	if wt.Code != http.StatusOK {
		t.Fatalf("code exchange failed: %d %s", wt.Code, wt.Body.String())
	}
	var tr map[string]interface{}
	_ = json.Unmarshal(wt.Body.Bytes(), &tr)
	if tr["scope"] != "read" || tr["refresh_token"] == nil {
		t.Fatalf("expected read scope and refresh token: %v", tr)
	}
	claims, err := utils.ParseToken(tr["access_token"].(string))
	if err != nil || claims.Scope != "read" || claims.ClientID != clientID {
		t.Fatalf("access token should carry scope/client: %+v %v", claims, err)
	}

	// Refresh only works for the client it was issued to.
	rf := url.Values{"grant_type": {"refresh_token"}, "client_id": {"truerp-mcp-client"}, "client_secret": {"truerp-mcp-secret"},
		"refresh_token": {tr["refresh_token"].(string)}}
	if w := postForm(r, "/api/v1/oauth/token", rf, nil); w.Code == http.StatusOK {
		t.Fatalf("refresh token must be bound to its client")
	}
	rf.Set("client_id", clientID)
	rf.Del("client_secret")
	wr := postForm(r, "/api/v1/oauth/token", rf, nil)
	if wr.Code != http.StatusOK {
		t.Fatalf("refresh failed: %d %s", wr.Code, wr.Body.String())
	}
	var rr map[string]interface{}
	_ = json.Unmarshal(wr.Body.Bytes(), &rr)

	// Replaying the code is refused and revokes the grant's refresh tokens.
	if w := postForm(r, "/api/v1/oauth/token", tok, nil); w.Code == http.StatusOK {
		t.Fatalf("authorization code replay must fail")
	}
	rf.Set("refresh_token", rr["refresh_token"].(string))
	if w := postForm(r, "/api/v1/oauth/token", rf, nil); w.Code == http.StatusOK {
		t.Fatalf("refresh tokens from a replayed code must be revoked")
	}
}
