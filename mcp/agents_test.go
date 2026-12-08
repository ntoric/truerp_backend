package mcp_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"truerp/models"
	"truerp/utils"

	"github.com/google/uuid"
)

// agentClient registers a user-bound client (as the OAuth clients UI does)
// and returns a token for it.
func (f fixture) agentToken(t *testing.T, clientID, scope string) string {
	t.Helper()
	uid, sid := f.clerk.ID, f.store.ID
	if err := utils.DB.Create(&models.OAuthClient{ClientID: clientID, ClientSecret: "x", ClientName: clientID, RedirectURIs: "",
		GrantTypes: "client_credentials", Scopes: scope, UserID: &uid, StoreID: &sid}).Error; err != nil {
		t.Fatal(err)
	}
	tok, err := utils.GenerateOAuthToken(f.clerk.ID, f.clerk.Name, f.clerk.Email, f.clerk.Role, f.clerk.StoreID, clientID, scope)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

func (f fixture) postWith(t *testing.T, path, token, session, identity, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	if identity != "" {
		req.Header.Set("X-Chat-Identity", identity)
	}
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req)
	return w
}

func (f fixture) createParty(t *testing.T, name, phone string) {
	t.Helper()
	tok := f.token(t, f.owner, "read write")
	sid := f.open(t, "?toolsets=parties", tok)
	if res := f.call(t, tok, sid, "create_party", `{"name":"`+name+`","party_type":"customer","phone":"`+phone+`"}`); res.IsError {
		t.Fatalf("create_party: %s", text(res))
	}
}

