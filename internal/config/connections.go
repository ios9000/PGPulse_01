package config

import (
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"slices"
	"strings"

	"github.com/ios9000/PGPulse_01/internal/connprofile"
)

// validateConnections checks connection_profiles and every reference to one.
// The files behind the profiles are read later, by connprofile.Open.
func validateConnections(cfg *Config) error {
	if err := connprofile.ValidateAll(cfg.ConnectionProfiles); err != nil {
		return err
	}
	profiles := make(map[string]connprofile.Profile, len(cfg.ConnectionProfiles))
	for _, p := range cfg.ConnectionProfiles {
		profiles[p.Name] = p
	}
	for _, inst := range cfg.Instances {
		if err := validateInstanceConnections(inst, profiles); err != nil {
			return fmt.Errorf("instance %q: %w", inst.ID, err)
		}
	}
	return nil
}

func validateInstanceConnections(inst InstanceConfig, profiles map[string]connprofile.Profile) error {
	if err := validateEndpoints("agent_url", single(inst.AgentURL), "agent_profile", inst.AgentProfile, profiles); err != nil {
		return err
	}
	if profiles[inst.AgentProfile].Username != "" {
		return fmt.Errorf("agent_profile %q has a username, which only etcd uses; use a profile without it", inst.AgentProfile)
	}

	if err := validateEndpoints("patroni_url", single(inst.PatroniURL), "patroni_profile", inst.PatroniProfile, profiles); err != nil {
		return err
	}
	if inst.PatroniProfile != "" {
		if inst.PatroniConfig != "" || inst.PatroniCtlPath != "" {
			return errors.New("patroni_profile cannot be combined with patroni_config or patroni_ctl_path: " +
				"falling back to patronictl would hide a failed TLS connection")
		}
		if profiles[inst.PatroniProfile].Username != "" {
			return fmt.Errorf("patroni_profile %q has a username, which only etcd uses: PGPulse only reads from Patroni "+
				"and needs no password; use a profile without it", inst.PatroniProfile)
		}
		if profiles[inst.PatroniProfile].TokenFile != "" {
			return fmt.Errorf("patroni_profile %q has a token_file, which only the agent uses; use a profile without it", inst.PatroniProfile)
		}
	}

	if err := validateEndpoints("etcd_endpoints", inst.ETCDEndpoints, "etcd_profile", inst.ETCDProfile, profiles); err != nil {
		return err
	}
	if inst.ETCDProfile != "" && inst.ETCDCtlPath != "" {
		return errors.New("etcd_profile cannot be combined with etcd_ctl_path: " +
			"falling back to etcdctl would hide a failed TLS connection")
	}
	if profiles[inst.ETCDProfile].TokenFile != "" {
		return fmt.Errorf("etcd_profile %q has a token_file, which only the agent uses; use a profile without it", inst.ETCDProfile)
	}
	return nil
}

// single returns the address as a list, empty when it is not set.
func single(url string) []string {
	if url == "" {
		return nil
	}
	return []string{url}
}

// validateEndpoints checks the addresses of one setting and the profile they
// are used with.
func validateEndpoints(urlKey string, urls []string, profileKey, profile string, profiles map[string]connprofile.Profile) error {
	// Addresses are logged when a connection fails, so they must not carry a
	// password. "@" is what introduces one, also in an address that is written
	// without a scheme or cannot be parsed.
	for _, rawURL := range urls {
		if strings.Contains(rawURL, "@") {
			return fmt.Errorf("%s must not contain a user name or password", urlKey)
		}
	}
	if profile == "" {
		return nil
	}
	if _, ok := profiles[profile]; !ok {
		return fmt.Errorf("%s %q is not declared in connection_profiles", profileKey, profile)
	}
	if len(urls) == 0 {
		return fmt.Errorf("%s is set but %s is not", profileKey, urlKey)
	}
	for _, rawURL := range urls {
		if u, err := url.Parse(rawURL); err != nil || u.Scheme != "https" || u.Host == "" {
			return fmt.Errorf("%s must start with https:// because %s is set", urlKey, profileKey)
		}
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
		if isRemotePlainHTTP(inst.AgentURL) {
			found = append(found, inst.ID+": agent_url")
		}
		if isRemotePlainHTTP(inst.PatroniURL) {
			found = append(found, inst.ID+": patroni_url")
		}
		if slices.ContainsFunc(inst.ETCDEndpoints, isRemotePlainHTTP) {
			found = append(found, inst.ID+": etcd_endpoints")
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
	return err == nil && u.Scheme == "http" && u.Host != "" && !IsLoopbackHost(u.Hostname())
}
