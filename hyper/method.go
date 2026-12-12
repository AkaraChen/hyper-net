package hyper

import (
	"fmt"
	"net/http"
	"strings"
)

func (h *Hyper) handleMethod(method, path string, handler HandlerFunc, middlewares ...Middleware) {
	// Copy and pre-assemble route-level middlewares at registration time to prevent
	// slice aliasing data races and per-request chain allocations.
	routeMiddlewares := append([]Middleware(nil), middlewares...)
	finalHandler := ApplyMiddlewares(handler, routeMiddlewares...)

	fullPath := joinPath(h.Group, path)
	h.registerMuxRoute(method, fullPath, finalHandler)

	route := classicRoute{
		method:       method,
		path:         path,
		finalHandler: finalHandler,
	}
	h.recordClassicRoute(route)
	h.propagateRouteToAncestors(route)
}

type hyperMuxHandler func(http.ResponseWriter, *http.Request)

func (f hyperMuxHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f(w, r)
}

func (h *Hyper) registerMuxRoute(method, fullPath string, finalHandler HandlerFunc) {
	pattern := fmt.Sprintf("%s %s", method, fullPath)

	h.Mux.Handle(pattern, hyperMuxHandler(func(w http.ResponseWriter, r *http.Request) {
		rw, ok := w.(*responseWriter)
		if !ok {
			rw = findResponseWriter(w)
		}
		if rw != nil && rw.ctx != nil && rw.recoverActive {
			c := rw.ctx
			if c.Writer == w && c.Req == r {
				finalHandler(c)
				return
			}
			prevWriter := c.Writer
			prevReq := c.Req
			prevCtx := c.Context
			c.syncWriter(w)
			c.syncRequest(r)
			defer func() {
				c.syncWriter(prevWriter)
				if prevReq != nil {
					c.syncRequest(prevReq)
				}
				c.Context = prevCtx
			}()
			finalHandler(c)
			return
		}

		ownRW := false
		if rw == nil {
			rw = acquireResponseWriter(w)
			ownRW = true
		}
		c := &rw.inlineCtx
		c.reset(rw, r)
		rw.ctx = c
		needRecover := !rw.recoverActive
		if needRecover {
			rw.recoverActive = true
		}
		defer func() {
			if needRecover {
				rw.recoverActive = false
				if rec := recover(); rec != nil {
					logPanicRecovered(h.Logger(), contextOrBackground(c), rec, r)
					if !rw.written {
						http.Error(rw, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
					}
				}
			}
			rw.ctx = nil
			c.clear()
			if ownRW {
				releaseResponseWriter(rw)
			}
		}()
		finalHandler(c)
	}))
}

func (h *Hyper) propagateRouteToAncestors(route classicRoute) {
	if h.parent == nil {
		return
	}
	relPath := joinPath(h.Group, route.path)
	wrapped := ApplyMiddlewares(route.finalHandler, h.middlewares...)

	for ancestor := h.parent; ancestor != nil; ancestor = ancestor.parent {
		flatPath := joinPath(ancestor.Group, relPath)
		if !strings.HasSuffix(flatPath, "/") {
			ancestor.registerMuxRoute(route.method, flatPath, wrapped)
		}
		relPath = flatPath
		wrapped = ApplyMiddlewares(wrapped, ancestor.middlewares...)
	}
}

func (h *Hyper) flattenSubtreeRoutes(sub *Hyper) {
	if sub == nil {
		return
	}
	h.flattenNodeRoutes(sub, "", nil)
}

func (h *Hyper) flattenNodeRoutes(node *Hyper, prefixBelowH string, mwsBelowH []Middleware) {
	nodePrefix := prefixBelowH
	if node.Group != "" {
		nodePrefix = joinPath(prefixBelowH, node.Group)
	}
	nodeMws := make([]Middleware, 0, len(mwsBelowH)+len(node.middlewares))
	nodeMws = append(nodeMws, mwsBelowH...)
	nodeMws = append(nodeMws, node.middlewares...)

	for _, route := range node.classicRoutes {
		relPath := joinPath(nodePrefix, route.path)
		wrapped := ApplyMiddlewares(route.finalHandler, nodeMws...)
		for ancestor := h; ancestor != nil; ancestor = ancestor.parent {
			flatPath := joinPath(ancestor.Group, relPath)
			if !strings.HasSuffix(flatPath, "/") {
				ancestor.registerMuxRoute(route.method, flatPath, wrapped)
			}
			relPath = flatPath
			wrapped = ApplyMiddlewares(wrapped, ancestor.middlewares...)
		}
	}

	for _, child := range node.children {
		h.flattenNodeRoutes(child, nodePrefix, nodeMws)
	}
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

func (h *Hyper) Get(path string, handler HandlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodGet, path, handler, middlewares...)
}

func (h *Hyper) Post(path string, handler HandlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodPost, path, handler, middlewares...)
}

func (h *Hyper) Put(path string, handler HandlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodPut, path, handler, middlewares...)
}

func (h *Hyper) Delete(path string, handler HandlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodDelete, path, handler, middlewares...)
}

func (h *Hyper) Patch(path string, handler HandlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodPatch, path, handler, middlewares...)
}

func (h *Hyper) Head(path string, handler HandlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodHead, path, handler, middlewares...)
}

func (h *Hyper) Options(path string, handler HandlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodOptions, path, handler, middlewares...)
}

func (h *Hyper) Trace(path string, handler HandlerFunc, middlewares ...Middleware) {
	h.handleMethod(http.MethodTrace, path, handler, middlewares...)
}

func (h *Hyper) Connect(path string, handler HandlerFunc, middlewares ...Middleware) {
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

func (h *Hyper) All(path string, handler HandlerFunc, middlewares ...Middleware) {
	for _, method := range methods {
		h.handleMethod(method, path, handler, middlewares...)
	}
}
