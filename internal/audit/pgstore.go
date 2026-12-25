package audit

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PGStore writes audit entries to the audit_log table.
type PGStore struct {
	pool *pgxpool.Pool
}

// NewPGStore returns a Store backed by the PGPulse metadata database.
func NewPGStore(pool *pgxpool.Pool) *PGStore {
	return &PGStore{pool: pool}
}

// Record inserts one audit row.
func (s *PGStore) Record(ctx context.Context, e Entry) error {
	summary := []byte("{}")
	if len(e.Summary) > 0 {
		b, err := json.Marshal(e.Summary)
		if err != nil {
			return fmt.Errorf("marshal audit summary: %w", err)
		}
		summary = b
	}
	var httpStatus *int
	if e.HTTPStatus != 0 {
		httpStatus = &e.HTTPStatus
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO audit_log (request_id, phase, user_id, username, role, source_ip,
			action, target, instance_id, summary, result, http_status, error)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13)`,
		e.RequestID, e.Phase, e.UserID, e.Username, e.Role, e.SourceIP,
		e.Action, e.Target, nilIfEmpty(e.InstanceID), summary,
		nilIfEmpty(e.Result), httpStatus, nilIfEmpty(e.Error),
	)
	if err != nil {
		return fmt.Errorf("insert audit entry: %w", err)
	}
	return nil
}

// List returns audit rows, newest first, and the total number that match.
func (s *PGStore) List(ctx context.Context, opts ListOpts) ([]Entry, int, error) {
	var conds []string
	var args []any
	add := func(cond string, v any) {
		args = append(args, v)
		conds = append(conds, fmt.Sprintf(cond, len(args)))
	}
	if opts.Username != "" {
		add("username = $%d", opts.Username)
	}
	if opts.Action != "" {
		add("position($%d in action) > 0", opts.Action)
	}
	if opts.InstanceID != "" {
		add("instance_id = $%d", opts.InstanceID)
	}
	if opts.RequestID != "" {
		add("request_id = $%d", opts.RequestID)
	}
	if opts.Phase != "" {
		add("phase = $%d", opts.Phase)
	}
	if opts.Result != "" {
		add("result = $%d", opts.Result)
	}
	if !opts.From.IsZero() {
		add("occurred_at >= $%d", opts.From)
	}
	if !opts.To.IsZero() {
		add("occurred_at < $%d", opts.To)
	}
	where := ""
	if len(conds) > 0 {
		where = "WHERE " + strings.Join(conds, " AND ")
	}

	var total int
	if err := s.pool.QueryRow(ctx, "SELECT count(*) FROM audit_log "+where, args...).Scan(&total); err != nil {
		return nil, 0, fmt.Errorf("count audit entries: %w", err)
	}

	limit := opts.Limit
	if limit <= 0 {
		limit = 100
	}
	if limit > MaxListLimit {
		limit = MaxListLimit
	}
	offset := opts.Offset
	if offset < 0 {
		offset = 0
	}
	args = append(args, limit, offset)
	query := fmt.Sprintf(`
		SELECT id, occurred_at, request_id, phase, COALESCE(user_id, 0), username, role, source_ip,
			action, target, COALESCE(instance_id, ''), summary, COALESCE(result, ''),
			COALESCE(http_status, 0), COALESCE(error, '')
		FROM audit_log %s
		ORDER BY occurred_at DESC, id DESC
		LIMIT $%d OFFSET $%d`, where, len(args)-1, len(args))

	rows, err := s.pool.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("list audit entries: %w", err)
	}
	defer rows.Close()

	entries := []Entry{}
	for rows.Next() {
		var e Entry
		var summary []byte
		if err := rows.Scan(&e.ID, &e.OccurredAt, &e.RequestID, &e.Phase, &e.UserID, &e.Username,
			&e.Role, &e.SourceIP, &e.Action, &e.Target, &e.InstanceID, &summary, &e.Result,
			&e.HTTPStatus, &e.Error); err != nil {
			return nil, 0, fmt.Errorf("scan audit entry: %w", err)
		}
		if len(summary) > 0 && string(summary) != "{}" {
			if err := json.Unmarshal(summary, &e.Summary); err != nil {
				return nil, 0, fmt.Errorf("decode audit summary %d: %w", e.ID, err)
			}
		}
		entries = append(entries, e)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, fmt.Errorf("iterate audit entries: %w", err)
	}
	return entries, total, nil
}

func nilIfEmpty(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}
