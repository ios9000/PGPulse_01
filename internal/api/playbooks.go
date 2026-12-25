package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"

	"github.com/ios9000/PGPulse_01/internal/auth"
	"github.com/ios9000/PGPulse_01/internal/metrickey"
	"github.com/ios9000/PGPulse_01/internal/playbook"
)

// handleListPlaybooks returns all playbooks with optional filters.
func (s *APIServer) handleListPlaybooks(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	opts := playbook.PlaybookListOpts{
		Status:   r.URL.Query().Get("status"),
		Category: r.URL.Query().Get("category"),
		Search:   r.URL.Query().Get("search"),
		Limit:    queryInt(r, "limit", 50),
		Offset:   queryInt(r, "offset", 0),
	}
	playbooks, total, err := s.playbookStore.List(r.Context(), opts)
	if err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "LIST_ERROR", "failed to list", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"playbooks": playbooks,
		"total":     total,
	})
}

// handleGetPlaybook returns a single playbook with all steps.
func (s *APIServer) handleGetPlaybook(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "invalid playbook ID")
		return
	}
	pb, err := s.playbookStore.Get(r.Context(), id)
	if err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "GET_ERROR", "failed to load playbook", err)
		return
	}
	if pb == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "playbook not found")
		return
	}
	writeJSON(w, http.StatusOK, pb)
}

// handleCreatePlaybook creates a new playbook (starts as draft).
func (s *APIServer) handleCreatePlaybook(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	var pb playbook.Playbook
	if err := json.NewDecoder(r.Body).Decode(&pb); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_BODY", "invalid JSON body")
		return
	}
	if err := playbook.ValidateSteps(pb.Steps); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PLAYBOOK", err.Error())
		return
	}
	pb.Status = "draft"
	pb.Version = 1
	// Only the seeder creates built-in playbooks.
	pb.IsBuiltin = false
	claims := auth.ClaimsFromContext(r.Context())
	if claims != nil {
		pb.Author = claims.Username
	}
	id, err := s.playbookStore.Create(r.Context(), &pb)
	if err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "CREATE_ERROR", "failed to create playbook", err)
		return
	}
	pb.ID = id
	auditPlaybookDefinition(r, &pb)
	writeJSON(w, http.StatusCreated, pb)
}

// handleUpdatePlaybook updates a playbook (bumps version, resets to draft).
func (s *APIServer) handleUpdatePlaybook(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "invalid playbook ID")
		return
	}
	var pb playbook.Playbook
	if err := json.NewDecoder(r.Body).Decode(&pb); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_BODY", "invalid JSON body")
		return
	}
	if err := playbook.ValidateSteps(pb.Steps); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_PLAYBOOK", err.Error())
		return
	}
	pb.ID = id
	claims := auth.ClaimsFromContext(r.Context())
	if claims != nil {
		pb.Author = claims.Username
	}
	// The update replaces the stored steps, so the audit row is the only
	// place the new definition stays readable after the next edit.
	auditPlaybookDefinition(r, &pb)
	if err := s.playbookStore.Update(r.Context(), &pb); err != nil {
		switch {
		case errors.Is(err, playbook.ErrBuiltinReadOnly):
			writeError(w, http.StatusForbidden, "BUILTIN_READ_ONLY",
				"built-in playbooks cannot be edited; create a new playbook instead")
		case errors.Is(err, playbook.ErrPlaybookNotFound):
			writeError(w, http.StatusNotFound, "NOT_FOUND", "playbook not found")
		default:
			s.writeInternalError(w, r, http.StatusInternalServerError, "UPDATE_ERROR", "failed to update playbook", err)
		}
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "updated"})
}

// handleDeletePlaybook deletes a playbook (blocked for builtins).
func (s *APIServer) handleDeletePlaybook(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "invalid playbook ID")
		return
	}
	// Check if builtin.
	pb, err := s.playbookStore.Get(r.Context(), id)
	if err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "GET_ERROR", "failed to load playbook", err)
		return
	}
	if pb == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "playbook not found")
		return
	}
	if pb.IsBuiltin {
		writeError(w, http.StatusForbidden, "BUILTIN", "cannot delete built-in playbooks")
		return
	}
	auditPlaybookDefinition(r, pb)
	if err := s.playbookStore.Delete(r.Context(), id); err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "DELETE_ERROR", "failed to delete playbook", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted"})
}

