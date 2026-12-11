package hyper

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/danielgtaylor/huma/v2"
)

type testGreetInput struct {
	Name  string `path:"name"`
	Upper bool   `query:"upper"`
}

type testGreetOutput struct {
	Body struct {
		Message string `json:"message"`
	}
}

type testEchoInput struct {
	Body struct {
		Text string `json:"text" minLength:"2"`
	}
}

type testEchoOutput struct {
	Body struct {
		Echo string `json:"echo"`
	}
}

type testPingOutput struct {
	Body struct {
		Pong bool `json:"pong"`
	}
}

func TestOpenAPIDocsAndSpec(t *testing.T) {
	server := New(HyperOption{
		Middlewares: []Middleware{
			NewEnvironmentContextMiddleware("openapi-test"),
		},
		OpenAPI: &OpenAPIOption{
			Title:   "Test API",
			Version: "1.2.3",
		},
	})

	server.Get("/", func(c *Context) {
		c.Text([]byte("home"))
	})
	server.Get("/health", func(c *Context) {
		c.JSON(map[string]string{"status": "ok"})
	})
	server.All("/any", func(c *Context) {
		c.Text([]byte("any"))
	})

	Get(server, "/greet/{name}", func(ctx context.Context, in *testGreetInput) (*testGreetOutput, error) {
		out := &testGreetOutput{}
		if in.Upper {
			out.Body.Message = strings.ToUpper(in.Name)
		} else {
			out.Body.Message = in.Name
		}
		return out, nil
	})

	v1 := New(HyperOption{Group: "/v1"})
	v1.Get("/hello/{name}", func(c *Context) {
		c.Text([]byte("hello " + c.PathValue("name")))
	})
	// Typed route registered BEFORE Mount
	Post(v1, "/echo", func(ctx context.Context, in *testEchoInput) (*testEchoOutput, error) {
		out := &testEchoOutput{}
		out.Body.Echo = in.Body.Text
		return out, nil
	})

	server.Mount(v1)

	// Typed route registered AFTER Mount
	Register(v1, huma.Operation{
		OperationID: "v1-ping",
		Method:      http.MethodGet,
		Path:        "/ping",
	}, func(ctx context.Context, _ *struct{}) (*testPingOutput, error) {
		out := &testPingOutput{}
		out.Body.Pong = true
		return out, nil
	})

	tc := NewHyperTest(server)

	t.Run("GET /docs returns HTML", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/docs", nil))
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", res.Code)
		}
		ct := res.Header().Get("Content-Type")
		if !strings.Contains(ct, "text/html") {
			t.Fatalf("expected text/html content type, got %q", ct)
		}
		if !strings.Contains(res.Body.String(), "<elements-api") {
			t.Fatalf("expected elements-api HTML docs, got %q", res.Body.String())
		}
	})

	t.Run("sub-group does not expose duplicate docs or openapi routes", func(t *testing.T) {
		for _, p := range []string{"/v1/docs", "/v1/openapi.json"} {
			res := tc.Test(httptest.NewRequest(http.MethodGet, p, nil))
			if res.Code != http.StatusNotFound {
				t.Fatalf("expected 404 for %s, got %d", p, res.Code)
			}
		}
	})

	t.Run("typed Huma endpoints validate input and execute via ServeHTTP", func(t *testing.T) {
		badReq := httptest.NewRequest(http.MethodPost, "/v1/echo", strings.NewReader(`{"text":"a"}`))
		badReq.Header.Set("Content-Type", "application/json")
		badRes := tc.Test(badReq)
		if badRes.Code != http.StatusUnprocessableEntity {
			t.Fatalf("expected 422 on invalid input, got %d (%s)", badRes.Code, badRes.Body.String())
		}

		goodReq := httptest.NewRequest(http.MethodPost, "/v1/echo", strings.NewReader(`{"text":"hello"}`))
		goodReq.Header.Set("Content-Type", "application/json")
		goodRes := tc.Test(goodReq)
		if goodRes.Code != http.StatusOK {
			t.Fatalf("expected 200 on valid input, got %d (%s)", goodRes.Code, goodRes.Body.String())
		}
		var body map[string]any
		if err := json.Unmarshal(goodRes.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if body["echo"] != "hello" {
			t.Fatalf("expected echo=hello, got %v", body)
		}

		pingRes := tc.Test(httptest.NewRequest(http.MethodGet, "/v1/ping", nil))
		if pingRes.Code != http.StatusOK {
			t.Fatalf("expected 200 for /v1/ping, got %d", pingRes.Code)
		}

		greetRes := tc.Test(httptest.NewRequest(http.MethodGet, "/greet/alice?upper=true", nil))
		if greetRes.Code != http.StatusOK {
			t.Fatalf("expected 200 for /greet/alice, got %d", greetRes.Code)
		}
		if !strings.Contains(greetRes.Body.String(), "ALICE") {
			t.Fatalf("expected ALICE in greet output, got %q", greetRes.Body.String())
		}
	})

	t.Run("GET /openapi.json returns valid OpenAPI with typed and classic routes", func(t *testing.T) {
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200, got %d", res.Code)
		}

		var doc struct {
			OpenAPI string `json:"openapi"`
			Info    struct {
				Title   string `json:"title"`
				Version string `json:"version"`
			} `json:"info"`
			Paths map[string]map[string]struct {
				OperationID string `json:"operationId"`
				Parameters  []struct {
					Name     string `json:"name"`
					In       string `json:"in"`
					Required bool   `json:"required"`
				} `json:"parameters"`
			} `json:"paths"`
			Components struct {
				Schemas map[string]any `json:"schemas"`
			} `json:"components"`
		}
		if err := json.Unmarshal(res.Body.Bytes(), &doc); err != nil {
			t.Fatalf("invalid openapi.json: %v", err)
		}

		if doc.OpenAPI != "3.1.0" {
			t.Fatalf("expected openapi 3.1.0, got %q", doc.OpenAPI)
		}
		if doc.Info.Title != "Test API" || doc.Info.Version != "1.2.3" {
			t.Fatalf("unexpected info: %+v", doc.Info)
		}

		for _, expectedPath := range []string{"/", "/health", "/any", "/greet/{name}", "/v1/hello/{name}", "/v1/echo", "/v1/ping"} {
			if _, ok := doc.Paths[expectedPath]; !ok {
				t.Fatalf("expected path %q in openapi.json, got keys %v", expectedPath, mapKeys(doc.Paths))
			}
		}

		if _, ok := doc.Paths["/docs"]; ok {
			t.Fatalf("/docs must not be listed in openapi paths")
		}
		if _, ok := doc.Paths["/openapi.json"]; ok {
			t.Fatalf("/openapi.json must not be listed in openapi paths")
		}

		helloOp, ok := doc.Paths["/v1/hello/{name}"]["get"]
		if !ok {
			t.Fatalf("missing GET /v1/hello/{name}")
		}
		if len(helloOp.Parameters) != 1 || helloOp.Parameters[0].Name != "name" || helloOp.Parameters[0].In != "path" || !helloOp.Parameters[0].Required {
			t.Fatalf("expected path parameter 'name' on /v1/hello/{name}, got %+v", helloOp.Parameters)
		}

		if len(doc.Components.Schemas) == 0 {
			t.Fatalf("expected non-empty components.schemas for Huma typed routes")
		}
	})
}

