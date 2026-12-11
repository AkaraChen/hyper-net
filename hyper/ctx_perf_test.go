package hyper

import (
	"bytes"
	"context"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestContextLazyParsing(t *testing.T) {
	server := New(HyperOption{
		OTel: &OTelOption{Disabled: true},
	})

	var (
		beforeQueryParsed   bool
		beforeQueryNil      bool
		beforeCookiesParsed bool
		beforeCookiesNil    bool

		afterQueryParsed   bool
		afterQueryCookies  bool
		afterQueryA        string
		afterQueryB        string
		afterCookiesParsed bool
		cookieCount        int
		firstCookieName    string
		firstCookieValue   string
		sameCookiesSlice   bool
	)

	server.Get("/lazy", func(c *Context) {
		beforeQueryParsed = c.queryParsed
		beforeQueryNil = c.query == nil
		beforeCookiesParsed = c.cookiesParsed
		beforeCookiesNil = c.cookies == nil

		q1 := c.Query()
		afterQueryParsed = c.queryParsed
		afterQueryCookies = c.cookiesParsed
		afterQueryA = q1.Get("a")
		q2 := c.Query()
		afterQueryB = q2.Get("b")

		ck1 := c.Cookies()
		afterCookiesParsed = c.cookiesParsed
		cookieCount = len(ck1)
		if len(ck1) > 0 {
			firstCookieName = ck1[0].Name
			firstCookieValue = ck1[0].Value
		}
		ck2 := c.Cookies()
		sameCookiesSlice = len(ck1) == len(ck2) && len(ck1) > 0 && &ck1[0] == &ck2[0]

		c.Text([]byte("ok"))
	})

	req := httptest.NewRequest(http.MethodGet, "/lazy?a=1&b=two", nil)
	req.AddCookie(&http.Cookie{Name: "session", Value: "abc"})
	req.AddCookie(&http.Cookie{Name: "theme", Value: "dark"})

	res := NewHyperTest(server).Test(req)
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.Code)
	}

	if beforeQueryParsed || !beforeQueryNil || beforeCookiesParsed || !beforeCookiesNil {
		t.Fatalf("expected lazy fields unparsed initially: queryParsed=%v queryNil=%v cookiesParsed=%v cookiesNil=%v",
			beforeQueryParsed, beforeQueryNil, beforeCookiesParsed, beforeCookiesNil)
	}
	if !afterQueryParsed || afterQueryCookies || afterQueryA != "1" || afterQueryB != "two" {
		t.Fatalf("unexpected query parsing behavior: parsed=%v cookiesParsed=%v a=%q b=%q",
			afterQueryParsed, afterQueryCookies, afterQueryA, afterQueryB)
	}
	if !afterCookiesParsed || cookieCount != 2 || firstCookieName != "session" || firstCookieValue != "abc" || !sameCookiesSlice {
		t.Fatalf("unexpected cookie parsing behavior: parsed=%v count=%d first=%s=%s cached=%v",
			afterCookiesParsed, cookieCount, firstCookieName, firstCookieValue, sameCookiesSlice)
	}
}

func TestSingleContextAndSingleRecover(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(prev)
	})
	var buf bytes.Buffer
	var mu sync.Mutex
	slog.SetDefault(slog.New(slog.NewTextHandler(&syncWriter{mu: &mu, w: &buf}, nil)))

	var rootCtx, subCtx, routeCtx, handlerCtx *Context
	captureMW := func(dst **Context) MiddlewareFunc {
		return func(next HandlerFunc) HandlerFunc {
			return func(c *Context) {
				*dst = c
				next(c)
			}
		}
	}

	server := New(HyperOption{
		Middlewares: []Middleware{
			Logger{},
			captureMW(&rootCtx),
		},
		OTel: &OTelOption{Disabled: true},
	})

	v1 := New(HyperOption{
		Group:       "/v1",
		Middlewares: []Middleware{captureMW(&subCtx)},
	})
	v1.Get("/item", func(c *Context) {
		handlerCtx = c
		c.Text([]byte("ok"))
	}, captureMW(&routeCtx))
	v1.Get("/panic", func(c *Context) {
		panic("single recover boom")
	})
	server.Mount(v1)

	tc := NewHyperTest(server)

	res := tc.Test(httptest.NewRequest(http.MethodGet, "/v1/item", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.Code)
	}
	if rootCtx == nil || rootCtx != subCtx || subCtx != routeCtx || routeCtx != handlerCtx {
		t.Fatalf("expected single *Context reused across chain, got root=%p sub=%p route=%p handler=%p",
			rootCtx, subCtx, routeCtx, handlerCtx)
	}

	mu.Lock()
	buf.Reset()
	mu.Unlock()

	panicRes := tc.Test(httptest.NewRequest(http.MethodGet, "/v1/panic", nil))
	if panicRes.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500, got %d", panicRes.Code)
	}
	mu.Lock()
	logged := buf.String()
	mu.Unlock()
	if count := strings.Count(logged, "panic recovered"); count != 1 {
		t.Fatalf("expected exactly 1 'panic recovered' log, got %d (%q)", count, logged)
	}

	// Verify direct Mux.ServeHTTP fallback still builds a Context and recovers panics.
	mu.Lock()
	buf.Reset()
	mu.Unlock()

	fallbackServer := New(HyperOption{OTel: &OTelOption{Disabled: true}})
	fallbackServer.Get("/direct-ok", func(c *Context) {
		c.Text([]byte("direct:" + c.Query().Get("k")))
	})
	fallbackServer.Get("/direct-boom", func(c *Context) {
		panic("direct boom")
	})

	directOK := httptest.NewRecorder()
	fallbackServer.Mux.ServeHTTP(directOK, httptest.NewRequest(http.MethodGet, "/direct-ok?k=yes", nil))
	if directOK.Code != http.StatusOK || directOK.Body.String() != "direct:yes" {
		t.Fatalf("unexpected direct mux ok response: %d %q", directOK.Code, directOK.Body.String())
	}

	directBoom := httptest.NewRecorder()
	fallbackServer.Mux.ServeHTTP(directBoom, httptest.NewRequest(http.MethodGet, "/direct-boom", nil))
	if directBoom.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on direct mux panic, got %d", directBoom.Code)
	}
}

