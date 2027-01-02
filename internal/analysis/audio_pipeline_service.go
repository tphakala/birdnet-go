package analysis

import (
	"context"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tphakala/birdnet-go/internal/alerting"
	"github.com/tphakala/birdnet-go/internal/audiocore"
	"github.com/tphakala/birdnet-go/internal/audiocore/buffer"
	"github.com/tphakala/birdnet-go/internal/audiocore/engine"
	"github.com/tphakala/birdnet-go/internal/audiocore/equalizer"
	"github.com/tphakala/birdnet-go/internal/audiocore/ffmpeg"
	"github.com/tphakala/birdnet-go/internal/audiocore/schedule"
	"github.com/tphakala/birdnet-go/internal/audiocore/soundlevel"
	"github.com/tphakala/birdnet-go/internal/classifier"
	"github.com/tphakala/birdnet-go/internal/conf"
	"github.com/tphakala/birdnet-go/internal/datastore"
	"github.com/tphakala/birdnet-go/internal/diskmanager"
	"github.com/tphakala/birdnet-go/internal/errors"
	"github.com/tphakala/birdnet-go/internal/logger"
	"github.com/tphakala/birdnet-go/internal/notification"
	"github.com/tphakala/birdnet-go/internal/observability"
	"github.com/tphakala/birdnet-go/internal/privacy"
	"github.com/tphakala/birdnet-go/internal/weather"
)

// audioPipelineServiceName is the service name used for logging and diagnostics.
const audioPipelineServiceName = "audio-pipeline"

// hlsCleanupTimeout is the maximum time allowed for HLS file cleanup during shutdown.
const hlsCleanupTimeout = 2 * time.Second

// policyNone is the sentinel value indicating no retention/provider policy is configured.
const policyNone = "none"

// Stream-manager display labels for the RTSP monitoring startup log. They name
// whichever manager the BIRDNET_STREAM_INGEST gate selected.
const (
	streamManagerFFmpeg = "FFmpeg manager"
	streamManagerNative = "native stream manager"
)

// AudioPipelineService manages the audio capture pipeline, buffer management,
// and control monitor as an app.Service. It coordinates HLS cleanup, audio source
// initialization, sound level monitoring, quiet hours scheduling, clip cleanup,
// weather polling, and the restart loop for audio capture.
type AudioPipelineService struct {
	settings   *conf.Settings
	bnAnalyzer *BirdNETAnalyzer
	dbService  *DatabaseService
	apiService *APIServerService
	engine     *engine.AudioEngine

	// haEntityForgetter overrides the Home Assistant entity cleanup target in
	// tests; production resolves the processor lazily (see haForgetter).
	haEntityForgetter haEntityForgetter

	watchdog            *audiocore.LivenessWatchdog
	bufferMgr           *BufferManager
	ctrlMonitor         *ControlMonitor
	quietHoursScheduler *schedule.QuietHoursScheduler
	soundLevelChan      chan soundlevel.SoundLevelData
	restartChan         chan struct{}
	done                chan struct{}
	doneOnce            sync.Once
	wg                  sync.WaitGroup

	// sourcesMu serializes operations that mutate the set of active audio
	// sources: restartAudioCapture (restart loop goroutine), RestartSource
	// (watchdog goroutine), and reconfigureChangedSources (control monitor
	// goroutine). Without this, concurrent execution can cause duplicate
	// source initialization and conflicting router states.
	sourcesMu sync.Mutex

	// audioLevelStats aggregates audio level measurements for periodic logging.
	audioLevelStats *AudioLevelStats

	// soundLevelMu guards soundLevelConsumers. It is held only while mutating
	// the map; router and engine calls happen outside the critical section so
	// that Router.RemoveRoute (which itself takes a write lock and waits for
	// the drainer to stop) cannot deadlock against a concurrent reconfigure.
	soundLevelMu sync.Mutex
	// soundLevelConsumers maps sourceID to the soundlevel consumer ID currently
	// registered on the router. A missing entry means no soundlevel route is
	// active for that source. Populated by registerSoundLevelConsumers, drained
	// by removeAllSoundLevelConsumers.
	soundLevelConsumers map[string]string

	// cadenceNotice is the bell notice for a first cadence plan that is capped
	// or overloaded (see publishCadencePlan).
	cadenceNotice cadenceNotice

	// routeFailedLastPass records source IDs whose buffer route failed to come up on
	// the previous reconfigure pass. It implements the "survives a reconfigure"
	// suppression for #4208 (see routeReportDecision): a transient AddRoute failure
	// during a reconfigure is not reported as "not analyzing" on its first
	// occurrence, only if the route is still down on the next reconfigure pass. An
	// entry is dropped when a source's route recovers and the whole map is cleared
	// when all sources are torn down (removeAllSources). Every access is either on the
	// startup pass (single-threaded) or under sourcesMu: the writes in
	// reportSourceRegistration and the reads/deletes in retryPersistentRouteFailures,
	// RestartSource and the reconfigure removal loop all hold it, so it needs no lock of
	// its own.
	routeFailedLastPass map[string]bool
}

// NewAudioPipelineService creates a new AudioPipelineService with the given dependencies.
// The service is not started; call Start() to initialize the audio pipeline.
func NewAudioPipelineService(settings *conf.Settings, bnAnalyzer *BirdNETAnalyzer, dbService *DatabaseService, apiService *APIServerService, audioEngine *engine.AudioEngine) *AudioPipelineService {
	return &AudioPipelineService{
		settings:   settings,
		bnAnalyzer: bnAnalyzer,
		dbService:  dbService,
		apiService: apiService,
		engine:     audioEngine,
	}
}

// Name returns a human-readable identifier for logging and diagnostics.
func (p *AudioPipelineService) Name() string {
	return audioPipelineServiceName
}

// buildLivenessConfig creates a LivenessConfig from user settings, falling back
// to production defaults for any zero-valued field.
func buildLivenessConfig(ws conf.WatchdogSettings) audiocore.LivenessConfig {
	cfg := audiocore.DefaultLivenessConfig()
	if ws.CheckInterval > 0 {
		cfg.CheckInterval = time.Duration(ws.CheckInterval) * time.Second
	}
	if ws.SilenceThreshold > 0 {
		cfg.SilenceThreshold = time.Duration(ws.SilenceThreshold) * time.Second
	}
	if ws.MaxRetries > 0 {
		cfg.MaxRetries = ws.MaxRetries
	}
	if ws.RetryBackoff > 0 {
		cfg.RetryBackoff = time.Duration(ws.RetryBackoff) * time.Second
	}
	if ws.Cooldown > 0 {
		cfg.CooldownAfterRecov = time.Duration(ws.Cooldown) * time.Second
	}
	if ws.EscalationTimeout > 0 {
		cfg.EscalationTimeout = time.Duration(ws.EscalationTimeout) * time.Second
	}
	return cfg
}

// Watchdog returns the audio liveness watchdog, or nil if not started.
func (p *AudioPipelineService) Watchdog() *audiocore.LivenessWatchdog {
	return p.watchdog
}

// Start initializes and starts the audio capture pipeline, buffer management,
// and all supporting subsystems (sound level, quiet hours, clip cleanup, weather,
// control monitor, and the restart loop).
//
//nolint:gocognit // Orchestration function that coordinates multiple subsystems during startup.
func (p *AudioPipelineService) Start(_ context.Context) error {
	// If Start fails after creating resources, clean up to prevent leaks.
	// The App framework only calls Stop() on services that started successfully,
	// so the failing service must clean up after itself.
	startSucceeded := false
	defer func() {
		if !startSucceeded {
			// Best-effort cleanup. Stop is safe on a partially initialized service.
			_ = p.Stop(context.Background())
		}
	}()

	// Fail fast: verify dependencies are initialized by upstream services.
	if p.dbService == nil || p.dbService.DataStore() == nil {
		return errors.Newf("audio-pipeline requires an initialized datastore; database service must be started first").
			Component("analysis.audio_pipeline").
			Category(errors.CategorySystem).
			Context("operation", "start_precondition_check").
			Build()
	}
	if p.bnAnalyzer == nil || p.bnAnalyzer.BirdNET() == nil {
		return errors.Newf("audio-pipeline requires an initialized birdnet model; birdnet-analyzer service must be started first").
			Component("analysis.audio_pipeline").
			Category(errors.CategorySystem).
			Context("operation", "start_precondition_check").
			Build()
	}
	if p.apiService == nil || p.apiService.Processor() == nil {
		return errors.Newf("audio-pipeline requires an initialized processor; api-server service must be started first").
			Component("analysis.audio_pipeline").
			Category(errors.CategorySystem).
			Context("operation", "start_precondition_check").
			Build()
	}

	settings := p.settings
	bn := p.bnAnalyzer.BirdNET()
	dataStore := p.dbService.DataStore()
	metrics := p.apiService.Metrics()

	// Register all loaded models in the ai_models database table so they
	// appear even before any detections are saved.
	log := GetLogger()
	modelInfos := bn.ModelInfos()
	for i := range modelInfos {
		detInfo := modelInfos[i].ToDetectionModelInfo()
		if err := dataStore.EnsureModelRegistered(detInfo); err != nil {
			log.Warn("failed to register model in database",
				logger.String("model_id", modelInfos[i].ID),
				logger.String("detection_name", detInfo.Name),
				logger.Error(err),
				logger.String("operation", "startup_model_registration"))
		} else {
			log.Info("registered model in database",
				logger.String("model_id", modelInfos[i].ID),
				logger.String("detection_name", detInfo.Name),
				logger.String("detection_version", detInfo.Version),
				logger.String("operation", "startup_model_registration"))
		}
	}

	// Clean up any leftover HLS streaming files from previous runs.
	if err := cleanupHLSStreamingFiles(); err != nil {
		logHLSCleanup(err)
	} else {
		logHLSCleanup(nil)
	}

	// Initialize channels.
	p.soundLevelChan = make(chan soundlevel.SoundLevelData, 100)
	p.restartChan = make(chan struct{}, 10)
	p.done = make(chan struct{})

	// NOTE: Previously called birdnet.ResizeQueue(5) here, but this caused a race
	// condition: the detection processor goroutine (started by APIServerService)
	// ranges over birdnet.ResultsQueue, and ResizeQueue closes the old channel
	// and creates a new one. The processor's range loop exits on the closed
	// channel, killing the detection pipeline. The default queue size of 100 is
	// fine; shrinking to 5 added unnecessary backpressure with no benefit.

	// Initialize the buffer manager using the engine's buffer manager.
	quitChan := p.done // buffer manager uses this to know when to stop
	p.bufferMgr = MustNewBufferManager(bn, p.engine.BufferManager(), quitChan, &p.wg)

	// Inject the buffer manager and registry into the processor, then start
	// its background goroutines. This order is critical: BufferMgr and Registry
	// must be set BEFORE Start() so detections can access capture buffers.
	proc := p.apiService.Processor()
	proc.BufferMgr = p.engine.BufferManager()
	proc.SetRegistry(p.engine.Registry())
	proc.Start()

	// Start periodic audio level stats logger.
	p.audioLevelStats = NewAudioLevelStats()
	p.audioLevelStats.Start()

	// Add audio sources, register consumers, and start buffer monitors.
	apiAudioLevelChan := p.apiService.AudioLevelChan()
	sourceIDs := p.setupAudioSources(apiAudioLevelChan, operationStart, nil)

	if len(sourceIDs) == 0 {
		audiocore.GetLogger().Warn("starting without active audio sources",
			logger.Int("rtsp_streams", len(settings.Realtime.RTSP.Streams)),
			logger.Int("audio_sources", len(settings.Realtime.Audio.Sources)),
			logger.String("operation", "startup_audio_check"))
	}

	// Register watchdog reset callback so analysis monitors are recreated
	// when the watchdog force-resets a stuck stream.
	p.engine.StreamManager().SetOnStreamReset(func(newSourceID string) {
		if err := p.bufferMgr.AddMonitor(newSourceID); err != nil {
			audiocore.GetLogger().Warn("failed to add monitor after watchdog stream reset",
				logger.String("source_id", newSourceID),
				logger.Error(err),
				logger.String("operation", "watchdog_add_monitor"))
		} else {
			audiocore.GetLogger().Info("started analysis monitor after watchdog stream reset",
				logger.String("source_id", newSourceID),
				logger.String("operation", "watchdog_add_monitor"))
		}
	})

	// Initialize quiet hours scheduler for stream and sound card management.
	// Uses audiocore/schedule: scheduler is independent of the audio capture pipeline.
	p.quietHoursScheduler = schedule.NewQuietHoursScheduler(schedule.QuietHoursConfig{
		SunCalc:     p.apiService.SunCalc(),
		ControlChan: p.apiService.ControlChan(),
	})
	p.engine.SetScheduler(p.quietHoursScheduler)
	p.quietHoursScheduler.Start()

	// Start audio liveness watchdog for detecting silent capture deaths.
	// Coalesce transient silence/recovery notifications so a source that
	// repeatedly drops and self-recovers (e.g. a flaky RTSP camera) does not spam
	// one high-priority notification per cycle. Critical escalated/failed states
	// bypass coalescing. This affects only notifications; source restart and
	// recovery are unchanged.
	livenessNotif := newLivenessNotifier(func(priority notification.Priority, title, body string) {
		// Resolve the notification service at send time rather than capturing it
		// once at Start, matching the error-hook pattern, so notifications are not
		// permanently dropped if the service initializes after the pipeline starts.
		notifSvc := notification.GetService()
		if notifSvc == nil {
			return
		}
		if _, err := notifSvc.CreateWithComponent(
			notification.TypeSystem, priority,
			title, body, livenessComponent,
		); err != nil {
			audiocore.GetLogger().Warn("failed to send liveness notification",
				logger.Error(err),
				logger.String("operation", "liveness_notify"),
				logger.String("title", title))
		}
	}, p.livenessSourceName)
	watchdogCallbacks := audiocore.LivenessCallbacks{
		RestartSource: p.RestartSource,
		Escalate: func(_ string) {
			trySignalCaptureRestart(p.restartChan)
		},
		Notify: func(sourceID string, state audiocore.LivenessState, msg string) {
			livenessNotif.notify(sourceID, state, msg)
		},
		IsQuietHours: func(sourceID string) bool {
			if p.quietHoursScheduler == nil {
				return false
			}
			src, ok := p.engine.Registry().Get(sourceID)
			if ok && src.Type == audiocore.SourceTypeAudioCard {
				return p.quietHoursScheduler.IsSoundCardSuppressed()
			}
			return p.quietHoursScheduler.IsStreamSuppressed(sourceID)
		},
		// RecoveryState lets the watchdog defer a restart to the native stream
		// supervisor while it reconnects in place; see streamRecoveryState.
		RecoveryState: func(sourceID string) (audiocore.RecoveryState, time.Time) {
			return streamRecoveryState(p.engine.StreamManager(), sourceID)
		},
	}
	p.watchdog = audiocore.NewLivenessWatchdog(
		buildLivenessConfig(settings.Realtime.Audio.Watchdog),
		p.engine.Router(),
		watchdogCallbacks,
	)
	p.watchdog.Start()

	// Expose the watchdog and source restarter to the API controller.
	if ctrl := p.apiService.APIController(); ctrl != nil {
		ctrl.SetAudioWatchdog(p.watchdog)
		ctrl.SetSourceRestarter(p.RestartSource)
	}

	// Inject suncalc into the orchestrator for bat nighttime scheduling.
	bn.SetSunCalc(p.apiService.SunCalc())

	// Publish application started alert event.
	alerting.TryPublish(&alerting.AlertEvent{
		ObjectType: alerting.ObjectTypeApplication,
		EventName:  alerting.EventApplicationStarted,
		Properties: map[string]any{},
	})

	// RTSP health monitoring is built into whichever stream manager the
	// BIRDNET_STREAM_INGEST gate selected: the native stream manager when
	// native ingest is enabled, otherwise the FFmpeg manager.
	if len(settings.Realtime.RTSP.Streams) > 0 {
		streamManagerName := streamManagerFFmpeg
		if conf.NativeStreamIngestEnabled() {
			streamManagerName = streamManagerNative
		}
		audiocore.GetLogger().Info("RTSP streams will be monitored",
			logger.Int("stream_count", len(settings.Realtime.RTSP.Streams)),
			logger.String("stream_manager", streamManagerName),
			logger.String("operation", "rtsp_monitoring_setup"))
	}

	// Start clip cleanup monitor unconditionally. It re-reads the retention
	// policy every iteration (see the policyNone check inside the loop) so
	// enabling retention via the web UI after startup takes effect without a
	// restart, matching every other hot-reloadable setting here. Gating the
	// goroutine itself on the startup-time policy would strand a config change
	// from "none" to "age"/"usage" until the process restarts.
	p.wg.Go(func() {
		clipCleanupMonitor(p.done, dataStore)
	})

	// Start clip reconcile monitor. Runs unconditionally (regardless of retention
	// policy and regardless of whether audio export is enabled) because orphaned
	// clip_name references persist across runtime toggling of export, and clearing
	// them keeps clip_name a truthful per-detection signal for the media API and UI.
	p.wg.Go(func() {
		clipReconcileMonitor(p.done, dataStore)
	})

	// Start weather polling.
	if settings.Realtime.Weather.Provider != policyNone {
		p.startWeatherPolling(metrics)
	}

	// Start control monitor for hot reloads.
	// The reconfigure callback diffs current vs desired stream configs and only
	// tears down/recreates sources that actually changed.
	reconfigureFn := func() {
		p.reconfigureChangedSources(apiAudioLevelChan)
	}
	reconfigureSoundLevelFn := p.ReconfigureSoundLevel
	reconfigureMonitoringFn := p.apiService.ReconfigureMonitoring
	apiController := p.apiService.APIController()
	p.ctrlMonitor = NewControlMonitor(&p.wg, p.apiService.ControlChan(), p.done, p.restartChan, p.bufferMgr, proc, apiAudioLevelChan, p.soundLevelChan, apiController, metrics, p.quietHoursScheduler, p.engine, reconfigureFn, reconfigureSoundLevelFn, reconfigureMonitoringFn)
	p.ctrlMonitor.replanCadenceFn = p.replanCadence
	p.ctrlMonitor.updateSourceGainsFn = func() { p.applySourceGains(apiAudioLevelChan) }
	p.ctrlMonitor.Start()

	// After an OpenVINO GPU fault under an auto selection the orchestrator rebuilds the
	// models that ran on the GPU on the CPU. The loaded set does not change, so no audio
	// reconfigure: only the cadence is re-planned (the new instances have other
	// latencies) and open UIs refresh, as after a BirdNET reload.
	if bn := p.birdNET(); bn != nil {
		bn.SetGPURecoveryCallback(func() {
			p.replanCadence()
			if apiController != nil {
				apiController.BroadcastInferenceTopologyChanged()
			}
		})
	}

	// Start restart loop goroutine.
	p.wg.Go(func() {
		for {
			select {
			case <-p.done:
				return
			case <-p.restartChan:
				// Several queued restarts (overlap change, cadence re-plan, quiet
				// hours) rebuild the same state, so run them as one. A token that
				// arrives during the restart still triggers one more.
				drainRestartSignals(p.restartChan)
				p.restartAudioCapture()
			}
		}
	})

	startSucceeded = true
	return nil
}

