package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
)

// Routes (on the backend's own origin):
//
//	POST/GET/DELETE /mcp          Streamable HTTP (MCP 2025-03-26+)   ← use this
//	GET /sse + POST /messages     legacy HTTP+SSE (MCP 2024-11-05)
//	GET /.well-known/oauth-protected-resource[/mcp]   RFC 9728 metadata
//	GET /openapi.json             ChatGPT Custom GPT Actions schema
//
// Every MCP request needs "Authorization: Bearer <token>" issued by this
// backend (OAuth or a normal login token). A connection can narrow its tools
// with ?toolsets=essentials&readonly=true&include=…&exclude=…, and super
// admins pick a store with X-Store-ID or ?store_id=.

//go:embed openapi.json
var openAPIDoc []byte

const serverName = "truerp-mcp-server"

var userAgent = serverName

// supported protocol versions, newest first.
var protocolVersions = []string{"2025-11-25", "2025-06-18", "2025-03-26", "2024-11-05", "2024-10-07"}

var oauthScopes = []string{"read", "write", "admin", "erp"}

// Config is read from the environment.
type Config struct {
	Enabled          bool
	PublicURL        string // public origin, e.g. https://api.example.com (default: from Host / X-Forwarded-*)
	AppURL           string // frontend origin for links in search/fetch results
	PublicAPIURL     string // for /openapi.json (default: PublicURL)
	Filter           Filter // default tool filter
	DefaultPageSize  int
	MaxResultChars   int
	MaxDownloadBytes int
	MaxUploadBytes   int
	MaxBodyBytes     int64
	SessionTTL       time.Duration
	MaxSessions      int
	Stateless        bool
	Timeout          time.Duration
	FileURLTTL       time.Duration // lifetime of download links
	FileStoreBytes   int           // memory cap for files behind download links
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(strings.TrimSpace(os.Getenv(name))); err == nil {
		return v
	}
	return def
}

func positive(n, def int) int {
	if n > 0 {
		return n
	}
	return def
}

// ConfigFromEnv reads MCP_* settings.
func ConfigFromEnv() Config {
	enabled := true
	if on, set := truthy(os.Getenv("MCP_ENABLED")); set {
		enabled = on
	}
	ro, _ := truthy(os.Getenv("MCP_READ_ONLY"))
	stateless, _ := truthy(os.Getenv("MCP_STATELESS"))
	trim := func(name string) string { return strings.TrimRight(strings.TrimSpace(os.Getenv(name)), "/") }
	pageSize := envInt("MCP_DEFAULT_PAGE_SIZE", 25)
	if pageSize < 0 {
		pageSize = 0
	}
	return Config{
		Enabled:      enabled,
		PublicURL:    trim("MCP_PUBLIC_URL"),
		AppURL:       trim("TRUERP_APP_URL"),
		PublicAPIURL: trim("TRUERP_PUBLIC_API_URL"),
		Filter: Filter{
			Toolsets: csv(os.Getenv("MCP_TOOLSETS")),
			ReadOnly: ro,
			Include:  csv(os.Getenv("MCP_INCLUDE_TOOLS")),
			Exclude:  csv(os.Getenv("MCP_EXCLUDE_TOOLS")),
		},
		DefaultPageSize:  pageSize,
		MaxResultChars:   positive(envInt("MCP_MAX_RESULT_CHARS", 60000), 60000),
		MaxDownloadBytes: positive(envInt("MCP_MAX_DOWNLOAD_MB", 10), 10) << 20,
		MaxUploadBytes:   positive(envInt("MCP_MAX_UPLOAD_MB", 20), 20) << 20,
		MaxBodyBytes:     int64(positive(envInt("MCP_MAX_BODY_MB", 30), 30)) << 20,
		SessionTTL:       time.Duration(positive(envInt("MCP_SESSION_TTL_MINUTES", 30), 30)) * time.Minute,
		MaxSessions:      positive(envInt("MCP_MAX_SESSIONS", 1000), 1000),
		Stateless:        stateless,
		Timeout:          time.Duration(positive(envInt("MCP_TOOL_TIMEOUT_MS", 60000), 60000)) * time.Millisecond,
		FileURLTTL:       time.Duration(positive(envInt("MCP_FILE_URL_TTL_MINUTES", 30), 30)) * time.Minute,
		FileStoreBytes:   positive(envInt("MCP_FILE_STORE_MB", 200), 200) << 20,
	}
}

