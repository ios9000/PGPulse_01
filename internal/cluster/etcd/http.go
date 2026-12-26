package etcd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Paths of the etcd v3 JSON gateway (etcd 3.4 and newer).
const (
	pathAuthenticate = "/v3/auth/authenticate"
	pathMemberList   = "/v3/cluster/member/list"
	pathStatus       = "/v3/maintenance/status"
)

// maxResponseBytes bounds what is read from one answer. The largest one is
// etcd's /metrics page, a few hundred kilobytes.
const maxResponseBytes = 8 << 20

// Login returns the user name and password to sign in to etcd with. It is
// called at every sign-in, so a replaced password is picked up.
type Login func() (username, password string)

// HTTPProvider reads cluster information through etcd's v3 JSON gateway.
type HTTPProvider struct {
	endpoints  []string
	httpClient *http.Client
	login      Login // nil when etcd runs without authentication

	mu     sync.Mutex
	tokens map[string]string // auth token by endpoint
}

// NewHTTPProvider creates an HTTPProvider targeting the given ETCD endpoints.
func NewHTTPProvider(endpoints []string) *HTTPProvider {
	return &HTTPProvider{
		endpoints:  endpoints,
		httpClient: &http.Client{Timeout: 5 * time.Second},
		tokens:     make(map[string]string),
	}
}

// etcdHeader is part of every v3 answer. The gateway writes 64-bit integers as
// decimal strings and leaves out fields that are zero.
type etcdHeader struct {
	MemberID uint64 `json:"member_id,string"`
	RaftTerm uint64 `json:"raft_term,string"`
}

type etcdMemberListResponse struct {
	Header  etcdHeader `json:"header"`
	Members []struct {
		ID         uint64   `json:"ID,string"`
		Name       string   `json:"name"`
		PeerURLs   []string `json:"peerURLs"`
		ClientURLs []string `json:"clientURLs"`
	} `json:"members"`
}

type etcdStatusResponse struct {
	Header etcdHeader `json:"header"`
	Leader uint64     `json:"leader,string"`
	DBSize int64      `json:"dbSize,string"`
}

// endpointReport is what one endpoint said about the cluster.
type endpointReport struct {
	members []ETCDMember
	err     error // why members is missing

	memberID    uint64 // the member behind the endpoint
	term        uint64 // raft term the answer belongs to
	leader      uint64 // 0: this member knows of no leader
	leaderErr   error  // why leader is not known
	databaseLen int64
}

// GetMembers returns the members of the cluster and which of them leads. It
// asks every endpoint at the same time: any of them knows all members, but
// during a network partition not all of them know the current leader.
//
// When the members are known and the leader could not be found out, it returns
// the members together with an error that wraps ErrLeaderUnknown.
func (h *HTTPProvider) GetMembers(ctx context.Context) ([]ETCDMember, error) {
	if len(h.endpoints) == 0 {
		return nil, fmt.Errorf("%w: no endpoints configured", ErrETCDUnavailable)
	}

	reports := make([]endpointReport, len(h.endpoints))
	var wg sync.WaitGroup
	for i, ep := range h.endpoints {
		wg.Add(1)
		go func() {
			defer wg.Done()
			reports[i] = h.report(ctx, ep)
		}()
	}
	wg.Wait()

	var (
		members          []ETCDMember
		errs, leaderErrs []error
		leaderKnown      bool
		leader, term     uint64
		dbSize           = make(map[string]int64)
	)
	for _, r := range reports {
		if r.err != nil {
			errs = append(errs, r.err)
			continue
		}
		if members == nil {
			members = r.members
		}
		dbSize[memberID(r.memberID)] = r.databaseLen
		if r.leaderErr != nil {
			leaderErrs = append(leaderErrs, r.leaderErr)
			continue
		}
		leaderKnown = true
		// Members can name different leaders for a moment. The one of the
		// newest term is right.
		if r.leader != 0 && (leader == 0 || r.term > term) {
			leader, term = r.leader, r.term
		}
	}
	if members == nil {
		return nil, errors.Join(errs...)
	}
	for i := range members {
		members[i].IsLeader = leader != 0 && members[i].ID == memberID(leader)
		members[i].DBSize = dbSize[members[i].ID]
	}
	if !leaderKnown {
		return members, fmt.Errorf("%w: %w", ErrLeaderUnknown, errors.Join(leaderErrs...))
	}
	return members, nil
}

