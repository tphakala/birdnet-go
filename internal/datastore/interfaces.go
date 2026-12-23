// interfaces.go: this code defines the interface for the database operations
package datastore

//go:generate mockery

// IMPORTANT: When the Interface definition in this file changes:
// 1. DO NOT manually edit mock files
// 2. Run: go generate ./internal/datastore
// 3. The mockery tool will automatically regenerate all mocks
// 4. Generated mocks are in: internal/datastore/mocks/
// 5. Configuration is in: .mockery.yaml at project root
//
// This saves significant manual work and ensures mocks stay in sync with interfaces.

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore/dbstats"
	"github.com/tphakala/birdnet-go/internal/datastore/entities"
	"github.com/tphakala/birdnet-go/internal/detection"
	"github.com/tphakala/birdnet-go/internal/diskmanager"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/observability/metrics"
	"github.com/tphakala/birdnet-go/internal/suncalc" // Import suncalc
	"github.com/tphakala/birdnet-go/internal/wallclock"
	"gorm.io/gorm"
	"gorm.io/gorm/clause"
	gormlogger "gorm.io/gorm/logger"
)

// Database dialect constants.
// NOTE: These must be lowercase to match GORM's dialector.Name() output.
const (
	DialectUnknown = "unknown"
	DialectSQLite  = "sqlite"
	DialectMySQL   = "mysql"
)

// Time-of-day filter constants for detection queries.
const (
	TimeOfDayAny     = "any"
	TimeOfDayDay     = "day"
	TimeOfDayNight   = "night"
	TimeOfDaySunrise = "sunrise"
	TimeOfDaySunset  = "sunset"
	TimeOfDayUnknown = "unknown"
)

// Sentinel errors for not found cases
var (
	// ErrNoteReviewNotFound indicates the requested note review was not found.
	ErrNoteReviewNotFound = errors.Newf("note review not found").Component("datastore").Category(errors.CategoryNotFound).Build()
	// ErrNoteLockNotFound indicates the requested note lock was not found.
	ErrNoteLockNotFound = errors.Newf("note lock not found").Component("datastore").Category(errors.CategoryNotFound).Build()
	// ErrImageCacheNotFound indicates the requested image cache entry was not found.
	ErrImageCacheNotFound = errors.Newf("image cache not found").Component("datastore").Category(errors.CategoryNotFound).Build()
	// ErrNotificationHistoryNotFound indicates no notification history record exists for the given species and type.
	ErrNotificationHistoryNotFound = errors.Newf("notification history not found").Component("datastore").Category(errors.CategoryNotFound).Build()
	// ErrDBNotConnected indicates the database is not connected, but partial stats may be available.
	ErrDBNotConnected = errors.Newf("database not connected").Component("datastore").Category(errors.CategorySystem).Build()
)

// StoreInterface abstracts the underlying database implementation and defines the interface for database operations.
//
// Migration Note: For detection-specific CRUD operations, prefer using DetectionRepository
// (see repository.go) which works with domain models (detection.Result) instead of
// persistence models (Note). For the legacy store, the DetectionRepository wraps Interface
// and handles conversion between domain and persistence layers; a v2 database has its own
// implementation (v2only.NewDetectionRepository).
//
// Optional methods:
// Schema version constants for datastore implementations.
const (
	// SchemaVersionLegacy identifies the legacy (v1) datastore schema.
	SchemaVersionLegacy = "legacy"
	// SchemaVersionV2 identifies the v2 datastore schema.
	SchemaVersionV2 = "v2"
)

//   - CheckpointWAL() error - Implemented by stores that support Write-Ahead Logging (e.g., SQLite)
//     Call via type assertion: if sqliteStore, ok := store.(*SQLiteStore); ok { sqliteStore.CheckpointWAL() }
type Interface interface {
	Open() error
	Save(note *Note, results []Results) error
	// EnsureModelRegistered creates the model entry in the ai_models table if it doesn't exist.
	// Used at startup to register all enabled models before detections are processed.
	EnsureModelRegistered(info detection.ModelInfo) error
	Delete(id string) error
	Get(id string) (Note, error)
	Close() error
	SetMetrics(metrics *Metrics)          // Set metrics instance for observability
	SetSunCalcMetrics(suncalcMetrics any) // Set metrics for SunCalc service
	Optimize(ctx context.Context) error   // Perform database optimization (VACUUM, ANALYZE, etc.)
	GetAllNotes() ([]Note, error)
	// GetTopBirdsData returns daily detection summaries, ordered by detection count descending.
	// The limit parameter (if > 0) restricts the number of unique species returned.
	GetTopBirdsData(ctx context.Context, selectedDate string, minConfidenceNormalized float64, limit int) ([]Note, error)
	// GetBatchHourlyOccurrences retrieves hourly detection counts for multiple species over the
	// inclusive [startDate, endDate] calendar-date range, summed across every day in the range.
	// Pass the same date for both to cover a single day.
	// The species slice holds scientific names; the returned map is keyed by scientific name.
	// Keying on scientific name keeps the result robust across models and locales.
	// This batches the per-species hourly lookups into a single query for performance.
	GetBatchHourlyOccurrences(ctx context.Context, startDate, endDate string, species []string, minConfidence float64) (map[string][24]int, error)
	SpeciesDetections(species, date, hour string, duration int, sortAscending bool, limit int, offset int) ([]Note, error)
	GetLastDetections(numDetections int) ([]Note, error)
	GetAllDetectedSpecies() ([]Note, error)
	SearchNotes(query string, sortAscending bool, limit int, offset int) ([]Note, int64, error)
	SearchNotesAdvanced(filters *AdvancedSearchFilters) ([]Note, int64, error)
	GetNoteClipPath(noteID string) (string, error)
	GetNoteModelType(noteID string) (string, error)
	GetNoteKeptSpectrogram(noteID string) (clipName, modelType string, err error)
	// RecordClipSampleRate sets the stored clip sample rate (Hz) of the detection
	// when its clip_name still equals clipName, overwriting any existing value. It
	// is authoritative and used to correct a rate planned before the clip was written.
	// Only the v2-only store persists it; the legacy store has no such column.
	RecordClipSampleRate(ctx context.Context, noteID uint, clipName string, rate int) error
	// FillClipSampleRate stores rate (Hz) only while the detection's clip_sample_rate
	// is NULL and its clip_name still equals clipName. It reports whether a row
	// changed, so concurrent or repeated fills converge and never overwrite a value
	// written by the exporter. Only the v2-only store persists it.
	FillClipSampleRate(ctx context.Context, noteID uint, clipName string, rate int) (bool, error)
	DeleteNoteClipPath(noteID string) error
	GetNoteReview(noteID string) (*NoteReview, error)
	SaveNoteReview(review *NoteReview) error
	GetNoteComments(noteID string) ([]NoteComment, error)
	// GetNoteResults returns the additional predictions for a note.
	GetNoteResults(noteID string) ([]Results, error)
	// GetAllReviews returns all note reviews for migration.
	//
	// Deprecated: Use GetReviewsBatch for memory-safe batched retrieval.
	GetAllReviews() ([]NoteReview, error)
	// GetAllComments returns all note comments for migration.
	//
	// Deprecated: Use GetCommentsBatch for memory-safe batched retrieval.
	GetAllComments() ([]NoteComment, error)
	// GetAllLocks returns all note locks for migration.
	//
	// Deprecated: Use GetLocksBatch for memory-safe batched retrieval.
	GetAllLocks() ([]NoteLock, error)
	// GetAllResults returns all secondary predictions for migration.
	//
	// Deprecated: Use GetResultsBatch for memory-safe batched retrieval.
	GetAllResults() ([]Results, error)

	// GetReviewsBatch returns a batch of note reviews for memory-safe migration.
	// Returns reviews with ID > afterID, limited to batchSize records.
	GetReviewsBatch(afterID uint, batchSize int) ([]NoteReview, error)
	// GetCommentsBatch returns a batch of note comments for memory-safe migration.
	// Returns comments with ID > afterID, limited to batchSize records.
	GetCommentsBatch(afterID uint, batchSize int) ([]NoteComment, error)
	// GetLocksBatch returns a batch of note locks for memory-safe migration.
	// Returns locks with NoteID > afterID, limited to batchSize records.
	GetLocksBatch(afterID uint, batchSize int) ([]NoteLock, error)
	// GetResultsBatch returns a batch of secondary predictions for memory-safe migration.
	// Results are ordered by (note_id, id) to keep predictions grouped by detection.
	// Uses keyset pagination: returns results where (note_id > afterNoteID) OR
	// (note_id = afterNoteID AND id > afterResultID).
	GetResultsBatch(afterNoteID uint, afterResultID uint, batchSize int) ([]Results, error)
	// CountResults returns the total number of secondary predictions.
	// Used for progress tracking during migration.
	CountResults() (int64, error)
	SaveNoteComment(comment *NoteComment) error
	UpdateNoteComment(commentID string, entry string) error
	DeleteNoteComment(commentID string) error
	SaveDailyEvents(dailyEvents *DailyEvents) error
	GetDailyEvents(date string) (DailyEvents, error)
	GetAllDailyEvents() ([]DailyEvents, error)
	GetAllHourlyWeather() ([]HourlyWeather, error)
	SaveHourlyWeather(hourlyWeather *HourlyWeather) error
	GetHourlyWeather(date string) ([]HourlyWeather, error)
	LatestHourlyWeather() (*HourlyWeather, error)
	GetHourlyDetections(date, hour string, duration, limit, offset int) ([]Note, error)
	CountSpeciesDetections(species, date, hour string, duration int) (int64, error)
	Transaction(fc func(tx *gorm.DB) error) error
	// Lock management methods
	LockNote(noteID string) error
	UnlockNote(noteID string) error
	GetNoteLock(noteID string) (*NoteLock, error)
	IsNoteLocked(noteID string) (bool, error)
	// Image cache methods
	GetImageCache(query ImageCacheQuery) (*ImageCache, error)
	GetImageCacheBatch(providerName string, scientificNames []string) (map[string]*ImageCache, error)
	SaveImageCache(cache *ImageCache) error
	GetAllImageCaches(providerName string) ([]ImageCache, error)
	GetLockedNotesClipPaths() ([]string, error)
	ClearNoteClipPathsByNames(clipNames []string) (int64, error)
	RetainNoteSpectrogramsByClipNames(clipNames []string) (int64, error)
	GetNoteClipReferences(afterID uint, limit int) ([]diskmanager.ClipReference, error)
	CountHourlyDetections(date, hour string, duration int) (int64, error)
	// Analytics methods
	GetSpeciesSummaryData(ctx context.Context, startDate, endDate string) ([]SpeciesSummaryData, error)
	GetHourlyAnalyticsData(ctx context.Context, date string, species string) ([]HourlyAnalyticsData, error)
	GetDailyAnalyticsData(ctx context.Context, startDate, endDate string, species string) ([]DailyAnalyticsData, error)
	GetDetectionTrends(ctx context.Context, period string, limit int) ([]DailyAnalyticsData, error)
	GetHourlyDistribution(ctx context.Context, startDate, endDate string, species string) ([]HourlyDistributionData, error)
	GetNewSpeciesDetections(ctx context.Context, startDate, endDate string, limit, offset int) ([]NewSpeciesData, error)
	GetSpeciesFirstDetectionInPeriod(ctx context.Context, startDate, endDate string, limit, offset int) ([]NewSpeciesData, error)
	// GetSpeciesDiversityData returns daily unique species counts within the given date range.
	GetSpeciesDiversityData(ctx context.Context, startDate, endDate string) ([]DailyAnalyticsData, error)
	// GetActivityHeatmap returns detection counts bucketed by (station-local date, intra-day slot)
	// over the inclusive date range, as a columnar sparse payload. species is an optional filter.
	GetActivityHeatmap(ctx context.Context, startDate, endDate, species string) (ActivityHeatmapData, error)
	// GetHourlyDistributionBySpecies returns the normalized hour-of-day activity distribution for
	// species over the inclusive date range (false positives excluded), ordered by descending
	// detection volume. species is an optional scientific-name filter: when non-empty the result is
	// restricted to those species and `limit` does NOT apply (every selected species is returned, so
	// the caller must bound the selection itself); when nil/empty it covers the top `limit` species by
	// volume. Powers the who-sings-when ridgeline.
	GetHourlyDistributionBySpecies(ctx context.Context, startDate, endDate string, species []string, limit int) ([]SpeciesHourlyDistribution, error)
	// GetDailyActivityOnset returns, per calendar day in the inclusive date range, the dawn-chorus
	// onset relative to civil dawn (false positives excluded). species is an optional scientific-name
	// filter. Powers the dawn-chorus onset tracker.
	GetDailyActivityOnset(ctx context.Context, startDate, endDate, species string) ([]DailyActivityOnset, error)
	// GetConfidenceHistogram returns the per-species confidence-score distribution over the date range,
	// powering the confidence distribution chart. With no species filter it covers the top `limit`
	// species by detection volume; with a species filter it covers just that species.
	GetConfidenceHistogram(ctx context.Context, startDate, endDate, species string, bins, limit int) ([]SpeciesConfidenceHistogram, error)
	// GetSpeciesAccumulation returns, per calendar day in the inclusive date range, the cumulative
	// count of distinct species first detected within that range (false positives excluded). Powers
	// the species accumulation curve in the Biodiversity tab; "first seen" is bounded to the selected
	// window, not lifetime.
	GetSpeciesAccumulation(ctx context.Context, startDate, endDate string) ([]SpeciesAccumulationPoint, error)
	// GetYearOverYear returns the current year-to-date cumulative detection counts versus the same
	// calendar span one year earlier (false positives excluded): one point per current-year calendar
	// day from Jan 1 through date (station-local YYYY-MM-DD; empty -> today in the station timezone).
	// Counts are aligned by calendar (month, day) with leap-day Feb 29 handled, and the delta is current
	// minus previous. Powers the year-over-year tracker in the Trends tab.
	GetYearOverYear(ctx context.Context, date string) (YearOverYearResult, error)
	// GetSpeciesPhenology returns the arrival/departure residency span (first and last
	// false-positive-excluded detection, plus the in-range detection count) for the top `limit` species
	// by volume over the date range. Powers the arrival/departure phenology chart in the Biodiversity
	// tab; spans are bounded to the selected window, not lifetime.
	GetSpeciesPhenology(ctx context.Context, startDate, endDate string, limit int) ([]SpeciesPhenologyPoint, error)
	// GetAcousticSuccession returns the raw hour-of-day detection counts (false positives excluded)
	// for species over the inclusive date range, ordered by descending detection volume. species is an
	// optional scientific-name filter: when non-empty the result is restricted to those species and
	// `limit` does NOT apply (every selected species is returned, so the caller must bound the
	// selection itself); when nil/empty it covers the top `limit` species by volume.
	// Powers the acoustic succession streamgraph in the Activity Patterns tab.
	GetAcousticSuccession(ctx context.Context, startDate, endDate string, species []string, limit int) ([]SpeciesHourlyCounts, error)
	// GetAudioSources returns each audio source that has at least one (false-positive-excluded)
	// detection in the date range, with its in-range detection count, ordered by count descending. When
	// both dates are empty it covers all history. Powers the analytics source/mic filter's option list;
	// the metric is v2only (the legacy schema does not persist a detection's source), so the legacy
	// datastore returns an empty result.
	GetAudioSources(ctx context.Context, startDate, endDate string) ([]AudioSourceSummary, error)
	// Search functionality
	SearchDetections(filters *SearchFilters) ([]DetectionRecord, int, error)
	// Dynamic Threshold methods
	SaveDynamicThreshold(threshold *DynamicThreshold) error
	GetDynamicThreshold(speciesName string) (*DynamicThreshold, error)
	GetAllDynamicThresholds(limit ...int) ([]DynamicThreshold, error) // Optional limit parameter
	DeleteDynamicThreshold(speciesName string) error
	DeleteExpiredDynamicThresholds(before time.Time) (int64, error) // Returns count deleted
	UpdateDynamicThresholdExpiry(speciesName string, expiresAt time.Time) error
	BatchSaveDynamicThresholds(thresholds []DynamicThreshold) error
	DeleteAllDynamicThresholds() (int64, error) // BG-59: Reset all thresholds
	GetDynamicThresholdStats() (totalCount, activeCount, atMinimumCount int64, levelDistribution map[int]int64, err error)
	// Threshold Event methods (BG-59: Threshold change history)
	SaveThresholdEvent(event *ThresholdEvent) error
	GetThresholdEvents(speciesName string, limit int) ([]ThresholdEvent, error)
	GetRecentThresholdEvents(limit int) ([]ThresholdEvent, error)
	DeleteThresholdEvents(speciesName string) error
	DeleteAllThresholdEvents() (int64, error)
	// Notification History methods
	SaveNotificationHistory(ctx context.Context, history *NotificationHistory) error
	GetNotificationHistory(ctx context.Context, scientificName string, notificationType string) (*NotificationHistory, error)
	GetActiveNotificationHistory(ctx context.Context, after time.Time) ([]NotificationHistory, error)
	DeleteExpiredNotificationHistory(ctx context.Context, before time.Time) (int64, error) // Returns count deleted
	// Database stats method for runtime statistics
	GetDatabaseStats(ctx context.Context) (*DatabaseStats, error)
	// PingWithLatency executes a trivial query (SELECT 1) and returns the round-trip time.
	PingWithLatency(ctx context.Context) (time.Duration, error)
	// CountDetectionsSince returns the number of detections recorded since the given time.
	// A zero since counts every detection, whatever its stored begin_time.
	CountDetectionsSince(ctx context.Context, since time.Time) (int, error)
	// SchemaVersion returns the datastore schema version ("legacy" or "v2").
	SchemaVersion() string

	// Application event log (v2 only; legacy stores return nil/empty)
	SaveAppEvent(ctx context.Context, category, eventType, message string, metadata map[string]any) error
	GetRecentAppEvents(ctx context.Context, limit int) ([]AppEvent, error)
	GetAppEventsSince(ctx context.Context, since time.Time, limit int) ([]AppEvent, error)
	PruneAppEvents(ctx context.Context, retentionDays int) (int64, error)
}

