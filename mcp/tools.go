package mcp

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

// toolContext is what a tool call runs with.
type toolContext struct {
	api  *apiClient
	chat *chatContext
}

// content is one MCP content block.
type content struct {
	Type     string    `json:"type"`
	Text     string    `json:"text,omitempty"`
	Resource *resource `json:"resource,omitempty"`
}

type resource struct {
	URI      string `json:"uri"`
	MimeType string `json:"mimeType,omitempty"`
	Blob     string `json:"blob,omitempty"`
}

// toolResult is a tools/call result.
type toolResult struct {
	Content []content `json:"content"`
	IsError bool      `json:"isError,omitempty"`
}

func textResult(text string) *toolResult {
	return &toolResult{Content: []content{{Type: "text", Text: text}}}
}

func errorResult(err error) *toolResult {
	return &toolResult{Content: []content{{Type: "text", Text: "Error: " + err.Error()}}, IsError: true}
}

// marshalPlain encodes v without HTML escaping (like JSON.stringify).
func marshalPlain(v any, indent bool) string {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(v); err != nil {
		return fmt.Sprint(v)
	}
	return strings.TrimSuffix(buf.String(), "\n")
}

// asResult renders data as pretty JSON text, truncated for the model.
func (s *Server) asResult(data any) *toolResult {
	var text string
	switch d := data.(type) {
	case string:
		text = d
	case json.RawMessage:
		var buf bytes.Buffer
		if json.Indent(&buf, d, "", "  ") == nil {
			text = buf.String()
		} else {
			text = string(d)
		}
	default:
		text = marshalPlain(d, true)
	}
	if max := s.cfg.MaxResultChars; max > 0 {
		if r := []rune(text); len(r) > max {
			text = string(r[:max]) + fmt.Sprintf("\n…[truncated at %d characters — narrow the query (filters, date range) or use page/per_page]", max)
		}
	}
	return textResult(text)
}

// okIfEmpty mirrors `data ?? { ok: true }`.
func okIfEmpty(data any) any {
	if data == nil {
		return map[string]any{"ok": true}
	}
	return data
}

var pathParamRe = regexp.MustCompile(`:([A-Za-z0-9_-]+)`)

// fillPath replaces :params in a route with argument values and returns the
// remaining arguments.
func fillPath(route string, args map[string]any) (string, map[string]any, error) {
	rest := make(map[string]any, len(args))
	for k, v := range args {
		rest[k] = v
	}
	var missing error
	filled := pathParamRe.ReplaceAllStringFunc(route, func(m string) string {
		key := m[1:]
		argKey := key
		if _, ok := rest[argKey]; !ok {
			argKey = snakeParam(key)
		}
		v := rest[argKey]
		delete(rest, argKey)
		s := jsString(v)
		if v == nil || s == "" {
			if missing == nil {
				missing = fmt.Errorf("Missing path parameter: %s", key)
			}
			return m
		}
		return url.PathEscape(s)
	})
	if missing != nil {
		return "", nil, missing
	}
	return filled, rest, nil
}

func pathKeys(route string) map[string]bool {
	keys := map[string]bool{}
	for _, m := range pathParamRe.FindAllStringSubmatch(route, -1) {
		keys[snakeParam(m[1])] = true
	}
	return keys
}

