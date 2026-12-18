package orchestrator

import (
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// maxDBNameLen is PostgreSQL's identifier limit (NAMEDATALEN - 1).
const maxDBNameLen = 63

// validateDBName rejects names that cannot be a PostgreSQL database name.
// It is not what prevents DSN injection — the parsed config does that — but
// it keeps empty and impossible names from reaching a connection attempt.
func validateDBName(dbName string) error {
	switch {
	case dbName == "":
		return fmt.Errorf("database name is empty")
	case len(dbName) > maxDBNameLen:
		return fmt.Errorf("database name is longer than %d bytes", maxDBNameLen)
	case strings.ContainsRune(dbName, 0):
		return fmt.Errorf("database name contains a NUL byte")
	}
	return nil
}

// connConfigForDB returns the connection config of dsn with the database
// replaced by dbName.
//
// The DSN is parsed first and the name is assigned to the parsed config, so
// the name is only ever a database name. Editing the DSN text instead lets a
// name such as "x host=203.0.113.7 sslmode=disable" add connection keywords to
// a keyword/value DSN and send the stored password to another host.
func connConfigForDB(dsn, dbName string) (*pgx.ConnConfig, error) {
	if err := validateDBName(dbName); err != nil {
		return nil, err
	}
	cfg, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse dsn for db %q: %w", dbName, err)
	}
	cfg.Database = dbName
	return cfg, nil
}

// poolConfigForDB is connConfigForDB for a connection pool.
func poolConfigForDB(dsn, dbName string) (*pgxpool.Config, error) {
	if err := validateDBName(dbName); err != nil {
		return nil, err
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse dsn for db %q: %w", dbName, err)
	}
	cfg.ConnConfig.Database = dbName
	return cfg, nil
}