// AppEvent represents an application event for the datastore.Interface boundary.
type AppEvent struct {
	Timestamp time.Time      `json:"timestamp"`
	Category  string         `json:"category"`
	EventType string         `json:"event_type"`
	Message   string         `json:"message"`
	Metadata  map[string]any `json:"metadata,omitempty"`
}

// DatabaseStats contains basic runtime statistics about the database
type DatabaseStats struct {
	Type            string `json:"type"`             // "sqlite" or "mysql"
	SizeBytes       int64  `json:"size_bytes"`       // Database size in bytes
	TotalDetections int64  `json:"total_detections"` // Total number of detection records
	Connected       bool   `json:"connected"`        // Whether database is connected
	Location        string `json:"location"`         // File path for SQLite, host:port/database for MySQL
}

// DataStore implements StoreInterface using a GORM database.
type DataStore struct {
	DB         *gorm.DB          // GORM database instance
	SunCalc    *suncalc.SunCalc  // Instance for calculating sun times (Assumed initialized)
	metrics    *Metrics          // Metrics instance for tracking operations
	metricsMu  sync.RWMutex      // Mutex to protect metrics field access
	dbCounters *dbstats.Counters // Atomic counters for query latency tracking

	// Monitoring lifecycle management
	monitoringCtx    context.Context    // Context for monitoring goroutines
	monitoringCancel context.CancelFunc // Function to cancel monitoring
	monitoringMu     sync.Mutex         // Mutex to protect monitoring state
	monitoringWg     sync.WaitGroup     // WaitGroup for monitoring goroutines
}

// PingWithLatency executes SELECT 1 and returns the round-trip time.
func (ds *DataStore) PingWithLatency(ctx context.Context) (time.Duration, error) {
	if ds.DB == nil {
		return 0, ErrDBNotConnected
	}
	start := time.Now()
	var result int
	if err := ds.DB.WithContext(ctx).Raw("SELECT 1").Scan(&result).Error; err != nil {
		return 0, fmt.Errorf("database ping failed: %w", err)
	}
	return time.Since(start), nil
}

// CountDetectionsSince returns the number of detections recorded since the given time.
// A zero since counts every detection, whatever its stored begin_time: SQLite orders the
// INTEGER 0 left in old rows below any TEXT time, so a begin_time comparison would skip them.
func (ds *DataStore) CountDetectionsSince(ctx context.Context, since time.Time) (int, error) {
	if ds.DB == nil {
		return 0, ErrDBNotConnected
	}
	var count int64
	query := ds.DB.WithContext(ctx).Model(&Note{})
	if !since.IsZero() {
		query = query.Where("begin_time >= ?", since)
	}
	if err := query.Count(&count).Error; err != nil {
		return 0, fmt.Errorf("count detections failed: %w", err)
	}
	return int(count), nil
}

// NewDataStore creates a new DataStore instance based on the provided configuration context.
func New(settings *conf.Settings) Interface {
	// Create a SunCalc instance to be shared by all datastore implementations. It follows the
	// live station location so a location change in the settings takes effect without a restart.
	sunCalc := suncalc.NewSunCalcWithSource(conf.LiveLocation(settings))

	switch {
	case settings.Output.SQLite.Enabled:
		return &SQLiteStore{
			Settings: settings,
			SunCalc:  sunCalc,
		}
	case settings.Output.MySQL.Enabled:
		return &MySQLStore{
			Settings: settings,
			SunCalc:  sunCalc,
		}
	default:
		// No database explicitly enabled, default to SQLite
		return &SQLiteStore{
			Settings: settings,
			SunCalc:  sunCalc,
		}
	}
}

// SetMetrics sets the metrics instance for the datastore
func (ds *DataStore) SetMetrics(m *Metrics) {
	ds.metricsMu.Lock()
	defer ds.metricsMu.Unlock()
	ds.metrics = m
}

// GetDB returns the underlying GORM database instance.
// This is used by prerequisites checks to run database-specific validation queries.
func (ds *DataStore) GetDB() *gorm.DB {
	return ds.DB
}

// GetDBCounters returns the atomic counters for database query latency tracking.
// Returns nil if counters have not been initialized (e.g. before Open is called).
func (ds *DataStore) GetDBCounters() *dbstats.Counters {
	return ds.dbCounters
}

// SpeciesNameResolver resolves a scientific name to a localized common name,
// returning "" when unknown. Satisfied by *openfauna.Resolver. The locale argument
// is accepted for interface symmetry; resolvers are built for the active species
// locale (settings.BirdNET.Locale), not a per-call locale.
type SpeciesNameResolver interface {
	Resolve(scientificName, locale string) string
	// ResolveLocal returns a name only if it is already resident in memory (no
	// O(dataset) on-demand lookup), reporting ok=false otherwise. Bulk callers use
	// it to avoid driving the slow path for out-of-working-set species.
	ResolveLocal(scientificName string) (name string, ok bool)
}

// IsNilResolver reports whether r is nil or a typed-nil pointer. Setters use it so
// they never store an interface that wraps a nil pointer (which would pass an
// `!= nil` check yet panic on a non-defensive Resolve implementation).
func IsNilResolver(r SpeciesNameResolver) bool {
	if r == nil {
		return true
	}
	if v := reflect.ValueOf(r); v.Kind() == reflect.Pointer && v.IsNil() {
		return true
	}
	return false
}

// SetSunCalcMetrics sets the metrics instance for the SunCalc service
func (ds *DataStore) SetSunCalcMetrics(suncalcMetrics any) {
	ds.metricsMu.RLock()
	sunCalc := ds.SunCalc
	ds.metricsMu.RUnlock()

	if sunCalc != nil && suncalcMetrics != nil {
		// Type assert to the actual metrics type
		if m, ok := suncalcMetrics.(*metrics.SunCalcMetrics); ok {
			sunCalc.SetMetrics(m)
		}
	}
}

// Save stores a note and its associated results as a single transaction in the database.
func (ds *DataStore) Save(note *Note, results []Results) error {
	if note == nil {
		return validationError("note cannot be nil", "note", nil)
	}

	txID := fmt.Sprintf("tx-%s", uuid.New().String()[:8])
	txStart := time.Now()
	txLogger := GetLogger()

	txLogger.Debug("Starting transaction",
		logger.String("tx_id", txID),
		logger.String("operation", "save_note"),
		logger.String("note_scientific_name", note.ScientificName),
		logger.Int("results_count", len(results)))

	metricsInstance := ds.getMetrics()

	err := RetryTransactionOnLock(context.Background(), ds.DB, "save_note", func(tx *gorm.DB) error {
		// Reset auto-generated IDs before each attempt so that retries after
		// a rolled-back transaction do not try to re-use a stale primary key.
		note.ID = 0
		for i := range results {
			results[i].ID = 0
			results[i].NoteID = 0
		}

		// Omit Results to prevent GORM auto-save of associations.
		// Results are saved separately below for explicit error handling.
		if err := tx.Omit("Results").Create(note).Error; err != nil {
			if metricsInstance != nil {
				metricsInstance.RecordNoteOperation("save", "error")
				metricsInstance.RecordDbOperationError("create", "notes", categorizeError(err))
			}
			return err
		}
		// Save the results, linking them to the note
		for i := range results {
			results[i].NoteID = note.ID
			if err := tx.Create(&results[i]).Error; err != nil {
				if metricsInstance != nil {
					metricsInstance.RecordDbOperationError("create", "results", categorizeError(err))
				}
				return err
			}
		}
		return nil
	}, metricsInstance)

	if err != nil {
		txLogger.Error("Transaction failed",
			logger.String("tx_id", txID),
			logger.Error(err),
			logger.Duration("total_duration", time.Since(txStart)))

		if metricsInstance != nil {
			// Only record retry-exhaustion metrics when retries were actually exhausted
			// (transient error after all attempts), not for immediate non-retryable failures.
			if IsTransientDBError(err) {
				metricsInstance.RecordTransaction("timeout")
				metricsInstance.RecordTransactionError("save_note", "max_retries_exhausted")
			} else {
				metricsInstance.RecordTransaction("rollback")
				metricsInstance.RecordTransactionError("save_note", categorizeError(err))
			}
		}

		errState := "transaction_retry_exhausted"
		if !IsTransientDBError(err) {
			errState = "transaction_failed"
		}
		return stateError(err, "save_transaction", errState,
			"tx_id", txID,
			"action", "save_detection_data",
			"total_duration_ms", time.Since(txStart).Milliseconds())
	}

	// Success: record metrics.
	duration := time.Since(txStart)
	txLogger.Info("Transaction completed",
		logger.String("tx_id", txID),
		logger.Duration("duration", duration),
		logger.Int("rows_affected", 1+len(results)))

	if metricsInstance != nil {
		metricsInstance.RecordNoteOperation("save", "success")
		metricsInstance.RecordTransaction("committed")
		metricsInstance.RecordTransactionDuration("save_note", duration.Seconds())
	}

	return nil
}

