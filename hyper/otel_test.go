package hyper

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	collectorlogpb "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	collectormetricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	metricspb "go.opentelemetry.io/proto/otlp/metrics/v1"
	"google.golang.org/protobuf/proto"
)

func clearOTelEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"OTEL_SDK_DISABLED",
		"OTEL_TRACES_EXPORTER",
		"OTEL_METRICS_EXPORTER",
		"OTEL_LOGS_EXPORTER",
		"OTEL_EXPORTER_OTLP_ENDPOINT",
		"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT",
		"OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT",
		"OTEL_EXPORTER_OTLP_PROTOCOL",
		"OTEL_EXPORTER_OTLP_TRACES_PROTOCOL",
		"OTEL_EXPORTER_OTLP_METRICS_PROTOCOL",
		"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL",
		"OTEL_EXPORTER_OTLP_COMPRESSION",
		"OTEL_EXPORTER_OTLP_TRACES_COMPRESSION",
		"OTEL_EXPORTER_OTLP_METRICS_COMPRESSION",
		"OTEL_EXPORTER_OTLP_LOGS_COMPRESSION",
		"OTEL_SERVICE_NAME",
		"OTEL_RESOURCE_ATTRIBUTES",
	} {
		t.Setenv(key, "")
	}
}

func newTestSlogBuffer(t *testing.T) (*bytes.Buffer, *sync.Mutex, *slog.Logger) {
	t.Helper()
	prev := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(prev)
	})
	var buf bytes.Buffer
	var mu sync.Mutex
	cur := slog.New(slog.NewTextHandler(&syncWriter{mu: &mu, w: &buf}, nil))
	slog.SetDefault(cur)
	return &buf, &mu, cur
}

func findStringAttr(attrs []*commonpb.KeyValue, key string) (string, bool) {
	for _, attr := range attrs {
		if attr.GetKey() == key {
			return attr.GetValue().GetStringValue(), true
		}
	}
	return "", false
}

func collectMetricRoutes(req *collectormetricpb.ExportMetricsServiceRequest, routes map[string]struct{}) {
	for _, rm := range req.GetResourceMetrics() {
		for _, sm := range rm.GetScopeMetrics() {
			for _, m := range sm.GetMetrics() {
				switch data := m.GetData().(type) {
				case *metricspb.Metric_Histogram:
					for _, dp := range data.Histogram.GetDataPoints() {
						if route, ok := findStringAttr(dp.GetAttributes(), "http.route"); ok {
							routes[route] = struct{}{}
						}
					}
				case *metricspb.Metric_Sum:
					for _, dp := range data.Sum.GetDataPoints() {
						if route, ok := findStringAttr(dp.GetAttributes(), "http.route"); ok {
							routes[route] = struct{}{}
						}
					}
				case *metricspb.Metric_Gauge:
					for _, dp := range data.Gauge.GetDataPoints() {
						if route, ok := findStringAttr(dp.GetAttributes(), "http.route"); ok {
							routes[route] = struct{}{}
						}
					}
				}
			}
		}
	}
}

