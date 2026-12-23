<!--
  Species Settings Page Component
  
  Purpose: Configure species-specific settings for BirdNET-Go including always include/exclude
  lists and custom configurations with thresholds, intervals, and actions.
  
  Features:
  - Always include species list management
  - Always exclude species list management
  - Custom species configurations with threshold and interval settings
  - Action configuration for species-specific commands
  - Taxonomy synonym override management for image lookups
  - Species autocomplete with API-loaded predictions
  - Real-time validation and change detection
  
  Props: None - This is a page component that uses global settings stores
  
  Performance Optimizations:
  - Removed page-level loading spinner to prevent flickering
  - Reactive settings with $derived instead of $state + $effect
  - Cached CSRF token to avoid repeated DOM queries
  - API state management for species list loading
  - Reactive change detection with $derived
  - Efficient prediction filtering
  
  @component
-->
<script lang="ts">
  import { onMount, onDestroy, untrack, tick } from 'svelte';
  import { downloadBlob } from '$lib/utils/fileHelpers';
  import SpeciesInput from '$lib/desktop/components/forms/SpeciesInput.svelte';
  import TextInput from '$lib/desktop/components/forms/TextInput.svelte';
  import ToggleField from '$lib/desktop/components/forms/ToggleField.svelte';
  import Button from '$lib/desktop/components/ui/Button.svelte';
  import SelectDropdown from '$lib/desktop/components/forms/SelectDropdown.svelte';
  import type { SelectOption } from '$lib/desktop/components/forms/SelectDropdown.types';
  import {
    settingsStore,
    settingsActions,
    speciesSettings,
    realtimeSettings,
    speciesTrackingSettings,
    lifeListSettings,
    SettingsChangedElsewhereError,
  } from '$lib/stores/settings';
  import { hasSettingsChanged } from '$lib/utils/settingsChanges';
  import type { SpeciesSettings } from '$lib/stores/settings';
  import SettingsSection from '$lib/desktop/features/settings/components/SettingsSection.svelte';
  import SettingsGroupLabel from '$lib/desktop/features/settings/components/SettingsGroupLabel.svelte';
  import SettingsTabs from '$lib/desktop/features/settings/components/SettingsTabs.svelte';
  import type { TabDefinition } from '$lib/desktop/features/settings/components/SettingsTabs.svelte';
  import SettingsNote from '$lib/desktop/features/settings/components/SettingsNote.svelte';
  import DynamicThresholdTab from '$lib/desktop/features/settings/components/DynamicThresholdTab.svelte';
  import SpeciesTable from '$lib/desktop/features/settings/components/SpeciesTable.svelte';
  import SpeciesListCard from '$lib/desktop/features/settings/components/SpeciesListCard.svelte';
  import SpeciesConfigEditor from '$lib/desktop/features/settings/components/SpeciesConfigEditor.svelte';
  import SpeciesConfigTable from '$lib/desktop/features/settings/components/SpeciesConfigTable.svelte';
  import LifeListImportField from '$lib/desktop/features/settings/components/LifeListImportField.svelte';
  import { t } from '$lib/i18n';
  import { loggers } from '$lib/utils/logger';
  import { safeGet } from '$lib/utils/security';
  import { api } from '$lib/utils/api';
  import { buildAppUrl } from '$lib/utils/urlHelpers';
  import { SETTINGS_ROUTES } from '$lib/utils/settingsRoutes';
  import { handleAppLinkClick } from '$lib/stores/navigation.svelte';
  import { getLocalDateString } from '$lib/utils/date';
  import {
    rangeFilterBanner,
    type RangeFilterStatusSummary,
  } from '$lib/desktop/features/settings/utils/rangeFilterBanner';
  import {
    compareActiveSpeciesForExport,
    resolveActiveSpeciesScores,
  } from '$lib/utils/speciesScores';
  import {
    buildSpeciesNameMaps,
    isSpeciesInList,
    normalizeForLookup,
    type SpeciesNameMaps,
  } from '$lib/utils/speciesNames';
  import { localizeSpeciesName } from '$lib/utils/speciesDisplay';
  import {
    rankPredictions,
    toLocalizedPredictions,
    type SpeciesPrediction,
  } from '$lib/utils/speciesPredictions';
  import {
    ArrowLeftRight,
    ChevronRight,
    Plus,
    Trash2,
    CirclePlus,
    CircleMinus,
    Settings2,
    ListCheck,
    MapPin,
    SlidersHorizontal,
    Clock,
    Bird,
    CalendarClock,
    Activity,
    TriangleAlert,
    Star,
    ListChecks,
    CalendarDays,
    Leaf,
    Sparkles,
  } from '@lucide/svelte';
  import { toastActions } from '$lib/stores/toast';

  const logger = loggers.settings;

  // ============================================================================
  // TRACKING SETTINGS CONSTANTS
  // Centralized defaults to avoid magic numbers and duplication
  // ============================================================================

  /** Month names for dropdown options */
  const MONTH_NAMES = [
    'january',
    'february',
    'march',
    'april',
    'may',
    'june',
    'july',
    'august',
    'september',
    'october',
    'november',
    'december',
  ] as const;

  /** Default season start dates (Northern Hemisphere astronomical seasons) */
  const SEASON_DEFAULTS = {
    spring: { startMonth: 3, startDay: 20 },
    summer: { startMonth: 6, startDay: 21 },
    fall: { startMonth: 9, startDay: 22 },
    winter: { startMonth: 12, startDay: 21 },
  } as const;

  /** Input validation limits */
  const TRACKING_LIMITS = {
    days: { min: 1, max: 365 },
    syncMinutes: { min: 1, max: 1440 },
    suppressionHours: { min: 0, max: 8760 },
    dayOfMonth: { min: 1, max: 31 },
  } as const;

  /** Default values for tracking settings */
  const TRACKING_DEFAULTS = {
    newSpeciesWindowDays: 7,
    syncIntervalMinutes: 60,
    notificationSuppressionHours: 24,
    yearlyTracking: {
      enabled: false,
      resetMonth: 1,
      resetDay: 1,
      windowDays: 7,
    },
    seasonalTracking: {
      enabled: false,
      windowDays: 7,
      seasons: SEASON_DEFAULTS,
    },
    infrequentTracking: {
      enabled: false,
      absenceDays: 14,
    },
  } as const;

  // ============================================================================
  // END TRACKING SETTINGS CONSTANTS
  // ============================================================================

  // Helper function to check if a value is a plain object
  function isPlainObject(value: unknown): value is Record<string, unknown> {
    return value !== null && typeof value === 'object' && !Array.isArray(value);
  }

  // Load species data on mount
  onMount(() => {
    loadSpeciesData();
  });

  // PERFORMANCE OPTIMIZATION: Reactive settings with proper defaults
  let settings = $derived(
    ((): SpeciesSettings => {
      const base: SpeciesSettings = $speciesSettings ?? {
        include: [],
        exclude: [],
        config: {},
      };

      // Ensure config is always a valid object to prevent Object.keys() errors
      return {
        include: base.include ?? [],
        exclude: base.exclude ?? [],
        config: isPlainObject(base.config) ? base.config : {},
      };
    })()
  );

  let store = $derived($settingsStore);

  // API State Management
  interface ApiState<T> {
    loading: boolean;
    error: string | null;
    data: T;
  }

  // Species list API state
  let speciesListState = $state<ApiState<string[]>>({
    loading: true,
    error: null,
    data: [],
  });

  // Active species types
  interface ActiveSpecies {
    commonName: string;
    scientificName: string;
    score: number;
    exportScore: number;
    exportOrder: number;
    isManuallyIncluded: boolean;
    hasCustomConfig: boolean;
  }

  interface ActiveSpeciesData {
    species: ActiveSpecies[];
    count: number;
    threshold: number;
    location: { latitude: number; longitude: number };
    lastUpdated: Date;
  }

  // Active species state - start with loading: true to prevent flash of "location not configured"
  let activeSpeciesState = $state<{
    loading: boolean;
    error: string | null;
    data: ActiveSpeciesData | null;
    locationNotConfigured: boolean;
    initialized: boolean; // Track if we've ever attempted to load
  }>({
    loading: true,
    error: null,
    data: null,
    locationNotConfigured: false,
    initialized: false,
  });

  // Range-filter health, fetched from /api/v2/range/status. Surfaces the silent
  // fail-open and fallback states from the range-filter robustness fixes so the user
  // is never unknowingly running unfiltered or with the wrong filter.
  let rangeFilterHealth = $state<RangeFilterStatusSummary | null>(null);

  // Derived banner descriptor for the Active tab. Null when the range filter is healthy
  // (or not applicable); a missing BirdNET Geomodel is reported with or without a location.
  let rangeFilterWarning = $derived(rangeFilterBanner(rangeFilterHealth));

  // Link to the Models tab, where the BirdNET Geomodel is installed.
  let modelsLinkAction = $derived({
    href: buildAppUrl(SETTINGS_ROUTES.analysisModels),
    label: t('settings.species.activeSpecies.rangeFilterHealth.openModels'),
  });

  // Search/filter/expand state is now handled inside SpeciesTable component

  // Bidirectional species name lookup maps, built from species API
  let speciesNameMaps = $state<SpeciesNameMaps>({
    commonToScientific: new Map(),
    scientificToCommon: new Map(),
    allNames: [],
  });

  // Scientific name predictions for taxonomy synonym autocomplete
  // Format: "ScientificName (CommonName)"
  let scientificNamePredictions = $state<string[]>([]);

  // Derived species list: contains both common and scientific names for bidirectional search
  let allSpecies = $derived(speciesListState.data);

  // Predictions paired with their localized labels and pre-normalized lookup keys.
  // Rebuilt only when the species list, name maps, or visitor locale change
  // (localizeSpeciesLabel reads the dictionary store, so this $derived tracks it and
  // refreshes labels on locale switch). Precomputing here keeps ~12k dictionary
  // lookups and NFC normalizations OUT of the per-keystroke filter hot path.
  let searchableSpecies = $derived(toLocalizedPredictions(allSpecies, localizeSpeciesLabel));

  // Species predictions state
  let includePredictions = $state<string[]>([]);
  let excludePredictions = $state<string[]>([]);
  let configPredictions = $state<string[]>([]);

  // Range-filtered probable-species set for the configured location, keyed by
  // normalized common AND scientific name. Lets the picker autocomplete rank
  // species probable at this location ahead of global look-alikes (e.g. native
  // woodpeckers ahead of exotic ones). Loaded independently of the Active tab,
  // since the pickers live on the Custom/Include/Exclude tabs.
  let localSpeciesSet = $state<Set<string>>(new Set());
  let isLoadingLocalSpecies = false;
  // Inputs (location + range threshold) the locality set was last loaded for. Lets the
  // loaders refresh when the user changes location or threshold while skipping a
  // redundant refetch when those inputs are unchanged. Plain (non-reactive) like the
  // loading guard; the picker-tab effect reads it via untrack.
  let localSpeciesKey: string | null = null;

  // Input values for species inputs
  let includeInputValue = $state('');
  let excludeInputValue = $state('');

  // Configuration form state
  let editingSpecies = $state<string | null>(null);
  let editorOpen = $state(false);
  let editorElement = $state<HTMLDivElement>();

  // Taxonomy synonyms management
  function updateSynonymPredictions(input: string) {
    synonymError = '';
    if (!input || input.length < 2) {
      synonymPredictions = [];
      return;
    }
    const lower = input.toLowerCase();
    synonymPredictions = scientificNamePredictions
      .filter(p => p.toLowerCase().includes(lower))
      .slice(0, 10);
  }

  function extractScientificName(prediction: string): string {
    // Format: "ScientificName (CommonName)": extract before the first opening paren
    // Use indexOf (not lastIndexOf) since scientific names never contain parentheses
    // but common names can, e.g., "Herring Gull (European)"
    const parenIndex = prediction.indexOf(' (');
    return parenIndex > 0 ? prediction.substring(0, parenIndex).trim() : prediction.trim();
  }

  function addSynonym() {
    synonymError = '';
    const birdnetName = synonymBirdnetName.trim();
    const updatedName = synonymUpdatedName.trim();

    // Validate updated name is not empty
    if (!updatedName) {
      synonymError = t('settings.species.synonyms.errors.emptyUpdatedName');
      return;
    }

    // Validate BirdNET name matches a known label (case-insensitive)
    if (!knownScientificNames.has(birdnetName.toLowerCase())) {
      synonymError = t('settings.species.synonyms.errors.unknownSpecies');
      return;
    }

    // Check for duplicate keys (case-insensitive)
    const existingKeys = Object.keys(synonyms).map(k => k.toLowerCase());
    if (existingKeys.includes(birdnetName.toLowerCase())) {
      synonymError = t('settings.species.synonyms.errors.duplicateKey');
      return;
    }

    // Add the synonym
    const updated = { ...synonyms, [birdnetName]: updatedName };
    settingsActions.updateTaxonomySynonyms(updated);

    // Reset form
    synonymBirdnetName = '';
    synonymUpdatedName = '';
    synonymPredictions = [];
    synonymError = '';
  }

  function removeSynonym(key: string) {
    const updated = { ...synonyms };
    // eslint-disable-next-line security/detect-object-injection -- key is from Object.entries iteration
    delete updated[key];
    settingsActions.updateTaxonomySynonyms(updated);
  }

  function handleSynonymPredictionSelect(prediction: string) {
    synonymBirdnetName = extractScientificName(prediction);
    synonymPredictions = [];
  }

  // PERFORMANCE OPTIMIZATION: Reactive change detection with $derived
  let includeHasChanges = $derived(
    hasSettingsChanged(
      store.originalData.realtime?.species?.include,
      store.formData.realtime?.species?.include
    )
  );

  let excludeHasChanges = $derived(
    hasSettingsChanged(
      store.originalData.realtime?.species?.exclude,
      store.formData.realtime?.species?.exclude
    )
  );

  let configHasChanges = $derived(
    hasSettingsChanged(
      store.originalData.realtime?.species?.config,
      store.formData.realtime?.species?.config
    )
  );

  let trackingHasChanges = $derived(
    hasSettingsChanged(
      store.originalData.realtime?.speciesTracking,
      store.formData.realtime?.speciesTracking
    )
  );

  let lifeListHasChanges = $derived(
    hasSettingsChanged(store.originalData.realtime?.lifeList, store.formData.realtime?.lifeList)
  );

  let synonymsHasChanges = $derived(
    hasSettingsChanged(store.originalData.taxonomySynonyms, store.formData.taxonomySynonyms)
  );

  // Taxonomy synonyms state
  let synonyms = $derived(store.formData.taxonomySynonyms ?? {});
  let synonymCount = $derived(Object.keys(synonyms).length);
  let knownScientificNames = $derived(
    new Set(Array.from(speciesNameMaps.commonToScientific.values()).map(n => n.toLowerCase()))
  );
  let synonymBirdnetName = $state('');
  let synonymUpdatedName = $state('');
  let synonymError = $state('');
  let synonymPredictions = $state<string[]>([]);

  // Tracking settings state
  let trackingSettings = $derived($speciesTrackingSettings);

  // Life list settings state. `species` is normalized to an array inside the
  // `lifeListSettings` derived store (a Go nil slice marshals to JSON null) —
  // that store is the single source of truth for this invariant, so the guard
  // is deliberately not repeated here.
  let lifeList = $derived($lifeListSettings);

  function setLifeListEnabled(enabled: boolean) {
    settingsActions.updateSection('realtime', {
      ...$realtimeSettings,
      lifeList: { ...lifeList, enabled },
    });
  }

  // A new CSV upload replaces the whole life list — see LifeListImportField's
  // doc comment. The CSV-level "N of M rows imported" summary is already
  // shown by LifeListImportField itself, so this deliberately does not fire
  // a second toast.
  function importLifeListSpecies(entries: string[]) {
    settingsActions.updateSection('realtime', {
      ...$realtimeSettings,
      lifeList: { ...lifeList, species: entries },
    });
  }

  function clearLifeList() {
    settingsActions.updateSection('realtime', {
      ...$realtimeSettings,
      lifeList: { ...lifeList, species: [] },
    });
  }

  // Month options for dropdown menus (derived once, used multiple times)
  let monthOptions = $derived(
    MONTH_NAMES.map((name, i) => ({
      value: String(i + 1),
      label: t(`settings.species.tracking.months.${name}`),
    })) as SelectOption[]
  );

  /**
   * Helper function to update tracking settings with proper defaults.
   * Reduces code duplication by centralizing the object construction.
   */
  function updateTrackingSettings(
    updates: Partial<{
      enabled: boolean;
      newSpeciesWindowDays: number;
      syncIntervalMinutes: number;
      notificationSuppressionHours: number;
      yearlyTracking: {
        enabled?: boolean;
        resetMonth?: number;
        resetDay?: number;
        windowDays?: number;
      };
      seasonalTracking: {
        enabled?: boolean;
        windowDays?: number;
        seasons?: Record<string, { startMonth: number; startDay: number }>;
      };
      infrequentTracking: {
        enabled?: boolean;
        absenceDays?: number;
      };
    }>
  ) {
    settingsActions.updateSection('realtime', {
      ...$realtimeSettings,
      speciesTracking: {
        enabled: updates.enabled ?? trackingSettings?.enabled ?? true,
        newSpeciesWindowDays:
          updates.newSpeciesWindowDays ??
          trackingSettings?.newSpeciesWindowDays ??
          TRACKING_DEFAULTS.newSpeciesWindowDays,
        syncIntervalMinutes:
          updates.syncIntervalMinutes ??
          trackingSettings?.syncIntervalMinutes ??
          TRACKING_DEFAULTS.syncIntervalMinutes,
        notificationSuppressionHours:
          updates.notificationSuppressionHours ??
          trackingSettings?.notificationSuppressionHours ??
          TRACKING_DEFAULTS.notificationSuppressionHours,
        yearlyTracking: updates.yearlyTracking
          ? {
              enabled:
                updates.yearlyTracking.enabled ??
                trackingSettings?.yearlyTracking?.enabled ??
                TRACKING_DEFAULTS.yearlyTracking.enabled,
              resetMonth:
                updates.yearlyTracking.resetMonth ??
                trackingSettings?.yearlyTracking?.resetMonth ??
                TRACKING_DEFAULTS.yearlyTracking.resetMonth,
              resetDay:
                updates.yearlyTracking.resetDay ??
                trackingSettings?.yearlyTracking?.resetDay ??
                TRACKING_DEFAULTS.yearlyTracking.resetDay,
              windowDays:
                updates.yearlyTracking.windowDays ??
                trackingSettings?.yearlyTracking?.windowDays ??
                TRACKING_DEFAULTS.yearlyTracking.windowDays,
            }
          : (trackingSettings?.yearlyTracking ?? { ...TRACKING_DEFAULTS.yearlyTracking }),
        seasonalTracking: updates.seasonalTracking
          ? {
              enabled:
                updates.seasonalTracking.enabled ??
                trackingSettings?.seasonalTracking?.enabled ??
                TRACKING_DEFAULTS.seasonalTracking.enabled,
              windowDays:
                updates.seasonalTracking.windowDays ??
                trackingSettings?.seasonalTracking?.windowDays ??
                TRACKING_DEFAULTS.seasonalTracking.windowDays,
              seasons:
                updates.seasonalTracking.seasons ??
                trackingSettings?.seasonalTracking?.seasons ??
                SEASON_DEFAULTS,
            }
          : (trackingSettings?.seasonalTracking ?? { ...TRACKING_DEFAULTS.seasonalTracking }),
        infrequentTracking: updates.infrequentTracking
          ? {
              enabled:
                updates.infrequentTracking.enabled ??
                trackingSettings?.infrequentTracking?.enabled ??
                TRACKING_DEFAULTS.infrequentTracking.enabled,
              absenceDays:
                updates.infrequentTracking.absenceDays ??
                trackingSettings?.infrequentTracking?.absenceDays ??
                TRACKING_DEFAULTS.infrequentTracking.absenceDays,
            }
          : (trackingSettings?.infrequentTracking ?? { ...TRACKING_DEFAULTS.infrequentTracking }),
      },
    });
  }

  /**
   * Clamp a value between min and max with fallback default.
   */
  function clampValue(value: string, min: number, max: number, fallback: number): number {
    const parsed = parseInt(value);
    return isNaN(parsed) ? fallback : Math.max(min, Math.min(max, parsed));
  }

  /**
   * Creates an onchange handler for number inputs that updates tracking settings.
   * Reduces duplication of the clamp + update pattern.
   */
  function createNumberInputHandler(
    limits: { min: number; max: number },
    fallback: number,
    updateFn: (_value: number) => void
  ) {
    return (e: Event) => {
      const target = e.target as HTMLInputElement;
      const value = clampValue(target.value, limits.min, limits.max, fallback);
      updateFn(value);
    };
  }

  /**
   * Get season defaults safely.
   * Safe: season is typed literal from SEASON_DEFAULTS constant.
   */
  function getSeasonDefaults(season: keyof typeof SEASON_DEFAULTS) {
    // eslint-disable-next-line security/detect-object-injection
    return SEASON_DEFAULTS[season];
  }

  /**
   * Get current season data safely.
   * Safe: season is typed literal from SEASON_DEFAULTS constant.
   */
  function getCurrentSeasonData(season: keyof typeof SEASON_DEFAULTS) {
    const seasons = trackingSettings?.seasonalTracking?.seasons ?? {};
    // eslint-disable-next-line security/detect-object-injection
    return seasons[season];
  }

  /**
   * Helper function to update a specific season's start month or day.
   * Handles merging with existing seasons and uses SEASON_DEFAULTS for missing values.
   */
  function updateSeasonDate(
    season: keyof typeof SEASON_DEFAULTS,
    field: 'startMonth' | 'startDay',
    value: number
  ) {
    const currentSeasons = trackingSettings?.seasonalTracking?.seasons ?? {};
    const seasonDefaults = getSeasonDefaults(season);
    const currentSeason = getCurrentSeasonData(season);

    updateTrackingSettings({
      seasonalTracking: {
        seasons: {
          ...currentSeasons,
          [season]: {
            startMonth:
              field === 'startMonth'
                ? value
                : (currentSeason?.startMonth ?? seasonDefaults.startMonth),
            startDay:
              field === 'startDay' ? value : (currentSeason?.startDay ?? seasonDefaults.startDay),
          },
        },
      },
    });
  }

  // Species data will be loaded in onMount after CSRF token is available

  async function loadSpeciesData() {
    speciesListState.loading = true;
    speciesListState.error = null;

    try {
      interface SpeciesListResponse {
        species?: Array<{ commonName?: string; scientificName?: string; label: string }>;
      }
      const data = await api.get<SpeciesListResponse>('/api/v2/species/all');
      const speciesList = data.species ?? [];

      // Build bidirectional maps and combined name list
      speciesNameMaps = buildSpeciesNameMaps(speciesList);
      speciesListState.data = speciesNameMaps.allNames;

      // Build scientific name predictions for taxonomy synonym autocomplete
      scientificNamePredictions = speciesList
        .filter(s => s.scientificName)
        .map(s => `${s.scientificName} (${s.commonName || s.label})`);
    } catch (error) {
      logger.error('Failed to load species data:', error);
      speciesListState.error = t('settings.species.errors.speciesLoadFailed');
      speciesListState.data = [];
      // Preserve last-successful speciesNameMaps so alias-aware display/dedup
      // continues working with stale data rather than silently breaking.
    } finally {
      speciesListState.loading = false;
    }
  }

  // Re-entrancy guard for loadActiveSpecies to prevent concurrent API calls
  // and state corruption during Svelte's update cycle
  let isLoadingActiveSpecies = false;

  // Load active species list from API
  // Takes birdnet settings as parameter to ensure we have the correct values
  async function loadActiveSpecies(birdnetData: {
    latitude: number;
    longitude: number;
    locationConfigured?: boolean;
    rangeFilter?: { threshold: number };
  }) {
    // Prevent re-entrant calls that can corrupt Svelte's internal state
    if (isLoadingActiveSpecies) {
      return;
    }
    isLoadingActiveSpecies = true;

    // Check if location is configured using the explicit flag
    const locationConfigured = birdnetData.locationConfigured ?? false;

    // IMPORTANT: Capture all reactive values BEFORE any await
    // Reading derived values after await corrupts Svelte's reactivity system
    const currentInclude = settings.include;
    const currentConfig = settings.config;

    activeSpeciesState.loading = true;
    activeSpeciesState.error = null;
    activeSpeciesState.locationNotConfigured = !locationConfigured;
    activeSpeciesState.initialized = true;

    // Fetch range-filter health alongside the species list so the Active tab can warn
    // about a missing geomodel, fail-open or fallback state, with or without a location.
    void loadRangeFilterStatus();

    // If location is not configured, don't call the API - show warning instead
    if (!locationConfigured) {
      activeSpeciesState.loading = false;
      activeSpeciesState.data = null;
      isLoadingActiveSpecies = false;
      return;
    }

    try {
      const response = await api.post<{
        species: Array<{
          label: string;
          scientificName: string;
          commonName: string;
          score: number;
          rangeScore?: number;
          isManuallyIncluded?: boolean;
          hasCustomConfig?: boolean;
        }>;
        count: number;
        threshold: number;
        location: { latitude: number; longitude: number };
      }>('/api/v2/range/species/test', {
        latitude: birdnetData.latitude,
        longitude: birdnetData.longitude,
        threshold: birdnetData.rangeFilter?.threshold ?? DEFAULT_RANGE_FILTER_THRESHOLD,
      });

      // Cross-reference with include/exclude and config lists (using captured values)
      const threshold = response.threshold;

      // Feed the picker locality set from the same probable list. Refresh it on every
      // active-species reload (e.g. after a location change or retry) so it never goes
      // stale. The Active tab loads first by default, so this also primes the set and
      // stamps the key, so the tab-independent loader below normally never refetches.
      localSpeciesSet = buildLocalSpeciesSet(response.species ?? [], threshold);
      localSpeciesKey = localSpeciesKeyFor(birdnetData);

      // Check if a species (by common or scientific name) is in a name set.
      // Handles users who add species by scientific name to include/config lists.
      const isInNameSet = (
        nameSet: Set<string>,
        commonName: string,
        scientificName: string
      ): boolean =>
        nameSet.has(normalizeForLookup(commonName)) ||
        nameSet.has(normalizeForLookup(scientificName));

      const includeSet = new Set((currentInclude ?? []).map(s => normalizeForLookup(s)));
      const configKeys = new Set(Object.keys(currentConfig ?? {}).map(s => normalizeForLookup(s)));

      // Newer backends carry override provenance after resolving aliases against
      // the actual model labels. Fall back to literal matching for compatibility
      // with older API responses that do not include the flag.
      const isManuallyIncluded = (species: (typeof response.species)[number]): boolean =>
        species.isManuallyIncluded ??
        isInNameSet(includeSet, species.commonName, species.scientificName);
      const hasCustomConfig = (species: (typeof response.species)[number]): boolean =>
        species.hasCustomConfig ??
        isInNameSet(configKeys, species.commonName, species.scientificName);

      // Filter species that pass the threshold OR are manually included
      // Go serializes a nil slice as JSON null, so guard before iterating.
      const mappedSpecies: ActiveSpecies[] = (response.species ?? [])
        .filter(s => s.score >= threshold || isManuallyIncluded(s))
        .map((s, exportOrder) => {
          const scores = resolveActiveSpeciesScores(s.score, s.rangeScore);
          return {
            commonName: s.commonName,
            scientificName: s.scientificName,
            score: scores.displayScore,
            exportScore: scores.exportScore,
            exportOrder,
            isManuallyIncluded: isManuallyIncluded(s),
            hasCustomConfig: hasCustomConfig(s),
          };
        });

      // Sort by score descending
      mappedSpecies.sort((a, b) => b.score - a.score);

      activeSpeciesState.data = {
        species: mappedSpecies,
        count: mappedSpecies.length, // Use filtered count, not total
        threshold: response.threshold,
        location: response.location,
        lastUpdated: new Date(),
      };
    } catch (error) {
      logger.error('Failed to load active species:', error);
      activeSpeciesState.error = t('settings.species.activeSpecies.errors.loadFailed');
    } finally {
      activeSpeciesState.loading = false;
      isLoadingActiveSpecies = false;
    }
  }

  // Identity of the latest range-filter status request; an older response that resolves
  // after a newer request is dropped so it cannot overwrite the newer status.
  let rangeFilterStatusRequest = 0;

  // Fetch range-filter health from the status endpoint. Failures are non-fatal: the
  // banner simply does not render if the status cannot be read.
  async function loadRangeFilterStatus() {
    const requestId = ++rangeFilterStatusRequest;
    try {
      const status = await api.get<RangeFilterStatusSummary>('/api/v2/range/status');
      if (requestId === rangeFilterStatusRequest) rangeFilterHealth = status;
    } catch (error) {
      logger.error('Failed to load range filter status:', error);
      if (requestId === rangeFilterStatusRequest) rangeFilterHealth = null;
    }
  }

  // Build the picker locality set (normalized common + scientific names) from a
  // range-filter probable-species response, keeping only species at/above the
  // threshold (i.e. actually probable at the configured location).
  // Identifies the inputs the locality set was last loaded for, so both loaders refetch
  // when the user changes location or the range-filter threshold but not otherwise.
  function localSpeciesKeyFor(birdnetData: {
    latitude: number;
    longitude: number;
    rangeFilter?: { threshold: number };
  }): string {
    const threshold = birdnetData.rangeFilter?.threshold ?? DEFAULT_RANGE_FILTER_THRESHOLD;
    return `${birdnetData.latitude},${birdnetData.longitude},${threshold}`;
  }

  function buildLocalSpeciesSet(
    species: Array<{ scientificName?: string; commonName?: string; score?: number }>,
    threshold: number
  ): Set<string> {
    const next = new Set<string>();
    for (const s of species) {
      // The range-filter entry fields are all optional; a missing score must NOT
      // pass the threshold (undefined < threshold is false), or non-probable species
      // would be marked local and skew ranking.
      if (typeof s.score !== 'number' || s.score < threshold) continue;
      if (s.commonName) next.add(normalizeForLookup(s.commonName));
      if (s.scientificName) next.add(normalizeForLookup(s.scientificName));
    }
    return next;
  }

  // Load the picker locality set independently of the Active tab. loadActiveSpecies
  // also populates it, so this only fetches when the visitor opens a picker tab
  // without having visited Active. Non-fatal on error: the picker still ranks by
  // exact/prefix, just without local prioritization.
  async function loadLocalSpeciesSet(birdnetData: {
    latitude: number;
    longitude: number;
    locationConfigured?: boolean;
    rangeFilter?: { threshold: number };
  }) {
    if (!(birdnetData.locationConfigured ?? false)) return;
    const key = localSpeciesKeyFor(birdnetData);
    // Skip if already loading, or already loaded for these exact inputs.
    if (isLoadingLocalSpecies || localSpeciesKey === key) return;
    isLoadingLocalSpecies = true;
    try {
      const response = await api.post<{
        species: Array<{ scientificName: string; commonName: string; score: number }>;
        threshold: number;
      }>('/api/v2/range/species/test', {
        latitude: birdnetData.latitude,
        longitude: birdnetData.longitude,
        threshold: birdnetData.rangeFilter?.threshold ?? DEFAULT_RANGE_FILTER_THRESHOLD,
      });
      // Go serializes a nil slice as JSON null, so guard before iterating.
      localSpeciesSet = buildLocalSpeciesSet(response.species ?? [], response.threshold);
      localSpeciesKey = key;
    } catch (error) {
      logger.error('Failed to load local species set for picker ranking:', error);
    } finally {
      isLoadingLocalSpecies = false;
    }
  }

  // Auto-load active species when tab becomes active and settings are loaded
  $effect(() => {
    // Track these as dependencies - re-run when they change
    // IMPORTANT: Use store.formData.birdnet directly instead of derived $birdnetSettings
    // to avoid timing issues where the derived store hasn't recalculated yet
    const currentTab = activeTab;
    const settingsLoading = store.isLoading;
    const birdnetData = store.formData?.birdnet;
    const hasOriginalData = store.originalData?.birdnet !== undefined;

    // Wait for main settings to actually be loaded (originalData is set when settings are fetched)
    // This prevents flash of "location not configured" with default empty values
    if (settingsLoading || !hasOriginalData) {
      return;
    }

    // Don't track state reads to avoid infinite loops - read values INSIDE untrack
    const loading = untrack(() => activeSpeciesState.loading);
    const data = untrack(() => activeSpeciesState.data);
    const locationNotConfigured = untrack(() => activeSpeciesState.locationNotConfigured);
    const initialized = untrack(() => activeSpeciesState.initialized);

    const hasLocationData =
      birdnetData && birdnetData.latitude !== undefined && birdnetData.longitude !== undefined;
    const hasRealCoordinates = hasLocationData && (birdnetData.locationConfigured ?? false);
    const isActiveTab = currentTab === 'active';
    const canLoad = !loading || !initialized; // Allow first load even if loading=true initially
    const noDataYet = !data;

    // Also reload if we previously showed "location not configured" but now have real coordinates
    const needsRetryWithRealCoords = locationNotConfigured && hasRealCoordinates;

    if (hasLocationData && isActiveTab && canLoad && (noDataYet || needsRetryWithRealCoords)) {
      // CRITICAL: Use queueMicrotask to defer the call out of the $effect's synchronous context
      // This prevents state modifications from happening during Svelte's reactive update cycle,
      // which can corrupt Svelte's internal linked list and cause "Cannot read prev" errors
      queueMicrotask(() => {
        loadActiveSpecies(birdnetData);
      });
    }
  });

  // Load the picker locality set when location is configured but the visitor is on a
  // picker tab (Custom/Include/Exclude) rather than Active, so local prioritization
  // works without first visiting Active. The Active tab's own loader covers that tab
  // and feeds the same set, so this skips it; it also skips once the set is loaded.
  $effect(() => {
    const currentTab = activeTab;
    const settingsLoading = store.isLoading;
    const birdnetData = store.formData?.birdnet;
    const hasOriginalData = store.originalData?.birdnet !== undefined;
    if (settingsLoading || !hasOriginalData || !birdnetData) return;

    const hasRealCoordinates =
      birdnetData.latitude !== undefined &&
      birdnetData.longitude !== undefined &&
      (birdnetData.locationConfigured ?? false);
    if (!hasRealCoordinates || currentTab === 'active') return;
    // Refetch only when the location/threshold inputs differ from what the set was last
    // loaded for, so changing location on a picker tab refreshes ranking but an
    // unrelated birdnet edit or tab switch does not. Read the key untracked so the
    // loader's own write to it cannot re-trigger this effect.
    if (untrack(() => localSpeciesKey) === localSpeciesKeyFor(birdnetData)) return;

    // Defer out of the effect's synchronous context (same rationale as the active
    // species loader above) to avoid mutating state during the reactive update.
    queueMicrotask(() => {
      loadLocalSpeciesSet(birdnetData);
    });
  });

  // CSV download function for active species
  // Escape CSV field: wrap in quotes, escape internal quotes by doubling
  function escapeCsvField(field: string): string {
    // Always wrap in quotes and escape internal quotes
    return `"${field.replace(/"/g, '""')}"`;
  }

  function downloadActiveSpeciesCSV() {
    if (!activeSpeciesState.data?.species.length) return;

    const headers = ['Common Name', 'Scientific Name', 'Score', 'Included', 'Configured'];
    const rows = [...activeSpeciesState.data.species]
      .sort(compareActiveSpeciesForExport)
      .map(s => [
        escapeCsvField(s.commonName),
        escapeCsvField(s.scientificName),
        escapeCsvField(s.exportScore.toFixed(4)),
        escapeCsvField(s.isManuallyIncluded ? 'Yes' : 'No'),
        escapeCsvField(s.hasCustomConfig ? 'Yes' : 'No'),
      ]);

    const csvContent = [headers.map(escapeCsvField).join(','), ...rows.map(r => r.join(','))].join(
      '\n'
    );
    const blob = new Blob([csvContent], { type: 'text/csv;charset=utf-8;' });
    downloadBlob(blob, `active-species-${getLocalDateString()}.csv`);
  }

  // Format relative time for last updated
  function formatRelativeTime(date: Date): string {
    const now = new Date();
    const diffMs = now.getTime() - date.getTime();
    const diffMins = Math.floor(diffMs / 60000);

    if (diffMins < 1) return t('settings.species.activeSpecies.stats.justNow') || 'Just now';
    if (diffMins < 60)
      return (
        t('settings.species.activeSpecies.stats.minutesAgo', { count: diffMins }) ||
        `${diffMins}m ago`
      );

    const diffHours = Math.floor(diffMins / 60);
    return (
      t('settings.species.activeSpecies.stats.hoursAgo', { count: diffHours }) ||
      `${diffHours}h ago`
    );
  }

  // PERFORMANCE OPTIMIZATION: Debounced prediction functions with memoization
  let debounceTimeouts = { include: 0, exclude: 0, config: 0 };

  // Clean up timeouts on component destroy to prevent memory leaks
  onDestroy(() => {
    clearTimeout(debounceTimeouts.include);
    clearTimeout(debounceTimeouts.exclude);
    clearTimeout(debounceTimeouts.config);
  });

  // Resolve a canonical species value (server-locale common name or scientific
  // name from allNames) to its visitor-locale display label. Reads speciesNameMaps
  // and the dictionary store, so callers must invoke it in a reactive context to
  // re-run on locale change. Passed to the pickers as localizeLabel; the predictions
  // and stored values stay canonical.
  function localizeSpeciesLabel(value: string): string {
    const lower = normalizeForLookup(value);
    const scientific = speciesNameMaps.scientificToCommon.has(lower)
      ? value
      : speciesNameMaps.commonToScientific.get(lower);
    return localizeSpeciesName(scientific, value);
  }

  // Maximum predictions surfaced per picker. The source list is the full global
  // multi-model species union (~12k entries), so the cap keeps the dropdown usable;
  // rankPredictions guarantees exact, prefix, and locally-relevant matches survive
  // it instead of being cut off by an arbitrary alphabetical slice.
  const PREDICTION_LIMIT = 25;

  // Fallback range-filter threshold used when the user has not configured one, matching
  // the range-filter test endpoint's own default. Keeps probable-species probes
  // consistent across the active-species and picker-locality loaders.
  const DEFAULT_RANGE_FILTER_THRESHOLD = 0.01;

  // True when a prediction's canonical value is in the range-filtered probable set
  // for the configured location. The set is keyed by normalized common AND scientific
  // names, so the prediction's pre-normalized canonical value (a common name) hits
  // directly; the scientific alias is checked as a fallback for scientific-only entries.
  function isLocalPrediction(prediction: SpeciesPrediction): boolean {
    const valueKey = prediction.normalizedValue ?? normalizeForLookup(prediction.value);
    if (localSpeciesSet.has(valueKey)) return true;
    // Bidirectional alias fallback for range entries that carried only one name form:
    // resolve a common-name value to its scientific alias, and a scientific-name value
    // to its common alias, then re-check the set.
    const scientific = speciesNameMaps.commonToScientific.get(valueKey);
    if (scientific !== undefined && localSpeciesSet.has(normalizeForLookup(scientific)))
      return true;
    const common = speciesNameMaps.scientificToCommon.get(valueKey);
    return common !== undefined && localSpeciesSet.has(normalizeForLookup(common));
  }

  // Build ranked, capped autocomplete predictions for a picker. rankPredictions
  // matches the typed input against each species' canonical value OR localized label
  // (so a visitor can search by the name they see), drops species already in
  // `excludeList` via the exclude predicate, ranks exact > local > non-local, and
  // caps to PREDICTION_LIMIT. Returns canonical values; the picker localizes them.
  function computeRankedPredictions(input: string, excludeList: string[]): string[] {
    return rankPredictions(searchableSpecies, input, {
      limit: PREDICTION_LIMIT,
      isLocal: isLocalPrediction,
      // Alias-aware exclusion; rankPredictions only runs it on matched candidates.
      exclude: prediction => isSpeciesInList(prediction.value, excludeList, speciesNameMaps),
    }).map(prediction => prediction.value);
  }

  function updateIncludePredictions(input: string) {
    clearTimeout(debounceTimeouts.include);
    debounceTimeouts.include = window.setTimeout(() => {
      if (!input || input.length < 2) {
        includePredictions = [];
        return;
      }
      includePredictions = computeRankedPredictions(input, settings.include);
    }, 150); // Debounce by 150ms
  }

  function updateExcludePredictions(input: string) {
    clearTimeout(debounceTimeouts.exclude);
    debounceTimeouts.exclude = window.setTimeout(() => {
      if (!input || input.length < 2) {
        excludePredictions = [];
        return;
      }
      excludePredictions = computeRankedPredictions(input, settings.exclude);
    }, 150); // Debounce by 150ms
  }

  function updateConfigPredictions(input: string) {
    clearTimeout(debounceTimeouts.config);
    debounceTimeouts.config = window.setTimeout(() => {
      if (!input || input.length < 2) {
        configPredictions = [];
        return;
      }
      // Exclude the currently-editing species from the collision check so its
      // own alias remains selectable during rename operations.
      const existingConfigKeys = Object.keys(settings.config).filter(key => key !== editingSpecies);
      configPredictions = computeRankedPredictions(input, existingConfigKeys);
    }, 150); // Debounce by 150ms
  }

  // Species management functions
  function addIncludeSpecies(species: string) {
    if (!species.trim() || isSpeciesInList(species, settings.include, speciesNameMaps)) return;

    const updatedSpecies = [...settings.include, species];
    settingsActions.updateSection('realtime', {
      ...$realtimeSettings,
      species: {
        ...settings,
        include: updatedSpecies,
      },
    });
  }

  function removeIncludeSpecies(species: string) {
    const updatedSpecies = settings.include.filter(s => s !== species);
    settingsActions.updateSection('realtime', {
      ...$realtimeSettings,
      species: {
        ...settings,
        include: updatedSpecies,
      },
    });
  }

  function addExcludeSpecies(species: string) {
    if (!species.trim() || isSpeciesInList(species, settings.exclude, speciesNameMaps)) return;

    const updatedSpecies = [...settings.exclude, species];
    settingsActions.updateSection('realtime', {
      ...$realtimeSettings,
      species: {
        ...settings,
        exclude: updatedSpecies,
      },
    });
  }

  function removeExcludeSpecies(species: string) {
    const updatedSpecies = settings.exclude.filter(s => s !== species);
    settingsActions.updateSection('realtime', {
      ...$realtimeSettings,
      species: {
        ...settings,
        exclude: updatedSpecies,
      },
    });
  }

  function removeConfig(species: string) {
    const newConfig = Object.fromEntries(
      Object.entries(settings.config).filter(([key]) => key !== species)
    );
    settingsActions.updateSection('realtime', {
      ...$realtimeSettings,
      species: {
        ...settings,
        config: newConfig,
      },
    });
  }

  function openEditor(species: string | null = null) {
    editingSpecies = species ?? null;
    editorOpen = true;
    tick().then(() => {
      editorElement?.scrollIntoView({ behavior: 'smooth', block: 'nearest' });
    });
  }

  function closeEditor() {
    editingSpecies = null;
    editorOpen = false;
    configPredictions = [];
  }

  async function handleEditorSave(payload: {
    species: string;
    threshold: number;
    interval: number;
    actions: {
      type: 'ExecuteCommand';
      command: string;
      parameters: string[];
      executeDefaults: boolean;
    }[];
  }) {
    const { species, threshold, interval, actions } = payload;
    if (!species) return;

    let updatedConfig = { ...settings.config };
    // Exclude the currently-editing entry so renaming to its own alias is allowed
    const existingConfigKeys = Object.keys(updatedConfig).filter(key => key !== editingSpecies);

    // Check alias collision for both create and rename operations
    if (isSpeciesInList(species, existingConfigKeys, speciesNameMaps)) {
      toastActions.error(t('settings.species.duplicateConfigError', { species }));
      return;
    }

    // Check for duplicate species (case-insensitive) on both create and rename
    const existingKeys = Object.keys(updatedConfig).map(k => k.toLowerCase());
    const isRename = editingSpecies !== null && editingSpecies !== species;
    const isCreate = editingSpecies === null;
    if (
      (isRename || isCreate) &&
      existingKeys.includes(species.toLowerCase()) &&
      !(
        isRename &&
        editingSpecies !== null &&
        species.toLowerCase() === editingSpecies.toLowerCase()
      )
    ) {
      toastActions.error(t('settings.species.duplicateConfigError', { species }));
      return;
    }

    if (isRename && editingSpecies !== null) {
      // eslint-disable-next-line security/detect-object-injection -- editingSpecies is controlled component state
      delete updatedConfig[editingSpecies];
    }

    // eslint-disable-next-line security/detect-object-injection -- species is controlled component state
    updatedConfig[species] = { threshold, interval, actions };

    try {
      settingsActions.updateSection('realtime', {
        ...$realtimeSettings,
        species: { ...settings, config: updatedConfig },
      });
      await settingsActions.saveSettings();
      toastActions.success(
        editingSpecies
          ? t('settings.species.configUpdated', { species })
          : t('settings.species.configAdded', { species })
      );
      closeEditor();
    } catch (error) {
      // The store already showed the error to the user, so no second toast here. A
      // changed-elsewhere conflict is an expected flow (the user was asked to review and
      // save again), not a fault.
      if (error instanceof SettingsChangedElsewhereError) {
        logger.warn(
          'Settings changed elsewhere during species configuration save; the user was asked to review them',
          error
        );
      } else {
        logger.error('Failed to save species configuration:', error);
      }
    }
  }

  // Tab state
  let activeTab = $state('active');

  // Tab definitions for the species settings page
  let tabs = $derived<TabDefinition[]>([
    {
      id: 'active',
      label: t('settings.species.activeSpecies.tabLabel'),
      icon: ListCheck,
      content: activeTabContent,
      // No hasChanges - this is read-only
    },
    {
      id: 'include',
      label: t('settings.species.alwaysInclude.tabLabel'),
      icon: CirclePlus,
      content: includeTabContent,
      hasChanges: includeHasChanges,
    },
    {
      id: 'exclude',
      label: t('settings.species.alwaysExclude.tabLabel'),
      icon: CircleMinus,
      content: excludeTabContent,
      hasChanges: excludeHasChanges,
    },
    {
      id: 'config',
      label: t('settings.species.customConfiguration.tabLabel'),
      icon: Settings2,
      content: configTabContent,
      hasChanges: configHasChanges,
    },
    {
      id: 'synonyms',
      label: t('settings.species.synonyms.tabLabel'),
      icon: ArrowLeftRight,
      content: synonymsTabContent,
      hasChanges: synonymsHasChanges,
    },
    {
      id: 'tracking',
      label: t('settings.species.tracking.tabLabel'),
      icon: CalendarClock,
      content: trackingTabContent,
      hasChanges: trackingHasChanges,
    },
    {
      id: 'lifeList',
      label: t('settings.species.lifeList.tabLabel'),
      icon: Star,
      content: lifeListTabContent,
      hasChanges: lifeListHasChanges,
    },
    {
      id: 'dynamicThreshold',
      label: t('settings.species.dynamicThreshold.tabLabel'),
      icon: Activity,
      content: dynamicThresholdTabContent,
      // No hasChanges - this is read-only runtime data with its own save/reset actions
    },
  ]);
