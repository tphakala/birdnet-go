<!--
  SystemInference - AI Models & Inference subpage.

  Consumes the GET /api/v2/system/inference snapshot, renders hardware and
  inference backends, and per-model cards with a latency sparkline, compute
  device, approximate host RAM, a schedule/paused indicator, an activity pulse,
  a "Last heard" table of recent detections, and attached audio sources. Live
  updates arrive over the existing metrics SSE stream (SSE first, polling
  fallback), and the page re-fetches the snapshot when the backend broadcasts a
  topology change. A periodic ~30s snapshot refresh keeps headline stats and
  recent detections current without reconnecting the SSE stream.

  The Audio pipeline card is intentionally hidden for now (see the template);
  the backend still returns snapshot.audio for a future refactor.

  snapshot.models is the single source of truth: series for models that are
  not in the current snapshot are ignored (orphan-safe), and missing or null
  fields degrade gracefully instead of crashing.

  @component
-->
<script lang="ts">
  import { pciLabel } from './gpuDrive';
  import { appState } from '$lib/stores/appState.svelte';
  import DriveMetrics from './DriveMetrics.svelte';
  import { t } from '$lib/i18n';
  import { api } from '$lib/utils/api';
  import { ReconnectingEventSource } from '$lib/utils/ReconnectingEventSource';
  import { loggers } from '$lib/utils/logger';
  import { connectionState } from '$lib/stores/connectionState.svelte';
  import { formatBytesCompact, formatNumber } from '$lib/utils/formatters';
  import { getLocalTimeString, formatLocalDateTime } from '$lib/utils/date';
  import { buildAppUrl } from '$lib/utils/urlHelpers';
  import Badge from '$lib/desktop/components/ui/Badge.svelte';
  import StatusPill from '$lib/desktop/components/ui/StatusPill.svelte';
  import Sparkline from '$lib/desktop/features/system/components/Sparkline.svelte';
  import InferenceSkeleton from '$lib/desktop/features/system/components/InferenceSkeleton.svelte';
  import {
    Brain,
    Binary,
    CircleX,
    CircuitBoard,
    Container,
    Cpu,
    Grid2x2,
    MemoryStick,
    Microchip,
    Server,
    Activity,
    Minus,
    Pause,
    MapPinOff,
    ShieldCheck,
    TriangleAlert,
  } from '@lucide/svelte';
  import { isContainerEnvironment } from '$lib/desktop/features/system/environment';
  import {
    ERROR_CLASS_GPU_FAULT,
    ERROR_CLASS_NON_FINITE,
    MODEL_HEALTH_FAILING,
  } from '$lib/desktop/features/system/inference.types';
  import type {
    InferenceStatusResponse,
    InferenceModel,
    InferenceLastDetection,
    InferenceVAD,
    BackendStatus,
    OpenVINOBackendStatus,
  } from '$lib/desktop/features/system/inference.types';
  import type { StatusVariant } from '$lib/desktop/components/ui/StatusPill.svelte';

  const logger = loggers.ui;

  // Maximum number of sparkline data points to retain per series.
  const MAX_HISTORY_POINTS = 60;

  /** The OpenVINO GPU device class as the status API lists it in backends.openvino.devices. */
  const OPENVINO_GPU_DEVICE = 'GPU';

  // Polling fallback interval in milliseconds (used when SSE is unavailable).
  const POLLING_INTERVAL_MS = 5000;

  // Snapshot endpoint and the topology-change SSE event name. The event string
  // must match the backend constant (system.inference_topology_changed).
  const INFERENCE_ENDPOINT = '/api/v2/system/inference';
  const TOPOLOGY_EVENT = 'system.inference_topology_changed';

  // Sparkline color, matching the existing system charts palette.
  const LATENCY_COLOR = '#3b82f6'; // blue

  // Interval for periodic snapshot-only refreshes (does not reconnect SSE).
  const SNAPSHOT_REFRESH_MS = 30000;

  // Conversions for spec display.
  const HZ_PER_KHZ = 1000;

  // Flat 0 baseline shown in the latency sparkline before real samples flow (the
  // chart needs >= 2 points to draw a line; an all-zeros series renders as a flat
  // line at the bottom). Used until the live series has at least two points.
  const EMPTY_SPARKLINE_BASELINE = [0, 0];

  // Tolerance (seconds) for treating the same species in two models' feeds as one
  // co-detection. Detection timestamps are per-model wall-clock at second
  // granularity, and models analyze different segment lengths, so co-detections of
  // one bird land a few seconds apart; this stays well under the per-species
  // throttle so it never matches two different occurrences within a model.
  const CO_DETECTION_TOLERANCE_SEC = 3;

  // Rows per column in the two-column Last-heard layout (backend retains 2x this).
  const LAST_HEARD_COLUMN_ROWS = 10;

  // Ties the compute-precision label to its sr-only description. Named because
  // aria-describedby and the target id must agree, and a literal repeated in two
  // places can drift apart silently: the reference just stops resolving, with no
  // error anywhere and nothing visible to a sighted reader.
  const FP16_HELP_ID = 'help-fp16';
  const HARDWARE_CAPABILITIES_HELP_ID = 'hw-capabilities-help';

  interface MetricPoint {
    timestamp: string;
    value: number;
  }

  interface MetricsHistoryResponse {
    metrics: Record<string, MetricPoint[]>;
  }

  // Snapshot of the current inference topology and stats.
  let snapshot = $state<InferenceStatusResponse | null>(null);
  let loading = $state(true);
  let error = $state<string | null>(null);

  // Per-series history keyed by the snapshot-provided metric key. Only keys
  // that belong to a current snapshot model are populated (orphan-safe).
  let seriesByKey = $state<Record<string, number[]>>({});

  // SSE connection reference.
  let metricsSSE: ReconnectingEventSource | null = null;

  // Polling fallback timeout reference.
  let pollingTimeout: ReturnType<typeof setTimeout> | null = null;

  // Component-level active flag shared between the lifecycle effect and the
  // async loaders, so a late resolve after unmount is a no-op.
  let componentActive = { current: false };

  // Generation counter for snapshot loads. Each loadSnapshot bumps it; in-flight
  // history/poll work checks it and bails if a newer load has started, so rapid
  // topology events cannot let a stale response overwrite newer state.
  let currentFetchId = 0;
  let refreshId = 0;

  // Append a value to a history array, keeping it capped at MAX_HISTORY_POINTS.
  function appendHistory(arr: number[], value: number): number[] {
    const next = [...arr, value];
    return next.length > MAX_HISTORY_POINTS ? next.slice(next.length - MAX_HISTORY_POINTS) : next;
  }

  // Collect the per-model metric keys we actually consume live: avgMs feeds the
  // latency sparkline, and throughput feeds the activity pulse (its own sparkline
  // was removed, but the series still drives "is inference happening"). RTF and
  // error-rate are rendered from the 30s snapshot (model.stats.*), not a live
  // series, so they are intentionally NOT subscribed. The audio queue-depth key
  // is also omitted while the Audio card is hidden (see the template). When there
  // are no models this returns '' and the caller falls through to polling.
  function metricKeysParam(): string {
    if (!snapshot) return '';
    const keys: string[] = [];
    for (const m of snapshot.models) {
      keys.push(m.metricKeys.avgMs, m.metricKeys.throughput);
    }
    return keys.join(',');
  }

  // Set of metric keys belonging to current snapshot models.
  // Used to ignore series for models that are no longer present (orphan-safe).
  // Mirrors metricKeysParam: only the live-consumed keys (avgMs, throughput).
  // Derived so it is recomputed only when the snapshot changes.
  const validKeys = $derived.by(() => {
    const keys = new Set<string>();
    if (!snapshot) return keys;
    for (const m of snapshot.models) {
      keys.add(m.metricKeys.avgMs);
      keys.add(m.metricKeys.throughput);
    }
    return keys;
  });

  // Stable display order: sort by name (locale-aware), tie-broken by id, so cards
  // do not reshuffle when the backend returns models in a different order.
  let sortedModels = $derived(
    snapshot
      ? [...snapshot.models].sort((a, b) => {
          // Case-insensitive, matching the backend's name -> id ordering so the
          // client and API agree on order for mixed-case model names.
          const byName = a.name.localeCompare(b.name, undefined, { sensitivity: 'base' });
          return byName !== 0 ? byName : a.id.localeCompare(b.id);
        })
      : []
  );

  // True while the page has loaded a snapshot with no models and is polling for
  // them to appear. Lets poll() hand off to the live SSE transport once models
  // load (a topology event has no transport in the zero-models state).
  let awaitingModels = false;

  function disconnectStream(): void {
    if (metricsSSE) {
      metricsSSE.close();
      metricsSSE = null;
    }
  }

  function stopPolling(): void {
    if (pollingTimeout) {
      clearTimeout(pollingTimeout);
      pollingTimeout = null;
    }
  }

  // Seed historical series for the current snapshot's metric keys, then connect
  // the live stream. Transport is mutually exclusive (SSE vs polling), mirroring
  // System.svelte: a successful history seed goes live over SSE; any failure (or
  // having no models to stream yet) falls back to polling instead.
  async function loadHistory(active: { current: boolean }, fetchId: number): Promise<void> {
    const keys = metricKeysParam();
    if (!keys) {
      // No models loaded yet: nothing to stream. Poll the snapshot so the page
      // picks up models once they load (the topology SSE event has no transport here).
      awaitingModels = true;
      startPollingFallback(active, fetchId);
      return;
    }
    awaitingModels = false;
    try {
      const data = await api.get<MetricsHistoryResponse>(
        `/api/v2/system/metrics/history?points=${MAX_HISTORY_POINTS}&metrics=${encodeURIComponent(keys)}`
      );
      if (!active.current || fetchId !== currentFetchId) return;
      const next: Record<string, number[]> = {}; // rebuild fresh: drops orphan series for models no longer present
      for (const [key, points] of Object.entries(data.metrics)) {
        if (!validKeys.has(key)) continue;
        // eslint-disable-next-line security/detect-object-injection -- key is gated by validKeys membership
        next[key] = points.map(p => p.value);
      }
      seriesByKey = next;
      connectStream(); // go live only after a successful history seed (mirrors System.svelte)
    } catch {
      if (!active.current || fetchId !== currentFetchId) return;
      logger.debug('Inference metrics history not available, falling back to polling');
      startPollingFallback(active, fetchId);
    }
  }

  // Connect to the metrics SSE stream for live latency / RTF / throughput updates
  // and topology-change notifications. Closes any prior connection first.
  function connectStream(): void {
    disconnectStream();
    const keys = metricKeysParam();
    if (!keys) return;

    metricsSSE = new ReconnectingEventSource(
      buildAppUrl(`/api/v2/system/metrics/stream?metrics=${encodeURIComponent(keys)}`),
      { max_retry_time: 30000 }
    );

    metricsSSE.addEventListener('metrics', (event: Event) => {
      try {
        const messageEvent = event as MessageEvent;
        const metrics = JSON.parse(messageEvent.data) as Record<string, { value: number }>;
        const next: Record<string, number[]> = { ...seriesByKey };
        let changed = false;
        for (const [key, point] of Object.entries(metrics)) {
          // Ignore orphan keys for models not in the current snapshot.
          if (!validKeys.has(key)) continue;
          // eslint-disable-next-line security/detect-object-injection -- key is gated by validKeys membership
          next[key] = appendHistory(next[key] ?? [], point.value);
          changed = true;
        }
        if (changed) seriesByKey = next;
      } catch {
        // Ignore malformed events.
      }
    });

    // Topology changed: re-fetch the snapshot so keys and the stream rebuild
    // for the new model/source layout. Close the current SSE first.
    metricsSSE.addEventListener(TOPOLOGY_EVENT, () => {
      if (!componentActive.current) return;
      disconnectStream();
      loadSnapshot(componentActive);
    });
  }

  // Re-fetch the snapshot on a fixed interval when SSE is unavailable. The loop
  // stays alive while offline but skips the actual fetch.
  function startPollingFallback(active: { current: boolean }, fetchId: number): void {
    // Clear any scheduled poll so a re-entrant call (repeated topology re-fetch
    // failures, or zero-models then a later call) does not run overlapping loops.
    stopPolling();

    async function poll(): Promise<void> {
      if (!active.current || fetchId !== currentFetchId) return;

      if (!connectionState.isOnline) {
        // Skip the API call but keep the polling loop alive.
        if (active.current && fetchId === currentFetchId) {
          pollingTimeout = setTimeout(poll, POLLING_INTERVAL_MS);
        }
        return;
      }

      try {
        const data = await api.get<InferenceStatusResponse>(INFERENCE_ENDPOINT);
        if (!active.current || fetchId !== currentFetchId) return;
        snapshot = data;
        error = null;
        // If we started with no models and they have now loaded, hand off from
        // snapshot polling to the live SSE transport (seed history + stream).
        if (awaitingModels && metricKeysParam()) {
          stopPolling();
          loadHistory(active, fetchId);
          return;
        }
      } catch {
        // Silently ignore polling failures; keep showing the last snapshot.
      }

      if (active.current && fetchId === currentFetchId) {
        pollingTimeout = setTimeout(poll, POLLING_INTERVAL_MS);
      }
    }

    pollingTimeout = setTimeout(poll, POLLING_INTERVAL_MS);
  }

  // Periodic snapshot-only refresh: updates snapshot values (headline stats,
  // lastDetection, audio) WITHOUT reconnecting the SSE stream or reseeding
  // history. Respects componentActive and currentFetchId so a superseded
  // refresh bails without clobbering newer topology-triggered state.
  async function refreshSnapshot(
    active: { current: boolean },
    activeFetchId: number
  ): Promise<void> {
    if (!active.current || activeFetchId !== currentFetchId) return;
    const id = ++refreshId;
    try {
      const data = await api.get<InferenceStatusResponse>(INFERENCE_ENDPOINT);
      if (!active.current || activeFetchId !== currentFetchId || id !== refreshId) return;
      snapshot = data;
    } catch {
      // Silently ignore refresh failures; keep showing the last snapshot.
    }
  }

  // Load the snapshot, then seed history and pick a live transport. loadHistory
  // owns the SSE-vs-poll decision (mutually exclusive), so loadSnapshot does not
  // connect the stream itself. On failure show a friendly error and poll.
  async function loadSnapshot(active: { current: boolean }): Promise<void> {
    // Bump the generation so any older in-flight history/poll work bails out and
    // cannot overwrite this load's state if responses arrive out of order.
    const fetchId = ++currentFetchId;
    try {
      const data = await api.get<InferenceStatusResponse>(INFERENCE_ENDPOINT);
      if (!active.current || fetchId !== currentFetchId) return;
      snapshot = data;
      loading = false;
      error = null;
      await loadHistory(active, fetchId);
    } catch (err: unknown) {
      if (!active.current || fetchId !== currentFetchId) return;
      logger.debug('Failed to load inference status', {
        error: err instanceof Error ? err.message : 'Unknown error',
      });
      // Keep a stale snapshot visible if one already exists; only surface the
      // error banner when there is nothing to show.
      error = t('system.inference.error');
      loading = false;
      startPollingFallback(active, fetchId);
    }
  }

  // Lifecycle: load on mount, start periodic snapshot refresh, tear down on unmount.
  $effect(() => {
    componentActive.current = true;
    loadSnapshot(componentActive);

    const snapshotInterval = setInterval(() => {
      refreshSnapshot(componentActive, currentFetchId);
    }, SNAPSHOT_REFRESH_MS);

    return () => {
      componentActive.current = false;
      clearInterval(snapshotInterval);
      disconnectStream();
      stopPolling();
    };
  });

  // --- Display helpers -----------------------------------------------------

  function backendVariant(available: boolean): StatusVariant {
    return available ? 'success' : 'neutral';
  }

  function backendLabel(available: boolean): string {
    return available ? t('system.inference.available') : t('system.inference.notAvailable');
  }

  // ONNX/TFLite backend rows share the same shape.
  interface BackendRow {
    label: string;
    status: BackendStatus;
  }

  let simpleBackends = $derived.by((): BackendRow[] => {
    if (!snapshot) return [];
    return [
      { label: t('system.inference.backendTflite'), status: snapshot.backends.tflite },
      { label: t('system.inference.backendOnnx'), status: snapshot.backends.onnx },
    ];
  });

  let openvino = $derived<OpenVINOBackendStatus | null>(
    snapshot ? snapshot.backends.openvino : null
  );

  let cards = $state<Record<string, string>>({});
  let worker = $state<boolean | undefined>(undefined);

  // Reason codes are produced by the backend hardware probe (the Reason*
  // constants in internal/hwprofile/hwprofile.go). The mapping is an explicit
  // switch rather than a key built from the code, so every translation key
  // stays a literal the i18n tooling can find.
  //
  // The default arm is load-bearing: a server newer than this bundle can emit a
  // code that is not here yet, and a generic sentence is better than a blank
  // bullet.
  function gpuReasonLabel(reason: string): string {
    switch (reason) {
      case 'render-node-unavailable':
        return t('system.inference.gpuReasonRenderNodeUnavailable');
      case 'render-node-permission':
        return t('system.inference.gpuReasonRenderNodePermission');
      case 'no-runtime':
        return t('system.inference.gpuReasonNoRuntime');
      default:
        return t('system.inference.gpuReasonUnknown');
    }
  }

  // Spec line for a model: sample rate in kHz, segment length in seconds.
  function sampleRateKhz(hz: number): string {
    return (hz / HZ_PER_KHZ).toFixed(hz % HZ_PER_KHZ === 0 ? 0 : 1);
  }

  /**
   * The visible explanation for a failing model: why its analyses fail (from the
   * backend error class) and what to try next.
   */
  function modelFailingHelp(model: InferenceModel): string {
    // The GPU fault has its own full text: the generic help would send the user to the model.
    if (model.health?.errorClass === ERROR_CLASS_GPU_FAULT) {
      return t('system.inference.modelFailingGPUFault');
    }
    const reason =
      model.health?.errorClass === ERROR_CLASS_NON_FINITE
        ? t('system.inference.modelFailingReasonNonFinite')
        : t('system.inference.modelFailingReasonError');
    return t('system.inference.modelFailingHelp', { reason });
  }

  // RTF is absent or meaningless when there are no invocations.
  function rtfDisplay(model: InferenceModel): string {
    const { invocations, rtf } = model.stats;
    if (invocations <= 0 || rtf == null) return '-';
    return rtf.toFixed(3);
  }

  function ramDisplay(model: InferenceModel): string {
    const bytes = model.memory.approxRssBytes;
    if (bytes == null) return t('system.inference.notMeasured');
    return formatBytesCompact(bytes);
  }

  // Throughput, avgLatency, and maxLatency are meaningless at zero invocations:
  // show a dash placeholder matching the rtfDisplay pattern.
  function throughputDisplay(model: InferenceModel, latestValue: number): string {
    if (model.stats.invocations <= 0) return '-';
    return latestValue.toFixed(1) + t('system.inference.throughputUnit');
  }

  function avgLatencyDisplay(model: InferenceModel): string {
    if (model.stats.invocations <= 0) return '-';
    return model.stats.avgMs.toFixed(1) + ' ' + t('system.inference.unitMs');
  }

  function maxLatencyDisplay(model: InferenceModel): string {
    if (model.stats.invocations <= 0) return '-';
    return model.stats.maxMs.toFixed(1) + ' ' + t('system.inference.unitMs');
  }

  // Compact, readable summary for the latency sparkline: current value and the
  // series peak in ms (the bare line carries no scale on its own).
  function latencySummary(series: number[]): string {
    if (series.length === 0) return '';
    const current = series[series.length - 1] ?? 0;
    const peak = Math.max(...series);
    return `${current.toFixed(1)} ${t('system.inference.unitMs')} · ${t('system.inference.peak')} ${peak.toFixed(1)}`;
  }

  // Plain-English explanation of the current VAD gate state, so a disabled / no-model
  // / idle indicator is never ambiguous (frontend/AGENTS.md: never ship ambiguous states).
  function vadStateHelp(v: InferenceVAD): string {
    if (!v.enabled) return t('system.inference.vad.disabledHelp');
    if (!v.available) return t('system.inference.vad.unavailableHelp');
    if (v.loaded) return t('system.inference.vad.activeHelp');
    return t('system.inference.vad.idleHelp');
  }

  // Short names of other loaded models whose feed contains the same species within
  // CO_DETECTION_TOLERANCE_SEC of this detection, for cross-model correlation.
  function coDetectingModels(modelId: string, d: InferenceLastDetection): string[] {
    if (!snapshot) return [];
    if (!d.scientificName && !d.species) return [];
    const names: string[] = [];
    for (const m of snapshot.models) {
      if (m.id === modelId) continue;
      // When both entries have a scientific name, that is the authoritative
      // identity: compare it and do not fall back to the common name (two
      // different species can share a common name). Only fall back to the
      // species key when one side lacks a scientific name.
      const hit = m.recentDetections?.some(o => {
        const sameSpecies =
          o.scientificName && d.scientificName
            ? o.scientificName === d.scientificName
            : (o.scientificName || o.species) === (d.scientificName || d.species);
        return sameSpecies && Math.abs(o.atUnix - d.atUnix) <= CO_DETECTION_TOLERANCE_SEC;
      });
      if (hit) names.push(m.detectionName || m.name);
    }
    return names;
  }