// handlePromotePlaybook promotes a draft playbook to stable.
func (s *APIServer) handlePromotePlaybook(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "invalid playbook ID")
		return
	}
	if err := s.playbookStore.Promote(r.Context(), id); err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "PROMOTE_ERROR", "failed to promote playbook", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "promoted"})
}

// handleDeprecatePlaybook marks a playbook as deprecated.
func (s *APIServer) handleDeprecatePlaybook(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	id, err := strconv.ParseInt(chi.URLParam(r, "id"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "invalid playbook ID")
		return
	}
	if err := s.playbookStore.Deprecate(r.Context(), id); err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "DEPRECATE_ERROR", "failed to deprecate playbook", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deprecated"})
}

// handleResolvePlaybook finds the best playbook for a given context.
func (s *APIServer) handleResolvePlaybook(w http.ResponseWriter, r *http.Request) {
	if s.playbookResolver == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	rc := playbook.ResolverContext{
		HookID:       r.URL.Query().Get("hook"),
		RootCauseKey: r.URL.Query().Get("root_cause"),
		MetricKey:    metrickey.Canonical(r.URL.Query().Get("metric")),
		AdviserRule:  r.URL.Query().Get("adviser_rule"),
		InstanceID:   r.URL.Query().Get("instance_id"),
	}
	pb, reason, err := s.playbookResolver.Resolve(r.Context(), rc)
	if err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "RESOLVE_ERROR", "failed to resolve playbook", err)
		return
	}
	resp := map[string]any{"playbook": pb}
	if pb != nil {
		resp["match_reason"] = reason
	}
	writeJSON(w, http.StatusOK, resp)
}

// handleStartRun starts a new playbook run on an instance.
func (s *APIServer) handleStartRun(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil || s.playbookExecutor == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	instanceID := chi.URLParam(r, "id")
	if !s.instanceExists(instanceID) {
		writeError(w, http.StatusNotFound, "INSTANCE_NOT_FOUND", "instance not found")
		return
	}

	playbookID, err := strconv.ParseInt(chi.URLParam(r, "playbookId"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "invalid playbook ID")
		return
	}

	pb, err := s.playbookStore.Get(r.Context(), playbookID)
	if err != nil || pb == nil {
		writeError(w, http.StatusNotFound, "PLAYBOOK_NOT_FOUND", "playbook not found")
		return
	}

	// Only promoted playbooks run. A draft has not been reviewed, and an
	// update resets a playbook to draft.
	if pb.Status != playbook.StatusStable {
		writeError(w, http.StatusConflict, "PLAYBOOK_NOT_STABLE",
			fmt.Sprintf("playbook is %s; only stable playbooks can be run", pb.Status))
		return
	}
	if err := playbook.ValidateSteps(pb.Steps); err != nil {
		writeError(w, http.StatusConflict, "INVALID_PLAYBOOK", err.Error())
		return
	}

	var body struct {
		TriggerSource string `json:"trigger_source"`
		TriggerID     string `json:"trigger_id"`
	}
	_ = json.NewDecoder(r.Body).Decode(&body)

	claims := auth.ClaimsFromContext(r.Context())
	username := "anonymous"
	if claims != nil {
		username = claims.Username
	}

	run := &playbook.Run{
		PlaybookID:       pb.ID,
		PlaybookVersion:  pb.Version,
		InstanceID:       instanceID,
		StartedBy:        username,
		Status:           "in_progress",
		CurrentStepOrder: 1,
		TriggerSource:    body.TriggerSource,
		TriggerID:        body.TriggerID,
	}

	runID, err := s.playbookStore.CreateRun(r.Context(), run)
	if err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "CREATE_RUN_ERROR", "failed to create run", err)
		return
	}

	// Pre-create pending step records for all steps. Each record carries a
	// copy of the step definition: the run executes that copy, so a later
	// edit of the playbook cannot change what this run does.
	for i := range pb.Steps {
		step := pb.Steps[i]
		rs := &playbook.RunStep{
			RunID:      runID,
			StepOrder:  step.StepOrder,
			Status:     "pending",
			Definition: &step,
		}
		if _, err := s.playbookStore.CreateRunStep(r.Context(), rs); err != nil {
			s.logger.Warn("failed to create run step", "run_id", runID, "step", step.StepOrder, "error", err)
		}
	}

	run.ID = runID
	auditSet(r, "run_id", runID)
	auditSet(r, "playbook_slug", pb.Slug)
	auditSet(r, "playbook_version", pb.Version)
	writeJSON(w, http.StatusCreated, run)
}

