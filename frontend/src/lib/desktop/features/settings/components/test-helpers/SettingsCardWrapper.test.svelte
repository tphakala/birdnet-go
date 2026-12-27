<!--
  Test wrapper component for SettingsCard
  Used to test snippet props in Svelte 5
-->
<script lang="ts">
  import SettingsCard from '../SettingsCard.svelte';

  interface Props {
    title?: string;
    description?: string;
    hasChanges?: boolean;
    className?: string;
    padding?: boolean;
    showCustomHeader?: boolean;
    showCustomFooter?: boolean;
    childContent?: string;
    headerContent?: string;
    footerContent?: string;
  }

  let {
    title = '',
    description = '',
    hasChanges = false,
    className = '',
    padding = true,
    showCustomHeader = false,
    showCustomFooter = false,
    childContent = '',
    headerContent = '',
    footerContent = '',
  }: Props = $props();
</script>

<SettingsCard {title} {description} {hasChanges} {className} {padding}>
  {#snippet children()}
    {#if childContent}
      <div data-testid="child-content">{childContent}</div>
    {/if}
  {/snippet}

  {#snippet header()}
    {#if showCustomHeader}
      <div data-testid="custom-header">{headerContent}</div>
    {/if}
  {/snippet}

  {#snippet footer()}
    {#if showCustomFooter}
      <div data-testid="custom-footer">{footerContent}</div>
    {/if}
  {/snippet}
</SettingsCard>
