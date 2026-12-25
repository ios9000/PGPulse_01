package main

import (
	"crypto/tls"
	"errors"
	"fmt"
	"net/http"

	"github.com/ios9000/PGPulse_01/internal/config"
)

// newHTTPServer builds the HTTP server with every timeout and the header
// limit set explicitly. When TLS is configured the certificate is loaded
// here, so a bad path or a mismatched key stops the server at startup.
func newHTTPServer(cfg config.ServerConfig, handler http.Handler) (*http.Server, error) {
	cfg.ApplyDefaults()
	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           handler,
		ReadTimeout:       cfg.ReadTimeout,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
		WriteTimeout:      cfg.WriteTimeout,
		IdleTimeout:       cfg.IdleTimeout,
		MaxHeaderBytes:    cfg.MaxHeaderBytes,
	}
	if cfg.TLSEnabled() {
		cert, err := tls.LoadX509KeyPair(cfg.TLSCert, cfg.TLSKey)
		if err != nil {
			return nil, fmt.Errorf("load server.tls_cert and server.tls_key: %w", err)
		}
		srv.TLSConfig = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{cert},
		}
	}
	return srv, nil
}

// serveHTTP runs srv until it is shut down, over TLS when newHTTPServer
// loaded a certificate. A clean shutdown returns nil.
func serveHTTP(srv *http.Server) error {
	var err error
	if srv.TLSConfig != nil {
		err = srv.ListenAndServeTLS("", "")
	} else {
		err = srv.ListenAndServe()
	}
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