// Options wires the server into the backend.
type Options struct {
	Config Config
	// Issuer returns the OAuth issuer URL for a request (the backend's own
	// authorization server).
	Issuer func(c *gin.Context) string
}

// Server is the MCP server.
type Server struct {
	cfg     Config
	catalog *Catalog
	handler http.Handler
	issuer  func(c *gin.Context) string

	mu       sync.Mutex
	sessions map[string]*session

	tokenMu    sync.Mutex
	tokenCache map[string]cachedPrincipal

	files *fileStore // download links
}

type principal struct {
	sub     string
	token   string
	storeID string
	scope   string
	role    string
	chat    *chatPrincipal
}

type chatPrincipal struct {
	agentToken string
	identity   string
	linked     bool
	disabled   bool
}

type cachedPrincipal struct {
	p     principal
	until time.Time
}

type session struct {
	id       string
	kind     string // streamable | sse
	sub      string
	filter   Filter
	tools    []*Tool
	allowed  map[string]*Tool
	api      *apiClient
	chat     *chatContext
	lastSeen time.Time

	out    chan []byte   // sse: messages to stream
	closed chan struct{} // closed when the session ends
	once   sync.Once
}

func (s *session) close() { s.once.Do(func() { close(s.closed) }) }

// Register mounts the MCP routes on r. Tools are dispatched through r itself.
func Register(r *gin.Engine, opts Options) (*Server, error) {
	cat, err := LoadCatalog()
	if err != nil {
		return nil, err
	}
	s := &Server{
		cfg:        opts.Config,
		catalog:    cat,
		handler:    r,
		issuer:     opts.Issuer,
		sessions:   map[string]*session{},
		tokenCache: map[string]cachedPrincipal{},
		files:      newFileStore(positiveDuration(opts.Config.FileURLTTL, 30*time.Minute), opts.Config.FileStoreBytes),
	}
	userAgent = serverName + "/" + cat.Meta.Version
	if !s.cfg.Enabled {
		log.Printf("MCP server disabled (MCP_ENABLED=false)")
		return s, nil
	}

	r.POST("/mcp", s.handleStreamable)
	r.GET("/mcp", s.handleStreamable)
	r.DELETE("/mcp", s.handleStreamable)
	r.GET("/sse", s.handleSSE)
	r.POST("/messages", s.handleMessages)
	r.GET("/.well-known/oauth-protected-resource", s.handleResourceMetadata)
	r.GET("/.well-known/oauth-protected-resource/*resource", s.handleResourceMetadata)
	r.GET("/openapi.json", s.handleOpenAPI)
	r.GET("/mcp/files/:token/:name", s.handleFile)
	r.HEAD("/mcp/files/:token/:name", s.handleFile)

	go s.sweep()
	log.Printf("MCP server %s: %d tools at /mcp (Streamable HTTP) and /sse (legacy), default %s%s",
		cat.Meta.Version, len(cat.Tools), s.cfg.Filter.Describe(), map[bool]string{true: " (stateless)"}[s.cfg.Stateless])
	return s, nil
}

// ---------------------------------------------------------------------------
// helpers
// ---------------------------------------------------------------------------

func (s *Server) publicBase(c *gin.Context) string {
	if s.cfg.PublicURL != "" {
		return s.cfg.PublicURL
	}
	proto := strings.TrimSpace(strings.Split(c.GetHeader("X-Forwarded-Proto"), ",")[0])
	if proto == "" {
		proto = "http"
		if c.Request.TLS != nil {
			proto = "https"
		}
	}
	host := strings.TrimSpace(strings.Split(c.GetHeader("X-Forwarded-Host"), ",")[0])
	if host == "" {
		host = c.Request.Host
	}
	return proto + "://" + host
}

