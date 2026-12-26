package telemetry

import (
	"fmt"
	"net/http"
	"runtime/debug"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/redis/go-redis/extra/redisotel/v9"
	"github.com/redis/go-redis/v9"
	"go.opentelemetry.io/contrib/instrumentation/github.com/gin-gonic/gin/otelgin"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"
	"gorm.io/gorm"
	"gorm.io/plugin/opentelemetry/tracing"
)

// GinMiddleware returns request tracing/metrics middleware. It is installed
// once and does nothing while telemetry is off, so it can be switched on and
// off at runtime from Developer Settings.
func GinMiddleware() gin.HandlerFunc {
	if !setupOK.Load() {
		return func(c *gin.Context) { c.Next() }
	}
	inner := otelgin.Middleware(DefaultServiceName,
		otelgin.WithFilter(func(r *http.Request) bool {
			// Skip health probes and static uploads.
			p := r.URL.Path
			return p != "/health" && !strings.HasPrefix(p, "/uploads/")
		}),
	)
	return func(c *gin.Context) {
		if !Enabled() {
			c.Next()
			return
		}
		inner(c)
	}
}

// InstrumentGorm adds query spans and connection-pool metrics to db. Query
// parameters are never recorded (they can contain customer PII). A failure
// is logged and leaves db untouched. Registered once at startup (gorm
// callbacks must not change while queries run); while telemetry is off its
// spans are dropped by the sampler.
func InstrumentGorm(db *gorm.DB) {
	if !setupOK.Load() || db == nil {
		return
	}
	defer Guard("gorm instrumentation")
	if err := db.Use(tracing.NewPlugin(tracing.WithoutQueryVariables())); err != nil {
		errLog.Printf("gorm instrumentation: %v", err)
	}
}

// InstrumentRedis adds command spans and pool metrics to client.
func InstrumentRedis(client *redis.Client) {
	if !setupOK.Load() || client == nil {
		return
	}
	defer Guard("redis instrumentation")
	if err := redisotel.InstrumentTracing(client); err != nil {
		errLog.Printf("redis tracing: %v", err)
	}
	if err := redisotel.InstrumentMetrics(client); err != nil {
		errLog.Printf("redis metrics: %v", err)
	}
}

// Guard logs a recovered panic from instrumentation setup; use as
// `defer Guard("what")`.
func Guard(what string) {
	if r := recover(); r != nil {
		errLog.Printf("%s: recovered panic: %v", what, r)
	}
}

// HTTPServerError is recorded for a 5xx response that carried no Go error, so
// it shows up in SigNoz → Exceptions as type "telemetry.HTTPServerError".
type HTTPServerError struct{ Msg string }

func (e HTTPServerError) Error() string { return e.Msg }

// ExceptionMiddleware records failures on the request span so they appear in
// SigNoz → Exceptions (and can drive exception alerts):
//   - panics: otelgin already records the exception event; this adds the
//     stack trace as the span attribute "panic.stacktrace"
//   - errors attached with c.Error(...)
//   - any other 5xx response, as telemetry.HTTPServerError "500 GET /route"
//
// Register it right after GinMiddleware. It does nothing unless the request
// span is recording (telemetry on and the request sampled).
func ExceptionMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		span := trace.SpanFromContext(c.Request.Context())
		if !span.IsRecording() {
			c.Next()
			return
		}
		defer func() {
			if r := recover(); r != nil {
				span.SetAttributes(attribute.String("panic.stacktrace", string(debug.Stack())))
				span.SetStatus(codes.Error, fmt.Sprintf("panic: %v", r))
				panic(r) // gin.Recovery still turns it into a 500
			}
		}()

		c.Next()

		for _, ge := range c.Errors {
			span.RecordError(ge.Err)
		}
		if status := c.Writer.Status(); status >= 500 && len(c.Errors) == 0 {
			route := c.FullPath()
			if route == "" {
				route = c.Request.URL.Path
			}
			err := HTTPServerError{Msg: fmt.Sprintf("%d %s %s", status, c.Request.Method, route)}
			span.RecordError(err)
			span.SetStatus(codes.Error, err.Msg)
		}
	}
}
