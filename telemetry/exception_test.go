package telemetry

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// exceptionEvents returns "type|message|hasStack" for each exception event.
func exceptionEvents(s sdktrace.ReadOnlySpan) []string {
	var out []string
	for _, e := range s.Events() {
		if e.Name != "exception" {
			continue
		}
		var typ, msg string
		stack := false
		for _, a := range e.Attributes {
			switch a.Key {
			case "exception.type":
				typ = a.Value.AsString()
			case "exception.message":
				msg = a.Value.AsString()
			case "exception.stacktrace":
				stack = a.Value.AsString() != ""
			}
		}
		out = append(out, typ+"|"+msg+"|"+map[bool]string{true: "stack", false: "nostack"}[stack])
	}
	return out
}

func TestExceptionMiddleware(t *testing.T) {
	gin.SetMode(gin.TestMode)
	rec := tracetest.NewSpanRecorder()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(rec))

	// Same order as main.go: Recovery (from gin.Default) first, then ours.
	r := gin.New()
	r.Use(gin.Recovery(), otelgin.Middleware("test", otelgin.WithTracerProvider(tp)), ExceptionMiddleware())
	r.GET("/ok", func(c *gin.Context) { c.String(200, "ok") })
	r.GET("/boom", func(c *gin.Context) { panic("kaboom") })
	r.GET("/fail/:id", func(c *gin.Context) { c.JSON(500, gin.H{"error": "db down"}) })
	r.GET("/err", func(c *gin.Context) { _ = c.Error(errors.New("bad thing")); c.Status(502) })
	r.GET("/notfound", func(c *gin.Context) { c.Status(404) })

	cases := []struct {
		path, want string
		status     int
	}{
		{"/ok", "", 200},
		{"/notfound", "", 404},
		{"/boom", ".string|kaboom|nostack", 500},
		{"/fail/7", "truerp/telemetry.HTTPServerError|500 GET /fail/:id|nostack", 500},
		{"/err", "*errors.errorString|bad thing|nostack", 502},
	}
	for _, tc := range cases {
		before := len(rec.Ended())
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, tc.path, nil))
		if w.Code != tc.status {
			t.Fatalf("%s: status %d, want %d", tc.path, w.Code, tc.status)
		}
		spans := rec.Ended()[before:]
		if len(spans) != 1 {
			t.Fatalf("%s: %d spans, want 1", tc.path, len(spans))
		}
		got := strings.Join(exceptionEvents(spans[0]), ",")
		if tc.path == "/boom" {
			stack := ""
			for _, a := range spans[0].Attributes() {
				if a.Key == "panic.stacktrace" {
					stack = a.Value.AsString()
				}
			}
			if !strings.Contains(stack, "exception_test.go") {
				t.Errorf("/boom: panic.stacktrace missing or not pointing at the handler")
			}
		}
		if got != tc.want {
			t.Errorf("%s: exception events %q, want %q", tc.path, got, tc.want)
		}
	}
}

func TestExceptionMiddlewareIdleWithoutSpan(t *testing.T) {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(gin.Recovery(), ExceptionMiddleware())
	r.GET("/boom", func(c *gin.Context) { panic("kaboom") })
	w := httptest.NewRecorder()
	r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/boom", nil))
	if w.Code != 500 {
		t.Fatalf("panic must still become a 500 when telemetry is off, got %d", w.Code)
	}
}