func positiveDuration(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

func noStoreJSON(c *gin.Context, status int, body any) {
	c.Header("Cache-Control", "no-store")
	c.JSON(status, body)
}

func (s *Server) unauthorized(c *gin.Context, code, description string) {
	c.Header("WWW-Authenticate", fmt.Sprintf(`Bearer realm="truerp-mcp", resource_metadata="%s/.well-known/oauth-protected-resource", error="%s", error_description="%s", scope="%s"`,
		s.publicBase(c), code, description, strings.Join(oauthScopes, " ")))
	noStoreJSON(c, http.StatusUnauthorized, gin.H{"error": code, "error_description": description})
}

func (s *Server) handleResourceMetadata(c *gin.Context) {
	suffix := strings.TrimRight(c.Param("resource"), "/")
	if suffix == "" {
		suffix = "/mcp"
	}
	base := s.publicBase(c)
	issuer := base
	if s.issuer != nil {
		issuer = s.issuer(c)
	}
	c.Header("Cache-Control", "public, max-age=300")
	c.JSON(http.StatusOK, gin.H{
		"resource":                 base + suffix,
		"authorization_servers":    []string{issuer},
		"scopes_supported":         oauthScopes,
		"bearer_methods_supported": []string{"header"},
		"resource_name":            "TruERP",
	})
}

func (s *Server) handleOpenAPI(c *gin.Context) {
	base := s.cfg.PublicAPIURL
	if base == "" {
		base = s.publicBase(c)
	}
	c.Data(http.StatusOK, "application/json", bytes.ReplaceAll(openAPIDoc, []byte("https://YOUR_API_DOMAIN"), []byte(base)))
}

func bearer(c *gin.Context, allowQuery bool) string {
	h := c.GetHeader("Authorization")
	if len(h) > 7 && strings.EqualFold(h[:7], "bearer ") {
		return strings.TrimSpace(h[7:])
	}
	// Query-string tokens only on the legacy SSE GET, where some clients
	// can't set headers on EventSource.
	if allowQuery {
		return c.Query("access_token")
	}
	return ""
}

func remoteAddr(c *gin.Context) string { return c.ClientIP() + ":0" }

// validateToken checks a token with the backend's userinfo endpoint (cached 60 s).
func (s *Server) validateToken(ctx context.Context, token, addr string) (*principal, error) {
	key := hashKey(token)
	s.tokenMu.Lock()
	hit, ok := s.tokenCache[key]
	s.tokenMu.Unlock()
	if ok && hit.until.After(time.Now()) {
		p := hit.p
		p.token = token
		return &p, nil
	}
	api := &apiClient{srv: s, token: token, remoteAddr: addr}
	res, err := api.dispatch(ctx, http.MethodGet, "/api/v1/oauth/userinfo", requestOpts{timeout: 15 * time.Second})
	if err != nil {
		return nil, err
	}
	if res.status != http.StatusOK {
		s.tokenMu.Lock()
		delete(s.tokenCache, key)
		s.tokenMu.Unlock()
		return nil, nil
	}
	u := decodeObject(rawJSON(res.body))
	p := principal{}
	for _, k := range []string{"sub", "user_id", "id"} {
		if v := str(u[k]); v != "" {
			p.sub = v
			break
		}
	}
	if p.sub == "" {
		return nil, nil
	}
	p.storeID = str(u["store_id"])
	p.scope = str(u["scope"])
	p.role = str(u["role"])
	s.tokenMu.Lock()
	s.tokenCache[key] = cachedPrincipal{p: p, until: time.Now().Add(time.Minute)}
	if len(s.tokenCache) > 10000 {
		for k, v := range s.tokenCache {
			if v.until.Before(time.Now()) {
				delete(s.tokenCache, k)
			}
		}
	}
	s.tokenMu.Unlock()
	p.token = token
	return &p, nil
}

// authenticate resolves the caller; it writes the error response itself.
func (s *Server) authenticate(c *gin.Context, allowQueryToken bool) *principal {
	token := bearer(c, allowQueryToken)
	if token == "" {
		s.unauthorized(c, "invalid_request", "Authorization required. Sign in with OAuth to connect.")
		return nil
	}
	p, err := s.validateToken(c.Request.Context(), token, remoteAddr(c))
	if err != nil {
		noStoreJSON(c, http.StatusBadGateway, gin.H{"error": "backend_unavailable", "error_description": err.Error()})
		return nil
	}
	if p == nil {
		s.unauthorized(c, "invalid_token", "The access token is invalid or expired")
		return nil
	}
	if contains(strings.Fields(p.scope), "staff_chat") {
		// Staff chat agent: act as the staff member who linked this chat.
		ident := strings.TrimSpace(c.GetHeader(chatIdentityHeader))
		if len(ident) > 200 {
			ident = ident[:200]
		}
		api := &apiClient{srv: s, remoteAddr: remoteAddr(c)}
		staff, err := s.resolveStaff(c.Request.Context(), api, token, ident)
		if err != nil {
			noStoreJSON(c, http.StatusBadGateway, gin.H{"error": "backend_unavailable", "error_description": err.Error()})
			return nil
		}
		// Sessions are bound to the chat (agent + identity), not the linked
		// user, so a chat keeps its session when it links or unlinks.
		sum := sha256.Sum256([]byte(ident))
		cp := &principal{sub: "chat:" + p.sub + ":" + hex.EncodeToString(sum[:])[:16], chat: &chatPrincipal{agentToken: token, identity: ident, linked: staff != nil, disabled: staff != nil && staff.disabled}}
		if staff != nil {
			cp.token, cp.storeID, cp.role = staff.token, staff.storeID, staff.user.Role
		}
		return cp
	}
	return p
}

func storeIDFor(c *gin.Context, p *principal) string {
	if p.chat != nil {
		return p.storeID // always the store the chat was linked in
	}
	if h := strings.TrimSpace(c.GetHeader("X-Store-ID")); h != "" {
		return h
	}
	if q := c.Query("store_id"); q != "" {
		return q
	}
	return p.storeID
}

func chatMessage(p *principal) string {
	if p.chat == nil {
		return ""
	}
	if p.chat.disabled {
		return chatDisabledMessage
	}
	if p.chat.identity != "" {
		return notLinkedMessage
	}
	return noIdentityMessage
}

func (s *Server) newSession(c *gin.Context, p *principal, kind string) *session {
	filter := s.cfg.Filter.withQuery(c.Query)
	var chat *chatContext
	if p.chat != nil {
		chat = &chatContext{agentToken: p.chat.agentToken, identity: p.chat.identity}
		// Staff chat connections always get the link tools.
		filter.Always = append(append([]string{}, filter.Always...), s.catalog.Meta.StaffChatTools...)
	}
	tools := s.catalog.Select(filter)
	allowed := make(map[string]*Tool, len(tools))
	for _, t := range tools {
		allowed[t.Name] = t
	}
	return &session{
		id:       uuid.NewString(),
		kind:     kind,
		sub:      p.sub,
		filter:   filter,
		tools:    tools,
		allowed:  allowed,
		api:      &apiClient{srv: s, token: p.token, storeID: storeIDFor(c, p), missing: chatMessage(p), remoteAddr: remoteAddr(c), publicBase: s.publicBase(c)},
		chat:     chat,
		lastSeen: time.Now(),
		closed:   make(chan struct{}),
	}
}

// claim checks a request on an existing session belongs to its owner and
// picks up a refreshed token.
func (s *Server) claim(c *gin.Context, sess *session, p *principal) bool {
	if sess.sub != p.sub {
		noStoreJSON(c, http.StatusForbidden, gin.H{"error": "forbidden", "error_description": "This MCP session belongs to another user"})
		return false
	}
	if p.chat != nil {
		// The chat may have linked, unlinked or refreshed since the last request.
		if sess.chat != nil {
			sess.chat.setAgentToken(p.chat.agentToken)
		}
		sess.api.set(p.token, p.storeID, chatMessage(p))
	} else if p.token != "" {
		sess.api.setToken(p.token)
	}
	s.mu.Lock()
	sess.lastSeen = time.Now()
	s.mu.Unlock()
	return true
}

func (s *Server) addSession(sess *session) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.sessions) >= s.cfg.MaxSessions {
		var oldest *session
		for _, x := range s.sessions {
			if oldest == nil || x.lastSeen.Before(oldest.lastSeen) {
				oldest = x
			}
		}
		if oldest != nil {
			delete(s.sessions, oldest.id)
			oldest.close()
		}
	}
	s.sessions[sess.id] = sess
}

