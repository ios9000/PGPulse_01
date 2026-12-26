package etcd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// The cluster used throughout: two Patroni/PostgreSQL nodes with an etcd member
// each, and a third member for the quorum.
const (
	id1 = 0x8e9e05c52164694d // etcd1
	id2 = 0x91bc3c398fb3c146 // etcd2
	id3 = 0xfd422379fda50e48 // etcd3
)

const threeMembers = `[
	{"ID":"10276657743932975437","name":"etcd1","peerURLs":["https://10.0.0.11:2380"],
	 "clientURLs":["https://10.0.0.11:2379","https://pg-node1.internal:2379"]},
	{"ID":"10501334649042878790","name":"etcd2","peerURLs":["https://10.0.0.12:2380"],"clientURLs":["https://10.0.0.12:2379"]},
	{"ID":"18249187646912138824","name":"etcd3","peerURLs":["https://10.0.0.13:2380"],"clientURLs":["https://10.0.0.13:2379"]}]`

// fakeMember answers like one etcd member does through its v3 JSON gateway.
type fakeMember struct {
	id, term, leader uint64
	members          string // JSON array; empty: threeMembers

	user, password string // set: authentication is on
	statusForRoot  bool   // the status call is for root only (etcd 3.4.45)
	statusRefusal  string // answer the status call with 400 and this text
	metrics        string // body of /metrics; empty: 404
	oldRevision    bool   // refuse the next token as older than the last user change
	override       http.HandlerFunc

	mu     sync.Mutex
	tokens int      // tokens issued; only the newest is valid
	calls  []string // paths in order
	srv    *httptest.Server
}

func (m *fakeMember) start(t *testing.T) *fakeMember {
	t.Helper()
	m.srv = httptest.NewServer(m)
	t.Cleanup(m.srv.Close)
	return m
}

func (m *fakeMember) called(path string) (n int) {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, c := range m.calls {
		if c == path {
			n++
		}
	}
	return n
}

// restart drops the tokens the member knows.
func (m *fakeMember) restart() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tokens++
}

func (m *fakeMember) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.calls = append(m.calls, r.URL.Path)
	if m.override != nil {
		m.override(w, r)
		return
	}
	refuse := func(status int, msg string) {
		w.WriteHeader(status)
		_, _ = fmt.Fprintf(w, `{"error":%q,"message":%q,"code":0}`, msg, msg)
	}
	if strings.HasPrefix(r.URL.Path, "/v3/") && r.Method != http.MethodPost {
		refuse(http.StatusNotImplemented, "Method Not Allowed")
		return
	}
	header := fmt.Sprintf(`"header":{"cluster_id":"14841639068965178418","member_id":"%d","raft_term":"%d"}`, m.id, m.term)

	switch r.URL.Path {
	case pathAuthenticate:
		var req struct{ Name, Password string }
		_ = json.NewDecoder(r.Body).Decode(&req)
		switch {
		case m.user == "":
			refuse(http.StatusBadRequest, "etcdserver: authentication is not enabled")
		case req.Name != m.user || req.Password != m.password:
			refuse(http.StatusBadRequest, "etcdserver: authentication failed, invalid user ID or password")
		default:
			m.tokens++
			_, _ = fmt.Fprintf(w, `{%s,"token":"token.%d"}`, header, m.tokens)
		}
		return
	case "/metrics":
		if m.metrics == "" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(m.metrics))
		return
	case "/health":
		_, _ = w.Write([]byte(healthOK))
		return
	}

	if m.user != "" {
		if r.Header.Get("Authorization") != "token."+strconv.Itoa(m.tokens) {
			refuse(http.StatusUnauthorized, "etcdserver: invalid auth token")
			return
		}
		if m.oldRevision {
			m.oldRevision = false
			refuse(http.StatusBadRequest, "etcdserver: revision of auth store is old")
			return
		}
	}
	switch r.URL.Path {
	case pathMemberList:
		members := m.members
		if members == "" {
			members = threeMembers
		}
		_, _ = fmt.Fprintf(w, `{%s,"members":%s}`, header, members)
	case pathStatus:
		if m.statusForRoot {
			refuse(http.StatusForbidden, "etcdserver: permission denied")
			return
		}
		if m.statusRefusal != "" {
			refuse(http.StatusBadRequest, m.statusRefusal)
			return
		}
		leader := ""
		if m.leader != 0 { // the gateway leaves out zero values
			leader = fmt.Sprintf(`"leader":"%d",`, m.leader)
		}
		_, _ = fmt.Fprintf(w, `{%s,"version":"3.5.37","dbSize":"20480",%s"raftTerm":"%d"}`, header, leader, m.term)
	default:
		http.NotFound(w, r)
	}
}