func TestOpenAPIDisabledAndCustomPaths(t *testing.T) {
	t.Run("disabled", func(t *testing.T) {
		server := New(HyperOption{
			OpenAPI: &OpenAPIOption{Disabled: true},
		})
		if server.API() != nil {
			t.Fatalf("expected nil API when OpenAPI is disabled")
		}
		server.Get("/ping", func(c *Context) {
			c.Text([]byte("pong"))
		})

		tc := NewHyperTest(server)
		if res := tc.Test(httptest.NewRequest(http.MethodGet, "/docs", nil)); res.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for /docs, got %d", res.Code)
		}
		if res := tc.Test(httptest.NewRequest(http.MethodGet, "/openapi.json", nil)); res.Code != http.StatusNotFound {
			t.Fatalf("expected 404 for /openapi.json, got %d", res.Code)
		}
		if res := tc.Test(httptest.NewRequest(http.MethodGet, "/ping", nil)); res.Code != http.StatusOK {
			t.Fatalf("expected 200 for /ping, got %d", res.Code)
		}
	})

	t.Run("custom paths", func(t *testing.T) {
		server := New(HyperOption{
			OpenAPI: &OpenAPIOption{
				Title:       "Custom",
				Version:     "2.5.0",
				DocsPath:    "/swagger",
				OpenAPIPath: "/spec",
			},
		})
		tc := NewHyperTest(server)
		if res := tc.Test(httptest.NewRequest(http.MethodGet, "/swagger", nil)); res.Code != http.StatusOK {
			t.Fatalf("expected 200 for /swagger, got %d", res.Code)
		}
		res := tc.Test(httptest.NewRequest(http.MethodGet, "/spec.json", nil))
		if res.Code != http.StatusOK {
			t.Fatalf("expected 200 for /spec.json, got %d", res.Code)
		}
		if !strings.Contains(res.Body.String(), `"Custom"`) {
			t.Fatalf("expected custom title in /spec.json, got %s", res.Body.String())
		}
	})
}

func mapKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	return keys
}
