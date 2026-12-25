//go:build integration

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/ios9000/PGPulse_01/internal/audit"
	"github.com/ios9000/PGPulse_01/internal/auth"
)

// monConnProvider opens connections as the monitoring role.
type monConnProvider struct{ cfg *pgx.ConnConfig }

func (p monConnProvider) ConnFor(ctx context.Context, _ string) (*pgx.Conn, error) {
	return pgx.ConnectConfig(ctx, p.cfg.Copy())
}

// ReadConnFor is not used by the session actions under test.
func (p monConnProvider) ReadConnFor(context.Context, string) (*pgxpool.Conn, error) {
	return nil, errors.New("monConnProvider: pooled reads are not provided")
}

func (p monConnProvider) ConnForDB(ctx context.Context, id, _ string) (*pgx.Conn, error) {
	return p.ConnFor(ctx, id)
}

// victim opens a session as role "app" with the given application_name and
// returns it with its backend PID.
func victim(t *testing.T, dsn, appName string) (*pgx.Conn, int) {
	t.Helper()
	ctx := context.Background()
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal(err)
	}
	cfg.User, cfg.Password = "app", "app"
	cfg.RuntimeParams["application_name"] = appName
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		t.Fatalf("connect victim: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(ctx) })
	var pid int
	if err := conn.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return conn, pid
}

// Finding 4.1 against a real server, as the monitoring role: the target is on
// record before the signal, the guards hold, and errors come back as errors.
func TestSessionAction_AuditAndGuards(t *testing.T) {
	admin, dsn := setupExplainConnDSN(t)
	ctx := context.Background()
	mon := monitorConn(t, admin, dsn)
	if _, err := admin.Exec(ctx, "CREATE ROLE app LOGIN PASSWORD 'app'"); err != nil {
		t.Fatal(err)
	}

	f, store := newAuditFixture(t)
	f.srv.SetConnProvider(monConnProvider{cfg: mon.Config()})
	post := func(role auth.Role, pid int, action string, body any) (int, string) {
		t.Helper()
		rr := f.do(role, http.MethodPost, "/api/v1/instances/x/sessions/"+strconv.Itoa(pid)+"/"+action, body)
		return rr.Code, rr.Body.String()
	}
	alive := func(c *pgx.Conn) bool {
		qctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		var one int
		return c.QueryRow(qctx, "SELECT 1").Scan(&one) == nil
	}
	lastOf := func(phase string) audit.Entry {
		t.Helper()
		all := store.all()
		for i := len(all) - 1; i >= 0; i-- {
			if all[i].Phase == phase {
				return all[i]
			}
		}
		t.Fatalf("no %s row", phase)
		return audit.Entry{}
	}

	// An ordinary client session is terminated, with its identity on record.
	conn, pid := victim(t, dsn, "billing-api")
	code, body := post(auth.RoleDBA, pid, "terminate", map[string]any{"reason": "blocking the nightly load"})
	if code != http.StatusOK {
		t.Fatalf("terminate: status = %d; %s", code, body)
	}
	var resp struct {
		Data sessionActionResponse `json:"data"`
	}
	if err := json.Unmarshal([]byte(body), &resp); err != nil || !resp.Data.Success {
		t.Fatalf("terminate response = %s (%v)", body, err)
	}
	if alive(conn) {
		t.Error("the session survived terminate")
	}
	detail := lastOf(audit.PhaseDetail)
	if detail.Summary["usename"] != "app" || detail.Summary["application_name"] != "billing-api" ||
		detail.Summary["backend_type"] != "client backend" || detail.Summary["reason"] != "blocking the nightly load" ||
		detail.Username != "dba" {
		t.Errorf("detail row = %+v", detail)
	}
	if res := lastOf(audit.PhaseResult); res.Result != audit.ResultOK || res.Summary["signal_sent"] != true {
		t.Errorf("result row = %+v", res)
	}

	// PGPulse's own connections are protected, unless a super_admin forces it.
	own, ownPID := victim(t, dsn, "pgpulse_orchestrator")
	if code, body := post(auth.RoleDBA, ownPID, "terminate", nil); code != http.StatusForbidden {
		t.Fatalf("terminate a pgpulse_ session: status = %d, want 403; %s", code, body)
	}
	if !alive(own) {
		t.Fatal("a protected session was terminated")
	}
	if d := lastOf(audit.PhaseDetail); d.Summary["refused"] == nil || d.Summary["application_name"] != "pgpulse_orchestrator" {
		t.Errorf("refusal detail row = %+v", d)
	}
	if code, body := post(auth.RoleSuperAdmin, ownPID, "terminate", map[string]any{"force": true}); code != http.StatusOK {
		t.Fatalf("forced terminate: status = %d; %s", code, body)
	}
	if alive(own) {
		t.Error("the session survived a forced terminate")
	}

	// A superuser session is never signalled, forced or not.
	var adminPID int
	if err := admin.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&adminPID); err != nil {
		t.Fatal(err)
	}
	if code, _ := post(auth.RoleSuperAdmin, adminPID, "terminate", map[string]any{"force": true}); code != http.StatusForbidden {
		t.Errorf("terminate a superuser session: status = %d, want 403", code)
	}
	if !alive(admin) {
		t.Fatal("the superuser session was terminated")
	}

	// A background process is not a client backend.
	var bgPID int
	if err := admin.QueryRow(ctx, "SELECT pid FROM pg_stat_activity WHERE backend_type = 'checkpointer'").Scan(&bgPID); err != nil {
		t.Fatal(err)
	}
	if code, _ := post(auth.RoleDBA, bgPID, "cancel", nil); code != http.StatusForbidden {
		t.Errorf("cancel the checkpointer: status = %d, want 403", code)
	}

	// A PID that is gone is 404, not "success: false" with HTTP 200.
	if code, _ := post(auth.RoleDBA, pid, "cancel", nil); code != http.StatusNotFound {
		t.Errorf("cancel a finished session: status = %d, want 404", code)
	}

	// Without the audit record nothing is signalled.
	keep, keepPID := victim(t, dsn, "reporting")
	store.mu.Lock()
	n := len(store.entries)
	store.mu.Unlock()
	failing := &failAfter{memAuditStore: store, allow: n + 1} // the attempt row passes, the detail row does not
	f.srv.SetAuditStore(failing)
	if code, body := post(auth.RoleDBA, keepPID, "terminate", nil); code != http.StatusServiceUnavailable {
		t.Errorf("terminate with a failing audit store: status = %d, want 503; %s", code, body)
	}
	if !alive(keep) {
		t.Error("a session was terminated without an audit record")
	}
}

// failAfter lets the first allow entries through and refuses the rest.
type failAfter struct {
	*memAuditStore
	allow int
}

func (s *failAfter) Record(ctx context.Context, e audit.Entry) error {
	s.mu.Lock()
	full := len(s.entries) >= s.allow
	s.mu.Unlock()
	if full {
		s.memAuditStore.mu.Lock()
		s.memAuditStore.fail = true
		s.memAuditStore.mu.Unlock()
	}
	return s.memAuditStore.Record(ctx, e)
}
