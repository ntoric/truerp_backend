package mcp_test

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"truerp/mcp"
	"truerp/models"
	"truerp/routes"
	"truerp/utils"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
)

type fixture struct {
	r     *gin.Engine
	store models.Store
	owner models.User
	clerk models.User
}

func setup(t *testing.T) fixture {
	t.Helper()
	gin.SetMode(gin.TestMode)
	db, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatalf("open db: %v", err)
	}
	if err := utils.MigrateSchema(db); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	utils.DB = db
	owner := models.User{ID: uuid.New(), Name: "Owner", Email: "o-" + uuid.NewString() + "@x.test", Password: "x", Role: "owner", IsActive: true}
	db.Create(&owner)
	store := models.Store{ID: uuid.New(), Name: "Main", Code: "MAIN-" + uuid.NewString()[:6], OwnerUserID: owner.ID, IsActive: true}
	db.Create(&store)
	owner.StoreID = &store.ID
	db.Save(&owner)
	clerk := models.User{ID: uuid.New(), Name: "Clerk", Email: "c-" + uuid.NewString() + "@x.test", Password: "x", Role: "staff", IsActive: true, StoreID: &store.ID}
	db.Create(&clerk)

	r := gin.New()
	routes.SetupRoutes(r)
	return fixture{r: r, store: store, owner: owner, clerk: clerk}
}

