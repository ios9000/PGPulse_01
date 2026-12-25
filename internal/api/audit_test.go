package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/ios9000/PGPulse_01/internal/audit"
	"github.com/ios9000/PGPulse_01/internal/auth"
	"github.com/ios9000/PGPulse_01/internal/playbook"
)

// memAuditStore is an in-memory audit.Store. With fail set, Record refuses.
type memAuditStore struct {
	mu      sync.Mutex
	entries []audit.Entry
	fail    bool
}

func (m *memAuditStore) Record(_ context.Context, e audit.Entry) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.fail {
		return errors.New("test: audit store down")
	}
	m.entries = append(m.entries, e)
	return nil
}

func (m *memAuditStore) List(_ context.Context, _ audit.ListOpts) ([]audit.Entry, int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]audit.Entry(nil), m.entries...), len(m.entries), nil
}

func (m *memAuditStore) all() []audit.Entry {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]audit.Entry(nil), m.entries...)
}

func newAuditFixture(t *testing.T) (*pbFixture, *memAuditStore) {
	t.Helper()
	f := newPBFixture(t)
	store := &memAuditStore{}
	f.srv.SetAuditStore(store)
	return f, store
}

func stepPath(runID int64, step int, action string) string {
	return "/api/v1/playbook-runs/" + strconv.FormatInt(runID, 10) + "/steps/" + strconv.Itoa(step) + "/" + action
}

func TestAudit_MutationWritesAttemptAndResult(t *testing.T) {
	f, store := newAuditFixture(t)
	id := f.seed("stable", pbStep(1, playbook.TierDiagnostic, "SELECT 1"))
	runID := f.startRun(auth.RoleDBA, id)
	if rr := f.do(auth.RoleDBA, http.MethodPost, stepPath(runID, 1, "skip"), nil); rr.Code != http.StatusOK {
		t.Fatalf("skip: status = %d, body: %s", rr.Code, rr.Body)
	}

	got := store.all()
	if len(got) != 4 {
		t.Fatalf("audit entries = %d, want 4 (attempt and result for two requests): %+v", len(got), got)
	}
	attempt, result := got[2], got[3]
	if attempt.Phase != audit.PhaseAttempt || result.Phase != audit.PhaseResult {
		t.Errorf("phases = %q, %q", attempt.Phase, result.Phase)
	}
	// The route is behind two sub-routers; the pattern has to be complete
	// already on the attempt row, which is written before the handler runs.
	const wantAction = "POST /api/v1/playbook-runs/{runId}/steps/{stepOrder}/skip"
	for _, e := range []audit.Entry{attempt, result} {
		if e.Action != wantAction {
			t.Errorf("%s action = %q, want %q", e.Phase, e.Action, wantAction)
		}
		if e.Username != "dba" || e.Role != "dba" || e.UserID != f.users[auth.RoleDBA].ID {
			t.Errorf("%s user = %q/%q/%d", e.Phase, e.Username, e.Role, e.UserID)
		}
		if e.Target != stepPath(runID, 1, "skip") {
			t.Errorf("%s target = %q", e.Phase, e.Target)
		}
		if e.RequestID == "" || e.RequestID != attempt.RequestID {
			t.Errorf("%s request_id = %q, attempt has %q", e.Phase, e.RequestID, attempt.RequestID)
		}
		if e.SourceIP == "" {
			t.Errorf("%s has no source IP", e.Phase)
		}
	}
	if result.Result != audit.ResultOK || result.HTTPStatus != http.StatusOK {
		t.Errorf("result = %q/%d, want ok/200", result.Result, result.HTTPStatus)
	}
	if result.Summary["safety_tier"] != playbook.TierDiagnostic {
		t.Errorf("result summary = %v, want the step's tier", result.Summary)
	}
	if run := got[1]; run.InstanceID != "x" {
		t.Errorf("start-run instance_id = %q, want x", run.InstanceID)
	}
}

func TestAudit_ReadsAreNotRecorded(t *testing.T) {
	f, store := newAuditFixture(t)
	if rr := f.do(auth.RoleDBA, http.MethodGet, "/api/v1/playbooks", nil); rr.Code != http.StatusOK {
		t.Fatalf("status = %d", rr.Code)
	}
	if n := len(store.all()); n != 0 {
		t.Errorf("audit entries after a GET = %d, want 0", n)
	}
}

