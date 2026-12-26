package config

import (
	"fmt"
	"log/slog"
	"net/url"

	"github.com/ios9000/PGPulse_01/internal/connprofile"
)

// validateConnections checks connection_profiles and every reference to one.
// The files behind the profiles are read later, by connprofile.Open.
func validateConnections(cfg *Config) error {
	if err := connprofile.ValidateAll(cfg.ConnectionProfiles); err != nil {
		return err
	}
	declared := make(map[string]bool, len(cfg.ConnectionProfiles))
	for _, p := range cfg.ConnectionProfiles {
		declared[p.Name] = true
	}

	for _, inst := range cfg.Instances {
		if err := validateEndpoint("patroni_url", inst.PatroniURL, "patroni_profile", inst.PatroniProfile, declared); err != nil {
			return fmt.Errorf("instance %q: %w", inst.ID, err)
		}
		if inst.PatroniProfile != "" && (inst.PatroniConfig != "" || inst.PatroniCtlPath != "") {
			return fmt.Errorf("instance %q: patroni_profile cannot be combined with patroni_config or patroni_ctl_path: "+
				"falling back to patronictl would hide a failed TLS connection", inst.ID)
		}
	}
	return nil
}

// validateEndpoint checks one address and the profile it is used with.
func validateEndpoint(urlKey, rawURL, profileKey, profile string, declared map[string]bool) error {
	// The address is logged when a connection fails, so it must not carry a
	// password. The parse error quotes the address, so it is left out.
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("%s is not a valid address; expected https://host:port", urlKey)
	}
	if u.User != nil {
		return fmt.Errorf("%s must not contain a user name or password", urlKey)
	}
	if profile == "" {
		return nil
	}
	if !declared[profile] {
		return fmt.Errorf("%s %q is not declared in connection_profiles", profileKey, profile)
	}
	if rawURL == "" {
		return fmt.Errorf("%s is set but %s is not", profileKey, urlKey)
	}
	if u.Scheme != "https" || u.Host == "" {
		return fmt.Errorf("%s must start with https:// because %s is set", urlKey, profileKey)
	}
	return nil
}

// WarnPlainHTTPEndpoints logs one WARN line at startup that lists the
// addresses reached over plain HTTP on another host, and reports whether there
// were any. Whoever sits between can read and change what PGPulse receives.
func WarnPlainHTTPEndpoints(logger *slog.Logger, cfg Config) bool {
	var found []string
	for _, inst := range cfg.Instances {
		if inst.Enabled != nil && !*inst.Enabled {
			continue
		}
		if isRemotePlainHTTP(inst.PatroniURL) {
			found = append(found, inst.ID+": patroni_url")
		}
	}
	if len(found) == 0 {
		return false
	}
	logger.Warn("some addresses use plain HTTP to another host: the answers can be read and changed on the way; "+
		"use https:// with a connection profile", "addresses", found)
	return true
}

func isRemotePlainHTTP(rawURL string) bool {
	u, err := url.Parse(rawURL)
	return err == nil && u.Scheme == "http" && u.Host != "" && !isLoopbackHost(u.Hostname())
}
