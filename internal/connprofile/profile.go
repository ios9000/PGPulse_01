// Package connprofile holds the named connection profiles PGPulse uses to
// reach the servers around PostgreSQL over TLS: a private CA, PGPulse's own
// client certificate, a login or token, and the rules that keep them from
// being used unsafely.
//
// Profiles are declared under connection_profiles in the YAML file and are
// referred to by name (for example instances[].patroni_profile). They hold
// file paths only and never leave the server process: the database and the API
// carry a profile's name at most.
package connprofile

import (
	"errors"
	"fmt"
	"regexp"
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
	// password on one line.
	Username     string `koanf:"username"`
	PasswordFile string `koanf:"password_file"`

	// TokenFile holds the token PGPulse sends to pgpulse-agent.
	TokenFile string `koanf:"token_file"`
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
	if (p.Username == "") != (p.PasswordFile == "") {
		return errors.New("username and password_file must be set together")
	}
	if p.Username != "" && p.TokenFile != "" {
		return errors.New("username is for etcd and token_file for the agent; use a profile for each")
	}
	if (p.Username != "" || p.TokenFile != "") && p.CAFile == "" {
		return errors.New("password_file and token_file need ca_file, so that the secret is sent only to a server certified by that CA")
	}
	if p.CAFile == "" && p.CertFile == "" {
		return errors.New("set ca_file, or cert_file and key_file: a profile without them changes nothing")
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