// Stop gracefully shuts down the audio pipeline and all owned subsystems.
// It is safe to call before Start() or multiple times.
func (p *AudioPipelineService) Stop(ctx context.Context) error {
	log := GetLogger()

	// Publish application stopped alert event.
	alerting.TryPublish(&alerting.AlertEvent{
		ObjectType: alerting.ObjectTypeApplication,
		EventName:  alerting.EventApplicationStopped,
		Properties: map[string]any{},
	})

	log.Info("initiating audio pipeline shutdown",
		logger.String("operation", "graceful_shutdown"))

	// Clear the GPU recovery callback first; it waits for a call in flight, which
	// re-plans the cadence the shutdown below tears down.
	if bn := p.birdNET(); bn != nil {
		bn.SetGPURecoveryCallback(nil)
	}

	// Stop control monitor.
	if p.ctrlMonitor != nil {
		log.Info("stopping control monitor",
			logger.String("operation", "shutdown_control_monitor"))
		p.ctrlMonitor.Stop()
		p.ctrlMonitor = nil
	}

	// Stop the cadence bell notice so its retry timer cannot fire after shutdown.
	p.cadenceNotice.stop()

	// Stop analysis buffer monitors.
	if p.bufferMgr != nil {
		log.Info("stopping analysis buffer monitors",
			logger.String("operation", "shutdown_buffer_monitors"))
		p.bufferMgr.RemoveAllMonitors()
	}

	// Clean up HLS resources.
	log.Info("cleaning up HLS resources",
		logger.String("operation", "shutdown_hls_cleanup"))
	cleanupHLSWithTimeout(ctx)

	// NOTE: FFmpeg manager shutdown is handled by engine.Stop() in serve.go.

	// Stop liveness watchdog before quiet hours scheduler so that
	// IsQuietHours callbacks do not race with scheduler teardown.
	if p.watchdog != nil {
		p.watchdog.Stop()
	}

	// Stop quiet hours scheduler.
	if p.quietHoursScheduler != nil {
		p.quietHoursScheduler.Stop()
		p.quietHoursScheduler = nil
	}

	// Stop audio level stats logger.
	if p.audioLevelStats != nil {
		p.audioLevelStats.Stop()
	}

	// Close done channel to signal restart loop and clip cleanup goroutines.
	// Protected by sync.Once to prevent panic on double-close.
	p.doneOnce.Do(func() {
		if p.done != nil {
			close(p.done)
		}
	})

	// Wait for goroutines with context deadline.
	log.Info("waiting for goroutines to finish",
		logger.String("operation", "shutdown_wait_goroutines"))
	waitStart := time.Now()
	waitDone := make(chan struct{})
	go func() {
		p.wg.Wait()
		close(waitDone)
	}()

	select {
	case <-waitDone:
		log.Info("all goroutines finished",
			logger.Duration("elapsed", time.Since(waitStart)),
			logger.String("operation", "shutdown_goroutines_done"))
	case <-ctx.Done():
		log.Warn("goroutine wait timed out",
			logger.Duration("elapsed", time.Since(waitStart)),
			logger.String("operation", "shutdown_wait_goroutines"))
	}

	return nil
}

// restartAudioCapture restarts the audio capture by removing and re-adding
// all sources via the AudioEngine.
func (p *AudioPipelineService) restartAudioCapture() {
	p.sourcesMu.Lock()
	defer p.sourcesMu.Unlock()

	audiocore.GetLogger().Info("restarting audio capture",
		logger.String("operation", "restart_audio_capture"))

	// Snapshot every running source's last known rate/channels before removal, so
	// a transient probe failure during the re-probe below does not collapse a
	// high-rate source to the 48 kHz target or downmix a channel-selected source
	// (#4350). removeAllSources empties the registry, so the rebuilt configs can
	// no longer consult it.
	fallbackSources := p.captureAllStreamFallbacks()

	// Remove all existing sources.
	p.removeAllSources(operationRestart)

	// Re-add sources, register consumers, and update buffer monitors.
	audioLevelChan := p.apiService.AudioLevelChan()
	p.setupAudioSources(audioLevelChan, operationRestart, fallbackSources)
}

// livenessSourceName resolves an audio source ID to the name shown in liveness
// notifications, so users see "Backyard feeder" rather than "rtsp_832ca5de".
// It is looked up per notification rather than cached, so a source renamed in
// settings is labelled correctly without a restart.
//
// Both the display name and the ID fallback are sanitized, because a name can
// be a pasted connection string and legacy call paths can pass a raw one, and
// either may embed credentials that must never reach a notification.
func (p *AudioPipelineService) livenessSourceName(sourceID string) string {
	if p.engine != nil {
		if registry := p.engine.Registry(); registry != nil {
			if src, ok := registry.Get(sourceID); ok && src.DisplayName != "" {
				return sanitizeLivenessLabel(src.DisplayName)
			}
		}
	}
	return sanitizeLivenessLabel(sourceID)
}

// sanitizeLivenessLabel removes the credentials from a source label before it
// is shown in a notification, and leaves every other name unchanged.
//
// privacy.RedactLabelUserinfo does the work rather than url.Parse, because the
// shapes that matter here are the ones parsing gets wrong: a password holding a
// "/" makes url.Parse read the credentials as the host, and a malformed percent
// escape makes it fail outright. It redacts whatever the scheme, where
// privacy.SanitizeStreamUrl only covers the stream protocols, and it works per
// segment, so an ordinary name such as "Feeder @ Backyard" keeps its text while
// credentials later in the label are still removed.
func sanitizeLivenessLabel(label string) string {
	return privacy.RedactLabelUserinfo(label)
}

// RestartSource tears down and reinitializes a single audio source.
// Follows the same cleanup pattern as reconfigureChangedSources: remove routes,
// clean up overrun trackers, untrack sound level, stop capture, then re-add.
// When the rebuilt config changes the analysis cadence, it also queues a full
// capture restart, which rebuilds every buffer at the new step.
func (p *AudioPipelineService) RestartSource(sourceID string) error {
	p.sourcesMu.Lock()
	defer p.sourcesMu.Unlock()

	log := audiocore.GetLogger()
	log.Info("restarting single audio source",
		logger.String("source_id", sourceID),
		logger.String("operation", operationRestartSource))

	registry := p.engine.Registry()

	// Save connection string before removal (needed to look up config).
	// ConnectionStringByID reads the private field directly from the registry,
	// unlike Get() which returns a copy with the field cleared for safety.
	connStr, ok := registry.ConnectionStringByID(sourceID)
	if !ok {
		return fmt.Errorf("restart source: source %s not found in registry", sourceID)
	}

	// Capture the running source's last known probed parameters before removal.
	// The source is removed below before buildSourceConfigsWithModels re-probes,
	// so a transient probe failure during the restart would otherwise collapse a
	// high-rate source to the 48 kHz target and silently resample it, and zero the
	// channel count so a left/right selection silently downmixes (#4350). Passing
	// the captured parameters lets the rebuilt config retain the true values.
	fallbackSources := p.captureStreamFallback(connStr)

	// 1. Clean up overrun tracker state.
	RemoveOverrunTrackers(sourceID)

	// 2. Untrack sound level consumer (engine.RemoveSource removes the route).
	p.untrackSoundLevelConsumer(sourceID)

	// Drop the route-failure memory for the old ID: RestartSource re-adds the source
	// under a fresh registry ID, so any retained "failed last pass" entry for the old
	// ID is stale and would otherwise never be pruned (#4208).
	delete(p.routeFailedLastPass, sourceID)
	// Same reasoning for the model-not-registered suppression window: the old ID's
	// entries would otherwise be orphaned once the source returns under a fresh ID
	// (symmetric with the route-failure clear above and the removal-loop clears).
	clearModelNotRegistered(sourceID)

	// 3. Remove source from engine (stops capture, removes routes, deallocates buffers, unregisters).
	if err := p.engine.RemoveSource(sourceID); err != nil {
		log.Error("failed to remove source during restart",
			logger.String("source_id", sourceID),
			logger.Error(err),
			logger.String("operation", operationRestartSource))
		return fmt.Errorf("restart source: remove failed: %w", err)
	}

	// Tear down the old source's analysis-buffer monitors. engine.RemoveSource
	// deallocated its buffers but does not touch the buffer-monitor goroutines, and
	// RestartSource re-adds the source under a fresh ID via AddMonitor rather than
	// reconciling the old one through UpdateMonitors. Since the allocation grace no
	// longer lets a monitor self-terminate promptly on a missing buffer, remove the
	// old monitors explicitly here so they do not poll out the grace before stopping.
	if monErr := p.bufferMgr.RemoveMonitor(sourceID); monErr != nil {
		log.Warn("failed to remove old source monitors during restart",
			logger.String("source_id", sourceID),
			logger.Error(monErr),
			logger.String("operation", operationRestartSource))
	}

	// 5. Rebuild source config from current settings. Pass the captured parameters
	// as a fallback: the source was removed above, so buildSourceConfigsWithModels
	// can no longer read them from the registry when the reconnect-time re-probe
	// fails.
	sourceConfigs := p.buildSourceConfigsWithModels(fallbackSources)
	var targetConfig *sourceConfigWithModels
	for i := range sourceConfigs {
		if sourceConfigs[i].config.ConnectionString == connStr {
			targetConfig = &sourceConfigs[i]
			break
		}
	}
	if targetConfig == nil {
		log.Warn("source config no longer in settings after removal",
			logger.String("source_id", sourceID),
			logger.String("operation", operationRestartSource))
		return fmt.Errorf("restart source: config for %s no longer exists in settings", sourceID)
	}

	// The rebuilt config may carry a model assignment the published cadence plan
	// has not seen. If the plan would change, a full restart is queued; the source
	// is still re-added below under the published plan, so that restart finds it
	// in the registry and keeps its probed parameters as a fallback.
	if bn := p.birdNET(); bn != nil {
		p.applyCadenceDecision(bn, sourceConfigs, loadedModelMap(bn), bn.DefaultTargets(), operationRestartSource)
	}

	// 6. Re-add source via engine, using the registry-assigned ID it returns (the
	// source may get a new ID).
	newSourceID, err := p.engine.AddSource(targetConfig.config)
	if err != nil {
		log.Error("failed to re-add source during restart",
			logger.String("source_id", sourceID),
			logger.Error(err),
			logger.String("operation", operationRestartSource))
		return fmt.Errorf("restart source: add failed: %w", err)
	}

	// 7. Re-register consumers and monitors.
	audioLevelChan := p.apiService.AudioLevelChan()
	sourceModelMap := map[string][]string{newSourceID: targetConfig.modelIDs}
	p.registerConsumersForSources([]string{newSourceID}, sourceModelMap, audioLevelChan, operationRestartSource)
	p.registerSoundLevelConsumers([]string{newSourceID}, operationRestartSource)

	// Update buffer monitors.
	if monErr := p.bufferMgr.AddMonitor(newSourceID); monErr != nil {
		log.Warn("buffer monitor update failed during source restart",
			logger.String("source_id", newSourceID),
			logger.Error(monErr),
			logger.String("operation", operationRestartSource))
	}

	// Reset dispatch timestamp so watchdog starts fresh.
	p.engine.Router().ResetDispatchTime(newSourceID)

	log.Info("single source restart complete",
		logger.String("old_source_id", sourceID),
		logger.String("new_source_id", newSourceID),
		logger.String("operation", operationRestartSource))

	return nil
}