func TestCustomerTools(t *testing.T) {
	f := setup(t)
	f.createParty(t, "Ramesh Traders", "9876543210")
	agent := f.agentToken(t, "goosebot-customers", "customer")
	sid := f.open(t, "?toolsets=customer", agent)

	w := f.post(t, "/mcp", agent, sid, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var list struct {
		Tools []struct{ Name string } `json:"tools"`
	}
	_ = json.Unmarshal(decode(t, w).Result, &list)
	if len(list.Tools) != 11 {
		t.Fatalf("customer toolset: %d tools", len(list.Tools))
	}

	// The WhatsApp sender's number (with country code) finds the party.
	res := f.call(t, agent, sid, "my_account", `{"customer_identity":"phone:+919876543210"}`)
	if res.IsError || !strings.Contains(text(res), "Ramesh Traders") {
		t.Fatalf("my_account: %s", text(res))
	}
	if res := f.call(t, agent, sid, "my_invoices", `{"customer_identity":"phone:+919876543210"}`); res.IsError {
		t.Fatalf("my_invoices: %s", text(res))
	}

	// STOP via the bot unsubscribes the customer's number from WhatsApp
	// marketing; START subscribes it again.
	res = f.call(t, agent, sid, "set_my_promotions", `{"customer_identity":"phone:+919876543210","receive":false}`)
	if res.IsError || !strings.Contains(text(res), `"whatsapp_promotions": false`) {
		t.Fatalf("set_my_promotions(false): %s", text(res))
	}
	var n int64
	utils.DB.Model(&models.MarketingOptOut{}).Where("recipient = ?", "919876543210").Count(&n)
	if n != 1 {
		t.Fatalf("opt-out rows after STOP = %d, want 1", n)
	}
	res = f.call(t, agent, sid, "set_my_promotions", `{"customer_identity":"phone:+919876543210","receive":true}`)
	if res.IsError {
		t.Fatalf("set_my_promotions(true): %s", text(res))
	}
	utils.DB.Model(&models.MarketingOptOut{}).Where("recipient = ?", "919876543210").Count(&n)
	if n != 0 {
		t.Fatalf("opt-out rows after START = %d, want 0", n)
	}

	// Unknown people and missing identities are refused, never guessed.
	res = f.call(t, agent, sid, "my_account", `{"customer_identity":"phone:+911111111111"}`)
	if !res.IsError || !strings.HasPrefix(text(res), "CUSTOMER_NOT_IDENTIFIED") {
		t.Fatalf("unknown phone: %s", text(res))
	}
	res = f.call(t, agent, sid, "my_account", `{"customer_identity":"email:someone@x.test"}`)
	if !res.IsError || !strings.HasPrefix(text(res), "CUSTOMER_NOT_IDENTIFIED") {
		t.Fatalf("no usable identity: %s", text(res))
	}

	// A staff connection can't act for customers.
	staff := f.token(t, f.owner, "read")
	ssid := f.open(t, "?toolsets=customer", staff)
	res = f.call(t, staff, ssid, "my_account", `{"customer_identity":"phone:+919876543210"}`)
	if !res.IsError || !strings.Contains(text(res), "scope is 'customer'") {
		t.Fatalf("staff token on customer tool: %s", text(res))
	}

	// A customer-scope connection can't reach staff endpoints.
	csid := f.open(t, "?toolsets=parties", agent)
	if res := f.call(t, agent, csid, "list_parties", `{}`); !res.IsError {
		t.Fatalf("customer token listed parties: %s", text(res))
	}
}

func TestStaffChat(t *testing.T) {
	f := setup(t)
	agent := f.agentToken(t, "goosebot-staff", "staff_chat")
	const who = "phone:+919999900000"

	open := func(identity string) string {
		w := f.postWith(t, "/mcp?toolsets=essentials&readonly=true", agent, "", identity, initBody)
		if w.Code != http.StatusOK {
			t.Fatalf("initialize: %d %s", w.Code, w.Body.String())
		}
		return w.Header().Get("Mcp-Session-Id")
	}
	call := func(sid, identity, tool, args string) callResult {
		w := f.postWith(t, "/mcp", agent, sid, identity, `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`)
		r := decode(t, w)
		if r.Error != nil {
			t.Fatalf("%s: %s", tool, r.Error.Message)
		}
		var res callResult
		_ = json.Unmarshal(r.Result, &res)
		return res
	}

	sid := open(who)
	// The link tools are present even on a read-only connection.
	w := f.postWith(t, "/mcp", agent, sid, who, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if !strings.Contains(w.Body.String(), `"name":"link_my_chat"`) {
		t.Fatalf("link_my_chat missing from tools/list")
	}

	// Unlinked: tools explain how to link.
	if res := call(sid, who, "list_parties", `{}`); !res.IsError || !strings.Contains(text(res), "STAFF_NOT_LINKED") {
		t.Fatalf("unlinked list_parties: %s", text(res))
	}
	if res := call(sid, who, "my_chat_access", `{}`); !strings.Contains(text(res), `"linked": false`) {
		t.Fatalf("unlinked my_chat_access: %s", text(res))
	}

	// The owner creates a code in TruERP and sends it to the bot.
	owner, _ := utils.GenerateToken(f.owner.ID, f.owner.Name, f.owner.Email, f.owner.Role, f.owner.StoreID)
	cw := f.postWith(t, "/api/v1/chat-access/codes", owner, "", "", `{"access":"read"}`)
	if cw.Code != http.StatusCreated {
		t.Fatalf("create code: %d %s", cw.Code, cw.Body.String())
	}
	var code struct{ Code string }
	_ = json.Unmarshal(cw.Body.Bytes(), &code)
	if res := call(sid, who, "link_my_chat", `{"code":"`+code.Code+`"}`); res.IsError || !strings.Contains(text(res), "now linked to Owner") {
		t.Fatalf("link_my_chat: %s", text(res))
	}

	// Linked: the same session now acts as the owner.
	if res := call(sid, who, "list_parties", `{}`); res.IsError {
		t.Fatalf("linked list_parties: %s", text(res))
	}
	if res := call(sid, who, "my_chat_access", `{}`); !strings.Contains(text(res), `"linked": true`) || !strings.Contains(text(res), `"role": "owner"`) {
		t.Fatalf("linked my_chat_access: %s", text(res))
	}

	// The session belongs to this chat: another identity can't use it.
	if w := f.postWith(t, "/mcp", agent, sid, "phone:+918888800000", `{"jsonrpc":"2.0","id":3,"method":"tools/list"}`); w.Code != http.StatusForbidden {
		t.Fatalf("other chat on session: %d", w.Code)
	}

	// No verified identity (web chat): refused with a clear message.
	nsid := open("")
	if res := call(nsid, "", "list_parties", `{}`); !res.IsError || !strings.Contains(text(res), "STAFF_NOT_IDENTIFIED") {
		t.Fatalf("no identity: %s", text(res))
	}

	// Store turns chat access off: a clear message instead of "not linked".
	row := models.PageFeatureSettings{ID: uuid.New(), StoreID: f.owner.StoreID, PagesJSON: `{"/settings/chat-access":false}`}
	if err := utils.DB.AutoMigrate(&models.PageFeatureSettings{}); err != nil {
		t.Fatal(err)
	}
	if err := utils.DB.Create(&row).Error; err != nil {
		t.Fatal(err)
	}
	// Same number written differently: skips the cached 15-minute token.
	const fresh = "phone:919999900000"
	fsid := open(fresh)
	if res := call(fsid, fresh, "list_parties", `{}`); !res.IsError || !strings.Contains(text(res), "CHAT_ACCESS_DISABLED") {
		t.Fatalf("disabled list_parties: %s", text(res))
	}
	if res := call(fsid, fresh, "my_chat_access", `{}`); !strings.Contains(text(res), `"enabled": false`) {
		t.Fatalf("disabled my_chat_access: %s", text(res))
	}

	if res := call(sid, who, "unlink_my_chat", `{}`); res.IsError || !strings.Contains(text(res), `"unlinked": true`) {
		t.Fatalf("unlink: %s", text(res))
	}
}

func TestDownloadUploadAndMerge(t *testing.T) {
	f := setup(t)
	tok := f.token(t, f.owner, "read write admin")
	sid := f.open(t, "", tok)

	// Download tool: the file comes back as an embedded base64 resource.
	res := f.call(t, tok, sid, "export_products_csv", `{}`)
	if res.IsError || len(res.Content) != 2 || res.Content[0].Type != "resource" || res.Content[0].Resource.Blob == "" {
		t.Fatalf("export_products_csv: %+v", res)
	}

	// Upload tool: csv_data is sent as a multipart file and imported.
	res = f.call(t, tok, sid, "import_parties_csv", `{"csv_data":"name,phone,party_type\nSuresh Stores,9123456780,customer\n"}`)
	if res.IsError {
		t.Fatalf("import_parties_csv: %s", text(res))
	}
	if res = f.call(t, tok, sid, "search", `{"query":"Suresh","types":["party"]}`); !strings.Contains(text(res), "Suresh Stores") {
		t.Fatalf("imported party not found: %s", text(res))
	}
	if res = f.call(t, tok, sid, "import_parties_csv", `{}`); !res.IsError || !strings.Contains(text(res), "csv_data") {
		t.Fatalf("upload without file: %s", text(res))
	}

	// Merge tool: a partial update keeps the fields it wasn't given.
	if res = f.call(t, tok, sid, "update_sale_discount_settings", `{"is_enabled":true,"mode":"manual","discount_type":"percent","discount_value":5}`); res.IsError {
		t.Fatalf("update_sale_discount_settings: %s", text(res))
	}
	if res = f.call(t, tok, sid, "update_sale_discount_settings", `{"discount_value":7}`); res.IsError {
		t.Fatalf("partial update: %s", text(res))
	}
	res = f.call(t, tok, sid, "get_sale_discount_settings", `{}`)
	got := strings.ReplaceAll(text(res), " ", "")
	if !strings.Contains(got, `"mode":"manual"`) || !strings.Contains(got, `"discount_value":7`) || !strings.Contains(got, `"is_enabled":true`) {
		t.Fatalf("merged settings: %s", text(res))
	}
}
