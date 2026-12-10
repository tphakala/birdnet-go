package analysis

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/getsentry/sentry-go"
	importsapi "github.com/tphakala/birdnet-go/internal/api/v2/imports"
	"github.com/tphakala/birdnet-go/internal/app"
	"github.com/tphakala/birdnet-go/internal/classifier"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/datastore/dbfailure"
	datastoreV2 "github.com/tphakala/birdnet-go/internal/datastore/v2"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/entities"
	"github.com/tphakala/birdnet-go/internal/datastore/v2/migration"
	"github.com/tphakala/birdnet-go/internal/datastore/v2only"
	"github.com/tphakala/birdnet-go/internal/diagnostics"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/observability"
	"github.com/tphakala/birdnet-go/internal/telemetry"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	gorm_logger "gorm.io/gorm/logger"
)

// databaseServiceName is the service name used for logging and diagnostics.
const databaseServiceName = "database"

// schemaCorruptionRecoveryHint is the user-facing instruction emitted alongside every
// v2-schema-corruption log entry. Kept in one place so every call site shows the same
// recovery steps; the path matches the tool's real location on disk.
const schemaCorruptionRecoveryHint = "run tools/db-doctor/db-doctor.py --fix or restore from backup"

// abortOnV2SchemaCorruption inspects an error returned by a v2 schema initializer.
// If the error chains to datastoreV2.ErrV2SchemaCorrupted it logs at Error level with
// the recovery hint and returns a wrapped error the caller must propagate; this stops
// silent fallback to legacy mode that would mask the real failure mode (GitHub #3211).
// Returns nil for non-corruption errors and for nil input so the caller's existing
// fallback path stays in effect for transient problems.
func abortOnV2SchemaCorruption(log logger.Logger, err error, operation, modeLabel string) error {
	if err == nil || !errors.Is(err, datastoreV2.ErrV2SchemaCorrupted) {
		return nil
	}
	log.Error("v2 database schema is corrupted, refusing to fall back to legacy mode",
		logger.Error(err),
		logger.String("mode", modeLabel),
		logger.String("operation", operation),
		logger.String("recovery_hint", schemaCorruptionRecoveryHint))
	return fmt.Errorf("v2 schema corrupted in %s mode, refusing silent fallback to legacy mode: %w; %s", modeLabel, err, schemaCorruptionRecoveryHint)
}

// mixedSchemaGuideURL is the wiki section that explains how to resolve a MySQL or
// MariaDB database holding both enhanced database (v2) and legacy tables. The anchor
// follows the section heading in doc/wiki/database-doctor.md.
const mixedSchemaGuideURL = "https://github.com/tphakala/birdnet-go/wiki/Database-Doctor#mysql-and-mariadb-enhanced-and-legacy-tables-in-one-database"

// mixedSchemaRecoveryHint is the user-facing instruction emitted when startup refuses a
// database that holds both schemas. db-doctor is named only to say it does not cover MySQL.
// An error that names a failed step needs no manual change: fix its cause and restart.
const mixedSchemaRecoveryHint = "if the error names a failed step, fix its cause and restart; otherwise stop BirdNET-Go, back up the database with mysqldump (mariadb-dump on MariaDB), then follow " +
	mixedSchemaGuideURL + "; the db-doctor script supports SQLite only"

// operationStartupReconciliation is the operation field of the startup reconciliation logs.
const operationStartupReconciliation = "startup_reconciliation"

// legacyTailRecoveryHint is the user-facing instruction emitted when startup refuses to
// continue because the legacy records beyond the migration watermark could not be verified.
const legacyTailRecoveryHint = "make sure the database files are readable by the BirdNET-Go user and not damaged, or that the database server is reachable, then restart BirdNET-Go"

// Bounds of the retry of the startup state read while the database server cannot be
// reached. The delay doubles after each wait up to the cap: with 8 attempts the waits are
// 1, 2, 4, 8, 15, 15 and 15 seconds, a minute in total, long enough for a database that
// starts a little after BirdNET-Go and short enough that a real outage ends in a visible
// failed start.
const (
	// startupStateMaxAttempts is the number of times the startup state is read before
	// the start is refused.
	startupStateMaxAttempts = 8
	// startupStateRetryInitialDelay is the wait before the second read.
	startupStateRetryInitialDelay = time.Second
	// startupStateRetryMaxDelay caps the doubling wait between two reads.
	startupStateRetryMaxDelay = 15 * time.Second
)

// startupStateUnknownRecoveryHint is the user-facing instruction emitted when startup
// refuses to continue because the database state could not be read.
const startupStateUnknownRecoveryHint = "make sure the MySQL or MariaDB server is running and reachable from BirdNET-Go, then restart BirdNET-Go"

// Operations that start the text of a classified start error.
const (
	// opRefuseStart starts the text of a refusal after the database server rejected the connection.
	opRefuseStart = "refusing to start"
	// opRefuseUnknownState starts the text of the unknown-state refusal.
	opRefuseUnknownState = "refusing to start before the database state is known"
	// opOpenDatabase starts the text of a failure to open the database.
	opOpenDatabase = "cannot open the database"
)

// failureLogFields returns the log fields that describe a classified failure. They carry
// the kind, the server error number, the settings to check and the hint, and no value
// from the configuration.
func failureLogFields(f *dbfailure.Failure) []logger.Field {
	fields := []logger.Field{
		logger.String("failure_kind", string(f.Kind)),
		logger.String("settings_to_check", strings.Join(f.Settings, ", ")),
		logger.String("recovery_hint", f.Hint),
	}
	if f.MySQLErrorNumber != 0 {
		fields = append(fields, logger.Int("mysql_error", int(f.MySQLErrorNumber)))
	}
	return fields
}

