package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ios9000/PGPulse_01/internal/auth"
	"github.com/ios9000/PGPulse_01/internal/config"
)

// mockUserStore implements auth.UserStore for unit tests (no DB required).
type mockUserStore struct {
	users   map[string]*auth.User
	usersID map[int64]*auth.User
	// refresh maps a refresh token id to its record.
	refresh map[string]*mockRefreshToken
	// now is the mock clock; tests move it to age a used token.
	now time.Time
}

type mockRefreshToken struct {
	userID     int64
	expiresAt  time.Time
	consumedAt *time.Time
}

func newMockUserStore(users ...*auth.User) *mockUserStore {
	m := &mockUserStore{
		users:   make(map[string]*auth.User),
		usersID: make(map[int64]*auth.User),
		refresh: make(map[string]*mockRefreshToken),
		now:     time.Now(),
	}
	for _, u := range users {
		m.users[u.Username] = u
		m.usersID[u.ID] = u
	}
	return m
}

func (m *mockUserStore) GetByUsername(_ context.Context, username string) (*auth.User, error) {
	u, ok := m.users[username]
	if !ok {
		return nil, auth.ErrUserNotFound
	}
	return u, nil
}

func (m *mockUserStore) GetByID(_ context.Context, id int64) (*auth.User, error) {
	u, ok := m.usersID[id]
	if !ok {
		return nil, auth.ErrUserNotFound
	}
	return u, nil
}

func (m *mockUserStore) Create(_ context.Context, username, passwordHash, role string) (*auth.User, error) {
	u := &auth.User{ID: int64(len(m.users) + 1), Username: username, PasswordHash: passwordHash, Role: role, Active: true}
	m.users[username] = u
	m.usersID[u.ID] = u
	return u, nil
}

func (m *mockUserStore) Count(_ context.Context) (int64, error) {
	return int64(len(m.users)), nil
}

func (m *mockUserStore) List(_ context.Context) ([]*auth.User, error) {
	var result []*auth.User
	for _, u := range m.users {
		result = append(result, u)
	}
	return result, nil
}

func (m *mockUserStore) Update(_ context.Context, id int64, fields auth.UpdateFields) error {
	u, ok := m.usersID[id]
	if !ok {
		return auth.ErrUserNotFound
	}
	newRole, newActive := u.Role, u.Active
	if fields.Role != nil {
		newRole = *fields.Role
	}
	if fields.Active != nil {
		newActive = *fields.Active
	}
	if m.isLastSuperAdmin(u) && (newRole != string(auth.RoleSuperAdmin) || !newActive) {
		return auth.ErrLastSuperAdmin
	}
	changed := newRole != u.Role || newActive != u.Active
	u.Role, u.Active = newRole, newActive
	if changed {
		_ = m.RevokeTokens(context.Background(), id)
	}
	return nil
}

func (m *mockUserStore) SaveRefreshToken(_ context.Context, tokenID string, userID int64, expiresAt time.Time) error {
	m.refresh[tokenID] = &mockRefreshToken{userID: userID, expiresAt: expiresAt}
	return nil
}

func (m *mockUserStore) ConsumeRefreshToken(_ context.Context, tokenID string, userID int64) (auth.RefreshUse, error) {
	rt, ok := m.refresh[tokenID]
	if !ok || rt.userID != userID {
		return auth.RefreshUse{Outcome: auth.RefreshUnknown}, nil
	}
	if rt.consumedAt != nil {
		return auth.RefreshUse{Outcome: auth.RefreshReused, SinceFirstUse: m.now.Sub(*rt.consumedAt)}, nil
	}
	if !rt.expiresAt.After(m.now) {
		return auth.RefreshUse{Outcome: auth.RefreshUnknown}, nil
	}
	at := m.now
	rt.consumedAt = &at
	return auth.RefreshUse{Outcome: auth.RefreshConsumed}, nil
}