// parseEntityID validates and converts a string entity ID to uint.
// entityName is used in error messages (e.g., "note", "comment").
func parseEntityID(id, entityName string) (uint, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return 0, validationError(entityName+" ID cannot be empty", "id", "")
	}
	val, err := strconv.ParseUint(id, 10, 64)
	if err != nil {
		return 0, validationError("invalid "+entityName+" ID format", "id", id)
	}
	return uint(val), nil
}

// Get retrieves a note by its ID from the database.
func (ds *DataStore) Get(id string) (Note, error) {
	noteID, err := parseEntityID(id, "note")
	if err != nil {
		return Note{}, err
	}

	var note Note
	// Retrieve the note by its ID with Review, Lock, and Comments preloaded
	if err := ds.DB.Preload("Review").Preload("Lock").Preload("Comments", func(db *gorm.DB) *gorm.DB {
		return db.Order("created_at DESC") // Order comments by creation time, newest first
	}).First(&note, noteID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return Note{}, notFoundError("note", fmt.Sprintf("%d", noteID))
		}
		return Note{}, dbError(err, "get_note", errors.PriorityMedium,
			"note_id", fmt.Sprintf("%d", noteID),
			"action", "retrieve_detection_record")
	}

	// Populate virtual Verified field
	if note.Review != nil {
		note.Verified = note.Review.Verified
	}

	// Populate virtual Locked field
	note.Locked = note.Lock != nil

	return note, nil
}

// Delete removes a note and its associated results from the database.
func (ds *DataStore) Delete(id string) error {
	noteID, err := parseEntityID(id, "note")
	if err != nil {
		return err
	}

	// Check if the note is locked
	isLocked, err := ds.IsNoteLocked(id)
	if err != nil {
		return dbError(err, "check_note_lock", errors.PriorityMedium,
			"note_id", id,
			"action", "validate_deletion_permissions")
	}
	if isLocked {
		return conflictError(errors.NewStd("cannot delete note: note is locked"),
			"delete_note", "note_locked",
			"note_id", id,
			"action", "delete_detection_record")
	}

	// Perform the deletion within a retryable transaction
	return RetryTransactionOnLock(context.Background(), ds.DB, "delete_note", func(tx *gorm.DB) error {
		// Delete the full results entry associated with the note
		if err := tx.Where("note_id = ?", noteID).Delete(&Results{}).Error; err != nil {
			return dbError(err, "delete_results", errors.PriorityMedium,
				"note_id", fmt.Sprintf("%d", noteID),
				"table", "results",
				"action", "delete_detection_results")
		}
		// Delete the note itself
		if err := tx.Delete(&Note{}, noteID).Error; err != nil {
			return dbError(err, "delete_note", errors.PriorityMedium,
				"note_id", fmt.Sprintf("%d", noteID),
				"table", "notes",
				"action", "delete_detection_record")
		}
		return nil
	}, ds.getMetrics())
}

// GetNoteClipPath retrieves the path to the audio clip associated with a note.
func (ds *DataStore) GetNoteClipPath(noteID string) (string, error) {
	var clipPath struct {
		ClipName string
	}

	// Retrieve the clip path by note ID
	err := ds.DB.Model(&Note{}).
		Select("clip_name").
		Where("id = ?", noteID).
		First(&clipPath).Error // Use First to retrieve a single record

	if err != nil {
		return "", errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_clip_path").
			Context("note_id", noteID).
			Build()
	}

	return clipPath.ClipName, nil
}

// GetNoteModelType returns the AI model type for a detection.
// The legacy schema does not track model types, so this always returns "bird".
func (ds *DataStore) GetNoteModelType(_ string) (string, error) {
	return "bird", nil
}

// GetNoteKeptSpectrogram returns the clip name of a spectrogram kept after retention
// removed the detection's audio, and the model type. The legacy schema does not
// persist the link, so the clip name is always empty and the model type is "bird".
func (ds *DataStore) GetNoteKeptSpectrogram(_ string) (clipName, modelType string, err error) {
	return "", "bird", nil
}

// RecordClipSampleRate is a no-op on the legacy store: its notes table has no
// clip_sample_rate column (Note.ClipSampleRate is gorm:"-"). This stub exists only
// because the legacy store still implements Interface and goes away with it.
func (ds *DataStore) RecordClipSampleRate(_ context.Context, _ uint, _ string, _ int) error {
	return nil
}

// FillClipSampleRate is a no-op on the legacy store, see RecordClipSampleRate. It
// reports that no row changed. Removed together with the legacy store.
func (ds *DataStore) FillClipSampleRate(_ context.Context, _ uint, _ string, _ int) (bool, error) {
	return false, nil
}

// DeleteNoteClipPath deletes the field representing the path to the audio clip associated with a note.
func (ds *DataStore) DeleteNoteClipPath(noteID string) error {
	// Validate the input parameter
	if noteID == "" {
		return errors.Newf("invalid note ID: must not be empty").
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "delete_clip_path").
			Build()
	}

	// Update the clip_name field to an empty string for the specified note ID
	return RetryOnLock(context.Background(), "delete_note_clip_path", func() error {
		err := ds.DB.Model(&Note{}).Where("id = ?", noteID).Update("clip_name", "").Error
		if err != nil {
			return errors.New(err).
				Component("datastore").
				Category(errors.CategoryDatabase).
				Context("operation", "delete_clip_path").
				Context("note_id", noteID).
				Build()
		}
		return nil
	}, ds.getMetrics())
}

// GetAllNotes retrieves all notes from the database.
func (ds *DataStore) GetAllNotes() ([]Note, error) {
	var notes []Note
	if result := ds.DB.Find(&notes); result.Error != nil {
		return nil, errors.New(result.Error).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_all_notes").
			Build()
	}
	return notes, nil
}

// GetTopBirdsData retrieves the top bird sightings based on a selected date and minimum confidence threshold.
func (ds *DataStore) GetTopBirdsData(ctx context.Context, selectedDate string, minConfidenceNormalized float64, limit int) ([]Note, error) {
	// Define a temporary struct to hold the query results including the count
	type SpeciesCount struct {
		CommonName     string
		ScientificName string
		SpeciesCode    string
		Count          int
		Confidence     float64
		Date           string
		Time           string
		FirstTime      string
	}

	var results []SpeciesCount

	// Use provided limit or fall back to config value
	reportCount := limit
	if reportCount <= 0 {
		reportCount = conf.Setting().GetEffectiveSummaryLimit()
	}

	// First, get the count and common names
	// Exclude detections marked as false_positive
	query := ds.DB.WithContext(ctx).Table("notes").
		Joins("LEFT JOIN note_reviews ON notes.id = note_reviews.note_id").
		Select("notes.common_name, notes.scientific_name, notes.species_code, COUNT(*) as count, MAX(notes.confidence) as confidence, notes.date, MAX(notes.time) as time, MIN(notes.time) as first_time").
		Where("notes.date = ? AND notes.confidence >= ?", selectedDate, minConfidenceNormalized).
		Where("(note_reviews.verified IS NULL OR note_reviews.verified != ?)", string(entities.VerificationFalsePositive)).
		Group("notes.common_name, notes.scientific_name, notes.species_code, notes.date").
		Order("count DESC").
		Limit(reportCount)

	if err := query.Scan(&results).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_top_birds_data").
			Context("date", selectedDate).
			Build()
	}

	// Create a single note for each species with the count information
	// Pre-allocate slice with capacity for all results
	notes := make([]Note, 0, len(results))
	for _, result := range results {
		// Create a representative note for this species
		note := Note{
			CommonName:     result.CommonName,
			ScientificName: result.ScientificName,
			SpeciesCode:    result.SpeciesCode,
			Confidence:     result.Confidence,
			Date:           result.Date,
			Time:           result.Time,
			FirstTime:      result.FirstTime,
		}

		// Add this note to our results
		notes = append(notes, note)

		// For the web UI, we only need one note per species
		// The hourly counts will be retrieved separately via GetBatchHourlyOccurrences
	}

	return notes, nil
}

type ClipForRemoval struct {
	ID             string
	ScientificName string
	ClipName       string
	NumRecordings  int
}

// Dialector returns the database dialector
func (ds *DataStore) Dialector() gorm.Dialector {
	if ds.DB == nil {
		return nil
	}
	return ds.DB.Dialector
}

// GetHourFormat returns the database-specific SQL fragment for formatting a time column as hour.
func (ds *DataStore) GetHourFormat() string {
	dialector := ds.Dialector()
	if dialector == nil {
		return ""
	}

	// Handling for supported databases: SQLite and MySQL
	switch strings.ToLower(dialector.Name()) {
	case DialectSQLite:
		return "strftime('%H', time)"
	case DialectMySQL:
		return "TIME_FORMAT(time, '%H')"
	default:
		// Log or handle unsupported database types
		return ""
	}
}

// GetDateTimeExpr returns the database-specific SQL fragment for concatenating date and time columns into a datetime.
// This generalized version accepts column names to prevent ambiguity in JOIN queries.
// Returns an empty string for unsupported database types, which should be handled by the caller.
//
// Supported formats:
//   - SQLite: datetime(dateCol || ' ' || timeCol)
//   - MySQL: STR_TO_DATE(CONCAT(dateCol, ' ', timeCol), '%Y-%m-%d %H:%i:%s')
//
// The returned fragment can be used directly in SQL SELECT statements for MIN/MAX datetime operations.
func (ds *DataStore) GetDateTimeExpr(dateCol, timeCol string) string {
	dialector := ds.Dialector()
	if dialector == nil {
		return ""
	}

	// Handling for supported databases: SQLite and MySQL
	switch strings.ToLower(dialector.Name()) {
	case DialectSQLite:
		return fmt.Sprintf("datetime(%s || ' ' || %s)", dateCol, timeCol)
	case DialectMySQL:
		return fmt.Sprintf("STR_TO_DATE(CONCAT(%s, ' ', %s), '%%Y-%%m-%%d %%H:%%i:%%s')", dateCol, timeCol)
	default:
		// Log or handle unsupported database types
		return ""
	}
}

// GetDateTimeFormat returns the database-specific SQL fragment for concatenating date and time columns into a datetime.
// This is a convenience wrapper that uses the default column names "date" and "time".
// Returns an empty string for unsupported database types, which should be handled by the caller.
//
// Supported formats:
//   - SQLite: datetime(date || ' ' || time)
//   - MySQL: STR_TO_DATE(CONCAT(date, ' ', time), '%Y-%m-%d %H:%i:%s')
//
// The returned fragment can be used directly in SQL SELECT statements for MIN/MAX datetime operations.
func (ds *DataStore) GetDateTimeFormat() string {
	return ds.GetDateTimeExpr("date", "time")
}

// GetDateFormat returns the database-specific SQL fragment for extracting date from a datetime column.
// Returns an empty string for unsupported database types, which should be handled by the caller.
//
// Supported formats:
//   - SQLite: date(column_name)
//   - MySQL: DATE(column_name)
//
// The returned fragment can be used directly in SQL WHERE clauses for date comparisons.
func (ds *DataStore) GetDateFormat(columnName string) string {
	dialector := ds.Dialector()
	if dialector == nil {
		return ""
	}

	// Handling for supported databases: SQLite and MySQL
	switch strings.ToLower(dialector.Name()) {
	case DialectSQLite:
		return fmt.Sprintf("date(%s)", columnName)
	case DialectMySQL:
		return fmt.Sprintf("DATE(%s)", columnName)
	default:
		// Log or handle unsupported database types
		return ""
	}
}

