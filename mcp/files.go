package mcp

import (
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/gin-gonic/gin"
)

// File delivery. Every file-producing tool (catalog kind "download" plus the
// native PDF tools in fileTools) takes a `delivery` argument:
//
//	embed (default) — the file is returned inline as a base64 resource
//	url             — the file is kept for a short time and a download link is returned
//	both            — inline file and link
//
// Links look like {public base}/mcp/files/{token}/{name}. The token is 256
// random bits and is the only credential, so anyone holding the link can
// download the file until it expires (MCP_FILE_URL_TTL_MINUTES, default 30).
// Files live in this process's memory (capped by MCP_FILE_STORE_MB): behind
// several replicas, route /mcp/files to the replica that served the MCP
// session (sticky sessions), as /mcp itself already needs.

const (
	deliveryEmbed = "embed"
	deliveryURL   = "url"
	deliveryBoth  = "both"
)

// fileTools are the native/custom tools that return a file.
var fileTools = map[string]bool{
	"export_list_pdf":           true,
	"download_db_backup_record": true,
	"portal_invoice_pdf":        true,
	"portal_statement_pdf":      true,
	"my_invoice_pdf":            true,
	"my_statement_pdf":          true,
}

var deliverySchema = map[string]any{
	"type":        "string",
	"enum":        []any{deliveryEmbed, deliveryURL, deliveryBoth},
	"default":     deliveryEmbed,
	"description": "How to return the file: embed = inline base64 file (default), url = a temporary download link (expires, no login needed — share it only with the intended person), both = file and link. Use url when the client cannot show embedded files or the user wants a link to open/share.",
}

// addDeliveryArg adds the delivery property to a file tool's input schema.
func addDeliveryArg(t *Tool) error {
	props, _ := t.schema["properties"].(map[string]any)
	if props == nil {
		props = map[string]any{}
		t.schema["properties"] = props
	}
	if _, exists := props["delivery"]; exists {
		return nil
	}
	props["delivery"] = deliverySchema
	if t.schema["type"] == nil {
		t.schema["type"] = "object"
	}
	raw, err := json.Marshal(t.schema)
	if err != nil {
		return err
	}
	t.InputSchema = raw
	return nil
}

func isFileTool(t *Tool) bool { return t.Spec.Kind == "download" || fileTools[t.Name] }

// takeDelivery removes the delivery argument from args and returns it.
func takeDelivery(args map[string]any) string {
	d := strings.ToLower(strings.TrimSpace(str(args["delivery"])))
	delete(args, "delivery")
	switch d {
	case deliveryURL, deliveryBoth:
		return d
	}
	return deliveryEmbed
}

type storedFile struct {
	data     []byte
	mimeType string
	name     string
	expires  time.Time
	added    time.Time
}

type fileStore struct {
	mu       sync.Mutex
	files    map[string]*storedFile
	size     int
	maxBytes int
	ttl      time.Duration
	now      func() time.Time
}

func newFileStore(ttl time.Duration, maxBytes int) *fileStore {
	return &fileStore{files: map[string]*storedFile{}, ttl: ttl, maxBytes: maxBytes, now: time.Now}
}

// put stores a file and returns its token and expiry.
func (fs *fileStore) put(data []byte, mimeType, name string) (string, time.Time, error) {
	if fs.maxBytes > 0 && len(data) > fs.maxBytes {
		return "", time.Time{}, fmt.Errorf("the file is larger than the %d MB link store", fs.maxBytes>>20)
	}
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", time.Time{}, err
	}
	token := hex.EncodeToString(b)
	now := fs.now()
	f := &storedFile{data: data, mimeType: mimeType, name: name, added: now, expires: now.Add(fs.ttl)}

	fs.mu.Lock()
	defer fs.mu.Unlock()
	fs.pruneLocked(now)
	// Evict the oldest files until the new one fits.
	for fs.maxBytes > 0 && fs.size+len(data) > fs.maxBytes && len(fs.files) > 0 {
		var oldest string
		for k, v := range fs.files {
			if oldest == "" || v.added.Before(fs.files[oldest].added) {
				oldest = k
			}
		}
		fs.removeLocked(oldest)
	}
	fs.files[token] = f
	fs.size += len(data)
	return token, f.expires, nil
}

