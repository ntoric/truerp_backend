package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/textproto"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"
)

// apiClient calls the TruERP REST API in-process through the gin router, as
// the connection's user. It never re-authenticates by itself: it only uses
// the token the MCP client presented (or the staff/customer token exchanged
// for it).
type apiClient struct {
	srv *Server

	mu      sync.Mutex
	token   string
	storeID string
	// Error shown when there is no token at all (unlinked staff chat).
	missing string
	// The MCP caller's address, so rate limits, IP rules and audit logs see
	// the real client.
	remoteAddr string
	// Public origin of the MCP endpoint, for download links.
	publicBase string
}

func (c *apiClient) snapshot() (token, storeID, missing string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.token, c.storeID, c.missing
}

func (c *apiClient) set(token, storeID, missing string) {
	c.mu.Lock()
	c.token, c.storeID, c.missing = token, storeID, missing
	c.mu.Unlock()
}

func (c *apiClient) setToken(token string) {
	c.mu.Lock()
	c.token = token
	c.mu.Unlock()
}

// withToken returns a client for the same caller that uses another token and
// no store override (customer portal tokens).
func (c *apiClient) withToken(token string) *apiClient {
	return &apiClient{srv: c.srv, token: token, remoteAddr: c.remoteAddr, publicBase: c.publicBase}
}

// APIError is a non-2xx answer from the REST API.
type APIError struct {
	Status int
	Body   any
	Path   string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("API %d %s on %s: %s", e.Status, http.StatusText(e.Status), e.Path, summarize(e.Body))
}

func summarize(body any) string {
	var s string
	switch b := body.(type) {
	case string:
		s = b
	case json.RawMessage:
		var buf bytes.Buffer
		if json.Compact(&buf, b) == nil {
			s = buf.String()
		} else {
			s = string(b)
		}
	default:
		raw, _ := json.Marshal(b)
		s = string(raw)
	}
	if s == "" {
		return "(empty body)"
	}
	if r := []rune(s); len(r) > 800 {
		return string(r[:800]) + "…"
	}
	return s
}

// apiResponse is a dispatched request's result.
type apiResponse struct {
	status int
	header http.Header
	body   []byte
}

type requestOpts struct {
	query       map[string]any
	body        any    // JSON body
	rawBody     []byte // pre-encoded body (multipart)
	contentType string
	accept      string
	timeout     time.Duration
	noAuth      bool
	// Bearer token instead of the client's (agent token for staff chat calls).
	bearer string
	// Skip the client's store override.
	noStore bool
}

func buildQuery(q map[string]any) string {
	vals := url.Values{}
	for k, v := range q {
		switch x := v.(type) {
		case nil:
			continue
		case string:
			if x == "" {
				continue
			}
			vals.Set(k, x)
		case []any:
			for _, item := range x {
				vals.Add(k, jsString(item))
			}
		case map[string]any:
			raw, _ := json.Marshal(x)
			vals.Set(k, string(raw))
		default:
			vals.Set(k, jsString(x))
		}
	}
	if len(vals) == 0 {
		return ""
	}
	return "?" + vals.Encode()
}

// jsString renders a scalar the way JavaScript's String() does for JSON values.
func jsString(v any) string {
	switch x := v.(type) {
	case nil:
		return ""
	case string:
		return x
	case bool:
		if x {
			return "true"
		}
		return "false"
	case json.Number:
		return x.String()
	case float64:
		raw, _ := json.Marshal(x)
		return string(raw)
	case map[string]any, []any:
		raw, _ := json.Marshal(x)
		return string(raw)
	}
	return fmt.Sprint(v)
}