// handleGetRun returns a run with all step results.
func (s *APIServer) handleGetRun(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	runID, err := strconv.ParseInt(chi.URLParam(r, "runId"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "invalid run ID")
		return
	}
	run, err := s.playbookStore.GetRun(r.Context(), runID)
	if err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "GET_RUN_ERROR", "failed to load run", err)
		return
	}
	if run == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "run not found")
		return
	}

	// Include playbook steps definition for the wizard.
	pb, err := s.playbookStore.Get(r.Context(), run.PlaybookID)
	if err == nil && pb != nil {
		// Show the steps this run will execute, not the playbook's current ones.
		if pinned := pinnedSteps(run); pinned != nil {
			pb.Steps = pinned
		}
		resp := map[string]any{
			"run":      run,
			"playbook": pb,
		}
		writeJSON(w, http.StatusOK, resp)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"run": run})
}

// handleExecuteStep runs a single step.
func (s *APIServer) handleExecuteStep(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil || s.playbookExecutor == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}

	runID, err := strconv.ParseInt(chi.URLParam(r, "runId"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "invalid run ID")
		return
	}
	stepOrder, err := strconv.Atoi(chi.URLParam(r, "stepOrder"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_STEP", "invalid step order")
		return
	}

	run, err := s.playbookStore.GetRun(r.Context(), runID)
	if err != nil || run == nil {
		writeError(w, http.StatusNotFound, "RUN_NOT_FOUND", "run not found")
		return
	}

	if run.Status != "in_progress" {
		writeError(w, http.StatusConflict, "RUN_NOT_ACTIVE",
			fmt.Sprintf("run is %s; steps can only be executed while it is in progress", run.Status))
		return
	}

	pb, err := s.playbookStore.Get(r.Context(), run.PlaybookID)
	if err != nil || pb == nil {
		writeError(w, http.StatusNotFound, "PLAYBOOK_NOT_FOUND", "playbook not found")
		return
	}
	// A playbook that was edited or deprecated after the run started stops
	// the run. The pinned steps below already keep the SQL fixed; this check
	// makes deprecating a playbook an effective stop for runs in progress.
	if pb.Version != run.PlaybookVersion || pb.Status != playbook.StatusStable {
		writeError(w, http.StatusConflict, "PLAYBOOK_CHANGED",
			"the playbook was changed or is no longer stable since this run started; abandon the run and start a new one")
		return
	}

	// Find the step definition pinned to this run. The playbook's current
	// steps are never executed.
	var step *playbook.Step
	var runStep playbook.RunStep
	for i := range run.Steps {
		if run.Steps[i].StepOrder == stepOrder {
			runStep = run.Steps[i]
			step = run.Steps[i].Definition
			if step == nil {
				writeError(w, http.StatusConflict, "RUN_NOT_PINNED",
					"this run was started before step pinning and cannot be executed; start a new run")
				return
			}
			break
		}
	}
	if step == nil {
		writeError(w, http.StatusNotFound, "STEP_NOT_FOUND", "step not found")
		return
	}

	claims := auth.ClaimsFromContext(r.Context())
	username := "anonymous"
	if claims != nil {
		username = claims.Username
	}
	sqlHash := sqlSHA256(step.SQLTemplate)
	auditSet(r, "playbook_id", run.PlaybookID)
	auditSet(r, "playbook_version", run.PlaybookVersion)
	auditSet(r, "instance_id", run.InstanceID)
	auditSet(r, "safety_tier", step.SafetyTier)
	auditSet(r, "sql_sha256", sqlHash)

	// Tier-based permission check. Every tier has a case and anything else
	// is refused: an unrecognised tier must never reach execution.
	switch step.SafetyTier {
	case playbook.TierDiagnostic:
		// Read-only transaction, no extra permission.
	case playbook.TierRemediate, playbook.TierDangerous:
		// Anything above diagnostic changes the monitored database, so it
		// needs instance_management as well as an explicit confirmation of
		// the pinned SQL.
		if claims == nil || !auth.HasPermission(auth.Role(claims.Role), auth.PermInstanceManagement) {
			auditSet(r, "outcome", "awaiting_approval")
			writeJSON(w, http.StatusOK, map[string]any{
				"status":      "awaiting_approval",
				"message":     "This step must be executed by a user with instance_management (dba or super_admin)",
				"safety_tier": step.SafetyTier,
			})
			return
		}
		// A dangerous step also needs a recorded approval of exactly this
		// SQL from a second person. The record is what is checked here; the
		// caller's own role is not enough.
		if step.SafetyTier == playbook.TierDangerous {
			approved := runStep.Status == stepStatusApproved &&
				runStep.ApprovedBy != "" &&
				runStep.RequestedBy != "" &&
				runStep.ApprovedBy != runStep.RequestedBy &&
				runStep.ApprovedSQLHash == sqlHash
			if !approved {
				auditSet(r, "outcome", "awaiting_approval")
				writeJSON(w, http.StatusOK, map[string]any{
					"status": "awaiting_approval",
					"message": "A dangerous step needs approval from a second user with instance_management: " +
						"request approval, then have someone else approve it",
					"sql":          step.SQLTemplate,
					"safety_tier":  step.SafetyTier,
					"requested_by": runStep.RequestedBy,
				})
				return
			}
			auditSet(r, "requested_by", runStep.RequestedBy)
			auditSet(r, "approved_by", runStep.ApprovedBy)
		}
		var body struct {
			Confirmed bool `json:"confirmed"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		confirmed := runStep.ConfirmedBy == username && runStep.ConfirmedSQLHash == sqlHash
		if body.Confirmed && !confirmed {
			// Confirming in the execute call is allowed, but it is recorded
			// like a call to /confirm before anything runs.
			ok, err := s.playbookStore.ConfirmStep(r.Context(), runID, stepOrder, username, sqlHash)
			if err != nil {
				s.logger.ErrorContext(r.Context(), "failed to record step confirmation",
					"run_id", runID, "step", stepOrder, "error", err)
				writeError(w, http.StatusInternalServerError, "CONFIRM_ERROR", "failed to record the confirmation")
				return
			}
			confirmed = ok
		}
		if !confirmed {
			auditSet(r, "outcome", "awaiting_confirmation")
			writeJSON(w, http.StatusOK, map[string]any{
				"status":      "awaiting_confirmation",
				"sql":         step.SQLTemplate,
				"safety_tier": step.SafetyTier,
			})
			return
		}
		auditSet(r, "confirmed_by", username)
	case playbook.TierExternal:
		writeJSON(w, http.StatusOK, map[string]any{
			"status":       "manual_action",
			"instructions": step.ManualInstructions,
			"escalation":   step.EscalationContact,
		})
		// Mark step as completed (manual acknowledgment).
		now := time.Now()
		rs := &playbook.RunStep{
			RunID:      runID,
			StepOrder:  stepOrder,
			Status:     "completed",
			ExecutedAt: &now,
			ExecutedBy: username,
		}
		_ = s.playbookStore.UpdateRunStep(r.Context(), rs)
		auditSet(r, "outcome", "manual_action")
		return
	default:
		writeError(w, http.StatusConflict, "UNKNOWN_SAFETY_TIER",
			fmt.Sprintf("step has unknown safety tier %q and cannot be executed", step.SafetyTier))
		return
	}

	// C5: Concurrency guard — lock step before execution.
	locked, err := s.playbookStore.LockStepForExecution(r.Context(), runID, stepOrder)
	if err != nil || !locked {
		writeJSON(w, http.StatusConflict, map[string]string{
			"error": "Step is already being executed, has completed, or is waiting for approval",
		})
		return
	}

	// Execute the step.
	result, err := s.playbookExecutor.ExecuteStep(r.Context(), run.InstanceID, *step)
	if err != nil {
		s.logger.WarnContext(r.Context(), "playbook step failed",
			"run_id", runID, "step_order", stepOrder, "error", err)
		// C6: Error state machine — mark step failed, don't advance.
		now := time.Now()
		rs := &playbook.RunStep{
			RunID:      runID,
			StepOrder:  stepOrder,
			Status:     "failed",
			Error:      statementErrorMessage(err, "step failed; see the server log"),
			SQLExecuted: step.SQLTemplate,
			ExecutedAt: &now,
			ExecutedBy: username,
		}
		_ = s.playbookStore.UpdateRunStep(r.Context(), rs)
		auditFail(r, "step failed: "+err.Error())

		writeJSON(w, http.StatusOK, map[string]any{
			"step_result": rs,
			"next_step":   stepOrder,
			"run_status":  "in_progress",
			"can_retry":   true,
		})
		return
	}

	// Interpret results.
	verdict, message := playbook.Interpret(step.ResultInterpretation, result.Columns, result.Rows, result.RowCount)

	// Determine next step.
	nextStep := playbook.EvaluateBranch(*step, verdict, result.Columns, result.Rows)

	// Marshal result JSON.
	resultJSON, _ := json.Marshal(result)

	// Save step result.
	now := time.Now()
	rs := &playbook.RunStep{
		RunID:         runID,
		StepOrder:     stepOrder,
		Status:        "completed",
		SQLExecuted:   step.SQLTemplate,
		ResultJSON:    resultJSON,
		ResultVerdict: verdict,
		ResultMessage: message,
		ExecutedAt:    &now,
		DurationMs:    result.Duration,
		ExecutedBy:    username,
	}
	if err := s.playbookStore.UpdateRunStep(r.Context(), rs); err != nil {
		s.logger.ErrorContext(r.Context(), "failed to store step result",
			"run_id", runID, "step", stepOrder, "error", err)
	}
	auditSet(r, "outcome", "executed")
	auditSet(r, "verdict", verdict)

	// Update run state.
	run.CurrentStepOrder = nextStep
	if nextStep == 0 {
		run.Status = "completed"
		completedAt := time.Now()
		run.CompletedAt = &completedAt
	}
	_ = s.playbookStore.UpdateRun(r.Context(), run)

	writeJSON(w, http.StatusOK, map[string]any{
		"step_result": rs,
		"next_step":   nextStep,
		"run_status":  run.Status,
	})
}

// pinnedSteps returns the step definitions pinned to a run, in step order, or
// nil when the run predates step pinning.
func pinnedSteps(run *playbook.Run) []playbook.Step {
	steps := make([]playbook.Step, 0, len(run.Steps))
	for _, rs := range run.Steps {
		if rs.Definition == nil {
			return nil
		}
		steps = append(steps, *rs.Definition)
	}
	if len(steps) == 0 {
		return nil
	}
	return steps
}

// Run step statuses used by the confirmation and approval flow.
const (
	stepStatusPendingApproval = "pending_approval"
	stepStatusApproved        = "approved"
)

// loadRunStep resolves the run and the pinned step named in the URL of a
// step action. It writes the error response and returns false when the action
// must stop: unknown run or step, a run that is no longer in progress, or a
// run without pinned steps.
func (s *APIServer) loadRunStep(w http.ResponseWriter, r *http.Request) (*playbook.Run, *playbook.RunStep, bool) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return nil, nil, false
	}
	runID, err := strconv.ParseInt(chi.URLParam(r, "runId"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "invalid run ID")
		return nil, nil, false
	}
	stepOrder, err := strconv.Atoi(chi.URLParam(r, "stepOrder"))
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_STEP", "invalid step order")
		return nil, nil, false
	}
	run, err := s.playbookStore.GetRun(r.Context(), runID)
	if err != nil || run == nil {
		writeError(w, http.StatusNotFound, "RUN_NOT_FOUND", "run not found")
		return nil, nil, false
	}
	if run.Status != "in_progress" {
		writeError(w, http.StatusConflict, "RUN_NOT_ACTIVE",
			fmt.Sprintf("run is %s; its steps can no longer be changed", run.Status))
		return nil, nil, false
	}
	for i := range run.Steps {
		if run.Steps[i].StepOrder != stepOrder {
			continue
		}
		if run.Steps[i].Definition == nil {
			writeError(w, http.StatusConflict, "RUN_NOT_PINNED",
				"this run was started before step pinning and cannot be executed; start a new run")
			return nil, nil, false
		}
		auditSet(r, "playbook_id", run.PlaybookID)
		auditSet(r, "playbook_version", run.PlaybookVersion)
		auditSet(r, "instance_id", run.InstanceID)
		auditSet(r, "safety_tier", run.Steps[i].Definition.SafetyTier)
		auditSet(r, "sql_sha256", sqlSHA256(run.Steps[i].Definition.SQLTemplate))
		return run, &run.Steps[i], true
	}
	writeError(w, http.StatusNotFound, "STEP_NOT_FOUND", "step not found")
	return nil, nil, false
}

// handleConfirmStep records the caller's confirmation of a remediate or
// dangerous step (instance_management required). /execute runs such a step
// only for the user who confirmed its SQL.
func (s *APIServer) handleConfirmStep(w http.ResponseWriter, r *http.Request) {
	run, rs, ok := s.loadRunStep(w, r)
	if !ok {
		return
	}
	tier := rs.Definition.SafetyTier
	if tier != playbook.TierRemediate && tier != playbook.TierDangerous {
		writeError(w, http.StatusConflict, "NOT_CONFIRMABLE",
			fmt.Sprintf("a %s step does not take a confirmation", tier))
		return
	}
	hash := sqlSHA256(rs.Definition.SQLTemplate)
	done, err := s.playbookStore.ConfirmStep(r.Context(), run.ID, rs.StepOrder, UserFromContext(r.Context()), hash)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "failed to record step confirmation",
			"run_id", run.ID, "step", rs.StepOrder, "error", err)
		writeError(w, http.StatusInternalServerError, "CONFIRM_ERROR", "failed to record the confirmation")
		return
	}
	if !done {
		writeError(w, http.StatusConflict, "STEP_NOT_PENDING",
			fmt.Sprintf("step is %s and cannot be confirmed", rs.Status))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "confirmed", "sql_sha256": hash})
}

// handleApproveStep records the caller's approval of a dangerous step
// (instance_management required). The caller must not be the user who
// requested the approval.
func (s *APIServer) handleApproveStep(w http.ResponseWriter, r *http.Request) {
	run, rs, ok := s.loadRunStep(w, r)
	if !ok {
		return
	}
	if rs.Definition.SafetyTier != playbook.TierDangerous {
		writeError(w, http.StatusConflict, "NOT_APPROVABLE", "only dangerous steps take an approval")
		return
	}
	approver := UserFromContext(r.Context())
	auditSet(r, "requested_by", rs.RequestedBy)
	if rs.Status != stepStatusPendingApproval || rs.RequestedBy == "" {
		writeError(w, http.StatusConflict, "NO_APPROVAL_REQUEST",
			fmt.Sprintf("step is %s; approval has to be requested first", rs.Status))
		return
	}
	if rs.RequestedBy == approver {
		writeError(w, http.StatusForbidden, "SELF_APPROVAL",
			"the user who requested approval cannot approve the step; a second user has to")
		return
	}
	hash := sqlSHA256(rs.Definition.SQLTemplate)
	done, err := s.playbookStore.ApproveStep(r.Context(), run.ID, rs.StepOrder, approver, hash)
	if err != nil {
		s.logger.ErrorContext(r.Context(), "failed to record step approval",
			"run_id", run.ID, "step", rs.StepOrder, "error", err)
		writeError(w, http.StatusInternalServerError, "APPROVAL_ERROR", "failed to record the approval")
		return
	}
	if !done {
		// The step changed between the read above and the update.
		writeError(w, http.StatusConflict, "NO_APPROVAL_REQUEST", "the step is no longer waiting for approval")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": stepStatusApproved, "sql_sha256": hash})
}

// handleRequestApproval records the caller as the requester and sets a
// dangerous step to pending_approval (C7).
func (s *APIServer) handleRequestApproval(w http.ResponseWriter, r *http.Request) {
	run, rs, ok := s.loadRunStep(w, r)
	if !ok {
		return
	}
	if rs.Definition.SafetyTier != playbook.TierDangerous {
		writeError(w, http.StatusConflict, "NOT_APPROVABLE", "only dangerous steps take an approval")
		return
	}
	done, err := s.playbookStore.RequestStepApproval(r.Context(), run.ID, rs.StepOrder, UserFromContext(r.Context()))
	if err != nil {
		s.logger.ErrorContext(r.Context(), "failed to request step approval",
			"run_id", run.ID, "step", rs.StepOrder, "error", err)
		writeError(w, http.StatusInternalServerError, "APPROVAL_ERROR", "failed to record the approval request")
		return
	}
	if !done {
		writeError(w, http.StatusConflict, "STEP_NOT_PENDING",
			fmt.Sprintf("step is %s; approval can only be requested for a step that has not run", rs.Status))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{
		"status":  stepStatusPendingApproval,
		"message": "Approval requested. A second user with instance_management can approve this step from the run URL.",
	})
}

// handleRetryStep resets a failed step for retry (C6).
func (s *APIServer) handleRetryStep(w http.ResponseWriter, r *http.Request) {
	run, rs, ok := s.loadRunStep(w, r)
	if !ok {
		return
	}
	if rs.Status != "failed" {
		writeError(w, http.StatusConflict, "STEP_NOT_FAILED",
			fmt.Sprintf("step is %s; only a failed step can be retried", rs.Status))
		return
	}
	if err := s.playbookStore.ResetStepForRetry(r.Context(), run.ID, rs.StepOrder); err != nil {
		s.logger.ErrorContext(r.Context(), "failed to reset step", "run_id", run.ID, "step", rs.StepOrder, "error", err)
		writeError(w, http.StatusInternalServerError, "RETRY_ERROR", "failed to reset the step")
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "pending"})
}

// handleSkipStep skips a step that has not completed. The result of a
// completed step is never overwritten.
func (s *APIServer) handleSkipStep(w http.ResponseWriter, r *http.Request) {
	run, rs, ok := s.loadRunStep(w, r)
	if !ok {
		return
	}
	done, err := s.playbookStore.SkipStep(r.Context(), run.ID, rs.StepOrder, UserFromContext(r.Context()))
	if err != nil {
		s.logger.ErrorContext(r.Context(), "failed to skip step", "run_id", run.ID, "step", rs.StepOrder, "error", err)
		writeError(w, http.StatusInternalServerError, "SKIP_ERROR", "failed to skip the step")
		return
	}
	if !done {
		writeError(w, http.StatusConflict, "STEP_NOT_PENDING",
			fmt.Sprintf("step is %s and cannot be skipped", rs.Status))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "skipped"})
}

// handleAbandonRun abandons a run.
func (s *APIServer) handleAbandonRun(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	runID, err := strconv.ParseInt(chi.URLParam(r, "runId"), 10, 64)
	if err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_ID", "invalid run ID")
		return
	}

	run, err := s.playbookStore.GetRun(r.Context(), runID)
	if err != nil || run == nil {
		writeError(w, http.StatusNotFound, "NOT_FOUND", "run not found")
		return
	}
	auditSet(r, "playbook_id", run.PlaybookID)
	auditSet(r, "instance_id", run.InstanceID)
	auditSet(r, "previous_status", run.Status)
	completedAt := time.Now()
	run.Status = "abandoned"
	run.CompletedAt = &completedAt
	if err := s.playbookStore.UpdateRun(r.Context(), run); err != nil {
		s.logger.ErrorContext(r.Context(), "failed to abandon run", "run_id", runID, "error", err)
		writeError(w, http.StatusInternalServerError, "ABANDON_ERROR", "failed to abandon the run")
		return
	}

	// Implicit feedback: abandoned.
	resolved := false
	_ = s.playbookStore.UpdateFeedback(r.Context(), runID, nil, &resolved, "run abandoned")

	writeJSON(w, http.StatusOK, map[string]string{"status": "abandoned"})
}

// handleSubmitFeedback records explicit user feedback for a run.
func (s *APIServer) handleSubmitFeedback(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	runID, _ := strconv.ParseInt(chi.URLParam(r, "runId"), 10, 64)

	var body struct {
		Useful   *bool  `json:"useful"`
		Resolved *bool  `json:"resolved"`
		Notes    string `json:"notes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, "INVALID_BODY", "invalid JSON body")
		return
	}

	if err := s.playbookStore.UpdateFeedback(r.Context(), runID, body.Useful, body.Resolved, body.Notes); err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "FEEDBACK_ERROR", "failed to save feedback", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "feedback_recorded"})
}

