<div align="center">

# Hyper Net

**基于标准库 `net/http.ServeMux` 的轻量级、低分配 Go HTTP 框架 —— 开箱即用 OpenAPI 3.1、Streamable HTTP MCP、OpenTelemetry 三支柱与优雅停机。**

[![Go Version](https://img.shields.io/github/go-mod/go-version/AkaraChen/hyper-net?logo=go)](https://go.dev/)
[![Go Reference](https://pkg.go.dev/badge/github.com/AkaraChen/hyper-net/hyper.svg)](https://pkg.go.dev/github.com/AkaraChen/hyper-net/hyper)
[![Version](https://img.shields.io/github/v/tag/AkaraChen/hyper-net?sort=semver&label=version)](https://github.com/AkaraChen/hyper-net/tags)

[English](./README.md) | 简体中文

</div>

---

## 为什么选择 Hyper Net？

Hyper Net 坚持不重造 `net/http` 或上游官方 SDK 的轮子，而是在 Go 标准库 `http.ServeMux` 与官方生态之上提供极薄、可组合、低分配的胶水层：

| 核心能力 | 底层依托 | 亮点说明 |
| :--- | :--- | :--- |
| **路由与分组** | `net/http.ServeMux` | 原生支持 Go 1.22+ 路径模式（`{id}`、`{path...}`、`{$}`），支持子路由 `Mount` 与路由扁平化分发 |
| **低分配 `Context`** | `sync.Pool` + 内联结构体 | 请求上下文与响应写入器池化复用，`Query()` / `Cookies()` 惰性解析，提供简洁的 JSON/文本/Header/Cookie/IP 辅助方法 |
| **洋葱中间件** | `hyper.Middleware` | 注册期预组装中间件链，内置 `slog` 日志与 panic 恢复，与标准 `net/http` 无缝互操作 |
| **OpenAPI 3.1 与文档** | [Huma v2](https://huma.rocks/) | 自动暴露 `/docs`、`/openapi.json`、`/openapi.yaml`；支持强类型处理器，并自动合并经典路由与挂载子组 |
| **Streamable HTTP MCP** | [官方 MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) | 路由级 `h.MCP(...)`，默认 Stateless 模式，流式写入超时安全，未启用时零热路径开销 |
| **OpenTelemetry 三支柱** | 官方 OTel Go SDK + `otelhttp` | Traces、Metrics 与 `slog` Logs 全链路 OTLP/HTTP 导出；默认零网络本地模式；低基数 `http.route` 标注 |
| **优雅停机** | `http.Server.Shutdown` | 监听信号与上下文取消的 `Start` / `StartContext`，内置合理超时并自动刷新遥测数据 |

---

## 安装

需要 **Go 1.25+**。

```bash
go get github.com/AkaraChen/hyper-net
```

---

## 快速开始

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

	// 1. 经典 net/http 风格路由
	server.Get("/health", func(c *hyper.Context) {
		_ = c.JSON(map[string]any{
			"status": "ok",
			"env":    hyper.EnvironmentFromContext(c),
		})
	})

	// 2. 强类型 OpenAPI 3.1 路由（Huma v2）
	hyper.Get(server, "/greet/{name}", func(ctx context.Context, in *GreetInput) (*GreetOutput, error) {
		slog.InfoContext(ctx, "greeting user", slog.String("name", in.Name))
		out := &GreetOutput{}
		out.Body.Message = fmt.Sprintf("Hello, %s!", in.Name)
		return out, nil
	})

	// 3. 路由级 Streamable HTTP MCP 端点（默认 Stateless）
	mcpServer := server.MCP("/mcp", hyper.MCPOption{})
	mcp.AddTool(mcpServer, &mcp.Tool{
		Name:        "echo",
		Description: "Echo input message",
	}, func(_ context.Context, _ *mcp.CallToolRequest, in EchoInput) (*mcp.CallToolResult, EchoOutput, error) {
		return nil, EchoOutput{Reply: "echo: " + in.Message}, nil
	})

	// 自动提供 /docs、/openapi.json、/health、/greet/{name} 与 /mcp
	server.Start(":8080")
}
```

---

## 路由与分组

Hyper Net 直接将路由注册到标准库 `http.ServeMux`，完整支持 Go 1.22+ 的方法前缀与通配符语法（`{id}`、`{path...}`、`{$}`）：

- **HTTP 方法**：提供 `Get`、`Post`、`Put`、`Delete`、`Patch`、`Head`、`Options`、`Trace`、`Connect`，以及 `All`（一次注册上述全部 9 种方法）。
- **路由级中间件**：所有路由方法均支持末尾传入任意个 `middlewares ...hyper.Middleware`，并在注册期一次性预组装。
- **路由分组与 `Mount`**：通过 `HyperOption{Group: "/v1"}` 创建分组实例，并用 `server.Mount(v1)` 挂载到父实例。经典路由会自动扁平化注册到祖先 `ServeMux` 以消除多余分发开销，并自动同步到根 OpenAPI 文档。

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

// 支持多层嵌套子分组
admin := hyper.New(hyper.HyperOption{Group: "/admin"})
admin.Post("/reindex", func(c *hyper.Context) {
	c.Status(http.StatusAccepted).Text([]byte("queued"))
})
v1.Mount(admin)

root.Mount(v1)
// 注册 /v1/users/{id} 与 /v1/admin/reindex
```

---

## `Context` 辅助方法

`*hyper.Context` 内嵌 `context.Context`，并封装了 `Writer`（`http.ResponseWriter`）、`Req`（`*http.Request`）、`Header`（`*hyper.Header`）、`Body`（`*hyper.Body`）与 `Method`（`string`）。上下文对象在请求间池化复用，且 `Query()` 与 `Cookies()` 仅在首次调用时惰性解析并缓存。

| 分类 | 方法 / 字段 | 说明 |
| :--- | :--- | :--- |
| **路由与请求** | `c.PathValue(name)` | 获取 `ServeMux` 路径参数（`r.PathValue`） |
| | `c.Query()` | 首次调用时惰性解析并缓存 `url.Values` |
| | `c.Cookies()` | 首次调用时惰性解析并缓存 `[]*http.Cookie` |
| | `c.FormValue(key)` / `c.FormFile(key)` | 读取表单字段与 multipart 上传文件 |
| | `c.Body.Text()` | 将请求体读取为 `string` |
| | `c.Header.Get(name)` | 读取请求头 |
| | `c.IP()` | 从 `RemoteAddr`（兼容 IPv4/IPv6）与 `X-Forwarded-For` 提取客户端 IP 列表 |
| **响应输出** | `c.Status(code)` | 写入 HTTP 状态码并返回 `*Context` 以支持链式调用 |
| | `c.Text(data)` | 向响应写入原始 `[]byte` |
| | `c.JSON(data)` / `c.Body.Json(data)` | 设置 `Content-Type: application/json` 并 JSON 编码输出 `data` |
| | `c.Header.Set` / `Append` / `Del` | 设置、逗号追加或删除响应头 |
| | `c.SetCookie(name, value, *CookieOptions)` | 写入 `Set-Cookie` 响应头 |
| | `c.Redirect(url, permanent)` | 重定向：`true` 返回 `301 Moved Permanently`，`false` 返回 `302 Found` |
| | `c.Download(filename)` | 设置 `Content-Disposition: attachment; filename=<filename>` |

包内同时导出了常用 HTTP Header 与 MIME 常量（如 `hyper.HeaderContentType`、`hyper.HeaderAuthorization`、`hyper.MIMEApplicationJSON`、`hyper.MIMETextPlain`）。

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

## 洋葱中间件与 `net/http` 互操作

中间件严格遵循**洋葱模型**执行：切片中排在最前面的中间件位于最外层（请求进入时先执行，响应返回时最后执行）。

### 编写中间件

实现 `hyper.Middleware`（`Handler(HandlerFunc) HandlerFunc`）接口，或直接使用 `hyper.MiddlewareFunc`：

```go
requestID := hyper.MiddlewareFunc(func(next hyper.HandlerFunc) hyper.HandlerFunc {
	return func(c *hyper.Context) {
		c.Header.Set("X-Request-ID", "req-123")
		next(c)
	}
})
```

### 内置中间件

- **`hyper.NewLogger(l *slog.Logger)`**（或 `hyper.Logger{}`）：使用 `slog` 记录请求完成日志（`method`、`path`、`route`、`status`、`duration`、`host`；`5xx` 为 `Error` 级别，其余为 `Info`），并在发生 panic 时自动恢复并返回 `500 Internal Server Error`。传入 `nil` 时会在请求期读取 `slog.Default()`，自动衔接 OTel 桥接日志器。
- **`hyper.NewEnvironmentContextMiddleware(env string)`**：以零单次请求分配的方式将环境标识附加到 `c.Context`，可通过 `hyper.EnvironmentFromContext(ctx)` 读取。

### 标准 `net/http` 互操作

无需改写即可直接复用任意标准 `net/http` 处理器或中间件：

```go
// 1. 将标准 func(http.Handler) http.Handler 适配为 hyper.MiddlewareFunc
cors := hyper.HTTPMiddleware(func(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		next.ServeHTTP(w, r)
	})
})

server := hyper.New(hyper.HyperOption{
	Middlewares: []hyper.Middleware{cors, hyper.NewLogger(nil)},
})

// 2. 将任意 http.Handler 适配为 hyper.HandlerFunc
server.Get("/static/{path...}", hyper.HTTPHandlerIntoHyper(
	http.StripPrefix("/static/", http.FileServer(http.Dir("./public"))),
))
```

`*hyper.Hyper` 本身也实现了 `http.Handler`，可直接传给标准 `http.Server`、`httptest.NewServer` 或反向代理。

---

## OpenAPI 3.1 与 Huma v2

根级 `hyper.New(...)` 实例会自动初始化 [Huma v2](https://huma.rocks/)（`humago`），默认提供：

- `GET /docs` — 交互式 API 文档页面
- `GET /openapi.json` 与 `GET /openapi.yaml` — 自动生成的 OpenAPI 3.1 规范文档

### `OpenAPIOption`

| 字段 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `Title` | `string` | `"Hyper Net API"` | OpenAPI `info.title`（同时作为 OTel 与 MCP 服务名的回退值） |
| `Version` | `string` | `"1.0.0"` | OpenAPI `info.version`（同时作为 OTel 与 MCP 版本号的回退值） |
| `DocsPath` | `string` | `"/docs"` | 交互式文档 UI 路径 |
| `OpenAPIPath` | `string` | `"/openapi"` | `/openapi.json` 与 `/openapi.yaml` 的基础路径 |
| `Disabled` | `bool` | `false` | 设为 `true` 可完全禁用 Huma / OpenAPI 初始化 |

### 强类型处理器与经典路由自动合并

使用 `hyper.Get`、`hyper.Post`、`hyper.Put`、`hyper.Patch`、`hyper.Delete`、`hyper.Head` 或 `hyper.Register` 注册强类型接口（也可通过 `server.API()` 直接操作底层 `huma.API`），即可自动生成请求/响应 Schema 并进行参数校验：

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

通过 `server.Get`/`Post`/... 注册的经典路由以及 `server.Mount(v1)` 挂载的子分组路由都会自动合并到根 OpenAPI 文档中，并自动提取路径参数。

---

## Streamable HTTP MCP（`h.MCP`）

基于官方 [`github.com/modelcontextprotocol/go-sdk/mcp`](https://github.com/modelcontextprotocol/go-sdk) 在任意路径挂载 Model Context Protocol (MCP) Streamable HTTP 端点 —— 未调用 `MCP` 的服务零额外开销：

```go
func (h *Hyper) MCP(path string, opt MCPOption, middlewares ...Middleware) *mcp.Server
```

### `MCPOption`

| 字段 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `Server` | `*mcp.Server` | `nil` | 静态挂载已有 `*mcp.Server`（若设置了 `GetServer` 则忽略；`MCP` 返回 `opt.Server`） |
| `GetServer` | `func(*http.Request) *mcp.Server` | `nil` | 按请求动态解析 `*mcp.Server`（如多租户场景）；优先级高于 `Server`；此时 `MCP` 返回 `nil` |
| `Name` | `string` | OTel / OpenAPI 服务名或 `"hyper-net"` | 自动创建 server 时的 `mcp.Implementation.Name` |
| `Version` | `string` | OTel / OpenAPI 版本或 `"1.0.0"` | 自动创建 server 时的 `mcp.Implementation.Version` |
| `StreamableOptions` | `*mcp.StreamableHTTPOptions` | `Stateless: true`、`Logger: h.Logger()` | 透传给 `mcp.NewStreamableHTTPHandler`；非 `nil` 时浅拷贝并在 `Logger == nil` 时补齐 `h.Logger()` |
| `ServerOptions` | `*mcp.ServerOptions` | `nil` | 自动创建 server 时透传给 `mcp.NewServer` |

### 核心特性

- **三种使用模式**：
  1. **自动创建**（`Server == nil && GetServer == nil`）：自动创建并返回 `*mcp.Server`，可直接使用官方 `mcp.AddTool`、`(*mcp.Server).AddResource` 与 `(*mcp.Server).AddPrompt`。
  2. **静态挂载**（`opt.Server != nil`）：挂载外部已配置好的 `*mcp.Server` 并返回该实例。
  3. **动态多租户**（`opt.GetServer != nil`）：按 `*http.Request` 动态返回对应的 `*mcp.Server`（此时 `MCP` 返回 `nil`）。
- **默认 Stateless**：当 `StreamableOptions` 为 `nil` 时默认启用 `Stateless: true`，开箱适配水平扩展；如需有状态会话，传入 `&mcp.StreamableHTTPOptions{Stateless: false}` 即可。
- **流式响应超时安全**：入口通过 `http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{})` 清除当前请求的写入截止时间，避免 `StartContext` 的 60 秒 `WriteTimeout` 误杀长连接流式响应 / SSE，同时不影响普通 REST 路由的超时保护。
- **干净路由与 OpenAPI 隔离**：仅注册 `GET`、`POST`、`DELETE` 与 `OPTIONS` 方法，不污染 `/openapi.json`。
- **完整中间件与 OTel 集成**：支持路由级 `middlewares...`、根级 `Middlewares`、`Group`/`Mount` 子路由挂载以及 W3C Trace 上下文透传。

```go
// 自动创建默认 Stateless MCP 端点，并附加路由级鉴权中间件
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

// 按请求动态路由的多租户 MCP 端点
server.MCP("/tenants/mcp", hyper.MCPOption{
	GetServer: func(r *http.Request) *mcp.Server {
		return tenantRegistry.ServerFor(r.Header.Get("X-Tenant-ID"))
	},
})
```

---

## OpenTelemetry 三支柱

根级 `hyper.New(...)` 实例会自动初始化 OpenTelemetry **Traces（链路追踪）**、**Metrics（指标）** 与 **Logs（日志）**，安装全局 W3C 复合传播器（`hyper.Propagator` = `TraceContext` + `Baggage`），并对根处理器进行单次 `otelhttp` 包装 —— 在 span 与 HTTP 服务端指标上记录低基数 `http.route`，同时对未匹配的 `404` 路径保持不归因以防止基数爆炸。

### 运行模式

1. **零网络本地模式（默认）**：未配置任何 OTLP 端点时，仅初始化本地 provider，不产生任何网络请求；入站 W3C `traceparent` 请求头会被自动提取（或生成新的 `trace_id`/`span_id`）并自动注入到 `slog` 日志记录中。
2. **OTLP/HTTP 导出模式**：配置 `OTel.Endpoint` 或环境变量 `OTEL_EXPORTER_OTLP_ENDPOINT`（亦支持按信号覆盖）。使用非阻塞批处理器与周期性指标读取器，关闭重试并启用 30 秒限频错误输出，确保 Collector 不可用时不会阻塞业务请求。
3. **完全禁用模式**：设置 `OTel.Disabled = true` 或环境变量 `OTEL_SDK_DISABLED=true`。

### `OTelOption`

| 字段 | 类型 | 默认值 | 说明 |
| :--- | :--- | :--- | :--- |
| `ServiceName` | `string` | `OTEL_SERVICE_NAME` → `OpenAPI.Title` → `"hyper-net"` | OpenTelemetry 资源属性 `service.name` |
| `ServiceVersion` | `string` | `OpenAPI.Version` | OpenTelemetry 资源属性 `service.version` |
| `Endpoint` | `string` | `""` | OTLP/HTTP 基础地址（如 `http://localhost:4318`），自动拼接 `/v1/{traces,metrics,logs}` |
| `ExportTimeout` | `time.Duration` | `5s` | 单次导出 HTTP 超时时间 |
| `MetricInterval` | `time.Duration` | `15s` | 指标周期性导出间隔 |
| `QueueSize` | `int` | `2048` | Traces 与 Logs 批处理队列最大容量 |
| `LogHandler` | `slog.Handler` | `slog.Default().Handler()` | 自定义本地 `slog.Handler`，自动注入 trace 属性（开启日志导出时自动桥接至 OTel） |
| `Disabled` | `bool` | `false` | 设为 `true` 可完全禁用 OpenTelemetry 初始化 |

### 支持的环境变量

| 环境变量 | 作用 |
| :--- | :--- |
| `OTEL_SDK_DISABLED=true` | 完全禁用 OpenTelemetry |
| `OTEL_SERVICE_NAME` | 当 `OTelOption.ServiceName` 为空时设置 `service.name` |
| `OTEL_EXPORTER_OTLP_ENDPOINT` | 三支柱统一的 OTLP/HTTP 基础导出地址 |
| `OTEL_EXPORTER_OTLP_{TRACES,METRICS,LOGS}_ENDPOINT` | 按信号单独覆盖 OTLP/HTTP 导出地址 |
| `OTEL_{TRACES,METRICS,LOGS}_EXPORTER=none` | 单独关闭某一信号的 OTLP 导出 |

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

// 获取底层 Telemetry 句柄或已接入 OTel 的 *slog.Logger
tel := server.Telemetry() // TracerProvider, MeterProvider, LoggerProvider, Logger, Exporting
logger := server.Logger()
```

---

## 优雅停机

`Start` 与 `StartContext` 内置生产级 `http.Server` 超时配置，自动监听 `SIGINT`/`SIGTERM`（或上下文取消），在退出前平滑排空在途请求并刷新 OpenTelemetry 遥测数据：

| 方法 | 行为 |
| :--- | :--- |
| `server.Start(addr)` | 执行 `StartContext(context.Background(), addr)`，若返回错误则记录日志并以退出码 `1` 退出 |
| `server.StartContext(ctx, addr)` | 阻塞直到 `ctx` 取消或收到 `SIGINT`/`SIGTERM`；先执行 HTTP 排空（`10s` 超时），再刷新 OTel（`5s` 超时），返回合并后的错误 |
| `server.Shutdown(ctx)` | 幂等地刷新并关闭 OTel provider，同时恢复原先的 `slog.Default()`（适合自建 `http.Server` 场景） |

**`StartContext` 内置 `http.Server` 超时参数：**

- `ReadHeaderTimeout`: `10s`
- `ReadTimeout`: `30s`
- `WriteTimeout`: `60s`（`h.MCP` 流式路由会自动清除单请求写截止时间）
- `IdleTimeout`: `120s`

```go
ctx, cancel := context.WithCancel(context.Background())
defer cancel()

if err := server.StartContext(ctx, ":8080"); err != nil {
	log.Fatalf("server exited with error: %v", err)
}
```

---

## 测试

使用 `hyper.NewHyperTest` 可在不监听 TCP 端口的情况下进行快速内存单元测试，也可直接将 `*hyper.Hyper` 传入 `httptest.NewServer`：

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
