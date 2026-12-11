package hyper

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

func TestNew(t *testing.T) {
	s := New(HyperOption{})
	if s == nil {
		t.Errorf("expected hyper, got nil")
	}
	if s.Group != "" {
		t.Errorf("expected empty group, got %s", s.Group)
	}
	s.Get("/", func(c *Context) {
		c.Text([]byte("Hello World!"))
	})
	v1 := New(HyperOption{Group: "/v1"})
	v1.Get("/", func(c *Context) {
		c.Text([]byte("Hello sub group!"))
	})
	s.Mount(v1)

	tc := NewHyperTest(s)

	res := tc.Test(&http.Request{
		Method: http.MethodGet,
		URL: &url.URL{
			Path: "/",
		},
	})
	if res.Code != 200 {
		t.Errorf("expected status code 200, got %d", res.Code)
	}
	if res.Body.String() != "Hello World!" {
		t.Errorf("expected body Hello World!, got %s", res.Body.String())
	}

	res = tc.Test(&http.Request{
		Method: http.MethodGet,
		URL: &url.URL{
			Path: "/v1/",
		},
	})
	if res.Code != 200 {
		t.Errorf("expected status code 200, got %d", res.Code)
	}
	if res.Body.String() != "Hello sub group!" {
		t.Errorf("expected body Hello sub group!, got %s", res.Body.String())
	}
}

func TestCheckGoVersion(t *testing.T) {
	valid := []string{
		"go1.22",
		"go1.22.0",
		"go1.22rc1",
		"go1.23.2",
		"go1.24.13",
		"go2.0",
		"devel go1.25-deadbeef",
	}
	for _, v := range valid {
		if err := checkGoVersion(v); err != nil {
			t.Errorf("expected version %q to be valid, got error: %v", v, err)
		}
	}

	invalid := []string{
		"go1.21.13",
		"go1.9",
		"go0.99",
		"go1",
		"invalid",
	}
	for _, v := range invalid {
		if err := checkGoVersion(v); err == nil {
			t.Errorf("expected version %q to fail validation, got nil", v)
		}
	}
}

func TestMountMiddlewareAndContextPropagation(t *testing.T) {
	type ctxKey string
	const subKey ctxKey = "sub_key"

	traceMW := func(name string) MiddlewareFunc {
		return func(next HandlerFunc) HandlerFunc {
			return func(c *Context) {
				c.Header.Append("X-Order", name+"-before")
				next(c)
				c.Header.Append("X-Order", name+"-after")
			}
		}
	}

	root := New(HyperOption{
		Middlewares: []Middleware{
			NewEnvironmentContextMiddleware("staging"),
			traceMW("root"),
		},
	})
	defer root.Shutdown(context.Background())

	root.Get("/", func(c *Context) {
		env := EnvironmentFromContext(c)
		c.JSON(map[string]string{"root_env": env})
	})

	v1 := New(HyperOption{
		Group: "/v1",
		Middlewares: []Middleware{
			MiddlewareFunc(func(next HandlerFunc) HandlerFunc {
				return func(c *Context) {
					c.Context = context.WithValue(c.Context, subKey, "from-v1")
					next(c)
				}
			}),
			traceMW("v1"),
		},
	})

	v1.Get("/hello/{name}", func(c *Context) {
		env := EnvironmentFromContext(c)
		subVal, _ := c.Context.Value(subKey).(string)
		c.JSON(map[string]string{
			"name": c.PathValue("name"),
			"env":  env,
			"sub":  subVal,
		})
	}, traceMW("route"))

	v1.Get("/stdlib", HTTPHandlerIntoHyper(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		env := EnvironmentFromContext(r.Context())
		subVal, _ := r.Context().Value(subKey).(string)
		w.Write([]byte(env + ":" + subVal))
	})))

	root.Mount(v1)
	tc := NewHyperTest(root)

	t.Run("root route runs root middleware", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/", nil))
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", res.Code)
		}
		var out map[string]string
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out["root_env"] != "staging" {
			t.Fatalf("expected root_env=staging, got %q", out["root_env"])
		}
	})

	t.Run("mounted route runs root, v1, and route middlewares with context propagation", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/v1/hello/alice", nil))
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", res.Code)
		}
		var out map[string]string
		if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out["name"] != "alice" || out["env"] != "staging" || out["sub"] != "from-v1" {
			t.Fatalf("unexpected response payload: %+v", out)
		}
		wantOrder := "root-before, v1-before, route-before, route-after, v1-after, root-after"
		if gotOrder := res.Header().Get("X-Order"); gotOrder != wantOrder {
			t.Fatalf("expected middleware order %q, got %q", wantOrder, gotOrder)
		}
	})

	t.Run("HTTPHandlerIntoHyper receives middleware-updated Request context", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/v1/stdlib", nil))
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", res.Code)
		}
		if res.Body.String() != "staging:from-v1" {
			t.Fatalf("expected 'staging:from-v1', got %q", res.Body.String())
		}
	})

	t.Run("nested mount preserves parent prefixes and middlewares", func(t *testing.T) {
		api := New(HyperOption{
			Group:       "/api",
			Middlewares: []Middleware{traceMW("api")},
		})
		nested := New(HyperOption{
			Group:       "/nested",
			Middlewares: []Middleware{traceMW("nested")},
		})
		nested.Get("/ping/{id}", func(c *Context) {
			c.Text([]byte(c.PathValue("id")))
		})
		api.Mount(nested)
		root.Mount(api)

		res := tc.Test(httptest.NewRequest(http.MethodGet, "/api/nested/ping/42", nil))
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", res.Code)
		}
		if res.Body.String() != "42" {
			t.Fatalf("expected body '42', got %q", res.Body.String())
		}
		wantOrder := "root-before, api-before, nested-before, nested-after, api-after, root-after"
		if gotOrder := res.Header().Get("X-Order"); gotOrder != wantOrder {
			t.Fatalf("expected order %q, got %q", wantOrder, gotOrder)
		}
	})
}

func TestStartContextGracefulShutdown(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to reserve ephemeral port: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	server := New(HyperOption{
		OTel: &OTelOption{Disabled: true},
	})
	server.Get("/ping", func(c *Context) {
		c.Text([]byte("pong"))
	})

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	errCh := make(chan error, 1)
	go func() {
		errCh <- server.StartContext(ctx, addr)
	}()

	var resp *http.Response
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err = http.Get("http://" + addr + "/ping")
		if err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("server failed to accept HTTP request on %s: %v", addr, err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	cancel()
	select {
	case err := <-errCh:
		if err != nil {
			t.Fatalf("expected clean shutdown error=nil, got %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for StartContext shutdown")
	}
}
