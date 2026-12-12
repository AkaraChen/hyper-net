package hyper

import (
	"context"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/url"
	"sync"
)

type envContext struct {
	context.Context
	env    string
	envVal any
}

func (e *envContext) Value(key any) any {
	if key == environmentContextKey {
		return e.envVal
	}
	return e.Context.Value(key)
}

// Context holds per-request state passed through Hyper middlewares and handlers.
type Context struct {
	context.Context
	Writer http.ResponseWriter
	Req    *http.Request
	Header *Header
	Body   *Body
	Method string

	header        Header
	body          Body
	envCtx        envContext
	envActive     bool
	queryParsed   bool
	query         url.Values
	cookiesParsed bool
	cookies       []*http.Cookie
}

var contextPool = sync.Pool{
	New: func() any {
		c := &Context{}
		c.Header = &c.header
		c.Body = &c.body
		return c
	},
}

func acquireContext(w http.ResponseWriter, r *http.Request) *Context {
	c := contextPool.Get().(*Context)
	c.reset(w, r)
	return c
}

func releaseContext(c *Context) {
	if c == nil {
		return
	}
	c.clear()
	contextPool.Put(c)
}

func (c *Context) clear() {
	c.Context = nil
	c.Writer = nil
	c.Req = nil
	c.Method = ""
	c.header = Header{}
	c.body = Body{}
	c.Header = &c.header
	c.Body = &c.body
	c.envCtx = envContext{}
	c.envActive = false
	c.queryParsed = false
	c.query = nil
	c.cookiesParsed = false
	c.cookies = nil
}

// NewContext creates a standalone Context for the given ResponseWriter and Request.
func NewContext(w http.ResponseWriter, r *http.Request) *Context {
	c := &Context{}
	c.Header = &c.header
	c.Body = &c.body
	c.reset(w, r)
	return c
}

func (c *Context) reset(w http.ResponseWriter, r *http.Request) {
	c.Writer = w
	c.Req = r
	c.header.req = r
	c.header.res = w
	c.body.req = r
	c.body.res = w
	c.Header = &c.header
	c.Body = &c.body
	c.envCtx = envContext{}
	c.envActive = false
	c.queryParsed = false
	c.query = nil
	c.cookiesParsed = false
	c.cookies = nil
	if r != nil {
		c.Context = r.Context()
		c.Method = r.Method
	} else {
		c.Context = context.Background()
		c.Method = ""
	}
}

func (c *Context) syncWriter(w http.ResponseWriter) {
	c.Writer = w
	c.header.res = w
	c.body.res = w
}

func (c *Context) syncRequest(r *http.Request) {
	if r != c.Req {
		oldRawQuery := ""
		if c.Req != nil && c.Req.URL != nil {
			oldRawQuery = c.Req.URL.RawQuery
		}
		newRawQuery := ""
		if r != nil && r.URL != nil {
			newRawQuery = r.URL.RawQuery
		}
		if oldRawQuery != newRawQuery || r == nil || c.Req == nil {
			c.queryParsed = false
			c.query = nil
		}
		c.cookiesParsed = false
		c.cookies = nil
	}
	c.Req = r
	c.header.req = r
	c.body.req = r
	if r != nil {
		c.Context = r.Context()
		c.Method = r.Method
	}
}

// Query lazily parses and caches the request URL query parameters on first call.
func (c *Context) Query() url.Values {
	if !c.queryParsed {
		c.queryParsed = true
		if c.Req != nil && c.Req.URL != nil {
			c.query = c.Req.URL.Query()
		}
	}
	return c.query
}

// Cookies lazily parses and caches the request HTTP cookies on first call.
func (c *Context) Cookies() []*http.Cookie {
	if !c.cookiesParsed {
		c.cookiesParsed = true
		if c.Req != nil {
			c.cookies = c.Req.Cookies()
		}
	}
	return c.cookies
}

// FormValue returns the first value for the named component of the query or form body.
func (c *Context) FormValue(key string) string {
	if c.Req == nil {
		return ""
	}
	return c.Req.FormValue(key)
}

// FormFile returns the first file for the provided form key.
func (c *Context) FormFile(key string) (multipart.File, *multipart.FileHeader, error) {
	if c.Req == nil {
		return nil, nil, http.ErrMissingFile
	}
	return c.Req.FormFile(key)
}

func (c *Context) Text(data []byte) (int, error) {
	return c.Writer.Write(data)
}

func (c *Context) JSON(data interface{}) error {
	c.Header.Set(HeaderContentType, MIMEApplicationJSON)
	return json.NewEncoder(c.Writer).Encode(data)
}

func (c *Context) PathValue(name string) string {
	if c.Req == nil {
		return ""
	}
	return c.Req.PathValue(name)
}