func (s *Server) getSession(id string) *session {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sessions[id]
}

func (s *Server) closeSession(id string) {
	s.mu.Lock()
	sess := s.sessions[id]
	delete(s.sessions, id)
	s.mu.Unlock()
	if sess != nil {
		sess.close()
	}
}

func (s *Server) sweep() {
	t := time.NewTicker(time.Minute)
	defer t.Stop()
	for range t.C {
		cutoff := time.Now().Add(-s.cfg.SessionTTL)
		var stale []string
		s.mu.Lock()
		for id, x := range s.sessions {
			if x.lastSeen.Before(cutoff) {
				stale = append(stale, id)
			}
		}
		s.mu.Unlock()
		for _, id := range stale {
			s.closeSession(id)
		}
	}
}

// SessionCount reports open sessions (for health checks and tests).
func (s *Server) SessionCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sessions)
}

// ---------------------------------------------------------------------------
// JSON-RPC
// ---------------------------------------------------------------------------

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
}

func (m *rpcMessage) isRequest() bool {
	return m.Method != "" && len(m.ID) > 0 && string(m.ID) != "null"
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

func rpcErr(id json.RawMessage, code int, msg string) rpcResponse {
	if len(id) == 0 {
		id = json.RawMessage("null")
	}
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}}
}