</script>

<!-- Range-filter health banner: surfaces fail-open / fallback / no-match states -->
{#snippet rangeFilterHealthBanner(
  isError: boolean,
  title: string,
  description: string,
  action?: { href: string; label: string }
)}
  <div
    role="alert"
    class="p-4 rounded-lg border {isError
      ? 'bg-[color-mix(in_srgb,var(--color-error)_10%,transparent)] border-[color-mix(in_srgb,var(--color-error)_20%,transparent)]'
      : 'bg-[color-mix(in_srgb,var(--color-warning)_10%,transparent)] border-[color-mix(in_srgb,var(--color-warning)_20%,transparent)]'}"
  >
    <div class="flex items-start gap-3">
      <TriangleAlert
        class="w-5 h-5 shrink-0 mt-0.5 {isError
          ? 'text-[var(--text-error)]'
          : 'text-[var(--text-warning)]'}"
      />
      <div>
        <p
          class="font-medium {isError ? 'text-[var(--text-error)]' : 'text-[var(--text-warning)]'}"
        >
          {title}
        </p>
        <p class="text-sm text-muted mt-1">{description}</p>
        {#if action}
          <a
            href={action.href}
            onclick={handleAppLinkClick}
            class="inline-flex items-center justify-center h-8 px-3 text-sm font-medium rounded-lg transition-colors mt-3 {isError
              ? 'bg-[var(--color-error)] text-[var(--color-error-content)] hover:bg-[var(--color-error-hover)]'
              : 'bg-[var(--color-warning)] text-[var(--color-warning-content)] hover:bg-[var(--color-warning-hover)]'}"
          >
            {action.label}
          </a>
        {/if}
      </div>
    </div>
  </div>
{/snippet}

