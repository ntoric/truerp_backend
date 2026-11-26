package controllers

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
	"truerp/models"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

func TestPhonesMatch(t *testing.T) {
	cases := []struct {
		a, b string
		want bool
	}{
		{"9876543210", "+91 98765 43210", true},
		{"098765-43210", "9876543210", true},
		{"+919876543210", "919876543210", true},
		{"9876543210", "9876543211", false},
		{"43210", "+91 98765 43210", false}, // too short to be a suffix match
		{"", "9876543210", false},
	}
	for _, c := range cases {
		if got := phonesMatch(c.a, c.b); got != c.want {
			t.Errorf("phonesMatch(%q,%q)=%v want %v", c.a, c.b, got, c.want)
		}
	}
}

type agentFixture struct {
	r           *gin.Engine
	ownerID     uuid.UUID
	ramesh      models.Party
	agentSecret string
}

func setupCustomerAgent(t *testing.T) agentFixture {
	db, admin := setupOAuthTestDB(t)
	if err := db.AutoMigrate(&models.Party{}); err != nil {
		t.Fatalf("migrate parties: %v", err)
	}
	owner := models.User{ID: uuid.New(), Name: "Owner", Email: "owner-" + uuid.NewString() + "@x.test", Password: "x", Role: "owner", IsActive: true}
	db.Create(&owner)
	store := models.Store{ID: uuid.New(), Name: "Main", Code: "MAIN", OwnerUserID: owner.ID, IsActive: true}
	if err := db.Create(&store).Error; err != nil {
		t.Fatalf("store: %v", err)
	}
	bot := models.User{ID: uuid.New(), Name: "Bot", Email: "bot-" + uuid.NewString() + "@x.test", Password: "x", Role: "staff", IsActive: true, StoreID: &store.ID}
	db.Create(&bot)

	other := uuid.New() // another store's owner: its parties must never match
	parties := []models.Party{
		{ID: uuid.New(), UserID: owner.ID, Name: "Ramesh Traders", Phone: "98765 43210", PartyType: "customer", TelegramChatID: "555001"},
		{ID: uuid.New(), UserID: owner.ID, Name: "Dup One", Phone: "9000000001", PartyType: "customer"},
		{ID: uuid.New(), UserID: owner.ID, Name: "Dup Two", Phone: "+91 90000 00001", PartyType: "customer"},
		{ID: uuid.New(), UserID: owner.ID, Name: "A Vendor", Phone: "9111111111", PartyType: "vendor"},
		{ID: uuid.New(), UserID: other, Name: "Other Store Customer", Phone: "9222222222", PartyType: "customer"},
	}
	for i := range parties {
		if err := db.Create(&parties[i]).Error; err != nil {
			t.Fatalf("party: %v", err)
		}
	}

	r := gin.New()
	r.POST("/api/v1/oauth/token", OAuthToken)
	r.POST("/api/v1/oauth/customer-token", CustomerAgentToken)
	r.POST("/api/v1/oauth/clients", func(c *gin.Context) { c.Set("role", "super_admin"); CreateOAuthClient(c) })
	_ = admin

	// The agent platform's client: customer scope only, bound to the bot user.
	body := `{"client_id":"goosebot","client_name":"Goosebot","grant_types":"client_credentials","scopes":"customer","user_id":"` + bot.ID.String() + `"}`
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/oauth/clients", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if w.Code != http.StatusCreated {
		t.Fatalf("create agent client: %d %s", w.Code, w.Body.String())
	}
	var created map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	return agentFixture{r: r, ownerID: owner.ID, ramesh: parties[0], agentSecret: created["client_secret"].(string)}
}

func (f agentFixture) agentToken(t *testing.T) string {
	w := postForm(f.r, "/api/v1/oauth/token", url.Values{"grant_type": {"client_credentials"}, "client_id": {"goosebot"}, "client_secret": {f.agentSecret}}, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("agent token: %d %s", w.Code, w.Body.String())
	}
	var tr map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &tr)
	if tr["scope"] != "customer" {
		t.Fatalf("expected customer scope, got %v", tr["scope"])
	}
	return tr["access_token"].(string)
}

func exchange(r *gin.Engine, token, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/oauth/customer-token", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	r.ServeHTTP(w, req)
	return w
}

