// Package tlsfiles reads certificates, private keys and secrets from files,
// refuses files that are unsafe or do not fit, and reads them again when they
// change, so that renewing one needs no restart.
package tlsfiles

import (
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"os"
	"runtime"
	"strings"
	"time"
)

// Set reads files for one version of a value and remembers which they were.
type Set struct {
	stamps []stamp
	certs  []certExpiry
}

type certExpiry struct {
	file     string
	subject  string
	notAfter time.Time
}

// stamp identifies the version of a file that was read.
type stamp struct {
	path string
	info os.FileInfo
}

func (s stamp) changed() bool {
	now, err := os.Stat(s.path)
	if err != nil {
		return true
	}
	return !os.SameFile(s.info, now) || !s.info.ModTime().Equal(now.ModTime()) || s.info.Size() != now.Size()
}

// read returns the content of a file. The file is stamped before it is read:
// one that is replaced in between then looks changed on the next check instead
// of being missed.
func (s *Set) read(path string) ([]byte, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	s.stamps = append(s.stamps, stamp{path: path, info: info})
	return os.ReadFile(path)
}

// readPrivate is read for a file with a secret. It refuses one that every user
// on the host can open. Windows has no such mode bits, so nothing is checked
// there.
func (s *Set) readPrivate(path string) ([]byte, error) {
	data, err := s.read(path)
	if err != nil {
		return nil, err
	}
	if mode := s.stamps[len(s.stamps)-1].info.Mode().Perm(); mode&0o007 != 0 && runtime.GOOS != "windows" {
		return nil, fmt.Errorf("%s is accessible to every user on this host (mode %04o); restrict it, for example with chmod 640", path, mode)
	}
	return data, nil
}

// CAs reads a PEM bundle of certificate authorities. Unlike
// CertPool.AppendCertsFromPEM it refuses a bundle with a certificate it cannot
// parse instead of skipping it.
func (s *Set) CAs(path string) (*x509.CertPool, error) {
	data, err := s.read(path)
	if err != nil {
		return nil, err
	}
	pool := x509.NewCertPool()
	found := false
	for {
		var block *pem.Block
		block, data = pem.Decode(data)
		if block == nil {
			break
		}
		if block.Type != "CERTIFICATE" {
			return nil, fmt.Errorf("CA file %s contains a %q block; it must hold certificates only", path, block.Type)
		}
		cert, err := x509.ParseCertificate(block.Bytes)
		if err != nil {
			return nil, fmt.Errorf("CA file %s: %w", path, err)
		}
		pool.AddCert(cert)
		found = true
		s.certs = append(s.certs, certExpiry{file: path, subject: cert.Subject.String(), notAfter: cert.NotAfter})
	}
	if !found {
		return nil, fmt.Errorf("CA file %s contains no certificate", path)
	}
	return pool, nil
}

// KeyPair reads a certificate, with its chain, and the private key for it.
func (s *Set) KeyPair(certFile, keyFile string) (tls.Certificate, error) {
	certPEM, err := s.read(certFile)
	if err != nil {
		return tls.Certificate{}, err
	}
	keyPEM, err := s.readPrivate(keyFile)
	if err != nil {
		return tls.Certificate{}, err
	}
	pair, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("certificate %s with key %s: %w", certFile, keyFile, err)
	}
	s.certs = append(s.certs, certExpiry{file: certFile, subject: pair.Leaf.Subject.String(), notAfter: pair.Leaf.NotAfter})
	return pair, nil
}

// Password reads a file that holds one password. The line end after it is not
// part of the password; anything else is.
func (s *Set) Password(path string) (string, error) {
	data, err := s.readPrivate(path)
	if err != nil {
		return "", err
	}
	password := strings.TrimRight(string(data), "\r\n")
	if password == "" {
		return "", fmt.Errorf("password file %s is empty", path)
	}
	if strings.ContainsAny(password, "\r\n") {
		return "", fmt.Errorf("password file %s must hold one line", path)
	}
	return password, nil
}

const (
	// minTokenLength keeps guessable tokens out, as for auth.jwt_secret.
	minTokenLength = 32
	// adapterTokenPrefix marks the tokens that external adapters push events
	// to the PGPulse server with.
	adapterTokenPrefix = "pgpa_"
)

// AgentTokens reads the tokens of pgpulse-agent, one on each line. White space
// around a token and blank lines are ignored. An adapter token is refused: it
// protects the opposite direction, and one secret must not serve both.
func (s *Set) AgentTokens(path string, most int) ([]string, error) {
	data, err := s.readPrivate(path)
	if err != nil {
		return nil, err
	}
	var tokens []string
	for i, line := range strings.Split(string(data), "\n") {
		token := strings.TrimSpace(line)
		if token == "" {
			continue
		}
		problem := ""
		switch {
		case strings.HasPrefix(token, adapterTokenPrefix):
			problem = "is an adapter token (" + adapterTokenPrefix + "...), which is for sending events to the PGPulse server; create a separate one for the agent"
		case len(token) < minTokenLength:
			problem = fmt.Sprintf("is shorter than %d characters; create one with: openssl rand -hex 32", minTokenLength)
		case strings.ContainsFunc(token, func(r rune) bool { return r <= ' ' || r > '~' }):
			problem = "contains a space or a character that is not plain ASCII"
		}
		if problem != "" {
			return nil, fmt.Errorf("token file %s: the token on line %d %s", path, i+1, problem)
		}
		tokens = append(tokens, token)
	}
	if len(tokens) == 0 {
		return nil, fmt.Errorf("token file %s contains no token", path)
	}
	if len(tokens) > most {
		return nil, fmt.Errorf("token file %s contains %d tokens; at most %d is allowed here", path, len(tokens), most)
	}
	return tokens, nil
}
