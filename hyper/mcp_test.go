package hyper

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.opentelemetry.io/otel/trace"
)

type echoInput struct {
	Message string `json:"message"`
}

type echoOutput struct {
	Reply string `json:"reply"`
}

func addEchoTool(srv *mcp.Server, name, prefix string) {
	mcp.AddTool(srv, &mcp.Tool{
		Name:        name,
		Description: "Echo input message",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in echoInput) (*mcp.CallToolResult, echoOutput, error) {
		return nil, echoOutput{Reply: prefix + in.Message}, nil
	})
}

func connectMCPClient(t *testing.T, endpoint string, httpClient *http.Client) *mcp.ClientSession {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{
		Name:    "test-client",
		Version: "1.0.0",
	}, nil)
	transport := &mcp.StreamableClientTransport{
		Endpoint:   endpoint,
		HTTPClient: httpClient,
	}
	session, err := client.Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatalf("failed to connect MCP client to %s: %v", endpoint, err)
	}
	t.Cleanup(func() {
		_ = session.Close()
	})
	return session
}

type headerRoundTripper struct {
	base    http.RoundTripper
	headers http.Header
}

func (rt *headerRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	clone := req.Clone(req.Context())
	for k, vals := range rt.headers {
		for _, v := range vals {
			clone.Header.Add(k, v)
		}
	}
	base := rt.base
	if base == nil {
		base = http.DefaultTransport
	}
	return base.RoundTrip(clone)
}

func TestMCP_DefaultStatelessAutoCreate(t *testing.T) {
	h := New(HyperOption{
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel:    &OTelOption{Disabled: true},
	})

	srv := h.MCP("/mcp", MCPOption{})
	if srv == nil {
		t.Fatal("expected non-nil auto-created *mcp.Server")
	}
	addEchoTool(srv, "echo", "echo: ")

	ts := httptest.NewServer(h)
	defer ts.Close()

	session := connectMCPClient(t, ts.URL+"/mcp", ts.Client())

	initRes := session.InitializeResult()
	if initRes == nil || initRes.ServerInfo == nil {
		t.Fatal("expected non-nil InitializeResult.ServerInfo")
	}
	if initRes.ServerInfo.Name != "hyper-net" {
		t.Fatalf("expected default server name %q, got %q", "hyper-net", initRes.ServerInfo.Name)
	}
	if initRes.ServerInfo.Version != "1.0.0" {
		t.Fatalf("expected default server version %q, got %q", "1.0.0", initRes.ServerInfo.Version)
	}

	toolsRes, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatalf("ListTools failed: %v", err)
	}
	if len(toolsRes.Tools) != 1 || toolsRes.Tools[0].Name != "echo" {
		t.Fatalf("unexpected tools list: %+v", toolsRes.Tools)
	}

	callRes, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "echo",
		Arguments: map[string]any{"message": "hello"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if callRes.IsError {
		t.Fatalf("expected successful tool call, got error result: %+v", callRes)
	}
	if len(callRes.Content) == 0 {
		t.Fatal("expected non-empty tool result content")
	}
	textContent, ok := callRes.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("expected *mcp.TextContent, got %T", callRes.Content[0])
	}
	if !strings.Contains(textContent.Text, "echo: hello") {
		t.Fatalf("expected tool output to contain %q, got %q", "echo: hello", textContent.Text)
	}

	// Verify stateless mode: GET /mcp returns 405 Method Not Allowed and no session ID is required.
	getReq, err := http.NewRequest(http.MethodGet, ts.URL+"/mcp", nil)
	if err != nil {
		t.Fatalf("failed to create GET request: %v", err)
	}
	getReq.Header.Set("Accept", "text/event-stream")
	getResp, err := ts.Client().Do(getReq)
	if err != nil {
		t.Fatalf("GET /mcp failed: %v", err)
	}
	defer getResp.Body.Close()
	if getResp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("expected 405 in default stateless mode for GET /mcp, got %d", getResp.StatusCode)
	}
}

