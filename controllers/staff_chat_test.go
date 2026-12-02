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

type staffChatFixture struct {
	r       *gin.Engine
	store   models.Store
	manager models.User
	cashier models.User
	owner   models.User
	secret  string
}

func setupStaffChat(t *testing.T) staffChatFixture {
	db, _ := setupOAuthTestDB(t)
	if err := db.AutoMigrate(&models.StaffChatLink{}, &models.StaffChatLinkCode{}, &models.UserStore{}); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	owner := models.User{ID: uuid.New(), Name: "Owner", Email: "o-" + uuid.NewString() + "@x.test", Password: "x", Role: "owner", IsActive: true}
	db.Create(&owner)
	store := models.Store{ID: uuid.New(), Name: "Main", Code: "MAIN-" + uuid.NewString()[:6], OwnerUserID: owner.ID, IsActive: true}
	db.Create(&store)
	owner.StoreID = &store.ID
	db.Save(&owner)
	manager := models.User{ID: uuid.New(), Name: "Meena Manager", Email: "m-" + uuid.NewString() + "@x.test", Password: "x", Role: "manager", IsActive: true, StoreID: &store.ID}
	cashier := models.User{ID: uuid.New(), Name: "Kiran Cashier", Email: "k-" + uuid.NewString() + "@x.test", Password: "x", Role: "staff", IsActive: true, StoreID: &store.ID}
	bot := models.User{ID: uuid.New(), Name: "Bot", Email: "b-" + uuid.NewString() + "@x.test", Password: "x", Role: "staff", IsActive: true, StoreID: &store.ID}
	for _, u := range []*models.User{&manager, &cashier, &bot} {
		db.Create(u)
	}

	r := gin.New()
	r.POST("/api/v1/oauth/token", OAuthToken)
	r.POST("/api/v1/oauth/staff-link", StaffChatLinkRedeem)
	r.POST("/api/v1/oauth/staff-token", StaffChatToken)
	r.POST("/api/v1/oauth/staff-unlink", StaffChatUnlink)
	r.POST("/api/v1/oauth/clients", func(c *gin.Context) { c.Set("role", "super_admin"); CreateOAuthClient(c) })
	// Stand-in for AuthRequired: the test passes the logged-in user in headers.
	asUser := func(c *gin.Context) {
		id, _ := uuid.Parse(c.GetHeader("X-Test-User"))
		var u models.User
		db.First(&u, "id = ?", id)
		c.Set("actor_user_id", u.ID)
		c.Set("role", u.Role)
		c.Set("store_id", store.ID)
		if s := c.GetHeader("X-Test-Scope"); s != "" {
			c.Set("oauth_scope", s)
		}
	}
	r.POST("/api/v1/chat-access/codes", asUser, CreateStaffChatLinkCode)
	r.GET("/api/v1/chat-access/links", asUser, ListStaffChatLinks)
	r.DELETE("/api/v1/chat-access/links/:id", asUser, DeleteStaffChatLink)

	w := postJSON(r, "/api/v1/oauth/clients", "", `{"client_id":"goosebot-staff","client_name":"Staff bot","grant_types":"client_credentials","scopes":"staff_chat","user_id":"`+bot.ID.String()+`","store_id":"`+store.ID.String()+`"}`, nil)
	if w.Code != http.StatusCreated {
		t.Fatalf("create client: %d %s", w.Code, w.Body.String())
	}
	var created map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	return staffChatFixture{r: r, store: store, manager: manager, cashier: cashier, owner: owner, secret: created["client_secret"].(string)}
}

func postJSON(r *gin.Engine, path, token, body string, headers map[string]string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	req, _ := http.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	r.ServeHTTP(w, req)
	return w
}

func (f staffChatFixture) agentToken(t *testing.T) string {
	w := postForm(f.r, "/api/v1/oauth/token", url.Values{"grant_type": {"client_credentials"}, "client_id": {"goosebot-staff"}, "client_secret": {f.secret}}, nil)
	var tr map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &tr)
	if w.Code != http.StatusOK || tr["scope"] != "staff_chat" {
		t.Fatalf("agent token: %d %s", w.Code, w.Body.String())
	}
	return tr["access_token"].(string)
}

func (f staffChatFixture) code(t *testing.T, user models.User, access string) string {
	w := postJSON(f.r, "/api/v1/chat-access/codes", "", `{"access":"`+access+`"}`, map[string]string{"X-Test-User": user.ID.String()})
	if w.Code != http.StatusCreated {
		t.Fatalf("create code: %d %s", w.Code, w.Body.String())
	}
	var resp map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	return resp["code"].(string)
}

