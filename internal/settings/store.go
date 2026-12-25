package settings

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// PGSnapshotStore implements SnapshotStore using PostgreSQL.
//
// Secret-bearing settings are redacted before a snapshot is written, so they
// never reach the metadata database, and again when a snapshot is read, so a
// snapshot stored by an older version is never returned with its secrets.
type PGSnapshotStore struct {
	pool *pgxpool.Pool

	mu       sync.Mutex
	redactor *Redactor
}

// getRedactor returns the Redactor for this deployment, creating and storing
// its key on first use. The key lives in the metadata database so that
// fingerprints stay comparable across restarts.
func (s *PGSnapshotStore) getRedactor(ctx context.Context) (*Redactor, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.redactor != nil {
		return s.redactor, nil
	}
	fresh := make([]byte, 32)
	if _, err := rand.Read(fresh); err != nil {
		return nil, fmt.Errorf("generate settings redaction key: %w", err)
	}
	if _, err := s.pool.Exec(ctx,
		`INSERT INTO settings_redaction (id, hmac_key) VALUES (true, $1) ON CONFLICT (id) DO NOTHING`,
		fresh); err != nil {
		return nil, fmt.Errorf("store settings redaction key: %w", err)
	}
	var key []byte
	if err := s.pool.QueryRow(ctx, `SELECT hmac_key FROM settings_redaction WHERE id`).Scan(&key); err != nil {
		return nil, fmt.Errorf("load settings redaction key: %w", err)
	}
	s.redactor = NewRedactor(key)
	return s.redactor, nil
}

// scrubBatchSize is how many snapshots RedactStored rewrites per query.
const scrubBatchSize = 50

// RedactStored redacts the snapshots that were stored before redaction
// existed. It runs once: when it completes it records the time, and later
// calls return immediately. It returns the number of snapshots rewritten.
func (s *PGSnapshotStore) RedactStored(ctx context.Context) (int, error) {
	red, err := s.getRedactor(ctx)
	if err != nil {
		return 0, err
	}
	var done bool
	if err := s.pool.QueryRow(ctx,
		`SELECT scrubbed_at IS NOT NULL FROM settings_redaction WHERE id`).Scan(&done); err != nil {
		return 0, fmt.Errorf("check settings scrub state: %w", err)
	}
	if done {
		return 0, nil
	}

	type row struct {
		id       int64
		settings []byte
	}
	rewritten := 0
	var lastID int64
	for {
		rows, err := s.pool.Query(ctx, `
			SELECT id, settings FROM settings_snapshots
			WHERE id > $1 ORDER BY id LIMIT $2`, lastID, scrubBatchSize)
		if err != nil {
			return rewritten, fmt.Errorf("read snapshots to scrub: %w", err)
		}
		var batch []row
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.settings); err != nil {
				rows.Close()
				return rewritten, fmt.Errorf("scan snapshot to scrub: %w", err)
			}
			batch = append(batch, r)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return rewritten, fmt.Errorf("read snapshots to scrub: %w", err)
		}
		if len(batch) == 0 {
			break
		}
		for _, r := range batch {
			lastID = r.id
			m := make(map[string]SettingValue)
			if err := json.Unmarshal(r.settings, &m); err != nil {
				return rewritten, fmt.Errorf("decode snapshot %d: %w", r.id, err)
			}
			if !red.RedactSettings(m) {
				continue
			}
			clean, err := json.Marshal(m)
			if err != nil {
				return rewritten, fmt.Errorf("encode snapshot %d: %w", r.id, err)
			}
			if _, err := s.pool.Exec(ctx,
				`UPDATE settings_snapshots SET settings = $1 WHERE id = $2`, clean, r.id); err != nil {
				return rewritten, fmt.Errorf("rewrite snapshot %d: %w", r.id, err)
			}
			rewritten++
		}
	}
	if _, err := s.pool.Exec(ctx,
		`UPDATE settings_redaction SET scrubbed_at = now() WHERE id`); err != nil {
		return rewritten, fmt.Errorf("record settings scrub: %w", err)
	}
	return rewritten, nil
}

