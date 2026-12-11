package hyper

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
)

func TestSingleMethod(t *testing.T) {
	server := New(HyperOption{})
	server.Get("/creation", func(c *Context) {
		c.Text([]byte("Hello World!"))
	})
	tc := NewHyperTest(server)
	res := tc.Test(&http.Request{
		Method: http.MethodGet,
		URL: &url.URL{
			Path: "/creation",
		},
	})
	if res.Code != 200 {
		t.Errorf("expected status code 200, got %d", res.Code)
	}
	if res.Body.String() != "Hello World!" {
		t.Errorf("expected body Hello World!, got %s", res.Body.String())
	}
}

func TestAllMethods(t *testing.T) {
	server := New(HyperOption{})
	server.All("/creation", func(c *Context) {
		c.Text([]byte("Hello World!"))
	})
	tc := NewHyperTest(server)
	for _, method := range methods {
		res := tc.Test(&http.Request{
			Method: method,
			URL: &url.URL{
				Path: "/creation",
			},
		})
		if res.Code != 200 {
			t.Errorf("expected status code 200, got %d", res.Code)
		}
		if res.Body.String() != "Hello World!" {
			t.Errorf("expected body Hello World!, got %s", res.Body.String())
		}
	}
}

func TestMethodLocalMiddlewares(t *testing.T) {
	mw := MiddlewareFunc(func(next handlerFunc) handlerFunc {
		return func(c *Context) {
			c.Header.Append("X-Trace", "local")
			next(c)
		}
	})

	server := New(HyperOption{})
	okHandler := func(c *Context) {
		c.Header.Append("X-Trace", "handler")
		c.Status(http.StatusOK)
	}

	server.Get("/get", okHandler, mw)
	server.Post("/post", okHandler, mw)
	server.Put("/put", okHandler, mw)
	server.Delete("/delete", okHandler, mw)
	server.Patch("/patch", okHandler, mw)
	server.Head("/head", okHandler, mw)
	server.Options("/options", okHandler, mw)
	server.Trace("/trace", okHandler, mw)
	server.Connect("/connect", okHandler, mw)
	server.All("/all", okHandler, mw)

	tc := NewHyperTest(server)
	cases := []struct {
		method string
		path   string
	}{
		{http.MethodGet, "/get"},
		{http.MethodPost, "/post"},
		{http.MethodPut, "/put"},
		{http.MethodDelete, "/delete"},
		{http.MethodPatch, "/patch"},
		{http.MethodHead, "/head"},
		{http.MethodOptions, "/options"},
		{http.MethodTrace, "/trace"},
		{http.MethodConnect, "/connect"},
	}

	for _, tcCase := range cases {
		t.Run(tcCase.method, func(t *testing.T) {
			req := httptest.NewRequest(tcCase.method, tcCase.path, nil)
			res := tc.Test(req)
			if res.Code != http.StatusOK {
				t.Fatalf("expected 200 for %s %s, got %d", tcCase.method, tcCase.path, res.Code)
			}
			if got := res.Header().Get("X-Trace"); got != "local, handler" {
				t.Fatalf("expected 'local, handler' for %s %s, got %q", tcCase.method, tcCase.path, got)
			}
		})
	}

	for _, method := range methods {
		t.Run("All_"+method, func(t *testing.T) {
			req := httptest.NewRequest(method, "/all", nil)
			res := tc.Test(req)
			if res.Code != http.StatusOK {
				t.Fatalf("expected 200 for %s /all, got %d", method, res.Code)
			}
			if got := res.Header().Get("X-Trace"); got != "local, handler" {
				t.Fatalf("expected 'local, handler' for %s /all, got %q", method, res.Code)
			}
		})
	}
}