func TestOTelLocalModeGeneratesTraceAndLogsZeroNetwork(t *testing.T) {
	clearOTelEnv(t)
	buf, mu, prev := newTestSlogBuffer(t)

	server := New(HyperOption{
		Middlewares: []Middleware{Logger{}},
	})
	tel := server.Telemetry()
	if tel == nil {
		t.Fatal("expected Telemetry to be initialized in local mode")
	}
	if tel.Exporting {
		t.Fatal("expected Telemetry.Exporting=false when no OTLP endpoint is configured")
	}
	if tel.TracerProvider == nil || tel.MeterProvider == nil || tel.LoggerProvider == nil || tel.Logger == nil {
		t.Fatalf("expected all local OTel providers and logger to be non-nil: %+v", tel)
	}

	var gotTraceID string
	var gotSpanID string
	server.Get("/trace-check", func(c *Context) {
		slog.InfoContext(c, "local trace check")
		tp := make(http.Header)
		Propagator.Inject(c.Context, propagationHeader(tp))
		parts := strings.Split(tp.Get("traceparent"), "-")
		if len(parts) == 4 {
			gotTraceID = parts[1]
			gotSpanID = parts[2]
		}
		c.Text([]byte("ok"))
	})

	res := NewHyperTest(server).Test(httptest.NewRequest(http.MethodGet, "/trace-check", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.Code)
	}
	if len(gotTraceID) != 32 || strings.Count(gotTraceID, "0") == 32 {
		t.Fatalf("expected valid non-zero trace_id, got %q", gotTraceID)
	}
	if len(gotSpanID) != 16 || strings.Count(gotSpanID, "0") == 16 {
		t.Fatalf("expected valid non-zero span_id, got %q", gotSpanID)
	}

	if err := server.Shutdown(context.Background()); err != nil {
		t.Fatalf("unexpected shutdown error: %v", err)
	}
	if slog.Default() == tel.Logger {
		t.Fatal("expected Shutdown to restore previous slog.Default()")
	}
	_ = prev

	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if !strings.Contains(out, "local trace check") || !strings.Contains(out, "http request") {
		t.Fatalf("expected local slog output, got %q", out)
	}
	if !strings.Contains(out, "trace_id="+gotTraceID) || !strings.Contains(out, "span_id="+gotSpanID) {
		t.Fatalf("expected trace_id=%s and span_id=%s in local slog output, got %q", gotTraceID, gotSpanID, out)
	}
}

type propagationHeader http.Header

func (h propagationHeader) Get(key string) string {
	return http.Header(h).Get(key)
}

func (h propagationHeader) Set(key, value string) {
	http.Header(h).Set(key, value)
}

func (h propagationHeader) Keys() []string {
	keys := make([]string, 0, len(h))
	for k := range h {
		keys = append(keys, k)
	}
	return keys
}

func TestOTelDisabled(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, receiverURL string) HyperOption
	}{
		{
			name: "OTelOption.Disabled overrides endpoint",
			setup: func(t *testing.T, receiverURL string) HyperOption {
				t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", receiverURL)
				return HyperOption{
					Middlewares: []Middleware{Logger{}},
					OTel: &OTelOption{
						Endpoint: receiverURL,
						Disabled: true,
					},
				}
			},
		},
		{
			name: "OTEL_SDK_DISABLED=true overrides option endpoint",
			setup: func(t *testing.T, receiverURL string) HyperOption {
				t.Setenv("OTEL_SDK_DISABLED", "true")
				return HyperOption{
					Middlewares: []Middleware{Logger{}},
					OTel: &OTelOption{
						Endpoint: receiverURL,
					},
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearOTelEnv(t)
			buf, mu, _ := newTestSlogBuffer(t)

			var reqCount atomic.Int64
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqCount.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer receiver.Close()

			server := New(tc.setup(t, receiver.URL))
			defer server.Shutdown(context.Background())

			if server.Telemetry() != nil {
				t.Fatal("expected Telemetry() to be nil when OTel is disabled")
			}
			if server.httpHandler != nil {
				t.Fatal("expected otelhttp handler to be nil when OTel is disabled")
			}

			server.Get("/ping", func(c *Context) {
				slog.InfoContext(c, "disabled otel test")
				c.Text([]byte("pong"))
			})
			res := NewHyperTest(server).Test(httptest.NewRequest(http.MethodGet, "/ping", nil))
			if res.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d", res.Code)
			}

			if err := server.Shutdown(context.Background()); err != nil {
				t.Fatalf("unexpected shutdown error: %v", err)
			}
			if got := reqCount.Load(); got != 0 {
				t.Fatalf("expected 0 requests to OTLP receiver, got %d", got)
			}

			mu.Lock()
			out := buf.String()
			mu.Unlock()
			if !strings.Contains(out, "disabled otel test") {
				t.Fatalf("expected local slog output, got %q", out)
			}
		})
	}
}

