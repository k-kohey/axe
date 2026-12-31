package nethook_test

import (
	"compress/gzip"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// certificateAuthority signs the certificates of an intercepting proxy, the way
// mitmproxy or Charles does.
type certificateAuthority struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
	pem  []byte
}

func newCertificateAuthority(t *testing.T) *certificateAuthority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "nethook test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(48 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &certificateAuthority{
		key:  key,
		cert: cert,
		pem:  pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
	}
}

func (ca *certificateAuthority) issue(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: hello.ServerName},
		DNSNames:     []string{hello.ServerName},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(24 * time.Hour),
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		return nil, err
	}
	return &tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

// startProxy runs an HTTP proxy that opens HTTPS tunnels with certificates from
// ca. It answers every request itself, with a body that describes what it got:
// "METHOD host/path?query length=N body".
func startProxy(t *testing.T, ca *certificateAuthority) string {
	t.Helper()

	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch r.URL.Path {
		case "/redirect":
			w.Header().Set("Location", "/landed")
			w.WriteHeader(http.StatusFound)
			_, _ = io.WriteString(w, "found")
			return
		case "/redirect-with-body":
			http.Redirect(w, r, "/landed", http.StatusTemporaryRedirect)
			return
		case "/login":
			w.Header().Set("WWW-Authenticate", `Basic realm="test"`)
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "denied")
			return
		case "/gzip":
			w.Header().Set("Content-Encoding", "gzip")
			compressed := gzip.NewWriter(w)
			_, _ = io.WriteString(compressed, "unpacked")
			_ = compressed.Close()
			return
		}
		w.Header().Set("X-Proxy", "yes")
		target := r.Host + r.URL.Path
		if r.URL.RawQuery != "" {
			target += "?" + r.URL.RawQuery
		}
		_, _ = fmt.Fprintf(w, "%s %s length=%d %s", r.Method, target, r.ContentLength, body) //nolint:gosec // G705: read by a test, not by a browser
	})

	tunnels := &tunnelListener{conns: make(chan net.Conn), closed: make(chan struct{})}
	silent := log.New(io.Discard, "", 0) // refused handshakes are part of the tests
	inner := &http.Server{Handler: answer, ErrorLog: silent, ReadHeaderTimeout: time.Minute}
	go func() { _ = inner.Serve(tunnels) }()

	outer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			answer.ServeHTTP(w, r)
			return
		}
		conn, _, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
		select {
		case tunnels.conns <- tls.Server(conn, &tls.Config{GetCertificate: ca.issue, MinVersion: tls.VersionTLS12}):
		case <-tunnels.closed:
			_ = conn.Close()
		}
	}))
	t.Cleanup(func() {
		_ = inner.Close()
		outer.Close()
	})
	return outer.URL
}

// tunnelListener serves the connections that CONNECT requests open.
type tunnelListener struct {
	conns  chan net.Conn
	closed chan struct{}
}

func (l *tunnelListener) Accept() (net.Conn, error) {
	select {
	case conn := <-l.conns:
		return conn, nil
	case <-l.closed:
		return nil, net.ErrClosed
	}
}

func (l *tunnelListener) Close() error {
	close(l.closed)
	return nil
}

func (l *tunnelListener) Addr() net.Addr { return &net.TCPAddr{} }