// refuseClassifiedStart logs a classified start failure at Error level and returns it for
// the caller to propagate. The text and the MySQL log fields carry no configuration value;
// the cause is logged only for SQLite, where it holds paths and disk numbers the service
// already logs.
func refuseClassifiedStart(log logger.Logger, startErr *dbfailure.StartError, message, operation string) error {
	fields := append([]logger.Field{logger.Error(startErr), logger.String("operation", operation)},
		failureLogFields(&startErr.Failure)...)
	if startErr.Failure.Backend == dbfailure.BackendSQLite {
		fields = append(fields, logger.String("cause", startErr.Unwrap().Error()))
	}
	log.Error(message, fields...)
	return startErr
}

// abortOnMixedSchema inspects the error of the startup state check. If it chains to
// datastoreV2.ErrMixedSchemaDatabase it logs at Error level with the per-table row
// counts and the recovery hint and returns a wrapped error the caller must propagate.
// Startup stops before any datastore is constructed and drops no table with rows, so
// the decision repeats on every boot until the user acts or the cause of a failed step goes away. Returns nil for
// other errors and for nil input.
func abortOnMixedSchema(log logger.Logger, err error) error {
	if err == nil || !errors.Is(err, datastoreV2.ErrMixedSchemaDatabase) {
		return nil
	}
	log.Error("database holds both enhanced database (v2) tables and legacy tables, refusing to start, no table with rows was dropped",
		logger.Error(err),
		logger.String("recovery_hint", mixedSchemaRecoveryHint))
	return fmt.Errorf("refusing to start on a database with both enhanced and legacy tables: %w; %s", err, mixedSchemaRecoveryHint)
}

// abortOnStartupStateUnknown logs at Error level and returns a wrapped error the caller
// must propagate when err chains to datastoreV2.ErrStartupStateUnknown. Startup stops
// before any datastore is constructed. The reads before it may already have changed the
// database: the state check can drop empty tables of a mixed schema, and with SQLite
// enabled the SQLite consolidation may have run. When the cause is recognised
// (dbfailure.Classify) the returned error is a *dbfailure.StartError that names the settings
// to check and keeps the cause reachable; otherwise the generic hint is appended to the
// text. Returns nil for other errors and for nil input.
func abortOnStartupStateUnknown(log logger.Logger, err error) error {
	if err == nil || !errors.Is(err, datastoreV2.ErrStartupStateUnknown) {
		return nil
	}
	const message = "could not read the database state at startup, refusing to start, no datastore was constructed"
	if failure := dbfailure.Classify(err); failure.Kind != dbfailure.KindUnknown {
		fields := append([]logger.Field{logger.Error(err), logger.String("operation", operationStartupReconciliation)},
			failureLogFields(&failure)...)
		log.Error(message, fields...)
		return dbfailure.NewStartError(opRefuseUnknownState, &failure, err)
	}
	log.Error(message,
		logger.Error(err),
		logger.String("operation", operationStartupReconciliation),
		logger.String("recovery_hint", startupStateUnknownRecoveryHint))
	return fmt.Errorf("%s: %w; %s", opRefuseUnknownState, err, startupStateUnknownRecoveryHint)
}

