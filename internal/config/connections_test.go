package config

import (
	"bytes"
	"log/slog"
	"slices"
	"strings"
	"testing"
)

func TestLoad_ConnectionProfiles(t *testing.T) {
	const profile = `
connection_profiles:
  - name: demo
    ca_file: /etc/pgpulse/tls/ca.crt
    cert_file: /etc/pgpulse/tls/client.crt
    key_file: /etc/pgpulse/tls/client.key
    server_name: pg-01
  - name: demo-etcd
    ca_file: /etc/pgpulse/tls/ca.crt
    username: pgpulse
    password_file: /etc/pgpulse/secrets/etcd_password
  - name: demo-agent
    ca_file: /etc/pgpulse/tls/ca.crt
    token_file: /etc/pgpulse/secrets/agent_token
`
	tests := []struct {
		name     string
		profiles string
		instance string // extra keys of the instance
		want     string // empty: loads
	}{
		{name: "profile used", profiles: profile, instance: `
    patroni_url: "https://10.20.0.11:8008"
    patroni_profile: demo`},
		{name: "profile declared but not used", profiles: profile},
		{name: "plain address without a profile", instance: `
    patroni_url: "http://10.20.0.11:8008"
    patroni_ctl_path: /usr/bin/patronictl`},
		{name: "address without scheme and without a profile", instance: `
    patroni_url: "10.20.0.11:8008"
    patroni_ctl_path: /usr/bin/patronictl`},

		{name: "unknown profile", profiles: profile, instance: `
    patroni_url: "https://10.20.0.11:8008"
    patroni_profile: dmeo`, want: `patroni_profile "dmeo" is not declared`},
		{name: "no profiles at all", instance: `
    patroni_url: "https://10.20.0.11:8008"
    patroni_profile: demo`, want: `patroni_profile "demo" is not declared`},
		{name: "profile with a plain address", profiles: profile, instance: `
    patroni_url: "http://10.20.0.11:8008"
    patroni_profile: demo`, want: "must start with https://"},
		{name: "profile without an address", profiles: profile, instance: `
    patroni_profile: demo`, want: "patroni_url is not"},
		{name: "password in an address that cannot be parsed", instance: `
    patroni_url: "http://patroni:hunter2%@10.20.0.11:8008"`, want: "must not contain a user name or password"},
		{name: "password in an address without scheme", instance: `
    patroni_url: "patroni:hunter2@10.20.0.11:8008"`, want: "must not contain a user name or password"},
		{name: "profile with a scheme only", profiles: profile, instance: `
    patroni_url: "https://"
    patroni_profile: demo`, want: "must start with https://"},
		{name: "profile with an address without scheme", profiles: profile, instance: `
    patroni_url: "10.20.0.11:8008"
    patroni_profile: demo`, want: "must start with https://"},
		{name: "password in the address", instance: `
    patroni_url: "http://patroni:hunter2@10.20.0.11:8008"`, want: "must not contain a user name or password"},
		{name: "profile with patronictl", profiles: profile, instance: `
    patroni_url: "https://10.20.0.11:8008"
    patroni_profile: demo
    patroni_ctl_path: /usr/bin/patronictl`, want: "cannot be combined"},
		{name: "profile with a patronictl config", profiles: profile, instance: `
    patroni_url: "https://10.20.0.11:8008"
    patroni_profile: demo
    patroni_config: /etc/patroni/config.yml`, want: "cannot be combined"},
		{name: "etcd profile used", profiles: profile, instance: `
    etcd_endpoints: ["https://10.20.0.11:2379", "https://10.20.0.12:2379"]
    etcd_profile: demo-etcd`},
		{name: "plain etcd without a profile", instance: `
    etcd_endpoints: ["http://10.20.0.11:2379", "10.20.0.12:2379"]
    etcd_ctl_path: /usr/bin/etcdctl`},
		{name: "unknown etcd profile", profiles: profile, instance: `
    etcd_endpoints: ["https://10.20.0.11:2379"]
    etcd_profile: other`, want: `etcd_profile "other" is not declared`},
		{name: "etcd profile with one plain address", profiles: profile, instance: `
    etcd_endpoints: ["https://10.20.0.11:2379", "http://10.20.0.12:2379"]
    etcd_profile: demo-etcd`, want: "etcd_endpoints must start with https://"},
		{name: "etcd profile without addresses", profiles: profile, instance: `
    etcd_profile: demo-etcd`, want: "etcd_endpoints is not"},
		{name: "password in an etcd address", instance: `
    etcd_endpoints: ["http://10.20.0.11:2379", "http://root:hunter2@10.20.0.12:2379"]`, want: "etcd_endpoints must not contain a user name or password"},
		{name: "etcd profile with etcdctl", profiles: profile, instance: `
    etcd_endpoints: ["https://10.20.0.11:2379"]
    etcd_profile: demo-etcd
    etcd_ctl_path: /usr/bin/etcdctl`, want: "cannot be combined"},
		{name: "profile with a password for Patroni", profiles: profile, instance: `
    patroni_url: "https://10.20.0.11:8008"
    patroni_profile: demo-etcd`, want: "which only etcd uses"},
		{name: "agent profile used", profiles: profile, instance: `
    agent_url: "https://10.20.0.11:9187"
    agent_profile: demo-agent`},
		{name: "agent profile with a certificate only", profiles: profile, instance: `
    agent_url: "https://10.20.0.11:9187"
    agent_profile: demo`},
		{name: "unknown agent profile", profiles: profile, instance: `
    agent_url: "https://10.20.0.11:9187"
    agent_profile: other`, want: `agent_profile "other" is not declared`},
		{name: "agent profile with a plain address", profiles: profile, instance: `
    agent_url: "http://10.20.0.11:9187"
    agent_profile: demo-agent`, want: "agent_url must start with https://"},
		{name: "agent profile without an address", profiles: profile, instance: `
    agent_profile: demo-agent`, want: "agent_url is not"},
		{name: "password in the agent address", instance: `
    agent_url: "http://x:hunter2@10.20.0.11:9187"`, want: "agent_url must not contain a user name or password"},
		{name: "profile with a password for the agent", profiles: profile, instance: `
    agent_url: "https://10.20.0.11:9187"
    agent_profile: demo-etcd`, want: "which only etcd uses"},
		{name: "profile with a token for Patroni", profiles: profile, instance: `
    patroni_url: "https://10.20.0.11:8008"
    patroni_profile: demo-agent`, want: "which only the agent uses"},
		{name: "profile with a token for etcd", profiles: profile, instance: `
    etcd_endpoints: ["https://10.20.0.11:2379"]
    etcd_profile: demo-agent`, want: "which only the agent uses"},
		{name: "invalid profile", profiles: `
connection_profiles:
  - name: demo
    cert_file: /etc/pgpulse/tls/client.crt
`, want: "set together"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := writeTempYAML(t, tt.profiles+`
instances:
  - id: pg-01
    dsn: "postgres://pgpulse_monitor@10.20.0.11:5432/postgres"`+tt.instance+"\n")
			cfg, err := Load(path)
			if tt.want != "" {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("err = %v, want one containing %q", err, tt.want)
				}
				if strings.Contains(err.Error(), "hunter2") {
					t.Errorf("the error contains the password: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if tt.name == "agent profile used" {
				if p, inst := cfg.ConnectionProfiles[2], cfg.Instances[0]; p.TokenFile != "/etc/pgpulse/secrets/agent_token" || inst.AgentProfile != "demo-agent" {
					t.Errorf("profile = %+v, instance = %+v", p, inst)
				}
			}
			if tt.name == "etcd profile used" {
				p := cfg.ConnectionProfiles[1]
				if p.Username != "pgpulse" || p.PasswordFile != "/etc/pgpulse/secrets/etcd_password" || cfg.Instances[0].ETCDProfile != "demo-etcd" {
					t.Errorf("profile = %+v, instance = %+v", p, cfg.Instances[0])
				}
			}
			if tt.name == "profile used" {
				p := cfg.ConnectionProfiles[0]
				if p.Name != "demo" || p.CAFile != "/etc/pgpulse/tls/ca.crt" || p.CertFile != "/etc/pgpulse/tls/client.crt" ||
					p.KeyFile != "/etc/pgpulse/tls/client.key" || p.ServerName != "pg-01" {
					t.Errorf("profile = %+v", p)
				}
				if got := cfg.Instances[0].PatroniProfile; got != "demo" {
					t.Errorf("PatroniProfile = %q", got)
				}
			}
		})
	}
}

