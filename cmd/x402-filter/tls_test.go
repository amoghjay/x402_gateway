package main

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
)

// keyPair writes a self-signed certificate and its key, and returns their paths and a
// pool that trusts the certificate.
func keyPair(t *testing.T) (certFile, keyFile string, roots *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "x402-filter.test"},
		DNSNames:     []string{"x402-filter.test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	certFile, keyFile = filepath.Join(dir, "tls.crt"), filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certFile, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(keyFile, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots = x509.NewCertPool()
	roots.AddCert(cert)
	return certFile, keyFile, roots
}

// check asks the server's health service over the given credentials.
func check(t *testing.T, addr string, creds credentials.TransportCredentials) error {
	t.Helper()
	conn, err := grpc.NewClient(addr, grpc.WithTransportCredentials(creds))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Second)
	defer cancel()
	_, err = healthpb.NewHealthClient(conn).Check(ctx, &healthpb.HealthCheckRequest{})
	return err
}

func TestServerOptionsTLS(t *testing.T) {
	certFile, keyFile, roots := keyPair(t)
	opts, err := config{tlsCert: certFile, tlsKey: keyFile}.serverOptions()
	if err != nil {
		t.Fatal(err)
	}
	lis, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	srv := grpc.NewServer(opts...)
	healthpb.RegisterHealthServer(srv, health.NewServer())
	go func() { _ = srv.Serve(lis) }()
	t.Cleanup(srv.Stop)

	trusted := credentials.NewTLS(&tls.Config{RootCAs: roots, ServerName: "x402-filter.test", MinVersion: tls.VersionTLS12})
	if err := check(t, lis.Addr().String(), trusted); err != nil {
		t.Errorf("a TLS client that trusts the certificate: %v", err)
	}
	// A caller that does not validate the certificate, as a load balancer may not.
	unchecked := credentials.NewTLS(&tls.Config{InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) //nolint:gosec // the test's point
	if err := check(t, lis.Addr().String(), unchecked); err != nil {
		t.Errorf("a TLS client that skips validation: %v", err)
	}
	if err := check(t, lis.Addr().String(), insecure.NewCredentials()); err == nil {
		t.Error("a plaintext client was served by a TLS filter")
	}
}

func TestServerOptionsFlags(t *testing.T) {
	certFile, keyFile, _ := keyPair(t)
	if opts, err := (config{}).serverOptions(); err != nil || len(opts) != 0 {
		t.Errorf("no flags: %d options, %v; want plaintext", len(opts), err)
	}
	for name, c := range map[string]config{
		"a certificate without a key": {tlsCert: certFile},
		"a key without a certificate": {tlsKey: keyFile},
		"a missing file":              {tlsCert: filepath.Join(t.TempDir(), "none.crt"), tlsKey: keyFile},
		"the key as the certificate":  {tlsCert: keyFile, tlsKey: keyFile},
	} {
		if _, err := c.serverOptions(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestHealthzFollowsReadiness(t *testing.T) {
	ready := new(atomic.Bool)
	h := healthz(ready)
	get := func() int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/healthz", nil))
		return w.Code
	}
	if got := get(); got != http.StatusServiceUnavailable {
		t.Errorf("before the table is loaded: %d, want 503", got)
	}
	ready.Store(true)
	if got := get(); got != http.StatusOK {
		t.Errorf("ready: %d, want 200", got)
	}
	ready.Store(false)
	if got := get(); got != http.StatusServiceUnavailable {
		t.Errorf("draining: %d, want 503", got)
	}
}
