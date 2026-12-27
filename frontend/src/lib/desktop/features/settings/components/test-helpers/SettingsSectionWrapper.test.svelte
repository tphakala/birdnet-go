<!--
  Test wrapper component for SettingsSection
  Used to test snippet props in Svelte 5
-->
<script lang="ts">
  import SettingsSection from '../SettingsSection.svelte';

  interface Props {
    title?: string;
    description?: string;
    hasChanges?: boolean;
    originalData?: unknown;
    currentData?: unknown;
    className?: string;
    defaultOpen?: boolean;
    childContent?: string;
  }

  let {
    title = '',
    description = '',
    hasChanges,
    originalData,
    currentData,
    className = '',
    defaultOpen,
    childContent = '',
  }: Props = $props();
</script>

<SettingsSection
  {title}
  {description}
  {hasChanges}
  {originalData}
  {currentData}
  {className}
  {defaultOpen}
>
  {#snippet children()}
    {#if childContent}
      <div data-testid="section-content">{childContent}</div>
    {/if}
  {/snippet}
</SettingsSection>