func TestMCP_IdentityResolution(t *testing.T) {
	t.Run("explicit name and version", func(t *testing.T) {
		h := New(HyperOption{
			OpenAPI: &OpenAPIOption{Title: "OpenAPI Title", Version: "2.0.0"},
			OTel:    &OTelOption{Disabled: true},
		})
		h.MCP("/mcp", MCPOption{Name: "custom-mcp", Version: "9.9.9"})
		ts := httptest.NewServer(h)
		defer ts.Close()

		session := connectMCPClient(t, ts.URL+"/mcp", ts.Client())
		info := session.InitializeResult().ServerInfo
		if info.Name != "custom-mcp" || info.Version != "9.9.9" {
			t.Fatalf("expected custom-mcp/9.9.9, got %s/%s", info.Name, info.Version)
		}
	})

	t.Run("reuses OpenAPI title and version", func(t *testing.T) {
		h := New(HyperOption{
			OpenAPI: &OpenAPIOption{Title: "Shop API", Version: "2.5.0"},
			OTel:    &OTelOption{Disabled: true},
		})
		h.MCP("/mcp", MCPOption{})
		ts := httptest.NewServer(h)
		defer ts.Close()

		session := connectMCPClient(t, ts.URL+"/mcp", ts.Client())
		info := session.InitializeResult().ServerInfo
		if info.Name != "Shop API" || info.Version != "2.5.0" {
			t.Fatalf("expected Shop API/2.5.0, got %s/%s", info.Name, info.Version)
		}
	})

	t.Run("reuses OTel service name and version", func(t *testing.T) {
		h := New(HyperOption{
			OpenAPI: &OpenAPIOption{Disabled: true},
			OTel: &OTelOption{
				ServiceName:    "orders-svc",
				ServiceVersion: "3.1.4",
				LogHandler:     slog.NewTextHandler(io.Discard, nil),
			},
		})
		defer h.Shutdown(context.Background())

		h.MCP("/mcp", MCPOption{})
		ts := httptest.NewServer(h)
		defer ts.Close()

		session := connectMCPClient(t, ts.URL+"/mcp", ts.Client())
		info := session.InitializeResult().ServerInfo
		if info.Name != "orders-svc" || info.Version != "3.1.4" {
			t.Fatalf("expected orders-svc/3.1.4, got %s/%s", info.Name, info.Version)
		}
	})
}

func TestMCP_StaticServer(t *testing.T) {
	h := New(HyperOption{
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel:    &OTelOption{Disabled: true},
	})

	existing := mcp.NewServer(&mcp.Implementation{Name: "static-srv", Version: "0.4.0"}, nil)
	addEchoTool(existing, "ping", "pong: ")

	returned := h.MCP("/mcp", MCPOption{Server: existing})
	if returned != existing {
		t.Fatal("expected h.MCP to return the provided opt.Server pointer")
	}

	ts := httptest.NewServer(h)
	defer ts.Close()

	session := connectMCPClient(t, ts.URL+"/mcp", ts.Client())
	if got := session.InitializeResult().ServerInfo.Name; got != "static-srv" {
		t.Fatalf("expected static-srv, got %q", got)
	}
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "ping",
		Arguments: map[string]any{"message": "ok"},
	})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	tc := res.Content[0].(*mcp.TextContent)
	if !strings.Contains(tc.Text, "pong: ok") {
		t.Fatalf("unexpected reply: %q", tc.Text)
	}
}

