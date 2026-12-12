package utils

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

// SetRevalidateHeaders lets the browser keep a response but makes it ask
// the API (with If-None-Match) before every reuse. The response depends on
// who asks and for which store, so caches must key on both.
func SetRevalidateHeaders(c *gin.Context) {
	c.Header("Cache-Control", "private, no-cache")
	c.Writer.Header().Add("Vary", "Authorization, X-Store-ID")
}

// WeakETag builds a weak validator from the given parts.
func WeakETag(prefix string, parts ...string) string {
	h := sha256.New()
	for _, p := range parts {
		h.Write([]byte(p))
		h.Write([]byte{0})
	}
	return `W/"` + prefix + hex.EncodeToString(h.Sum(nil)[:12]) + `"`
}

// ETagMatches applies If-None-Match's weak comparison.
func ETagMatches(ifNoneMatch, etag string) bool {
	if ifNoneMatch == "" || etag == "" {
		return false
	}
	want := strings.TrimPrefix(etag, "W/")
	for _, candidate := range strings.Split(ifNoneMatch, ",") {
		candidate = strings.TrimSpace(candidate)
		if candidate == "*" || strings.TrimPrefix(candidate, "W/") == want {
			return true
		}
	}
	return false
}

// NotModified answers 304 when the request already holds etag. Call it after
// setting the ETag and cache headers.
func NotModified(c *gin.Context, etag string) bool {
	if !ETagMatches(c.GetHeader("If-None-Match"), etag) {
		return false
	}
	c.Status(http.StatusNotModified)
	return true
}

// RespondJSONWithBodyETag sends v with an ETag hashed from its encoding
// (scoped by the given parts), or 304 when the client already has it. It
// spares the transfer, not the work; see CatalogVersion for the cheap path.
func RespondJSONWithBodyETag(c *gin.Context, v interface{}, scope ...string) {
	body, err := json.Marshal(v)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to encode response"})
		return
	}
	sum := sha256.Sum256(body)
	etag := WeakETag("b-", append(scope, hex.EncodeToString(sum[:]))...)
	SetRevalidateHeaders(c)
	c.Header("ETag", etag)
	if NotModified(c, etag) {
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", body)
}
