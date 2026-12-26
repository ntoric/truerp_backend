package telemetry

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploggrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	otellog "go.opentelemetry.io/otel/log"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
)

// endpoint is a parsed collector address.
type endpoint struct {
	hostPort string
	path     string // base path for OTLP/HTTP (signal path is appended)
	insecure bool
}

func parseEndpoint(raw string) (endpoint, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return endpoint{}, errors.New("endpoint is required")
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return endpoint{}, errors.New("endpoint must be a URL like http://signoz-otel-collector:4317 or https://ingest.in.signoz.cloud:443")
	}
	return endpoint{hostPort: u.Host, path: strings.TrimRight(u.Path, "/"), insecure: u.Scheme == "http"}, nil
}

func httpPath(base, signal string) string {
	if strings.HasSuffix(base, "/v1/"+signal) {
		return base
	}
	return base + "/v1/" + signal
}

const exportTimeout = 10 * time.Second

func newSpanExporter(ctx context.Context, cfg Config, retry bool) (sdktrace.SpanExporter, error) {
	ep, err := parseEndpoint(cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	insecure := ep.insecure // the URL scheme decides: http:// = plain text, https:// = TLS
	if cfg.Protocol == ProtocolHTTP {
		opts := []otlptracehttp.Option{otlptracehttp.WithEndpoint(ep.hostPort), otlptracehttp.WithURLPath(httpPath(ep.path, "traces")),
			otlptracehttp.WithHeaders(cfg.Headers), otlptracehttp.WithTimeout(exportTimeout),
			otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: retry, InitialInterval: time.Second, MaxInterval: 5 * time.Second, MaxElapsedTime: 30 * time.Second})}
		if insecure {
			opts = append(opts, otlptracehttp.WithInsecure())
		}
		return otlptracehttp.New(ctx, opts...)
	}
	opts := []otlptracegrpc.Option{otlptracegrpc.WithEndpoint(ep.hostPort), otlptracegrpc.WithHeaders(cfg.Headers), otlptracegrpc.WithTimeout(exportTimeout),
		otlptracegrpc.WithRetry(otlptracegrpc.RetryConfig{Enabled: retry, InitialInterval: time.Second, MaxInterval: 5 * time.Second, MaxElapsedTime: 30 * time.Second})}
	if insecure {
		opts = append(opts, otlptracegrpc.WithInsecure())
	}
	return otlptracegrpc.New(ctx, opts...)
}