// removeAllSources removes all audio sources from the engine.
// The operation parameter is used for log messages to distinguish callers.
func (p *AudioPipelineService) removeAllSources(operation string) {
	for _, src := range p.engine.Registry().List() {
		if err := p.engine.RemoveSource(src.ID); err != nil {
			audiocore.GetLogger().Warn("failed to remove source",
				logger.String("source_id", src.ID),
				logger.Error(err),
				logger.String("operation", operation))
		}
		// The source is going away; drop its model-not-registered suppression window so
		// a source reusing this ID later re-notifies instead of being silenced by a
		// stale entry within the 6h window.
		clearModelNotRegistered(src.ID)
	}
	// engine.RemoveSource removes router routes but has no knowledge of the
	// soundlevel tracking map. Clear the map to keep it in sync with actual
	// router state so the next registerSoundLevelConsumers call (e.g. after
	// restartAudioCapture) does not skip sources due to stale entries.
	p.untrackAllSoundLevelConsumers()
	// Drop the per-source route-failure memory: all sources are gone, so any
	// retained "failed last pass" entry is stale and would otherwise defeat the
	// first-pass grace for a source ID that later returns (#4208).
	clear(p.routeFailedLastPass)
	ResetOverrunTrackers()
}

// setupAudioSources builds source configs from current settings, adds them to
// the engine, registers buffer and audio level consumers on the router, and
// updates buffer monitors. Returns the IDs of successfully added sources.
// The audioLevelChan receives bridged audio level data for the API SSE endpoint.
// The operation parameter is used in log messages to distinguish callers.
func (p *AudioPipelineService) setupAudioSources(audioLevelChan chan audiocore.AudioLevelData, operation string, fallbackSources map[string]streamFallback) []string {
	log := audiocore.GetLogger()

	// Add audio sources via engine: this registers sources, allocates buffers,
	// and starts capture (FFmpeg streams or device capture). fallbackSources is
	// nil on initial startup (no prior rate to fall back on) and carries the
	// pre-removal snapshot on a full restart so a probe failure does not collapse
	// a high-rate source (#4350).
	sourceConfigs := p.buildSourceConfigsWithModels(fallbackSources)

	// Plan the analysis cadence from every desired source (not only the ones that
	// AddSource succeeds for) and publish it before any buffer is allocated: this
	// is a full rebuild, so every buffer is created with the published step.
	p.planAndPublishCadence(sourceConfigs, operation)

	sourceModelMap := make(map[string][]string, len(sourceConfigs))
	var sourceIDs []string
	for _, scm := range sourceConfigs {
		sid, addErr := p.engine.AddSource(scm.config)
		if addErr != nil {
			log.Error("failed to add audio source",
				logger.String("source_id", scm.config.ID),
				logger.String("source_type", string(scm.config.Type)),
				logger.String("connection", privacy.SanitizeStreamUrl(scm.config.ConnectionString)),
				logger.Error(addErr),
				logger.String("operation", operation))
			continue
		}
		sourceIDs = append(sourceIDs, sid)
		sourceModelMap[sid] = scm.modelIDs
	}

	// Register buffer, audio level, and sound level consumers for all sources.
	p.registerConsumersForSources(sourceIDs, sourceModelMap, audioLevelChan, operation)
	p.registerSoundLevelConsumers(sourceIDs, operation)

	// Reconcile buffer monitors to exactly the successfully-added sources. Call
	// UpdateMonitors unconditionally (even when sourceIDs is empty because every
	// AddSource failed) so it closes any monitors left over from before the restart
	// instead of leaving them to poll out the allocation grace, mirroring
	// reconfigureChangedSources.
	sourceMonitorConfigs := p.buildMonitorConfigs(sourceModelMap, sourceIDs)
	if monErr := p.bufferMgr.UpdateMonitors(sourceMonitorConfigs); monErr != nil {
		log.Warn("buffer monitor update completed with errors",
			logger.Error(monErr),
			logger.Int("source_count", len(sourceIDs)),
			logger.String("component", "analysis.audio_pipeline"),
			logger.String("operation", operation))
	}

	return sourceIDs
}

// registerSoundLevelConsumers creates and registers a SoundLevelConsumer on the
// AudioRouter for each source ID, bridging output to the pipeline's soundLevelChan.
//
// The function is a no-op when Realtime.Audio.SoundLevel.Enabled is false so that
// the DSP pipeline (a go-audio-dsp octave meter with up to 30 band filters per
// source) is not allocated or exercised when sound level monitoring is off. It
// is also idempotent: sources that already have a tracked consumer are skipped,
// so the caller may include previously registered source IDs.
func (p *AudioPipelineService) registerSoundLevelConsumers(sourceIDs []string, operation string) {
	log := audiocore.GetLogger()
	settings := conf.Setting()
	if !settings.Realtime.Audio.SoundLevel.Enabled {
		return
	}
	slInterval := settings.Realtime.Audio.SoundLevel.Interval
	if slInterval <= 0 {
		slInterval = conf.DefaultSoundLevelInterval
	}
	for _, sid := range sourceIDs {
		// Skip sources that already have a registered soundlevel consumer so
		// the function is safe to call with overlapping source ID sets across
		// startup, reconfigure_diff and hot-reload enable paths.
		p.soundLevelMu.Lock()
		_, already := p.soundLevelConsumers[sid]
		p.soundLevelMu.Unlock()
		if already {
			continue
		}

		// Look up per-source gain from the registry.
		gainDB, _ := p.engine.Registry().GetGain(sid)

		// Resolve per-source/per-stream EQ filter chain using the registry's
		// DisplayName, which matches the config Name for both audio sources and streams.
		src, _ := p.engine.Registry().Get(sid)
		sourceName := sid
		if src != nil {
			sourceName = src.DisplayName
		}

		// Use per-source sample rate when available; fall back to global constant.
		sourceSampleRate := src.EffectiveSampleRate()

		eqChain := equalizer.ResolveAndBuildFilterChain(settings, sourceName, sourceSampleRate)

		slProc, slErr := soundlevel.NewProcessor(sid, sourceName, sourceSampleRate, slInterval)
		if slErr != nil {
			log.Warn("failed to create sound level processor",
				logger.String("source_id", sid),
				logger.Error(slErr),
				logger.String("operation", operation))
			continue
		}
		consumerID := "soundlevel_" + sid
		slc, slOutCh, slcErr := NewSoundLevelConsumer(consumerID, slProc, sourceSampleRate, conf.BitDepth, 1)
		if slcErr != nil {
			log.Warn("failed to create sound level consumer",
				logger.String("source_id", sid),
				logger.Error(slcErr),
				logger.String("operation", operation))
			continue
		}
		if routeErr := p.engine.Router().AddRoute(sid, slc, sourceSampleRate, gainDB, eqChain); routeErr != nil {
			log.Warn("failed to add sound level route",
				logger.String("source_id", sid),
				logger.Error(routeErr),
				logger.String("operation", operation))
			continue
		}
		// Re-check SoundLevel.Enabled while holding the mutex to close a
		// narrow window: a concurrent ReconfigureSoundLevel disable path
		// could have drained the map between AddRoute above and this
		// insert. Without the re-check the route would become orphaned
		// because removeAllSoundLevelConsumers already ran before we
		// inserted our entry. If the flag flipped to false, we remove the
		// route immediately and do not track it.
		p.soundLevelMu.Lock()
		if !conf.Setting().Realtime.Audio.SoundLevel.Enabled {
			p.soundLevelMu.Unlock()
			p.engine.Router().RemoveRoute(sid, consumerID)
			log.Debug("sound level disabled mid-register, dropped route",
				logger.String("source_id", sid),
				logger.String("consumer_id", consumerID),
				logger.String("operation", operation))
			continue
		}
		if _, raced := p.soundLevelConsumers[sid]; raced {
			p.soundLevelMu.Unlock()
			// Deliberately do NOT RemoveRoute here, unlike the disable branch
			// above. consumerID is deterministic ("soundlevel_"+sid) and
			// Router.AddRoute rejects a duplicate consumer ID on a source, so at
			// most one sound-level route can exist per source at a time. The only
			// way to reach this branch is if THIS goroutine's freshly added route
			// was already torn down externally (e.g. engine.RemoveSource ->
			// Router.RemoveAllRoutes during a stream disconnect) before we could
			// track it, which let a concurrent registration add and track a new
			// route under the same consumerID. Calling RemoveRoute(sid,
			// consumerID) now would delete that OTHER registration's live,
			// tracked route, leaving soundLevelConsumers[sid] pointing at a route
			// that no longer exists and silently stopping sound-level processing
			// for the source until the next hot-reload. So the route this branch
			// "skips" is never actually orphaned. A static review once flagged a
			// leak here; it is a false positive under these semantics.
			log.Debug("sound level consumer already registered concurrently, skipping",
				logger.String("source_id", sid),
				logger.String("consumer_id", consumerID),
				logger.String("operation", operation))
			continue
		}
		if p.soundLevelConsumers == nil {
			p.soundLevelConsumers = make(map[string]string)
		}
		p.soundLevelConsumers[sid] = consumerID
		p.soundLevelMu.Unlock()
		// Bridge sound level data to the pipeline's sound level channel.
		p.wg.Go(func() {
			for {
				select {
				case data, ok := <-slOutCh:
					if !ok {
						return
					}
					// Follow a rename made since registration, which does not
					// rebuild the consumer.
					data.Name = p.currentSourceName(sid)
					select {
					case p.soundLevelChan <- data:
					default:
					}
				case <-p.done:
					return
				}
			}
		})
		log.Debug("registered sound level consumer",
			logger.String("source_id", sid),
			logger.Int("interval_seconds", slInterval),
			logger.String("operation", operation))
	}
}

// currentSourceName returns the display name the registry holds for sourceID
// now, or the ID when the source is gone or its display name is empty. The
// publishers reject an empty name.
func (p *AudioPipelineService) currentSourceName(sourceID string) string {
	if src, ok := p.engine.Registry().Get(sourceID); ok && src.DisplayName != "" {
		return src.DisplayName
	}
	return sourceID
}

// ReconfigureSoundLevel reconciles the sound level pipeline with the current
// Realtime.Audio.SoundLevel settings. When enabled, it rebuilds the pipeline
// for every active source so that changes to settings baked into the
// processor (e.g. Interval) take effect; when disabled, it tears down all
// tracked consumers by removing their router routes (which closes the
// consumer and stops its drainer goroutine).
//
// This is the entry point for hot-reload. ControlMonitor.handleReconfigureSoundLevel
// invokes it before restarting the downstream publisher so that the DSP
// pipeline is either fully constructed (enable) or fully torn down (disable)
// by the time the publisher side (SoundLevelManager) reconfigures.
func (p *AudioPipelineService) ReconfigureSoundLevel() {
	settings := conf.Setting()
	if settings.Realtime.Audio.SoundLevel.Enabled {
		// Enable path: rebuild by tearing down any existing consumers first
		// so settings such as Interval (captured at Processor construction
		// time) propagate on hot-reload. registerSoundLevelConsumers is
		// idempotent but does not recreate existing processors, so the
		// teardown is required to apply interval changes.
		p.removeAllSoundLevelConsumers("hot_reload_rebuild")
		registry := p.engine.Registry()
		active := registry.List()
		sourceIDs := make([]string, 0, len(active))
		for i := range active {
			sourceIDs = append(sourceIDs, active[i].ID)
		}
		if len(sourceIDs) > 0 {
			p.registerSoundLevelConsumers(sourceIDs, "hot_reload_enable")
		}
		return
	}
	// Disable path: remove every tracked consumer. The router closes the
	// consumer, which closes its output channel and unblocks the bridge
	// goroutine registered in registerSoundLevelConsumers.
	p.removeAllSoundLevelConsumers("hot_reload_disable")
}

// untrackSoundLevelConsumer removes the tracking entry for sid without
// calling Router.RemoveRoute. Callers use this when they have already removed
// the router route via engine.RemoveSource or Router.RemoveAllRoutes so the
// tracking map stays in sync with actual router state.
func (p *AudioPipelineService) untrackSoundLevelConsumer(sid string) {
	p.soundLevelMu.Lock()
	delete(p.soundLevelConsumers, sid)
	p.soundLevelMu.Unlock()
}

// untrackAllSoundLevelConsumers clears the tracking map without calling
// Router.RemoveRoute. Callers use this when they have already removed every
// source (and therefore every route) from the engine, so that a subsequent
// registerSoundLevelConsumers call does not skip sources due to stale
// entries.
func (p *AudioPipelineService) untrackAllSoundLevelConsumers() {
	p.soundLevelMu.Lock()
	p.soundLevelConsumers = nil
	p.soundLevelMu.Unlock()
}

// removeAllSoundLevelConsumers removes every tracked soundlevel route from the
// router. Safe to call when no routes are tracked. The operation label is
// included in the route-removed log entry via the router's own logging.
func (p *AudioPipelineService) removeAllSoundLevelConsumers(operation string) {
	p.soundLevelMu.Lock()
	if len(p.soundLevelConsumers) == 0 {
		p.soundLevelMu.Unlock()
		return
	}
	// Drain the map into a local copy so RemoveRoute calls happen outside the
	// critical section. Clearing the map first ensures a concurrent call
	// observes no tracked consumers.
	toRemove := p.soundLevelConsumers
	p.soundLevelConsumers = make(map[string]string)
	p.soundLevelMu.Unlock()

	log := audiocore.GetLogger()
	router := p.engine.Router()
	for sid, cid := range toRemove {
		router.RemoveRoute(sid, cid)
		log.Debug("removed sound level consumer",
			logger.String("source_id", sid),
			logger.String("consumer_id", cid),
			logger.String("operation", operation))
	}
}

// wireSourceBufferRoute creates the buffer consumer for a source and adds its
// route to the audio router. consumerOK is false when NewBufferConsumer fails, in
// which case the caller skips the source entirely (as it did before this was
// extracted); routeOK is false when the consumer OR its route could not be built,
// meaning no model on the source is actually analyzing it. Both failures are
// logged here. Extracted from registerConsumersForSources purely to keep that
// function under the cognitive-complexity limit; the behaviour is unchanged.
func (p *AudioPipelineService) wireSourceBufferRoute(sid, sourceName string, sourceSampleRate int, gainDB float64, targets []ModelTarget, currentSettings *conf.Settings, operation string) (consumerOK, routeOK bool) {
	log := audiocore.GetLogger()
	bc, bcErr := NewBufferConsumer(
		fmt.Sprintf("buffer_%s", sid),
		p.engine.BufferManager(),
		sourceSampleRate, conf.BitDepth, 1,
		targets,
	)
	if bcErr != nil {
		log.Warn("failed to create buffer consumer",
			logger.String("source_id", sid), logger.Error(bcErr), logger.String("operation", operation))
		return false, false
	}
	bcChain := equalizer.ResolveAndBuildFilterChain(currentSettings, sourceName, sourceSampleRate)
	if routeErr := p.engine.Router().AddRoute(sid, bc, sourceSampleRate, gainDB, bcChain); routeErr != nil {
		log.Warn("failed to add buffer route",
			logger.String("source_id", sid), logger.Error(routeErr), logger.String("operation", operation))
		return true, false
	}
	return true, true
}

// routeReportInputs names the three booleans routeReportDecision weighs. Grouping them
// in a struct with explicit field names keeps a call site from silently inverting the
// not-analyzing decision by passing them in the wrong order, since positionally they are
// three adjacent, interchangeable bools.
type routeReportInputs struct {
	bufferRouteOK     bool // the source's buffer (analysis) route came up this pass
	failedLastPass    bool // the route was already down on the previous reconfigure pass
	suppressTransient bool // this pass is a reconfigure, where a first transient failure is expected
}