// parseBody reads one JSON-RPC message or a batch.
func parseBody(raw []byte) ([]rpcMessage, bool, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 {
		return nil, false, errors.New("empty body")
	}
	if raw[0] == '[' {
		var batch []rpcMessage
		if err := json.Unmarshal(raw, &batch); err != nil {
			return nil, true, err
		}
		return batch, true, nil
	}
	var m rpcMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, false, err
	}
	return []rpcMessage{m}, false, nil
}

func (s *Server) instructions(sess *session) string {
	if sess.chat != nil {
		return s.catalog.Meta.StaffChatInstructions
	}
	return s.catalog.Meta.Instructions
}

func negotiate(requested string) string {
	for _, v := range protocolVersions {
		if v == requested {
			return v
		}
	}
	return protocolVersions[1]
}

// handle answers one request; it returns nil for notifications.
func (s *Server) handle(ctx context.Context, sess *session, m rpcMessage) *rpcResponse {
	if !m.isRequest() {
		return nil
	}
	ok := func(result any) *rpcResponse { return &rpcResponse{JSONRPC: "2.0", ID: m.ID, Result: result} }
	fail := func(code int, msg string) *rpcResponse { r := rpcErr(m.ID, code, msg); return &r }

	switch m.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		_ = json.Unmarshal(m.Params, &p)
		return ok(gin.H{
			"protocolVersion": negotiate(p.ProtocolVersion),
			"capabilities":    gin.H{"tools": gin.H{"listChanged": true}},
			"serverInfo":      gin.H{"name": serverName, "version": s.catalog.Meta.Version},
			"instructions":    s.instructions(sess),
		})
	case "ping":
		return ok(gin.H{})
	case "tools/list":
		tools := make([]toolJSON, len(sess.tools))
		for i, t := range sess.tools {
			tools[i] = t.listJSON()
		}
		return ok(gin.H{"tools": tools})
	case "tools/call":
		var p struct {
			Name      string          `json:"name"`
			Arguments json.RawMessage `json:"arguments"`
		}
		if err := json.Unmarshal(m.Params, &p); err != nil {
			return fail(-32602, "Invalid params: "+err.Error())
		}
		t := sess.allowed[p.Name]
		if t == nil {
			return fail(-32602, fmt.Sprintf("MCP error -32602: Tool %s not found", p.Name))
		}
		var args map[string]any
		if len(p.Arguments) > 0 && string(p.Arguments) != "null" {
			dec := json.NewDecoder(bytes.NewReader(p.Arguments))
			dec.UseNumber()
			if err := dec.Decode(&args); err != nil {
				return ok(&toolResult{Content: []content{{Type: "text", Text: "MCP error -32602: arguments must be a JSON object"}}, IsError: true})
			}
		}
		clean, err := validateArgs(t.schema, args)
		if err != nil {
			return ok(&toolResult{Content: []content{{Type: "text", Text: fmt.Sprintf("MCP error -32602: Input validation error: Invalid arguments for tool %s: %s", t.Name, err)}}, IsError: true})
		}
		return ok(s.call(ctx, t, &toolContext{api: sess.api, chat: sess.chat}, clean))
	}
	return fail(-32601, "Method not found")
}

