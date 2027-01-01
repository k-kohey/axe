package simulatorserver

import (
	"errors"
	"net"
	"net/http"
	"strings"
)

// rejectWebsites keeps websites that the user visits from using the server through the browser.
// Other programs are not affected. The rest of the API relies on this, as it has no authentication.
func rejectWebsites(next http.Handler) http.Handler {
	crossOrigin := http.NewCrossOriginProtection()
	crossOrigin.SetDenyHandler(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeError(w, http.StatusForbidden, errors.New("requests of other websites are not allowed"))
	}))
	next = crossOrigin.Handler(next)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isLoopback(r) && !isNumericOrLocalhost(r.Host) {
			writeError(w, http.StatusForbidden, errors.New("use localhost or an IP address instead of "+r.Host))
			return
		}
		next.ServeHTTP(w, r)
	})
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
