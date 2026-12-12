package hyper

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/log/global"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/propagation"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.39.0"
	"go.opentelemetry.io/otel/trace"
)

const (
	otelInstrumentationScope = "github.com/AkaraChen/hyper-net"
	defaultOTelServiceName   = "hyper-net"
	defaultOTelExportTimeout = 5 * time.Second
	defaultOTelMetricIntv    = 15 * time.Second
	defaultOTelQueueSize     = 2048
	otelErrorLogInterval     = 30 * time.Second
)

// Propagator is the composite W3C TraceContext + Baggage propagator installed
// globally by Hyper and used by otelhttp inbound/outbound instrumentation.
var Propagator propagation.TextMapPropagator = propagation.NewCompositeTextMapPropagator(
	propagation.TraceContext{},
	propagation.Baggage{},
)

// OTelOption configures OpenTelemetry tracing, metrics, and logging on a root Hyper server.
type OTelOption struct {
	ServiceName    string
	ServiceVersion string
	Endpoint       string
	ExportTimeout  time.Duration
	MetricInterval time.Duration
	QueueSize      int
	LogHandler     slog.Handler
	Disabled       bool
}

// Telemetry exposes the OpenTelemetry providers and logger initialized on a root Hyper server.
type Telemetry struct {
	TracerProvider *sdktrace.TracerProvider
	MeterProvider  *sdkmetric.MeterProvider
	LoggerProvider *sdklog.LoggerProvider
	Logger         *slog.Logger
	Exporting      bool

	serviceName    string
	serviceVersion string
}

var (
	otelLogMu            sync.Mutex
	otelErrorHandlerOnce sync.Once
	otelGlobalErrHandler = &rateLimitedErrorHandler{
		intervalNanos: int64(otelErrorLogInterval),
	}
)

type rateLimitedErrorHandler struct {
	intervalNanos int64
	lastLogNanos  atomic.Int64
}

func (h *rateLimitedErrorHandler) Handle(err error) {
	if err == nil {
		return
	}
	now := time.Now().UnixNano()
	last := h.lastLogNanos.Load()
	if last != 0 && now-last < h.intervalNanos {
		return
	}
	if h.lastLogNanos.CompareAndSwap(last, now) {
		fmt.Fprintf(os.Stderr, "hyper/otel: export error: %v\n", err)
	}
}

func isOTelDisabled(opt *OTelOption) bool {
	if opt != nil && opt.Disabled {
		return true
	}
	return strings.EqualFold(strings.TrimSpace(os.Getenv("OTEL_SDK_DISABLED")), "true")
}

func resolveServiceIdentity(opt *OTelOption, openAPIOpt *OpenAPIOption) (name, version string) {
	if opt != nil {
		name = strings.TrimSpace(opt.ServiceName)
		version = strings.TrimSpace(opt.ServiceVersion)
	}
	if name == "" {
		name = strings.TrimSpace(os.Getenv("OTEL_SERVICE_NAME"))
	}
	if name == "" && openAPIOpt != nil {
		name = strings.TrimSpace(openAPIOpt.Title)
	}
	if name == "" {
		name = defaultOTelServiceName
	}

	if version == "" && openAPIOpt != nil {
		version = strings.TrimSpace(openAPIOpt.Version)
	}
	return name, version
}

func normalizeEndpointURL(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.Contains(s, "://") {
		s = "http://" + s
	}
	return s
}

func appendSignalPath(baseRaw, suffix string) string {
	normalized := normalizeEndpointURL(baseRaw)
	if normalized == "" {
		return ""
	}
	u, err := url.Parse(normalized)
	if err != nil {
		return strings.TrimRight(normalized, "/") + suffix
	}
	if u.Path == "" || u.Path == "/" {
		u.Path = suffix
	} else if !strings.HasSuffix(u.Path, suffix) {
		u.Path = strings.TrimRight(u.Path, "/") + suffix
	}
	return u.String()
}

