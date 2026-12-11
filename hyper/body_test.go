package hyper

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestBodyText(t *testing.T) {
	server := New(HyperOption{})
	server.Post("/echo", func(c *Context) {
		text, err := c.Body.Text()
		if err != nil {
			c.Status(http.StatusInternalServerError).Text([]byte(err.Error()))
			return
		}
		c.Text([]byte(text))
	})

	tc := NewHyperTest(server)

	t.Run("non-empty body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader("hello hyper body"))
		res := tc.Test(req)
		if res.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d", res.Code)
		}
		if res.Body.String() != "hello hyper body" {
			t.Fatalf("expected 'hello hyper body', got %q", res.Body.String())
		}
	})

	t.Run("empty body", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/echo", strings.NewReader(""))
		res := tc.Test(req)
		if res.Code != http.StatusOK {
			t.Fatalf("expected status 200, got %d", res.Code)
		}
		if res.Body.String() != "" {
			t.Fatalf("expected empty body, got %q", res.Body.String())
		}
	})

	t.Run("nil request body", func(t *testing.T) {
		b := &Body{req: httptest.NewRequest(http.MethodGet, "/echo", nil)}
		b.req.Body = nil
		text, err := b.Text()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if text != "" {
			t.Fatalf("expected empty string, got %q", text)
		}
	})
}
