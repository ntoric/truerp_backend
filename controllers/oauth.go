package controllers

import (
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"github.com/pquerna/otp/totp"
	"golang.org/x/crypto/bcrypt"
	"gorm.io/gorm"
)

// OAuth 2.0 authorization server (RFC 6749) with PKCE (RFC 7636), metadata
// discovery (RFC 8414), dynamic client registration (RFC 7591) and token
// revocation (RFC 7009). It backs the TruERP MCP server, so AI clients such as
// ChatGPT, Claude and Gemini can connect on behalf of a signed-in user, and
// service agents (e.g. Goosebot) can connect with client credentials.
//
// Scopes: read (GET only), write (read + changes), admin (write + super-admin
// endpoints), erp (legacy alias of read + write). Enforced by
// middleware.AuthRequired on the "scope" claim of OAuth access tokens.

const (
	oauthCodeTTL         = 10 * time.Minute
	oauthRefreshTokenTTL = 30 * 24 * time.Hour

	defaultMCPClientID     = "truerp-mcp-client"
	defaultMCPClientSecret = "truerp-mcp-secret"

	hashedSecretPrefix = "sha256:"
)

var oauthKnownScopes = []string{"read", "write", "admin", "erp"}

// clientScopes are the scopes an admin may give a client. The agent scopes
// "customer" and "staff_chat" are never offered to dynamically registered or
// sign-in clients: they let a trusted agent platform act for one verified
// customer (customer_agent.go) or for a staff member who linked their chat
// (staff_chat.go). Their tokens can't call any other endpoint.
var clientScopes = "read write admin erp customer staff_chat"

var agentScopes = []string{customerScope, staffChatScope}

// validateCustomerScope keeps each agent scope on a dedicated
// client_credentials client, never mixed with other scopes.
func validateCustomerScope(scopes, grantTypes string) string {
	for _, agent := range agentScopes {
		if !hasExactScope(scopes, agent) {
			continue
		}
		if strings.TrimSpace(scopes) != agent {
			return "the " + agent + " scope cannot be combined with other scopes"
		}
		if g := splitOAuthList(grantTypes); len(g) != 1 || g[0] != "client_credentials" {
			return agent + "-scope clients must use only the client_credentials grant"
		}
	}
	return ""
}

var oauthScopeDescriptions = map[string]string{
	"read":  "View your business data (invoices, parties, products, stock, reports)",
	"write": "Create and change records (invoices, payments, stock, settings)",
	"admin": "Super-admin actions (stores, users, OAuth clients, backups) if your account has them",
	"erp":   "Full ERP access (legacy: read and write)",
}

// generateRandomSecret generates a URL-safe random string of n bytes
func generateRandomSecret(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// hashClientSecret returns the stored form of a client secret.
func hashClientSecret(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hashedSecretPrefix + hex.EncodeToString(h[:])
}

// clientSecretMatches compares a presented secret with the stored one in
// constant time. Stored secrets are "sha256:<hex>"; legacy rows may hold
// plaintext.
func clientSecretMatches(stored, presented string) bool {
	if stored == "" || presented == "" {
		return false
	}
	if strings.HasPrefix(stored, hashedSecretPrefix) {
		return subtle.ConstantTimeCompare([]byte(stored), []byte(hashClientSecret(presented))) == 1
	}
	return subtle.ConstantTimeCompare([]byte(stored), []byte(presented)) == 1
}

// verifyCodeChallenge implements PKCE validation (RFC 7636)
func verifyCodeChallenge(verifier, challenge, method string) bool {
	if challenge == "" {
		return true
	}
	switch strings.ToUpper(method) {
	case "S256":
		h := sha256.Sum256([]byte(verifier))
		computed := base64.RawURLEncoding.EncodeToString(h[:])
		return subtle.ConstantTimeCompare([]byte(computed), []byte(challenge)) == 1
	case "PLAIN", "":
		return subtle.ConstantTimeCompare([]byte(verifier), []byte(challenge)) == 1
	default:
		return false
	}
}

// splitOAuthList splits a comma- and/or space-separated list.
func splitOAuthList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' })
}

func clientAllowsGrant(client *models.OAuthClient, grant string) bool {
	for _, g := range splitOAuthList(client.GrantTypes) {
		if g == grant {
			return true
		}
	}
	return false
}

// isConfidentialClient reports whether the client must authenticate with a
// secret at the token endpoint.
func isConfidentialClient(client *models.OAuthClient) bool {
	return !client.IsPublic && client.ClientSecret != ""
}

func isLoopbackHost(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}

// redirectURIRegistered reports whether uri exactly matches one of the
// client's registered redirect URIs. For loopback http URIs the port may
// differ (RFC 8252 §7.3), so native/CLI clients can pick a free port.
func redirectURIRegistered(client *models.OAuthClient, uri string) bool {
	given, err := url.Parse(uri)
	if err != nil || uri == "" {
		return false
	}
	for _, reg := range splitOAuthList(client.RedirectURIs) {
		if reg == uri {
			return true
		}
		r, err := url.Parse(reg)
		if err != nil {
			continue
		}
		if r.Scheme == "http" && given.Scheme == "http" && isLoopbackHost(r.Hostname()) && r.Hostname() == given.Hostname() &&
			r.Path == given.Path && r.RawQuery == given.RawQuery {
			return true
		}
	}
	return false
}

// validRedirectURIForRegistration accepts https URIs, http loopback URIs and
// private-use schemes (cursor://, vscode://…), never javascript:/data:/file:.
func validRedirectURIForRegistration(uri string) bool {
	u, err := url.Parse(uri)
	if err != nil || u.Scheme == "" || u.Fragment != "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return u.Host != ""
	case "http":
		return isLoopbackHost(u.Hostname())
	case "javascript", "data", "file", "vbscript", "about", "blob":
		return false
	default:
		return true
	}
}

// grantScope intersects the requested scopes with what the client may have.
// An empty request gets the client's full allowance. The result is empty when
// nothing requested is allowed.
func grantScope(requested, allowed string) string {
	allowedSet := map[string]bool{}
	for _, s := range splitOAuthList(allowed) {
		allowedSet[s] = true
	}
	want := splitOAuthList(requested)
	if len(want) == 0 {
		want = splitOAuthList(allowed)
	}
	var out []string
	seen := map[string]bool{}
	for _, s := range want {
		if allowedSet[s] && !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

// OAuthIssuerURL is this backend's OAuth issuer (authorization server) URL.
func OAuthIssuerURL(c *gin.Context) string { return oauthIssuerURL(c) }

func oauthIssuerURL(c *gin.Context) string {
	if v := strings.TrimRight(strings.TrimSpace(os.Getenv("OAUTH_ISSUER_URL")), "/"); v != "" {
		return v
	}
	scheme := "http"
	if c.Request.TLS != nil || strings.EqualFold(c.GetHeader("X-Forwarded-Proto"), "https") {
		scheme = "https"
	}
	host := c.Request.Host
	if fh := strings.TrimSpace(strings.Split(c.GetHeader("X-Forwarded-Host"), ",")[0]); fh != "" {
		host = fh
	}
	return fmt.Sprintf("%s://%s", scheme, host)
}

func dynamicRegistrationEnabled() bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv("OAUTH_DCR_ENABLED")))
	return v != "false" && v != "0" && v != "no"
}

