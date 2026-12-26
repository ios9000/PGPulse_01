package agent

import (
	"crypto/sha256"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/ios9000/PGPulse_01/internal/tlsfiles"
)

// maxTokens is how many tokens the agent accepts at a time: the current one,
// and its successor while it is being replaced.
const maxTokens = 2

// guard protects the agent's listener with the files named in the config.
type guard struct {
	cfg    Config
	files  *tlsfiles.Reloading[*guardMaterial]
	logger *slog.Logger
}

type guardMaterial struct {
	tls       *tls.Config // nil: plain HTTP
	clientCAs *x509.CertPool
	tokens    [][sha256.Size]byte
}

func newGuard(cfg Config, logger *slog.Logger) (*guard, error) {
	g := &guard{cfg: cfg, logger: logger}
	files, err := tlsfiles.Load(logger, g.load, nil)
	if err != nil {
		return nil, err
	}
	g.files = files
	return g, nil
}

func (g *guard) load(files *tlsfiles.Set) (*guardMaterial, error) {
	m := &guardMaterial{}
	var err error
	if g.cfg.TLSCert != "" {
		pair, err := files.KeyPair(g.cfg.TLSCert, g.cfg.TLSKey)
		if err != nil {
			return nil, err
		}
		m.tls = &tls.Config{
			MinVersion:   tls.VersionTLS12,
			Certificates: []tls.Certificate{pair},
			// A resumed session would skip the check of the client certificate.
			SessionTicketsDisabled: true,
		}
	}
	if g.cfg.ClientCAFile != "" {
		if m.clientCAs, err = files.CAs(g.cfg.ClientCAFile); err != nil {
			return nil, err
		}
		m.tls.ClientCAs = m.clientCAs
		m.tls.ClientAuth = tls.RequireAndVerifyClientCert
	}
	if g.cfg.TokenFile != "" {
		tokens, err := files.AgentTokens(g.cfg.TokenFile, maxTokens)
		if err != nil {
			return nil, err
		}
		for _, token := range tokens {
			m.tokens = append(m.tokens, sha256.Sum256([]byte(token)))
		}
	}
	return m, nil
}

// tlsConfig returns the TLS configuration of the listener, or nil for plain
// HTTP. Every new connection gets the certificate files as they are then.
func (g *guard) tlsConfig() *tls.Config {
	if g.cfg.TLSCert == "" {
		return nil
	}
	return &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) {
			return g.files.Get().tls, nil
		},
	}
}

// middleware lets only authenticated requests through. The certificate is
// checked here once more, and not only when the connection is opened, because
// PGPulse keeps connections open for days: a certificate that has expired, or
// whose CA was removed, must stop working on those too.
func (g *guard) middleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := g.files.Get()
		if g.cfg.ClientCAFile != "" {
			if err := g.checkCertificate(m, r); err != nil {
				g.refuse(w, r, http.StatusForbidden, err)
				return
			}
		}
		if g.cfg.TokenFile != "" {
			if err := checkToken(m, r); err != nil {
				w.Header().Set("WWW-Authenticate", "Bearer")
				g.refuse(w, r, http.StatusUnauthorized, err)
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (g *guard) checkCertificate(m *guardMaterial, r *http.Request) error {
	if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
		return errors.New("no client certificate")
	}
	cert := r.TLS.PeerCertificates[0]
	intermediates := x509.NewCertPool()
	for _, c := range r.TLS.PeerCertificates[1:] {
		intermediates.AddCert(c)
	}
	if _, err := cert.Verify(x509.VerifyOptions{
		Roots:         m.clientCAs,
		Intermediates: intermediates,
		KeyUsages:     []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
	}); err != nil {
		return fmt.Errorf("client certificate: %w", err)
	}
	for _, name := range cert.DNSNames {
		if slices.ContainsFunc(g.cfg.AllowedClients, func(allowed string) bool { return strings.EqualFold(allowed, name) }) {
			return nil
		}
	}
	return fmt.Errorf("client certificate for %q is not in allowed_clients", cert.DNSNames)
}

func checkToken(m *guardMaterial, r *http.Request) error {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return errors.New("no bearer token")
	}
	got := sha256.Sum256([]byte(strings.TrimSpace(token)))
	match := 0
	for _, want := range m.tokens {
		match |= subtle.ConstantTimeCompare(got[:], want[:])
	}
	if match != 1 {
		return errors.New("unknown token")
	}
	return nil
}

// refuse answers without saying why; the reason goes to the agent's log.
func (g *guard) refuse(w http.ResponseWriter, r *http.Request, status int, reason error) {
	g.logger.Warn("request refused", "remote", r.RemoteAddr, "path", r.URL.Path, "status", status, "reason", reason)
	http.Error(w, http.StatusText(status), status)
}
