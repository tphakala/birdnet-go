// policy_usage.go - code for usage retention policy
package diskmanager

import (
	"fmt"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
)

// Policy defines cleanup policies
type Policy struct {
	AlwaysCleanupFirst map[string]bool // Species to always cleanup first
	NeverCleanup       map[string]bool // Species to never cleanup
}

// Per-file outcomes for usage-based cleanup. Named constants avoid
// stringly-typed duplication between handleUsageDeletionIteration (which
// decides the outcome) and processUsageDeletionLoop (which tallies the
// per-run cleanupStats summary from that outcome).
const (
	usageOutcomeLocked   = "locked"
	usageOutcomeMinClips = "min_clips"
	usageOutcomeDeleted  = "deleted"
	// usageOutcomeAlreadyGone means the audio file no longer existed when the
	// loop reached it; nothing was written.
	usageOutcomeAlreadyGone = "already_gone"
)

// usageRefreshEveryDeletions is how often (in deletions) the loop replaces its
// estimate of used bytes with a real disk usage reading. A clip found already
// gone also triggers a reading (see updateUsageAfterVanishedFile).
const usageRefreshEveryDeletions = 50

// UsageBasedCleanup removes clips from the filesystem based on disk usage and the number of clips per species.
// This policy activates when disk usage exceeds a configured threshold percentage.
// It prioritizes deletion based on:
// 1. Oldest files first
// 2. Species with most occurrences in their subdirectory (maintaining diversity)
// 3. Lowest confidence files as a tie-breaker
// This function ensures minimum counts per species are preserved to maintain diversity.
// Deletion is paced and done in batches, and one run ends after at most maxCleanupRunDuration.
// Returns a CleanupResult containing error, number of clips removed, current disk utilization percentage,
// and whether a follow-up run should start soon (MoreWork).
func UsageBasedCleanup(quit <-chan struct{}, db Interface) CleanupResult {
	return usageBasedCleanup(quit, db, GetDetailedDiskUsage)
}