// SeedDefaultOAuthClients creates the default client used by the MCP server
// for password/refresh grants. Its secret comes from OAUTH_MCP_CLIENT_SECRET
// when set (and is rotated to it on start), otherwise the development default.
// The default client is never bound to a user, so client_credentials is
// refused for it: create a dedicated, user-bound client for service agents.
func SeedDefaultOAuthClients(db *gorm.DB) {
	if !db.Migrator().HasTable(&models.OAuthClient{}) {
		return
	}
	envSecret := strings.TrimSpace(os.Getenv("OAUTH_MCP_CLIENT_SECRET"))
	var existing models.OAuthClient
	err := db.Where("client_id = ?", defaultMCPClientID).First(&existing).Error
	if err == nil {
		if envSecret != "" && !clientSecretMatches(existing.ClientSecret, envSecret) {
			db.Model(&existing).Update("client_secret", hashClientSecret(envSecret))
		}
		return
	}
	secret := envSecret
	if secret == "" {
		secret = defaultMCPClientSecret
	}
	client := models.OAuthClient{
		ClientID:     defaultMCPClientID,
		ClientSecret: hashClientSecret(secret),
		ClientName:   "TruERP MCP Server Client",
		RedirectURIs: "http://localhost:3000/callback,http://localhost:8089/callback,http://127.0.0.1:8089/callback,https://oauth.pstmn.io/v1/callback,http://localhost:8088/api/v1/oauth/callback",
		GrantTypes:   "authorization_code,client_credentials,refresh_token,password",
		Scopes:       "read write admin erp",
		IsPublic:     false,
	}
	if err := db.Create(&client).Error; err != nil {
		fmt.Printf("SeedDefaultOAuthClients error: %v\n", err)
	}
}

// extractClientCredentials extracts client_id and client_secret from Basic Auth or form/JSON body
func extractClientCredentials(c *gin.Context) (clientID string, clientSecret string) {
	// 1. Check HTTP Basic Authentication Header (RFC 6749 §2.3.1: form-encoded)
	if u, p, ok := c.Request.BasicAuth(); ok {
		if du, err := url.QueryUnescape(u); err == nil {
			u = du
		}
		if dp, err := url.QueryUnescape(p); err == nil {
			p = dp
		}
		return u, p
	}
	// 2. Check form/query
	clientID = c.PostForm("client_id")
	clientSecret = c.PostForm("client_secret")
	if clientID == "" {
		clientID = c.Query("client_id")
	}
	return clientID, clientSecret
}

func oauthError(c *gin.Context, status int, code, desc string) {
	c.Header("Cache-Control", "no-store")
	c.JSON(status, gin.H{"error": code, "error_description": desc})
}

// authenticateClient loads the client and checks its secret (confidential
// clients) and that it may use the grant. It writes the error response and
// returns nil on failure.
func authenticateClient(c *gin.Context, clientID, clientSecret, grant string) *models.OAuthClient {
	if clientID == "" {
		oauthError(c, http.StatusUnauthorized, "invalid_client", "client_id is required")
		return nil
	}
	var client models.OAuthClient
	if err := utils.DB.Where("client_id = ?", clientID).First(&client).Error; err != nil {
		oauthError(c, http.StatusUnauthorized, "invalid_client", "Unknown client_id")
		return nil
	}
	if isConfidentialClient(&client) {
		if !clientSecretMatches(client.ClientSecret, clientSecret) {
			c.Header("WWW-Authenticate", `Basic realm="truerp-oauth"`)
			oauthError(c, http.StatusUnauthorized, "invalid_client", "Invalid client_secret")
			return nil
		}
		// Upgrade a legacy plaintext secret to the hashed form.
		if !strings.HasPrefix(client.ClientSecret, hashedSecretPrefix) {
			utils.DB.Model(&client).Update("client_secret", hashClientSecret(clientSecret))
		}
	}
	if !clientAllowsGrant(&client, grant) {
		oauthError(c, http.StatusBadRequest, "unauthorized_client", fmt.Sprintf("This client may not use the %s grant", grant))
		return nil
	}
	return &client
}

// OAuthDiscovery handles RFC 8414 OAuth 2.0 Authorization Server Metadata
func OAuthDiscovery(c *gin.Context) {
	baseURL := oauthIssuerURL(c)
	meta := gin.H{
		"issuer":                                     baseURL,
		"authorization_endpoint":                     baseURL + "/api/v1/oauth/authorize",
		"token_endpoint":                             baseURL + "/api/v1/oauth/token",
		"userinfo_endpoint":                          baseURL + "/api/v1/oauth/userinfo",
		"revocation_endpoint":                        baseURL + "/api/v1/oauth/revoke",
		"response_types_supported":                   []string{"code"},
		"response_modes_supported":                   []string{"query"},
		"grant_types_supported":                      []string{"authorization_code", "client_credentials", "refresh_token", "password"},
		"token_endpoint_auth_methods_supported":      []string{"client_secret_basic", "client_secret_post", "none"},
		"revocation_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post", "none"},
		"code_challenge_methods_supported":           []string{"S256", "plain"},
		"scopes_supported":                           oauthKnownScopes,
	}
	if dynamicRegistrationEnabled() {
		meta["registration_endpoint"] = baseURL + "/api/v1/oauth/register"
	}
	c.JSON(http.StatusOK, meta)
}

// ---------------------------------------------------------------------------
// Authorization endpoint
// ---------------------------------------------------------------------------

type authorizeRequest struct {
	ClientID            string
	RedirectURI         string
	ResponseType        string
	State               string
	Scope               string
	CodeChallenge       string
	CodeChallengeMethod string
	Resource            string
}

