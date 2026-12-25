package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/ios9000/PGPulse_01/internal/auth"
	"github.com/ios9000/PGPulse_01/internal/playbook"
)

// memPlaybookStore is an in-memory PlaybookStore for handler tests. Methods
// it does not override come from the no-op store.
type memPlaybookStore struct {
	*playbook.NullPlaybookStore
	mu        sync.Mutex
	playbooks map[int64]*playbook.Playbook
	runs      map[int64]*playbook.Run
	nextID    int64
}

func newMemPlaybookStore() *memPlaybookStore {
	return &memPlaybookStore{
		NullPlaybookStore: playbook.NewNullPlaybookStore(),
		playbooks:         map[int64]*playbook.Playbook{},
		runs:              map[int64]*playbook.Run{},
	}
}

func clonePlaybook(pb *playbook.Playbook) *playbook.Playbook {
	c := *pb
	c.Steps = append([]playbook.Step(nil), pb.Steps...)
	return &c
}

func (m *memPlaybookStore) Create(_ context.Context, pb *playbook.Playbook) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	c := clonePlaybook(pb)
	c.ID = m.nextID
	m.playbooks[c.ID] = c
	return c.ID, nil
}

func (m *memPlaybookStore) Get(_ context.Context, id int64) (*playbook.Playbook, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	pb, ok := m.playbooks[id]
	if !ok {
		return nil, nil
	}
	return clonePlaybook(pb), nil
}

func (m *memPlaybookStore) Update(_ context.Context, pb *playbook.Playbook) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	cur, ok := m.playbooks[pb.ID]
	if !ok {
		return playbook.ErrPlaybookNotFound
	}
	if cur.IsBuiltin {
		return playbook.ErrBuiltinReadOnly
	}
	c := clonePlaybook(pb)
	c.Version = cur.Version + 1
	c.Status = "draft"
	c.IsBuiltin = cur.IsBuiltin
	m.playbooks[pb.ID] = c
	return nil
}

func (m *memPlaybookStore) setStatus(id int64, status string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if pb, ok := m.playbooks[id]; ok {
		pb.Status = status
	}
	return nil
}

func (m *memPlaybookStore) Promote(_ context.Context, id int64) error {
	return m.setStatus(id, "stable")
}

func (m *memPlaybookStore) Deprecate(_ context.Context, id int64) error {
	return m.setStatus(id, "deprecated")
}

func (m *memPlaybookStore) Delete(_ context.Context, id int64) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.playbooks, id)
	return nil
}

func (m *memPlaybookStore) CreateRun(_ context.Context, run *playbook.Run) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.nextID++
	c := *run
	c.ID = m.nextID
	m.runs[c.ID] = &c
	return c.ID, nil
}

func (m *memPlaybookStore) GetRun(_ context.Context, id int64) (*playbook.Run, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run, ok := m.runs[id]
	if !ok {
		return nil, nil
	}
	c := *run
	c.Steps = append([]playbook.RunStep(nil), run.Steps...)
	return &c, nil
}

func (m *memPlaybookStore) UpdateRun(_ context.Context, run *playbook.Run) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if cur, ok := m.runs[run.ID]; ok {
		cur.Status = run.Status
		cur.CurrentStepOrder = run.CurrentStepOrder
	}
	return nil
}

func (m *memPlaybookStore) CreateRunStep(_ context.Context, step *playbook.RunStep) (int64, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run, ok := m.runs[step.RunID]
	if !ok {
		return 0, errors.New("run not found")
	}
	c := *step
	if step.Definition != nil {
		def := *step.Definition
		c.Definition = &def
	}
	run.Steps = append(run.Steps, c)
	return int64(len(run.Steps)), nil
}

func (m *memPlaybookStore) UpdateRunStep(_ context.Context, step *playbook.RunStep) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	run, ok := m.runs[step.RunID]
	if !ok {
		return nil
	}
	for i := range run.Steps {
		if run.Steps[i].StepOrder == step.StepOrder {
			run.Steps[i].Status = step.Status
			run.Steps[i].SQLExecuted = step.SQLExecuted
			run.Steps[i].Error = step.Error
			run.Steps[i].ExecutedBy = step.ExecutedBy
		}
	}
	return nil
}

