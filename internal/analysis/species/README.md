# Species Tracking Package

**Package**: `internal/analysis/species`
**Purpose**: Track and analyze bird species detections across multiple time periods (lifetime, yearly, seasonal)

## Overview

This package provides comprehensive species tracking functionality for BirdNET-Go. It maintains historical detection data and calculates species status across different time periods, enabling "new species" notifications and temporal analysis.

**Key Stats**:

- **Lines of Code**: ~15,260 (including tests)
- **Main Implementation**: 1,815 lines
- **Public Methods**: 44
- **Test Coverage**: 22 comprehensive test files

## Core Components

### 1. `SpeciesTracker` (Main Struct)

The primary tracking engine that maintains species detection state across multiple time periods.

```go
type SpeciesTracker struct {
    // Lifetime tracking
    speciesFirstSeen map[string]time.Time
    windowDays       int

    // Multi-period tracking
    speciesThisYear map[string]time.Time
    speciesBySeason map[string]map[string]time.Time

    // Configuration & state
    ds                 SpeciesDatastore
    yearlyEnabled      bool
    seasonalEnabled    bool

    // Performance optimizations
    statusCache        map[string]cachedSpeciesStatus
    cacheTTL           time.Duration

    // Notification suppression
    notificationLastSent          map[string]time.Time
    notificationSuppressionWindow time.Duration

    // Thread safety
    mu sync.RWMutex
}
```

### 2. `SpeciesStatus` (Status Data)

Represents the tracking status of a species across all periods.

```go
type SpeciesStatus struct {
    // Lifetime tracking
    FirstSeenTime   time.Time
    IsNew           bool
    DaysSinceFirst  int

    // Yearly tracking
    FirstThisYear   *time.Time
    IsNewThisYear   bool
    DaysThisYear    int

    // Seasonal tracking
    FirstThisSeason *time.Time
    IsNewThisSeason bool
    DaysThisSeason  int
    CurrentSeason   string

    LastUpdatedTime time.Time
}
```

### 3. `SpeciesDatastore` (Interface)

Minimal database interface required by the tracker.

```go
type SpeciesDatastore interface {
    GetNewSpeciesDetections(ctx context.Context, startDate, endDate string, limit, offset int) ([]datastore.NewSpeciesData, error)
    GetSpeciesFirstDetectionInPeriod(ctx context.Context, startDate, endDate string, limit, offset int) ([]datastore.NewSpeciesData, error)
}
```

## Key Concepts

### Time Periods

The tracker manages three independent time periods:

1. **Lifetime**: All-time first detection (never resets)
2. **Yearly**: First detection in the current tracking year (resets annually)
3. **Seasonal**: First detection in the current season (resets per season)

### Tracking Windows

Each period has a configurable "new species" window:

- **Lifetime Window**: Days after first-ever detection (default: 7 days)
- **Yearly Window**: Days after first detection this year
- **Seasonal Window**: Days after first detection this season

### Seasonal Tracking

Supports flexible season definitions:

**Traditional Seasons** (Northern Hemisphere):

- Spring: March 20
- Summer: June 21
- Fall: September 22
- Winter: December 21

**Equatorial Seasons**:

- Wet1, Dry1, Wet2, Dry2

**Custom Seasons**: Configurable via settings

### Yearly Tracking

Supports both calendar years and custom fiscal/academic years:

- **Calendar Year**: January 1 - December 31
- **Fiscal Year**: Configurable reset date (e.g., July 1 - June 30)

## Public API

### Initialization

```go
// Create tracker from configuration settings
NewTrackerFromSettings(ds SpeciesDatastore, settings *conf.SpeciesTrackingSettings) *SpeciesTracker

// Initialize from database (call once after creation)
InitFromDatabase() error
```

### Species Status Queries

```go
// Get status for a single species
GetSpeciesStatus(scientificName string, currentTime time.Time) SpeciesStatus

// Get status for multiple species (optimized batch operation)
GetBatchSpeciesStatus(scientificNames []string, currentTime time.Time) map[string]SpeciesStatus

// Check if species is new (simple check)
IsNewSpecies(scientificName string) bool
```

### Species Updates

```go
// Update species detection time
UpdateSpecies(scientificName string, detectionTime time.Time) bool

// Atomically check and update (race-condition safe)
CheckAndUpdateSpecies(scientificName string, detectionTime time.Time) (isNew bool, daysSinceFirstSeen int)
```

### Notification Suppression

```go
// Check if notification should be suppressed
ShouldSuppressNotification(scientificName string, currentTime time.Time) bool

// Record that notification was sent (persists to database - BG-17 fix)
RecordNotificationSent(scientificName string, sentTime time.Time)
```

**BG-17 Fix**: Notification suppression state is now persisted to the database via the `notification_histories` table. This prevents duplicate "new species" notifications after application restarts. The state is automatically loaded during `InitFromDatabase()` and saved asynchronously when notifications are sent.