func TestOTelExporterNoneFlags(t *testing.T) {
	clearOTelEnv(t)
	_, _, _ = newTestSlogBuffer(t)

	var traceReqs, metricReqs, logReqs atomic.Int64
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1/traces":
			traceReqs.Add(1)
		case "/v1/metrics":
			metricReqs.Add(1)
		case "/v1/logs":
			logReqs.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	t.Run("all signals none sends zero requests", func(t *testing.T) {
		clearOTelEnv(t)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", receiver.URL)
		t.Setenv("OTEL_TRACES_EXPORTER", "none")
		t.Setenv("OTEL_METRICS_EXPORTER", "none")
		t.Setenv("OTEL_LOGS_EXPORTER", "none")

		server := New(HyperOption{Middlewares: []Middleware{Logger{}}})
		if server.Telemetry() == nil || server.Telemetry().Exporting {
			t.Fatalf("expected local-only Telemetry when all exporters are none, got %+v", server.Telemetry())
		}
		server.Get("/ok", func(c *Context) { c.Text([]byte("ok")) })
		_ = NewHyperTest(server).Test(httptest.NewRequest(http.MethodGet, "/ok", nil))
		_ = server.Shutdown(context.Background())

		if traceReqs.Load() != 0 || metricReqs.Load() != 0 || logReqs.Load() != 0 {
			t.Fatalf("expected 0 OTLP requests, got traces=%d metrics=%d logs=%d", traceReqs.Load(), metricReqs.Load(), logReqs.Load())
		}
	})

	t.Run("only traces none still exports metrics and logs", func(t *testing.T) {
		clearOTelEnv(t)
		traceReqs.Store(0)
		metricReqs.Store(0)
		logReqs.Store(0)
		t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", receiver.URL)
		t.Setenv("OTEL_TRACES_EXPORTER", "none")

		server := New(HyperOption{Middlewares: []Middleware{Logger{}}})
		server.Get("/ok", func(c *Context) {
			slog.InfoContext(c, "partial export")
			c.Text([]byte("ok"))
		})
		_ = NewHyperTest(server).Test(httptest.NewRequest(http.MethodGet, "/ok", nil))
		_ = server.Shutdown(context.Background())

		if traceReqs.Load() != 0 {
			t.Fatalf("expected 0 trace requests when OTEL_TRACES_EXPORTER=none, got %d", traceReqs.Load())
		}
		if metricReqs.Load() == 0 || logReqs.Load() == 0 {
			t.Fatalf("expected non-zero metrics (%d) and logs (%d)", metricReqs.Load(), logReqs.Load())
		}
	})
}

