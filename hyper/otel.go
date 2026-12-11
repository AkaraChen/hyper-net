package hyper

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/exporters/autoexport"
	"go.opentelemetry.io/otel/log/global"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	"go.opentelemetry.io/otel/sdk/resource"
)

var otelLogMu sync.Mutex

func shouldEnableOTelLogs() bool {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("OTEL_SDK_DISABLED")), "true") {
		return false
	}
	exporter := strings.TrimSpace(os.Getenv("OTEL_LOGS_EXPORTER"))
	if strings.EqualFold(exporter, "none") {
		return false
	}
	if exporter != "" {
		return true
	}
	if strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT")) != "" {
		return true
	}
	if strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT")) != "" {
		return true
	}
	return false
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
	var local, otel slog.Handler
	if m.local != nil {
		local = m.local.WithAttrs(attrs)
	}
	if m.otel != nil {
		otel = m.otel.WithAttrs(attrs)
	}
	return &otelMultiHandler{local: local, otel: otel}
}

func (m *otelMultiHandler) WithGroup(name string) slog.Handler {
	if name == "" {
		return m
	}
	var local, otel slog.Handler
	if m.local != nil {
		local = m.local.WithGroup(name)
	}
	if m.otel != nil {
		otel = m.otel.WithGroup(name)
	}
	return &otelMultiHandler{local: local, otel: otel}
}

func (h *Hyper) initOTelLogging(ctx context.Context) {
	if !shouldEnableOTelLogs() {
		return
	}

	exporter, err := autoexport.NewLogExporter(ctx)
	if err != nil {
		slog.Warn("failed to initialize OpenTelemetry log exporter; using local slog only", slog.Any("error", err))
		return
	}
	if autoexport.IsNoneLogExporter(exporter) {
		_ = exporter.Shutdown(ctx)
		return
	}

	res, err := resource.New(
		ctx,
		resource.WithFromEnv(),
		resource.WithProcess(),
		resource.WithHost(),
		resource.WithTelemetrySDK(),
	)
	if err != nil && !errors.Is(err, resource.ErrPartialResource) && !errors.Is(err, resource.ErrSchemaURLConflict) {
		slog.Warn("failed to build OpenTelemetry resource; using default", slog.Any("error", err))
	}
	if res == nil {
		res = resource.Default()
	}

	lp := sdklog.NewLoggerProvider(
		sdklog.WithResource(res),
		sdklog.WithProcessor(sdklog.NewBatchProcessor(exporter)),
	)
	global.SetLoggerProvider(lp)

	otelLogMu.Lock()
	prev := slog.Default()
	local := prev.Handler()
	if mh, ok := local.(*otelMultiHandler); ok {
		local = mh.local
	}
	otelHandler := otelslog.NewHandler("github.com/akarachen/hyper-net", otelslog.WithLoggerProvider(lp))
	logger := slog.New(&otelMultiHandler{
		local: local,
		otel:  otelHandler,
	})
	slog.SetDefault(logger)
	otelLogMu.Unlock()

	h.loggerProvider = lp
	h.otelLogger = logger
	h.prevSlog = prev
}

func (h *Hyper) shutdownOTelLogging(ctx context.Context) error {
	if h.loggerProvider == nil {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}

	flushErr := h.loggerProvider.ForceFlush(ctx)
	shutdownErr := h.loggerProvider.Shutdown(ctx)

	otelLogMu.Lock()
	if h.otelLogger != nil && slog.Default() == h.otelLogger && h.prevSlog != nil {
		slog.SetDefault(h.prevSlog)
	}
	otelLogMu.Unlock()

	return errors.Join(flushErr, shutdownErr)
}
