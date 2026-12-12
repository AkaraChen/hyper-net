package hyper

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// Logger is a Hyper middleware that logs completed requests and recovers panics.
// When Logger is nil, slog.Default() is used at request time.
type Logger struct {
	Logger *slog.Logger
}

// NewLogger creates a Logger middleware bound to the provided *slog.Logger.
func NewLogger(l *slog.Logger) Logger {
	return Logger{Logger: l}
}

func (l Logger) logger() *slog.Logger {
	if l.Logger != nil {
		return l.Logger
	}
	return slog.Default()
}

func (l Logger) Handler(handler HandlerFunc) HandlerFunc {
	return func(c *Context) {
		start := time.Now()
		prevWriter := c.Writer
		var rw *responseWriter
		var ownRW bool
		if directRW, ok := prevWriter.(*responseWriter); ok {
			rw = directRW
		} else {
			rw = acquireResponseWriter(prevWriter)
			ownRW = true
			c.syncWriter(rw)
		}
		rw.trackRoute = true

		initialCtx := contextOrBackground(c)
		reqMethod := ""
		reqPath := ""
		reqHost := ""
		if c.Req != nil {
			reqMethod = c.Req.Method
			reqHost = c.Req.Host
			if c.Req.URL != nil {
				reqPath = c.Req.URL.Path
			}
		}

		defer func() {
			logger := l.logger()
			logCtx := initialCtx
			if c != nil && c.Context != nil {
				logCtx = c.Context
			}
			if logCtx == nil {
				logCtx = context.Background()
			}

			if rec := recover(); rec != nil {
				logPanicAttrs(logger, logCtx, rec, reqMethod, reqPath, reqHost)
				if !rw.written {
					http.Error(rw, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				}
			}

			level := slog.LevelInfo
			if rw.status >= http.StatusInternalServerError {
				level = slog.LevelError
			}

			if rw.route != "" {
				logger.LogAttrs(
					logCtx,
					level,
					"http request",
					slog.String("method", reqMethod),
					slog.String("path", reqPath),
					slog.String("route", rw.route),
					slog.Int("status", rw.status),
					slog.Duration("duration", time.Since(start)),
					slog.String("host", reqHost),
				)
			} else {
				logger.LogAttrs(
					logCtx,
					level,
					"http request",
					slog.String("method", reqMethod),
					slog.String("path", reqPath),
					slog.Int("status", rw.status),
					slog.Duration("duration", time.Since(start)),
					slog.String("host", reqHost),
				)
			}

			if ownRW {
				c.syncWriter(prevWriter)
				releaseResponseWriter(rw)
			}
		}()

		handler(c)
	}
}

type contextKey uint8

const environmentContextKey contextKey = iota + 1

type EnvironmentContext struct{}

// NewEnvironmentContextMiddleware stores env in the request context under a private typed key.
func NewEnvironmentContextMiddleware(env string) MiddlewareFunc {
	var envVal any = env
	return func(handler HandlerFunc) HandlerFunc {
		return func(c *Context) {
			base := contextOrBackground(c)
			if c != nil && !c.envActive {
				c.envCtx.Context = base
				c.envCtx.env = env
				c.envCtx.envVal = envVal
				c.envActive = true
				c.Context = &c.envCtx
			} else if c != nil {
				c.Context = context.WithValue(base, environmentContextKey, envVal)
			}
			handler(c)
		}
	}
}

// EnvironmentFromContext returns the environment string attached by NewEnvironmentContextMiddleware.
func EnvironmentFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	if c, ok := ctx.(*Context); ok && c.envActive && c.Context == &c.envCtx {
		return c.envCtx.env
	}
	env, _ := ctx.Value(environmentContextKey).(string)
	return env
}

func contextOrBackground(c *Context) context.Context {
	if c == nil || c.Context == nil {
		return context.Background()
	}
	return c.Context
}

func logPanicRecovered(logger *slog.Logger, ctx context.Context, rec any, r *http.Request) {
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
	logPanicAttrs(logger, ctx, rec, reqMethod, reqPath, reqHost)
}

func logPanicAttrs(logger *slog.Logger, ctx context.Context, rec any, method, path, host string) {
	if logger == nil {
		logger = slog.Default()
	}
	if ctx == nil {
		ctx = context.Background()
	}
	logger.LogAttrs(
		ctx,
		slog.LevelError,
		"panic recovered",
		slog.Any("panic", rec),
		slog.String("method", method),
		slog.String("path", path),
		slog.String("host", host),
	)
}