func TestCustomerAgentTokenExchange(t *testing.T) {
	f := setupCustomerAgent(t)
	tok := f.agentToken(t)

	// WhatsApp-style phone with country code matches the stored national number.
	w := exchange(f.r, tok, `{"phone":"+91 98765 43210"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("phone exchange: %d %s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	claims, err := utils.ParseToken(resp["access_token"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if claims.Role != "portal" || claims.PartyID != f.ramesh.ID || claims.UserID != f.ownerID || claims.ClientID != "goosebot" {
		t.Fatalf("portal token not scoped to Ramesh in this store: %+v", claims)
	}
	if ttl := time.Until(claims.ExpiresAt.Time); ttl > 16*time.Minute || ttl < 10*time.Minute {
		t.Fatalf("portal token should live ~15 minutes, got %v", ttl)
	}

	// Telegram account linked through the store's bot.
	w = exchange(f.r, tok, `{"telegram_user_id":"555001"}`)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Ramesh Traders") {
		t.Fatalf("telegram exchange: %d %s", w.Code, w.Body.String())
	}

	for name, tc := range map[string]struct {
		body string
		want int
	}{
		"unknown phone":            {`{"phone":"9333333333"}`, http.StatusNotFound},
		"duplicate phone":          {`{"phone":"9000000001"}`, http.StatusConflict},
		"vendor is not a customer": {`{"phone":"9111111111"}`, http.StatusNotFound},
		"other store's customer":   {`{"phone":"9222222222"}`, http.StatusNotFound},
		"unlinked telegram":        {`{"telegram_user_id":"999"}`, http.StatusNotFound},
		"both identities":          {`{"phone":"9876543210","telegram_user_id":"555001"}`, http.StatusBadRequest},
		"no identity":              {`{}`, http.StatusBadRequest},
		"non-numeric telegram":     {`{"telegram_user_id":"@ramesh"}`, http.StatusBadRequest},
	} {
		if w := exchange(f.r, tok, tc.body); w.Code != tc.want {
			t.Errorf("%s: got %d want %d (%s)", name, w.Code, tc.want, w.Body.String())
		}
	}
}

func TestCustomerAgentTokenRequiresCustomerScope(t *testing.T) {
	f := setupCustomerAgent(t)
	if w := exchange(f.r, "", `{"phone":"9876543210"}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("no token: got %d", w.Code)
	}
	// A staff OAuth token (read/write) cannot impersonate customers.
	staff, _ := utils.GenerateOAuthToken(uuid.New(), "x", "x@x", "owner", nil, "truerp-mcp-client", "read write admin")
	if w := exchange(f.r, staff, `{"phone":"9876543210"}`); w.Code != http.StatusForbidden {
		t.Fatalf("staff token: got %d", w.Code)
	}
	// A first-party session token cannot either.
	session, _ := utils.GenerateToken(uuid.New(), "x", "x@x", "owner", nil)
	if w := exchange(f.r, session, `{"phone":"9876543210"}`); w.Code != http.StatusUnauthorized {
		t.Fatalf("session token: got %d", w.Code)
	}
	// A portal token for one customer cannot mint tokens for others.
	portal, _ := utils.GeneratePortalToken(f.ownerID, f.ramesh.ID, "Ramesh", "9876543210")
	if w := exchange(f.r, portal, `{"phone":"9000000001"}`); w.Code == http.StatusOK {
		t.Fatalf("portal token must not exchange")
	}
}

func TestCustomerScopeClientRules(t *testing.T) {
	f := setupCustomerAgent(t)
	post := func(body string) int {
		w := httptest.NewRecorder()
		req, _ := http.NewRequest(http.MethodPost, "/api/v1/oauth/clients", strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		f.r.ServeHTTP(w, req)
		return w.Code
	}
	uid := `"user_id":"` + f.ownerID.String() + `"`
	if c := post(`{"client_name":"x","grant_types":"client_credentials","scopes":"customer read",` + uid + `}`); c != http.StatusBadRequest {
		t.Errorf("customer mixed with read: got %d", c)
	}
	if c := post(`{"client_name":"x","grant_types":"authorization_code,client_credentials","redirect_uris":"https://x/cb","scopes":"customer",` + uid + `}`); c != http.StatusBadRequest {
		t.Errorf("customer with authorization_code: got %d", c)
	}

	// Dynamic registration and sign-in never yield the customer scope.
	r := oauthRouter()
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPost, "/api/v1/oauth/register", strings.NewReader(`{"redirect_uris":["https://x.test/cb"],"scope":"customer read","token_endpoint_auth_method":"none"}`))
	req.Header.Set("Content-Type", "application/json")
	r.ServeHTTP(w, req)
	if strings.Contains(w.Body.String(), "customer") {
		t.Fatalf("DCR must not grant customer scope: %s", w.Body.String())
	}
}