func (f fixture) token(t *testing.T, u models.User, scope string) string {
	t.Helper()
	tok, err := utils.GenerateOAuthToken(u.ID, u.Name, u.Email, u.Role, u.StoreID, "test-client", scope)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

type rpcReply struct {
	ID     any             `json:"id"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (f fixture) post(t *testing.T, path, token, session, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	w := httptest.NewRecorder()
	f.r.ServeHTTP(w, req)
	return w
}

func decode(t *testing.T, w *httptest.ResponseRecorder) rpcReply {
	t.Helper()
	var r rpcReply
	if err := json.Unmarshal(w.Body.Bytes(), &r); err != nil {
		t.Fatalf("bad JSON-RPC reply (%d): %s", w.Code, w.Body.String())
	}
	return r
}

const initBody = `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-06-18","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`

func (f fixture) open(t *testing.T, query, token string) string {
	t.Helper()
	w := f.post(t, "/mcp"+query, token, "", initBody)
	if w.Code != http.StatusOK {
		t.Fatalf("initialize: %d %s", w.Code, w.Body.String())
	}
	sid := w.Header().Get("Mcp-Session-Id")
	if sid == "" {
		t.Fatal("no Mcp-Session-Id")
	}
	if n := f.post(t, "/mcp", token, sid, `{"jsonrpc":"2.0","method":"notifications/initialized"}`); n.Code != http.StatusAccepted {
		t.Fatalf("initialized notification: %d", n.Code)
	}
	return sid
}

type callResult struct {
	Content []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Resource *struct {
			MimeType string `json:"mimeType"`
			Blob     string `json:"blob"`
		} `json:"resource"`
	} `json:"content"`
	IsError bool `json:"isError"`
}

func (f fixture) call(t *testing.T, token, sid, tool, args string) callResult {
	t.Helper()
	w := f.post(t, "/mcp", token, sid, `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"`+tool+`","arguments":`+args+`}}`)
	r := decode(t, w)
	if r.Error != nil {
		t.Fatalf("%s: rpc error %d %s", tool, r.Error.Code, r.Error.Message)
	}
	var res callResult
	if err := json.Unmarshal(r.Result, &res); err != nil {
		t.Fatalf("%s: bad result %s", tool, r.Result)
	}
	return res
}

func text(r callResult) string {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	return b.String()
}

// Every declarative tool must call a route the backend registers.
func TestCatalogRoutesExist(t *testing.T) {
	f := setup(t)
	norm := regexp.MustCompile(`:[A-Za-z0-9_-]+|\*[A-Za-z0-9_-]+`)
	routes := map[string]bool{}
	for _, ri := range f.r.Routes() {
		routes[ri.Method+" "+norm.ReplaceAllString(ri.Path, ":")] = true
	}
	cat, err := mcp.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	var missing []string
	check := func(tool, method, path string) {
		if path == "" {
			return
		}
		if !routes[method+" "+norm.ReplaceAllString(path, ":")] {
			missing = append(missing, tool+" → "+method+" "+path)
		}
	}
	for _, tl := range cat.Tools {
		switch tl.Spec.Kind {
		case "endpoint", "download", "upload":
			check(tl.Name, tl.Spec.Method, tl.Spec.Path)
		case "merge":
			check(tl.Name, "GET", tl.Spec.GetPath)
			check(tl.Name, tl.Spec.Method, tl.Spec.PutPath)
		}
	}
	sort.Strings(missing)
	if len(missing) > 0 {
		t.Errorf("%d tools call routes that don't exist:\n  %s", len(missing), strings.Join(missing, "\n  "))
	}
}

func TestCatalogSelection(t *testing.T) {
	cat, err := mcp.LoadCatalog()
	if err != nil {
		t.Fatal(err)
	}
	optIn := 0
	for _, tl := range cat.Tools {
		if contains(cat.Meta.OptInToolsets, tl.Toolset) {
			optIn++
		}
	}
	all := cat.Select(mcp.Filter{})
	if len(all) != len(cat.Tools)-optIn || optIn == 0 {
		t.Errorf("default selection: %d of %d tools (opt-in: %d); opt-in customer/staff_chat must be excluded", len(all), len(cat.Tools), optIn)
	}
	ess := cat.Select(mcp.Filter{Toolsets: []string{"essentials"}})
	if len(ess) != len(cat.Meta.Presets["essentials"]) {
		t.Errorf("essentials: %d tools, preset lists %d", len(ess), len(cat.Meta.Presets["essentials"]))
	}
	for _, tl := range cat.Select(mcp.Filter{ReadOnly: true}) {
		if !tl.Annotations.ReadOnlyHint {
			t.Errorf("readonly filter kept %s", tl.Name)
		}
	}
	if n := len(cat.Select(mcp.Filter{Toolsets: []string{"customer"}})); n != 10 {
		t.Errorf("customer toolset: %d tools, want 10", n)
	}
	// Every native/custom tool must have a Go implementation.
	for _, tl := range cat.Tools {
		if tl.Spec.Kind == "native" || tl.Spec.Kind == "custom" {
			if !mcp.HasNative(tl.Name) {
				t.Errorf("no Go implementation for %s tool %s", tl.Spec.Kind, tl.Name)
			}
		}
	}
}

func TestUnauthorized(t *testing.T) {
	f := setup(t)
	w := f.post(t, "/mcp", "", "", initBody)
	if w.Code != http.StatusUnauthorized || !strings.Contains(w.Header().Get("WWW-Authenticate"), "resource_metadata=") {
		t.Fatalf("no token: %d %q", w.Code, w.Header().Get("WWW-Authenticate"))
	}
	w = f.post(t, "/mcp", "not-a-token", "", initBody)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("bad token: %d", w.Code)
	}
	req := httptest.NewRequest(http.MethodGet, "/.well-known/oauth-protected-resource", nil)
	req.Host = "erp.example.com"
	rec := httptest.NewRecorder()
	f.r.ServeHTTP(rec, req)
	var meta map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &meta)
	if rec.Code != http.StatusOK || meta["resource"] != "http://erp.example.com/mcp" {
		t.Fatalf("resource metadata: %d %s", rec.Code, rec.Body.String())
	}
}

func TestStreamableToolCalls(t *testing.T) {
	f := setup(t)
	read := f.token(t, f.owner, "read")
	sid := f.open(t, "?toolsets=essentials", read)

	// tools/list honours ?toolsets=
	w := f.post(t, "/mcp", read, sid, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	var list struct {
		Tools []struct {
			Name        string         `json:"name"`
			InputSchema map[string]any `json:"inputSchema"`
		} `json:"tools"`
	}
	_ = json.Unmarshal(decode(t, w).Result, &list)
	if len(list.Tools) < 50 || len(list.Tools) > 65 {
		t.Fatalf("essentials: %d tools", len(list.Tools))
	}
	if strings.Contains(w.Body.String(), `"$ref"`) {
		t.Error("tools/list contains $ref")
	}

	// A read tool works through the real routes.
	res := f.call(t, read, sid, "list_parties", `{}`)
	if res.IsError {
		t.Fatalf("list_parties: %s", text(res))
	}

	// A write tool is refused for a read-scope token by the backend itself.
	res = f.call(t, read, sid, "create_party", `{"name":"Ramesh Traders","party_type":"customer"}`)
	if !res.IsError || !strings.Contains(text(res), "insufficient_scope") {
		t.Fatalf("create_party with read scope: %v %s", res.IsError, text(res))
	}

	// Arguments are validated against the schema.
	res = f.call(t, read, sid, "get_party", `{"id":"not-a-uuid"}`)
	if !res.IsError || !strings.Contains(text(res), "invalid uuid") {
		t.Fatalf("validation: %s", text(res))
	}

	// Tools outside the connection's filter don't exist for it.
	w = f.post(t, "/mcp", read, sid, `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"delete_invoice","arguments":{}}}`)
	if r := decode(t, w); r.Error == nil || r.Error.Code != -32602 {
		t.Fatalf("filtered tool: %s", w.Body.String())
	}

	// search fans out over the list endpoints.
	res = f.call(t, read, sid, "search", `{"query":"ramesh"}`)
	if res.IsError || !strings.HasPrefix(text(res), `{"results":`) {
		t.Fatalf("search: %s", text(res))
	}

	// The session belongs to its user.
	other := f.token(t, f.clerk, "read")
	if w := f.post(t, "/mcp", other, sid, `{"jsonrpc":"2.0","id":4,"method":"tools/list"}`); w.Code != http.StatusForbidden {
		t.Fatalf("foreign session: %d", w.Code)
	}

	// DELETE ends the session.
	req := httptest.NewRequest(http.MethodDelete, "/mcp", nil)
	req.Header.Set("Authorization", "Bearer "+read)
	req.Header.Set("Mcp-Session-Id", sid)
	rec := httptest.NewRecorder()
	f.r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("delete: %d", rec.Code)
	}
	if w := f.post(t, "/mcp", read, sid, `{"jsonrpc":"2.0","id":5,"method":"tools/list"}`); w.Code != http.StatusNotFound {
		t.Fatalf("after delete: %d", w.Code)
	}
}

func TestWriteToolCreatesRecord(t *testing.T) {
	f := setup(t)
	tok := f.token(t, f.owner, "read write")
	sid := f.open(t, "", tok)
	res := f.call(t, tok, sid, "create_party", `{"name":"Ramesh Traders","party_type":"customer","phone":"9876543210"}`)
	if res.IsError {
		t.Fatalf("create_party: %s", text(res))
	}
	res = f.call(t, tok, sid, "search", `{"query":"Ramesh","types":["party"]}`)
	if !strings.Contains(text(res), "Ramesh Traders") || !strings.Contains(text(res), `"id":"party:`) {
		t.Fatalf("search after create: %s", text(res))
	}
	var hits struct {
		Results []struct{ ID string } `json:"results"`
	}
	_ = json.Unmarshal([]byte(text(res)), &hits)
	res = f.call(t, tok, sid, "fetch", `{"id":"`+hits.Results[0].ID+`"}`)
	if res.IsError || !strings.Contains(text(res), "Ramesh Traders") {
		t.Fatalf("fetch: %s", text(res))
	}
}