func TestAudit_RefusedAttemptIsRecordedAsDenied(t *testing.T) {
	f, store := newAuditFixture(t)
	rr := f.do(auth.RoleAppAdmin, http.MethodPost, "/api/v1/playbooks",
		playbook.Playbook{Slug: "p", Name: "p", Steps: []playbook.Step{pbStep(1, playbook.TierDiagnostic, "SELECT 1")}})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", rr.Code)
	}
	got := store.all()
	if len(got) != 2 {
		t.Fatalf("audit entries = %d, want 2", len(got))
	}
	if got[1].Result != audit.ResultDenied || got[1].Username != "app_admin" {
		t.Errorf("result row = %+v, want denied for app_admin", got[1])
	}
}

// Nothing changes without a record: if the attempt row cannot be written the
// handler does not run.
func TestAudit_FailsClosedWhenStoreIsDown(t *testing.T) {
	f, store := newAuditFixture(t)
	store.fail = true
	rr := f.do(auth.RoleDBA, http.MethodPost, "/api/v1/playbooks",
		playbook.Playbook{Slug: "p", Name: "p", Steps: []playbook.Step{pbStep(1, playbook.TierDiagnostic, "SELECT 1")}})
	if rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503; body: %s", rr.Code, rr.Body)
	}
	if n := len(f.store.playbooks); n != 0 {
		t.Errorf("playbooks created = %d, want 0", n)
	}
}

// A step that fails is reported in a 200 body; the audit row still says error.
func TestAudit_FailedStepIsAnErrorDespiteHTTP200(t *testing.T) {
	f, store := newAuditFixture(t)
	id := f.seed("stable", pbStep(1, playbook.TierDiagnostic, "SELECT 1"))
	runID := f.startRun(auth.RoleDBA, id)
	if code, _ := f.execute(auth.RoleDBA, runID, 1, nil); code != http.StatusOK {
		t.Fatalf("status = %d", code)
	}
	got := store.all()
	last := got[len(got)-1]
	if last.Result != audit.ResultError || last.Error == "" || last.HTTPStatus != http.StatusOK {
		t.Errorf("result row = %+v, want error with HTTP 200", last)
	}
	if last.Summary["sql_sha256"] != sqlSHA256("SELECT 1") {
		t.Errorf("summary = %v, want the SQL hash", last.Summary)
	}
}

func TestAudit_UserChangesNameTheTarget(t *testing.T) {
	f, store := newAuditFixture(t)
	target := f.users[auth.RoleAppAdmin]
	rr := f.do(auth.RoleSuperAdmin, http.MethodPut, "/api/v1/auth/users/"+strconv.FormatInt(target.ID, 10)+"/password",
		map[string]string{"new_password": "a-new-password"})
	if rr.Code != http.StatusOK {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body)
	}
	got := store.all()
	last := got[len(got)-1]
	if last.Summary["target_username"] != "app_admin" || last.Username != "super_admin" {
		t.Errorf("result row = %+v", last)
	}
	raw, _ := json.Marshal(got)
	if strings.Contains(string(raw), "a-new-password") {
		t.Error("the new password reached the audit trail")
	}
}

