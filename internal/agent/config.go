package agent

import (
	"errors"
	"fmt"
	"net"
	"strings"

	"github.com/knadh/koanf/parsers/yaml"
	"github.com/knadh/koanf/providers/file"
	"github.com/knadh/koanf/v2"

	"github.com/ios9000/PGPulse_01/internal/config"
)

// DefaultListenAddr is used when agent.listen_addr is not set. It is reachable
// from the agent's own host only.
const DefaultListenAddr = "127.0.0.1:9187"

// Config is the agent section of the agent's YAML file.
type Config struct {
	ListenAddr  string   `koanf:"listen_addr"`
	MountPoints []string `koanf:"mount_points"`

	// TLSCert and TLSKey turn HTTPS on.
	TLSCert string `koanf:"tls_cert"`
	TLSKey  string `koanf:"tls_key"`

	// ClientCAFile makes a client certificate from this CA mandatory.
	// AllowedClients lists the DNS names of which it must carry one: the CA
	// usually signs the certificates of other hosts too.
	ClientCAFile   string   `koanf:"client_ca_file"`
	AllowedClients []string `koanf:"allowed_clients"`

	// TokenFile makes a bearer token mandatory. It holds one token, or two
	// while one is being replaced. With ClientCAFile set as well, a caller
	// needs both.
	TokenFile string `koanf:"token_file"`

	// AllowInsecureHTTP accepts a network address without TLS or without
	// client authentication.
	AllowInsecureHTTP bool `koanf:"allow_insecure_http"`

	PatroniURL     string   `koanf:"patroni_url"`
	PatroniConfig  string   `koanf:"patroni_config"`
	PatroniCtlPath string   `koanf:"patroni_ctl_path"`
	ETCDEndpoints  []string `koanf:"etcd_endpoints"`
	ETCDCtlPath    string   `koanf:"etcd_ctl_path"`
}

// LoadConfig reads and checks the agent's YAML file. A file that is missing or
// not valid is an error: running with defaults instead would hide that the
// settings meant to protect the agent are not in effect.
func LoadConfig(path string) (Config, error) {
	k := koanf.New(".")
	if err := k.Load(file.Provider(path), yaml.Parser()); err != nil {
		return Config{}, fmt.Errorf("read config file %s: %w", path, err)
	}
	var cfg struct {
		Agent Config `koanf:"agent"`
	}
	if err := k.Unmarshal("", &cfg); err != nil {
		return Config{}, fmt.Errorf("config file %s: %w", path, err)
	}
	if cfg.Agent.ListenAddr == "" {
		cfg.Agent.ListenAddr = DefaultListenAddr
	}
	if err := cfg.Agent.Validate(); err != nil {
		return Config{}, fmt.Errorf("config file %s: %w", path, err)
	}
	return cfg.Agent, nil
}

// Validate checks that the settings fit together and that an agent others can
// reach over the network is protected. It does not touch any file.
func (c Config) Validate() error {
	host, _, err := net.SplitHostPort(c.ListenAddr)
	if err != nil {
		return fmt.Errorf("agent.listen_addr %q is not a valid host:port address: %w", c.ListenAddr, err)
	}
	if (c.TLSCert == "") != (c.TLSKey == "") {
		return errors.New("agent.tls_cert and agent.tls_key must be set together")
	}
	if c.ClientCAFile != "" && c.TLSCert == "" {
		return errors.New("agent.client_ca_file needs agent.tls_cert and agent.tls_key: client certificates exist in TLS only")
	}
	if c.ClientCAFile != "" && len(c.AllowedClients) == 0 {
		return errors.New("agent.client_ca_file is set and agent.allowed_clients is empty: every certificate from that CA, " +
			"such as those of other database hosts, could read this agent; list the DNS name in PGPulse's client certificate")
	}
	if c.ClientCAFile == "" && len(c.AllowedClients) > 0 {
		return errors.New("agent.allowed_clients needs agent.client_ca_file")
	}
	for _, name := range c.AllowedClients {
		if name == "" || strings.ContainsAny(name, " \t*") {
			return fmt.Errorf("agent.allowed_clients: %q is not a DNS name; wildcards are not supported", name)
		}
	}

	if (host != "" && config.IsLoopbackHost(host)) || c.AllowInsecureHTTP || (c.TLSCert != "" && c.authenticates()) {
		return nil
	}
	return fmt.Errorf("refusing to listen on %q without TLS and client authentication: anyone who can reach the address "+
		"could read this host's metrics; set agent.tls_cert and agent.tls_key, and agent.client_ca_file with "+
		"agent.allowed_clients or agent.token_file; or listen on 127.0.0.1; or accept the risk with "+
		"agent.allow_insecure_http: true", c.ListenAddr)
}

// authenticates reports whether callers have to prove who they are.
func (c Config) authenticates() bool { return c.ClientCAFile != "" || c.TokenFile != "" }
