package connprofile

import (
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"sync"
	"time"
)

const (
	// expiryWarning is how long before a certificate expires the log starts
	// to warn about it.
	expiryWarning = 30 * 24 * time.Hour
	// expiryCheckInterval is how often that warning is repeated.
	expiryCheckInterval = 24 * time.Hour
)

// ErrUnknownProfile is returned for a profile name that was not declared.
var ErrUnknownProfile = errors.New("unknown connection profile")

// Registry holds the opened profiles. A nil Registry has no profiles.
type Registry struct {
	entries map[string]*entry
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
		e := &entry{profile: p, logger: logger, now: time.Now}
		m, err := p.load()
		if err != nil {
			return nil, fmt.Errorf("connection profile %q: %w", p.Name, err)
		}
		e.use(m)
		e.warnExpiry()
		r.entries[p.Name] = e
	}
	return r, nil
}

// HTTPClient returns a client that connects with the named profile. Clients of
// one profile share their connections. The client speaks HTTPS only, does not
// follow redirects, and picks up replaced certificate files by itself.
func (r *Registry) HTTPClient(name string, timeout time.Duration) (*http.Client, error) {
	if r == nil || r.entries[name] == nil {
		return nil, fmt.Errorf("%w %q", ErrUnknownProfile, name)
	}
	return &http.Client{
		Transport: r.entries[name],
		Timeout:   timeout,
		// A redirect would present the client certificate to a server that
		// the configuration does not name.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}, nil
}

// Login returns a function that gives the user name and the current password of
// the named profile, or nil when the profile has none.
func (r *Registry) Login(name string) func() (username, password string) {
	if r == nil || r.entries[name] == nil || r.entries[name].profile.Username == "" {
		return nil
	}
	e := r.entries[name]
	return func() (string, string) {
		_, password := e.current()
		return e.profile.Username, password
	}
}

// entry is one opened profile. It is the http.RoundTripper of its clients.
type entry struct {
	profile Profile
	logger  *slog.Logger
	now     func() time.Time

	mu         sync.Mutex
	material   *material
	transport  *http.Transport
	reloadErr  string    // last logged reload failure, to log each one once
	nextExpiry time.Time // when to look at certificate expiry again
}

// RoundTrip implements http.RoundTripper.
func (e *entry) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme != "https" {
		if req.Body != nil {
			_ = req.Body.Close()
		}
		return nil, fmt.Errorf("connection profile %q is for https addresses only", e.profile.Name)
	}
	transport, _ := e.current()
	return transport.RoundTrip(req)
}

// current returns the transport and password for the files as they are now. When a file
// changed, all of them are read again. If that fails, for example because the
// new certificate is in place but its key is not yet, the previous ones stay
// in use and the next request tries again.
func (e *entry) current() (transport *http.Transport, password string) {
	e.mu.Lock()
	defer e.mu.Unlock()

	if e.filesChanged() {
		m, err := e.profile.load()
		switch {
		case err == nil:
			e.use(m)
			e.reloadErr = ""
			e.nextExpiry = time.Time{}
			e.logger.Info("connection profile reloaded", "profile", e.profile.Name)
		case err.Error() != e.reloadErr:
			e.reloadErr = err.Error()
			e.logger.Error("connection profile files changed but cannot be used, keeping the previous ones",
				"profile", e.profile.Name, "err", err)
		}
	}
	if !e.now().Before(e.nextExpiry) {
		e.warnExpiry()
	}
	return e.transport, e.material.password
}

func (e *entry) filesChanged() bool {
	for _, s := range e.material.stamps {
		if s.changed() {
			return true
		}
	}
	return false
}

// use switches to m. Requests already running finish on the old transport.
func (e *entry) use(m *material) {
	old := e.transport
	e.material = m
	e.transport = &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DialContext:           (&net.Dialer{Timeout: 5 * time.Second, KeepAlive: 30 * time.Second}).DialContext,
		TLSClientConfig:       m.tls,
		TLSHandshakeTimeout:   5 * time.Second,
		ExpectContinueTimeout: time.Second,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       90 * time.Second,
	}
	if old != nil {
		old.CloseIdleConnections()
	}
}

// warnExpiry logs certificates that have expired or soon will.
func (e *entry) warnExpiry() {
	now := e.now()
	e.nextExpiry = now.Add(expiryCheckInterval)
	for _, c := range e.material.certs {
		attrs := []any{"profile", e.profile.Name, "file", c.file, "subject", c.subject, "not_after", c.notAfter.UTC().Format(time.RFC3339)}
		switch left := c.notAfter.Sub(now); {
		case left <= 0:
			e.logger.Error("certificate has expired, connections that use it will fail", attrs...)
		case left < expiryWarning:
			e.logger.Warn("certificate expires soon", append(attrs, "days_left", int(left.Hours()/24))...)
		}
	}
}
