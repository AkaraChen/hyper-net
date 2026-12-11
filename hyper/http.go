package hyper

import "net/http"

func HTTPHandlerIntoHyper(handler http.Handler) handlerFunc {
	fn := func(c *Context) {
		if c.Context != nil && c.Context != c.Req.Context() {
			c.Req = c.Req.WithContext(c.Context)
		}
		handler.ServeHTTP(c.Writer, c.Req)
	}
	return fn
}