func TestMCP_DynamicGetServer(t *testing.T) {
	h := New(HyperOption{
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel:    &OTelOption{Disabled: true},
	})

	alphaSrv := mcp.NewServer(&mcp.Implementation{Name: "tenant-alpha", Version: "1.0.0"}, nil)
	addEchoTool(alphaSrv, "alpha_tool", "alpha: ")

	betaSrv := mcp.NewServer(&mcp.Implementation{Name: "tenant-beta", Version: "1.0.0"}, nil)
	addEchoTool(betaSrv, "beta_tool", "beta: ")

	fallbackSrv := mcp.NewServer(&mcp.Implementation{Name: "ignored", Version: "1.0.0"}, nil)

	returned := h.MCP("/mcp", MCPOption{
		Server: fallbackSrv, // GetServer must take precedence over Server
		GetServer: func(r *http.Request) *mcp.Server {
			switch r.Header.Get("X-Tenant") {
			case "alpha":
				return alphaSrv
			case "beta":
				return betaSrv
			default:
				return nil
			}
		},
	})
	if returned != nil {
		t.Fatalf("expected nil return when GetServer is set, got %v", returned)
	}

	ts := httptest.NewServer(h)
	defer ts.Close()

	alphaClient := &http.Client{
		Transport: &headerRoundTripper{
			base:    ts.Client().Transport,
			headers: http.Header{"X-Tenant": []string{"alpha"}},
		},
	}
	alphaSession := connectMCPClient(t, ts.URL+"/mcp", alphaClient)
	if got := alphaSession.InitializeResult().ServerInfo.Name; got != "tenant-alpha" {
		t.Fatalf("expected tenant-alpha, got %q", got)
	}
	alphaTools, err := alphaSession.ListTools(context.Background(), nil)
	if err != nil || len(alphaTools.Tools) != 1 || alphaTools.Tools[0].Name != "alpha_tool" {
		t.Fatalf("unexpected alpha tools: %+v, err=%v", alphaTools, err)
	}

	betaClient := &http.Client{
		Transport: &headerRoundTripper{
			base:    ts.Client().Transport,
			headers: http.Header{"X-Tenant": []string{"beta"}},
		},
	}
	betaSession := connectMCPClient(t, ts.URL+"/mcp", betaClient)
	if got := betaSession.InitializeResult().ServerInfo.Name; got != "tenant-beta" {
		t.Fatalf("expected tenant-beta, got %q", got)
	}
	betaTools, err := betaSession.ListTools(context.Background(), nil)
	if err != nil || len(betaTools.Tools) != 1 || betaTools.Tools[0].Name != "beta_tool" {
		t.Fatalf("unexpected beta tools: %+v, err=%v", betaTools, err)
	}

	// Unknown tenant returns nil from GetServer -> 400 Bad Request from SDK.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("POST /mcp failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 when GetServer returns nil, got %d", resp.StatusCode)
	}
}

func TestMCP_MiddlewaresOrderAndContextPropagation(t *testing.T) {
	type ctxKey struct{}

	var (
		mu    sync.Mutex
		order []string
	)
	record := func(step string) {
		mu.Lock()
		order = append(order, step)
		mu.Unlock()
	}

	rootMW := MiddlewareFunc(func(next HandlerFunc) HandlerFunc {
		return func(c *Context) {
			record("root-before")
			c.Context = context.WithValue(c.Context, ctxKey{}, "from-root")
			next(c)
			record("root-after")
		}
	})
	mw1 := MiddlewareFunc(func(next HandlerFunc) HandlerFunc {
		return func(c *Context) {
			record("mw1-before")
			prev, _ := c.Context.Value(ctxKey{}).(string)
			c.Context = context.WithValue(c.Context, ctxKey{}, prev+"+mw1")
			next(c)
			record("mw1-after")
		}
	})
	mw2 := MiddlewareFunc(func(next HandlerFunc) HandlerFunc {
		return func(c *Context) {
			record("mw2-before")
			prev, _ := c.Context.Value(ctxKey{}).(string)
			c.Context = context.WithValue(c.Context, ctxKey{}, prev+"+mw2")
			next(c)
			record("mw2-after")
		}
	})
	authMW := MiddlewareFunc(func(next HandlerFunc) HandlerFunc {
		return func(c *Context) {
			if c.Req.Header.Get("X-Block") == "1" {
				c.Status(http.StatusUnauthorized)
				_, _ = c.Text([]byte("blocked"))
				return
			}
			next(c)
		}
	})

	h := New(HyperOption{
		Middlewares: []Middleware{rootMW},
		OpenAPI:     &OpenAPIOption{Disabled: true},
		OTel:        &OTelOption{Disabled: true},
	})

	var gotCtxVal string
	srv := h.MCP("/mcp-multi", MCPOption{}, mw1, mw2, authMW)
	mcp.AddTool(srv, &mcp.Tool{Name: "ctx_echo"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, echoOutput, error) {
		record("tool")
		val, _ := ctx.Value(ctxKey{}).(string)
		gotCtxVal = val
		return nil, echoOutput{Reply: val}, nil
	})

	// Also mount with 0 and 1 middlewares to verify all arities work.
	srv0 := h.MCP("/mcp-zero", MCPOption{})
	addEchoTool(srv0, "echo0", "0: ")
	srv1 := h.MCP("/mcp-one", MCPOption{}, mw1)
	addEchoTool(srv1, "echo1", "1: ")

	ts := httptest.NewServer(h)
	defer ts.Close()

	// Verify 0 and 1 middleware endpoints work.
	s0 := connectMCPClient(t, ts.URL+"/mcp-zero", ts.Client())
	if _, err := s0.CallTool(context.Background(), &mcp.CallToolParams{Name: "echo0", Arguments: map[string]any{"message": "a"}}); err != nil {
		t.Fatalf("0-middleware CallTool failed: %v", err)
	}
	s1 := connectMCPClient(t, ts.URL+"/mcp-one", ts.Client())
	if _, err := s1.CallTool(context.Background(), &mcp.CallToolParams{Name: "echo1", Arguments: map[string]any{"message": "b"}}); err != nil {
		t.Fatalf("1-middleware CallTool failed: %v", err)
	}

	// Verify multi-middleware onion order and context propagation on CallTool.
	session := connectMCPClient(t, ts.URL+"/mcp-multi", ts.Client())
	mu.Lock()
	order = nil
	mu.Unlock()

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "ctx_echo"})
	if err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}
	if gotCtxVal != "from-root+mw1+mw2" {
		t.Fatalf("expected propagated context value %q, got %q", "from-root+mw1+mw2", gotCtxVal)
	}
	if !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "from-root+mw1+mw2") {
		t.Fatalf("unexpected tool response: %+v", res.Content[0])
	}

	expectedOrder := []string{"root-before", "mw1-before", "mw2-before", "tool", "mw2-after", "mw1-after", "root-after"}
	mu.Lock()
	gotOrder := append([]string(nil), order...)
	mu.Unlock()
	if !reflect.DeepEqual(gotOrder, expectedOrder) {
		t.Fatalf("expected middleware order %v, got %v", expectedOrder, gotOrder)
	}

	// Verify short-circuiting middleware blocks request.
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp-multi", strings.NewReader(`{}`))
	req.Header.Set("X-Block", "1")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("blocked request failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 from short-circuit middleware, got %d", resp.StatusCode)
	}
}

