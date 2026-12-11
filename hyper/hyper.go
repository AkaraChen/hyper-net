package hyper

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/ory/graceful"
	sdklog "go.opentelemetry.io/otel/sdk/log"
)

type handlerFunc func(*Context)

func init() {
	if err := checkGoVersion(runtime.Version()); err != nil {
		panic(err.Error())
	}
}

func checkGoVersion(version string) error {
	if strings.HasPrefix(version, "devel") {
		return nil
	}
	trimmed := strings.TrimPrefix(version, "go")
	parts := strings.Split(trimmed, ".")
	if len(parts) < 2 {
		return fmt.Errorf("hyper-net only support golang version >= 1.22 (got %q)", version)
	}
	major, okMajor := parseLeadingInt(parts[0])
	minor, okMinor := parseLeadingInt(parts[1])
	if !okMajor || !okMinor || major < 1 || (major == 1 && minor < 22) {
		return fmt.Errorf("hyper-net only support golang version >= 1.22 (got %q)", version)
	}
	return nil
}

func parseLeadingInt(s string) (int, bool) {
	end := 0
	for end < len(s) && s[end] >= '0' && s[end] <= '9' {
		end++
	}
	if end == 0 {
		return 0, false
	}
	v, err := strconv.Atoi(s[:end])
	if err != nil {
		return 0, false
	}
	return v, true
}

func normalizeGroup(group string) string {
	g := strings.TrimSpace(group)
	if g == "" || g == "/" {
		return ""
	}
	return "/" + strings.Trim(g, "/")
}

type Hyper struct {
	Group       string
	Mux         *http.ServeMux
	middlewares []Middleware
	handler     handlerFunc

	parent   *Hyper
	children []*Hyper

	api                huma.API
	openAPIDocsPath    string
	openAPIPath        string
	openAPISchemasPath string
	classicRoutes      []classicRoute

	loggerProvider *sdklog.LoggerProvider
	otelLogger     *slog.Logger
	prevSlog       *slog.Logger
	shutdownOnce   sync.Once
}

type HyperOption struct {
	Group       string
	Middlewares []Middleware
	OpenAPI     *OpenAPIOption
}

func New(opts HyperOption) *Hyper {
	h := &Hyper{
		Group:       normalizeGroup(opts.Group),
		Mux:         http.NewServeMux(),
		middlewares: append([]Middleware(nil), opts.Middlewares...),
	}

	dispatch := func(c *Context) {
		if c.Context != nil && c.Req != nil && c.Context != c.Req.Context() {
			c.Req = c.Req.WithContext(c.Context)
		}
		h.Mux.ServeHTTP(c.Writer, c.Req)
	}
	h.handler = ApplyMiddlewares(dispatch, h.middlewares...)

	h.initOpenAPI(opts.OpenAPI)
	if h.Group == "" {
		h.initOTelLogging(context.Background())
	}

	return h
}

func (h *Hyper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rw := wrapResponseWriter(w)
	if h.handler == nil {
		h.Mux.ServeHTTP(rw, r)
		return
	}

	c := NewContext(rw, r)
	defer func() {
		if rec := recover(); rec != nil {
			reqMethod := ""
			reqPath := ""
			reqHost := ""
			if r != nil {
				reqMethod = r.Method
				reqHost = r.Host
				if r.URL != nil {
					reqPath = r.URL.Path
				}
			}
			slog.ErrorContext(
				contextOrBackground(c),
				"panic recovered",
				slog.Any("panic", rec),
				slog.String("method", reqMethod),
				slog.String("path", reqPath),
				slog.String("host", reqHost),
			)
			if !rw.written {
				http.Error(rw, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
			}
		}
	}()

	h.handler(c)
}

func (h *Hyper) Mount(sub *Hyper) {
	if sub == nil {
		return
	}
	sub.parent = h
	h.children = append(h.children, sub)

	pattern := fmt.Sprintf("%s%s/", h.Group, sub.Group)
	var target http.Handler = sub
	if h.Group != "" {
		target = http.StripPrefix(h.Group, sub)
	}
	for _, method := range methods {
		h.Mux.Handle(fmt.Sprintf("%s %s", method, pattern), target)
	}

	h.syncMountedOpenAPI(sub)
}

func (h *Hyper) Shutdown(ctx context.Context) error {
	var shutdownErr error
	h.shutdownOnce.Do(func() {
		shutdownErr = h.shutdownOTelLogging(ctx)
	})
	return shutdownErr
}

func (h *Hyper) Start(addr string) {
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := h.Shutdown(ctx); err != nil {
			slog.Error("main: Failed to shutdown telemetry", slog.Any("error", err))
		}
	}()

	server := graceful.WithDefaults(&http.Server{
		Addr:    addr,
		Handler: h,
	})
	if err := graceful.Graceful(server.ListenAndServe, func(ctx context.Context) error {
		if err := server.Shutdown(ctx); err != nil {
			return err
		}
		flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return h.Shutdown(flushCtx)
	}); err != nil {
		slog.Error("main: Failed to gracefully shutdown", slog.Any("error", err))
		os.Exit(1)
	}
	slog.Info("main: Server was shutdown gracefully")
}
