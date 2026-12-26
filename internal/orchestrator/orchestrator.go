package orchestrator

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/ios9000/PGPulse_01/internal/collector"
	"github.com/ios9000/PGPulse_01/internal/config"
	"github.com/ios9000/PGPulse_01/internal/connprofile"
	"github.com/ios9000/PGPulse_01/internal/storage"
)

// Orchestrator manages collection across all configured PostgreSQL instances.
// It creates one instanceRunner per enabled instance, each with three interval groups.
type Orchestrator struct {
	cfg           config.Config
	store         collector.MetricStore
	mu            sync.Mutex
	runners       map[string]*instanceRunner
	wg            sync.WaitGroup
	cancel        context.CancelFunc
	logger        *slog.Logger
	evaluator     AlertEvaluator
	dispatcher    AlertDispatcher
	instanceStore storage.InstanceStore // nil when no DB store
	api           apiConnSet            // API-side pools and connection limits
	profiles      *connprofile.Registry // nil when no connection profiles are configured
}

// New creates an Orchestrator. Call Start to begin collection.
// instanceStore may be nil (no DB-backed instance management).
func New(cfg config.Config, store collector.MetricStore, logger *slog.Logger,
	evaluator AlertEvaluator, dispatcher AlertDispatcher,
	instanceStore ...storage.InstanceStore) *Orchestrator {

	var is storage.InstanceStore
	if len(instanceStore) > 0 {
		is = instanceStore[0]
	}

	return &Orchestrator{
		cfg:           cfg,
		store:         store,
		logger:        logger,
		evaluator:     evaluator,
		dispatcher:    dispatcher,
		runners:       make(map[string]*instanceRunner),
		instanceStore: is,
	}
}

// SetConnectionProfiles sets the opened connection profiles that instances
// refer to by name. Call it before Start.
func (o *Orchestrator) SetConnectionProfiles(profiles *connprofile.Registry) {
	o.profiles = profiles
}

// Start connects to all enabled instances and launches collection goroutines.
// Returns an error if no instances could be connected.
func (o *Orchestrator) Start(ctx context.Context) error {
	ctx, cancel := context.WithCancel(ctx)
	o.cancel = cancel

	for _, instCfg := range o.cfg.Instances {
		if instCfg.Enabled != nil && !*instCfg.Enabled {
			o.logger.Info("instance disabled, skipping", "id", instCfg.ID)
			continue
		}

		r := &instanceRunner{
			cfg:            instCfg,
			globalOSMethod: o.cfg.OSMetrics.Method,
			store:          o.store,
			logger:         o.logger,
			evaluator:      o.evaluator,
			dispatcher:     o.dispatcher,
			profiles:       o.profiles,
		}

		if err := r.connect(ctx); err != nil {
			o.logger.Warn("failed to connect to instance, skipping",
				"id", instCfg.ID, "err", err)
			continue
		}

		r.buildCollectors()
		r.start(ctx, &o.wg)
		o.mu.Lock()
		o.runners[instCfg.ID] = r
		o.mu.Unlock()
	}

	o.mu.Lock()
	runnerCount := len(o.runners)
	o.mu.Unlock()

	if runnerCount == 0 {
		cancel()
		return fmt.Errorf("orchestrator: no instances connected")
	}

	// Launch hot-reload loop if we have an instance store.
	if o.instanceStore != nil {
		go o.reloadLoop(ctx)
	}

	o.logger.Info("orchestrator started", "instance_count", runnerCount)
	return nil
}

// reloadLoop polls the instance store every 60 seconds and adjusts runners.
func (o *Orchestrator) reloadLoop(ctx context.Context) {
	ticker := time.NewTicker(60 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			o.reload(ctx)
		}
	}
}

// reload compares DB instances with running runners and starts/stops as needed.
func (o *Orchestrator) reload(ctx context.Context) {
	records, err := o.instanceStore.List(ctx)
	if err != nil {
		o.logger.Warn("hot-reload: failed to list instances from store", "error", err)
		return
	}

	// Build map of desired instances.
	desired := make(map[string]storage.InstanceRecord, len(records))
	for _, rec := range records {
		if rec.Enabled {
			desired[rec.ID] = rec
		}
	}

	o.mu.Lock()
	defer o.mu.Unlock()

	// Stop runners for instances that are no longer in the desired set.
	for id, r := range o.runners {
		if _, ok := desired[id]; !ok {
			o.logger.Info("hot-reload: stopping removed/disabled instance", "id", id)
			r.close()
			delete(o.runners, id)
		}
	}

	// Drop API pools of instances that are neither desired nor in the config.
	o.api.prune(func(id string) bool {
		if _, ok := desired[id]; ok {
			return true
		}
		for _, instCfg := range o.cfg.Instances {
			if instCfg.ID == id {
				return true
			}
		}
		return false
	})

	// Start runners for new instances not yet running.
	for id, rec := range desired {
		if _, running := o.runners[id]; running {
			continue
		}

		instCfg := o.configForRecord(rec)

		r := &instanceRunner{
			cfg:            instCfg,
			globalOSMethod: o.cfg.OSMetrics.Method,
			store:          o.store,
			logger:         o.logger,
			evaluator:      o.evaluator,
			dispatcher:     o.dispatcher,
			profiles:       o.profiles,
		}

		if err := r.connect(ctx); err != nil {
			o.logger.Warn("hot-reload: failed to connect to new instance",
				"id", id, "error", err)
			continue
		}

		r.buildCollectors()
		r.start(ctx, &o.wg)
		o.runners[id] = r
		o.logger.Info("hot-reload: started new instance", "id", id)
	}
}