func TestMCP_GroupAndMount(t *testing.T) {
	var events []string
	var mu sync.Mutex
	addEvent := func(e string) {
		mu.Lock()
		events = append(events, e)
		mu.Unlock()
	}

	root := New(HyperOption{
		Middlewares: []Middleware{
			MiddlewareFunc(func(next HandlerFunc) HandlerFunc {
				return func(c *Context) {
					addEvent("root")
					next(c)
				}
			}),
		},
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel:    &OTelOption{Disabled: true},
	})

	sub := New(HyperOption{
		Group: "/api",
		Middlewares: []Middleware{
			MiddlewareFunc(func(next HandlerFunc) HandlerFunc {
				return func(c *Context) {
					addEvent("sub")
					next(c)
				}
			}),
		},
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel:    &OTelOption{Disabled: true},
	})

	srv := sub.MCP("/mcp", MCPOption{}, MiddlewareFunc(func(next HandlerFunc) HandlerFunc {
		return func(c *Context) {
			addEvent("route")
			next(c)
		}
	}))
	addEchoTool(srv, "mounted_echo", "mounted: ")

	root.Mount(sub)

	ts := httptest.NewServer(root)
	defer ts.Close()

	session := connectMCPClient(t, ts.URL+"/api/mcp", ts.Client())
	mu.Lock()
	events = nil
	mu.Unlock()

	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "mounted_echo",
		Arguments: map[string]any{"message": "works"},
	})
	if err != nil {
		t.Fatalf("CallTool on mounted MCP failed: %v", err)
	}
	if !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "mounted: works") {
		t.Fatalf("unexpected mounted tool result: %+v", res.Content[0])
	}

	mu.Lock()
	gotEvents := append([]string(nil), events...)
	mu.Unlock()
	if !reflect.DeepEqual(gotEvents, []string{"root", "sub", "route"}) {
		t.Fatalf("expected events [root sub route], got %v", gotEvents)
	}
}