func readAuthorizeRequest(c *gin.Context) authorizeRequest {
	get := func(k string) string {
		if v := c.Query(k); v != "" {
			return v
		}
		return c.PostForm(k)
	}
	return authorizeRequest{
		ClientID:            get("client_id"),
		RedirectURI:         get("redirect_uri"),
		ResponseType:        get("response_type"),
		State:               get("state"),
		Scope:               get("scope"),
		CodeChallenge:       get("code_challenge"),
		CodeChallengeMethod: get("code_challenge_method"),
		Resource:            get("resource"),
	}
}

// redirectWithParams sends the browser back to the client with query params.
func redirectWithParams(c *gin.Context, redirectURI string, params map[string]string) {
	parsed, err := url.Parse(redirectURI)
	if err != nil {
		c.String(http.StatusBadRequest, "invalid redirect_uri")
		return
	}
	q := parsed.Query()
	for k, v := range params {
		if v != "" {
			q.Set(k, v)
		}
	}
	parsed.RawQuery = q.Encode()
	c.Redirect(http.StatusFound, parsed.String())
}

func wantsJSON(c *gin.Context) bool {
	return c.ContentType() == "application/json" || strings.Contains(c.GetHeader("Accept"), "application/json")
}

// authorizeErrorPage shows an error that must not be sent to an unverified
// redirect_uri (unknown client, unregistered redirect URI).
func authorizeErrorPage(c *gin.Context, status int, code, desc string) {
	if wantsJSON(c) {
		oauthError(c, status, code, desc)
		return
	}
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Status(status)
	t := template.Must(template.New("err").Parse(`<!DOCTYPE html><html lang="en"><head><meta charset="UTF-8"><meta name="viewport" content="width=device-width, initial-scale=1.0"><title>TruERP — Authorization error</title>
<style>body{font-family:-apple-system,BlinkMacSystemFont,"Segoe UI",Roboto,sans-serif;background:#0f172a;color:#f8fafc;display:flex;min-height:100vh;align-items:center;justify-content:center;padding:1.5rem;margin:0}.card{background:#1e293b;border:1px solid #334155;border-radius:1rem;max-width:440px;padding:2rem}h2{margin:0 0 .75rem;font-size:1.1rem}p{color:#94a3b8;line-height:1.5;font-size:.9rem}code{color:#fca5a5}</style></head>
<body><div class="card"><h2>Authorization failed</h2><p><code>{{.Code}}</code></p><p>{{.Desc}}</p></div></body></html>`))
	_ = t.Execute(c.Writer, map[string]string{"Code": code, "Desc": desc})
}

var authorizeTemplate = template.Must(template.New("authorize").Parse(`<!DOCTYPE html>
<html lang="en">
<head>
  <meta charset="UTF-8">
  <meta name="viewport" content="width=device-width, initial-scale=1.0">
  <title>TruERP — Authorize {{.ClientName}}</title>
  <style>
    * { box-sizing: border-box; margin: 0; padding: 0; }
    body {
      font-family: -apple-system, BlinkMacSystemFont, "Segoe UI", Roboto, Helvetica, Arial, sans-serif;
      background: linear-gradient(135deg, #0f172a 0%, #1e1b4b 100%);
      color: #f8fafc; min-height: 100vh; display: flex; align-items: center; justify-content: center; padding: 1.5rem;
    }
    .card {
      background: rgba(30, 41, 59, 0.85); backdrop-filter: blur(16px);
      border: 1px solid rgba(255, 255, 255, 0.1); border-radius: 1rem;
      width: 100%; max-width: 440px; padding: 2.5rem; box-shadow: 0 25px 50px -12px rgba(0, 0, 0, 0.5);
    }
    .brand { display: flex; align-items: center; gap: 0.75rem; margin-bottom: 1.5rem; }
    .brand-logo {
      width: 40px; height: 40px; border-radius: 8px; background: linear-gradient(135deg, #6366f1 0%, #a855f7 100%);
      display: flex; align-items: center; justify-content: center; font-weight: 700; font-size: 1.25rem; color: #fff;
    }
    .brand-title { font-size: 1.25rem; font-weight: 700; letter-spacing: -0.02em; }
    h2 { font-size: 1.15rem; font-weight: 600; margin-bottom: 0.5rem; }
    p.desc { font-size: 0.875rem; color: #94a3b8; margin-bottom: 1.25rem; line-height: 1.5; }
    .error { background: rgba(239, 68, 68, 0.12); border: 1px solid rgba(239, 68, 68, 0.4); color: #fecaca;
      border-radius: 0.5rem; padding: 0.65rem 0.875rem; font-size: 0.8125rem; margin-bottom: 1rem; }
    .scopes-box { background: rgba(15, 23, 42, 0.6); border: 1px solid rgba(255, 255, 255, 0.05);
      border-radius: 0.5rem; padding: 0.75rem 1rem; margin-bottom: 1.5rem; font-size: 0.8125rem; }
    .scopes-title { font-size: 0.75rem; text-transform: uppercase; color: #64748b; font-weight: 600; margin-bottom: 0.4rem; }
    .scope-item { display: flex; align-items: flex-start; gap: 0.55rem; color: #cbd5e1; margin: 0.45rem 0; line-height: 1.35; }
    .scope-item input { margin-top: 0.15rem; accent-color: #6366f1; }
    .scope-item b { color: #f1f5f9; font-weight: 600; }
    .form-group { margin-bottom: 1rem; }
    label.field { display: block; font-size: 0.8125rem; font-weight: 500; color: #cbd5e1; margin-bottom: 0.35rem; }
    input[type="email"], input[type="password"], input[type="text"] {
      width: 100%; background: #0f172a; border: 1px solid #334155; border-radius: 0.5rem;
      padding: 0.65rem 0.875rem; color: #fff; font-size: 0.9375rem; outline: none; transition: border-color 0.2s;
    }
    input:focus { border-color: #6366f1; }
    .actions { display: flex; gap: 0.75rem; margin-top: 1.5rem; }
    button { flex: 1; padding: 0.75rem 1rem; border-radius: 0.5rem; font-weight: 600; font-size: 0.875rem; cursor: pointer; border: none; }
    button.btn-primary { background: linear-gradient(135deg, #6366f1 0%, #4f46e5 100%); color: #ffffff; }
    button.btn-secondary { background: rgba(51, 65, 85, 0.5); color: #cbd5e1; }
    .redirect { font-size: 0.75rem; color: #64748b; margin-top: 1rem; word-break: break-all; }
  </style>
</head>
<body>
  <div class="card">
    <div class="brand">
      <div class="brand-logo">T</div>
      <div class="brand-title">TruERP Authorization</div>
    </div>
    <h2>Sign in &amp; grant access</h2>
    <p class="desc"><strong style="color: #f1f5f9;">{{.ClientName}}</strong> wants to connect to your TruERP account. It will act as you, limited to what you allow below.</p>
    {{if .Error}}<div class="error">{{.Error}}</div>{{end}}

    <form method="POST" action="">
      <input type="hidden" name="client_id" value="{{.ClientID}}">
      <input type="hidden" name="redirect_uri" value="{{.RedirectURI}}">
      <input type="hidden" name="response_type" value="code">
      <input type="hidden" name="state" value="{{.State}}">
      <input type="hidden" name="scope" value="{{.Scope}}">
      <input type="hidden" name="code_challenge" value="{{.CodeChallenge}}">
      <input type="hidden" name="code_challenge_method" value="{{.CodeChallengeMethod}}">
      <input type="hidden" name="resource" value="{{.Resource}}">
      <input type="hidden" name="scope_choice" value="1">

      <div class="scopes-box">
        <div class="scopes-title">Permissions</div>
        {{range .Scopes}}
        <label class="scope-item"><input type="checkbox" name="grant_scope" value="{{.Name}}"{{if ne .Name "admin"}} checked{{end}}> <span><b>{{.Name}}</b> — {{.Desc}}</span></label>
        {{end}}
      </div>

      <div class="form-group">
        <label class="field" for="email">Account email</label>
        <input type="email" id="email" name="email" required placeholder="you@example.com" autocomplete="username" value="{{.Email}}">
      </div>
      <div class="form-group">
        <label class="field" for="password">Password</label>
        <input type="password" id="password" name="password" required placeholder="••••••••" autocomplete="current-password">
      </div>
      <div class="form-group">
        <label class="field" for="totp_code">2FA code (if enabled)</label>
        <input type="text" id="totp_code" name="totp_code" placeholder="6-digit code" autocomplete="one-time-code" inputmode="numeric">
      </div>

      <div class="actions">
        <button type="submit" name="decision" value="deny" class="btn-secondary" formnovalidate>Deny</button>
        <button type="submit" name="decision" value="allow" class="btn-primary">Authorize</button>
      </div>
      <p class="redirect">You will be returned to {{.RedirectHost}}</p>
    </form>
  </div>
</body>
</html>`))

