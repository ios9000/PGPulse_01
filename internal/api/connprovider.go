package api

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// InstanceConnProvider provides connections to monitored PostgreSQL instances.
//
// Every method is bounded per instance by the provider. When the limit stays
// reached, the error has an InstanceBusy() bool method that returns true.
type InstanceConnProvider interface {
	// ReadConnFor returns a pooled connection for a live dashboard read. Its
	// statement_timeout is already 5 s. The caller must Release it.
	ReadConnFor(ctx context.Context, instanceID string) (*pgxpool.Conn, error)
	// ConnFor opens a dedicated connection, for work that must not share a
	// pooled session. The caller must Close it.
	ConnFor(ctx context.Context, instanceID string) (*pgx.Conn, error)
	// ConnForDB opens a dedicated connection to a specific database on the
	// monitored instance. The caller must Close it.
	ConnForDB(ctx context.Context, instanceID, dbName string) (*pgx.Conn, error)
}

// isInstanceBusy reports whether err says that the per-instance connection
// limit is reached.
func isInstanceBusy(err error) bool {
	var busy interface{ InstanceBusy() bool }
	return errors.As(err, &busy) && busy.InstanceBusy()
}

// writeInstanceBusy answers 503 for a request refused by the per-instance
// connection limit.
func writeInstanceBusy(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "1")
	writeError(w, http.StatusServiceUnavailable, "instance_busy",
		"all connections to this instance are in use, retry shortly")
}

// acquireReadConn gets a pooled read connection for a handler. On failure it
// writes the response (503 when the instance's connections are all in use,
// 502 otherwise) and returns false.
func (s *APIServer) acquireReadConn(
	w http.ResponseWriter, r *http.Request, instanceID, purpose string,
) (*pgxpool.Conn, bool) {
	conn, err := s.connProvider.ReadConnFor(r.Context(), instanceID)
	if err != nil {
		if isInstanceBusy(err) {
			s.logger.WarnContext(r.Context(), "instance connection limit reached",
				"instance_id", instanceID, "purpose", purpose)
			writeInstanceBusy(w)
			return nil, false
		}
		s.logger.ErrorContext(r.Context(), "failed to get connection for "+purpose,
			"instance_id", instanceID, "error", err)
		writeError(w, http.StatusBadGateway, "connection_error",
			"failed to connect to instance")
		return nil, false
	}
	return conn, true
}