// usageBasedCleanup implements UsageBasedCleanup. readDiskUsage takes every disk reading of
// the run; it is a parameter so tests can fake it.
func usageBasedCleanup(quit <-chan struct{}, db Interface, readDiskUsage func(path string) (DiskSpaceInfo, error)) CleanupResult {
	// Log the start of the cleanup run with structured logger
	GetLogger().Info("Usage-based cleanup run started",
		logger.String("policy", "usage"))

	// Perform initial setup (get files, settings, check if proceed)
	files, baseDir, retention, proceed, initialResult := prepareInitialCleanup(quit, db, readDiskUsage)
	if !proceed {
		return initialResult // prepareInitialCleanup logged the reason
	}

	startTime := time.Now() // Track cleanup duration
	keepSpectrograms := retention.KeepSpectrograms
	minClipsPerSpecies := retention.MinClips

	// Apply default if the config value is empty (e.g. user cleared the field via the UI).
	usageThresholdSetting := strings.TrimSpace(retention.MaxUsage)
	if usageThresholdSetting == "" {
		usageThresholdSetting = defaultMaxUsagePercent
	}

	// Convert usage threshold string (e.g., "80%") to float64
	// This determines at what disk usage percentage the cleanup should activate
	usageThreshold, err := conf.ParsePercentage(usageThresholdSetting, configKeyRetentionMaxUsage)
	if err != nil {
		// Use the utilization from the initial result if available
		GetLogger().Error("Usage-based cleanup failed",
			logger.String("policy", "usage"),
			logger.String("threshold_setting", usageThresholdSetting),
			logger.Error(err),
			logger.Int("files_removed", 0),
			logger.Int("disk_utilization", initialResult.DiskUtilization),
			logger.String("timestamp", time.Now().Format(time.RFC3339)),
			logger.Int64("duration_ms", time.Since(startTime).Milliseconds()))
		return CleanupResult{Err: fmt.Errorf("failed to parse usage threshold '%s': %w", usageThresholdSetting, err), ClipsRemoved: 0, DiskUtilization: initialResult.DiskUtilization}
	}

	GetLogger().Debug("Starting usage-based cleanup",
		logger.String("policy", "usage"),
		logger.String("base_dir", baseDir),
		logger.Float64("usage_threshold", usageThreshold))

	// Get initial detailed disk usage and check if cleanup is needed *now*
	// Only proceed if current usage is at or above the threshold
	initialUsagePercent, diskInfo, proceedAfterUsageCheck, err := checkInitialUsage(baseDir, usageThreshold, readDiskUsage)
	if err != nil {
		GetLogger().Error("Usage-based cleanup failed",
			logger.String("policy", "usage"),
			logger.Error(err),
			logger.Int("files_removed", 0),
			logger.String("timestamp", time.Now().Format(time.RFC3339)),
			logger.Int64("duration_ms", time.Since(startTime).Milliseconds()))
		return CleanupResult{Err: err}
	}
	if !proceedAfterUsageCheck {
		// Early completion - disk usage already below threshold
		duration := time.Since(startTime)
		GetLogger().Info("Usage-based cleanup run completed",
			logger.String("policy", "usage"),
			logger.String("result", "usage below threshold"),
			logger.Int("files_removed", 0),
			logger.Int("disk_utilization", int(initialUsagePercent)),
			logger.Float64("usage_threshold", usageThreshold),
			logger.String("timestamp", time.Now().Format(time.RFC3339)),
			logger.Int64("duration_ms", duration.Milliseconds()))

		return CleanupResult{Err: nil, ClipsRemoved: 0, DiskUtilization: int(initialUsagePercent)}
	}

	// Create a map to keep track of the number of files per species per subdirectory (Month folder)
	// This differs from AgeBasedCleanup which uses global species counts
	// Usage policy preserves diversity per month/directory to maintain temporal spread
	speciesMonthCount := buildSpeciesSubDirCountMap(files)

	// Sort files using the dedicated usage policy sorting logic
	// This sorts by age, species count in subdirectories, and confidence
	sortFilesForUsage(files, speciesMonthCount)

	// --- Run the main processing loop ---
	loopParams := &usageLoopParams{
		diskInfo:           diskInfo,
		usageThreshold:     usageThreshold,
		minClipsPerSpecies: minClipsPerSpecies,
		refreshInterval:    usageRefreshEveryDeletions,
		keepSpectrograms:   keepSpectrograms,
		readDiskUsage:      readDiskUsage,
	}
	startSnapshot := newRetentionSnapshot(baseDir, &retention)
	run := newDeletionRun("usage", quit, db, baseDir, keepSpectrograms, &startSnapshot)
	deletedCount, _, lastKnownGoodUsagePercent, stats, loopErr := processUsageDeletionLoop(files, speciesMonthCount,
		loopParams, baseDir, // Pass the struct pointer and baseDir
		run)

	// Release the clip_name references of the last, partial batch; earlier
	// batches were released at their boundaries.
	run.finish()
	stats.addRunTotals(run)

	// --- Calculate Final Usage & Return ---
	finalUsagePercent := getFinalUsagePercent(baseDir, lastKnownGoodUsagePercent, readDiskUsage)

	// Log completion with results
	duration := time.Since(startTime)

	// Always emit the per-run summary so the outcome of every file (deleted,
	// locked, min-clips-blocked, usage already satisfied, or errored) is
	// visible without enabling Debug logging. Usage before/after and the target
	// threshold drive the WARN that fires when a run cannot bring the disk back
	// under target (GitHub #4059, #3892).
	logCleanupSummary(&cleanupSummary{
		policy:           "usage",
		stats:            stats,
		duration:         duration,
		keepSpectrograms: keepSpectrograms,
		usageBefore:      initialUsagePercent,
		usageAfter:       finalUsagePercent,
		usageThreshold:   usageThreshold,
	})
	if loopErr != nil {
		GetLogger().Error("Usage-based cleanup run completed with errors",
			logger.String("policy", "usage"),
			logger.Int("files_removed", deletedCount),
			logger.Float64("disk_utilization", finalUsagePercent),
			logger.Error(loopErr),
			logger.Duration("duration", duration))
	} else {
		GetLogger().Info("Usage-based cleanup run completed",
			logger.String("policy", "usage"),
			logger.Int("files_removed", deletedCount),
			logger.Float64("disk_utilization", finalUsagePercent),
			logger.Float64("usage_threshold", usageThreshold),
			logger.Duration("duration", duration))
	}

	return CleanupResult{Err: loopErr, ClipsRemoved: deletedCount, DiskUtilization: int(finalUsagePercent), MoreWork: stats.MoreWork}
}

