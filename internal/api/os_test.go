package api

import (
	"crypto/tls"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"github.com/ios9000/PGPulse_01/internal/config"
	"github.com/ios9000/PGPulse_01/internal/connprofile"
	"github.com/ios9000/PGPulse_01/internal/testpki"
)

// The live OS and cluster panels read the agent through the instance's
// connection profile, and never without it.
func TestAgentRoutes_ConnectionProfile(t *testing.T) {
	ca := testpki.NewCA(t, "cluster")
	client := ca.Issue(testpki.Leaf{DNSNames: []string{"pgpulse"}})
	profiles, err := connprofile.Open([]connprofile.Profile{
		{Name: "demo", CAFile: ca.File, CertFile: client.CertFile, KeyFile: client.KeyFile},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	requests := 0
	agent := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests++
		_, _ = io.WriteString(w, `{"hostname": "pg-01", "patroni": {"cluster_name": "demo"}}`)
	}))
	agent.Config.ErrorLog = slog.NewLogLogger(slog.DiscardHandler, slog.LevelError)
	agent.TLS = &tls.Config{
		Certificates: []tls.Certificate{ca.Issue(testpki.Leaf{IPs: []string{"127.0.0.1"}}).TLS(t)},
		ClientCAs:    ca.Pool(),
		ClientAuth:   tls.RequireAndVerifyClientCert,
	}
	agent.StartTLS()
	defer agent.Close()

	s := &APIServer{logger: slog.New(slog.DiscardHandler), instances: []config.InstanceConfig{
		{ID: "good", AgentURL: agent.URL, AgentProfile: "demo"},
		{ID: "no-profile", AgentURL: agent.URL},
		{ID: "unknown-profile", AgentURL: agent.URL, AgentProfile: "other"},
	}}
	s.SetConnectionProfiles(profiles)
	router := chi.NewRouter()
	router.Get("/instances/{id}/os", s.handleOSMetrics)
	router.Get("/instances/{id}/cluster", s.handleClusterMetrics)

	for id, available := range map[string]bool{"good": true, "no-profile": false, "unknown-profile": false} {
		for route, want := range map[string]string{"os": `"hostname":"pg-01"`, "cluster": `"cluster_name":"demo"`} {
			before := requests
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/instances/"+id+"/"+route, nil))
			body := rec.Body.String()
			if rec.Code != http.StatusOK || strings.Contains(body, `"available":true`) != available || strings.Contains(body, want) != available {
				t.Errorf("%s/%s: status %d, body %s; want available = %v", id, route, rec.Code, body, available)
			}
			if reached := requests > before; reached != available {
				t.Errorf("%s/%s: agent reached = %v, want %v", id, route, reached, available)
			}
		}
	}
}
