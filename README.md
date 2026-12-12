<div align="center">

# Hyper Net

**A lightweight, low-allocation Go HTTP framework built on `net/http.ServeMux` — with batteries-included OpenAPI 3.1, Streamable HTTP MCP, OpenTelemetry three pillars, and graceful shutdown.**

[![Go Version](https://img.shields.io/github/go-mod/go-version/AkaraChen/hyper-net?logo=go)](https://go.dev/)
[![Go Reference](https://pkg.go.dev/badge/github.com/AkaraChen/hyper-net/hyper.svg)](https://pkg.go.dev/github.com/AkaraChen/hyper-net/hyper)
[![Version](https://img.shields.io/github/v/tag/AkaraChen/hyper-net?sort=semver&label=version)](https://github.com/AkaraChen/hyper-net/tags)

English | [简体中文](./README.zh-CN.md)

</div>

---

## Why Hyper Net?

Hyper Net does not reinvent `net/http` or upstream SDKs. Instead, it provides a thin, composable, low-allocation layer on top of Go's standard `http.ServeMux` and best-in-class official libraries:

| Capability | Powered By | Highlights |
| :--- | :--- | :--- |
| **Routing & Groups** | `net/http.ServeMux` | Standard Go 1.22+ path patterns (`{id}`, `{path...}`, `{$}`), sub-router `Mount` with route flattening |
| **Low-Allocation `Context`** | `sync.Pool` + inline structs | Pooled request context & response writer, lazy `Query()` / `Cookies()`, ergonomic JSON/text/header/cookie/IP helpers |
| **Onion Middlewares** | `hyper.Middleware` | Registration-time pre-assembled chains, built-in `slog` logger & panic recovery, seamless `net/http` interop |
| **OpenAPI 3.1 & Docs** | [Huma v2](https://huma.rocks/) | Auto-served `/docs`, `/openapi.json`, `/openapi.yaml`; strongly-typed handlers + auto-merged classic & mounted routes |
| **Streamable HTTP MCP** | [Official MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) | Route-level `h.MCP(...)`, default Stateless mode, streaming write-deadline safety, zero overhead when unused |
| **OpenTelemetry Three Pillars** | Official OTel Go SDK + `otelhttp` | Traces, Metrics, and `slog` Logs over OTLP/HTTP; zero-network local mode by default; low-cardinality `http.route` |
| **Graceful Shutdown** | `http.Server.Shutdown` | Signal-aware `Start` / `StartContext` with sane timeouts and automatic telemetry flush |

---

## Installation

Requires **Go 1.25+**.

```bash
go get github.com/AkaraChen/hyper-net
```

---

## Quick Start

```go
package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/AkaraChen/hyper-net/hyper"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type GreetInput struct {
	Name  string `path:"name" doc:"Name to greet"`
	Upper bool   `query:"upper" doc:"Uppercase the greeting"`
}

type GreetOutput struct {
	Body struct {
		Message string `json:"message" doc:"Greeting message"`
	}
}

type EchoInput struct {
	Message string `json:"message"`
}

type EchoOutput struct {
	Reply string `json:"reply"`
}

func main() {
	server := hyper.New(hyper.HyperOption{
		Middlewares: []hyper.Middleware{
			hyper.NewLogger(nil),
			hyper.NewEnvironmentContextMiddleware("dev"),
		},
		OpenAPI: &hyper.OpenAPIOption{
			Title:   "Hyper Net API",
			Version: "1.0.0",
		},
	})

	// 1. Classic net/http-style route
	server.Get("/health", func(c *hyper.Context) {
		_ = c.JSON(map[string]any{
			"status": "ok",
			"env":    hyper.EnvironmentFromContext(c),
		})
	})

	// 2. Strongly-typed OpenAPI 3.1 route (Huma v2)
	hyper.Get(server, "/greet/{name}", func(ctx context.Context, in *GreetInput) (*GreetOutput, error) {
		slog.InfoContext(ctx, "greeting user", slog.String("name", in.Name))
		out := &GreetOutput{}
		out.Body.Message = fmt.Sprintf("Hello, %s!", in.Name)
		return out, nil
	})

	// 3. Route-level Streamable HTTP MCP endpoint (Stateless by default)
	mcpServer := server.MCP("/mcp", hyper.MCPOption{})
	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "echo",
		Description: "Echo input message",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in EchoInput) (*mcp.CallToolResult, EchoOutput, error) {
		return nil, EchoOutput{Reply: "echo: " + in.Message}, nil
	})

	// Serves /docs, /openapi.json, /health, /greet/{name}, and /mcp
	server.Start(":8080")
}
```

---

## Routing & Groups

Hyper Net registers routes directly onto `http.ServeMux` using Go 1.22+ method and wildcard syntax (`{id}`, `{path...}`, `{$}`):

- **HTTP methods**: `Get`, `Post`, `Put`, `Delete`, `Patch`, `Head`, `Options`, `Trace`, `Connect`, and `All` (registers all 9 methods).
- **Per-route middlewares**: every method accepts trailing `middlewares ...hyper.Middleware`, pre-assembled at registration time.
- **Route groups & `Mount`**: create a grouped `*hyper.Hyper` with `HyperOption{Group: "/v1"}` and attach it to a parent via `server.Mount(v1)`. Classic routes are flattened onto ancestor muxes for fast dispatch and synced into the root OpenAPI spec.

```go
root := hyper.New(hyper.HyperOption{})

v1 := hyper.New(hyper.HyperOption{
	Group: "/v1",
	Middlewares: []hyper.Middleware{
		authMiddleware,
	},
})

v1.Get("/users/{id}", func(c *hyper.Context) {
	id := c.PathValue("id")
	_ = c.JSON(map[string]string{"id": id})
})

// Nested sub-groups are also supported
admin := hyper.New(hyper.HyperOption{Group: "/admin"})
admin.Post("/reindex", func(c *hyper.Context) {
	c.Status(http.StatusAccepted).Text([]byte("queued"))
})
v1.Mount(admin)

root.Mount(v1)
// Registers /v1/users/{id} and /v1/admin/reindex
```

---

## `Context` Helpers

`*hyper.Context` embeds `context.Context` and wraps `Writer` (`http.ResponseWriter`), `Req` (`*http.Request`), `Header` (`*hyper.Header`), `Body` (`*hyper.Body`), and `Method` (`string`). Context instances are pooled per request and parse `Query()` and `Cookies()` lazily on first call.

| Category | Method / Field | Description |
| :--- | :--- | :--- |
| **Routing & Request** | `c.PathValue(name)` | Returns a `ServeMux` path parameter (`r.PathValue`) |
| | `c.Query()` | Lazily parses and caches `url.Values` on first call |
| | `c.Cookies()` | Lazily parses and caches `[]*http.Cookie` on first call |
| | `c.FormValue(key)` / `c.FormFile(key)` | Reads form fields and multipart uploaded files |
| | `c.Body.Text()` | Reads the request body as a `string` |
| | `c.Header.Get(name)` | Reads a request header |
| | `c.IP()` | Returns client IP(s) from `RemoteAddr` (IPv4/IPv6) and `X-Forwarded-For` |
| **Response** | `c.Status(code)` | Writes HTTP status code and returns `*Context` for chaining |
| | `c.Text(data)` | Writes raw `[]byte` to the response writer |
| | `c.JSON(data)` / `c.Body.Json(data)` | Sets `Content-Type: application/json` and JSON-encodes `data` |
| | `c.Header.Set` / `Append` / `Del` | Sets, comma-appends, or deletes response headers |
| | `c.SetCookie(name, value, *CookieOptions)` | Sets a `Set-Cookie` response header |
| | `c.Redirect(url, permanent)` | Redirects with `301 Moved Permanently` (`true`) or `302 Found` (`false`) |
| | `c.Download(filename)` | Sets `Content-Disposition: attachment; filename=<filename>` |

Common HTTP header names and MIME types are also exported as constants (e.g., `hyper.HeaderContentType`, `hyper.HeaderAuthorization`, `hyper.MIMEApplicationJSON`, `hyper.MIMETextPlain`).

```go
server.Get("/export", func(c *hyper.Context) {
	format := c.Query().Get("format")
	c.SetCookie("last_export", format, &hyper.CookieOptions{
		Path:     "/",
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
	c.Download("report.txt")
	c.Header.Set(hyper.HeaderContentType, hyper.MIMETextPlain)
	_, _ = c.Status(http.StatusOK).Text([]byte("report data"))
})
```

---

## Onion Middlewares & `net/http` Interop

Middlewares execute in **onion order**: the first middleware in the slice runs outermost (before inner middlewares on the way in, and after them on the way out).

### Writing Middlewares

Implement `hyper.Middleware` (`Handler(HandlerFunc) HandlerFunc`) or use `hyper.MiddlewareFunc`:

```go
requestID := hyper.MiddlewareFunc(func(next hyper.HandlerFunc) hyper.HandlerFunc {
	return func(c *hyper.Context) {
		c.Header.Set("X-Request-ID", "req-123")
		next(c)
	}
})
```

### Built-in Middlewares

- **`hyper.NewLogger(l *slog.Logger)`** (or `hyper.Logger{}`): logs completed requests (`method`, `path`, `route`, `status`, `duration`, `host`) using `slog` (`Error` level for `5xx`, `Info` otherwise) and recovers panics with `500 Internal Server Error`. Passing `nil` uses `slog.Default()` at request time, automatically picking up the OTel-bridged logger.
- **`hyper.NewEnvironmentContextMiddleware(env string)`**: attaches an environment label to `c.Context` with zero per-request allocations; read it back with `hyper.EnvironmentFromContext(ctx)`.

### Standard `net/http` Interoperability

Reuse any standard `net/http` handler or middleware without rewriting it:

```go
// 1. Adapt standard func(http.Handler) http.Handler into a hyper.MiddlewareFunc
cors := hyper.HTTPMiddleware(func(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		next.ServeHTTP(w, r)
	})
})

server := hyper.New(hyper.HyperOption{
	Middlewares: []hyper.Middleware{cors, hyper.NewLogger(nil)},
})

// 2. Adapt any http.Handler into a hyper.HandlerFunc
server.Get("/static/{path...}", hyper.HTTPHandlerIntoHyper(
	http.StripPrefix("/static/", http.FileServer(http.Dir("./public"))),
))
```

`*hyper.Hyper` also implements `http.Handler`, so you can pass it to any standard `http.Server`, `httptest.NewServer`, or reverse proxy.

---

## OpenAPI 3.1 & Huma v2

Root `hyper.New(...)` instances automatically initialize [Huma v2](https://huma.rocks/) (`humago`), serving:

- `GET /docs` — interactive API documentation UI
- `GET /openapi.json` and `GET /openapi.yaml` — generated OpenAPI 3.1 specification

### `OpenAPIOption`

| Field | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `Title` | `string` | `"Hyper Net API"` | OpenAPI `info.title` (also reused as fallback service name for OTel & MCP) |
| `Version` | `string` | `"1.0.0"` | OpenAPI `info.version` (also reused as fallback version for OTel & MCP) |
| `DocsPath` | `string` | `"/docs"` | Path for the interactive docs UI |
| `OpenAPIPath` | `string` | `"/openapi"` | Base path for `/openapi.json` and `/openapi.yaml` |
| `Disabled` | `bool` | `false` | Disables Huma / OpenAPI initialization completely |

### Typed Handlers & Classic Route Merging

Register strongly-typed endpoints with automatic schema generation and request validation using `hyper.Get`, `hyper.Post`, `hyper.Put`, `hyper.Patch`, `hyper.Delete`, `hyper.Head`, or `hyper.Register` (or access the underlying `huma.API` directly via `server.API()`):

```go
type CreateItemInput struct {
	Body struct {
		Name string `json:"name" minLength:"1" doc:"Item name"`
	}
}

type CreateItemOutput struct {
	Body struct {
		ID   string `json:"id"`
		Name string `json:"name"`
	}
}

server := hyper.New(hyper.HyperOption{
	OpenAPI: &hyper.OpenAPIOption{
		Title:   "Inventory API",
		Version: "2.0.0",
	},
})

hyper.Post(server, "/items", func(ctx context.Context, in *CreateItemInput) (*CreateItemOutput, error) {
	out := &CreateItemOutput{}
	out.Body.ID = "item_1"
	out.Body.Name = in.Body.Name
	return out, nil
})
```

Classic routes registered with `server.Get`/`Post`/... and mounted sub-groups (`server.Mount(v1)`) are automatically merged into the root OpenAPI document, including path parameter extraction.

---

## Streamable HTTP MCP (`h.MCP`)

Mount a Model Context Protocol (MCP) Streamable HTTP endpoint at any route using the official [`github.com/modelcontextprotocol/go-sdk/mcp`](https://github.com/modelcontextprotocol/go-sdk) — with zero overhead on servers that do not call `MCP`:

```go
func (h *Hyper) MCP(path string, opt MCPOption, middlewares ...Middleware) *mcp.Server
```

### `MCPOption`

| Field | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `Server` | `*mcp.Server` | `nil` | Mounts an existing `*mcp.Server` statically (ignored if `GetServer` is set; `MCP` returns `opt.Server`) |
| `GetServer` | `func(*http.Request) *mcp.Server` | `nil` | Resolves `*mcp.Server` dynamically per request (e.g. multi-tenant); takes precedence over `Server`; `MCP` returns `nil` |
| `Name` | `string` | OTel / OpenAPI name or `"hyper-net"` | `mcp.Implementation.Name` when auto-creating a server |
| `Version` | `string` | OTel / OpenAPI version or `"1.0.0"` | `mcp.Implementation.Version` when auto-creating a server |
| `StreamableOptions` | `*mcp.StreamableHTTPOptions` | `Stateless: true`, `Logger: h.Logger()` | Passed to `mcp.NewStreamableHTTPHandler`; shallow-copied when non-nil and `Logger` filled with `h.Logger()` if `nil` |
| `ServerOptions` | `*mcp.ServerOptions` | `nil` | Passed to `mcp.NewServer` when auto-creating a server |

### Key Behaviors

- **Three server modes**:
  1. **Auto-create** (`Server == nil && GetServer == nil`): creates and returns `*mcp.Server`, ready for `mcp.AddTool`, `(*mcp.Server).AddResource`, and `(*mcp.Server).AddPrompt`.
  2. **Static server** (`opt.Server != nil`): mounts your pre-configured `*mcp.Server` and returns it.
  3. **Dynamic multi-tenant** (`opt.GetServer != nil`): resolves a `*mcp.Server` per `*http.Request` (`MCP` returns `nil`).
- **Stateless by default**: when `StreamableOptions` is `nil`, `Stateless: true` is enabled out of the box for horizontal scalability. Pass `&mcp.StreamableHTTPOptions{Stateless: false}` for stateful sessions.
- **Streaming-safe timeouts**: clears the per-request write deadline via `http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{})` so `StartContext`'s 60s `WriteTimeout` does not terminate long-lived MCP streams/SSE, without relaxing timeouts on regular REST routes.
- **Clean routing & OpenAPI**: registers only `GET`, `POST`, `DELETE`, and `OPTIONS`, and excludes the MCP path from `/openapi.json`.
- **Full middleware & OTel integration**: supports route-level `middlewares...`, root `Middlewares`, `Group`/`Mount`, and W3C trace context propagation.

```go
// Auto-created stateless MCP server with route-level auth middleware
srv := server.MCP("/mcp", hyper.MCPOption{
	Name:    "my-mcp",
	Version: "1.0.0",
}, bearerAuthMiddleware)

mcp.AddTool(srv, &mcp.Tool{
	Name:        "ping",
	Description: "Health check tool",
}, func(_ context.Context, _ *mcp.CallToolRequest, _ struct{}) (*mcp.CallToolResult, map[string]string, error) {
	return nil, map[string]string{"status": "pong"}, nil
})

// Dynamic per-tenant MCP server
server.MCP("/tenants/mcp", hyper.MCPOption{
	GetServer: func(r *http.Request) *mcp.Server {
		return tenantRegistry.ServerFor(r.Header.Get("X-Tenant-ID"))
	},
})
```

---

## OpenTelemetry Three Pillars

Root `hyper.New(...)` instances configure OpenTelemetry **Traces**, **Metrics**, and **Logs**, install the global W3C composite propagator (`hyper.Propagator` = `TraceContext` + `Baggage`), and wrap the root handler once with `otelhttp` — recording low-cardinality `http.route` on spans and HTTP server metrics while leaving unmatched `404` paths unattributed.

### Operating Modes

1. **Zero-network local mode (default)**: when no OTLP endpoint is set, local providers run with zero outbound network traffic. Inbound W3C `traceparent` headers are extracted (or new `trace_id`/`span_id` generated) and automatically injected into `slog` log records.
2. **OTLP/HTTP export mode**: set `OTel.Endpoint` or `OTEL_EXPORTER_OTLP_ENDPOINT` (or per-signal env vars). Non-blocking batch processors and periodic metric readers run with retries disabled and 30s rate-limited error reporting so collector outages never stall requests.
3. **Disabled mode**: set `OTel.Disabled = true` or `OTEL_SDK_DISABLED=true`.

### `OTelOption`

| Field | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `ServiceName` | `string` | `OTEL_SERVICE_NAME` → `OpenAPI.Title` → `"hyper-net"` | OpenTelemetry `service.name` resource attribute |
| `ServiceVersion` | `string` | `OpenAPI.Version` | OpenTelemetry `service.version` resource attribute |
| `Endpoint` | `string` | `""` | Base OTLP/HTTP endpoint (e.g. `http://localhost:4318`); appends `/v1/{traces,metrics,logs}` |
| `ExportTimeout` | `time.Duration` | `5s` | Per-export HTTP timeout |
| `MetricInterval` | `time.Duration` | `15s` | Periodic metric reader export interval |
| `QueueSize` | `int` | `2048` | Max batch queue size for traces and logs |
| `LogHandler` | `slog.Handler` | `slog.Default().Handler()` | Custom local `slog.Handler` wrapped with trace attributes (and bridged to OTel logs when exporting) |
| `Disabled` | `bool` | `false` | Disables OpenTelemetry initialization completely |

### Supported Environment Variables

| Variable | Effect |
| :--- | :--- |
| `OTEL_SDK_DISABLED=true` | Disables OpenTelemetry completely |
| `OTEL_SERVICE_NAME` | Sets `service.name` when `OTelOption.ServiceName` is empty |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | Base OTLP/HTTP endpoint for all three signals |
| `OTEL_EXPORTER_OTLP_{TRACES,METRICS,LOGS}_ENDPOINT` | Per-signal OTLP/HTTP endpoint override |
| `OTEL_{TRACES,METRICS,LOGS}_EXPORTER=none` | Disables OTLP export for a specific signal |

```go
server := hyper.New(hyper.HyperOption{
	Middlewares: []hyper.Middleware{
		hyper.NewLogger(nil),
	},
	OTel: &hyper.OTelOption{
		ServiceName:    "orders-api",
		ServiceVersion: "1.2.0",
		Endpoint:       "http://localhost:4318",
	},
})

// Inspect providers or use the OTel-wired *slog.Logger directly
tel := server.Telemetry() // TracerProvider, MeterProvider, LoggerProvider, Logger, Exporting
logger := server.Logger()
```

---

## Graceful Shutdown

`Start` and `StartContext` run an `http.Server` with production-ready timeouts, listen for `SIGINT`/`SIGTERM` (or context cancellation), drain in-flight HTTP requests, and flush OpenTelemetry providers automatically:

| Method | Behavior |
| :--- | :--- |
| `server.Start(addr)` | Runs `StartContext(context.Background(), addr)` and exits with status `1` on error |
| `server.StartContext(ctx, addr)` | Blocks until `ctx` is canceled or `SIGINT`/`SIGTERM` is received; drains HTTP (`10s` timeout) and flushes OTel (`5s` timeout); returns joined errors |
| `server.Shutdown(ctx)` | Idempotently flushes OTel providers and restores previous `slog.Default()` (useful when running your own `http.Server`) |

**Built-in `http.Server` timeouts in `StartContext`:**

- `ReadHeaderTimeout`: `10s`
- `ReadTimeout`: `30s`
- `WriteTimeout`: `60s` (cleared automatically on `h.MCP` streaming routes)
- `IdleTimeout`: `120s`

```go
ctx, cancel := context.WithCancel(context.Background())
defer cancel()

if err := server.StartContext(ctx, ":8080"); err != nil {
	log.Fatalf("server exited with error: %v", err)
}
```

---

## Testing

Use `hyper.NewHyperTest` for fast, in-memory unit tests without opening a TCP socket, or pass `*hyper.Hyper` directly to `httptest.NewServer`:

```go
func TestHealth(t *testing.T) {
	server := hyper.New(hyper.HyperOption{
		OpenAPI: &hyper.OpenAPIOption{Disabled: true},
		OTel:    &hyper.OTelOption{Disabled: true},
	})
	server.Get("/health", func(c *hyper.Context) {
		_ = c.JSON(map[string]string{"status": "ok"})
	})

	ht := hyper.NewHyperTest(server)
	req := httptest.NewRequest(http.MethodGet, "/health", nil)
	rec := ht.Test(req)

	if rec.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d", rec.Code)
	}
}
```
