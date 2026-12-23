<!--
  SourceBadge.svelte

  A compact badge displaying the audio source (microphone/RTSP stream) name.
  Designed for overlay on spectrogram cards, matching the style of
  ConfidenceBadge and WeatherBadge.

  Props:
  - detection: Detection - The detection data (uses detection.source)
  - variant?: 'overlay' | 'inline' - Visual style (overlay for cards, inline for text)
  - className?: string - Additional CSS classes
-->
<script lang="ts">
  import type { Detection, SourceInfo } from '$lib/types/detection.types';
  import { settingsStore } from '$lib/stores/settings';
  import { getFriendlyAudioSourceName } from '$lib/utils/audioSourceLabel';
  import { isAuthenticated } from '$lib/utils/auth';
  import { cn } from '$lib/utils/cn';
  import { Mic } from '@lucide/svelte';
  import { t } from '$lib/i18n';

  interface Props {
    detection: Pick<Detection, 'source'> | { source?: SourceInfo | null };
    variant?: 'overlay' | 'inline';
    className?: string;
  }

  let { detection, variant = 'overlay', className = '' }: Props = $props();

  // Source labels are private data: user-named streams and URL-derived
  // display names can reveal internal hostnames, IPs, and stream paths.
  // Never render them for unauthenticated viewers.
  let sourceLabel = $derived(
    $isAuthenticated
      ? getFriendlyAudioSourceName(
          detection.source,
          $settingsStore?.formData?.realtime?.audio?.sources,
          $settingsStore?.formData?.realtime?.rtsp?.streams
        )
      : null
  );

  // For the overlay variant (spectrogram cards): suppress only when the detection
  // comes from the single active source, since the label then adds no value. Cards
  // also show history, so a detection from a source that has since been renamed,
  // disabled or removed keeps its label. Inline variant always shows.
  // Settings know a source by name and device/URL, not by the id a detection
  // carries, so the resolved name is what can be compared.
  const isOnlyActiveSource = $derived.by(() => {
    const realtime = $settingsStore?.formData?.realtime;
    const activeNames = [
      ...(realtime?.audio?.sources ?? []).map(s => s.name || s.device),
      ...(realtime?.rtsp?.streams ?? []).filter(s => s.enabled).map(s => s.name || s.url),
    ];
    return activeNames.length === 1 && activeNames[0] === sourceLabel;
  });
</script>

{#if sourceLabel && (variant !== 'overlay' || !isOnlyActiveSource)}
  <div
    class={cn(variant === 'overlay' ? 'source-badge-overlay' : 'source-badge-inline', className)}
    title={sourceLabel}
    role="img"
    aria-label="{t('detections.metadata.source')}: {sourceLabel}"
  >
    <Mic class="size-3" />
    <span class="source-label">{sourceLabel}</span>
  </div>
{/if}

<style>
  /* Overlay variant: for spectrogram card overlays (dark background) */
  .source-badge-overlay {
    display: flex;
    align-items: center;
    gap: 0.25rem;
    padding: 0.25rem 0.5rem;
    border-radius: 9999px;
    background-color: rgb(0 0 0 / 0.5);
    backdrop-filter: blur(4px);
    box-shadow: 0 2px 4px rgb(0 0 0 / 0.2);
    max-width: 10rem;
    color: white;
  }

  /* Inline variant: for text contexts (light/themed background) */
  .source-badge-inline {
    display: inline-flex;
    align-items: center;
    gap: 0.25rem;
    padding: 0.125rem 0.5rem;
    border-radius: 9999px;
    background-color: var(--color-primary);
    color: var(--color-primary-content);
    font-size: 0.75rem;
    font-weight: 500;
    max-width: 10rem;
  }

  .source-label {
    font-size: 0.75rem;
    font-weight: 500;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
</style>
