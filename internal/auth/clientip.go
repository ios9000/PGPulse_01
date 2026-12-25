package auth

import (
	"fmt"
	"net/http"
	"net/netip"
	"strings"
)

// ParseTrustedProxies parses a list of IP addresses and CIDR ranges
// ("10.0.0.5", "10.0.0.0/8", "::1", "fd00::/8") into prefixes. Entries are
// the addresses of reverse proxies whose X-Forwarded-For and X-Real-IP
// headers PGPulse may believe.
func ParseTrustedProxies(entries []string) ([]netip.Prefix, error) {
	prefixes := make([]netip.Prefix, 0, len(entries))
	for _, entry := range entries {
		s := strings.TrimSpace(entry)
		if s == "" {
			return nil, fmt.Errorf("trusted proxy entry is empty")
		}
		if strings.Contains(s, "/") {
			p, err := netip.ParsePrefix(s)
			if err != nil {
				return nil, fmt.Errorf("trusted proxy %q is not a valid CIDR range: %w", entry, err)
			}
			prefixes = append(prefixes, netip.PrefixFrom(p.Addr().Unmap(), p.Bits()).Masked())
			continue
		}
		addr, err := netip.ParseAddr(s)
		if err != nil {
			return nil, fmt.Errorf("trusted proxy %q is not a valid IP address: %w", entry, err)
		}
		addr = addr.Unmap().WithZone("")
		prefixes = append(prefixes, netip.PrefixFrom(addr, addr.BitLen()))
	}
	return prefixes, nil
}

// ClientIP returns the address of the client that sent r.
//
// It is the TCP peer address (r.RemoteAddr) unless that peer is one of the
// trusted proxies. Only then are the forwarding headers read: X-Forwarded-For
// is walked from the right, skipping trusted proxies, and the first address
// that is not a trusted proxy is the client. Entries further left are supplied
// by the client and are never believed. Without X-Forwarded-For, a trusted
// peer's X-Real-IP is used.
func ClientIP(r *http.Request, trusted []netip.Prefix) string {
	peer, ok := parseHostAddr(r.RemoteAddr)
	if !ok {
		// Not an IP peer (for example an in-process transport): there is no
		// proxy to trust, so the headers are ignored.
		return r.RemoteAddr
	}
	if !isTrusted(peer, trusted) {
		return peer.String()
	}

	client := peer
	if xff := strings.Join(r.Header.Values("X-Forwarded-For"), ","); strings.TrimSpace(xff) != "" {
		hops := strings.Split(xff, ",")
		for i := len(hops) - 1; i >= 0; i-- {
			hop, ok := parseHostAddr(hops[i])
			if !ok {
				// A malformed entry ends the chain we can vouch for.
				break
			}
			client = hop
			if !isTrusted(hop, trusted) {
				break
			}
		}
		return client.String()
	}
	if xri, ok := parseHostAddr(r.Header.Get("X-Real-IP")); ok {
		return xri.String()
	}
	return peer.String()
}

// IPRateKey returns the rate-limit key for a client address as returned by
// ClientIP. An IPv4 address is its own key. IPv6 addresses are grouped by /64,
// because one host is routinely given a whole /64 and could otherwise rotate
// through it to get a fresh counter for every attempt.
func IPRateKey(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return "ip:" + ip
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is6() {
		if p, err := addr.Prefix(64); err == nil {
			return "ip:" + p.String()
		}
	}
	return "ip:" + addr.String()
}

// parseHostAddr parses "ip", "ip:port" or "[ipv6]:port".
func parseHostAddr(s string) (netip.Addr, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return netip.Addr{}, false
	}
	if addr, err := netip.ParseAddr(s); err == nil {
		return addr.Unmap().WithZone(""), true
	}
	if ap, err := netip.ParseAddrPort(s); err == nil {
		return ap.Addr().Unmap().WithZone(""), true
	}
	return netip.Addr{}, false
}

func isTrusted(addr netip.Addr, trusted []netip.Prefix) bool {
	for _, p := range trusted {
		if p.Contains(addr) {
			return true
		}
	}
	return false
}
