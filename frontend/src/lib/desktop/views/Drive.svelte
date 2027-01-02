<script lang="ts">
  import { onMount } from 'svelte';
  import { useUnsavedChangesGuard } from '$lib/utils/useUnsavedChangesGuard.svelte';
  import { api } from '$lib/utils/api';
  import { buildAppUrl } from '$lib/utils/urlHelpers';
  import {
    type DriveSnapshot as Snapshot,
    driveEndpoint as endpoint,
    drivePollMs,
    issueKey,
  } from './gpuDrive';
  import { t } from '$lib/i18n';
  import { loggers } from '$lib/utils/logger';
  import { isGuestMode } from '$lib/stores/appState.svelte';
  import Skeleton from '$lib/desktop/components/ui/Skeleton.svelte';
  import ToggleField from '$lib/desktop/components/forms/ToggleField.svelte';
  const logger = loggers.ui;
  let enabledMode = $state<'auto' | 'cuda'>('auto');
  const defaults = { autoRetrySec: 15, cudaRetrySec: 3, timeoutMS: 180 };
  const fields = [
    { key: 'autoRetrySec', label: 'gpuDrive.autoRetry', min: 5, max: 120, unit: 's' },
    { key: 'cudaRetrySec', label: 'gpuDrive.cudaRetry', min: 1, max: 60, unit: 's' },
    { key: 'timeoutMS', label: 'gpuDrive.timeout', min: 50, max: 1000, unit: 'ms' },
  ] as const;
  let drive = $state<Snapshot | null>(null);
  let unavailable = $state(false);
  let failed = $state(false);
  let saving = $state<'saved' | 'error' | ''>('');
  let busy = $state(false);
  type Tuning = typeof defaults;
  function tuning(s: Snapshot): Tuning {
    return { autoRetrySec: s.AutoRetrySec, cudaRetrySec: s.CudaRetrySec, timeoutMS: s.TimeoutMS };
  }
  const formId = $props.id();
  const statusId = formId + '-status';
  const saveHelpId = formId + '-save-help';
  let touched = $state<Partial<Record<keyof Tuning, boolean>>>({});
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
  let saveBlocked = $derived(
    !valid ? t('gpuDrive.invalid') : !dirty ? t('settings.actions.noChangesToSave') : ''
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
      // A poll keeps the result of the last save until the user edits or saves again.
      if (writing) saving = 'saved';
    } catch (error) {
      if (request === seq) {
        logger.error('GPU settings request failed', error, { component: 'Drive', writing });
        if (writing) saving = 'error';
        else failed = true;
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
    }, drivePollMs);
    return () => {
      seq++;
      clearInterval(timer);
    };
  });
</script>

