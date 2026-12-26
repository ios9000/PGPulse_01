package agent

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	const tlsKeys = `
  tls_cert: /etc/pgpulse/tls/agent.crt
  tls_key: /etc/pgpulse/tls/agent.key`
	const clientCA = `
  client_ca_file: /etc/pgpulse/tls/ca.crt`
	const allowed = `
  allowed_clients: ["pgpulse"]`
	const token = `
  token_file: /etc/pgpulse/secrets/agent_token`
	listen := func(addr string) string {
		return `
  listen_addr: "` + addr + `"`
	}

	tests := []struct {
		name   string
		keys   string
		listen string // expected address
		want   string // expected error; empty: accepted
	}{
		{name: "nothing set", keys: ` {}`, listen: "127.0.0.1:9187"},
		{name: "loopback without protection", keys: listen("localhost:9187"), listen: "localhost:9187"},
		{name: "IPv6 loopback", keys: listen("[::1]:9187"), listen: "[::1]:9187"},
		{name: "certificates", keys: listen("10.20.0.11:9187") + tlsKeys + clientCA + allowed, listen: "10.20.0.11:9187"},
		{name: "token over TLS", keys: listen("10.20.0.11:9187") + tlsKeys + token, listen: "10.20.0.11:9187"},
		{name: "certificates and token", keys: listen("10.20.0.11:9187") + tlsKeys + clientCA + allowed + token, listen: "10.20.0.11:9187"},
		{name: "opt-out", keys: listen("0.0.0.0:9187") + "\n  allow_insecure_http: true", listen: "0.0.0.0:9187"},

		{name: "network address without protection", keys: listen("10.20.0.11:9187"), want: "refusing to listen"},
		{name: "the old default", keys: listen("0.0.0.0:9187"), want: "refusing to listen"},
		{name: "no host means every address", keys: listen(":9187"), want: "refusing to listen"},
		{name: "a name that is not localhost", keys: listen("localhost.example.com:9187"), want: "refusing to listen"},
		{name: "TLS without client authentication", keys: listen("10.20.0.11:9187") + tlsKeys, want: "refusing to listen"},
		{name: "token without TLS", keys: listen("10.20.0.11:9187") + token, want: "refusing to listen"},

		{name: "client CA without allowed clients", keys: listen("10.20.0.11:9187") + tlsKeys + clientCA, want: "allowed_clients is empty"},
		{name: "the same with an empty list and the opt-out", keys: tlsKeys + clientCA + "\n  allowed_clients: []\n  allow_insecure_http: true",
			want: "allowed_clients is empty"},
		{name: "the same on loopback with a token", keys: tlsKeys + clientCA + token, want: "allowed_clients is empty"},
		{name: "allowed clients with an empty name", keys: tlsKeys + clientCA + "\n  allowed_clients: [\"\"]", want: "not a DNS name"},
		{name: "allowed clients with a wildcard", keys: tlsKeys + clientCA + "\n  allowed_clients: [\"*\"]", want: "wildcards are not supported"},
		{name: "allowed clients without a client CA", keys: tlsKeys + allowed, want: "needs agent.client_ca_file"},
		{name: "client CA without TLS", keys: clientCA + allowed, want: "needs agent.tls_cert"},
		{name: "certificate without key", keys: "\n  tls_cert: /x", want: "set together"},
		{name: "address without port", keys: listen("10.20.0.11"), want: "not a valid host:port"},
		{name: "broken YAML", keys: "\n  listen_addr: [", want: "read config file"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "agent.yml")
			if err := os.WriteFile(path, []byte("agent:"+tt.keys+"\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			cfg, err := LoadConfig(path)
			if tt.want != "" {
				if err == nil || !strings.Contains(err.Error(), tt.want) {
					t.Fatalf("err = %v, want one containing %q", err, tt.want)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadConfig: %v", err)
			}
			if cfg.ListenAddr != tt.listen {
				t.Errorf("listen address = %q, want %q", cfg.ListenAddr, tt.listen)
			}
		})
	}

	t.Run("missing file", func(t *testing.T) {
		if _, err := LoadConfig(filepath.Join(t.TempDir(), "missing.yml")); err == nil || !strings.Contains(err.Error(), "missing.yml") {
			t.Errorf("err = %v", err)
		}
	})
}

func TestLoadConfig_Example(t *testing.T) {
	cfg, err := LoadConfig("../../configs/pgpulse-agent.example.yml")
	if err != nil {
		t.Fatal(err)
	}
	if want := (Config{ListenAddr: DefaultListenAddr}); !reflect.DeepEqual(cfg, want) {
		t.Errorf("config = %+v, want %+v", cfg, want)
	}
}
