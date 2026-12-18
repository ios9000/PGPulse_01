package collector

import (
	"errors"

	"github.com/jackc/pgx/v5/pgconn"
)

// sqlstateInsufficientPrivilege is PostgreSQL's SQLSTATE for "permission denied".
const sqlstateInsufficientPrivilege = "42501"

// fileReadGrantHint names the grants pg_read_file() needs on an absolute path.
// Both are required: pg_read_server_files lifts the "absolute path not allowed"
// restriction, and EXECUTE is revoked from PUBLIC on the function itself.
const fileReadGrantHint = "GRANT pg_read_server_files TO <monitoring role>; " +
	"GRANT EXECUTE ON FUNCTION pg_read_file(text) TO <monitoring role>;"

// isPermissionDenied reports whether err is a PostgreSQL insufficient-privilege
// error (SQLSTATE 42501), i.e. the monitoring role lacks a grant. Such errors do
// not go away on retry, so callers stop asking instead of failing every cycle.
func isPermissionDenied(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == sqlstateInsufficientPrivilege
}
