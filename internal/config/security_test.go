package config

import (
	"strings"
	"testing"
	"time"
)

const testSecret = "kP3vX9sQ2mZ7wL5tR8yB1nC4dF6gH0jA"

func TestResolveListen(t *testing.T) {
	tests := []struct {
		name         string
		listen       string
		authEnabled  bool
		allowRemote  bool
		want         string
		wantNarrowed bool
		wantErr      bool
	}{
		{name: "auth on keeps all interfaces", listen: ":8080", authEnabled: true, want: ":8080"},
		{name: "auth on keeps explicit host", listen: "0.0.0.0:8080", authEnabled: true, want: "0.0.0.0:8080"},
		{name: "auth off narrows empty host", listen: ":8989", want: "127.0.0.1:8989", wantNarrowed: true},
		{name: "auth off keeps 127.0.0.1", listen: "127.0.0.1:8989", want: "127.0.0.1:8989"},
		{name: "auth off keeps other 127/8", listen: "127.0.0.2:8989", want: "127.0.0.2:8989"},
		{name: "auth off keeps ::1", listen: "[::1]:8989", want: "[::1]:8989"},
		{name: "auth off keeps localhost", listen: "localhost:8989", want: "localhost:8989"},
		{name: "auth off refuses 0.0.0.0", listen: "0.0.0.0:8989", wantErr: true},
		{name: "auth off refuses ::", listen: "[::]:8989", wantErr: true},
		{name: "auth off refuses LAN address", listen: "192.168.1.10:8989", wantErr: true},
		{name: "auth off refuses hostname", listen: "db-monitor:8989", wantErr: true},
		{name: "auth off refuses malformed", listen: "8989", wantErr: true},
		{name: "override keeps empty host", listen: ":8989", allowRemote: true, want: ":8989"},
		{name: "override keeps 0.0.0.0", listen: "0.0.0.0:8989", allowRemote: true, want: "0.0.0.0:8989"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, narrowed, err := ResolveListen(tt.listen, tt.authEnabled, tt.allowRemote)
			if (err != nil) != tt.wantErr {
				t.Fatalf("ResolveListen() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if got != tt.want || narrowed != tt.wantNarrowed {
				t.Errorf("ResolveListen() = %q, %v; want %q, %v", got, narrowed, tt.want, tt.wantNarrowed)
			}
		})
	}
}

func TestIsPlaceholderJWTSecret(t *testing.T) {
	tests := []struct {
		secret string
		want   bool
	}{
		{"change-me-to-at-least-32-characters-long", true},
		{"CHANGE-ME-to-a-random-string-at-least-32-chars", true},
		{"your-secret-key-at-least-32-characters-long", true},
		{"change-me-to-a-random-string", true},
		{testSecret, false},
		{"this-is-a-secret-that-is-32-chars!!", false},
	}
	for _, tt := range tests {
		if got := IsPlaceholderJWTSecret(tt.secret); got != tt.want {
			t.Errorf("IsPlaceholderJWTSecret(%q) = %v, want %v", tt.secret, got, tt.want)
		}
	}
}

func TestIsPlaceholderPassword(t *testing.T) {
	for _, pw := range []string{"changeme", "CHANGE_ME", "change-me", "ChangeMe", " changeme "} {
		if !IsPlaceholderPassword(pw) {
			t.Errorf("IsPlaceholderPassword(%q) = false, want true", pw)
		}
	}
	for _, pw := range []string{"", "correct horse battery staple", "changeme-not"} {
		if IsPlaceholderPassword(pw) {
			t.Errorf("IsPlaceholderPassword(%q) = true, want false", pw)
		}
	}
	for _, pw := range PlaceholderPasswords() {
		if !IsPlaceholderPassword(pw) {
			t.Errorf("PlaceholderPasswords() entry %q is not recognised by IsPlaceholderPassword", pw)
		}
	}
}

