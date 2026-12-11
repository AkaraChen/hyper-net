package hyper

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	semconv "go.opentelemetry.io/otel/semconv/v1.39.0"
	"go.opentelemetry.io/otel/trace"
)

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
	Group         string
	Mux           *http.ServeMux
	middlewares   []Middleware
	handler       HandlerFunc
	httpHandler   http.Handler
	mountPatterns map[string]struct{}

	parent   *Hyper
	children []*Hyper

	api                huma.API
	openAPIDocsPath    string
	openAPIPath        string
	openAPISchemasPath string
	classicRoutes      []classicRoute

	telemetry    *Telemetry
	otelLogger   *slog.Logger
	prevSlog     *slog.Logger
	otelMetrics  bool
	shutdownOnce sync.Once
}

type HyperOption struct {
	Group       string
	Middlewares []Middleware
	OpenAPI     *OpenAPIOption
	OTel        *OTelOption
}

func New(opts HyperOption) *Hyper {
	h := &Hyper{
		Group:       normalizeGroup(opts.Group),
		Mux:         http.NewServeMux(),
		middlewares: append([]Middleware(nil), opts.Middlewares...),
	}

	dispatch := func(c *Context) {
		if c.Context != nil && c.Req != nil && c.Context != c.Req.Context() {
			needReqSync := true
			if c.envActive && c.Context == &c.envCtx {
				if matched, _ := h.Mux.Handler(c.Req); matched != nil {
					if _, isHyper := matched.(hyperMuxHandler); isHyper {
						needReqSync = false
					}
				}
			}
			if needReqSync {
				c.Req = c.Req.WithContext(c.Context)
			}
		}
		req := c.Req
		w := c.Writer
		if rw, ok := w.(*responseWriter); ok && !rw.trackRoute {
			h.Mux.ServeHTTP(w, req)
			return
		}
		defer func() {
			if req != nil && req.Pattern != "" {
				if route := h.routeFromPattern(req.Pattern); route != "" {
					setRouteOnResponseWriters(w, route)
				}
			}
		}()
		h.Mux.ServeHTTP(w, req)
	}
	h.handler = ApplyMiddlewares(dispatch, h.middlewares...)

	h.initOpenAPI(opts.OpenAPI)
	if h.Group == "" {
		h.initOTel(context.Background(), opts.OTel, opts.OpenAPI)
	}

	return h
}

// Telemetry returns the root server's OpenTelemetry providers and logger, or nil when disabled.
func (h *Hyper) Telemetry() *Telemetry {
	if h == nil {
		return nil
	}
	return h.root().telemetry
}

// Logger returns the server's *slog.Logger, falling back to slog.Default() when OTel is disabled.
func (h *Hyper) Logger() *slog.Logger {
	if h != nil {
		if root := h.root(); root != nil && root.otelLogger != nil {
			return root.otelLogger
		}
	}
	return slog.Default()
}

func (h *Hyper) routeFromPattern(pattern string) string {
	idx := strings.IndexByte(pattern, '/')
	if idx < 0 {
		return ""
	}
	pathPart := pattern[idx:]
	if _, isMount := h.mountPatterns[pathPart]; isMount {
		return ""
	}
	pathPart = strings.TrimSuffix(pathPart, "{$}")
	if pathPart == "" {
		pathPart = "/"
	}
	if h.parent != nil {
		if prefix := h.parent.fullGroupPrefix(); prefix != "" {
			return joinPath(prefix, pathPart)
		}
	}
	return pathPart
}

func (h *Hyper) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if h.httpHandler != nil {
		h.httpHandler.ServeHTTP(w, r)
		return
	}
	h.serveCore(w, r)
}