// waitWithContext waits for d or until ctx is done, whichever comes first, and returns
// the context error in the second case.
func waitWithContext(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// DatabaseService manages the database lifecycle as an app.Service with TierCore shutdown.
// It owns both the primary datastore (v1) and the optional v2 database manager.
type DatabaseService struct {
	settings   *conf.Settings
	metrics    *observability.Metrics
	dataStore  datastore.Interface
	v2Manager  datastoreV2.Manager
	v2OnlyMode bool

	// detectionRepo is the detection repository matching dataStore; set in Start.
	detectionRepo datastore.DetectionRepository

	// checkStartupState reads the database state at startup. It is a field so tests
	// can inject a state; NewDatabaseService sets the real check.
	checkStartupState func(*conf.Settings) datastoreV2.StartupState

	// checkLegacyTail reports whether legacy records beyond the migration watermark are
	// missing from v2. It is a field so tests can inject an outcome; NewDatabaseService
	// sets the real check.
	checkLegacyTail func(*conf.Settings, logger.Logger) (bool, error)

	// checkFreshV2Schema reports whether a MySQL database holds the bare (no v2_ prefix)
	// enhanced schema. It is a field so tests can inject an outcome; NewDatabaseService
	// sets the real probe.
	checkFreshV2Schema func(*conf.Settings) (bool, error)

	// waitStartupRetry waits between two reads of the startup state. It is a field so
	// tests can record the delays without sleeping; NewDatabaseService sets a wait that
	// ends early when the context is done.
	waitStartupRetry func(ctx context.Context, d time.Duration) error

	// legacyMonitor keeps the migration_state telemetry tag, the legacy schema
	// bell notice and the weekly push reminder current. It exists only while
	// the process runs the legacy schema with a state manager.
	legacyMonitor *legacySchemaMonitor

	// probeServer reads the MySQL or MariaDB server version and character sets
	// at startup. It is a field so tests can inject a result; NewDatabaseService
	// sets the real probe.
	probeServer databaseServerProbe

	// serverNotice logs the server probe, sets its telemetry tags and raises
	// the bell notice. It exists only after a MySQL or MariaDB probe.
	serverNotice *databaseServerNotice
}

// NewDatabaseService creates a new DatabaseService with the given settings and metrics.
// The service is not started; call Start() to initialize the databases.
func NewDatabaseService(settings *conf.Settings, metrics *observability.Metrics) *DatabaseService {
	return &DatabaseService{
		settings:           settings,
		metrics:            metrics,
		checkStartupState:  datastoreV2.CheckMigrationStateBeforeStartup,
		checkLegacyTail:    datastoreV2.HasUnmigratedLegacyRecords,
		checkFreshV2Schema: datastoreV2.CheckMySQLHasFreshV2Schema,
		waitStartupRetry:   waitWithContext,
		probeServer:        probeDatabaseServer,
	}
}

// startupReading is one read of the boot decision: the legacy tail check, the startup
// state and, when the install would start in MySQL v2-only mode, the table prefix probe.
type startupReading struct {
	// hasUnmigrated and tailErr are the result of the legacy tail check.
	hasUnmigrated bool
	tailErr       error
	// state is the startup state check.
	state datastoreV2.StartupState
	// mysqlFreshV2 is the answer of the prefix probe; meaningful only when the install
	// would start in MySQL v2-only mode and unknown is nil.
	mysqlFreshV2 bool
	// unknown is non-nil when the boot decision could not be read; it chains to
	// datastoreV2.ErrStartupStateUnknown and no mode or prefix may be chosen on it.
	unknown error
}

// readStartupState reads the boot decision once, in the order the decision needs it: tail
// check, SQLite consolidation, state check, prefix probe. The tail check must run before
// consolidation, which renames the legacy database while it may still hold records the
// worker needs to sync.
func (d *DatabaseService) readStartupState(settings *conf.Settings, log logger.Logger) startupReading {
	var r startupReading
	// Check for unmigrated legacy records from a potential hard crash during tail sync.
	r.hasUnmigrated, r.tailErr = d.checkLegacyTail(settings, log)

	// Check for and perform database consolidation if needed (SQLite only)
	// Skip consolidation when unmigrated records found, or when the tail could not be
	// verified: consolidation renames the legacy database and is never re-examined.
	if settings.Output.SQLite.Enabled && !r.hasUnmigrated && r.tailErr == nil {
		consolidated, err := datastoreV2.CheckAndConsolidateAtStartup(settings.Output.SQLite.Path, log)
		if err != nil {
			log.Error("database consolidation failed", logger.Error(err))
			_ = errors.New(err).
				Component("analysis.database").
				Category(errors.CategoryDatabase).
				Context("operation", "database_consolidation").
				Build()
			// Continue with normal startup - consolidation can be retried
		} else if consolidated {
			log.Info("database consolidation completed, continuing startup")
		}
	} else if r.hasUnmigrated {
		log.Info("deferring database consolidation until unmigrated records are synced")
	}

	// Check migration state before initializing database
	// This allows us to skip the legacy database when migration is complete
	r.state = d.checkStartupState(settings)
	if errors.Is(r.state.Error, datastoreV2.ErrStartupStateUnknown) {
		r.unknown = r.state.Error
		return r
	}

	wouldBeV2Only := r.state.MigrationStatus == entities.MigrationStatusCompleted && r.state.V2Available
	if !wouldBeV2Only {
		return r
	}
	// The tail check matters only for an install that would start in v2-only mode. An
	// unreachable server is not a verdict on the tail, so read the unit again.
	if r.tailErr != nil {
		if errors.IsConnectivityError(r.tailErr) {
			r.unknown = fmt.Errorf("%w: %w", datastoreV2.ErrStartupStateUnknown, r.tailErr)
		}
		return r
	}
	// Mirror the branch order of initializeV2OnlyMode: the table prefix is chosen only
	// for MySQL without SQLite, and only from a probe that could answer.
	if !r.hasUnmigrated && settings.Output.MySQL.Enabled && !settings.Output.SQLite.Enabled {
		fresh, err := d.checkFreshV2Schema(settings)
		if err != nil {
			r.unknown = err
			return r
		}
		r.mysqlFreshV2 = fresh
	}
	return r
}

// awaitStartupState reads the boot decision, reading it again while it is unknown and the
// cause is a connectivity failure, at most startupStateMaxAttempts times with a doubling,
// capped wait. A cause that cannot heal is returned at once. The returned error chains to
// datastoreV2.ErrStartupStateUnknown; when it is nil the reading is known.
func (d *DatabaseService) awaitStartupState(ctx context.Context, settings *conf.Settings, log logger.Logger) (startupReading, error) {
	delay := startupStateRetryInitialDelay
	for attempt := 1; ; attempt++ {
		reading := d.readStartupState(settings, log)
		if reading.unknown == nil {
			return reading, nil
		}
		if attempt >= startupStateMaxAttempts || !errors.IsConnectivityError(reading.unknown) {
			return reading, reading.unknown
		}
		log.Warn("database server not reachable while reading the startup state, retrying",
			logger.Int("attempt", attempt),
			logger.Int("max_attempts", startupStateMaxAttempts),
			logger.Duration("retry_in", delay),
			logger.Error(reading.unknown),
			logger.String("operation", operationStartupReconciliation))
		if err := d.waitStartupRetry(ctx, delay); err != nil {
			return reading, fmt.Errorf("%w: waiting to read the startup state again: %w", reading.unknown, err)
		}
		delay = min(2*delay, startupStateRetryMaxDelay)
	}
}

// Name returns a human-readable identifier for logging and diagnostics.
func (d *DatabaseService) Name() string {
	return databaseServiceName
}

// ShutdownTier returns app.TierCore so the database is shut down last
// with a guaranteed independent timeout budget.
func (d *DatabaseService) ShutdownTier() app.ShutdownTier {
	return app.TierCore
}

// DataStore returns the primary datastore, or nil if not yet started.
func (d *DatabaseService) DataStore() datastore.Interface {
	return d.dataStore
}

// DetectionRepository returns the detection repository for the active database, or
// nil if not yet started. A v2 database gets its own repository, which stores and
// reads back each detection's own instant; the legacy modes get the bridge over the legacy datastore.
func (d *DatabaseService) DetectionRepository() datastore.DetectionRepository {
	return d.detectionRepo
}

// V2Manager returns the v2 database manager, or nil if not yet started.
func (d *DatabaseService) V2Manager() datastoreV2.Manager {
	return d.v2Manager
}

// IsV2OnlyMode returns whether the database is operating in v2-only mode.
func (d *DatabaseService) IsV2OnlyMode() bool {
	return d.v2OnlyMode
}

// Start initializes and opens the database connections.
// It handles three startup paths: v2-only (post-migration), fresh install, and legacy mode.
// It also sets the detection repository that matches the datastore it opened: the v2 repository
// on a v2 database, the datastore bridge otherwise.
// When a MySQL or MariaDB database holds both enhanced database (v2) tables and legacy
// tables, the startup state check keeps the side that holds data and drops only the
// other side's empty tables. Start refuses, dropping no table with rows, only when no side can be
// kept without losing rows, a table cannot be read or an empty table cannot be removed
// (datastoreV2.ErrMixedSchemaDatabase). A lost connection while that schema is probed or
// reconciled is not such a refusal: it is an unknown state like the one below, so a
// refusal on ErrMixedSchemaDatabase means a cause other than a lost connection.
// When a MySQL or MariaDB server cannot be reached while the boot decision is read (tail
// check, state check, table prefix probe), Start reads it again with a bounded, capped
// backoff (startupStateMaxAttempts) and then refuses to start before any datastore is
// constructed (datastoreV2.ErrStartupStateUnknown), so no mode or table prefix is chosen
// on a failed read. A MySQL or MariaDB server that rejects the connection (1044, 1045,
// 1049, 3159) is refused the same way, before any datastore is constructed, and the
// returned error names the settings to check. Any other state check error keeps the
// legacy fallback and is logged at Warn level.
// Migration infrastructure is initialized when not in v2-only mode; on a legacy
// install with a migration state manager it also starts the monitor that keeps
// the migration_state telemetry tag, the legacy schema bell notice and the
// weekly push reminder current, and logs the legacy schema startup WARN once
// (the monitor logs it, or this method when no state manager exists).
// When the legacy records beyond the migration watermark cannot be verified it skips
// SQLite consolidation, and refuses to start before any datastore is constructed if the
// migration is complete. The startup state check runs first and may already have
// reconciled empty tables.
//
//nolint:gocognit,gocyclo // Database initialization requires handling multiple startup paths with detailed logging
func (d *DatabaseService) Start(ctx context.Context) error {
	settings := d.settings

	// If Start fails after opening the database, clean up to prevent resource leaks.
	// The App framework only calls Stop() on services that started successfully ([:i]),
	// so the failing service must clean up after itself.
	startSucceeded := false
	defer func() {
		if !startSucceeded {
			log := GetLogger()
			d.closeV2Database(log)
			d.closeDataStore(log)
		}
	}()

	// Read the boot decision (legacy tail check, consolidation, state check and the MySQL
	// table prefix probe) as one unit. When the database server cannot be reached the
	// read is repeated; if it stays unknown the start is refused before any datastore is
	// constructed, so no mode or table prefix is ever chosen on a failed read.
	datastoreLog := logger.Global().Module("datastore")
	reading, err := d.awaitStartupState(ctx, settings, datastoreLog)
	if abortErr := abortOnStartupStateUnknown(datastoreLog, err); abortErr != nil {
		return abortErr
	}
	hasUnmigrated, tailErr, startupState := reading.hasUnmigrated, reading.tailErr, reading.state
	d.v2OnlyMode = startupState.MigrationStatus == entities.MigrationStatusCompleted && startupState.V2Available
	freshInstall := startupState.FreshInstall

	// A server that rejected the connection while the state was read would reject the
	// datastore too: refuse below, after the boot journal, before any datastore exists.
	var rejection *dbfailure.StartError
	if settings.Output.MySQL.Enabled && startupState.Error != nil {
		if failure := dbfailure.Classify(startupState.Error); failure.ServerRejected() {
			rejection = dbfailure.NewStartError(opRefuseStart, &failure, startupState.Error)
		}
	}

	// An unverified legacy tail only matters when it would let the install start in
	// v2-only mode, which skips the tail-sync worker. Refuse before anything is opened.
	if tailErr != nil {
		if d.v2OnlyMode {
			d.v2OnlyMode = false
			datastoreLog.Error("could not verify legacy records beyond the migration watermark, refusing to start in enhanced database mode, no SQLite consolidation was run and no datastore was constructed",
				logger.Error(tailErr),
				logger.String("operation", operationStartupReconciliation),
				logger.String("recovery_hint", legacyTailRecoveryHint))
			return fmt.Errorf("refusing to start before the legacy records are verified: %w; %s", tailErr, legacyTailRecoveryHint)
		}
		if rejection == nil {
			datastoreLog.Warn("could not verify legacy records beyond the migration watermark, not needed for this start",
				logger.Error(tailErr),
				logger.String("operation", operationStartupReconciliation))
		}
	}

	// Override v2-only mode when unmigrated legacy records were found. This forces
	// the system to start with the legacy DB so the worker can tail-sync the stragglers.
	// Consolidation will complete on the next clean restart.
	if hasUnmigrated && d.v2OnlyMode {
		datastoreLog.Warn("deferring v2-only mode: unmigrated legacy records found, will sync via tail sync",
			logger.String("operation", operationStartupReconciliation))
		d.v2OnlyMode = false
		startupState.LegacyRequired = true
	}

	// Log startup mode detection
	switch {
	case d.v2OnlyMode:
		datastoreLog.Info("migration completed, starting in enhanced database mode",
			logger.String("migration_status", string(startupState.MigrationStatus)),
			logger.String("operation", "startup_mode_check"))
	case freshInstall:
		GetLogger().Info("fresh installation detected, initializing v2 schema",
			logger.String("database_path", settings.Output.SQLite.Path),
			logger.String("operation", "startup_mode_check"))
	case rejection != nil:
		// Refused below, after the boot journal.
	case startupState.Error != nil && !errors.Is(startupState.Error, datastoreV2.ErrMixedSchemaDatabase):
		GetLogger().Warn("database state check failed, starting with the legacy database",
			logger.String("decision", startupState.Decision),
			logger.String("migration_status", string(startupState.MigrationStatus)),
			logger.Error(startupState.Error),
			logger.String("operation", "startup_mode_check"))
	default:
		GetLogger().Debug("migration state check completed",
			logger.String("migration_status", string(startupState.MigrationStatus)),
			logger.Bool("v2_available", startupState.V2Available),
			logger.Bool("legacy_required", startupState.LegacyRequired),
			logger.String("operation", "startup_mode_check"))
	}

	// Journal the boot snapshot before any database file is created, so the
	// recorded path facts match what the startup decision saw (a fresh
	// install must record configured_exists=false). diagnostics is
	// telemetry-free by design; report the returned anomalies to Sentry here.
	_, bootAnomalies := diagnostics.RecordBoot(diagnostics.Default(), bootParamsFromStartup(settings, startupState))
	for i := range bootAnomalies {
		// CaptureMessage self-gates on the telemetry opt-in and scrubs the
		// message; the journal record is already written regardless.
		telemetry.CaptureMessage(
			fmt.Sprintf("Boot anomaly: %s (%s)", bootAnomalies[i].Kind, bootAnomalies[i].Message),
			sentry.LevelWarning,
			"diagnostics",
		)
	}

	// A database holding both schemas that cannot be reconciled without losing rows is never
	// opened: neither the legacy fallback below nor the unmigrated-records override above
	// may pick a side for the user.
	if err := abortOnMixedSchema(datastoreLog, startupState.Error); err != nil {
		return err
	}

	// A MySQL or MariaDB server that rejected the connection is never opened: the legacy
	// fallback would fail the same way and only hide the cause.
	if rejection != nil {
		return refuseClassifiedStart(datastoreLog, rejection,
			"the database server rejected the connection, refusing to start, no datastore was constructed",
			operationStartupReconciliation)
	}

	// Initialize database access based on startup state
	var v2OnlyDatastore *v2only.Datastore

	switch {
	case d.v2OnlyMode:
		// Post-migration: use birdnet_v2.db with V2OnlyDatastore
		var err error
		v2OnlyDatastore, err = initializeV2OnlyMode(settings, reading.mysqlFreshV2)
		if err != nil {
			if corrErr := abortOnV2SchemaCorruption(datastoreLog, err,
				"initialize_enhanced_database_mode", "v2-only"); corrErr != nil {
				return corrErr
			}
			// Non-corruption errors (disk, permissions, etc.) keep the legacy fallback so
			// the app remains usable in a degraded mode while the operator investigates.
			datastoreLog.Warn("enhanced database mode initialization failed, falling back to legacy mode",
				logger.Error(err),
				logger.String("operation", "initialize_enhanced_database_mode"))
			d.dataStore = datastore.New(settings)
			d.v2OnlyMode = false
		} else {
			d.dataStore = v2OnlyDatastore
			// Set global enhanced database flag
			datastoreV2.SetEnhancedDatabaseMode()
			// Notify the API layer that we're in v2-only mode
			importsapi.SetV2OnlyMode()
			// Set the v2 database manager
			d.v2Manager = v2OnlyDatastore.Manager()
		}

	case freshInstall:
		// Fresh install: create at configured path with v2 schema
		// Load eBird taxonomy for species code lookups in analytics endpoints.
		_, freshSciIndex, _ := classifier.LoadTaxonomyData("")
		var err error
		v2OnlyDatastore, err = v2only.InitializeFreshInstall(settings, GetLogger(), freshSciIndex)
		if err != nil {
			if corrErr := abortOnV2SchemaCorruption(GetLogger(), err,
				"initialize_fresh_install", "fresh-install"); corrErr != nil {
				return corrErr
			}
			// Non-corruption errors fall back to legacy mode for graceful degradation.
			GetLogger().Warn("fresh install failed, falling back to legacy mode",
				logger.Error(err),
				logger.String("operation", "initialize_fresh_install"))
			d.dataStore = datastore.New(settings)
		} else {
			d.dataStore = v2OnlyDatastore
			// Fresh install is now effectively v2-only mode
			d.v2OnlyMode = true
			// Set global enhanced database flag
			datastoreV2.SetEnhancedDatabaseMode()
			// Notify the API layer that we're in v2-only mode
			importsapi.SetV2OnlyMode()
			// Set the v2 database manager
			d.v2Manager = v2OnlyDatastore.Manager()
			// Journal the fresh-database creation. A MySQL fresh install has
			// no file path; journal an empty path rather than the unused
			// sqlite setting.
			freshDBPath := ""
			if !settings.Output.MySQL.Enabled {
				freshDBPath = settings.Output.SQLite.Path
			}
			diagnostics.RecordFreshDB(diagnostics.Default(),
				freshDBPath, datastoreV2.DecisionFreshInstall)
		}

	default:
		// Legacy mode: use legacy datastore
		d.dataStore = datastore.New(settings)
	}

	// Pick the detection repository for the active database. A v2 database stores and
	// reads back each detection's own instant; the legacy modes keep the bridge over the legacy datastore.
	if d.v2OnlyMode && v2OnlyDatastore != nil {
		d.detectionRepo = v2only.NewDetectionRepository(v2OnlyDatastore)
	} else {
		d.detectionRepo = datastore.NewDetectionRepository(d.dataStore, nil)
	}

	// Connect metrics to datastore before opening
	d.dataStore.SetMetrics(d.metrics.Datastore)
	d.dataStore.SetSunCalcMetrics(d.metrics.SunCalc)

	// Only validate disk space and open for legacy mode (v2-only mode already opened)
	if !d.v2OnlyMode {
		// Validate disk space before attempting to open the database
		// This prevents startup failures due to insufficient disk space
		// ValidateStartupDiskSpace already returns a fully structured error, so we return it directly
		if err := datastore.ValidateStartupDiskSpace(settings.Output.SQLite.Path); err != nil {
			if failure := dbfailure.Classify(err); failure.Kind != dbfailure.KindUnknown {
				return refuseClassifiedStart(GetLogger(), dbfailure.NewStartError(opOpenDatabase, &failure, err),
					"disk space validation failed", "validate_startup_disk_space")
			}
			GetLogger().Error("disk space validation failed",
				logger.Error(err),
				logger.String("operation", "validate_startup_disk_space"))
			return err
		}

		// Open a connection to the database and handle possible errors.
		if err := d.dataStore.Open(); err != nil {
			if failure := dbfailure.Classify(err); failure.Kind != dbfailure.KindUnknown {
				return refuseClassifiedStart(GetLogger(), dbfailure.NewStartError(opOpenDatabase, &failure, err),
					"failed to open database", "open_database")
			}
			GetLogger().Error("failed to open database",
				logger.Error(err),
				logger.String("operation", "open_database"))
			return err // Return error to stop execution if database connection fails.
		}
	}

	// Set datastore schema version as a Sentry tag for telemetry
	schemaVersion := d.dataStore.SchemaVersion()
	telemetry.SetDatastoreSchemaTag(schemaVersion)

	// Initialize v2 migration infrastructure only if not in enhanced database mode
	// In enhanced database mode, migration is already complete - no need for migration infrastructure
	if !d.v2OnlyMode {
		// This sets up the StateManager and Worker for the database migration API.
		// Store the returned manager so Stop() can close the v2 database connection.
		infra, err := initializeMigrationInfrastructure(settings, d.dataStore)
		if err != nil {
			// Schema corruption during migration setup is the same silent-fallback class
			// of failure the v2-only and fresh-install arms now refuse. A migration v2
			// database with a missing column will lose every detection the worker tries
			// to tail-sync, exactly the symptom from GitHub #3211; surface it instead of
			// hiding behind a Warn.
			if corrErr := abortOnV2SchemaCorruption(GetLogger(), err,
				"initialize_migration_infrastructure", "migration"); corrErr != nil {
				return corrErr
			}
			// Non-corruption migration setup failures remain optional: the legacy
			// datastore is already open and the app stays usable in degraded mode.
			GetLogger().Warn("migration infrastructure initialization failed",
				logger.Error(err),
				logger.String("operation", "initialize_migration_infrastructure"))
		}
		if infra != nil {
			d.v2Manager = infra.manager
			if infra.states != nil {
				d.legacyMonitor = newLegacySchemaMonitor(infra.states, legacySchemaPollInterval, datastoreLog,
					schemaVersion == datastore.SchemaVersionLegacy)
				if infra.metadata != nil {
					d.legacyMonitor.setReminder(newLegacyReminder(infra.metadata,
						func() *conf.Settings { return conf.CurrentOrFallback(d.settings) },
						d.settings.BuildDate, legacySchemaPollInterval, datastoreLog))
				}
			}
		}
		if d.legacyMonitor == nil && schemaVersion == datastore.SchemaVersionLegacy {
			// Legacy schema without a readable migration state.
			_ = telemetry.SetMigrationStateTag(migrationTagUnavailable)
			logLegacySchemaWarning(datastoreLog, migration.LegacyNoticeNone, migrationTagUnavailable)
		}
	} else {
		datastoreLog.Debug("skipping migration infrastructure in enhanced database mode",
			logger.String("operation", "initialize_migration_infrastructure"))
	}

	// Start the monitor last so the failure defer above never has to stop it.
	if d.legacyMonitor != nil {
		d.legacyMonitor.start()
	}

	d.probeDatabaseServer(datastoreLog)

	startSucceeded = true
	return nil
}

// probeDatabaseServer runs the one-shot MySQL or MariaDB server check. It
// does nothing for SQLite or without a v2 manager, runs under its own bounded
// context, and only logs: a failed probe never fails startup.
func (d *DatabaseService) probeDatabaseServer(log logger.Logger) {
	if d.probeServer == nil || d.v2Manager == nil || !d.v2Manager.IsMySQL() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), databaseServerProbeTimeout)
	defer cancel()
	report := d.probeServer(ctx, d.v2Manager.DB())
	d.serverNotice = newDatabaseServerNotice(log)
	d.serverNotice.report(&report)
}