func TestOTelThreePillarsExportRoutesAndLowCardinality(t *testing.T) {
	runCase := func(t *testing.T, useOption bool) {
		clearOTelEnv(t)
		buf, mu, prev := newTestSlogBuffer(t)

		var recvMu sync.Mutex
		var tracePayloads, metricPayloads, logPayloads [][]byte
		receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			recvMu.Lock()
			switch r.URL.Path {
			case "/v1/traces":
				tracePayloads = append(tracePayloads, data)
			case "/v1/metrics":
				metricPayloads = append(metricPayloads, data)
			case "/v1/logs":
				logPayloads = append(logPayloads, data)
			default:
				recvMu.Unlock()
				http.NotFound(w, r)
				return
			}
			recvMu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		defer receiver.Close()

		opt := HyperOption{
			Middlewares: []Middleware{Logger{}},
			OpenAPI: &OpenAPIOption{
				Title:   "Hyper Test API",
				Version: "2.4.0",
			},
		}
		if useOption {
			opt.OTel = &OTelOption{
				ServiceName:    "hyper-net-opt",
				ServiceVersion: "2.4.0",
				Endpoint:       receiver.URL,
			}
		} else {
			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", receiver.URL)
			t.Setenv("OTEL_SERVICE_NAME", "hyper-net-env")
		}

		wantServiceName := "hyper-net-env"
		if useOption {
			wantServiceName = "hyper-net-opt"
		}

		server := New(opt)
		if server.Telemetry() == nil || !server.Telemetry().Exporting {
			t.Fatalf("expected Exporting=true, got %+v", server.Telemetry())
		}

		type greetOut struct {
			Body struct {
				Message string `json:"message"`
			}
		}
		type greetIn struct {
			Name  string `path:"name"`
			Upper bool   `query:"upper"`
		}
		type echoIn struct {
			Body struct {
				Text string `json:"text"`
			}
		}
		type echoOut struct {
			Body struct {
				Echo string `json:"echo"`
			}
		}

		// Intentionally do NOT register catch-all "/" so 404 routes stay unmatched.
		server.Get("/users/{id}", func(c *Context) {
			slog.InfoContext(c, "user fetched", slog.String("id", c.PathValue("id")))
			c.Text([]byte("user:" + c.PathValue("id")))
		})
		Get(server, "/greet/{name}", func(ctx context.Context, in *greetIn) (*greetOut, error) {
			out := &greetOut{}
			out.Body.Message = "hi " + in.Name
			return out, nil
		})

		v1 := New(HyperOption{Group: "/v1"})
		v1.Get("/hello/{name}", func(c *Context) {
			c.Text([]byte("hello " + c.PathValue("name")))
		})
		Post(v1, "/echo", func(ctx context.Context, in *echoIn) (*echoOut, error) {
			out := &echoOut{}
			out.Body.Echo = in.Body.Text
			return out, nil
		})
		server.Mount(v1)

		api := New(HyperOption{Group: "/api"})
		nested := New(HyperOption{Group: "/nested"})
		nested.Get("/ping/{id}", func(c *Context) {
			c.Text([]byte("pong:" + c.PathValue("id")))
		})
		api.Mount(nested)
		server.Mount(api)

		tc := NewHyperTest(server)
		reqs := []*http.Request{
			httptest.NewRequest(http.MethodGet, "/users/42", nil),
			httptest.NewRequest(http.MethodGet, "/greet/alice?upper=true", nil),
			httptest.NewRequest(http.MethodGet, "/docs", nil),
			httptest.NewRequest(http.MethodGet, "/openapi.json", nil),
			httptest.NewRequest(http.MethodGet, "/v1/hello/bob", nil),
			func() *http.Request {
				r := httptest.NewRequest(http.MethodPost, "/v1/echo", strings.NewReader(`{"text":"world"}`))
				r.Header.Set("Content-Type", "application/json")
				return r
			}(),
			httptest.NewRequest(http.MethodGet, "/api/nested/ping/99", nil),
		}
		for _, req := range reqs {
			res := tc.Test(req)
			if res.Code != http.StatusOK {
				t.Fatalf("%s %s expected 200, got %d (%s)", req.Method, req.URL.Path, res.Code, res.Body.String())
			}
		}

		// 404 on root and inside mounted sub-group must not leak raw path to http.route.
		if res := tc.Test(httptest.NewRequest(http.MethodGet, "/missing/secret-123", nil)); res.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for root missing, got %d", res.Code)
		}
		if res := tc.Test(httptest.NewRequest(http.MethodGet, "/v1/missing/secret-456", nil)); res.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for v1 missing, got %d", res.Code)
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Fatalf("shutdown failed: %v", err)
		}
		if err := server.Shutdown(ctx); err != nil {
			t.Fatalf("second shutdown failed: %v", err)
		}
		if slog.Default() != prev {
			t.Fatalf("expected slog.Default() restored after Shutdown")
		}

		recvMu.Lock()
		tracesRaw := append([][]byte(nil), tracePayloads...)
		metricsRaw := append([][]byte(nil), metricPayloads...)
		logsRaw := append([][]byte(nil), logPayloads...)
		recvMu.Unlock()

		if len(tracesRaw) == 0 {
			t.Fatal("expected non-empty /v1/traces payloads")
		}
		if len(metricsRaw) == 0 {
			t.Fatal("expected non-empty /v1/metrics payloads")
		}
		if len(logsRaw) == 0 {
			t.Fatal("expected non-empty /v1/logs payloads")
		}

		expectedRoutes := map[string]string{
			"GET /users/{id}":           "/users/{id}",
			"GET /greet/{name}":         "/greet/{name}",
			"GET /docs":                 "/docs",
			"GET /openapi.json":         "/openapi.json",
			"GET /v1/hello/{name}":      "/v1/hello/{name}",
			"POST /v1/echo":             "/v1/echo",
			"GET /api/nested/ping/{id}": "/api/nested/ping/{id}",
		}

		// Inspect traces.
		var traceSvcName, traceSvcVersion bool
		seenSpanRoutes := make(map[string]string)
		notFoundSpans := 0
		for _, raw := range tracesRaw {
			var req collectortracepb.ExportTraceServiceRequest
			if err := proto.Unmarshal(raw, &req); err != nil {
				t.Fatalf("unmarshal trace payload: %v", err)
			}
			for _, rs := range req.GetResourceSpans() {
				if v, ok := findStringAttr(rs.GetResource().GetAttributes(), "service.name"); ok && v == wantServiceName {
					traceSvcName = true
				}
				if v, ok := findStringAttr(rs.GetResource().GetAttributes(), "service.version"); ok && v == "2.4.0" {
					traceSvcVersion = true
				}
				for _, ss := range rs.GetScopeSpans() {
					for _, sp := range ss.GetSpans() {
						route, hasRoute := findStringAttr(sp.GetAttributes(), "http.route")
						if hasRoute {
							if strings.Contains(route, "secret-") || route == "/v1/" || strings.Contains(route, "/missing") {
								t.Fatalf("high-cardinality or mount-prefix leaked into trace http.route: %q", route)
							}
							seenSpanRoutes[sp.GetName()] = route
						}
						for _, attr := range sp.GetAttributes() {
							if attr.GetKey() == "http.response.status_code" && attr.GetValue().GetIntValue() == 404 {
								notFoundSpans++
								if hasRoute {
									t.Fatalf("expected no http.route on 404 span, got %q", route)
								}
								if sp.GetName() != http.MethodGet {
									t.Fatalf("expected 404 span name to be %q, got %q", http.MethodGet, sp.GetName())
								}
							}
						}
					}
				}
			}
		}
		if !traceSvcName || !traceSvcVersion {
			t.Fatalf("missing resource attrs on traces: service.name=%v service.version=%v", traceSvcName, traceSvcVersion)
		}
		if notFoundSpans < 2 {
			t.Fatalf("expected at least 2 404 spans, got %d", notFoundSpans)
		}
		for wantName, wantRoute := range expectedRoutes {
			if gotRoute, ok := seenSpanRoutes[wantName]; !ok || gotRoute != wantRoute {
				t.Fatalf("trace span %q expected http.route=%q, got %q (all=%v)", wantName, wantRoute, gotRoute, seenSpanRoutes)
			}
		}

		// Inspect metrics.
		var metricSvcName, metricSvcVersion bool
		seenMetricRoutes := make(map[string]struct{})
		for _, raw := range metricsRaw {
			var req collectormetricpb.ExportMetricsServiceRequest
			if err := proto.Unmarshal(raw, &req); err != nil {
				t.Fatalf("unmarshal metrics payload: %v", err)
			}
			for _, rm := range req.GetResourceMetrics() {
				if v, ok := findStringAttr(rm.GetResource().GetAttributes(), "service.name"); ok && v == wantServiceName {
					metricSvcName = true
				}
				if v, ok := findStringAttr(rm.GetResource().GetAttributes(), "service.version"); ok && v == "2.4.0" {
					metricSvcVersion = true
				}
			}
			collectMetricRoutes(&req, seenMetricRoutes)
		}
		if !metricSvcName || !metricSvcVersion {
			t.Fatalf("missing resource attrs on metrics: service.name=%v service.version=%v", metricSvcName, metricSvcVersion)
		}
		for _, wantRoute := range expectedRoutes {
			if _, ok := seenMetricRoutes[wantRoute]; !ok {
				t.Fatalf("expected http.route=%q in metrics, got %v", wantRoute, seenMetricRoutes)
			}
		}
		for gotRoute := range seenMetricRoutes {
			if strings.Contains(gotRoute, "secret-") || gotRoute == "/v1/" || strings.Contains(gotRoute, "/missing") {
				t.Fatalf("unexpected raw/mount route in metrics: %q", gotRoute)
			}
		}

		// Inspect logs.
		var logSvcName, logSvcVersion, foundBusinessLog, foundHTTPLog, foundTraceContext bool
		for _, raw := range logsRaw {
			var req collectorlogpb.ExportLogsServiceRequest
			if err := proto.Unmarshal(raw, &req); err != nil {
				t.Fatalf("unmarshal logs payload: %v", err)
			}
			for _, rl := range req.GetResourceLogs() {
				if v, ok := findStringAttr(rl.GetResource().GetAttributes(), "service.name"); ok && v == wantServiceName {
					logSvcName = true
				}
				if v, ok := findStringAttr(rl.GetResource().GetAttributes(), "service.version"); ok && v == "2.4.0" {
					logSvcVersion = true
				}
				for _, sl := range rl.GetScopeLogs() {
					for _, lr := range sl.GetLogRecords() {
						body := lr.GetBody().GetStringValue()
						if body == "user fetched" {
							foundBusinessLog = true
							if len(lr.GetTraceId()) == 16 && len(lr.GetSpanId()) == 8 {
								foundTraceContext = true
							}
						}
						if body == "http request" {
							foundHTTPLog = true
						}
					}
				}
			}
		}
		if !logSvcName || !logSvcVersion {
			t.Fatalf("missing resource attrs on logs: service.name=%v service.version=%v", logSvcName, logSvcVersion)
		}
		if !foundBusinessLog || !foundHTTPLog || !foundTraceContext {
			t.Fatalf("missing log assertions: business=%v http=%v traceContext=%v", foundBusinessLog, foundHTTPLog, foundTraceContext)
		}

		mu.Lock()
		localOut := buf.String()
		mu.Unlock()
		if !strings.Contains(localOut, "user fetched") || !strings.Contains(localOut, "http request") {
			t.Fatalf("expected local slog output alongside export, got %q", localOut)
		}
	}

	t.Run("via OTelOption", func(t *testing.T) { runCase(t, true) })
	t.Run("via OTEL_EXPORTER_OTLP_ENDPOINT env", func(t *testing.T) { runCase(t, false) })
}