type scopeView struct{ Name, Desc string }

func renderAuthorizeForm(c *gin.Context, status int, client *models.OAuthClient, req authorizeRequest, scope, errMsg, email string) {
	var scopes []scopeView
	for _, s := range splitOAuthList(scope) {
		scopes = append(scopes, scopeView{Name: s, Desc: oauthScopeDescriptions[s]})
	}
	redirectHost := req.RedirectURI
	if u, err := url.Parse(req.RedirectURI); err == nil && u.Host != "" {
		redirectHost = u.Scheme + "://" + u.Host
	}
	c.Header("Content-Type", "text/html; charset=utf-8")
	c.Header("X-Frame-Options", "DENY")
	c.Header("Content-Security-Policy", "frame-ancestors 'none'")
	c.Header("Cache-Control", "no-store")
	c.Header("Referrer-Policy", "no-referrer")
	c.Status(status)
	_ = authorizeTemplate.Execute(c.Writer, map[string]interface{}{
		"ClientID":            client.ClientID,
		"ClientName":          client.ClientName,
		"RedirectURI":         req.RedirectURI,
		"RedirectHost":        redirectHost,
		"State":               req.State,
		"Scope":               scope,
		"Scopes":              scopes,
		"CodeChallenge":       req.CodeChallenge,
		"CodeChallengeMethod": req.CodeChallengeMethod,
		"Resource":            req.Resource,
		"Error":               errMsg,
		"Email":               email,
	})
}

