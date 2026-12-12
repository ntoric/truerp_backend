package middleware

import (
	"bufio"
	"compress/gzip"
	"errors"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
)

// Text payloads worth compressing. Everything else (PDFs, images, archives,
// spreadsheets) is already compressed or binary, and event streams must reach
// the client unbuffered.
var gzipContentTypes = []string{
	"application/json",
	"application/javascript",
	"application/xml",
	"text/html",
	"text/plain",
	"text/csv",
	"text/css",
	"text/xml",
	"image/svg+xml",
}

var gzipWriterPool = sync.Pool{
	New: func() interface{} {
		w, _ := gzip.NewWriterLevel(nil, gzip.DefaultCompression)
		return w
	},
}

// Gzip compresses text responses for clients that accept gzip. The product
// catalog is the motivating case: ~2.5 MB of JSON for a store with a few
// thousand items shrinks to ~300 KB, which is what decides how long the
// billing screens take to open on a slow connection.
//
// Whether to compress is decided on the first body write, once the handler
// has set its Content-Type, so streams (SSE), downloads, partial content and
// bodiless responses (204/304) pass through untouched.
func Gzip() gin.HandlerFunc {
	return func(c *gin.Context) {
		if !acceptsGzip(c.Request) || c.Request.Header.Get("Upgrade") != "" || c.Request.Method == http.MethodHead {
			c.Next()
			return
		}
		w := &gzipWriter{ResponseWriter: c.Writer}
		c.Writer = w
		defer func() {
			w.close()
			if c.Writer == w {
				c.Writer = w.ResponseWriter
			}
		}()
		c.Next()
	}
}

func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		coding := strings.TrimSpace(part)
		if i := strings.IndexByte(coding, ';'); i >= 0 {
			if q := strings.TrimSpace(coding[i+1:]); q == "q=0" || q == "q=0.0" {
				continue
			}
			coding = strings.TrimSpace(coding[:i])
		}
		if strings.EqualFold(coding, "gzip") {
			return true
		}
	}
	return false
}

func compressibleType(contentType string) bool {
	ct := strings.ToLower(strings.TrimSpace(contentType))
	if i := strings.IndexByte(ct, ';'); i >= 0 {
		ct = strings.TrimSpace(ct[:i])
	}
	for _, t := range gzipContentTypes {
		if ct == t {
			return true
		}
	}
	return false
}

type gzipWriter struct {
	gin.ResponseWriter
	gz       *gzip.Writer
	decided  bool
	compress bool
}

func (w *gzipWriter) decide() {
	if w.decided {
		return
	}
	w.decided = true
	h := w.Header()
	status := w.ResponseWriter.Status()
	if h.Get("Content-Encoding") != "" || h.Get("Content-Range") != "" ||
		status < http.StatusOK || status == http.StatusNoContent ||
		status == http.StatusPartialContent || status == http.StatusNotModified ||
		!compressibleType(h.Get("Content-Type")) {
		return
	}
	h.Set("Content-Encoding", "gzip")
	h.Add("Vary", "Accept-Encoding")
	h.Del("Content-Length")
	// The bytes on the wire differ from the representation a strong ETag
	// names; a weak one still validates conditional requests.
	if etag := h.Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
		h.Set("ETag", "W/"+etag)
	}
	gz := gzipWriterPool.Get().(*gzip.Writer)
	gz.Reset(w.ResponseWriter)
	w.gz = gz
	w.compress = true
}

func (w *gzipWriter) Write(b []byte) (int, error) {
	if len(b) == 0 {
		return w.ResponseWriter.Write(b)
	}
	if w.decide(); w.compress {
		return w.gz.Write(b)
	}
	return w.ResponseWriter.Write(b)
}

func (w *gzipWriter) WriteString(s string) (int, error) { return w.Write([]byte(s)) }

func (w *gzipWriter) Flush() {
	if w.compress {
		_ = w.gz.Flush()
	}
	w.ResponseWriter.Flush()
}

func (w *gzipWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if w.compress {
		return nil, nil, errors.New("gzip: cannot hijack a compressed response")
	}
	return w.ResponseWriter.Hijack()
}

func (w *gzipWriter) close() {
	if !w.compress {
		return
	}
	_ = w.gz.Close()
	w.gz.Reset(nil)
	gzipWriterPool.Put(w.gz)
	w.gz = nil
	w.compress = false
}
