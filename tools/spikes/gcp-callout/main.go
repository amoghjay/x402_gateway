// Command gcp-callout is a throwaway ext_proc server for the Google Cloud load balancer
// spike (docs/design/ext-proc-hosts.md). It is not shipped. It logs everything a host
// sends it, and does what the request's path asks, so each spike question is one curl:
//
//	/spike/deny-request      402 with a body at request headers
//	/spike/deny-response     402 with a body at response headers (the Sync withhold)
//	/spike/hold-request/N    wait N seconds at request headers, then continue
//	/spike/hold-response/N   wait N seconds at response headers, then continue
//	/spike/hold-deny/N       wait N seconds at response headers, then the 402
//	anything else            continue, adding x-spike-seen to the request and response
//
// It serves gRPC and a plain 200 (for a load balancer's health check) on one TLS port,
// with a certificate it makes for itself at startup.
package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"os"
	"strconv"
	"strings"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"google.golang.org/grpc"
	"google.golang.org/protobuf/encoding/protojson"
)

var log = slog.New(slog.NewJSONHandler(os.Stdout, nil))

type server struct {
	extprocv3.UnimplementedExternalProcessorServer
}

func (server) Process(stream extprocv3.ExternalProcessor_ProcessServer) error {
	path := ""
	start := time.Now()
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) {
			log.Info("stream closed", "path", path, "ms", time.Since(start).Milliseconds())
			return nil
		}
		if err != nil {
			log.Info("stream error", "path", path, "ms", time.Since(start).Milliseconds(), "err", err.Error())
			return err
		}
		// The whole message, as the host sent it: headers, attributes, metadata_context.
		log.Info("message", "path", path, "request", json.RawMessage(protojson.Format(req)))

		var resp *extprocv3.ProcessingResponse
		switch r := req.Request.(type) {
		case *extprocv3.ProcessingRequest_RequestHeaders:
			for _, h := range r.RequestHeaders.GetHeaders().GetHeaders() {
				if h.GetKey() == ":path" {
					path = h.GetValue() + string(h.GetRawValue())
				}
			}
			switch action, n := parse(path); action {
			case "deny-request":
				resp = deny("request headers")
			case "hold-request":
				time.Sleep(n)
				resp = requestContinue()
			default:
				resp = requestContinue()
			}
		case *extprocv3.ProcessingRequest_ResponseHeaders:
			switch action, n := parse(path); action {
			case "deny-response":
				resp = deny("response headers")
			case "hold-response":
				time.Sleep(n)
				resp = responseContinue()
			case "hold-deny":
				time.Sleep(n)
				resp = deny("response headers, after a hold")
			default:
				resp = responseContinue()
			}
		default:
			log.Info("unexpected phase", "path", path)
			return nil
		}
		if err := stream.Send(resp); err != nil {
			log.Info("send error", "path", path, "err", err.Error())
			return err
		}
		log.Info("answered", "path", path, "immediate", resp.GetImmediateResponse() != nil, "ms", time.Since(start).Milliseconds())
	}
}

// parse reads "/spike/<action>[/<seconds>]" from a path.
func parse(path string) (string, time.Duration) {
	path, _, _ = strings.Cut(path, "?")
	rest, ok := strings.CutPrefix(path, "/spike/")
	if !ok {
		return "", 0
	}
	action, secs, _ := strings.Cut(rest, "/")
	n, _ := strconv.ParseFloat(secs, 64)
	return action, time.Duration(n * float64(time.Second))
}

func set(k, v string) *corev3.HeaderValueOption {
	return &corev3.HeaderValueOption{Header: &corev3.HeaderValue{Key: k, RawValue: []byte(v)}}
}

func deny(where string) *extprocv3.ProcessingResponse {
	return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ImmediateResponse{
		ImmediateResponse: &extprocv3.ImmediateResponse{
			Status: &typev3.HttpStatus{Code: typev3.StatusCode_PaymentRequired},
			Headers: &extprocv3.HeaderMutation{SetHeaders: []*corev3.HeaderValueOption{
				set("content-type", "application/json"),
				set("payment-required", "c3Bpa2U="),
				set("x-spike-denied-at", where),
			}},
			Body:    []byte(`{"x402Version":2,"error":"spike","deniedAt":"` + where + `"}` + "\n"),
			Details: "spike_denied",
		},
	}}
}

func requestContinue() *extprocv3.ProcessingResponse {
	return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestHeaders{
		RequestHeaders: &extprocv3.HeadersResponse{Response: &extprocv3.CommonResponse{
			HeaderMutation: &extprocv3.HeaderMutation{SetHeaders: []*corev3.HeaderValueOption{set("x-spike-seen", "request")}},
		}},
	}}
}

func responseContinue() *extprocv3.ProcessingResponse {
	return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ResponseHeaders{
		ResponseHeaders: &extprocv3.HeadersResponse{Response: &extprocv3.CommonResponse{
			HeaderMutation: &extprocv3.HeaderMutation{SetHeaders: []*corev3.HeaderValueOption{set("x-spike-seen", "response")}},
		}},
	}}
}

// selfSigned makes a certificate for this process: the spike asks whether the load
// balancer accepts one.
func selfSigned() (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()),
		Subject:      pkix.Name{CommonName: "gcp-callout.spike"},
		DNSNames:     []string{"gcp-callout.spike", "localhost"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(30 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, nil
}

func main() {
	addr := flag.String("listen", ":8443", "TLS listen address: gRPC (ext_proc) and a plain 200 for health checks")
	health := flag.String("health", ":9090", "plain HTTP listen address that answers 200")
	flag.Parse()

	g := grpc.NewServer()
	extprocv3.RegisterExternalProcessorServer(g, server{})
	cert, err := selfSigned()
	if err != nil {
		log.Error("certificate", "err", err.Error())
		os.Exit(1)
	}
	srv := &http.Server{
		Addr:              *addr,
		ReadHeaderTimeout: 10 * time.Second,
		TLSConfig:         &tls.Config{Certificates: []tls.Certificate{cert}, NextProtos: []string{"h2", "http/1.1"}, MinVersion: tls.VersionTLS12},
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.ProtoMajor == 2 && strings.HasPrefix(r.Header.Get("Content-Type"), "application/grpc") {
				g.ServeHTTP(w, r)
				return
			}
			// Anything else is taken to be a health check; logged, to see what probes arrive.
			log.Info("http", "proto", r.Proto, "method", r.Method, "path", r.URL.Path, "ua", r.UserAgent(), "from", r.RemoteAddr)
			_, _ = w.Write([]byte("ok\n"))
		}),
	}
	// A plain HTTP port, standing in for the filter's metrics listener: can a
	// HealthCheckPolicy point the load balancer's health check here instead?
	go func() {
		plain := &http.Server{Addr: *health, ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			log.Info("plain http", "proto", r.Proto, "path", r.URL.Path, "ua", r.UserAgent(), "from", r.RemoteAddr)
			_, _ = w.Write([]byte("ok\n"))
		})}
		log.Error("plain listener", "err", plain.ListenAndServe().Error())
	}()
	log.Info("listening", "addr", *addr)
	if err := srv.ListenAndServeTLS("", ""); err != nil {
		log.Error("exit", "err", err.Error())
		os.Exit(1)
	}
}
