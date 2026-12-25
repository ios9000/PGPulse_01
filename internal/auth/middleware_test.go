package auth

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// testErrorWriter records what was written for assertions.
func testErrorWriter(t *testing.T) (func(w http.ResponseWriter, code int, errCode, message string), *int, *string) {
	t.Helper()
	code := 0
	errCode := ""
	return func(w http.ResponseWriter, c int, ec, _ string) {
		code = c
		errCode = ec
		w.WriteHeader(c)
	}, &code, &errCode
}

// fakeUsers is a UserLookup backed by a map. It counts lookups and can fail.
type fakeUsers struct {
	users   map[int64]*User
	lookups int
	err     error
}

func (f *fakeUsers) GetByID(_ context.Context, id int64) (*User, error) {
	f.lookups++
	if f.err != nil {
		return nil, f.err
	}
	u, ok := f.users[id]
	if !ok {
		return nil, ErrUserNotFound
	}
	return u, nil
}

func newFakeUsers(users ...*User) *fakeUsers {
	f := &fakeUsers{users: make(map[int64]*User)}
	for _, u := range users {
		f.users[u.ID] = u
	}
	return f
}

// guardFor returns a SessionGuard that knows the given users.
func guardFor(users ...*User) *SessionGuard {
	return NewSessionGuard(newFakeUsers(users...), DefaultSessionCacheTTL)
}

func newAuthMiddlewareJWT() *JWTService {
	return NewJWTService("test-secret-that-is-at-least-32-chars!", "test-refresh-secret-at-least-32-chars!", time.Hour, 7*24*time.Hour)
}

func TestRequireAuth_ValidToken(t *testing.T) {
	svc := newAuthMiddlewareJWT()
	user := &User{ID: 1, Username: "bob", Role: string(RoleDBA), Active: true}
	pair, _ := svc.GenerateTokenPair(user)

	ew, code, _ := testErrorWriter(t)
	handler := RequireAuth(svc, guardFor(user), ew)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims := ClaimsFromContext(r.Context())
		if claims == nil {
			t.Error("claims should be set in context")
		}
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rr.Code)
	}
	if *code != 0 {
		t.Errorf("errorWriter called with code %d, want not called", *code)
	}
}

func TestRequireAuth_MissingHeader(t *testing.T) {
	svc := newAuthMiddlewareJWT()
	ew, code, _ := testErrorWriter(t)
	handler := RequireAuth(svc, guardFor(), ew)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler should not be called")
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if *code != http.StatusUnauthorized {
		t.Errorf("code = %d, want 401", *code)
	}
}

func TestRequireAuth_MalformedHeader(t *testing.T) {
	svc := newAuthMiddlewareJWT()
	ew, code, _ := testErrorWriter(t)
	handler := RequireAuth(svc, guardFor(), ew)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler should not be called")
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "NotBearer token")
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if *code != http.StatusUnauthorized {
		t.Errorf("code = %d, want 401", *code)
	}
}

func TestRequireAuth_ExpiredToken(t *testing.T) {
	svc := NewJWTService("test-secret-that-is-at-least-32-chars!", "test-refresh-secret-at-least-32-chars!", -time.Second, time.Hour)
	ew, code, _ := testErrorWriter(t)
	user := &User{ID: 1, Username: "alice", Role: string(RoleSuperAdmin), Active: true}
	pair, _ := svc.GenerateTokenPair(user)

	// Validate with a fresh service (same secret) — token already expired.
	freshSvc := newAuthMiddlewareJWT()
	handler := RequireAuth(freshSvc, guardFor(user), ew)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler should not be called")
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if *code != http.StatusUnauthorized {
		t.Errorf("code = %d, want 401", *code)
	}
}

func TestRequireAuth_RefreshTokenRejected(t *testing.T) {
	svc := newAuthMiddlewareJWT()
	user := &User{ID: 1, Username: "alice", Role: string(RoleSuperAdmin), Active: true}
	pair, _ := svc.GenerateTokenPair(user)

	ew, code, _ := testErrorWriter(t)
	handler := RequireAuth(svc, guardFor(user), ew)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler should not be called with refresh token")
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+pair.RefreshToken)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if *code != http.StatusUnauthorized {
		t.Errorf("code = %d, want 401", *code)
	}
}

func TestNewAuthMiddleware_Disabled(t *testing.T) {
	mw := NewAuthMiddleware(nil, nil, AuthDisabled, nil)

	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		claims := ClaimsFromContext(r.Context())
		if claims == nil {
			t.Fatal("claims should be set in context")
		}
		if claims.Username != "admin" {
			t.Errorf("username = %q, want admin", claims.Username)
		}
		if claims.Role != string(RoleSuperAdmin) {
			t.Errorf("role = %q, want super_admin", claims.Role)
		}
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if rr.Code != http.StatusOK {
		t.Errorf("status = %d, want 200", rr.Code)
	}
}

