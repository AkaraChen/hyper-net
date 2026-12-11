package hyper

import (
	"net/http"
	"time"
)

type CookieOptions struct {
	Path     string
	Domain   string
	Expires  time.Time
	Secure   bool
	HttpOnly bool
	SameSite http.SameSite
}

func (c *Context) SetCookie(name, value string, options *CookieOptions) {
	cookie := &http.Cookie{
		Name:  name,
		Value: value,
	}
	if options != nil {
		cookie.Path = options.Path
		cookie.Domain = options.Domain
		cookie.Expires = options.Expires
		cookie.Secure = options.Secure
		cookie.HttpOnly = options.HttpOnly
		cookie.SameSite = options.SameSite
	}
	http.SetCookie(c.Writer, cookie)
}