// routeReportDecision returns the allocated-model set that reportUnregisteredModels
// should treat as registered for a source, given whether its buffer route came up
// this pass (bufferRouteOK), whether that route was already down on the previous
// pass (failedLastPass), and whether this pass is a reconfigure where a transient
// AddRoute failure is expected (suppressTransient). It implements the "survives a
// reconfigure" suppression for #4208:
//   - route up: report normally (a per-model allocation miss still surfaces);
//   - route down on a reconfigure pass, first time: suppress the alarm this pass,
//     because the next reconfigure usually repairs a transient AddRoute race;
//   - route down and either not a reconfigure (a start/restart failure is a genuine
//     outage) or still down on a later pass: surface every resolved model.
//
// Scoping the suppression to reconfigure passes is essential: a route that fails on
// the startup pass has no preceding reconfigure churn to be a transient of, and on a
// stable config no later pass revisits it, so suppressing it there would silence a
// permanent model outage forever (the #4201/#4204 class). Pure, so the policy is
// unit-tested without standing up the audio engine.
func routeReportDecision(in routeReportInputs, allocated map[string]bool) map[string]bool {
	if in.bufferRouteOK {
		return allocated
	}
	if in.suppressTransient && !in.failedLastPass {
		return allocated // first transient reconfigure failure: suppress the alarm this pass
	}
	return nil // report the resolved models as not-analyzing
}

// Audio-source registration operations. Each labels a registration pass and, via
// isReconfigureOperation, drives transient-route-failure suppression (#4208), so the
// classifier switch and the call sites that pass these values must share one vocabulary.
const (
	operationStart             = "start"
	operationRestart           = "restart"
	operationRestartSource     = "restart_source"
	operationReconfigureDiff   = "reconfigure_diff"
	operationReconfigureParams = "reconfigure_params"
	operationModelChange       = "model_change"
	operationRouteRetry        = "route_retry"
	operationReplanCadence     = "replan_cadence"
)

// isReconfigureOperation reports whether a registerConsumersForSources pass was
// driven by a settings-change reconfigure, where a transient AddRoute failure can
// occur and is repaired by the next pass, as opposed to a start or explicit restart
// where a route failure is a genuine outage to report immediately (see
// routeReportDecision, #4208). These operations originate in reconfigureChangedSources.
// operationRouteRetry is included: it is the pass that re-wires a route left down by an
// earlier reconfigure, so it keeps the reconfigure semantics (a route still down on the
// retry has failedLastPass set and is reported, not suppressed forever).
func isReconfigureOperation(operation string) bool {
	switch operation {
	case operationReconfigureDiff, operationReconfigureParams, operationModelChange, operationRouteRetry:
		return true
	default:
		return false
	}
}

// sourcesNeedingRouteRetry returns the kept source IDs whose buffer route was still down
// after a prior reconfigure (failed[id]) and that are not already being re-registered
// this pass (reRegistering[id]). reconfigureChangedSources re-registers only sources
// whose config changed, so without this a route that fails on a source later left
// untouched is never retried, never surfaces its models as not-analyzing, and keeps a
// stale routeFailedLastPass entry forever (#4208 follow-up). The result is sorted so the
// retry order and its logs are deterministic. Pure, so the selection is unit-tested
// without standing up the audio engine.
func sourcesNeedingRouteRetry(kept []string, failed, reRegistering map[string]bool) []string {
	var retry []string
	for _, id := range kept {
		if failed[id] && !reRegistering[id] {
			retry = append(retry, id)
		}
	}
	slices.Sort(retry)
	return retry
}

// reportSourceRegistration reports the models that will not analyze sourceName and
// updates the per-source route-failure memory for the "survives a reconfigure"
// suppression (#4208). A transient route-build failure during a reconfigure is not
// alarmed on its first occurrence; a start/restart failure, genuinely unresolvable
// (skipped) models, and per-model allocation misses are reported immediately.
// Extracted from registerConsumersForSources to keep it within the
// cognitive-complexity budget. registerConsumersForSources runs single-threaded on
// the startup pass and under sourcesMu on every later pass, so routeFailedLastPass
// needs no lock of its own.
func (p *AudioPipelineService) reportSourceRegistration(mm *classifier.ModelManager, sid, sourceName, operation string, bufferRouteOK bool, skipped []string, assigned []classifier.ModelInfo, allocated map[string]bool) {
	if p.routeFailedLastPass == nil {
		p.routeFailedLastPass = make(map[string]bool)
	}
	// routeFailedLastPass tracks failures ACROSS RECONFIGURE PASSES only. A start or
	// restart failure is reported immediately (suppressTransient=false below) and must
	// not populate this memory, or the next reconfigure's first (transient) failure
	// would see failedLastPass=true and be reported instead of suppressed (#4208). So
	// only a reconfigure failure records state; every other pass clears it.
	reconfigure := isReconfigureOperation(operation)
	registered := routeReportDecision(routeReportInputs{
		bufferRouteOK:     bufferRouteOK,
		failedLastPass:    reconfigure && p.routeFailedLastPass[sid],
		suppressTransient: reconfigure,
	}, allocated)
	if bufferRouteOK || !reconfigure {
		delete(p.routeFailedLastPass, sid)
	} else {
		p.routeFailedLastPass[sid] = true
	}
	reportUnregisteredModels(mm, &modelRegistrationReport{
		sourceID:   sid,
		sourceName: sourceName,
		skipped:    skipped,
		resolved:   assigned,
		allocated:  registered,
	})
}

// analysisBufferGeometry returns the analysis buffer dimensions for a model: the
// ring capacity (spec.AnalysisRingCapacity), the overlap and the read size (from
// spec.BufferDimensions).
func analysisBufferGeometry(spec classifier.ModelSpec, overlap time.Duration) (capacity, overlapBytes, readSize int) {
	_, overlapBytes, readSize = spec.BufferDimensions(overlap)
	return spec.AnalysisRingCapacity(), overlapBytes, readSize
}

// registerConsumersForSources registers BufferConsumer and AudioLevelConsumer
// on the AudioRouter for each source ID. The sourceModelMap carries the
// config-level model IDs for each source so that buffer consumers fan out to
// only the models assigned to that source. When a source has no configured models
// the default targets are the fallback: every default for an empty list, the first
// default only for a misconfigured (all-unresolvable) list.
func (p *AudioPipelineService) registerConsumersForSources(sourceIDs []string, sourceModelMap map[string][]string, audioLevelChan chan audiocore.AudioLevelData, operation string) {
	log := audiocore.GetLogger()

	// Build a lookup of all loaded model infos keyed by registry ID.
	modelInfoSlice := p.bnAnalyzer.BirdNET().ModelInfos()
	allModelInfos := make(map[string]classifier.ModelInfo, len(modelInfoSlice))
	for i := range modelInfoSlice {
		allModelInfos[modelInfoSlice[i].ID] = modelInfoSlice[i]
	}

	// Default-target fallback for sources with no model config (the loaded v2.4
	// entry, or empty when none is loaded).
	defaultTargets := p.bnAnalyzer.BirdNET().DefaultTargets()

	bufMgr := p.engine.BufferManager()
	currentSettings := conf.Setting()

	// Used to suppress false "not analyzing" alarms for a model that is merely
	// mid-download or mid-reinstall (see reportUnregisteredModels).
	modelMgr := p.bnAnalyzer.ModelManager()

	for _, sid := range sourceIDs {
		// Look up per-source gain from the registry.
		gainDB, _ := p.engine.Registry().GetGain(sid)

		// Resolve per-source/per-stream EQ config for building per-route filter
		// chains. Each route needs its own FilterChain because biquad filters
		// have mutable per-filter state; sharing would cause a data race.
		src, _ := p.engine.Registry().Get(sid)
		sourceName := sid
		if src != nil {
			sourceName = src.DisplayName
		}

		// Resolve per-source model targets. Fall back to the default targets when the
		// source has no configured models or none resolve: every default for an empty
		// list, the first default only for a misconfigured (unresolvable) list.
		modelInfos, skippedModels := resolveModelTargets(sourceModelMap[sid], allModelInfos)
		usedDefaultTargets := len(modelInfos) == 0
		if usedDefaultTargets {
			modelInfos = fallbackTargets(sourceModelMap[sid], defaultTargets)
		}

		// Ensure analysis buffers exist for all target models. This loop is the
		// sole analysis-buffer allocation path: the engine allocates only the
		// capture buffer in AddSource(). Use HasAnalysis for all models uniformly
		// so a model already allocated is skipped and one a prior model-change
		// reconfigure deallocated is reallocated when needed again.
		allocatedModels := make(map[string]bool, len(modelInfos))
		for i := range modelInfos {
			if bufMgr.HasAnalysis(sid, modelInfos[i].ID) {
				allocatedModels[modelInfos[i].ID] = true
				continue
			}
			ringBytes, overlapBytes, readSize := analysisBufferGeometry(modelInfos[i].Spec, modelInfos[i].Overlap)
			if allocErr := bufMgr.AllocateAnalysis(sid, modelInfos[i].ID, ringBytes, overlapBytes, readSize); allocErr != nil {
				log.Warn("failed to allocate analysis buffer",
					logger.String("source_id", sid),
					logger.String("model_id", modelInfos[i].ID),
					logger.Error(allocErr),
					logger.String("operation", operation))
				continue
			}
			allocatedModels[modelInfos[i].ID] = true
			log.Info("allocated analysis buffer",
				logger.String("source_id", sid),
				logger.String("model_id", modelInfos[i].ID),
				logger.Int("clip_bytes", modelInfos[i].Spec.ClipSizeBytes()),
				logger.Int("ring_bytes", ringBytes),
				logger.Int("overlap_bytes", overlapBytes),
				logger.String("operation", operation))
		}

		// Convert to ModelTarget for the buffer consumer, excluding
		// models whose buffer allocation failed.
		targets := make([]ModelTarget, 0, len(modelInfos))
		for i := range modelInfos {
			if allocatedModels[modelInfos[i].ID] {
				targets = append(targets, ModelTarget{ModelID: modelInfos[i].ID, SampleRate: modelInfos[i].Spec.EffectiveSampleRate()})
			}
		}

		// Log final model-to-source assignment for diagnostics.
		modelIDs := make([]string, len(targets))
		for i, t := range targets {
			modelIDs[i] = t.ModelID
		}
		log.Info("registering models for audio source",
			logger.String("source_id", sid),
			logger.String("source_name", sourceName),
			logger.String("models", strings.Join(modelIDs, ", ")),
			logger.Int("model_count", len(targets)),
			logger.String("operation", operation))

		// Use per-source sample rate when available; fall back to global constant.
		sourceSampleRate := src.EffectiveSampleRate()

		consumerOK, bufferRouteOK := p.wireSourceBufferRoute(
			sid, sourceName, sourceSampleRate, gainDB, targets, currentSettings, operation)

		// Report only models the configuration actually assigns. When the source
		// resolved to no loaded target and fell back to the default targets, the user
		// assigned nothing here, so naming a default target as "assigned to this source"
		// would be false. Genuinely assigned but unresolvable models still reach the
		// user through skippedModels.
		assigned := modelInfos
		if usedDefaultTargets {
			assigned = nil
		}
		// Report models that will not analyze this source, AFTER the buffer consumer
		// and its route are attached so a consumer- or route-build failure is included.
		// Also updates the per-source route-failure memory that implements the
		// "survives a reconfigure" suppression (#4208).
		p.reportSourceRegistration(modelMgr, sid, sourceName, operation, bufferRouteOK, skippedModels, assigned, allocatedModels)

		if !consumerOK {
			// The buffer consumer never came up; skip wiring the audio-level route,
			// matching the original early-out for this source.
			continue
		}

		alc, alcOutCh := NewAudioLevelConsumer("audio_level_"+sid, sourceSampleRate, conf.BitDepth, 1)
		alcChain := equalizer.ResolveAndBuildFilterChain(currentSettings, sourceName, sourceSampleRate)
		if routeErr := p.engine.Router().AddRoute(sid, alc, sourceSampleRate, gainDB, alcChain); routeErr != nil {
			log.Warn("failed to add audio level route",
				logger.String("source_id", sid), logger.Error(routeErr), logger.String("operation", operation))
			continue
		}
		audioStats := p.audioLevelStats
		p.wg.Go(func() {
			for {
				select {
				case lvl, ok := <-alcOutCh:
					if !ok {
						return
					}
					audioStats.Record(lvl.Name, lvl.Level, lvl.Clipping)
					select {
					case audioLevelChan <- audiocore.AudioLevelData(lvl):
					default:
					}
				case <-p.done:
					return
				}
			}
		})
	}
}

// sourceNeedsReconfigure reports whether the running source's type or audio
// parameters differ from the desired config, requiring a full reconfigure (stop +
// restart). An empty or unknown desired type is not a change. A zero
// SourceSampleRate in the desired config means the probe failed; treat this as
// "unknown, keep current" to avoid restarting FFmpeg on transient network failures.
func sourceNeedsReconfigure(running *audiocore.AudioSource, desired *audiocore.SourceConfig) bool {
	sourceSampleRateChanged := desired.SourceSampleRate != 0 &&
		running.SourceSampleRate != desired.SourceSampleRate
	sourceChannelsChanged := desired.SourceChannels != 0 &&
		running.SourceChannels != desired.SourceChannels
	// Compare canonical channel modes so an unset value and an explicit "downmix"
	// (which build identical FFmpeg args) are not treated as a change that would
	// needlessly restart the stream.
	channelModeChanged := conf.ChannelMode(running.ChannelMode).Canonical() !=
		conf.ChannelMode(desired.ChannelMode).Canonical()
	// Compare canonical media modes so an unset value and an explicit default
	// (which build identical FFmpeg args) are not treated as a change. Without
	// this, a mediaMode-only edit would persist to disk but never restart the
	// running FFmpeg, silently breaking hot-reload.
	mediaModeChanged := conf.MediaMode(running.MediaMode).Canonical() !=
		conf.MediaMode(desired.MediaMode).Canonical()
	// Both sides carry the resolved concrete transport (buildSourceConfigsWithModels
	// resolves it via RTSPSettings.ResolveTransport, and the registry stores that
	// same value), so a direct compare is correct. It must NOT canonicalize an
	// empty value to conf.DefaultTransport here: the true default is the engine
	// global, which can be "udp", and hardcoding "tcp" would mask a real
	// udp->tcp change (issue #4240 hot-reload path).
	transportChanged := running.Transport != desired.Transport
	// A source running on a fallback estimate must reconfigure once a fresh probe
	// confirms the rate (estimated true -> false), so ReconfigureSource restarts it
	// and SyncReconfiguredParams clears the marker; otherwise a same-rate
	// confirmation leaves the stale estimate in place and FFmpeg keeps force-
	// resampling (#4350). The check is deliberately one-directional: a false -> true
	// transition (a probe blipping during an unrelated hot-reload) must NOT restart
	// a healthy stream, which is the reconfigure churn this fix otherwise avoids.
	estimateConfirmed := running.SourceSampleRateEstimated && !desired.SourceSampleRateEstimated
	return running.Type != desired.Type.Or(running.Type) ||
		running.SampleRate != desired.SampleRate ||
		sourceSampleRateChanged ||
		running.BitDepth != desired.BitDepth ||
		running.Channels != desired.Channels ||
		channelModeChanged ||
		mediaModeChanged ||
		transportChanged ||
		sourceChannelsChanged ||
		estimateConfirmed
}

// rtspStreamTransport resolves the concrete transport for an rtsp.streams entry:
// the per-stream value if set, else the global default (via ResolveTransport),
// and only for RTSP/RTMP types where transport applies. Resolving here keeps the
// built SourceConfig, the registry entry, and the engine's FFmpeg args all in
// agreement on one concrete value, so change detection compares like with like.
func rtspStreamTransport(stream *conf.StreamConfig, rtsp *conf.RTSPSettings) string {
	if stream.Type != conf.StreamTypeRTSP && stream.Type != conf.StreamTypeRTMP {
		return ""
	}
	return rtsp.ResolveTransport(stream.Transport)
}

