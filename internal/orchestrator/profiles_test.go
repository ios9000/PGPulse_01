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
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ios9000/PGPulse_01/internal/cluster/patroni"
	"github.com/ios9000/PGPulse_01/internal/config"
	"github.com/ios9000/PGPulse_01/internal/connprofile"
	"github.com/ios9000/PGPulse_01/internal/storage"
	"github.com/ios9000/PGPulse_01/internal/testpki"
)

// newHardenedPatroni serves GET /cluster the way a Patroni with
// verify_client: required does, and counts the requests that got through.
func newHardenedPatroni(t *testing.T, ca *testpki.CA) (url string, requests *int) {
	t.Helper()
	requests = new(int)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*requests++
		if r.Header.Get("Authorization") != "" {
			t.Errorf("PGPulse sent credentials to Patroni")
		}
		_, _ = io.WriteString(w, `{"scope": "demo", "members": [{"name": "pg-01", "role": "leader", "state": "running", "lag": 0}]}`)
	}))
	srv.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	srv.TLS = &tls.Config{
		Certificates: []tls.Certificate{ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}}).TLS(t)},
		ClientCAs:    ca.Pool(),
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv.URL, requests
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
	url, requests := newHardenedPatroni(t, ca)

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
	if *requests != 1 {
		t.Fatalf("requests = %d, want 1", *requests)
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
	if *requests != 1 {
		t.Errorf("a refused request reached Patroni: %d", *requests)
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