// bootParamsFromStartup maps settings and the datastore startup state into
// plain-typed diagnostics boot parameters. Kept as a pure function for
// testability; RecordBoot itself is best-effort.
func bootParamsFromStartup(settings *conf.Settings, st datastoreV2.StartupState) *diagnostics.BootParams {
	p := &diagnostics.BootParams{
		Version:         settings.Version,
		BuildDate:       settings.BuildDate,
		StartupDecision: st.Decision,
		MigrationState:  string(st.MigrationStatus),
	}

	if cfgPath, err := conf.FindConfigFile(); err == nil {
		p.ConfigPath = cfgPath
		p.ConfigExisted = true
	}
	if created, path := conf.DefaultConfigCreated(); created {
		p.ConfigDefaulted = true
		// The config file on disk was generated by THIS process during
		// Load, so it did not exist before boot: never report
		// config_existed=true together with config_defaulted=true.
		p.ConfigExisted = false
		if p.ConfigPath == "" {
			p.ConfigPath = path
		}
	}

	if dir, err := conf.ResolveConfigDir(); err == nil {
		p.ConfigDir = dir
	}

	if settings.Output.MySQL.Enabled {
		p.Dialect = datastore.DialectMySQL
		return p
	}
	p.Dialect = datastore.DialectSQLite
	p.ConfiguredDBPath = settings.Output.SQLite.Path
	p.V2SidecarPath = datastoreV2.V2MigrationPathFromConfigured(settings.Output.SQLite.Path)
	if abs, err := filepath.Abs(settings.Output.SQLite.Path); err == nil {
		p.DataDir = filepath.Dir(abs)
	}
	return p
}