// handleListInstanceRuns lists runs for a specific instance.
func (s *APIServer) handleListInstanceRuns(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	instanceID := chi.URLParam(r, "id")
	opts := playbook.RunListOpts{
		Status: r.URL.Query().Get("status"),
		Limit:  queryInt(r, "limit", 50),
		Offset: queryInt(r, "offset", 0),
	}
	runs, total, err := s.playbookStore.ListRunsByInstance(r.Context(), instanceID, opts)
	if err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "LIST_ERROR", "failed to list", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs, "total": total})
}

// handleListAllRuns lists all runs fleet-wide.
func (s *APIServer) handleListAllRuns(w http.ResponseWriter, r *http.Request) {
	if s.playbookStore == nil {
		writeError(w, http.StatusServiceUnavailable, "PLAYBOOKS_DISABLED", "playbooks not available")
		return
	}
	opts := playbook.RunListOpts{
		Status: r.URL.Query().Get("status"),
		Limit:  queryInt(r, "limit", 50),
		Offset: queryInt(r, "offset", 0),
	}
	runs, total, err := s.playbookStore.ListRuns(r.Context(), opts)
	if err != nil {
		s.writeInternalError(w, r, http.StatusInternalServerError, "LIST_ERROR", "failed to list", err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"runs": runs, "total": total})
}

// auditPlaybookDefinition puts a playbook's identity and steps on the audit
// row of the current request.
func auditPlaybookDefinition(r *http.Request, pb *playbook.Playbook) {
	auditSet(r, "playbook_id", pb.ID)
	auditSet(r, "playbook_slug", pb.Slug)
	auditSet(r, "playbook_name", pb.Name)
	steps := make([]map[string]any, 0, len(pb.Steps))
	for _, st := range pb.Steps {
		steps = append(steps, map[string]any{
			"step_order":  st.StepOrder,
			"name":        st.Name,
			"safety_tier": st.SafetyTier,
			"sql":         auditTruncate(st.SQLTemplate),
			"sql_sha256":  sqlSHA256(st.SQLTemplate),
		})
	}
	auditSet(r, "steps", steps)
}

// queryInt extracts an integer query parameter with a default.
func queryInt(r *http.Request, key string, def int) int {
	v := r.URL.Query().Get(key)
	if v == "" {
		return def
	}
	n, err := strconv.Atoi(v)
	if err != nil {
		return def
	}
	return n
}
