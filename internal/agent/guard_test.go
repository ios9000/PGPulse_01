package agent

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ios9000/PGPulse_01/internal/connprofile"
	"github.com/ios9000/PGPulse_01/internal/testpki"
)

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// startAgent runs an agent on a free loopback port and returns its address.
func startAgent(t *testing.T, cfg Config) (addr string, log *syncBuffer) {
	t.Helper()
	log = &syncBuffer{}
	cfg.ListenAddr = DefaultListenAddr
	srv, err := NewServer(ServerConfig{Config: cfg}, slog.New(slog.NewTextHandler(log, nil)))
	if err != nil {
		t.Fatalf("NewServer: %v", err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- srv.serve(ctx, ln) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("serve: %v", err)
		}
	})
	return ln.Addr().String(), log
}

func writeFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "secret")
	replaceFile(t, path, content)
	return path
}

func replaceFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path+".new", []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// scrape asks the agent through PGPulse's own client.
func scrape(t *testing.T, addr string, p connprofile.Profile) error {
	t.Helper()
	p.Name = "p"
	profiles, err := connprofile.Open([]connprofile.Profile{p}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatalf("connprofile.Open: %v", err)
	}
	s, err := NewScraper("https://"+addr, "p", profiles)
	if err != nil {
		t.Fatalf("NewScraper: %v", err)
	}
	_, err = s.ScrapeCluster(context.Background())
	return err
}

var clientOnly = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}

func TestAgent_Authentication(t *testing.T) {
	ca, otherCA := testpki.NewCA(t, "cluster"), testpki.NewCA(t, "other")
	server := ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}})
	pgpulse := ca.Issue(testpki.Leaf{DNSNames: []string{"pgpulse"}, Usages: clientOnly})
	node := ca.Issue(testpki.Leaf{DNSNames: []string{"pg-02"}})
	byCommonName := ca.Issue(testpki.Leaf{CommonName: "pgpulse", Usages: clientOnly})
	serverOnly := ca.Issue(testpki.Leaf{DNSNames: []string{"pgpulse"}, Usages: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}})
	rogue := otherCA.Issue(testpki.Leaf{DNSNames: []string{"pgpulse"}, Usages: clientOnly})
	expired := ca.Issue(testpki.Leaf{DNSNames: []string{"pgpulse"}, Usages: clientOnly, NotAfter: time.Now().Add(-time.Hour)})

	current, next, wrong := strings.Repeat("a", 40), strings.Repeat("b", 40), strings.Repeat("c", 40)
	tokenFile := writeFile(t, current+"\r\n"+next+"\r\n")

	base := Config{TLSCert: server.CertFile, TLSKey: server.KeyFile}
	withCert := base
	withCert.ClientCAFile, withCert.AllowedClients = ca.File, []string{"other", "PGPulse"}
	withToken := base
	withToken.TokenFile = tokenFile
	withBoth := withCert
	withBoth.TokenFile = tokenFile

	profile := func(pair testpki.Pair, token string) connprofile.Profile {
		p := connprofile.Profile{CAFile: ca.File, CertFile: pair.CertFile, KeyFile: pair.KeyFile}
		if token != "" {
			p.TokenFile = writeFile(t, token)
		}
		return p
	}
	none := testpki.Pair{}

	tests := []struct {
		name   string
		agent  Config
		client connprofile.Profile
		want   string // empty: accepted
		logged string
	}{
		{name: "certificate", agent: withCert, client: profile(pgpulse, "")},
		{name: "certificate: none", agent: withCert, client: profile(none, ""), want: "certificate required"},
		{name: "certificate: another node of the same CA", agent: withCert, client: profile(node, ""), want: "status 403", logged: "not in allowed_clients"},
		{name: "certificate: the name only as common name", agent: withCert, client: profile(byCommonName, ""), want: "status 403", logged: "not in allowed_clients"},
		{name: "certificate: not for clients", agent: withCert, client: profile(serverOnly, ""), want: "tls"},
		{name: "certificate: another CA", agent: withCert, client: profile(rogue, ""), want: "tls"},
		{name: "certificate: expired", agent: withCert, client: profile(expired, ""), want: "expired"},
		{name: "certificate: a token instead", agent: withCert, client: profile(none, current), want: "certificate required"},

		{name: "token: current", agent: withToken, client: profile(none, current)},
		{name: "token: its successor", agent: withToken, client: profile(none, next)},
		{name: "token: wrong", agent: withToken, client: profile(none, wrong), want: "status 401", logged: "unknown token"},
		{name: "token: none", agent: withToken, client: profile(none, ""), want: "status 401", logged: "no bearer token"},
		{name: "token: a certificate instead", agent: withToken, client: profile(pgpulse, ""), want: "status 401"},

		{name: "both", agent: withBoth, client: profile(pgpulse, current)},
		{name: "both: token only", agent: withBoth, client: profile(none, current), want: "certificate required"},
		{name: "both: certificate only", agent: withBoth, client: profile(pgpulse, ""), want: "status 401"},
		{name: "both: another node with the token", agent: withBoth, client: profile(node, current), want: "status 403"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			addr, log := startAgent(t, tt.agent)
			err := scrape(t, addr, tt.client)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("refused: %v\n%s", err, log)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want one containing %q", err, tt.want)
			}
			if !strings.Contains(log.String(), tt.logged) {
				t.Errorf("log does not contain %q:\n%s", tt.logged, log)
			}
			for _, secret := range []string{current, next, wrong} {
				if strings.Contains(log.String(), secret) {
					t.Errorf("the log contains a token:\n%s", log)
				}
			}
		})
	}
}

