package hyper

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

type Logger struct{}

func (l Logger) Handler(handler handlerFunc) handlerFunc {
	return func(c *Context) {
		start := time.Now()
		rw := wrapResponseWriter(c.Writer)
		c.Writer = rw
		if c.Header != nil {
			c.Header.res = rw
		}
		if c.Body != nil {
			c.Body.res = rw
		}

		logCtx := contextOrBackground(c)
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
			if rec := recover(); rec != nil {
				slog.ErrorContext(
					logCtx,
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
			slog.InfoContext(
				logCtx,
				"http request",
				slog.String("method", reqMethod),
				slog.String("path", reqPath),
				slog.Int("status", rw.status),
				slog.Duration("duration", time.Since(start)),
				slog.String("host", reqHost),
			)
		}()

		handler(c)
	}
}

type EnvironmentContext struct{}

func NewEnvironmentContextMiddleware(env string) MiddlewareFunc {
	return func(handler handlerFunc) handlerFunc {
		return func(c *Context) {
			base := contextOrBackground(c)
			c.Context = context.WithValue(base, "environment", env)
			handler(c)
		}
	}
}

func contextOrBackground(c *Context) context.Context {
	if c == nil || c.Context == nil {
		return context.Background()
	}
	return c
}
