<script lang="ts">
  import { onMount } from 'svelte';
  import { useUnsavedChangesGuard } from '$lib/utils/useUnsavedChangesGuard.svelte';
  import { api } from '$lib/utils/api';
  import { formatNumber } from '$lib/utils/formatters';
  import { t } from '$lib/i18n';
  import { isGuestMode } from '$lib/stores/appState.svelte';
  import ToggleField from '$lib/desktop/components/forms/ToggleField.svelte';
  let enabledMode = $state<'auto' | 'cuda'>('auto');
  const defaults = { autoRetrySec: 15, cudaRetrySec: 3, timeoutMS: 180 };
  const fields = [
    { key: 'autoRetrySec', label: 'gpuDrive.autoRetry', min: 5, max: 120, unit: 's' },
    { key: 'cudaRetrySec', label: 'gpuDrive.cudaRetry', min: 1, max: 60, unit: 's' },
    { key: 'timeoutMS', label: 'gpuDrive.timeout', min: 50, max: 1000, unit: 'ms' },
  ] as const;
  type Snapshot = {
    AutoRetrySec: number;
    CudaRetrySec: number;
    TimeoutMS: number;
    Mode: string;
    Device: string;
    Model: string;
    Issue: string;
    Last: number;
    gpu: string;
    Used: number | null;
    Total: number | null;
    Load: number | null;
    Temperature: number | null;
    kernels: number;
    ms: number;
    LatencyMS: number;
    Rate: number;
    Failures: number;
    Fallbacks: number;
    Returns: number;
    Queued: number;
    Calls: number;
  };
  const endpoint = '/api/v2/system/gpu-drive';
  let drive = $state<Snapshot | null>(null);
  let unavailable = $state(false);
  let failed = $state(false);
  let saving = $state<'saved' | 'error' | ''>('');
  let busy = $state(false);
  let stale = $state(false);
  type Tuning = typeof defaults;
  function tuning(s: Snapshot): Tuning {
    return { autoRetrySec: s.AutoRetrySec, cudaRetrySec: s.CudaRetrySec, timeoutMS: s.TimeoutMS };
  }
  let edits = $state<Partial<Tuning>>({});
  let current = $derived(drive ? tuning(drive) : defaults);
  let draft = $derived({ ...current, ...edits });
  let dirty = $derived(fields.some(field => draft[field.key] !== current[field.key]));
  let valid = $derived(
    fields.every(
      field =>
        Number.isInteger(draft[field.key]) &&
        draft[field.key] >= field.min &&
        draft[field.key] <= field.max
    )
  );
  useUnsavedChangesGuard(() => dirty);
  let seq = 0;
  let reading = false;
  async function refresh(mode?: string, changes?: Partial<Tuning>) {
    const writing = Boolean(mode || changes);
    if (busy || (!writing && reading)) return;
    if (!writing) reading = true;
    const request = ++seq;
    if (writing) {
      busy = true;
      saving = '';
    }
    try {
      const result = writing
        ? await api.put<Snapshot>(endpoint, changes ?? { mode })
        : await api.get<Snapshot | null>(endpoint);
      if (request !== seq) return;
      unavailable = !writing && result === null;
      if (unavailable) {
        drive = null;
        edits = {};
        failed = false;
        saving = '';
        return;
      }
      if (!result?.Mode || (mode && mode !== result.Mode)) throw new Error('Invalid GPU mode');
      if (result.Mode === 'auto' || result.Mode === 'cuda') enabledMode = result.Mode;
      else if (result.Mode !== 'cpu') throw new Error('Unknown GPU mode');
      if (
        changes &&
        fields.some(
          field => field.key in changes && tuning(result)[field.key] !== changes[field.key]
        )
      )
        throw new Error('Settings not applied');
      if (changes) edits = {};
      else {
        const saved = tuning(result);
        for (const field of fields) {
          if (edits[field.key] === saved[field.key]) delete edits[field.key];
        }
      }
      drive = result;
      failed = false;
      stale = !drive?.Last || Date.now() - drive.Last > 30000;
      saving = writing ? 'saved' : '';
    } catch {
      if (request === seq) {
        stale = true;
        failed = true;
        saving = writing ? 'error' : '';
      }
    } finally {
      if (writing) busy = false;
      else reading = false;
    }
  }
  onMount(() => {
    if (isGuestMode()) return;
    void refresh();
    const timer = setInterval(() => {
      if (!busy && !document.hidden) void refresh();
    }, 4000);
    return () => {
      seq++;
      clearInterval(timer);
    };
  });
