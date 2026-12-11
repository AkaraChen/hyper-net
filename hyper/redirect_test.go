package hyper

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRedirect(t *testing.T) {
	server := New(HyperOption{})
	server.Get("/redirect", func(c *Context) {
		c.Redirect("/target", false)
	})

	tc := NewHyperTest(server)
	req := httptest.NewRequest(http.MethodGet, "/redirect", nil)
	res := tc.Test(req)
	resp := res.Result()
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusFound {
		t.Errorf("expected status code %d, got %d", http.StatusFound, resp.StatusCode)
	}

	location := resp.Header.Get("Location")
	if location != "/target" {
		t.Errorf("expected Location header to be '/target', got %q", location)
	}

	// Test permanent redirect
	server.Get("/permanent-redirect", func(c *Context) {
		c.Redirect("/permanent-target", true)
	})

	req = httptest.NewRequest(http.MethodGet, "/permanent-redirect", nil)
	res = tc.Test(req)
	permResp := res.Result()
	defer permResp.Body.Close()

	if permResp.StatusCode != http.StatusMovedPermanently {
		t.Errorf("expected status code %d, got %d", http.StatusMovedPermanently, permResp.StatusCode)
	}

	location = permResp.Header.Get("Location")
	if location != "/permanent-target" {
		t.Errorf("expected Location header to be '/permanent-target', got %q", location)
	}
}