// memberID formats an id the way etcdctl does.
func memberID(id uint64) string { return strconv.FormatUint(id, 16) }

// report collects what the member behind one endpoint knows.
func (h *HTTPProvider) report(ctx context.Context, endpoint string) endpointReport {
	var list etcdMemberListResponse
	if err := h.call(ctx, endpoint, pathMemberList, &list); err != nil {
		return endpointReport{err: err}
	}
	r := endpointReport{
		members:  make([]ETCDMember, len(list.Members)),
		memberID: list.Header.MemberID,
		term:     list.Header.RaftTerm,
	}
	for i, m := range list.Members {
		r.members[i] = ETCDMember{ID: memberID(m.ID), Name: m.Name, Status: "running"}
		if len(m.PeerURLs) > 0 {
			r.members[i].PeerURL = m.PeerURLs[0]
		}
		if len(m.ClientURLs) > 0 {
			r.members[i].ClientURL = m.ClientURLs[0]
		}
	}

	var status etcdStatusResponse
	if err := h.call(ctx, endpoint, pathStatus, &status); err != nil {
		// Some releases (3.4.45 for one) allow the status call to root only.
		var metricsErr error
		if r.leader, metricsErr = h.leaderFromMetrics(ctx, endpoint, r.memberID); metricsErr != nil {
			r.leaderErr = errors.Join(err, metricsErr)
		}
		return r
	}
	r.leader, r.term, r.databaseLen = status.Leader, status.Header.RaftTerm, status.DBSize
	return r
}

// leaderFromMetrics finds the leader on etcd's Prometheus page, which needs no
// sign-in. A member says there whether it leads and whether it has a leader,
// but not which other member that is.
func (h *HTTPProvider) leaderFromMetrics(ctx context.Context, endpoint string, self uint64) (uint64, error) {
	body, err := h.do(ctx, http.MethodGet, endpoint, "/metrics", "", nil)
	if err != nil {
		return 0, err
	}
	var isLeader, hasLeader string
	lines := bufio.NewScanner(bytes.NewReader(body))
	lines.Buffer(nil, maxResponseBytes)
	for lines.Scan() {
		if v, ok := strings.CutPrefix(lines.Text(), "etcd_server_is_leader "); ok {
			isLeader = v
		}
		if v, ok := strings.CutPrefix(lines.Text(), "etcd_server_has_leader "); ok {
			hasLeader = v
		}
	}
	switch {
	case isLeader == "1":
		return self, nil
	case hasLeader == "0":
		return 0, nil
	case hasLeader == "1":
		return 0, fmt.Errorf("etcd %s: another member leads, and this one does not say which", endpoint)
	default:
		return 0, fmt.Errorf("etcd %s: /metrics does not say who leads", endpoint)
	}
}

// etcdHealthResponse matches the JSON returned by GET /health.
type etcdHealthResponse struct {
	Health string `json:"health"`
}

// GetEndpointHealth checks the health of each configured endpoint.
// It returns a map of endpoint URL to health status (true = healthy).
func (h *HTTPProvider) GetEndpointHealth(ctx context.Context) (map[string]bool, error) {
	healthy := make([]bool, len(h.endpoints))
	var wg sync.WaitGroup
	for i, ep := range h.endpoints {
		wg.Add(1)
		go func() {
			defer wg.Done()
			healthy[i] = h.checkHealth(ctx, ep)
		}()
	}
	wg.Wait()

	result := make(map[string]bool, len(h.endpoints))
	for i, ep := range h.endpoints {
		result[ep] = healthy[i]
	}
	return result, nil
}

func (h *HTTPProvider) checkHealth(ctx context.Context, endpoint string) bool {
	body, err := h.do(ctx, http.MethodGet, endpoint, "/health", "", nil)
	if err != nil {
		return false
	}

	var resp etcdHealthResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return false
	}

	return resp.Health == "true"
}