// usageLoopParams holds the parameters for the usage-based deletion loop.
// This struct helps organize parameters and makes function signatures cleaner.
type usageLoopParams struct {
	diskInfo           DiskSpaceInfo // Last disk reading; the loop lowers UsedBytes by the size of each deleted clip
	usageThreshold     float64       // Target usage percentage (cleanup stops when below this)
	minClipsPerSpecies int           // Minimum number of clips to preserve per species per directory
	refreshInterval    int           // How often to refresh actual disk usage (every N deletions)
	keepSpectrograms   bool          // Whether to keep spectrograms when deleting audio files
	rechecked          bool          // Whether recheckEstimate ran (see adoptReading)

	// readDiskUsage takes a real disk reading. It is a field so tests can fake it.
	readDiskUsage func(path string) (DiskSpaceInfo, error)
}

// decrementSpeciesMonthCount lowers the remaining-clip count of the file's species
// in the file's directory (typically month-based) by one, never below zero.
func decrementSpeciesMonthCount(file *FileInfo, speciesMonthCount map[string]map[string]int) {
	subDir := filepath.Dir(file.Path)
	speciesMonthCount[file.Species][subDir]--
	if speciesMonthCount[file.Species][subDir] < 0 {
		speciesMonthCount[file.Species][subDir] = 0
	}
}

// subtractFromEstimate lowers the used bytes estimate by the size of a clip that is gone.
func (p *usageLoopParams) subtractFromEstimate(file *FileInfo) {
	fileSize := uint64(file.Size) // #nosec G115 -- file size conversion safe
	p.diskInfo.UsedBytes -= min(fileSize, p.diskInfo.UsedBytes)
}

// adoptReading replaces the estimate with a real disk reading and reports whether it did.
// After recheckEstimate it takes only a reading below the threshold, which ends the run: on
// a filesystem whose available space never grows, the others would keep the run going until
// no clip is left.
func (p *usageLoopParams) adoptReading(info DiskSpaceInfo) bool {
	updateDiskUsageMetrics(info)
	if p.rechecked && info.usagePercent() >= p.usageThreshold {
		return false
	}
	p.diskInfo = info
	return true
}

// updateUsageAfterVanishedFile updates params.diskInfo after a scanned file turned
// out to be already gone. Its space is already free, but whether the current
// estimate still counts it depends on when the last disk reading was taken, so it
// takes a fresh reading: keeping the old estimate would let the run over-delete,
// and subtracting the size could count the file twice and stop the run early. When
// the reading fails, or adoptReading does not take it, it subtracts the size, which
// errs on the side of keeping clips.
func updateUsageAfterVanishedFile(file *FileInfo, baseDir string, params *usageLoopParams) {
	info, err := params.readDiskUsage(baseDir)
	if err != nil {
		GetLogger().Debug("Failed to read disk usage after a vanished clip, subtracting its size",
			logger.String("policy", "usage"),
			logger.Error(err))
	} else if params.adoptReading(info) {
		return
	}
	params.subtractFromEstimate(file)
}

// recheckEstimate corrects the estimate in params.diskInfo with a fresh disk reading before
// the loop stops on it. Freed space does not always become available: while root has used
// part of the reserve, freed blocks refill the reserve first. The estimate does not know
// that, but the total of a reading, used plus available space, shrinks with it.
//
// The used bytes of the reading count only when they are below the estimate. A higher value
// can mean that the filesystem does not show the freed space yet, or that a snapshot holds
// it, and trusting it would delete clips that need not go. When the reading fails the
// estimate stands.
func recheckEstimate(baseDir string, params *usageLoopParams) {
	params.rechecked = true
	info, err := params.readDiskUsage(baseDir)
	if err != nil {
		GetLogger().Warn("Failed to check disk usage before ending cleanup, using the estimated usage",
			logger.String("policy", "usage"),
			logger.Error(err))
		return
	}
	updateDiskUsageMetrics(info)
	params.diskInfo = DiskSpaceInfo{
		TotalBytes: info.TotalBytes,
		UsedBytes:  min(info.UsedBytes, params.diskInfo.UsedBytes),
	}
}

