package hyper

import (
	"context"
	"net/http"
	"regexp"
	"strings"

	"github.com/danielgtaylor/huma/v2"
	"github.com/danielgtaylor/huma/v2/adapters/humago"
)

type OpenAPIOption struct {
	Title       string
	Version     string
	DocsPath    string
	OpenAPIPath string
	Disabled    bool
}

type classicRoute struct {
	method       string
	path         string
	finalHandler HandlerFunc
}

var pathParamRegexp = regexp.MustCompile(`\{([^}]+)\}`)

func (h *Hyper) initOpenAPI(opt *OpenAPIOption) {
	if opt != nil && opt.Disabled {
		return
	}

	title := "Hyper Net API"
	version := "1.0.0"
	if opt != nil {
		if opt.Title != "" {
			title = opt.Title
		}
		if opt.Version != "" {
			version = opt.Version
		}
	}

	if h.Group == "" {
		cfg := huma.DefaultConfig(title, version)
		if opt != nil {
			if opt.DocsPath != "" {
				cfg.DocsPath = ensureLeadingSlash(opt.DocsPath)
			}
			if opt.OpenAPIPath != "" {
				cfg.OpenAPIPath = ensureLeadingSlash(opt.OpenAPIPath)
			}
		}
		h.api = humago.New(h.Mux, cfg)
		h.openAPIDocsPath = cfg.DocsPath
		h.openAPIPath = cfg.OpenAPIPath
		h.openAPISchemasPath = cfg.SchemasPath
		return
	}

	cfg := huma.DefaultConfig(title, version)
	cfg.DocsPath = ""
	cfg.OpenAPIPath = ""
	cfg.SchemasPath = ""
	schemaPrefix := "#/components/schemas/"
	schemasPath := "/schemas"
	cfg.CreateHooks = []func(huma.Config) huma.Config{
		func(c huma.Config) huma.Config {
			linkTransformer := huma.NewSchemaLinkTransformer(schemaPrefix, schemasPath)
			c.OnAddOperation = append(c.OnAddOperation, linkTransformer.OnAddOperation)
			c.Transformers = append(c.Transformers, linkTransformer.Transform)
			c.OnAddOperation = append(c.OnAddOperation, func(oapi *huma.OpenAPI, op *huma.Operation) {
				if h.parent == nil {
					return
				}
				root := h.root()
				if root == nil || root.api == nil || root == h {
					return
				}
				copySchemas(oapi.Components, root.api.OpenAPI().Components)
				mergeOperation(root.api.OpenAPI(), h.parent.fullGroupPrefix(), op)
			})
			return c
		},
	}

	baseAPI := humago.New(h.Mux, cfg)
	h.api = huma.NewGroup(baseAPI, h.Group)
}

func ensureLeadingSlash(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return ""
	}
	if !strings.HasPrefix(p, "/") {
		return "/" + p
	}
	return p
}

func (h *Hyper) API() huma.API {
	return h.api
}

func (h *Hyper) root() *Hyper {
	curr := h
	for curr.parent != nil {
		curr = curr.parent
	}
	return curr
}

func (h *Hyper) fullGroupPrefix() string {
	var parts []string
	for curr := h; curr != nil; curr = curr.parent {
		if curr.Group != "" {
			parts = append(parts, curr.Group)
		}
	}
	var b strings.Builder
	for i := len(parts) - 1; i >= 0; i-- {
		b.WriteString(parts[i])
	}
	return b.String()
}

func (h *Hyper) recordClassicRoute(route classicRoute) {
	h.classicRoutes = append(h.classicRoutes, route)
	root := h.root()
	if root == nil || root.api == nil {
		return
	}
	addClassicOperation(root, route.method, joinPath(h.fullGroupPrefix(), route.path))
}

func (h *Hyper) syncMountedOpenAPI(sub *Hyper) {
	root := h.root()
	if root == nil || root.api == nil {
		return
	}
	h.syncSubtreeOpenAPI(root, sub)
}

func (h *Hyper) syncSubtreeOpenAPI(root, sub *Hyper) {
	if sub == nil {
		return
	}
	parentPrefix := ""
	if sub.parent != nil {
		parentPrefix = sub.parent.fullGroupPrefix()
	}

	if sub.api != nil {
		subOAPI := sub.api.OpenAPI()
		rootOAPI := root.api.OpenAPI()
		copySchemas(subOAPI.Components, rootOAPI.Components)
		for _, pathItem := range subOAPI.Paths {
			if pathItem == nil {
				continue
			}
			for _, op := range pathItemOperations(pathItem) {
				mergeOperation(rootOAPI, parentPrefix, op)
			}
		}
	}

	subPrefix := sub.fullGroupPrefix()
	for _, r := range sub.classicRoutes {
		addClassicOperation(root, r.method, joinPath(subPrefix, r.path))
	}

	for _, child := range sub.children {
		h.syncSubtreeOpenAPI(root, child)
	}
}

func pathItemOperations(item *huma.PathItem) []*huma.Operation {
	candidates := []*huma.Operation{
		item.Get,
		item.Post,
		item.Put,
		item.Patch,
		item.Delete,
		item.Head,
		item.Options,
		item.Trace,
	}
	ops := make([]*huma.Operation, 0, len(candidates))
	for _, op := range candidates {
		if op != nil {
			ops = append(ops, op)
		}
	}
	return ops
}

func copySchemas(src, dst *huma.Components) {
	if src == nil || dst == nil || src.Schemas == nil || dst.Schemas == nil {
		return
	}
	dstMap := dst.Schemas.Map()
	for name, schema := range src.Schemas.Map() {
		if _, exists := dstMap[name]; !exists {
			dstMap[name] = schema
		}
	}
}