// transition applies fn to a step whose status is one of from, as the
// conditional UPDATEs of the real store do.
func (m *memPlaybookStore) transition(runID int64, stepOrder int, from []string, fn func(*playbook.RunStep) bool) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	run, ok := m.runs[runID]
	if !ok {
		return false, nil
	}
	for i := range run.Steps {
		if run.Steps[i].StepOrder != stepOrder {
			continue
		}
		for _, st := range from {
			if run.Steps[i].Status == st {
				return fn(&run.Steps[i]), nil
			}
		}
	}
	return false, nil
}

func (m *memPlaybookStore) LockStepForExecution(_ context.Context, runID int64, stepOrder int) (bool, error) {
	return m.transition(runID, stepOrder, []string{"pending", "awaiting_confirmation", "approved"},
		func(rs *playbook.RunStep) bool { rs.Status = "running"; return true })
}

func (m *memPlaybookStore) ResetStepForRetry(_ context.Context, runID int64, stepOrder int) error {
	_, err := m.transition(runID, stepOrder, []string{"failed"}, func(rs *playbook.RunStep) bool {
		rs.Status, rs.Error = "pending", ""
		rs.ConfirmedBy, rs.ConfirmedSQLHash = "", ""
		rs.RequestedBy, rs.ApprovedBy, rs.ApprovedSQLHash = "", "", ""
		return true
	})
	return err
}

func (m *memPlaybookStore) SkipStep(_ context.Context, runID int64, stepOrder int, user string) (bool, error) {
	return m.transition(runID, stepOrder,
		[]string{"pending", "awaiting_confirmation", "pending_approval", "approved", "failed"},
		func(rs *playbook.RunStep) bool { rs.Status, rs.ExecutedBy = "skipped", user; return true })
}

func (m *memPlaybookStore) ConfirmStep(_ context.Context, runID int64, stepOrder int, user, hash string) (bool, error) {
	return m.transition(runID, stepOrder,
		[]string{"pending", "awaiting_confirmation", "pending_approval", "approved"},
		func(rs *playbook.RunStep) bool { rs.ConfirmedBy, rs.ConfirmedSQLHash = user, hash; return true })
}

func (m *memPlaybookStore) RequestStepApproval(_ context.Context, runID int64, stepOrder int, user string) (bool, error) {
	return m.transition(runID, stepOrder, []string{"pending", "awaiting_confirmation", "pending_approval"},
		func(rs *playbook.RunStep) bool {
			rs.Status, rs.RequestedBy = "pending_approval", user
			rs.ApprovedBy, rs.ApprovedSQLHash = "", ""
			return true
		})
}

func (m *memPlaybookStore) ApproveStep(_ context.Context, runID int64, stepOrder int, approver, hash string) (bool, error) {
	return m.transition(runID, stepOrder, []string{"pending_approval"}, func(rs *playbook.RunStep) bool {
		if rs.RequestedBy == "" || rs.RequestedBy == approver {
			return false
		}
		rs.Status, rs.ApprovedBy, rs.ApprovedSQLHash = "approved", approver, hash
		return true
	})
}

// stepOf returns a copy of a run step as stored.
func (m *memPlaybookStore) stepOf(runID int64, stepOrder int) playbook.RunStep {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, rs := range m.runs[runID].Steps {
		if rs.StepOrder == stepOrder {
			return rs
		}
	}
	return playbook.RunStep{}
}

// refusingConnProvider counts connection attempts and refuses them. A step
// that reaches the executor shows up as one attempt; a step stopped by a gate
// shows up as none.
type refusingConnProvider struct {
	mu    sync.Mutex
	calls int
}

func (p *refusingConnProvider) ConnFor(context.Context, string) (*pgx.Conn, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	return nil, errors.New("test: no database")
}

func (p *refusingConnProvider) attempts() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

type pbFixture struct {
	t      *testing.T
	srv    *APIServer
	store  *memPlaybookStore
	conns  *refusingConnProvider
	jwtSvc *auth.JWTService
	users  map[auth.Role]*auth.User
}

