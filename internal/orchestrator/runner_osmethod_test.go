package orchestrator

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"

	"github.com/ios9000/PGPulse_01/internal/config"
)

// osCollectorNames returns the names of the OS collectors ("os", "os_sql")
// registered on the runner, in registration order.
func osCollectorNames(r *instanceRunner) []string {
	var names []string
	for _, g := range r.groups {
		for _, c := range g.collectors {
			if c.Name() == "os" || c.Name() == "os_sql" {
				names = append(names, g.name+"/"+c.Name())
			}
		}
	}
	return names
}

func TestBuildCollectors_OSMethod(t *testing.T) {
	const remoteDSN = "postgres://pgpulse_monitor@db.example.invalid:5432/postgres"

	tests := []struct {
		name     string
		global   string
		instance string
		agentURL string
		want     string
		wantWarn bool
	}{
		{name: "default is agent", agentURL: "http://db.example.invalid:9187", want: "high/os"},
		{name: "default without agent_url warns", want: "high/os", wantWarn: true},
		{name: "global sql opt-in", global: "sql", want: "medium/os_sql"},
		{name: "instance sql opt-in", instance: "sql", want: "medium/os_sql"},
		{name: "sql does not also scrape the agent", instance: "sql", agentURL: "http://db.example.invalid:9187", want: "medium/os_sql"},
		{name: "instance agent overrides global sql", global: "sql", instance: "agent", agentURL: "http://db.example.invalid:9187", want: "high/os"},
		{name: "disabled registers nothing", global: "disabled", agentURL: "http://db.example.invalid:9187", want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			r := &instanceRunner{
				cfg: config.InstanceConfig{
					ID: "a", DSN: remoteDSN, AgentURL: tt.agentURL, OSMetricsMethod: tt.instance,
				},
				globalOSMethod: tt.global,
				store:          &mockStore{},
				logger:         slog.New(slog.NewTextHandler(&buf, nil)),
			}
			r.buildCollectors()

			if got := strings.Join(osCollectorNames(r), ","); got != tt.want {
				t.Errorf("OS collectors = %q, want %q", got, tt.want)
			}
			warned := strings.Contains(buf.String(), "no OS metrics for this instance")
			if warned != tt.wantWarn {
				t.Errorf("warning logged = %v, want %v (log: %q)", warned, tt.wantWarn, buf.String())
			}
		})
	}
}
