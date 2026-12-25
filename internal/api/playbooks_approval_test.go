package api

import (
	"net/http"
	"testing"

	"github.com/ios9000/PGPulse_01/internal/auth"
	"github.com/ios9000/PGPulse_01/internal/playbook"
)

const dangerousSQL = "SELECT pg_terminate_backend(1)"

func (f *pbFixture) stepAction(role auth.Role, runID int64, action string) (int, string) {
	f.t.Helper()
	rr := f.do(role, http.MethodPost, stepPath(runID, 1, action), nil)
	return rr.Code, rr.Body.String()
}

func (f *pbFixture) dangerousRun(role auth.Role) int64 {
	f.t.Helper()
	return f.startRun(role, f.seed("stable", pbStep(1, playbook.TierDangerous, dangerousSQL)))
}

// Finding 2.2 / 4.2: a dangerous step runs only with a recorded approval by a
// second user, for exactly the SQL that is pinned to the run.
func TestPlaybook_DangerousStepNeedsSecondPersonApproval(t *testing.T) {
	confirmed := map[string]bool{"confirmed": true}
	f := newPBFixture(t)
	runID := f.dangerousRun(auth.RoleDBA)

	// Approving before anyone asked changes nothing.
	if code, body := f.stepAction(auth.RoleSuperAdmin, runID, "approve"); code != http.StatusConflict {
		t.Fatalf("approve without request: status = %d, want 409; %s", code, body)
	}
	if code, body := f.stepAction(auth.RoleDBA, runID, "request-approval"); code != http.StatusOK {
		t.Fatalf("request-approval: status = %d; %s", code, body)
	}
	// Requested but not approved: the step cannot be locked or run.
	if _, data := f.execute(auth.RoleDBA, runID, 1, confirmed); data["status"] != "awaiting_approval" {
		t.Errorf("execute while pending approval: %v", data)
	}
	// The requester cannot approve their own request.
	if code, body := f.stepAction(auth.RoleDBA, runID, "approve"); code != http.StatusForbidden {
		t.Fatalf("self-approval: status = %d, want 403; %s", code, body)
	}
	if f.conns.attempts() != 0 {
		t.Fatal("executor was reached before approval")
	}

	if code, body := f.stepAction(auth.RoleSuperAdmin, runID, "approve"); code != http.StatusOK {
		t.Fatalf("approve: status = %d; %s", code, body)
	}
	rs := f.store.stepOf(runID, 1)
	if rs.Status != "approved" || rs.RequestedBy != "dba" || rs.ApprovedBy != "super_admin" ||
		rs.ApprovedSQLHash != sqlSHA256(dangerousSQL) {
		t.Errorf("approval record = %+v", rs)
	}

	// Approved, but the executor still has to confirm.
	if _, data := f.execute(auth.RoleDBA, runID, 1, nil); data["status"] != "awaiting_confirmation" {
		t.Errorf("execute without confirmation: %v", data)
	}
	if f.conns.attempts() != 0 {
		t.Fatal("executor was reached without confirmation")
	}
	if code, _ := f.execute(auth.RoleDBA, runID, 1, confirmed); code != http.StatusOK || f.conns.attempts() != 1 {
		t.Errorf("approved and confirmed step did not reach the executor (status %d)", code)
	}
	rs = f.store.stepOf(runID, 1)
	if rs.ConfirmedBy != "dba" || rs.ExecutedBy != "dba" {
		t.Errorf("after execution: confirmed_by = %q, executed_by = %q, want dba", rs.ConfirmedBy, rs.ExecutedBy)
	}

	// The execution failed (the test has no database). A retry needs a new
	// approval: the old one covered the execution that failed.
	if code, body := f.stepAction(auth.RoleDBA, runID, "retry"); code != http.StatusOK {
		t.Fatalf("retry: status = %d; %s", code, body)
	}
	if _, data := f.execute(auth.RoleDBA, runID, 1, confirmed); data["status"] != "awaiting_approval" {
		t.Errorf("execute after retry: %v, want awaiting_approval", data)
	}
	if f.conns.attempts() != 1 {
		t.Error("executor was reached again without a new approval")
	}
}