func TestStaffChatLinkAndToken(t *testing.T) {
	f := setupStaffChat(t)
	agent := f.agentToken(t)

	// Not linked yet: a verified phone alone never opens a staff account,
	// even though it matches nothing special here.
	if w := postJSON(f.r, "/api/v1/oauth/staff-token", agent, `{"telegram_user_id":"7001"}`, nil); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "staff_not_linked") {
		t.Fatalf("unlinked chat: %d %s", w.Code, w.Body.String())
	}

	// The manager links their Telegram chat with a write code (typed lowercase, no dash).
	code := f.code(t, f.manager, "write")
	typed := strings.ToLower(strings.ReplaceAll(code, "-", ""))
	w := postJSON(f.r, "/api/v1/oauth/staff-link", agent, `{"code":"`+typed+`","telegram_user_id":"7001","phone":"+919800000001"}`, nil)
	if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "Meena Manager") {
		t.Fatalf("link: %d %s", w.Code, w.Body.String())
	}
	// Single use.
	if w := postJSON(f.r, "/api/v1/oauth/staff-link", agent, `{"code":"`+code+`","telegram_user_id":"7002"}`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("reused code: %d %s", w.Code, w.Body.String())
	}

	w = postJSON(f.r, "/api/v1/oauth/staff-token", agent, `{"telegram_user_id":"7001"}`, nil)
	if w.Code != http.StatusOK {
		t.Fatalf("staff token: %d %s", w.Code, w.Body.String())
	}
	var tr map[string]interface{}
	_ = json.Unmarshal(w.Body.Bytes(), &tr)
	claims, err := utils.ParseToken(tr["access_token"].(string))
	if err != nil {
		t.Fatal(err)
	}
	if claims.UserID != f.manager.ID || claims.Role != "manager" || claims.Scope != "read write" || claims.ClientID != "goosebot-staff" || *claims.StoreID != f.store.ID {
		t.Fatalf("token must act as the manager with read write: %+v", claims)
	}
	if ttl := time.Until(claims.ExpiresAt.Time); ttl > 16*time.Minute || ttl < 10*time.Minute {
		t.Fatalf("ttl %v", ttl)
	}

	// The cashier links WhatsApp read-only; their number matches with or without country code.
	code = f.code(t, f.cashier, "read")
	if w := postJSON(f.r, "/api/v1/oauth/staff-link", agent, `{"code":"`+code+`","phone":"+91 98000 00002"}`, nil); w.Code != http.StatusOK {
		t.Fatalf("link cashier: %d %s", w.Code, w.Body.String())
	}
	w = postJSON(f.r, "/api/v1/oauth/staff-token", agent, `{"phone":"919800000002"}`, nil)
	_ = json.Unmarshal(w.Body.Bytes(), &tr)
	if w.Code != http.StatusOK || tr["scope"] != "read" || !strings.Contains(w.Body.String(), "Kiran Cashier") {
		t.Fatalf("cashier token: %d %s", w.Code, w.Body.String())
	}

	// Staff can't mint admin access; API connections can't mint codes at all.
	if w := postJSON(f.r, "/api/v1/chat-access/codes", "", `{"access":"admin"}`, map[string]string{"X-Test-User": f.cashier.ID.String()}); w.Code != http.StatusForbidden {
		t.Fatalf("staff admin code: %d", w.Code)
	}
	if w := postJSON(f.r, "/api/v1/chat-access/codes", "", `{"access":"read"}`, map[string]string{"X-Test-User": f.cashier.ID.String(), "X-Test-Scope": "read write"}); w.Code != http.StatusForbidden {
		t.Fatalf("oauth code: %d", w.Code)
	}

	// Deactivated accounts lose access immediately.
	utils.DB.Model(&models.User{}).Where("id = ?", f.cashier.ID).Update("is_active", false)
	if w := postJSON(f.r, "/api/v1/oauth/staff-token", agent, `{"phone":"+919800000002"}`, nil); w.Code != http.StatusForbidden {
		t.Fatalf("inactive user: %d %s", w.Code, w.Body.String())
	}

	// The manager sees their own link (and not the cashier's); the owner sees both.
	listCount := func(user models.User, all bool) int {
		path := "/api/v1/chat-access/links"
		if all {
			path += "?all=true"
		}
		w := httptest.NewRecorder()
		req, _ := http.NewRequest(http.MethodGet, path, nil)
		req.Header.Set("X-Test-User", user.ID.String())
		f.r.ServeHTTP(w, req)
		var resp struct {
			Links []map[string]interface{} `json:"links"`
		}
		_ = json.Unmarshal(w.Body.Bytes(), &resp)
		return len(resp.Links)
	}
	if n := listCount(f.manager, true); n != 1 {
		t.Fatalf("manager should see only own link, got %d", n)
	}
	if n := listCount(f.owner, true); n != 2 {
		t.Fatalf("owner should see 2 links, got %d", n)
	}

	// "Unlink me" from the chat.
	if w := postJSON(f.r, "/api/v1/oauth/staff-unlink", agent, `{"telegram_user_id":"7001"}`, nil); !strings.Contains(w.Body.String(), `"unlinked":true`) {
		t.Fatalf("unlink: %s", w.Body.String())
	}
	if w := postJSON(f.r, "/api/v1/oauth/staff-token", agent, `{"telegram_user_id":"7001"}`, nil); w.Code != http.StatusNotFound {
		t.Fatalf("after unlink: %d", w.Code)
	}
}