// resolveDesiredModelSet resolves config-level model IDs to registry IDs,
// filtering out models that are unknown or not loaded. When the resolved set is
// empty the default targets are used as a fallback, matching the behavior of
// registerConsumersForSources. defaultIDs is empty at N = 0, leaving the set empty.
func resolveDesiredModelSet(desiredConfigIDs []string, loadedModels map[string]classifier.ModelInfo, defaultIDs []string) map[string]bool {
	set := make(map[string]bool, len(desiredConfigIDs))
	for _, configID := range desiredConfigIDs {
		registryID, known := classifier.ResolveConfigModelID(configID)
		if !known {
			continue
		}
		if _, loaded := loadedModels[registryID]; loaded {
			set[registryID] = true
		}
	}
	if len(set) == 0 {
		// A source that named no models falls back to every default target. A source
		// whose named models are all unknown or unloaded falls back to the first
		// default only (v2.4 when loaded), preserving pre-Phase-4 behavior so an
		// upgrade never adds a model to a misconfigured source.
		fallback := defaultIDs
		if len(desiredConfigIDs) > 0 && len(defaultIDs) > 0 {
			fallback = defaultIDs[:1]
		}
		for _, id := range fallback {
			set[id] = true
		}
	}
	return set
}

// sourceModelsChanged reports whether the set of models currently active for a
// source (as reflected by allocated analysis buffers) differs from the desired
// config model set. Only models that are both resolvable and loaded are
// considered; unknown or unloaded config IDs are ignored so that a model
// appearing in the config but not yet installed does not trigger a spurious
// rebuild on every hot-reload cycle.
func sourceModelsChanged(bufMgr *buffer.Manager, sourceID string, desiredConfigIDs []string, loadedModels map[string]classifier.ModelInfo, defaultIDs []string) bool {
	currentBuffers := bufMgr.AnalysisBuffers(sourceID)
	desiredSet := resolveDesiredModelSet(desiredConfigIDs, loadedModels, defaultIDs)

	if len(currentBuffers) != len(desiredSet) {
		return true
	}
	for modelID := range currentBuffers {
		if !desiredSet[modelID] {
			return true
		}
	}
	return false
}

// haEntityForgetter queues removal of Home Assistant entities for sources the
// user deleted or renamed. The processor implements it; the calls only queue
// work, so they are safe while holding sourcesMu.
type haEntityForgetter interface {
	ForgetHomeAssistantSource(source datastore.AudioSource)
	ForgetHomeAssistantEntityName(previous datastore.AudioSource)
}

// haForgetter returns the HA entity cleanup target, or nil when there is none.
func (p *AudioPipelineService) haForgetter() haEntityForgetter {
	if p.haEntityForgetter != nil {
		return p.haEntityForgetter
	}
	if p.apiService == nil {
		return nil
	}
	if proc := p.apiService.Processor(); proc != nil {
		return proc
	}
	return nil
}

// forgetRenamedSourceHAEntities queues removal of the HA entities a source had
// under oldName after it was renamed. Entities are keyed by name; the source
// republishes under its new name.
func (p *AudioPipelineService) forgetRenamedSourceHAEntities(sourceID, oldName string) {
	if f := p.haForgetter(); f != nil {
		f.ForgetHomeAssistantEntityName(datastore.AudioSource{ID: sourceID, DisplayName: oldName})
	}
}

// forgetDeletedSourceHAEntities queues removal of the HA entities of a source
// that left the configuration. A stream that is only disabled is still in the
// configuration under the same name and keeps its entities, so they resume when
// it is enabled again.
func (p *AudioPipelineService) forgetDeletedSourceHAEntities(src *audiocore.AudioSource) {
	f := p.haForgetter()
	if f == nil {
		return
	}
	if settings := conf.Setting(); settings != nil {
		for i := range settings.Realtime.RTSP.Streams {
			stream := &settings.Realtime.RTSP.Streams[i]
			if !stream.Enabled && stream.Name == src.DisplayName {
				return
			}
		}
	}
	f.ForgetHomeAssistantSource(datastore.AudioSource{ID: src.ID, DisplayName: src.DisplayName})
}

// reconfigureChangedSources diffs the currently running sources against the
// desired config from settings. Only sources that were added, removed, or
// changed are touched - unchanged streams keep their capture buffers and
// source IDs intact. When the desired sources change the analysis cadence, a
// full capture restart is queued as well, which rebuilds every buffer at the
// new step. A change of only a source's gain is applied to its live routes
// (applySourceGain) without touching capture, buffers or routes.
func (p *AudioPipelineService) reconfigureChangedSources(audioLevelChan chan audiocore.AudioLevelData) {
	p.sourcesMu.Lock()
	defer p.sourcesMu.Unlock()

	log := audiocore.GetLogger()

	// Build desired config keyed by connection string, including model IDs.
	// Sources are still registered here, so buildSourceConfigsWithModels consults
	// the live registry for a fallback rate when a probe fails; no explicit map
	// is needed.
	desiredConfigs := p.buildSourceConfigsWithModels(nil)
	desired := make(map[string]sourceConfigWithModels, len(desiredConfigs))
	for _, scm := range desiredConfigs {
		desired[scm.config.ConnectionString] = scm
	}

	// Build a lookup of loaded models for model-change detection.
	// The bnAnalyzer may be nil in minimal test setups that only exercise
	// the add/remove paths; model-change detection is skipped in that case.
	var loadedModels map[string]classifier.ModelInfo
	var defaultIDs []string
	if p.bnAnalyzer != nil {
		bn := p.bnAnalyzer.BirdNET()
		loadedModels = loadedModelMap(bn)
		defaults := bn.DefaultTargets()
		defaultIDs = defaultTargetIDs(defaults)

		// Re-plan the cadence for the desired sources. A different effective step
		// cannot be applied to kept buffers, so a full restart is queued; the diff
		// below still runs under the published plan so deleted and renamed streams
		// get their Home Assistant cleanup, which the restart does not repeat.
		p.applyCadenceDecision(bn, desiredConfigs, loadedModels, defaults, operationReconfigureDiff)
	}
	bufMgr := p.engine.BufferManager()

	// Determine which desired configs already have a running source.
	// Registry.List() returns copies with cleared connectionStrings for
	// security, so we look up sources via GetByConnection on the desired
	// connection strings instead.
	registry := p.engine.Registry()
	alreadyRunning := make(map[string]string) // connStr -> sourceID (for sources that stay)
	sourceModelMap := make(map[string][]string)
	var newSourceIDs []string
	var gainChangedCount int
	var reconfiguredIDs []string
	var modelChangedIDs []string
	var keptCount int

	for connStr, scm := range desired {
		if src, found := registry.GetByConnection(connStr); found {
			// Source already running - keep it.
			alreadyRunning[connStr] = src.ID
			sourceModelMap[src.ID] = scm.modelIDs
			keptCount++

			log.Info("reconfigure: source model assignment",
				logger.String("source_id", src.ID),
				logger.String("source_name", src.DisplayName),
				logger.String("models", strings.Join(scm.modelIDs, ", ")),
				logger.Int("model_count", len(scm.modelIDs)),
				logger.String("operation", operationReconfigureDiff))

			// Classify the kind of change needed, from most to least
			// disruptive. Model changes are checked before gain-only
			// changes so that a simultaneous gain + model update takes
			// the model-change path (which also handles gain by rebuilding
			// the routes from the registry).
			switch {
			case sourceNeedsReconfigure(src, scm.config):
				// Type or audio parameter change: full stop + restart.
				log.Info("type or audio parameters changed, reconfiguring source",
					logger.String("source_id", src.ID),
					logger.String("old_type", src.Type.String()),
					logger.String("new_type", scm.config.Type.Or(src.Type).String()),
					logger.Int("old_sample_rate", src.SampleRate),
					logger.Int("new_sample_rate", scm.config.SampleRate),
					logger.Int("old_bit_depth", src.BitDepth),
					logger.Int("new_bit_depth", scm.config.BitDepth),
					logger.String("operation", operationReconfigureDiff))
				if src.Gain != scm.config.Gain {
					registry.UpdateGain(src.ID, scm.config.Gain)
				}
				p.untrackSoundLevelConsumer(src.ID)
				if err := p.engine.ReconfigureSource(src.ID, scm.config); err != nil {
					log.Error("failed to reconfigure source",
						logger.String("source_id", src.ID),
						logger.Error(err),
						logger.String("operation", operationReconfigureDiff))
				} else {
					reconfiguredIDs = append(reconfiguredIDs, src.ID)
				}

			case loadedModels != nil && sourceModelsChanged(bufMgr, src.ID, scm.modelIDs, loadedModels, defaultIDs):
				// Model assignment changed (e.g., Perch added/removed):
				// rebuild the consumer/buffer/monitor layer, keep capture running.
				// Also pick up any simultaneous gain change.
				if src.Gain != scm.config.Gain {
					registry.UpdateGain(src.ID, scm.config.Gain)
				}
				log.Info("model assignment changed for kept source, rebuilding consumers",
					logger.String("source_id", src.ID),
					logger.String("operation", operationReconfigureDiff))
				modelChangedIDs = append(modelChangedIDs, src.ID)

			case src.Gain != scm.config.Gain:
				// Gain-only change: apply it to the live routes, keep capture and
				// the routes running. Normally the update_source_gains action has
				// done this already; this covers a reconfigure that runs first.
				if p.applySourceGain(src, scm.config.Gain, operationReconfigureDiff) {
					gainChangedCount++
				}
			}

			// Sync display name if the config name changed (e.g., stream renamed in UI).
			if src.DisplayName != scm.config.DisplayName {
				// Update the registry before queueing the old name's removal, so
				// a discovery publish that runs in between already sees the new
				// name and does not treat the old one as live.
				oldName := src.DisplayName
				registry.UpdateDisplayName(src.ID, scm.config.DisplayName)
				p.forgetRenamedSourceHAEntities(src.ID, oldName)
			}
		} else {
			// New source - add it.
			log.Info("adding new stream from config",
				logger.String("connection", privacy.SanitizeStreamUrl(connStr)),
				logger.String("operation", operationReconfigureDiff))
			sid, addErr := p.engine.AddSource(scm.config)
			if addErr != nil {
				log.Warn("failed to add source during reconfigure",
					logger.String("connection", privacy.SanitizeStreamUrl(connStr)),
					logger.Error(addErr))
				continue
			}
			newSourceIDs = append(newSourceIDs, sid)
			sourceModelMap[sid] = scm.modelIDs
		}
	}

	// Remove sources that are running but no longer in config.
	// Use the registry's full source list (by ID) and check which IDs
	// are not in the alreadyRunning set.
	keepIDs := make(map[string]bool, len(alreadyRunning))
	for _, id := range alreadyRunning {
		keepIDs[id] = true
	}
	for _, id := range newSourceIDs {
		keepIDs[id] = true
	}
	var removedCount int
	for _, src := range registry.List() {
		if keepIDs[src.ID] {
			continue
		}
		removedCount++
		log.Info("removing stream no longer in config",
			logger.String("source_id", src.ID),
			logger.String("operation", operationReconfigureDiff))
		if err := p.engine.RemoveSource(src.ID); err != nil {
			log.Warn("failed to remove source during reconfigure",
				logger.String("source_id", src.ID),
				logger.Error(err))
		} else {
			p.forgetDeletedSourceHAEntities(src)
		}
		// engine.RemoveSource also removes the soundlevel route. Drop the
		// tracking entry so the idempotency check in
		// registerSoundLevelConsumers does not skip this ID if the same
		// source is re-added later.
		p.untrackSoundLevelConsumer(src.ID)
		RemoveOverrunTrackers(src.ID)
		// Drop the route-failure memory too, so a source ID re-added later starts
		// with a clean first-pass grace rather than a stale "failed last pass" (#4208).
		delete(p.routeFailedLastPass, src.ID)
		// Likewise drop the model-not-registered suppression window for the removed
		// source so a later re-add re-notifies instead of being silenced by a stale entry.
		clearModelNotRegistered(src.ID)
	}

	// Register consumers and monitors only for newly added sources.
	if len(newSourceIDs) > 0 {
		p.registerConsumersForSources(newSourceIDs, sourceModelMap, audioLevelChan, operationReconfigureDiff)
		p.registerSoundLevelConsumers(newSourceIDs, operationReconfigureDiff)
	}

	// Rebuild routes for sources whose audio params changed. ReconfigureSource
	// removed all routes and reallocated buffers; consumers must be re-created.
	if len(reconfiguredIDs) > 0 {
		p.registerConsumersForSources(reconfiguredIDs, sourceModelMap, audioLevelChan, operationReconfigureParams)
		p.registerSoundLevelConsumers(reconfiguredIDs, operationReconfigureParams)
	}

	// Rebuild routes for sources whose model assignment changed (e.g.,
	// Perch added or removed). The capture device stays running; routes
	// are torn down, stale analysis buffers are deallocated, and
	// consumers are re-created with the new model targets.
	if len(modelChangedIDs) > 0 {
		for _, sid := range modelChangedIDs {
			p.engine.Router().RemoveAllRoutes(sid)
			p.untrackSoundLevelConsumer(sid)
			desiredSet := resolveDesiredModelSet(sourceModelMap[sid], loadedModels, defaultIDs)
			deallocateStaleAnalysisBuffers(bufMgr, sid, desiredSet)
		}
		p.registerConsumersForSources(modelChangedIDs, sourceModelMap, audioLevelChan, operationModelChange)
		p.registerSoundLevelConsumers(modelChangedIDs, operationModelChange)
	}

	// Retry sources whose buffer route stayed down after a prior reconfigure but whose
	// config did not change this pass, so the re-register blocks above skipped them.
	// Without this a route that fails on a source later left untouched is never retried
	// and its models never surface as not-analyzing (#4208 follow-up).
	routeRetryIDs := p.retryPersistentRouteFailures(
		alreadyRunning,
		[][]string{newSourceIDs, reconfiguredIDs, modelChangedIDs},
		sourceModelMap, audioLevelChan)

	// Sync monitors for ALL active sources (kept + new) so UpdateMonitors
	// receives the full desired state and removes stale monitors correctly.
	allActiveIDs := slices.Collect(maps.Values(alreadyRunning))
	allActiveIDs = append(allActiveIDs, newSourceIDs...)
	// Always call UpdateMonitors (even with an empty slice) so stale
	// monitors are torn down when the last active stream is disabled.
	if p.bufferMgr != nil {
		monitorMap := p.buildMonitorConfigs(sourceModelMap, allActiveIDs)
		if monErr := p.bufferMgr.UpdateMonitors(monitorMap); monErr != nil {
			log.Warn("buffer monitor update failed during reconfigure", logger.Error(monErr))
		}
	}

	log.Info("audio source reconfiguration complete",
		logger.Int("kept", keptCount),
		logger.Int("added", len(newSourceIDs)),
		logger.Int("removed", removedCount),
		logger.Int("gain_changed", gainChangedCount),
		logger.Int("model_changed", len(modelChangedIDs)),
		logger.Int("route_retried", len(routeRetryIDs)),
		logger.String("operation", operationReconfigureDiff))
}

// operationUpdateGains labels the log lines of applySourceGains. It is not a
// registration pass, so it is not part of isReconfigureOperation's vocabulary.
const operationUpdateGains = "update_source_gains"

