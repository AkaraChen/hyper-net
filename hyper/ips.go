package hyper

import (
	"net"
	"strings"
)

func (c *Context) IP() []string {
	var ips []string
	if addr := strings.TrimSpace(c.Req.RemoteAddr); addr != "" {
		if host, _, err := net.SplitHostPort(addr); err == nil {
			if host = strings.TrimSpace(host); host != "" {
				ips = append(ips, host)
			}
		} else if host = strings.TrimSpace(strings.Trim(addr, "[]")); host != "" {
			ips = append(ips, host)
		}
	}
	if xff := c.Req.Header.Get(HeaderXForwardedFor); xff != "" {
		for _, ip := range strings.Split(xff, ",") {
			if trimmed := strings.TrimSpace(ip); trimmed != "" {
				ips = append(ips, trimmed)
			}
		}
	}
	return ips
}
