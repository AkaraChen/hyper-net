package hyper

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	collectormetricpb "go.opentelemetry.io/proto/otlp/collector/metrics/v1"
	collectortracepb "go.opentelemetry.io/proto/otlp/collector/trace/v1"
	"google.golang.org/protobuf/proto"
)

func TestFlattenedMountEdgeCases(t *testing.T) {
	traceMW := func(name string) MiddlewareFunc {
		return func(next HandlerFunc) HandlerFunc {
			return func(c *Context) {
				c.Header.Append("X-Order", name+"-before")
				next(c)
				c.Header.Append("X-Order", name+"-after")
			}
		}
	}

	root := New(HyperOption{
		Middlewares: []Middleware{
			NewEnvironmentContextMiddleware("edge-env"),
			traceMW("root"),
		},
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel:    &OTelOption{Disabled: true},
	})

	api := New(HyperOption{
		Group:       "/api",
		Middlewares: []Middleware{traceMW("api")},
		OpenAPI:     &OpenAPIOption{Disabled: true},
	})
	v2 := New(HyperOption{
		Group:       "/v2",
		Middlewares: []Middleware{traceMW("v2")},
		OpenAPI:     &OpenAPIOption{Disabled: true},
	})

	// Route registered before Mount.
	v2.Get("/early/{id}", func(c *Context) {
		_, _ = c.Text([]byte("early:" + c.PathValue("id") + ":" + EnvironmentFromContext(c)))
	}, traceMW("route"))

	// Mount order: root.Mount(api) first, then api.Mount(v2).
	root.Mount(api)
	api.Mount(v2)

	// Routes registered AFTER Mount at both levels.
	v2.Get("/late/{id}", func(c *Context) {
		_, _ = c.Text([]byte("late:" + c.PathValue("id") + ":" + EnvironmentFromContext(c)))
	}, traceMW("late-route"))
	api.Post("/late-api", func(c *Context) {
		_, _ = c.Text([]byte("late-api:" + EnvironmentFromContext(c)))
	})

	// Sub-router root "/" route (subtree pattern, must not collide with mount prefix).
	v2.Get("/", func(c *Context) {
		_, _ = c.Text([]byte("v2-index"))
	})

	// Direct Mux registration on both root and sub-router.
	root.Mux.HandleFunc("GET /raw-root", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("raw-root:" + EnvironmentFromContext(r.Context())))
	})
	v2.Mux.HandleFunc("GET /v2/raw-sub", func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("raw-sub:" + EnvironmentFromContext(r.Context())))
	})

	tc := NewHyperTest(root)

	t.Run("nested mount pre-registered route", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/api/v2/early/7", nil))
		if res.Code != http.StatusOK || res.Body.String() != "early:7:edge-env" {
			t.Fatalf("unexpected response: %d %q", res.Code, res.Body.String())
		}
		want := "root-before, api-before, v2-before, route-before, route-after, v2-after, api-after, root-after"
		if got := res.Header().Get("X-Order"); got != want {
			t.Fatalf("expected order %q, got %q", want, got)
		}
	})

	t.Run("route registered after Mount on deeply nested child", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/api/v2/late/99", nil))
		if res.Code != http.StatusOK || res.Body.String() != "late:99:edge-env" {
			t.Fatalf("unexpected response: %d %q", res.Code, res.Body.String())
		}
		want := "root-before, api-before, v2-before, late-route-before, late-route-after, v2-after, api-after, root-after"
		if got := res.Header().Get("X-Order"); got != want {
			t.Fatalf("expected order %q, got %q", want, got)
		}
	})

	t.Run("route registered after Mount on intermediate group", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodPost, "/api/late-api", nil))
		if res.Code != http.StatusOK || res.Body.String() != "late-api:edge-env" {
			t.Fatalf("unexpected response: %d %q", res.Code, res.Body.String())
		}
		want := "root-before, api-before, api-after, root-after"
		if got := res.Header().Get("X-Order"); got != want {
			t.Fatalf("expected order %q, got %q", want, got)
		}
	})

	t.Run("sub-router index route works via fallback", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/api/v2/", nil))
		if res.Code != http.StatusOK || res.Body.String() != "v2-index" {
			t.Fatalf("unexpected response: %d %q", res.Code, res.Body.String())
		}
	})

	t.Run("HEAD request works on flattened GET route", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodHead, "/api/v2/late/5", nil))
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200 for HEAD on GET route, got %d", res.Code)
		}
	})

	t.Run("sub-router remains independently servable", func(t *testing.T) {
		subRes := NewHyperTest(v2).Test(httptest.NewRequest(http.MethodGet, "/v2/late/12", nil))
		if subRes.Code != http.StatusOK || subRes.Body.String() != "late:12:" {
			t.Fatalf("unexpected standalone v2 response: %d %q", subRes.Code, subRes.Body.String())
		}
		want := "v2-before, late-route-before, late-route-after, v2-after"
		if got := subRes.Header().Get("X-Order"); got != want {
			t.Fatalf("expected standalone order %q, got %q", want, got)
		}
	})

	t.Run("direct h.Mux handler on root receives inline env context", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/raw-root", nil))
		if res.Code != http.StatusOK || res.Body.String() != "raw-root:edge-env" {
			t.Fatalf("unexpected direct root mux response: %d %q", res.Code, res.Body.String())
		}
	})

	t.Run("direct sub.Mux handler works through mount fallback", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/api/v2/raw-sub", nil))
		if res.Code != http.StatusOK || res.Body.String() != "raw-sub:edge-env" {
			t.Fatalf("unexpected direct sub mux response: %d %q", res.Code, res.Body.String())
		}
	})
}