// GetBatchHourlyOccurrences retrieves hourly detection counts for multiple species over the
// inclusive [startDate, endDate] calendar-date range, summed across every day in the range (pass
// the same date for both to cover a single day).
// The species parameter holds scientific names, and the returned map is keyed by
// scientific name. Keying on scientific name (rather than the localized common
// name) keeps the daily summary robust across models and locales.
func (ds *DataStore) GetBatchHourlyOccurrences(ctx context.Context, startDate, endDate string, species []string, minConfidence float64) (map[string][24]int, error) {
	if len(species) == 0 {
		return make(map[string][24]int), nil
	}

	hourFormat := ds.GetHourFormat()

	var results []struct {
		ScientificName string
		Hour           int
		Count          int
	}

	// Exclude detections marked as false_positive
	err := ds.DB.WithContext(ctx).Model(&Note{}).
		Joins("LEFT JOIN note_reviews ON notes.id = note_reviews.note_id").
		Select(fmt.Sprintf("notes.scientific_name, %s as hour, COUNT(*) as count", hourFormat)).
		Where("notes.scientific_name IN ? AND notes.date >= ? AND notes.date <= ? AND notes.confidence >= ?",
			species, startDate, endDate, minConfidence).
		Where("(note_reviews.verified IS NULL OR note_reviews.verified != ?)", string(entities.VerificationFalsePositive)).
		Group(fmt.Sprintf("notes.scientific_name, %s", hourFormat)).
		Order("notes.scientific_name, hour").
		Scan(&results).Error

	if err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_batch_hourly_occurrences").
			Context("start_date", startDate).
			Context("end_date", endDate).
			Context("species_count", len(species)).
			Build()
	}

	result := make(map[string][24]int)

	// Initialize all species with zero counts
	for _, sp := range species {
		result[sp] = [24]int{}
	}

	for _, r := range results {
		if r.Hour >= 0 && r.Hour < 24 {
			hourlyData := result[r.ScientificName]
			hourlyData[r.Hour] = r.Count
			result[r.ScientificName] = hourlyData
		}
	}

	return result, nil
}

// SpeciesDetections retrieves bird species detections for a specific date and time period.
func (ds *DataStore) SpeciesDetections(species, date, hour string, duration int, sortAscending bool, limit, offset int) ([]Note, error) {
	sortOrder := sortAscendingString(sortAscending)

	query := ds.DB.Preload("Review").Preload("Lock").Preload("Comments", func(db *gorm.DB) *gorm.DB {
		return db.Order("created_at DESC") // Order comments by creation time, newest first
	}).Where("scientific_name = ? AND date = ?", species, date)
	if hour != "" {
		startTime, endTime, crossesMidnight := getHourRange(hour, duration)
		if crossesMidnight {
			// For the last hour(s) of the day, use <= instead of < to include the end time
			query = query.Where("time >= ? AND time <= ?", startTime, endTime)
		} else {
			query = query.Where("time >= ? AND time < ?", startTime, endTime)
		}
	}

	query = query.Order("id " + sortOrder).
		Limit(limit).
		Offset(offset)

	var detections []Note
	err := query.Find(&detections).Error

	// Populate virtual fields
	for i := range detections {
		if detections[i].Review != nil {
			detections[i].Verified = detections[i].Review.Verified
		}
		detections[i].Locked = detections[i].Lock != nil
	}

	return detections, err
}

// GetLastDetections retrieves the most recent bird detections.
func (ds *DataStore) GetLastDetections(numDetections int) ([]Note, error) {
	var notes []Note
	now := time.Now()

	// Retrieve the most recent detections based on the ID in descending order
	if result := ds.DB.Preload("Review").Preload("Lock").Preload("Comments", func(db *gorm.DB) *gorm.DB {
		return db.Order("created_at DESC") // Order comments by creation time, newest first
	}).Order("id DESC").Limit(numDetections).Find(&notes); result.Error != nil {
		return nil, errors.New(result.Error).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_last_detections").
			Context("limit", fmt.Sprintf("%d", numDetections)).
			Build()
	}

	// Populate virtual fields
	for i := range notes {
		if notes[i].Review != nil {
			notes[i].Verified = notes[i].Review.Verified
		}
		notes[i].Locked = notes[i].Lock != nil
	}

	elapsed := time.Since(now)
	GetLogger().Debug("Retrieved detections",
		logger.Int("count", numDetections),
		logger.Duration("elapsed", elapsed))

	return notes, nil
}

// GetLastDetections retrieves all detected species.
func (ds *DataStore) GetAllDetectedSpecies() ([]Note, error) {
	var results []Note

	err := ds.DB.Table("notes").
		Select("scientific_name").
		Group("scientific_name").
		Scan(&results).Error

	if err != nil {
		return results, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_all_detected_species").
			Build()
	}
	return results, nil
}

// SearchNotes performs a search on notes with optional sorting, pagination, and limits.
// Returns the matching notes, the total count of matching records (before pagination), and any error.
func (ds *DataStore) SearchNotes(query string, sortAscending bool, limit, offset int) ([]Note, int64, error) {
	var notes []Note
	sortOrder := sortAscendingString(sortAscending)

	baseQuery := ds.DB.Model(&Note{}).
		Where("common_name LIKE ? OR scientific_name LIKE ?", "%"+query+"%", "%"+query+"%")

	// Count total matching results before pagination
	var totalCount int64
	if err := baseQuery.Session(&gorm.Session{}).Count(&totalCount).Error; err != nil {
		return nil, 0, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "count_search_notes").
			Context("query", query).
			Build()
	}

	err := baseQuery.
		Preload("Review").Preload("Lock").Preload("Comments", func(db *gorm.DB) *gorm.DB {
		return db.Order("created_at DESC")
	}).
		Order("id " + sortOrder).
		Limit(limit).
		Offset(offset).
		Find(&notes).Error

	// Populate virtual fields
	for i := range notes {
		if notes[i].Review != nil {
			notes[i].Verified = notes[i].Review.Verified
		}
		notes[i].Locked = notes[i].Lock != nil
	}

	if err != nil {
		return nil, 0, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "search_notes").
			Context("query", query).
			Build()
	}
	return notes, totalCount, nil
}

// SaveDailyEvents saves daily events data to the database.
func (ds *DataStore) SaveDailyEvents(dailyEvents *DailyEvents) error {
	if dailyEvents == nil {
		return validationError("daily events cannot be nil", "daily_events", nil)
	}
	return RetryOnLock(context.Background(), "save_daily_events", func() error {
		// Use upsert to handle the unique date constraint
		result := ds.DB.Where("date = ?", dailyEvents.Date).
			Assign(*dailyEvents).
			FirstOrCreate(dailyEvents)

		if result.Error != nil {
			return errors.New(result.Error).
				Component("datastore").
				Category(errors.CategoryDatabase).
				Context("operation", "save_daily_events").
				Context("date", dailyEvents.Date).
				Build()
		}

		return nil
	}, ds.getMetrics())
}

// GetDailyEvents retrieves daily events data by date from the database.
func (ds *DataStore) GetDailyEvents(date string) (DailyEvents, error) {
	var dailyEvents DailyEvents
	if err := ds.DB.Where("date = ?", date).First(&dailyEvents).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return dailyEvents, nil // Return empty struct for not found
		}
		return dailyEvents, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_daily_events").
			Context("date", date).
			Build()
	}
	return dailyEvents, nil
}

// GetAllDailyEvents retrieves all daily events from the database.
// Used for migration purposes.
func (ds *DataStore) GetAllDailyEvents() ([]DailyEvents, error) {
	var dailyEvents []DailyEvents
	if err := ds.DB.Order("date ASC").Find(&dailyEvents).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_all_daily_events").
			Build()
	}
	return dailyEvents, nil
}

// GetAllHourlyWeather retrieves all hourly weather records from the database.
// Used for migration purposes.
func (ds *DataStore) GetAllHourlyWeather() ([]HourlyWeather, error) {
	var hourlyWeather []HourlyWeather
	if err := ds.DB.Order("time ASC").Find(&hourlyWeather).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_all_hourly_weather").
			Build()
	}
	return hourlyWeather, nil
}

// SaveHourlyWeather saves hourly weather data to the database.
func (ds *DataStore) SaveHourlyWeather(hourlyWeather *HourlyWeather) error {
	if hourlyWeather == nil {
		return validationError("hourly weather cannot be nil", "hourly_weather", nil)
	}
	// Basic validation
	if hourlyWeather.Time.IsZero() {
		return errors.Newf("invalid time value").
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "save_hourly_weather").
			Build()
	}

	return RetryOnLock(context.Background(), "save_hourly_weather", func() error {
		// Use upsert to avoid duplicates for the same timestamp.
		// Compare using Unix epoch seconds to handle legacy records with local
		// timezone offsets alongside new UTC records.
		var whereClause string
		switch strings.ToLower(ds.Dialector().Name()) {
		case DialectMySQL:
			whereClause = "UNIX_TIMESTAMP(time) = UNIX_TIMESTAMP(?)"
		default: // SQLite
			whereClause = "strftime('%s', time) = strftime('%s', ?)"
		}

		result := ds.DB.Where(whereClause, hourlyWeather.Time).
			Assign(*hourlyWeather).
			FirstOrCreate(hourlyWeather)

		if result.Error != nil {
			return errors.New(result.Error).
				Component("datastore").
				Category(errors.CategoryDatabase).
				Context("operation", "save_hourly_weather").
				Build()
		}

		return nil
	}, ds.getMetrics())
}

// GetHourlyWeather retrieves hourly weather data by date from the database.
// The date parameter should be in local timezone format (YYYY-MM-DD).
// This function converts UTC timestamps to local time before matching dates,
// ensuring weather data is retrieved correctly across timezone boundaries.
func (ds *DataStore) GetHourlyWeather(date string) ([]HourlyWeather, error) {
	return ds.GetHourlyWeatherInLocation(date, time.Local)
}

// GetHourlyWeatherInLocation retrieves hourly weather data by date, matching dates in the given timezone.
// GetHourlyWeather calls it with time.Local, so it serves the legacy weather path in production;
// tests call it directly to cover other timezones.
func (ds *DataStore) GetHourlyWeatherInLocation(date string, loc *time.Location) ([]HourlyWeather, error) {
	if loc == nil {
		return nil, errors.Newf("location cannot be nil for GetHourlyWeatherInLocation").
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "get_hourly_weather_in_location").
			Build()
	}

	var hourlyWeather []HourlyWeather

	// Parse the requested date to get the day boundaries in the specified timezone
	localDate, err := time.ParseInLocation("2006-01-02", date, loc)
	if err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "get_hourly_weather_in_location").
			Context("date", date).
			Build()
	}

	// Calculate the start and end of the day in the specified timezone
	// Use AddDate instead of Add(24*time.Hour) to correctly handle DST transitions
	// where days can be 23 hours (spring forward) or 25 hours (fall back)
	dayStart := localDate
	dayEnd := localDate.AddDate(0, 0, 1)

	// Convert local time boundaries to UTC for database query
	// Weather records are stored in UTC, so we need to query the UTC range
	// that corresponds to the local date
	utcStart := dayStart.UTC()
	utcEnd := dayEnd.UTC()

	// Convert timestamps to Unix epoch seconds for comparison.
	// This handles legacy records stored with local timezone offsets (e.g., +13:00)
	// as well as new records stored in UTC (+00:00). SQLite's default string
	// comparison produces incorrect results when timezone offsets differ.
	var whereClause string
	switch strings.ToLower(ds.Dialector().Name()) {
	case DialectMySQL:
		whereClause = "UNIX_TIMESTAMP(time) >= UNIX_TIMESTAMP(?) AND UNIX_TIMESTAMP(time) < UNIX_TIMESTAMP(?)"
	default: // SQLite
		whereClause = "strftime('%s', time) >= strftime('%s', ?) AND strftime('%s', time) < strftime('%s', ?)"
	}

	err = ds.DB.Where(whereClause, utcStart, utcEnd).
		Order("time ASC").
		Find(&hourlyWeather).Error

	if err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_hourly_weather").
			Context("date", date).
			Context("utc_start", utcStart.Format(time.RFC3339)).
			Context("utc_end", utcEnd.Format(time.RFC3339)).
			Build()
	}

	return hourlyWeather, nil
}

// LatestHourlyWeather retrieves the latest hourly weather entry from the database.
func (ds *DataStore) LatestHourlyWeather() (*HourlyWeather, error) {
	var weather HourlyWeather

	err := ds.DB.Order("time DESC").First(&weather).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, errors.Newf("no weather data found").
				Component("datastore").
				Category(errors.CategoryValidation).
				Context("operation", "get_latest_weather").
				Build()
		}
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_latest_weather").
			Build()
	}

	return &weather, nil
}

// GetHourlyDetections retrieves bird detections for a specific date and hour.
func (ds *DataStore) GetHourlyDetections(date, hour string, duration, limit, offset int) ([]Note, error) {
	var detections []Note

	startTime, endTime, crossesMidnight := getHourRange(hour, duration)
	query := ds.DB.Preload("Review").Preload("Lock").Preload("Comments", func(db *gorm.DB) *gorm.DB {
		return db.Order("created_at DESC") // Order comments by creation time, newest first
	})

	if crossesMidnight {
		// For the last hour(s) of the day, use <= instead of < to include the end time
		query = query.Where("date = ? AND time >= ? AND time <= ?", date, startTime, endTime)
	} else {
		query = query.Where("date = ? AND time >= ? AND time < ?", date, startTime, endTime)
	}

	err := query.
		Order("time ASC").
		Limit(limit).
		Offset(offset).
		Find(&detections).Error

	// Populate virtual fields
	for i := range detections {
		if detections[i].Review != nil {
			detections[i].Verified = detections[i].Review.Verified
		}
		detections[i].Locked = detections[i].Lock != nil
	}

	if err != nil {
		return detections, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_hourly_detections").
			Context("date", date).
			Context("hour", hour).
			Build()
	}
	return detections, nil
}

