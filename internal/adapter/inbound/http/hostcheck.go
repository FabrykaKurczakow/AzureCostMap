package http

import (
	"net/http"
	"net/url"
	"strings"
)

// defaultAllowedHosts are the Host names serve always answers: the loopback names
// a local browser or MCP client uses.
var defaultAllowedHosts = []string{"localhost", "127.0.0.1", "::1"}

// AllowHosts wraps next so a request whose Host header (port ignored) is not
// localhost, 127.0.0.1, [::1] or one of extra gets 403. A DNS-rebinding page
// reaches the server under its own name, so this keeps it from reading the API.
// extra names are compared case-insensitively; IPv6 literals may be bracketed.
func AllowHosts(next http.Handler, extra []string) http.Handler {
	allowed := make(map[string]bool, len(defaultAllowedHosts)+len(extra))
	for _, h := range defaultAllowedHosts {
		allowed[h] = true
	}
	for _, h := range extra {
		allowed[strings.ToLower(strings.Trim(h, "[]"))] = true
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Hostname drops the port and the IPv6 brackets: "[::1]:8080" → "::1".
		host := strings.ToLower((&url.URL{Host: r.Host}).Hostname())
		if !allowed[host] {
			http.Error(w, "forbidden: host not allowed", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}