// applySourceGains applies the configured gain of every running source to its
// registry entry and its live routes, without a reconfigure: no stream is probed,
// no capture restarts and no route of a healthy source is rebuilt, so open
// live-audio listeners keep receiving audio. It resolves the desired sources with
// the same rules as the reconfigure diff (including that rtsp.streams wins over
// audio.sources) but with probeStreams false, so it never contacts a stream. A
// source that is not running is left to the reconfigure path that adds it.
//
// It then runs the same persistent-route-failure retry the reconfigure path ends
// with: a kept source whose analysis route failed on the previous pass is
// re-wired (audioLevelChan feeds the rebuilt audio level route), which a gain
// save used to do as part of a reconfigure. With no failure recorded the retry
// returns without touching anything. It runs on the control monitor goroutine,
// the one that also runs reconfigures, and under sourcesMu, which neither
// buildSourceConfigs nor the retry takes, so a route rebuild cannot read the
// registry between the registry and route updates.
func (p *AudioPipelineService) applySourceGains(audioLevelChan chan audiocore.AudioLevelData) {
	p.sourcesMu.Lock()
	defer p.sourcesMu.Unlock()

	registry := p.engine.Registry()
	alreadyRunning := make(map[string]string) // connection string -> source ID
	sourceModelMap := make(map[string][]string)
	for _, scm := range p.buildSourceConfigs(nil, false) {
		src, ok := registry.GetByConnection(scm.config.ConnectionString)
		if !ok {
			continue
		}
		alreadyRunning[scm.config.ConnectionString] = src.ID
		sourceModelMap[src.ID] = scm.modelIDs
		if src.Gain != scm.config.Gain {
			p.applySourceGain(src, scm.config.Gain, operationUpdateGains)
		}
	}
	p.retryPersistentRouteFailures(alreadyRunning, nil, sourceModelMap, audioLevelChan)
}

// applySourceGain moves src to gainDB in the registry and on its live routes and
// logs the change. It reports whether the gain was applied; a rejected gain is
// logged and leaves the previous one in place.
func (p *AudioPipelineService) applySourceGain(src *audiocore.AudioSource, gainDB float64, operation string) bool {
	log := audiocore.GetLogger()
	if err := p.engine.UpdateSourceGain(src.ID, gainDB); err != nil {
		log.Warn("failed to apply source gain",
			logger.String("source_id", src.ID),
			logger.Float64("gain_db", gainDB),
			logger.Error(err),
			logger.String("operation", operation))
		return false
	}
	log.Info("source gain applied to live routes",
		logger.String("source_id", src.ID),
		logger.Float64("old_gain_db", src.Gain),
		logger.Float64("new_gain_db", gainDB),
		logger.String("operation", operation))
	return true
}

// rebuildRoutesForSources tears down and re-creates the buffer, audio-level and
// soundlevel routes for the given kept sources WITHOUT restarting capture:
// Router().RemoveAllRoutes touches only the router, so the capture device keeps running.
// Used by the reconfigure paths that keep a source running but must rewire it
// (persistent-route-failure retry), so the teardown+re-register sequence lives in one
// place. A gain change does not come through here: UpdateSourceGain swaps the gain on
// the live routes.
func (p *AudioPipelineService) rebuildRoutesForSources(ids []string, sourceModelMap map[string][]string, audioLevelChan chan audiocore.AudioLevelData, operation string) {
	for _, sid := range ids {
		p.engine.Router().RemoveAllRoutes(sid)
		// RemoveAllRoutes also removes the soundlevel route, so drop the tracking entry.
		// Without this, the registerSoundLevelConsumers call below would skip the source
		// (idempotency check) and leave it permanently without sound level monitoring.
		p.untrackSoundLevelConsumer(sid)
	}
	p.registerConsumersForSources(ids, sourceModelMap, audioLevelChan, operation)
	p.registerSoundLevelConsumers(ids, operation)
}

// retryPersistentRouteFailures re-wires the buffer route for kept sources whose route
// stayed down after an earlier reconfigure (routeFailedLastPass) and that were not
// already re-registered this pass. reconfigureChangedSources re-registers only sources
// whose config changed, so without this a route that fails on a source later left
// untouched is never retried, its models never surface as not-analyzing, and the failure
// memory keeps a stale entry forever (#4208 follow-up). reRegistered lists the ID slices
// already handled this pass so a source is not rebuilt twice; the rebuild clears the
// failure memory on recovery or reports the models as not-analyzing when the route is
// still down. Returns the retried IDs for the completion log. Runs under sourcesMu (held
// by the caller), which serialises the routeFailedLastPass read.
func (p *AudioPipelineService) retryPersistentRouteFailures(alreadyRunning map[string]string, reRegistered [][]string, sourceModelMap map[string][]string, audioLevelChan chan audiocore.AudioLevelData) []string {
	reRegistering := make(map[string]bool)
	for _, ids := range reRegistered {
		for _, id := range ids {
			reRegistering[id] = true
		}
	}
	routeRetryIDs := sourcesNeedingRouteRetry(slices.Collect(maps.Values(alreadyRunning)), p.routeFailedLastPass, reRegistering)
	if len(routeRetryIDs) == 0 {
		return nil
	}
	audiocore.GetLogger().Info("retrying buffer route for sources with a persistent route failure",
		logger.Int("count", len(routeRetryIDs)),
		logger.String("operation", operationRouteRetry))
	p.rebuildRoutesForSources(routeRetryIDs, sourceModelMap, audioLevelChan, operationRouteRetry)
	return routeRetryIDs
}

// sourceConfigWithModels pairs an audiocore.SourceConfig with the config-level
// model IDs assigned to that source. This allows the pipeline to build
// per-source model targets when registering buffer consumers.
type sourceConfigWithModels struct {
	config   *audiocore.SourceConfig
	modelIDs []string // config-level IDs, e.g., ["birdnet", "perch_v2"]
}

// streamFallback carries a stream's last known probed parameters, reused to
// preserve them across a transient probe failure on reconnect (#4350). The
// sample rate and channel count are recovered independently, so known() reports
// whether either value is usable.
type streamFallback struct {
	sampleRate int
	channels   int
}

// known reports whether the fallback carries any usable value.
func (f streamFallback) known() bool { return f.sampleRate > 0 || f.channels > 0 }

// registrySourceByConnection looks up a running source by its connection string,
// returning (nil, false) when the engine or its registry is not yet wired (for
// example a minimal service constructed in a unit test). It lets the probe
// fallback consult the live registry without assuming the engine is present.
func (p *AudioPipelineService) registrySourceByConnection(connStr string) (*audiocore.AudioSource, bool) {
	if p.engine == nil {
		return nil, false
	}
	registry := p.engine.Registry()
	if registry == nil {
		return nil, false
	}
	return registry.GetByConnection(connStr)
}

// captureStreamFallback snapshots a running source's last known probed sample
// rate and channel count, keyed by its connection string, for use as a
// probe-failure fallback. RestartSource must call it BEFORE removing the source,
// because buildSourceConfigsWithModels re-probes after the source is gone from
// the registry and would otherwise lose the true rate on a transient
// reconnect-time probe failure (#4350). Returns a non-nil map that is empty when
// the source is unknown or carries no usable values.
func (p *AudioPipelineService) captureStreamFallback(connStr string) map[string]streamFallback {
	fallback := make(map[string]streamFallback, 1)
	if src, ok := p.registrySourceByConnection(connStr); ok {
		if fb := (streamFallback{sampleRate: src.SourceSampleRate, channels: src.SourceChannels}); fb.known() {
			fallback[connStr] = fb
		}
	}
	return fallback
}

// captureAllStreamFallbacks snapshots the last known probed parameters of every
// currently registered source, keyed by connection string. restartAudioCapture
// must call it BEFORE removeAllSources, because the full restart empties the
// registry before setupAudioSources re-probes; without the snapshot a transient
// probe failure during the restart would collapse every high-rate source to the
// 48 kHz target and downmix channel-selected sources (#4350). Returns a non-nil
// map that omits sources with no usable values.
func (p *AudioPipelineService) captureAllStreamFallbacks() map[string]streamFallback {
	if p.engine == nil {
		return make(map[string]streamFallback)
	}
	registry := p.engine.Registry()
	if registry == nil {
		return make(map[string]streamFallback)
	}
	sources := registry.List()
	fallback := make(map[string]streamFallback, len(sources))
	for _, src := range sources {
		fb := streamFallback{sampleRate: src.SourceSampleRate, channels: src.SourceChannels}
		if !fb.known() {
			continue
		}
		// List() returns safe copies with the connection string cleared, so read
		// the raw string by ID to key the fallback the way the rebuilt configs
		// look it up.
		if connStr, ok := registry.ConnectionStringByID(src.ID); ok {
			fallback[connStr] = fb
		}
	}
	return fallback
}

// buildSourceConfigsWithModels constructs audiocore.SourceConfig entries from
// the current settings, paired with their configured model IDs.
//
// fallbackSources maps a stream connection string to that stream's previously
// known probed parameters, consulted only when a fresh probe fails (returns 0).
// RTSP probes transiently fail while the upstream is mid-reconnect; without a
// fallback the config would collapse to the 48 kHz target and silently resample
// away a high-rate source (e.g. an ultrasonic bat mic), and would zero the source
// channel count so a left/right channel selection silently downmixes, until a
// full container restart (#4350). Callers that still have the running source in
// the registry may pass nil, in which case the live registry supplies the
// fallback; RestartSource removes the source before building, so it captures the
// parameters first and passes them here.
func (p *AudioPipelineService) buildSourceConfigsWithModels(fallbackSources map[string]streamFallback) []sourceConfigWithModels {
	return p.buildSourceConfigs(fallbackSources, true)
}

// buildSourceConfigs builds the desired source configs. With probeStreams false it
// skips the stream probes and the probe-failure logging: the configs then carry
// the same sources and model assignments with fallback stream parameters, which
// is all cadence planning reads, and no stream is contacted.
func (p *AudioPipelineService) buildSourceConfigs(fallbackSources map[string]streamFallback, probeStreams bool) []sourceConfigWithModels {
	settings := conf.Setting()
	var result []sourceConfigWithModels

	// Collect enabled streams so we can iterate twice: once for probing,
	// once for building configs. EnabledStreams() returns an iterator;
	// preallocate using the parent slice length as an upper bound.
	enabledStreams := make([]*conf.StreamConfig, 0, len(settings.Realtime.RTSP.Streams))
	for _, stream := range settings.Realtime.RTSP.EnabledStreams() {
		enabledStreams = append(enabledStreams, stream)
	}

	// Probe all streams concurrently to discover actual sample rates and
	// channel counts. This lets us skip FFmpeg resampling when the source
	// already matches the target, detect sub-48 kHz sources that need
	// upsampling, and pass channel info for the channel selection filter.
	var probeResults map[string]streamProbeResult
	if probeStreams {
		probeResults = p.probeAllStreams(enabledStreams)
	}

	// RTSP streams.
	for _, stream := range enabledStreams {
		probe := probeResults[stream.URL]
		minSourceRate := minSourceSampleRate(stream.Models)
		isBat := minSourceRate > 0

		// On a failed or partial probe fall back to this connection's last known
		// parameters so a transient reconnect-time probe failure does not silently
		// drop the stream to the 48 kHz target and resample away its high-frequency
		// content, nor zero the channel count so a left/right selection silently
		// downmixes (#4350). The sample rate and channel count are recovered
		// independently: a probe reporting a valid rate but no channel count still
		// recovers the channels, and vice versa. The caller-supplied map (used by
		// RestartSource and restartAudioCapture, which remove sources before
		// building) takes precedence over the live registry (used by
		// reconfigure/startup while sources are still registered).
		var fb streamFallback
		if probe.sampleRate == 0 || probe.channels == 0 {
			fb = fallbackSources[stream.URL]
			if !fb.known() {
				if src, ok := p.registrySourceByConnection(stream.URL); ok {
					fb = streamFallback{sampleRate: src.SourceSampleRate, channels: src.SourceChannels}
				}
			}
		}

		sourceSampleRate, sampleRate, retained, escalate := resolveStreamSampleRates(
			probe.sampleRate, fb.sampleRate, conf.SampleRate, isBat)

		sourceChannels, channelsRetained := resolveStreamChannels(probe.channels, fb.channels)

		// Emit the escalation error first: it is the "no known rate for a high
		// sample rate model" alarm and must not be masked by a channel-only
		// retention warning. escalate requires no rate fallback, so it never
		// coincides with a retained rate.
		switch {
		case !probeStreams:
			// No probe ran, so a fallback is expected and nothing failed.
		case escalate:
			// Carry the channel-retention state even on the escalation path: the
			// rate is lost, but a channel count may still have been recovered, and
			// that recovery must not be silent (the exact class of hidden behavior
			// this change surfaces).
			GetLogger().Error("stream probe failed with no previously known sample rate; high sample rate model audio will be resampled to the target rate until the source is re-probed",
				logger.String("stream", stream.Name),
				logger.Int("target_sample_rate", conf.SampleRate),
				logger.Int("channels", sourceChannels),
				logger.Bool("channels_retained", channelsRetained),
				logger.String("operation", "probe_stream"))
		case retained || channelsRetained:
			GetLogger().Warn("stream probe failed on reconnect; retaining last known stream parameters to avoid silent resampling",
				logger.String("stream", stream.Name),
				logger.Int("sample_rate", sourceSampleRate),
				logger.Bool("sample_rate_retained", retained),
				logger.Int("channels", sourceChannels),
				logger.Bool("channels_retained", channelsRetained),
				logger.String("operation", "probe_stream"))
		}
		if probeStreams && isBat && sourceSampleRate > 0 && sourceSampleRate < minSourceRate {
			GetLogger().Warn("stream sample rate below bat model minimum",
				logger.String("stream", stream.Name),
				logger.Int("sample_rate", sourceSampleRate),
				logger.Int("minimum", minSourceRate),
				logger.String("operation", "probe_stream"))
		}

		result = append(result, sourceConfigWithModels{
			config: &audiocore.SourceConfig{
				DisplayName:               stream.Name,
				Type:                      audiocore.StreamTypeToSourceType(stream.Type),
				ConnectionString:          stream.URL,
				SampleRate:                sampleRate,
				SourceSampleRate:          sourceSampleRate,
				SourceSampleRateEstimated: retained,
				BitDepth:                  conf.BitDepth,
				Channels:                  1,
				SourceChannels:            sourceChannels,
				ChannelMode:               string(stream.ChannelMode),
				MediaMode:                 string(stream.MediaMode),
				Transport:                 rtspStreamTransport(stream, &settings.Realtime.RTSP),
				Gain:                      stream.Gain,
			},
			modelIDs: stream.Models,
		})
	}

	// Collect the connection strings of ALL configured rtsp.streams (enabled AND
	// disabled), so a stream URL misconfigured under audio.sources does not
	// overwrite the rtsp.streams config: reconfigureChangedSources dedups the
	// desired configs by connection string, and the audio.sources copy is
	// appended later, so without this guard it would win. The rtsp.streams entry
	// must win. Disabled streams are included so a duplicate under audio.sources
	// is suppressed rather than silently re-enabling a stream the user turned off.
	streamConns := make(map[string]struct{}, len(settings.Realtime.RTSP.Streams))
	for i := range settings.Realtime.RTSP.Streams {
		streamConns[strings.TrimSpace(settings.Realtime.RTSP.Streams[i].URL)] = struct{}{}
	}

	// Local audio cards and any stream URLs misconfigured under audio.sources.
	for i := range settings.Realtime.Audio.Sources {
		src := &settings.Realtime.Audio.Sources[i]
		// Trim once so type detection, the dedup key, and the registered
		// connection string all see the same value: audiocore.StreamSourceType
		// matches scheme prefixes without trimming, so incidental whitespace
		// would otherwise misclassify a stream URL as an ALSA device.
		device := strings.TrimSpace(src.Device)
		if device == "" {
			continue
		}
		sampleRate := conf.EffectiveSampleRate(src.SampleRate)

		// Default to an ALSA audio card; promote to a stream type only when the
		// device is actually a network stream URL. This keeps a misplaced
		// stream URL from being opened as an ALSA device (which fails and
		// breaks live audio) even before the config migration relocates it.
		sourceType := audiocore.SourceTypeAudioCard
		// transport stays empty for ALSA cards; a misplaced RTSP/RTMP stream URL
		// resolves to the global default so the built config carries the same
		// concrete value the engine will use (audio.sources has no per-stream field).
		transport := ""
		if streamType, isStream := audiocore.StreamSourceType(device); isStream {
			if _, dup := streamConns[device]; dup {
				// Already produced from rtsp.streams; skip the duplicate so the
				// proper rtsp.streams config wins the connection-keyed dedup.
				continue
			}
			sourceType = streamType
			if streamType == audiocore.SourceTypeRTSP || streamType == audiocore.SourceTypeRTMP {
				transport = settings.Realtime.RTSP.ResolveTransport("")
			}
		}

		result = append(result, sourceConfigWithModels{
			config: &audiocore.SourceConfig{
				DisplayName:      src.Name,
				Type:             sourceType,
				ConnectionString: device,
				SampleRate:       sampleRate,
				BitDepth:         conf.BitDepth,
				Channels:         1,
				Transport:        transport,
				Gain:             src.Gain,
			},
			modelIDs: src.Models,
		})
	}

	return result
}