// snakeParam maps a route param to its argument name: "cycleId" and
// "cycle-id" both become "cycle_id".
func snakeParam(key string) string {
	var b strings.Builder
	for i, r := range key {
		switch {
		case r == '-':
			b.WriteByte('_')
		case r >= 'A' && r <= 'Z':
			if i > 0 {
				b.WriteByte('_')
			}
			b.WriteRune(r + ('a' - 'A'))
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}

// call runs a validated tool call.
func (s *Server) call(ctx context.Context, t *Tool, tc *toolContext, args map[string]any) (res *toolResult) {
	defer func() {
		if p := recover(); p != nil {
			res = errorResult(fmt.Errorf("internal error in %s: %v", t.Name, p))
		}
	}()
	switch t.Spec.Kind {
	case "endpoint":
		return s.runEndpoint(ctx, t, tc, args)
	case "download":
		return s.runDownload(ctx, t, tc, args)
	case "upload":
		return s.runUpload(ctx, t, tc, args)
	case "merge":
		return s.runMerge(ctx, t, tc, args)
	case "custom", "native":
		if fn := nativeTools[t.Name]; fn != nil {
			return fn(ctx, s, tc, args)
		}
	}
	return errorResult(fmt.Errorf("tool %s is not implemented", t.Name))
}

func (s *Server) runEndpoint(ctx context.Context, t *Tool, tc *toolContext, args map[string]any) *toolResult {
	filled, params, err := fillPath(t.Spec.Path, args)
	if err != nil {
		return errorResult(err)
	}
	method := t.Spec.Method
	style := t.Spec.ParamStyle
	toQuery := style == "query" || ((style == "" || style == "auto") && (method == http.MethodGet || method == http.MethodDelete))
	if t.Spec.Paginated && s.cfg.DefaultPageSize > 0 && params["page"] == nil && params["per_page"] == nil {
		params["page"] = 1
		params["per_page"] = s.cfg.DefaultPageSize
	}
	o := requestOpts{}
	if toQuery {
		o.query = params
	} else {
		o.body = params
	}
	data, err := tc.api.request(ctx, method, filled, o)
	if err != nil {
		return errorResult(err)
	}
	return s.asResult(okIfEmpty(data))
}

func (s *Server) runDownload(ctx context.Context, t *Tool, tc *toolContext, args map[string]any) *toolResult {
	delivery := takeDelivery(args)
	filled, params, err := fillPath(t.Spec.Path, args)
	if err != nil {
		return errorResult(err)
	}
	var f *downloaded
	if t.Spec.Method == http.MethodPost {
		f, err = tc.api.download(ctx, http.MethodPost, filled, nil, params)
	} else {
		f, err = tc.api.download(ctx, http.MethodGet, filled, params, nil)
	}
	if err != nil {
		return errorResult(err)
	}
	if max := s.cfg.MaxDownloadBytes; max > 0 && f.bytes > max {
		return errorResult(fmt.Errorf("The file is %.1f MB, over the %d MB limit. Narrow the date range or filters.", float64(f.bytes)/1048576, max/1048576))
	}
	name := f.fileName
	if name == "" {
		name = t.Spec.FileName
	}
	if name == "" {
		name = "document.pdf"
	}
	return s.deliver(tc.api, delivery, filled, name, f, fmt.Sprintf("Downloaded %s (%s, %d KB), attached as an embedded file.", name, f.mimeType, kb(f.bytes)))
}

func kb(n int) int {
	k := (n + 512) / 1024
	if k < 1 {
		return 1
	}
	return k
}

func fileResult(path, name string, f *downloaded, text string) *toolResult {
	return &toolResult{Content: []content{
		{Type: "resource", Resource: &resource{URI: "truerp://files" + path + "/" + url.PathEscape(name), MimeType: f.mimeType, Blob: f.base64}},
		{Type: "text", Text: text},
	}}
}

var mimeByExt = map[string]string{
	"csv":  "text/csv",
	"txt":  "text/plain",
	"xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	"xls":  "application/vnd.ms-excel",
	"zip":  "application/zip",
	"pdf":  "application/pdf",
	"png":  "image/png",
	"jpg":  "image/jpeg",
	"jpeg": "image/jpeg",
	"webp": "image/webp",
}

var dataURLPrefix = regexp.MustCompile(`^data:[^,]*,`)

func (s *Server) runUpload(ctx context.Context, t *Tool, tc *toolContext, args map[string]any) *toolResult {
	csvData, _ := args["csv_data"].(string)
	fileB64, _ := args["file_base64"].(string)
	fileName, _ := args["file_name"].(string)
	rest := map[string]any{}
	for k, v := range args {
		if k != "csv_data" && k != "file_base64" && k != "file_name" {
			rest[k] = v
		}
	}
	filled, fields, err := fillPath(t.Spec.Path, rest)
	if err != nil {
		return errorResult(err)
	}
	// An "options" object is sent as individual form fields.
	if opts, ok := fields["options"].(map[string]any); ok {
		delete(fields, "options")
		for k, v := range opts {
			fields[k] = v
		}
	}
	var data []byte
	switch {
	case csvData != "":
		data = []byte(csvData)
	case fileB64 != "":
		data, err = base64.StdEncoding.DecodeString(dataURLPrefix.ReplaceAllString(fileB64, ""))
		if err != nil {
			return errorResult(errors.New("file_base64 is not valid base64"))
		}
	default:
		return errorResult(errors.New("Provide the file as csv_data (text) or file_base64"))
	}
	if max := s.cfg.MaxUploadBytes; max > 0 && len(data) > max {
		return errorResult(fmt.Errorf("File is larger than %d MB", max/1048576))
	}
	name := fileName
	if name == "" {
		name = t.Spec.DefaultFileName
	}
	if name == "" {
		if csvData != "" {
			name = "upload.csv"
		} else {
			name = "upload.bin"
		}
	}
	ext := strings.ToLower(name[strings.LastIndex(name, ".")+1:])
	mimeType := mimeByExt[ext]
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}
	field := t.Spec.Field
	if field == "" {
		field = "file"
	}
	method := t.Spec.Method
	if method == "" {
		method = http.MethodPost
	}
	out, err := tc.api.upload(ctx, method, filled, fields, uploadFile{field: field, fileName: name, mimeType: mimeType, data: data})
	if err != nil {
		return errorResult(err)
	}
	return s.asResult(okIfEmpty(out))
}

// runMerge makes settings updates safe for partial input: read the current
// settings, overlay the fields the model passed, and send the merged object.
// Secret keys are never copied back from the (masked) GET response.
func (s *Server) runMerge(ctx context.Context, t *Tool, tc *toolContext, args map[string]any) *toolResult {
	filledPut, rest, err := fillPath(t.Spec.PutPath, args)
	if err != nil {
		return errorResult(err)
	}
	filledGet, _, err := fillPath(t.Spec.GetPath, args)
	if err != nil {
		return errorResult(err)
	}
	current, err := tc.api.getObject(ctx, filledGet, nil)
	if err != nil {
		return errorResult(err)
	}
	base := current
	if base == nil {
		base = map[string]any{}
	}
	if !t.Spec.NoUnwrap {
		for _, k := range []string{"settings", "design", "data", "config", "integration"} {
			if inner, ok := base[k].(map[string]any); ok {
				base = inner
				break
			}
		}
	}
	secret := map[string]bool{}
	for _, k := range t.Spec.SecretKeys {
		secret[k] = true
	}
	for _, k := range t.Spec.FreshKeys {
		secret[k] = true
	}
	skip := pathKeys(t.Spec.PutPath)
	props, _ := t.schema["properties"].(map[string]any)
	payload := map[string]any{}
	for key := range props {
		if skip[key] {
			continue
		}
		if v, ok := rest[key]; ok && v != nil {
			payload[key] = v
		} else if !secret[key] && base[key] != nil {
			payload[key] = base[key]
		}
	}
	for _, key := range t.Spec.PreserveKeys {
		if base[key] != nil {
			payload[key] = base[key]
		}
	}
	method := t.Spec.Method
	if method == "" {
		method = http.MethodPut
	}
	data, err := tc.api.request(ctx, method, filledPut, requestOpts{body: payload})
	if err != nil {
		return errorResult(err)
	}
	return s.asResult(okIfEmpty(data))
}