// Every route is protected, /health included.
func TestAgent_EveryRouteIsProtected(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	server := ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}})
	token := strings.Repeat("a", 40)
	addr, _ := startAgent(t, Config{TLSCert: server.CertFile, TLSKey: server.KeyFile, TokenFile: writeFile(t, token)})
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.Pool()}}}
	defer client.CloseIdleConnections()

	for _, path := range []string{"/health", "/metrics/os", "/metrics/cluster"} {
		for header, want := range map[string]int{
			"":                      http.StatusUnauthorized,
			"Bearer":                http.StatusUnauthorized,
			"Bearer ":               http.StatusUnauthorized,
			"Basic " + token:        http.StatusUnauthorized,
			token:                   http.StatusUnauthorized,
			"Bearer " + token + "a": http.StatusUnauthorized,
			"Bearer " + token:       http.StatusOK,
		} {
			req, _ := http.NewRequest(http.MethodGet, "https://"+addr+path, nil)
			if header != "" {
				req.Header.Set("Authorization", header)
			}
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode != want {
				t.Errorf("GET %s with %q: status %d, want %d", path, header, resp.StatusCode, want)
			}
		}
	}

	if resp, err := http.Get("http://" + addr + "/health"); err == nil {
		_ = resp.Body.Close()
		if resp.StatusCode == http.StatusOK {
			t.Error("plain HTTP was answered on the TLS port")
		}
	}
	if conn, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: ca.Pool(), MaxVersion: tls.VersionTLS11}); err == nil {
		_ = conn.Close()
		t.Error("TLS 1.1 was accepted")
	}
}

func TestAgent_TokenRotation(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	server := ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}})
	first, second := strings.Repeat("a", 40), strings.Repeat("b", 40)
	file := writeFile(t, first)
	addr, log := startAgent(t, Config{TLSCert: server.CertFile, TLSKey: server.KeyFile, TokenFile: file})
	accepted := func(token string) bool {
		return scrape(t, addr, connprofile.Profile{CAFile: ca.File, TokenFile: writeFile(t, token)}) == nil
	}

	steps := []struct {
		name, content string
		first, second bool
	}{
		{"start", first, true, false},
		{"both", " " + first + "\r\n\r\n" + second + "\r\n", true, true},
		{"an adapter token next to them", first + "\n" + second + "\npgpa_" + second, true, true}, // refused, previous file stays
		{"new only", second + "\n", false, true},
		{"only an adapter token", "pgpa_" + first, false, true}, // refused, previous file stays
	}
	for _, s := range steps {
		replaceFile(t, file, s.content)
		if a, b := accepted(first), accepted(second); a != s.first || b != s.second {
			t.Errorf("%s: first accepted = %v, second = %v; want %v, %v", s.name, a, b, s.first, s.second)
		}
	}
	if n := strings.Count(log.String(), "is an adapter token"); n != 2 {
		t.Errorf("adapter tokens refused %d times, want 2:\n%s", n, log)
	}
}