// Stop gracefully shuts down the database connections with WAL checkpoints. It stops
// the migration state monitor and the migration worker (waiting for it, bounded, so a
// final drain that finishes in time completes first), closes the v2 database, then
// closes the primary datastore. When the worker is still running after its wait, the
// primary datastore stays open until the process exits, since the worker may read it;
// the v2 database is closed all the same, so nothing the worker starts after that
// reaches it; a v2 transaction already open may still run its statements and commit.
// Calling Stop again closes the primary datastore once the worker has exited.
func (d *DatabaseService) Stop(ctx context.Context) error {
	log := GetLogger()

	if d.serverNotice != nil {
		d.serverNotice.stop()
		d.serverNotice = nil
	}

	// Stop the state monitor first so nothing reads the database after it closes.
	if d.legacyMonitor != nil {
		d.legacyMonitor.stop()
		d.legacyMonitor = nil
	}

	// Stop the migration worker and wait for it before closing databases.
	workerErr := importsapi.StopMigrationWorker(ctx)

	// Close v2 database (only in migration mode, not v2-only).
	if !d.v2OnlyMode {
		d.closeV2Database(log)
	}

	// Close primary datastore, unless the worker may still read it.
	if workerErr != nil {
		log.Warn("migration worker is still running, leaving the legacy database open until the process exits",
			logger.Error(workerErr))
		return nil
	}
	d.closeDataStore(log)

	return nil
}