func TestLoad_AuthDefault(t *testing.T) {
	const instances = `
instances:
  - id: "db"
    dsn: "postgres://user:pass@localhost/postgres"
`
	const storage = `
storage:
  dsn: "postgres://user:pass@localhost/pgpulse"
`
	tests := []struct {
		name        string
		yaml        string
		opts        LoadOptions
		wantEnabled bool
		wantErr     string
	}{
		{
			name:        "no storage, no auth block: auth off",
			yaml:        instances,
			wantEnabled: false,
		},
		{
			name:    "storage, no auth block: auth on, secret required",
			yaml:    storage + instances,
			wantErr: "auth.jwt_secret is not set",
		},
		{
			name:        "storage, secret only: auth on",
			yaml:        storage + "auth:\n  jwt_secret: \"" + testSecret + "\"\n" + instances,
			wantEnabled: true,
		},
		{
			name:        "storage, explicitly disabled: auth off",
			yaml:        storage + "auth:\n  enabled: false\n" + instances,
			wantEnabled: false,
		},
		{
			name:        "storage, no auth block, --no-auth: auth off",
			yaml:        storage + instances,
			opts:        LoadOptions{DisableAuth: true},
			wantEnabled: false,
		},
		{
			name:        "explicitly enabled, --no-auth: auth off",
			yaml:        storage + "auth:\n  enabled: true\n  jwt_secret: \"" + testSecret + "\"\n" + instances,
			opts:        LoadOptions{DisableAuth: true},
			wantEnabled: false,
		},
		{
			name:    "example jwt secret rejected",
			yaml:    storage + "auth:\n  enabled: true\n  jwt_secret: \"change-me-to-at-least-32-characters-long\"\n" + instances,
			wantErr: "auth.jwt_secret is the published example value",
		},
		{
			name: "example refresh secret rejected",
			yaml: storage + "auth:\n  jwt_secret: \"" + testSecret +
				"\"\n  refresh_secret: \"change-me-to-at-least-32-characters-long\"\n" + instances,
			wantErr: "auth.refresh_secret is the published example value",
		},
		{
			name: "refresh secret equal to jwt secret rejected",
			yaml: storage + "auth:\n  jwt_secret: \"" + testSecret +
				"\"\n  refresh_secret: \"" + testSecret + "\"\n" + instances,
			wantErr: "auth.refresh_secret must differ from auth.jwt_secret",
		},
		{
			name: "short refresh secret rejected",
			yaml: storage + "auth:\n  jwt_secret: \"" + testSecret +
				"\"\n  refresh_secret: \"too-short\"\n" + instances,
			wantErr: "auth.refresh_secret must be at least 32 characters",
		},
		{
			name: "distinct refresh secret accepted",
			yaml: storage + "auth:\n  jwt_secret: \"" + testSecret +
				"\"\n  refresh_secret: \"another-secret-of-at-least-32-characters\"\n" + instances,
			wantEnabled: true,
		},
		{
			name: "changeme admin password rejected",
			yaml: storage + "auth:\n  jwt_secret: \"" + testSecret +
				"\"\n  initial_admin:\n    username: admin\n    password: changeme\n" + instances,
			wantErr: "auth.initial_admin.password is the published example value",
		},
		{
			name: "CHANGE_ME admin password rejected",
			yaml: storage + "auth:\n  jwt_secret: \"" + testSecret +
				"\"\n  initial_admin:\n    username: admin\n    password: CHANGE_ME\n" + instances,
			wantErr: "auth.initial_admin.password is the published example value",
		},
		{
			name: "real admin password accepted",
			yaml: storage + "auth:\n  jwt_secret: \"" + testSecret +
				"\"\n  initial_admin:\n    username: admin\n    password: \"correct horse battery staple\"\n" + instances,
			wantEnabled: true,
		},
		{
			name: "placeholders ignored when auth is explicitly off",
			yaml: storage + "auth:\n  enabled: false\n  jwt_secret: \"change-me-to-at-least-32-characters-long\"\n" +
				"  initial_admin:\n    username: admin\n    password: changeme\n" + instances,
			wantEnabled: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := LoadWithOptions(writeTempYAML(t, tt.yaml), tt.opts)
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("LoadWithOptions() error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("LoadWithOptions() error = %v", err)
			}
			if cfg.Auth.Enabled != tt.wantEnabled {
				t.Errorf("Auth.Enabled = %v, want %v", cfg.Auth.Enabled, tt.wantEnabled)
			}
		})
	}
}

// The shipped example configs must fail closed: they may not start until the
// operator has supplied real secrets.
func TestLoad_ShippedExamplesNeedSecrets(t *testing.T) {
	for _, path := range []string{"../../pgpulse.yml", "../../configs/pgpulse.example.yml"} {
		_, err := Load(path)
		if err == nil || !strings.Contains(err.Error(), "auth.jwt_secret is not set") {
			t.Errorf("Load(%s) error = %v, want the missing jwt_secret error", path, err)
		}
	}
}

