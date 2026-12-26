// Package connprofile holds the named connection profiles PGPulse uses to
// reach the servers around PostgreSQL over TLS: a private CA, PGPulse's own
// client certificate, and the rules that keep both from being used unsafely.
//
// Profiles are declared under connection_profiles in the YAML file and are
// referred to by name (for example instances[].patroni_profile). They hold
// file paths only and never leave the server process: the database and the API
// carry a profile's name at most.
package connprofile

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"os"
	"regexp"
	"runtime"
	"strings"
	"time"
)

// Profile is one entry of connection_profiles.
type Profile struct {
	Name string `koanf:"name"`

	// CAFile is a PEM bundle. When set, only servers whose certificate chains
	// to it are trusted; when empty, the system's public CAs are.
	CAFile string `koanf:"ca_file"`

	// CertFile and KeyFile are PGPulse's client certificate (PEM, with its
	// chain) and private key. They are set together or not at all.
	CertFile string `koanf:"cert_file"`
	KeyFile  string `koanf:"key_file"`

	// ServerName is the name expected in the server's certificate, for a
	// certificate that does not carry the address PGPulse connects to.
	ServerName string `koanf:"server_name"`

	// Username and PasswordFile sign PGPulse in to etcd. The file holds the
	// password on one line. They need CAFile, so that the password goes only
	// to a server certified by that CA.
	Username     string `koanf:"username"`
	PasswordFile string `koanf:"password_file"`
}

var validName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,62}$`)

// Validate checks the profile without touching any file.
func (p Profile) Validate() error {
	if !validName.MatchString(p.Name) {
		return fmt.Errorf("name %q must be 1 to 63 letters, digits, dots, dashes or underscores, starting with a letter or digit", p.Name)
	}
	if (p.CertFile == "") != (p.KeyFile == "") {
		return errors.New("cert_file and key_file must be set together")
	}
	if p.CAFile == "" && p.CertFile == "" {
		return errors.New("set ca_file, or cert_file and key_file: a profile without them changes nothing")
	}
	if (p.Username == "") != (p.PasswordFile == "") {
		return errors.New("username and password_file must be set together")
	}
	if p.Username != "" && p.CAFile == "" {
		return errors.New("username needs ca_file, so that the password is sent only to a server certified by that CA")
	}
	return nil
}

// ValidateAll checks every profile and that names are unique. The error names
// the offending entry.
func ValidateAll(profiles []Profile) error {
	seen := make(map[string]bool, len(profiles))
	for i, p := range profiles {
		if err := p.Validate(); err != nil {
			return fmt.Errorf("connection_profiles[%d] (%q): %w", i, p.Name, err)
		}
		if seen[p.Name] {
			return fmt.Errorf("connection_profiles[%d]: name %q is used twice", i, p.Name)
		}
		seen[p.Name] = true
	}
	return nil
}

// material is what the files of a profile contained at one moment.
type material struct {
	tls      *tls.Config
	certs    []certExpiry
	stamps   []fileStamp
	password string
}

type certExpiry struct {
	file     string
	subject  string
	notAfter time.Time
}

// fileStamp identifies the version of a file that was read.
type fileStamp struct {
	path string
	info os.FileInfo
}

func (s fileStamp) changed() bool {
	now, err := os.Stat(s.path)
	if err != nil {
		return true
	}
	return !os.SameFile(s.info, now) || !s.info.ModTime().Equal(now.ModTime()) || s.info.Size() != now.Size()
}

// load reads and checks every file of the profile.
func (p Profile) load() (*material, error) {
	m := &material{tls: &tls.Config{MinVersion: tls.VersionTLS12, ServerName: p.ServerName}}

	// Files are stamped before they are read: a file replaced in between then
	// looks changed on the next check instead of being missed.
	for _, path := range []string{p.CAFile, p.CertFile, p.KeyFile, p.PasswordFile} {
		if path == "" {
			continue
		}
		info, err := os.Stat(path)
		if err != nil {
			return nil, err
		}
		m.stamps = append(m.stamps, fileStamp{path: path, info: info})
	}

	if p.CAFile != "" {
		pool, certs, err := loadCAs(p.CAFile)
		if err != nil {
			return nil, err
		}
		m.tls.RootCAs = pool
		m.certs = append(m.certs, certs...)
	}

	if p.CertFile != "" {
		if err := checkPrivate(p.KeyFile); err != nil {
			return nil, err
		}
		pair, err := tls.LoadX509KeyPair(p.CertFile, p.KeyFile)
		if err != nil {
			return nil, fmt.Errorf("client certificate %s with key %s: %w", p.CertFile, p.KeyFile, err)
		}
		m.tls.Certificates = []tls.Certificate{pair}
		m.certs = append(m.certs, certExpiry{file: p.CertFile, subject: pair.Leaf.Subject.String(), notAfter: pair.Leaf.NotAfter})
	}

	if p.PasswordFile != "" {
		password, err := loadPassword(p.PasswordFile)
		if err != nil {
			return nil, err
		}
		m.password = password
	}
	return m, nil
}

// loadPassword reads a file that holds one password. The line end after it is
// not part of the password; anything else is.
func loadPassword(path string) (string, error) {
	if err := checkPrivate(path); err != nil {
		return "", err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	password := strings.TrimRight(string(data), "\r\n")
	if password == "" {
		return "", fmt.Errorf("password_file %s is empty", path)
	}
	if strings.ContainsAny(password, "\r\n") {
		return "", fmt.Errorf("password_file %s must hold one line", path)
	}
	return password, nil
}

// loadCAs reads a PEM bundle. Unlike CertPool.AppendCertsFromPEM it refuses a
// bundle with a certificate it cannot parse instead of skipping it.
func loadCAs(path string) (*x509.CertPool, []certExpiry, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	pool := x509.NewCertPool()
	var certs []certExpiry
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return nil, nil, fmt.Errorf("ca_file %s contains a %q block; it must hold certificates only", path, block.Type)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, nil, fmt.Errorf("ca_file %s: %w", path, err)
		}
		pool.AddCert(cert)
		certs = append(certs, certExpiry{file: path, subject: cert.Subject.String(), notAfter: cert.NotAfter})
	}
	if len(certs) == 0 {
		return nil, nil, fmt.Errorf("ca_file %s contains no certificate", path)
	}
	return pool, certs, nil
}

// checkPrivate refuses a file that every user on the host can open. Windows
// has no such mode bits, so nothing is checked there.
func checkPrivate(path string) error {
	if runtime.GOOS == "windows" {
		return nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if mode := info.Mode().Perm(); mode&0o007 != 0 {
		return fmt.Errorf("%s is accessible to every user on this host (mode %04o); restrict it, for example with chmod 640", path, mode)
	}
	return nil
}