// closeDataStore performs a WAL checkpoint and closes the primary datastore.
// Safe to call multiple times: nils out the datastore and detection repository references.
func (d *DatabaseService) closeDataStore(log logger.Logger) {
	store := d.dataStore
	d.dataStore = nil
	d.detectionRepo = nil
	if store == nil {
		return
	}

	// If this is an SQLite store, perform WAL checkpoint before closing.
	if sqliteStore, ok := store.(*datastore.SQLiteStore); ok {
		log.Info("performing SQLite WAL checkpoint",
			logger.String("operation", "wal_checkpoint_before_shutdown"))
		if err := sqliteStore.CheckpointWAL(); err != nil {
			errStr := err.Error()
			if strings.Contains(errStr, "database is closed") || strings.Contains(errStr, "nil pointer") {
				log.Warn("database already closed during WAL checkpoint",
					logger.String("operation", "wal_checkpoint"),
					logger.String("error_type", "database_closed"))
			} else {
				log.Warn("WAL checkpoint failed",
					logger.Error(err),
					logger.String("operation", "wal_checkpoint"),
					logger.Bool("continuing_shutdown", true))
			}
		}
	}

	if err := store.Close(); err != nil {
		log.Error("failed to close database",
			logger.Error(err),
			logger.String("operation", "close_database"))
	} else {
		log.Info("successfully closed database",
			logger.String("operation", "close_database"))
	}
}

