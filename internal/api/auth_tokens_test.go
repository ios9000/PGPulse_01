package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/ios9000/PGPulse_01/internal/auth"
)

// Tests for security fix 9 (docs/security/REVIEW-2026-11.md, finding 1.4):
// token versioning, refresh rotation, the refresh type check and the
// separate refresh key.

type tokenResponse struct {
	AccessToken  string `json:"access_token"`
	RefreshToken string `json:"refresh_token"`
	ExpiresIn    int64  `json:"expires_in"`
}

// loginAs signs in through the API with the fixture password.
func loginAs(t *testing.T, srv *APIServer, username string) tokenResponse {
	t.Helper()
	rr := postJSON(srv.Routes(), "/api/v1/auth/login", map[string]string{
		"username": username, "password": "password",
	})
	if rr.Code != http.StatusOK {
		t.Fatalf("login as %s: status = %d; body = %s", username, rr.Code, rr.Body.String())
	}
	var resp tokenResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode login response: %v", err)
	}
	return resp
}

func refreshWith(srv *APIServer, token string) *httptest.ResponseRecorder {
	return postJSON(srv.Routes(), "/api/v1/auth/refresh", map[string]string{"refresh_token": token})
}

func decodeTokens(t *testing.T, rr *httptest.ResponseRecorder) tokenResponse {
	t.Helper()
	var resp tokenResponse
	if err := json.NewDecoder(rr.Body).Decode(&resp); err != nil {
		t.Fatalf("decode token response: %v", err)
	}
	return resp
}

// meStatus calls GET /auth/me with the access token and returns the status.
func meStatus(srv *APIServer, accessToken string) int {
	req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/me", nil)
	req.Header.Set("Authorization", "Bearer "+accessToken)
	rr := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rr, req)
	return rr.Code
}

func requestWithToken(srv *APIServer, method, path, accessToken string, body any) *httptest.ResponseRecorder {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer "+accessToken)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rr, req)
	return rr
}

func TestRefresh_RotatesRefreshToken(t *testing.T) {
	srv, _, _ := userMgmtFixture(t)
	login := loginAs(t, srv, "dba")

	rr := refreshWith(srv, login.RefreshToken)
	if rr.Code != http.StatusOK {
		t.Fatalf("first refresh: status = %d; body = %s", rr.Code, rr.Body.String())
	}
	next := decodeTokens(t, rr)
	if next.AccessToken == "" || next.RefreshToken == "" || next.ExpiresIn <= 0 {
		t.Fatalf("refresh response incomplete: %+v", next)
	}
	if next.RefreshToken == login.RefreshToken {
		t.Error("refresh token was not rotated")
	}
	if got := meStatus(srv, next.AccessToken); got != http.StatusOK {
		t.Errorf("new access token: status = %d, want 200", got)
	}

	// The exchanged token is spent.
	if rr := refreshWith(srv, login.RefreshToken); rr.Code != http.StatusUnauthorized {
		t.Errorf("second use of a refresh token: status = %d, want 401", rr.Code)
	}
	// The replacement continues the chain.
	if rr := refreshWith(srv, next.RefreshToken); rr.Code != http.StatusOK {
		t.Errorf("refresh with the rotated token: status = %d, want 200", rr.Code)
	}
}

// A second use right after the first is what two browser tabs racing look
// like. It is refused, but nothing else of the user's is revoked.
func TestRefresh_ReuseWithinGraceKeepsOtherTokens(t *testing.T) {
	srv, store, _ := userMgmtFixture(t)
	login := loginAs(t, srv, "dba")
	next := decodeTokens(t, refreshWith(srv, login.RefreshToken))

	store.now = store.now.Add(refreshReuseGrace / 2)
	if rr := refreshWith(srv, login.RefreshToken); rr.Code != http.StatusUnauthorized {
		t.Fatalf("reuse: status = %d, want 401", rr.Code)
	}
	if got := meStatus(srv, next.AccessToken); got != http.StatusOK {
		t.Errorf("access token after a reuse within the grace window: status = %d, want 200", got)
	}
	if rr := refreshWith(srv, next.RefreshToken); rr.Code != http.StatusOK {
		t.Errorf("rotated refresh token after a reuse within the grace window: status = %d, want 200", rr.Code)
	}
}