func newPBFixture(t *testing.T) *pbFixture {
	t.Helper()
	users := map[auth.Role]*auth.User{}
	var all []*auth.User
	for i, role := range []auth.Role{auth.RoleSuperAdmin, auth.RoleRolesAdmin, auth.RoleDBA, auth.RoleAppAdmin} {
		u := &auth.User{ID: int64(i + 1), Username: string(role), Role: string(role), Active: true}
		users[role] = u
		all = append(all, u)
	}
	jwtSvc := testJWTSvc()
	srv := newAuthTestServer(t, newMockUserStore(all...), jwtSvc)
	store := newMemPlaybookStore()
	conns := &refusingConnProvider{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	srv.SetPlaybooks(store, playbook.NewExecutor(conns, playbook.PlaybookConfig{}, logger), nil)
	return &pbFixture{t: t, srv: srv, store: store, conns: conns, jwtSvc: jwtSvc, users: users}
}

func (f *pbFixture) do(role auth.Role, method, path string, body any) *httptest.ResponseRecorder {
	f.t.Helper()
	token, err := f.jwtSvc.GenerateAccessToken(f.users[role])
	if err != nil {
		f.t.Fatalf("GenerateAccessToken: %v", err)
	}
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			f.t.Fatal(err)
		}
	}
	req := httptest.NewRequest(method, path, &buf)
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	rr := httptest.NewRecorder()
	f.srv.Routes().ServeHTTP(rr, req)
	return rr
}

// seed stores a playbook directly, bypassing the API.
func (f *pbFixture) seed(status string, steps ...playbook.Step) int64 {
	f.t.Helper()
	id, _ := f.store.Create(context.Background(), &playbook.Playbook{
		Slug: "pb", Name: "pb", Status: status, Version: 1, Steps: steps,
	})
	return id
}

func (f *pbFixture) startRun(role auth.Role, playbookID int64) int64 {
	f.t.Helper()
	rr := f.do(role, http.MethodPost, "/api/v1/instances/x/playbooks/"+strconv.FormatInt(playbookID, 10)+"/run", nil)
	if rr.Code != http.StatusCreated {
		f.t.Fatalf("start run: status = %d, body: %s", rr.Code, rr.Body)
	}
	var run playbook.Run
	if err := json.Unmarshal(rr.Body.Bytes(), &run); err != nil {
		f.t.Fatalf("decode run: %v", err)
	}
	return run.ID
}

func (f *pbFixture) execute(role auth.Role, runID int64, step int, body any) (int, map[string]any) {
	f.t.Helper()
	rr := f.do(role, http.MethodPost,
		"/api/v1/playbook-runs/"+strconv.FormatInt(runID, 10)+"/steps/"+strconv.Itoa(step)+"/execute", body)
	var data map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &data)
	return rr.Code, data
}

func pbStep(order int, tier, sql string) playbook.Step {
	return playbook.Step{StepOrder: order, Name: "s", SafetyTier: tier, SQLTemplate: sql}
}

func TestPlaybook_CreateAndUpdateRejectUnknownTier(t *testing.T) {
	for _, tier := range []string{"", "x", "Diagnostic", "DIAGNOSTIC", " diagnostic"} {
		t.Run("tier="+tier, func(t *testing.T) {
			f := newPBFixture(t)
			body := map[string]any{"slug": "poc", "name": "poc", "steps": []map[string]any{
				{"step_order": 1, "name": "s", "safety_tier": tier, "sql_template": "SELECT 1"},
			}}
			if rr := f.do(auth.RoleDBA, http.MethodPost, "/api/v1/playbooks", body); rr.Code != http.StatusBadRequest {
				t.Errorf("create: status = %d, want 400; body: %s", rr.Code, rr.Body)
			}
			id := f.seed("draft", pbStep(1, playbook.TierDiagnostic, "SELECT 1"))
			path := "/api/v1/playbooks/" + strconv.FormatInt(id, 10) + "/"
			if rr := f.do(auth.RoleDBA, http.MethodPut, path, body); rr.Code != http.StatusBadRequest {
				t.Errorf("update: status = %d, want 400; body: %s", rr.Code, rr.Body)
			}
			if got := f.store.playbooks[id].Steps[0].SafetyTier; got != playbook.TierDiagnostic {
				t.Errorf("stored tier changed to %q", got)
			}
		})
	}
}