New-species notification eligibility uses an exclusive elapsed-time window of
`NewSpeciesWindowDays × 24 hours`, starting at the first local instant of the first
detection day (midnight, or the end of the gap where the zone skips midnight). Historical loads also check the stored audio start, so a recording that
crosses midnight retains its original day after a reload. Unlike the inclusive
calendar-day badge window, it cannot outlast an equally long notification
suppression interval (#4013). Shorter suppression
intervals and disabled suppression keep their configured behavior within this
notification window.

### Maintenance

```go
// Sync with database if needed
SyncIfNeeded() error

// Prune old entries to prevent unbounded growth
// (also drops in-memory notification records older than the suppression window)
PruneOldEntries() int

// Cleanup resources
Close() error
```

### Testing Helpers

```go
// Test-only helpers (DO NOT USE IN PRODUCTION).
// Other packages use speciestest.SetCurrentYearForTesting(tb, tracker, year)
// and speciestest.InitFromDatabaseAt(tb, tracker, now); in-package tests have
// these from testing_test.go:
SetCurrentYearForTesting(year int)
IsSeasonMapInitialized(season string) bool
```

## Internal Architecture

### Thread Safety

All public methods use read-write mutex for safe concurrent access:

- **Read locks**: Status queries, checks
- **Write locks**: Updates, cache management, period resets

### Caching Strategy

**Status Cache**:

- **Purpose**: Avoid expensive status calculations
- **TTL**: 30 seconds (default)
- **Invalidation**: On species update, year change
- **Cleanup**: Periodic cleanup of expired entries, then LRU eviction when size > 800 entries
- **Size Limit**: Trimmed back to 800 entries at each periodic cleanup; the cache can grow past that between cleanups

**Season Cache**:

- **Purpose**: Avoid repeated season calculations
- **TTL**: 1 hour
- **Validation**: Checks if input time is in same season period

### Period Reset Logic

**Yearly Reset**:

- Triggers when crossing the configured reset date
- Clears `speciesThisYear` map
- Invalidates status cache
- Every database load (startup and periodic sync) also makes the load's tracking year current, emptying `speciesThisYear` when that differs from the tracker's year (after the query succeeds; a failed load changes nothing), so rows are never held under another year's label

**Seasonal Reset**:

- Automatic when season changes
- Initializes new season map if needed

**What moves the periods**: only live detections (`UpdateSpecies`, `CheckAndUpdateSpecies*`) and the single-species `GetSpeciesStatus`. `GetBatchSpeciesStatus`, which backs the dashboard daily summary, never moves them: it computes the periods for the requested date once per batch and returns the statuses a reset for that date would give, so viewing any past or future date does not change tracking.

### Database Synchronization

**Initial Load**:

1. Load lifetime data (all-time first detections)
2. Load yearly data (current year first detections)
3. Load seasonal data (each season's first detections)

**Periodic Sync**:

- Interval: Configurable (default: every N minutes)
- Preserves existing data if database returns empty results, within one tracking year (a load that changes the tracking year starts from an empty set)
- Defensive against data loss

### Memory Management

**Pruning Strategy**:

- **Lifetime data**: Keep 10 years (only prune very old entries)
- **Yearly data**: Prune entries from previous tracking years
- **Seasonal data**: Keep 1 year of seasonal data
- **Notification records**: Prune after suppression window expires

**Growth Prevention**:

- Pre-allocated maps with initial capacity (100)
- LRU cache eviction for status cache
- Periodic cleanup of old records

### Logging

**Centralized Logger**:

- Uses `internal/logger` package
- Module path: `analysis.processor`
- Level: Debug (configurable via settings)
- Structured logging with type-safe field constructors

## Usage Examples

### Basic Initialization

```go
import (
    "github.com/tphakala/birdnet-go/internal/analysis/species"
    "github.com/tphakala/birdnet-go/internal/conf"
)

// Create settings
settings := &conf.SpeciesTrackingSettings{
    Enabled: true,
    NewSpeciesWindowDays: 14,
    SyncIntervalMinutes: 30,
    YearlyTracking: conf.YearlyTrackingSettings{
        Enabled: true,
        WindowDays: 7,
        ResetMonth: 1,
        ResetDay: 1,
    },
    SeasonalTracking: conf.SeasonalTrackingSettings{
        Enabled: true,
        WindowDays: 3,
    },
    NotificationSuppressionHours: 168, // 7 days
}

// Create tracker
tracker := species.NewTrackerFromSettings(datastore, settings)

// Initialize from database
if err := tracker.InitFromDatabase(); err != nil {
    return fmt.Errorf("failed to initialize species tracker: %w", err)
}
defer tracker.Close()
```

### Checking Species Status

```go
// Single species
status := tracker.GetSpeciesStatus("Turdus migratorius", time.Now())
if status.IsNew {
    fmt.Printf("New species detected! First seen: %s\n", status.FirstSeenTime)
}
if status.IsNewThisYear {
    fmt.Printf("New for this year! Days this year: %d\n", status.DaysThisYear)
}
if status.IsNewThisSeason {
    fmt.Printf("New for %s! Days this season: %d\n",
        status.CurrentSeason, status.DaysThisSeason)
}

// Batch query (more efficient for multiple species)
species := []string{"Turdus migratorius", "Cyanocitta cristata", "Cardinalis cardinalis"}
statuses := tracker.GetBatchSpeciesStatus(species, time.Now())
```

### Updating Detections

```go
// Simple update
isNew := tracker.UpdateSpecies("Turdus migratorius", time.Now())

// Atomic check-and-update (prevents race conditions)
isNew, daysSince := tracker.CheckAndUpdateSpecies("Turdus migratorius", time.Now())
if isNew {
    // Send notification
}
```

### Notification Management

```go
scientificName := "Turdus migratorius"
currentTime := time.Now()

// Check if we should suppress notification
if tracker.ShouldSuppressNotification(scientificName, currentTime) {
    log.Debug("suppressing duplicate notification",
        logger.String("species", scientificName))
    return
}

// Send notification...

// Record that we sent it
tracker.RecordNotificationSent(scientificName, currentTime)
```

### Periodic Maintenance

```go
// Background maintenance goroutine
go func() {
    log := GetLogger()
    ticker := time.NewTicker(1 * time.Hour)
    defer ticker.Stop()

    for range ticker.C {
        // Sync with database
        if err := tracker.SyncIfNeeded(); err != nil {
            log.Error("sync failed", logger.Error(err))
        }

        // Prune old entries
        pruned := tracker.PruneOldEntries()
        if pruned > 0 {
            log.Debug("pruned old entries", logger.Int("count", pruned))
        }
    }
}()
```

## Performance Considerations

### Optimizations

1. **Status Cache**: 30s TTL reduces expensive calculations
2. **Season Cache**: 1h TTL avoids repeated season calculations
3. **Batch API**: `GetBatchSpeciesStatus` performs expensive operations once
4. **Pre-allocation**: Maps pre-allocated with capacity hints
5. **Buffer Reuse**: `statusBuffer` reused for single-species queries
6. **Lock Granularity**: Read locks for queries, write locks only for updates

### Scalability

- **Memory**: O(n) where n = number of unique species
- **Cache size**: Trimmed back to 800 entries by LRU eviction at each periodic cleanup
- **Concurrent access**: Thread-safe with RWMutex
- **Database load**: Configurable sync interval reduces load

### Known Limitations

1. **Season calculation**: Uses cached order, requires initialization
2. **Year-crossing seasons**: Special handling for Oct-Dec seasons
3. **Time zones**: All calculations use system local timezone
4. **Cache invalidation**: Manual invalidation on updates

## Testing

Run the package tests with the race detector, as CI does:

```bash
go test -tags noembed,skipfrontend -race -short ./internal/analysis/species/
```

Tests build trackers with `NewTrackerFromSettings(nil, settings)` when no datastore call is reached, and with the generated mock in `internal/datastore/mocks` when they load history. Tests in other packages set the tracking year with `speciestest.SetCurrentYearForTesting` and load history at a fixed instant with `speciestest.InitFromDatabaseAt`. The concurrency tests catch a missing lock only under `-race`.

## Configuration

### Settings Structure

```go
type SpeciesTrackingSettings struct {
    Enabled                      bool
    NewSpeciesWindowDays         int
    SyncIntervalMinutes          int
    NotificationSuppressionHours int

    YearlyTracking struct {
        Enabled    bool
        WindowDays int
        ResetMonth int // 1-12
        ResetDay   int // 1-31
    }

    SeasonalTracking struct {
        Enabled    bool
        WindowDays int
        Seasons    map[string]struct {
            StartMonth int // 1-12
            StartDay   int // 1-31
        }
    }
}
```

### Default Values

```go
const (
    defaultCacheTTL                      = 30 * time.Second
    defaultSeasonCacheTTL                = time.Hour
    defaultNotificationSuppressionWindow = 168 * time.Hour // 7 days
    initialSpeciesCapacity               = 100
    targetCacheSize                      = 800
)
```

## Error Handling

The package uses the internal errors package for structured error handling:

```go
errors.Newf("message").
    Component("new-species-tracker").
    Category(errors.CategoryDatabase).
    Context("operation", "load_data").
    Build()
```

Common error categories:

- `CategoryDatabase` - Database operation failures
- `CategoryConfiguration` - Invalid configuration
- `CategoryValidation` - Invalid input data
- `CategoryResource` - Resource cleanup failures

## Integration Points

### Dependencies

- `internal/conf` - Configuration settings
- `internal/datastore` - Database operations
- `internal/errors` - Structured error handling
- `internal/logger` - Centralized logging

### Used By

- Detection analysis pipeline
- Notification system
- API v2 endpoints (`/api/v2/species/status`)
- Dashboard species statistics

## Contributing

When modifying this package:

1. **Run tests**: `go test -race -v ./internal/analysis/species/`
2. **Run linter**: `task lint` (whole module, from the repository root)
3. **Check coverage**: Maintain high test coverage
4. **Update docs**: Keep this README current
5. **Add tests**: New features require comprehensive tests

## License

Part of BirdNET-Go - See project LICENSE file