// A spent refresh token that comes back later means one of the two holders
// is not the user. Every token of the user is revoked.
func TestRefresh_ReuseAfterGraceRevokesEverything(t *testing.T) {
	srv, store, _ := userMgmtFixture(t)
	login := loginAs(t, srv, "dba")
	other := loginAs(t, srv, "app")
	next := decodeTokens(t, refreshWith(srv, login.RefreshToken))

	store.now = store.now.Add(refreshReuseGrace + time.Second)
	if rr := refreshWith(srv, login.RefreshToken); rr.Code != http.StatusUnauthorized {
		t.Fatalf("reuse: status = %d, want 401", rr.Code)
	}
	if got := meStatus(srv, next.AccessToken); got != http.StatusUnauthorized {
		t.Errorf("access token after reuse: status = %d, want 401", got)
	}
	if rr := refreshWith(srv, next.RefreshToken); rr.Code != http.StatusUnauthorized {
		t.Errorf("rotated refresh token after reuse: status = %d, want 401", rr.Code)
	}
	// Another user is not affected.
	if got := meStatus(srv, other.AccessToken); got != http.StatusOK {
		t.Errorf("another user's access token: status = %d, want 200", got)
	}
	// The user can sign in again.
	again := loginAs(t, srv, "dba")
	if got := meStatus(srv, again.AccessToken); got != http.StatusOK {
		t.Errorf("access token after signing in again: status = %d, want 200", got)
	}
}

// The reproduction from the review: with no refresh_secret configured, an
// access token posted to /auth/refresh must not yield new tokens.
func TestRefresh_ReviewReproductionBlocked(t *testing.T) {
	const secret = "test-secret-at-least-32-characters!"
	for _, refreshSecret := range []string{"", secret} {
		jwtSvc := auth.NewJWTService(secret, refreshSecret, time.Hour, 7*24*time.Hour)
		user := &auth.User{ID: 1, Username: "bob", PasswordHash: hashedPassword(t), Role: string(auth.RoleDBA), Active: true}
		srv := newAuthTestServer(t, newMockUserStore(user), jwtSvc)

		login := loginAs(t, srv, "bob")
		if rr := refreshWith(srv, login.AccessToken); rr.Code != http.StatusUnauthorized {
			t.Errorf("refreshSecret=%q: access token at /auth/refresh: status = %d, want 401", refreshSecret, rr.Code)
		}
		if got := meStatus(srv, login.RefreshToken); got != http.StatusUnauthorized {
			t.Errorf("refreshSecret=%q: refresh token as bearer: status = %d, want 401", refreshSecret, got)
		}
	}
}

// A refresh token that was never recorded (for example one minted with a
// leaked key, or issued before the upgrade) is refused.
func TestRefresh_UnrecordedTokenRejected(t *testing.T) {
	srv, store, jwtSvc := userMgmtFixture(t)
	pair, err := jwtSvc.GenerateTokenPair(store.usersID[5])
	if err != nil {
		t.Fatal(err)
	}
	if rr := refreshWith(srv, pair.RefreshToken); rr.Code != http.StatusUnauthorized {
		t.Errorf("status = %d, want 401", rr.Code)
	}
}

func TestChangePassword_EndsOtherSessionsAndKeepsThisOne(t *testing.T) {
	srv, _, _ := userMgmtFixture(t)
	thisSession := loginAs(t, srv, "dba")
	otherSession := loginAs(t, srv, "dba")

	rr := requestWithToken(srv, http.MethodPut, "/api/v1/auth/me/password", thisSession.AccessToken,
		map[string]string{"current_password": "password", "new_password": "a-new-long-password"})
	if rr.Code != http.StatusOK {
		t.Fatalf("change password: status = %d; body = %s", rr.Code, rr.Body.String())
	}
	fresh := decodeTokens(t, rr)
	if fresh.AccessToken == "" || fresh.RefreshToken == "" {
		t.Fatalf("change password response carries no new tokens: %s", rr.Body.String())
	}

	for name, s := range map[string]tokenResponse{"this session (old tokens)": thisSession, "other session": otherSession} {
		if got := meStatus(srv, s.AccessToken); got != http.StatusUnauthorized {
			t.Errorf("%s: access token: status = %d, want 401", name, got)
		}
		if rr := refreshWith(srv, s.RefreshToken); rr.Code != http.StatusUnauthorized {
			t.Errorf("%s: refresh token: status = %d, want 401", name, rr.Code)
		}
	}
	if got := meStatus(srv, fresh.AccessToken); got != http.StatusOK {
		t.Errorf("new access token: status = %d, want 200", got)
	}
	if rr := refreshWith(srv, fresh.RefreshToken); rr.Code != http.StatusOK {
		t.Errorf("new refresh token: status = %d, want 200", rr.Code)
	}
}

