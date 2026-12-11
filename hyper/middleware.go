package hyper

import "net/http"

// HandlerFunc defines the signature for Hyper request handlers and middleware chains.
type HandlerFunc func(*Context)

// Middleware wraps a HandlerFunc with cross-cutting behavior.
type Middleware interface {
	Handler(handler HandlerFunc) HandlerFunc
}

// MiddlewareFunc adapts a plain function to the Middleware interface.
type MiddlewareFunc func(HandlerFunc) HandlerFunc

func (m MiddlewareFunc) Handler(h HandlerFunc) HandlerFunc {
	return m(h)
}

// ApplyMiddlewares composes middlewares around h in onion order (first middleware runs outermost).
func ApplyMiddlewares(h HandlerFunc, middlewares ...Middleware) HandlerFunc {
	for i := len(middlewares) - 1; i >= 0; i-- {
		if middlewares[i] == nil {
			continue
		}
		h = middlewares[i].Handler(h)
	}
	return h
}

// HTTPMiddleware adapts a standard net/http middleware into a Hyper MiddlewareFunc.
func HTTPMiddleware(mw func(http.Handler) http.Handler) MiddlewareFunc {
	if mw == nil {
		return func(next HandlerFunc) HandlerFunc {
			return next
		}
	}
	return func(next HandlerFunc) HandlerFunc {
		wrapped := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if rw := findResponseWriter(w); rw != nil && rw.ctx != nil {
				c := rw.ctx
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
				next(c)
				return
			}
			c := acquireContext(w, r)
			defer releaseContext(c)
			next(c)
		}))

		return func(c *Context) {
			if c.Context != nil && c.Req != nil && c.Context != c.Req.Context() {
				c.Req = c.Req.WithContext(c.Context)
			}
			wrapped.ServeHTTP(c.Writer, c.Req)
		}
	}
}