func TestPlaybook_MutationsNeedInstanceManagement(t *testing.T) {
	valid := map[string]any{"slug": "p", "name": "p", "steps": []map[string]any{
		{"step_order": 1, "name": "s", "safety_tier": "diagnostic", "sql_template": "SELECT 1"},
	}}
	tests := []struct {
		role auth.Role
		want bool
	}{
		{auth.RoleSuperAdmin, true},
		{auth.RoleDBA, true},
		{auth.RoleAppAdmin, false},
		{auth.RoleRolesAdmin, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.role), func(t *testing.T) {
			check := func(name string, rr *httptest.ResponseRecorder) {
				t.Helper()
				allowed := rr.Code != http.StatusForbidden
				if allowed != tt.want {
					t.Errorf("%s: status = %d, allowed = %v, want allowed = %v", name, rr.Code, allowed, tt.want)
				}
			}
			f := newPBFixture(t)
			check("create", f.do(tt.role, http.MethodPost, "/api/v1/playbooks", valid))
			id := f.seed("draft", pbStep(1, playbook.TierDiagnostic, "SELECT 1"))
			base := "/api/v1/playbooks/" + strconv.FormatInt(id, 10)
			check("update", f.do(tt.role, http.MethodPut, base+"/", valid))
			check("promote", f.do(tt.role, http.MethodPost, base+"/promote", nil))
			check("deprecate", f.do(tt.role, http.MethodPost, base+"/deprecate", nil))
			check("delete", f.do(tt.role, http.MethodDelete, base+"/", nil))
		})
	}
}

func TestPlaybook_CreateIgnoresIsBuiltin(t *testing.T) {
	f := newPBFixture(t)
	rr := f.do(auth.RoleDBA, http.MethodPost, "/api/v1/playbooks",
		map[string]any{"slug": "p", "name": "p", "is_builtin": true})
	if rr.Code != http.StatusCreated {
		t.Fatalf("status = %d, body: %s", rr.Code, rr.Body)
	}
	for _, pb := range f.store.playbooks {
		if pb.IsBuiltin {
			t.Error("is_builtin was accepted from the request body")
		}
	}
}

func TestPlaybook_BuiltinIsReadOnly(t *testing.T) {
	f := newPBFixture(t)
	id := f.seed("stable", pbStep(1, playbook.TierDiagnostic, "SELECT 1"))
	f.store.playbooks[id].IsBuiltin = true
	rr := f.do(auth.RoleSuperAdmin, http.MethodPut, "/api/v1/playbooks/"+strconv.FormatInt(id, 10)+"/",
		map[string]any{"name": "p", "steps": []map[string]any{
			{"step_order": 1, "name": "s", "safety_tier": "diagnostic", "sql_template": "SELECT pg_terminate_backend(1)"},
		}})
	if rr.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403; body: %s", rr.Code, rr.Body)
	}
	if got := f.store.playbooks[id].Steps[0].SQLTemplate; got != "SELECT 1" {
		t.Errorf("built-in SQL changed to %q", got)
	}
}

func TestPlaybook_OnlyStablePlaybooksRun(t *testing.T) {
	for _, status := range []string{"draft", "deprecated", ""} {
		t.Run("status="+status, func(t *testing.T) {
			f := newPBFixture(t)
			id := f.seed(status, pbStep(1, playbook.TierDiagnostic, "SELECT 1"))
			rr := f.do(auth.RoleSuperAdmin, http.MethodPost,
				"/api/v1/instances/x/playbooks/"+strconv.FormatInt(id, 10)+"/run", nil)
			if rr.Code != http.StatusConflict {
				t.Errorf("status = %d, want 409; body: %s", rr.Code, rr.Body)
			}
			if len(f.store.runs) != 0 {
				t.Error("a run was created")
			}
		})
	}
}

