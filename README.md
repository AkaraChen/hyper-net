# Hyper Net

Just a lightweight Go HTTP framework built on top of `net/http`.

## Features

1. Based on [net/http](https://pkg.go.dev/net/http) (Go 1.22+ `ServeMux` routing)
2. Low-allocation pooled `Context` helpers (JSON, text, body, lazy `Query()` / `Cookies()`, headers, downloads, redirects, client IPs)
3. Onion-architecture middlewares (`hyper.HandlerFunc`, `hyper.Middleware`, `hyper.HTTPMiddleware`) & sub-group mounting (`Mount`)
4. Standard `http.Handler` interoperability via `hyper.HTTPHandlerIntoHyper` and `hyper.HTTPMiddleware`
5. Built-in OpenAPI 3.1 & interactive docs via [Huma v2](https://huma.rocks/) (`/docs`, `/openapi.json`)
6. Full OpenTelemetry three-pillar instrumentation (Traces + Metrics + Logs over OTLP/HTTP, W3C `Propagator`, `otelhttp` with low-cardinality `http.route`)
7. Standard-library graceful shutdown (`Start` / `StartContext`) with automatic telemetry flush

## Install

```bash
go get github.com/AkaraChen/hyper-net
```

## OpenAPI & Docs (`/docs`, `/openapi.json`)

Root `hyper.New(...)` instances initialize Huma v2 automatically (`humago`), exposing:

- `GET /docs` — interactive API documentation UI
- `GET /openapi.json` (and `/openapi.yaml`) — generated OpenAPI 3.1 specification

Customize or disable OpenAPI with `OpenAPIOption`:

```go
server := hyper.New(hyper.HyperOption{
	OpenAPI: &hyper.OpenAPIOption{
		Title:       "My Service",
		Version:     "1.0.0",
		DocsPath:    "/docs",    // default "/docs"
		OpenAPIPath: "/openapi", // default "/openapi"
		Disabled:    false,
	},
})
```

Register strongly-typed endpoints with `hyper.Get`, `hyper.Post`, `hyper.Put`, `hyper.Patch`, `hyper.Delete`, `hyper.Head`, or `hyper.Register` (or access `server.API()` directly) for automatic request/response schema generation and validation. Classic routes registered with `server.Get`/`Post`/... and mounted sub-groups (`server.Mount(v1)`) are also automatically included in `/openapi.json`.

## OpenTelemetry Three Pillars & `otelhttp`

Root `hyper.New(...)` configures OpenTelemetry Traces, Metrics, and Logs, installs W3C `hyper.Propagator` (`TraceContext` + `Baggage`), and wraps the root HTTP handler once with `otelhttp` (recording low-cardinality `http.route` on both spans and HTTP server metrics while leaving unmatched 404 paths unattributed).

- **Zero-network local mode (default)**: when no OTLP endpoint is configured, `hyper` initializes local providers so inbound W3C `traceparent` headers are extracted (or new `trace_id`/`span_id` generated) and injected into `slog` records without making any network requests.
- **OTLP/HTTP export**: configure `HyperOption.OTel.Endpoint` or `OTEL_EXPORTER_OTLP_ENDPOINT` (plus signal overrides `OTEL_EXPORTER_OTLP_{TRACES,METRICS,LOGS}_ENDPOINT` and `OTEL_{TRACES,METRICS,LOGS}_EXPORTER=none`). Non-blocking batch processors with retries disabled and rate-limited error handling prevent collector outages from stalling requests.
- **Disable completely**: set `HyperOption.OTel.Disabled = true` or `OTEL_SDK_DISABLED=true`.

```go
server := hyper.New(hyper.HyperOption{
	Middlewares: []hyper.Middleware{
		hyper.NewLogger(nil),
		hyper.NewEnvironmentContextMiddleware("prod"),
	},
	OTel: &hyper.OTelOption{
		ServiceName:    "my-service",
		ServiceVersion: "1.0.0",
		Endpoint:       "http://localhost:4318",
	},
})
```

Access telemetry handles via `server.Telemetry()` and `server.Logger()`, read the typed environment value with `hyper.EnvironmentFromContext(c)`, and shut down gracefully with `server.Start(":8080")` or `server.StartContext(ctx, ":8080")` / `server.Shutdown(ctx)`.

## TODO

- [x] Method
- [x] Group
- [x] Status
- [x] IP (X-Forwarded-For & IPv6)
- [x] Lazy Query & Cookies
- [x] Redirect
- [x] FormValue/FormFile
- [x] Download
- [x] Exported `HandlerFunc` & `HTTPMiddleware`
- [x] Support `http.Handler`
- [x] OpenAPI (`/docs`, `/openapi.json`)
- [x] OpenTelemetry Traces, Metrics & Logs (`otelhttp` + OTLP/HTTP)