func (m *mockUserStore) DeleteRefreshToken(_ context.Context, tokenID string, userID int64) error {
	if rt, ok := m.refresh[tokenID]; ok && rt.userID == userID {
		delete(m.refresh, tokenID)
	}
	return nil
}

func (m *mockUserStore) RevokeTokens(_ context.Context, userID int64) error {
	u, ok := m.usersID[userID]
	if !ok {
		return auth.ErrUserNotFound
	}
	u.TokenVersion++
	for id, rt := range m.refresh {
		if rt.userID == userID {
			delete(m.refresh, id)
		}
	}
	return nil
}

func (m *mockUserStore) UpdatePassword(_ context.Context, id int64, passwordHash string) error {
	u, ok := m.usersID[id]
	if !ok {
		return auth.ErrUserNotFound
	}
	u.PasswordHash = passwordHash
	return m.RevokeTokens(context.Background(), id)
}

func (m *mockUserStore) UpdateLastLogin(_ context.Context, _ int64) error {
	return nil
}

func (m *mockUserStore) CountActiveByRole(_ context.Context, role string) (int64, error) {
	var count int64
	for _, u := range m.usersID {
		if u.Role == role && u.Active {
			count++
		}
	}
	return count, nil
}

func (m *mockUserStore) Delete(_ context.Context, id int64) error {
	u, ok := m.usersID[id]
	if !ok {
		return auth.ErrUserNotFound
	}
	if m.isLastSuperAdmin(u) {
		return auth.ErrLastSuperAdmin
	}
	delete(m.usersID, id)
	delete(m.users, u.Username)
	return nil
}

// isLastSuperAdmin mirrors the check PGUserStore makes inside its transaction.
func (m *mockUserStore) isLastSuperAdmin(u *auth.User) bool {
	if u.Role != string(auth.RoleSuperAdmin) || !u.Active {
		return false
	}
	for _, other := range m.usersID {
		if other.ID != u.ID && other.Role == string(auth.RoleSuperAdmin) && other.Active {
			return false
		}
	}
	return true
}

// newAuthTestServer creates an APIServer with auth enabled and a mock store.
func newAuthTestServer(t *testing.T, userStore auth.UserStore, jwtSvc *auth.JWTService) *APIServer {
	t.Helper()
	cfg := config.Config{
		Server:    config.ServerConfig{CORSEnabled: false},
		Auth:      config.AuthConfig{Enabled: true, JWTSecret: "test-secret-at-least-32-characters!"},
		Instances: []config.InstanceConfig{{ID: "x", DSN: "postgres://x"}},
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	return New(cfg, nil, nil, jwtSvc, userStore, logger, nil, nil, nil, nil, nil, false, 0, auth.AuthEnabled)
}

func testJWTSvc() *auth.JWTService {
	return auth.NewJWTService("test-secret-at-least-32-characters!", "test-refresh-secret-at-least-32-chars!", time.Hour, 7*24*time.Hour)
}

// hashedPassword returns the bcrypt hash of "password" at cost 4.
func hashedPassword(t *testing.T) string {
	t.Helper()
	h, err := auth.HashPassword("password", 4)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func postJSON(handler http.Handler, path string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

// --- Tests ---

func TestHandleLogin_Success(t *testing.T) {
	jwtSvc := testJWTSvc()
	hash := hashedPassword(t)
	user := &auth.User{ID: 1, Username: "alice", PasswordHash: hash, Role: string(auth.RoleSuperAdmin), Active: true}
	srv := newAuthTestServer(t, newMockUserStore(user), jwtSvc)

	rr := postJSON(srv.Routes(), "/api/v1/auth/login", map[string]string{
		"username": "alice",
		"password": "password",
	})

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rr.Code, rr.Body.String())
	}
	var resp loginResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode response: %v", err)
	}
	if resp.AccessToken == "" {
		t.Error("access_token is empty")
	}
	if resp.RefreshToken == "" {
		t.Error("refresh_token is empty")
	}
	if resp.User.Username != "alice" {
		t.Errorf("user.username = %q, want %q", resp.User.Username, "alice")
	}
}