// CountSpeciesDetections counts the number of detections for a specific species, date, and hour.
func (ds *DataStore) CountSpeciesDetections(species, date, hour string, duration int) (int64, error) {
	var count int64
	query := ds.DB.Model(&Note{}).Where("scientific_name = ? AND date = ?", species, date)

	if hour != "" {
		startTime, endTime, crossesMidnight := getHourRange(hour, duration)
		if crossesMidnight {
			// For the last hour(s) of the day, use <= instead of < to include the end time
			query = query.Where("time >= ? AND time <= ?", startTime, endTime)
		} else {
			query = query.Where("time >= ? AND time < ?", startTime, endTime)
		}
	}

	err := query.Count(&count).Error
	if err != nil {
		return 0, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "count_species_detections").
			Context("species", species).
			Context("date", date).
			Build()
	}

	return count, nil
}

// UpdateNote updates specific fields of a note. It validates the input parameters
// and returns appropriate errors if the note doesn't exist or if the update fails.
func (ds *DataStore) UpdateNote(id string, updates map[string]any) error {
	noteID, err := parseEntityID(id, "note")
	if err != nil {
		return err
	}
	if len(updates) == 0 {
		return errors.Newf("no updates provided").
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "update_note").
			Build()
	}

	var rowsAffected int64
	err = RetryOnLock(context.Background(), "update_note", func() error {
		result := ds.DB.Model(&Note{}).Where("id = ?", noteID).Updates(updates)
		if result.Error != nil {
			return result.Error
		}
		rowsAffected = result.RowsAffected
		return nil
	}, ds.getMetrics())

	if err != nil {
		return errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "update_note").
			Context("note_id", id).
			Build()
	}
	if rowsAffected == 0 {
		return errors.Newf("note not found").
			Component("datastore").
			Category(errors.CategoryNotFound).
			Context("operation", "update_note").
			Context("note_id", id).
			Build()
	}

	return nil
}

// GetNoteReview retrieves the review status for a note
func (ds *DataStore) GetNoteReview(noteID string) (*NoteReview, error) {
	var review NoteReview
	id, err := parseEntityID(noteID, "note")
	if err != nil {
		return nil, err
	}

	// Use Session to temporarily modify logger config for this query
	err = ds.DB.Session(&gorm.Session{
		Logger: ds.DB.Logger.LogMode(gormlogger.Silent),
	}).Where("note_id = ?", id).First(&review).Error

	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNoteReviewNotFound
		}
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_note_review").
			Context("note_id", noteID).
			Build()
	}

	return &review, nil
}

// SaveNoteReview saves or updates a note review
func (ds *DataStore) SaveNoteReview(review *NoteReview) error {
	if review == nil {
		return validationError("review cannot be nil", "review", nil)
	}

	return RetryOnLock(context.Background(), "save_note_review", func() error {
		review.ID = 0 // Reset ID for retry safety with FirstOrCreate
		// Use upsert operation to either create or update the review
		result := ds.DB.Where("note_id = ?", review.NoteID).
			Assign(*review).
			FirstOrCreate(review)

		if result.Error != nil {
			return errors.New(result.Error).
				Component("datastore").
				Category(errors.CategoryDatabase).
				Context("operation", "save_note_review").
				Context("note_id", fmt.Sprintf("%d", review.NoteID)).
				Build()
		}

		return nil
	}, ds.getMetrics())
}

// GetNoteComments retrieves all comments for a note
func (ds *DataStore) GetNoteComments(noteID string) ([]NoteComment, error) {
	var comments []NoteComment
	id, err := parseEntityID(noteID, "note")
	if err != nil {
		return nil, err
	}

	err = ds.DB.Where("note_id = ?", id).Order("created_at DESC").Find(&comments).Error
	if err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_note_comments").
			Context("note_id", noteID).
			Build()
	}

	return comments, nil
}

// GetNoteResults returns the additional predictions for a note.
func (ds *DataStore) GetNoteResults(noteID string) ([]Results, error) {
	id, err := parseEntityID(noteID, "note")
	if err != nil {
		return nil, err
	}

	var results []Results
	if err := ds.DB.Where("note_id = ?", id).Find(&results).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_note_results").
			Context("note_id", noteID).
			Build()
	}
	return results, nil
}

// GetAllReviews returns all note reviews for migration.
func (ds *DataStore) GetAllReviews() ([]NoteReview, error) {
	var reviews []NoteReview
	if err := ds.DB.Find(&reviews).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_all_reviews").
			Build()
	}
	return reviews, nil
}

// GetAllComments returns all note comments for migration.
func (ds *DataStore) GetAllComments() ([]NoteComment, error) {
	var comments []NoteComment
	if err := ds.DB.Find(&comments).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_all_comments").
			Build()
	}
	return comments, nil
}

// GetAllLocks returns all note locks for migration.
func (ds *DataStore) GetAllLocks() ([]NoteLock, error) {
	var locks []NoteLock
	if err := ds.DB.Find(&locks).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_all_locks").
			Build()
	}
	return locks, nil
}

// GetAllResults returns all secondary predictions for migration.
func (ds *DataStore) GetAllResults() ([]Results, error) {
	var results []Results
	if err := ds.DB.Find(&results).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_all_results").
			Build()
	}
	return results, nil
}

// GetReviewsBatch returns a batch of note reviews for memory-safe migration.
// Returns reviews with ID > afterID, limited to batchSize records, ordered by ID ascending.
func (ds *DataStore) GetReviewsBatch(afterID uint, batchSize int) ([]NoteReview, error) {
	if batchSize <= 0 {
		return nil, validationError("batch size must be positive", "batch_size", batchSize)
	}
	var reviews []NoteReview
	if err := ds.DB.Where("id > ?", afterID).Order("id ASC").Limit(batchSize).Find(&reviews).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_reviews_batch").
			Build()
	}
	return reviews, nil
}

// GetCommentsBatch returns a batch of note comments for memory-safe migration.
// Returns comments with ID > afterID, limited to batchSize records, ordered by ID ascending.
func (ds *DataStore) GetCommentsBatch(afterID uint, batchSize int) ([]NoteComment, error) {
	if batchSize <= 0 {
		return nil, validationError("batch size must be positive", "batch_size", batchSize)
	}
	var comments []NoteComment
	if err := ds.DB.Where("id > ?", afterID).Order("id ASC").Limit(batchSize).Find(&comments).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_comments_batch").
			Build()
	}
	return comments, nil
}

// GetLocksBatch returns a batch of note locks for memory-safe migration.
// Returns locks with NoteID > afterID, limited to batchSize records, ordered by NoteID ascending.
func (ds *DataStore) GetLocksBatch(afterID uint, batchSize int) ([]NoteLock, error) {
	if batchSize <= 0 {
		return nil, validationError("batch size must be positive", "batch_size", batchSize)
	}
	var locks []NoteLock
	if err := ds.DB.Where("note_id > ?", afterID).Order("note_id ASC").Limit(batchSize).Find(&locks).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_locks_batch").
			Build()
	}
	return locks, nil
}

// GetResultsBatch returns a batch of secondary predictions for memory-safe migration.
// Results are ordered by (note_id, id) to keep predictions grouped by detection.
// Uses keyset pagination: returns results where (note_id > afterNoteID) OR
// (note_id = afterNoteID AND id > afterResultID).
func (ds *DataStore) GetResultsBatch(afterNoteID, afterResultID uint, batchSize int) ([]Results, error) {
	if batchSize <= 0 {
		return nil, validationError("batch size must be positive", "batch_size", batchSize)
	}
	var results []Results
	// Keyset pagination: (note_id, id) > (afterNoteID, afterResultID)
	if err := ds.DB.Where(
		"(note_id > ?) OR (note_id = ? AND id > ?)",
		afterNoteID, afterNoteID, afterResultID,
	).Order("note_id ASC, id ASC").
		Limit(batchSize).
		Find(&results).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_results_batch").
			Build()
	}
	return results, nil
}

// CountResults returns the total number of secondary predictions.
// Used for progress tracking during migration.
func (ds *DataStore) CountResults() (int64, error) {
	var count int64
	if err := ds.DB.Model(&Results{}).Count(&count).Error; err != nil {
		return 0, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "count_results").
			Build()
	}
	return count, nil
}

// SaveNoteComment saves a new comment for a note
func (ds *DataStore) SaveNoteComment(comment *NoteComment) error {
	// Validate input
	if comment == nil {
		return validationError("comment cannot be nil", "comment", nil)
	}
	if comment.NoteID == 0 {
		return validationError("note ID cannot be zero", "note_id", comment.NoteID)
	}
	// Entry can be empty as comments are optional, but if provided, check length
	if len(comment.Entry) > 1000 {
		return validationError("comment entry exceeds maximum length", "entry_length", len(comment.Entry))
	}

	return RetryOnLock(context.Background(), "save_note_comment", func() error {
		if err := ds.DB.Create(comment).Error; err != nil {
			return dbError(err, "save_note_comment", errors.PriorityMedium,
				"note_id", fmt.Sprintf("%d", comment.NoteID),
				"table", "note_comments",
				"action", "add_user_comment")
		}
		return nil
	}, ds.getMetrics())
}

// DeleteNoteComment deletes a comment
func (ds *DataStore) DeleteNoteComment(commentID string) error {
	id, err := parseEntityID(commentID, "comment")
	if err != nil {
		return err
	}

	return RetryOnLock(context.Background(), "delete_note_comment", func() error {
		if err := ds.DB.Delete(&NoteComment{}, id).Error; err != nil {
			return errors.New(err).
				Component("datastore").
				Category(errors.CategoryDatabase).
				Context("operation", "delete_note_comment").
				Context("comment_id", commentID).
				Build()
		}
		return nil
	}, ds.getMetrics())
}

// UpdateNoteComment updates an existing comment's entry
func (ds *DataStore) UpdateNoteComment(commentID, entry string) error {
	id, err := parseEntityID(commentID, "comment")
	if err != nil {
		return err
	}

	var rowsAffected int64
	err = RetryOnLock(context.Background(), "update_note_comment", func() error {
		result := ds.DB.Model(&NoteComment{}).Where("id = ?", id).Updates(map[string]any{
			"entry":      entry,
			"updated_at": time.Now(),
		})

		if result.Error != nil {
			return result.Error
		}
		rowsAffected = result.RowsAffected
		return nil
	}, ds.getMetrics())

	if err != nil {
		return errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "update_note_comment").
			Context("comment_id", commentID).
			Build()
	}

	if rowsAffected == 0 {
		return errors.Newf("comment not found").
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "update_note_comment").
			Context("comment_id", commentID).
			Build()
	}

	return nil
}

// getHourRange returns the start and end times for a given hour and duration.
// Returns a boolean indicating whether the range crosses midnight within the same date.
func getHourRange(hour string, duration int) (startTime, endTime string, crossesMidnight bool) {
	startHour, _ := strconv.Atoi(hour)
	endHour := startHour + duration

	startTime = fmt.Sprintf("%02d:00:00", startHour)
	crossesMidnight = endHour >= 24

	if crossesMidnight {
		// For the last hour(s) of the day, set endTime to end of day
		endTime = "23:59:59"
	} else {
		endTime = fmt.Sprintf("%02d:00:00", endHour)
	}

	return startTime, endTime, crossesMidnight
}

// sortOrderAscendingString returns "ASC" or "DESC" based on the boolean input.
func sortAscendingString(asc bool) string {
	if asc {
		return "ASC"
	}
	return "DESC"
}

// Transaction executes a function within a transaction.
func (ds *DataStore) Transaction(fc func(tx *gorm.DB) error) error {
	if fc == nil {
		return errors.Newf("transaction function cannot be nil").
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "transaction").
			Build()
	}
	return ds.DB.Transaction(fc)
}

// GetNoteLock retrieves the lock status for a note
func (ds *DataStore) GetNoteLock(noteID string) (*NoteLock, error) {
	id, err := parseEntityID(noteID, "note")
	if err != nil {
		return nil, err
	}

	var lock NoteLock
	// Check if the lock exists and get its details in one query
	err = ds.DB.Where("note_id = ?", id).First(&lock).Error
	if err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrNoteLockNotFound
		}
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_note_lock").
			Context("note_id", noteID).
			Build()
	}

	return &lock, nil
}

// IsNoteLocked checks if a note is locked
func (ds *DataStore) IsNoteLocked(noteID string) (bool, error) {
	id, err := parseEntityID(noteID, "note")
	if err != nil {
		return false, err
	}

	var count int64
	err = ds.DB.Model(&NoteLock{}).
		Where("note_id = ?", id).
		Count(&count).
		Error

	if err != nil {
		return false, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "is_note_locked").
			Context("note_id", noteID).
			Build()
	}

	return count > 0, nil
}