{#if !isGuestMode()}
  <section class="drive" aria-label={t('settings.sections.gpu')}>
    <header>
      <div>
        <strong>{t('settings.sections.gpu')}</strong>
        <div>
          <a class="text-primary underline" href={buildAppUrl('/ui/system/inference')}>
            {t('system.sections.inference')} · {t('gpuDrive.metrics')}
          </a>
        </div>
      </div>
      {#if drive}
        <div class="controls" role="group" aria-label={t('gpuDrive.acceleration')}>
          <ToggleField
            variant="inline"
            label={t('gpuDrive.acceleration')}
            value={drive.Mode !== 'cpu'}
            disabled={busy || failed}
            describedBy={statusId}
            onUpdate={enable => void refresh(enable ? enabledMode : 'cpu')}
          />
          {#if drive.Mode === 'cpu'}<b>CPU</b>{:else}
            {#each ['auto', 'cuda'] as mode (mode)}
              <button
                type="button"
                aria-disabled={busy || failed ? 'true' : undefined}
                aria-describedby={busy || failed ? statusId : undefined}
                aria-pressed={drive.Mode === mode}
                onclick={() => {
                  if (!busy && !failed) void refresh(mode);
                }}
              >
                {mode.toUpperCase()}
              </button>
            {/each}{/if}
        </div>
      {:else if !unavailable && !failed}
        <div class="controls"><Skeleton className="h-11 w-48" /></div>
      {/if}
    </header>
    {#if unavailable && !failed}<p>{t('gpuDrive.notConfigured')}</p>{:else}
      <p>{t('gpuDrive.help')}</p>
      <p id={statusId} role="status">
        {busy
          ? t('settings.actions.saving')
          : !drive && !failed
            ? t('common.loading')
            : saving === 'error'
              ? t('notifications.content.settings.saveFailed')
              : failed
                ? t('gpuDrive.loadFailed')
                : dirty
                  ? t('settings.actions.unsavedChanges')
                  : saving === 'saved'
                    ? t('settings.autoSave.saved')
                    : ''}
      </p>
      {#if failed}
        <div role="alert">
          {t('gpuDrive.loadFailed')}
          <button
            type="button"
            aria-disabled={busy ? 'true' : undefined}
            aria-describedby={busy ? statusId : undefined}
            onclick={() => void refresh()}
          >
            {t('common.retry')}
          </button>
        </div>
      {/if}
      {#if saving === 'error'}
        <div role="alert">{t('notifications.content.settings.saveFailed')}</div>
      {/if}
      {#if !drive && !failed}
        <div class="skeleton" data-testid="gpu-drive-skeleton">
          <Skeleton className="h-5 w-40" />
          <Skeleton className="h-4 w-full" />
          <div class="fields">
            {#each fields as field (field.key)}
              <div class="skeleton-field">
                <Skeleton className="h-4 w-32" />
                <Skeleton className="h-11 w-full" />
                <Skeleton className="h-3 w-20" />
              </div>
            {/each}
          </div>
          <div class="actions">
            <Skeleton className="h-11 w-32" />
            <Skeleton className="h-11 w-24" />
          </div>
        </div>
      {:else if drive}
        {#if drive.Issue === 'config'}<p role="alert">
            {t(issueKey(drive.Issue))}
          </p>{/if}
        {#if fields.every(field => Number.isInteger(current[field.key]))}
          <form
            novalidate
            onsubmit={event => {
              event.preventDefault();
              for (const field of fields) touched[field.key] = true;
              if (drive && dirty && valid && !busy) void refresh(undefined, { ...edits });
            }}
          >
            <h2>{t('gpuDrive.tuning')}</h2>
            <p>{t('gpuDrive.retryHelp')} {t('gpuDrive.timeoutHelp')}</p>
            <div class="fields">
              {#each fields as field (field.key)}
                {@const invalid =
                  touched[field.key] &&
                  (!Number.isInteger(draft[field.key]) ||
                    draft[field.key] < field.min ||
                    draft[field.key] > field.max)}
                {@const hint = formId + '-' + field.key}
                <div class="field">
                  <label for={hint + '-input'}>{t(field.label)}</label>
                  <span class="entry">
                    <input
                      id={hint + '-input'}
                      type="number"
                      inputmode="numeric"
                      name={field.key}
                      aria-invalid={invalid || undefined}
                      aria-describedby={busy ? `${hint} ${statusId}` : hint}
                      onblur={() => {
                        touched[field.key] = true;
                      }}
                      min={field.min}
                      max={field.max}
                      step="1"
                      required
                      readonly={busy}
                      aria-disabled={busy ? 'true' : undefined}
                      value={draft[field.key]}
                      oninput={event => {
                        const value = event.currentTarget.valueAsNumber;
                        touched[field.key] = false;
                        if (value === current[field.key]) delete edits[field.key];
                        else edits[field.key] = value;
                        saving = '';
                      }}
                    />
                    <span>{field.unit}</span>
                  </span>
                  <small id={hint}>
                    {#if invalid}<span role="alert">
                        {Number.isNaN(draft[field.key])
                          ? t('common.validation.required')
                          : t('gpuDrive.invalid')}
                      </span>{/if}{field.min}–{field.max}
                    {field.unit}
                  </small>
                </div>
              {/each}
            </div>

            <div class="actions">
              <button
                type="button"
                aria-disabled={busy ? 'true' : undefined}
                aria-describedby={busy ? statusId : undefined}
                onclick={() => {
                  if (busy) return;
                  touched = {};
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
              <button
                type="submit"
                aria-disabled={saveBlocked || busy ? 'true' : undefined}
                aria-describedby={busy ? statusId : saveBlocked ? saveHelpId : undefined}
              >
                {t('gpuDrive.save')}
              </button>
            </div>
            <p id={saveHelpId} class="save-help">{saveBlocked}</p>
          </form>
        {/if}
      {/if}
    {/if}
  </section>
{/if}

<style>
  .drive {
    border: 1px solid var(--border-100);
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

  .controls {
    margin-left: auto;
    gap: 0.65rem;
  }

  button {
    border: 1px solid var(--border-200);
    border-radius: 0.5rem;
    min-height: 44px;
    padding: 0.45rem 0.7rem;
    font-weight: 700;
    cursor: pointer;
  }

  button[aria-pressed='true'] {
    background: var(--color-primary);
    color: var(--color-primary-content);
  }

  form {
    border-block: 1px solid var(--border-100);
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

  .field {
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
    color: var(--text-muted);
  }

  input {
    min-width: 0;
    width: 100%;
    border: 1px solid var(--border-200);
    border-radius: 0.5rem;
    padding: 0.6rem 0.8rem;
    font-size: 1rem;
    font-variant-numeric: tabular-nums;
    background: var(--color-base-100);
  }

  input[aria-invalid='true'] {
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
    background: var(--color-primary);
    color: var(--color-primary-content);
  }

  button[aria-disabled='true'] {
    border-color: var(--color-base-300);
    background: var(--color-base-200);
    color: var(--text-muted);
    cursor: not-allowed;
  }

  .save-help {
    min-height: 1.5em;
    margin-top: 0.4rem;
    text-align: right;
    color: var(--text-muted);
  }

  .skeleton {
    border-block: 1px solid var(--border-100);
    padding: 1.2rem 0;
    margin: 1.15rem 0;
  }

  .skeleton-field {
    display: flex;
    flex-direction: column;
    gap: 0.32rem;
    min-width: 0;
  }

  button:not([aria-disabled='true']):hover {
    border-color: var(--color-primary);
  }

  [role='alert'] {
    color: var(--text-error);
    margin: 0.5rem 0;
  }
</style>
