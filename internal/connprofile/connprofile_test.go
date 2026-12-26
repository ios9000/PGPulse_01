package connprofile

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/ios9000/PGPulse_01/internal/testpki"
)

// newServer starts an HTTPS server set up like the ones in the cluster kit: a
// certificate for its IP address, and a client certificate required from
// every caller. It answers with the serial number of the client certificate.
func newServer(t *testing.T, serverCert testpki.Pair, clientCA *testpki.CA) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = fmt.Fprint(w, r.TLS.PeerCertificates[0].SerialNumber)
	}))
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError) // refused handshakes are expected
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{serverCert.TLS(t)},
		ClientCAs:    clientCA.Pool(),
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func open(t *testing.T, p Profile) (*Registry, *bytes.Buffer) {
	t.Helper()
	var log bytes.Buffer
	r, err := Open([]Profile{p}, slog.New(slog.NewTextHandler(&log, nil)))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	return r, &log
}

func get(t *testing.T, r *Registry, name, url string) (string, error) {
	t.Helper()
	client, err := r.HTTPClient(name, 5*time.Second)
	if err != nil {
		t.Fatalf("HTTPClient: %v", err)
	}
	resp, err := client.Get(url)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("read body: %v", err)
	}
	return string(body), nil
}

func serialOf(t *testing.T, p testpki.Pair) string {
	t.Helper()
	return p.TLS(t).Leaf.SerialNumber.String()
}

func TestHTTPClient_MutualTLS(t *testing.T) {
	ca, otherCA := testpki.NewCA(t, "cluster"), testpki.NewCA(t, "other")
	clientOnly := []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
	node := ca.Issue(testpki.Leaf{DNSNames: []string{"pg-01"}, IPs: []string{"127.0.0.1"}})
	pgpulse := ca.Issue(testpki.Leaf{DNSNames: []string{"pgpulse"}, Usages: clientOnly})
	rogue := otherCA.Issue(testpki.Leaf{DNSNames: []string{"pgpulse"}, Usages: clientOnly})
	expired := ca.Issue(testpki.Leaf{DNSNames: []string{"pgpulse"}, Usages: clientOnly, NotAfter: time.Now().Add(-time.Hour)})
	byName := ca.Issue(testpki.Leaf{DNSNames: []string{"pg-01"}}) // no IP address in it

	tests := []struct {
		name    string
		server  testpki.Pair
		profile Profile
		wantErr string // empty: the request succeeds
	}{
		{name: "private CA and client certificate", server: node,
			profile: Profile{CAFile: ca.File, CertFile: pgpulse.CertFile, KeyFile: pgpulse.KeyFile}},
		{name: "server without the address in its certificate, server_name set", server: byName,
			profile: Profile{CAFile: ca.File, CertFile: pgpulse.CertFile, KeyFile: pgpulse.KeyFile, ServerName: "pg-01"}},

		{name: "no client certificate", server: node,
			profile: Profile{CAFile: ca.File}, wantErr: "certificate required"},
		{name: "client certificate of another CA", server: node,
			profile: Profile{CAFile: ca.File, CertFile: rogue.CertFile, KeyFile: rogue.KeyFile}, wantErr: "tls"},
		{name: "expired client certificate", server: node,
			profile: Profile{CAFile: ca.File, CertFile: expired.CertFile, KeyFile: expired.KeyFile}, wantErr: "expired"},
		{name: "server of another CA", server: node,
			profile: Profile{CAFile: otherCA.File, CertFile: pgpulse.CertFile, KeyFile: pgpulse.KeyFile}, wantErr: "x509"},
		{name: "public CAs do not cover a private one", server: node,
			profile: Profile{CertFile: pgpulse.CertFile, KeyFile: pgpulse.KeyFile}, wantErr: "x509"},
		{name: "server without the address in its certificate", server: byName,
			profile: Profile{CAFile: ca.File, CertFile: pgpulse.CertFile, KeyFile: pgpulse.KeyFile}, wantErr: "x509"},
		{name: "server_name is not in the certificate", server: node,
			profile: Profile{CAFile: ca.File, CertFile: pgpulse.CertFile, KeyFile: pgpulse.KeyFile, ServerName: "pg-02"}, wantErr: "x509"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv := newServer(t, tt.server, ca)
			tt.profile.Name = "p"
			r, _ := open(t, tt.profile)
			body, err := get(t, r, "p", srv.URL)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("request failed: %v", err)
				}
				if want := serialOf(t, pgpulse); body != want {
					t.Errorf("server saw certificate %s, want %s", body, want)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("error = %v, want one containing %q", err, tt.wantErr)
			}
		})
	}
}

