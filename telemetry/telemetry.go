// Package telemetry sends traces, metrics and logs to an OpenTelemetry
// collector such as SigNoz over OTLP (gRPC or HTTP).
//
// It is opt-in and best-effort:
//   - Nothing is exported until a configuration is applied with Enabled set:
//     either from OTEL_* environment variables at startup or from Developer
//     Settings → Observability (which takes precedence once saved).
//   - Configuration can change at runtime (Apply); a bad configuration is
//     rejected and the running one is kept.
//   - Errors are logged (rate-limited) and never stop the server. Exporters
//     connect lazily and batch in the background, so an unreachable collector
//     only drops telemetry; requests are never blocked by it.
//
// The SDK providers are created once in Setup and stay installed; what
// changes on Apply is the exporter behind them, the sampler and the resource
// (service name / environment). While disabled, spans are not sampled (no
// recording, no export) and nothing is sent anywhere.
package telemetry

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/instrumentation/runtime"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/propagation"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.26.0"
)

const (
	DefaultServiceName = "truerp-api"
	ProtocolGRPC       = "grpc"
	ProtocolHTTP       = "http"
)

// Config is a complete telemetry configuration.
type Config struct {
	Enabled     bool
	Endpoint    string // URL, e.g. http://signoz-otel-collector:4317 or https://ingest.in.signoz.cloud:443
	Protocol    string // grpc | http
	Insecure    bool   // deprecated, ignored: http:// vs https:// in Endpoint decides
	Headers     map[string]string
	ServiceName string
	Environment string
	SampleRatio float64 // 0..1 fraction of requests traced
	Traces      bool
	Metrics     bool
	Logs        bool
	Source      string // "settings" | "env" (informational)
}

// Status describes what telemetry is doing right now.
type Status struct {
	Active      bool         `json:"active"`
	Source      string       `json:"source"` // settings | env | none
	Endpoint    string       `json:"endpoint,omitempty"`
	Protocol    string       `json:"protocol,omitempty"`
	ServiceName string       `json:"service_name,omitempty"`
	Traces      SignalStatus `json:"traces"`
	Metrics     SignalStatus `json:"metrics"`
	Logs        SignalStatus `json:"logs"`
}

// SignalStatus reports the export health of one signal.
type SignalStatus struct {
	Enabled     bool       `json:"enabled"`
	LastOKAt    *time.Time `json:"last_ok_at,omitempty"`
	LastError   string     `json:"last_error,omitempty"`
	LastErrorAt *time.Time `json:"last_error_at,omitempty"`
}

var (
	setupOnce sync.Once
	setupOK   atomic.Bool
	applyMu   sync.Mutex
	current   atomic.Pointer[Config]
	resPtr    atomic.Pointer[resource.Resource]

	tracerProvider *sdktrace.TracerProvider
	meterProvider  *sdkmetric.MeterProvider
	spanExp        = &swapSpanExporter{health: &signalHealth{}}
	metricExp      = &swapMetricExporter{health: &signalHealth{}}
	logs           = &logPipeline{health: &signalHealth{}}
	sampler        = &dynamicSampler{}
)

// errLog writes straight to stderr so telemetry errors never loop back
// through the log bridge into the exporter that is failing.
var errLog = log.New(os.Stderr, "[telemetry] ", log.LstdFlags)

// Enabled reports whether a configuration is active.
func Enabled() bool {
	c := current.Load()
	return c != nil && c.Enabled
}

// ServiceName is the service name currently reported to the collector.
func ServiceName() string {
	if c := current.Load(); c != nil && c.ServiceName != "" {
		return c.ServiceName
	}
	return DefaultServiceName
}

// Setup installs the (idle) providers and applies the environment
// configuration, if any. Call once at startup, before instrumenting the DB.
// It never fails: on error telemetry simply stays off.
func Setup() {
	setupOnce.Do(func() {
		defer func() {
			if r := recover(); r != nil {
				errLog.Printf("setup panicked, telemetry disabled: %v", r)
				setupOK.Store(false)
			}
		}()
		otel.SetErrorHandler(rateLimitedErrorHandler(time.Minute))
		resPtr.Store(buildResource(DefaultServiceName, ""))

		tracerProvider = sdktrace.NewTracerProvider(
			sdktrace.WithBatcher(spanExp),
			sdktrace.WithSampler(sampler),
		)
		meterProvider = sdkmetric.NewMeterProvider(
			sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metricExp, sdkmetric.WithInterval(30*time.Second))),
		)
		otel.SetTracerProvider(tracerProvider)
		otel.SetMeterProvider(meterProvider)
		otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
		if err := runtime.Start(runtime.WithMeterProvider(meterProvider)); err != nil {
			errLog.Printf("runtime metrics: %v", err)
		}
		// Mirror the standard logger (log.Printf used across the app) to
		// OTLP while logs export is on; console output is unchanged.
		log.SetOutput(&logBridge{out: log.Writer(), pipe: logs})
		setupOK.Store(true)
	})

	cfg, ok := ConfigFromEnv()
	if !ok {
		log.Println("[telemetry] not configured via environment; waiting for Developer Settings")
		return
	}
	if err := Apply(cfg); err != nil {
		errLog.Printf("environment configuration rejected: %v", err)
	}
}