</script>

<!--
  Renders a jargon stat as "label: value" with a plain-English explanation
  available on hover (title) and to screen readers (sr-only + aria-describedby),
  mirroring the existing RTF / approximate-RAM pattern. helpId must be unique.
-->
{#snippet stat(label: string, help: string, value: string, helpId: string)}
  <span class="text-muted" title={help}>
    {label}:
    <span class="font-mono tabular-nums text-base-content" aria-describedby={helpId}>{value}</span>
    <span id={helpId} class="sr-only">{help}</span>
  </span>
{/snippet}

<div class="space-y-4">
  {#if loading}
    <InferenceSkeleton />
  {:else if error && !snapshot}
    <div role="alert" class="p-4 rounded-lg bg-red-100 dark:bg-red-900/30 text-[var(--text-error)]">
      {error}
    </div>
  {:else if snapshot}
    <!-- Top context row: hardware and inference backends as compact cards.
         The Audio pipeline card is intentionally hidden for now (see below). -->
    <!-- items-start: without it the shorter card stretches to the taller one and
         shows dead space inside its border. Hardware grows past Backends as soon
         as a GPU carries reason text, or in the locales whose strings run long. -->
    <div class="grid grid-cols-1 md:grid-cols-2 gap-3 items-start">
      <!-- Hardware -->
      <div
        class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl p-4 shadow-sm"
      >
        <h3 class="text-xs font-semibold uppercase tracking-wider mb-3 text-muted">
          {t('system.inference.sectionHardware')}
        </h3>
        <!-- Two real columns (term, definition) rather than a stack of
             independent flex rows: the auto term track sizes to the widest
             term, so every value starts at the same x instead of wherever its
             own label happened to end. Absent facts emit no grid children at
             all, so they leave no gap.

             Each row's icon lives INSIDE its <dt>, never as a direct child of
             the <dl>: the only content a <dl> permits is <dt>/<dd> groups or
             <div> wrappers around them, so a bare <svg> sibling is invalid
             markup and breaks the term/definition grouping for assistive
             technology. The <dt> is therefore a flex row of icon + label, which
             keeps the icons in a visual column without spending a grid track. -->
        <dl class="grid grid-cols-[auto_1fr] items-center gap-x-3 gap-y-2.5">
          {#if snapshot.hardware.arch}
            <dt class="flex items-center gap-3 text-sm text-muted">
              <Binary class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
              {t('system.inference.architecture')}
            </dt>
            <dd
              class="text-sm font-mono tabular-nums truncate min-w-0"
              title={snapshot.hardware.arch}
            >
              {snapshot.hardware.arch}
            </dd>
          {/if}
          {#if snapshot.hardware.cpuModel}
            <dt class="flex items-center gap-3 text-sm text-muted">
              <Cpu class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
              {t('system.inference.cpu')}
            </dt>
            <dd class="text-sm truncate min-w-0" title={snapshot.hardware.cpuModel}>
              {snapshot.hardware.cpuModel}
            </dd>
          {/if}
          <!-- Gated on the board object, not on board.model: the server sends a
               board whenever it resolved a model OR an SoC, and a device tree
               that exposes only `compatible` yields the SoC alone. Gating on the
               model would silently drop the one fact the probe recovered. -->
          {#if snapshot.hardware.board}
            <dt class="flex items-center gap-3 text-sm text-muted">
              <CircuitBoard class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
              {t('system.inference.board')}
            </dt>
            <dd class="flex items-center gap-3 min-w-0">
              {#if snapshot.hardware.board.model}
                <span class="text-sm truncate min-w-0" title={snapshot.hardware.board.model}>
                  {snapshot.hardware.board.model}
                </span>
              {/if}
              {#if snapshot.hardware.board.soc}
                <span class="text-xs text-muted font-mono shrink-0">
                  {t('system.inference.soc')}: {snapshot.hardware.board.soc}
                </span>
              {/if}
            </dd>
          {/if}
          {#if snapshot.hardware.physicalCores}
            <dt class="flex items-center gap-3 text-sm text-muted">
              <Grid2x2 class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
              {t('system.inference.cores')}
            </dt>
            <dd class="text-sm font-mono tabular-nums">
              {formatNumber(snapshot.hardware.physicalCores)}
            </dd>
          {/if}
          {#if snapshot.hardware.totalRamBytes}
            <dt class="flex items-center gap-3 text-sm text-muted">
              <MemoryStick class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
              {t('system.inference.memory')}
            </dt>
            <dd class="text-sm font-mono tabular-nums">
              {formatBytesCompact(snapshot.hardware.totalRamBytes)}
            </dd>
          {/if}
          {#if snapshot.hardware.environment}
            <dt class="flex items-center gap-3 text-sm text-muted">
              <!-- Container vs host, resolved by the same predicate the Overview's
                   SystemDetailsCard uses, so the two pages never disagree about
                   what the one environment string means. -->
              {#if isContainerEnvironment(snapshot.hardware.environment)}
                <Container class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
              {:else}
                <Server class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
              {/if}
              {t('system.inference.environment')}
            </dt>
            <dd class="text-sm truncate min-w-0" title={snapshot.hardware.environment}>
              {snapshot.hardware.environment}
            </dd>
          {/if}

          <!-- Accelerators. Listed whether or not this build can reach them, so
               a user whose GPU is present but unusable is told why rather than
               shown nothing. The common case is the default Docker install:
               the stock image has no OpenVINO and often no /dev/dri mapping. -->
          <!-- Deliberately unkeyed. The only candidate key is the name, and two
               identical cards produce the same one, which makes Svelte throw
               each_key_duplicate and take the whole page down (it throws in
               production too, and there is no error boundary above this). These
               rows hold no per-item state, so index reconciliation is correct.
               role="group" ties each GPU to its own reason list for a screen
               reader, which DOM order alone does not do once there are two. It
               goes on a div INSIDE the <dd>, never on the <dd> itself: a <dd>
               carries an implicit `definition` role, and overriding that with
               `group` strips the pairing so the <dt> is announced as a term
               with no definition. -->
          {#each snapshot.hardware.accelerators ?? [] as accelerator}
            {@const isNvidia =
              accelerator.vendor.toLowerCase() === 'nvidia' && (worker ?? appState.gpuWorker)}
            {@const name = accelerator.name || accelerator.vendor || t('system.inference.gpu')}
            {@const label = isNvidia ? pciLabel(name, cards) : name}
            <dt class="flex items-center gap-3 text-sm text-muted self-start">
              <Microchip class="w-3.5 h-3.5 shrink-0" aria-hidden="true" />
              {t('system.inference.gpu')}
            </dt>
            <dd class="min-w-0">
              <!-- `||` rather than `??` on purpose: vendor is a required string,
                   so a probe that recovered no vendor yields "" rather than
                   undefined, and `??` would keep it and label the group with an
                   empty string. Falling through to the generic term is better
                   than an unnamed group. -->
              <div role="group" aria-label={label} class="space-y-1">
                <div class="flex items-center gap-3 flex-wrap">
                  <span class="text-sm truncate min-w-0" title={name}>
                    {label}
                  </span>
                  {#if isNvidia}
                    <StatusPill variant="neutral" label="PCI" size="xs" />
                  {:else if accelerator.accessible}
                    <StatusPill
                      variant="success"
                      label={t('system.inference.gpuReachable')}
                      size="xs"
                    />
                  {:else}
                    <StatusPill
                      variant="neutral"
                      label={t('system.inference.gpuNotReachable')}
                      size="xs"
                    />
                  {/if}
                </div>
                <!-- Shown whenever present, not only when unreachable: a card can
                     be perfectly reachable and still be one no build supports. -->
                {#if !isNvidia && accelerator.reasons?.length}
                  <ul class="list-disc ps-4 space-y-1 text-xs text-muted">
                    {#each accelerator.reasons as reason}
                      <li>{gpuReasonLabel(reason)}</li>
                    {/each}
                  </ul>
                {/if}
              </div>
            </dd>
          {/each}
        </dl>

        <!-- Advanced: the raw capability tokens this host matches in the model
             manifests' vocabulary. Collapsed by default, it is token soup for a
             casual user, but the low-ram and per-generation Intel GPU tokens are
             not derivable from any other fact on this card, so this is the only
             place a user can see the tokens that decided which model was picked. -->
        {#if snapshot.hardware.capabilities?.length}
          <details class="mt-3 pt-3 border-t border-[var(--border-100)]">
            <summary class="text-sm text-muted cursor-pointer">
              {t('system.inference.advanced')}
            </summary>
            <div class="mt-2 flex items-start gap-3">
              <span
                class="text-sm text-muted shrink-0"
                title={t('system.inference.capabilitiesHelp')}
                aria-describedby={HARDWARE_CAPABILITIES_HELP_ID}
              >
                {t('system.inference.capabilities')}
              </span>
              <span id={HARDWARE_CAPABILITIES_HELP_ID} class="sr-only">
                {t('system.inference.capabilitiesHelp')}
              </span>
              <div class="flex flex-wrap items-center gap-2">
                {#each snapshot.hardware.capabilities as capability}
                  <Badge variant="neutral" size="sm" text={capability} />
                {/each}
              </div>
            </div>
          </details>
        {/if}
      </div>

      <!-- Inference backends -->
      <div
        class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl p-4 shadow-sm"
      >
        <h3 class="text-xs font-semibold uppercase tracking-wider mb-3 text-muted">
          {t('system.inference.sectionBackends')}
        </h3>
        <div class="space-y-2.5">
          {#each simpleBackends as row (row.label)}
            <div class="flex items-center gap-3 flex-wrap">
              <span class="text-sm min-w-32">{row.label}</span>
              <StatusPill
                variant={backendVariant(row.status.available)}
                label={backendLabel(row.status.available)}
                size="xs"
              />
              {#if row.status.available && row.status.initialized}
                <StatusPill variant="info" label={t('system.inference.initialized')} size="xs" />
              {/if}
              {#if row.status.version}
                <span class="text-xs text-muted font-mono tabular-nums">
                  {t('system.inference.version')}: {row.status.version}
                </span>
              {/if}
            </div>
          {/each}

          {#if openvino}
            <div class="flex items-center gap-3 flex-wrap">
              <span class="text-sm min-w-32">{t('system.inference.backendOpenvino')}</span>
              {#if !openvino.supported}
                <StatusPill
                  variant="neutral"
                  label={t('system.inference.notAvailable')}
                  size="xs"
                />
              {:else if openvino.active}
                <StatusPill variant="success" label={t('system.inference.active')} size="xs" />
              {:else}
                <StatusPill variant="neutral" label={t('system.inference.inactive')} size="xs" />
              {/if}
              {#if openvino.supported && openvino.devices && openvino.devices.length > 0}
                <span class="text-xs text-muted">{t('system.inference.devices')}:</span>
                {#each openvino.devices as device}
                  {@const failed = openvino.gpuFailed && device === OPENVINO_GPU_DEVICE}
                  <Badge
                    variant={failed ? 'error' : 'neutral'}
                    size="sm"
                    text={failed ? t('system.inference.deviceFailed', { device }) : device}
                  />
                {/each}
              {/if}
            </div>
          {/if}
        </div>

        <!-- Card-scoped, below a divider, rather than a fourth row in the list
             above: FP16 here is hwprofile's Profile.HasNativeF16, a property of
             the CPU every one of these backends executes on, not a backend of
             its own. It sits here because it is what lets a model's
             quantization badge below read FP16 at full speed. -->
        <div
          class="mt-3 pt-3 border-t border-[var(--border-100)] flex items-center gap-3 flex-wrap"
        >
          <span
            class="text-sm min-w-32"
            title={t('system.inference.fp16Help')}
            aria-describedby={FP16_HELP_ID}
          >
            {t('system.inference.fp16')}
          </span>
          <span id={FP16_HELP_ID} class="sr-only">{t('system.inference.fp16Help')}</span>
          {#if snapshot.hardware.fp16}
            <StatusPill variant="success" label={t('system.inference.fp16Supported')} size="xs" />
          {:else}
            <StatusPill variant="neutral" label={t('system.inference.fp16Unsupported')} size="xs" />
          {/if}
        </div>
      </div>

      <!--
        Audio pipeline card: intentionally DISABLED for now.

        As built it was low signal (a bare queue-depth / dropped-chunks readout)
        and it squeezed the Inference Backends card too narrow. It is hidden on
        purpose until it can be refactored into something genuinely useful
        (per-source pipeline health, backlog trends, drop-cause attribution).

        The backend still returns `snapshot.audio` and its i18n keys are kept, so
        re-enabling is just a matter of restoring the markup. Tracked in the
        internal Phase A spec. Do NOT delete the audio types/fields.
      -->
    </div>

    <DriveMetrics
      onInventory={(available, inventory) => {
        worker = available;
        cards = inventory;
      }}
      onDeviceChange={() => void refreshSnapshot(componentActive, currentFetchId)}
    />

    <!-- Privacy VAD speech gate: shown only when the privacy filter is enabled. -->
    {#if snapshot.vad}
      {@const vad = snapshot.vad}
      <div>
        <h3 class="text-xs font-semibold uppercase tracking-wider mb-3 text-muted">
          {t('system.inference.vad.section')}
        </h3>
        <div
          class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl p-4 shadow-sm flex flex-col gap-3"
          data-testid="vad-card"
        >
          <!-- Header mirrors the model cards: icon + name + backend badge, with a
               runtime-state indicator pinned right (same idiom as the model card's
               active/idle/paused indicator, not a bespoke pill). -->
          <div class="flex items-center gap-2 flex-wrap">
            <ShieldCheck class="w-4 h-4 shrink-0 text-muted" aria-hidden="true" />
            <span class="text-sm font-semibold truncate">{t('system.inference.vad.title')}</span>
            <Badge variant="primary" size="sm" text="ONNX" />
            <Badge variant="info" size="sm" text="CPU" />
            <span
              class="ml-auto flex items-center gap-1.5"
              role="status"
              aria-label={vadStateHelp(vad)}
              title={vadStateHelp(vad)}
            >
              {#if !vad.enabled}
                <Minus class="w-3 h-3 shrink-0 text-base-content/30" aria-hidden="true" />
                <span class="text-xs text-muted">{t('system.inference.vad.disabled')}</span>
              {:else if !vad.available}
                <TriangleAlert
                  class="w-3 h-3 shrink-0 text-[var(--text-warning)]"
                  aria-hidden="true"
                />
                <span class="text-xs text-[var(--text-warning)]">
                  {t('system.inference.vad.unavailable')}
                </span>
              {:else if vad.loaded}
                <Activity
                  class="w-3 h-3 shrink-0 text-[var(--text-success)] animate-pulse motion-reduce:animate-none"
                  aria-hidden="true"
                />
                <span class="text-xs text-[var(--text-success)]">
                  {t('system.inference.vad.active')}
                </span>
              {:else}
                <Minus class="w-3 h-3 shrink-0 text-base-content/30" aria-hidden="true" />
                <span class="text-xs text-muted">{t('system.inference.vad.idle')}</span>
              {/if}
            </span>
          </div>

          <!-- One-line purpose description, so a home user knows what this model is
               and why it is here. -->
          <p class="text-xs text-muted leading-snug">{t('system.inference.vad.description')}</p>

          <!-- Spec line mirrors the model card's spec line: sample rate + threshold. -->
          <div class="flex flex-wrap gap-x-4 gap-y-1 text-xs">
            <span class="text-muted">
              {t('system.inference.sampleRate')}:
              <span class="font-mono tabular-nums text-base-content">
                {#if vad.sampleRate != null}
                  {sampleRateKhz(vad.sampleRate)}
                  {t('system.inference.unitKhz')}
                {:else}
                  -
                {/if}
              </span>
            </span>
            <span class="text-muted">
              {t('system.inference.vad.threshold')}:
              <span class="font-mono tabular-nums text-base-content">
                {vad.threshold.toFixed(2)}
              </span>
            </span>
          </div>

          <!-- Stats line mirrors the model card's stats line: text-xs muted
               "label: value" spans with mono values, wrapping. -->
          <div class="flex flex-wrap gap-x-4 gap-y-1 text-xs">
            <span class="text-muted">
              {t('system.inference.invocations')}:
              <span class="font-mono tabular-nums text-base-content">
                {formatNumber(vad.stats.invocations)}
              </span>
            </span>
            <span class="text-muted">
              {t('system.inference.avgLatency')}:
              <span class="font-mono tabular-nums text-base-content">
                {vad.stats.invocations > 0
                  ? `${vad.stats.avgMs.toFixed(1)} ${t('system.inference.unitMs')}`
                  : '-'}
              </span>
            </span>
            <span class="text-muted">
              {t('system.inference.maxLatency')}:
              <span class="font-mono tabular-nums text-base-content">
                {vad.stats.invocations > 0
                  ? `${vad.stats.maxMs.toFixed(1)} ${t('system.inference.unitMs')}`
                  : '-'}
              </span>
            </span>
            <span class="text-muted">
              {t('system.inference.vad.speechHits')}:
              <span class="font-mono tabular-nums text-base-content">
                {formatNumber(vad.stats.speechHits)}
              </span>
            </span>
          </div>

          <!-- Recent-speech history: a newest-first feed of recent gate hits,
               mirroring the model cards' "Last heard" table but shorter (up to 10)
               and single-stream (when + probability + source). -->
          <div>
            <div class="text-xs text-muted mb-1">{t('system.inference.vad.recentTitle')}</div>
            {#if vad.recentHits && vad.recentHits.length > 0}
              <table class="w-full text-xs table-fixed">
                <thead class="text-muted">
                  <tr>
                    <th scope="col" class="text-left font-normal py-0.5 w-16 whitespace-nowrap">
                      {t('system.inference.vad.colWhen')}
                    </th>
                    <th scope="col" class="text-left font-normal py-0.5 w-20 whitespace-nowrap">
                      {t('system.inference.vad.colProbability')}
                    </th>
                    <th scope="col" class="text-left font-normal py-0.5">
                      {t('system.inference.vad.colSource')}
                    </th>
                  </tr>
                </thead>
                <tbody>
                  {#each vad.recentHits as hit}
                    <tr class="border-t border-[var(--border-100)]">
                      <td
                        class="py-0.5 font-mono tabular-nums text-base-content whitespace-nowrap"
                        title={formatLocalDateTime(new Date(hit.atUnix * 1000))}
                      >
                        {getLocalTimeString(new Date(hit.atUnix * 1000))}
                      </td>
                      <td class="py-0.5 font-mono tabular-nums text-base-content">
                        {Math.round(hit.probability * 100)}%
                      </td>
                      <td class="py-0.5 text-base-content truncate min-w-0" title={hit.source}>
                        {hit.source}
                      </td>
                    </tr>
                  {/each}
                </tbody>
              </table>
            {:else}
              <div class="text-xs text-muted">{t('system.inference.vad.recentEmpty')}</div>
            {/if}
          </div>
        </div>
      </div>
    {/if}

    <!-- Models -->
    <div>
      <h3 class="text-xs font-semibold uppercase tracking-wider mb-3 text-muted">
        {t('system.inference.sectionModels')}
      </h3>

      {#if sortedModels.length === 0}
        <div
          class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl p-6 shadow-sm text-center text-sm text-muted"
        >
          <p>{t('system.inference.noModels')}</p>
          <p class="mt-2">
            {t('system.inference.noModelsHint')}
            <a href={buildAppUrl('/ui/settings/audio')} class="text-primary underline">
              {t('system.inference.noModelsHintLink')}
            </a>
          </p>
        </div>
      {:else}
        <div class="space-y-3">
          {#each sortedModels as model (model.id)}
            {@const latencySeries = seriesByKey[model.metricKeys.avgMs] ?? []}
            {@const throughputSeries = seriesByKey[model.metricKeys.throughput] ?? []}
            {@const throughputLatest =
              throughputSeries.length > 0 ? throughputSeries[throughputSeries.length - 1] : 0}
            {@const isActive = throughputSeries.length > 0 && throughputLatest > 0}
            {@const downCount = model.sources.filter(s => s.notRunning).length}
            {@const anySourceDown = downCount > 0}
            {@const allSourcesDown = model.sources.length > 0 && downCount === model.sources.length}
            {@const isFailing = model.health?.state === MODEL_HEALTH_FAILING}
            {@const failingHelp = isFailing ? modelFailingHelp(model) : ''}
            <div
              class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl p-4 shadow-sm flex flex-col gap-3"
            >
              <!-- Header -->
              <div class="flex items-center gap-2 flex-wrap">
                <Brain class="w-4 h-4 shrink-0 text-muted" aria-hidden="true" />
                <span class="text-sm font-semibold truncate">{model.name}</span>
                <Badge variant="primary" size="sm" text={model.backend} />
                {#if model.quantization}
                  <Badge variant="secondary" size="sm" text={model.quantization} />
                {/if}
                {#if model.device}
                  <Badge
                    variant="info"
                    size="sm"
                    text={model.device}
                    title={t('system.inference.deviceHelp')}
                  />
                {/if}
                {#if anySourceDown && !allSourcesDown}
                  <!-- Partial degradation: at least one assigned source is down but not all,
                       so the model still analyzes through its healthy source(s). Surface it in
                       the header with a persistent amber chip driven purely by source health
                       (not throughput/isActive), so it does not flap between silence and
                       detections the way the old "any source down" alarm did (#4209). Mutually
                       exclusive with the red not-analyzing state below, which requires ALL
                       sources down. This chip lives outside the ml-auto activity slot so the
                       live Active/Idle status still shows on the right; the specific down source
                       and its remedy are in the per-source list further down. No aria-label, so
                       screen readers announce the visible count rather than a generic label. -->
                  <span
                    class="flex items-center gap-1.5"
                    role="status"
                    title={t('system.inference.sourcesDegradedTooltip')}
                  >
                    <TriangleAlert
                      class="w-3 h-3 shrink-0 text-[var(--text-warning)]"
                      aria-hidden="true"
                    />
                    <span class="text-xs font-medium text-[var(--text-warning)]">
                      {t('system.inference.sourcesDegraded', {
                        count: downCount,
                        total: model.sources.length,
                      })}
                    </span>
                  </span>
                {/if}
                {#if isFailing}
                  <!-- Every recent analysis window of this model failed (a broken backend or
                       precision, e.g. non-finite scores): it is loaded but detects nothing.
                       Takes the dominant header slot ahead of paused, since a paused model
                       keeps the verdict of its last window. -->
                  <span
                    class="ml-auto flex items-center gap-1.5"
                    role="status"
                    data-testid="model-failing"
                    title={failingHelp}
                    aria-describedby={`model-failing-help-${model.id}`}
                  >
                    <CircleX class="w-3 h-3 shrink-0 text-[var(--text-error)]" aria-hidden="true" />
                    <span class="text-xs font-medium text-[var(--text-error)]">
                      {t('system.inference.modelFailing')}
                    </span>
                  </span>
                {:else if model.paused}
                  <!-- Schedule-gated model that is currently off-schedule: explain the
                       flat latency line instead of showing a bare "idle" dash. -->
                  <span
                    class="ml-auto flex items-center gap-1.5"
                    role="status"
                    aria-label={t('system.inference.activityPaused')}
                    title={t('system.inference.pausedScheduleHelp')}
                  >
                    <Pause class="w-3 h-3 shrink-0 text-[var(--text-warning)]" aria-hidden="true" />
                    <span class="text-xs text-[var(--text-warning)]">
                      {t('system.inference.paused')}{#if model.scheduleLabel}<span
                          class="text-muted"
                        >
                          &nbsp;({model.scheduleLabel})
                        </span>{/if}
                    </span>
                  </span>
                {:else if allSourcesDown && !isActive}
                  <!-- EVERY source assigned to this model is down AND the model is producing
                       no throughput, so it is genuinely not analyzing. Surface it in the
                       dominant header slot rather than a benign "Idle" (#4209). Gating on
                       allSourcesDown (not "any source down") keeps a multi-source model with
                       one healthy source out of this alarm: during silence it reads "idle"
                       instead of flapping to "not analyzing" and back when a bird sings, and
                       the specific down source is still flagged by its badge below.
                       Precedence: failing > paused > not-analyzing > active > idle. -->
                  <span
                    class="ml-auto flex items-center gap-1.5"
                    role="status"
                    aria-label={t('system.inference.modelNotAnalyzingTooltip')}
                    title={t('system.inference.modelNotAnalyzingTooltip')}
                  >
                    <TriangleAlert
                      class="w-3 h-3 shrink-0 text-[var(--text-error)]"
                      aria-hidden="true"
                    />
                    <span class="text-xs font-medium text-[var(--text-error)]">
                      {t('system.inference.sourceNotRunning')}
                    </span>
                  </span>
                {:else}
                  <span
                    class="ml-auto flex items-center gap-1.5"
                    role="status"
                    aria-label={isActive
                      ? t('system.inference.activityActive')
                      : t('system.inference.activityIdle')}
                    title={isActive
                      ? t('system.inference.activityActive')
                      : t('system.inference.activityIdle')}
                  >
                    {#if isActive}
                      <Activity
                        class="w-3 h-3 shrink-0 text-[var(--text-success)] animate-pulse motion-reduce:animate-none"
                        aria-hidden="true"
                      />
                      <span class="text-xs text-[var(--text-success)]">
                        {t('system.inference.active')}
                      </span>
                    {:else}
                      <Minus class="w-3 h-3 shrink-0 text-base-content/30" aria-hidden="true" />
                      <span class="text-xs text-muted">{t('system.inference.activityIdle')}</span>
                    {/if}
                  </span>
                {/if}
              </div>

              {#if isFailing}
                <!-- Visible remedy for the failing chip: a title tooltip never shows on
                     a touch device, so the reason and the next step are spelled out. -->
                <p
                  id={`model-failing-help-${model.id}`}
                  class="text-xs text-[var(--text-error)]"
                  data-testid="model-failing-help"
                >
                  {failingHelp}
                </p>
              {/if}

              <!-- Spec line -->
              <div class="flex flex-wrap gap-x-4 gap-y-1 text-xs">
                <span class="text-muted">
                  {t('system.inference.sampleRate')}:
                  <span class="font-mono tabular-nums text-base-content">
                    {sampleRateKhz(model.spec.sampleRate)}
                    {t('system.inference.unitKhz')}
                  </span>
                </span>
                <span class="text-muted">
                  {t('system.inference.clipLength')}:
                  <span class="font-mono tabular-nums text-base-content">
                    {model.spec.clipLengthSec}
                    {t('system.inference.unitSec')}
                  </span>
                </span>
                <span class="text-muted">
                  {t('system.inference.species')}:
                  <span class="font-mono tabular-nums text-base-content">
                    {formatNumber(model.numSpecies)}
                  </span>
                </span>
              </div>

              <!-- Stats line -->
              <div class="flex flex-wrap gap-x-4 gap-y-1 text-xs">
                {@render stat(
                  t('system.inference.invocations'),
                  t('system.inference.invocationsHelp'),
                  formatNumber(model.stats.invocations),
                  `help-invocations-${model.id}`
                )}
                <span class="text-muted">
                  {t('system.inference.avgLatency')}:
                  <span class="font-mono tabular-nums text-base-content">
                    {avgLatencyDisplay(model)}
                  </span>
                </span>
                <span class="text-muted">
                  {t('system.inference.maxLatency')}:
                  <span class="font-mono tabular-nums text-base-content">
                    {maxLatencyDisplay(model)}
                  </span>
                </span>
                <span class="text-muted" title={t('system.inference.rtfHelp')}>
                  {t('system.inference.rtf')}:
                  <span
                    class="font-mono tabular-nums text-base-content"
                    aria-describedby={`rtf-help-${model.id}`}
                  >
                    {rtfDisplay(model)}
                  </span>
                  <span id={`rtf-help-${model.id}`} class="sr-only">
                    {t('system.inference.rtfHelp')}
                  </span>
                </span>
                {@render stat(
                  t('system.inference.throughput'),
                  t('system.inference.throughputHelp'),
                  throughputDisplay(model, throughputLatest),
                  `help-throughput-${model.id}`
                )}
                {#if model.stats.errorRate !== undefined}
                  {@render stat(
                    t('system.inference.errorRate'),
                    t('system.inference.errorRateHelp'),
                    Math.round(model.stats.errorRate * 100) + '%',
                    `help-error-rate-${model.id}`
                  )}
                {/if}
                {#if model.health && model.health.inferenceCount > 0}
                  {@render stat(
                    t('system.inference.lastSuccess'),
                    t('system.inference.lastSuccessHelp'),
                    model.health.lastSuccessAtUnix
                      ? formatLocalDateTime(new Date(model.health.lastSuccessAtUnix * 1000))
                      : t('system.inference.lastSuccessNever'),
                    `help-last-success-${model.id}`
                  )}
                {/if}
                {#if model.stats.loadFailures !== undefined && model.stats.loadFailures > 0}
                  {@render stat(
                    t('system.inference.loadFailures'),
                    t('system.inference.loadFailuresHelp'),
                    String(model.stats.loadFailures),
                    `help-load-failures-${model.id}`
                  )}
                {/if}
              </div>

              <!-- Latency sparkline (full width) -->
              <div>
                <div class="text-xs text-muted mb-1 flex items-center gap-1">
                  <Activity class="w-3 h-3 shrink-0" aria-hidden="true" />
                  {t('system.inference.latencyChart')}
                  {#if latencySeries.length > 0}
                    <span class="ml-auto font-mono tabular-nums text-base-content">
                      {latencySummary(latencySeries)}
                    </span>
                  {/if}
                </div>
                <div class="h-10">
                  <!-- Before real samples flow, draw a flat 0 baseline (the chart
                       needs >= 2 points) instead of an empty/placeholder state. -->
                  <Sparkline
                    data={latencySeries.length >= 2 ? latencySeries : EMPTY_SPARKLINE_BASELINE}
                    color={LATENCY_COLOR}
                    decorative
                  />
                </div>
              </div>

              <!-- Recent detections (Last heard): a per-species-throttled feed (the
                   same species is recorded at most once per the model's segment
                   interval). Shown as two columns of ten (newest ten on the left,
                   the next ten on the right) with absolute timestamps and the other
                   models that detected the same species within the tolerance, so
                   detections can be correlated across models. -->
              <div>
                <div class="text-xs text-muted">{t('system.inference.lastHeard')}</div>
                <!-- The feed shows everything each model fires on above the base
                     threshold, so it includes non-bird, human, and out-of-range
                     predictions that are not saved. Explain it so they are not
                     mistaken for saved detections. -->
                <div class="text-[11px] text-muted mb-1 leading-snug">
                  {t('system.inference.lastHeardHint')}
                </div>

                {#snippet feedTable(rows: InferenceLastDetection[])}
                  <table class="w-full text-xs table-fixed">
                    <thead class="text-muted">
                      <tr>
                        <th scope="col" class="text-left font-normal py-0.5 pr-2">
                          {t('system.inference.species')}
                        </th>
                        <th
                          scope="col"
                          class="text-left font-normal py-0.5 w-12 whitespace-nowrap"
                          title={t('common.labels.confidence')}
                          aria-label={t('common.labels.confidence')}
                        >
                          {t('system.inference.confidenceColumn')}
                        </th>
                        <th scope="col" class="text-left font-normal py-0.5 w-16 whitespace-nowrap">
                          {t('system.inference.heardWhen')}
                        </th>
                        <th
                          scope="col"
                          class="text-left font-normal py-0.5 pl-2 w-20 whitespace-nowrap"
                          title={t('system.inference.coDetectedHelp', {
                            seconds: CO_DETECTION_TOLERANCE_SEC,
                          })}
                          aria-label={t('system.inference.coDetectedHelp', {
                            seconds: CO_DETECTION_TOLERANCE_SEC,
                          })}
                        >
                          {t('system.inference.coDetectedColumn')}
                        </th>
                      </tr>
                    </thead>
                    <tbody>
                      {#each rows as d}
                        {@const coNames = coDetectingModels(model.id, d)}
                        <tr class="border-t border-[var(--border-100)]">
                          <td class="py-0.5 pr-2 text-base-content">
                            <div class="flex items-center gap-1 min-w-0">
                              {#if !d.inRange}
                                <!-- Did not pass the range filter (non-avian, human,
                                     or out-of-range): shown for diagnostics but not
                                     saved as a detection. -->
                                <span
                                  class="shrink-0 inline-flex text-muted"
                                  role="img"
                                  title={t('system.inference.outOfRangeHelp')}
                                  aria-label={t('system.inference.outOfRangeHelp')}
                                >
                                  <MapPinOff class="w-3 h-3" aria-hidden="true" />
                                </span>
                              {/if}
                              <span
                                class="truncate"
                                title={d.scientificName
                                  ? `${d.species} (${d.scientificName})`
                                  : d.species}
                              >
                                {d.species}
                              </span>
                            </div>
                          </td>
                          <td class="text-left py-0.5 font-mono tabular-nums text-base-content">
                            {Math.round(d.confidence * 100)}%
                          </td>
                          <td
                            class="text-left py-0.5 font-mono tabular-nums text-muted whitespace-nowrap"
                            title={formatLocalDateTime(new Date(d.atUnix * 1000))}
                          >
                            {getLocalTimeString(new Date(d.atUnix * 1000))}
                          </td>
                          <td
                            class="truncate py-0.5 pl-2 text-muted"
                            title={coNames.length > 0 ? coNames.join(', ') : undefined}
                          >
                            {#if coNames.length > 0}
                              {coNames.join(', ')}
                            {:else}
                              -
                            {/if}
                          </td>
                        </tr>
                      {/each}
                    </tbody>
                  </table>
                {/snippet}

                <!-- min-height sized for the full ten rows per column so the card
                     does not resize as detections fill in after a restart. -->
                <div class="min-h-[12rem]">
                  {#if model.recentDetections && model.recentDetections.length > 0}
                    {@const left = model.recentDetections.slice(0, LAST_HEARD_COLUMN_ROWS)}
                    {@const right = model.recentDetections.slice(
                      LAST_HEARD_COLUMN_ROWS,
                      LAST_HEARD_COLUMN_ROWS * 2
                    )}
                    <!-- Two newspaper columns: newest ten on the left, next ten on
                         the right. The left table stays half-width even before the
                         right column fills, so the species column never hogs the card. -->
                    <div class="grid grid-cols-1 lg:grid-cols-2 gap-x-6 items-start">
                      {@render feedTable(left)}
                      {#if right.length > 0}
                        {@render feedTable(right)}
                      {/if}
                    </div>
                  {:else}
                    <div class="text-xs text-muted">{t('system.inference.lastHeardNever')}</div>
                  {/if}
                </div>
              </div>

              <!-- Approx RAM -->
              <div class="flex items-center gap-2 text-xs">
                <MemoryStick class="w-3.5 h-3.5 shrink-0 text-muted" aria-hidden="true" />
                <span
                  class="text-muted"
                  title={t('system.inference.approxRamTooltip')}
                  aria-describedby={`ram-help-${model.id}`}
                >
                  {t('system.inference.approxRam')}:
                </span>
                <span class="font-mono tabular-nums text-base-content">{ramDisplay(model)}</span>
                <span id={`ram-help-${model.id}`} class="sr-only">
                  {t('system.inference.approxRamTooltip')}
                </span>
              </div>

              <!-- Sources -->
              <div>
                <div class="text-xs text-muted mb-1">{t('system.inference.sources')}</div>
                {#if model.sources.length === 0}
                  <span class="text-xs text-muted">{t('system.inference.noSources')}</span>
                {:else}
                  {@const notAnalyzingHelpId = `model-not-analyzing-${model.id}`}
                  <div class="flex flex-wrap gap-1.5">
                    {#each model.sources as source}
                      <!-- notRunning uses the filled (not outline) error variant: the
                           outline variant's transparent background failed WCAG AA
                           contrast at this size (#4209). -->
                      <Badge
                        variant={source.notRunning ? 'error' : 'ghost'}
                        size="sm"
                        title={source.notRunning
                          ? t('system.inference.sourceNotRunningTooltip')
                          : undefined}
                        aria-describedby={source.notRunning ? notAnalyzingHelpId : undefined}
                      >
                        {source.name}{#if source.type}
                          <span class={source.notRunning ? 'ml-1' : 'text-muted ml-1'}>
                            ({source.type})
                          </span>
                        {/if}{#if source.fallback}
                          <span class={source.notRunning ? 'ml-1' : 'text-muted ml-1'}>
                            - {t('system.inference.primaryFallback')}
                          </span>
                        {/if}{#if source.notRunning}
                          <span class="ml-1">
                            - {t('system.inference.sourceNotRunning')}
                          </span>
                        {/if}
                      </Badge>
                    {/each}
                  </div>
                  <!-- Persistent, visible reason so keyboard and touch users get the
                       cause without a hover (frontend/AGENTS.md: no ambiguous states).
                       Each not-analyzing badge references it via aria-describedby for
                       screen readers. Gated on anySourceDown (not the header's
                       allSourcesDown) so a single down source among healthy ones still
                       renders the element every down-source badge points at, leaving no
                       dangling aria-describedby. It points at this page, not the model
                       gallery, which has no per-source liveness view (#4209). -->
                  {#if anySourceDown}
                    <p
                      id={notAnalyzingHelpId}
                      class="text-xs text-[var(--text-error)] mt-1.5 leading-snug"
                    >
                      {t('system.inference.sourceNotRunningTooltip')}
                    </p>
                  {/if}
                {/if}
              </div>
            </div>
          {/each}
        </div>
      {/if}
    </div>
  {/if}
</div>