// configForRecord returns the configuration to run a stored instance with. The
// record is authoritative for what it holds. An instance that is also in the
// YAML file keeps the settings that only exist there (agent, Patroni, etcd,
// intervals, database filters), so they are not lost when it is started here
// because it was unreachable at startup, or was disabled and enabled again.
func (o *Orchestrator) configForRecord(rec storage.InstanceRecord) config.InstanceConfig {
	var instCfg config.InstanceConfig
	for _, c := range o.cfg.Instances {
		if c.ID == rec.ID {
			instCfg = c
			break
		}
	}

	instCfg.ID = rec.ID
	instCfg.Name = rec.Name
	instCfg.DSN = rec.DSN
	instCfg.MaxConns = rec.MaxConns
	if instCfg.MaxConns == 0 {
		instCfg.MaxConns = 5
	}
	if instCfg.Intervals.High == 0 {
		instCfg.Intervals.High = 10 * time.Second
	}
	if instCfg.Intervals.Medium == 0 {
		instCfg.Intervals.Medium = 60 * time.Second
	}
	if instCfg.Intervals.Low == 0 {
		instCfg.Intervals.Low = 300 * time.Second
	}
	return instCfg
}

// ConnFor opens a dedicated connection to the monitored instance identified by
// instanceID, for work that must not share a pooled session (playbook steps,
// EXPLAIN, plan capture). Live dashboard reads use ReadConnFor instead.
//
// At most apiDedicatedConns such connections exist per instance; when they
// stay in use for apiAcquireTimeout the error is a *BusyError.
// The caller is responsible for closing the returned connection.
func (o *Orchestrator) ConnFor(ctx context.Context, instanceID string) (*pgx.Conn, error) {
	dsn, err := o.instanceDSN(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	connConfig, err := pgx.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse DSN for instance %q: %w", instanceID, err)
	}
	return o.dialDedicated(ctx, instanceID, dsn, connConfig)
}

// dialConfig opens a new pgx connection with an already parsed config.
func (o *Orchestrator) dialConfig(ctx context.Context, instanceID string, connConfig *pgx.ConnConfig) (*pgx.Conn, error) {
	connConfig.ConnectTimeout = 5 * time.Second
	if connConfig.RuntimeParams == nil {
		connConfig.RuntimeParams = make(map[string]string)
	}
	connConfig.RuntimeParams["application_name"] = "pgpulse_api"

	conn, err := pgx.ConnectConfig(ctx, connConfig)
	if err != nil {
		return nil, fmt.Errorf("connect to instance %q: %w", instanceID, err)
	}
	return conn, nil
}

// ConnForDB opens a dedicated connection to a specific database on the
// monitored instance. It counts against the same per-instance limit as ConnFor.
// The caller is responsible for closing the returned connection.
func (o *Orchestrator) ConnForDB(ctx context.Context, instanceID, dbName string) (*pgx.Conn, error) {
	dsn, err := o.instanceDSN(ctx, instanceID)
	if err != nil {
		return nil, err
	}
	connConfig, err := connConfigForDB(dsn, dbName)
	if err != nil {
		return nil, fmt.Errorf("instance %q: %w", instanceID, err)
	}
	return o.dialDedicated(ctx, instanceID, dsn, connConfig)
}

// instanceDSN resolves the DSN for the given instance from runners, config, or DB store.
func (o *Orchestrator) instanceDSN(ctx context.Context, instanceID string) (string, error) {
	o.mu.Lock()
	r, ok := o.runners[instanceID]
	o.mu.Unlock()

	if ok {
		return r.cfg.DSN, nil
	}

	for _, instCfg := range o.cfg.Instances {
		if instCfg.ID == instanceID {
			if instCfg.Enabled != nil && !*instCfg.Enabled {
				return "", fmt.Errorf("instance %q is disabled", instanceID)
			}
			return instCfg.DSN, nil
		}
	}

	if o.instanceStore != nil {
		rec, err := o.instanceStore.Get(ctx, instanceID)
		if err == nil && rec != nil {
			if !rec.Enabled {
				return "", fmt.Errorf("instance %q is disabled", instanceID)
			}
			return rec.DSN, nil
		}
	}

	return "", fmt.Errorf("instance %q not found", instanceID)
}

// Stop signals all goroutines to stop, waits for them, then closes all connections.
func (o *Orchestrator) Stop() {
	if o.cancel != nil {
		o.cancel()
	}
	o.wg.Wait()
	o.mu.Lock()
	for _, r := range o.runners {
		r.close()
	}
	o.mu.Unlock()
	o.api.closeAll()
	o.logger.Info("orchestrator stopped")
}
