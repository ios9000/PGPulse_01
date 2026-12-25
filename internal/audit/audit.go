// Package audit stores the append-only audit trail of state-changing API
// requests (security review 2026-11, findings 4.1 and 4.2).
package audit

import (
	"context"
	"time"
)

// Phases of an audited request. A request writes an attempt row before the
// handler runs and a result row after it; detail rows carry facts a handler
// has to record before it acts.
const (
	PhaseAttempt = "attempt"
	PhaseDetail  = "detail"
	PhaseResult  = "result"
)

// Outcomes recorded on a result row.
const (
	ResultOK     = "ok"
	ResultDenied = "denied"
	ResultError  = "error"
)

// Entry is one audit row.
type Entry struct {
	ID         int64          `json:"id"`
	OccurredAt time.Time      `json:"occurred_at"`
	RequestID  string         `json:"request_id"`
	Phase      string         `json:"phase"`
	UserID     int64          `json:"user_id"`
	Username   string         `json:"username"`
	Role       string         `json:"role"`
	SourceIP   string         `json:"source_ip"`
	Action     string         `json:"action"`
	Target     string         `json:"target"`
	InstanceID string         `json:"instance_id,omitempty"`
	Summary    map[string]any `json:"summary,omitempty"`
	Result     string         `json:"result,omitempty"`
	HTTPStatus int            `json:"http_status,omitempty"`
	Error      string         `json:"error,omitempty"`
}

// ListOpts filters and pages the audit trail. Zero values mean "no filter".
type ListOpts struct {
	Username   string
	Action     string // substring match
	InstanceID string
	RequestID  string
	Phase      string
	Result     string
	From       time.Time
	To         time.Time
	Limit      int
	Offset     int
}

// MaxListLimit caps one page of List.
const MaxListLimit = 500

// Store persists audit entries. It has no update or delete operation on
// purpose.
type Store interface {
	Record(ctx context.Context, e Entry) error
	List(ctx context.Context, opts ListOpts) ([]Entry, int, error)
}