func TestInlineEnvironmentContextAdaptersAndNesting(t *testing.T) {
	type stdKey struct{}

	server := New(HyperOption{
		Middlewares: []Middleware{
			NewEnvironmentContextMiddleware("outer-env"),
			HTTPMiddleware(func(next http.Handler) http.Handler {
				return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.Header().Set("X-MW-Env", EnvironmentFromContext(r.Context()))
					ctx := context.WithValue(r.Context(), stdKey{}, "std-ok")
					next.ServeHTTP(w, r.WithContext(ctx))
				})
			}),
		},
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel:    &OTelOption{Disabled: true},
	})

	server.Get("/into-hyper", HTTPHandlerIntoHyper(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		stdVal, _ := r.Context().Value(stdKey{}).(string)
		_, _ = w.Write([]byte(EnvironmentFromContext(r.Context()) + ":" + stdVal))
	})))

	// Nested NewEnvironmentContextMiddleware must override without creating a context cycle.
	server.Get("/nested-env", func(c *Context) {
		stdVal, _ := c.Value(stdKey{}).(string)
		_, _ = c.Text([]byte(EnvironmentFromContext(c) + ":" + stdVal))
	}, NewEnvironmentContextMiddleware("inner-env"))

	tc := NewHyperTest(server)

	res := tc.Test(httptest.NewRequest(http.MethodGet, "/into-hyper", nil))
	if res.Code != http.StatusOK || res.Body.String() != "outer-env:std-ok" {
		t.Fatalf("unexpected /into-hyper response: %d %q", res.Code, res.Body.String())
	}
	if got := res.Header().Get("X-MW-Env"); got != "outer-env" {
		t.Fatalf("expected X-MW-Env=outer-env, got %q", got)
	}

	nestedRes := tc.Test(httptest.NewRequest(http.MethodGet, "/nested-env", nil))
	if nestedRes.Code != http.StatusOK || nestedRes.Body.String() != "inner-env:std-ok" {
		t.Fatalf("unexpected /nested-env response: %d %q", nestedRes.Code, nestedRes.Body.String())
	}
}

func TestFlattenedMountPanicRecovery(t *testing.T) {
	t.Run("with Logger middleware", func(t *testing.T) {
		var buf bytes.Buffer
		var mu sync.Mutex
		logger := slog.New(slog.NewTextHandler(&syncWriter{mu: &mu, w: &buf}, nil))

		root := New(HyperOption{
			Middlewares: []Middleware{NewLogger(logger)},
			OpenAPI:     &OpenAPIOption{Disabled: true},
			OTel:        &OTelOption{Disabled: true},
		})
		v1 := New(HyperOption{Group: "/v1", OpenAPI: &OpenAPIOption{Disabled: true}})
		root.Mount(v1)
		v1.Get("/boom/{id}", func(c *Context) {
			panic("mounted-boom")
		})

		res := NewHyperTest(root).Test(httptest.NewRequest(http.MethodGet, "/v1/boom/42", nil))
		if res.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500, got %d", res.Code)
		}
		mu.Lock()
		logged := buf.String()
		mu.Unlock()
		if count := strings.Count(logged, "panic recovered"); count != 1 {
			t.Fatalf("expected 1 panic recovered log, got %d (%q)", count, logged)
		}
		if !strings.Contains(logged, "route=/v1/boom/{id}") {
			t.Fatalf("expected route=/v1/boom/{id} in log, got %q", logged)
		}
	})

	t.Run("without Logger middleware", func(t *testing.T) {
		prev := slog.Default()
		t.Cleanup(func() { slog.SetDefault(prev) })
		var buf bytes.Buffer
		var mu sync.Mutex
		slog.SetDefault(slog.New(slog.NewTextHandler(&syncWriter{mu: &mu, w: &buf}, nil)))

		root := New(HyperOption{
			OpenAPI: &OpenAPIOption{Disabled: true},
			OTel:    &OTelOption{Disabled: true},
		})
		v1 := New(HyperOption{Group: "/v1", OpenAPI: &OpenAPIOption{Disabled: true}})
		v1.Get("/boom", func(c *Context) {
			panic("no-logger-boom")
		})
		root.Mount(v1)

		res := NewHyperTest(root).Test(httptest.NewRequest(http.MethodGet, "/v1/boom", nil))
		if res.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500, got %d", res.Code)
		}
		mu.Lock()
		logged := buf.String()
		mu.Unlock()
		if count := strings.Count(logged, "panic recovered"); count != 1 {
			t.Fatalf("expected 1 panic recovered log, got %d (%q)", count, logged)
		}
	})
}

