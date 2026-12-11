package hyper

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"
)

func TestIP(t *testing.T) {
	server := New(HyperOption{})
	server.Get("/ip", func(c *Context) {
		ips := c.IP()
		c.JSON(ips)
	})

	tc := NewHyperTest(server)

	tests := []struct {
		name       string
		remoteAddr string
		xff        string
		expected   []string
	}{
		{
			name:       "ipv4 with X-Forwarded-For",
			remoteAddr: "127.0.0.1:12345",
			xff:        "192.168.1.1, 10.0.0.1",
			expected:   []string{"127.0.0.1", "192.168.1.1", "10.0.0.1"},
		},
		{
			name:       "ipv4 without X-Forwarded-For",
			remoteAddr: "192.168.0.1:54321",
			expected:   []string{"192.168.0.1"},
		},
		{
			name:       "ipv6 loopback with port",
			remoteAddr: "[::1]:12345",
			expected:   []string{"::1"},
		},
		{
			name:       "ipv6 full with port and X-Forwarded-For",
			remoteAddr: "[2001:db8::1]:8080",
			xff:        "2001:db8::2, 10.0.0.1",
			expected:   []string{"2001:db8::1", "2001:db8::2", "10.0.0.1"},
		},
		{
			name:       "ipv6 without port",
			remoteAddr: "::1",
			expected:   []string{"::1"},
		},
		{
			name:       "ipv4 without port",
			remoteAddr: "127.0.0.1",
			expected:   []string{"127.0.0.1"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/ip", nil)
			req.RemoteAddr = tt.remoteAddr
			if tt.xff != "" {
				req.Header.Set("X-Forwarded-For", tt.xff)
			}

			res := tc.Test(req)
			if res.Code != http.StatusOK {
				t.Fatalf("expected status code %d, got %d", http.StatusOK, res.Code)
			}

			var ips []string
			if err := json.Unmarshal(res.Body.Bytes(), &ips); err != nil {
				t.Fatalf("failed to unmarshal response body: %v", err)
			}

			if !reflect.DeepEqual(ips, tt.expected) {
				t.Errorf("expected IPs %v, got %v", tt.expected, ips)
			}
		})
	}
}
