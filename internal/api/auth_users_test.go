package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/ios9000/PGPulse_01/internal/auth"
)

// userMgmtFixture builds a server with one account per role plus a second
// super_admin, and returns it with the store.
//
//	1 super_admin "root"     2 super_admin "root2"   3 roles_admin "ra"
//	4 roles_admin "ra2"      5 dba "dba"             6 app_admin "app"
func userMgmtFixture(t *testing.T) (*APIServer, *mockUserStore, *auth.JWTService) {
	t.Helper()
	hash := hashedPassword(t)
	store := newMockUserStore(
		&auth.User{ID: 1, Username: "root", PasswordHash: hash, Role: string(auth.RoleSuperAdmin), Active: true},
		&auth.User{ID: 2, Username: "root2", PasswordHash: hash, Role: string(auth.RoleSuperAdmin), Active: true},
		&auth.User{ID: 3, Username: "ra", PasswordHash: hash, Role: string(auth.RoleRolesAdmin), Active: true},
		&auth.User{ID: 4, Username: "ra2", PasswordHash: hash, Role: string(auth.RoleRolesAdmin), Active: true},
		&auth.User{ID: 5, Username: "dba", PasswordHash: hash, Role: string(auth.RoleDBA), Active: true},
		&auth.User{ID: 6, Username: "app", PasswordHash: hash, Role: string(auth.RoleAppAdmin), Active: true},
	)
	jwtSvc := testJWTSvc()
	return newAuthTestServer(t, store, jwtSvc), store, jwtSvc
}

func doAs(t *testing.T, srv *APIServer, jwtSvc *auth.JWTService, caller *auth.User, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	token, err := jwtSvc.GenerateAccessToken(caller)
	if err != nil {
		t.Fatalf("GenerateAccessToken: %v", err)
	}
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	srv.Routes().ServeHTTP(rr, req)
	return rr
}

// A roles_admin must not be able to reset, update, deactivate or delete a
// super_admin or another roles_admin (review finding 2.1).
func TestUserMgmt_RolesAdminCannotTouchPrivilegedAccounts(t *testing.T) {
	inactive := false
	appAdmin := string(auth.RoleAppAdmin)
	type action struct {
		name   string
		method string
		path   string
		body   any
	}
	actions := func(id int64) []action {
		return []action{
			{"reset password", http.MethodPut, fmt.Sprintf("/api/v1/auth/users/%d/password", id), map[string]string{"new_password": "pwned-12345"}},
			{"demote", http.MethodPut, fmt.Sprintf("/api/v1/auth/users/%d", id), map[string]any{"role": appAdmin}},
			{"deactivate", http.MethodPut, fmt.Sprintf("/api/v1/auth/users/%d", id), map[string]any{"active": inactive}},
			{"delete", http.MethodDelete, fmt.Sprintf("/api/v1/auth/users/%d", id), nil},
		}
	}
	tests := []struct {
		name     string
		callerID int64
		targetID int64
		want     int
	}{
		{"roles_admin on super_admin", 3, 1, http.StatusForbidden},
		{"roles_admin on other roles_admin", 3, 4, http.StatusForbidden},
		{"roles_admin on dba", 3, 5, http.StatusOK},
		{"roles_admin on app_admin", 3, 6, http.StatusOK},
		{"super_admin on super_admin", 1, 2, http.StatusOK},
		{"super_admin on roles_admin", 1, 3, http.StatusOK},
		{"dba has no user_management", 5, 6, http.StatusForbidden},
	}
	for _, tt := range tests {
		for _, a := range actions(tt.targetID) {
			t.Run(tt.name+"/"+a.name, func(t *testing.T) {
				srv, store, jwtSvc := userMgmtFixture(t)
				before := *store.usersID[tt.targetID]
				rr := doAs(t, srv, jwtSvc, store.usersID[tt.callerID], a.method, a.path, a.body)
				if rr.Code != tt.want {
					t.Fatalf("status = %d, want %d; body: %s", rr.Code, tt.want, rr.Body)
				}
				if tt.want != http.StatusForbidden {
					return
				}
				after, ok := store.usersID[tt.targetID]
				if !ok {
					t.Fatal("target was deleted despite 403")
				}
				if *after != before {
					t.Errorf("target changed despite 403: before %+v, after %+v", before, *after)
				}
			})
		}
	}
}

