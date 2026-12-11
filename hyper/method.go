package hyper

import (
	"fmt"
	"log/slog"
	"net/http"
	"strings"
)

func (h *Hyper) handleMethod(method, path string, handler handlerFunc, middlewares ...Middleware) {
	fullPath := joinPath(h.Group, path)
	pattern := fmt.Sprintf("%s %s", method, fullPath)

	// Copy and pre-assemble route-level middlewares at registration time to prevent
	// slice aliasing data races and per-request chain allocations.
	routeMiddlewares := append([]Middleware(nil), middlewares...)
	finalHandler := ApplyMiddlewares(handler, routeMiddlewares...)

	h.Mux.HandleFunc(pattern, func(w http.ResponseWriter, r *http.Request) {
		rw := wrapResponseWriter(w)
		c := NewContext(rw, r)
		defer func() {
			if rec := recover(); rec != nil {
				reqPath := ""
				if r.URL != nil {
					reqPath = r.URL.Path
				}
				slog.ErrorContext(
					contextOrBackground(c),
					"panic recovered",
					slog.Any("panic", rec),
					slog.String("method", r.Method),
					slog.String("path", reqPath),
					slog.String("host", r.Host),
				)
				if !rw.written {
					http.Error(rw, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
				}
			}
		}()
		finalHandler(c)
	})

	h.recordClassicRoute(method, path)
}

func joinPath(prefix, routePath string) string {
	switch {
	case prefix == "" && routePath == "":
		return "/"
	case prefix == "":
		if strings.HasPrefix(routePath, "/") {
			return routePath
		}
		return "/" + routePath
	case routePath == "":
		return prefix
	case strings.HasPrefix(routePath, "/"):
		return prefix + routePath
	default:
		return prefix + "/" + routePath
	}
}

func (h *Hyper) Get(path string, handler handlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodGet, path, handler, middlewares...)
}

func (h *Hyper) Post(path string, handler handlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodPost, path, handler, middlewares...)
}

func (h *Hyper) Put(path string, handler handlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodPut, path, handler, middlewares...)
}

func (h *Hyper) Delete(path string, handler handlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodDelete, path, handler, middlewares...)
}

func (h *Hyper) Patch(path string, handler handlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodPatch, path, handler, middlewares...)
}

func (h *Hyper) Head(path string, handler handlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodHead, path, handler, middlewares...)
}

func (h *Hyper) Options(path string, handler handlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodOptions, path, handler, middlewares...)
}

func (h *Hyper) Trace(path string, handler handlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodTrace, path, handler, middlewares...)
}

func (h *Hyper) Connect(path string, handler handlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodConnect, path, handler, middlewares...)
}

var methods = []string{
	http.MethodGet,
	http.MethodPost,
	http.MethodPut,
	http.MethodDelete,
	http.MethodPatch,
	http.MethodHead,
	http.MethodOptions,
	http.MethodTrace,
	http.MethodConnect,
}

func (h *Hyper) All(path string, handler handlerFunc, middlewares ...Middleware) {
	for _, method := range methods {
		h.handleMethod(method, path, handler, middlewares...)
	}
}