func leaders(ms []ETCDMember) []string {
	names := []string{}
	for _, m := range ms {
		if m.IsLeader {
			names = append(names, m.Name)
		}
	}
	return names
}

func provider(login Login, endpoints ...string) *HTTPProvider {
	return NewProvider(ETCDConfig{Endpoints: endpoints, Login: login}).(*HTTPProvider)
}

func signInAs(user, password string) Login {
	return func() (string, string) { return user, password }
}

func TestHTTPProvider_GetMembers(t *testing.T) {
	m := (&fakeMember{id: id1, term: 7, leader: id2}).start(t)
	got, err := provider(nil, m.srv.URL+"/").GetMembers(context.Background())
	if err != nil {
		t.Fatalf("GetMembers: %v", err)
	}
	want := []ETCDMember{
		{ID: "8e9e05c52164694d", Name: "etcd1", PeerURL: "https://10.0.0.11:2380", ClientURL: "https://10.0.0.11:2379", Status: "running", DBSize: 20480},
		{ID: "91bc3c398fb3c146", Name: "etcd2", PeerURL: "https://10.0.0.12:2380", ClientURL: "https://10.0.0.12:2379", Status: "running", IsLeader: true},
		{ID: "fd422379fda50e48", Name: "etcd3", PeerURL: "https://10.0.0.13:2380", ClientURL: "https://10.0.0.13:2379", Status: "running"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("members = %+v\nwant      %+v", got, want)
	}
	if n := m.called(pathAuthenticate); n != 0 {
		t.Errorf("signed in %d times without a login", n)
	}
}

func TestHTTPProvider_GetMembers_Leader(t *testing.T) {
	const metricsLeader = "# TYPE etcd_server_is_leader gauge\netcd_server_has_leader 1\netcd_server_is_leader 1\n"
	const metricsFollower = "etcd_server_has_leader 1\netcd_server_is_leader 0\n"
	const metricsNoLeader = "etcd_server_has_leader 0\netcd_server_is_leader 0\n"

	tests := []struct {
		name    string
		members []*fakeMember
		dead    int // unreachable endpoints put in front
		want    []string
		unknown bool
	}{
		{name: "every endpoint agrees", want: []string{"etcd3"}, members: []*fakeMember{
			{id: id1, term: 7, leader: id3}, {id: id2, term: 7, leader: id3}, {id: id3, term: 7, leader: id3}}},
		{name: "first endpoint down", dead: 1, want: []string{"etcd3"}, members: []*fakeMember{
			{id: id2, term: 7, leader: id3}, {id: id3, term: 7, leader: id3}}},
		{name: "a member cut off still names the old leader", want: []string{"etcd2"}, members: []*fakeMember{
			{id: id1, term: 7, leader: id1}, {id: id2, term: 8, leader: id2}, {id: id3, term: 8, leader: id2}}},
		{name: "a member cut off has no leader and a newer term", want: []string{"etcd2"}, members: []*fakeMember{
			{id: id1, term: 40}, {id: id2, term: 8, leader: id2}, {id: id3, term: 8, leader: id2}}},
		{name: "quorum lost", want: []string{}, dead: 2, members: []*fakeMember{{id: id1, term: 9}}},

		{name: "status for root only, leader found on /metrics", want: []string{"etcd2"}, members: []*fakeMember{
			{id: id1, term: 7, statusForRoot: true, metrics: metricsFollower},
			{id: id2, term: 7, statusForRoot: true, metrics: metricsLeader}}},
		{name: "status for root only, no leader", want: []string{}, members: []*fakeMember{
			{id: id1, term: 7, statusForRoot: true, metrics: metricsNoLeader}}},
		{name: "status for root only, leader not among the endpoints", want: []string{}, unknown: true, members: []*fakeMember{
			{id: id1, term: 7, statusForRoot: true, metrics: metricsFollower}}},
		{name: "sign-in needed for status, leader found on /metrics", want: []string{"etcd1"}, members: []*fakeMember{
			{id: id1, term: 7, statusRefusal: "etcdserver: user name is empty", metrics: metricsLeader}}},
		{name: "status for root only, no metrics", want: []string{}, unknown: true, members: []*fakeMember{
			{id: id1, term: 7, statusForRoot: true}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var eps []string
			for range tt.dead {
				eps = append(eps, deadURL(t))
			}
			for _, m := range tt.members {
				eps = append(eps, m.start(t).srv.URL)
			}
			ms, err := provider(nil, eps...).GetMembers(context.Background())
			if errors.Is(err, ErrLeaderUnknown) != tt.unknown || (err != nil && !tt.unknown) {
				t.Fatalf("err = %v, want ErrLeaderUnknown: %v", err, tt.unknown)
			}
			if len(ms) != 3 {
				t.Errorf("members = %d, want 3", len(ms))
			}
			if got := leaders(ms); !slices.Equal(got, tt.want) {
				t.Errorf("leaders = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestHTTPProvider_GetMembers_UnstartedMember(t *testing.T) {
	// Added with `member add` and never started: no name and no client URL.
	// It still counts toward the quorum.
	m := (&fakeMember{id: id1, term: 7, leader: id1, members: `[
		{"ID":"10276657743932975437","name":"etcd1","peerURLs":["https://10.0.0.11:2380"],"clientURLs":["https://10.0.0.11:2379"]},
		{"ID":"6492732653356758995","peerURLs":["https://10.0.0.14:2380"],"isLearner":true}]`}).start(t)
	ms, err := provider(nil, m.srv.URL).GetMembers(context.Background())
	if err != nil || len(ms) != 2 {
		t.Fatalf("members = %+v, %v", ms, err)
	}
	want := ETCDMember{ID: "5a1ad1f2c0e8b7d3", PeerURL: "https://10.0.0.14:2380", Status: "running"}
	if ms[1] != want {
		t.Errorf("unstarted member = %+v, want %+v", ms[1], want)
	}
}

func TestHTTPProvider_SignIn(t *testing.T) {
	m := (&fakeMember{id: id1, term: 7, leader: id1, user: "pgpulse", password: "one"}).start(t)
	password := "one"
	p := provider(func() (string, string) { return "pgpulse", password }, m.srv.URL)
	poll := func(step string, wantSignIns int) {
		t.Helper()
		ms, err := p.GetMembers(context.Background())
		if err != nil || !slices.Equal(leaders(ms), []string{"etcd1"}) {
			t.Fatalf("%s: members = %+v, err = %v", step, ms, err)
		}
		if n := m.called(pathAuthenticate); n != wantSignIns {
			t.Errorf("%s: signed in %d times in total, want %d", step, n, wantSignIns)
		}
	}

	poll("first poll", 1)
	poll("the token is kept", 1)
	m.restart()
	poll("after a restart of the member", 2)
	m.oldRevision = true
	poll("after a change of users or roles", 3)

	m.password = "two"
	m.restart() // etcd drops a user's tokens when the password changes
	if _, err := p.GetMembers(context.Background()); err == nil || !strings.Contains(err.Error(), "invalid user ID or password") {
		t.Fatalf("with the old password: err = %v", err)
	}
	password = "two"
	poll("with the new password", 5)
}

func TestHTTPProvider_SignIn_Errors(t *testing.T) {
	secret := "s3cret-password"
	tests := []struct {
		name   string
		member *fakeMember
		want   string
	}{
		{"wrong password", &fakeMember{user: "pgpulse", password: "other"}, `sign in as "pgpulse"`},
		{"authentication is off in etcd", &fakeMember{}, "authentication is not enabled"},
		{"no token in the answer", &fakeMember{override: func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{}`))
		}}, "sent no token"},
		{"token never accepted", &fakeMember{override: func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == pathAuthenticate {
				_, _ = w.Write([]byte(`{"token":"t"}`))
				return
			}
			w.WriteHeader(http.StatusUnauthorized)
		}}, "status 401"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := tt.member.start(t)
			_, err := provider(signInAs("pgpulse", secret), m.srv.URL).GetMembers(context.Background())
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want one containing %q", err, tt.want)
			}
			if strings.Contains(err.Error(), secret) {
				t.Errorf("the error contains the password: %v", err)
			}
			if n := m.called(pathAuthenticate); n > 2 {
				t.Errorf("signed in %d times in one poll", n)
			}
		})
	}

	t.Run("authentication is on and no login is configured", func(t *testing.T) {
		m := (&fakeMember{user: "pgpulse", password: secret}).start(t)
		_, err := provider(nil, m.srv.URL).GetMembers(context.Background())
		if !errors.Is(err, ErrETCDUnavailable) || !strings.Contains(err.Error(), "invalid auth token") {
			t.Errorf("err = %v", err)
		}
		if m.called(pathAuthenticate) != 0 {
			t.Error("tried to sign in")
		}
	})
}

func TestHTTPProvider_GetMembers_Errors(t *testing.T) {
	answer := func(status int, body string) string {
		return (&fakeMember{override: func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(body))
		}}).start(t).srv.URL
	}
	noGateway := answer(http.StatusNotFound, "404 page not found")
	broken := answer(http.StatusServiceUnavailable, "")
	malformed := answer(http.StatusOK, `{"members":"nope"}`)
	commonName := answer(http.StatusBadRequest, "CommonName of client sending a request against gateway will be ignored and not used as expected\n")
	long := answer(http.StatusBadRequest, `{"message":"`+strings.Repeat("x", 5000)+`"}`)

	tests := []struct {
		name      string
		endpoints []string
		wantIs    error
		wantMsg   []string
	}{
		{"no endpoints", nil, ErrETCDUnavailable, []string{"no endpoints configured"}},
		{"all unreachable", []string{deadURL(t), deadURL(t)}, ErrETCDUnavailable, nil},
		{"no v3 gateway", []string{noGateway}, ErrETCDUnavailable, []string{"status 404", "etcd 3.4 or newer"}},
		{"server error", []string{broken}, ErrETCDUnavailable, []string{"status 503"}},
		{"certificate with a common name", []string{commonName}, ErrETCDUnavailable, []string{"status 400: CommonName of client"}},
		{"malformed body", []string{malformed}, nil, []string{"parse response"}},
		{"every endpoint is named", []string{broken, noGateway}, ErrETCDUnavailable, []string{broken, noGateway}},
		{"long explanation", []string{long}, ErrETCDUnavailable, []string{"status 400: xxx"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// NewProvider gives no HTTPProvider without endpoints.
			ms, err := NewHTTPProvider(tt.endpoints).GetMembers(context.Background())
			if err == nil {
				t.Fatalf("expected error, got members %+v", ms)
			}
			if tt.wantIs != nil && !errors.Is(err, tt.wantIs) {
				t.Errorf("err = %v, want errors.Is %v", err, tt.wantIs)
			}
			for _, msg := range tt.wantMsg {
				if !strings.Contains(err.Error(), msg) {
					t.Errorf("err = %q, want substring %q", err, msg)
				}
			}
			if errors.Is(err, ErrETCDNotConfigured) || errors.Is(err, ErrLeaderUnknown) {
				t.Errorf("err = %v is of the wrong kind", err)
			}
			if len(err.Error()) > 1000 {
				t.Errorf("error of %d bytes", len(err.Error()))
			}
		})
	}
}