// LockNote creates or updates a lock for a note
func (ds *DataStore) LockNote(noteID string) error {
	id, err := parseEntityID(noteID, "note")
	if err != nil {
		return err
	}

	err = RetryOnLock(context.Background(), "lock_note", func() error {
		lock := &NoteLock{
			NoteID:   id,
			LockedAt: time.Now(),
		}

		result := ds.DB.Where("note_id = ?", id).
			Assign(*lock).
			FirstOrCreate(lock)
		if result.Error != nil {
			// Let RetryOnLock decide whether this is transient or not.
			return result.Error
		}
		return nil
	}, ds.getMetrics())

	if err != nil {
		return stateError(err, "lock_note", "note_lock_acquisition",
			"note_id", noteID,
			"action", "acquire_edit_lock")
	}
	return nil
}

// UnlockNote removes a lock from a note
func (ds *DataStore) UnlockNote(noteID string) error {
	id, err := parseEntityID(noteID, "note")
	if err != nil {
		return err
	}

	err = RetryOnLock(context.Background(), "unlock_note", func() error {
		// Check if the lock exists before attempting to delete.
		exists, checkErr := ds.IsNoteLocked(noteID)
		if checkErr != nil {
			return checkErr
		}
		if !exists {
			return nil
		}

		return ds.DB.Where("note_id = ?", id).Delete(&NoteLock{}).Error
	}, ds.getMetrics())

	if err != nil {
		return errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "unlock_note").
			Context("note_id", noteID).
			Build()
	}
	return nil
}

// GetImageCache retrieves an image cache entry by scientific name and provider
func (ds *DataStore) GetImageCache(query ImageCacheQuery) (*ImageCache, error) {
	var cache ImageCache
	if query.ScientificName == "" || query.ProviderName == "" {
		return nil, errors.Newf("scientific name and provider name must be provided").
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "get_image_cache").
			Build()
	}
	// Use Session to disable logging for this query
	if err := ds.DB.Session(&gorm.Session{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}).
		Where("scientific_name = ? AND provider_name = ?", query.ScientificName, query.ProviderName).First(&cache).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			return nil, ErrImageCacheNotFound
		}
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_image_cache").
			Context("scientific_name", query.ScientificName).
			Context("provider", query.ProviderName).
			Build()
	}
	return &cache, nil
}

// SaveImageCache saves an image cache entry to the database
func (ds *DataStore) SaveImageCache(cache *ImageCache) error {
	start := time.Now()

	if cache.ProviderName == "" {
		err := validationError("provider name cannot be empty", "provider_name", "")
		GetLogger().Error("Invalid image cache data: empty provider name", logger.Error(err))
		return err
	}
	if cache.ScientificName == "" {
		err := validationError("scientific name cannot be empty", "scientific_name", "")
		GetLogger().Error("Invalid image cache data: empty scientific name", logger.Error(err))
		return err
	}

	err := RetryOnLock(context.Background(), "save_image_cache", func() error {
		// Use Clauses(clause.OnConflict...) to perform an UPSERT operation
		// Update all columns except primary key on conflict
		if err := ds.DB.Clauses(clause.OnConflict{
			Columns:   []clause.Column{{Name: "provider_name"}, {Name: "scientific_name"}},
			DoUpdates: clause.AssignmentColumns([]string{"url", "license_name", "license_url", "author_name", "author_url", "cached_at"}),
		}).Create(cache).Error; err != nil {
			return dbError(err, "save_image_cache", errors.PriorityMedium,
				"table", "image_caches",
				"scientific_name", cache.ScientificName,
				"provider", cache.ProviderName,
				"action", "cache_species_thumbnail")
		}
		return nil
	}, ds.getMetrics())

	if err != nil {
		GetLogger().Error("Failed to save image cache",
			logger.Error(err))

		// Record error metric
		ds.metricsMu.RLock()
		metricsInstance := ds.metrics
		ds.metricsMu.RUnlock()
		if metricsInstance != nil {
			metricsInstance.RecordImageCacheOperation("save", "error")
			metricsInstance.RecordImageCacheDuration("save", time.Since(start).Seconds())
		}

		return err
	}

	// Record success metric
	ds.metricsMu.RLock()
	metricsInstance := ds.metrics
	ds.metricsMu.RUnlock()
	if metricsInstance != nil {
		metricsInstance.RecordImageCacheOperation("save", "success")
		metricsInstance.RecordImageCacheDuration("save", time.Since(start).Seconds())
	}

	return nil
}

// GetAllImageCaches retrieves all image cache entries for a specific provider
func (ds *DataStore) GetAllImageCaches(providerName string) ([]ImageCache, error) {
	var caches []ImageCache
	if err := ds.DB.Session(&gorm.Session{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}).
		Where("provider_name = ?", providerName).Find(&caches).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_all_image_caches").
			Context("provider", providerName).
			Build()
	}
	return caches, nil
}

// GetImageCacheBatch retrieves multiple image cache entries for a provider in a single query
func (ds *DataStore) GetImageCacheBatch(providerName string, scientificNames []string) (map[string]*ImageCache, error) {
	if providerName == "" {
		return nil, errors.Newf("provider name must be provided").
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "get_image_cache_batch").
			Build()
	}

	if len(scientificNames) == 0 {
		return make(map[string]*ImageCache), nil
	}

	// Debug logging (controlled by thumbnails debug setting)
	settings := conf.Setting()
	if settings.Realtime.Dashboard.Thumbnails.Debug {
		GetLogger().Debug("GetImageCacheBatch: Querying",
			logger.String("provider", providerName),
			logger.Any("species", scientificNames))
	}

	var caches []ImageCache
	// Use Session to disable logging for this query and use IN clause for batch lookup
	if err := ds.DB.Session(&gorm.Session{Logger: gormlogger.Default.LogMode(gormlogger.Silent)}).
		Where("provider_name = ? AND scientific_name IN ?", providerName, scientificNames).
		Find(&caches).Error; err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_image_cache_batch").
			Context("provider", providerName).
			Context("batch_size", fmt.Sprintf("%d", len(scientificNames))).
			Build()
	}

	if settings.Realtime.Dashboard.Thumbnails.Debug {
		GetLogger().Debug("GetImageCacheBatch: Found entries",
			logger.Int("count", len(caches)),
			logger.String("provider", providerName))
	}

	// Convert to map for easy lookup
	result := make(map[string]*ImageCache, len(caches))
	for i := range caches {
		result[caches[i].ScientificName] = &caches[i]
	}

	return result, nil
}

// GetLockedNotesClipPaths retrieves a list of clip paths from all locked notes
func (ds *DataStore) GetLockedNotesClipPaths() ([]string, error) {
	var clipPaths []string

	// Query to get clip paths from notes that have an associated lock
	err := ds.DB.Model(&Note{}).
		Joins("JOIN note_locks ON notes.id = note_locks.note_id").
		Where("notes.clip_name != ''"). // Only include notes that have a clip path
		Pluck("notes.clip_name", &clipPaths).
		Error

	if err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_locked_notes_clip_paths").
			Build()
	}

	return clipPaths, nil
}

// RetainNoteSpectrogramsByClipNames is called when retention deleted the audio of the named
// clips but a spectrogram render was kept. The legacy notes table has no column for the
// spectrogram link, so this clears clip_name exactly like ClearNoteClipPathsByNames and the
// kept render stays unlinked. Only the v2 store persists the link.
func (ds *DataStore) RetainNoteSpectrogramsByClipNames(clipNames []string) (int64, error) {
	return ds.ClearNoteClipPathsByNames(clipNames)
}

// ClearNoteClipPathsByNames clears the clip_name field for notes matching the given filenames.
// This is used by the disk manager to remove stale references after audio files are deleted.
// Updates are batched to stay within SQLite's parameter limit (999).
func (ds *DataStore) ClearNoteClipPathsByNames(clipNames []string) (int64, error) {
	if len(clipNames) == 0 {
		return 0, nil
	}

	const batchSize = 500
	var totalAffected int64

	for i := 0; i < len(clipNames); i += batchSize {
		end := min(i+batchSize, len(clipNames))
		batch := clipNames[i:end]

		var batchAffected int64
		err := RetryOnLock(context.Background(), "clear_clip_paths_by_names", func() error {
			result := ds.DB.Model(&Note{}).Where("clip_name IN ?", batch).Update("clip_name", "")
			if result.Error != nil {
				return errors.New(result.Error).
					Component("datastore").
					Category(errors.CategoryDatabase).
					Context("operation", "clear_clip_paths_by_names").
					Context("clip_count", len(batch)).
					Build()
			}
			batchAffected = result.RowsAffected
			return nil
		}, ds.getMetrics())

		if err != nil {
			return totalAffected, err
		}
		totalAffected += batchAffected
	}

	return totalAffected, nil
}

// GetNoteClipReferences returns up to limit notes with a non-empty clip_name and
// ID greater than afterID, ordered by ID ascending (keyset pagination, like
// GetReviewsBatch). It is used by the clip reconcile crawler to walk clip
// references in bounded chunks. CompletionTime is Note.EndTime, the capture
// completion time used for the crawler's recency guard.
func (ds *DataStore) GetNoteClipReferences(afterID uint, limit int) ([]diskmanager.ClipReference, error) {
	if limit <= 0 {
		return nil, validationError("limit must be positive", "limit", limit)
	}

	// EndTime is scanned as *time.Time: the end_time column is nullable, and a NULL
	// (legacy/incomplete row) must scan as nil rather than erroring out and aborting
	// the whole reconcile pass. A nil end time yields a zero CompletionTime, which
	// the crawler treats as unknown-age and skips.
	var rows []struct {
		ID       uint
		ClipName string
		EndTime  *time.Time
	}
	err := ds.DB.Model(&Note{}).
		Select("id", "clip_name", "end_time").
		Where("id > ? AND clip_name <> ''", afterID).
		Order("id ASC").
		Limit(limit).
		Find(&rows).Error
	if err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "get_note_clip_references").
			Build()
	}

	refs := make([]diskmanager.ClipReference, len(rows))
	for i := range rows {
		var completion time.Time
		if rows[i].EndTime != nil {
			completion = *rows[i].EndTime
		}
		refs[i] = diskmanager.ClipReference{
			ID:             rows[i].ID,
			ClipName:       rows[i].ClipName,
			CompletionTime: completion,
		}
	}
	return refs, nil
}

// CountHourlyDetections counts the number of detections for a specific date and hour.
func (ds *DataStore) CountHourlyDetections(date, hour string, duration int) (int64, error) {
	var count int64
	startTime, endTime, crossesMidnight := getHourRange(hour, duration)
	query := ds.DB.Model(&Note{})

	if crossesMidnight {
		// For the last hour(s) of the day, use <= instead of < to include the end time
		query = query.Where("date = ? AND time >= ? AND time <= ?", date, startTime, endTime)
	} else {
		query = query.Where("date = ? AND time >= ? AND time < ?", date, startTime, endTime)
	}

	err := query.Count(&count).Error

	if err != nil {
		return 0, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "count_hourly_detections").
			Context("date", date).
			Context("hour", hour).
			Build()
	}

	return count, nil
}

// SearchFilters defines parameters for filtering detection records
type SearchFilters struct {
	Species string
	// SpeciesScientific holds exact scientific names resolved before the datastore
	// query, either by the client dictionary or the API's active-locale common-name
	// substring resolver. They are OR-ed into the free-text species match.
	SpeciesScientific []string
	DateStart         string
	DateEnd           string
	ConfidenceMin     float64
	ConfidenceMax     float64
	VerifiedOnly      bool
	UnverifiedOnly    bool
	FalsePositiveOnly bool
	LockedOnly        bool
	UnlockedOnly      bool
	Device            string
	TimeOfDay         string // "any", "day", "night", "sunrise", "sunset"
	Page              int
	PerPage           int
	SortBy            string
	Ctx               context.Context // Add context for cancellation/timeout
}

// sanitise validates and normalises the search filters, returning an error for invalid combinations.
func (f *SearchFilters) sanitise() error {
	if f.Page <= 0 {
		f.Page = 1
	}
	// Default and cap PerPage
	if f.PerPage <= 0 || f.PerPage > 200 {
		f.PerPage = 20 // Default/max page size
	}
	// Default ConfidenceMax if not set or zero
	if f.ConfidenceMax == 0 {
		f.ConfidenceMax = 1.0
	}
	// Validate confidence range
	if f.ConfidenceMin > f.ConfidenceMax {
		return errors.Newf("confidence_min must be <= confidence_max").
			Component("datastore").
			Category(errors.CategoryValidation).
			Build()
	}
	// Validate mutually exclusive Verified flags
	verifiedFilterCount := 0
	if f.VerifiedOnly {
		verifiedFilterCount++
	}
	if f.UnverifiedOnly {
		verifiedFilterCount++
	}
	if f.FalsePositiveOnly {
		verifiedFilterCount++
	}
	if verifiedFilterCount > 1 {
		return errors.Newf("verified_only, unverified_only, and false_positive_only are mutually exclusive").
			Component("datastore").
			Category(errors.CategoryValidation).
			Build()
	}
	// Validate mutually exclusive Locked flags
	if f.LockedOnly && f.UnlockedOnly {
		return errors.Newf("locked_only and unlocked_only cannot both be true").
			Component("datastore").
			Category(errors.CategoryValidation).
			Build()
	}
	// Validate TimeOfDay
	switch f.TimeOfDay {
	case "", TimeOfDayAny, TimeOfDayDay, TimeOfDayNight, TimeOfDaySunrise, TimeOfDaySunset:
		// Valid values
	default:
		return errors.Newf("invalid time_of_day value, must be 'any', 'day', 'night', 'sunrise', or 'sunset'").
			Component("datastore").
			Category(errors.CategoryValidation).
			Build()
	}
	return nil
}