// call sends an empty request to a v3 method and decodes the answer. When a
// login is configured it signs in first, and once more if etcd no longer
// accepts the token: tokens end when they expire, when the member restarts
// and when users or roles change.
func (h *HTTPProvider) call(ctx context.Context, endpoint, path string, out any) error {
	token, err := h.token(ctx, endpoint, "")
	if err != nil {
		return err
	}
	body, err := h.do(ctx, http.MethodPost, endpoint, path, token, struct{}{})
	if h.login != nil && tokenRefused(err) {
		if token, err = h.token(ctx, endpoint, token); err != nil {
			return err
		}
		body, err = h.do(ctx, http.MethodPost, endpoint, path, token, struct{}{})
	}
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, out); err != nil {
		return fmt.Errorf("etcd %s%s: parse response: %w", endpoint, path, err)
	}
	return nil
}

// token returns the token to use for the endpoint, signing in when there is
// none or when the known one is the refused one. Without a login it is empty.
func (h *HTTPProvider) token(ctx context.Context, endpoint, refused string) (string, error) {
	if h.login == nil {
		return "", nil
	}
	h.mu.Lock()
	known := h.tokens[endpoint]
	h.mu.Unlock()
	if known != "" && known != refused {
		return known, nil
	}

	username, password := h.login()
	body, err := h.do(ctx, http.MethodPost, endpoint, pathAuthenticate, "",
		map[string]string{"name": username, "password": password})
	if err != nil {
		return "", fmt.Errorf("sign in as %q: %w", username, err)
	}
	var resp struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(body, &resp); err != nil || resp.Token == "" {
		return "", fmt.Errorf("sign in as %q: etcd %s sent no token", username, endpoint)
	}
	h.mu.Lock()
	h.tokens[endpoint] = resp.Token
	h.mu.Unlock()
	return resp.Token, nil
}

// statusError is an answer other than 200.
type statusError struct {
	url     string
	code    int
	message string // etcd's own explanation, may be empty
}

func (e *statusError) Error() string {
	text := fmt.Sprintf("%s: %s: status %d", ErrETCDUnavailable, e.url, e.code)
	if e.message != "" {
		text += ": " + e.message
	}
	if e.code == http.StatusNotFound {
		text += " (PGPulse needs etcd 3.4 or newer with the v3 JSON gateway enabled)"
	}
	return text
}

func (e *statusError) Unwrap() error { return ErrETCDUnavailable }

// tokenRefused reports whether signing in again can help.
func tokenRefused(err error) bool {
	var se *statusError
	return errors.As(err, &se) &&
		(se.code == http.StatusUnauthorized || strings.Contains(se.message, "revision of auth store is old"))
}

// do sends one request and returns the body of a 200 answer.
func (h *HTTPProvider) do(ctx context.Context, method, endpoint, path, token string, payload any) ([]byte, error) {
	url := strings.TrimRight(endpoint, "/") + path
	var reqBody io.Reader
	if payload != nil {
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, fmt.Errorf("etcd http: encode request: %w", err)
		}
		reqBody = bytes.NewReader(data)
	}
	req, err := http.NewRequestWithContext(ctx, method, url, reqBody)
	if err != nil {
		return nil, fmt.Errorf("etcd http: create request: %w", err)
	}
	if payload != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", token)
	}

	resp, err := h.httpClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrETCDUnavailable, err)
	}
	defer func() { _ = resp.Body.Close() }()

	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return nil, fmt.Errorf("etcd http: read response: %w", err)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, &statusError{url: url, code: resp.StatusCode, message: errorMessage(body)}
	}
	return body, nil
}

// errorMessage returns the explanation in an error answer. etcd's methods send
// it as JSON, the gateway in front of them as a line of text.
func errorMessage(body []byte) string {
	var resp struct {
		Error   string `json:"error"`
		Message string `json:"message"`
	}
	var msg string
	if json.Unmarshal(body, &resp) != nil {
		msg, _, _ = strings.Cut(strings.TrimSpace(string(body)), "\n")
	} else if msg = resp.Message; msg == "" {
		msg = resp.Error
	}
	const limit = 200
	if len(msg) > limit {
		msg = msg[:limit]
	}
	return msg
}