// ConfigFromEnv reads the standard OTEL_* variables. ok is false when no
// endpoint is set or OTEL_SDK_DISABLED=true.
func ConfigFromEnv() (Config, bool) {
	env := func(k string) string { return strings.TrimSpace(os.Getenv(k)) }
	cfg := Config{
		Endpoint:    env("OTEL_EXPORTER_OTLP_ENDPOINT"),
		Protocol:    ProtocolGRPC,
		ServiceName: env("OTEL_SERVICE_NAME"),
		Environment: env("APP_ENV"),
		SampleRatio: 1,
		Traces:      true,
		Metrics:     true,
		Logs:        !strings.EqualFold(env("OTEL_LOGS_EXPORTER"), "none"),
		Headers:     ParseHeaders(env("OTEL_EXPORTER_OTLP_HEADERS")),
		Insecure:    strings.EqualFold(env("OTEL_EXPORTER_OTLP_INSECURE"), "true"),
		Source:      "env",
	}
	if p := strings.ToLower(env("OTEL_EXPORTER_OTLP_PROTOCOL")); strings.HasPrefix(p, "http") {
		cfg.Protocol = ProtocolHTTP
	}
	if v := env("OTEL_TRACES_SAMPLER_ARG"); v != "" {
		if f, err := strconv.ParseFloat(v, 64); err == nil && f >= 0 && f <= 1 {
			cfg.SampleRatio = f
		}
	}
	if cfg.ServiceName == "" {
		cfg.ServiceName = DefaultServiceName
	}
	cfg.Enabled = cfg.Endpoint != "" && !strings.EqualFold(env("OTEL_SDK_DISABLED"), "true")
	return cfg, cfg.Enabled
}

// Validate checks a configuration without applying it.
func Validate(cfg Config) error {
	if !cfg.Enabled {
		return nil
	}
	if _, err := parseEndpoint(cfg.Endpoint); err != nil {
		return err
	}
	if cfg.Protocol != ProtocolGRPC && cfg.Protocol != ProtocolHTTP {
		return fmt.Errorf("protocol must be %q or %q", ProtocolGRPC, ProtocolHTTP)
	}
	if cfg.SampleRatio < 0 || cfg.SampleRatio > 1 {
		return errors.New("sample ratio must be between 0 and 1")
	}
	if !cfg.Traces && !cfg.Metrics && !cfg.Logs {
		return errors.New("turn on at least one of traces, metrics or logs")
	}
	return nil
}

// Apply switches telemetry to cfg. On error nothing changes.
func Apply(cfg Config) (err error) {
	if !setupOK.Load() {
		return errors.New("telemetry is unavailable (setup failed; see server log)")
	}
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("apply panicked: %v", r)
			errLog.Print(err)
		}
	}()
	if err := Validate(cfg); err != nil {
		return err
	}
	if cfg.ServiceName = strings.TrimSpace(cfg.ServiceName); cfg.ServiceName == "" {
		cfg.ServiceName = DefaultServiceName
	}

	applyMu.Lock()
	defer applyMu.Unlock()

	if !cfg.Enabled {
		sampler.set(false, 0)
		spanExp.swap(nil)
		metricExp.swap(nil)
		logs.swap(nil, nil)
		current.Store(&cfg)
		log.Printf("[telemetry] disabled (source: %s)", cfg.Source)
		return nil
	}

	// Build every exporter first so a failure leaves the old setup running.
	ctx := context.Background()
	var (
		newSpan   sdktrace.SpanExporter
		newMetric sdkmetric.Exporter
	)
	if cfg.Traces {
		if newSpan, err = newSpanExporter(ctx, cfg, true); err != nil {
			return fmt.Errorf("trace exporter: %w", err)
		}
	}
	if cfg.Metrics {
		if newMetric, err = newMetricExporter(ctx, cfg); err != nil {
			shutdownLater(newSpan)
			return fmt.Errorf("metric exporter: %w", err)
		}
	}
	res := buildResource(cfg.ServiceName, cfg.Environment)
	var newLogs *logProvider
	if cfg.Logs {
		if newLogs, err = newLogProvider(ctx, cfg, res); err != nil {
			shutdownLater(newSpan)
			shutdownLater(newMetric)
			return fmt.Errorf("log exporter: %w", err)
		}
	}

	resPtr.Store(res)
	spanExp.swap(newSpan)
	metricExp.swap(newMetric)
	logs.swap(newLogs, res)
	sampler.set(cfg.Traces, cfg.SampleRatio)
	current.Store(&cfg)

	log.Printf("[telemetry] exporting to %s via %s as %q (source: %s, traces=%t metrics=%t logs=%t, sample=%.2f)",
		cfg.Endpoint, cfg.Protocol, cfg.ServiceName, cfg.Source, cfg.Traces, cfg.Metrics, cfg.Logs, cfg.SampleRatio)
	return nil
}