// applySpeciesFilter applies the species filter to a GORM query.
//
// filters.Species is a free-text substring match on the scientific or common name.
// filters.SpeciesScientific is an exact match on any of the listed scientific names,
// used when either the API or client dictionary resolved common-name alternatives.
// When both are present they are OR-ed so the result is their union, mirroring the
// v2 search path. Without the SpeciesScientific branch a dictionary-resolved search
// (empty Species) would match every species on the legacy datastore.
func applySpeciesFilter(query *gorm.DB, filters *SearchFilters) *gorm.DB {
	hasText := filters.Species != ""
	hasScientific := len(filters.SpeciesScientific) > 0
	likeParam := "%" + filters.Species + "%"

	// The OR groups are parenthesized explicitly. GORM already wraps each chained
	// Where clause in parentheses, but making the grouping explicit keeps the species
	// match correctly isolated from the AND-ed date/confidence filters even if the
	// query construction changes.
	switch {
	case hasText && hasScientific:
		return query.Where(
			"(notes.scientific_name LIKE ? OR notes.common_name LIKE ? OR notes.scientific_name IN ?)",
			likeParam, likeParam, filters.SpeciesScientific)
	case hasText:
		return query.Where("(notes.scientific_name LIKE ? OR notes.common_name LIKE ?)", likeParam, likeParam)
	case hasScientific:
		return query.Where("notes.scientific_name IN ?", filters.SpeciesScientific)
	default:
		return query
	}
}

// applyCommonFilters applies common search filters to a GORM query
func applyCommonFilters(query *gorm.DB, filters *SearchFilters, ds *DataStore) *gorm.DB {
	query = applySpeciesFilter(query, filters)

	if filters.DateStart != "" {
		query = query.Where("notes.date >= ?", filters.DateStart)
	}
	if filters.DateEnd != "" {
		query = query.Where("notes.date <= ?", filters.DateEnd)
	}

	query = query.Where("notes.confidence >= ? AND notes.confidence <= ?",
		filters.ConfidenceMin, filters.ConfidenceMax)

	switch {
	case filters.VerifiedOnly:
		query = query.Where("note_reviews.verified = ?", string(entities.VerificationCorrect))
	case filters.UnverifiedOnly:
		// Handle NULL case explicitly for unverified
		query = query.Where("(note_reviews.verified IS NULL OR (note_reviews.verified != ? AND note_reviews.verified != ?))",
			string(entities.VerificationCorrect), string(entities.VerificationFalsePositive))
	case filters.FalsePositiveOnly:
		query = query.Where("note_reviews.verified = ?", string(entities.VerificationFalsePositive))
	}

	if filters.LockedOnly {
		query = query.Where("note_locks.id IS NOT NULL")
	} else if filters.UnlockedOnly {
		query = query.Where("note_locks.id IS NULL")
	}

	// Debug logging for TimeOfDay filter
	GetLogger().Debug("TimeOfDay filter check",
		logger.String("filter_value", filters.TimeOfDay),
		logger.Bool("suncalc_nil", ds.SunCalc == nil),
		logger.Bool("db_nil", ds.DB == nil))

	// --- Dynamic TimeOfDay Filter ---
	if (filters.TimeOfDay == TimeOfDayDay || filters.TimeOfDay == TimeOfDayNight || filters.TimeOfDay == TimeOfDaySunrise || filters.TimeOfDay == TimeOfDaySunset) && ds.SunCalc != nil && ds.DB != nil { // Include sunrise/sunset
		dateConditions, err := buildTimeOfDayConditions(filters, ds.SunCalc, ds.DB, time.Local)
		switch {
		case err != nil:
			GetLogger().Warn("Failed to build TimeOfDay conditions, skipping filter",
				logger.Error(err))
		case len(dateConditions) > 0:
			GetLogger().Debug("Successfully built TimeOfDay conditions",
				logger.Int("condition_count", len(dateConditions)),
				logger.String("filter", filters.TimeOfDay))
			combinedCondition := ds.DB.Where(dateConditions[0])
			for i := 1; i < len(dateConditions); i++ {
				combinedCondition = combinedCondition.Or(dateConditions[i])
			}
			query = query.Where(combinedCondition)
		default:
			GetLogger().Debug("No TimeOfDay conditions were generated",
				logger.String("filter", filters.TimeOfDay))
		}
	} else {
		GetLogger().Debug("Skipping TimeOfDay filter",
			logger.String("filter_value", filters.TimeOfDay),
			logger.Bool("suncalc_nil", ds.SunCalc == nil),
			logger.Bool("db_nil", ds.DB == nil))
	} // --- End Dynamic TimeOfDay Filter ---

	if filters.Device != "" {
		query = query.Where("notes.source_node LIKE ?", "%"+filters.Device+"%")
	}

	return query
}

// maxTimeOfDayFilterSpanDays caps the days between the first and last date of a
// TimeOfDay filter range. The filter adds one OR condition per date and SQLite rejects
// an expression tree deeper than 1000, so the range must stay bounded. A default
// one-year range that spans Feb 29 is 366 days and is rejected by this cap; that is
// pre-existing behavior left for the maintainer to decide.
const maxTimeOfDayFilterSpanDays = 365

// buildTimeOfDayConditions generates the WHERE conditions for day/night/sunrise/sunset filtering.
// loc is the zone the notes' wall-clock dates and times are in.
func buildTimeOfDayConditions(filters *SearchFilters, sc *suncalc.SunCalc, db *gorm.DB, loc *time.Location) ([]*gorm.DB, error) {
	startDateStr := filters.DateStart
	endDateStr := filters.DateEnd

	// Default to a reasonable date range if no dates are provided
	switch {
	case startDateStr == "" && endDateStr == "":
		// Use past year instead of 90 days
		today := time.Now()
		endDateStr = today.Format(time.DateOnly)
		startDateStr = today.AddDate(-1, 0, 0).Format(time.DateOnly) // 1 year ago
		GetLogger().Info("TimeOfDay filter applied without date range, defaulting to last year",
			logger.String("start_date", startDateStr),
			logger.String("end_date", endDateStr))
	case startDateStr == "":
		// If only end date is provided, use 1 year before that date as start
		endDate, err := time.Parse(time.DateOnly, endDateStr)
		if err == nil {
			startDateStr = endDate.AddDate(-1, 0, 0).Format(time.DateOnly)
		} else {
			startDateStr = endDateStr // Fallback if parsing fails
		}
	case endDateStr == "":
		// If only start date is provided, use that date +1 year or today (whichever is earlier)
		startDate, err := time.Parse(time.DateOnly, startDateStr)
		if err == nil {
			endDate := startDate.AddDate(1, 0, 0)
			today := time.Now()
			if endDate.After(today) {
				endDate = today
			}
			endDateStr = endDate.Format(time.DateOnly)
		} else {
			endDateStr = startDateStr // Fallback if parsing fails
		}
	}

	// Read the range as calendar dates. Counting or stepping through instants is wrong
	// across a DST change: a day is 23 or 25 hours long, and a skipped local midnight
	// parses to an instant on a neighboring date.
	startDate, err := wallclock.ParseDate(startDateStr)
	if err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "build_time_of_day_conditions").
			Context("start_date", startDateStr).
			Build()
	}
	endDate, err := wallclock.ParseDate(endDateStr)
	if err != nil {
		return nil, errors.New(err).
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "build_time_of_day_conditions").
			Context("end_date", endDateStr).
			Build()
	}

	if endDate.Compare(startDate) < 0 {
		return nil, errors.Newf("end date cannot be before start date").
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "build_time_of_day_conditions").
			Context("start_date", startDateStr).
			Context("end_date", endDateStr).
			Build()
	}

	// Limit date range to avoid excessively long queries
	spanDays := wallclock.DaysBetween(startDate, endDate)
	if spanDays > maxTimeOfDayFilterSpanDays {
		return nil, errors.Newf("date range for TimeOfDay filter cannot exceed %d days", maxTimeOfDayFilterSpanDays).
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "build_time_of_day_conditions").
			Context("start_date", startDateStr).
			Context("end_date", endDateStr).
			Build()
	}

	// Pre-allocate conditions slice based on date range
	dayCount := spanDays + 1
	conditions := make([]*gorm.DB, 0, dayCount)
	window := suncalc.SunEventWindow // sunrise/sunset transition half-width (single source of truth)

	// Build one condition per date using that date's OWN sun events, so the SQL
	// filter matches the per-row classifier (suncalc.ClassifyTimeOfDay), which also
	// classifies each detection against its own date's sun events. GetSunEventTimes
	// caches internally, so computing per date rather than once per representative
	// week day adds no meaningful cost while removing the day-to-day drift that let
	// the filter diverge from the per-row label near the solstices (where sunrise
	// and sunset shift enough within a week to flip a window across midnight).
	for date := range wallclock.Dates(startDate, endDate) {
		dateStr := date.String()
		// Local midnight of the date in loc. DayBounds resolves a skipped midnight
		// onto its own date. The lookup is then anchored on local noon of that date
		// (see sunEventAnchor), which is also what the per-row label
		// (getSunEventsForDate) uses, so the filter and the label never disagree.
		dayStart, _ := wallclock.DayBounds(date, loc)
		sunTimes, err := sc.GetSunEventTimes(sunEventAnchor(dayStart))
		if err != nil {
			GetLogger().Warn("Could not get sun times for date, skipping for TimeOfDay filter",
				logger.String("date", dateStr),
				logger.Error(err))
			continue
		}

		// buildTimeOfDayClause handles windows and daytime spans that cross midnight
		// (for example a high-latitude summer sunset whose local wall-clock falls after
		// 00:00), which a naive start<=end range test silently drops or inverts.
		//
		// sunTimes carries its wall clock in the station's coordinate-derived timezone
		// (see suncalc.NewSunCalc), which does not necessarily match loc, the zone
		// notes.time is written in (time.Local in production). Every bound must
		// therefore be converted into loc before formatting - otherwise the two wall
		// clocks are compared as if they were the same, shifting the filter by whatever
		// offset separates the two zones.
		query, args, ok := buildTimeOfDayClause(filters.TimeOfDay, &timeOfDayBounds{
			date:         dateStr,
			sunrise:      sunTimes.Sunrise.In(loc).Format(time.TimeOnly),
			sunset:       sunTimes.Sunset.In(loc).Format(time.TimeOnly),
			sunriseStart: sunTimes.Sunrise.Add(-window).In(loc).Format(time.TimeOnly),
			sunriseEnd:   sunTimes.Sunrise.Add(window).In(loc).Format(time.TimeOnly),
			sunsetStart:  sunTimes.Sunset.Add(-window).In(loc).Format(time.TimeOnly),
			sunsetEnd:    sunTimes.Sunset.Add(window).In(loc).Format(time.TimeOnly),
		})
		if !ok {
			// Should not happen due to sanitise, but skip if it does
			continue
		}
		conditions = append(conditions, db.Where(query, args...))
	}

	// Log summary of how many conditions were created
	GetLogger().Info("Created date-specific conditions for TimeOfDay filter",
		logger.Int("condition_count", len(conditions)),
		logger.Int("day_range", dayCount))

	return conditions, nil
}

// sunEventAnchorHour is the hour-of-day used to pick which station-local date a
// server-local calendar date's sun events are taken from. See sunEventAnchor.
const sunEventAnchorHour = 12

// sunEventAnchor returns the instant whose sun events represent a whole
// server-local calendar date.
//
// notes.date is written in time.Local (the server process's OS timezone) while
// SunCalc re-derives the calendar date in the station's coordinate-derived zone
// (see suncalc.NewSunCalc/resolveTimezone). When the two zones differ, one
// server-local date genuinely spans two station dates, so no single lookup is
// right for every row on it. Server-local midnight is the worst pick: it sits on
// the boundary and lands on the neighbouring station date whenever the station
// is behind the server. Local noon is the day's midpoint, so it always resolves
// to the station date covering the larger share of that day's rows.
//
// The value matters less than the fact that both sides use it: the SQL filter
// (buildTimeOfDayConditions) and the per-row label (getSunEventsForDate) must
// resolve the same sun events for a given notes.date, or a detection can be
// returned by the "sunset" filter while being labelled "day".
func sunEventAnchor(localDate time.Time) time.Time {
	// Build noon on the calendar date directly rather than adding 12h to its
	// midnight, which lands at 11:00 or 13:00 across a DST transition.
	return time.Date(localDate.Year(), localDate.Month(), localDate.Day(),
		sunEventAnchorHour, 0, 0, 0, localDate.Location())
}