// OAuthAuthorize handles GET (consent page) and POST (sign-in + consent) for
// the authorization code flow.
func OAuthAuthorize(c *gin.Context) {
	req := readAuthorizeRequest(c)

	if req.ClientID == "" {
		authorizeErrorPage(c, http.StatusBadRequest, "invalid_request", "client_id is required")
		return
	}
	var client models.OAuthClient
	if err := utils.DB.Where("client_id = ?", req.ClientID).First(&client).Error; err != nil {
		authorizeErrorPage(c, http.StatusBadRequest, "invalid_client", "Unknown client_id. If you connected before, remove and add the connector again so it can re-register.")
		return
	}

	// Resolve and verify the redirect URI before anything is sent to it.
	if req.RedirectURI == "" {
		uris := splitOAuthList(client.RedirectURIs)
		if len(uris) != 1 {
			authorizeErrorPage(c, http.StatusBadRequest, "invalid_request", "redirect_uri is required")
			return
		}
		req.RedirectURI = uris[0]
	}
	if !redirectURIRegistered(&client, req.RedirectURI) {
		authorizeErrorPage(c, http.StatusBadRequest, "invalid_request", "redirect_uri is not registered for this client")
		return
	}

	// From here on, errors go back to the client's redirect URI.
	fail := func(code, desc string) {
		if wantsJSON(c) {
			oauthError(c, http.StatusBadRequest, code, desc)
			return
		}
		redirectWithParams(c, req.RedirectURI, map[string]string{"error": code, "error_description": desc, "state": req.State})
	}
	if req.ResponseType != "" && req.ResponseType != "code" {
		fail("unsupported_response_type", "Only response_type=code is supported")
		return
	}
	if !clientAllowsGrant(&client, "authorization_code") {
		fail("unauthorized_client", "This client may not use the authorization code flow")
		return
	}
	method := strings.ToUpper(req.CodeChallengeMethod)
	if req.CodeChallenge != "" && method != "" && method != "S256" && method != "PLAIN" {
		fail("invalid_request", "code_challenge_method must be S256 or plain")
		return
	}
	if !isConfidentialClient(&client) && (req.CodeChallenge == "" || method != "S256") {
		fail("invalid_request", "Public clients must use PKCE with code_challenge_method=S256")
		return
	}
	scope := grantScope(req.Scope, strings.Join(oauthKnownScopes, " "))
	scope = grantScope(scope, client.Scopes)
	if scope == "" {
		fail("invalid_scope", "None of the requested scopes are allowed for this client")
		return
	}

	if c.Request.Method == http.MethodGet {
		renderAuthorizeForm(c, http.StatusOK, &client, req, scope, "", "")
		return
	}

	// POST: authenticate the user and record their consent.
	var email, password, totpCode, decision string
	var chosen []string
	scopeChoice := false
	if c.ContentType() == "application/json" {
		var body struct {
			Email    string `json:"email"`
			Password string `json:"password"`
			TotpCode string `json:"totp_code"`
		}
		if err := c.ShouldBindJSON(&body); err == nil {
			email, password, totpCode = body.Email, body.Password, body.TotpCode
		}
	} else {
		email = c.PostForm("email")
		password = c.PostForm("password")
		totpCode = c.PostForm("totp_code")
		decision = c.PostForm("decision")
		scopeChoice = c.PostForm("scope_choice") == "1"
		chosen = c.PostFormArray("grant_scope")
	}

	if decision == "deny" {
		redirectWithParams(c, req.RedirectURI, map[string]string{"error": "access_denied", "error_description": "The user denied access", "state": req.State})
		return
	}

	retry := func(status int, msg string) {
		if wantsJSON(c) {
			oauthError(c, status, "access_denied", msg)
			return
		}
		renderAuthorizeForm(c, status, &client, req, scope, msg, email)
	}

	if email == "" || password == "" {
		retry(http.StatusBadRequest, "Email and password are required")
		return
	}

	var user models.User
	if err := utils.DB.Where("LOWER(email) = LOWER(?)", strings.TrimSpace(email)).First(&user).Error; err != nil {
		retry(http.StatusUnauthorized, "Invalid email or password")
		return
	}
	if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(password)); err != nil {
		retry(http.StatusUnauthorized, "Invalid email or password")
		return
	}
	if !user.IsActive {
		retry(http.StatusForbidden, "This account is inactive")
		return
	}
	if user.TwoFactorEnabled {
		if totpCode == "" || !totp.Validate(totpCode, user.TotpSecret) {
			retry(http.StatusUnauthorized, "Invalid or missing two-factor authentication code")
			return
		}
	}

	// The user may untick scopes on the consent form.
	if scopeChoice {
		scope = grantScope(strings.Join(chosen, " "), scope)
		if scope == "" {
			retry(http.StatusBadRequest, "Select at least one permission, or choose Deny")
			return
		}
	}

	codeBytes := make([]byte, 32)
	if _, err := rand.Read(codeBytes); err != nil {
		oauthError(c, http.StatusInternalServerError, "server_error", "Failed to generate authorization code")
		return
	}
	authCode := hex.EncodeToString(codeBytes)

	codeRecord := models.OAuthCode{
		Code:                authCode,
		ClientID:            client.ClientID,
		UserID:              user.ID,
		StoreID:             user.StoreID,
		RedirectURI:         req.RedirectURI,
		Scope:               scope,
		CodeChallenge:       req.CodeChallenge,
		CodeChallengeMethod: method,
		ExpiresAt:           time.Now().Add(oauthCodeTTL),
		Used:                false,
	}
	if err := utils.DB.Create(&codeRecord).Error; err != nil {
		oauthError(c, http.StatusInternalServerError, "server_error", "Database error saving code")
		return
	}

	if wantsJSON(c) {
		c.JSON(http.StatusOK, gin.H{"code": authCode, "state": req.State, "redirect_uri": req.RedirectURI, "scope": scope})
		return
	}
	redirectWithParams(c, req.RedirectURI, map[string]string{"code": authCode, "state": req.State})
}

// ---------------------------------------------------------------------------
// Token endpoint
// ---------------------------------------------------------------------------