func TestLegacySSE(t *testing.T) {
	f := setup(t)
	srv := httptest.NewServer(f.r)
	defer srv.Close()
	tok := f.token(t, f.owner, "read")

	req, _ := http.NewRequest(http.MethodGet, srv.URL+"/sse?toolsets=core", nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "text/event-stream")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	if !strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("content-type %q", res.Header.Get("Content-Type"))
	}
	events := make(chan [2]string, 8)
	go func() {
		sc := bufio.NewScanner(res.Body)
		sc.Buffer(make([]byte, 1<<20), 1<<22)
		var ev string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case strings.HasPrefix(line, "event: "):
				ev = strings.TrimPrefix(line, "event: ")
			case strings.HasPrefix(line, "data: "):
				events <- [2]string{ev, strings.TrimPrefix(line, "data: ")}
			}
		}
		close(events)
	}()
	next := func() [2]string {
		select {
		case e := <-events:
			return e
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for SSE event")
		}
		return [2]string{}
	}
	ep := next()
	if ep[0] != "endpoint" || !strings.HasPrefix(ep[1], "/messages?sessionId=") {
		t.Fatalf("endpoint event: %v", ep)
	}
	postMsg := func(body string) {
		r, err := http.Post(srv.URL+ep[1], "application/json", strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, r.Body)
		r.Body.Close()
		if r.StatusCode != http.StatusAccepted {
			t.Fatalf("POST /messages: %d", r.StatusCode)
		}
	}
	postMsg(initBody)
	if e := next(); e[0] != "message" || !strings.Contains(e[1], `"protocolVersion":"2025-06-18"`) {
		t.Fatalf("initialize over SSE: %v", e)
	}
	postMsg(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"get_profile","arguments":{}}}`)
	if e := next(); !strings.Contains(e[1], f.owner.Email) {
		t.Fatalf("get_profile over SSE: %v", e)
	}
}

func TestStateless(t *testing.T) {
	t.Setenv("MCP_STATELESS", "true")
	f := setup(t)
	tok := f.token(t, f.owner, "read")
	w := f.post(t, "/mcp?toolsets=core", tok, "", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"get_profile","arguments":{}}}`)
	if w.Code != http.StatusOK || w.Header().Get("Mcp-Session-Id") != "" || !strings.Contains(w.Body.String(), f.owner.Email) {
		t.Fatalf("stateless call: %d %s", w.Code, w.Body.String())
	}
}

func contains(list []string, s string) bool {
	for _, v := range list {
		if v == s {
			return true
		}
	}
	return false
}