func (fs *fileStore) get(token string) *storedFile {
	fs.mu.Lock()
	defer fs.mu.Unlock()
	f := fs.files[token]
	if f == nil {
		return nil
	}
	if !fs.now().Before(f.expires) {
		fs.removeLocked(token)
		return nil
	}
	return f
}

func (fs *fileStore) prune() {
	fs.mu.Lock()
	fs.pruneLocked(fs.now())
	fs.mu.Unlock()
}

func (fs *fileStore) pruneLocked(now time.Time) {
	for k, v := range fs.files {
		if !now.Before(v.expires) {
			fs.removeLocked(k)
		}
	}
}

func (fs *fileStore) removeLocked(token string) {
	if f := fs.files[token]; f != nil {
		fs.size -= len(f.data)
		delete(fs.files, token)
	}
}

// handleFile serves GET /mcp/files/:token/:name.
func (s *Server) handleFile(c *gin.Context) {
	c.Header("Cache-Control", "no-store")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("Referrer-Policy", "no-referrer")
	f := s.files.get(c.Param("token"))
	if f == nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "not_found", "error_description": "This download link has expired or does not exist. Ask for the file again."})
		return
	}
	disposition := "attachment"
	if f.mimeType == "application/pdf" || strings.HasPrefix(f.mimeType, "image/") {
		disposition = "inline" // opens in the browser's viewer; it can still be saved
	}
	c.Header("Content-Disposition", fmt.Sprintf("%s; filename=\"%s\"; filename*=UTF-8''%s", disposition, escapeQuotes(asciiName(f.name)), url.PathEscape(f.name)))
	c.Data(http.StatusOK, f.mimeType, f.data)
}

func asciiName(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 0x20 || r > 0x7e {
			b.WriteByte('_')
		} else {
			b.WriteRune(r)
		}
	}
	return b.String()
}

type fileLink struct {
	URL       string `json:"download_url"`
	FileName  string `json:"file_name"`
	MimeType  string `json:"mime_type"`
	SizeKB    int    `json:"size_kb"`
	ExpiresAt string `json:"expires_at"`
}

// link stores f and returns its download link.
func (s *Server) link(api *apiClient, name string, f *downloaded) (*fileLink, error) {
	data := f.raw
	if data == nil {
		var err error
		if data, err = base64.StdEncoding.DecodeString(f.base64); err != nil {
			return nil, err
		}
	}
	token, expires, err := s.files.put(data, f.mimeType, name)
	if err != nil {
		return nil, err
	}
	base := ""
	if api != nil {
		base = api.publicBase
	}
	if base == "" {
		base = s.cfg.PublicURL
	}
	return &fileLink{
		URL:       base + "/mcp/files/" + token + "/" + url.PathEscape(name),
		FileName:  name,
		MimeType:  f.mimeType,
		SizeKB:    kb(f.bytes),
		ExpiresAt: expires.UTC().Format(time.RFC3339),
	}, nil
}

// deliver returns a downloaded file the way the caller asked for.
func (s *Server) deliver(api *apiClient, delivery, path, name string, f *downloaded, text string) *toolResult {
	if delivery == deliveryEmbed {
		return fileResult(path, name, f, text)
	}
	l, err := s.link(api, name, f)
	if err != nil {
		return errorResult(fmt.Errorf("could not create a download link: %w", err))
	}
	mins := int(s.files.ttl.Minutes())
	msg := strings.TrimSpace(strings.Replace(text, ", attached as an embedded file.", ".", 1))
	msg = strings.Replace(msg, ", attached as a file.", ".", 1)
	msg += fmt.Sprintf(" Download link (valid %d minutes, works without login — share only with the intended recipient): %s", mins, l.URL)
	linkJSON := marshalPlain(l, false)
	if delivery == deliveryURL {
		return &toolResult{Content: []content{
			{Type: "text", Text: msg},
			{Type: "text", Text: linkJSON},
		}}
	}
	res := fileResult(path, name, f, msg)
	res.Content = append(res.Content, content{Type: "text", Text: linkJSON})
	return res
}
