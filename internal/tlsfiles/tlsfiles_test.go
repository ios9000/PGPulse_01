package tlsfiles

import (
	"bytes"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ios9000/PGPulse_01/internal/testpki"
)

func TestAgentTokens(t *testing.T) {
	a, b, c := strings.Repeat("a", 32), strings.Repeat("b", 64), strings.Repeat("c", 40)
	tests := []struct {
		name    string
		content string
		want    []string
		wantErr string
	}{
		{name: "one", content: a, want: []string{a}},
		{name: "two", content: a + "\n" + b + "\n", want: []string{a, b}},
		{name: "white space, Windows line ends and blank lines", content: "\r\n \t" + a + " \r\n\r\n\n" + b + "\r\n  \r\n", want: []string{a, b}},
		{name: "empty", content: "", wantErr: "contains no token"},
		{name: "only blank lines", content: " \r\n\n\t\n", wantErr: "contains no token"},
		{name: "three", content: a + "\n" + b + "\n" + c, wantErr: "at most 2"},
		{name: "too short", content: a + "\n" + a[:31], wantErr: "line 2 is shorter than 32"},
		{name: "adapter token", content: "pgpa_" + b, wantErr: "adapter token"},
		{name: "adapter token as the second, with white space", content: a + "\n  pgpa_" + b, wantErr: "line 2 is an adapter token"},
		{name: "two on one line", content: a + " " + b, wantErr: "contains a space"},
		{name: "byte order mark", content: "\ufeff" + a, wantErr: "not plain ASCII"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(path, []byte(tt.content), 0o600); err != nil {
				t.Fatal(err)
			}
			got, err := new(Set).AgentTokens(path, 2)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("err = %v, want one containing %q", err, tt.wantErr)
				}
				for _, secret := range []string{a[:31], b, c} {
					if strings.Contains(err.Error(), secret) {
						t.Errorf("the error contains a token: %v", err)
					}
				}
				return
			}
			if err != nil || !slices.Equal(got, tt.want) {
				t.Errorf("tokens = %q, %v; want %q", got, err, tt.want)
			}
		})
	}
}

func TestSecretFilePermissions(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("no mode bits on Windows")
	}
	path := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(path, []byte(strings.Repeat("a", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	for mode, ok := range map[os.FileMode]bool{0o400: true, 0o600: true, 0o640: true, 0o644: false, 0o601: false, 0o602: false} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		_, passwordErr := new(Set).Password(path)
		_, tokenErr := new(Set).AgentTokens(path, 1)
		if (passwordErr == nil) != ok || (tokenErr == nil) != ok {
			t.Errorf("mode %04o: password err = %v, token err = %v, want accepted = %v", mode, passwordErr, tokenErr, ok)
		}
	}
}

func TestReloading(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	write := func(content string) {
		t.Helper()
		if err := os.WriteFile(path+".new", []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(path+".new", path); err != nil {
			t.Fatal(err)
		}
	}
	first, second := strings.Repeat("a", 32), strings.Repeat("b", 32)
	write(first)

	var log bytes.Buffer
	var replaced []string
	r, err := Load(slog.New(slog.NewTextHandler(&log, nil)), func(s *Set) (string, error) {
		tokens, err := s.AgentTokens(path, 1)
		return strings.Join(tokens, ""), err
	}, func(old string) { replaced = append(replaced, old) })
	if err != nil {
		t.Fatal(err)
	}
	check := func(step, want string, errors int) {
		t.Helper()
		if got := r.Get(); got != want {
			t.Errorf("%s: value = %q, want %q", step, got, want)
		}
		if n := strings.Count(log.String(), "level=ERROR"); n != errors {
			t.Errorf("%s: %d errors logged in total, want %d:\n%s", step, n, errors, log.String())
		}
	}

	check("start", first, 0)
	write("pgpa_" + second)
	check("an adapter token", first, 1)
	check("asked again", first, 1)
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("file gone", first, 2)
	write(second)
	check("a good token", second, 2)
	if !slices.Equal(replaced, []string{first}) {
		t.Errorf("replaced = %q, want the first value once", replaced)
	}
}

func TestExpiryIsLogged(t *testing.T) {
	pair := testpki.NewCA(t, "cluster").Issue(testpki.Leaf{NotAfter: time.Now().Add(40 * 24 * time.Hour)})
	var log bytes.Buffer
	r, err := Load(slog.New(slog.NewTextHandler(&log, nil)), func(s *Set) (struct{}, error) {
		_, err := s.KeyPair(pair.CertFile, pair.KeyFile)
		return struct{}{}, err
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	count := func(s string) int { return strings.Count(log.String(), s) }
	if log.Len() != 0 {
		t.Fatalf("logged 40 days before expiry:\n%s", log.String())
	}

	at := func(d time.Duration) { r.now = func() time.Time { return time.Now().Add(d) } }
	at(15 * 24 * time.Hour)
	r.Get()
	r.Get()
	if n := count("certificate expires soon"); n != 1 {
		t.Errorf("25 days before expiry: warned %d times, want 1:\n%s", n, log.String())
	}
	if !strings.Contains(log.String(), "days_left=2") { // 24 or 25, depending on rounding
		t.Errorf("days_left missing:\n%s", log.String())
	}

	at(41 * 24 * time.Hour)
	r.Get()
	if n := count("certificate has expired"); n != 1 {
		t.Errorf("after expiry: logged %d times, want 1:\n%s", n, log.String())
	}
}