// An approval record is tied to the SQL it was given for.
func TestPlaybook_ApprovalForOtherSQLDoesNotCount(t *testing.T) {
	f := newPBFixture(t)
	runID := f.dangerousRun(auth.RoleDBA)
	f.stepAction(auth.RoleDBA, runID, "request-approval")
	f.stepAction(auth.RoleSuperAdmin, runID, "approve")

	f.store.mu.Lock()
	f.store.runs[runID].Steps[0].ApprovedSQLHash = sqlSHA256("SELECT 1")
	f.store.mu.Unlock()

	if _, data := f.execute(auth.RoleDBA, runID, 1, map[string]bool{"confirmed": true}); data["status"] != "awaiting_approval" {
		t.Errorf("execute with an approval for other SQL: %v", data)
	}
	if f.conns.attempts() != 0 {
		t.Error("executor was reached")
	}
}

func TestPlaybook_ApprovalRoutesAndTiers(t *testing.T) {
	f := newPBFixture(t)
	runID := f.dangerousRun(auth.RoleAppAdmin)

	// Anyone who can see the run may ask; only instance_management approves.
	if code, body := f.stepAction(auth.RoleAppAdmin, runID, "request-approval"); code != http.StatusOK {
		t.Fatalf("request-approval as app_admin: status = %d; %s", code, body)
	}
	if code, _ := f.stepAction(auth.RoleRolesAdmin, runID, "approve"); code != http.StatusForbidden {
		t.Errorf("approve as roles_admin: status = %d, want 403", code)
	}
	if code, body := f.stepAction(auth.RoleDBA, runID, "approve"); code != http.StatusOK {
		t.Fatalf("approve as dba: status = %d; %s", code, body)
	}
	if code, _ := f.stepAction(auth.RoleSuperAdmin, runID, "approve"); code != http.StatusConflict {
		t.Errorf("second approve: status = %d, want 409", code)
	}

	// Only dangerous steps take approvals; diagnostic steps take no confirmation.
	for _, tier := range []string{playbook.TierDiagnostic, playbook.TierRemediate} {
		run := f.startRun(auth.RoleDBA, f.seed("stable", pbStep(1, tier, "SELECT 1")))
		if code, _ := f.stepAction(auth.RoleDBA, run, "request-approval"); code != http.StatusConflict {
			t.Errorf("%s request-approval: status = %d, want 409", tier, code)
		}
	}
	run := f.startRun(auth.RoleDBA, f.seed("stable", pbStep(1, playbook.TierDiagnostic, "SELECT 1")))
	if code, _ := f.stepAction(auth.RoleDBA, run, "confirm"); code != http.StatusConflict {
		t.Errorf("confirm a diagnostic step: status = %d, want 409", code)
	}
	if code, _ := f.stepAction(auth.RoleDBA, 9999, "confirm"); code != http.StatusNotFound {
		t.Errorf("confirm on unknown run: status = %d, want 404", code)
	}
}

// /confirm is a record, not a no-op: /execute accepts it only from the user
// who gave it.
func TestPlaybook_ConfirmIsRecordedPerUser(t *testing.T) {
	f := newPBFixture(t)
	runID := f.startRun(auth.RoleDBA, f.seed("stable", pbStep(1, playbook.TierRemediate, "SELECT pg_reload_conf()")))

	if code, body := f.stepAction(auth.RoleSuperAdmin, runID, "confirm"); code != http.StatusOK {
		t.Fatalf("confirm: status = %d; %s", code, body)
	}
	if _, data := f.execute(auth.RoleDBA, runID, 1, nil); data["status"] != "awaiting_confirmation" {
		t.Errorf("execute as another user: %v, want awaiting_confirmation", data)
	}
	if f.conns.attempts() != 0 {
		t.Fatal("executor was reached on someone else's confirmation")
	}
	if code, _ := f.execute(auth.RoleSuperAdmin, runID, 1, nil); code != http.StatusOK || f.conns.attempts() != 1 {
		t.Errorf("execute by the confirming user did not reach the executor (status %d)", code)
	}
}

// Skipping never overwrites a step that has already run.
func TestPlaybook_SkipLeavesFinishedStepsAlone(t *testing.T) {
	f := newPBFixture(t)
	runID := f.startRun(auth.RoleDBA, f.seed("stable", pbStep(1, playbook.TierDiagnostic, "SELECT 1")))
	f.store.mu.Lock()
	f.store.runs[runID].Steps[0].Status = "completed"
	f.store.mu.Unlock()
	if code, _ := f.stepAction(auth.RoleDBA, runID, "skip"); code != http.StatusConflict {
		t.Errorf("skip a completed step: status = %d, want 409", code)
	}
	if got := f.store.stepOf(runID, 1).Status; got != "completed" {
		t.Errorf("status = %q, want completed", got)
	}
}
