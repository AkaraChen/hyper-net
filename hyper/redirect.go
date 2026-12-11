package hyper

import "net/http"

func (c *Context) Redirect(url string, permanent bool) {
	c.Writer.Header().Set(HeaderLocation, url)
	if permanent {
		c.Status(http.StatusMovedPermanently)
	} else {
		c.Status(http.StatusFound)
	}
}