func TestNewAuthMiddleware_Enabled(t *testing.T) {
	svc := newAuthMiddlewareJWT()
	ew, code, _ := testErrorWriter(t)
	mw := NewAuthMiddleware(svc, guardFor(), AuthEnabled, ew)

	handler := mw(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("handler should not be called without token")
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if *code != http.StatusUnauthorized {
		t.Errorf("code = %d, want 401", *code)
	}
}

func TestRequirePermission_BlocksUnauthorized(t *testing.T) {
	svc := newAuthMiddlewareJWT()
	// app_admin does NOT have user_management permission.
	user := &User{ID: 2, Username: "carol", Role: string(RoleAppAdmin), Active: true}
	pair, _ := svc.GenerateTokenPair(user)

	ew, code, _ := testErrorWriter(t)

	// Chain: RequireAuth → RequirePermission(user_management).
	inner := RequirePermission(PermUserManagement, ew)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		t.Error("handler should not be called for app_admin on user_management route")
	}))
	handler := RequireAuth(svc, guardFor(user), ew)(inner)

	req := httptest.NewRequest(http.MethodDelete, "/admin-only", nil)
	req.Header.Set("Authorization", "Bearer "+pair.AccessToken)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)

	if *code != http.StatusForbidden {
		t.Errorf("code = %d, want 403", *code)
	}
}

// serveWithToken runs one request with the given bearer token through
// RequireAuth and returns the status the client sees.
func serveWithToken(svc *JWTService, guard *SessionGuard, token string) int {
	ew := func(w http.ResponseWriter, c int, _, _ string) { w.WriteHeader(c) }
	handler := RequireAuth(svc, guard, ew)(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	rr := httptest.NewRecorder()
	handler.ServeHTTP(rr, req)
	return rr.Code
}

// A token stops working when the user's stored state moves on, even though
// its signature and expiry are still good (review finding 1.4).
func TestRequireAuth_RevokedToken(t *testing.T) {
	tests := []struct {
		name   string
		change func(users *fakeUsers, u *User)
	}{
		{"token version increased", func(_ *fakeUsers, u *User) { u.TokenVersion++ }},
		{"user deactivated", func(_ *fakeUsers, u *User) { u.Active = false }},
		{"user deleted", func(users *fakeUsers, u *User) { delete(users.users, u.ID) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			svc := newAuthMiddlewareJWT()
			user := &User{ID: 7, Username: "dave", Role: string(RoleDBA), Active: true, TokenVersion: 3}
			users := newFakeUsers(user)
			guard := NewSessionGuard(users, DefaultSessionCacheTTL)
			token, _ := svc.GenerateAccessToken(user)

			if got := serveWithToken(svc, guard, token); got != http.StatusOK {
				t.Fatalf("before the change: status = %d, want 200", got)
			}
			tt.change(users, user)
			guard.Invalidate(user.ID)
			if got := serveWithToken(svc, guard, token); got != http.StatusUnauthorized {
				t.Errorf("after the change: status = %d, want 401", got)
			}
		})
	}
}

// A token issued before token versioning carries no version and must not
// match a user whose version starts at 1.
func TestRequireAuth_TokenWithoutVersionRejected(t *testing.T) {
	svc := newAuthMiddlewareJWT()
	stored := &User{ID: 7, Username: "dave", Role: string(RoleDBA), Active: true, TokenVersion: 1}
	legacy := *stored
	legacy.TokenVersion = 0
	token, _ := svc.GenerateAccessToken(&legacy)

	if got := serveWithToken(svc, guardFor(stored), token); got != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", got)
	}
}

// When the user cannot be read the request is refused, but with 503 so the
// client does not treat a good token as expired.
func TestRequireAuth_LookupFailureFailsClosed(t *testing.T) {
	svc := newAuthMiddlewareJWT()
	user := &User{ID: 7, Username: "dave", Role: string(RoleDBA), Active: true}
	users := newFakeUsers(user)
	users.err = errors.New("connection refused")
	token, _ := svc.GenerateAccessToken(user)

	if got := serveWithToken(svc, NewSessionGuard(users, DefaultSessionCacheTTL), token); got != http.StatusServiceUnavailable {
		t.Errorf("status = %d, want 503", got)
	}
}

func TestRequireAuth_NilGuardPanics(t *testing.T) {
	defer func() {
		if recover() == nil {
			t.Error("RequireAuth with a nil guard should panic")
		}
	}()
	RequireAuth(newAuthMiddlewareJWT(), nil, nil)
}