func TestOTelTraceparentPropagation(t *testing.T) {
	clearOTelEnv(t)
	buf, mu, _ := newTestSlogBuffer(t)

	var recvMu sync.Mutex
	var tracePayloads [][]byte
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/traces" {
			data, _ := io.ReadAll(r.Body)
			recvMu.Lock()
			tracePayloads = append(tracePayloads, data)
			recvMu.Unlock()
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	server := New(HyperOption{
		Middlewares: []Middleware{Logger{}},
		OTel: &OTelOption{
			ServiceName: "propagation-test",
			Endpoint:    receiver.URL,
		},
	})
	server.Get("/prop", func(c *Context) {
		slog.InfoContext(c, "propagated log")
		c.Text([]byte("ok"))
	})

	const incomingTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	const incomingParentID = "00f067aa0ba902b7"
	req := httptest.NewRequest(http.MethodGet, "/prop", nil)
	req.Header.Set("traceparent", "00-"+incomingTraceID+"-"+incomingParentID+"-01")

	res := NewHyperTest(server).Test(req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.Code)
	}
	if err := server.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown failed: %v", err)
	}

	mu.Lock()
	localOut := buf.String()
	mu.Unlock()
	if !strings.Contains(localOut, "trace_id="+incomingTraceID) {
		t.Fatalf("expected incoming trace_id=%s in local logs, got %q", incomingTraceID, localOut)
	}

	recvMu.Lock()
	rawList := append([][]byte(nil), tracePayloads...)
	recvMu.Unlock()

	var matched bool
	for _, raw := range rawList {
		var tr collectortracepb.ExportTraceServiceRequest
		if err := proto.Unmarshal(raw, &tr); err != nil {
			t.Fatal(err)
		}
		for _, rs := range tr.GetResourceSpans() {
			for _, ss := range rs.GetScopeSpans() {
				for _, sp := range ss.GetSpans() {
					if hex.EncodeToString(sp.GetTraceId()) == incomingTraceID &&
						hex.EncodeToString(sp.GetParentSpanId()) == incomingParentID {
						matched = true
					}
				}
			}
		}
	}
	if !matched {
		t.Fatalf("expected exported span reusing trace_id=%s and parent_span_id=%s", incomingTraceID, incomingParentID)
	}
}