// timeOfDayBounds carries the "HH:MM:SS" clock strings buildTimeOfDayClause needs
// for one date's sun events: the date, the sunrise and sunset event times, and
// their +/- SunEventWindow boundaries. Grouping them into a struct avoids a long
// positional parameter list where a same-typed argument could be transposed
// unnoticed.
type timeOfDayBounds struct {
	date         string
	sunrise      string
	sunset       string
	sunriseStart string
	sunriseEnd   string
	sunsetStart  string
	sunsetEnd    string
}

// buildTimeOfDayClause builds the parameterized WHERE fragment selecting rows on
// the given date whose notes.time falls in the requested time-of-day category.
// Boundary values are "HH:MM:SS" strings, which are lexicographically ordered to
// match the stored notes.time format. A window whose start is later than its end
// has crossed midnight (for example a high-latitude summer sunset window
// [23:20, 00:20]); in that case the between/outside test switches to its
// wraparound form so detections in the after-midnight tail are still matched,
// consistent with the per-row classifier suncalc.ClassifyTimeOfDay. It returns
// ok=false for an unknown category.
func buildTimeOfDayClause(timeOfDay string, b *timeOfDayBounds) (query string, args []any, ok bool) {
	sunriseWin, sunriseArgs := betweenTimeFragment(b.sunriseStart, b.sunriseEnd)
	sunsetWin, sunsetArgs := betweenTimeFragment(b.sunsetStart, b.sunsetEnd)
	dayArc, dayArgs := forwardArcFragment(b.sunrise, b.sunset)
	switch timeOfDay {
	case TimeOfDaySunrise:
		return "notes.date = ? AND " + sunriseWin, append([]any{b.date}, sunriseArgs...), true
	case TimeOfDaySunset:
		// Exclude the sunrise window: the per-row classifier gives sunrise priority,
		// so a timestamp inside both windows (possible when the two overlap at extreme
		// high latitude) is sunrise, not sunset. Without this the sunset filter would
		// over-match those rows.
		clauseArgs := append([]any{b.date}, sunsetArgs...)
		clauseArgs = append(clauseArgs, sunriseArgs...)
		return "notes.date = ? AND " + sunsetWin + " AND NOT " + sunriseWin, clauseArgs, true
	case TimeOfDayDay:
		// On the daytime arc [sunrise, sunset) but outside both transition windows.
		// The arc wraps past midnight when the local sunset falls after 00:00 (high
		// latitude summer, e.g. Iceland/Norway near the solstice); the window
		// exclusions keep this consistent with the classifier, which checks the
		// sunrise and sunset windows before the daytime span.
		clauseArgs := append([]any{b.date}, dayArgs...)
		clauseArgs = append(clauseArgs, sunriseArgs...)
		clauseArgs = append(clauseArgs, sunsetArgs...)
		return "notes.date = ? AND " + dayArc + " AND NOT " + sunriseWin + " AND NOT " + sunsetWin, clauseArgs, true
	case TimeOfDayNight:
		// The complement: outside both transition windows and off the daytime arc.
		// This matches the classifier's else-branch by construction in every regime
		// (normal, a sub-hour day or night with overlapping windows, and days whose
		// local sunset falls after midnight).
		clauseArgs := append([]any{b.date}, sunriseArgs...)
		clauseArgs = append(clauseArgs, sunsetArgs...)
		clauseArgs = append(clauseArgs, dayArgs...)
		return "notes.date = ? AND NOT " + sunriseWin + " AND NOT " + sunsetWin + " AND NOT " + dayArc, clauseArgs, true
	default:
		return "", nil, false
	}
}

// betweenTimeFragment builds the notes.time predicate for an inclusive [start,
// end] clock window, using the wraparound form (an OR rather than an AND) when the
// window crosses midnight, i.e. start is lexicographically later than end (for
// example a high-latitude sunset window [23:20, 00:20]).
func betweenTimeFragment(start, end string) (frag string, args []any) {
	if start <= end {
		return "(notes.time >= ? AND notes.time <= ?)", []any{start, end}
	}
	return "(notes.time >= ? OR notes.time <= ?)", []any{start, end}
}

// forwardArcFragment builds the notes.time predicate for the forward arc from
// start (inclusive) to end (exclusive) on the 24-hour clock: the plain interval
// [start, end) when start <= end, or the wraparound form when start > end (a
// daytime span whose local sunset falls after midnight). Mirrors suncalc's
// inForwardArc so the SQL filter and the per-row classifier agree.
func forwardArcFragment(start, end string) (frag string, args []any) {
	if start <= end {
		return "(notes.time >= ? AND notes.time < ?)", []any{start, end}
	}
	return "(notes.time >= ? OR notes.time < ?)", []any{start, end}
}

// SearchDetections retrieves detections based on the given filters
func (ds *DataStore) SearchDetections(filters *SearchFilters) ([]DetectionRecord, int, error) {
	// Sanitise filters first
	if err := filters.sanitise(); err != nil {
		return nil, 0, errors.New(err).
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "search_detections").
			Build()
	}

	// Build the query with GORM query builder
	query := ds.DB.Table("notes")

	// Select necessary fields, including potentially null fields from joins
	query = query.Select("notes.id, notes.date, notes.time, notes.scientific_name, notes.common_name, notes.confidence, " +
		"notes.latitude, notes.longitude, notes.clip_name, notes.source_node, " +
		"note_reviews.verified AS review_verified, " + // Select review status
		"note_locks.id IS NOT NULL AS is_locked") // Select lock status as boolean

	// Use LEFT JOINs to fetch optional review and lock data
	query = query.Joins("LEFT JOIN note_reviews ON notes.id = note_reviews.note_id")
	query = query.Joins("LEFT JOIN note_locks ON notes.id = note_locks.note_id")

	// Apply filters - Pass ds to applyCommonFilters now
	query = applyCommonFilters(query, filters, ds)

	// --- Count Query ---
	// Create a separate query for counting to avoid issues with GROUP BY if added later
	countQuery := ds.DB.Table("notes").
		Joins("LEFT JOIN note_reviews ON notes.id = note_reviews.note_id").
		Joins("LEFT JOIN note_locks ON notes.id = note_locks.note_id")

	// Apply the *same* filters to the count query - Pass ds here too
	countQuery = applyCommonFilters(countQuery, filters, ds)

	// Get total count using the separate count query
	var total int64
	err := countQuery.WithContext(filters.Ctx).Count(&total).Error // Apply context
	if err != nil {
		return nil, 0, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "search_detections_count").
			Build()
	}
	// --- End Count Query ---

	// Apply sorting to the main query. Every sort appends notes.id as a final
	// tiebreaker: the primary keys (common_name, confidence, even date+time) are
	// not unique, and without a total order LIMIT/OFFSET pagination can silently
	// skip and duplicate rows across pages.
	switch filters.SortBy {
	case "date_asc":
		query = query.Order("notes.date ASC, notes.time ASC, notes.id DESC")
	case "species_asc":
		query = query.Order("notes.common_name ASC, notes.id DESC")
	case "species_desc":
		query = query.Order("notes.common_name DESC, notes.id DESC")
	case "confidence_asc":
		query = query.Order("notes.confidence ASC, notes.id DESC")
	case "confidence_desc":
		query = query.Order("notes.confidence DESC, notes.id DESC")
	default:
		query = query.Order("notes.date DESC, notes.time DESC, notes.id DESC")
	}

	// Apply pagination (PerPage and Page are already sanitised)
	limit := filters.PerPage
	offset := (filters.Page - 1) * limit
	query = query.Limit(limit).Offset(offset)

	// Define a struct to scan results into, including joined fields
	type ScannedResult struct {
		ID             uint
		Date           string
		Time           string
		ScientificName string
		CommonName     string
		Confidence     float64
		Latitude       float64
		Longitude      float64
		ClipName       string
		SourceNode     string
		ReviewVerified *string // Use pointer to handle NULL for review status
		IsLocked       bool    // Boolean result from IS NOT NULL
	}

	// Execute the query
	var scannedResults []ScannedResult
	if err := query.WithContext(filters.Ctx).Scan(&scannedResults).Error; err != nil { // Apply context
		return nil, 0, errors.New(err).
			Component("datastore").
			Category(errors.CategoryDatabase).
			Context("operation", "search_detections_query").
			Build()
	}

	// Convert ScannedResult objects to DetectionRecord objects
	results := make([]DetectionRecord, 0, len(scannedResults))
	for i := range scannedResults {
		scanned := &scannedResults[i] // Use pointer to avoid copy
		// Determine verification status
		verifiedStatus := "unverified" // Default
		if scanned.ReviewVerified != nil {
			verifiedStatus = *scanned.ReviewVerified
		}

		// Parse timestamp string to time.Time
		// IMPORTANT: Database stores local time strings, so parse them as local time
		// Using time.Parse() assumes UTC, which causes timezone conversion bugs
		// TODO: Consider creating a helper function like ParseDatabaseTimestamp() to ensure
		// consistent timezone handling across all database time parsing operations
		timestamp, err := time.ParseInLocation("2006-01-02 15:04:05", scanned.Date+" "+scanned.Time, time.Local)
		if err != nil {
			GetLogger().Warn("Failed to parse timestamp, using current time",
				logger.String("date", scanned.Date),
				logger.String("time", scanned.Time),
				logger.Uint64("note_id", uint64(scanned.ID)),
				logger.Error(err))
			timestamp = time.Now() // Fallback
		}

		// Calculate week from date if needed
		week := 0
		if t, err := time.Parse(time.DateOnly, scanned.Date); err == nil {
			_, week = t.ISOWeek()
		}

		// Calculate time of day
		timeOfDay := TimeOfDayUnknown
		if ds.SunCalc != nil {
			// Get or calculate sun times for this date, then delegate the
			// sunrise/sunset/day/night classification to the shared,
			// midnight-safe helper so every call site stays in lockstep.
			sunEvents, err := ds.getSunEventsForDate(scanned.Date, time.Local)
			if err == nil {
				timeOfDay = suncalc.ClassifyTimeOfDay(timestamp, &sunEvents)
			}
		}

		// Create detection record
		record := DetectionRecord{
			ID:             fmt.Sprintf("%d", scanned.ID),
			Timestamp:      timestamp,
			ScientificName: scanned.ScientificName,
			CommonName:     scanned.CommonName,
			Confidence:     scanned.Confidence,
			Latitude:       scanned.Latitude,
			Longitude:      scanned.Longitude,
			Week:           week,
			AudioFilePath:  scanned.ClipName,
			Verified:       verifiedStatus,   // Use derived status
			Locked:         scanned.IsLocked, // Use derived status
			HasAudio:       scanned.ClipName != "",
			Device:         scanned.SourceNode,
			Source:         "",        // Source field was runtime-only, not stored in database
			TimeOfDay:      timeOfDay, // Include calculated time of day
		}

		results = append(results, record)
	}

	return results, int(total), nil
}

// getSunEventsForDate retrieves sun times for a calendar date written in loc.
//
// loc is the zone notes.date is written in - time.Local in production. It is a
// parameter for the same reason buildTimeOfDayConditions takes one: a test can
// then pin a zone without writing the time.Local global, which races with any
// goroutine calling time.Now.
//
// The lookup is anchored on the date itself rather than on any one row's
// timestamp. This used to memoize per date while deriving the value from a row's
// timestamp, which made the whole date's events depend on which row happened to
// be scanned first - two rows on the same date could seed different events across
// queries, and neither necessarily matched the bounds the SQL filter
// (buildTimeOfDayConditions) built for that date. Both sides now go through
// sunEventAnchor, so the filter and the label always agree.
//
// There is deliberately no cache here: it relies on the SunCalc's own per-date
// cache, which follows the live station location; caching here by date string
// alone would keep serving the previous location's times after a location change.
func (ds *DataStore) getSunEventsForDate(dateStr string, loc *time.Location) (suncalc.SunEventTimes, error) {
	date, err := wallclock.ParseDate(dateStr)
	if err != nil {
		return suncalc.SunEventTimes{}, errors.New(err).
			Component("datastore").
			Category(errors.CategoryValidation).
			Context("operation", "get_sun_events_for_date").
			Context("date", dateStr).
			Build()
	}

	// Resolve the date exactly as buildTimeOfDayConditions does: DayBounds puts a
	// skipped midnight back on its own date (time.ParseInLocation would return the
	// previous date in zones whose DST transition is at 00:00), and sunEventAnchor
	// then takes noon of it. Both sides must agree - see sunEventAnchor.
	dayStart, _ := wallclock.DayBounds(date, loc)
	sunTimes, err := ds.SunCalc.GetSunEventTimes(sunEventAnchor(dayStart))
	if err != nil {
		return suncalc.SunEventTimes{}, errors.New(err).
			Component("datastore").
			Category(errors.CategoryNetwork).
			Context("operation", "get_sun_events_for_date").
			Context("date", dateStr).
			Build()
	}

	return sunTimes, nil
}