func TestLoggerInjectionAndLevels(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(prev)
	})

	var globalBuf bytes.Buffer
	var globalMu sync.Mutex
	slog.SetDefault(slog.New(slog.NewTextHandler(&syncWriter{mu: &globalMu, w: &globalBuf}, nil)))

	var customBuf bytes.Buffer
	var customMu sync.Mutex
	customLogger := slog.New(slog.NewTextHandler(&syncWriter{mu: &customMu, w: &customBuf}, nil))

	server := New(HyperOption{
		Middlewares: []Middleware{NewLogger(customLogger)},
		OTel:        &OTelOption{Disabled: true},
	})
	server.Get("/ok", func(c *Context) {
		c.Status(http.StatusOK).Text([]byte("ok"))
	})
	server.Get("/fail", func(c *Context) {
		c.Status(http.StatusServiceUnavailable).Text([]byte("unavailable"))
	})
	server.Get("/panic", func(c *Context) {
		panic("boom")
	})

	tc := NewHyperTest(server)

	check := func(path string, wantCode int, wantSubstrings ...string) {
		t.Helper()
		customMu.Lock()
		customBuf.Reset()
		customMu.Unlock()

		res := tc.Test(httptest.NewRequest(http.MethodGet, path, nil))
		if res.Code != wantCode {
			t.Fatalf("%s: expected %d, got %d", path, wantCode, res.Code)
		}

		customMu.Lock()
		got := customBuf.String()
		customMu.Unlock()
		for _, sub := range wantSubstrings {
			if !strings.Contains(got, sub) {
				t.Fatalf("%s: expected %q in custom log output %q", path, sub, got)
			}
		}
	}

	check("/ok", http.StatusOK, "level=INFO", `msg="http request"`, "route=/ok", "status=200")
	check("/not-found", http.StatusNotFound, "level=INFO", `msg="http request"`, "status=404")
	check("/fail", http.StatusServiceUnavailable, "level=ERROR", `msg="http request"`, "route=/fail", "status=503")
	check("/panic", http.StatusInternalServerError, "level=ERROR", `msg="panic recovered"`, "route=/panic", "status=500")

	globalMu.Lock()
	globalOut := globalBuf.String()
	globalMu.Unlock()
	if globalOut != "" {
		t.Fatalf("expected non-global NewLogger not to write to slog.Default(), got %q", globalOut)
	}
}

func TestEnvironmentTypedContextKey(t *testing.T) {
	if got := EnvironmentFromContext(nil); got != "" {
		t.Fatalf("expected empty string from nil context, got %q", got)
	}

	server := New(HyperOption{
		Middlewares: []Middleware{
			NewEnvironmentContextMiddleware("production"),
			MiddlewareFunc(func(next HandlerFunc) HandlerFunc {
				return func(c *Context) {
					// Deliberate collision attempt with raw "environment" string key.
					//nolint:staticcheck // intentional raw string key collision test
					c.Context = context.WithValue(c.Context, "environment", "spoofed")
					next(c)
				}
			}),
		},
		OTel: &OTelOption{Disabled: true},
	})

	server.Get("/env", func(c *Context) {
		rawVal, _ := c.Value("environment").(string)
		c.JSON(map[string]string{
			"ctx": EnvironmentFromContext(c),
			"req": EnvironmentFromContext(c.Req.Context()),
			"raw": rawVal,
		})
	})

	res := NewHyperTest(server).Test(httptest.NewRequest(http.MethodGet, "/env", nil))
	if res.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", res.Code)
	}
	if !strings.Contains(res.Body.String(), `"ctx":"production"`) ||
		!strings.Contains(res.Body.String(), `"req":"production"`) ||
		!strings.Contains(res.Body.String(), `"raw":"spoofed"`) {
		t.Fatalf("unexpected env isolation payload: %s", res.Body.String())
	}

	// Without NewEnvironmentContextMiddleware, raw string key must not satisfy EnvironmentFromContext.
	plainServer := New(HyperOption{
		Middlewares: []Middleware{
			MiddlewareFunc(func(next HandlerFunc) HandlerFunc {
				return func(c *Context) {
					//nolint:staticcheck // intentional raw string key collision test
					c.Context = context.WithValue(c.Context, "environment", "spoofed")
					next(c)
				}
			}),
		},
		OTel: &OTelOption{Disabled: true},
	})
	plainServer.Get("/plain", func(c *Context) {
		c.Text([]byte(EnvironmentFromContext(c)))
	})
	plainRes := NewHyperTest(plainServer).Test(httptest.NewRequest(http.MethodGet, "/plain", nil))
	if plainRes.Body.String() != "" {
		t.Fatalf("expected empty EnvironmentFromContext without middleware, got %q", plainRes.Body.String())
	}
}