// minSourceSampleRate returns the highest minimum source capture rate
// (Spec.MinRawSampleRate) among the registry entries the given config-level
// model IDs resolve to, or 0 when none of them requires high sample rate audio.
// A stream that feeds several such models must meet the strictest minimum.
func minSourceSampleRate(modelIDs []string) int {
	minRate := 0
	for _, configID := range modelIDs {
		registryID, ok := classifier.ResolveConfigModelID(configID)
		if !ok {
			continue
		}
		if info, exists := classifier.ModelRegistry[registryID]; exists {
			minRate = max(minRate, info.Spec.MinRawSampleRate)
		}
	}
	return minRate
}

// resolveStreamSampleRates decides the source and output sample rates for a
// stream config from a fresh probe result and a fallback rate to use when the
// probe failed.
//
// A probe returns probeRate 0 on failure. RTSP probes transiently fail while the
// upstream is mid-reconnect; falling back to targetRate would silently resample a
// high-rate source (e.g. a 250 kHz ultrasonic bat mic) down to 48 kHz and keep it
// there across restarts until a full container restart (#4350). When the probe
// failed and a positive fallbackRate is known, that rate is reused so the
// pipeline keeps the correct geometry (retained=true).
//
// outputRate is the target rate, raised to the source rate only for bat models,
// which analyse at the source's native high rate; other models always analyse at
// targetRate and rely on downstream resampling.
//
// escalate reports a genuine loss: the probe failed, no fallback was available,
// and the stream uses a high-sample-rate (bat) model, so its audio will be
// resampled to targetRate until a successful re-probe. Callers should log this.
func resolveStreamSampleRates(probeRate, fallbackRate, targetRate int, isBatModel bool) (sourceRate, outputRate int, retained, escalate bool) {
	sourceRate = probeRate
	if sourceRate == 0 && fallbackRate > 0 {
		sourceRate = fallbackRate
		retained = true
	}
	outputRate = targetRate
	if isBatModel && sourceRate > targetRate {
		outputRate = sourceRate
	}
	escalate = probeRate == 0 && !retained && isBatModel
	return sourceRate, outputRate, retained, escalate
}

// resolveStreamChannels decides the source channel count for a stream config
// from a fresh probe result and a fallback count to use when the probe reported
// no channels. Recovering the channel count on a probe failure keeps a left/right
// channel selection from silently downmixing, because appendChannelArgs only
// applies the pan filter when the source has more than one channel (#4350).
// channelsRetained reports whether the fallback was used.
func resolveStreamChannels(probeChannels, fallbackChannels int) (sourceChannels int, channelsRetained bool) {
	sourceChannels = probeChannels
	if sourceChannels == 0 && fallbackChannels > 0 {
		sourceChannels = fallbackChannels
		channelsRetained = true
	}
	return sourceChannels, channelsRetained
}

// probeAllStreams probes all streams concurrently to discover their actual
// sample rates and channel counts. Returns a map from stream URL to probe
// result. A zero-valued result means the probe failed (the caller should
// treat unknown values conservatively).
func (p *AudioPipelineService) probeAllStreams(streams []*conf.StreamConfig) map[string]streamProbeResult {
	if len(streams) == 0 {
		return nil
	}

	type result struct {
		url   string
		probe streamProbeResult
	}

	results := make(chan result, len(streams))
	var wg sync.WaitGroup
	for _, s := range streams {
		wg.Go(func() {
			results <- result{
				url:   s.URL,
				probe: p.probeStreamSampleRate(s.URL, s.Name),
			}
		})
	}
	wg.Wait()
	close(results)

	probes := make(map[string]streamProbeResult, len(streams))
	for r := range results {
		probes[r.url] = r.probe
	}
	return probes
}

// streamProbeResult holds the sample rate and channel count discovered by
// probing a stream. Zero values mean the probe failed or the field is unknown.
type streamProbeResult struct {
	sampleRate int
	channels   int
}

// probeStreamSampleRate uses ffprobe to discover the actual sample rate of a
// stream. Returns a zero-valued result on failure so the caller can distinguish
// "unknown" from "actually 48 kHz" and apply conservative resampling.
func (p *AudioPipelineService) probeStreamSampleRate(url, name string) streamProbeResult {
	log := GetLogger()

	info, err := ffmpeg.ProbeStreamInfo(context.Background(), url)
	if err != nil {
		log.Warn("stream probe failed, FFmpeg will resample to ensure correct rate",
			logger.String("stream", name),
			logger.Error(err),
			logger.String("operation", "probe_stream"))
		return streamProbeResult{}
	}

	log.Info("probed stream audio properties",
		logger.String("stream", name),
		logger.Int("sample_rate", info.SampleRate),
		logger.String("codec", info.Codec),
		logger.Int("channels", info.Channels),
		logger.String("operation", "probe_stream"))

	if info.Channels > 1 {
		log.Warn("stream sends multi-channel audio; FFmpeg will downmix to mono but phase differences between channels can cause comb filtering that reduces detection accuracy. Configure the source to send mono if possible.",
			logger.String("stream", name),
			logger.Int("channels", info.Channels),
			logger.String("operation", "probe_stream"))
	}

	if ffmpeg.IsLossyCodec(info.Codec) {
		log.Warn("stream uses lossy codec that destroys ultrasonic content",
			logger.String("stream", name),
			logger.String("codec", info.Codec),
			logger.String("operation", "probe_stream"))
	}

	return streamProbeResult{sampleRate: info.SampleRate, channels: info.Channels}
}

// buildMonitorConfigs builds the map[sourceID][]monitorConfig needed by
// UpdateMonitors. It resolves per-source model IDs to full ModelInfo so that
// monitorConfig gets the correct spec (sample rate + clip length).
func (p *AudioPipelineService) buildMonitorConfigs(sourceModelMap map[string][]string, sourceIDs []string) map[string][]monitorConfig {
	loadedModels := loadedModelMap(p.bnAnalyzer.BirdNET())
	defaultTargets := p.bnAnalyzer.BirdNET().DefaultTargets()
	result := make(map[string][]monitorConfig, len(sourceIDs))

	for _, sid := range sourceIDs {
		// Resolve config-level model IDs to ModelInfo entries.
		var infos []classifier.ModelInfo
		for _, configID := range sourceModelMap[sid] {
			registryID, known := classifier.ResolveConfigModelID(configID)
			if !known {
				continue
			}
			if info, loaded := loadedModels[registryID]; loaded {
				infos = append(infos, info)
			}
		}
		if len(infos) == 0 {
			infos = fallbackTargets(sourceModelMap[sid], defaultTargets)
		}

		configs := make([]monitorConfig, len(infos))
		for i := range infos {
			configs[i] = buildMonitorConfig(sid, &infos[i])
		}
		result[sid] = configs
	}

	return result
}

// deallocateStaleAnalysisBuffers removes analysis buffers for models that are
// no longer in the desired set. The desiredSet should be pre-built via
// resolveDesiredModelSet to ensure consistent filtering with the change
// detection in sourceModelsChanged.
func deallocateStaleAnalysisBuffers(bufMgr *buffer.Manager, sourceID string, desiredSet map[string]bool) {
	for modelID := range bufMgr.AnalysisBuffers(sourceID) {
		if !desiredSet[modelID] {
			bufMgr.DeallocateAnalysis(sourceID, modelID)
		}
	}
}

// resolveModelTargets converts config-level model IDs to ModelTarget entries
// using the loaded model registry. Unknown or unloaded models are skipped with a
// warning log, and reported to the caller through skipped so the omission can be
// surfaced to the user instead of only reaching a log file.
func resolveModelTargets(configModelIDs []string, loadedModels map[string]classifier.ModelInfo) (targets []classifier.ModelInfo, skipped []string) {
	return matchModelTargets(configModelIDs, loadedModels, func(configID, registryID string, known bool) {
		if !known {
			GetLogger().Warn("unknown model ID in source config, skipping",
				logger.String("config_id", configID))
			return
		}
		GetLogger().Warn("model configured for source but not loaded",
			logger.String("config_id", configID),
			logger.String("registry_id", registryID))
	})
}

// matchModelTargets is the pure matching behind resolveModelTargets. onSkip, when
// non-nil, is called for each skipped config ID with its resolved registry ID and
// whether the ID is a known model; the planner passes nil so planning does not
// repeat the warnings.
func matchModelTargets(configModelIDs []string, loadedModels map[string]classifier.ModelInfo, onSkip func(configID, registryID string, known bool)) (targets []classifier.ModelInfo, skipped []string) {
	if len(configModelIDs) == 0 {
		return nil, nil
	}
	targets = make([]classifier.ModelInfo, 0, len(configModelIDs))
	for _, configID := range configModelIDs {
		registryID, known := classifier.ResolveConfigModelID(configID)
		if !known {
			if onSkip != nil {
				onSkip(configID, registryID, false)
			}
			skipped = append(skipped, configID)
			continue
		}
		info, loaded := loadedModels[registryID]
		if !loaded {
			if onSkip != nil {
				onSkip(configID, registryID, true)
			}
			skipped = append(skipped, configID)
			continue
		}
		targets = append(targets, info)
	}
	return targets, skipped
}

// modelRegistrationReport groups the per-source registration result that
// reportUnregisteredModels inspects. mm stays a separate dependency parameter; grouping
// the source and result payload keeps the call within the >3-parameters convention and
// prevents positional-argument mistakes as this lifecycle payload grows.
type modelRegistrationReport struct {
	sourceID   string
	sourceName string
	skipped    []string               // config IDs that did not resolve/load
	resolved   []classifier.ModelInfo // models the source assigns that did resolve
	allocated  map[string]bool        // registry IDs whose analysis buffer was allocated
}

// reportUnregisteredModels raises a user-visible notification for models that a
// source's configuration assigns but which will not receive its audio, either
// because they never loaded (skipped) or because their analysis buffer could
// not be allocated (absent from allocated).
//
// A model with a gallery download or reinstall in flight is intentionally NOT
// reported: a reinstall unloads the model and only then downloads (minutes) and
// reloads, so the debounced reconfigure runs while the model is legitimately
// absent. Reporting it would raise a false "not analyzing" alarm and, worse, arm
// the suppression window against a genuine failure in the same period.
//
// The shortfall is otherwise silent: detection keeps working for the models that
// did register, so nothing looks broken, and the only trace is a warning in a
// log file. Users have lost a model for days this way (GitHub #4201, #4204).
func reportUnregisteredModels(mm *classifier.ModelManager, report *modelRegistrationReport) {
	notRegistered := unregisteredModelNames(mm, report.skipped, report.resolved, report.allocated)
	if len(notRegistered) > 0 {
		notifyModelsNotRegistered(report.sourceID, report.sourceName, notRegistered)
		return
	}
	// Every assigned model registered: clear any prior suppression window for this source
	// so a later failure re-notifies immediately rather than being silenced for the rest
	// of the 6h window (symmetric with the routeFailedLastPass recovery clear).
	clearModelNotRegistered(report.sourceID)
}

// unregisteredModelNames returns the display names of models that will not
// analyze this source, so the caller can tell the user which ones are affected.
//
// A model mid-download is omitted deliberately: a reinstall briefly leaves the
// model unregistered, and naming it there would report a genuine outage for what
// is a transient and self-resolving state, and would arm the renotify window
// against the real failure that might follow.
//
// Split out from reportUnregisteredModels so the selection is testable without a
// notification service: notifyModelsNotRegistered returns early when none is
// registered, which would otherwise make the decision unobservable.
func unregisteredModelNames(mm *classifier.ModelManager, skipped []string, resolved []classifier.ModelInfo, allocated map[string]bool) []string {
	notRegistered := make([]string, 0, len(skipped)+len(resolved))
	for _, s := range skipped {
		if modelIsDownloading(mm, s) {
			continue
		}
		notRegistered = append(notRegistered, modelDisplayName(s))
	}
	for i := range resolved {
		if allocated[resolved[i].ID] {
			continue
		}
		if modelIsDownloading(mm, resolved[i].ID) {
			continue
		}
		notRegistered = append(notRegistered, modelDisplayName(resolved[i].ID))
	}
	return notRegistered
}

// modelDisplayName resolves a config ID or registry ID to the user-facing model
// name (the same name the path-reconcile notification uses), so the
// not-analyzing notification and its suppression key use ONE namespace rather
// than mixing config IDs (from skipped) with registry IDs (from resolved).
func modelDisplayName(modelID string) string {
	registryID, ok := classifier.ResolveConfigModelID(modelID)
	if !ok {
		// modelID was not a config alias; treat it as an already-resolved registry ID.
		registryID = modelID
	}
	if info, ok := classifier.ModelRegistry[registryID]; ok && info.Name != "" {
		return info.Name
	}
	return modelID
}

// modelIsDownloading reports whether the model identified by modelID (a config
// ID such as "perch_v2", or an already-resolved registry ID) has a gallery
// download or reinstall in progress. A registry ID can back several catalog
// entries (regional or hardware variants), and the download map is keyed by the
// installed entry's catalog ID, so every catalog entry for the registry ID is
// checked.
func modelIsDownloading(mm *classifier.ModelManager, modelID string) bool {
	if mm == nil {
		return false
	}
	registryID, ok := classifier.ResolveConfigModelID(modelID)
	if !ok {
		// modelID was not a config alias; treat it as an already-resolved registry ID.
		registryID = modelID
	}
	catalog := classifier.ActiveCatalog()
	for i := range catalog {
		// Suppress the not-analyzing alarm only while a download is genuinely in
		// progress. A FAILED state lingers for failedStateRetention so SSE pollers
		// can see it, but the model is NOT analyzing during that window, so a
		// non-nil-but-failed state must not be read as "still downloading".
		if catalog[i].RegistryID == registryID && mm.GetDownloadState(catalog[i].ID).IsActive() {
			return true
		}
	}
	return false
}