func TestHTTPClient_RefusesOldTLS(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	node := ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}})
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{node.TLS(t)}, MinVersion: tls.VersionTLS10, MaxVersion: tls.VersionTLS11}
	srv.StartTLS()
	defer srv.Close()

	r, _ := open(t, Profile{Name: "p", CAFile: ca.File})
	if _, err := get(t, r, "p", srv.URL); err == nil || !strings.Contains(err.Error(), "protocol version") {
		t.Errorf("error = %v, want a protocol version error", err)
	}
}

func TestHTTPClient_DoesNotFollowRedirects(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	node := ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}})
	reached := false
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer target.Close()
	srv := httptest.NewUnstartedServer(http.RedirectHandler(target.URL, http.StatusFound))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{node.TLS(t)}}
	srv.StartTLS()
	defer srv.Close()

	r, _ := open(t, Profile{Name: "p", CAFile: ca.File})
	client, err := r.HTTPClient("p", 5*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := client.Get(srv.URL)
	if err != nil {
		t.Fatalf("Get: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusFound || reached {
		t.Errorf("status = %d, redirect target reached = %v; want 302 and false", resp.StatusCode, reached)
	}
}

func TestHTTPClient_RefusesPlainHTTP(t *testing.T) {
	reached := false
	srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached = true }))
	defer srv.Close()
	r, _ := open(t, Profile{Name: "p", CAFile: testpki.NewCA(t, "cluster").File})
	if _, err := get(t, r, "p", srv.URL); err == nil || !strings.Contains(err.Error(), "https addresses only") {
		t.Errorf("error = %v", err)
	}
	if reached {
		t.Error("the request was sent")
	}
}

func TestHTTPClient_UnknownProfile(t *testing.T) {
	r, _ := open(t, Profile{Name: "p", CAFile: testpki.NewCA(t, "cluster").File})
	for name, reg := range map[string]*Registry{"other name": r, "nil registry": nil} {
		client, err := reg.HTTPClient("q", time.Second)
		if client != nil || !errors.Is(err, ErrUnknownProfile) {
			t.Errorf("%s: client = %v, err = %v", name, client, err)
		}
	}
}

// replace puts the content of src at dst the way certificate tools do: a new
// file renamed over the old one.
func replace(t *testing.T, dst, src string) {
	t.Helper()
	data, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	tmp := dst + ".new"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, dst); err != nil {
		t.Fatal(err)
	}
}

func TestReload_ClientCertificate(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	srv := newServer(t, ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}}), ca)
	current, next := ca.Issue(testpki.Leaf{}), ca.Issue(testpki.Leaf{})
	oldSerial, newSerial := serialOf(t, current), serialOf(t, next)
	r, log := open(t, Profile{Name: "p", CAFile: ca.File, CertFile: current.CertFile, KeyFile: current.KeyFile})

	check := func(step, want string) {
		t.Helper()
		got, err := get(t, r, "p", srv.URL)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if got != want {
			t.Errorf("%s: server saw certificate %s, want %s", step, got, want)
		}
	}

	check("before", oldSerial)

	// The certificate is in place, its key is not yet: the old pair stays in
	// use, and the reason is logged once, not on every request.
	replace(t, current.CertFile, next.CertFile)
	check("half replaced", oldSerial)
	check("half replaced, second request", oldSerial)
	if n := strings.Count(log.String(), "keeping the previous ones"); n != 1 {
		t.Errorf("reload failure logged %d times, want 1:\n%s", n, log)
	}

	replace(t, current.KeyFile, next.KeyFile)
	check("replaced", newSerial)
	if !strings.Contains(log.String(), "files reloaded") {
		t.Errorf("reload not logged:\n%s", log)
	}
}

func TestReload_CA(t *testing.T) {
	oldCA, newCA := testpki.NewCA(t, "old"), testpki.NewCA(t, "new")
	client := newCA.Issue(testpki.Leaf{})
	srv := newServer(t, newCA.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}}), newCA)
	r, _ := open(t, Profile{Name: "p", CAFile: oldCA.File, CertFile: client.CertFile, KeyFile: client.KeyFile})

	if _, err := get(t, r, "p", srv.URL); err == nil {
		t.Fatal("a server of an unknown CA was accepted")
	}
	replace(t, oldCA.File, newCA.File)
	if _, err := get(t, r, "p", srv.URL); err != nil {
		t.Errorf("after replacing ca_file: %v", err)
	}
}

