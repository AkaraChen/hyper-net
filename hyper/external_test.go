package hyper_test

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/AkaraChen/hyper-net/hyper"
)

type extHeaderMiddleware struct {
	key   string
	value string
}

func (m extHeaderMiddleware) Handler(next hyper.HandlerFunc) hyper.HandlerFunc {
	return func(c *hyper.Context) {
		c.Header.Set(m.key, m.value)
		next(c)
	}
}

type extCtxKey struct{}

type statusCaptureWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusCaptureWriter) WriteHeader(code int) {
	w.status = code
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusCaptureWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

func TestExternalPackageMiddlewareAndAPI(t *testing.T) {
	if hyper.Propagator == nil {
		t.Fatal("expected exported hyper.Propagator to be non-nil")
	}

	var logBuf bytes.Buffer
	customLogger := slog.New(slog.NewTextHandler(&logBuf, nil))

	stdMW := func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			cw := &statusCaptureWriter{ResponseWriter: w, status: http.StatusOK}
			cw.Header().Set("X-Std-Middleware", "applied")
			ctx := context.WithValue(r.Context(), extCtxKey{}, "from-std-mw")
			next.ServeHTTP(cw, r.WithContext(ctx))
			if cw.status != http.StatusCreated {
				t.Errorf("expected wrapped status 201, got %d", cw.status)
			}
		})
	}

	customFuncMW := hyper.MiddlewareFunc(func(next hyper.HandlerFunc) hyper.HandlerFunc {
		return func(c *hyper.Context) {
			c.Header.Set("X-Custom-Func", "ok")
			next(c)
		}
	})

	server := hyper.New(hyper.HyperOption{
		Middlewares: []hyper.Middleware{
			hyper.NewLogger(customLogger),
			hyper.NewEnvironmentContextMiddleware("external-test"),
			extHeaderMiddleware{key: "X-Struct-MW", value: "enabled"},
			customFuncMW,
			hyper.HTTPMiddleware(stdMW),
		},
		OTel: &hyper.OTelOption{
			ServiceName: "external-pkg-test",
			LogHandler:  customLogger.Handler(),
		},
	})
	defer server.Shutdown(context.Background())

	if server.Telemetry() == nil || server.Logger() == nil {
		t.Fatal("expected Telemetry() and Logger() on root server")
	}

	server.Post("/ext/{item}", func(c *hyper.Context) {
		q := c.Query().Get("tag")
		cookies := c.Cookies()
		cookieVal := ""
		if len(cookies) > 0 {
			cookieVal = cookies[0].Name + "=" + cookies[0].Value
		}
		stdVal, _ := c.Value(extCtxKey{}).(string)
		c.Status(http.StatusCreated)
		_ = c.JSON(map[string]string{
			"item":   c.PathValue("item"),
			"tag":    q,
			"cookie": cookieVal,
			"env":    hyper.EnvironmentFromContext(c),
			"std":    stdVal,
			"form":   c.FormValue("note"),
		})
	})

	req := httptest.NewRequest(http.MethodPost, "/ext/widget?tag=v1", strings.NewReader("note=hello"))
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.AddCookie(&http.Cookie{Name: "pref", Value: "compact"})

	res := hyper.NewHyperTest(server).Test(req)
	if res.Code != http.StatusCreated {
		t.Fatalf("expected 201, got %d (%s)", res.Code, res.Body.String())
	}
	if res.Header().Get("X-Struct-MW") != "enabled" ||
		res.Header().Get("X-Custom-Func") != "ok" ||
		res.Header().Get("X-Std-Middleware") != "applied" {
		t.Fatalf("missing middleware headers: %v", res.Header())
	}

	var payload map[string]string
	if err := json.Unmarshal(res.Body.Bytes(), &payload); err != nil {
		t.Fatal(err)
	}
	if payload["item"] != "widget" ||
		payload["tag"] != "v1" ||
		payload["cookie"] != "pref=compact" ||
		payload["env"] != "external-test" ||
		payload["std"] != "from-std-mw" ||
		payload["form"] != "hello" {
		t.Fatalf("unexpected response payload: %+v", payload)
	}

	if !strings.Contains(logBuf.String(), "route=/ext/{item}") {
		t.Fatalf("expected custom logger to receive route=/ext/{item}, got %q", logBuf.String())
	}
}