// startWeatherPolling initializes and starts the weather polling routine.
func (p *AudioPipelineService) startWeatherPolling(metrics *observability.Metrics) {
	weatherService, err := weather.NewService(p.settings, p.dbService.DataStore(), metrics.Weather)
	if err != nil {
		// ErrWeatherDisabled is expected when provider is empty/unrecognized
		if errors.Is(err, weather.ErrWeatherDisabled) {
			return
		}
		GetLogger().Error("failed to initialize weather service",
			logger.Error(err),
			logger.String("operation", "initialize_weather_service"))
		return
	}

	weather.RegisterService(weatherService)

	p.wg.Go(func() {
		weatherService.StartPolling(p.done)
		weather.UnregisterService()
	})
}

// exportDirState classifies the clip export directory for a cleanup pass.
type exportDirState int

const (
	// exportDirUsable means the path exists and is a directory: run cleanup.
	exportDirUsable exportDirState = iota
	// exportDirMissing means the path does not exist. This is the benign default
	// when audio export is disabled (the directory is created lazily on the first
	// clip save) or when a Docker clips volume is unmounted.
	exportDirMissing
	// exportDirBad means the path could not be stat-ed (permissions, I/O) or exists
	// but is not a directory: an unexpected condition worth surfacing.
	exportDirBad
)

// classifyExportDir reports whether the clip export directory at path is usable
// for a cleanup pass. It mirrors the guard used by ReconcileClipOrphansPass
// (missing or non-directory paths are skipped) so the two cleanup tasks agree on
// what counts as a valid export directory. The returned error is the underlying
// os.Stat error when one occurred (nil for a path that exists but is not a
// directory), so the caller can include it in a diagnostic log.
func classifyExportDir(path string) (exportDirState, error) {
	info, err := os.Stat(path)
	switch {
	case err != nil && os.IsNotExist(err):
		return exportDirMissing, err
	case err != nil:
		return exportDirBad, err
	case !info.IsDir():
		return exportDirBad, nil
	default:
		return exportDirUsable, nil
	}
}

// clipCleanupStartupDelay is the wait before the first cleanup run after
// startup (capped at the check interval). It differs from clipReconcileStartupDelay
// so the two boot-time scans of the export tree do not coincide.
const clipCleanupStartupDelay = 5 * time.Minute

// clipCleanupFollowUpDelay is the wait before the next run when a run stopped
// on its time budget with work left, or on a settings change (capped at the check interval).
const clipCleanupFollowUpDelay = 1 * time.Minute

// cleanupInterval returns the configured cleanup check interval, read from the
// live settings so a change takes effect before the next wait.
func cleanupInterval() time.Duration {
	interval := conf.Setting().Realtime.Audio.Export.Retention.CheckInterval
	if interval <= 0 {
		interval = conf.DefaultCleanupCheckInterval
	}
	return time.Duration(interval) * time.Minute
}

// nextCleanupDelay returns the wait before the next cleanup run: a short startup
// delay for the first run, a short follow-up delay after a run that left work,
// otherwise the full interval. Neither short delay exceeds the interval.
func nextCleanupDelay(first, moreWork bool, interval time.Duration) time.Duration {
	switch {
	case first:
		return min(clipCleanupStartupDelay, interval)
	case moreWork:
		return min(clipCleanupFollowUpDelay, interval)
	default:
		return interval
	}
}

// clipCleanupMonitor monitors the database and deletes clips that meet the retention policy.
// The first run starts after clipCleanupStartupDelay (or the check interval when
// that is shorter). After a run that asked for a follow-up (CleanupResult.MoreWork), the next starts after
// clipCleanupFollowUpDelay; otherwise after the check interval.
func clipCleanupMonitor(quitChan chan struct{}, dataStore datastore.Interface) {
	log := GetLogger()

	// Read initial interval for the startup log message.
	retention := conf.Setting().Realtime.Audio.Export.Retention
	checkInterval := retention.CheckInterval
	if checkInterval <= 0 {
		checkInterval = conf.DefaultCleanupCheckInterval
	}
	log.Info("clip cleanup monitor initialized",
		logger.String("policy", retention.Policy),
		logger.Int("check_interval_minutes", checkInterval),
		logger.String("operation", "clip_cleanup_init"))

	deps := defaultClipCleanupDeps()
	runClipCleanupLoop(quitChan, reconcileMonitorWait,
		func() bool { return runClipCleanupPass(quitChan, dataStore, &deps) },
		cleanupInterval)
}

// runClipCleanupLoop is the scheduling loop of clipCleanupMonitor. It waits with
// wait, runs pass, and picks the next delay with nextCleanupDelay from pass's
// result and a fresh interval() read, so a hot-reloaded interval applies to the
// next wait. It returns when wait reports that quit closed.
func runClipCleanupLoop(quitChan <-chan struct{}, wait func(<-chan struct{}, time.Duration) bool,
	pass func() (moreWork bool), interval func() time.Duration) {
	delay := nextCleanupDelay(true, false, interval())
	for {
		if !wait(quitChan, delay) {
			GetLogger().Debug("clip cleanup monitor stopped",
				logger.String("operation", "clip_cleanup_stop"))
			return
		}
		moreWork := pass()
		delay = nextCleanupDelay(false, moreWork, interval())
	}
}

// clipCleanupDeps holds the diskmanager calls a cleanup pass makes, so tests can
// replace them.
type clipCleanupDeps struct {
	ageCleanup      func(quit <-chan struct{}, db diskmanager.Interface) diskmanager.CleanupResult
	usageCleanup    func(quit <-chan struct{}, db diskmanager.Interface) diskmanager.CleanupResult
	shouldSkipUsage func(retention *conf.RetentionSettings, baseDir string) (skip bool, utilization int, err error)
}

// defaultClipCleanupDeps returns the production diskmanager calls.
func defaultClipCleanupDeps() clipCleanupDeps {
	return clipCleanupDeps{
		ageCleanup:      diskmanager.AgeBasedCleanup,
		usageCleanup:    diskmanager.UsageBasedCleanup,
		shouldSkipUsage: diskmanager.ShouldSkipUsageBasedCleanup,
	}
}

// runClipCleanupPass runs one retention cleanup pass for the current policy. It
// returns true when the run asked for a follow-up (CleanupResult.MoreWork), so the
// monitor schedules the next run soon.
func runClipCleanupPass(quitChan <-chan struct{}, dataStore datastore.Interface, deps *clipCleanupDeps) (moreWork bool) {
	log := GetLogger()

	currentSettings := conf.Setting()
	exportCfg := currentSettings.Realtime.Audio.Export
	currentPolicy := exportCfg.Retention.Policy

	// Re-checked every pass (not just at Start()) so toggling
	// retention off/on via the web UI takes effect without a restart.
	if currentPolicy == policyNone {
		log.Debug("skipping clip cleanup: retention policy is none",
			logger.String("operation", "clip_cleanup_skip"))
		return false
	}

	if strings.TrimSpace(exportCfg.Path) == "" {
		log.Debug("skipping clip cleanup: export path not configured",
			logger.String("operation", "clip_cleanup_skip"))
		return false
	}

	// Skip the pass when the export directory is not a usable directory.
	// When audio export is disabled the directory is never created (it is
	// made lazily on the first clip save), and in Docker the clips volume
	// may be unmounted. Without this guard the usage-based path below calls
	// GetDiskUsage against a missing directory and warns on every interval.
	// The check runs each pass so re-enabling export (which recreates
	// the directory) resumes cleanup without a restart. The DB reconcile
	// crawler is a separate task that must run regardless of export state.
	switch state, statErr := classifyExportDir(exportCfg.Path); state {
	case exportDirMissing:
		// Benign default state when export is off: log at Debug and skip.
		log.Debug("skipping clip cleanup: export directory does not exist",
			logger.String("path", exportCfg.Path),
			logger.Error(statErr),
			logger.String("operation", "clip_cleanup_skip"))
		return false
	case exportDirBad:
		// Genuine access failure or a non-directory path: log at Warn so a
		// real misconfiguration still surfaces. statErr is nil when the path
		// exists but is not a directory.
		fields := []logger.Field{
			logger.String("path", exportCfg.Path),
			logger.String("operation", "clip_cleanup_skip"),
		}
		if statErr != nil {
			fields = append(fields, logger.Error(statErr))
		}
		log.Warn("skipping clip cleanup: export path is not a usable directory", fields...)
		return false
	case exportDirUsable:
		// Fall through to run the cleanup pass.
	}

	log.Info("starting clip cleanup task",
		logger.String("timestamp", time.Now().Format(time.RFC3339)),
		logger.String("policy", currentPolicy),
		logger.String("operation", "clip_cleanup_task"))

	if currentPolicy == "age" {
		result := deps.ageCleanup(quitChan, dataStore)
		if result.Err != nil {
			log.Error("age-based cleanup failed",
				logger.Error(result.Err),
				logger.String("operation", "age_based_cleanup"))
		} else {
			log.Info("age-based cleanup completed",
				logger.Int("clips_removed", result.ClipsRemoved),
				logger.Int("disk_utilization_percent", result.DiskUtilization),
				logger.Bool("more_work", result.MoreWork),
				logger.String("operation", "age_based_cleanup"))
		}
		return result.MoreWork
	}

	if currentPolicy == "usage" {
		currentRetention := exportCfg.Retention
		baseDir := exportCfg.Path

		skip, utilization, err := deps.shouldSkipUsage(&currentRetention, baseDir)
		if err != nil {
			log.Warn("failed to check disk usage",
				logger.Error(err),
				logger.Bool("continuing_with_cleanup", true),
				logger.String("operation", "usage_based_cleanup"))
		} else if skip {
			log.Debug("disk usage below threshold, skipping cleanup",
				logger.Int("disk_utilization_percent", utilization),
				logger.String("operation", "usage_based_cleanup"))
			return false
		}

		result := deps.usageCleanup(quitChan, dataStore)
		if result.Err != nil {
			log.Error("usage-based cleanup failed",
				logger.Error(result.Err),
				logger.String("operation", "usage_based_cleanup"))
		} else {
			log.Info("usage-based cleanup completed",
				logger.Int("clips_removed", result.ClipsRemoved),
				logger.Int("disk_utilization_percent", result.DiskUtilization),
				logger.Bool("more_work", result.MoreWork),
				logger.String("operation", "usage_based_cleanup"))
		}
		return result.MoreWork
	}

	return false
}

// cleanupHLSWithTimeout runs HLS cleanup asynchronously with a timeout to prevent blocking shutdown
func cleanupHLSWithTimeout(ctx context.Context) {
	// Create a channel to signal completion
	cleanupDone := make(chan error, 1)

	// Run cleanup in a goroutine
	go func() {
		defer func() {
			if r := recover(); r != nil {
				GetLogger().Error("panic during HLS cleanup",
					logger.Any("panic", r))
				cleanupDone <- errors.Newf("panic during HLS cleanup: %v", r).
					Component("analysis.audio_pipeline").
					Category(errors.CategorySystem).
					Context("operation", "hls_cleanup_panic").
					Priority(errors.PriorityCritical).
					Build()
			}
		}()
		cleanupDone <- cleanupHLSStreamingFiles()
	}()

	cleanupCtx, cancel := context.WithTimeout(ctx, hlsCleanupTimeout)
	defer cancel()

	log := GetLogger()
	select {
	case err := <-cleanupDone:
		if err != nil {
			log.Warn("failed to clean up HLS streaming files",
				logger.Error(err),
				logger.String("operation", "cleanup_hls_files"))
		}
	case <-cleanupCtx.Done():
		log.Warn("HLS cleanup timeout exceeded, continuing shutdown",
			logger.Duration("timeout", hlsCleanupTimeout),
			logger.String("operation", "cleanup_hls_files"))
	}
}

// cleanupHLSStreamingFiles removes any leftover HLS streaming files and directories
// from previous runs of the application to avoid accumulation of unused files.
func cleanupHLSStreamingFiles() error {
	log := GetLogger()
	// Get the HLS directory where all streaming files are stored
	hlsDir, err := conf.GetHLSDirectory()
	if err != nil {
		return errors.New(err).
			Component("analysis.audio_pipeline").
			Category(errors.CategoryConfiguration).
			Context("operation", "get_hls_directory").
			Build()
	}

	// Check if the directory exists
	_, err = os.Stat(hlsDir)
	if os.IsNotExist(err) {
		// Directory doesn't exist yet, nothing to clean up
		return nil
	} else if err != nil {
		return errors.New(err).
			Component("analysis.audio_pipeline").
			Category(errors.CategoryFileIO).
			Context("operation", "check_hls_directory").
			Context("hls_dir", hlsDir).
			Build()
	}

	// Read the directory entries
	entries, err := os.ReadDir(hlsDir)
	if err != nil {
		return errors.New(err).
			Component("analysis.audio_pipeline").
			Category(errors.CategoryFileIO).
			Context("operation", "read_hls_directory").
			Context("hls_dir", hlsDir).
			Build()
	}

	var cleanupErrors []string

	// Remove all stream directories
	for _, entry := range entries {
		if entry.IsDir() && strings.HasPrefix(entry.Name(), "stream_") {
			path := filepath.Join(hlsDir, entry.Name())
			log.Info("removing HLS stream directory",
				logger.String("path", path),
				logger.String("operation", "cleanup_hls_files"))

			// Remove the directory and all its contents.
			// Retry once on "directory not empty" to handle the race where
			// a concurrent HLS writer creates a file between RemoveAll's
			// internal traversal and the final parent unlink.
			if err := os.RemoveAll(path); err != nil {
				if errors.Is(err, syscall.ENOTEMPTY) {
					time.Sleep(100 * time.Millisecond)
					err = os.RemoveAll(path)
				}
				if err != nil {
					log.Warn("failed to remove HLS stream directory",
						logger.String("path", path),
						logger.Error(err),
						logger.String("operation", "cleanup_hls_files"))
					cleanupErrors = append(cleanupErrors, fmt.Sprintf("%s: %v", path, err))
				}
			}
		}
	}

	// Return a combined error if any cleanup operations failed
	if len(cleanupErrors) > 0 {
		return errors.Newf("failed to remove some HLS stream directories: %s", strings.Join(cleanupErrors, "; ")).
			Component("analysis.audio_pipeline").
			Category(errors.CategoryFileIO).
			Context("operation", "cleanup_hls_directories").
			Context("hls_dir", hlsDir).
			Context("failed_cleanup_count", len(cleanupErrors)).
			Build()
	}

	return nil
}

// logHLSCleanup logs the result of HLS cleanup operation consistently
func logHLSCleanup(err error) {
	log := GetLogger()
	if err != nil {
		log.Warn("failed to clean up HLS streaming files",
			logger.Error(err),
			logger.String("operation", "cleanup_hls_files"))
	} else {
		log.Info("cleaned up leftover HLS streaming files",
			logger.String("operation", "cleanup_hls_files"))
	}
}

// streamHealthLookup is the part of audiocore.StreamManager that
// streamRecoveryState needs.
type streamHealthLookup interface {
	StreamHealth(sourceID string) (*audiocore.StreamHealth, error)
}

// streamRecoveryState reports the stream producer's recovery intent for
// sourceID, for the liveness watchdog's RecoveryState callback. Sound-card
// sources are not tracked by the stream manager and the FFmpeg producer reports
// no intent, so a lookup miss returns RecoveryUnknown with a zero time, which
// takes the watchdog's legacy restart path.
func streamRecoveryState(mgr streamHealthLookup, sourceID string) (audiocore.RecoveryState, time.Time) {
	h, err := mgr.StreamHealth(sourceID)
	if err != nil || h == nil {
		return audiocore.RecoveryUnknown, time.Time{}
	}
	return h.Recovery, h.RecoveryEntered
}