// v2SchemaResetMarker is the filename written next to the v2 database after a
// self-healing deletion. If Initialize() fails again with ErrV2SchemaCorrupted
// and this file already exists, the self-healing loop is broken to prevent
// infinite crash-delete cycles.
const v2SchemaResetMarker = ".v2_schema_reset"

// initializeV2WithSelfHealing wraps v2 Manager.Initialize() with automatic
// recovery for empty, schema-corrupted databases. When Initialize() returns
// ErrV2SchemaCorrupted and the database contains no user data, the database
// file (plus WAL/SHM) is deleted so the caller can recreate the manager and
// retry. A marker file prevents infinite crash loops.
//
// Returns nil when Initialize succeeded or when the database was deleted (in
// the second case the caller must recreate the manager and call Initialize
// again; it tells the cases apart by whether v2Path still exists), or the
// original/wrapped error when self-healing is not possible.
func initializeV2WithSelfHealing(manager datastoreV2.Manager, v2Path string, log logger.Logger) error {
	// Attempt normal initialization.
	err := manager.Initialize()
	if err == nil {
		// Success: clean up any stale marker from a previous recovery.
		markerPath := filepath.Join(filepath.Dir(v2Path), v2SchemaResetMarker)
		if removeErr := os.Remove(markerPath); removeErr != nil && !os.IsNotExist(removeErr) {
			log.Warn("failed to remove stale schema reset marker",
				logger.Error(removeErr),
				logger.String("marker", markerPath))
		}
		return nil
	}
	if !errors.Is(err, datastoreV2.ErrV2SchemaCorrupted) {
		// Not a schema corruption error: return as-is.
		return err
	}
	// Schema corrupted: attempt self-healing below.
	log.Warn("v2 schema corruption detected, evaluating self-healing",
		logger.Error(err),
		logger.String("path", v2Path))

	// Guard: if the marker already exists, a previous reset did not help.
	markerPath := filepath.Join(filepath.Dir(v2Path), v2SchemaResetMarker)
	if _, statErr := os.Stat(markerPath); statErr == nil {
		log.Error("v2 schema reset marker already exists, aborting self-healing to prevent crash loop",
			logger.String("marker", markerPath))
		return fmt.Errorf("v2 schema still corrupted after previous reset (marker %s exists): %w",
			v2SchemaResetMarker, datastoreV2.ErrV2SchemaCorrupted)
	}

	// Guard: only delete if the database has no user data.
	if !isV2DatabaseSafeToDelete(v2Path, log) {
		log.Error("v2 database contains user data, cannot auto-delete",
			logger.String("path", v2Path))
		return fmt.Errorf("v2 schema corrupted but database contains user data, manual cleanup required: %w",
			datastoreV2.ErrV2SchemaCorrupted)
	}

	// Write the marker BEFORE deleting so a crash mid-delete still prevents loops.
	markerContent := fmt.Sprintf("reset at %s\n", time.Now().UTC().Format(time.RFC3339))
	if writeErr := os.WriteFile(markerPath, []byte(markerContent), 0o600); writeErr != nil {
		log.Error("failed to write schema reset marker",
			logger.Error(writeErr),
			logger.String("marker", markerPath))
		return fmt.Errorf("cannot write reset marker: %w", writeErr)
	}

	// Close the manager before deleting the file.
	if closeErr := manager.Close(); closeErr != nil {
		log.Warn("failed to close v2 manager before self-healing delete",
			logger.Error(closeErr))
	}

	// Delete the database file and its WAL/SHM companions.
	// The main database file MUST be removed: if it fails, return an error
	// because the manager is already closed and the caller would proceed
	// with a closed manager.
	for _, suffix := range []string{"", "-wal", "-shm"} {
		path := v2Path + suffix
		if removeErr := os.Remove(path); removeErr != nil && !os.IsNotExist(removeErr) {
			if suffix == "" {
				// Main database file removal failed: this is fatal for self-healing
				return fmt.Errorf("failed to remove corrupt v2 database file %s: %w", path, removeErr)
			}
			log.Warn("failed to remove v2 companion file during self-healing",
				logger.Error(removeErr),
				logger.String("path", path))
		}
	}

	log.Info("deleted corrupted empty v2 database for recreation",
		logger.String("path", v2Path),
		logger.String("operation", "self_healing_schema_reset"))

	return nil
}

