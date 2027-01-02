// Package webguard protects HTTP servers on this Mac, which have no authentication, from the websites
// that the user visits.
package webguard

import (
	"encoding/json"
	"net"
	"net/http"
	"strings"
)

// RejectWebsites keeps websites that the user visits from using the server through the browser.
// Other programs are not affected. Websites can still send GET requests, but not read the answers.
func RejectWebsites(next http.Handler) http.Handler {
	crossOrigin := http.NewCrossOriginProtection()
	crossOrigin.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reject(w, "requests of other websites are not allowed")
	}))
	next = crossOrigin.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isLoopback(r) && !isNumericOrLocalhost(r.Host) {
			reject(w, "use localhost or an IP address instead of "+r.Host)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func reject(w http.ResponseWriter, reason string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": reason})
}

func isLoopback(r *http.Request) bool {
	addr, ok := r.Context().Value(http.LocalAddrContextKey).(*net.TCPAddr)
	return ok && addr.IP.IsLoopback()
}

// isNumericOrLocalhost reports whether the browser got to this host without DNS. A website controls
// what its name stands for, so a name can lead here although it belongs to the website.
func isNumericOrLocalhost(host string) bool {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	return strings.EqualFold(host, "localhost") || net.ParseIP(strings.Trim(host, "[]")) != nil
}