// CurrentStatus reports the active configuration and export health.
func CurrentStatus() Status {
	st := Status{Source: "none"}
	if c := current.Load(); c != nil {
		st.Source = c.Source
		st.Active = c.Enabled
		if c.Enabled {
			st.Endpoint, st.Protocol, st.ServiceName = c.Endpoint, c.Protocol, c.ServiceName
		}
	}
	st.Traces = spanExp.health.snapshot(spanExp.active())
	st.Metrics = metricExp.health.snapshot(metricExp.active())
	st.Logs = logs.health.snapshot(logs.active())
	return st
}

// TestConnection sends one test span with cfg and reports the collector's
// answer. It does not touch the running configuration.
func TestConnection(ctx context.Context, cfg Config) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = fmt.Errorf("test panicked: %v", r)
		}
	}()
	cfg.Enabled, cfg.Traces = true, true
	if err := Validate(cfg); err != nil {
		return err
	}
	if cfg.ServiceName == "" {
		cfg.ServiceName = DefaultServiceName
	}
	exp, err := newSpanExporter(ctx, cfg, false)
	if err != nil {
		return err
	}
	defer func() {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = exp.Shutdown(sctx)
	}()
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	return exp.ExportSpans(ctx, []sdktrace.ReadOnlySpan{testSpan(buildResource(cfg.ServiceName, cfg.Environment))})
}

// Shutdown flushes buffered telemetry, waiting at most timeout in total.
func Shutdown(timeout time.Duration) {
	if !setupOK.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	if err := logs.shutdown(ctx); err != nil {
		errLog.Printf("shutdown: %v", err)
	}
	if err := tracerProvider.Shutdown(ctx); err != nil {
		errLog.Printf("shutdown: %v", err)
	}
	if err := meterProvider.Shutdown(ctx); err != nil {
		errLog.Printf("shutdown: %v", err)
	}
}

// ParseHeaders parses "k1=v1,k2=v2" (OTEL_EXPORTER_OTLP_HEADERS format; one
// pair per line is accepted too).
func ParseHeaders(s string) map[string]string {
	out := map[string]string{}
	for _, part := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == '\n' }) {
		k, v, ok := strings.Cut(part, "=")
		k = strings.TrimSpace(k)
		if !ok || k == "" {
			continue
		}
		v = strings.TrimSpace(v)
		if dec, err := url.QueryUnescape(v); err == nil {
			v = dec
		}
		out[k] = v
	}
	return out
}

func buildResource(serviceName, environment string) *resource.Resource {
	opts := []resource.Option{
		resource.WithFromEnv(),
		resource.WithHost(),
		resource.WithProcessRuntimeName(),
		resource.WithProcessRuntimeVersion(),
		resource.WithAttributes(semconv.ServiceName(serviceName)),
	}
	if environment != "" {
		opts = append(opts, resource.WithAttributes(semconv.DeploymentEnvironment(environment)))
	}
	res, err := resource.New(context.Background(), opts...)
	if err != nil {
		errLog.Printf("resource: %v", err) // partial resources are still usable
	}
	if res == nil {
		res = resource.Default()
	}
	return res
}

// shutdownLater closes a replaced exporter off the request path.
func shutdownLater(s interface{ Shutdown(context.Context) error }) {
	if s == nil {
		return
	}
	go func() {
		defer func() { _ = recover() }()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = s.Shutdown(ctx)
	}()
}

// rateLimitedErrorHandler logs OTel errors at most once per interval, so an
// unreachable collector does not spam the console.
func rateLimitedErrorHandler(interval time.Duration) otel.ErrorHandler {
	var last, suppressed atomic.Int64
	return otel.ErrorHandlerFunc(func(err error) {
		now := time.Now().UnixNano()
		prev := last.Load()
		if now-prev < int64(interval) || !last.CompareAndSwap(prev, now) {
			suppressed.Add(1)
			return
		}
		if n := suppressed.Swap(0); n > 0 {
			errLog.Printf("%v (%d similar errors suppressed)", err, n)
			return
		}
		errLog.Printf("%v", err)
	})
}

// logBridge tees standard-library log lines to the original output and, when
// logs export is on, to OTLP. It never fails the caller.
type logBridge struct {
	out  io.Writer
	pipe *logPipeline
}

func (b *logBridge) Write(p []byte) (int, error) {
	n, err := b.out.Write(p)
	b.pipe.emit(p)
	return n, err
}
