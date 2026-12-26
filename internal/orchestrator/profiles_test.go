package orchestrator

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ios9000/PGPulse_01/internal/cluster/etcd"
	"github.com/ios9000/PGPulse_01/internal/cluster/patroni"
	"github.com/ios9000/PGPulse_01/internal/config"
	"github.com/ios9000/PGPulse_01/internal/connprofile"
	"github.com/ios9000/PGPulse_01/internal/storage"
	"github.com/ios9000/PGPulse_01/internal/testpki"
)

// newHardenedServer starts an HTTPS server that requires a client certificate
// from ca, like Patroni and etcd do in the cluster kit.
func newHardenedServer(t *testing.T, ca *testpki.CA, handler http.HandlerFunc) (url string) {
	t.Helper()
	srv := httptest.NewUnstartedServer(handler)
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}}).TLS(t)},
		ClientCAs:    ca.Pool(),
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL
}

func TestPatroniProvider_ConnectionProfile(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	client := ca.Issue(testpki.Leaf{DNSNames: []string{"pgpulse"}})
	profiles, err := connprofile.Open([]connprofile.Profile{
		{Name: "demo", CAFile: ca.File, CertFile: client.CertFile, KeyFile: client.KeyFile},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	url := newHardenedServer(t, ca, func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.Header.Get("Authorization") != "" {
			t.Errorf("PGPulse sent credentials to Patroni")
		}
		_, _ = io.WriteString(w, `{"scope": "demo", "members": [{"name": "pg-01", "role": "leader", "state": "running", "lag": 0}]}`)
	})

	state := func(profile string, reg *connprofile.Registry) (*patroni.ClusterState, string, error) {
		var log bytes.Buffer
		r := &instanceRunner{
			cfg:      config.InstanceConfig{ID: "pg-01", PatroniURL: url, PatroniProfile: profile},
			logger:   slog.New(slog.NewTextHandler(&log, nil)),
			profiles: reg,
		}
		s, err := r.patroniProvider().GetClusterState(context.Background())
		return s, log.String(), err
	}

	s, _, err := state("demo", profiles)
	if err != nil || s.ClusterName != "demo" || len(s.Members) != 1 {
		t.Fatalf("with the profile: state = %+v, err = %v", s, err)
	}
	if requests != 1 {
		t.Fatalf("requests = %d, want 1", requests)
	}

	if _, _, err := state("", profiles); !errors.Is(err, patroni.ErrPatroniUnavailable) {
		t.Errorf("without a profile: err = %v, want ErrPatroniUnavailable", err)
	}
	// A profile that is not there must not turn into a connection without one.
	for name, reg := range map[string]*connprofile.Registry{"unknown profile": profiles, "no registry": nil} {
		_, log, err := state("other", reg)
		if !errors.Is(err, patroni.ErrPatroniNotConfigured) {
			t.Errorf("%s: err = %v, want ErrPatroniNotConfigured", name, err)
		}
		if !strings.Contains(log, "no Patroni metrics for this instance") {
			t.Errorf("%s: not logged: %q", name, log)
		}
	}
	if requests != 1 {
		t.Errorf("a refused request reached Patroni: %d", requests)
	}
}

func TestETCDProvider_ConnectionProfile(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	client := ca.Issue(testpki.Leaf{DNSNames: []string{"pgpulse"}})
	passwordFile := filepath.Join(t.TempDir(), "etcd_password")
	if err := os.WriteFile(passwordFile, []byte("pw\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	profiles, err := connprofile.Open([]connprofile.Profile{
		{Name: "demo-etcd", CAFile: ca.File, CertFile: client.CertFile, KeyFile: client.KeyFile,
			Username: "pgpulse", PasswordFile: passwordFile},
		{Name: "no-login", CAFile: ca.File, CertFile: client.CertFile, KeyFile: client.KeyFile},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	url := newHardenedServer(t, ca, func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		body, _ := io.ReadAll(r.Body)
		if r.URL.Path == "/v3/auth/authenticate" {
			if string(body) != `{"name":"pgpulse","password":"pw"}` {
				t.Errorf("sign-in = %s", body)
			}
			_, _ = io.WriteString(w, `{"token":"t.1"}`)
			return
		}
		if r.Header.Get("Authorization") != "t.1" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `{"header":{"member_id":"1","raft_term":"2"},"leader":"1","members":[{"ID":"1","name":"pg-01"}]}`)
	})

	members := func(profile string, reg *connprofile.Registry) ([]etcd.ETCDMember, string, error) {
		var log bytes.Buffer
		r := &instanceRunner{
			cfg:      config.InstanceConfig{ID: "pg-01", ETCDEndpoints: []string{url}, ETCDProfile: profile},
			logger:   slog.New(slog.NewTextHandler(&log, nil)),
			profiles: reg,
		}
		m, err := r.etcdProvider().GetMembers(context.Background())
		return m, log.String(), err
	}

	m, _, err := members("demo-etcd", profiles)
	if err != nil || len(m) != 1 || !m[0].IsLeader {
		t.Fatalf("with the profile: members = %+v, err = %v", m, err)
	}
	if want := []string{"/v3/auth/authenticate", "/v3/cluster/member/list", "/v3/maintenance/status"}; !slices.Equal(paths, want) {
		t.Errorf("requests = %v, want %v", paths, want)
	}

	if _, _, err := members("no-login", profiles); err == nil || !strings.Contains(err.Error(), "status 401") {
		t.Errorf("without a login: err = %v, want status 401", err)
	}
	paths = nil
	if _, _, err := members("", profiles); !errors.Is(err, etcd.ErrETCDUnavailable) {
		t.Errorf("without a profile: err = %v, want ErrETCDUnavailable", err)
	}
	// A profile that is not there must not turn into a connection without one.
	for name, reg := range map[string]*connprofile.Registry{"unknown profile": profiles, "no registry": nil} {
		_, log, err := members("other", reg)
		if !errors.Is(err, etcd.ErrETCDNotConfigured) {
			t.Errorf("%s: err = %v, want ErrETCDNotConfigured", name, err)
		}
		if !strings.Contains(log, "no etcd metrics for this instance") {
			t.Errorf("%s: not logged: %q", name, log)
		}
	}
	if len(paths) != 0 {
		t.Errorf("refused requests reached etcd: %v", paths)
	}
}

func TestConfigForRecord(t *testing.T) {
	yaml := config.InstanceConfig{
		ID: "pg-01", Name: "old name", DSN: "postgres://old", MaxConns: 9,
		AgentURL: "https://10.20.0.11:9187", PatroniURL: "https://10.20.0.11:8008", PatroniProfile: "demo",
		ETCDEndpoints: []string{"https://10.20.0.11:2379"}, IncludeDatabases: []string{"app*"},
		OSMetricsMethod: "disabled", Intervals: config.IntervalConfig{High: 5 * time.Second},
	}
	o := &Orchestrator{cfg: config.Config{Instances: []config.InstanceConfig{yaml}}}
	defaults := config.IntervalConfig{High: 10 * time.Second, Medium: 60 * time.Second, Low: 300 * time.Second}

	t.Run("also in the YAML file", func(t *testing.T) {
		want := yaml
		want.Name, want.DSN, want.MaxConns = "new name", "postgres://new", 3
		want.Intervals = config.IntervalConfig{High: 5 * time.Second, Medium: defaults.Medium, Low: defaults.Low}
		got := o.configForRecord(storage.InstanceRecord{ID: "pg-01", Name: "new name", DSN: "postgres://new", MaxConns: 3})
		if !reflect.DeepEqual(got, want) {
			t.Errorf("config = %+v\nwant     %+v", got, want)
		}
	})
	t.Run("added through the API", func(t *testing.T) {
		want := config.InstanceConfig{ID: "pg-09", Name: "n", DSN: "postgres://x", MaxConns: 5, Intervals: defaults}
		got := o.configForRecord(storage.InstanceRecord{ID: "pg-09", Name: "n", DSN: "postgres://x"})
		if !reflect.DeepEqual(got, want) {
			t.Errorf("config = %+v\nwant     %+v", got, want)
		}
	})
}