</script>

{#if !isGuestMode()}
  <section class="drive" aria-label={t('gpuDrive.settings')}>
    <header>
      <div>
        <strong>{t('gpuDrive.settings')}</strong>
        {#if drive}<div class="model">{drive.Model}</div>{/if}
      </div>
      {#if drive}
        <div class="controls" role="group" aria-label={t('gpuDrive.acceleration')}>
          <ToggleField
            variant="inline"
            label={t('gpuDrive.acceleration')}
            value={drive.Mode !== 'cpu'}
            disabled={busy || failed}
            onUpdate={enable => void refresh(enable ? enabledMode : 'cpu')}
          />
          {#if drive.Mode === 'cpu'}<b>CPU</b>{:else}
            {#each ['auto', 'cuda'] as mode (mode)}
              <button
                type="button"
                disabled={busy || failed}
                aria-pressed={drive.Mode === mode}
                onclick={() => void refresh(mode)}
              >
                {mode.toUpperCase()}
              </button>
            {/each}{/if}
        </div>
      {/if}
    </header>
    {#if unavailable && !failed}<p>{t('pageTitle.settingsNotAvailable')}</p>{:else}
      <p>{t('gpuDrive.help')}</p>
      <p role="status">
        {busy || (!drive && !failed)
          ? t('common.loading')
          : saving === 'error'
            ? t('notifications.content.settings.saveFailed')
            : dirty
              ? t('settings.actions.unsavedChanges')
              : saving === 'saved'
                ? t('settings.autoSave.saved')
                : ''}
      </p>
      {#if failed}
        <div role="alert">
          {t('common.error')}
          <button type="button" disabled={busy} onclick={() => void refresh()}>
            {t('common.retry')}
          </button>
        </div>
      {:else if drive}
        {#if drive.Issue}<p role="alert">
            {t('common.error')} · {drive.Issue === 'config'
              ? t('gpuDrive.settings')
              : drive.Issue === 'worker'
                ? 'CUDA'
                : 'CPU'}{#if !stale && drive.Issue === 'worker'}
              · {t('gpuDrive.fallback')} · {drive.Device}{/if}
          </p>{/if}
        {#if fields.every(field => Number.isInteger(current[field.key]))}
          <form
            onsubmit={event => {
              event.preventDefault();
              if (drive && dirty && valid && !busy) void refresh(undefined, { ...edits });
            }}
          >
            <h2>{t('gpuDrive.tuning')}</h2>
            <p>{t('gpuDrive.retryHelp')} {t('gpuDrive.timeoutHelp')}</p>
            <div class="fields">
              {#each fields as field (field.key)}
                <label>
                  <span>{t(field.label)}</span>
                  <span class="entry">
                    <input
                      type="number"
                      inputmode="numeric"
                      name={field.key}
                      min={field.min}
                      max={field.max}
                      step="1"
                      required
                      disabled={busy}
                      value={draft[field.key]}
                      oninput={event => {
                        const value = event.currentTarget.valueAsNumber;
                        if (value === current[field.key]) delete edits[field.key];
                        else edits[field.key] = value;
                        saving = '';
                      }}
                    />
                    <span>{field.unit}</span>
                  </span>
                  <small>{field.min}–{field.max} {field.unit}</small>
                </label>
              {/each}
            </div>
            {#if !valid}<p role="alert">{t('gpuDrive.invalid')}</p>{/if}
            <div class="actions">
              <button
                type="button"
                disabled={busy}
                onclick={() => {
                  edits = {};
                  for (const field of fields) {
                    if (current[field.key] !== defaults[field.key])
                      edits[field.key] = defaults[field.key];
                  }
                  saving = '';
                }}
              >
                {t('gpuDrive.defaults')}
              </button>
              <button type="submit" disabled={!valid || !dirty || busy}>
                {t('gpuDrive.save')}
              </button>
            </div>
          </form>
        {/if}
        <h2>{t('gpuDrive.metrics')}</h2>
        <div class="numbers">
          <div>{t('gpuDrive.last')}<b>{stale ? t('gpuDrive.stale') : drive.Device}</b></div>

          <div>
            {t('gpuDrive.latency')}<b>{stale ? '—' : formatNumber(drive.LatencyMS, 2) + ' ms'}</b>
          </div>
          <div>
            {t('system.inference.throughput')}<b>
              {stale ? '—' : formatNumber(drive.Rate, 2) + ' / s'}
            </b>
          </div>
          {#if !stale && drive.kernels}
            <div>NVIDIA CUDA<b>{drive.gpu || 'GPU 0'}</b></div>
            <div>{t('gpuDrive.gpuTime')}<b>{formatNumber(drive.ms, 2)} ms</b></div>
            <div>
              VRAM · {t('gpuDrive.card')}<b>
                {drive.Used == null || drive.Total == null
                  ? '—'
                  : drive.Used + ' / ' + drive.Total + ' MiB'}
              </b>
            </div>
            <div>
              {t('gpuDrive.card')} · {t('gpuDrive.load')}<b>
                {drive.Load == null || drive.Temperature == null
                  ? '—'
                  : drive.Load + '% · ' + drive.Temperature + ' °C'}
              </b>
            </div>
          {/if}
          <div>{t('gpuDrive.queue')}<b>{drive.Queued}</b></div>
          <div>{t('notifications.filters.errors')}<b>{drive.Failures}</b></div>
          <div>{t('gpuDrive.fallback')}<b>{drive.Fallbacks}</b></div>
          <div>{t('gpuDrive.recovery')}<b>{drive.Returns}</b></div>
        </div>
      {/if}
    {/if}
  </section>
{/if}

<style>
  .drive {
    border: 1px solid #879abc55;
    padding: clamp(8px, 2vw, 20px);
    margin-bottom: 1rem;
    overflow-wrap: anywhere;
    border-radius: 1rem;
    background: var(--color-base-100);
    font-size: 0.82rem;
  }
  header,
  .controls {
    display: flex;
    align-items: center;
    gap: 1rem;
    flex-wrap: wrap;
  }
  header {
    margin: 1rem 0;
  }
  strong {
    font-size: 1.3rem;
    letter-spacing: -0.03em;
  }
  .model {
    overflow-wrap: anywhere;
    opacity: 0.78;
  }
  .controls {
    margin-left: auto;
    gap: 0.65rem;
  }
  button {
    border: 1px solid #899bb55c;
    border-radius: 0.5rem;
    min-height: 44px;
    padding: 0.45rem 0.7rem;
    font-weight: 700;
    cursor: pointer;
  }
  button[aria-pressed='true'] {
    background: #155bc7;
    color: white;
  }
  form {
    border-block: 1px solid #879abc55;
    padding: 1.2rem 0;
    margin: 1.15rem 0;
  }
  h2 {
    font-size: 1.05rem;
    font-weight: 700;
    letter-spacing: -0.02em;
    margin-bottom: 0.45rem;
  }
  .fields {
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 190px), 1fr));
    gap: 1rem;
    margin: 1.15rem 0;
  }
  label {
    display: flex;
    flex-direction: column;
    gap: 0.32rem;
    font-weight: 600;
    min-width: 0;
  }
  .entry {
    display: flex;
    align-items: center;
    gap: 0.65rem;
    margin-top: auto;
  }
  small {
    font-size: 0.77rem;
    font-weight: 400;
    opacity: 0.8;
  }
  input {
    min-width: 0;
    width: 100%;
    border: 1px solid #8494ac;
    border-radius: 0.5rem;
    padding: 0.6rem 0.8rem;
    font-size: 1rem;
    font-variant-numeric: tabular-nums;
    background: var(--color-base-100);
  }
  input:invalid {
    border-color: var(--color-error);
  }
  .entry span {
    min-width: 1.6rem;
  }
  .actions {
    display: flex;
    flex-wrap: wrap;
    justify-content: flex-end;
    gap: 0.65rem;
  }
  button[type='submit'] {
    background: #155bc7;
    color: white;
  }
  button:disabled {
    opacity: 0.55;
    cursor: default;
  }
  button:not(:disabled):hover {
    border-color: var(--color-primary);
  }
  [role='alert'] {
    color: var(--color-error);
    margin: 0.5rem 0;
  }
  .numbers {
    margin: 1rem 0;
    display: grid;
    grid-template-columns: repeat(auto-fit, minmax(min(100%, 165px), 1fr));
    gap: 0.5rem;
  }
  .numbers div {
    padding: 0.75rem;
    border-radius: 0.55rem;
    background: #6494d612;
  }
  b {
    display: block;
    font-variant-numeric: tabular-nums;
    font-size: 0.95rem;
    margin-top: 0.25rem;
  }
</style>