func TestReload_RefusesOpenedUpKey(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no mode bits on Windows")
	}
	ca := testpki.NewCA(t, "cluster")
	srv := newServer(t, ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}}), ca)
	current, next := ca.Issue(testpki.Leaf{}), ca.Issue(testpki.Leaf{})
	want := serialOf(t, current)
	r, log := open(t, Profile{Name: "p", CAFile: ca.File, CertFile: current.CertFile, KeyFile: current.KeyFile})

	replace(t, current.CertFile, next.CertFile)
	replace(t, current.KeyFile, next.KeyFile)
	if err := os.Chmod(current.KeyFile, 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := get(t, r, "p", srv.URL)
	if err != nil || got != want {
		t.Errorf("serial = %s, err = %v; want the previous certificate %s", got, err, want)
	}
	if !strings.Contains(log.String(), "accessible to every user") {
		t.Errorf("reason not logged:\n%s", log)
	}
}

func TestLogin(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	file := filepath.Join(t.TempDir(), "password")
	write := func(content string, mode os.FileMode) {
		t.Helper()
		tmp := file + ".new"
		if err := os.WriteFile(tmp, []byte(content), mode); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, file); err != nil {
			t.Fatal(err)
		}
	}
	write("secret-1\r\n", 0o600)
	r, log := open(t, Profile{Name: "p", CAFile: ca.File, Username: "pgpulse", PasswordFile: file})
	login := r.Login("p")
	check := func(step, want string) {
		t.Helper()
		if user, password := login(); user != "pgpulse" || password != want {
			t.Errorf("%s: login = %q, %q; want password %q", step, user, password, want)
		}
	}

	check("start", "secret-1")
	write(" secret 2 \n", 0o600)
	check("replaced", " secret 2 ")
	write("", 0o600)
	check("replaced with an empty file", " secret 2 ")
	if runtime.GOOS != "windows" {
		write("secret-3", 0o644)
		check("replaced with a file everyone can read", " secret 2 ")
		if !strings.Contains(log.String(), "accessible to every user") {
			t.Errorf("reason not logged:\n%s", log)
		}
	}
	for _, secret := range []string{"secret-1", "secret 2", "secret-3"} {
		if strings.Contains(log.String(), secret) {
			t.Errorf("the log contains the password %q:\n%s", secret, log)
		}
	}

	if r.Token("p") != nil {
		t.Error("a token without a token_file")
	}
	noLogin, _ := open(t, Profile{Name: "p", CAFile: ca.File})
	if noLogin.Login("p") != nil || r.Login("q") != nil || (*Registry)(nil).Login("p") != nil {
		t.Error("a login without a username")
	}
}

func TestToken(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	file, next := filepath.Join(t.TempDir(), "token"), filepath.Join(t.TempDir(), "next")
	first, second := strings.Repeat("a", 32), strings.Repeat("b", 32)
	for path, content := range map[string]string{file: "\r\n " + first + " \r\n\r\n", next: second + "\n"} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	r, _ := open(t, Profile{Name: "p", CAFile: ca.File, TokenFile: file})
	token := r.Token("p")
	if got := token(); got != first {
		t.Errorf("token = %q, want %q", got, first)
	}
	replace(t, file, next)
	if got := token(); got != second {
		t.Errorf("after replacing the file: token = %q, want %q", got, second)
	}
	if r.Token("q") != nil || r.Login("p") != nil {
		t.Error("a token for an unknown profile, or a login without a username")
	}
}

