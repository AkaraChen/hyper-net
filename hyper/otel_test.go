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
	"sync/atomic"
	"testing"
	"time"

	collectorpblog "go.opentelemetry.io/proto/otlp/collector/logs/v1"
	"google.golang.org/protobuf/proto"
)

func clearOTelEnv(t *testing.T) {
	t.Helper()
	for _, key := range []string{
		"OTEL_SDK_DISABLED",
		"OTEL_LOGS_EXPORTER",
		"OTEL_EXPORTER_OTLP_ENDPOINT",
		"OTEL_EXPORTER_OTLP_LOGS_ENDPOINT",
		"OTEL_EXPORTER_OTLP_PROTOCOL",
		"OTEL_EXPORTER_OTLP_LOGS_PROTOCOL",
		"OTEL_EXPORTER_OTLP_COMPRESSION",
		"OTEL_EXPORTER_OTLP_LOGS_COMPRESSION",
		"OTEL_SERVICE_NAME",
		"OTEL_RESOURCE_ATTRIBUTES",
	} {
		t.Setenv(key, "")
	}
}

func newTestSlogBuffer(t *testing.T) (*bytes.Buffer, *sync.Mutex) {
	t.Helper()
	prev := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(prev)
	})
	var buf bytes.Buffer
	var mu sync.Mutex
	slog.SetDefault(slog.New(slog.NewTextHandler(&syncWriter{mu: &mu, w: &buf}, nil)))
	return &buf, &mu
}

func TestOTelLoggingDisabledByDefault(t *testing.T) {
	clearOTelEnv(t)
	buf, mu := newTestSlogBuffer(t)

	server := New(HyperOption{
		Middlewares: []Middleware{Logger{}},
	})
	defer server.Shutdown(context.Background())

	if server.loggerProvider != nil {
		t.Fatalf("expected loggerProvider to be nil when no OTel env vars are set")
	}

	server.Get("/local", func(c *Context) {
		slog.InfoContext(c, "local log entry")
		c.Text([]byte("ok"))
	})

	res := NewHyperTest(server).Test(httptest.NewRequest(http.MethodGet, "/local", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.Code)
	}

	mu.Lock()
	out := buf.String()
	mu.Unlock()
	if !strings.Contains(out, "local log entry") || !strings.Contains(out, "http request") {
		t.Fatalf("expected local slog output, got %q", out)
	}
}

func TestOTelLoggingDisabledViaEnvFlags(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T)
	}{
		{
			name: "OTEL_SDK_DISABLED=true",
			setup: func(t *testing.T) {
				t.Setenv("OTEL_SDK_DISABLED", "true")
			},
		},
		{
			name: "OTEL_LOGS_EXPORTER=none",
			setup: func(t *testing.T) {
				t.Setenv("OTEL_LOGS_EXPORTER", "none")
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			clearOTelEnv(t)
			buf, mu := newTestSlogBuffer(t)

			var reqCount atomic.Int64
			receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				reqCount.Add(1)
				w.WriteHeader(http.StatusOK)
			}))
			defer receiver.Close()

			t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", receiver.URL)
			t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
			tc.setup(t)

			server := New(HyperOption{
				Middlewares: []Middleware{Logger{}},
			})
			defer server.Shutdown(context.Background())

			if server.loggerProvider != nil {
				t.Fatalf("expected loggerProvider nil when disabled")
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

func TestOTelLoggingOTLPExportAndShutdown(t *testing.T) {
	clearOTelEnv(t)
	buf, mu := newTestSlogBuffer(t)

	var recvMu sync.Mutex
	var payloads [][]byte
	receiver := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/logs" {
			data, err := io.ReadAll(r.Body)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			recvMu.Lock()
			payloads = append(payloads, data)
			recvMu.Unlock()
			w.WriteHeader(http.StatusOK)
			return
		}
		http.NotFound(w, r)
	}))
	defer receiver.Close()

	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", receiver.URL)
	t.Setenv("OTEL_EXPORTER_OTLP_PROTOCOL", "http/protobuf")
	t.Setenv("OTEL_SERVICE_NAME", "hyper-net-test")

	server := New(HyperOption{
		Middlewares: []Middleware{Logger{}},
	})
	if server.loggerProvider == nil {
		t.Fatalf("expected OTel loggerProvider to be initialized")
	}

	server.Get("/traceable", func(c *Context) {
		slog.InfoContext(c, "custom business log", slog.String("user", "alice"))
		c.Text([]byte("done"))
	})

	res := NewHyperTest(server).Test(httptest.NewRequest(http.MethodGet, "/traceable", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.Code)
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := server.Shutdown(ctx); err != nil {
		t.Fatalf("shutdown failed: %v", err)
	}
	// Shutdown must be idempotent.
	if err := server.Shutdown(ctx); err != nil {
		t.Fatalf("second shutdown failed: %v", err)
	}

	recvMu.Lock()
	received := append([][]byte(nil), payloads...)
	recvMu.Unlock()
	if len(received) == 0 {
		t.Fatalf("expected at least one POST /v1/logs payload after Shutdown")
	}

	var foundBusinessLog bool
	var foundHTTPLog bool
	var foundServiceName bool
	for _, raw := range received {
		if len(raw) == 0 {
			t.Fatalf("received empty OTLP logs payload")
		}
		var req collectorpblog.ExportLogsServiceRequest
		if err := proto.Unmarshal(raw, &req); err != nil {
			t.Fatalf("failed to unmarshal OTLP ExportLogsServiceRequest: %v", err)
		}
		for _, rl := range req.GetResourceLogs() {
			for _, attr := range rl.GetResource().GetAttributes() {
				if attr.GetKey() == "service.name" && attr.GetValue().GetStringValue() == "hyper-net-test" {
					foundServiceName = true
				}
			}
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					body := lr.GetBody().GetStringValue()
					if body == "custom business log" {
						foundBusinessLog = true
					}
					if body == "http request" {
						foundHTTPLog = true
					}
				}
			}
		}
	}

	if !foundServiceName {
		t.Fatalf("expected resource attribute service.name=hyper-net-test in OTLP payload")
	}
	if !foundBusinessLog {
		t.Fatalf("expected 'custom business log' in OTLP payload")
	}
	if !foundHTTPLog {
		t.Fatalf("expected 'http request' from hyper.Logger in OTLP payload")
	}

	mu.Lock()
	localOut := buf.String()
	mu.Unlock()
	if !strings.Contains(localOut, "custom business log") || !strings.Contains(localOut, "http request") {
		t.Fatalf("expected local slog output alongside OTel export, got %q", localOut)
	}
}