// dispatch runs one request through the router.
func (c *apiClient) dispatch(ctx context.Context, method, path string, o requestOpts) (*apiResponse, error) {
	token, storeID, missing := c.snapshot()
	if o.bearer != "" {
		token = o.bearer
	}
	if !o.noAuth && token == "" {
		if missing != "" {
			return nil, errors.New(missing)
		}
		return nil, &APIError{Status: 401, Body: "The access token was rejected or has expired. Reconnect to refresh it.", Path: "/api/v1/oauth/token"}
	}
	timeout := o.timeout
	if timeout <= 0 {
		timeout = c.srv.cfg.Timeout
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	var body []byte
	contentType := o.contentType
	switch {
	case o.rawBody != nil:
		body = o.rawBody
	case o.body != nil:
		raw, err := json.Marshal(o.body)
		if err != nil {
			return nil, err
		}
		body = raw
		contentType = "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, "http://truerp.internal"+path+buildQuery(o.query), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.RemoteAddr = c.remoteAddr
	if req.RemoteAddr == "" {
		req.RemoteAddr = "127.0.0.1:0"
	}
	accept := o.accept
	if accept == "" {
		accept = "application/json"
	}
	req.Header.Set("Accept", accept)
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("X-Truerp-Via", "mcp")
	if !o.noAuth {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if storeID != "" && !o.noStore {
		req.Header.Set("X-Store-ID", storeID)
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}

	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if p := recover(); p != nil {
				rec.Code = http.StatusInternalServerError
			}
		}()
		c.srv.handler.ServeHTTP(rec, req)
	}()
	select {
	case <-done:
	case <-ctx.Done():
		return nil, fmt.Errorf("the TruERP API did not answer within %s (%s %s)", timeout, method, path)
	}
	return &apiResponse{status: rec.Code, header: rec.Header(), body: rec.Body.Bytes()}, nil
}

// request performs a JSON API call and returns the parsed body: a
// json.RawMessage for JSON responses, a string otherwise.
func (c *apiClient) request(ctx context.Context, method, path string, o requestOpts) (any, error) {
	res, err := c.dispatch(ctx, method, path, o)
	if err != nil {
		return nil, err
	}
	var data any
	if strings.Contains(res.header.Get("Content-Type"), "application/json") {
		if json.Valid(res.body) {
			data = json.RawMessage(res.body)
		} else {
			data = json.RawMessage("{}")
		}
	} else {
		data = string(res.body)
	}
	if res.status < 200 || res.status >= 300 {
		return nil, &APIError{Status: res.status, Body: data, Path: path}
	}
	return data, nil
}

func (c *apiClient) get(ctx context.Context, path string, query map[string]any) (any, error) {
	return c.request(ctx, http.MethodGet, path, requestOpts{query: query})
}

func (c *apiClient) post(ctx context.Context, path string, body any) (any, error) {
	return c.request(ctx, http.MethodPost, path, requestOpts{body: body})
}

// getObject fetches a JSON object (nil when the answer isn't one).
func (c *apiClient) getObject(ctx context.Context, path string, query map[string]any) (map[string]any, error) {
	data, err := c.get(ctx, path, query)
	if err != nil {
		return nil, err
	}
	return decodeObject(data), nil
}

func decodeObject(data any) map[string]any {
	raw, ok := data.(json.RawMessage)
	if !ok {
		return nil
	}
	var m map[string]any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&m) != nil {
		return nil
	}
	return m
}

func decodeAny(data any) any {
	raw, ok := data.(json.RawMessage)
	if !ok {
		return data
	}
	var v any
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()
	if dec.Decode(&v) != nil {
		return nil
	}
	return v
}

type downloaded struct {
	base64   string
	mimeType string
	fileName string
	bytes    int
	raw      []byte
}

var dispositionRe = regexp.MustCompile(`(?i)filename\*?=(?:UTF-8'')?"?([^";]+)"?`)

// download fetches a binary endpoint (PDF, Excel, ZIP…).
func (c *apiClient) download(ctx context.Context, method, path string, query map[string]any, body any) (*downloaded, error) {
	timeout := c.srv.cfg.Timeout
	if timeout < 2*time.Minute {
		timeout = 2 * time.Minute
	}
	res, err := c.dispatch(ctx, method, path, requestOpts{query: query, body: body, accept: "*/*", timeout: timeout})
	if err != nil {
		return nil, err
	}
	if res.status < 200 || res.status >= 300 {
		return nil, &APIError{Status: res.status, Body: string(res.body), Path: path}
	}
	mimeType := strings.TrimSpace(strings.Split(res.header.Get("Content-Type"), ";")[0])
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	d := &downloaded{base64: base64.StdEncoding.EncodeToString(res.body), mimeType: mimeType, bytes: len(res.body), raw: res.body}
	if m := dispositionRe.FindStringSubmatch(res.header.Get("Content-Disposition")); m != nil {
		if name, err := url.PathUnescape(m[1]); err == nil {
			d.fileName = name
		} else {
			d.fileName = m[1]
		}
	}
	return d, nil
}

type uploadFile struct {
	field, fileName, mimeType string
	data                      []byte
}

// upload sends a multipart/form-data request.
func (c *apiClient) upload(ctx context.Context, method, path string, fields map[string]any, file uploadFile) (any, error) {
	var buf bytes.Buffer
	w := multipart.NewWriter(&buf)
	for k, v := range fields {
		if v == nil {
			continue
		}
		s := jsString(v)
		if s == "" {
			continue
		}
		if err := w.WriteField(k, s); err != nil {
			return nil, err
		}
	}
	h := make(textproto.MIMEHeader)
	h.Set("Content-Disposition", fmt.Sprintf(`form-data; name="%s"; filename="%s"`, escapeQuotes(file.field), escapeQuotes(file.fileName)))
	h.Set("Content-Type", file.mimeType)
	part, err := w.CreatePart(h)
	if err != nil {
		return nil, err
	}
	if _, err := part.Write(file.data); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	timeout := c.srv.cfg.Timeout
	if timeout < 5*time.Minute {
		timeout = 5 * time.Minute
	}
	return c.request(ctx, method, path, requestOpts{rawBody: buf.Bytes(), contentType: w.FormDataContentType(), timeout: timeout})
}

func escapeQuotes(s string) string {
	return strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(s)
}

// rawJSON wraps a response body as JSON when it is valid JSON.
func rawJSON(b []byte) any {
	if json.Valid(b) {
		return json.RawMessage(b)
	}
	return nil
}