// Changes an administrator makes to an account end that account's tokens at
// once: they do not keep working until they expire.
func TestUserChange_RevokesTargetTokens(t *testing.T) {
	inactive := false
	appAdmin := string(auth.RoleAppAdmin)
	tests := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"password reset", http.MethodPut, "/api/v1/auth/users/5/password", adminResetPasswordRequest{NewPassword: "another-long-password"}},
		{"role change", http.MethodPut, "/api/v1/auth/users/5", updateUserRequest{Role: &appAdmin}},
		{"deactivation", http.MethodPut, "/api/v1/auth/users/5", updateUserRequest{Active: &inactive}},
		{"deletion", http.MethodDelete, "/api/v1/auth/users/5", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, _, _ := userMgmtFixture(t)
			admin := loginAs(t, srv, "root")
			target := loginAs(t, srv, "dba")
			// Warm the session cache, as a user in the middle of a session would.
			if got := meStatus(srv, target.AccessToken); got != http.StatusOK {
				t.Fatalf("before the change: status = %d, want 200", got)
			}

			rr := requestWithToken(srv, tt.method, tt.path, admin.AccessToken, tt.body)
			if rr.Code != http.StatusOK {
				t.Fatalf("admin request: status = %d; body = %s", rr.Code, rr.Body.String())
			}

			if got := meStatus(srv, target.AccessToken); got != http.StatusUnauthorized {
				t.Errorf("target access token: status = %d, want 401", got)
			}
			if rr := refreshWith(srv, target.RefreshToken); rr.Code != http.StatusUnauthorized {
				t.Errorf("target refresh token: status = %d, want 401", rr.Code)
			}
			if got := meStatus(srv, admin.AccessToken); got != http.StatusOK {
				t.Errorf("admin access token: status = %d, want 200", got)
			}
		})
	}
}

// An update that changes nothing must not sign the user out.
func TestUserChange_NoOpUpdateKeepsTokens(t *testing.T) {
	srv, _, _ := userMgmtFixture(t)
	admin := loginAs(t, srv, "root")
	target := loginAs(t, srv, "dba")
	sameRole := string(auth.RoleDBA)

	rr := requestWithToken(srv, http.MethodPut, "/api/v1/auth/users/5", admin.AccessToken, updateUserRequest{Role: &sameRole})
	if rr.Code != http.StatusOK {
		t.Fatalf("admin request: status = %d; body = %s", rr.Code, rr.Body.String())
	}
	if got := meStatus(srv, target.AccessToken); got != http.StatusOK {
		t.Errorf("target access token: status = %d, want 200", got)
	}
}

func TestLogout_ForgetsRefreshToken(t *testing.T) {
	srv, _, _ := userMgmtFixture(t)
	login := loginAs(t, srv, "dba")

	rr := postJSON(srv.Routes(), "/api/v1/auth/logout", map[string]string{"refresh_token": login.RefreshToken})
	if rr.Code != http.StatusOK {
		t.Fatalf("logout: status = %d; body = %s", rr.Code, rr.Body.String())
	}
	if rr := refreshWith(srv, login.RefreshToken); rr.Code != http.StatusUnauthorized {
		t.Errorf("refresh after logout: status = %d, want 401", rr.Code)
	}
	// Signing out with a token that is not valid is still a sign-out.
	if rr := postJSON(srv.Routes(), "/api/v1/auth/logout", map[string]string{"refresh_token": "garbage"}); rr.Code != http.StatusOK {
		t.Errorf("logout with an invalid token: status = %d, want 200", rr.Code)
	}
}

// The four cases .claude/rules/security.md requires, on a route behind
// RequireAuth and a permission check, with the session guard in the chain.
func TestAuthMatrix_UserList(t *testing.T) {
	srv, store, _ := userMgmtFixture(t)
	expiredSvc := auth.NewJWTService("test-secret-at-least-32-characters!", "test-refresh-secret-at-least-32-chars!", -time.Minute, time.Hour)
	expired, err := expiredSvc.GenerateAccessToken(store.usersID[1])
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name  string
		token string
		want  int
	}{
		{"unauthenticated", "", http.StatusUnauthorized},
		{"wrong role", loginAs(t, srv, "dba").AccessToken, http.StatusForbidden},
		{"valid token", loginAs(t, srv, "root").AccessToken, http.StatusOK},
		{"expired token", expired, http.StatusUnauthorized},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodGet, "/api/v1/auth/users", nil)
			if tt.token != "" {
				req.Header.Set("Authorization", "Bearer "+tt.token)
			}
			rr := httptest.NewRecorder()
			srv.Routes().ServeHTTP(rr, req)
			if rr.Code != tt.want {
				t.Errorf("status = %d, want %d; body = %s", rr.Code, tt.want, rr.Body.String())
			}
		})
	}
}
