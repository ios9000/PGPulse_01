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
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/ios9000/PGPulse_01/internal/config"
)

// writeTestCert writes a self-signed certificate for 127.0.0.1 and its key,
// and returns their paths and a pool that trusts the certificate.
func writeTestCert(t *testing.T) (certPath, keyPath string, pool *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "pgpulse-test"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		IPAddresses:  []net.IP{net.ParseIP("127.0.0.1")},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	dir := t.TempDir()
	certPath = filepath.Join(dir, "tls.crt")
	keyPath = filepath.Join(dir, "tls.key")
	if err := os.WriteFile(certPath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatalf("write cert: %v", err)
	}
	if err := os.WriteFile(keyPath, pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600); err != nil {
		t.Fatalf("write key: %v", err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatalf("parse certificate: %v", err)
	}
	pool = x509.NewCertPool()
	pool.AddCert(cert)
	return certPath, keyPath, pool
}

func TestNewHTTPServer_ExplicitLimits(t *testing.T) {
	srv, err := newHTTPServer(config.ServerConfig{Listen: "127.0.0.1:0"}, http.NotFoundHandler())
	if err != nil {
		t.Fatalf("newHTTPServer() error = %v", err)
	}
	if srv.ReadTimeout != config.DefaultReadTimeout || srv.WriteTimeout != config.DefaultWriteTimeout ||
		srv.ReadHeaderTimeout != config.DefaultReadHeaderTimeout || srv.IdleTimeout != config.DefaultIdleTimeout ||
		srv.MaxHeaderBytes != config.DefaultMaxHeaderBytes {
		t.Errorf("limits not set from defaults: read=%v write=%v header=%v idle=%v maxHeader=%d",
			srv.ReadTimeout, srv.WriteTimeout, srv.ReadHeaderTimeout, srv.IdleTimeout, srv.MaxHeaderBytes)
	}
	if srv.TLSConfig != nil {
		t.Error("TLS must be off when no certificate is configured")
	}

	srv, err = newHTTPServer(config.ServerConfig{
		Listen: "127.0.0.1:0", ReadHeaderTimeout: 3 * time.Second, IdleTimeout: 45 * time.Second, MaxHeaderBytes: 4096,
	}, http.NotFoundHandler())
	if err != nil {
		t.Fatalf("newHTTPServer() error = %v", err)
	}
	if srv.ReadHeaderTimeout != 3*time.Second || srv.IdleTimeout != 45*time.Second || srv.MaxHeaderBytes != 4096 {
		t.Errorf("configured limits not used: header=%v idle=%v maxHeader=%d",
			srv.ReadHeaderTimeout, srv.IdleTimeout, srv.MaxHeaderBytes)
	}
}

func TestNewHTTPServer_BadCertificate(t *testing.T) {
	dir := t.TempDir()
	_, err := newHTTPServer(config.ServerConfig{
		Listen:  "127.0.0.1:0",
		TLSCert: filepath.Join(dir, "missing.crt"),
		TLSKey:  filepath.Join(dir, "missing.key"),
	}, http.NotFoundHandler())
	if err == nil {
		t.Fatal("newHTTPServer() must fail when the certificate cannot be loaded")
	}
}

func TestServeHTTP_TLS(t *testing.T) {
	certPath, keyPath, pool := writeTestCert(t)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	addr := ln.Addr().String()
	if err := ln.Close(); err != nil {
		t.Fatalf("close probe listener: %v", err)
	}

	handler := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok")
	})
	srv, err := newHTTPServer(config.ServerConfig{Listen: addr, TLSCert: certPath, TLSKey: keyPath}, handler)
	if err != nil {
		t.Fatalf("newHTTPServer() error = %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- serveHTTP(srv) }()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
		if err := <-done; err != nil {
			t.Errorf("serveHTTP() error = %v", err)
		}
	})

	client := &http.Client{
		Timeout:   5 * time.Second,
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}},
	}
	var resp *http.Response
	for i := 0; i < 50; i++ {
		resp, err = client.Get("https://" + addr + "/")
		if err == nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("HTTPS request failed: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.TLS == nil || resp.TLS.Version < tls.VersionTLS12 {
		t.Errorf("response was not served over TLS 1.2 or newer")
	}

	// The same port must not answer plain HTTP with the application.
	plain, err := (&http.Client{Timeout: 5 * time.Second}).Get("http://" + addr + "/")
	if err == nil {
		defer func() { _ = plain.Body.Close() }()
		if plain.StatusCode == http.StatusOK {
			t.Errorf("plain HTTP request was served with 200 on the TLS listener")
		}
	}
}