func writeTokenResponse(c *gin.Context, user *models.User, clientID, scope string, withRefresh bool) {
	if scope == "" {
		scope = "read"
	}
	accessToken, err := utils.GenerateOAuthToken(user.ID, user.Name, user.Email, user.Role, user.StoreID, clientID, scope)
	if err != nil {
		oauthError(c, http.StatusInternalServerError, "server_error", "Failed to create access token")
		return
	}
	resp := gin.H{
		"access_token": accessToken,
		"token_type":   "Bearer",
		"expires_in":   int(utils.OAuthAccessTokenTTL.Seconds()),
		"scope":        scope,
	}
	if withRefresh {
		refresh, _ := generateRandomSecret(32)
		rf := models.OAuthRefreshToken{
			Token:     refresh,
			ClientID:  clientID,
			UserID:    user.ID,
			StoreID:   user.StoreID,
			Scope:     scope,
			ExpiresAt: time.Now().Add(oauthRefreshTokenTTL),
		}
		if err := utils.DB.Create(&rf).Error; err != nil {
			oauthError(c, http.StatusInternalServerError, "server_error", "Failed to store refresh token")
			return
		}
		resp["refresh_token"] = refresh
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Pragma", "no-cache")
	c.JSON(http.StatusOK, resp)
}

// OAuthToken handles POST /api/v1/oauth/token for all standard grant types
func OAuthToken(c *gin.Context) {
	grantType := c.PostForm("grant_type")
	code := c.PostForm("code")
	redirectURI := c.PostForm("redirect_uri")
	codeVerifier := c.PostForm("code_verifier")
	refreshToken := c.PostForm("refresh_token")
	username := c.PostForm("username")
	if username == "" {
		username = c.PostForm("email")
	}
	password := c.PostForm("password")
	totpCode := c.PostForm("totp_code")
	scope := c.PostForm("scope")
	clientID, clientSecret := extractClientCredentials(c)

	// Fallback to JSON payload if form is empty
	if grantType == "" && c.ContentType() == "application/json" {
		var req map[string]string
		if err := c.ShouldBindJSON(&req); err == nil {
			grantType = req["grant_type"]
			code = req["code"]
			redirectURI = req["redirect_uri"]
			codeVerifier = req["code_verifier"]
			refreshToken = req["refresh_token"]
			username = req["username"]
			if username == "" {
				username = req["email"]
			}
			password = req["password"]
			totpCode = req["totp_code"]
			scope = req["scope"]
			if clientID == "" {
				clientID, clientSecret = req["client_id"], req["client_secret"]
			}
		}
	}

	if grantType == "" {
		oauthError(c, http.StatusBadRequest, "invalid_request", "grant_type is required")
		return
	}

	switch grantType {
	case "authorization_code":
		client := authenticateClient(c, clientID, clientSecret, grantType)
		if client == nil {
			return
		}
		if code == "" {
			oauthError(c, http.StatusBadRequest, "invalid_request", "code is required")
			return
		}
		var codeRecord models.OAuthCode
		if err := utils.DB.Where("code = ?", code).First(&codeRecord).Error; err != nil {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Invalid or expired authorization code")
			return
		}
		if codeRecord.ClientID != client.ClientID {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Authorization code was issued to another client")
			return
		}
		if time.Now().After(codeRecord.ExpiresAt) {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Authorization code expired")
			return
		}
		if redirectURI != "" && codeRecord.RedirectURI != redirectURI {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "redirect_uri mismatch")
			return
		}
		if codeRecord.CodeChallenge != "" {
			if codeVerifier == "" || !verifyCodeChallenge(codeVerifier, codeRecord.CodeChallenge, codeRecord.CodeChallengeMethod) {
				oauthError(c, http.StatusBadRequest, "invalid_grant", "PKCE verification failed")
				return
			}
		}
		// Single use, even under concurrent redemption.
		res := utils.DB.Model(&models.OAuthCode{}).Where("id = ? AND used = ?", codeRecord.ID, false).Update("used", true)
		if res.Error != nil || res.RowsAffected == 0 {
			// RFC 6749 §4.1.2: a replayed code revokes what it issued.
			utils.DB.Model(&models.OAuthRefreshToken{}).
				Where("client_id = ? AND user_id = ? AND created_at >= ?", codeRecord.ClientID, codeRecord.UserID, codeRecord.CreatedAt).
				Update("revoked", true)
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Authorization code has already been used")
			return
		}
		var user models.User
		if err := utils.DB.First(&user, "id = ?", codeRecord.UserID).Error; err != nil || !user.IsActive {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Associated user account is unavailable")
			return
		}
		writeTokenResponse(c, &user, client.ClientID, codeRecord.Scope, clientAllowsGrant(client, "refresh_token"))

	case "refresh_token":
		client := authenticateClient(c, clientID, clientSecret, grantType)
		if client == nil {
			return
		}
		if refreshToken == "" {
			oauthError(c, http.StatusBadRequest, "invalid_request", "refresh_token is required")
			return
		}
		var rf models.OAuthRefreshToken
		if err := utils.DB.Where("token = ? AND revoked = ?", refreshToken, false).First(&rf).Error; err != nil {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Invalid or revoked refresh token")
			return
		}
		if rf.ClientID != client.ClientID {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Refresh token was issued to another client")
			return
		}
		if time.Now().After(rf.ExpiresAt) {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Refresh token expired")
			return
		}
		// A refresh may narrow, never widen, the original scope.
		newScope := rf.Scope
		if strings.TrimSpace(scope) != "" {
			newScope = grantScope(scope, rf.Scope)
			if newScope == "" {
				oauthError(c, http.StatusBadRequest, "invalid_scope", "Requested scope exceeds the original grant")
				return
			}
		}
		var user models.User
		if err := utils.DB.First(&user, "id = ?", rf.UserID).Error; err != nil || !user.IsActive {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "User is inactive or not found")
			return
		}
		// Rotate: the presented token stops working.
		res := utils.DB.Model(&models.OAuthRefreshToken{}).Where("id = ? AND revoked = ?", rf.ID, false).Update("revoked", true)
		if res.Error != nil || res.RowsAffected == 0 {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Invalid or revoked refresh token")
			return
		}
		writeTokenResponse(c, &user, client.ClientID, newScope, true)

	case "client_credentials":
		client := authenticateClient(c, clientID, clientSecret, grantType)
		if client == nil {
			return
		}
		if !isConfidentialClient(client) {
			oauthError(c, http.StatusUnauthorized, "invalid_client", "client_credentials requires a confidential client with a secret")
			return
		}
		if client.UserID == nil || *client.UserID == uuid.Nil {
			oauthError(c, http.StatusBadRequest, "unauthorized_client",
				"This client is not bound to a user. Bind it to a dedicated service user (PATCH /api/v1/oauth/clients/:id with user_id) before using client_credentials")
			return
		}
		var user models.User
		if err := utils.DB.First(&user, "id = ?", *client.UserID).Error; err != nil || !user.IsActive {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "The user bound to this client is inactive or missing")
			return
		}
		if client.StoreID != nil && *client.StoreID != uuid.Nil {
			user.StoreID = client.StoreID
		}
		granted := grantScope(scope, client.Scopes)
		if granted == "" {
			oauthError(c, http.StatusBadRequest, "invalid_scope", "None of the requested scopes are allowed for this client")
			return
		}
		writeTokenResponse(c, &user, client.ClientID, granted, false)

	case "password":
		client := authenticateClient(c, clientID, clientSecret, grantType)
		if client == nil {
			return
		}
		if username == "" || password == "" {
			oauthError(c, http.StatusBadRequest, "invalid_request", "username and password are required")
			return
		}
		var user models.User
		if err := utils.DB.Where("LOWER(email) = LOWER(?)", strings.TrimSpace(username)).First(&user).Error; err != nil {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Invalid credentials")
			return
		}
		if err := bcrypt.CompareHashAndPassword([]byte(user.Password), []byte(password)); err != nil {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Invalid credentials")
			return
		}
		if !user.IsActive {
			oauthError(c, http.StatusBadRequest, "invalid_grant", "Account is deactivated")
			return
		}
		if user.TwoFactorEnabled {
			if totpCode == "" || !totp.Validate(totpCode, user.TotpSecret) {
				oauthError(c, http.StatusBadRequest, "invalid_grant", "Invalid or missing two-factor code")
				return
			}
		}
		granted := grantScope(grantScope(scope, strings.Join(oauthKnownScopes, " ")), client.Scopes)
		if granted == "" {
			oauthError(c, http.StatusBadRequest, "invalid_scope", "None of the requested scopes are allowed for this client")
			return
		}
		writeTokenResponse(c, &user, client.ClientID, granted, clientAllowsGrant(client, "refresh_token"))

	default:
		oauthError(c, http.StatusBadRequest, "unsupported_grant_type", fmt.Sprintf("Grant type %s is not supported", grantType))
	}
}

// OAuthUserInfo returns user claims for authenticated OAuth Bearer token
func OAuthUserInfo(c *gin.Context) {
	userID, ok := c.Get("actor_user_id")
	if !ok {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}

	userName, _ := c.Get("user_name")
	email, _ := c.Get("email")
	role, _ := c.Get("role")
	storeID, _ := currentStoreID(c)

	resp := gin.H{
		"sub":      userID,
		"name":     userName,
		"email":    email,
		"role":     role,
		"store_id": storeID,
	}
	if scope := c.GetString("oauth_scope"); scope != "" {
		resp["scope"] = scope
		resp["client_id"] = c.GetString("oauth_client_id")
	}
	c.JSON(http.StatusOK, resp)
}

// OAuthRevoke revokes an issued refresh token (RFC 7009). Access tokens are
// short-lived JWTs and expire on their own. Always answers 200.
func OAuthRevoke(c *gin.Context) {
	token := c.PostForm("token")
	if token == "" {
		var req struct {
			Token string `json:"token"`
		}
		_ = c.ShouldBindJSON(&req)
		token = req.Token
	}
	clientID, _ := extractClientCredentials(c)

	if token != "" {
		q := utils.DB.Model(&models.OAuthRefreshToken{}).Where("token = ?", token)
		if clientID != "" {
			q = q.Where("client_id = ?", clientID)
		}
		q.Update("revoked", true)
	}
	c.JSON(http.StatusOK, gin.H{"status": "ok"})
}