func TestWarnPlainHTTPEndpoints(t *testing.T) {
	off := false
	cfg := Config{Instances: []InstanceConfig{
		{ID: "remote", PatroniURL: "http://10.20.0.11:8008"},
		{ID: "tls", PatroniURL: "https://10.20.0.12:8008"},
		{ID: "local", PatroniURL: "http://127.0.0.1:8008"},
		{ID: "etcd", ETCDEndpoints: []string{"https://10.20.0.11:2379", "http://10.20.0.12:2379"}},
		{ID: "local-etcd", ETCDEndpoints: []string{"http://localhost:2379"}},
		{ID: "agent", AgentURL: "http://10.20.0.11:9187"},
		{ID: "none"},
		{ID: "disabled", PatroniURL: "http://10.20.0.13:8008", Enabled: &off},
	}}
	var log bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&log, nil))
	if !WarnPlainHTTPEndpoints(logger, cfg) {
		t.Fatal("no warning")
	}
	if !strings.Contains(log.String(), `addresses="[remote: patroni_url etcd: etcd_endpoints agent: agent_url]"`) {
		t.Errorf("log = %s", log.String())
	}

	log.Reset()
	cfg.Instances = slices.DeleteFunc(cfg.Instances, func(i InstanceConfig) bool { return i.ID == "remote" || i.ID == "etcd" || i.ID == "agent" })
	if WarnPlainHTTPEndpoints(logger, cfg) || log.Len() != 0 {
		t.Errorf("warned without a remote plain HTTP address: %s", log.String())
	}
}
