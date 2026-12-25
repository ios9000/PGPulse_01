package auth

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrUserNotFound is returned when a user lookup finds no matching row.
var ErrUserNotFound = errors.New("user not found")

// ErrLastSuperAdmin is returned when an update or delete would leave the
// deployment without an active super_admin.
var ErrLastSuperAdmin = errors.New("cannot remove the last active super admin")

// superAdminLockKey is the advisory lock that serializes every change which
// could reduce the number of active super_admin accounts. Holding it makes
// the "at least one active super_admin" check and the write atomic, so two
// concurrent requests cannot both pass the check.
const superAdminLockKey int64 = 0x70677075_61646d31 // "pgpuadm1"

// User represents a PGPulse user account.
type User struct {
	ID           int64
	Username     string
	PasswordHash string
	Role         string
	Active       bool
	// TokenVersion is embedded in every token issued to the user. It is
	// increased whenever the user's tokens must stop working: a password
	// change, a role change, deactivation, or a detected refresh-token reuse.
	TokenVersion int64
	LastLogin    *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// UpdateFields holds the mutable fields for user update.
type UpdateFields struct {
	Role   *string
	Active *bool
}

// UserStore provides access to user data.
type UserStore interface {
	GetByUsername(ctx context.Context, username string) (*User, error)
	GetByID(ctx context.Context, id int64) (*User, error)
	Create(ctx context.Context, username, passwordHash, role string) (*User, error)
	Count(ctx context.Context) (int64, error)
	CountActiveByRole(ctx context.Context, role string) (int64, error)
	List(ctx context.Context) ([]*User, error)
	Update(ctx context.Context, id int64, fields UpdateFields) error
	UpdatePassword(ctx context.Context, id int64, passwordHash string) error
	UpdateLastLogin(ctx context.Context, id int64) error
	Delete(ctx context.Context, id int64) error

	// Token revocation and refresh rotation (security fix 9).

	// SaveRefreshToken records an issued refresh token so it can be used once.
	SaveRefreshToken(ctx context.Context, tokenID string, userID int64, expiresAt time.Time) error
	// ConsumeRefreshToken marks a refresh token as used and reports whether
	// this was its first use.
	ConsumeRefreshToken(ctx context.Context, tokenID string, userID int64) (RefreshUse, error)
	// DeleteRefreshToken forgets one refresh token (sign-out).
	DeleteRefreshToken(ctx context.Context, tokenID string, userID int64) error
	// RevokeTokens invalidates every access and refresh token of the user.
	RevokeTokens(ctx context.Context, userID int64) error
}

// RefreshOutcome is the result of trying to use a refresh token.
type RefreshOutcome int

const (
	// RefreshUnknown: the token is not on record (expired, signed out, or
	// revoked together with the rest of the user's tokens).
	RefreshUnknown RefreshOutcome = iota
	// RefreshConsumed: first use; the caller may issue a new pair.
	RefreshConsumed
	// RefreshReused: the token was already used before.
	RefreshReused
)

// RefreshUse describes one attempt to use a refresh token.
type RefreshUse struct {
	Outcome RefreshOutcome
	// SinceFirstUse is how long ago the token was first used. Set only when
	// Outcome is RefreshReused.
	SinceFirstUse time.Duration
}

// PGUserStore implements UserStore backed by PostgreSQL.
type PGUserStore struct {
	pool *pgxpool.Pool
}

// NewPGUserStore creates a PGUserStore using the given connection pool.
func NewPGUserStore(pool *pgxpool.Pool) *PGUserStore {
	return &PGUserStore{pool: pool}
}

// GetByUsername looks up a user by username. Returns ErrUserNotFound if absent.
func (s *PGUserStore) GetByUsername(ctx context.Context, username string) (*User, error) {
	var u User
	err := s.pool.QueryRow(ctx,
		`SELECT id, username, password_hash, role, active, token_version, last_login, created_at, updated_at
		 FROM users WHERE username = $1`, username,
	).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.Active, &u.TokenVersion, &u.LastLogin, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// GetByID looks up a user by ID. Returns ErrUserNotFound if absent.
func (s *PGUserStore) GetByID(ctx context.Context, id int64) (*User, error) {
	var u User
	err := s.pool.QueryRow(ctx,
		`SELECT id, username, password_hash, role, active, token_version, last_login, created_at, updated_at
		 FROM users WHERE id = $1`, id,
	).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.Active, &u.TokenVersion, &u.LastLogin, &u.CreatedAt, &u.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrUserNotFound
	}
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// Create inserts a new user and returns the created record.
func (s *PGUserStore) Create(ctx context.Context, username, passwordHash, role string) (*User, error) {
	var u User
	err := s.pool.QueryRow(ctx,
		`INSERT INTO users (username, password_hash, role)
		 VALUES ($1, $2, $3)
		 RETURNING id, username, password_hash, role, active, token_version, last_login, created_at, updated_at`,
		username, passwordHash, role,
	).Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.Active, &u.TokenVersion, &u.LastLogin, &u.CreatedAt, &u.UpdatedAt)
	if err != nil {
		return nil, err
	}
	return &u, nil
}

// Count returns the total number of users in the table.
func (s *PGUserStore) Count(ctx context.Context) (int64, error) {
	var count int64
	err := s.pool.QueryRow(ctx, `SELECT count(*) FROM users`).Scan(&count)
	return count, err
}

// List returns all users ordered by ID.
func (s *PGUserStore) List(ctx context.Context) ([]*User, error) {
	rows, err := s.pool.Query(ctx,
		`SELECT id, username, password_hash, role, active, token_version, last_login, created_at, updated_at
		 FROM users ORDER BY id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var users []*User
	for rows.Next() {
		var u User
		if err := rows.Scan(&u.ID, &u.Username, &u.PasswordHash, &u.Role, &u.Active, &u.TokenVersion, &u.LastLogin, &u.CreatedAt, &u.UpdatedAt); err != nil {
			return nil, err
		}
		users = append(users, &u)
	}
	return users, rows.Err()
}

// Update changes a user's role and/or active flag in one transaction.
// Returns ErrUserNotFound if the user does not exist, and ErrLastSuperAdmin if
// the change would demote or deactivate the last active super_admin.
func (s *PGUserStore) Update(ctx context.Context, id int64, fields UpdateFields) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	role, active, err := lockUserForChange(ctx, tx, id)
	if err != nil {
		return err
	}
	newRole, newActive := role, active
	if fields.Role != nil {
		newRole = *fields.Role
	}
	if fields.Active != nil {
		newActive = *fields.Active
	}
	wasSuperAdmin := role == string(RoleSuperAdmin) && active
	staysSuperAdmin := newRole == string(RoleSuperAdmin) && newActive
	if wasSuperAdmin && !staysSuperAdmin {
		if err := ensureOtherSuperAdmin(ctx, tx, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx,
		`UPDATE users SET role = $1, active = $2, updated_at = now() WHERE id = $3`,
		newRole, newActive, id); err != nil {
		return err
	}
	// A token carries the role it was issued with, so any real change to the
	// role or the active flag must end the tokens already issued.
	if newRole != role || newActive != active {
		if err := revokeTokensTx(ctx, tx, id); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// lockUserForChange takes the super_admin advisory lock for the transaction
// and returns the current role and active flag of the user, locking its row.
func lockUserForChange(ctx context.Context, tx pgx.Tx, id int64) (role string, active bool, err error) {
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, superAdminLockKey); err != nil {
		return "", false, err
	}
	err = tx.QueryRow(ctx, `SELECT role, active FROM users WHERE id = $1 FOR UPDATE`, id).Scan(&role, &active)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, ErrUserNotFound
	}
	return role, active, err
}

// ensureOtherSuperAdmin returns ErrLastSuperAdmin unless an active
// super_admin other than id exists. The caller holds the advisory lock.
func ensureOtherSuperAdmin(ctx context.Context, tx pgx.Tx, id int64) error {
	var others int64
	if err := tx.QueryRow(ctx,
		`SELECT count(*) FROM users WHERE role = $1 AND active = true AND id <> $2`,
		string(RoleSuperAdmin), id).Scan(&others); err != nil {
		return err
	}
	if others == 0 {
		return ErrLastSuperAdmin
	}
	return nil
}

// UpdatePassword changes a user's password hash and, in the same transaction,
// revokes every token issued to the user before the change.
func (s *PGUserStore) UpdatePassword(ctx context.Context, id int64, passwordHash string) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	if _, err := tx.Exec(ctx,
		`UPDATE users SET password_hash = $1, updated_at = now() WHERE id = $2`,
		passwordHash, id); err != nil {
		return err
	}
	if err := revokeTokensTx(ctx, tx, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// revokeTokensTx increases the user's token_version and forgets the user's
// refresh tokens. Access tokens stop passing RequireAuth and refresh tokens
// stop passing /auth/refresh, because both compare the version.
func revokeTokensTx(ctx context.Context, tx pgx.Tx, userID int64) error {
	if _, err := tx.Exec(ctx,
		`UPDATE users SET token_version = token_version + 1 WHERE id = $1`, userID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `DELETE FROM auth_refresh_tokens WHERE user_id = $1`, userID)
	return err
}

// RevokeTokens invalidates every access and refresh token of the user.
func (s *PGUserStore) RevokeTokens(ctx context.Context, userID int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := revokeTokensTx(ctx, tx, userID); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

// SaveRefreshToken records an issued refresh token. It also removes rows
// that have expired, which keeps the table bounded without a background job.
func (s *PGUserStore) SaveRefreshToken(ctx context.Context, tokenID string, userID int64, expiresAt time.Time) error {
	if _, err := s.pool.Exec(ctx,
		`DELETE FROM auth_refresh_tokens WHERE expires_at < now()`); err != nil {
		return err
	}
	_, err := s.pool.Exec(ctx,
		`INSERT INTO auth_refresh_tokens (token_id, user_id, expires_at) VALUES ($1, $2, $3)`,
		tokenID, userID, expiresAt)
	return err
}

// ConsumeRefreshToken marks the token as used. The UPDATE is atomic, so of
// two concurrent requests with the same token exactly one gets
// RefreshConsumed; the other sees RefreshReused.
func (s *PGUserStore) ConsumeRefreshToken(ctx context.Context, tokenID string, userID int64) (RefreshUse, error) {
	tag, err := s.pool.Exec(ctx,
		`UPDATE auth_refresh_tokens SET consumed_at = now()
		 WHERE token_id = $1 AND user_id = $2 AND consumed_at IS NULL AND expires_at > now()`,
		tokenID, userID)
	if err != nil {
		return RefreshUse{}, err
	}
	if tag.RowsAffected() == 1 {
		return RefreshUse{Outcome: RefreshConsumed}, nil
	}

	var sinceSeconds *float64
	err = s.pool.QueryRow(ctx,
		`SELECT extract(epoch FROM now() - consumed_at)::float8
		 FROM auth_refresh_tokens WHERE token_id = $1 AND user_id = $2`,
		tokenID, userID).Scan(&sinceSeconds)
	if errors.Is(err, pgx.ErrNoRows) || (err == nil && sinceSeconds == nil) {
		// No row, or a row that expired before it was ever used.
		return RefreshUse{Outcome: RefreshUnknown}, nil
	}
	if err != nil {
		return RefreshUse{}, err
	}
	return RefreshUse{
		Outcome:       RefreshReused,
		SinceFirstUse: time.Duration(*sinceSeconds * float64(time.Second)),
	}, nil
}

// DeleteRefreshToken forgets one refresh token. Deleting a token that is not
// on record is not an error.
func (s *PGUserStore) DeleteRefreshToken(ctx context.Context, tokenID string, userID int64) error {
	_, err := s.pool.Exec(ctx,
		`DELETE FROM auth_refresh_tokens WHERE token_id = $1 AND user_id = $2`, tokenID, userID)
	return err
}

// UpdateLastLogin records the current time as the user's last login.
func (s *PGUserStore) UpdateLastLogin(ctx context.Context, id int64) error {
	_, err := s.pool.Exec(ctx,
		`UPDATE users SET last_login = now() WHERE id = $1`, id)
	return err
}

// CountActiveByRole returns the number of active users with the given role.
func (s *PGUserStore) CountActiveByRole(ctx context.Context, role string) (int64, error) {
	var count int64
	err := s.pool.QueryRow(ctx,
		`SELECT count(*) FROM users WHERE role = $1 AND active = true`, role).Scan(&count)
	return count, err
}

// Delete removes a user by ID in one transaction. Returns ErrUserNotFound if
// the user does not exist, and ErrLastSuperAdmin if the user is the last
// active super_admin.
func (s *PGUserStore) Delete(ctx context.Context, id int64) error {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	role, active, err := lockUserForChange(ctx, tx, id)
	if err != nil {
		return err
	}
	if role == string(RoleSuperAdmin) && active {
		if err := ensureOtherSuperAdmin(ctx, tx, id); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, `DELETE FROM users WHERE id = $1`, id); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