func resolveSignalEndpoint(baseOpt, signalEnv, exporterEnv, suffix string) string {
	exporter := strings.TrimSpace(os.Getenv(exporterEnv))
	if strings.EqualFold(exporter, "none") {
		return ""
	}
	if baseOpt != "" {
		return appendSignalPath(baseOpt, suffix)
	}
	if sig := strings.TrimSpace(os.Getenv(signalEnv)); sig != "" {
		return normalizeEndpointURL(sig)
	}
	if baseEnv := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")); baseEnv != "" {
		return appendSignalPath(baseEnv, suffix)
	}
	return ""
}

type traceAttrsHandler struct {
	next slog.Handler
}

func (h *traceAttrsHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next != nil && h.next.Enabled(ctx, level)
}

func (h *traceAttrsHandler) Handle(ctx context.Context, r slog.Record) error {
	if h.next == nil {
		return nil
	}
	if sc := trace.SpanContextFromContext(ctx); sc.IsValid() {
		cloned := r.Clone()
		cloned.AddAttrs(
			slog.String("trace_id", sc.TraceID().String()),
			slog.String("span_id", sc.SpanID().String()),
		)
		return h.next.Handle(ctx, cloned)
	}
	return h.next.Handle(ctx, r)
}

func (h *traceAttrsHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	if len(attrs) == 0 || h.next == nil {
		return h
	}
	return &traceAttrsHandler{next: h.next.WithAttrs(attrs)}
}

func (h *traceAttrsHandler) WithGroup(name string) slog.Handler {
	if name == "" || h.next == nil {
		return h
	}
	return &traceAttrsHandler{next: h.next.WithGroup(name)}
}

type otelMultiHandler struct {
	local slog.Handler
	otel  slog.Handler
}

func (m *otelMultiHandler) Enabled(ctx context.Context, level slog.Level) bool {
	return (m.local != nil && m.local.Enabled(ctx, level)) ||
		(m.otel != nil && m.otel.Enabled(ctx, level))
}