func TestOTelLocalNoopMetricsAndExportLateRoute(t *testing.T) {
	t.Run("local mode keeps Telemetry.MeterProvider non-nil while disabling otelhttp metrics", func(t *testing.T) {
		clearOTelEnv(t)
		server := New(HyperOption{
			OpenAPI: &OpenAPIOption{Disabled: true},
			OTel: &OTelOption{
				ServiceName: "local-noop-metrics",
				LogHandler:  slog.NewTextHandler(io.Discard, nil),
			},
		})
		defer server.Shutdown(context.Background())

		tel := server.Telemetry()
		if tel == nil || tel.MeterProvider == nil {
			t.Fatal("expected Telemetry.MeterProvider to remain non-nil *sdkmetric.MeterProvider")
		}
		if server.otelMetrics {
			t.Fatal("expected server.otelMetrics=false in local mode without metricsEndpoint")
		}

		v1 := New(HyperOption{Group: "/v1", OpenAPI: &OpenAPIOption{Disabled: true}})
		v1.Get("/hello/{name}", func(c *Context) {
			_, _ = c.Text([]byte("hi " + c.PathValue("name")))
		})
		server.Mount(v1)

		res := NewHyperTest(server).Test(httptest.NewRequest(http.MethodGet, "/v1/hello/alice", nil))
		if res.Code != http.StatusOK || res.Body.String() != "hi alice" {
			t.Fatalf("unexpected response: %d %q", res.Code, res.Body.String())
		}
	})

	t.Run("export mode records flattened and late-registered routes in traces and metrics", func(t *testing.T) {
		clearOTelEnv(t)
		var mu sync.Mutex
		var tracePayloads, metricPayloads [][]byte
		collector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			mu.Lock()
			switch r.URL.Path {
			case "/v1/traces":
				tracePayloads = append(tracePayloads, body)
			case "/v1/metrics":
				metricPayloads = append(metricPayloads, body)
			}
			mu.Unlock()
			w.WriteHeader(http.StatusOK)
		}))
		defer collector.Close()

		server := New(HyperOption{
			OpenAPI: &OpenAPIOption{Disabled: true},
			OTel: &OTelOption{
				ServiceName:    "export-late-route",
				Endpoint:       collector.URL,
				MetricInterval: 50 * time.Millisecond,
				LogHandler:     slog.NewTextHandler(io.Discard, nil),
			},
		})
		if !server.otelMetrics {
			t.Fatal("expected server.otelMetrics=true when metrics endpoint is configured")
		}

		v1 := New(HyperOption{Group: "/v1", OpenAPI: &OpenAPIOption{Disabled: true}})
		server.Mount(v1)
		v1.Get("/late/{id}", func(c *Context) {
			_, _ = c.Text([]byte(c.PathValue("id")))
		})

		res := NewHyperTest(server).Test(httptest.NewRequest(http.MethodGet, "/v1/late/123", nil))
		if res.Code != http.StatusOK || res.Body.String() != "123" {
			t.Fatalf("unexpected response: %d %q", res.Code, res.Body.String())
		}

		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := server.Shutdown(ctx); err != nil {
			t.Fatalf("shutdown failed: %v", err)
		}

		mu.Lock()
		tracesRaw := append([][]byte(nil), tracePayloads...)
		metricsRaw := append([][]byte(nil), metricPayloads...)
		mu.Unlock()

		foundTrace := false
		for _, raw := range tracesRaw {
			var req collectortracepb.ExportTraceServiceRequest
			if err := proto.Unmarshal(raw, &req); err != nil {
				t.Fatal(err)
			}
			for _, rs := range req.GetResourceSpans() {
				for _, ss := range rs.GetScopeSpans() {
					for _, sp := range ss.GetSpans() {
						if sp.GetName() == "GET /v1/late/{id}" {
							if route, ok := findStringAttr(sp.GetAttributes(), "http.route"); ok && route == "/v1/late/{id}" {
								foundTrace = true
							}
						}
					}
				}
			}
		}
		if !foundTrace {
			t.Fatal("expected trace span 'GET /v1/late/{id}' with http.route=/v1/late/{id}")
		}

		metricRoutes := make(map[string]struct{})
		for _, raw := range metricsRaw {
			var req collectormetricpb.ExportMetricsServiceRequest
			if err := proto.Unmarshal(raw, &req); err != nil {
				t.Fatal(err)
			}
			collectMetricRoutes(&req, metricRoutes)
		}
		if _, ok := metricRoutes["/v1/late/{id}"]; !ok {
			t.Fatalf("expected /v1/late/{id} in exported metric routes, got %v", metricRoutes)
		}
	})
}