func TestStaffChatRequiresStaffChatScope(t *testing.T) {
	f := setupStaffChat(t)
	// A normal read/write token (e.g. ChatGPT) can't use the staff chat endpoints.
	tok, _ := utils.GenerateOAuthToken(f.manager.ID, f.manager.Name, f.manager.Email, f.manager.Role, &f.store.ID, "chatgpt", "read write admin")
	if w := postJSON(f.r, "/api/v1/oauth/staff-token", tok, `{"telegram_user_id":"7001"}`, nil); w.Code != http.StatusForbidden {
		t.Fatalf("got %d", w.Code)
	}
	// staff_chat can't be mixed with other scopes.
	w := postJSON(f.r, "/api/v1/oauth/clients", "", `{"client_id":"mixed","client_name":"x","grant_types":"client_credentials","scopes":"staff_chat read","user_id":"`+f.manager.ID.String()+`"}`, nil)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("mixed scopes: %d %s", w.Code, w.Body.String())
	}
	// Expired codes are refused.
	code := f.code(t, f.manager, "read")
	utils.DB.Model(&models.StaffChatLinkCode{}).Where("user_id = ?", f.manager.ID).Update("expires_at", time.Now().Add(-time.Minute))
	if w := postJSON(f.r, "/api/v1/oauth/staff-link", f.agentToken(t), `{"code":"`+code+`","telegram_user_id":"7001"}`, nil); w.Code != http.StatusBadRequest {
		t.Fatalf("expired code: %d", w.Code)
	}
}

func TestStaffChatDisabledPerStore(t *testing.T) {
	f := setupStaffChat(t)
	if err := utils.DB.AutoMigrate(&models.PageFeatureSettings{}); err != nil {
		t.Fatal(err)
	}
	agent := f.agentToken(t)
	do := func(path, body string, want int, contains string) {
		t.Helper()
		w := postJSON(f.r, path, agent, body, map[string]string{"X-Test-User": f.manager.ID.String()})
		if w.Code != want || !strings.Contains(w.Body.String(), contains) {
			t.Fatalf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
	const chat = `{"telegram_user_id":"7001"}`
	code := f.code(t, f.manager, "read")
	do("/api/v1/oauth/staff-link", `{"code":"`+code+`","telegram_user_id":"7001"}`, http.StatusOK, "")
	pending := f.code(t, f.manager, "read")

	// Another store turning it off changes nothing here.
	other := uuid.New()
	off := `{"/settings/chat-access":false}`
	utils.DB.Create(&models.PageFeatureSettings{ID: uuid.New(), StoreID: &other, PagesJSON: off})
	do("/api/v1/oauth/staff-token", chat, http.StatusOK, "")

	row := models.PageFeatureSettings{ID: uuid.New(), StoreID: &f.store.ID, PagesJSON: off}
	utils.DB.Create(&row)
	do("/api/v1/chat-access/codes", `{"access":"read"}`, http.StatusForbidden, "turned off")
	do("/api/v1/oauth/staff-link", `{"code":"`+pending+`","telegram_user_id":"7002"}`, http.StatusForbidden, "chat_access_disabled")
	do("/api/v1/oauth/staff-token", chat, http.StatusForbidden, "chat_access_disabled")

	// Back on: the kept link works again; unlinking works while off.
	utils.DB.Model(&row).Update("pages_json", `{"/settings/chat-access":true}`)
	do("/api/v1/oauth/staff-token", chat, http.StatusOK, "access_token")
	utils.DB.Model(&row).Update("pages_json", off)
	do("/api/v1/oauth/staff-unlink", chat, http.StatusOK, `"unlinked":true`)
}
