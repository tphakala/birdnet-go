<!--
  Test wrapper component for SettingsButton
  Used to test snippet props in Svelte 5
-->
<script lang="ts">
  import SettingsButton from '../SettingsButton.svelte';

  interface Props {
    loading?: boolean;
    loadingText?: string;
    disabled?: boolean;
    className?: string;
    onclick?: () => void;
    childContent?: string;
  }

  let {
    loading = false,
    loadingText = '',
    disabled = false,
    className = '',
    onclick,
    childContent = '',
  }: Props = $props();
</script>

<SettingsButton {loading} {loadingText} {disabled} {className} {onclick}>
  {#snippet children()}
    {#if childContent}
      <span data-testid="button-content">{childContent}</span>
    {/if}
  {/snippet}
</SettingsButton>