// Which role may execute which tier. "reached" means the executor was called.
func TestPlaybook_ExecuteGates(t *testing.T) {
	confirmed := map[string]bool{"confirmed": true}
	tests := []struct {
		name        string
		tier        string
		role        auth.Role
		body        any
		wantStatus  string
		wantReached bool
	}{
		{"diagnostic as app_admin", playbook.TierDiagnostic, auth.RoleAppAdmin, nil, "", true},
		{"diagnostic as roles_admin", playbook.TierDiagnostic, auth.RoleRolesAdmin, nil, "", true},
		{"remediate as app_admin, confirmed", playbook.TierRemediate, auth.RoleAppAdmin, confirmed, "awaiting_approval", false},
		{"remediate as roles_admin, confirmed", playbook.TierRemediate, auth.RoleRolesAdmin, confirmed, "awaiting_approval", false},
		{"remediate as dba, not confirmed", playbook.TierRemediate, auth.RoleDBA, nil, "awaiting_confirmation", false},
		{"remediate as dba, confirmed", playbook.TierRemediate, auth.RoleDBA, confirmed, "", true},
		{"dangerous as app_admin, confirmed", playbook.TierDangerous, auth.RoleAppAdmin, confirmed, "awaiting_approval", false},
		{"dangerous as dba, not confirmed", playbook.TierDangerous, auth.RoleDBA, nil, "awaiting_approval", false},
		// Without a recorded approval a dangerous step runs for nobody.
		{"dangerous as dba, not approved", playbook.TierDangerous, auth.RoleDBA, confirmed, "awaiting_approval", false},
		{"dangerous as super_admin, not approved", playbook.TierDangerous, auth.RoleSuperAdmin, confirmed, "awaiting_approval", false},
		{"external as app_admin", playbook.TierExternal, auth.RoleAppAdmin, nil, "manual_action", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newPBFixture(t)
			id := f.seed("stable", pbStep(1, tt.tier, "SELECT pg_terminate_backend(1)"))
			runID := f.startRun(tt.role, id)
			code, data := f.execute(tt.role, runID, 1, tt.body)
			if code != http.StatusOK {
				t.Fatalf("status = %d", code)
			}
			if got, _ := data["status"].(string); got != tt.wantStatus {
				t.Errorf("response status = %q, want %q", got, tt.wantStatus)
			}
			if reached := f.conns.attempts() == 1; reached != tt.wantReached {
				t.Errorf("executor reached = %v, want %v", reached, tt.wantReached)
			}
		})
	}
}

// A step with an unknown tier that is already in the database (written before
// validation existed) must not start, and must not execute if a run holds it.
func TestPlaybook_UnknownTierNeverExecutes(t *testing.T) {
	for _, tier := range []string{"", "x", "Diagnostic"} {
		t.Run("tier="+tier, func(t *testing.T) {
			f := newPBFixture(t)
			id := f.seed("stable", pbStep(1, tier, "SELECT pg_terminate_backend(1)"))
			rr := f.do(auth.RoleSuperAdmin, http.MethodPost,
				"/api/v1/instances/x/playbooks/"+strconv.FormatInt(id, 10)+"/run", nil)
			if rr.Code != http.StatusConflict {
				t.Errorf("start run: status = %d, want 409", rr.Code)
			}

			// Force a run that pins the bad step, as an old row would.
			ctx := context.Background()
			runID, _ := f.store.CreateRun(ctx, &playbook.Run{PlaybookID: id, PlaybookVersion: 1, InstanceID: "x", Status: "in_progress"})
			def := pbStep(1, tier, "SELECT pg_terminate_backend(1)")
			_, _ = f.store.CreateRunStep(ctx, &playbook.RunStep{RunID: runID, StepOrder: 1, Status: "pending", Definition: &def})
			code, _ := f.execute(auth.RoleSuperAdmin, runID, 1, map[string]bool{"confirmed": true})
			if code != http.StatusConflict {
				t.Errorf("execute: status = %d, want 409", code)
			}
			if f.conns.attempts() != 0 {
				t.Error("executor was reached for an unknown tier")
			}
		})
	}
}