// processUsageDeletionLoop contains the core logic for iterating through files and deleting based on usage.
// It continues until one of these conditions is met (stats.StopReason names it):
//  1. Disk usage falls below the threshold (stopBelowThreshold)
//  2. All files have been processed (stopExhausted)
//  3. The run's time budget is spent (stopTimeBudget)
//  4. The retention settings changed (stopSettingsChanged)
//  5. The locked clip list could not be refreshed (stopLockRefreshFailed)
//  6. A quit signal is received (stopQuit)
//  7. Too many deletion errors occurred (stopTooManyErrors)
//
// A run that stops at 4 sets stats.MoreWork, and one that stops at 3 does when it
// deleted something and usage is still at or above the threshold.
func processUsageDeletionLoop(files []FileInfo, speciesMonthCount map[string]map[string]int,
	params *usageLoopParams, baseDir string,
	run *deletionRun) (deletedCount int, deletedNames []string, lastKnownGoodUsagePercent float64, stats cleanupStats, loopErr error) {

	deletedCount = 0
	errorCount := 0
	lastKnownGoodUsagePercent = params.diskInfo.usagePercent()

	log := GetLogger()

	if !run.begin() {
		stats.StopReason = run.stopReason
		stats.MoreWork = run.moreWork(false)
		return deletedCount, deletedNames, lastKnownGoodUsagePercent, stats, nil
	}

	for i := range files {
		select {
		case <-run.quit:
			log.Info("Usage-based cleanup loop interrupted by quit signal",
				logger.String("policy", "usage"),
				logger.Int("files_deleted", deletedCount))
			stats.StopReason = stopQuit
			return deletedCount, deletedNames, lastKnownGoodUsagePercent, stats, loopErr
		default:
		}

		// The recheck comes first: a periodic reading would replace an estimate that is already
		// below the threshold, and the run could go past its first stop more than once.
		if params.diskInfo.usagePercent() < params.usageThreshold && !params.rechecked {
			recheckEstimate(baseDir, params)
		} else {
			refreshUsageDataIfNeeded(deletedCount, baseDir, params)
		}
		currentUsagePercent := params.diskInfo.usagePercent()
		if params.diskInfo.TotalBytes > 0 {
			lastKnownGoodUsagePercent = currentUsagePercent
		}

		if shouldStopUsageCleanup(currentUsagePercent, params.usageThreshold) {
			// Files never reached by the loop because usage already fell
			// below threshold are genuinely not needed.
			stats.NotEligible += len(files) - i
			stats.StopReason = stopBelowThreshold
			return deletedCount, deletedNames, lastKnownGoodUsagePercent, stats, loopErr
		}

		if run.boundaryDue() && !run.endBatch() {
			stats.StopReason = run.stopReason
			stats.MoreWork = run.moreWork(true) // usage is still at or above the threshold here
			log.Debug("Usage-based cleanup run stopped at a batch boundary",
				logger.String("policy", "usage"),
				logger.String("stop_reason", stats.StopReason),
				logger.Bool("more_work", stats.MoreWork))
			return deletedCount, deletedNames, lastKnownGoodUsagePercent, stats, loopErr
		}

		file := &files[i]
		run.markLocked(file)
		stats.Scanned++
		outcome, latency, deletionErr := handleUsageDeletionIteration(file, speciesMonthCount, params.minClipsPerSpecies, params.keepSpectrograms, currentUsagePercent, params.usageThreshold, run.now, &run.renderDirs)

		if deletionErr != nil {
			stats.Errors++
			shouldStop, loopErrTmp := handleDeletionErrorInLoop(file.Path, deletionErr, &errorCount, 10, "usage")
			if shouldStop {
				stats.StopReason = stopTooManyErrors
				return deletedCount, deletedNames, lastKnownGoodUsagePercent, stats, loopErrTmp
			}
			if !run.afterDeletionAttempt(file.Path, false, latency) {
				stats.StopReason = run.stopReason
				return deletedCount, deletedNames, lastKnownGoodUsagePercent, stats, nil
			}
			continue
		}

		switch outcome {
		case usageOutcomeDeleted:
			stats.Deleted++
			stats.BytesFreed += file.Size
			decrementSpeciesMonthCount(file, speciesMonthCount)
			params.subtractFromEstimate(file)
			deletedNames = append(deletedNames, file.Path)
			deletedCount++
			if !run.afterDeletionAttempt(file.Path, true, latency) {
				stats.StopReason = run.stopReason
				return deletedCount, deletedNames, lastKnownGoodUsagePercent, stats, nil
			}
		case usageOutcomeAlreadyGone:
			// Removed elsewhere since the scan. Nothing was written, so no
			// pacing wait.
			stats.AlreadyGone++
			decrementSpeciesMonthCount(file, speciesMonthCount)
			updateUsageAfterVanishedFile(file, baseDir, params)
		case usageOutcomeLocked:
			stats.LockedSkipped++
		case usageOutcomeMinClips:
			stats.MinClipsBlocked++
		}

		runtime.Gosched()
	}
	stats.StopReason = stopExhausted
	return deletedCount, deletedNames, lastKnownGoodUsagePercent, stats, loopErr
}