func TestMethodPanicRecovery(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(prev)
	})

	var logBuf bytes.Buffer
	var logMu sync.Mutex
	slog.SetDefault(slog.New(slog.NewTextHandler(&syncWriter{mu: &logMu, w: &logBuf}, nil)))

	t.Run("without logger middleware returns 500", func(t *testing.T) {
		logMu.Lock()
		logBuf.Reset()
		logMu.Unlock()

		server := New(HyperOption{})
		server.Get("/boom", func(c *Context) {
			panic("unexpected failure")
		})

		tc := NewHyperTest(server)
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/boom", nil))
		if res.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500, got %d", res.Code)
		}

		logMu.Lock()
		logged := logBuf.String()
		logMu.Unlock()
		if !strings.Contains(logged, "panic recovered") || !strings.Contains(logged, "unexpected failure") {
			t.Fatalf("expected panic log, got %q", logged)
		}
	})

	t.Run("with logger middleware logs error and 500 request", func(t *testing.T) {
		logMu.Lock()
		logBuf.Reset()
		logMu.Unlock()

		server := New(HyperOption{
			Middlewares: []Middleware{Logger{}},
		})
		server.Get("/boom-logged", func(c *Context) {
			panic("boom inside logger")
		})

		tc := NewHyperTest(server)
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/boom-logged", nil))
		if res.Code != http.StatusInternalServerError {
			t.Fatalf("expected 500, got %d", res.Code)
		}

		logMu.Lock()
		logged := logBuf.String()
		logMu.Unlock()
		if !strings.Contains(logged, "panic recovered") {
			t.Fatalf("expected panic recovered log, got %q", logged)
		}
		if !strings.Contains(logged, "http request") || !strings.Contains(logged, "status=500") {
			t.Fatalf("expected http request status=500 log, got %q", logged)
		}
	})

	t.Run("panic after response written keeps original status", func(t *testing.T) {
		server := New(HyperOption{
			Middlewares: []Middleware{Logger{}},
		})
		server.Get("/partial", func(c *Context) {
			c.Status(http.StatusCreated).Text([]byte("created"))
			panic("late panic")
		})

		tc := NewHyperTest(server)
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/partial", nil))
		if res.Code != http.StatusCreated {
			t.Fatalf("expected 201 preserved, got %d", res.Code)
		}
		if res.Body.String() != "created" {
			t.Fatalf("expected body 'created', got %q", res.Body.String())
		}
	})
}

func TestMethodConcurrencyRace(t *testing.T) {
	// Deliberately provide spare slice capacity on globalMiddlewares to ensure
	// concurrent requests never mutate or share backing arrays.
	globalMiddlewares := make([]Middleware, 1, 8)
	globalMiddlewares[0] = MiddlewareFunc(func(next handlerFunc) handlerFunc {
		return func(c *Context) {
			c.Header.Append("X-MW", "global")
			next(c)
		}
	})

	routeA := MiddlewareFunc(func(next handlerFunc) handlerFunc {
		return func(c *Context) {
			c.Header.Append("X-MW", "routeA")
			next(c)
		}
	})
	routeB := MiddlewareFunc(func(next handlerFunc) handlerFunc {
		return func(c *Context) {
			c.Header.Append("X-MW", "routeB")
			next(c)
		}
	})

	server := New(HyperOption{Middlewares: globalMiddlewares})
	server.Get("/a", func(c *Context) {
		c.JSON(map[string]string{"route": "a"})
	}, routeA)
	server.Get("/b", func(c *Context) {
		c.JSON(map[string]string{"route": "b"})
	}, routeB)

	tc := NewHyperTest(server)

	const workers = 24
	const iters = 40
	var wg sync.WaitGroup
	errCh := make(chan error, workers*iters*2)

	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				target := "/a"
				expectedMW := "global, routeA"
				expectedRoute := "a"
				if (id+i)%2 == 1 {
					target = "/b"
					expectedMW = "global, routeB"
					expectedRoute = "b"
				}

				res := tc.Test(httptest.NewRequest(http.MethodGet, target, nil))
				if res.Code != http.StatusOK {
					errCh <- fmt.Errorf("%s: status %d", target, res.Code)
					return
				}
				if got := res.Header().Get("X-MW"); got != expectedMW {
					errCh <- fmt.Errorf("%s: header X-MW=%q, want %q", target, got, expectedMW)
					return
				}
				var payload map[string]string
				if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
					errCh <- err
					return
				}
				if payload["route"] != expectedRoute {
					errCh <- fmt.Errorf("%s: route=%q, want %q", target, payload["route"], expectedRoute)
					return
				}
			}
		}(w)
	}

	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
}

type syncWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}
