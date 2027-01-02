<script module lang="ts">
  // Shells currently mounted; a discard that waits for a save must not run over a new visit.
  let liveShells = 0;
</script>

<script lang="ts">
  import { onMount } from 'svelte';
  import { get } from 'svelte/store';
  import { settingsStore, settingsActions, hasUnsavedChanges } from '$lib/stores/settings';
  import { useUnsavedChangesGuard } from '$lib/utils/useUnsavedChangesGuard.svelte';
  import { isSettingsPath } from '$lib/utils/settingsAlias';
  import { safeGet } from '$lib/utils/security';
  import { t } from '$lib/i18n';
  import { navigation } from '$lib/stores/navigation.svelte';

  // SPINNER CONTROL: Set to false to disable loading spinners (reduces flickering)
  // Change back to true to re-enable spinners for testing
  const ENABLE_LOADING_SPINNERS = false;
  import MainSettingsSection from '$lib/desktop/features/settings/pages/MainSettingsPage.svelte';
  import AudioSettingsSection from '$lib/desktop/features/settings/pages/AudioSettingsPage.svelte';
  import FilterSettingsSection from '$lib/desktop/features/settings/pages/FilterSettingsPage.svelte';
  import IntegrationSettingsSection from '$lib/desktop/features/settings/pages/IntegrationSettingsPage.svelte';
  import SecuritySettingsSection from '$lib/desktop/features/settings/pages/SecuritySettingsPage.svelte';
  import SupportSettingsSection from '$lib/desktop/features/settings/pages/SupportSettingsPage.svelte';
  import SpeciesSettingsSection from '$lib/desktop/features/settings/pages/SpeciesSettingsPage.svelte';
  import NotificationsSettingsSection from '$lib/desktop/features/settings/pages/NotificationsSettingsPage.svelte';
  import UserInterfaceSettingsSection from '$lib/desktop/features/settings/pages/UserInterfaceSettingsPage.svelte';
  import Drive from './Drive.svelte';
  import AnalysisSettingsSection from '$lib/desktop/features/settings/pages/AnalysisSettingsPage.svelte';
  import ErrorAlert from '$lib/desktop/components/ui/ErrorAlert.svelte';
  import LoadingSpinner from '$lib/desktop/components/ui/LoadingSpinner.svelte';

  // Map URL paths to section names
  const sectionMap: Record<string, string> = {
    analysis: 'analysis',
    gpu: 'gpu',
    main: 'node',
    userinterface: 'userinterface',
    audio: 'audio',
    detectionfilters: 'filters',
    integrations: 'integration',
    security: 'security',
    species: 'species',
    notifications: 'notifications',
    support: 'support',
  };

  // Get current section from a path
  function getSectionFromPath(path: string): string {
    const parts = path.split('/');
    const lastPart = parts[parts.length - 1];
    return safeGet(sectionMap, lastPart, 'node');
  }

  // Derive current section from navigation store's reactive path
  // This automatically updates when SPA navigation changes the path
  let currentSection = $derived(getSectionFromPath(navigation.currentPath));

  // Get store values
  let store = $derived($settingsStore);

  // Moving between settings sub-pages keeps this shell and the shared store, so only leaving
  // Settings asks.
  useUnsavedChangesGuard(() => get(hasUnsavedChanges), {
    allows: to => isSettingsPath(to.path),
  });

  // Load settings data on mount
  onMount(() => {
    settingsActions.loadSettings();

    liveShells += 1;

    return () => {
      liveShells -= 1;
      // The edits live in a store other pages read (dashboard cards) and the next visit reloads
      // over them, so leaving discards them.
      if (!get(hasUnsavedChanges)) return;
      if (!get(settingsStore).isSaving) {
        settingsActions.resetAllSettings();
        return;
      }
      // A save in flight would send the reset data, so wait for it. isSaving going false only says
      // one save ended: another may be queued behind it, so wait until the store is idle. A failed
      // save leaves the edits in the store; discard them then, unless Settings was opened again.
      const unsubscribe = settingsStore.subscribe(state => {
        if (state.isSaving) return;
        unsubscribe();
        void settingsActions.whenIdle().then(() => {
          if (!get(settingsStore).isSaving && liveShells === 0 && get(hasUnsavedChanges)) {
            settingsActions.resetAllSettings();
          }
        });
      });
    };
  });
</script>

<main class="col-span-12 w-full">
  <!-- Restart-required is shown by the global RestartBanner (RootLayout),
       driven by backend restart state. -->

  <!-- Global Error Display -->
  {#if store.error}
    <div class="mb-6">
      <!-- A save failure the store showed as a toast was already announced by the toast,
           so the banner announces only errors no toast showed. -->
      <ErrorAlert
        message={store.error}
        dismissible
        role={store.errorToasted ? undefined : 'alert'}
        onDismiss={() => settingsActions.clearError()}
      />
    </div>
  {/if}

  <!-- Loading State -->
  {#if ENABLE_LOADING_SPINNERS && store.isLoading}
    <div class="flex justify-center items-center py-12">
      <LoadingSpinner size="lg" />
      <span class="ml-3 text-lg">{t('common.ui.loadingSettings')}</span>
    </div>
  {:else}
    <!-- Settings Content -->
    <div class="space-y-6">
      {#if currentSection === 'analysis'}
        <AnalysisSettingsSection />
      {:else if currentSection === 'gpu'}
        <Drive />
      {:else if currentSection === 'node'}
        <MainSettingsSection />
      {:else if currentSection === 'userinterface'}
        <UserInterfaceSettingsSection />
      {:else if currentSection === 'audio'}
        <AudioSettingsSection />
      {:else if currentSection === 'filters'}
        <FilterSettingsSection />
      {:else if currentSection === 'integration'}
        <IntegrationSettingsSection />
      {:else if currentSection === 'security'}
        <SecuritySettingsSection />
      {:else if currentSection === 'species'}
        <SpeciesSettingsSection />
      {:else if currentSection === 'notifications'}
        <NotificationsSettingsSection />
      {:else if currentSection === 'support'}
        <SupportSettingsSection />
      {:else}
        <div class="rounded-lg bg-[var(--color-base-100)] shadow-sm p-6">
          <div class="text-center py-12 text-[var(--color-base-content)] opacity-70">
            <h2 class="text-xl font-semibold mb-2">{t('common.ui.settingsNotFound')}</h2>
            <p>{t('common.ui.sectionNotFound', { section: currentSection })}</p>
          </div>
        </div>
      {/if}
    </div>
  {/if}
</main>