func TestOpen_RefusesBadFiles(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	pair, other := ca.Issue(testpki.Leaf{}), ca.Issue(testpki.Leaf{})
	write := func(name, content string) string {
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	missing := filepath.Join(t.TempDir(), "missing")

	tests := []struct {
		name    string
		profile Profile
		want    string
	}{
		{"missing CA", Profile{CAFile: missing}, "missing"},
		{"missing certificate", Profile{CertFile: missing, KeyFile: pair.KeyFile}, "missing"},
		{"missing key", Profile{CertFile: pair.CertFile, KeyFile: missing}, "missing"},
		{"empty CA file", Profile{CAFile: write("ca", "")}, "contains no certificate"},
		{"CA file is not PEM", Profile{CAFile: write("ca", "hello")}, "contains no certificate"},
		{"damaged CA", Profile{CAFile: write("ca", "-----BEGIN CERTIFICATE-----\nAAAA\n-----END CERTIFICATE-----\n")}, "CA file"},
		{"private key as CA", Profile{CAFile: pair.KeyFile}, "certificates only"},
		{"missing password", Profile{CAFile: ca.File, Username: "u", PasswordFile: missing}, "missing"},
		{"empty password", Profile{CAFile: ca.File, Username: "u", PasswordFile: write("pw", "\n")}, "is empty"},
		{"two passwords", Profile{CAFile: ca.File, Username: "u", PasswordFile: write("pw", "one\ntwo\n")}, "one line"},
		{"adapter token for the agent", Profile{CAFile: ca.File, TokenFile: write("token", "pgpa_"+strings.Repeat("a", 40))}, "adapter token"},
		{"two tokens", Profile{CAFile: ca.File, TokenFile: write("token", strings.Repeat("a", 40)+"\n"+strings.Repeat("b", 40))}, "at most 1"},
		{"key of another certificate", Profile{CertFile: pair.CertFile, KeyFile: other.KeyFile}, "does not match"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tt.profile.Name = "demo"
			r, err := Open([]Profile{tt.profile}, slog.New(slog.DiscardHandler))
			if err == nil || r != nil {
				t.Fatalf("Open = %v, %v; want an error", r, err)
			}
			if !strings.Contains(err.Error(), tt.want) || !strings.Contains(err.Error(), `"demo"`) {
				t.Errorf("error = %q, want one naming the profile and containing %q", err, tt.want)
			}
		})
	}
}

func TestOpen_KeyPermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no mode bits on Windows")
	}
	pair := testpki.NewCA(t, "cluster").Issue(testpki.Leaf{})
	for mode, ok := range map[os.FileMode]bool{0o400: true, 0o600: true, 0o640: true, 0o644: false, 0o604: false, 0o660: true, 0o666: false} {
		if err := os.Chmod(pair.KeyFile, mode); err != nil {
			t.Fatal(err)
		}
		_, err := Open([]Profile{{Name: "p", CertFile: pair.CertFile, KeyFile: pair.KeyFile}}, slog.New(slog.DiscardHandler))
		if (err == nil) != ok {
			t.Errorf("mode %04o: err = %v, want accepted = %v", mode, err, ok)
		}
	}
}

func TestValidateAll(t *testing.T) {
	tests := []struct {
		name     string
		profiles []Profile
		want     string // empty: valid
	}{
		{"none", nil, ""},
		{"CA only", []Profile{{Name: "a", CAFile: "ca"}}, ""},
		{"certificate only", []Profile{{Name: "a", CertFile: "c", KeyFile: "k"}}, ""},
		{"no name", []Profile{{CAFile: "ca"}}, "name"},
		{"name with a slash", []Profile{{Name: "../a", CAFile: "ca"}}, "name"},
		{"same name twice", []Profile{{Name: "a", CAFile: "ca"}, {Name: "a", CAFile: "ca"}}, "used twice"},
		{"certificate without key", []Profile{{Name: "a", CAFile: "ca", CertFile: "c"}}, "set together"},
		{"key without certificate", []Profile{{Name: "a", CAFile: "ca", KeyFile: "k"}}, "set together"},
		{"password", []Profile{{Name: "a", CAFile: "ca", Username: "u", PasswordFile: "f"}}, ""},
		{"username without password", []Profile{{Name: "a", CAFile: "ca", Username: "u"}}, "set together"},
		{"password without username", []Profile{{Name: "a", CAFile: "ca", PasswordFile: "f"}}, "set together"},
		{"password without CA", []Profile{{Name: "a", CertFile: "c", KeyFile: "k", Username: "u", PasswordFile: "f"}}, "need ca_file"},
		{"token", []Profile{{Name: "a", CAFile: "ca", TokenFile: "f"}}, ""},
		{"token without CA", []Profile{{Name: "a", CertFile: "c", KeyFile: "k", TokenFile: "f"}}, "need ca_file"},
		{"password and token", []Profile{{Name: "a", CAFile: "ca", Username: "u", PasswordFile: "f", TokenFile: "f"}}, "a profile for each"},
		{"nothing set", []Profile{{Name: "a", ServerName: "x"}}, "changes nothing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateAll(tt.profiles)
			if tt.want == "" {
				if err != nil {
					t.Errorf("err = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want one containing %q", err, tt.want)
			}
		})
	}
}