// ---------------------------------------------------------------------------
// Dynamic client registration (RFC 7591)
// ---------------------------------------------------------------------------

// OAuthRegister lets an MCP client (ChatGPT, Claude, Gemini CLI, …) register
// itself. Registered clients may only use the authorization code flow, so
// every token still requires a user to sign in and consent. Disable with
// OAUTH_DCR_ENABLED=false.
func OAuthRegister(c *gin.Context) {
	if !dynamicRegistrationEnabled() {
		oauthError(c, http.StatusForbidden, "access_denied", "Dynamic client registration is disabled")
		return
	}
	var req struct {
		RedirectURIs            []string `json:"redirect_uris"`
		ClientName              string   `json:"client_name"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
		GrantTypes              []string `json:"grant_types"`
		ResponseTypes           []string `json:"response_types"`
		Scope                   string   `json:"scope"`
		ClientURI               string   `json:"client_uri"`
		LogoURI                 string   `json:"logo_uri"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		oauthError(c, http.StatusBadRequest, "invalid_client_metadata", "Body must be JSON client metadata")
		return
	}
	if len(req.RedirectURIs) == 0 || len(req.RedirectURIs) > 10 {
		oauthError(c, http.StatusBadRequest, "invalid_redirect_uri", "Provide 1 to 10 redirect_uris")
		return
	}
	for _, u := range req.RedirectURIs {
		if len(u) > 500 || !validRedirectURIForRegistration(u) || strings.ContainsAny(u, ", \n\t") {
			oauthError(c, http.StatusBadRequest, "invalid_redirect_uri", "Redirect URIs must be https, http loopback, or a private-use scheme: "+u)
			return
		}
	}

	grants := []string{"authorization_code", "refresh_token"}
	for _, g := range req.GrantTypes {
		if g != "authorization_code" && g != "refresh_token" {
			oauthError(c, http.StatusBadRequest, "invalid_client_metadata", "Only authorization_code and refresh_token grants can be registered dynamically")
			return
		}
	}
	for _, rt := range req.ResponseTypes {
		if rt != "code" {
			oauthError(c, http.StatusBadRequest, "invalid_client_metadata", "Only response_type code is supported")
			return
		}
	}

	authMethod := req.TokenEndpointAuthMethod
	switch authMethod {
	case "":
		authMethod = "client_secret_basic"
	case "none", "client_secret_basic", "client_secret_post":
	default:
		oauthError(c, http.StatusBadRequest, "invalid_client_metadata", "token_endpoint_auth_method must be none, client_secret_basic or client_secret_post")
		return
	}

	scope := grantScope(req.Scope, strings.Join(oauthKnownScopes, " "))
	if scope == "" {
		scope = "read write"
	}

	name := strings.TrimSpace(req.ClientName)
	if name == "" {
		name = "MCP client"
	}
	if len(name) > 120 {
		name = name[:120]
	}

	idPart, _ := generateRandomSecret(18)
	client := models.OAuthClient{
		ClientID:     "dcr_" + idPart,
		ClientName:   name,
		RedirectURIs: strings.Join(req.RedirectURIs, ","),
		GrantTypes:   strings.Join(grants, ","),
		Scopes:       scope,
		IsPublic:     authMethod == "none",
	}
	var secret string
	if !client.IsPublic {
		secret, _ = generateRandomSecret(32)
		client.ClientSecret = hashClientSecret(secret)
	}
	if err := utils.DB.Create(&client).Error; err != nil {
		oauthError(c, http.StatusInternalServerError, "server_error", "Failed to register client")
		return
	}

	resp := gin.H{
		"client_id":                  client.ClientID,
		"client_id_issued_at":        client.CreatedAt.Unix(),
		"client_name":                client.ClientName,
		"redirect_uris":              req.RedirectURIs,
		"grant_types":                grants,
		"response_types":             []string{"code"},
		"token_endpoint_auth_method": authMethod,
		"scope":                      scope,
	}
	if secret != "" {
		resp["client_secret"] = secret
		resp["client_secret_expires_at"] = 0
	}
	c.Header("Cache-Control", "no-store")
	c.JSON(http.StatusCreated, resp)
}

// ---------------------------------------------------------------------------
// Client management (super admin)
// ---------------------------------------------------------------------------

type oauthClientView struct {
	models.OAuthClient
	HasSecret bool `json:"has_secret"`
}

func viewOAuthClient(c models.OAuthClient) oauthClientView {
	v := oauthClientView{OAuthClient: c, HasSecret: c.ClientSecret != ""}
	v.ClientSecret = ""
	return v
}

// ListOAuthClients lists all registered OAuth clients (super admin). Secrets
// are never returned.
func ListOAuthClients(c *gin.Context) {
	var clients []models.OAuthClient
	if err := utils.DB.Order("created_at DESC").Find(&clients).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	out := make([]oauthClientView, 0, len(clients))
	for _, cl := range clients {
		out = append(out, viewOAuthClient(cl))
	}
	c.JSON(http.StatusOK, out)
}

// validateClientBinding checks the optional user/store a client acts as.
func validateClientBinding(userID, storeID *string) (*uuid.UUID, *uuid.UUID, string) {
	var uid, sid *uuid.UUID
	if userID != nil && strings.TrimSpace(*userID) != "" {
		id, err := uuid.Parse(strings.TrimSpace(*userID))
		if err != nil {
			return nil, nil, "user_id must be a UUID"
		}
		var user models.User
		if err := utils.DB.Select("id", "is_active").First(&user, "id = ?", id).Error; err != nil {
			return nil, nil, "user_id does not match a user"
		}
		uid = &id
	}
	if storeID != nil && strings.TrimSpace(*storeID) != "" {
		id, err := uuid.Parse(strings.TrimSpace(*storeID))
		if err != nil {
			return nil, nil, "store_id must be a UUID"
		}
		sid = &id
	}
	return uid, sid, ""
}

func validGrantTypes(s string) bool {
	for _, g := range splitOAuthList(s) {
		switch g {
		case "authorization_code", "client_credentials", "refresh_token", "password":
		default:
			return false
		}
	}
	return true
}