// NewPGSnapshotStore creates a settings snapshot store.
func NewPGSnapshotStore(pool *pgxpool.Pool) *PGSnapshotStore {
	return &PGSnapshotStore{pool: pool}
}

// SaveSnapshot stores a snapshot. Secret-bearing values are redacted first;
// the caller's map is not modified.
func (s *PGSnapshotStore) SaveSnapshot(ctx context.Context, snap Snapshot) error {
	red, err := s.getRedactor(ctx)
	if err != nil {
		return err
	}
	clean := make(map[string]SettingValue, len(snap.Settings))
	for name, v := range snap.Settings {
		clean[name] = v
	}
	red.RedactSettings(clean)
	settingsJSON, err := json.Marshal(clean)
	if err != nil {
		return err
	}
	_, err = s.pool.Exec(ctx, `
		INSERT INTO settings_snapshots (instance_id, captured_at, trigger_type, pg_version, settings)
		VALUES ($1, $2, $3, $4, $5)
	`, snap.InstanceID, snap.CapturedAt, snap.TriggerType, snap.PGVersion, settingsJSON)
	return err
}

func (s *PGSnapshotStore) GetSnapshot(ctx context.Context, id int64) (*Snapshot, error) {
	var snap Snapshot
	var settingsJSON []byte
	err := s.pool.QueryRow(ctx, `
		SELECT id, instance_id, captured_at, trigger_type, pg_version, settings
		FROM settings_snapshots WHERE id = $1
	`, id).Scan(&snap.ID, &snap.InstanceID, &snap.CapturedAt, &snap.TriggerType,
		&snap.PGVersion, &settingsJSON)
	if err != nil {
		return nil, err
	}
	snap.Settings = make(map[string]SettingValue)
	if err := json.Unmarshal(settingsJSON, &snap.Settings); err != nil {
		return nil, err
	}
	red, err := s.getRedactor(ctx)
	if err != nil {
		return nil, err
	}
	red.RedactSettings(snap.Settings)
	return &snap, nil
}

func (s *PGSnapshotStore) ListSnapshots(ctx context.Context, instanceID string, limit int) ([]SnapshotMeta, error) {
	if limit <= 0 {
		limit = 50
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, instance_id, captured_at, trigger_type, pg_version
		FROM settings_snapshots
		WHERE instance_id = $1
		ORDER BY captured_at DESC
		LIMIT $2
	`, instanceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var metas []SnapshotMeta
	for rows.Next() {
		var m SnapshotMeta
		if err := rows.Scan(&m.ID, &m.InstanceID, &m.CapturedAt, &m.TriggerType, &m.PGVersion); err != nil {
			continue
		}
		metas = append(metas, m)
	}
	if metas == nil {
		metas = []SnapshotMeta{}
	}
	return metas, rows.Err()
}

func (s *PGSnapshotStore) LatestSnapshot(ctx context.Context, instanceID string) (*Snapshot, error) {
	var id int64
	err := s.pool.QueryRow(ctx, `
		SELECT id FROM settings_snapshots
		WHERE instance_id = $1
		ORDER BY captured_at DESC LIMIT 1
	`, instanceID).Scan(&id)
	if err != nil {
		return nil, err
	}
	return s.GetSnapshot(ctx, id)
}

// Cleanup deletes snapshots captured more than olderThan ago and returns how
// many were removed. The newest snapshot of each instance is always kept, so
// an instance that has not been captured for a long time still has a baseline
// to compare against.
func (s *PGSnapshotStore) Cleanup(ctx context.Context, olderThan time.Duration) (int64, error) {
	cutoff := time.Now().Add(-olderThan)
	tag, err := s.pool.Exec(ctx, `
		DELETE FROM settings_snapshots s
		WHERE s.captured_at < $1
		  AND EXISTS (
			SELECT 1 FROM settings_snapshots newer
			WHERE newer.instance_id = s.instance_id
			  AND (newer.captured_at, newer.id) > (s.captured_at, s.id)
		  )`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("delete old settings snapshots: %w", err)
	}
	return tag.RowsAffected(), nil
}