func mergeOperation(targetOAPI *huma.OpenAPI, parentPrefix string, op *huma.Operation) {
	if targetOAPI == nil || op == nil || !isOpenAPIMethod(op.Method) {
		return
	}
	targetPath := op.Path
	if parentPrefix != "" {
		targetPath = joinPath(parentPrefix, op.Path)
	}
	if hasOperation(targetOAPI, op.Method, targetPath) {
		return
	}
	cloned := *op
	cloned.Path = targetPath
	if parentPrefix != "" && cloned.OperationID != "" {
		cloned.OperationID = huma.GenerateOperationID(cloned.Method, cloned.Path, struct{}{})
	}
	targetOAPI.AddOperation(&cloned)
}

func addClassicOperation(root *Hyper, method, fullPath string) {
	if root == nil || root.api == nil || !isOpenAPIMethod(method) {
		return
	}
	openAPIPath, params := normalizeClassicOpenAPIPath(fullPath)
	if shouldSkipClassicOpenAPIPath(root, openAPIPath) {
		return
	}
	oapi := root.api.OpenAPI()
	if hasOperation(oapi, method, openAPIPath) {
		return
	}
	oapi.AddOperation(&huma.Operation{
		OperationID: huma.GenerateOperationID(method, openAPIPath, struct{}{}),
		Summary:     huma.GenerateSummary(method, openAPIPath, struct{}{}),
		Method:      method,
		Path:        openAPIPath,
		Parameters:  params,
		Responses: map[string]*huma.Response{
			"200": {Description: "OK"},
		},
	})
}

func isOpenAPIMethod(method string) bool {
	switch method {
	case http.MethodGet,
		http.MethodPost,
		http.MethodPut,
		http.MethodPatch,
		http.MethodDelete,
		http.MethodHead,
		http.MethodOptions,
		http.MethodTrace:
		return true
	default:
		return false
	}
}

func hasOperation(oapi *huma.OpenAPI, method, path string) bool {
	if oapi == nil || oapi.Paths == nil {
		return false
	}
	item, ok := oapi.Paths[path]
	if !ok || item == nil {
		return false
	}
	switch method {
	case http.MethodGet:
		return item.Get != nil
	case http.MethodPost:
		return item.Post != nil
	case http.MethodPut:
		return item.Put != nil
	case http.MethodPatch:
		return item.Patch != nil
	case http.MethodDelete:
		return item.Delete != nil
	case http.MethodHead:
		return item.Head != nil
	case http.MethodOptions:
		return item.Options != nil
	case http.MethodTrace:
		return item.Trace != nil
	default:
		return false
	}
}

func normalizeClassicOpenAPIPath(rawPath string) (string, []*huma.Param) {
	clean := strings.TrimSuffix(rawPath, "{$}")
	if clean == "" {
		clean = "/"
	}
	var params []*huma.Param
	seen := make(map[string]struct{})
	normalized := pathParamRegexp.ReplaceAllStringFunc(clean, func(match string) string {
		name := strings.TrimSuffix(strings.TrimSuffix(strings.TrimPrefix(match, "{"), "}"), "...")
		if name == "" {
			return match
		}
		if _, ok := seen[name]; !ok {
			seen[name] = struct{}{}
			params = append(params, &huma.Param{
				Name:     name,
				In:       "path",
				Required: true,
				Schema:   &huma.Schema{Type: huma.TypeString},
			})
		}
		return "{" + name + "}"
	})
	return normalized, params
}

func shouldSkipClassicOpenAPIPath(root *Hyper, path string) bool {
	if root.openAPIDocsPath != "" && path == root.openAPIDocsPath {
		return true
	}
	if root.openAPIPath != "" && (path == root.openAPIPath ||
		strings.HasPrefix(path, root.openAPIPath+".") ||
		strings.HasPrefix(path, root.openAPIPath+"-")) {
		return true
	}
	if root.openAPISchemasPath != "" && (path == root.openAPISchemasPath ||
		strings.HasPrefix(path, root.openAPISchemasPath+"/")) {
		return true
	}
	return false
}

func requireAPI(h *Hyper) huma.API {
	if h == nil || h.api == nil {
		panic("hyper: OpenAPI/Huma API is disabled on this instance")
	}
	return h.api
}

func Register[I, O any](h *Hyper, op huma.Operation, handler func(context.Context, *I) (*O, error)) {
	huma.Register(requireAPI(h), op, handler)
}

func Get[I, O any](h *Hyper, path string, handler func(context.Context, *I) (*O, error), operationHandlers ...func(o *huma.Operation)) {
	huma.Get(requireAPI(h), path, handler, operationHandlers...)
}

func Post[I, O any](h *Hyper, path string, handler func(context.Context, *I) (*O, error), operationHandlers ...func(o *huma.Operation)) {
	huma.Post(requireAPI(h), path, handler, operationHandlers...)
}

func Put[I, O any](h *Hyper, path string, handler func(context.Context, *I) (*O, error), operationHandlers ...func(o *huma.Operation)) {
	huma.Put(requireAPI(h), path, handler, operationHandlers...)
}

func Patch[I, O any](h *Hyper, path string, handler func(context.Context, *I) (*O, error), operationHandlers ...func(o *huma.Operation)) {
	huma.Patch(requireAPI(h), path, handler, operationHandlers...)
}

func Delete[I, O any](h *Hyper, path string, handler func(context.Context, *I) (*O, error), operationHandlers ...func(o *huma.Operation)) {
	huma.Delete(requireAPI(h), path, handler, operationHandlers...)
}

func Head[I, O any](h *Hyper, path string, handler func(context.Context, *I) (*O, error), operationHandlers ...func(o *huma.Operation)) {
	huma.Head(requireAPI(h), path, handler, operationHandlers...)
}
