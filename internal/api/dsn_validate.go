package api

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// maxDSNLength bounds the connection string accepted from a caller.
const maxDSNLength = 4096

// allowedDSNKeywords are the only connection parameters a caller may set for
// a monitored instance. Everything else is refused, in particular the
// file-reading ones (sslrootcert, sslcert, sslkey, passfile, service,
// servicefile) and the ones that change how the connection is made (hostaddr,
// options, target_session_attrs).
var allowedDSNKeywords = map[string]bool{
	"host":     true,
	"port":     true,
	"user":     true,
	"password": true,
	"database": true, // "dbname" is normalised to "database"
	"sslmode":  true,
}

var allowedSSLModes = map[string]bool{
	"disable":     true,
	"allow":       true,
	"prefer":      true,
	"require":     true,
	"verify-ca":   true,
	"verify-full": true,
}

// hostnamePattern accepts DNS names. IP literals are checked with net.ParseIP.
var hostnamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9._-]{0,251}[A-Za-z0-9])?$`)

// dsnError is a validation failure whose message is safe to return to the
// caller: it names the problem and never contains driver or file-system detail.
type dsnError struct{ msg string }

func (e *dsnError) Error() string { return e.msg }

func dsnErrorf(format string, args ...any) error {
	return &dsnError{msg: fmt.Sprintf(format, args...)}
}

// validatedDSN is a connection string rebuilt from allow-listed parts.
type validatedDSN struct {
	DSN  string // canonical postgres:// URL; the only form that is stored or dialled
	Host string
	Port int
}

// validateInstanceDSN parses a caller-supplied connection string (URL or
// keyword/value form) without touching the network or the file system,
// refuses anything outside the allow-list, and returns a canonical URL built
// only from the accepted parts. The raw string is never handed to pgx, so a
// difference between this parser and the driver's cannot smuggle a parameter.
func validateInstanceDSN(raw string, allowUnixSockets bool) (validatedDSN, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return validatedDSN{}, dsnErrorf("dsn is required")
	}
	if len(raw) > maxDSNLength {
		return validatedDSN{}, dsnErrorf("dsn is too long (max %d bytes)", maxDSNLength)
	}
	for i := 0; i < len(raw); i++ {
		if raw[i] < 0x20 || raw[i] == 0x7f {
			return validatedDSN{}, dsnErrorf("dsn contains control characters")
		}
	}

	var (
		settings map[string]string
		err      error
	)
	if strings.HasPrefix(raw, "postgres://") || strings.HasPrefix(raw, "postgresql://") {
		settings, err = parseDSNURL(raw)
	} else {
		settings, err = parseDSNKeywordValue(raw)
	}
	if err != nil {
		return validatedDSN{}, err
	}

	for k := range settings {
		if !allowedDSNKeywords[k] {
			return validatedDSN{}, dsnErrorf(
				"connection parameter %q is not allowed; allowed: %s", truncate(k, 40), allowedKeywordList())
		}
	}

	host := settings["host"]
	if host == "" {
		return validatedDSN{}, dsnErrorf("host is required")
	}
	if strings.Contains(host, ",") {
		return validatedDSN{}, dsnErrorf("multiple hosts are not supported; give one host per instance")
	}
	isSocket := isSocketHost(host)
	switch {
	case isSocket && !allowUnixSockets:
		return validatedDSN{}, dsnErrorf(
			"Unix-socket hosts are not allowed (set server.allow_unix_socket_dsn to permit them)")
	case isSocket:
		// accepted as given
	case net.ParseIP(host) != nil:
		// IP literal
	case !hostnamePattern.MatchString(host):
		return validatedDSN{}, dsnErrorf("host is not a valid host name or IP address")
	}

	port := 5432
	if p, ok := settings["port"]; ok && p != "" {
		n, convErr := strconv.Atoi(p)
		if convErr != nil || n < 1 || n > 65535 {
			return validatedDSN{}, dsnErrorf("port must be a number between 1 and 65535")
		}
		port = n
	}

	user := settings["user"]
	if user == "" {
		return validatedDSN{}, dsnErrorf("user is required")
	}

	sslmode := settings["sslmode"]
	if sslmode != "" && !allowedSSLModes[sslmode] {
		return validatedDSN{}, dsnErrorf(
			"sslmode must be one of disable, allow, prefer, require, verify-ca, verify-full")
	}

	u := url.URL{Scheme: "postgres"}
	// The password is always written, even when empty: an absent password
	// makes the driver fall back to PGPASSWORD from the PGPulse process
	// environment and offer it to a host the caller chose. A ~/.pgpass entry,
	// which is matched by host, still applies to an empty password.
	//
	// An empty password is written as the query parameter "password=": pgx
	// (since v5.13) treats an empty password in the URL authority ("user:@")
	// as absent and falls back to PGPASSWORD, but an explicit empty parameter
	// still shadows the environment.
	password := settings["password"]
	q := url.Values{}
	if password == "" {
		u.User = url.User(user)
		q.Set("password", "")
	} else {
		u.User = url.UserPassword(user, password)
	}
	if isSocket {
		// A socket directory cannot sit in the URL authority.
		q.Set("host", host)
		q.Set("port", strconv.Itoa(port))
	} else {
		u.Host = net.JoinHostPort(host, strconv.Itoa(port))
	}
	if db := settings["database"]; db != "" {
		if strings.HasPrefix(db, "/") || isSocket {
			q.Set("dbname", db)
		} else {
			u.Path = "/" + db
		}
	} else {
		u.Path = "/"
	}
	if sslmode != "" {
		q.Set("sslmode", sslmode)
	}
	u.RawQuery = q.Encode()
	canonical := u.String()

	// Defence in depth: the driver must read the canonical form the same way.
	cfg, err := pgx.ParseConfigWithOptions(canonical, pgx.ParseConfigOptions{
		ParseConfigOptions: pgconn.ParseConfigOptions{
			ConnStringAllowedKeys: []string{"host", "port", "user", "password", "dbname", "sslmode"},
		},
	})
	if err != nil {
		return validatedDSN{}, dsnErrorf("dsn could not be parsed")
	}
	if cfg.Host != host || int(cfg.Port) != port || len(cfg.Fallbacks) > 1 || cfg.User != user {
		return validatedDSN{}, dsnErrorf("dsn could not be parsed")
	}

	return validatedDSN{DSN: canonical, Host: host, Port: port}, nil
}

// isSocketHost mirrors pgconn's rule for treating a host as a Unix-socket
// directory, and adds the abstract-namespace form.
func isSocketHost(host string) bool {
	if strings.HasPrefix(host, "/") || strings.HasPrefix(host, "@") {
		return true
	}
	return len(host) >= 3 && host[1] == ':' && (host[2] == '\\' || host[2] == '/') &&
		((host[0] >= 'A' && host[0] <= 'Z') || (host[0] >= 'a' && host[0] <= 'z'))
}

func allowedKeywordList() string {
	names := make([]string, 0, len(allowedDSNKeywords))
	for k := range allowedDSNKeywords {
		if k == "database" {
			k = "dbname"
		}
		names = append(names, k)
	}
	sort.Strings(names)
	return strings.Join(names, ", ")
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "..."
}

// parseDSNURL reads a postgres:// URL into keyword settings the way pgconn
// does: query parameters override the authority and path.
func parseDSNURL(raw string) (map[string]string, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return nil, dsnErrorf("dsn is not a valid postgres:// URL")
	}
	if u.Opaque != "" || u.Fragment != "" {
		return nil, dsnErrorf("dsn is not a valid postgres:// URL")
	}
	settings := make(map[string]string)
	if u.User != nil {
		settings["user"] = u.User.Username()
		if pw, ok := u.User.Password(); ok {
			settings["password"] = pw
		}
	}
	if u.Host != "" {
		if strings.Contains(u.Host, ",") {
			return nil, dsnErrorf("multiple hosts are not supported; give one host per instance")
		}
		settings["host"] = u.Hostname()
		if p := u.Port(); p != "" {
			settings["port"] = p
		}
	}
	if db := strings.TrimLeft(u.Path, "/"); db != "" {
		settings["database"] = db
	}
	query, err := url.ParseQuery(u.RawQuery)
	if err != nil {
		return nil, dsnErrorf("dsn is not a valid postgres:// URL")
	}
	for k, v := range query {
		if len(v) != 1 {
			return nil, dsnErrorf("connection parameter %q is given more than once", truncate(k, 40))
		}
		if k == "dbname" {
			k = "database"
		}
		settings[k] = v[0]
	}
	return settings, nil
}

// parseDSNKeywordValue reads a libpq keyword/value string ("host=a port=1
// password='x y'") with the same quoting rules as pgconn.
func parseDSNKeywordValue(s string) (map[string]string, error) {
	const space = " \t\n\r\v\f"
	settings := make(map[string]string)
	unescape := strings.NewReplacer(`\\`, `\`, `\'`, `'`)

	for len(strings.TrimLeft(s, space)) > 0 {
		eq := strings.IndexByte(s, '=')
		if eq < 0 {
			return nil, dsnErrorf("dsn must be a postgres:// URL or keyword=value pairs")
		}
		key := strings.Trim(s[:eq], space)
		s = strings.TrimLeft(s[eq+1:], space)

		var val string
		switch {
		case s == "":
		case s[0] != '\'':
			end := 0
			for ; end < len(s); end++ {
				if strings.IndexByte(space, s[end]) >= 0 {
					break
				}
				if s[end] == '\\' {
					end++
					if end == len(s) {
						return nil, dsnErrorf("dsn has a dangling backslash")
					}
				}
			}
			val = unescape.Replace(s[:end])
			if end == len(s) {
				s = ""
			} else {
				s = s[end+1:]
			}
		default:
			s = s[1:]
			end := 0
			for ; end < len(s); end++ {
				if s[end] == '\'' {
					break
				}
				if s[end] == '\\' {
					end++
				}
			}
			if end >= len(s) {
				return nil, dsnErrorf("dsn has an unterminated quoted value")
			}
			val = unescape.Replace(s[:end])
			s = s[end+1:]
		}

		if key == "" || strings.ContainsAny(key, space) {
			return nil, dsnErrorf("dsn must be a postgres:// URL or keyword=value pairs")
		}
		if key == "dbname" {
			key = "database"
		}
		if _, dup := settings[key]; dup {
			return nil, dsnErrorf("connection parameter %q is given more than once", truncate(key, 40))
		}
		settings[key] = val
	}
	if len(settings) == 0 {
		return nil, dsnErrorf("dsn must be a postgres:// URL or keyword=value pairs")
	}
	return settings, nil
}

// Connection test outcome categories returned by POST /instances/{id}/test.
const (
	connTestOK          = "ok"
	connTestUnreachable = "unreachable"
	connTestAuthFailed  = "auth_failed"
	connTestTLSFailed   = "tls_failed"
	connTestFailed      = "failed"
)

// connTestMessages are the only failure texts the endpoint returns.
var connTestMessages = map[string]string{
	connTestUnreachable: "could not reach the server",
	connTestAuthFailed:  "the server rejected the credentials or the database",
	connTestTLSFailed:   "TLS negotiation with the server failed",
	connTestFailed:      "the connection test failed",
}

// classifyConnectError maps a connection error to a category. The error text
// itself stays in the server log.
func classifyConnectError(err error) string {
	if err == nil {
		return connTestOK
	}

	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		// 28xxx invalid authorization, 3D000 unknown database, 42501 no CONNECT privilege.
		if strings.HasPrefix(pgErr.Code, "28") || pgErr.Code == "3D000" || pgErr.Code == "42501" {
			return connTestAuthFailed
		}
		return connTestFailed
	}

	var (
		certVerify  *tls.CertificateVerificationError
		recordHdr   tls.RecordHeaderError
		unknownAuth x509.UnknownAuthorityError
		hostnameErr x509.HostnameError
		certInvalid x509.CertificateInvalidError
		tlsAlert    tls.AlertError
	)
	if errors.As(err, &certVerify) || errors.As(err, &recordHdr) || errors.As(err, &unknownAuth) ||
		errors.As(err, &hostnameErr) || errors.As(err, &certInvalid) || errors.As(err, &tlsAlert) {
		return connTestTLSFailed
	}
	if msg := err.Error(); strings.Contains(msg, "tls:") || strings.Contains(msg, "TLS") ||
		strings.Contains(msg, "x509:") {
		return connTestTLSFailed
	}

	var netErr net.Error
	if errors.As(err, &netErr) || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return connTestUnreachable
	}
	var opErr *net.OpError
	var dnsErr *net.DNSError
	if errors.As(err, &opErr) || errors.As(err, &dnsErr) {
		return connTestUnreachable
	}
	if strings.Contains(err.Error(), "failed SASL auth") || strings.Contains(err.Error(), "password") {
		return connTestAuthFailed
	}
	return connTestFailed
}
