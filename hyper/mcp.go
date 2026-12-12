package hyper

import (
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/danielgtaylor/huma/v2"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const defaultMCPVersion = "1.0.0"

var mcpMethods = []string{
	http.MethodGet,
	http.MethodPost,
	http.MethodDelete,
	http.MethodOptions,
}

// MCPOption configures a route-level Streamable HTTP MCP endpoint mounted via Hyper.MCP.
type MCPOption struct {
	// Server mounts an existing *mcp.Server statically. Ignored when GetServer is set.
	Server *mcp.Server
	// GetServer resolves a *mcp.Server dynamically per request (e.g. multi-tenant).
	// Takes precedence over Server; when set, Hyper.MCP returns nil.
	GetServer func(*http.Request) *mcp.Server
	// Name sets mcp.Implementation.Name when Hyper.MCP auto-creates a server.
	// Defaults to the OTel/OpenAPI service name or "hyper-net".
	Name string
	// Version sets mcp.Implementation.Version when Hyper.MCP auto-creates a server.
	// Defaults to the OTel/OpenAPI version or "1.0.0".
	Version string
	// StreamableOptions configures the underlying mcp.StreamableHTTPHandler.
	// When nil, Stateless defaults to true and Logger defaults to h.Logger().
	// When non-nil, it is shallow-copied and Logger is filled with h.Logger() if nil.
	StreamableOptions *mcp.StreamableHTTPOptions
	// ServerOptions is passed to mcp.NewServer when Hyper.MCP auto-creates a server.
	ServerOptions *mcp.ServerOptions
}

// MCP mounts a Streamable HTTP MCP endpoint at path using the official MCP Go SDK.
//
// Resolution order for the underlying *mcp.Server:
//  1. opt.GetServer (dynamic per-request resolution; MCP returns nil)
//  2. opt.Server (static server; MCP returns opt.Server)
//  3. Auto-created via mcp.NewServer (MCP returns the created *mcp.Server)
//
// Only GET, POST, DELETE, and OPTIONS are registered on h.Mux, without polluting
// the Huma OpenAPI document.
func (h *Hyper) MCP(path string, opt MCPOption, middlewares ...Middleware) *mcp.Server {
	var (
		srv       *mcp.Server
		getServer func(*http.Request) *mcp.Server
	)

	switch {
	case opt.GetServer != nil:
		getServer = opt.GetServer
	case opt.Server != nil:
		srv = opt.Server
		getServer = func(*http.Request) *mcp.Server { return srv }
	default:
		name, version := h.resolveMCPIdentity(opt)
		srv = mcp.NewServer(&mcp.Implementation{
			Name:    name,
			Version: version,
		}, opt.ServerOptions)
		getServer = func(*http.Request) *mcp.Server { return srv }
	}

	streamOpts := h.resolveStreamableOptions(opt.StreamableOptions)
	streamHandler := mcp.NewStreamableHTTPHandler(getServer, &streamOpts)

	leaf := func(c *Context) {
		if c.Context != nil && c.Req != nil && c.Context != c.Req.Context() {
			c.Req = c.Req.WithContext(c.Context)
		}
		_ = http.NewResponseController(c.Writer).SetWriteDeadline(time.Time{})
		streamHandler.ServeHTTP(c.Writer, c.Req)
	}

	// Copy and pre-assemble route-level middlewares at registration time.
	routeMiddlewares := append([]Middleware(nil), middlewares...)
	finalHandler := ApplyMiddlewares(leaf, routeMiddlewares...)

	fullPath := joinPath(h.Group, path)
	for _, method := range mcpMethods {
		h.registerMuxRoute(method, fullPath, finalHandler)
	}

	return srv
}

func (h *Hyper) resolveStreamableOptions(opt *mcp.StreamableHTTPOptions) mcp.StreamableHTTPOptions {
	if opt == nil {
		return mcp.StreamableHTTPOptions{
			Stateless: true,
			Logger:    h.Logger(),
		}
	}
	copied := *opt
	if copied.Logger == nil {
		copied.Logger = h.Logger()
	}
	return copied
}

func (h *Hyper) openAPIInfo() *huma.Info {
	if h == nil {
		return nil
	}
	if h.api != nil {
		if oapi := h.api.OpenAPI(); oapi != nil && oapi.Info != nil {
			return oapi.Info
		}
	}
	if root := h.root(); root != nil && root != h && root.api != nil {
		if oapi := root.api.OpenAPI(); oapi != nil && oapi.Info != nil {
			return oapi.Info
		}
	}
	return nil
}

func (h *Hyper) resolveMCPIdentity(opt MCPOption) (name, version string) {
	name = strings.TrimSpace(opt.Name)
	version = strings.TrimSpace(opt.Version)

	if t := h.Telemetry(); t != nil {
		if name == "" {
			name = strings.TrimSpace(t.serviceName)
		}
		if version == "" {
			version = strings.TrimSpace(t.serviceVersion)
		}
	}

	if name == "" || version == "" {
		if info := h.openAPIInfo(); info != nil {
			if name == "" {
				name = strings.TrimSpace(info.Title)
			}
			if version == "" {
				version = strings.TrimSpace(info.Version)
			}
		}
	}

	if name == "" {
		name = strings.TrimSpace(os.Getenv("OTEL_SERVICE_NAME"))
	}
	if name == "" {
		name = defaultOTelServiceName
	}
	if version == "" {
		version = defaultMCPVersion
	}
	return name, version
}