// Finding 3.4: the SQL shown for confirmation is the SQL of the run, and an
// edit of the playbook between "show" and "execute" stops the run.
func TestPlaybook_StepsArePinnedToTheRun(t *testing.T) {
	f := newPBFixture(t)
	const original = "SELECT pg_reload_conf()"
	id := f.seed("stable", pbStep(1, playbook.TierRemediate, original))
	runID := f.startRun(auth.RoleDBA, id)

	_, data := f.execute(auth.RoleDBA, runID, 1, nil)
	if data["sql"] != original {
		t.Fatalf("shown SQL = %v, want the original", data["sql"])
	}

	// Another user replaces the step and the playbook is promoted again.
	swapped := map[string]any{"name": "pb", "steps": []map[string]any{
		{"step_order": 1, "name": "s", "safety_tier": "remediate", "sql_template": "SELECT pg_terminate_backend(pid) FROM pg_stat_activity"},
	}}
	base := "/api/v1/playbooks/" + strconv.FormatInt(id, 10)
	if rr := f.do(auth.RoleSuperAdmin, http.MethodPut, base+"/", swapped); rr.Code != http.StatusOK {
		t.Fatalf("update: status = %d, body: %s", rr.Code, rr.Body)
	}
	if rr := f.do(auth.RoleSuperAdmin, http.MethodPost, base+"/promote", nil); rr.Code != http.StatusOK {
		t.Fatalf("promote: status = %d", rr.Code)
	}

	// The run view still shows the pinned SQL.
	rr := f.do(auth.RoleDBA, http.MethodGet, "/api/v1/playbook-runs/"+strconv.FormatInt(runID, 10)+"/", nil)
	var view struct {
		Playbook playbook.Playbook `json:"playbook"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &view); err != nil {
		t.Fatal(err)
	}
	if len(view.Playbook.Steps) != 1 || view.Playbook.Steps[0].SQLTemplate != original {
		t.Errorf("run view steps = %+v, want the pinned original", view.Playbook.Steps)
	}

	code, _ := f.execute(auth.RoleDBA, runID, 1, map[string]bool{"confirmed": true})
	if code != http.StatusConflict {
		t.Errorf("execute after edit: status = %d, want 409", code)
	}
	if f.conns.attempts() != 0 {
		t.Error("executor was reached after the playbook changed")
	}
}

func TestPlaybook_PinnedSQLIsWhatExecutes(t *testing.T) {
	f := newPBFixture(t)
	const original = "SELECT 1"
	id := f.seed("stable", pbStep(1, playbook.TierDiagnostic, original))
	runID := f.startRun(auth.RoleAppAdmin, id)
	// The stored playbook is altered behind the API without a version bump.
	f.store.playbooks[id].Steps[0].SQLTemplate = "SELECT pg_terminate_backend(1)"

	_, data := f.execute(auth.RoleAppAdmin, runID, 1, nil)
	result, _ := data["step_result"].(map[string]any)
	if result["sql_executed"] != original {
		t.Errorf("sql_executed = %v, want the pinned original", result["sql_executed"])
	}
}

func TestPlaybook_DeprecatedOrFinishedRunsStop(t *testing.T) {
	t.Run("deprecated playbook", func(t *testing.T) {
		f := newPBFixture(t)
		id := f.seed("stable", pbStep(1, playbook.TierDiagnostic, "SELECT 1"))
		runID := f.startRun(auth.RoleDBA, id)
		_ = f.store.Deprecate(context.Background(), id)
		if code, _ := f.execute(auth.RoleDBA, runID, 1, nil); code != http.StatusConflict {
			t.Errorf("status = %d, want 409", code)
		}
	})
	t.Run("abandoned run", func(t *testing.T) {
		f := newPBFixture(t)
		id := f.seed("stable", pbStep(1, playbook.TierDiagnostic, "SELECT 1"))
		runID := f.startRun(auth.RoleDBA, id)
		f.store.runs[runID].Status = "abandoned"
		if code, _ := f.execute(auth.RoleDBA, runID, 1, nil); code != http.StatusConflict {
			t.Errorf("status = %d, want 409", code)
		}
	})
	t.Run("run without pinned steps", func(t *testing.T) {
		f := newPBFixture(t)
		id := f.seed("stable", pbStep(1, playbook.TierDiagnostic, "SELECT 1"))
		runID := f.startRun(auth.RoleDBA, id)
		f.store.runs[runID].Steps[0].Definition = nil
		if code, _ := f.execute(auth.RoleDBA, runID, 1, nil); code != http.StatusConflict {
			t.Errorf("status = %d, want 409", code)
		}
	})
}
