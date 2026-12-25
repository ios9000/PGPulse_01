package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ios9000/PGPulse_01/internal/auth"
)

// testBusyError has the InstanceBusy method the orchestrator's error has.
type testBusyError struct{}

func (testBusyError) Error() string      { return "test: busy" }
func (testBusyError) InstanceBusy() bool { return true }

// fixedErrConnProvider fails every call with err.
type fixedErrConnProvider struct{ err error }

func (p fixedErrConnProvider) ReadConnFor(context.Context, string) (*pgxpool.Conn, error) {
	return nil, p.err
}

func (p fixedErrConnProvider) ConnFor(context.Context, string) (*pgx.Conn, error) {
	return nil, p.err
}

func (p fixedErrConnProvider) ConnForDB(context.Context, string, string) (*pgx.Conn, error) {
	return nil, p.err
}

func TestIsInstanceBusy(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"plain", errors.New("connect failed"), false},
		{"busy", testBusyError{}, true},
		{"wrapped busy", fmt.Errorf("cannot connect to instance x: %w", testBusyError{}), true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := isInstanceBusy(tt.err); got != tt.want {
				t.Errorf("isInstanceBusy(%v) = %v, want %v", tt.err, got, tt.want)
			}
		})
	}
}

// Review finding 7.2: when the per-instance connection limit is reached, the
// routes that reach a monitored instance answer 503 with Retry-After instead
// of opening one more connection. Other connection failures stay 502.
func TestInstanceRoutes_ConnectionLimitAnswers503(t *testing.T) {
	dba := &auth.User{ID: 1, Username: "dba", Role: string(auth.RoleDBA), Active: true}
	jwtSvc := testJWTSvc()
	token, err := jwtSvc.GenerateAccessToken(dba)
	if err != nil {
		t.Fatal(err)
	}

	paths := []string{
		"/api/v1/instances/x/activity/wait-events",
		"/api/v1/instances/x/activity/long-transactions",
		"/api/v1/instances/x/activity/locks",
		"/api/v1/instances/x/activity/progress",
		"/api/v1/instances/x/activity/statements",
		"/api/v1/instances/x/replication",
		"/api/v1/instances/x/logical-replication",
	}

	tests := []struct {
		name       string
		err        error
		wantStatus int
		wantRetry  bool
	}{
		{"limit reached", testBusyError{}, http.StatusServiceUnavailable, true},
		{"connect failure", errors.New("test: no database"), http.StatusBadGateway, false},
	}
	for _, tt := range tests {
		srv := newAuthTestServer(t, newMockUserStore(dba), jwtSvc)
		srv.SetConnProvider(fixedErrConnProvider{err: tt.err})
		routes := srv.Routes()
		for _, path := range paths {
			t.Run(tt.name+" "+path, func(t *testing.T) {
				req := httptest.NewRequest(http.MethodGet, path, nil)
				req.Header.Set("Authorization", "Bearer "+token)
				rr := httptest.NewRecorder()
				routes.ServeHTTP(rr, req)
				if rr.Code != tt.wantStatus {
					t.Fatalf("status = %d, want %d; body = %s", rr.Code, tt.wantStatus, rr.Body.String())
				}
				if got := rr.Header().Get("Retry-After") != ""; got != tt.wantRetry {
					t.Errorf("Retry-After present = %v, want %v", got, tt.wantRetry)
				}
			})
		}
	}
}