// CreateOAuthClient registers a new OAuth client application (super admin).
// The plaintext client_secret is returned only in this response.
func CreateOAuthClient(c *gin.Context) {
	var input struct {
		ClientID     string  `json:"client_id"`
		ClientSecret string  `json:"client_secret"`
		ClientName   string  `json:"client_name" binding:"required"`
		RedirectURIs string  `json:"redirect_uris"`
		GrantTypes   string  `json:"grant_types"`
		Scopes       string  `json:"scopes"`
		IsPublic     bool    `json:"is_public"`
		UserID       *string `json:"user_id"`
		StoreID      *string `json:"store_id"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	clientID := strings.TrimSpace(input.ClientID)
	if clientID == "" {
		idHex, _ := generateRandomSecret(16)
		clientID = "client_" + idHex
	}

	grantTypes := input.GrantTypes
	if grantTypes == "" {
		grantTypes = "authorization_code,refresh_token"
	}
	if !validGrantTypes(grantTypes) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "grant_types may contain authorization_code, client_credentials, refresh_token, password"})
		return
	}
	scopes := grantScope(input.Scopes, clientScopes)
	if input.Scopes == "" {
		scopes = "read write"
	}
	if scopes == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "scopes may contain read, write, admin, erp, customer"})
		return
	}
	if msg := validateCustomerScope(scopes, grantTypes); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	userID, storeID, msg := validateClientBinding(input.UserID, input.StoreID)
	if msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	tmp := models.OAuthClient{GrantTypes: grantTypes}
	if clientAllowsGrant(&tmp, "client_credentials") {
		if input.IsPublic {
			c.JSON(http.StatusBadRequest, gin.H{"error": "client_credentials requires a confidential (non-public) client"})
			return
		}
		if userID == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "client_credentials clients must be bound to a user: set user_id to a dedicated, least-privilege service user"})
			return
		}
	}
	if clientAllowsGrant(&tmp, "authorization_code") && len(splitOAuthList(input.RedirectURIs)) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "redirect_uris is required for the authorization_code grant"})
		return
	}

	secret := input.ClientSecret
	if secret == "" && !input.IsPublic {
		secret, _ = generateRandomSecret(32)
	}
	stored := ""
	if secret != "" && !input.IsPublic {
		stored = hashClientSecret(secret)
	}

	client := models.OAuthClient{
		ClientID:     clientID,
		ClientSecret: stored,
		ClientName:   input.ClientName,
		RedirectURIs: input.RedirectURIs,
		GrantTypes:   grantTypes,
		Scopes:       scopes,
		IsPublic:     input.IsPublic,
		UserID:       userID,
		StoreID:      storeID,
	}
	if err := utils.DB.Create(&client).Error; err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to create client or client_id already exists"})
		return
	}

	view := viewOAuthClient(client)
	resp := gin.H{"client": view, "client_id": client.ClientID}
	if stored != "" {
		resp["client_secret"] = secret
		resp["note"] = "Store client_secret now; it cannot be shown again."
	}
	c.JSON(http.StatusCreated, resp)
}

func findOAuthClient(c *gin.Context) (*models.OAuthClient, bool) {
	id := c.Param("id")
	var client models.OAuthClient
	q := utils.DB.Where("client_id = ?", id)
	if parsed, err := uuid.Parse(id); err == nil {
		q = utils.DB.Where("id = ? OR client_id = ?", parsed, id)
	}
	if err := q.First(&client).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "OAuth client not found"})
		return nil, false
	}
	return &client, true
}

// UpdateOAuthClient changes a client's name, redirect URIs, grants, scopes or
// the user/store it acts as (super admin). Send "" for user_id/store_id to
// unbind.
func UpdateOAuthClient(c *gin.Context) {
	client, ok := findOAuthClient(c)
	if !ok {
		return
	}
	var input struct {
		ClientName   *string `json:"client_name"`
		RedirectURIs *string `json:"redirect_uris"`
		GrantTypes   *string `json:"grant_types"`
		Scopes       *string `json:"scopes"`
		UserID       *string `json:"user_id"`
		StoreID      *string `json:"store_id"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if input.ClientName != nil && strings.TrimSpace(*input.ClientName) != "" {
		client.ClientName = strings.TrimSpace(*input.ClientName)
	}
	if input.RedirectURIs != nil {
		client.RedirectURIs = *input.RedirectURIs
	}
	if input.GrantTypes != nil {
		if !validGrantTypes(*input.GrantTypes) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "grant_types may contain authorization_code, client_credentials, refresh_token, password"})
			return
		}
		client.GrantTypes = *input.GrantTypes
	}
	if input.Scopes != nil {
		s := grantScope(*input.Scopes, clientScopes)
		if s == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "scopes may contain read, write, admin, erp, customer"})
			return
		}
		client.Scopes = s
	}
	if input.UserID != nil || input.StoreID != nil {
		uid, sid, msg := validateClientBinding(input.UserID, input.StoreID)
		if msg != "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": msg})
			return
		}
		if input.UserID != nil {
			client.UserID = uid
		}
		if input.StoreID != nil {
			client.StoreID = sid
		}
	}
	if msg := validateCustomerScope(client.Scopes, client.GrantTypes); msg != "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": msg})
		return
	}
	if clientAllowsGrant(client, "client_credentials") && (client.UserID == nil || !isConfidentialClient(client)) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "client_credentials clients must be confidential and bound to a user_id"})
		return
	}
	if err := utils.DB.Model(client).Select("client_name", "redirect_uris", "grant_types", "scopes", "user_id", "store_id").Updates(client).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, viewOAuthClient(*client))
}

// RotateOAuthClientSecret issues a new secret for a confidential client and
// returns it once (super admin). The old secret stops working immediately.
func RotateOAuthClientSecret(c *gin.Context) {
	client, ok := findOAuthClient(c)
	if !ok {
		return
	}
	if client.IsPublic {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Public clients have no secret"})
		return
	}
	secret, _ := generateRandomSecret(32)
	if err := utils.DB.Model(client).Update("client_secret", hashClientSecret(secret)).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	c.JSON(http.StatusOK, gin.H{"client_id": client.ClientID, "client_secret": secret, "note": "Store client_secret now; it cannot be shown again."})
}

// DeleteOAuthClient removes an OAuth client and revokes its refresh tokens
// (super admin)
func DeleteOAuthClient(c *gin.Context) {
	client, ok := findOAuthClient(c)
	if !ok {
		return
	}
	if err := utils.DB.Delete(client).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}
	utils.DB.Model(&models.OAuthRefreshToken{}).Where("client_id = ?", client.ClientID).Update("revoked", true)
	c.JSON(http.StatusOK, gin.H{"message": "OAuth client deleted"})
}