// The reproduction from the review: reset the super_admin's password as
// roles_admin, then log in as them.
func TestUserMgmt_ReviewReproductionBlocked(t *testing.T) {
	srv, store, jwtSvc := userMgmtFixture(t)
	rr := doAs(t, srv, jwtSvc, store.usersID[3], http.MethodPut, "/api/v1/auth/users/1/password",
		map[string]string{"new_password": "pwned-12345"})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("reset status = %d, want 403", rr.Code)
	}
	login := postJSON(srv.Routes(), "/api/v1/auth/login", map[string]string{"username": "root", "password": "pwned-12345"})
	if login.Code != http.StatusUnauthorized {
		t.Errorf("login with attacker password: status = %d, want 401", login.Code)
	}
}

func TestUserMgmt_LastSuperAdminIsKept(t *testing.T) {
	inactive := false
	dba := string(auth.RoleDBA)
	tests := []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{"demote", http.MethodPut, "/api/v1/auth/users/2", map[string]any{"role": dba}},
		{"deactivate", http.MethodPut, "/api/v1/auth/users/2", map[string]any{"active": inactive}},
		{"delete", http.MethodDelete, "/api/v1/auth/users/2", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			srv, store, jwtSvc := userMgmtFixture(t)
			// "root" is deactivated out of band (directly in the store, as
			// another server process would), leaving "root2" as the last
			// active super_admin. Root's token is refused once the session
			// cache notices; until then the store's own check is what keeps
			// the last super_admin. The cache is warmed first to hold that
			// window open.
			if rr := doAs(t, srv, jwtSvc, store.usersID[1], http.MethodGet, "/api/v1/auth/me", nil); rr.Code != http.StatusOK {
				t.Fatalf("warm-up: status = %d, want 200", rr.Code)
			}
			store.usersID[1].Active = false
			rr := doAs(t, srv, jwtSvc, store.usersID[1], tt.method, tt.path, tt.body)
			if rr.Code != http.StatusBadRequest {
				t.Fatalf("status = %d, want 400; body: %s", rr.Code, rr.Body)
			}
			u, ok := store.usersID[2]
			if !ok || u.Role != string(auth.RoleSuperAdmin) || !u.Active {
				t.Errorf("last super_admin was changed: %+v (present=%v)", u, ok)
			}
		})
	}
}

func TestUserMgmt_SuperAdminCannotDemoteSelfWhenLast(t *testing.T) {
	srv, store, jwtSvc := userMgmtFixture(t)
	store.usersID[2].Active = false
	rr := doAs(t, srv, jwtSvc, store.usersID[1], http.MethodPut, "/api/v1/auth/users/1",
		map[string]any{"role": string(auth.RoleDBA)})
	if rr.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400; body: %s", rr.Code, rr.Body)
	}
	if store.usersID[1].Role != string(auth.RoleSuperAdmin) {
		t.Error("last super_admin demoted themselves")
	}
}

func TestUserMgmt_UnknownUserIs404(t *testing.T) {
	srv, store, jwtSvc := userMgmtFixture(t)
	for _, a := range []struct {
		method, path string
		body         any
	}{
		{http.MethodPut, "/api/v1/auth/users/99", map[string]any{"active": true}},
		{http.MethodDelete, "/api/v1/auth/users/99", nil},
		{http.MethodPut, "/api/v1/auth/users/99/password", map[string]string{"new_password": "long-enough-1"}},
	} {
		rr := doAs(t, srv, jwtSvc, store.usersID[1], a.method, a.path, a.body)
		if rr.Code != http.StatusNotFound {
			t.Errorf("%s %s: status = %d, want 404", a.method, a.path, rr.Code)
		}
	}
}