func TestAuditLog_OnlySuperAdminReads(t *testing.T) {
	f, _ := newAuditFixture(t)
	f.do(auth.RoleDBA, http.MethodPost, "/api/v1/playbook-runs/1/abandon", nil)
	for role, want := range map[auth.Role]int{
		auth.RoleSuperAdmin: http.StatusOK,
		auth.RoleRolesAdmin: http.StatusForbidden,
		auth.RoleDBA:        http.StatusForbidden,
		auth.RoleAppAdmin:   http.StatusForbidden,
	} {
		rr := f.do(role, http.MethodGet, "/api/v1/audit-log", nil)
		if rr.Code != want {
			t.Errorf("%s: status = %d, want %d", role, rr.Code, want)
		}
		if want != http.StatusOK {
			continue
		}
		var body struct {
			Data []audit.Entry  `json:"data"`
			Meta map[string]any `json:"meta"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
			t.Fatal(err)
		}
		if len(body.Data) != 2 || body.Meta["total"] != float64(2) {
			t.Errorf("entries = %d, meta = %v, want 2", len(body.Data), body.Meta)
		}
	}
	rr := f.do(auth.RoleSuperAdmin, http.MethodGet, "/api/v1/audit-log?from=yesterday", nil)
	if rr.Code != http.StatusBadRequest {
		t.Errorf("bad from: status = %d, want 400", rr.Code)
	}
}

func TestAuditLog_UnauthenticatedIs401(t *testing.T) {
	f, store := newAuditFixture(t)
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		rr := httptest.NewRecorder()
		f.srv.Routes().ServeHTTP(rr, httptest.NewRequest(method, "/api/v1/audit-log", nil))
		if method == http.MethodGet && rr.Code != http.StatusUnauthorized {
			t.Errorf("GET status = %d, want 401", rr.Code)
		}
		if rr.Code == http.StatusOK {
			t.Errorf("%s without a token succeeded", method)
		}
	}
	if n := len(store.all()); n != 0 {
		t.Errorf("audit entries = %d, want 0", n)
	}
}

// Without persistent storage the audit trail goes to the configured logger,
// and the request log line names the caller.
func TestAudit_NoStoreLogsAndRequestLogNamesUser(t *testing.T) {
	f := newPBFixture(t)
	var buf bytes.Buffer
	f.srv.logger = slog.New(slog.NewJSONHandler(&buf, nil))
	if rr := f.do(auth.RoleDBA, http.MethodPost, "/api/v1/playbook-runs/1/abandon", nil); rr.Code != http.StatusNotFound {
		t.Fatalf("status = %d", rr.Code)
	}
	var auditLines, requestLine int
	for _, line := range strings.Split(strings.TrimSpace(buf.String()), "\n") {
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatalf("log line %q: %v", line, err)
		}
		switch rec["msg"] {
		case "audit":
			auditLines++
			if rec["user"] != "dba" {
				t.Errorf("audit line user = %v", rec["user"])
			}
		case "http request":
			requestLine++
			if rec["user"] != "dba" || rec["role"] != "dba" {
				t.Errorf("request line user/role = %v/%v, want dba/dba", rec["user"], rec["role"])
			}
		}
	}
	if auditLines != 2 || requestLine != 1 {
		t.Errorf("audit lines = %d, request lines = %d, want 2 and 1", auditLines, requestLine)
	}
	if rr := f.do(auth.RoleSuperAdmin, http.MethodGet, "/api/v1/audit-log", nil); rr.Code != http.StatusServiceUnavailable {
		t.Errorf("audit-log without a store: status = %d, want 503", rr.Code)
	}
}

func TestSessionGuard(t *testing.T) {
	client := sessionTarget{Username: "app", ApplicationName: "psql", BackendType: "client backend"}
	own := client
	own.ApplicationName = "pgpulse_orchestrator"
	walsender := sessionTarget{Username: "repl", BackendType: "walsender"}
	super := client
	super.IsSuperuser = true

	tests := []struct {
		name    string
		target  sessionTarget
		forced  bool
		refused bool
	}{
		{"client backend", client, false, false},
		{"PGPulse's own connection", own, false, true},
		{"PGPulse's own connection, forced", own, true, false},
		{"walsender", walsender, false, true},
		{"walsender, forced", walsender, true, false},
		{"superuser", super, false, true},
		{"superuser, forced", super, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := sessionGuard(tt.target, tt.forced); (got != "") != tt.refused {
				t.Errorf("sessionGuard = %q, refused want %v", got, tt.refused)
			}
		})
	}
}

// force is checked before anything else, so the refusal does not depend on a
// database connection.
func TestSessionAction_ForceNeedsSuperAdmin(t *testing.T) {
	f, store := newAuditFixture(t)
	rr := f.do(auth.RoleDBA, http.MethodPost, "/api/v1/instances/x/sessions/42/terminate",
		map[string]any{"force": true, "reason": "stuck"})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body: %s", rr.Code, rr.Body)
	}
	got := store.all()
	last := got[len(got)-1]
	if last.Result != audit.ResultDenied || last.Summary["pid"] != 42 || last.InstanceID != "x" {
		t.Errorf("result row = %+v", last)
	}
}