func TestHandleLogin_WrongPassword(t *testing.T) {
	jwtSvc := testJWTSvc()
	hash := hashedPassword(t)
	user := &auth.User{ID: 1, Username: "alice", PasswordHash: hash, Role: string(auth.RoleSuperAdmin), Active: true}
	srv := newAuthTestServer(t, newMockUserStore(user), jwtSvc)

	rr := postJSON(srv.Routes(), "/api/v1/auth/login", map[string]string{
		"username": "alice",
		"password": "wrong",
	})
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rr.Code)
	}
}

func TestHandleLogin_UnknownUser(t *testing.T) {
	jwtSvc := testJWTSvc()
	srv := newAuthTestServer(t, newMockUserStore(), jwtSvc)

	rr := postJSON(srv.Routes(), "/api/v1/auth/login", map[string]string{
		"username": "nobody",
		"password": "password",
	})
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rr.Code)
	}
}

func TestHandleLogin_EmptyBody(t *testing.T) {
	jwtSvc := testJWTSvc()
	srv := newAuthTestServer(t, newMockUserStore(), jwtSvc)

	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader([]byte("{}")))
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rr, req)

	if rr.Code != http.StatusBadRequest {
		t.Errorf("status = %d, want 400", rr.Code)
	}
}

func TestHandleLogin_DeactivatedUser(t *testing.T) {
	jwtSvc := testJWTSvc()
	hash := hashedPassword(t)
	user := &auth.User{ID: 1, Username: "alice", PasswordHash: hash, Role: string(auth.RoleSuperAdmin), Active: false}
	srv := newAuthTestServer(t, newMockUserStore(user), jwtSvc)

	rr := postJSON(srv.Routes(), "/api/v1/auth/login", map[string]string{
		"username": "alice",
		"password": "password",
	})
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401 for deactivated user", rr.Code)
	}
}

func TestHandleRefresh_WithAccessToken(t *testing.T) {
	jwtSvc := testJWTSvc()
	user := &auth.User{ID: 1, Username: "bob", Role: string(auth.RoleDBA), Active: true}
	pair, _ := jwtSvc.GenerateTokenPair(user)
	srv := newAuthTestServer(t, newMockUserStore(user), jwtSvc)

	// Passing an access token where a refresh token is expected must fail.
	rr := postJSON(srv.Routes(), "/api/v1/auth/refresh", map[string]string{
		"refresh_token": pair.AccessToken,
	})
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rr.Code)
	}
}

func TestHandleRefresh_Invalid(t *testing.T) {
	jwtSvc := testJWTSvc()
	srv := newAuthTestServer(t, newMockUserStore(), jwtSvc)

	rr := postJSON(srv.Routes(), "/api/v1/auth/refresh", map[string]string{
		"refresh_token": "not.a.valid.jwt",
	})
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rr.Code)
	}
}

func TestHandleMe_ValidToken(t *testing.T) {
	jwtSvc := testJWTSvc()
	user := &auth.User{ID: 42, Username: "charlie", Role: string(auth.RoleSuperAdmin), Active: true}
	pair, _ := jwtSvc.GenerateTokenPair(user)
	srv := newAuthTestServer(t, newMockUserStore(user), jwtSvc)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	rr := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200; body = %s", rr.Code, rr.Body.String())
	}
	var resp userResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if resp.Username != "charlie" {
		t.Errorf("Username = %q, want %q", resp.Username, "charlie")
	}
	if resp.ID != 42 {
		t.Errorf("ID = %d, want 42", resp.ID)
	}
	if !resp.Active {
		t.Error("Active = false, want true")
	}
	if len(resp.Permissions) == 0 {
		t.Error("Permissions should not be empty for super_admin")
	}
}

// Compile-time check that mockUserStore satisfies auth.UserStore.
var _ auth.UserStore = (*mockUserStore)(nil)