func (s *Server) handleAll(ctx context.Context, sess *session, msgs []rpcMessage, batch bool) any {
	var out []rpcResponse
	for _, m := range msgs {
		if m.JSONRPC != "2.0" && m.Method != "" {
			out = append(out, rpcErr(m.ID, -32600, "Invalid Request"))
			continue
		}
		if r := s.handle(ctx, sess, m); r != nil {
			out = append(out, *r)
		}
	}
	if len(out) == 0 {
		return nil
	}
	if batch {
		return out
	}
	return out[0]
}

func hasRequest(msgs []rpcMessage) bool {
	for _, m := range msgs {
		if m.isRequest() {
			return true
		}
	}
	return false
}

func hasInitialize(msgs []rpcMessage) bool {
	for _, m := range msgs {
		if m.Method == "initialize" && m.isRequest() {
			return true
		}
	}
	return false
}

func (s *Server) readBody(c *gin.Context) ([]rpcMessage, bool, bool) {
	raw, err := io.ReadAll(http.MaxBytesReader(c.Writer, c.Request.Body, s.cfg.MaxBodyBytes))
	if err != nil {
		noStoreJSON(c, http.StatusRequestEntityTooLarge, rpcErr(nil, -32600, "Request body too large"))
		return nil, false, false
	}
	msgs, batch, err := parseBody(raw)
	if err != nil {
		noStoreJSON(c, http.StatusBadRequest, rpcErr(nil, -32700, "Parse error: "+err.Error()))
		return nil, false, false
	}
	return msgs, batch, true
}

func writeRPC(c *gin.Context, sessionID string, reply any) {
	if sessionID != "" {
		c.Header("Mcp-Session-Id", sessionID)
	}
	if reply == nil {
		c.Status(http.StatusAccepted)
		return
	}
	c.Header("Cache-Control", "no-store")
	c.Header("Content-Type", "application/json")
	c.Status(http.StatusOK)
	_, _ = c.Writer.WriteString(marshalPlain(reply, false))
}

// ---------------------------------------------------------------------------
// Streamable HTTP
// ---------------------------------------------------------------------------

func (s *Server) handleStreamable(c *gin.Context) {
	method := c.Request.Method
	p := s.authenticate(c, false)
	if p == nil {
		return
	}

	if s.cfg.Stateless {
		if method != http.MethodPost {
			c.Header("Allow", "POST")
			noStoreJSON(c, http.StatusMethodNotAllowed, gin.H{"error": "method_not_allowed", "error_description": "Stateless mode only accepts POST"})
			return
		}
		msgs, batch, ok := s.readBody(c)
		if !ok {
			return
		}
		sess := s.newSession(c, p, "streamable")
		writeRPC(c, "", s.handleAll(c.Request.Context(), sess, msgs, batch))
		return
	}

	sessionID := c.GetHeader("Mcp-Session-Id")
	if sessionID != "" {
		sess := s.getSession(sessionID)
		if sess == nil || sess.kind != "streamable" {
			noStoreJSON(c, http.StatusNotFound, rpcErr(nil, -32001, "Session not found or expired. Re-initialize."))
			return
		}
		if !s.claim(c, sess, p) {
			return
		}
		switch method {
		case http.MethodDelete:
			s.closeSession(sessionID)
			c.Status(http.StatusOK)
		case http.MethodGet:
			// Standalone stream for server-initiated messages. This server
			// sends none, so it only keeps the connection alive.
			s.stream(c, sess, false)
		default:
			msgs, batch, ok := s.readBody(c)
			if !ok {
				return
			}
			writeRPC(c, sessionID, s.handleAll(c.Request.Context(), sess, msgs, batch))
		}
		return
	}

	if method != http.MethodPost {
		noStoreJSON(c, http.StatusBadRequest, rpcErr(nil, -32000, "Mcp-Session-Id header required"))
		return
	}
	msgs, batch, ok := s.readBody(c)
	if !ok {
		return
	}
	if !hasInitialize(msgs) {
		noStoreJSON(c, http.StatusBadRequest, rpcErr(nil, -32000, "No session: send initialize first"))
		return
	}
	sess := s.newSession(c, p, "streamable")
	s.addSession(sess)
	log.Printf("[mcp] session %s opened (streamable, user %s, %d tools, %s)", sess.id[:8], short(p.sub), len(sess.tools), sess.filter.Describe())
	writeRPC(c, sess.id, s.handleAll(c.Request.Context(), sess, msgs, batch))
}