func TestLoad_TrustedProxiesAndLoginRateLimit(t *testing.T) {
	const base = `
storage:
  dsn: "postgres://user:pass@localhost/pgpulse"
instances:
  - id: "db"
    dsn: "postgres://user:pass@localhost/postgres"
`
	auth := "auth:\n  jwt_secret: \"" + testSecret + "\"\n"
	tests := []struct {
		name    string
		yaml    string
		wantErr string
		check   func(t *testing.T, cfg Config)
	}{
		{
			name: "defaults",
			yaml: base + auth,
			check: func(t *testing.T, cfg Config) {
				if len(cfg.Server.TrustedProxies) != 0 {
					t.Errorf("TrustedProxies = %v, want none by default", cfg.Server.TrustedProxies)
				}
				rl := cfg.Auth.LoginRateLimit
				if rl.PerIP != 10 || rl.PerUsername != 50 || rl.Window != 15*time.Minute {
					t.Errorf("LoginRateLimit = %+v, want 10 / 50 / 15m", rl)
				}
			},
		},
		{
			name: "explicit values",
			yaml: base + "server:\n  trusted_proxies: [\"127.0.0.1\", \"10.0.0.0/24\", \"fd00::/8\"]\n" +
				auth + "  login_rate_limit:\n    per_ip: 5\n    per_username: -1\n    window: 1m\n",
			check: func(t *testing.T, cfg Config) {
				if len(cfg.Server.TrustedProxies) != 3 {
					t.Errorf("TrustedProxies = %v, want 3 entries", cfg.Server.TrustedProxies)
				}
				rl := cfg.Auth.LoginRateLimit
				if rl.PerIP != 5 || rl.PerUsername != -1 || rl.Window != time.Minute {
					t.Errorf("LoginRateLimit = %+v, want 5 / -1 / 1m", rl)
				}
			},
		},
		{
			name:    "hostname is not a proxy address",
			yaml:    base + "server:\n  trusted_proxies: [\"proxy.internal\"]\n" + auth,
			wantErr: "server.trusted_proxies",
		},
		{
			name:    "bad CIDR",
			yaml:    base + "server:\n  trusted_proxies: [\"10.0.0.0/40\"]\n" + auth,
			wantErr: "not a valid CIDR range",
		},
		{
			name:    "trust-everything v4 range refused",
			yaml:    base + "server:\n  trusted_proxies: [\"0.0.0.0/0\"]\n" + auth,
			wantErr: "trusts every address",
		},
		{
			name:    "trust-everything v6 range refused",
			yaml:    base + "server:\n  trusted_proxies: [\"::/0\"]\n" + auth,
			wantErr: "trusts every address",
		},
		{
			name:    "negative per_ip",
			yaml:    base + auth + "  login_rate_limit:\n    per_ip: -1\n",
			wantErr: "auth.login_rate_limit.per_ip",
		},
		{
			name:    "per_username below -1",
			yaml:    base + auth + "  login_rate_limit:\n    per_username: -2\n",
			wantErr: "auth.login_rate_limit.per_username",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg, err := Load(writeTempYAML(t, tt.yaml))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Load() error = %v, want it to contain %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() error = %v", err)
			}
			tt.check(t, cfg)
		})
	}
}

func TestCheckTransport(t *testing.T) {
	tests := []struct {
		name          string
		listen        string
		tls           bool
		allowInsecure bool
		wantErr       bool
	}{
		{name: "loopback plain HTTP", listen: "127.0.0.1:8989"},
		{name: "ipv6 loopback plain HTTP", listen: "[::1]:8989"},
		{name: "localhost plain HTTP", listen: "localhost:8989"},
		{name: "all interfaces plain HTTP refused", listen: ":8080", wantErr: true},
		{name: "0.0.0.0 plain HTTP refused", listen: "0.0.0.0:8080", wantErr: true},
		{name: "LAN address plain HTTP refused", listen: "192.168.1.10:8080", wantErr: true},
		{name: "hostname plain HTTP refused", listen: "db-monitor:8080", wantErr: true},
		{name: "malformed refused", listen: "8080", wantErr: true},
		{name: "all interfaces with TLS", listen: ":8443", tls: true},
		{name: "LAN address with TLS", listen: "192.168.1.10:8443", tls: true},
		{name: "all interfaces with override", listen: ":8080", allowInsecure: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := CheckTransport(tt.listen, tt.tls, tt.allowInsecure)
			if (err != nil) != tt.wantErr {
				t.Fatalf("CheckTransport() error = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr && tt.listen != "8080" && !strings.Contains(err.Error(), "allow_insecure_http") {
				t.Errorf("error should name the override, got: %v", err)
			}
		})
	}
}
