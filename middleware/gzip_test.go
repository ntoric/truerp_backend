package middleware

import (
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
)

func gzipRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(Gzip())
	r.GET("/json", func(c *gin.Context) {
		c.Header("ETag", `"abc"`)
		c.JSON(http.StatusOK, gin.H{"items": strings.Repeat("product ", 500)})
	})
	r.GET("/pdf", func(c *gin.Context) { c.Data(http.StatusOK, "application/pdf", []byte("%PDF-1.4 data")) })
	r.GET("/sse", func(c *gin.Context) {
		c.Header("Content-Type", "text/event-stream")
		c.String(http.StatusOK, "data: hi\n\n")
		c.Writer.Flush()
	})
	r.GET("/not-modified", func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		c.Status(http.StatusNotModified)
	})
	r.GET("/empty", func(c *gin.Context) {
		c.Header("Content-Type", "application/json")
		c.Status(http.StatusOK)
	})
	return r
}

func gzipGet(t *testing.T, path, acceptEncoding string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if acceptEncoding != "" {
		req.Header.Set("Accept-Encoding", acceptEncoding)
	}
	w := httptest.NewRecorder()
	gzipRouter().ServeHTTP(w, req)
	return w
}

func TestGzipCompressesJSON(t *testing.T) {
	w := gzipGet(t, "/json", "gzip, deflate, br")
	if got := w.Header().Get("Content-Encoding"); got != "gzip" {
		t.Fatalf("Content-Encoding = %q, want gzip", got)
	}
	if got := w.Header().Get("ETag"); got != `W/"abc"` {
		t.Fatalf("ETag = %q, want it weakened", got)
	}
	if !strings.Contains(w.Header().Get("Vary"), "Accept-Encoding") {
		t.Fatalf("Vary = %q, want Accept-Encoding", w.Header().Get("Vary"))
	}
	zr, err := gzip.NewReader(w.Body)
	if err != nil {
		t.Fatalf("body is not gzip: %v", err)
	}
	body, _ := io.ReadAll(zr)
	if !strings.Contains(string(body), `"items":"product product`) {
		t.Fatalf("decompressed body = %.60q", body)
	}
}

func TestGzipPassesThrough(t *testing.T) {
	cases := []struct{ name, path, accept string }{
		{"client without gzip", "/json", ""},
		{"gzip refused", "/json", "gzip;q=0, br"},
		{"binary download", "/pdf", "gzip"},
		{"event stream", "/sse", "gzip"},
		{"not modified", "/not-modified", "gzip"},
		{"empty body", "/empty", "gzip"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			w := gzipGet(t, tc.path, tc.accept)
			if got := w.Header().Get("Content-Encoding"); got != "" {
				t.Fatalf("Content-Encoding = %q, want none", got)
			}
			if tc.path == "/sse" && w.Body.String() != "data: hi\n\n" {
				t.Fatalf("stream body = %q", w.Body.String())
			}
		})
	}
}