func TestOTelServiceIdentityFallbacks(t *testing.T) {
	t.Run("OpenAPI fallback when OTel and env unset", func(t *testing.T) {
		clearOTelEnv(t)
		_, _, _ = newTestSlogBuffer(t)
		name, version := resolveServiceIdentity(nil, &OpenAPIOption{Title: "Orders API", Version: "3.1.4"})
		if name != "Orders API" || version != "3.1.4" {
			t.Fatalf("expected Orders API / 3.1.4, got %q / %q", name, version)
		}
	})

	t.Run("default hyper-net when all unset", func(t *testing.T) {
		clearOTelEnv(t)
		name, version := resolveServiceIdentity(nil, nil)
		if name != "hyper-net" || version != "" {
			t.Fatalf("expected hyper-net / '', got %q / %q", name, version)
		}
	})

	t.Run("OTEL_SERVICE_NAME overrides OpenAPI title", func(t *testing.T) {
		clearOTelEnv(t)
		t.Setenv("OTEL_SERVICE_NAME", "env-service")
		name, version := resolveServiceIdentity(nil, &OpenAPIOption{Title: "OpenAPI Title", Version: "1.0.0"})
		if name != "env-service" || version != "1.0.0" {
			t.Fatalf("expected env-service / 1.0.0, got %q / %q", name, version)
		}
	})

	t.Run("OTelOption overrides env and OpenAPI", func(t *testing.T) {
		clearOTelEnv(t)
		t.Setenv("OTEL_SERVICE_NAME", "env-service")
		name, version := resolveServiceIdentity(
			&OTelOption{ServiceName: "opt-service", ServiceVersion: "9.9.9"},
			&OpenAPIOption{Title: "OpenAPI Title", Version: "1.0.0"},
		)
		if name != "opt-service" || version != "9.9.9" {
			t.Fatalf("expected opt-service / 9.9.9, got %q / %q", name, version)
		}
	})
}