func TestMCP_OTelContextPropagation(t *testing.T) {
	h := New(HyperOption{
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel: &OTelOption{
			ServiceName: "mcp-otel-test",
			LogHandler:  slog.NewTextHandler(io.Discard, nil),
		},
	})
	defer h.Shutdown(context.Background())

	var (
		mu          sync.Mutex
		gotTraceID  string
		gotSpanOK   bool
	)
	srv := h.MCP("/mcp", MCPOption{})
	mcp.AddTool(srv, &mcp.Tool{Name: "trace_check"}, func(ctx context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, echoOutput, error) {
		sc := trace.SpanFromContext(ctx).SpanContext()
		mu.Lock()
		gotSpanOK = sc.IsValid()
		gotTraceID = sc.TraceID().String()
		mu.Unlock()
		return nil, echoOutput{Reply: sc.TraceID().String()}, nil
	})

	ts := httptest.NewServer(h)
	defer ts.Close()

	const expectedTraceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	const traceparent = "00-" + expectedTraceID + "-00f067aa0ba902b7-01"

	httpClient := &http.Client{
		Transport: &headerRoundTripper{
			base:    ts.Client().Transport,
			headers: http.Header{"Traceparent": []string{traceparent}},
		},
	}

	session := connectMCPClient(t, ts.URL+"/mcp", httpClient)
	if _, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "trace_check"}); err != nil {
		t.Fatalf("CallTool failed: %v", err)
	}

	mu.Lock()
	spanOK := gotSpanOK
	traceID := gotTraceID
	mu.Unlock()

	if !spanOK {
		t.Fatal("expected valid OTel SpanContext inside MCP tool handler")
	}
	if traceID != expectedTraceID {
		t.Fatalf("expected propagated trace ID %q, got %q", expectedTraceID, traceID)
	}
}

func TestMCP_MethodsAndOpenAPIExclusion(t *testing.T) {
	h := New(HyperOption{
		OTel: &OTelOption{Disabled: true},
	})

	h.Get("/ping", func(c *Context) {
		_, _ = c.Text([]byte("pong"))
	})

	corsMW := MiddlewareFunc(func(next HandlerFunc) HandlerFunc {
		return func(c *Context) {
			if c.Req.Method == http.MethodOptions {
				c.Header.Set("Access-Control-Allow-Methods", "GET, POST, DELETE, OPTIONS")
				c.Status(http.StatusNoContent)
				return
			}
			next(c)
		}
	})
	h.MCP("/mcp", MCPOption{}, corsMW)

	// PUT and PATCH must not be registered -> 405 Method Not Allowed.
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		req := httptest.NewRequest(method, "/mcp", nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("expected 405 for %s /mcp, got %d", method, rec.Code)
		}
	}

	// OPTIONS must be registered and reach route middleware.
	optReq := httptest.NewRequest(http.MethodOptions, "/mcp", nil)
	optRec := httptest.NewRecorder()
	h.ServeHTTP(optRec, optReq)
	if optRec.Code != http.StatusNoContent {
		t.Fatalf("expected 204 for OPTIONS /mcp via middleware, got %d", optRec.Code)
	}

	// OpenAPI spec must include /ping and must NOT include /mcp.
	oapiReq := httptest.NewRequest(http.MethodGet, "/openapi.json", nil)
	oapiRec := httptest.NewRecorder()
	h.ServeHTTP(oapiRec, oapiReq)
	if oapiRec.Code != http.StatusOK {
		t.Fatalf("expected 200 for /openapi.json, got %d", oapiRec.Code)
	}
	var doc struct {
		Paths map[string]any `json:"paths"`
	}
	if err := json.Unmarshal(oapiRec.Body.Bytes(), &doc); err != nil {
		t.Fatalf("failed to parse openapi.json: %v", err)
	}
	if _, exists := doc.Paths["/ping"]; !exists {
		t.Fatalf("expected /ping in OpenAPI paths, got %v", doc.Paths)
	}
	if _, exists := doc.Paths["/mcp"]; exists {
		t.Fatalf("expected /mcp to be excluded from OpenAPI paths, got %v", doc.Paths)
	}
}