// --- Login rate limiting (security review finding 1.3) ---

// loginFrom posts a login from the given peer address with optional headers.
func loginFrom(handler http.Handler, remoteAddr, username, password string, headers map[string]string) *httptest.ResponseRecorder {
	b, _ := json.Marshal(map[string]string{"username": username, "password": password})
	req := httptest.NewRequest(http.MethodPost, "/api/v1/auth/login", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.RemoteAddr = remoteAddr
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr
}

func newRateLimitTestServer(t *testing.T, mutate func(*config.Config)) http.Handler {
	t.Helper()
	user := &auth.User{ID: 1, Username: "admin", PasswordHash: hashedPassword(t),
		Role: string(auth.RoleSuperAdmin), Active: true}
	cfg := config.Config{
		Auth:      config.AuthConfig{Enabled: true, JWTSecret: "test-secret-at-least-32-characters!"},
		Instances: []config.InstanceConfig{{ID: "x", DSN: "postgres://x"}},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv := New(cfg, nil, nil, testJWTSvc(), newMockUserStore(user), logger,
		nil, nil, nil, nil, nil, false, 0, auth.AuthEnabled)
	return srv.Routes()
}

// The reproduction from the review: a new X-Forwarded-For on every request
// used to give every guess a fresh counter.
func TestLoginRateLimit_SpoofedForwardedForDoesNotBypass(t *testing.T) {
	h := newRateLimitTestServer(t, nil)

	codes := map[int]int{}
	for i := 0; i < 30; i++ {
		rr := loginFrom(h, "203.0.113.7:50000", "admin", fmt.Sprintf("guess%d", i), map[string]string{
			"X-Forwarded-For": fmt.Sprintf("10.0.%d.%d", i/256, i%256),
			"X-Real-IP":       fmt.Sprintf("10.1.%d.%d", i/256, i%256),
		})
		codes[rr.Code]++
	}
	if codes[http.StatusUnauthorized] != 10 || codes[http.StatusTooManyRequests] != 20 {
		t.Errorf("got %v, want 10 x 401 then 20 x 429", codes)
	}

	// Even the right password is refused while the address is limited.
	rr := loginFrom(h, "203.0.113.7:50001", "admin", "password", nil)
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("status = %d, want 429 while limited", rr.Code)
	}
	if rr.Header().Get("Retry-After") == "" {
		t.Error("Retry-After header missing on 429")
	}

	// Another address is not affected.
	rr = loginFrom(h, "203.0.113.8:50000", "admin", "password", nil)
	if rr.Code != http.StatusOK {
		t.Errorf("status = %d from another address, want 200", rr.Code)
	}
}

func TestLoginRateLimit_TrustedProxy(t *testing.T) {
	h := newRateLimitTestServer(t, func(c *config.Config) {
		c.Server.TrustedProxies = []string{"10.0.0.2"}
	})
	proxy := "10.0.0.2:40000"

	// Client A, behind the proxy, uses up its limit. Entries it puts in front
	// of the proxy's own entry do not help it.
	for i := 0; i < 10; i++ {
		rr := loginFrom(h, proxy, "admin", "wrong", map[string]string{
			"X-Forwarded-For": fmt.Sprintf("1.2.3.%d, 198.51.100.1", i),
		})
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401", i, rr.Code)
		}
	}
	rr := loginFrom(h, proxy, "admin", "wrong", map[string]string{"X-Forwarded-For": "9.9.9.9, 198.51.100.1"})
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("client A: status = %d, want 429", rr.Code)
	}

	// Client B behind the same proxy has its own counter.
	rr = loginFrom(h, proxy, "admin", "password", map[string]string{"X-Forwarded-For": "198.51.100.2"})
	if rr.Code != http.StatusOK {
		t.Errorf("client B: status = %d, want 200", rr.Code)
	}

	// A direct client that is not the proxy cannot borrow client B's identity
	// or escape by naming another address.
	for i := 0; i < 10; i++ {
		loginFrom(h, "203.0.113.7:50000", "admin", "wrong", map[string]string{
			"X-Forwarded-For": fmt.Sprintf("172.16.0.%d", i),
		})
	}
	rr = loginFrom(h, "203.0.113.7:50000", "admin", "password", map[string]string{"X-Forwarded-For": "198.51.100.2"})
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("direct client: status = %d, want 429", rr.Code)
	}
}

