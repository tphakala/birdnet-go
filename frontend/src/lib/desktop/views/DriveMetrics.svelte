<script lang="ts">
  import { untrack } from 'svelte';
  import { t } from '$lib/i18n';
  import { appState, isGuestMode } from '$lib/stores/appState.svelte';
  import { api } from '$lib/utils/api';
  import { formatNumber } from '$lib/utils/formatters';
  import { buildAppUrl } from '$lib/utils/urlHelpers';
  import { loggers } from '$lib/utils/logger';
  import Skeleton from '$lib/desktop/components/ui/Skeleton.svelte';
  import SkeletonStatus from '$lib/desktop/components/ui/SkeletonStatus.svelte';
  import { type DriveSnapshot, driveEndpoint, drivePollMs, issueKey } from './gpuDrive';

  let {
    onDeviceChange,
    onInventory,
  }: {
    onInventory?: (_available: boolean, _cards: Record<string, string>) => void;
    onDeviceChange?: () => void;
  } = $props();
  const logger = loggers.ui;
  const staleAfterMs = 30_000;
  let drive = $state<DriveSnapshot | null>(null);
  let failed = $state(false);
  let loading = $state(false);
  let stale = $state(true);

  // Undefined means the capability is not known yet, so ask the server.
  let enabled = $derived(!isGuestMode() && appState.gpuWorker !== false);

  $effect(() => {
    if (!enabled) return;
    // Only the capability restarts polling, never the state a poll updates.
    return untrack(startPolling);
  });

  function startPolling() {
    loading = appState.gpuWorker === true;
    let active = true;
    let reading = false;
    let lastDevice: string | undefined;
    let receivedAt = 0;
    // The server measures the age, because the browser clock can be wrong. Time
    // since the sample arrived keeps it ageing while the next request is pending.
    function updateAge() {
      stale =
        !drive?.Last || drive.AgeMS + globalThis.performance.now() - receivedAt > staleAfterMs;
    }
    async function refresh() {
      updateAge();
      if (reading || document.hidden) return;
      reading = true;
      try {
        const sample = await api.get<DriveSnapshot | null>(driveEndpoint);
        if (!active) return;
        drive = sample;
        receivedAt = globalThis.performance.now();
        updateAge();
        onInventory?.(Boolean(sample?.Mode), sample?.cards ?? {});
        if (sample?.Device && !stale) {
          if (lastDevice && lastDevice !== sample.Device) onDeviceChange?.();
          lastDevice = sample.Device;
        }
        failed = false;
      } catch (error) {
        if (active) {
          logger.error('GPU telemetry request failed', error, { component: 'DriveMetrics' });
          failed = true;
          drive = null;
        }
      } finally {
        reading = false;
        if (active) loading = false;
      }
    }
    document.addEventListener('visibilitychange', refresh);
    void refresh();
    const timer = setInterval(() => void refresh(), drivePollMs);
    return () => {
      active = false;
      document.removeEventListener('visibilitychange', refresh);
      clearInterval(timer);
      loading = false;
      failed = false;
      drive = null;
      stale = true;
      onInventory?.(false, {});
    };
  }
</script>

{#snippet metric(label: string, value: string)}
  <div class="min-w-0">
    <dt class="text-xs text-muted">{label}</dt>
    <dd class="text-sm font-semibold tabular-nums mt-1">{value}</dd>
  </div>
{/snippet}

{#if loading}
  <section
    class="rounded-xl border border-[var(--border-100)] bg-[var(--surface-100)] p-4 shadow-sm"
    aria-label={t('settings.sections.gpu')}
    data-testid="gpu-metrics-skeleton"
  >
    <header class="flex flex-wrap items-center justify-between gap-2">
      <Skeleton className="h-4 w-48" />
      <SkeletonStatus label={t('common.loading')} className="text-sm" />
    </header>
    <div class="my-3"><Skeleton className="h-5 w-72" /></div>
    <div class="numbers grid gap-x-4 gap-y-3 border-t border-[var(--border-100)] pt-3">
      {#each Array(8) as _, index (index)}
        <div class="min-w-0">
          <Skeleton className="h-4 w-24" />
          <Skeleton className="mt-1 h-5 w-16" />
        </div>
      {/each}
    </div>
  </section>
{:else if enabled && (drive?.Mode || failed)}
  <section
    class="rounded-xl border border-[var(--border-100)] bg-[var(--surface-100)] p-4 shadow-sm"
    aria-label={t('settings.sections.gpu')}
  >
    <header class="flex flex-wrap items-center justify-between gap-2">
      <h3 class="text-xs font-semibold uppercase tracking-wider text-muted">
        GPU · {t('gpuDrive.metrics')}
      </h3>
      <a class="text-sm text-primary underline" href={buildAppUrl('/ui/settings/gpu')}>
        {t('settings.sections.gpu')}
      </a>
    </header>
    {#if failed}
      <p class="mt-2 text-sm text-muted" role="status">{t('gpuDrive.loadFailed')}</p>
    {:else if drive}
      {@const accelerated = !stale && drive.Device === 'CUDA:0' && drive.kernels > 0}
      <div class="my-3 flex flex-wrap items-center gap-2 text-sm">
        <span class="font-semibold">{t('gpuDrive.mode')} · {drive.Mode.toUpperCase()}</span>
        <span class="text-muted">{t('gpuDrive.last')}</span>
        <strong class={accelerated ? 'text-[var(--text-success)]' : ''}>
          {stale ? t('gpuDrive.stale') : drive.Device}
        </strong>
        {#if accelerated}<span>
            {t('gpuDrive.remote')} · {drive.gpu || 'NVIDIA'} · ONNX Runtime
          </span>{/if}
        <span class="text-xs text-muted break-all">{drive.Model}</span>
      </div>
      {#if drive.Issue}
        <p role="status" class="mb-3 text-sm text-[var(--text-warning)]">
          {t(issueKey(drive.Issue))}
        </p>
      {/if}
      <dl class="numbers grid gap-x-4 gap-y-3 border-t border-[var(--border-100)] pt-3">
        {#if accelerated}
          {@render metric(
            t('gpuDrive.gpuTime'),
            formatNumber(drive.ms, 2) + ' ' + t('system.inference.unitMs')
          )}
          {@render metric(
            'VRAM · ' + t('gpuDrive.card'),
            drive.Used == null || drive.Total == null
              ? '—'
              : drive.Used + ' / ' + drive.Total + ' MiB'
          )}
          {@render metric(
            t('gpuDrive.card') + ' · ' + t('gpuDrive.load'),
            (drive.Load == null ? '—' : drive.Load + '%') +
              ' · ' +
              (drive.Temperature == null ? '—' : drive.Temperature + ' °C')
          )}
        {/if}
        {@render metric(
          t('gpuDrive.latency'),
          stale ? '—' : formatNumber(drive.LatencyMS, 2) + ' ' + t('system.inference.unitMs')
        )}
        {@render metric(
          t('system.inference.throughput'),
          stale ? '—' : formatNumber(drive.Rate, 2) + ' ' + t('system.inference.throughputUnit')
        )}
        {@render metric(t('notifications.filters.errors'), String(drive.Failures))}
        {@render metric(t('gpuDrive.fallback'), String(drive.Fallbacks))}
        {@render metric(t('gpuDrive.recovery'), String(drive.Returns))}
      </dl>
    {/if}
  </section>
{/if}

<style>
  .numbers {
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 10rem), 1fr));
  }
</style>
