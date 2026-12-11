package hyper

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
)

type discardResponseWriter struct {
	header http.Header
	status int
}

func newDiscardResponseWriter() *discardResponseWriter {
	return &discardResponseWriter{header: make(http.Header)}
}

func (w *discardResponseWriter) Header() http.Header         { return w.header }
func (w *discardResponseWriter) Write(p []byte) (int, error) { return len(p), nil }
func (w *discardResponseWriter) WriteHeader(code int)        { w.status = code }

func BenchmarkServeClassicRoute_NoOTel(b *testing.B) {
	server := New(HyperOption{
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel:    &OTelOption{Disabled: true},
	})
	payload := []byte("ok")
	server.Get("/ping", func(c *Context) {
		_, _ = c.Text(payload)
	})

	req := httptest.NewRequest(http.MethodGet, "/ping", nil)
	rw := newDiscardResponseWriter()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		server.ServeHTTP(rw, req)
	}
}

func BenchmarkServeClassicRoute_UnusedQueryAndCookies(b *testing.B) {
	server := New(HyperOption{
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel:    &OTelOption{Disabled: true},
	})
	payload := []byte("ok")
	server.Get("/items/{id}", func(c *Context) {
		_ = c.PathValue("id")
		_, _ = c.Text(payload)
	})

	req := httptest.NewRequest(http.MethodGet, "/items/42?filter=active&sort=desc&limit=50", nil)
	req.Header.Set("Cookie", "session=xyz123; theme=dark; locale=en_US")
	rw := newDiscardResponseWriter()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		server.ServeHTTP(rw, req)
	}
}

func BenchmarkServeClassicRoute_WithLogger(b *testing.B) {
	discardLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	server := New(HyperOption{
		Middlewares: []Middleware{
			NewLogger(discardLogger),
			NewEnvironmentContextMiddleware("bench"),
		},
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel:    &OTelOption{Disabled: true},
	})
	payload := []byte("ok")
	server.Get("/bench", func(c *Context) {
		_ = EnvironmentFromContext(c)
		_, _ = c.Text(payload)
	})

	req := httptest.NewRequest(http.MethodGet, "/bench", nil)
	rw := newDiscardResponseWriter()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		server.ServeHTTP(rw, req)
	}
}

func BenchmarkServeMountedRoute_WithOTelLocal(b *testing.B) {
	discardHandler := slog.NewTextHandler(io.Discard, nil)
	server := New(HyperOption{
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel: &OTelOption{
			ServiceName: "bench-service",
			LogHandler:  discardHandler,
		},
	})
	defer server.Shutdown(context.Background())

	v1 := New(HyperOption{Group: "/v1"})
	payload := []byte("ok")
	v1.Get("/hello/{name}", func(c *Context) {
		_, _ = c.Text(payload)
	})
	server.Mount(v1)

	req := httptest.NewRequest(http.MethodGet, "/v1/hello/alice", nil)
	rw := newDiscardResponseWriter()

	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		server.ServeHTTP(rw, req)
	}
	b.StopTimer()
}
