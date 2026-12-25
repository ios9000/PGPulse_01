package orchestrator

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Limits on the connections the API may hold on one monitored instance.
// They are separate from the collector pool (instances[].max_conns), so the
// most PGPulse opens on an instance for API work is
// apiReadPoolSize + apiDedicatedConns, however many requests arrive.
const (
	// apiReadPoolSize is the size of the pool that serves live dashboard reads.
	apiReadPoolSize = 3
	// apiDedicatedConns caps the one-off connections handed out by ConnFor and
	// ConnForDB (playbook steps, EXPLAIN, plan capture, per-database queries).
	apiDedicatedConns = 2
	// apiReadStatementTimeout is the statement_timeout, in milliseconds, of
	// every pooled read connection: the 5 s limit for live dashboard queries.
	apiReadStatementTimeout = "5000"
	// apiReadIdleTime closes pooled read connections nobody is using.
	apiReadIdleTime = 5 * time.Minute
)

// apiAcquireTimeout is how long a request waits for a free connection before
// it is refused with a *BusyError. A variable so that tests can shorten it.
var apiAcquireTimeout = 3 * time.Second

// BusyError reports that every API connection allowed on an instance is in
// use. The API maps it to 503 through the InstanceBusy method, so it does not
// need to import this package.
type BusyError struct {
	InstanceID string
}

func (e *BusyError) Error() string {
	return fmt.Sprintf("instance %q: all API connections are in use", e.InstanceID)
}

// InstanceBusy marks the error for callers that match on behaviour.
func (e *BusyError) InstanceBusy() bool { return true }

// apiConns holds the API-side connection state of one instance.
type apiConns struct {
	dsn  string
	pool *pgxpool.Pool
	// slots is a semaphore for dedicated connections.
	slots chan struct{}
}

// apiConnSet is the per-instance registry of apiConns.
type apiConnSet struct {
	mu     sync.Mutex
	byID   map[string]*apiConns
	closed bool
}

// get returns the apiConns of an instance, creating it on first use and
// replacing it when the instance's DSN has changed.
func (s *apiConnSet) get(instanceID, dsn string) (*apiConns, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil, fmt.Errorf("instance %q: orchestrator is stopped", instanceID)
	}
	if ac, ok := s.byID[instanceID]; ok {
		if ac.dsn == dsn {
			return ac, nil
		}
		// Close waits for connections still in use, so do not hold the lock.
		go ac.pool.Close()
		delete(s.byID, instanceID)
	}

	poolCfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse DSN for instance %q: %w", instanceID, err)
	}
	poolCfg.MinConns = 0
	poolCfg.MaxConns = apiReadPoolSize
	poolCfg.MaxConnIdleTime = apiReadIdleTime
	poolCfg.ConnConfig.ConnectTimeout = 5 * time.Second
	if poolCfg.ConnConfig.RuntimeParams == nil {
		poolCfg.ConnConfig.RuntimeParams = make(map[string]string)
	}
	poolCfg.ConnConfig.RuntimeParams["application_name"] = "pgpulse_api"
	// A startup parameter, unlike SET LOCAL outside a transaction, lasts for
	// the whole session.
	poolCfg.ConnConfig.RuntimeParams["statement_timeout"] = apiReadStatementTimeout

	// With MinConns 0 this does not connect; the first Acquire does.
	pool, err := pgxpool.NewWithConfig(context.Background(), poolCfg)
	if err != nil {
		return nil, fmt.Errorf("create API pool for instance %q: %w", instanceID, err)
	}

	ac := &apiConns{dsn: dsn, pool: pool, slots: make(chan struct{}, apiDedicatedConns)}
	if s.byID == nil {
		s.byID = make(map[string]*apiConns)
	}
	s.byID[instanceID] = ac
	return ac, nil
}

// prune closes the pools of instances for which keep returns false.
func (s *apiConnSet) prune(keep func(instanceID string) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for id, ac := range s.byID {
		if !keep(id) {
			go ac.pool.Close()
			delete(s.byID, id)
		}
	}
}

// closeAll closes every pool and refuses later use.
func (s *apiConnSet) closeAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	for id, ac := range s.byID {
		go ac.pool.Close()
		delete(s.byID, id)
	}
}

// acquireSlot takes a dedicated-connection slot, waiting up to
// apiAcquireTimeout.
func (ac *apiConns) acquireSlot(ctx context.Context, instanceID string) error {
	timer := time.NewTimer(apiAcquireTimeout)
	defer timer.Stop()
	select {
	case ac.slots <- struct{}{}:
		return nil
	case <-timer.C:
		return &BusyError{InstanceID: instanceID}
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (ac *apiConns) releaseSlot() { <-ac.slots }

// ReadConnFor returns a pooled connection to the instance for a live
// dashboard read. Its statement_timeout is 5 s. The caller must call Release
// on it and must not change session state that would outlive the request.
//
// When all pooled connections stay busy for apiAcquireTimeout the error is a
// *BusyError.
func (o *Orchestrator) ReadConnFor(ctx context.Context, instanceID string) (*pgxpool.Conn, error) {
	dsn, err := o.instanceDSN(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	ac, err := o.api.get(instanceID, dsn)
	if err != nil {
		return nil, err
	}

	acquireCtx, cancel := context.WithTimeout(ctx, apiAcquireTimeout)
	defer cancel()

	conn, err := ac.pool.Acquire(acquireCtx)
	if err != nil {
		// The deadline can pass while waiting for a free connection or while
		// dialling a slow server. Only the first is "busy".
		if ctx.Err() == nil && errors.Is(err, context.DeadlineExceeded) &&
			ac.pool.Stat().AcquiredConns() >= ac.pool.Stat().MaxConns() {
			return nil, &BusyError{InstanceID: instanceID}
		}
		return nil, fmt.Errorf("connect to instance %q: %w", instanceID, err)
	}
	return conn, nil
}

// dialDedicated opens a one-off connection inside the instance's dedicated
// connection limit. The slot is returned when the connection is closed.
func (o *Orchestrator) dialDedicated(
	ctx context.Context, instanceID, dsn string, connConfig *pgx.ConnConfig,
) (*pgx.Conn, error) {
	ac, err := o.api.get(instanceID, dsn)
	if err != nil {
		return nil, err
	}
	if err := ac.acquireSlot(ctx, instanceID); err != nil {
		return nil, err
	}

	conn, err := o.dialConfig(ctx, instanceID, connConfig)
	if err != nil {
		ac.releaseSlot()
		return nil, err
	}

	// CleanupDone is closed once the connection is closed, whether by the
	// caller or because it broke.
	go func() {
		<-conn.PgConn().CleanupDone()
		ac.releaseSlot()
	}()
	return conn, nil
}
