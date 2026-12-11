# Hyper Net

Just a lightweight Go HTTP framework built on top of `net/http`.

## Features

1. Based on [net/http](https://pkg.go.dev/net/http) (Go 1.22+ `ServeMux` routing)
2. Easy to use `Context` helpers (JSON, text, body, cookies, headers, downloads, redirects, client IPs)
3. Onion-architecture middlewares & sub-group mounting (`Mount`)
4. Standard `http.Handler` interoperability via `hyper.HTTPHandlerIntoHyper`
5. Built-in OpenAPI 3.1 & interactive docs via [Huma v2](https://huma.rocks/) (`/docs`, `/openapi.json`)
6. Environment-driven OpenTelemetry log export via `log/slog` (`otelslog` + `autoexport`)
7. Graceful shutdown with automatic telemetry flush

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

## Environment-Driven OpenTelemetry Logging

`hyper` uses Go's standard `log/slog` for framework request/panic logs (`hyper.Logger`) and application logs (`slog.InfoContext(c, ...)`).

By default (when no OTel logging env vars are configured), logs stay local with zero external network calls. When any standard OpenTelemetry logging environment variable is configured (and `OTEL_SDK_DISABLED` is not `"true"` and `OTEL_LOGS_EXPORTER` is not `"none"`), `hyper.New` automatically configures an OTel `LoggerProvider`, bridges `slog.Default()` via `otelslog`, and flushes/shuts down cleanly in `Start` or `Hyper.Shutdown(ctx)`:

- `OTEL_EXPORTER_OTLP_ENDPOINT` (e.g. `http://localhost:4318`)
- `OTEL_EXPORTER_OTLP_LOGS_ENDPOINT` (e.g. `http://localhost:4318/v1/logs`)
- `OTEL_EXPORTER_OTLP_PROTOCOL` (`http/protobuf` or `grpc`)
- `OTEL_LOGS_EXPORTER` (`otlp`, `console`, `none`)
- `OTEL_SERVICE_NAME` (e.g. `hyper-net`)
- `OTEL_SDK_DISABLED` (`true` to disable OTel export)

## TODO

- [x] Method
- [x] Group
- [x] Status
- [x] IP (X-Forwarded-For & IPv6)
- [x] Query
- [x] Redirect
- [x] Cookie
- [x] FormValue/FormFile
- [x] Download
- [x] Middleware
- [x] Support `http.Handler`
- [x] OpenAPI (`/docs`, `/openapi.json`)
- [x] OpenTelemetry `slog` auto-export