// isV2DatabaseSafeToDelete opens the v2 database read-only and checks whether
// it contains any user data. Returns true only when all user-facing tables are
// empty and no migration is in progress.
func isV2DatabaseSafeToDelete(dbPath string, log logger.Logger) bool {
	// Open database in read-only mode.
	// Use safe separator in case dbPath already contains query parameters.
	sep := "?"
	if strings.Contains(dbPath, "?") {
		sep = "&"
	}
	dsn := dbPath + sep + "mode=ro&_journal_mode=WAL&_busy_timeout=5000"
	db, err := gorm.Open(sqlite.Open(dsn), &gorm.Config{
		Logger: gorm_logger.Default.LogMode(gorm_logger.Silent),
	})
	if err != nil {
		log.Warn("cannot open v2 database for safety check",
			logger.Error(err),
			logger.String("path", dbPath))
		return false
	}
	defer func() {
		if sqlDB, dbErr := db.DB(); dbErr == nil {
			_ = sqlDB.Close()
		}
	}()

	// Check user-data tables: if ANY has rows, the database is not safe to delete.
	userTables := []string{"detections", "alert_rules", "detection_reviews", "dynamic_thresholds"}
	for _, table := range userTables {
		var exists int64
		// Check if the table exists before querying it.
		if err := db.Raw("SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name=?", table).Scan(&exists).Error; err != nil || exists == 0 {
			continue // Table doesn't exist, OK.
		}
		var rowCount int64
		if err := db.Raw("SELECT COUNT(*) FROM `" + table + "`").Scan(&rowCount).Error; err != nil {
			log.Warn("failed to count rows in table during safety check",
				logger.Error(err),
				logger.String("table", table))
			return false // Cannot confirm empty, be safe.
		}
		if rowCount > 0 {
			log.Warn("v2 database has user data, not safe to delete",
				logger.String("table", table),
				logger.Int64("rows", rowCount))
			return false
		}
	}

	// Check migration state: if a migration is active, do not delete.
	// Check both current (migration_states) and pre-PR#2165 (migration_state) table names
	// in case corruption happened before the rename could run.
	var migrationTableName string
	if err := db.Raw("SELECT name FROM sqlite_master WHERE type='table' AND name IN ('migration_states', 'migration_state') LIMIT 1").Scan(&migrationTableName).Error; err == nil && migrationTableName != "" {
		var state string
		if err := db.Raw("SELECT state FROM `" + migrationTableName + "` WHERE id = 1").Scan(&state).Error; err == nil {
			unsafeStates := map[string]bool{
				string(entities.MigrationStatusMigrating):  true,
				string(entities.MigrationStatusCompleted):  true,
				string(entities.MigrationStatusDualWrite):  true,
				string(entities.MigrationStatusValidating): true,
				string(entities.MigrationStatusCutover):    true,
				string(entities.MigrationStatusPaused):     true,
			}
			if unsafeStates[state] {
				log.Warn("v2 database has active migration state, not safe to delete",
					logger.String("migration_state", state))
				return false
			}
		}
	}

	return true
}

// closeV2Database performs a WAL checkpoint and closes the v2 database.
// Safe to call multiple times: nils out the reference after close.
func (d *DatabaseService) closeV2Database(log logger.Logger) {
	manager := d.v2Manager
	d.v2Manager = nil
	if manager == nil {
		return
	}

	// Determine database type for logging.
	dbType := "SQLite"
	if manager.IsMySQL() {
		dbType = "MySQL"
	}

	// Stash path before close (may not be available after).
	dbPath := manager.Path()

	// Perform WAL checkpoint before closing (SQLite only, no-op for MySQL).
	if !manager.IsMySQL() {
		log.Info("performing v2 SQLite WAL checkpoint",
			logger.String("operation", "v2_wal_checkpoint_before_shutdown"))

		if err := manager.CheckpointWAL(); err != nil {
			log.Warn("v2 WAL checkpoint failed",
				logger.Error(err),
				logger.String("operation", "v2_wal_checkpoint"))
		}
	}

	log.Info("closing v2 database",
		logger.String("type", dbType),
		logger.String("path", dbPath),
		logger.String("operation", "v2_database_close"))

	if err := manager.Close(); err != nil {
		log.Error("failed to close v2 database",
			logger.Error(err),
			logger.String("type", dbType),
			logger.String("operation", "v2_database_close"))
	} else {
		log.Info("v2 database closed successfully",
			logger.String("type", dbType),
			logger.String("path", dbPath))
	}
}