func TestOTelSignalSpecificEndpointAndCustomLogHandler(t *testing.T) {
	clearOTelEnv(t)
	_, _, _ = newTestSlogBuffer(t)

	var customLogsHits atomic.Int64
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/custom/logs" {
			customLogsHits.Add(1)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer receiver.Close()

	t.Setenv("OTEL_EXPORTER_OTLP_LOGS_ENDPOINT", receiver.URL+"/custom/logs")
	t.Setenv("OTEL_TRACES_EXPORTER", "none")
	t.Setenv("OTEL_METRICS_EXPORTER", "none")

	var customBuf bytes.Buffer
	var customMu sync.Mutex
	customHandler := slog.NewJSONHandler(&syncWriter{mu: &customMu, w: &customBuf}, nil)

	server := New(HyperOption{
		Middlewares: []Middleware{Logger{}},
		OTel: &OTelOption{
			LogHandler: customHandler,
		},
	})
	server.Get("/custom", func(c *Context) {
		slog.InfoContext(c, "custom handler log")
		c.Text([]byte("ok"))
	})

	res := NewHyperTest(server).Test(httptest.NewRequest(http.MethodGet, "/custom", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.Code)
	}
	if err := server.Shutdown(context.Background()); err != nil {
		t.Fatalf("shutdown failed: %v", err)
	}

	if customLogsHits.Load() == 0 {
		t.Fatal("expected signal-specific /custom/logs endpoint to receive logs directly")
	}

	customMu.Lock()
	lines := strings.TrimSpace(customBuf.String())
	customMu.Unlock()
	var parsed map[string]any
	firstLine := strings.Split(lines, "\n")[0]
	if err := json.Unmarshal([]byte(firstLine), &parsed); err != nil {
		t.Fatalf("expected JSON from custom LogHandler, got %q (%v)", firstLine, err)
	}
	if _, ok := parsed["trace_id"]; !ok {
		t.Fatalf("expected trace_id injected into custom LogHandler record, got %v", parsed)
	}
}

func TestOTelUnreachableEndpointNonBlocking(t *testing.T) {
	clearOTelEnv(t)
	_, _, _ = newTestSlogBuffer(t)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedAddr := ln.Addr().String()
	_ = ln.Close()

	server := New(HyperOption{
		Middlewares: []Middleware{Logger{}},
		OTel: &OTelOption{
			Endpoint:       "http://" + closedAddr,
			ExportTimeout:  150 * time.Millisecond,
			MetricInterval: 50 * time.Millisecond,
			QueueSize:      16,
		},
	})
	server.Get("/fast", func(c *Context) {
		slog.InfoContext(c, "non blocking")
		c.Text([]byte("fast"))
	})

	tc := NewHyperTest(server)
	start := time.Now()
	for i := 0; i < 20; i++ {
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/fast", nil))
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", res.Code)
		}
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("requests took too long with unreachable collector: %v", elapsed)
	}

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
	defer cancel()
	_ = server.Shutdown(shutdownCtx)
}