func (h *Hyper) serveCore(w http.ResponseWriter, r *http.Request) {
	rw, ok := w.(*responseWriter)
	if !ok {
		rw = findResponseWriter(w)
	}
	if rw == nil {
		rw = acquireResponseWriter(w)
		if h.handler == nil {
			defer releaseResponseWriter(rw)
			h.Mux.ServeHTTP(rw, r)
			return
		}
		rw.trackRoute = h.httpHandler != nil
		rw.recoverActive = true
		c := &rw.inlineCtx
		c.reset(rw, r)
		rw.ctx = c
		defer func() {
			rw.recoverActive = false
			if rec := recover(); rec != nil {
				logPanicRecovered(h.Logger(), contextOrBackground(c), rec, r)
				if !rw.written {
					http.Error(rw, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				}
			}
			if h.httpHandler != nil && r != nil {
				if rw.route != "" {
					if len(r.Pattern) != len(r.Method)+1+len(rw.route) ||
						r.Pattern[len(r.Method)] != ' ' ||
						!strings.HasPrefix(r.Pattern, r.Method) ||
						!strings.HasSuffix(r.Pattern, rw.route) {
						r.Pattern = rw.route
					}
					span := trace.SpanFromContext(r.Context())
					if span.IsRecording() {
						attr := semconv.HTTPRoute(rw.route)
						span.SetAttributes(attr)
						if h.otelMetrics {
							if labeler, ok := otelhttp.LabelerFromContext(r.Context()); ok {
								labeler.Add(attr)
							}
						}
					} else if h.otelMetrics {
						if labeler, ok := otelhttp.LabelerFromContext(r.Context()); ok {
							labeler.Add(semconv.HTTPRoute(rw.route))
						}
					}
				} else {
					r.Pattern = ""
				}
			}
			c.clear()
			releaseResponseWriter(rw)
		}()
		h.handler(c)
		return
	}

	if h.handler == nil {
		h.Mux.ServeHTTP(rw, r)
		return
	}
	if h.httpHandler != nil {
		rw.trackRoute = true
	}

	var c *Context
	if rw.ctx != nil {
		c = rw.ctx
		prevWriter := c.Writer
		prevReq := c.Req
		prevCtx := c.Context
		c.syncWriter(rw)
		c.syncRequest(r)
		defer func() {
			c.syncWriter(prevWriter)
			if prevReq != nil {
				c.syncRequest(prevReq)
			}
			c.Context = prevCtx
		}()
	} else {
		c = &rw.inlineCtx
		c.reset(rw, r)
		rw.ctx = c
		defer func() {
			rw.ctx = nil
			c.clear()
		}()
	}

	if !rw.recoverActive {
		rw.recoverActive = true
		defer func() {
			rw.recoverActive = false
			if rec := recover(); rec != nil {
				logPanicRecovered(h.Logger(), contextOrBackground(c), rec, r)
				if !rw.written {
					http.Error(rw, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				}
			}
		}()
	}

	h.handler(c)
}

func (h *Hyper) Mount(sub *Hyper) {
	if sub == nil {
		return
	}
	sub.parent = h
	h.children = append(h.children, sub)

	pattern := fmt.Sprintf("%s%s/", h.Group, sub.Group)
	if h.mountPatterns == nil {
		h.mountPatterns = make(map[string]struct{})
	}
	h.mountPatterns[pattern] = struct{}{}

	var target http.Handler = http.HandlerFunc(sub.serveCore)
	if h.Group != "" {
		target = http.StripPrefix(h.Group, target)
	}
	for _, method := range methods {
		if method == http.MethodHead {
			// In net/http.ServeMux, "GET <pattern>" already matches HEAD requests;
			// registering a separate "HEAD <pattern>" would conflict with flattened
			// "GET <subroute>" patterns (which match both GET and HEAD).
			continue
		}
		h.Mux.Handle(fmt.Sprintf("%s %s", method, pattern), target)
	}

	h.flattenSubtreeRoutes(sub)
	h.syncMountedOpenAPI(sub)
}

func (h *Hyper) Shutdown(ctx context.Context) error {
	var shutdownErr error
	h.shutdownOnce.Do(func() {
		shutdownErr = h.shutdownOTel(ctx)
	})
	return shutdownErr
}

// StartContext starts the HTTP server on addr and blocks until ctx is canceled
// or SIGINT/SIGTERM is received, then gracefully shuts down the server and telemetry.
func (h *Hyper) StartContext(ctx context.Context, addr string) error {
	if ctx == nil {
		ctx = context.Background()
	}
	sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	server := &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	errCh := make(chan error, 1)
	go func() {
		if err := server.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	var serveErr error
	var shutdownErr error
	select {
	case serveErr = <-errCh:
	case <-sigCtx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		shutdownErr = server.Shutdown(shutdownCtx)
		cancel()
		serveErr = <-errCh
	}

	flushCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	otelErr := h.Shutdown(flushCtx)
	cancel()

	return errors.Join(serveErr, shutdownErr, otelErr)
}

// Start runs StartContext(context.Background(), addr) and exits with status 1 on error.
func (h *Hyper) Start(addr string) {
	if err := h.StartContext(context.Background(), addr); err != nil {
		h.Logger().Error("main: Failed to gracefully shutdown", slog.Any("error", err))
		os.Exit(1)
	}
	h.Logger().Info("main: Server was shutdown gracefully")
}
