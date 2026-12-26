package config

import (
	"fmt"
	"net"
	"net/netip"
	"strings"
)

// validateTrustedProxies checks that every server.trusted_proxies entry is an
// IP address or a CIDR range. A range that covers every address is refused:
// it would let any client choose the address it is rate-limited under.
func validateTrustedProxies(entries []string) error {
	for _, entry := range entries {
		s := strings.TrimSpace(entry)
		if strings.Contains(s, "/") {
			p, err := netip.ParsePrefix(s)
			if err != nil {
				return fmt.Errorf("server.trusted_proxies: %q is not a valid CIDR range", entry)
			}
			if p.Bits() == 0 {
				return fmt.Errorf("server.trusted_proxies: %q trusts every address, which lets any client forge "+
					"its address; list only the addresses of your reverse proxies", entry)
			}
			continue
		}
		if _, err := netip.ParseAddr(s); err != nil {
			return fmt.Errorf("server.trusted_proxies: %q is not a valid IP address or CIDR range", entry)
		}
	}
	return nil
}

// LoadOptions carries command-line overrides that must be known before the
// configuration is validated.
type LoadOptions struct {
	// DisableAuth is the --no-auth flag. It turns authentication off before
	// validation, so a config without auth settings still loads.
	DisableAuth bool
}

// placeholderJWTSecrets are the example secrets that have shipped in PGPulse
// config files and documentation. They are public, so a server that signs
// tokens with one of them accepts tokens forged by anyone.
var placeholderJWTSecrets = []string{
	"change-me-to-at-least-32-characters-long",
	"your-secret-key-at-least-32-characters-long",
	"change-me-to-a-random-string",
}

// placeholderPasswords are the example initial admin passwords that have
// shipped in PGPulse config files and documentation.
var placeholderPasswords = []string{
	"changeme",
	"change_me",
	"change-me",
}

// IsPlaceholderJWTSecret reports whether secret is one of the published
// example secrets, or is plainly an unedited "change me" placeholder.
func IsPlaceholderJWTSecret(secret string) bool {
	s := strings.ToLower(strings.TrimSpace(secret))
	for _, p := range placeholderJWTSecrets {
		if s == p {
			return true
		}
	}
	return strings.HasPrefix(s, "change-me") || strings.HasPrefix(s, "changeme") ||
		strings.HasPrefix(s, "change_me")
}

// IsPlaceholderPassword reports whether password is one of the published
// example passwords. The comparison ignores case, so CHANGE_ME matches.
func IsPlaceholderPassword(password string) bool {
	s := strings.ToLower(strings.TrimSpace(password))
	for _, p := range placeholderPasswords {
		if s == p {
			return true
		}
	}
	return false
}

// PlaceholderPasswords returns the published example passwords, for callers
// that need to test a stored hash against them.
func PlaceholderPasswords() []string {
	return []string{"changeme", "CHANGE_ME", "change-me"}
}

// ResolveListen applies the listen-address policy and returns the address the
// HTTP server must bind.
//
// With authentication enabled the address is returned unchanged. With
// authentication disabled every request is served as super_admin, so the
// server may only listen on a loopback address:
//   - an address without a host (":8989") is narrowed to 127.0.0.1 and
//     narrowed is true;
//   - a loopback host (127.0.0.0/8, ::1, localhost) is returned unchanged;
//   - any other host is an error unless allowRemoteNoAuth is set.
func ResolveListen(listen string, authEnabled, allowRemoteNoAuth bool) (addr string, narrowed bool, err error) {
	if authEnabled || allowRemoteNoAuth {
		return listen, false, nil
	}
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		return "", false, fmt.Errorf("server.listen %q is not a valid host:port address: %w", listen, err)
	}
	if host == "" {
		return net.JoinHostPort("127.0.0.1", port), true, nil
	}
	if IsLoopbackHost(host) {
		return listen, false, nil
	}
	return "", false, fmt.Errorf(
		"refusing to listen on %q with authentication disabled: every request would be served as super_admin; "+
			"enable auth, listen on 127.0.0.1 or ::1, or pass --allow-remote-no-auth to accept the risk", listen)
}

// IsLoopbackHost reports whether host is localhost or a loopback IP address.
func IsLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// CheckTransport applies the transport policy to the address the server is
// about to bind. Logins, bearer tokens and instance DSNs cross this listener,
// so plain HTTP is accepted on a loopback address only. Any other address
// needs TLS (server.tls_cert and server.tls_key), unless allowInsecureHTTP
// says that something in front of the server terminates TLS.
func CheckTransport(listen string, tlsEnabled, allowInsecureHTTP bool) error {
	if tlsEnabled || allowInsecureHTTP {
		return nil
	}
	host, _, err := net.SplitHostPort(listen)
	if err != nil {
		return fmt.Errorf("server.listen %q is not a valid host:port address: %w", listen, err)
	}
	if host != "" && IsLoopbackHost(host) {
		return nil
	}
	return fmt.Errorf(
		"refusing to serve plain HTTP on %q: passwords, tokens and instance DSNs would cross the network unencrypted; "+
			"set server.tls_cert and server.tls_key, listen on 127.0.0.1 or ::1, or, when a reverse proxy terminates TLS, "+
			"set server.allow_insecure_http: true or pass --insecure-http", listen)
}
