package hyper

import "net/http"

// HTTPHandlerIntoHyper adapts a standard http.Handler into a Hyper HandlerFunc.
func HTTPHandlerIntoHyper(handler http.Handler) HandlerFunc {
	fn := func(c *Context) {
		if c.Context != nil && c.Req != nil && c.Context != c.Req.Context() {
			c.Req = c.Req.WithContext(c.Context)
		}
		handler.ServeHTTP(c.Writer, c.Req)
	}
	return fn
}