// getFinalUsagePercent calculates the final disk usage percentage, falling back if necessary.
// This provides an accurate final measurement after cleanup has completed.
func getFinalUsagePercent(baseDir string, lastKnownGoodUsagePercent float64, readDiskUsage func(path string) (DiskSpaceInfo, error)) float64 {
	log := GetLogger()

	finalDiskInfo, finalDiskErr := readDiskUsage(baseDir)
	if finalDiskErr != nil {
		log.Warn("Failed to get final accurate disk usage after cleanup, using last known value",
			logger.String("policy", "usage"),
			logger.Error(finalDiskErr),
			logger.Int("last_known_usage", int(lastKnownGoodUsagePercent)))
		return lastKnownGoodUsagePercent // Use fallback
	}

	if finalDiskInfo.TotalBytes > 0 {
		finalUsagePercent := finalDiskInfo.usagePercent()
		log.Debug("Final accurate disk usage calculated",
			logger.String("policy", "usage"),
			logger.Int("final_usage", int(finalUsagePercent)))
		return finalUsagePercent
	}

	// Fallback if total bytes is 0 (should be rare)
	log.Warn("Final disk info reported zero total bytes, using last known value",
		logger.String("policy", "usage"),
		logger.Int("last_known_usage", int(lastKnownGoodUsagePercent)))
	return lastKnownGoodUsagePercent
}

// checkInitialUsage performs the initial disk usage check and determines if cleanup should proceed.
// Usage-based cleanup only starts if current usage is at or above the threshold.
// readDiskUsage takes the disk reading.
// Returns:
// - initialUsagePercent: current disk usage percentage
// - diskInfo: detailed disk space information
// - proceed: whether cleanup should proceed based on usage
// - err: any error encountered getting disk info
func checkInitialUsage(baseDir string, usageThreshold float64, readDiskUsage func(path string) (DiskSpaceInfo, error)) (initialUsagePercent float64, diskInfo DiskSpaceInfo, proceed bool, err error) {
	diskInfo, err = readDiskUsage(baseDir)
	if err != nil {
		return 0, DiskSpaceInfo{}, false, fmt.Errorf("failed to get initial disk usage: %w", err)
	}

	initialUsagePercent = diskInfo.usagePercent()

	// Update disk usage metrics
	updateDiskUsageMetrics(diskInfo)

	if initialUsagePercent < usageThreshold {
		GetLogger().Debug("Initial disk usage below threshold, no cleanup needed",
			logger.String("policy", "usage"),
			logger.Int("initial_usage", int(initialUsagePercent)),
			logger.Float64("threshold", usageThreshold))
		return initialUsagePercent, diskInfo, false, nil // No error, just don't proceed
	}

	// Usage is above threshold, proceed with cleanup
	return initialUsagePercent, diskInfo, true, nil
}

// handleUsageDeletionIteration processes a single file for potential deletion based on usage policy rules.
// It returns the outcome classification (usageOutcomeDeleted means the file was deleted; see the
// usageOutcome* constants for cleanupStats tallying), how long the deletion took (zero when no
// deletion was attempted), and any critical error encountered during deletion.
func handleUsageDeletionIteration(file *FileInfo, speciesMonthCount map[string]map[string]int, minClipsPerSpecies int, keepSpectrograms bool, currentUsagePercent, usageThreshold float64, now func() time.Time, dirs *renderDirCache) (outcome string, latency time.Duration, deletionErr error) {
	// Check if locked
	if checkLocked(file) {
		return usageOutcomeLocked, 0, nil
	}

	// Check minimum clips constraint (per species per month dir)
	// This differs from age-based policy by preserving diversity within each time period (directory)
	subDir := filepath.Dir(file.Path)
	if !checkMinClips(file, subDir, speciesMonthCount, minClipsPerSpecies, "usage") {
		return usageOutcomeMinClips, 0, nil
	}

	// Reason for deletion (used in logging)
	reason := fmt.Sprintf("usage %.1f%% >= threshold %.1f%%", currentUsagePercent, usageThreshold)

	// Call the common deletion function
	start := now()
	delErr := deleteFileAndOptionalSpectrogram(file, reason, keepSpectrograms, "usage", dirs)
	latency = now().Sub(start)
	if errors.Is(delErr, errFileAlreadyGone) {
		return usageOutcomeAlreadyGone, latency, nil
	}
	if delErr != nil {
		// Return the error to be handled by the main loop (e.g., increment error count)
		return "", latency, delErr
	}

	// Deletion successful
	return usageOutcomeDeleted, latency, nil
}