// A connection that is already open must notice a changed client CA: PGPulse
// polls every ten seconds, so its connections never go idle.
func TestAgent_OpenConnectionIsCheckedAgain(t *testing.T) {
	oldCA, newCA := testpki.NewCA(t, "old"), testpki.NewCA(t, "new")
	server := oldCA.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}})
	client := oldCA.Issue(testpki.Leaf{DNSNames: []string{"pgpulse"}, Usages: clientOnly})
	caFile := filepath.Join(t.TempDir(), "ca.crt")
	replaceFile(t, caFile, readFile(t, oldCA.File))
	addr, _ := startAgent(t, Config{TLSCert: server.CertFile, TLSKey: server.KeyFile, ClientCAFile: caFile, AllowedClients: []string{"pgpulse"}})

	conn, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: oldCA.Pool(), Certificates: []tls.Certificate{client.TLS(t)}})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	reader := bufio.NewReader(conn)
	status := func() int {
		t.Helper()
		if _, err := fmt.Fprintf(conn, "GET /health HTTP/1.1\r\nHost: agent\r\n\r\n"); err != nil {
			t.Fatal(err)
		}
		resp, err := http.ReadResponse(reader, nil)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		_ = resp.Body.Close()
		return resp.StatusCode
	}

	if got := status(); got != http.StatusOK {
		t.Fatalf("status = %d, want 200", got)
	}
	replaceFile(t, caFile, readFile(t, newCA.File))
	if got := status(); got != http.StatusForbidden {
		t.Errorf("after replacing the client CA: status = %d, want 403", got)
	}
}

func TestAgent_ServerCertificateIsReloaded(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	current, next := ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}}), ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}})
	want := next.TLS(t).Leaf.SerialNumber
	addr, _ := startAgent(t, Config{TLSCert: current.CertFile, TLSKey: current.KeyFile, TokenFile: writeFile(t, strings.Repeat("a", 40))})
	replaceFile(t, current.CertFile, readFile(t, next.CertFile))
	replaceFile(t, current.KeyFile, readFile(t, next.KeyFile))

	conn, err := tls.Dial("tcp", addr, &tls.Config{RootCAs: ca.Pool()})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()
	if got := conn.ConnectionState().PeerCertificates[0].SerialNumber; got.Cmp(want) != 0 {
		t.Errorf("served certificate %s, want the new one %s", got, want)
	}
}

func TestNewServer_Refuses(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	pair := ca.Issue(testpki.Leaf{})
	logger := slog.New(slog.DiscardHandler)
	tests := []struct {
		name string
		cfg  Config
		want string
	}{
		{"unprotected network address", Config{ListenAddr: "0.0.0.0:0"}, "refusing to listen"},
		{"missing certificate", Config{TLSCert: "missing.crt", TLSKey: pair.KeyFile}, "missing.crt"},
		{"adapter token", Config{TokenFile: writeFile(t, "pgpa_"+strings.Repeat("a", 40))}, "adapter token"},
		{"three tokens", Config{TokenFile: writeFile(t, strings.Repeat(strings.Repeat("a", 40)+"\n", 3))}, "at most 2"},
		{"empty token file", Config{TokenFile: writeFile(t, "\n")}, "contains no token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if tt.cfg.ListenAddr == "" {
				tt.cfg.ListenAddr = DefaultListenAddr
			}
			if _, err := NewServer(ServerConfig{Config: tt.cfg}, logger); err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("err = %v, want one containing %q", err, tt.want)
			}
		})
	}
}

func TestNewScraper_UnknownProfile(t *testing.T) {
	if s, err := NewScraper("https://10.20.0.11:9187", "p", nil); s != nil || err == nil {
		t.Errorf("scraper = %v, err = %v; want an error and no scraper without the profile", s, err)
	}
}