func TestMCP_StreamableOptionsShallowCopyAndLoggerInjection(t *testing.T) {
	h := New(HyperOption{
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel: &OTelOption{
			ServiceName: "mcp-log-test",
			LogHandler:  slog.NewTextHandler(io.Discard, nil),
		},
	})
	defer h.Shutdown(context.Background())

	// Default options: Stateless=true, Logger=h.Logger().
	defaultOpts := h.resolveStreamableOptions(nil)
	if !defaultOpts.Stateless {
		t.Fatal("expected default StreamableHTTPOptions.Stateless to be true")
	}
	if defaultOpts.Logger != h.Logger() {
		t.Fatal("expected default StreamableHTTPOptions.Logger to equal h.Logger()")
	}

	// Explicit Stateless: false with Logger: nil -> shallow copy preserves Stateless=false and injects h.Logger().
	callerOpts := &mcp.StreamableHTTPOptions{
		Stateless: false,
	}
	resolved := h.resolveStreamableOptions(callerOpts)
	if resolved.Stateless {
		t.Fatal("expected explicit Stateless=false to be preserved")
	}
	if resolved.Logger != h.Logger() {
		t.Fatal("expected h.Logger() to be injected when callerOpts.Logger is nil")
	}
	if callerOpts.Logger != nil {
		t.Fatal("expected caller's StreamableOptions.Logger to remain nil (shallow copy)")
	}

	// Explicit Logger must NOT be overwritten.
	customLogger := slog.New(slog.NewTextHandler(io.Discard, nil))
	withCustomLogger := h.resolveStreamableOptions(&mcp.StreamableHTTPOptions{
		Logger: customLogger,
	})
	if withCustomLogger.Logger != customLogger {
		t.Fatal("expected explicit StreamableOptions.Logger to be preserved")
	}

	srv := h.MCP("/mcp", MCPOption{
		StreamableOptions: callerOpts,
	})
	addEchoTool(srv, "echo", "stateful: ")

	// Caller's struct must still not be mutated after h.MCP.
	if callerOpts.Logger != nil {
		t.Fatal("expected caller's StreamableOptions.Logger to remain nil after h.MCP")
	}

	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)

	// Verify stateful mode was preserved: initialize response includes Mcp-Session-Id header.
	initBody := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1.0"}}}`
	req, _ := http.NewRequest(http.MethodPost, ts.URL+"/mcp", strings.NewReader(initBody))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := ts.Client().Do(req)
	if err != nil {
		t.Fatalf("initialize POST failed: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on stateful initialize, got %d", resp.StatusCode)
	}
	if sessionID := resp.Header.Get("Mcp-Session-Id"); sessionID == "" {
		t.Fatal("expected Mcp-Session-Id header when StreamableOptions.Stateless is explicitly false")
	}

	// Also verify stateful client works end-to-end (t.Cleanup closes session before ts.Close).
	session := connectMCPClient(t, ts.URL+"/mcp", ts.Client())
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{
		Name:      "echo",
		Arguments: map[string]any{"message": "session"},
	})
	if err != nil {
		t.Fatalf("stateful CallTool failed: %v", err)
	}
	if !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "stateful: session") {
		t.Fatalf("unexpected stateful reply: %+v", res.Content[0])
	}
	_ = session.Close()
}

func TestMCP_WriteDeadlineClearedForStreaming(t *testing.T) {
	h := New(HyperOption{
		OpenAPI: &OpenAPIOption{Disabled: true},
		OTel:    &OTelOption{Disabled: true},
	})

	srv := h.MCP("/mcp", MCPOption{})
	mcp.AddTool(srv, &mcp.Tool{Name: "slow_tool"}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, echoOutput, error) {
		time.Sleep(150 * time.Millisecond)
		return nil, echoOutput{Reply: "completed-after-write-timeout"}, nil
	})

	// Regular REST route on the same server should still be subject to WriteTimeout.
	h.Get("/slow-rest", func(c *Context) {
		time.Sleep(150 * time.Millisecond)
		_, _ = c.Text([]byte("too-late"))
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("failed to listen: %v", err)
	}
	httpSrv := &http.Server{
		Handler:      h,
		WriteTimeout: 60 * time.Millisecond,
	}
	go func() {
		_ = httpSrv.Serve(ln)
	}()
	defer func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(ctx)
	}()

	baseURL := "http://" + ln.Addr().String()

	// MCP slow tool must succeed despite 60ms WriteTimeout.
	session := connectMCPClient(t, baseURL+"/mcp", &http.Client{Timeout: 5 * time.Second})
	res, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "slow_tool"})
	if err != nil {
		t.Fatalf("slow MCP tool should survive server WriteTimeout, got err: %v", err)
	}
	if !strings.Contains(res.Content[0].(*mcp.TextContent).Text, "completed-after-write-timeout") {
		t.Fatalf("unexpected slow tool output: %+v", res.Content[0])
	}

	// Regular REST route should still fail due to WriteTimeout (EOF / connection reset).
	restResp, restErr := (&http.Client{Timeout: 2 * time.Second}).Get(baseURL + "/slow-rest")
	if restErr == nil {
		body, readErr := io.ReadAll(restResp.Body)
		restResp.Body.Close()
		if readErr == nil && string(body) == "too-late" {
			t.Fatal("expected regular REST route to still be subject to server WriteTimeout")
		}
	}
}