func newMetricExporter(ctx context.Context, cfg Config) (sdkmetric.Exporter, error) {
	ep, err := parseEndpoint(cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	insecure := ep.insecure // the URL scheme decides: http:// = plain text, https:// = TLS
	if cfg.Protocol == ProtocolHTTP {
		opts := []otlpmetrichttp.Option{otlpmetrichttp.WithEndpoint(ep.hostPort), otlpmetrichttp.WithURLPath(httpPath(ep.path, "metrics")),
			otlpmetrichttp.WithHeaders(cfg.Headers), otlpmetrichttp.WithTimeout(exportTimeout)}
		if insecure {
			opts = append(opts, otlpmetrichttp.WithInsecure())
		}
		return otlpmetrichttp.New(ctx, opts...)
	}
	opts := []otlpmetricgrpc.Option{otlpmetricgrpc.WithEndpoint(ep.hostPort), otlpmetricgrpc.WithHeaders(cfg.Headers), otlpmetricgrpc.WithTimeout(exportTimeout)}
	if insecure {
		opts = append(opts, otlpmetricgrpc.WithInsecure())
	}
	return otlpmetricgrpc.New(ctx, opts...)
}

func newLogExporter(ctx context.Context, cfg Config) (sdklog.Exporter, error) {
	ep, err := parseEndpoint(cfg.Endpoint)
	if err != nil {
		return nil, err
	}
	insecure := ep.insecure // the URL scheme decides: http:// = plain text, https:// = TLS
	if cfg.Protocol == ProtocolHTTP {
		opts := []otlploghttp.Option{otlploghttp.WithEndpoint(ep.hostPort), otlploghttp.WithURLPath(httpPath(ep.path, "logs")),
			otlploghttp.WithHeaders(cfg.Headers), otlploghttp.WithTimeout(exportTimeout)}
		if insecure {
			opts = append(opts, otlploghttp.WithInsecure())
		}
		return otlploghttp.New(ctx, opts...)
	}
	opts := []otlploggrpc.Option{otlploggrpc.WithEndpoint(ep.hostPort), otlploggrpc.WithHeaders(cfg.Headers), otlploggrpc.WithTimeout(exportTimeout)}
	if insecure {
		opts = append(opts, otlploggrpc.WithInsecure())
	}
	return otlploggrpc.New(ctx, opts...)
}

// signalHealth records the outcome of the latest exports of one signal.
type signalHealth struct {
	mu        sync.Mutex
	lastOK    time.Time
	lastErr   string
	lastErrAt time.Time
}

func (h *signalHealth) record(err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if err == nil {
		h.lastOK = time.Now()
		return
	}
	h.lastErr, h.lastErrAt = err.Error(), time.Now()
}

func (h *signalHealth) reset() {
	h.mu.Lock()
	h.lastOK, h.lastErr, h.lastErrAt = time.Time{}, "", time.Time{}
	h.mu.Unlock()
}

func (h *signalHealth) snapshot(enabled bool) SignalStatus {
	h.mu.Lock()
	defer h.mu.Unlock()
	s := SignalStatus{Enabled: enabled, LastError: h.lastErr}
	if !h.lastOK.IsZero() {
		t := h.lastOK
		s.LastOKAt = &t
	}
	if !h.lastErrAt.IsZero() {
		t := h.lastErrAt
		s.LastErrorAt = &t
	}
	return s
}

// swapSpanExporter forwards to the current exporter (or drops when none) and
// stamps spans with the current resource, so service name / environment
// changes apply without rebuilding the tracer provider.
type swapSpanExporter struct {
	cur    atomic.Pointer[sdktrace.SpanExporter]
	health *signalHealth
}

func (s *swapSpanExporter) active() bool { return s.cur.Load() != nil }

func (s *swapSpanExporter) swap(next sdktrace.SpanExporter) {
	var old *sdktrace.SpanExporter
	if next == nil {
		old = s.cur.Swap(nil)
	} else {
		old = s.cur.Swap(&next)
	}
	s.health.reset()
	if old != nil {
		shutdownLater(*old)
	}
}

type resSpan struct {
	sdktrace.ReadOnlySpan
	res *resource.Resource
}

func (r resSpan) Resource() *resource.Resource { return r.res }

func (s *swapSpanExporter) ExportSpans(ctx context.Context, spans []sdktrace.ReadOnlySpan) error {
	p := s.cur.Load()
	if p == nil || len(spans) == 0 {
		return nil
	}
	res := resPtr.Load()
	out := make([]sdktrace.ReadOnlySpan, len(spans))
	for i, sp := range spans {
		out[i] = resSpan{sp, res}
	}
	err := (*p).ExportSpans(ctx, out)
	s.health.record(err)
	return err
}

func (s *swapSpanExporter) Shutdown(ctx context.Context) error {
	if p := s.cur.Swap(nil); p != nil {
		return (*p).Shutdown(ctx)
	}
	return nil
}

// swapMetricExporter forwards metric batches to the current exporter.
type swapMetricExporter struct {
	cur    atomic.Pointer[sdkmetric.Exporter]
	health *signalHealth
}

func (s *swapMetricExporter) active() bool { return s.cur.Load() != nil }

func (s *swapMetricExporter) swap(next sdkmetric.Exporter) {
	var old *sdkmetric.Exporter
	if next == nil {
		old = s.cur.Swap(nil)
	} else {
		old = s.cur.Swap(&next)
	}
	s.health.reset()
	if old != nil {
		shutdownLater(*old)
	}
}

func (s *swapMetricExporter) Temporality(k sdkmetric.InstrumentKind) metricdata.Temporality {
	return sdkmetric.DefaultTemporalitySelector(k)
}

func (s *swapMetricExporter) Aggregation(k sdkmetric.InstrumentKind) sdkmetric.Aggregation {
	return sdkmetric.DefaultAggregationSelector(k)
}

func (s *swapMetricExporter) Export(ctx context.Context, rm *metricdata.ResourceMetrics) error {
	p := s.cur.Load()
	if p == nil {
		return nil
	}
	cp := *rm
	cp.Resource = resPtr.Load()
	err := (*p).Export(ctx, &cp)
	s.health.record(err)
	return err
}

func (s *swapMetricExporter) ForceFlush(ctx context.Context) error {
	if p := s.cur.Load(); p != nil {
		return (*p).ForceFlush(ctx)
	}
	return nil
}

func (s *swapMetricExporter) Shutdown(ctx context.Context) error {
	if p := s.cur.Swap(nil); p != nil {
		return (*p).Shutdown(ctx)
	}
	return nil
}

// Logs: the resource is fixed per LoggerProvider, so each Apply builds a new
// provider and the bridge switches to it.
type logProvider struct {
	lp     *sdklog.LoggerProvider
	logger otellog.Logger
}

type logPipeline struct {
	cur    atomic.Pointer[logProvider]
	health *signalHealth
}

func (l *logPipeline) active() bool { return l.cur.Load() != nil }

func newLogProvider(ctx context.Context, cfg Config, res *resource.Resource) (*logProvider, error) {
	exp, err := newLogExporter(ctx, cfg)
	if err != nil {
		return nil, err
	}
	lp := sdklog.NewLoggerProvider(
		sdklog.WithProcessor(sdklog.NewBatchProcessor(&healthLogExporter{Exporter: exp, health: logs.health})),
		sdklog.WithResource(res),
	)
	return &logProvider{lp: lp, logger: lp.Logger("truerp/stdlog")}, nil
}

func (l *logPipeline) swap(next *logProvider, _ *resource.Resource) {
	old := l.cur.Swap(next)
	l.health.reset()
	if old != nil {
		shutdownLater(old.lp)
	}
}

func (l *logPipeline) shutdown(ctx context.Context) error {
	if p := l.cur.Swap(nil); p != nil {
		return p.lp.Shutdown(ctx)
	}
	return nil
}

func (l *logPipeline) emit(p []byte) {
	cur := l.cur.Load()
	if cur == nil {
		return
	}
	defer func() { _ = recover() }()
	msg := strings.TrimRight(string(p), "\n")
	var rec otellog.Record
	rec.SetTimestamp(time.Now())
	rec.SetBody(attribute.StringValue(msg))
	sev, text := severityOf(msg)
	rec.SetSeverity(sev)
	rec.SetSeverityText(text)
	cur.logger.Emit(context.Background(), rec)
}

type healthLogExporter struct {
	sdklog.Exporter
	health *signalHealth
}

func (h *healthLogExporter) Export(ctx context.Context, records []sdklog.Record) error {
	err := h.Exporter.Export(ctx, records)
	h.health.record(err)
	return err
}

func severityOf(msg string) (otellog.Severity, string) {
	l := strings.ToLower(msg)
	switch {
	case strings.Contains(l, "panic") || strings.Contains(l, "fatal"):
		return otellog.SeverityFatal, "FATAL"
	case strings.Contains(l, "error") || strings.Contains(l, "failed"):
		return otellog.SeverityError, "ERROR"
	case strings.Contains(l, "warn"):
		return otellog.SeverityWarn, "WARN"
	default:
		return otellog.SeverityInfo, "INFO"
	}
}

// dynamicSampler drops everything while traces are off, drops DB / Redis
// spans with no parent request span (queries without a request context,
// schedulers, startup) and samples the rest at the configured ratio.
type dynamicSampler struct {
	inner atomic.Pointer[sdktrace.Sampler]
}

func (d *dynamicSampler) set(on bool, ratio float64) {
	if !on {
		d.inner.Store(nil)
		return
	}
	s := sdktrace.ParentBased(sdktrace.TraceIDRatioBased(ratio))
	d.inner.Store(&s)
}

func (d *dynamicSampler) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	inner := d.inner.Load()
	if inner == nil {
		return sdktrace.SamplingResult{Decision: sdktrace.Drop}
	}
	if p.Kind == trace.SpanKindClient && !trace.SpanContextFromContext(p.ParentContext).IsValid() {
		return sdktrace.SamplingResult{Decision: sdktrace.Drop}
	}
	return (*inner).ShouldSample(p)
}

func (d *dynamicSampler) Description() string { return "TruERPDynamicSampler" }

// testSpan builds the span sent by TestConnection.
func testSpan(res *resource.Resource) sdktrace.ReadOnlySpan {
	now := time.Now()
	tid, sid := trace.TraceID{}, trace.SpanID{}
	copy(tid[:], fmt.Sprintf("%016x", now.UnixNano()))
	copy(sid[:], fmt.Sprintf("%08x", now.Unix()))
	return tracetest.SpanStub{
		Name: "truerp.observability.connection-test",
		SpanContext: trace.NewSpanContext(trace.SpanContextConfig{
			TraceID: tid, SpanID: sid, TraceFlags: trace.FlagsSampled,
		}),
		SpanKind:   trace.SpanKindInternal,
		StartTime:  now,
		EndTime:    now.Add(time.Millisecond),
		Attributes: []attribute.KeyValue{attribute.String("truerp.test", "true")},
		Resource:   res,
	}.Snapshot()
}
