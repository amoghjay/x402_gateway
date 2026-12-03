package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials"
)

// serverOptions turns -tls-cert and -tls-key into the gRPC server's options: none when
// both are unset (plaintext, as Envoy in the same cluster or Compose network calls it),
// TLS when both are set. The pair is read once; a rotated certificate needs a restart.
// The caller is not asked for a certificate.
func (c config) serverOptions() ([]grpc.ServerOption, error) {
	if c.tlsCert == "" && c.tlsKey == "" {
		return nil, nil
	}
	if c.tlsCert == "" || c.tlsKey == "" {
		return nil, errors.New("-tls-cert and -tls-key go together: set both, or neither for plaintext")
	}
	cert, err := tls.LoadX509KeyPair(c.tlsCert, c.tlsKey)
	if err != nil {
		return nil, fmt.Errorf("-tls-cert, -tls-key: %w", err)
	}
	return []grpc.ServerOption{grpc.Creds(credentials.NewTLS(&tls.Config{
		Certificates: []tls.Certificate{cert},
		MinVersion:   tls.VersionTLS12,
	}))}, nil
}

// healthz answers 200 while the filter is ready and 503 while it is not: the gRPC health
// service's "readiness", over plain HTTP. The gRPC port may serve TLS, which a load
// balancer's HTTP health check cannot use, nor a kubelet's gRPC probe by default.
func healthz(ready *atomic.Bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if !ready.Load() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok\n"))
	})
}