<!-- Active Species Tab Content -->
{#snippet activeTabContent()}
  <div class="space-y-4">
    <!-- Range filter health warning (fail-open, fallback, or no species matched) -->
    {#if rangeFilterWarning?.key === 'geomodelNotInstalled'}
      {@render rangeFilterHealthBanner(
        rangeFilterWarning.level === 'error',
        t('settings.species.activeSpecies.rangeFilterHealth.geomodelNotInstalled.title'),
        t('settings.species.activeSpecies.rangeFilterHealth.geomodelNotInstalled.description', {
          models: rangeFilterWarning.models,
        }),
        rangeFilterWarning.showModelsLink ? modelsLinkAction : undefined
      )}
    {:else if rangeFilterWarning?.key === 'geomodelNotSelected'}
      {@render rangeFilterHealthBanner(
        rangeFilterWarning.level === 'error',
        t('settings.species.activeSpecies.rangeFilterHealth.geomodelNotSelected.title'),
        t('settings.species.activeSpecies.rangeFilterHealth.geomodelNotSelected.description', {
          models: rangeFilterWarning.models,
        }),
        rangeFilterWarning.showModelsLink ? modelsLinkAction : undefined
      )}
    {:else if rangeFilterWarning?.key === 'geomodelLoadFailed'}
      {@render rangeFilterHealthBanner(
        rangeFilterWarning.level === 'error',
        t('settings.species.activeSpecies.rangeFilterHealth.geomodelLoadFailed.title'),
        t('settings.species.activeSpecies.rangeFilterHealth.geomodelLoadFailed.description', {
          models: rangeFilterWarning.models,
        }),
        rangeFilterWarning.showModelsLink ? modelsLinkAction : undefined
      )}
    {:else if rangeFilterWarning?.key === 'reloadFailed'}
      {@render rangeFilterHealthBanner(
        rangeFilterWarning.level === 'error',
        t('settings.species.activeSpecies.rangeFilterHealth.reloadFailed.title'),
        t('settings.species.activeSpecies.rangeFilterHealth.reloadFailed.description'),
        rangeFilterWarning.showModelsLink ? modelsLinkAction : undefined
      )}
    {:else if rangeFilterWarning?.key === 'inactive'}
      {@render rangeFilterHealthBanner(
        true,
        t('settings.species.activeSpecies.rangeFilterHealth.inactive.title'),
        t('settings.species.activeSpecies.rangeFilterHealth.inactive.description')
      )}
    {:else if rangeFilterWarning?.key === 'fellBack'}
      {@render rangeFilterHealthBanner(
        false,
        t('settings.species.activeSpecies.rangeFilterHealth.fellBack.title'),
        t('settings.species.activeSpecies.rangeFilterHealth.fellBack.description')
      )}
    {:else if rangeFilterWarning?.key === 'mappedZero'}
      {@render rangeFilterHealthBanner(
        false,
        t('settings.species.activeSpecies.rangeFilterHealth.mappedZero.title'),
        t('settings.species.activeSpecies.rangeFilterHealth.mappedZero.description')
      )}
    {/if}

    <!-- Stats Bar -->
    {#if activeSpeciesState.data}
      <div class="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <div
          class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl p-3 shadow-sm"
        >
          <div class="flex items-center gap-2 mb-1.5">
            <div
              class="p-1 rounded-md bg-[color-mix(in_srgb,var(--color-success)_10%,transparent)]"
            >
              <Bird class="w-3.5 h-3.5 text-[var(--text-success)]" />
            </div>
            <span class="text-xs font-medium text-muted">
              {t('settings.species.activeSpecies.stats.species')}
            </span>
          </div>
          <span class="font-mono tabular-nums text-xl font-semibold pl-0.5">
            {activeSpeciesState.data.count}
          </span>
        </div>

        <div
          class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl p-3 shadow-sm"
        >
          <div class="flex items-center gap-2 mb-1.5">
            <div class="p-1 rounded-md bg-[color-mix(in_srgb,var(--color-info)_10%,transparent)]">
              <MapPin class="w-3.5 h-3.5 text-[var(--text-info)]" />
            </div>
            <span class="text-xs font-medium text-muted">
              {t('settings.species.activeSpecies.stats.location')}
            </span>
          </div>
          <span class="font-mono tabular-nums text-xl font-semibold pl-0.5">
            {activeSpeciesState.data.location.latitude.toFixed(2)}°, {activeSpeciesState.data.location.longitude.toFixed(
              2
            )}°
          </span>
        </div>

        <div
          class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl p-3 shadow-sm"
        >
          <div class="flex items-center gap-2 mb-1.5">
            <div class="p-1 rounded-md bg-violet-500/10">
              <SlidersHorizontal class="w-3.5 h-3.5 text-violet-500" />
            </div>
            <span class="text-xs font-medium text-muted">
              {t('settings.species.activeSpecies.stats.threshold')}
            </span>
          </div>
          <span class="font-mono tabular-nums text-xl font-semibold pl-0.5">
            {activeSpeciesState.data.threshold}
          </span>
        </div>

        <div
          class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl p-3 shadow-sm"
        >
          <div class="flex items-center gap-2 mb-1.5">
            <div
              class="p-1 rounded-md bg-[color-mix(in_srgb,var(--color-warning)_10%,transparent)]"
            >
              <Clock class="w-3.5 h-3.5 text-[var(--text-warning)]" />
            </div>
            <span class="text-xs font-medium text-muted">
              {t('settings.species.activeSpecies.stats.updated')}
            </span>
          </div>
          <span class="font-mono tabular-nums text-xl font-semibold pl-0.5">
            {formatRelativeTime(activeSpeciesState.data.lastUpdated)}
          </span>
        </div>
      </div>
    {/if}

    <!-- Main Content -->
    {#if activeSpeciesState.loading || store.isLoading || !store.originalData?.birdnet}
      <div class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl shadow-sm">
        <div class="flex items-center justify-center py-12">
          <div
            class="inline-block w-8 h-8 border-4 border-[var(--surface-300)] border-t-[var(--color-primary)] rounded-full animate-spin"
          ></div>
        </div>
      </div>
    {:else if activeSpeciesState.error}
      <div
        class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl shadow-sm p-4"
      >
        <div
          class="flex items-center gap-3 p-4 rounded-lg bg-[color-mix(in_srgb,var(--color-error)_10%,transparent)]"
        >
          <p class="text-sm text-[var(--text-error)]">{activeSpeciesState.error}</p>
          <Button
            size="md"
            onclick={() => {
              const birdnetData = store.formData?.birdnet;
              if (birdnetData?.latitude !== undefined && birdnetData?.longitude !== undefined) {
                loadActiveSpecies(birdnetData);
              }
            }}
          >
            {t('settings.species.activeSpecies.retry') || 'Retry'}
          </Button>
        </div>
      </div>
    {:else if activeSpeciesState.locationNotConfigured}
      <div
        class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl shadow-sm p-4"
      >
        <div
          class="p-4 rounded-lg bg-[color-mix(in_srgb,var(--color-warning)_10%,transparent)] border border-[color-mix(in_srgb,var(--color-warning)_20%,transparent)]"
        >
          <div class="flex items-start gap-3">
            <MapPin class="w-5 h-5 text-[var(--text-warning)] shrink-0 mt-0.5" />
            <div>
              <p class="font-medium text-[var(--text-warning)]">
                {t('settings.species.activeSpecies.locationNotConfigured.title') ||
                  'Location Not Configured'}
              </p>
              <p class="text-sm text-muted mt-1">
                {t('settings.species.activeSpecies.locationNotConfigured.description') ||
                  'Set your location in Main Settings to see species available in your area. The range filter uses your location to determine which species are likely to be found nearby.'}
              </p>
              <a
                href={buildAppUrl(SETTINGS_ROUTES.mainLocation)}
                onclick={handleAppLinkClick}
                class="inline-flex items-center justify-center h-8 px-3 text-sm font-medium rounded-lg bg-[var(--color-warning)] text-[var(--color-warning-content)] hover:bg-[var(--color-warning-hover)] transition-colors mt-3"
              >
                {t('settings.species.activeSpecies.locationNotConfigured.action') ||
                  'Configure Location'}
              </a>
            </div>
          </div>
        </div>
      </div>
    {:else if activeSpeciesState.data}
      <SpeciesTable
        species={activeSpeciesState.data.species}
        title={t('settings.species.activeSpecies.title')}
        description={t('settings.species.activeSpecies.description')}
        onDownloadCsv={downloadActiveSpeciesCSV}
      />

      <SettingsNote>
        {t('settings.species.activeSpecies.infoNote')}
      </SettingsNote>
    {:else}
      <div class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl shadow-sm">
        <div class="text-center py-8 text-muted">
          <Bird class="size-12 mx-auto mb-3 opacity-30" />
          <p class="text-sm font-medium">{t('settings.species.activeSpecies.empty.title')}</p>
          <p class="text-xs mt-1">{t('settings.species.activeSpecies.empty.description')}</p>
        </div>
      </div>
    {/if}
  </div>
{/snippet}

<!-- Include Species Tab Content -->
{#snippet includeTabContent()}
  <SpeciesListCard
    title={t('settings.species.alwaysInclude.title')}
    species={settings.include}
    icon={CirclePlus}
    iconColorClass="emerald"
    scientificNameMap={speciesNameMaps.commonToScientific}
    scientificToCommonMap={speciesNameMaps.scientificToCommon}
    predictions={includePredictions}
    localizeLabel={localizeSpeciesLabel}
    bind:inputValue={includeInputValue}
    inputLabel={t('settings.species.addSpeciesToIncludeLabel')}
    inputPlaceholder={t('settings.species.addSpeciesToInclude')}
    emptyMessage={t('settings.species.alwaysInclude.noSpeciesMessage')}
    disabled={store.isLoading || store.isSaving}
    onAdd={addIncludeSpecies}
    onRemove={removeIncludeSpecies}
    onInput={updateIncludePredictions}
  />
{/snippet}

<!-- Exclude Species Tab Content -->
{#snippet excludeTabContent()}
  <SpeciesListCard
    title={t('settings.species.alwaysExclude.title')}
    species={settings.exclude}
    icon={CircleMinus}
    iconColorClass="red"
    scientificNameMap={speciesNameMaps.commonToScientific}
    scientificToCommonMap={speciesNameMaps.scientificToCommon}
    predictions={excludePredictions}
    localizeLabel={localizeSpeciesLabel}
    bind:inputValue={excludeInputValue}
    inputLabel={t('settings.species.addSpeciesToExcludeLabel')}
    inputPlaceholder={t('settings.species.addSpeciesToExclude')}
    emptyMessage={t('settings.species.alwaysExclude.noSpeciesMessage')}
    disabled={store.isLoading || store.isSaving}
    onAdd={addExcludeSpecies}
    onRemove={removeExcludeSpecies}
    onInput={updateExcludePredictions}
  />
{/snippet}

<!-- Custom Configuration Tab Content -->
{#snippet configTabContent()}
  <div class="space-y-4">
    <!-- Editor panel (conditional, keyed to reset state on species change) -->
    {#if editorOpen}
      <div bind:this={editorElement}>
        {#key editingSpecies}
          <SpeciesConfigEditor
            species={editingSpecies}
            config={editingSpecies ? (safeGet(settings.config, editingSpecies) ?? null) : null}
            predictions={configPredictions}
            localizeLabel={localizeSpeciesLabel}
            disabled={store.isLoading}
            saving={store.isSaving}
            onSave={handleEditorSave}
            onClose={closeEditor}
            onDelete={species => {
              removeConfig(species);
              closeEditor();
            }}
            onInput={updateConfigPredictions}
            onPredictionSelect={() => {
              configPredictions = [];
            }}
          />
        {/key}
      </div>
    {/if}

    <!-- Config table (owns its header, count badge, search, and Add button) -->
    <SpeciesConfigTable
      configs={settings.config}
      scientificNameMap={speciesNameMaps.commonToScientific}
      {editingSpecies}
      disabled={store.isLoading || store.isSaving}
      onAdd={() => openEditor()}
      onEdit={openEditor}
      onDelete={species => {
        removeConfig(species);
        if (editingSpecies === species) closeEditor();
      }}
    />
  </div>
{/snippet}

<!-- Taxonomy Synonyms Tab Content -->
{#snippet synonymsTabContent()}
  <div class="space-y-4">
    <SettingsNote>
      <p>{t('settings.species.synonyms.description')}</p>
      <p class="mt-2 text-xs text-muted">
        {t('settings.species.synonyms.helpText')}
      </p>
    </SettingsNote>

    <!-- Add Synonym Form -->
    <div class="bg-[var(--surface-100)] border border-[var(--border-100)] rounded-xl shadow-sm">
      <div class="flex items-center gap-2 px-4 py-3 border-b border-[var(--border-100)]">
        <div class="p-1.5 rounded-lg bg-violet-500/10">
          <ArrowLeftRight class="w-4 h-4 text-violet-500" />
        </div>
        <SettingsGroupLabel as="h3">
          {t('settings.species.synonyms.tabLabel')}
        </SettingsGroupLabel>
        {#if synonymCount > 0}
          <span
            class="inline-flex items-center px-2 py-0.5 rounded-full text-[10px] font-medium bg-slate-500/10 text-muted"
          >
            {synonymCount}
          </span>
        {/if}
      </div>

      <div class="p-4 space-y-4">
        <!-- Add form -->
        <div class="grid grid-cols-1 lg:grid-cols-[1fr_1fr_auto] gap-3 items-end">
          <SpeciesInput
            bind:value={synonymBirdnetName}
            label={t('settings.species.synonyms.birdnetName')}
            predictions={synonymPredictions}
            disabled={store.isLoading || store.isSaving}
            onInput={updateSynonymPredictions}
            onPredictionSelect={handleSynonymPredictionSelect}
            addOnSelect={false}
            size="sm"
          />
          <TextInput
            bind:value={synonymUpdatedName}
            label={t('settings.species.synonyms.updatedName')}
            disabled={store.isLoading || store.isSaving}
            oninput={() => {
              synonymError = '';
            }}
          />
          <button
            type="button"
            class="inline-flex items-center justify-center gap-2 h-8 px-3 text-xs font-medium rounded-lg bg-violet-500 text-white hover:bg-violet-600 transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
            onclick={addSynonym}
            disabled={store.isLoading ||
              store.isSaving ||
              !synonymBirdnetName.trim() ||
              !synonymUpdatedName.trim()}
          >
            <Plus class="size-3.5" />
            {t('settings.species.synonyms.addButton')}
          </button>
        </div>

        <!-- Validation error -->
        {#if synonymError}
          <p class="text-xs text-[var(--text-error)]" role="alert" aria-live="assertive">
            {synonymError}
          </p>
        {/if}

        <!-- Synonyms table -->
        {#if synonymCount === 0}
          <p class="text-sm text-muted py-6 text-center">
            {t('settings.species.synonyms.emptyState')}
          </p>
        {:else}
          <div class="divide-y divide-[var(--border-100)]">
            {#each Object.entries(synonyms) as [oldName, newName] (oldName)}
              <div class="flex items-center justify-between py-2 px-1 group">
                <div class="flex items-center gap-4 min-w-0 flex-1">
                  <span class="text-sm font-mono truncate">{oldName}</span>
                  <ChevronRight class="size-3.5 text-muted shrink-0" />
                  <span class="text-sm font-mono truncate">{newName}</span>
                </div>
                <button
                  type="button"
                  class="p-1 rounded-md text-muted hover:text-[var(--text-error)] hover:bg-[var(--color-error)]/10 transition-colors opacity-0 group-hover:opacity-100 focus-visible:opacity-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-primary)]"
                  aria-label="{t('settings.species.remove')} {oldName}"
                  onclick={() => removeSynonym(oldName)}
                  disabled={store.isLoading || store.isSaving}
                >
                  <Trash2 class="size-3.5" />
                </button>
              </div>
            {/each}
          </div>
        {/if}
      </div>
    </div>
  </div>
{/snippet}

<!-- Tracking Tab Content -->
{#snippet trackingTabContent()}
  <div class="space-y-6">
    <!-- Main Tracking Settings -->
    <SettingsSection
      title={t('settings.species.tracking.title')}
      icon={ListChecks}
      description={t('settings.species.tracking.description')}
      defaultOpen={true}
      originalData={store.originalData.realtime?.speciesTracking}
      currentData={store.formData.realtime?.speciesTracking}
    >
      <div class="space-y-4">
        <!-- Enable Species Tracking -->
        <ToggleField
          value={trackingSettings?.enabled ?? false}
          label={t('settings.species.tracking.enabled.label')}
          description={t('settings.species.tracking.enabled.helpText')}
          disabled={store.isLoading || store.isSaving}
          onUpdate={value => updateTrackingSettings({ enabled: value })}
        />

        {#if trackingSettings?.enabled}
          <div class="grid grid-cols-1 md:grid-cols-3 gap-4">
            <!-- New Species Window Days -->
            <div>
              <label class="flex items-center py-2" for="new-species-window">
                <span class="text-sm font-medium">
                  {t('settings.species.tracking.newSpeciesWindowDays.label')}
                </span>
              </label>
              <div class="flex">
                <input
                  id="new-species-window"
                  type="number"
                  min={TRACKING_LIMITS.days.min}
                  max={TRACKING_LIMITS.days.max}
                  value={trackingSettings?.newSpeciesWindowDays ??
                    TRACKING_DEFAULTS.newSpeciesWindowDays}
                  onchange={createNumberInputHandler(
                    TRACKING_LIMITS.days,
                    TRACKING_DEFAULTS.newSpeciesWindowDays,
                    v => updateTrackingSettings({ newSpeciesWindowDays: v })
                  )}
                  class="flex-1 h-9 px-3 text-sm rounded-l-lg border border-r-0 border-[var(--border-100)] bg-[var(--surface-100)] focus:outline-none focus:ring-2 focus:ring-[var(--color-primary)] disabled:opacity-50 disabled:cursor-not-allowed"
                  disabled={store.isLoading || store.isSaving}
                />
                <span
                  class="inline-flex items-center justify-center h-9 px-3 text-sm font-medium rounded-r-lg border border-[var(--border-100)] bg-[var(--surface-200)] text-muted"
                >
                  {t('settings.species.tracking.units.days')}
                </span>
              </div>
              <p class="text-xs text-muted mt-1">
                {t('settings.species.tracking.newSpeciesWindowDays.helpText')}
              </p>
            </div>

            <!-- Sync Interval Minutes -->
            <div>
              <label class="flex items-center py-2" for="sync-interval">
                <span class="text-sm font-medium">
                  {t('settings.species.tracking.syncIntervalMinutes.label')}
                </span>
              </label>
              <div class="flex">
                <input
                  id="sync-interval"
                  type="number"
                  min={TRACKING_LIMITS.syncMinutes.min}
                  max={TRACKING_LIMITS.syncMinutes.max}
                  value={trackingSettings?.syncIntervalMinutes ??
                    TRACKING_DEFAULTS.syncIntervalMinutes}
                  onchange={createNumberInputHandler(
                    TRACKING_LIMITS.syncMinutes,
                    TRACKING_DEFAULTS.syncIntervalMinutes,
                    v => updateTrackingSettings({ syncIntervalMinutes: v })
                  )}
                  class="flex-1 h-9 px-3 text-sm rounded-l-lg border border-r-0 border-[var(--border-100)] bg-[var(--surface-100)] focus:outline-none focus:ring-2 focus:ring-[var(--color-primary)] disabled:opacity-50 disabled:cursor-not-allowed"
                  disabled={store.isLoading || store.isSaving}
                />
                <span
                  class="inline-flex items-center justify-center h-9 px-3 text-sm font-medium rounded-r-lg border border-[var(--border-100)] bg-[var(--surface-200)] text-muted"
                >
                  {t('settings.species.tracking.units.min')}
                </span>
              </div>
              <p class="text-xs text-muted mt-1">
                {t('settings.species.tracking.syncIntervalMinutes.helpText')}
              </p>
            </div>

            <!-- Notification Suppression Hours -->
            <div>
              <label class="flex items-center py-2" for="notification-suppression">
                <span class="text-sm font-medium">
                  {t('settings.species.tracking.notificationSuppressionHours.label')}
                </span>
              </label>
              <div class="flex">
                <input
                  id="notification-suppression"
                  type="number"
                  min={TRACKING_LIMITS.suppressionHours.min}
                  max={TRACKING_LIMITS.suppressionHours.max}
                  value={trackingSettings?.notificationSuppressionHours ??
                    TRACKING_DEFAULTS.notificationSuppressionHours}
                  onchange={createNumberInputHandler(
                    TRACKING_LIMITS.suppressionHours,
                    TRACKING_DEFAULTS.notificationSuppressionHours,
                    v => updateTrackingSettings({ notificationSuppressionHours: v })
                  )}
                  class="flex-1 h-9 px-3 text-sm rounded-l-lg border border-r-0 border-[var(--border-100)] bg-[var(--surface-100)] focus:outline-none focus:ring-2 focus:ring-[var(--color-primary)] disabled:opacity-50 disabled:cursor-not-allowed"
                  disabled={store.isLoading || store.isSaving}
                />
                <span
                  class="inline-flex items-center justify-center h-9 px-3 text-sm font-medium rounded-r-lg border border-[var(--border-100)] bg-[var(--surface-200)] text-muted"
                >
                  {t('settings.species.tracking.units.hours')}
                </span>
              </div>
              <p class="text-xs text-muted mt-1">
                {t('settings.species.tracking.notificationSuppressionHours.helpText')}
              </p>
            </div>
          </div>
        {/if}
      </div>
    </SettingsSection>

    {#if trackingSettings?.enabled}
      <!-- Yearly Tracking Settings -->
      <SettingsSection
        title={t('settings.species.tracking.yearly.title')}
        icon={CalendarDays}
        description={t('settings.species.tracking.yearly.description')}
        defaultOpen={false}
      >
        <div class="space-y-4">
          <!-- Enable Yearly Tracking -->
          <ToggleField
            value={trackingSettings?.yearlyTracking?.enabled ?? false}
            label={t('settings.species.tracking.yearly.enabled.label')}
            description={t('settings.species.tracking.yearly.enabled.helpText')}
            disabled={store.isLoading || store.isSaving}
            onUpdate={value => updateTrackingSettings({ yearlyTracking: { enabled: value } })}
          />

          {#if trackingSettings?.yearlyTracking?.enabled}
            <div class="grid grid-cols-1 md:grid-cols-3 gap-4">
              <!-- Reset Month -->
              <div>
                <label class="flex items-center py-2" for="yearly-reset-month">
                  <span class="text-sm font-medium">
                    {t('settings.species.tracking.yearly.resetMonth.label')}
                  </span>
                </label>
                <SelectDropdown
                  id="yearly-reset-month"
                  value={String(
                    trackingSettings?.yearlyTracking?.resetMonth ??
                      TRACKING_DEFAULTS.yearlyTracking.resetMonth
                  )}
                  options={monthOptions}
                  disabled={store.isLoading || store.isSaving}
                  menuSize="sm"
                  onChange={value =>
                    updateTrackingSettings({ yearlyTracking: { resetMonth: Number(value) } })}
                />
                <p class="text-xs text-muted mt-1">
                  {t('settings.species.tracking.yearly.resetMonth.helpText')}
                </p>
              </div>

              <!-- Reset Day -->
              <div>
                <label class="flex items-center py-2" for="yearly-reset-day">
                  <span class="text-sm font-medium">
                    {t('settings.species.tracking.yearly.resetDay.label')}
                  </span>
                </label>
                <input
                  id="yearly-reset-day"
                  type="number"
                  min={TRACKING_LIMITS.dayOfMonth.min}
                  max={TRACKING_LIMITS.dayOfMonth.max}
                  value={trackingSettings?.yearlyTracking?.resetDay ??
                    TRACKING_DEFAULTS.yearlyTracking.resetDay}
                  onchange={createNumberInputHandler(
                    TRACKING_LIMITS.dayOfMonth,
                    TRACKING_DEFAULTS.yearlyTracking.resetDay,
                    v => updateTrackingSettings({ yearlyTracking: { resetDay: v } })
                  )}
                  class="w-full h-9 px-3 text-sm rounded-lg border border-[var(--border-100)] bg-[var(--surface-100)] focus:outline-none focus:ring-2 focus:ring-[var(--color-primary)] disabled:opacity-50 disabled:cursor-not-allowed"
                  disabled={store.isLoading || store.isSaving}
                />
                <p class="text-xs text-muted mt-1">
                  {t('settings.species.tracking.yearly.resetDay.helpText')}
                </p>
              </div>

              <!-- Window Days -->
              <div>
                <label class="flex items-center py-2" for="yearly-window-days">
                  <span class="text-sm font-medium">
                    {t('settings.species.tracking.yearly.windowDays.label')}
                  </span>
                </label>
                <div class="flex">
                  <input
                    id="yearly-window-days"
                    type="number"
                    min={TRACKING_LIMITS.days.min}
                    max={TRACKING_LIMITS.days.max}
                    value={trackingSettings?.yearlyTracking?.windowDays ??
                      TRACKING_DEFAULTS.yearlyTracking.windowDays}
                    onchange={createNumberInputHandler(
                      TRACKING_LIMITS.days,
                      TRACKING_DEFAULTS.yearlyTracking.windowDays,
                      v => updateTrackingSettings({ yearlyTracking: { windowDays: v } })
                    )}
                    class="flex-1 h-9 px-3 text-sm rounded-l-lg border border-r-0 border-[var(--border-100)] bg-[var(--surface-100)] focus:outline-none focus:ring-2 focus:ring-[var(--color-primary)] disabled:opacity-50 disabled:cursor-not-allowed"
                    disabled={store.isLoading || store.isSaving}
                  />
                  <span
                    class="inline-flex items-center justify-center h-9 px-3 text-sm font-medium rounded-r-lg border border-[var(--border-100)] bg-[var(--surface-200)] text-muted"
                  >
                    {t('settings.species.tracking.units.days')}
                  </span>
                </div>
                <p class="text-xs text-muted mt-1">
                  {t('settings.species.tracking.yearly.windowDays.helpText')}
                </p>
              </div>
            </div>
          {/if}
        </div>
      </SettingsSection>

      <!-- Seasonal Tracking Settings -->
      <SettingsSection
        title={t('settings.species.tracking.seasonal.title')}
        icon={Leaf}
        description={t('settings.species.tracking.seasonal.description')}
        defaultOpen={false}
      >
        <div class="space-y-4">
          <!-- Enable Seasonal Tracking -->
          <ToggleField
            value={trackingSettings?.seasonalTracking?.enabled ?? false}
            label={t('settings.species.tracking.seasonal.enabled.label')}
            description={t('settings.species.tracking.seasonal.enabled.helpText')}
            disabled={store.isLoading || store.isSaving}
            onUpdate={value => updateTrackingSettings({ seasonalTracking: { enabled: value } })}
          />

          {#if trackingSettings?.seasonalTracking?.enabled}
            <!-- Window Days -->
            <div class="max-w-xs">
              <label class="flex items-center py-2" for="seasonal-window-days">
                <span class="text-sm font-medium">
                  {t('settings.species.tracking.seasonal.windowDays.label')}
                </span>
              </label>
              <div class="flex">
                <input
                  id="seasonal-window-days"
                  type="number"
                  min={TRACKING_LIMITS.days.min}
                  max={TRACKING_LIMITS.days.max}
                  value={trackingSettings?.seasonalTracking?.windowDays ??
                    TRACKING_DEFAULTS.seasonalTracking.windowDays}
                  onchange={createNumberInputHandler(
                    TRACKING_LIMITS.days,
                    TRACKING_DEFAULTS.seasonalTracking.windowDays,
                    v => updateTrackingSettings({ seasonalTracking: { windowDays: v } })
                  )}
                  class="flex-1 h-9 px-3 text-sm rounded-l-lg border border-r-0 border-[var(--border-100)] bg-[var(--surface-100)] focus:outline-none focus:ring-2 focus:ring-[var(--color-primary)] disabled:opacity-50 disabled:cursor-not-allowed"
                  disabled={store.isLoading || store.isSaving}
                />
                <span
                  class="inline-flex items-center justify-center h-9 px-3 text-sm font-medium rounded-r-lg border border-[var(--border-100)] bg-[var(--surface-200)] text-muted"
                >
                  {t('settings.species.tracking.units.days')}
                </span>
              </div>
              <p class="text-xs text-muted mt-1">
                {t('settings.species.tracking.seasonal.windowDays.helpText')}
              </p>
            </div>

            <!-- Season Definitions -->
            <div class="mt-6">
              <SettingsGroupLabel divided class="mb-2">
                {t('settings.species.tracking.seasonal.seasons.title')}
              </SettingsGroupLabel>
              <p class="text-xs text-muted mb-4">
                {t('settings.species.tracking.seasonal.seasons.description')}
              </p>

              <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
                {#each ['spring', 'summer', 'fall', 'winter'] as season (season)}
                  {@const seasonKey = season as keyof typeof SEASON_DEFAULTS}
                  {@const seasonDefaults = getSeasonDefaults(seasonKey)}
                  {@const currentSeasonData = getCurrentSeasonData(seasonKey)}
                  <div
                    class="rounded-lg bg-[var(--surface-100)] border border-[var(--border-100)] p-4"
                  >
                    <h5 class="font-medium text-sm mb-3">
                      {t(`settings.species.tracking.seasonal.seasons.${season}`)}
                    </h5>
                    <div class="grid grid-cols-2 gap-3 items-end">
                      <div>
                        <label class="flex items-center py-2" for={`${season}-start-month`}>
                          <!-- The card heading names the season on screen; the name carries it too -->
                          <span class="sr-only">
                            {t(`settings.species.tracking.seasonal.seasons.${season}`)}
                          </span>
                          <span class="text-sm font-medium">
                            {t('settings.species.tracking.seasonal.seasons.startMonth')}
                          </span>
                        </label>
                        <SelectDropdown
                          id={`${season}-start-month`}
                          value={String(currentSeasonData?.startMonth ?? seasonDefaults.startMonth)}
                          options={monthOptions}
                          disabled={store.isLoading || store.isSaving}
                          menuSize="sm"
                          onChange={value =>
                            updateSeasonDate(seasonKey, 'startMonth', Number(value))}
                        />
                      </div>
                      <div>
                        <label class="flex items-center py-2" for={`${season}-start-day`}>
                          <span class="text-sm font-medium">
                            {t('settings.species.tracking.seasonal.seasons.startDay')}
                          </span>
                        </label>
                        <input
                          id={`${season}-start-day`}
                          type="number"
                          min={TRACKING_LIMITS.dayOfMonth.min}
                          max={TRACKING_LIMITS.dayOfMonth.max}
                          value={currentSeasonData?.startDay ?? seasonDefaults.startDay}
                          onchange={createNumberInputHandler(
                            TRACKING_LIMITS.dayOfMonth,
                            seasonDefaults.startDay,
                            v => updateSeasonDate(seasonKey, 'startDay', v)
                          )}
                          class="w-full h-9 px-3 text-sm rounded-lg border border-[var(--border-100)] bg-[var(--surface-100)] focus:outline-none focus:ring-2 focus:ring-[var(--color-primary)] disabled:opacity-50 disabled:cursor-not-allowed"
                          disabled={store.isLoading || store.isSaving}
                        />
                      </div>
                    </div>
                  </div>
                {/each}
              </div>

              <SettingsNote>
                {t('settings.species.tracking.seasonal.seasons.hemisphereNote')}
              </SettingsNote>
            </div>
          {/if}
        </div>
      </SettingsSection>

      <!-- Infrequent Tracking Settings -->
      <SettingsSection
        title={t('settings.species.tracking.infrequent.title')}
        icon={Sparkles}
        description={t('settings.species.tracking.infrequent.description')}
        defaultOpen={false}
      >
        <div class="space-y-4">
          <!-- Enable Infrequent Tracking -->
          <ToggleField
            value={trackingSettings?.infrequentTracking?.enabled ?? false}
            label={t('settings.species.tracking.infrequent.enabled.label')}
            description={t('settings.species.tracking.infrequent.enabled.helpText')}
            disabled={store.isLoading || store.isSaving}
            onUpdate={value => updateTrackingSettings({ infrequentTracking: { enabled: value } })}
          />

          {#if trackingSettings?.infrequentTracking?.enabled}
            <div class="grid grid-cols-1 md:grid-cols-3 gap-4">
              <!-- Absence Days -->
              <div>
                <label class="flex items-center py-2" for="infrequent-absence-days">
                  <span class="text-sm font-medium">
                    {t('settings.species.tracking.infrequent.absenceDays.label')}
                  </span>
                </label>
                <div class="flex">
                  <input
                    id="infrequent-absence-days"
                    type="number"
                    min={TRACKING_LIMITS.days.min}
                    max={TRACKING_LIMITS.days.max}
                    value={trackingSettings?.infrequentTracking?.absenceDays ??
                      TRACKING_DEFAULTS.infrequentTracking.absenceDays}
                    onchange={createNumberInputHandler(
                      TRACKING_LIMITS.days,
                      TRACKING_DEFAULTS.infrequentTracking.absenceDays,
                      v => updateTrackingSettings({ infrequentTracking: { absenceDays: v } })
                    )}
                    class="flex-1 h-9 px-3 text-sm rounded-l-lg border border-r-0 border-[var(--border-100)] bg-[var(--surface-100)] focus:outline-none focus:ring-2 focus:ring-[var(--color-primary)] disabled:opacity-50 disabled:cursor-not-allowed"
                    disabled={store.isLoading || store.isSaving}
                  />
                  <span
                    class="inline-flex items-center justify-center h-9 px-3 text-sm font-medium rounded-r-lg border border-[var(--border-100)] bg-[var(--surface-200)] text-muted"
                  >
                    {t('settings.species.tracking.units.days')}
                  </span>
                </div>
                <p class="text-xs text-muted mt-1">
                  {t('settings.species.tracking.infrequent.absenceDays.helpText')}
                </p>
              </div>
            </div>
          {/if}
        </div>
      </SettingsSection>
    {/if}
  </div>
{/snippet}

<!-- Life List Tab Content -->
{#snippet lifeListTabContent()}
  <div class="space-y-6">
    <SettingsSection
      title={t('settings.species.lifeList.title')}
      icon={Star}
      description={t('settings.species.lifeList.description')}
      defaultOpen={true}
      originalData={store.originalData.realtime?.lifeList}
      currentData={store.formData.realtime?.lifeList}
    >
      <div class="space-y-4">
        <ToggleField
          value={lifeList.enabled}
          label={t('settings.species.lifeList.enableLabel')}
          description={t('settings.species.lifeList.enableHelp')}
          disabled={store.isLoading || store.isSaving}
          onUpdate={setLifeListEnabled}
        />

        {#if lifeList.enabled}
          <LifeListImportField
            speciesCount={lifeList.species.length}
            disabled={store.isLoading || store.isSaving}
            onImport={importLifeListSpecies}
            onClear={clearLifeList}
          />
        {/if}
      </div>
    </SettingsSection>
  </div>
{/snippet}

<!-- Dynamic Threshold Tab Content -->
{#snippet dynamicThresholdTabContent()}
  <DynamicThresholdTab />
{/snippet}

<main class="settings-page-content" aria-label={t('settings.species.pageLabel')}>
  <SettingsTabs {tabs} bind:activeTab />
</main>
