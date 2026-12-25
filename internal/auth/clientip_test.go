package auth

import (
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestParseTrustedProxies(t *testing.T) {
	tests := []struct {
		name    string
		in      []string
		want    []string
		wantErr bool
	}{
		{name: "empty", in: nil, want: []string{}},
		{name: "single v4", in: []string{"10.0.0.5"}, want: []string{"10.0.0.5/32"}},
		{name: "cidr is masked", in: []string{"10.1.2.3/8"}, want: []string{"10.0.0.0/8"}},
		{name: "v6", in: []string{"::1", "fd00::/8"}, want: []string{"::1/128", "fd00::/8"}},
		{name: "v4-mapped", in: []string{"::ffff:10.0.0.5"}, want: []string{"10.0.0.5/32"}},
		{name: "spaces", in: []string{" 127.0.0.1 "}, want: []string{"127.0.0.1/32"}},
		{name: "hostname", in: []string{"proxy.internal"}, wantErr: true},
		{name: "bad cidr", in: []string{"10.0.0.0/33"}, wantErr: true},
		{name: "empty entry", in: []string{""}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseTrustedProxies(tt.in)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr {
				return
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i].String() != tt.want[i] {
					t.Errorf("prefix %d = %s, want %s", i, got[i], tt.want[i])
				}
			}
		})
	}
}

func TestClientIP(t *testing.T) {
	trusted, err := ParseTrustedProxies([]string{"10.0.0.0/24", "127.0.0.1", "::1"})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name       string
		remoteAddr string
		xff        []string
		xRealIP    string
		trusted    bool
		want       string
	}{
		{name: "no proxies configured: XFF ignored", remoteAddr: "203.0.113.7:4444",
			xff: []string{"1.2.3.4"}, want: "203.0.113.7"},
		{name: "no proxies configured: X-Real-IP ignored", remoteAddr: "203.0.113.7:4444",
			xRealIP: "1.2.3.4", want: "203.0.113.7"},
		{name: "untrusted peer: headers ignored", remoteAddr: "203.0.113.7:4444",
			xff: []string{"1.2.3.4"}, xRealIP: "5.6.7.8", trusted: true, want: "203.0.113.7"},
		{name: "trusted peer: XFF used", remoteAddr: "10.0.0.2:4444",
			xff: []string{"198.51.100.9"}, trusted: true, want: "198.51.100.9"},
		{name: "trusted peer: client-supplied left entries ignored", remoteAddr: "10.0.0.2:4444",
			xff: []string{"1.1.1.1, 2.2.2.2, 198.51.100.9"}, trusted: true, want: "198.51.100.9"},
		{name: "trusted peer: chain of trusted proxies skipped", remoteAddr: "127.0.0.1:4444",
			xff: []string{"6.6.6.6, 198.51.100.9, 10.0.0.3, 10.0.0.2"}, trusted: true, want: "198.51.100.9"},
		{name: "trusted peer: several XFF headers are one list", remoteAddr: "10.0.0.2:4444",
			xff: []string{"6.6.6.6", "198.51.100.9, 10.0.0.3"}, trusted: true, want: "198.51.100.9"},
		{name: "trusted peer: all hops trusted gives leftmost", remoteAddr: "10.0.0.2:4444",
			xff: []string{"10.0.0.9, 10.0.0.3"}, trusted: true, want: "10.0.0.9"},
		{name: "trusted peer: malformed entry stops the walk", remoteAddr: "10.0.0.2:4444",
			xff: []string{"198.51.100.9, garbage, 10.0.0.3"}, trusted: true, want: "10.0.0.3"},
		{name: "trusted peer: malformed only entry gives the peer", remoteAddr: "10.0.0.2:4444",
			xff: []string{"garbage"}, trusted: true, want: "10.0.0.2"},
		{name: "trusted peer: XFF entry with port", remoteAddr: "10.0.0.2:4444",
			xff: []string{"198.51.100.9:55555"}, trusted: true, want: "198.51.100.9"},
		{name: "trusted peer: X-Real-IP without XFF", remoteAddr: "10.0.0.2:4444",
			xRealIP: "198.51.100.9", trusted: true, want: "198.51.100.9"},
		{name: "trusted peer: XFF wins over X-Real-IP", remoteAddr: "10.0.0.2:4444",
			xff: []string{"198.51.100.9"}, xRealIP: "6.6.6.6", trusted: true, want: "198.51.100.9"},
		{name: "trusted peer: no headers", remoteAddr: "10.0.0.2:4444", trusted: true, want: "10.0.0.2"},
		{name: "trusted v6 loopback peer", remoteAddr: "[::1]:4444",
			xff: []string{"2001:db8::1"}, trusted: true, want: "2001:db8::1"},
		{name: "v4-mapped peer is matched as v4", remoteAddr: "[::ffff:10.0.0.2]:4444",
			xff: []string{"198.51.100.9"}, trusted: true, want: "198.51.100.9"},
		{name: "unparsable RemoteAddr: headers ignored", remoteAddr: "@",
			xff: []string{"1.2.3.4"}, trusted: true, want: "@"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", nil)
			r.RemoteAddr = tt.remoteAddr
			for _, v := range tt.xff {
				r.Header.Add("X-Forwarded-For", v)
			}
			if tt.xRealIP != "" {
				r.Header.Set("X-Real-IP", tt.xRealIP)
			}
			var proxies = trusted
			if !tt.trusted {
				proxies = nil
			}
			if got := ClientIP(r, proxies); got != tt.want {
				t.Errorf("ClientIP = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestIPRateKey(t *testing.T) {
	tests := []struct {
		a, b string
		same bool
	}{
		{"192.0.2.1", "192.0.2.1", true},
		{"192.0.2.1", "192.0.2.2", false},
		{"192.0.2.1", "::ffff:192.0.2.1", true},
		{"2001:db8:1:2::1", "2001:db8:1:2:ffff:ffff:ffff:ffff", true},
		{"2001:db8:1:2::1", "2001:db8:1:3::1", false},
		{"not-an-ip", "not-an-ip", true},
	}
	for _, tt := range tests {
		if got := IPRateKey(tt.a) == IPRateKey(tt.b); got != tt.same {
			t.Errorf("IPRateKey(%q) == IPRateKey(%q): got %v, want %v", tt.a, tt.b, got, tt.same)
		}
	}
}