// sortFilesForUsage sorts files specifically for the usage-based policy.
// It uses the pre-built species count map.
// Sorting priorities:
// 1. Oldest files first (to preserve recent recordings)
// 2. Species with most occurrences in each subdirectory (to maintain diversity)
// 3. Lower confidence recordings first (to keep higher quality recordings)
func sortFilesForUsage(files []FileInfo, speciesMonthCount map[string]map[string]int) {
	GetLogger().Debug("Sorting files by usage cleanup priority",
		logger.String("policy", "usage"),
		logger.Int("file_count", len(files)))

	sort.SliceStable(files, func(i, j int) bool {
		// Priority 1: Oldest files first
		if !files[i].Timestamp.Equal(files[j].Timestamp) { // Use !Equal for clarity
			return files[i].Timestamp.Before(files[j].Timestamp)
		}

		// Priority 2: Species with the most occurrences in the subdirectory
		// This helps maintain species diversity by keeping the last few recordings of each species
		subDirI := filepath.Dir(files[i].Path)
		subDirJ := filepath.Dir(files[j].Path)
		countI := 0
		if speciesMapI, okI := speciesMonthCount[files[i].Species]; okI {
			if sCountI, okSubDirI := speciesMapI[subDirI]; okSubDirI {
				countI = sCountI
			}
		}
		countJ := 0
		if speciesMapJ, okJ := speciesMonthCount[files[j].Species]; okJ {
			if sCountJ, okSubDirJ := speciesMapJ[subDirJ]; okSubDirJ {
				countJ = sCountJ
			}
		}

		if countI != countJ {
			return countI > countJ // Higher count means higher priority for deletion (if older)
		}

		// Priority 3: Lower Confidence level first (change from original)
		// Rationale: Keep higher confidence clips if timestamps and counts are equal.
		if files[i].Confidence != files[j].Confidence {
			return files[i].Confidence < files[j].Confidence // Delete lower confidence first
		}

		// Default to oldest timestamp (already handled in priority 1)
		return false // Keep original order if all else is equal
	})

	GetLogger().Debug("Files sorted for usage cleanup",
		logger.String("policy", "usage"))
}

// refreshUsageDataIfNeeded replaces the estimate in params.diskInfo with a real disk reading
// every params.refreshInterval deletions, which limits the I/O impact (see also adoptReading).
func refreshUsageDataIfNeeded(deletedCount int, baseDir string, params *usageLoopParams) {
	if deletedCount == 0 || deletedCount%params.refreshInterval != 0 {
		return
	}
	log := GetLogger()
	info, err := params.readDiskUsage(baseDir)
	if err != nil {
		log.Warn("Failed to refresh disk usage during cleanup, continuing with estimated usage",
			logger.String("policy", "usage"),
			logger.Error(err))
		return
	}
	log.Debug("Refreshed disk usage",
		logger.String("policy", "usage"),
		logger.Uint64("total_bytes", info.TotalBytes),
		logger.Uint64("used_bytes", info.UsedBytes))
	params.adoptReading(info)
}

// shouldStopUsageCleanup reports whether the cleanup loop should stop because
// disk usage is already below the threshold.
func shouldStopUsageCleanup(currentUsagePercent, usageThreshold float64) bool {
	if currentUsagePercent < usageThreshold {
		GetLogger().Debug("Disk usage now below threshold, stopping cleanup",
			logger.String("policy", "usage"),
			logger.Int("current_usage", int(currentUsagePercent)),
			logger.Float64("threshold", usageThreshold))
		return true
	}
	return false
}