func TestLoginRateLimit_PerUsername(t *testing.T) {
	h := newRateLimitTestServer(t, func(c *config.Config) {
		c.Auth.LoginRateLimit.PerUsername = 5
	})

	// Five failures for one username, each from a different address.
	for i := 0; i < 5; i++ {
		rr := loginFrom(h, fmt.Sprintf("203.0.113.%d:50000", i+1), "admin", "wrong", nil)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401", i, rr.Code)
		}
	}
	// A sixth address is refused for that username, even with the right password.
	rr := loginFrom(h, "203.0.113.100:50000", "admin", "password", nil)
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("status = %d, want 429 for a limited username", rr.Code)
	}
	if rr.Header().Get("Retry-After") == "" {
		t.Error("Retry-After header missing on 429")
	}
	// Another username from the same address is not affected (401: it does not exist).
	rr = loginFrom(h, "203.0.113.100:50000", "someone-else", "password", nil)
	if rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d for another username, want 401", rr.Code)
	}
}

func TestLoginRateLimit_UnknownUsernameIsLimitedToo(t *testing.T) {
	h := newRateLimitTestServer(t, func(c *config.Config) {
		c.Auth.LoginRateLimit.PerUsername = 3
	})
	for i := 0; i < 3; i++ {
		loginFrom(h, fmt.Sprintf("203.0.113.%d:50000", i+1), "ghost", "wrong", nil)
	}
	rr := loginFrom(h, "203.0.113.50:50000", "ghost", "wrong", nil)
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("status = %d, want 429: an unknown username must be limited like a real one", rr.Code)
	}
}

func TestLoginRateLimit_SuccessClearsUsernameCounter(t *testing.T) {
	h := newRateLimitTestServer(t, func(c *config.Config) {
		c.Auth.LoginRateLimit.PerUsername = 3
	})
	for round := 0; round < 3; round++ {
		for i := 0; i < 2; i++ {
			loginFrom(h, fmt.Sprintf("203.0.113.%d:50000", round*10+i+1), "admin", "wrong", nil)
		}
		rr := loginFrom(h, "198.51.100.1:50000", "admin", "password", nil)
		if rr.Code != http.StatusOK {
			t.Fatalf("round %d: status = %d, want 200", round, rr.Code)
		}
	}
}

func TestLoginRateLimit_PerUsernameOff(t *testing.T) {
	h := newRateLimitTestServer(t, func(c *config.Config) {
		c.Auth.LoginRateLimit.PerUsername = -1
	})
	for i := 0; i < 60; i++ {
		rr := loginFrom(h, fmt.Sprintf("203.0.113.%d:50000", i+1), "admin", "wrong", nil)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401 with the per-username limit off", i, rr.Code)
		}
	}
}

func TestLoginRateLimit_DefaultPerUsernameIsFifty(t *testing.T) {
	h := newRateLimitTestServer(t, nil)
	for i := 0; i < 50; i++ {
		rr := loginFrom(h, fmt.Sprintf("203.0.113.%d:50000", i+1), "admin", "wrong", nil)
		if rr.Code != http.StatusUnauthorized {
			t.Fatalf("attempt %d: status = %d, want 401", i, rr.Code)
		}
	}
	rr := loginFrom(h, "198.51.100.1:50000", "admin", "wrong", nil)
	if rr.Code != http.StatusTooManyRequests {
		t.Errorf("status = %d after 50 failures, want 429", rr.Code)
	}
}