func short(s string) string {
	if len(s) > 8 {
		return s[:8]
	}
	return s
}

// stream holds an SSE response open: it writes queued messages (legacy SSE
// sessions) and keep-alive pings until the client or session goes away.
func (s *Server) stream(c *gin.Context, sess *session, legacy bool) {
	w := c.Writer
	h := w.Header()
	h.Set("Content-Type", "text/event-stream")
	h.Set("Cache-Control", "no-cache, no-transform")
	h.Set("Connection", "keep-alive")
	h.Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if legacy {
		fmt.Fprintf(w, "event: endpoint\ndata: /messages?sessionId=%s\n\n", sess.id)
	}
	w.Flush()

	ping := time.NewTicker(25 * time.Second)
	defer ping.Stop()
	for {
		select {
		case msg := <-sess.out:
			fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
			w.Flush()
		case <-ping.C:
			_, _ = io.WriteString(w, ": ping\n\n")
			w.Flush()
			s.mu.Lock()
			sess.lastSeen = time.Now()
			s.mu.Unlock()
		case <-sess.closed:
			return
		case <-c.Request.Context().Done():
			if legacy {
				s.closeSession(sess.id)
			}
			return
		}
	}
}

// ---------------------------------------------------------------------------
// legacy HTTP+SSE
// ---------------------------------------------------------------------------

func (s *Server) handleSSE(c *gin.Context) {
	p := s.authenticate(c, true)
	if p == nil {
		return
	}
	sess := s.newSession(c, p, "sse")
	sess.out = make(chan []byte, 64)
	s.addSession(sess)
	log.Printf("[mcp] session %s opened (sse, user %s, %d tools, %s)", sess.id[:8], short(p.sub), len(sess.tools), sess.filter.Describe())
	s.stream(c, sess, true)
}

func (s *Server) handleMessages(c *gin.Context) {
	id := c.Query("sessionId")
	if id == "" {
		noStoreJSON(c, http.StatusBadRequest, gin.H{"error": "Missing sessionId parameter"})
		return
	}
	sess := s.getSession(id)
	if sess == nil || sess.kind != "sse" {
		noStoreJSON(c, http.StatusNotFound, gin.H{"error": "Session not found or expired"})
		return
	}
	// The stream was authenticated when it opened; a token on this request
	// (if any) must belong to the same user.
	if bearer(c, false) != "" {
		p := s.authenticate(c, false)
		if p == nil || !s.claim(c, sess, p) {
			return
		}
	} else {
		s.mu.Lock()
		sess.lastSeen = time.Now()
		s.mu.Unlock()
	}
	msgs, batch, ok := s.readBody(c)
	if !ok {
		return
	}
	c.String(http.StatusAccepted, "Accepted")
	if !hasRequest(msgs) {
		return
	}
	go func() {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		go func() {
			select {
			case <-sess.closed:
				cancel()
			case <-ctx.Done():
			}
		}()
		reply := s.handleAll(ctx, sess, msgs, batch)
		if reply == nil {
			return
		}
		select {
		case sess.out <- []byte(marshalPlain(reply, false)):
		case <-sess.closed:
		}
	}()
}
