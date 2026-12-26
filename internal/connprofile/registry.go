package connprofile

import (
	"crypto/tls"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"

	"github.com/ios9000/PGPulse_01/internal/tlsfiles"
)

// ErrUnknownProfile is returned for a profile name that was not declared.
var ErrUnknownProfile = errors.New("unknown connection profile")

// Registry holds the opened profiles. A nil Registry has no profiles.
type Registry struct {
	entries map[string]*entry
}

// entry is one opened profile. It is the http.RoundTripper of its clients.
type entry struct {
	profile Profile
	files   *tlsfiles.Reloading[*material]
}

// material is what the files of a profile contain at one moment.
type material struct {
	transport *http.Transport
	password  string
	token     string
}

// Open validates the profiles and reads their files. Any problem is an error,
// so a server with a broken profile does not start. An expired certificate is
// the exception: it is logged, because it affects one connection only.
func Open(profiles []Profile, logger *slog.Logger) (*Registry, error) {
	if err := ValidateAll(profiles); err != nil {
		return nil, err
	}
	r := &Registry{entries: make(map[string]*entry, len(profiles))}
	for _, p := range profiles {
		files, err := tlsfiles.Load(logger.With("profile", p.Name), p.load, func(old *material) {
			// Requests already running finish on the old transport.
			old.transport.CloseIdleConnections()
		})
		if err != nil {
			return nil, fmt.Errorf("connection profile %q: %w", p.Name, err)
		}
		r.entries[p.Name] = &entry{profile: p, files: files}
	}
	return r, nil
}

// load reads and checks every file of the profile.
func (p Profile) load(files *tlsfiles.Set) (*material, error) {
	conf := &tls.Config{MinVersion: tls.VersionTLS12, ServerName: p.ServerName}
	m := &material{}
	var err error
	if p.CAFile != "" {
		if conf.RootCAs, err = files.CAs(p.CAFile); err != nil {
			return nil, err
		}
	}
	if p.CertFile != "" {
		pair, err := files.KeyPair(p.CertFile, p.KeyFile)
		if err != nil {
			return nil, err
		}
		conf.Certificates = []tls.Certificate{pair}
	}
	if p.PasswordFile != "" {
		if m.password, err = files.Password(p.PasswordFile); err != nil {
			return nil, err
		}
	}
	if p.TokenFile != "" {
		// The agent accepts two tokens while one is being replaced; PGPulse
		// sends one, so a second one here would be a mistake.
		tokens, err := files.AgentTokens(p.TokenFile, 1)
		if err != nil {
			return nil, err
		}
		m.token = tokens[0]
	}
	m.transport = &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       conf,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: time.Second,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       90 * time.Second,
	}
	return m, nil
}

func (r *Registry) entry(name string) (*entry, error) {
	if r == nil || r.entries[name] == nil {
		return nil, fmt.Errorf("%w %q", ErrUnknownProfile, name)
	}
	return r.entries[name], nil
}

// HTTPClient returns a client that connects with the named profile. Clients of
// one profile share their connections. The client speaks HTTPS only, does not
// follow redirects, and picks up replaced certificate files by itself.
func (r *Registry) HTTPClient(name string, timeout time.Duration) (*http.Client, error) {
	e, err := r.entry(name)
	if err != nil {
		return nil, err
	}
	return &http.Client{
		Transport: e,
		Timeout:   timeout,
		// A redirect would present the client certificate to a server that
		// the configuration does not name.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

// Login returns a function that gives the user name and the current password of
// the named profile, or nil when the profile has none.
func (r *Registry) Login(name string) func() (username, password string) {
	e, err := r.entry(name)
	if err != nil || e.profile.Username == "" {
		return nil
	}
	return func() (string, string) { return e.profile.Username, e.files.Get().password }
}

// Token returns a function that gives the current agent token of the named
// profile, or nil when the profile has none.
func (r *Registry) Token(name string) func() string {
	e, err := r.entry(name)
	if err != nil || e.profile.TokenFile == "" {
		return nil
	}
	return func() string { return e.files.Get().token }
}

// RoundTrip implements http.RoundTripper.
func (e *entry) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("connection profile %q is for https addresses only", e.profile.Name)
	}
	return e.files.Get().transport.RoundTrip(req)
}