func (m *otelMultiHandler) Handle(ctx context.Context, r slog.Record) error {
	var errs []error
	if m.local != nil && m.local.Enabled(ctx, r.Level) {
		if err := m.local.Handle(ctx, r.Clone()); err != nil {
			errs = append(errs, err)
		}
	}
	if m.otel != nil && m.otel.Enabled(ctx, r.Level) {
		if err := m.otel.Handle(ctx, r.Clone()); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (m *otelMultiHandler) WithAttrs(attrs []slog.Attr) slog.Handler {
	var local, otelH slog.Handler
	if m.local != nil {
		local = m.local.WithAttrs(attrs)
	}
	if m.otel != nil {
		otelH = m.otel.WithAttrs(attrs)
	}
	return &otelMultiHandler{local: local, otel: otelH}
}

func (m *otelMultiHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return m
	}
	var local, otelH slog.Handler
	if m.local != nil {
		local = m.local.WithGroup(name)
	}
	if m.otel != nil {
		otelH = m.otel.WithGroup(name)
	}
	return &otelMultiHandler{local: local, otel: otelH}
}

func unwrapBaseLogHandler(h slog.Handler) slog.Handler {
	for h != nil {
		switch v := h.(type) {
		case *otelMultiHandler:
			h = v.local
		case *traceAttrsHandler:
			h = v.next
		default:
			return h
		}
	}
	return nil
}

func (h *Hyper) initOTel(ctx context.Context, opt *OTelOption, openAPIOpt *OpenAPIOption) {
	if isOTelDisabled(opt) {
		return
	}

	serviceName, serviceVersion := resolveServiceIdentity(opt, openAPIOpt)
	exportTimeout := defaultOTelExportTimeout
	metricInterval := defaultOTelMetricIntv
	queueSize := defaultOTelQueueSize
	baseEndpoint := ""
	var customLogHandler slog.Handler
	if opt != nil {
		if opt.ExportTimeout > 0 {
			exportTimeout = opt.ExportTimeout
		}
		if opt.MetricInterval > 0 {
			metricInterval = opt.MetricInterval
		}
		if opt.QueueSize > 0 {
			queueSize = opt.QueueSize
		}
		baseEndpoint = strings.TrimSpace(opt.Endpoint)
		customLogHandler = opt.LogHandler
	}

	tracesEndpoint := resolveSignalEndpoint(baseEndpoint, "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_TRACES_EXPORTER", "/v1/traces")
	metricsEndpoint := resolveSignalEndpoint(baseEndpoint, "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT", "OTEL_METRICS_EXPORTER", "/v1/metrics")
	logsEndpoint := resolveSignalEndpoint(baseEndpoint, "OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", "OTEL_LOGS_EXPORTER", "/v1/logs")

	attrs := []attribute.KeyValue{
		semconv.ServiceName(serviceName),
	}
	if serviceVersion != "" {
		attrs = append(attrs, semconv.ServiceVersion(serviceVersion))
	}

	res, err := resource.New(
		ctx,
		resource.WithSchemaURL(semconv.SchemaURL),
		resource.WithFromEnv(),
		resource.WithProcess(),
		resource.WithHost(),
		resource.WithTelemetrySDK(),
		resource.WithAttributes(attrs...),
	)
	if err != nil && !errors.Is(err, resource.ErrPartialResource) && !errors.Is(err, resource.ErrSchemaURLConflict) {
		fmt.Fprintf(os.Stderr, "hyper/otel: failed to build resource: %v\n", err)
	}
	if res == nil {
		res = resource.NewWithAttributes(semconv.SchemaURL, attrs...)
	}

	var exporting bool
	if tracesEndpoint != "" || metricsEndpoint != "" || logsEndpoint != "" {
		otelErrorHandlerOnce.Do(func() {
			otel.SetErrorHandler(otelGlobalErrHandler)
		})
	}

	traceOpts := []sdktrace.TracerProviderOption{
		sdktrace.WithResource(res),
		sdktrace.WithSampler(sdktrace.ParentBased(sdktrace.AlwaysSample())),
	}
	if tracesEndpoint != "" {
		traceExp, err := otlptracehttp.New(
			ctx,
			otlptracehttp.WithEndpointURL(tracesEndpoint),
			otlptracehttp.WithTimeout(exportTimeout),
			otlptracehttp.WithRetry(otlptracehttp.RetryConfig{Enabled: false}),
		)
		if err != nil {
			fmt.Fprintf(os.Stderr, "hyper/otel: failed to init trace exporter: %v\n", err)
		} else {
			traceOpts = append(traceOpts, sdktrace.WithBatcher(
				traceExp,
				sdktrace.WithMaxQueueSize(queueSize),
				sdktrace.WithExportTimeout(exportTimeout),
			))
			exporting = true
		}
	}
	tp := sdktrace.NewTracerProvider(traceOpts...)
	otel.SetTracerProvider(tp)

	metricOpts := []sdkmetric.Option{
		sdkmetric.WithResource(res),
	}
	var metricsExporting bool
	if metricsEndpoint != "" {
		metricExp, err := otlpmetrichttp.New(
			ctx,
			otlpmetrichttp.WithEndpointURL(metricsEndpoint),
			otlpmetrichttp.WithTimeout(exportTimeout),
			otlpmetrichttp.WithRetry(otlpmetrichttp.RetryConfig{Enabled: false}),
		)
		if err != nil {
			fmt.Fprintf(os.Stderr, "hyper/otel: failed to init metric exporter: %v\n", err)
		} else {
			metricOpts = append(metricOpts, sdkmetric.WithReader(
				sdkmetric.NewPeriodicReader(
					metricExp,
					sdkmetric.WithInterval(metricInterval),
					sdkmetric.WithTimeout(exportTimeout),
				),
			))
			metricsExporting = true
			exporting = true
		}
	}
	mp := sdkmetric.NewMeterProvider(metricOpts...)
	otel.SetMeterProvider(mp)

	logOpts := []sdklog.LoggerProviderOption{
		sdklog.WithResource(res),
	}
	var logsExporting bool
	if logsEndpoint != "" {
		logExp, err := otlploghttp.New(
			ctx,
			otlploghttp.WithEndpointURL(logsEndpoint),
			otlploghttp.WithTimeout(exportTimeout),
			otlploghttp.WithRetry(otlploghttp.RetryConfig{Enabled: false}),
		)
		if err != nil {
			fmt.Fprintf(os.Stderr, "hyper/otel: failed to init log exporter: %v\n", err)
		} else {
			logOpts = append(logOpts, sdklog.WithProcessor(
				sdklog.NewBatchProcessor(
					logExp,
					sdklog.WithMaxQueueSize(queueSize),
					sdklog.WithExportTimeout(exportTimeout),
				),
			))
			logsExporting = true
			exporting = true
		}
	}
	lp := sdklog.NewLoggerProvider(logOpts...)
	global.SetLoggerProvider(lp)
	otel.SetTextMapPropagator(Propagator)

	otelLogMu.Lock()
	prev := slog.Default()
	localBase := customLogHandler
	if localBase == nil {
		localBase = unwrapBaseLogHandler(prev.Handler())
	} else {
		localBase = unwrapBaseLogHandler(localBase)
	}
	localWithTrace := &traceAttrsHandler{next: localBase}
	var finalHandler slog.Handler = localWithTrace
	if logsExporting {
		otelHandler := otelslog.NewHandler(otelInstrumentationScope, otelslog.WithLoggerProvider(lp))
		finalHandler = &otelMultiHandler{
			local: localWithTrace,
			otel:  otelHandler,
		}
	}
	logger := slog.New(finalHandler)
	slog.SetDefault(logger)
	otelLogMu.Unlock()

	h.telemetry = &Telemetry{
		TracerProvider: tp,
		MeterProvider:  mp,
		LoggerProvider: lp,
		Logger:         logger,
		Exporting:      exporting,
		serviceName:    serviceName,
		serviceVersion: serviceVersion,
	}
	h.otelLogger = logger
	h.prevSlog = prev

	var otelHTTPMP metric.MeterProvider = mp
	if !metricsExporting {
		otelHTTPMP = metricnoop.NewMeterProvider()
	}
	h.otelMetrics = metricsExporting

	h.httpHandler = otelhttp.NewHandler(
		http.HandlerFunc(h.serveCore),
		serviceName,
		otelhttp.WithTracerProvider(tp),
		otelhttp.WithMeterProvider(otelHTTPMP),
		otelhttp.WithPropagators(Propagator),
		otelhttp.WithSpanNameFormatter(func(_ string, r *http.Request) string {
			if r != nil && r.Pattern != "" {
				if len(r.Pattern) > len(r.Method) &&
					r.Pattern[len(r.Method)] == ' ' &&
					strings.HasPrefix(r.Pattern, r.Method) {
					return r.Pattern
				}
				return r.Method + " " + r.Pattern
			}
			if r != nil {
				return r.Method
			}
			return ""
		}),
	)
}

func (h *Hyper) shutdownOTel(ctx context.Context) error {
	if ctx == nil {
		ctx = context.Background()
	}

	var errs []error
	if h.telemetry != nil {
		if h.telemetry.TracerProvider != nil {
			errs = append(errs, h.telemetry.TracerProvider.Shutdown(ctx))
		}
		if h.telemetry.MeterProvider != nil {
			errs = append(errs, h.telemetry.MeterProvider.Shutdown(ctx))
		}
		if h.telemetry.LoggerProvider != nil {
			errs = append(errs, h.telemetry.LoggerProvider.Shutdown(ctx))
		}
	}

	otelLogMu.Lock()
	if h.otelLogger != nil && slog.Default() == h.otelLogger && h.prevSlog != nil {
		slog.SetDefault(h.prevSlog)
	}
	otelLogMu.Unlock()

	return errors.Join(errs...)
}
