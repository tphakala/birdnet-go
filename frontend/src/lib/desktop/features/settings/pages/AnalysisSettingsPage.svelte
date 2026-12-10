<!--
  Analysis Settings Page Component

  Purpose: Configure BirdNET-Go analysis settings including detection thresholds,
  false positive filtering, range filter, dynamic threshold, and manage the
  model gallery (install/uninstall additional classifier models).

  Features:
  - Tabs grouped by what a setting does and which classifiers it acts on:
    Detection (thresholds, dynamic threshold, species names: every classifier),
    Filters (false positive filter: every classifier except bats; range filter: the
    classifiers the range model supports), Bats (bat-only settings, shown while a bat
    model is installed), Inference (backend, device, threads) and Models (gallery,
    region, download source, custom model paths)
  - Detection thresholds list: one row per enabled classifier, with a slider and a number
    field for its threshold and a switch for classifiers that can use the BirdNET v2.4 threshold
  - Locale selector with flag icons for species labels
  - False positive filter with colored level badge
  - Range filter with species count, view/download functionality
  - Dynamic threshold with enable/disable and parameter tuning
  - Advanced section with custom classifier paths
  - License acceptance dialog for model installation
  - Remove confirmation dialog for model uninstallation
  - Real-time download progress via SSE

  Props: None - This is a page component that uses global settings stores

  @component
-->
<script lang="ts">
  import { onDestroy, onMount, untrack } from 'svelte';
  import { downloadBlob } from '$lib/utils/fileHelpers';
  import { canReturnFocus, pickOpener } from '$lib/utils/pressedElement';
  import type {
    AgreementDocument,
    CatalogEntry,
    DownloadProgress,
    ModelRegionsResponse,
  } from '$lib/types/models';
  import {
    fetchCatalog,
    fetchModelRegions,
    cancelInstall,
    installModel,
    reinstallModel,
    uninstallModel,
    subscribeInstallProgress,
    isNetworkDownloadError,
    MODEL_AGREEMENT_REQUIRED_KEY,
    MODEL_CANCEL_UNAVAILABLE_KEY,
    MODEL_OPERATION_IN_PROGRESS_KEY,
  } from '$lib/utils/modelsApi';
  import {
    documentKindLabel,
    refusalDocuments,
    splitEntryDocuments,
  } from '$lib/utils/modelDocuments';
  import {
    getAvailableModels,
    modelsLoading,
    refreshModels,
    watchModels,
  } from '$lib/stores/models.svelte';
  import {
    SECTION_THRESHOLD_DEFAULT,
    SHARED_BOUNDS,
    SHARED_THRESHOLD_FALLBACK,
    usesSharedThreshold,
    type ClassifierThresholdSection,
    type ThresholdBounds,
    thresholdRows,
    thresholdSnapshot,
    type ThresholdRow,
    type ThresholdSectionValues,
  } from './analysisThresholds';
  import { isExplicitOpenVinoSelection, openVinoDeviceField } from './openVinoDeviceOptions';
  import { wizardState } from '$lib/desktop/features/wizard/wizardState.svelte';
  import type { InstalledModelContext } from '$lib/desktop/features/wizard/types';
  import {
    analysisCadence,
    invalidateAcousticModels,
    onTopologyChanged,
    watchAcousticModels,
  } from '$lib/stores/acousticModels.svelte';
  import {
    BATTYBIRDNET_STEP_SECONDS,
    BSG_BAT_STEP_MAX_FRAMES,
    BSG_BAT_STEP_MIN_FRAMES,
    FILTER_ACTIVE_MIN_LEVEL,
    REFERENCE_WINDOW_SECONDS,
    baseClipMinDetections,
    bsgBatStepSeconds,
    hasBirdCadenceModels,
    minDetectionsForStep,
    planLagsSettings,
    previewReadout,
    resolveBsgBatStepFrames,
    sameOverlap,
    savedReadout,
    type CadenceReadoutRow,
  } from '$lib/desktop/features/settings/utils/fpCadence';
  import type { RarityFilterSettings } from '$lib/stores/settings';
  import ModelCardGrid from '$lib/desktop/features/settings/components/ModelCardGrid.svelte';
  import SettingsGroupLabel from '$lib/desktop/features/settings/components/SettingsGroupLabel.svelte';
  import type {
    ModelCardAction,
    ModelCardMode,
  } from '$lib/desktop/features/settings/components/ModelCard.svelte';
  import SettingsTabs from '$lib/desktop/features/settings/components/SettingsTabs.svelte';
  import type { TabDefinition } from '$lib/desktop/features/settings/components/SettingsTabs.svelte';
  import SettingsSection from '$lib/desktop/features/settings/components/SettingsSection.svelte';
  import BatIcon from '$lib/components/icons/BatIcon.svelte';
  import SettingsNote from '$lib/desktop/features/settings/components/SettingsNote.svelte';
  import ErrorAlert from '$lib/desktop/components/ui/ErrorAlert.svelte';
  import SkeletonStatus from '$lib/desktop/components/ui/SkeletonStatus.svelte';
  import ModelVariantPicker from '$lib/desktop/features/settings/components/ModelVariantPicker.svelte';
  import ModelBuildNotes from '$lib/desktop/features/settings/components/ModelBuildNotes.svelte';
  import ModelRegionSelector from '$lib/desktop/features/settings/components/ModelRegionSelector.svelte';
  import NumberField from '$lib/desktop/components/forms/NumberField.svelte';
  import RarityBandsEditor from '$lib/desktop/components/forms/RarityBandsEditor.svelte';
  import FalsePositiveFilterControl, {
    type FilterLevel,
  } from '$lib/desktop/components/forms/FalsePositiveFilterControl.svelte';
  import ToggleField from '$lib/desktop/components/forms/ToggleField.svelte';
  import SelectDropdown from '$lib/desktop/components/forms/SelectDropdown.svelte';
  import type { SelectOption } from '$lib/desktop/components/forms/SelectDropdown.types';
  import type {
    InferenceBackends,
    InferenceStatusResponse,
  } from '$lib/desktop/features/system/inference.types';
  import FlagIcon, { type FlagLocale } from '$lib/desktop/components/ui/FlagIcon.svelte';
  import TextInput from '$lib/desktop/components/forms/TextInput.svelte';
  import LoadingSpinner from '$lib/desktop/components/ui/LoadingSpinner.svelte';
  import Badge from '$lib/desktop/components/ui/Badge.svelte';
  import {
    settingsStore,
    settingsActions,
    birdnetSettings,
    dynamicThresholdSettings,
    rarityFilterSettings,
    DEFAULT_RARITY_BANDS,
    realtimeSettings,
    batSettings,
    bsgBatSettings,
    perchSettings,
    birdNetV3Settings,
    birdNetPlusSettings,
    setValidationIssues,
    type BSGBatSettings,
  } from '$lib/stores/settings';
  import { cn } from '$lib/utils/cn.js';
  import { hasSettingsChanged } from '$lib/utils/settingsChanges';
  import { api, ApiError, getCsrfToken } from '$lib/utils/api';
  import { buildAppUrl } from '$lib/utils/urlHelpers';
  import { toastActions } from '$lib/stores/toast';
  import { formatBytes, formatDate, formatNumber } from '$lib/utils/formatters';
  import {
    pickPreselectedVariant,
    familyRegionSlug,
    normalizeRegionMode,
    DEFAULT_REGION_MODE,
    GLOBAL_REGION_MODE,
    optimizeOffers,
    targetBuildNotes,
    CHANNEL_EXPERIMENTAL,
    CHANNEL_PREVIEW,
    type OptimizeOffer,
  } from '$lib/utils/variantSelection';
  import OptimizeReviewDialog from '$lib/desktop/features/settings/components/OptimizeReviewDialog.svelte';
  import ModelAgreementDialog from '$lib/desktop/features/settings/components/ModelAgreementDialog.svelte';
  import ModelDocumentText from '$lib/desktop/features/settings/components/ModelDocumentText.svelte';
  import { safeArrayAccess, validateProtocolURL } from '$lib/utils/security';
  import { generateId } from '$lib/utils/uuid';
  import { loggers } from '$lib/utils/logger';
  import { t } from '$lib/i18n';
  import {
    ArrowRight,
    Download,
    ExternalLink,
    Trash2,
    Shield,
    ShieldAlert,
    Package,
    AlertTriangle,
    TriangleAlert,
    Loader2,
    RefreshCw,
    XCircle,
    X,
    Sparkles,
    Filter,
    Cpu,
    Gauge,
    Moon,
    Settings as SettingsIcon,
    Target,
    TrendingUp,
    Tag,
    ShieldCheck,
    Map as MapIcon,
    AudioLines,
    LayoutGrid,
    Wrench,
  } from '@lucide/svelte';

  const logger = loggers.settings;

  // Shown as the endpoint placeholder. Mirrors conf.DefaultHuggingFaceEndpoint
  // by hand; nothing enforces it, but it is only placeholder text, so drift
  // would be cosmetic.
  const DEFAULT_HUGGINGFACE_ENDPOINT = 'https://huggingface.co';
  /** Catalog ID of the BSG-BAT model (the other bat catalog entries are BattyBirdNET models). */
  const BSG_BAT_CATALOG_ID = 'bsg-bat';
  /** Frames are whole numbers. */
  const BSG_BAT_STEP_INCREMENT = 1;
  /** Decimals of the step shown in seconds (one frame is 2 ms, so 0.01 s is five frames). */
  const BSG_BAT_STEP_SECONDS_DECIMALS = 2;

  // ── Page-level tab state ──────────────────────────────────────────────
  type PageTab = 'detection' | 'filters' | 'bats' | 'inference' | 'models';
  let pageTab = $state<PageTab>('detection');

  // ── Gallery (Models tab) state ────────────────────────────────────────
  let catalog = $state<CatalogEntry[]>([]);
  let loading = $state(true);
  // Catalog loading failure: gates the two gallery tab bodies and drives the
  // banner whose Retry re-runs loadCatalog.
  let catalogError = $state<string | null>(null);

  // A failed per-model action (install, reinstall, remove). Rendered as a
  // dismissible banner above the gallery tabs so it never replaces the grid, and
  // so switching tabs cannot strand it. Carries enough to offer a real Retry and,
  // for a download-reachability failure, a pointer to the Download Source setting.
  type GalleryActionKind = 'install' | 'reinstall' | 'remove';
  // HTTP status the models API returns when a remove is refused because
  // installed models still depend on the target.
  const HTTP_STATUS_CONFLICT = 409;
  // HTTP status the models API returns when acceptedDocuments names a document that
  // is not a current agreement document of the entry (a catalog older than the server).
  const HTTP_STATUS_BAD_REQUEST = 400;
  interface GalleryActionError {
    modelId: string;
    modelName: string;
    kind: GalleryActionKind;
    message: string; // raw backend/SSE/ApiError text, kept inspectable
    variantId?: string; // reused when retrying an install
    network: boolean; // download could not reach the model host
    blocked: boolean; // the server refused the action and sent a translated reason (models still need it, or another model operation is running)
    nextSteps?: InstalledModelContext; // set for a fresh install, so its Retry still offers the next steps
    accepted?: string[]; // documents the user agreed to for this start, sent again on Retry
  }
  let installError = $state<GalleryActionError | null>(null);

  let installingId = $state<string | null>(null);
  let deletingId = $state<string | null>(null);
  let reinstallingId = $state<string | null>(null);
  // The entry whose Cancel was requested and whose operation has not ended yet.
  let cancellingId = $state<string | null>(null);
  // Counts cancel requests, so a late rejection can tell it is no longer the current one.
  let cancelRequestCount = 0;
  let downloadProgress = $state<DownloadProgress | null>(null);
  let completionTimer: ReturnType<typeof setTimeout> | undefined;

  // The one gallery action running, with the card it runs on. The three ids are never
  // set together: every assignment sits behind a galleryActionInFlight guard.
  const activeGalleryAction = $derived.by(
    (): { entryId: string; action: ModelCardAction } | null => {
      if (deletingId !== null) return { entryId: deletingId, action: 'remove' };
      if (reinstallingId !== null) return { entryId: reinstallingId, action: 'reinstall' };
      if (installingId !== null) return { entryId: installingId, action: 'install' };
      return null;
    }
  );

  // One shared "any gallery action in flight" predicate. Install and reinstall
  // share the single downloadProgress state and progressCleanup subscription, so
  // starting a second action while one runs can strand the first's UI state; every
  // action gate uses this rather than an ad-hoc subset of the three ids.
  const galleryActionInFlight = $derived(activeGalleryAction !== null);
  // The completion line of a finished install, reinstall or swap, announced by the live region
  // in the Models tab. That region lives on the page, not on a card, so it still reaches a
  // screen reader when the user switches gallery tabs and the running card is unmounted.
  const galleryCompleteText = $derived(
    downloadProgress?.status === 'complete'
      ? reinstallingId !== null
        ? t('analysis.gallery.reinstallComplete')
        : t('analysis.gallery.progress.complete')
      : ''
  );

  // Shared DOM id for the "actions paused" status line rendered while any gallery
  // action is in flight. Every cross-action-disabled button points its
  // aria-describedby here so a keyboard/screen-reader user hears why it is
  // blocked; the line is rendered exactly when a button references it.
  const GALLERY_ACTION_STATUS_ID = 'gallery-action-status';

  // Model regions, for localized region names in variant labels and the
  // region-aware picker. Fetched once on mount; a failure degrades to raw slugs.
  let regionsData = $state<ModelRegionsResponse | null>(null);
  // Monotonic sequence guarding loadCatalog against out-of-order responses: a slow
  // in-flight fetch must not overwrite a newer one (a region-change re-fetch, or
  // the Retry button). Plain let: intentionally untracked.
  let catalogRequestSeq = 0;
  // The saved region the loaded catalog reflects, so the region effect below
  // re-fetches only when a save actually changes it. Plain let: intentionally
  // untracked, so mutating it never re-runs the effect.
  let catalogLoadedRegion: string | null = null;

  // Shared DOM id for the Download Source endpoint input, referenced both by the
  // input's own id and by scrollToDownloadSource's getElementById lookup, so the
  // two cannot drift apart.
  const HUGGINGFACE_ENDPOINT_ID = 'huggingface-endpoint';

  let licenseModel = $state<CatalogEntry | null>(null);
  // The variant the user picked in the license/install dialog, null until they pick
  // one. Reset each time the dialog opens.
  let chosenVariantId = $state<string | null>(null);
  // The region the dialog's picker is scoped to: the page-wide slug, or the model
  // family's own resolution when its tile set lacks that slug (familyRegionSlug).
  const licenseRegionSlug = $derived.by(() =>
    licenseModel
      ? familyRegionSlug(licenseModel, activeRegionSlug, regionsData?.families)
      : activeRegionSlug
  );
  // The variant the dialog installs: the user's pick, else the smart default (the
  // server-recommended one, falling back sensibly and skipping other regions'
  // slices). The default follows licenseRegionSlug, so it is recomputed when the
  // regions load after the dialog opened. Empty for flat (variant-less) entries.
  const selectedVariantId = $derived.by(
    () =>
      chosenVariantId ??
      (licenseModel ? pickPreselectedVariant(licenseModel, licenseRegionSlug) : '')
  );
  // The download-size row and the install target follow the selected variant when
  // the entry has variants; otherwise they fall back to the whole-entry size.
  const licenseSelectedVariant = $derived(
    licenseModel?.variants?.find(v => v.id === selectedVariantId) ?? null
  );
  const licenseDownloadSize = $derived(
    licenseSelectedVariant?.sizeBytes ?? licenseModel?.totalSizeBytes ?? 0
  );
  // The release notes of the build a swap of an installed model installs, shown before
  // the swap runs; null for a fresh install, a swap within the installed build and a
  // target build without notes (see targetBuildNotes for an unlisted installed variant).
  const licenseBuildNotes = $derived(
    licenseModel ? targetBuildNotes(licenseModel, selectedVariantId) : null
  );
  // Names the scrollable release notes region after its heading.
  const BUILD_NOTES_HEADING_ID = generateId('license-build-notes');
  // The notice the license dialog shows for a non-stable release channel
  const licenseChannelNotice = $derived.by(() => {
    switch (licenseModel?.channel) {
      case CHANNEL_PREVIEW:
        return t('analysis.gallery.preview.dialogNotice', {
          build: licenseModel.buildLabel ?? licenseModel.version,
        });
      case CHANNEL_EXPERIMENTAL:
        return t('analysis.gallery.experimental.dialogNotice');
      default:
        return null;
    }
  });
  // The notice the license dialog shows for a model that a newer catalog entry replaces
  const licenseSupersededNotice = $derived(
    licenseModel?.supersededBy
      ? t('analysis.gallery.superseded.dialogNotice', { name: licenseModel.supersededBy.name })
      : null
  );
  // Block install when the selected variant cannot run on this host. The
  // preselection can be blocked while another variant would run, for example when
  // the global build and the host's own slice do not fit but another region's
  // slice does (pickPreselectedVariant skips other regions' slices).
  const installBlocked = $derived(
    licenseSelectedVariant != null && !licenseSelectedVariant.compatible
  );
  // Links the blocked (aria-disabled) Install button to the visible reason.
  const INSTALL_BLOCKED_HELP_ID = generateId('install-blocked-help');

  // ── Document agreements ───────────────────────────────────────────────
  // The documents of the entry in the license dialog: those that need an agreement
  // first (the agreement dialog then follows the license dialog), and the rest,
  // shown as a link or as text to view.
  const licenseDocuments = $derived(
    licenseModel ? splitEntryDocuments(licenseModel) : { outstanding: [], reference: [] }
  );
  const licenseNeedsAgreement = $derived(licenseDocuments.outstanding.length > 0);
  // The hosted document whose text the license dialog shows, if any.
  let licenseViewedSha = $state<string | null>(null);
  const licenseViewedDocument = $derived(
    licenseDocuments.reference.find(d => d.sha256 === licenseViewedSha)
  );
  const LICENSE_DOCUMENT_TEXT_ID = generateId('license-document-text');
  const DOCUMENT_LINK_PROTOCOLS = ['https'];
  const DOCUMENT_LINK_CLASS =
    'inline-flex min-h-6 items-center gap-1 rounded-sm text-[var(--color-base-content)] underline underline-offset-2 hover:decoration-2 focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--color-primary)]';

  // A start (install, reinstall or swap) that waits for the user to agree to the
  // entry's documents. resume repeats that same start with the accepted sha256 list.
  interface AgreementRequest {
    modelId: string;
    modelName: string;
    documents: AgreementDocument[];
    resume: (_accepted: string[]) => void;
  }
  let agreementRequest = $state<AgreementRequest | null>(null);
  const RANGE_DIALOG_TITLE_ID = generateId('range-filter-dialog-title');
  const BSG_BAT_STEP_READOUT_ID = generateId('bsg-bat-step-readout');
  /** Bounds of the dynamic threshold fields (confidence values and a number of hours). */
  const DYNAMIC_TRIGGER_BOUNDS = SHARED_BOUNDS;
  const DYNAMIC_MIN_BOUNDS = { min: 0, max: 0.99, step: 0.01 };
  const DYNAMIC_HOURS_BOUNDS = { min: 0, max: 1000, step: 1 };
  /** Bounds of the CPU threads field; 0 uses all available threads. */
  const THREADS_BOUNDS = { min: 0, max: 32, step: 1 };
  /** Ids linking the shared threshold and the dynamic threshold fields to their help text. */
  const SHARED_THRESHOLD_HELP_ID = generateId('shared-threshold-help');
  const RANGE_OVERVIEW_HEADING_ID = generateId('range-overview-heading');
  const RANGE_THRESHOLD_HELP_ID = generateId('range-threshold-help');
  /** Range filter threshold bounds, and the backend default shown until settings load. */
  const RANGE_THRESHOLD_BOUNDS = DYNAMIC_MIN_BOUNDS;
  const RANGE_THRESHOLD_FALLBACK = 0.01;
  const DYNAMIC_TRIGGER_HELP_ID = generateId('dynamic-trigger-help');
  const DYNAMIC_MIN_HELP_ID = generateId('dynamic-min-help');
  const DYNAMIC_MIN_ERROR_ID = generateId('dynamic-min-error');
  const DYNAMIC_HOURS_HELP_ID = generateId('dynamic-hours-help');
  const SPECIES_LANGUAGE_HELP_ID = generateId('species-language-help');
  /** One setting row: label and help on the left, the control on the right from tablet width. */
  const SETTING_ROW_CLASS =
    'grid grid-cols-1 items-center gap-x-8 gap-y-3 py-4 first:pt-1 last:pb-0 md:grid-cols-[minmax(12rem,1fr)_minmax(0,2fr)]';
  /** Inference backend and OpenVINO device values ('' in the config also means auto). */
  const INFERENCE_AUTO = 'auto';
  const BACKEND_ONNX = 'onnx';
  const BACKEND_OPENVINO = 'openvino';
  const INFERENCE_STATUS_ENDPOINT = '/api/v2/system/inference';
  // The line that says why the runtime selects are disabled: loading, or the failure warning.
  const INFERENCE_STATUS_ID = generateId('inference-status');
  // The Backend select, where focus goes when a successful Retry removes the warning.
  const INFERENCE_BACKEND_ID = generateId('inference-backend');
  /** Prefix of the element IDs inside one threshold row (its name and its source note). */
  const THRESHOLD_ROW_ID_PREFIX = generateId('threshold-row');
  let removeConfirmModel = $state<CatalogEntry | null>(null);

  // Element bindings should NOT use $state - causes showModal() to fail
  let licenseDialogRef: HTMLDialogElement | null = null;
  let removeDialogRef: HTMLDialogElement | null = null;

  type GalleryTab = 'installed' | 'available';
  let galleryTab = $state<GalleryTab>('installed');

  // ── Store-derived state ───────────────────────────────────────────────
  let store = $derived($settingsStore);
  let birdnet = $derived($birdnetSettings);

  // ── Region-aware picker wiring ────────────────────────────────────────
  // slug -> localized name, from the same regions endpoint the region selector
  // uses, so the picker labels a region exactly as the selector names it. Guarded
  // against a missing or still-loading response.
  const regionNameMap = $derived(new Map((regionsData?.regions ?? []).map(r => [r.slug, r.name])));
  // The live selected region mode from the unsaved form store (mirrors the
  // ModelRegionSelector), so the picker's region scoping tracks a selector click
  // instantly, before any save. Note: until a save the server-computed
  // recommended flags still reflect the SAVED region, so the recommended variant
  // may lag the live selection; the effect below re-fetches on save to reconcile.
  const liveModelRegion = $derived(normalizeRegionMode(birdnet?.modelRegion));
  const activeRegionSlug = $derived.by<string>(() => {
    if (!regionsData) return '';
    if (liveModelRegion === GLOBAL_REGION_MODE) return '';
    if (liveModelRegion === DEFAULT_REGION_MODE)
      return regionsData.locationConfigured ? regionsData.resolved.slug : '';
    return regionNameMap.has(liveModelRegion) ? liveModelRegion : '';
  });
  // The SAVED region the catalog's recommendation flags were computed from. Those
  // flags come from the persisted setting (resolveRecommendRegions on the server),
  // so the picker's server-side recommendation only needs a re-fetch when this
  // changes, not on unsaved toggles.
  const savedModelRegion = $derived.by<string | null>(() => {
    const b = store.originalData.birdnet;
    if (!b) return null; // settings not loaded yet
    return normalizeRegionMode(b.modelRegion);
  });

  // Re-fetch the catalog when the SAVED region changes mid-session (a save), so
  // the server-computed recommendation flags follow the region selector. Unsaved
  // selector toggles do not fire this (they only move activeRegionSlug, which
  // scopes the picker client-side); the first observation after settings load does
  // not either (onMount already loaded the catalog for the persisted region). The
  // only tracked read is savedModelRegion, a primitive $derived, so Svelte re-runs
  // this only when its value actually changes; the catalogLoadedRegion guard is
  // belt-and-braces.
  $effect(() => {
    const region = savedModelRegion;
    if (region === null) return;
    if (catalogLoadedRegion === null) {
      catalogLoadedRegion = region; // onMount already loaded this region's catalog
      return;
    }
    if (region === catalogLoadedRegion) return;
    catalogLoadedRegion = region;
    loadCatalog();
  });
  let dynamicThreshold = $derived(
    $dynamicThresholdSettings ?? {
      enabled: false,
      debug: false,
      trigger: 0.8,
      min: 0.3,
      validHours: 24,
    }
  );
  // The server rejects a dynamic threshold whose minimum is above its trigger, so while that
  // holds the save bar blocks Save and says why.
  const DYNAMIC_MIN_ISSUE_KEY = 'analysis-dynamic-threshold-min-above-trigger';
  // The server also rejects two rarity bands with the same occurrence limit.
  const RARITY_DUPLICATE_ISSUE_KEY = 'analysis-rarity-duplicate-limit';
  // The server rejects an enabled rarity filter that has no bands.
  const RARITY_EMPTY_ISSUE_KEY = 'analysis-rarity-no-bands';
  const VALIDATION_ISSUE_KEYS = [
    DYNAMIC_MIN_ISSUE_KEY,
    RARITY_DUPLICATE_ISSUE_KEY,
    RARITY_EMPTY_ISSUE_KEY,
  ];
  let dynamicMinError = $derived(
    dynamicThreshold.enabled && dynamicThreshold.min > dynamicThreshold.trigger
      ? t('analysis.dynamicThreshold.minAboveTrigger')
      : undefined
  );
  let rarityDuplicateError = $derived.by(() => {
    if (!rarityFilter.enabled) return undefined;
    const limits = rarityFilter.bands.map(band => band.maxOccurrence);
    return new Set(limits).size < limits.length
      ? t('settings.main.sections.rarityFilter.duplicateLimit')
      : undefined;
  });
  let rarityEmptyError = $derived.by(() =>
    rarityFilter.enabled && rarityFilter.bands.length === 0
      ? t('settings.main.sections.rarityFilter.noBands')
      : undefined
  );
  $effect(() => {
    const issues = new Map<string, string>();
    if (dynamicMinError) issues.set(DYNAMIC_MIN_ISSUE_KEY, dynamicMinError);
    if (rarityDuplicateError) issues.set(RARITY_DUPLICATE_ISSUE_KEY, rarityDuplicateError);
    if (rarityEmptyError) issues.set(RARITY_EMPTY_ISSUE_KEY, rarityEmptyError);
    setValidationIssues(VALIDATION_ISSUE_KEYS, issues);
  });
  onDestroy(() => setValidationIssues(VALIDATION_ISSUE_KEYS, new Map()));
  let falsePositiveFilter = $derived($realtimeSettings?.falsePositiveFilter ?? { level: 0 });
  let rarityFilter = $derived<RarityFilterSettings>({
    enabled: $rarityFilterSettings?.enabled ?? false,
    bands: Array.isArray($rarityFilterSettings?.bands)
      ? $rarityFilterSettings.bands
      : DEFAULT_RARITY_BANDS.map(band => ({ ...band })),
  });
  let bat = $derived(
    $batSettings ?? {
      enabled: false,
      threshold: SECTION_THRESHOLD_DEFAULT,
      filterEnabled: false,
      nighttimeOnly: true,
      falsePositiveFilter: { level: 0 },
      ultrasonicFilter: { enabled: true, discardUnlikely: false },
    }
  );

  let bsgBat: BSGBatSettings = $derived(
    $bsgBatSettings ?? { threshold: SECTION_THRESHOLD_DEFAULT }
  );
  // The step the form shows: the saved value, or the default for 0 or no value (the API can store
  // a raw 0, which the backend resolves to the default).
  const bsgBatStepFrames = $derived(resolveBsgBatStepFrames(bsgBat.stepFrames));
  const savedBsgBatStepFrames = $derived(
    resolveBsgBatStepFrames(store.originalData.bsgbat?.stepFrames)
  );

  // The bat card (schedule, ultrasonic and false positive filters) is shared by every bat model.
  // Each bat model has its own threshold, shown only while that model is installed.
  const hasBatModel = $derived(catalog.some(e => e.installed && e.category === 'bat'));
  const hasBsgBatModel = $derived(catalog.some(e => e.installed && e.id === BSG_BAT_CATALOG_ID));
  const hasBattyBirdNetModel = $derived(
    catalog.some(e => e.installed && e.category === 'bat' && e.id !== BSG_BAT_CATALOG_ID)
  );
  const batFPLevel = $derived(bat.falsePositiveFilter?.level ?? 0);

  // ── Detection thresholds table ────────────────────────────────────────
  // One row per enabled classifier (GET /api/v2/models, refreshed on topology
  // changes), so the table follows what is installed and running.
  let perch = $derived(
    $perchSettings ?? { overrideThreshold: false, threshold: SECTION_THRESHOLD_DEFAULT }
  );
  let birdnetV3 = $derived(
    $birdNetV3Settings ?? { overrideThreshold: false, threshold: SECTION_THRESHOLD_DEFAULT }
  );
  let birdnetPlus = $derived(
    $birdNetPlusSettings ?? { overrideThreshold: false, threshold: SECTION_THRESHOLD_DEFAULT }
  );
  const thresholdTableRows = $derived(thresholdRows(getAvailableModels()));
  // The shared threshold (birdnet.threshold) is a setting of its own: it applies to every
  // classifier without a threshold of its own, whichever classifiers are installed.
  const sharedThreshold = $derived(birdnet?.threshold ?? SHARED_THRESHOLD_FALLBACK);
  const sharedThresholdUsers = $derived(
    thresholdTableRows.filter(row => rowUsesShared(row)).map(row => row.model.name)
  );

  // ── Change detection ──────────────────────────────────────────────────
  // The saved and the current value of each card, used by the card's unsaved-changes badge
  // and by the tab dots, so a tab shows a dot exactly when one of its card badges would.
  interface ChangePair {
    original: unknown;
    current: unknown;
  }

  const savedFpLevel = $derived(store.originalData.realtime?.falsePositiveFilter?.level ?? 0);
  const savedOverlap = $derived(store.originalData.birdnet?.overlap ?? 0);
  const formOverlap = $derived(birdnet?.overlap ?? 0);
  // Unsaved edits to the level or the overlap the level adjusts (picking the saved level again
  // can leave the overlap moved). The card badge, the tab dot and the cadence readout share it.
  const fpFilterEdited = $derived(
    falsePositiveFilter.level !== savedFpLevel || !sameOverlap(formOverlap, savedOverlap)
  );
  const falsePositiveChange: ChangePair = $derived({
    original: { edited: false },
    current: { edited: fpFilterEdited },
  });
  const rarityFilterChange: ChangePair = $derived({
    original: store.originalData.realtime?.rarityFilter,
    current: store.formData.realtime?.rarityFilter,
  });
  const speciesNamesChange: ChangePair = $derived({
    original: { locale: store.originalData.birdnet?.locale },
    current: { locale: birdnet?.locale },
  });
  const thresholdsChange: ChangePair = $derived({
    original: thresholdSnapshot(thresholdTableRows, store.originalData),
    current: thresholdSnapshot(thresholdTableRows, {
      birdnet,
      perch,
      birdnetv3: birdnetV3,
      birdnetplus: birdnetPlus,
      bat,
      bsgbat: bsgBat,
    }),
  });
  const batChange: ChangePair = $derived({
    original: {
      batNighttimeOnly: store.originalData.bat?.nighttimeOnly,
      batUltrasonicFilter: store.originalData.bat?.ultrasonicFilter?.enabled ?? true,
      batDiscardUnlikely: store.originalData.bat?.ultrasonicFilter?.discardUnlikely ?? false,
      batFPFilter: store.originalData.bat?.falsePositiveFilter?.level ?? 0,
      bsgBatStepFrames: hasBsgBatModel ? savedBsgBatStepFrames : undefined,
    },
    current: {
      batNighttimeOnly: bat.nighttimeOnly,
      batUltrasonicFilter: bat.ultrasonicFilter?.enabled ?? true,
      batDiscardUnlikely: bat.ultrasonicFilter?.discardUnlikely ?? false,
      batFPFilter: batFPLevel,
      bsgBatStepFrames: hasBsgBatModel ? bsgBatStepFrames : undefined,
    },
  });
  const rangeFilterChange: ChangePair = $derived({
    original: store.originalData.birdnet?.rangeFilter,
    current: birdnet?.rangeFilter,
  });
  const dynamicThresholdChange: ChangePair = $derived({
    original: store.originalData.realtime?.dynamicThreshold,
    current: store.formData.realtime?.dynamicThreshold,
  });
  const advancedChange: ChangePair = $derived({
    original: {
      modelPath: store.originalData.birdnet?.modelPath,
      labelPath: store.originalData.birdnet?.labelPath,
    },
    current: {
      modelPath: birdnet?.modelPath,
      labelPath: birdnet?.labelPath,
    },
  });
  const selectedBackend = $derived(birdnet?.backend || INFERENCE_AUTO);
  const selectedDevice = $derived(birdnet?.openVinoDevice || INFERENCE_AUTO);
  const savedBackend = $derived(store.originalData.birdnet?.backend || INFERENCE_AUTO);
  const savedDevice = $derived(store.originalData.birdnet?.openVinoDevice || INFERENCE_AUTO);
  // Unless the saved selection is explicit, the server moves the models that ran on a failed
  // GPU to the CPU; under an explicit selection its GPU models stay stopped.
  const gpuFaultMovesModels = $derived(!isExplicitOpenVinoSelection(savedBackend, savedDevice));
  const inferenceChange: ChangePair = $derived({
    original: {
      backend: savedBackend,
      openVinoDevice: savedDevice,
      threads: store.originalData.birdnet?.threads,
    },
    current: {
      backend: selectedBackend,
      openVinoDevice: selectedDevice,
      threads: birdnet?.threads,
    },
  });
  const modelRegionChange: ChangePair = $derived({
    original: { modelRegion: normalizeRegionMode(store.originalData.birdnet?.modelRegion) },
    current: { modelRegion: normalizeRegionMode(birdnet?.modelRegion) },
  });
  const downloadSourceChange: ChangePair = $derived({
    original: { huggingFaceEndpoint: store.originalData.birdnet?.huggingFaceEndpoint ?? '' },
    current: { huggingFaceEndpoint: birdnet?.huggingFaceEndpoint ?? '' },
  });

  // A tab shows the change dot when any card badge on it would. The thresholds card holds only
  // the rows on screen, and the Bats tab exists only while a bat model is installed, so the dot
  // and the badges stay in step. For bat the gate is load-bearing: with no bat section saved, the
  // page's defaults differ from the saved values and would light the dot for good.
  const anyChanged = (pairs: ChangePair[]) =>
    pairs.some(c => hasSettingsChanged(c.original, c.current));
  const detectionTabHasChanges = $derived(
    anyChanged([thresholdsChange, dynamicThresholdChange, speciesNamesChange])
  );
  const filtersTabHasChanges = $derived(
    anyChanged([falsePositiveChange, rangeFilterChange, rarityFilterChange])
  );
  const batsTabHasChanges = $derived(hasBatModel && anyChanged([batChange]));
  const inferenceTabHasChanges = $derived(anyChanged([inferenceChange]));
  const modelsTabHasChanges = $derived(
    anyChanged([modelRegionChange, downloadSourceChange, advancedChange])
  );

  // ── Inference tab ─────────────────────────────────────────────────────
  // The runtimes this host offers come from GET /api/v2/system/inference, so the backend and
  // device lists only hold choices that can load here. A saved choice the host lacks stays in
  // the list, so the field still shows what the config says.

  let inferenceBackends = $state<InferenceBackends | null>(null);
  let inferenceBackendsFailed = $state(false);

  // Lookups can overlap and answer in any order, so a status publishes only when the server
  // read it no earlier than the shown one (snapshotAtUnix). Within the same second the GPU
  // fault wins: the server never clears it while it runs. A server restart stamps later
  // snapshots, so its healthy status replaces a fault from the previous run.
  let inferenceLookupRequested = false;
  let inferenceSnapshotShown = Number.NEGATIVE_INFINITY;

  async function loadInferenceBackends() {
    inferenceLookupRequested = true;
    try {
      const status = await api.get<InferenceStatusResponse>(INFERENCE_STATUS_ENDPOINT);
      const snapshot = status.snapshotAtUnix;
      if (snapshot < inferenceSnapshotShown) return;
      const hidesShownFault =
        inferenceBackends?.openvino.gpuFailed === true &&
        status.backends.openvino.gpuFailed !== true;
      if (snapshot === inferenceSnapshotShown && hidesShownFault) return;
      inferenceSnapshotShown = snapshot;
      inferenceBackends = status.backends;
      inferenceBackendsFailed = false;
    } catch (e) {
      logger.error('Failed to load inference backends:', e);
      // A list that already loaded stays valid, so a later failure does not warn beside it.
      if (!inferenceBackends) inferenceBackendsFailed = true;
    }
  }

  $effect(() => {
    if (pageTab === 'inference' && !inferenceBackends) untrack(() => void loadInferenceBackends());
  });

  // The GPU fault latch trips while the page is open: the topology stream announces it, so
  // refetch the status and the failed alert and labels appear without a reload.
  $effect(() =>
    onTopologyChanged(() => {
      // A lookup in flight may predate the change, so refetch once the tab asked for the list.
      if (inferenceLookupRequested) void loadInferenceBackends();
    })
  );

  // A choice the host lacks stays offered while it is selected or saved, so picking another
  // one keeps the way back to the saved choice.
  const keptBackends = $derived(new Set([selectedBackend, savedBackend]));
  const openVinoSupported = $derived(inferenceBackends?.openvino.supported ?? false);

  const backendOptions: SelectOption[] = $derived([
    { value: INFERENCE_AUTO, label: t('analysis.inference.backend.options.auto') },
    ...(inferenceBackends?.onnx.available || keptBackends.has(BACKEND_ONNX)
      ? [{ value: BACKEND_ONNX, label: t('analysis.inference.backend.options.onnx') }]
      : []),
    ...(openVinoSupported || keptBackends.has(BACKEND_OPENVINO)
      ? [{ value: BACKEND_OPENVINO, label: t('analysis.inference.backend.options.openvino') }]
      : []),
  ]);
  const deviceField = $derived(
    openVinoDeviceField(
      { status: inferenceBackends?.openvino, selected: selectedDevice, saved: savedDevice },
      t
    )
  );
  // The device applies only to models that OpenVINO runs.
  const showDeviceField = $derived(
    (openVinoSupported || selectedDevice !== INFERENCE_AUTO || savedDevice !== INFERENCE_AUTO) &&
      selectedBackend !== BACKEND_ONNX
  );

  // ── Derived catalog views ─────────────────────────────────────────────
  // Installed models, with the permanent built-in classifier (BirdNET v2.4) sorted
  // first so it heads the list where the old hardcoded static card used to sit.
  // JS sort is stable, so the remaining entries keep their catalog order.
  const installedEntries = $derived(
    catalog.filter(e => e.installed).sort((a, b) => Number(!!b.permanent) - Number(!!a.permanent))
  );

  // ── Within-model "optimize" offers ────────────────────────────────────
  // Derived entirely client-side from the catalog: an installed model whose
  // host-recommended variant differs from the installed one and is compatible.
  const offers = $derived(optimizeOffers(catalog));
  const offerByEntry = $derived(new Map(offers.map(o => [o.entry.id, o])));
  const optimizeEntryIds = $derived(new Set(offers.map(o => o.entry.id)));

  // Session-scoped banner dismissal, guarded so a private-window/blocked
  // sessionStorage never throws (see frontend/AGENTS.md).
  const OPTIMIZE_BANNER_DISMISS_KEY = 'birdnet.optimizeBannerDismissed';
  function readOptimizeDismissed(): boolean {
    try {
      return sessionStorage.getItem(OPTIMIZE_BANNER_DISMISS_KEY) === '1';
    } catch {
      return false;
    }
  }
  let optimizeBannerDismissed = $state(readOptimizeDismissed());
  function dismissOptimizeBanner() {
    optimizeBannerDismissed = true;
    try {
      sessionStorage.setItem(OPTIMIZE_BANNER_DISMISS_KEY, '1');
    } catch {
      /* sessionStorage unavailable: dismissal is in-memory only for this session */
    }
  }

  // Review dialog + apply-flow state. Applies reuse the normal install/variant-swap
  // path (startInstall), so a swap the server refuses for an outstanding document
  // agreement opens the agreement dialog like any other start.
  let optimizeReviewOpen = $state(false);
  let appliedOptimizeIds = $state(new Set<string>());
  // Entry ids whose optimize swap failed this session (drives the dialog's per-row
  // failed marker); the shared installError banner carries the detail.
  let failedOptimizeIds = $state(new Set<string>());
  // The entry id whose optimize swap is in flight (drives the dialog's per-row
  // spinner) and the sequential apply-all queue of entry ids still to apply.
  let optimizeApplyingId = $state<string | null>(null);
  let applyAllQueue = $state<string[]>([]);
  // Plain (untracked) marker so the completion effect can detect installingId
  // transitioning back to null without re-triggering itself.
  let lastInstallingId: string | null = null;

  function openOptimizeReview() {
    optimizeReviewOpen = true;
  }
  function closeOptimizeReview() {
    optimizeReviewOpen = false;
  }

  // Apply one offer: start the within-model swap to its recommended variant. Clear
  // any prior failed marker for it so a retry shows progress, not the stale failure.
  function applyOffer(offer: OptimizeOffer) {
    if (galleryActionInFlight) return;
    if (failedOptimizeIds.has(offer.entry.id)) {
      const next = new Set(failedOptimizeIds);
      next.delete(offer.entry.id);
      failedOptimizeIds = next;
    }
    optimizeApplyingId = offer.entry.id;
    startInstall(offer.entry.id, offer.entry.name, offer.to.id);
  }

  // Apply every current offer, sequentially: queue their entry ids and start the
  // first; the completion effect below advances the queue as each swap finishes.
  function applyAllOffers() {
    if (galleryActionInFlight) return;
    applyAllQueue = offers.map(o => o.entry.id);
    applyNextInQueue();
  }
  function applyNextInQueue() {
    while (applyAllQueue.length > 0) {
      const nextId = applyAllQueue[0];
      const offer = offerByEntry.get(nextId);
      if (offer && !appliedOptimizeIds.has(nextId)) {
        optimizeApplyingId = nextId;
        startInstall(offer.entry.id, offer.entry.name, offer.to.id);
        return;
      }
      applyAllQueue = applyAllQueue.slice(1);
    }
  }

  // Detect an optimize swap completing (installingId returns to null after being
  // set to the applying id): mark it applied on success, then advance the batch
  // queue. A failed swap (installError names the id) is not marked applied but still
  // advances the queue so one failure does not stall the rest.
  // A swap waiting in the agreement dialog is not settled here: agreeing starts it
  // again, and cancelling settles it as failed (handleAgreementCancel).
  $effect(() => {
    const current = installingId;
    if (
      lastInstallingId !== null &&
      current === null &&
      lastInstallingId === optimizeApplyingId &&
      agreementRequest?.modelId !== lastInstallingId
    ) {
      settleOptimizeApply(lastInstallingId, installError?.modelId === lastInstallingId);
    }
    lastInstallingId = current;
  });

  // Mark a finished optimize swap applied or failed, then advance the apply-all
  // queue, so one failed or cancelled swap does not stall the rest.
  function settleOptimizeApply(done: string, failed: boolean) {
    optimizeApplyingId = null;
    if (failed) failedOptimizeIds = new Set(failedOptimizeIds).add(done);
    else appliedOptimizeIds = new Set(appliedOptimizeIds).add(done);
    if (applyAllQueue[0] === done) {
      applyAllQueue = applyAllQueue.slice(1);
      applyNextInQueue();
    }
  }

  const availableWildlife = $derived(
    catalog.filter(e => !e.installed && e.category === 'wildlife')
  );
  const availableBirds = $derived(catalog.filter(e => !e.installed && e.category === 'bird'));
  const availableBats = $derived(catalog.filter(e => !e.installed && e.category === 'bat'));
  const availableGeomodels = $derived(
    catalog.filter(e => !e.installed && e.category === 'geomodel')
  );

  // ── BirdNET locale loading ────────────────────────────────────────────
  interface BirdnetLocaleOption extends SelectOption {
    localeCode: FlagLocale;
  }

  let birdnetLocales = $state<{
    loading: boolean;
    error: string | null;
    data: Array<{ value: string; label: string }>;
  }>({
    loading: true,
    error: null,
    data: [],
  });

  let birdnetLocaleOptions = $derived<BirdnetLocaleOption[]>(
    birdnetLocales.data.map(locale => ({
      value: locale.value,
      label: locale.label,
      localeCode: locale.value as FlagLocale,
    }))
  );

  // The species language option behind a dropdown option, which carries the flag's locale code.
  function localeOptionFor(option: SelectOption): BirdnetLocaleOption | undefined {
    return birdnetLocaleOptions.find(candidate => candidate.value === option.value);
  }

  async function loadBirdnetLocales() {
    birdnetLocales.loading = true;
    birdnetLocales.error = null;

    try {
      const localesData = await api.get<Record<string, string>>('/api/v2/settings/locales');
      birdnetLocales.data = Object.entries(localesData || {}).map(([value, label]) => ({
        value,
        label: label as string,
      }));
    } catch (err) {
      if (err instanceof ApiError) {
        toastActions.warning(t('settings.main.errors.localesLoadFailed'));
      }
      birdnetLocales.error = t('settings.main.errors.localesLoadFailed');
      birdnetLocales.data = [{ value: 'en', label: 'English' }];
    } finally {
      birdnetLocales.loading = false;
    }
  }

  // ── False Positive Filter helpers ─────────────────────────────────────
  const OVERLAP_COMPARISON_TOLERANCE = 0.001;

  const falsePositiveFilterLevels = [
    {
      value: 0,
      descriptionKey: 'settings.main.sections.falsePositiveFilter.levels.off',
      minOverlap: 0.0,
    },
    {
      value: 1,
      descriptionKey: 'settings.main.sections.falsePositiveFilter.levels.lenient',
      minOverlap: 2.0,
    },
    {
      value: 2,
      descriptionKey: 'settings.main.sections.falsePositiveFilter.levels.moderate',
      minOverlap: 2.2,
    },
    {
      value: 3,
      descriptionKey: 'settings.main.sections.falsePositiveFilter.levels.balanced',
      minOverlap: 2.4,
    },
    {
      value: 4,
      descriptionKey: 'settings.main.sections.falsePositiveFilter.levels.strict',
      minOverlap: 2.7,
    },
    {
      value: 5,
      descriptionKey: 'settings.main.sections.falsePositiveFilter.levels.maximum',
      minOverlap: 2.8,
    },
  ];

  function getFalsePositiveFilterDescription(level: number, overlap: number): string {
    const levelData = safeArrayAccess(falsePositiveFilterLevels, level);
    if (!levelData) return '';

    const baseDescription = t(levelData.descriptionKey);

    // When the published plan has bird models, the readout below the control
    // states their real counts, so the description must not repeat a count
    // computed from the configured overlap, which the device may not be running.
    if (level === 0 || cadenceHasBirdModels) {
      return baseDescription;
    }

    return t('settings.main.sections.falsePositiveFilter.detectionCount', {
      count: baseClipMinDetections(overlap, level).toString(),
      description: baseDescription,
    });
  }

  function getMinimumOverlapForLevel(level: number): number {
    return safeArrayAccess(falsePositiveFilterLevels, level)?.minOverlap ?? 0.0;
  }

  function updateFalsePositiveFilterLevel(newLevel: number) {
    const oldLevel = falsePositiveFilter.level;
    const oldMinOverlap = getMinimumOverlapForLevel(oldLevel);
    const newMinOverlap = getMinimumOverlapForLevel(newLevel);
    const currentOverlap = birdnet?.overlap ?? 0;

    settingsActions.updateSection('realtime', {
      falsePositiveFilter: { level: newLevel },
    });

    if (currentOverlap < newMinOverlap) {
      settingsActions.updateSection('birdnet', { overlap: newMinOverlap });
      toastActions.info(
        t('settings.main.sections.falsePositiveFilter.overlapAdjusted', {
          overlap: newMinOverlap.toFixed(1),
        })
      );
    } else if (
      newMinOverlap < oldMinOverlap &&
      Math.abs(currentOverlap - oldMinOverlap) < OVERLAP_COMPARISON_TOLERANCE
    ) {
      settingsActions.updateSection('birdnet', { overlap: newMinOverlap });
      toastActions.info(
        t('settings.main.sections.falsePositiveFilter.overlapReduced', {
          overlap: newMinOverlap.toFixed(1),
        })
      );
    }
  }

  // ── False Positive Filter cadence readout ─────────────────────────────
  // The planned analysis cadence comes from GET /api/v2/system/inference and
  // follows re-plans through the topology stream. It is null for an older
  // server or before the audio pipeline has published a plan; the control's
  // description then falls back to the count from the configured overlap.
  const cadence = $derived(analysisCadence());
  const cadenceHasBirdModels = $derived(cadence ? hasBirdCadenceModels(cadence) : false);
  const fpFilterActive = $derived(falsePositiveFilter.level >= FILTER_ACTIVE_MIN_LEVEL);
  // The snapshot does not reflect the saved settings yet. Every consumer checks
  // fpFilterEdited first, so this need not exclude unsaved edits.
  const fpCadencePending = $derived(
    cadence !== null && planLagsSettings(cadence, savedOverlap, savedFpLevel)
  );
  const fpReadoutIsEstimate = $derived(fpFilterEdited || fpCadencePending);
  const fpReadoutRows = $derived.by<CadenceReadoutRow[]>(() => {
    if (!cadence || !fpFilterActive) return [];
    if (fpReadoutIsEstimate) {
      return previewReadout(cadence, formOverlap, falsePositiveFilter.level);
    }
    return savedReadout(cadence);
  });
  const fpUnknownLatencyNames = $derived.by<string[]>(() => {
    if (!cadence) return [];
    const names = new Map(cadence.models.map(m => [m.id, m.name]));
    return cadence.unknownLatencyModels.map(id => names.get(id) ?? id);
  });

  const SECONDS_DECIMALS = 1;
  const WINDOW_ROUNDING = 10;

  /** Seconds with one decimal, in the user's number format. */
  function formatSeconds(seconds: number): string {
    return formatNumber(seconds, SECONDS_DECIMALS);
  }

  /** Window count: whole numbers without decimals, fractions with one. */
  function formatWindows(windows: number): string {
    const rounded = Math.round(windows * WINDOW_ROUNDING) / WINDOW_ROUNDING;
    return formatNumber(rounded, Number.isInteger(rounded) ? 0 : SECONDS_DECIMALS);
  }

  /** Capped or overloaded notice above the readout; null when the plan is neither. */
  interface FpCadenceNotice {
    type: 'warning' | 'error';
    testId: string;
    title: string;
    body: string;
  }

  const fpCadenceNotice = $derived.by<FpCadenceNotice | null>(() => {
    if (cadence?.status === 'capped') {
      return {
        type: 'warning',
        testId: 'fp-cadence-capped',
        title: t('settings.main.sections.falsePositiveFilter.capNoticeTitle'),
        body: t('settings.main.sections.falsePositiveFilter.capNotice', {
          models: cadence.modelCount,
          sources: cadence.sourceCount,
          configured: formatSeconds(cadence.configuredOverlapSec),
          effective: formatSeconds(cadence.effectiveOverlapSec),
        }),
      };
    }
    if (cadence?.status === 'overloaded') {
      return {
        type: 'error',
        testId: 'fp-cadence-overloaded',
        title: t('settings.main.sections.falsePositiveFilter.overloadedNoticeTitle'),
        body: t('settings.main.sections.falsePositiveFilter.overloadedNotice', {
          models: cadence.modelCount,
          sources: cadence.sourceCount,
        }),
      };
    }
    return null;
  });

  // Keep the cadence readout live while the page is open: the topology stream
  // announces each re-plan.
  $effect(() => watchAcousticModels());
  $effect(() => watchModels());

  // A saved level change that stays on one side of the filter on/off line does
  // not re-plan, so no topology event follows; the per-model counts the server
  // reports still change, as do the BSG-BAT step and its counts, for which the plan broadcast does
  // not fire either. Refetch when the saved level, overlap or BSG-BAT step changes. The first
  // observation after settings load is skipped (the watch already fetched).
  let fpSavedKey: string | null = null;
  $effect(() => {
    if (!store.originalData.realtime) return; // settings not loaded yet
    const key = `${savedFpLevel}:${savedOverlap}:${savedBsgBatStepFrames}`;
    if (fpSavedKey === null) {
      fpSavedKey = key;
      return;
    }
    if (key === fpSavedKey) return;
    fpSavedKey = key;
    // A fetch already running may predate the save, so queue one behind it.
    void invalidateAcousticModels();
  });

  // ── Range filter state and functions ──────────────────────────────────
  interface RangeFilterSpecies {
    commonName?: string;
    scientificName?: string;
    label?: string;
  }

  interface GeomodelStatus {
    version: string;
    totalSpecies: number;
    autoSelected: boolean;
  }

  interface ClassifierCoverage {
    id: string;
    name: string;
    totalSpecies: number;
    withRangeData: number;
    withoutRangeData: number;
    /** False when this classifier takes part but the active range backend does not filter it. */
    coveredByBackend?: boolean;
  }

  interface RangeFilterStatus {
    geomodel: GeomodelStatus | null;
    classifiers: ClassifierCoverage[];
    passUnmappedSpecies: boolean;
    threshold: number;
    locationConfigured: boolean;
    lastUpdated: string;
  }

  let rangeFilterStatus = $state<RangeFilterStatus | null>(null);

  // Which classifiers the range filter acts on, from the range filter's own participant list
  // (GET /api/v2/range/status), and which enabled ones it skips. The backend decides
  // participation per model, so this never names a classifier the filter does not reach.
  // A participant the active range backend does not cover is not filtered (for example Perch
  // under the legacy BirdNET v2.4 range data), so it is listed as not range filtered and the
  // overview table leaves it out.
  const rangeCoveredClassifiers = $derived(
    (rangeFilterStatus?.classifiers ?? []).filter(c => c.coveredByBackend !== false)
  );

  const rangeFilterScope = $derived.by(() => {
    const participants = rangeCoveredClassifiers;
    if (participants.length === 0) return t('analysis.scope.rangeFilter.generic');
    const ids = new Set(participants.map(c => c.id));
    const skipped = getAvailableModels()
      .filter(m => m.registryId && !ids.has(m.registryId))
      .map(m => m.name);
    const lines = [
      t('analysis.scope.rangeFilter.appliesTo', {
        models: participants.map(c => c.name).join(', '),
      }),
    ];
    if (skipped.length > 0)
      lines.push(t('analysis.scope.rangeFilter.notApplied', { models: skipped.join(', ') }));
    lines.push(t('analysis.scope.rangeFilter.needsLocation'));
    return lines.join(' ');
  });

  async function loadRangeFilterStatus() {
    try {
      rangeFilterStatus = await api.get<RangeFilterStatus>('/api/v2/range/status');
    } catch (err) {
      logger.error('Failed to load range filter status:', err);
    }
  }

  let rangeFilterState = $state<{
    speciesCount: number | null;
    // True once a count request has finished, so a missing count then means it failed
    countSettled: boolean;
    loading: boolean;
    testing: boolean;
    downloading: boolean;
    error: string | null;
    showModal: boolean;
    species: RangeFilterSpecies[];
  }>({
    speciesCount: null,
    countSettled: false,
    loading: false,
    testing: false,
    downloading: false,
    error: null,
    showModal: false,
    species: [],
  });

  // Focus management for modal accessibility
  let previouslyFocusedElement: HTMLElement | SVGElement | null = null;

  function getFocusableElements(container: HTMLElement): HTMLElement[] {
    const focusableSelectors = [
      'button:not([disabled])',
      'input:not([disabled])',
      'select:not([disabled])',
      'textarea:not([disabled])',
      'a[href]',
      '[tabindex]:not([tabindex="-1"])',
    ];

    const elements = container.querySelectorAll(focusableSelectors.join(', '));
    return Array.from(elements).filter(el => {
      const style = window.getComputedStyle(el as HTMLElement);
      return style.display !== 'none' && style.visibility !== 'hidden';
    }) as HTMLElement[];
  }

  function handleFocusTrap(event: KeyboardEvent, modal: HTMLElement) {
    if (event.key !== 'Tab') return;

    const focusableElements = getFocusableElements(modal);
    if (focusableElements.length === 0) return;

    const firstElement = focusableElements[0];
    const lastElement = focusableElements[focusableElements.length - 1];

    if (event.shiftKey) {
      if (document.activeElement === firstElement) {
        event.preventDefault();
        lastElement.focus();
      }
    } else {
      if (document.activeElement === lastElement) {
        event.preventDefault();
        firstElement.focus();
      }
    }
  }

  let modalTrapHandler: ((_event: KeyboardEvent) => void) | null = null;
  let rangeTrapElement: HTMLElement | null = null;
  // The range filter species dialog, bound while it is open
  let rangeDialogElement = $state<HTMLDivElement>();

  $effect(() => {
    let focusTimer: ReturnType<typeof setTimeout> | undefined;

    if (rangeFilterState.showModal) {
      // untrack: the dialog element binds after this runs and must not re-run the effect and its cleanup
      const opener = pickOpener(untrack(() => rangeDialogElement));
      if (opener !== undefined) previouslyFocusedElement = opener;

      focusTimer = setTimeout(() => {
        const modal = rangeDialogElement;
        if (modal) {
          const focusableElements = getFocusableElements(modal);
          if (focusableElements.length > 0) {
            focusableElements[0].focus();
          } else {
            modal.focus();
          }

          rangeTrapElement = modal;
          modalTrapHandler = (event: KeyboardEvent) => handleFocusTrap(event, modal);
          modal.addEventListener('keydown', modalTrapHandler);
        }
      }, 0);
    } else if (previouslyFocusedElement) {
      // The button may have been removed while the dialog was open, and focus the user moved to
      // another control stays there; the dialog is already gone from the page here
      if (previouslyFocusedElement.isConnected && canReturnFocus(undefined)) {
        previouslyFocusedElement.focus();
      }
      previouslyFocusedElement = null;
    }

    return () => {
      clearTimeout(focusTimer);
      if (rangeTrapElement && modalTrapHandler) {
        rangeTrapElement.removeEventListener('keydown', modalTrapHandler);
        rangeTrapElement = null;
        modalTrapHandler = null;
      }
    };
  });

  let debounceTimer: ReturnType<typeof setTimeout> | undefined;
  let loadingDelayTimer: ReturnType<typeof setTimeout> | undefined;
  let rangeFilterAbortController: AbortController | null = null;

  function debouncedTestRangeFilter() {
    // A new count is on its way: until it settles, a missing count reads as loading, not failed
    rangeFilterState.countSettled = false;
    rangeFilterAbortController?.abort();
    rangeFilterAbortController = null;
    clearTimeout(debounceTimer);
    debounceTimer = setTimeout(() => {
      testCurrentRangeFilter();
    }, 150);
  }

  async function loadRangeFilterCount() {
    rangeFilterState.countSettled = false;
    try {
      interface CountResponse {
        count: number;
      }
      const data = await api.get<CountResponse>('/api/v2/range/species/count');
      rangeFilterState.speciesCount = data.count;
    } catch (err) {
      logger.error('Failed to load range filter count:', err);
      rangeFilterState.error = t('settings.main.errors.rangeFilterCountFailed');
    }
    rangeFilterState.countSettled = true;
  }

  async function testCurrentRangeFilter() {
    if (rangeFilterState.testing || !birdnet?.locationConfigured) return;

    clearTimeout(loadingDelayTimer);

    loadingDelayTimer = setTimeout(() => {
      rangeFilterState.testing = true;
    }, 100);

    rangeFilterState.error = null;
    rangeFilterAbortController = new AbortController();

    try {
      const data = await api.post<{ count: number; species?: RangeFilterSpecies[] }>(
        '/api/v2/range/species/test',
        {
          latitude: birdnet?.latitude,
          longitude: birdnet?.longitude,
          threshold: birdnet?.rangeFilter?.threshold,
        },
        { signal: rangeFilterAbortController.signal }
      );

      rangeFilterState.speciesCount = data.count;
      rangeFilterState.countSettled = true;

      if (rangeFilterState.showModal) {
        rangeFilterState.species = data.species || [];
      }
    } catch (err) {
      if (err instanceof Error && err.name === 'AbortError') return;
      logger.error('Failed to test range filter:', err);
      rangeFilterState.error = t('settings.main.errors.rangeFilterTestFailed');
      rangeFilterState.speciesCount = null;
      rangeFilterState.countSettled = true;
    } finally {
      clearTimeout(loadingDelayTimer);
      rangeFilterState.testing = false;
      rangeFilterAbortController = null;
    }
  }

  // Why the View Species button is blocked, or undefined when it works. The reason is shown next
  // to the button and the button points at it.
  let viewSpeciesBlockedReason = $derived.by(() => {
    // The location reads as unset until the settings arrive
    if (store.isLoading) return t('settings.loading');
    if (!birdnet?.locationConfigured) {
      return t('settings.species.activeSpecies.locationNotConfigured.title');
    }
    if (rangeFilterState.loading)
      return t('settings.main.sections.rangeFilter.modal.loadingSpecies');
    if (rangeFilterState.testing)
      return t('settings.main.sections.rangeFilter.speciesCount.loading');
    if (rangeFilterState.speciesCount === null) {
      // Loading only while the first count is pending; after that a missing count is a failure
      return rangeFilterState.countSettled
        ? t('settings.main.errors.rangeFilterCountFailed')
        : t('settings.main.sections.rangeFilter.speciesCount.loading');
    }
    if (rangeFilterState.speciesCount === 0) {
      return t('settings.main.sections.rangeFilter.modal.noSpeciesFound');
    }
    return undefined;
  });
  let viewSpeciesBlocked = $derived(viewSpeciesBlockedReason !== undefined);

  async function loadRangeFilterSpecies() {
    if (rangeFilterState.loading || !birdnet?.locationConfigured) return;

    rangeFilterState.loading = true;
    rangeFilterState.error = null;

    try {
      const data = await settingsActions.loadRangeFilterSpecies();
      rangeFilterState.species = data.species;
      rangeFilterState.speciesCount = data.count;
    } catch (err) {
      logger.error('Failed to load species list:', err);
      rangeFilterState.error = t('settings.main.errors.rangeFilterLoadFailed');
    } finally {
      rangeFilterState.loading = false;
    }
  }

  // Narrow derived values so the effect only fires when coordinates or threshold change
  const rangeFilterLat = $derived($birdnetSettings?.latitude);
  const rangeFilterLng = $derived($birdnetSettings?.longitude);
  const rangeFilterThreshold = $derived($birdnetSettings?.rangeFilter?.threshold);
  const rangeFilterConfigured = $derived($birdnetSettings?.locationConfigured);

  $effect(() => {
    const _lat = rangeFilterLat;
    const _lng = rangeFilterLng;
    const _threshold = rangeFilterThreshold;
    const configured = rangeFilterConfigured;

    if (configured && _lat != null && _lng != null && _threshold != null) {
      debouncedTestRangeFilter();
    }

    return () => {
      clearTimeout(debounceTimer);
      clearTimeout(loadingDelayTimer);
      rangeFilterAbortController?.abort();
    };
  });

  async function downloadSpeciesCSV() {
    if (rangeFilterState.downloading || !birdnet?.locationConfigured) return;

    try {
      rangeFilterState.downloading = true;

      const params = new URLSearchParams({
        latitude: (birdnet?.latitude ?? 0).toString(),
        longitude: (birdnet?.longitude ?? 0).toString(),
        threshold: (birdnet?.rangeFilter?.threshold ?? 0.01).toString(),
      });

      const response = await fetch(buildAppUrl(`/api/v2/range/species/csv?${params}`), {
        headers: {
          'X-CSRF-Token': getCsrfToken() || '',
          Accept: 'text/csv',
        },
      });

      if (!response.ok) {
        let msg = t('settings.errors.csvDownloadFailed');
        if (response.headers.get('Content-Type')?.includes('application/json')) {
          try {
            const data: unknown = await response.clone().json();
            if (
              data &&
              typeof data === 'object' &&
              'message' in data &&
              typeof (data as Record<string, unknown>).message === 'string'
            ) {
              msg = (data as Record<string, unknown>).message as string;
            }
          } catch {
            // ignore parsing errors
          }
        }
        throw new Error(msg);
      }

      const cd =
        response.headers.get('Content-Disposition') ||
        response.headers.get('content-disposition') ||
        '';
      let filename = 'birdnet_species.csv';
      const fnStar = cd.match(/filename\*\s*=\s*([^']*)''([^;]+)/i);
      if (fnStar && fnStar[2]) {
        try {
          filename = decodeURIComponent(fnStar[2]);
        } catch {
          /* keep default */
        }
      } else {
        const fn = cd.match(/filename\s*=\s*"([^"]+)"/i) || cd.match(/filename\s*=\s*([^;]+)/i);
        if (fn && fn[1]) filename = fn[1].trim();
      }

      const blob = await response.blob();
      downloadBlob(blob, filename);

      toastActions.success(t('settings.main.sections.rangeFilter.csvDownloaded'));
    } catch (err) {
      logger.error('Failed to download species CSV:', err);
      toastActions.error(t('settings.main.sections.rangeFilter.csvDownloadFailed'));
    } finally {
      rangeFilterState.downloading = false;
    }
  }

  // ── Update handlers ───────────────────────────────────────────────────
  // The runtime takes a whole number of threads, so a fractional entry becomes one.
  function updateThreads(value: number) {
    const snapped = snapToStep(value, THREADS_BOUNDS);
    updateBirdnetSetting('threads', snapped);
    return snapped;
  }

  function updateBirdnetSetting(key: string, value: string | number) {
    settingsActions.updateSection('birdnet', { [key]: value });
  }

  // The config stores an empty backend or device for auto. Picking the saved choice again writes
  // the saved raw value back, so the form compares equal to the saved settings and the save bar
  // does not stay active, as updateBsgBatStep does for the step.
  function updateInferenceChoice(key: 'backend' | 'openVinoDevice', value: string) {
    const saved = store.originalData.birdnet?.[key];
    settingsActions.updateSection('birdnet', {
      [key]: value === (saved || INFERENCE_AUTO) ? saved : value,
    });
  }

  function updateDynamicThreshold(key: string, value: number | boolean) {
    settingsActions.updateSection('realtime', {
      dynamicThreshold: { ...dynamicThreshold, [key]: value },
    });
  }

  /** Merges patch into the rarity filter settings and writes the complete object back. */
  function updateRarityFilter(patch: Partial<RarityFilterSettings>) {
    settingsActions.updateSection('realtime', {
      rarityFilter: { ...rarityFilter, ...patch },
    });
  }

  function updateRangeThreshold(value: number) {
    if (!Number.isFinite(value)) return;
    const snapped = snapToStep(value, RANGE_THRESHOLD_BOUNDS);
    settingsActions.updateSection('birdnet', {
      rangeFilter: { ...birdnet?.rangeFilter, threshold: snapped },
    });
    return snapped;
  }

  function updateDynamicValue(key: string, bounds: ThresholdBounds, value: number) {
    if (!Number.isFinite(value)) return;
    const snapped = snapToStep(value, bounds);
    updateDynamicThreshold(key, snapped);
    return snapped;
  }

  // The field clamps to the range; a fractional entry becomes a whole frame. A step equal to the
  // saved effective one restores the saved raw value (0 or none for the default), so the form
  // compares equal to the saved settings again and the save bar does not stay active. It returns
  // the whole frame count kept, so the field shows it when the prop does not change.
  function updateBsgBatStep(value: number) {
    const frames = Math.round(value);
    const stepFrames =
      frames === savedBsgBatStepFrames ? store.originalData.bsgbat?.stepFrames : frames;
    settingsActions.updateSection('bsgbat', { stepFrames });
    return frames;
  }

  function updateBatNighttimeOnly(value: boolean) {
    settingsActions.updateSection('bat', { nighttimeOnly: value });
  }

  function updateBatUltrasonicFilter(value: boolean) {
    settingsActions.updateSection('bat', {
      ultrasonicFilter: { ...bat.ultrasonicFilter, enabled: value },
    });
  }

  function updateBatDiscardUnlikely(value: boolean) {
    settingsActions.updateSection('bat', {
      ultrasonicFilter: {
        ...bat.ultrasonicFilter,
        enabled: bat.ultrasonicFilter?.enabled ?? true,
        discardUnlikely: value,
      },
    });
  }

  function updateBatFalsePositiveFilterLevel(newLevel: number) {
    settingsActions.updateSection('bat', {
      falsePositiveFilter: { level: newLevel },
    });
  }

  // ── FP filter level definitions for the shared component ─────────────
  const BADGE_OFF = 'bg-black/5 dark:bg-white/5 text-[var(--color-base-content)]';
  const BADGE_SUCCESS = 'bg-[var(--color-success)] text-[var(--color-success-content)]';
  const BADGE_INFO = 'bg-[var(--color-info)] text-[var(--color-info-content)]';
  const BADGE_WARNING = 'bg-[var(--color-warning)] text-[var(--color-warning-content)]';
  const BADGE_ERROR = 'bg-[var(--color-error)] text-[var(--color-error-content)]';

  const BIRD_FP_LEVELS: FilterLevel[] = [
    {
      value: 0,
      nameKey: 'settings.main.sections.falsePositiveFilter.levelNames.off',
      badgeClass: BADGE_OFF,
    },
    {
      value: 1,
      nameKey: 'settings.main.sections.falsePositiveFilter.levelNames.lenient',
      badgeClass: BADGE_SUCCESS,
    },
    {
      value: 2,
      nameKey: 'settings.main.sections.falsePositiveFilter.levelNames.moderate',
      badgeClass: BADGE_INFO,
    },
    {
      value: 3,
      nameKey: 'settings.main.sections.falsePositiveFilter.levelNames.balanced',
      badgeClass: BADGE_WARNING,
    },
    {
      value: 4,
      nameKey: 'settings.main.sections.falsePositiveFilter.levelNames.strict',
      badgeClass: BADGE_ERROR,
    },
    {
      value: 5,
      nameKey: 'settings.main.sections.falsePositiveFilter.levelNames.maximum',
      badgeClass: BADGE_ERROR,
    },
  ];

  // Bat has only 3 meaningful levels: Off=bypass (1 det), Moderate and Strict. How many
  // confirmations they need depends on the model's step (BattyBirdNET 1.5 s, BSG-BAT its
  // configured step). Lenient is functionally identical to Off for BattyBirdNET, so it's excluded.
  const BAT_FP_LEVELS: FilterLevel[] = [
    {
      value: 0,
      nameKey: 'settings.main.sections.falsePositiveFilter.levelNames.off',
      badgeClass: BADGE_OFF,
    },
    {
      value: 2,
      nameKey: 'settings.main.sections.falsePositiveFilter.levelNames.moderate',
      badgeClass: BADGE_INFO,
    },
    {
      value: 4,
      nameKey: 'settings.main.sections.falsePositiveFilter.levelNames.strict',
      badgeClass: BADGE_ERROR,
    },
  ];

  // Bat FP filter calculation helpers: the same confirmation formula as the backend, applied to
  // the step each bat model runs at. BattyBirdNET has a fixed 1.5 s step; BSG-BAT uses the step in
  // the form, so an unsaved step shows its count before saving.
  function battyBirdNetMinDetections(level: number): number {
    return minDetectionsForStep(BATTYBIRDNET_STEP_SECONDS, level);
  }

  function bsgBatMinDetections(level: number): number {
    return minDetectionsForStep(bsgBatStepSeconds(bsgBatStepFrames), level);
  }

  /** Translation key of a filter level's name (the bird level list holds every level). */
  function fpLevelNameKey(level: number): string {
    return BIRD_FP_LEVELS.find(l => l.value === level)?.nameKey ?? '';
  }

  const bsgBatStepSecondsText = $derived(
    formatNumber(bsgBatStepSeconds(bsgBatStepFrames), BSG_BAT_STEP_SECONDS_DECIMALS)
  );

  const BAT_FP_DESCRIPTION_KEYS: Record<number, string> = {
    0: 'analysis.detection.batFalsePositiveFilter.levels.off',
    2: 'analysis.detection.batFalsePositiveFilter.levels.moderate',
    4: 'analysis.detection.batFalsePositiveFilter.levels.strict',
  };

  function getBatFalsePositiveFilterDescription(level: number): string {
    // eslint-disable-next-line security/detect-object-injection
    const descKey = BAT_FP_DESCRIPTION_KEYS[level];
    if (!descKey) return '';

    const baseDescription = t(descKey);
    if (level === 0) return baseDescription;

    if (hasBattyBirdNetModel && hasBsgBatModel) {
      return t('analysis.detection.batFalsePositiveFilter.detectionCountByModel', {
        batty: battyBirdNetMinDetections(level).toString(),
        bsgBat: bsgBatMinDetections(level).toString(),
        description: baseDescription,
      });
    }
    const minDet = hasBsgBatModel ? bsgBatMinDetections(level) : battyBirdNetMinDetections(level);
    return t('analysis.detection.batFalsePositiveFilter.detectionCount', {
      count: minDet.toString(),
      description: baseDescription,
    });
  }

  // Rounds a value to a field's step and bounds, so the field, the slider and the saved value
  // agree (a value off the step would also mark the field invalid).
  function snapToStep(value: number, { min, max, step }: ThresholdBounds): number {
    const decimals = Math.max(0, Math.ceil(-Math.log10(step)));
    const snapped = Math.min(max, Math.max(min, Math.round(value / step) * step));
    return Number(snapped.toFixed(decimals));
  }

  function updateSharedThreshold(value: number) {
    if (!Number.isFinite(value)) return;
    const snapped = snapToStep(value, SHARED_BOUNDS);
    settingsActions.updateSection('birdnet', { threshold: snapped });
    return snapped;
  }

  function updateRowThreshold(row: ThresholdRow, value: number) {
    const { section } = row.descriptor;
    if (!section || !Number.isFinite(value)) return;
    const snapped = snapToStep(value, row.descriptor);
    settingsActions.updateSection(section, { threshold: snapped });
    return snapped;
  }

  // Switching a row to a custom threshold keeps its saved value when that value is inside the
  // row's bounds; otherwise (for example a saved 0) it starts from the shared threshold it
  // showed. Switching it off again restores the value it replaced, while the seeded value is
  // untouched and still unsaved, so the round trip leaves the section as it was.
  const seededThresholds = new Map<
    ClassifierThresholdSection,
    { seeded: number; previous: number | undefined }
  >();

  function updateRowCustom(row: ThresholdRow, custom: boolean) {
    const { section, min, max } = row.descriptor;
    if (!section) return;
    const own = classifierValues(section).threshold;
    if (!custom) {
      const seed = seededThresholds.get(section);
      seededThresholds.delete(section);
      // A saved seeded value (the section's saved threshold equals it) is the user's own now.
      const restorable =
        seed !== undefined &&
        own === seed.seeded &&
        savedClassifierThreshold(section) === seed.previous;
      settingsActions.updateSection(
        section,
        restorable
          ? { overrideThreshold: false, threshold: seed.previous }
          : { overrideThreshold: false }
      );
      return;
    }
    if (own !== undefined && own >= min && own <= max) {
      settingsActions.updateSection(section, { overrideThreshold: true });
      return;
    }
    const seeded = snapToStep(sharedThreshold, row.descriptor);
    seededThresholds.set(section, { seeded, previous: own });
    settingsActions.updateSection(section, { overrideThreshold: true, threshold: seeded });
  }

  // The single value of a one-choice select, whichever shape its callback reports.
  function firstValue(value: string | string[]): string {
    return Array.isArray(value) ? (value[0] ?? '') : value;
  }

  // The threshold a classifier section had when settings were last loaded or saved.
  function savedClassifierThreshold(section: ClassifierThresholdSection): number | undefined {
    return store.originalData[section]?.threshold;
  }

  // The settings values behind a classifier's own threshold section.
  function classifierValues(section: ClassifierThresholdSection): ThresholdSectionValues {
    switch (section) {
      case 'perch':
        return perch;
      case 'birdnetv3':
        return birdnetV3;
      case 'birdnetplus':
        return birdnetPlus;
      case 'bat':
        return bat;
      case 'bsgbat':
        return bsgBat;
    }
  }

  function rowUsesShared(row: ThresholdRow): boolean {
    const { section } = row.descriptor;
    return usesSharedThreshold(row.descriptor, section ? classifierValues(section) : undefined);
  }

  // The value a row shows: the threshold that applies to it.
  function rowThresholdValue(row: ThresholdRow): number {
    const { section } = row.descriptor;
    if (!section || rowUsesShared(row)) return sharedThreshold;
    return classifierValues(section).threshold ?? sharedThreshold;
  }

  // One slider plus number field (or a number field alone) in the control column of a
  // setting row. The thresholds and the dynamic threshold cards both use it, so their rows
  // look and behave the same.
  interface ValueControl {
    label: string;
    value: number;
    bounds: ThresholdBounds;
    disabled: boolean;
    describedBy?: string;
    /** False for a value without a meaningful range to slide over (a number of hours). */
    slider?: boolean;
    /** Field-level error shown under the number field. */
    error?: string;
    /** Called with the typed or slid value; returns the value it kept, which the field shows. */
    onChange: (_value: number) => void | number;
    /** Id of the message the page renders below the control row when `error` is set. */
    errorId?: string;
  }

  // The ids a control's inputs describe themselves with: its help text and, while it has one, its
  // error message.
  function describedByOf(c: ValueControl): string | undefined {
    return [c.describedBy, c.error ? c.errorId : undefined].filter(Boolean).join(' ') || undefined;
  }

  // ── Gallery tab definitions ───────────────────────────────────────────
  const galleryTabs: TabDefinition[] = $derived([
    {
      id: 'installed',
      label: t('analysis.gallery.tabs.installed'),
      icon: Package,
      content: installedTabContent,
    },
    {
      id: 'available',
      label: t('analysis.gallery.tabs.available'),
      icon: Download,
      content: availableTabContent,
    },
  ]);

  // ── Page-level tab definitions ────────────────────────────────────────
  const pageTabs: TabDefinition[] = $derived([
    {
      id: 'detection',
      label: t('analysis.tabs.detection'),
      icon: Gauge,
      content: detectionTabContent,
      hasChanges: detectionTabHasChanges,
    },
    {
      id: 'filters',
      label: t('analysis.tabs.filters'),
      icon: Filter,
      content: filtersTabContent,
      hasChanges: filtersTabHasChanges,
    },
    ...(hasBatModel
      ? [
          {
            id: 'bats',
            label: t('analysis.tabs.bats'),
            icon: Moon,
            content: batsTabContent,
            hasChanges: batsTabHasChanges,
          },
        ]
      : []),
    {
      id: 'inference',
      label: t('analysis.tabs.inference'),
      icon: Cpu,
      content: inferenceTabContent,
      hasChanges: inferenceTabHasChanges,
    },
    {
      id: 'models',
      label: t('analysis.tabs.models'),
      icon: Package,
      content: modelsTabContent,
      hasChanges: modelsTabHasChanges,
    },
  ]);

  // ── SSE cleanup handle ────────────────────────────────────────────────
  let progressCleanup: (() => void) | null = null;
  // Set on unmount, so a settings refresh that resolves later opens no wizard
  let unmounted = false;

  onMount(() => {
    loadCatalog();
    loadModelRegions();
    loadBirdnetLocales();
    loadRangeFilterCount();
    loadRangeFilterStatus();
    return () => {
      unmounted = true;
      if (progressCleanup) progressCleanup();
      clearTimeout(completionTimer);
    };
  });

  // ── Gallery functions ─────────────────────────────────────────────────
  async function loadCatalog() {
    const seq = ++catalogRequestSeq;
    loading = true;
    catalogError = null;
    try {
      const response = await fetchCatalog();
      // Bail if a newer loadCatalog started while this one awaited, so a slow
      // response cannot overwrite the newer region's catalog.
      if (seq !== catalogRequestSeq) return;
      catalog = response.catalog;
    } catch (e) {
      if (seq !== catalogRequestSeq) return;
      catalogError =
        e instanceof Error ? e.message : t('analysis.gallery.errors.catalogLoadFailed');
    } finally {
      // Only the newest request owns the loading flag, so a superseded response
      // does not clear the spinner out from under the one still running.
      if (seq === catalogRequestSeq) loading = false;
    }
  }

  // Load the model regions for name resolution and region-aware picker scoping.
  // Best-effort: on failure the picker degrades to raw slugs with no region
  // scoping, which is strictly better than blocking the gallery.
  async function loadModelRegions() {
    try {
      regionsData = await fetchModelRegions();
    } catch (e) {
      logger.error('Failed to load model regions:', e);
    }
  }

  // `variantId` preselects a variant (the Update action preselects the successor build); without
  // it the dialog starts from the smart default.
  function openLicenseDialog(entry: CatalogEntry, variantId: string | null = null) {
    licenseModel = entry;
    chosenVariantId = variantId;
    licenseViewedSha = null;
    licenseDialogRef?.showModal();
  }

  function closeLicenseDialog() {
    licenseDialogRef?.close();
    licenseModel = null;
  }

  function handleInstall() {
    if (!licenseModel) return;
    // Never install a variant the recommender flagged incompatible with this host
    // (the button is only aria-disabled so it stays focusable, which makes this
    // guard what actually blocks the click and keyboard activation).
    if (installBlocked) return;
    // Do not start an install while any gallery action is in flight; they share
    // the single downloadProgress state and SSE subscription.
    if (galleryActionInFlight) return;
    const modelId = licenseModel.id;
    const modelName = licenseModel.name;
    // Only send a variantId when the entry actually offers variants; a flat entry
    // installs its single build with no variant.
    const variantId = licenseModel.variants?.length ? selectedVariantId : undefined;
    // Only a fresh install offers the next steps; a variant swap keeps the model's
    // place on the audio sources
    const nextSteps = licenseModel.installed ? undefined : nextStepsContext(licenseModel);
    // Ask for any outstanding agreement before the first request, so a fresh install
    // never needs the server's refusal to find out.
    const documents = licenseDocuments.outstanding;
    closeLicenseDialog();
    if (documents.length > 0) {
      agreementRequest = {
        modelId,
        modelName,
        documents,
        resume: accepted => startInstall(modelId, modelName, variantId, { nextSteps, accepted }),
      };
      return;
    }
    startInstall(modelId, modelName, variantId, { nextSteps });
  }

  // True when the server refused a start because a document of the entry still
  // needs an agreement. Classified by error_key, like isOperationInProgress.
  function isAgreementRequired(e: unknown): e is ApiError {
    return e instanceof ApiError && e.errorKey === MODEL_AGREEMENT_REQUIRED_KEY;
  }

  // Handle a start the server refused for an outstanding agreement: open the
  // agreement dialog with the documents the server named; agreeing repeats the start
  // through resume. Returns false for any other error, for a refusal that named
  // nothing the user can agree to, and for one that names only documents this start
  // already sent, so the caller shows its reason instead of asking again in a loop.
  function handleAgreementRefusal(
    e: unknown,
    modelId: string,
    modelName: string,
    accepted: string[],
    resume: (_accepted: string[]) => void
  ): boolean {
    if (!isAgreementRequired(e)) return false;
    const documents = refusalDocuments(e.errorParams);
    if (documents.length === 0) return false;
    if (documents.every(doc => accepted.includes(doc.sha256))) return false;
    agreementRequest = { modelId, modelName, documents, resume };
    return true;
  }

  // The documents agreed to before a start was refused again, joined with those
  // agreed to after the refusal, so the repeated start carries every agreement.
  function withAgreed(earlier: string[], again: string[]): string[] {
    return [...new Set([...earlier, ...again])];
  }

  // The agreements a Retry of a failed start sends again. A 400 is how the server
  // rejects an accepted list it does not recognize (a catalog older than the server),
  // so after one the Retry sends none and asks for the current documents instead.
  function retryableAgreements(e: unknown, accepted: string[]): string[] {
    return e instanceof ApiError && e.status === HTTP_STATUS_BAD_REQUEST ? [] : accepted;
  }

  // Mark the documents the server accepted as agreed in the catalog, so the license
  // dialog does not ask again before the next catalog load reports them.
  function noteAgreed(modelId: string, accepted: string[]) {
    if (accepted.length === 0) return;
    for (const doc of catalog.find(e => e.id === modelId)?.documents ?? []) {
      if (doc.sha256 && accepted.includes(doc.sha256)) doc.agreed = true;
    }
  }

  function handleAgreementAccept(accepted: string[]) {
    const request = agreementRequest;
    agreementRequest = null;
    request?.resume(accepted);
  }

  // Cancelling is the user's choice, not a failure, so no error banner shows. A
  // cancelled optimize swap still settles as failed so the apply-all queue moves on.
  function handleAgreementCancel() {
    const request = agreementRequest;
    agreementRequest = null;
    if (request && optimizeApplyingId === request.modelId) {
      settleOptimizeApply(request.modelId, true);
    }
  }

  // Rebase the settings store on the server after a gallery action changed model
  // config outside the form. Call it before the completion timer, which unmount
  // cancels. A failure is only logged; the next save rebases again. The returned
  // promise never rejects: it resolves to whether the store now holds the server
  // values (a refresh before the first settings load returns without loading).
  function refreshSettingsAfterGalleryChange(): Promise<boolean> {
    return settingsActions.refreshKeepingEdits().then(
      () => store.dataLoaded,
      (e: unknown) => {
        logger.error('Failed to refresh settings after a model gallery change:', e);
        return false;
      }
    );
  }

  function nextStepsContext(entry: CatalogEntry): InstalledModelContext {
    return {
      catalogId: entry.id,
      name: entry.name,
      category: entry.category,
      registryId: entry.registryId,
    };
  }

  // After a fresh install: the recommended next steps when one applies, else a
  // success toast. The steps save whole source lists built from the settings
  // store, so this runs once the settings refresh has finished, and only a
  // refresh that succeeded opens them.
  function offerNextSteps(model: InstalledModelContext, settingsFresh: boolean) {
    if (unmounted) return;
    // Without fresh settings, or with a model list that does not include the new
    // model yet (its refresh failed or was already running), the steps cannot run,
    // so the user is pointed to the audio settings, where a model is turned on for
    // a source
    const listed =
      !model.registryId || getAvailableModels().some(m => m.registryId === model.registryId);
    if (!settingsFresh || !listed) {
      toastActions.info(t('analysis.gallery.installedEnableOnSources', { name: model.name }));
      return;
    }
    if (wizardState.isActive || !wizardState.launch('model-next-steps', { model })) {
      toastActions.success(t('analysis.gallery.installSuccess', { name: model.name }));
    }
  }

  // What a start carries besides the model and variant (see startInstall).
  interface StartInstallOptions {
    nextSteps?: InstalledModelContext;
    accepted?: string[];
  }

  // The install body, extracted so a failed install's Retry can re-run it without
  // reopening the license dialog. `options.nextSteps` is set for a fresh install,
  // whose completion then offers the next steps; `options.accepted` lists the
  // documents the user agreed to for this start. A refusal for an outstanding
  // agreement opens the agreement dialog, which repeats this start with them.
  async function startInstall(
    modelId: string,
    modelName: string,
    variantId: string | undefined,
    { nextSteps, accepted = [] }: StartInstallOptions = {}
  ) {
    // Defensive boundary: callers already gate on galleryActionInFlight, but keep
    // the invariant here so a future caller cannot start an overlapping action.
    if (galleryActionInFlight) return;
    installError = null;
    installingId = modelId;
    cancellingId = null;
    downloadProgress = null;
    // A failed install keeps its next steps, so Retry still offers them. A request the
    // server refused also keeps its agreements for Retry; once the server accepted
    // the request it has recorded them, so a later download failure keeps none.
    const installFailed = (
      message: string,
      blocked = false,
      agreed: string[] = []
    ): GalleryActionError => ({
      ...reportActionError(modelId, modelName, 'install', message, variantId, blocked),
      nextSteps,
      accepted: agreed,
    });

    try {
      if (accepted.length > 0) await installModel(modelId, variantId, accepted);
      else await installModel(modelId, variantId);
      noteAgreed(modelId, accepted);

      if (progressCleanup) progressCleanup();
      progressCleanup = subscribeInstallProgress(
        modelId,
        (progress: DownloadProgress) => {
          downloadProgress = progress;
        },
        () => {
          downloadProgress = {
            catalogId: modelId,
            status: 'complete',
            downloadedBytes: 0,
            totalBytes: 0,
            currentFile: 0,
            totalFiles: 0,
          };
          progressCleanup = null;
          cancellingId = null;
          const settingsRefreshed = refreshSettingsAfterGalleryChange();
          clearTimeout(completionTimer);
          completionTimer = setTimeout(() => {
            if (installingId === modelId) {
              installingId = null;
              downloadProgress = null;
            }
            const modelsRefreshed = refreshModels();
            loadCatalog();
            // After both refreshes, so the steps read the current sources and list the new model
            if (nextSteps) {
              void Promise.all([settingsRefreshed, modelsRefreshed]).then(([fresh]) =>
                offerNextSteps(nextSteps, fresh)
              );
            }
          }, 2000);
        },
        (err: string) => {
          installError = installFailed(err);
          installingId = null;
          cancellingId = null;
          downloadProgress = null;
          progressCleanup = null;
        },
        () => handleInstallCancelled(modelId, modelName)
      );
    } catch (e) {
      // Cleared before the agreement dialog opens, in the same synchronous step: the
      // optimize completion effect then sees the swap is waiting for an agreement.
      installingId = null;
      if (
        handleAgreementRefusal(e, modelId, modelName, accepted, again =>
          startInstall(modelId, modelName, variantId, {
            nextSteps,
            accepted: withAgreed(accepted, again),
          })
        )
      ) {
        return;
      }
      const message = e instanceof Error ? e.message : t('analysis.gallery.errors.installFailed');
      installError = installFailed(
        message,
        isOperationInProgress(e) || isAgreementRequired(e),
        retryableAgreements(e, accepted)
      );
    }
  }

  // Ask the server to cancel the running install or update. A refusal (the download can
  // no longer be cancelled, or the request failed) clears the "Cancelling..." state and
  // leaves the operation running: the progress stream reports how it ends. A refusal that
  // arrives late, once that state belongs to nothing or to another model, does nothing.
  async function handleCancelInstall(entry: CatalogEntry) {
    if (installingId !== entry.id || cancellingId !== null) return;
    cancellingId = entry.id;
    const request = ++cancelRequestCount;
    try {
      await cancelInstall(entry.id);
    } catch (e) {
      // A rejection of an earlier request owns no state any more, whether its install
      // ended or the same or another model was cancelled since: leave it alone.
      if (unmounted || request !== cancelRequestCount || cancellingId !== entry.id) return;
      cancellingId = null;
      const showMessage =
        e instanceof Error &&
        !(e instanceof ApiError && e.errorKey === MODEL_CANCEL_UNAVAILABLE_KEY);
      toastActions.warning(
        showMessage
          ? e.message
          : t('analysis.gallery.errors.cancelUnavailable', { name: entry.name })
      );
    }
  }

  // The install ended because the user cancelled it: no error banner. The old variant of
  // an update keeps running, so the card just returns to its previous state. Cancelling
  // an optimize swap stops the whole apply-all queue and settles the item neither
  // applied nor failed; the queue and the applying id are cleared before installingId,
  // since the completion effect would otherwise mark the cancelled swap applied.
  function handleInstallCancelled(modelId: string, modelName: string) {
    if (optimizeApplyingId === modelId) {
      applyAllQueue = [];
      optimizeApplyingId = null;
    }
    installingId = null;
    downloadProgress = null;
    cancellingId = null;
    progressCleanup = null;
    toastActions.info(t('analysis.gallery.cancelled', { name: modelName }));
  }

  // True when the server refused an install or reinstall because another model
  // operation holds its single operation slot. Classified by error_key, not status:
  // install also answers 409 without a key (ONNX unavailable, incompatible hardware).
  function isOperationInProgress(e: unknown): boolean {
    return e instanceof ApiError && e.errorKey === MODEL_OPERATION_IN_PROGRESS_KEY;
  }

  // Build a GalleryActionError, classifying whether a mirror endpoint could help.
  function reportActionError(
    modelId: string,
    modelName: string,
    kind: GalleryActionKind,
    message: string,
    variantId?: string,
    blocked = false
  ): GalleryActionError {
    return {
      modelId,
      modelName,
      kind,
      message,
      variantId,
      // A remove failure never involves a download, so it is never network-shaped;
      // enforce that structurally rather than trusting the delete error's text not
      // to contain a download-error substring.
      network: kind !== 'remove' && isNetworkDownloadError(message),
      blocked,
    };
  }

  function openRemoveDialog(entry: CatalogEntry) {
    removeConfirmModel = entry;
    removeDialogRef?.showModal();
  }

  function closeRemoveDialog() {
    removeDialogRef?.close();
    removeConfirmModel = null;
  }

  async function handleUninstall() {
    if (!removeConfirmModel) return;
    // Do not start a remove while any gallery action is in flight.
    if (galleryActionInFlight) return;
    const modelId = removeConfirmModel.id;
    const modelName = removeConfirmModel.name;
    closeRemoveDialog();
    installError = null;
    deletingId = modelId;

    try {
      await uninstallModel(modelId);
      refreshSettingsAfterGalleryChange();
      void refreshModels();
      await loadCatalog();
      toastActions.success(t('analysis.gallery.removeSuccess', { name: modelName }));
    } catch (e) {
      const message = e instanceof Error ? e.message : t('analysis.gallery.errors.removeFailed');
      // A 409 means installed models still depend on this one, or another model
      // operation is running. Both carry a translated reason, so the banner shows it
      // instead of the retry hint.
      const blocked = e instanceof ApiError && e.status === HTTP_STATUS_CONFLICT;
      // A remove failure never involves a download, so it is never network-shaped.
      installError = reportActionError(modelId, modelName, 'remove', message, undefined, blocked);
    } finally {
      deletingId = null;
    }
  }

  function handleReinstall(entry: CatalogEntry) {
    if (galleryActionInFlight) return;
    startReinstall(entry.id, entry.name);
  }

  // A card's action button was used. Install, the Optimize swap and Update all go through the
  // license dialog, which picks the variant; Update preselects the successor of the installed
  // build.
  function handleCardAction(action: ModelCardAction, entry: CatalogEntry) {
    switch (action) {
      case 'install':
        openLicenseDialog(entry);
        break;
      case 'update':
        openLicenseDialog(entry, entry.update?.variantId ?? null);
        break;
      case 'reinstall':
        handleReinstall(entry);
        break;
      case 'remove':
        openRemoveDialog(entry);
        break;
    }
  }

  // The reinstall body, extracted so a failed reinstall's Retry can re-run it.
  // `accepted` works as in startInstall.
  async function startReinstall(modelId: string, modelName: string, accepted: string[] = []) {
    // Defensive boundary: callers already gate on galleryActionInFlight.
    if (galleryActionInFlight) return;
    installError = null;
    reinstallingId = modelId;
    downloadProgress = null;

    try {
      if (accepted.length > 0) await reinstallModel(modelId, accepted);
      else await reinstallModel(modelId);
      noteAgreed(modelId, accepted);

      if (progressCleanup) progressCleanup();
      progressCleanup = subscribeInstallProgress(
        modelId,
        (progress: DownloadProgress) => {
          downloadProgress = progress;
        },
        () => {
          downloadProgress = {
            catalogId: modelId,
            status: 'complete',
            downloadedBytes: 0,
            totalBytes: 0,
            currentFile: 0,
            totalFiles: 0,
          };
          progressCleanup = null;
          refreshSettingsAfterGalleryChange();
          clearTimeout(completionTimer);
          completionTimer = setTimeout(() => {
            if (reinstallingId === modelId) {
              reinstallingId = null;
              downloadProgress = null;
            }
            void refreshModels();
            loadCatalog();
          }, 2000);
        },
        (err: string) => {
          installError = reportActionError(modelId, modelName, 'reinstall', err);
          reinstallingId = null;
          downloadProgress = null;
          progressCleanup = null;
        },
        // A reinstall is not cancellable; this ends one that was sent the retained
        // cancelled state of an earlier install of the same model.
        () => {
          reinstallingId = null;
          downloadProgress = null;
          progressCleanup = null;
        }
      );
    } catch (e) {
      reinstallingId = null;
      if (
        handleAgreementRefusal(e, modelId, modelName, accepted, again =>
          startReinstall(modelId, modelName, withAgreed(accepted, again))
        )
      ) {
        return;
      }
      const message = e instanceof Error ? e.message : t('analysis.gallery.errors.installFailed');
      installError = {
        ...reportActionError(
          modelId,
          modelName,
          'reinstall',
          message,
          undefined,
          isOperationInProgress(e) || isAgreementRequired(e)
        ),
        accepted: retryableAgreements(e, accepted),
      };
    }
  }

  // Re-run whichever action failed; the stored error object carries what is needed.
  // A remove failure offers no retry (the card's Remove button is right there).
  function retryFailedAction() {
    if (!installError) return;
    // Defensive in-flight guard, mirroring handleReinstall: installError is only set
    // when nothing is in flight (each start clears it, every failure resets its id),
    // so this is currently unreachable, but it keeps the invariant explicit and
    // survives future refactors that might retry while an action is running.
    if (galleryActionInFlight) return;
    const { modelId, modelName, variantId, kind, nextSteps } = installError;
    const accepted = stillOutstanding(modelId, installError.accepted ?? []);
    if (kind === 'install') startInstall(modelId, modelName, variantId, { nextSteps, accepted });
    else if (kind === 'reinstall') startReinstall(modelId, modelName, accepted);
  }

  // The agreements a Retry sends again: only those the catalog still lists as
  // outstanding for the entry. One the server recorded when it accepted the failed
  // start is marked agreed (noteAgreed), and one the catalog no longer lists would
  // be refused with a 400.
  function stillOutstanding(modelId: string, accepted: string[]): string[] {
    const entry = catalog.find(e => e.id === modelId);
    if (!entry || accepted.length === 0) return [];
    const outstanding = new Set(splitEntryDocuments(entry).outstanding.map(d => d.sha256));
    return accepted.filter(sha => outstanding.has(sha));
  }

  function dismissInstallError() {
    installError = null;
  }

  // Bring the Download Source setting into view and focus it: the mirror endpoint
  // is the remedy for a download-reachability failure, and it lives on this same
  // Models tab, just below the gallery.
  function scrollToDownloadSource() {
    const el = document.getElementById(HUGGINGFACE_ENDPOINT_ID);
    el?.scrollIntoView({ behavior: 'smooth', block: 'center' });
    el?.focus();
  }
</script>

<!-- ── Detection Tab: settings that apply to every classifier ────────── -->
<!-- The control column of a setting row: a slider and a number field editing one value, or a
     number field alone in the same column, so fields line up across rows and cards. An error
     is rendered here, in flow below the row, so a wrapped message pushes the next row down
     instead of covering it. The field's own message box carries the clamp notice, out of flow so
     the rows do not jump, and is hidden while an error shows so the two never overlap. -->
{#snippet valueControl(c: ValueControl)}
  <div class="min-w-0">
    <div class="flex min-w-0 items-center gap-4">
      {#if c.slider === false}
        <div class="min-w-0 flex-1"></div>
      {:else}
        <input
          type="range"
          class="range range-sm min-w-0 flex-1"
          aria-label={c.label}
          aria-describedby={describedByOf(c)}
          aria-invalid={c.error ? 'true' : undefined}
          min={c.bounds.min}
          max={c.bounds.max}
          step={c.bounds.step}
          value={c.value}
          disabled={c.disabled}
          oninput={event => c.onChange(event.currentTarget.valueAsNumber)}
        />
      {/if}
      <NumberField
        label={c.label}
        labelClassName="sr-only"
        className="relative w-24 shrink-0"
        errorClassName={c.error ? 'hidden' : 'absolute right-0 top-full w-max max-w-72 text-right'}
        value={c.value}
        onUpdate={c.onChange}
        min={c.bounds.min}
        max={c.bounds.max}
        step={c.bounds.step}
        describedByExtra={describedByOf(c)}
        disabled={c.disabled}
        invalid={!!c.error}
      />
    </div>
    {#if c.error}
      <p id={c.errorId} class="mt-1 text-right text-xs leading-4 text-[var(--text-error)]">
        {c.error}
      </p>
    {/if}
  </div>
{/snippet}

<!-- The label and help text on the left of a setting row. The label is a block so wrapped lines
     keep the text-sm line height. -->
{#snippet settingText(label: string, help: string, helpId?: string)}
  <div class="min-w-0">
    <span class="block text-sm font-medium text-[var(--color-base-content)]">{label}</span>
    <p id={helpId} class="help-text mt-1">{help}</p>
  </div>
{/snippet}

<!-- A dynamic threshold setting row, laid out like a detection threshold row. -->
{#snippet dynamicRow(label: string, help: string, helpId: string, control: ValueControl)}
  <li class={SETTING_ROW_CLASS}>
    {@render settingText(label, help, helpId)}
    {@render valueControl(control)}
  </li>
{/snippet}

<!-- One line stating which classifiers a card's settings act on. -->
{#snippet scopeLine(text: string)}
  <p class="mb-4 text-sm text-[var(--color-base-content)]/70">{text}</p>
{/snippet}

{#snippet detectionTabContent()}
  <div class="space-y-6">
    <!-- Detection thresholds: one row per enabled classifier -->
    <SettingsSection
      title={t('analysis.thresholds.title')}
      icon={Target}
      description={t('analysis.thresholds.description')}
      defaultOpen={true}
      originalData={thresholdsChange.original}
      currentData={thresholdsChange.current}
    >
      <ul class="divide-y divide-[var(--border-100)]" data-testid="threshold-list">
        <!-- The shared threshold: a setting of its own, used by every classifier without a
             threshold of its own, whichever classifiers are installed. -->
        <li class={SETTING_ROW_CLASS} data-testid="threshold-row-shared">
          {@render settingText(
            t('analysis.thresholds.shared.label'),
            sharedThresholdUsers.length > 0
              ? t('analysis.thresholds.shared.usedBy', {
                  models: sharedThresholdUsers.join(', '),
                })
              : modelsLoading()
                ? t('common.loading')
                : t('analysis.thresholds.shared.unused'),
            SHARED_THRESHOLD_HELP_ID
          )}
          {@render valueControl({
            label: t('analysis.thresholds.shared.label'),
            value: sharedThreshold,
            bounds: SHARED_BOUNDS,
            disabled: store.isLoading || store.isSaving,
            describedBy: SHARED_THRESHOLD_HELP_ID,
            onChange: updateSharedThreshold,
          })}
        </li>
        {#each thresholdTableRows as row (row.model.id)}
          {@const section = row.descriptor.section}
          {@const usesShared = rowUsesShared(row)}
          {@const nameId = `${THRESHOLD_ROW_ID_PREFIX}-${row.model.id}-name`}
          {@const sourceId = `${THRESHOLD_ROW_ID_PREFIX}-${row.model.id}-source`}
          <li class={SETTING_ROW_CLASS} data-testid="threshold-row-{row.model.id}">
            <div class="min-w-0">
              <div class="flex flex-wrap items-center gap-2">
                <span
                  id={nameId}
                  class="block text-sm font-medium text-[var(--color-base-content)]"
                >
                  {row.model.name}
                </span>
                {#if row.model.category === 'bat'}
                  <Badge variant="neutral" size="xs">
                    {t('analysis.thresholds.category.bat')}
                  </Badge>
                {/if}
                {#if row.model.state === 'pending'}
                  <Badge variant="warning" size="xs">
                    {t('analysis.thresholds.state.pending')}
                  </Badge>
                {:else if row.model.state === 'failed'}
                  <Badge variant="error" size="xs">
                    {t('analysis.thresholds.state.failed')}
                  </Badge>
                {/if}
              </div>
              {#if row.descriptor.kind === 'optional'}
                <ToggleField
                  className="mt-2"
                  variant="inline"
                  size="sm"
                  label={t('analysis.thresholds.customSwitch')}
                  value={!usesShared}
                  contextLabelId={nameId}
                  disabled={store.isLoading || store.isSaving}
                  onUpdate={custom => updateRowCustom(row, custom)}
                />
              {/if}
              {#if usesShared}
                <p id={sourceId} class="help-text mt-1">{t('analysis.thresholds.usesShared')}</p>
              {/if}
            </div>
            {@render valueControl({
              label: row.model.name,
              value: rowThresholdValue(row),
              bounds: usesShared ? SHARED_BOUNDS : row.descriptor,
              disabled: store.isLoading || store.isSaving || usesShared || !section,
              describedBy: usesShared ? sourceId : undefined,
              onChange: value => updateRowThreshold(row, value),
            })}
          </li>
        {:else}
          {#if modelsLoading()}
            <li class="py-3 text-sm text-[var(--color-base-content)]/70">
              {t('common.loading')}
            </li>
          {/if}
        {/each}
      </ul>
    </SettingsSection>

    <!-- Dynamic threshold -->
    <SettingsSection
      title={t('settings.main.sections.dynamicThreshold.title')}
      icon={TrendingUp}
      description={t('settings.main.sections.dynamicThreshold.description')}
      originalData={dynamicThresholdChange.original}
      currentData={dynamicThresholdChange.current}
    >
      {@render scopeLine(t('analysis.scope.dynamicThreshold'))}
      <ToggleField
        value={dynamicThreshold.enabled}
        label={t('settings.main.sections.dynamicThreshold.enable.label')}
        description={t('settings.main.sections.dynamicThreshold.enable.helpText')}
        disabled={store.isLoading || store.isSaving}
        onUpdate={enabled => updateDynamicThreshold('enabled', enabled)}
      />

      {#if dynamicThreshold.enabled}
        <ul class="mt-4 divide-y divide-[var(--border-100)] border-t border-[var(--border-100)]">
          {@render dynamicRow(
            t('settings.main.sections.dynamicThreshold.trigger.label'),
            t('settings.main.sections.dynamicThreshold.trigger.helpText'),
            DYNAMIC_TRIGGER_HELP_ID,
            {
              label: t('settings.main.sections.dynamicThreshold.trigger.label'),
              value: dynamicThreshold.trigger,
              bounds: DYNAMIC_TRIGGER_BOUNDS,
              disabled: store.isLoading || store.isSaving,
              describedBy: DYNAMIC_TRIGGER_HELP_ID,
              onChange: value => updateDynamicValue('trigger', DYNAMIC_TRIGGER_BOUNDS, value),
            }
          )}
          {@render dynamicRow(
            t('settings.main.sections.dynamicThreshold.minimum.label'),
            t('settings.main.sections.dynamicThreshold.minimum.helpText'),
            DYNAMIC_MIN_HELP_ID,
            {
              label: t('settings.main.sections.dynamicThreshold.minimum.label'),
              value: dynamicThreshold.min,
              bounds: DYNAMIC_MIN_BOUNDS,
              disabled: store.isLoading || store.isSaving,
              describedBy: DYNAMIC_MIN_HELP_ID,
              errorId: DYNAMIC_MIN_ERROR_ID,
              error: dynamicMinError,
              onChange: value => updateDynamicValue('min', DYNAMIC_MIN_BOUNDS, value),
            }
          )}
          {@render dynamicRow(
            t('settings.main.sections.dynamicThreshold.expireTime.label'),
            t('settings.main.sections.dynamicThreshold.expireTime.helpText'),
            DYNAMIC_HOURS_HELP_ID,
            {
              label: t('settings.main.sections.dynamicThreshold.expireTime.label'),
              value: dynamicThreshold.validHours,
              bounds: DYNAMIC_HOURS_BOUNDS,
              disabled: store.isLoading || store.isSaving,
              describedBy: DYNAMIC_HOURS_HELP_ID,
              slider: false,
              onChange: value => updateDynamicValue('validHours', DYNAMIC_HOURS_BOUNDS, value),
            }
          )}
        </ul>
      {/if}
    </SettingsSection>

    <!-- Species names -->
    <SettingsSection
      title={t('analysis.speciesNames.title')}
      icon={Tag}
      description={t('analysis.speciesNames.description')}
      originalData={speciesNamesChange.original}
      currentData={speciesNamesChange.current}
    >
      {@render scopeLine(t('analysis.scope.speciesNames'))}
      <ul>
        <li class={SETTING_ROW_CLASS}>
          {@render settingText(
            t('analysis.detection.locale.label'),
            t('analysis.detection.locale.helpText'),
            SPECIES_LANGUAGE_HELP_ID
          )}
          <div class="min-w-0">
            <SelectDropdown
              options={birdnetLocaleOptions}
              value={birdnet?.locale ?? 'en'}
              aria-label={t('analysis.detection.locale.label')}
              aria-describedby={SPECIES_LANGUAGE_HELP_ID}
              disabled={store.isLoading || store.isSaving || birdnetLocales.loading}
              variant="select"
              size="md"
              groupBy={false}
              searchable={true}
              onChange={value => updateBirdnetSetting('locale', firstValue(value))}
            >
              {#snippet renderOption(option)}
                {@const localeOption = localeOptionFor(option)}
                <div class="flex items-center gap-2">
                  {#if localeOption}
                    <FlagIcon locale={localeOption.localeCode} className="size-4" />
                  {/if}
                  <span>{option.label}</span>
                </div>
              {/snippet}
              {#snippet renderSelected(options)}
                {#if options[0]}
                  {@const localeOption = localeOptionFor(options[0])}
                  <span class="flex items-center gap-2">
                    {#if localeOption}
                      <FlagIcon locale={localeOption.localeCode} className="size-4" />
                    {/if}
                    <span>{options[0].label}</span>
                  </span>
                {:else}
                  <span>{birdnet?.locale ?? 'en'}</span>
                {/if}
              {/snippet}
            </SelectDropdown>
          </div>
        </li>
      </ul>
    </SettingsSection>
  </div>
{/snippet}

<!-- ── Filters Tab: settings that drop detections after scoring ─────────── -->
{#snippet filtersTabContent()}
  <div class="space-y-6">
    <!-- False positive filter: every classifier except bats -->
    <SettingsSection
      title={t('settings.main.sections.falsePositiveFilter.title')}
      icon={ShieldCheck}
      description={t('settings.main.sections.falsePositiveFilter.description')}
      defaultOpen={true}
      originalData={falsePositiveChange.original}
      currentData={falsePositiveChange.current}
    >
      {@render scopeLine(
        hasBatModel
          ? t('analysis.scope.falsePositiveFilterBatTab')
          : t('analysis.scope.falsePositiveFilter')
      )}
      <div>
        <FalsePositiveFilterControl
          id="false-positive-filter-level"
          level={falsePositiveFilter.level}
          levels={BIRD_FP_LEVELS}
          onUpdate={updateFalsePositiveFilterLevel}
          getDescription={level => getFalsePositiveFilterDescription(level, birdnet?.overlap ?? 0)}
          disabled={store.isLoading || store.isSaving}
        />

        <!-- Rarity filter -->
        <SettingsSection
          title={t('settings.main.sections.rarityFilter.title')}
          description={t('settings.main.sections.rarityFilter.description')}
          originalData={store.originalData.realtime?.rarityFilter}
          currentData={store.formData.realtime?.rarityFilter}
        >
          <SettingsNote>
            <span>{t('settings.main.sections.rarityFilter.birdOnlyNote')}</span>
          </SettingsNote>
          {#if !birdnet?.locationConfigured}
            <SettingsNote>
              {#snippet icon()}<AlertTriangle class="size-4 text-[var(--text-warning)]" />{/snippet}
              <span>{t('settings.main.sections.rarityFilter.locationRequiredNote')}</span>
            </SettingsNote>
          {/if}

          <div class="mt-4">
            <ToggleField
              value={rarityFilter.enabled}
              label={t('settings.main.sections.rarityFilter.enable.label')}
              description={store.isLoading || store.isSaving
                ? `${t('settings.main.sections.rarityFilter.enable.helpText')} ${t('components.forms.rarityBands.disabledReason')}`
                : t('settings.main.sections.rarityFilter.enable.helpText')}
              disabled={store.isLoading || store.isSaving}
              onUpdate={enabled => updateRarityFilter({ enabled })}
            />
          </div>

          {#if rarityFilter.enabled}
            <div class="mt-4">
              <RarityBandsEditor
                id="rarity-filter-bands"
                bands={rarityFilter.bands}
                onUpdate={bands => updateRarityFilter({ bands })}
                disabled={store.isLoading || store.isSaving}
              />
              {#if rarityDuplicateError || rarityEmptyError}
                <p class="mt-2 text-sm text-[var(--text-error)]" role="alert">
                  {rarityDuplicateError ?? rarityEmptyError}
                </p>
              {/if}
            </div>
          {/if}
        </SettingsSection>
      </div>

      {#if falsePositiveFilter.level === 0}
        <SettingsNote>
          {#snippet icon()}<AlertTriangle class="size-4 text-[var(--text-warning)]" />{/snippet}
          <span>{t('settings.main.sections.falsePositiveFilter.warningOff')}</span>
        </SettingsNote>
      {:else}
        {#if fpCadenceNotice}
          <!-- The overloaded notice is an error, so it is an alert. Keyed on the
               type so a capped notice that turns overloaded is inserted anew as
               an alert instead of an element that only changes its role. -->
          {#key fpCadenceNotice.type}
            <ErrorAlert
              type={fpCadenceNotice.type}
              role={fpCadenceNotice.type === 'error' ? 'alert' : 'note'}
              className="mt-4"
              data-testid={fpCadenceNotice.testId}
            >
              <span class="block font-medium">{fpCadenceNotice.title}</span>
              <span class="mt-1 block">{fpCadenceNotice.body}</span>
            </ErrorAlert>
          {/key}
        {/if}

        <SettingsNote>
          <div class="space-y-2">
            {#if fpReadoutRows.length > 0}
              <div data-testid="fp-cadence-readout">
                <p class="font-medium text-[var(--color-base-content)]">
                  {fpReadoutIsEstimate
                    ? t('settings.main.sections.falsePositiveFilter.readoutPreviewTitle')
                    : t('settings.main.sections.falsePositiveFilter.readoutTitle')}
                </p>
                <p class="mt-1 text-[var(--color-base-content)]/80">
                  {t('settings.main.sections.falsePositiveFilter.readoutIntro', {
                    seconds: REFERENCE_WINDOW_SECONDS,
                  })}
                </p>
                <ul class="mt-2 space-y-1 text-[var(--color-base-content)]">
                  {#each fpReadoutRows as row (row.id)}
                    <li class="tabular-nums">
                      {t('settings.main.sections.falsePositiveFilter.readoutLine', {
                        model: row.name,
                        count: row.confirmations,
                        windows: formatWindows(row.windows),
                        step: formatSeconds(row.stepSeconds),
                      })}
                    </li>
                  {/each}
                </ul>
                {#if fpReadoutIsEstimate}
                  <p class="mt-2 text-xs text-[var(--color-base-content)]/80">
                    {fpFilterEdited
                      ? t('settings.main.sections.falsePositiveFilter.readoutPreview')
                      : t('settings.main.sections.falsePositiveFilter.readoutPending')}
                  </p>
                {/if}
              </div>
            {/if}
            {#if fpUnknownLatencyNames.length > 0}
              <p
                class="text-[var(--color-base-content)]/80"
                data-testid="fp-cadence-unknown-latency"
              >
                {t('settings.main.sections.falsePositiveFilter.unknownLatency', {
                  models: fpUnknownLatencyNames.join(', '),
                })}
              </p>
            {/if}
            <p class="text-[var(--color-base-content)]/80">
              {t('settings.main.sections.falsePositiveFilter.cpuNote')}
            </p>
          </div>
        </SettingsNote>
      {/if}
    </SettingsSection>

    <!-- Range filter -->
    <SettingsSection
      title={t('settings.main.sections.rangeFilter.title')}
      icon={MapIcon}
      description={t('settings.main.sections.rangeFilter.description')}
      originalData={rangeFilterChange.original}
      currentData={rangeFilterChange.current}
    >
      {@render scopeLine(rangeFilterScope)}
      <ul class="divide-y divide-[var(--border-100)]">
        <li class={SETTING_ROW_CLASS}>
          {@render settingText(
            t('settings.main.sections.rangeFilter.threshold.label'),
            t('settings.main.sections.rangeFilter.threshold.helpText'),
            RANGE_THRESHOLD_HELP_ID
          )}
          {@render valueControl({
            label: t('settings.main.sections.rangeFilter.threshold.label'),
            value: birdnet?.rangeFilter?.threshold ?? RANGE_THRESHOLD_FALLBACK,
            bounds: RANGE_THRESHOLD_BOUNDS,
            disabled: store.isLoading || store.isSaving,
            describedBy: RANGE_THRESHOLD_HELP_ID,
            onChange: updateRangeThreshold,
          })}
        </li>

        <li class={SETTING_ROW_CLASS}>
          {@render settingText(
            t('settings.main.sections.rangeFilter.speciesCount.label'),
            t('settings.main.sections.rangeFilter.speciesCount.helpText')
          )}
          <div class="min-w-0">
            <div class="flex items-center gap-3">
              <div
                class={cn(
                  'text-2xl font-bold tabular-nums',
                  // Dimmed through the colour's alpha, which keeps the hue and dims in every
                  // theme while staying above 3:1 for this large bold text.
                  rangeFilterState.testing
                    ? 'text-[var(--text-primary)]/70'
                    : 'text-[var(--text-primary)]'
                )}
              >
                {rangeFilterState.speciesCount !== null
                  ? formatNumber(rangeFilterState.speciesCount)
                  : '-'}
              </div>
              {#if rangeFilterState.testing}
                <!-- Decorative: the status region below announces the state. -->
                <LoadingSpinner size="sm" aria-hidden="true" />
              {/if}
              <!-- Always rendered so screen readers hear loading and the new count. -->
              <span class="sr-only" role="status">
                {rangeFilterState.testing
                  ? t('settings.main.sections.rangeFilter.speciesCount.loading')
                  : rangeFilterState.speciesCount !== null
                    ? `${t('settings.main.sections.rangeFilter.speciesCount.label')}: ${formatNumber(rangeFilterState.speciesCount)}`
                    : ''}
              </span>
            </div>
            <div class="flex flex-wrap items-center gap-2 mt-2">
              <!-- aria-disabled, not disabled: the click that opens the dialog starts the load, and a
                 natively disabled button would drop focus before the dialog could return it here -->
              <button
                type="button"
                class="inline-flex items-center justify-center h-8 px-3 text-sm font-medium rounded-lg border border-[var(--color-base-content)]/30 bg-transparent hover:not-aria-disabled:bg-black/5 dark:hover:not-aria-disabled:bg-white/10 focus-ring transition-colors aria-disabled:text-[var(--color-base-content)]/50 aria-disabled:border-[var(--color-base-content)]/15 aria-disabled:cursor-not-allowed"
                aria-disabled={viewSpeciesBlocked ? 'true' : undefined}
                aria-describedby={viewSpeciesBlocked ? 'range-species-blocked-reason' : undefined}
                onclick={() => {
                  if (viewSpeciesBlocked) return;
                  rangeFilterState.showModal = true;
                  loadRangeFilterSpecies();
                }}
              >
                {t('settings.main.sections.rangeFilter.speciesCount.viewSpecies')}
              </button>
              <button
                type="button"
                class="inline-flex items-center justify-center gap-2 h-8 px-3 text-sm font-medium rounded-lg bg-[var(--color-primary)] text-[var(--color-primary-content)] hover:not-disabled:bg-[var(--color-primary-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-primary)] focus-visible:ring-offset-2 transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
                disabled={!rangeFilterState.speciesCount ||
                  rangeFilterState.downloading ||
                  !birdnet?.locationConfigured}
                onclick={downloadSpeciesCSV}
              >
                <Download class="size-4" />
                {t('analytics.filters.exportCsv')}
              </button>
              <!-- After both buttons, so a long reason wraps below them instead of splitting them -->
              {#if viewSpeciesBlockedReason}
                <span
                  id="range-species-blocked-reason"
                  class="text-xs text-[var(--color-base-content)]/70"
                >
                  {viewSpeciesBlockedReason}
                </span>
              {/if}
            </div>
          </div>
        </li>
      </ul>

      {#if rangeFilterStatus && rangeFilterStatus.geomodel}
        <!-- Always shown: the Filters tab is short, so the overview needs no disclosure. -->
        <section
          class="mt-6 border-t border-[var(--border-100)] pt-5"
          aria-labelledby={RANGE_OVERVIEW_HEADING_ID}
        >
          <h3
            id={RANGE_OVERVIEW_HEADING_ID}
            class="mb-3 text-sm font-medium text-[var(--color-base-content)]"
          >
            {t('analysis.rangeFilter.status.title')}
          </h3>
          <div>
            <!-- Geomodel info line -->
            <div class="flex items-center gap-2 text-sm mb-3">
              <span class="font-medium">
                {t('analysis.rangeFilter.status.geomodelInfo', {
                  version: rangeFilterStatus.geomodel.version,
                  species: formatNumber(rangeFilterStatus.geomodel.totalSpecies),
                })}
              </span>
              <span
                class={cn(
                  'inline-flex items-center rounded-full px-2 py-0.5 text-xs font-medium',
                  rangeFilterStatus.geomodel.autoSelected
                    ? 'bg-[var(--color-success)]/15 text-[var(--text-success)]'
                    : 'bg-[var(--color-base-300)] text-[var(--color-base-content)]/80'
                )}
              >
                {rangeFilterStatus.geomodel.autoSelected
                  ? t('analysis.rangeFilter.status.autoSelected')
                  : t('analysis.rangeFilter.status.manual')}
              </span>
            </div>

            <!-- Per-classifier coverage table -->
            {#if rangeCoveredClassifiers.length > 0}
              <div class="overflow-x-auto">
                <table class="w-full text-sm">
                  <thead>
                    <tr class="border-b border-[var(--color-base-300)]">
                      <th scope="col" class="text-left py-2 pr-4 font-medium text-muted">
                        {t('analysis.rangeFilter.status.classifier')}
                      </th>
                      <th scope="col" class="text-right py-2 px-4 font-medium text-muted">
                        {t('analysis.rangeFilter.status.totalSpecies')}
                      </th>
                      <th
                        scope="col"
                        class="text-right py-2 px-4 font-medium text-muted"
                        title={t('analysis.rangeFilter.status.withRangeDataTooltip')}
                      >
                        {t('analysis.rangeFilter.status.withRangeData')}
                      </th>
                      <th
                        scope="col"
                        class="text-right py-2 pl-4 font-medium text-muted"
                        title={t('analysis.rangeFilter.status.withoutRangeDataTooltip')}
                      >
                        {t('analysis.rangeFilter.status.withoutRangeData')}
                      </th>
                    </tr>
                  </thead>
                  <tbody>
                    {#each rangeCoveredClassifiers as classifier (classifier.id)}
                      <tr class="border-b border-[var(--color-base-300)]/50 last:border-0">
                        <td class="py-2 pr-4 font-medium">{classifier.name}</td>
                        <td class="py-2 px-4 text-right tabular-nums">
                          {formatNumber(classifier.totalSpecies)}
                        </td>
                        <td class="py-2 px-4 text-right tabular-nums">
                          {formatNumber(classifier.withRangeData)}
                        </td>
                        <td class="py-2 pl-4 text-right tabular-nums">
                          {formatNumber(classifier.withoutRangeData)}
                        </td>
                      </tr>
                    {/each}
                  </tbody>
                </table>
              </div>
            {/if}
          </div>
        </section>

        <!-- Pass unmapped species toggle (always visible, outside collapsible) -->
        <div class="mt-5 border-t border-[var(--border-100)] pt-5">
          <ToggleField
            label={t('analysis.rangeFilter.status.passUnmapped.label')}
            description={t('analysis.rangeFilter.status.passUnmapped.helpText')}
            value={birdnet?.rangeFilter?.passUnmappedSpecies ?? false}
            disabled={store.isLoading || store.isSaving}
            onUpdate={enabled =>
              settingsActions.updateSection('birdnet', {
                rangeFilter: { ...birdnet?.rangeFilter, passUnmappedSpecies: enabled },
              })}
          />
        </div>
      {/if}

      {#if rangeFilterState.error}
        <div
          class="flex items-start gap-3 p-4 rounded-lg mt-4 bg-[color-mix(in_srgb,var(--color-error)_15%,transparent)] text-[var(--text-error)]"
          role="alert"
        >
          <XCircle class="size-5 shrink-0" aria-hidden="true" />
          <span>{rangeFilterState.error}</span>
          <button
            type="button"
            class="ml-auto inline-flex items-center justify-center p-1.5 rounded-md bg-transparent hover:bg-black/5 dark:hover:bg-white/5 transition-colors"
            aria-label={t('common.aria.dismissAlert')}
            onclick={() => (rangeFilterState.error = null)}
          >
            <X class="size-4" aria-hidden="true" />
          </button>
        </div>
      {/if}
    </SettingsSection>
  </div>
{/snippet}

<!-- ── Bats Tab: shown while a bat model is installed ────────────────── -->
{#snippet batsTabContent()}
  <div class="space-y-6">
    <!-- Bat detection -->
    <SettingsSection
      title={t('analysis.bat.title')}
      icon={BatIcon}
      description={t('analysis.bat.description')}
      defaultOpen={true}
      originalData={batChange.original}
      currentData={batChange.current}
    >
      {@render scopeLine(t('analysis.scope.bat'))}
      <div class="divide-y divide-[var(--border-100)]">
        <ToggleField
          className="pb-4"
          value={bat.nighttimeOnly ?? true}
          label={t('analysis.detection.batNighttimeOnly.label')}
          description={t('analysis.detection.batNighttimeOnly.helpText')}
          disabled={store.isLoading || store.isSaving}
          onUpdate={updateBatNighttimeOnly}
        />
        <ToggleField
          className="py-4"
          value={bat.ultrasonicFilter?.enabled ?? true}
          label={t('analysis.detection.batUltrasonicFilter.label')}
          description={t('analysis.detection.batUltrasonicFilter.helpText')}
          disabled={store.isLoading || store.isSaving}
          onUpdate={updateBatUltrasonicFilter}
        />
        {#if bat.ultrasonicFilter?.enabled ?? true}
          <!-- Indented under the filter it depends on -->
          <ToggleField
            className="py-4 pl-6"
            value={bat.ultrasonicFilter?.discardUnlikely ?? false}
            label={t('analysis.detection.batDiscardUnlikely.label')}
            description={t('analysis.detection.batDiscardUnlikely.helpText')}
            disabled={store.isLoading || store.isSaving}
            onUpdate={updateBatDiscardUnlikely}
          />
        {/if}
      </div>

      <!-- Bat False Positive Filter -->
      <div class="mt-2 border-t border-[var(--border-100)] pt-5">
        <FalsePositiveFilterControl
          id="bat-false-positive-filter-level"
          level={batFPLevel}
          levels={BAT_FP_LEVELS}
          onUpdate={updateBatFalsePositiveFilterLevel}
          getDescription={level => getBatFalsePositiveFilterDescription(level)}
          disabled={store.isLoading || store.isSaving}
        />
      </div>

      {#if batFPLevel === 0}
        <SettingsNote>
          {#snippet icon()}<AlertTriangle class="size-4 text-[var(--text-warning)]" />{/snippet}
          <span>{t('analysis.detection.batFalsePositiveFilter.warningOff')}</span>
        </SettingsNote>
      {/if}

      {#if hasBsgBatModel}
        <SettingsNote>
          {#snippet icon()}<AlertTriangle class="size-4 text-[var(--text-warning)]" />{/snippet}
          <span>{t('analysis.detection.bsgBatThreshold.sampleRateWarning')}</span>
        </SettingsNote>

        <div class="grid grid-cols-1 md:grid-cols-2 gap-6 mt-6">
          <div>
            <NumberField
              label={t('analysis.detection.bsgBatStep.label')}
              value={bsgBatStepFrames}
              onUpdate={updateBsgBatStep}
              min={BSG_BAT_STEP_MIN_FRAMES}
              max={BSG_BAT_STEP_MAX_FRAMES}
              step={BSG_BAT_STEP_INCREMENT}
              disabled={store.isLoading || store.isSaving}
              helpText={t('analysis.detection.bsgBatStep.helpText')}
              describedByExtra={BSG_BAT_STEP_READOUT_ID}
            />
            <p
              id={BSG_BAT_STEP_READOUT_ID}
              class="mt-1 text-xs text-[var(--color-base-content)]/70"
            >
              {#if batFPLevel === 0}
                {t('analysis.detection.bsgBatStep.readout', { seconds: bsgBatStepSecondsText })}
              {:else}
                {t('analysis.detection.bsgBatStep.readoutWithFilter', {
                  seconds: bsgBatStepSecondsText,
                  level: t(fpLevelNameKey(batFPLevel)),
                  count: bsgBatMinDetections(batFPLevel).toString(),
                })}
              {/if}
              {t('analysis.detection.bsgBatStep.restartNote')}
            </p>
          </div>
        </div>
      {/if}
    </SettingsSection>
  </div>
{/snippet}

<!-- ── Inference Tab: where and how the models run ────────────────────── -->
{#snippet inferenceTabContent()}
  <div class="space-y-6">
    <SettingsSection
      title={t('analysis.inference.runtime.title')}
      icon={Cpu}
      description={t('analysis.inference.runtime.description')}
      originalData={inferenceChange.original}
      currentData={inferenceChange.current}
    >
      {#if inferenceBackendsFailed}
        <ErrorAlert
          id={INFERENCE_STATUS_ID}
          type="warning"
          className="mb-6"
          onRetry={loadInferenceBackends}
          focusFallback={() => [document.getElementById(INFERENCE_BACKEND_ID)]}
        >
          {t('analysis.inference.backendsUnavailable')}
        </ErrorAlert>
      {:else if !inferenceBackends}
        <p class="mb-6 text-sm">
          <SkeletonStatus
            id={INFERENCE_STATUS_ID}
            label={t('analysis.inference.backendsLoading')}
          />
        </p>
      {/if}
      <!-- The text follows the saved selection, so the alert waits until the settings loaded. -->
      {#if inferenceBackends?.openvino.gpuFailed && store.dataLoaded}
        <ErrorAlert type="error" className="mb-6" data-testid="inference-gpu-failed">
          {t(
            gpuFaultMovesModels
              ? 'analysis.inference.gpuFailedMoved'
              : 'analysis.inference.gpuFailed'
          )}
        </ErrorAlert>
      {/if}
      <div class="grid grid-cols-1 gap-6 md:grid-cols-2">
        <SelectDropdown
          id={INFERENCE_BACKEND_ID}
          options={backendOptions}
          value={selectedBackend}
          label={t('analysis.inference.backend.label')}
          helpText={t('analysis.inference.backend.helpText')}
          disabled={store.isLoading || store.isSaving || !inferenceBackends}
          aria-describedby={inferenceBackends ? undefined : INFERENCE_STATUS_ID}
          variant="select"
          size="md"
          groupBy={false}
          onChange={value => updateInferenceChoice('backend', firstValue(value))}
        />
        {#if showDeviceField}
          <SelectDropdown
            options={deviceField.options}
            value={selectedDevice}
            label={t('analysis.inference.device.label')}
            helpText={deviceField.helpText}
            disabled={store.isLoading || store.isSaving || !inferenceBackends}
            aria-describedby={inferenceBackends ? undefined : INFERENCE_STATUS_ID}
            variant="select"
            size="md"
            groupBy={false}
            onChange={value => updateInferenceChoice('openVinoDevice', firstValue(value))}
          />
        {/if}
      </div>
      <div class="mt-6 grid grid-cols-1 gap-6 md:grid-cols-2">
        <NumberField
          label={t('settings.main.fields.inferenceThreads.label')}
          value={birdnet?.threads ?? 0}
          onUpdate={updateThreads}
          min={THREADS_BOUNDS.min}
          max={THREADS_BOUNDS.max}
          step={THREADS_BOUNDS.step}
          helpText={t('settings.main.fields.inferenceThreads.helpText')}
          disabled={store.isLoading || store.isSaving}
        />
      </div>
      <SettingsNote><span>{t('analysis.inference.reloadNote')}</span></SettingsNote>
    </SettingsSection>

    <SettingsSection
      title={t('analysis.inference.running.title')}
      icon={AudioLines}
      description={t('analysis.inference.running.description')}
    >
      <ul class="divide-y divide-[var(--border-100)]" data-testid="inference-running-list">
        {#each getAvailableModels() as model (model.id)}
          <li class="flex flex-wrap items-center gap-x-4 gap-y-1 py-3 first:pt-0 last:pb-0">
            <span class="min-w-0 flex-1 text-sm font-medium text-[var(--color-base-content)]">
              {model.name}
            </span>
            {#if model.state === 'pending'}
              <Badge variant="warning" size="xs">{t('analysis.thresholds.state.pending')}</Badge>
            {:else if model.state === 'failed'}
              <Badge variant="error" size="xs">{t('analysis.thresholds.state.failed')}</Badge>
            {:else}
              <span class="text-sm tabular-nums text-[var(--text-subtle)]">
                {[model.backend, model.precision].filter(Boolean).join(' · ') ||
                  t('analysis.inference.running.unknown')}
              </span>
            {/if}
          </li>
        {:else}
          <li class="py-3 text-sm text-[var(--text-subtle)]">
            {modelsLoading() ? t('common.loading') : t('analysis.thresholds.empty')}
          </li>
        {/each}
      </ul>
    </SettingsSection>
  </div>
{/snippet}

<!-- ── Models Tab Content ────────────────────────────────────────────── -->
{#snippet modelsTabContent()}
  <div class="space-y-6">
    <SettingsSection
      title={t('analysis.gallery.title')}
      icon={LayoutGrid}
      description={t('analysis.gallery.description')}
      defaultOpen={true}
      originalData={modelRegionChange.original}
      currentData={modelRegionChange.current}
    >
      <ModelRegionSelector disabled={store.isLoading || store.isSaving} />

      <!-- A failed install/reinstall/remove surfaces here, above the gallery tabs,
           so it never replaces the model grid and stays visible across tabs. -->
      {#if installError}
        <div
          class="mt-4 flex flex-col gap-2 rounded-lg border border-[var(--color-error)]/30 bg-[var(--color-error)]/10 px-4 py-3 text-sm"
          role="alert"
        >
          <div class="flex items-start gap-3">
            <AlertTriangle class="size-5 shrink-0 text-[var(--text-error)]" aria-hidden="true" />
            <div class="min-w-0 flex-1">
              <p class="font-medium text-[var(--color-base-content)]">
                {t('analysis.gallery.errors.actionFailed', { name: installError.modelName })}
              </p>
              {#if installError.network}
                <p class="mt-1 text-[var(--color-base-content)]/80">
                  {t('analysis.gallery.errors.downloadSourceHint')}
                </p>
              {:else if installError.blocked}
                <!-- An action the server refused with a translated reason (a remove
                     that other models need, or another model operation running): the
                     server's translated reason is the whole story, so show it in
                     place of the retry hint and skip the raw-details disclosure. -->
                <p class="mt-1 text-[var(--color-base-content)]/80">
                  {installError.message}
                </p>
              {:else if installError.kind === 'remove'}
                <!-- A remove failure has no in-banner Retry (removes are not
                     re-run from here); point the user back to the card's own
                     Remove button so the recovery path is never left implicit. -->
                <p class="mt-1 text-[var(--color-base-content)]/80">
                  {t('analysis.gallery.errors.removeRetryHint')}
                </p>
              {/if}
              <!-- Raw backend/SSE/ApiError text is often long and technical; lead
                   with the plain-English title (and hint where classifiable) and
                   keep the raw message one disclosure click away. -->
              {#if !installError.blocked}
                <details class="mt-1">
                  <summary
                    class="cursor-pointer text-[var(--color-base-content)]/70 hover:text-[var(--color-base-content)]"
                  >
                    {t('analysis.gallery.errors.details')}
                  </summary>
                  <p class="mt-1 break-words text-[var(--color-base-content)]/80">
                    {installError.message}
                  </p>
                </details>
              {/if}
            </div>
            <button
              type="button"
              class="ml-auto inline-flex items-center justify-center rounded-md p-1.5 bg-transparent hover:bg-black/5 dark:hover:bg-white/5 transition-colors"
              aria-label={t('analysis.gallery.errors.dismiss')}
              onclick={dismissInstallError}
            >
              <X class="size-4" />
            </button>
          </div>
          {#if installError.kind !== 'remove' || installError.network}
            <div class="flex flex-wrap items-center gap-2 pl-8">
              {#if installError.kind !== 'remove'}
                <button
                  type="button"
                  class="inline-flex items-center gap-1.5 rounded-md bg-[var(--color-base-200)] px-3 py-1.5 text-xs font-medium text-[var(--color-base-content)] hover:bg-[var(--color-base-300)] transition-colors"
                  onclick={retryFailedAction}
                >
                  <RefreshCw class="size-3.5" aria-hidden="true" />
                  {t('analysis.gallery.retry')}
                </button>
              {/if}
              {#if installError.network}
                <button
                  type="button"
                  class="inline-flex items-center gap-1.5 rounded-md bg-[var(--color-base-200)] px-3 py-1.5 text-xs font-medium text-[var(--color-base-content)] hover:bg-[var(--color-base-300)] transition-colors"
                  onclick={scrollToDownloadSource}
                >
                  <SettingsIcon class="size-3.5" aria-hidden="true" />
                  {t('analysis.gallery.errors.goToDownloadSource')}
                </button>
              {/if}
            </div>
          {/if}
        </div>
      {/if}

      <!-- Always rendered, so a screen reader hears its text change when an install completes;
           a line mounted together with its text is often not announced (see frontend/AGENTS.md,
           Accessibility). -->
      <span class="sr-only" role="status">{galleryCompleteText}</span>

      {#if galleryActionInFlight}
        <!-- One shared, live status line naming why the other cards' actions are
             blocked. Touch users get no tooltip and aria-disabled buttons carry no
             native title semantics, so this line (referenced via aria-describedby)
             is how the reason reaches keyboard, screen-reader and tablet users. -->
        <p
          id={GALLERY_ACTION_STATUS_ID}
          role="status"
          class="mb-3 text-xs text-[var(--color-base-content)]/70"
        >
          {t('analysis.gallery.actionInProgress')}
        </p>
      {/if}

      <!-- Optimize banner: one or more installed models have a faster or
           better-matched build available for this host. Dismissible for the
           session; opens the review dialog. -->
      {#if offers.length > 0 && !optimizeBannerDismissed}
        <div
          class="mb-4 flex flex-wrap items-center gap-3 rounded-lg border border-[var(--color-primary)]/30 bg-[var(--color-primary)]/10 px-4 py-3 text-sm"
          role="status"
        >
          <Sparkles class="size-5 shrink-0 text-[var(--text-primary)]" aria-hidden="true" />
          <p class="min-w-0 flex-1 font-medium text-[var(--color-base-content)]">
            {t('analysis.gallery.optimize.bannerTitle', { count: offers.length })}
          </p>
          <button
            type="button"
            onclick={openOptimizeReview}
            class="inline-flex items-center gap-1.5 rounded-md bg-[var(--color-primary)] px-3 py-1.5 text-xs font-medium text-[var(--color-primary-content)] transition-colors hover:bg-[var(--color-primary-hover)]"
          >
            {t('analysis.gallery.optimize.review')}
          </button>
          <button
            type="button"
            onclick={dismissOptimizeBanner}
            class="inline-flex items-center gap-1.5 rounded-md bg-[var(--color-base-200)] px-3 py-1.5 text-xs font-medium text-[var(--color-base-content)] transition-colors hover:bg-[var(--color-base-300)]"
          >
            {t('analysis.gallery.optimize.dismiss')}
          </button>
        </div>
      {/if}

      <SettingsTabs
        tabs={galleryTabs}
        bind:activeTab={galleryTab}
        queryParam="modelTab"
        defaultTab="installed"
        showActions={false}
        ariaLabel={t('analysis.gallery.tabs.navigationAria')}
      />
    </SettingsSection>

    <SettingsSection
      title={t('analysis.downloadSource.title')}
      icon={Download}
      description={t('analysis.downloadSource.description')}
      originalData={downloadSourceChange.original}
      currentData={downloadSourceChange.current}
    >
      <div class="grid grid-cols-1 md:grid-cols-2 gap-6">
        <!--
          Pattern kept deliberately close to conf.normalizeHuggingFaceEndpoint so
          the field neither accepts a value the backend will discard nor rejects
          one it would take. Specifically: the scheme is matched case-insensitively
          because the backend canonicalizes it; "?" and "#" are excluded
          everywhere, because the backend rejects a query or a fragment; and "@"
          is excluded from the authority only, because that is where userinfo
          lives. An "@" later in the path is legitimate and stays allowed.

          The two validators split the rest of the work. type="url" rejects a
          hostless authority such as "https://:8080", which this pattern accepts.
          The backend alone rejects what neither can express (a ".." path
          segment, a non-ASCII host, a backslash in the host) and reports those
          as a startup validation warning.

          Two things must not change: every "/" stays escaped, because browsers
          compile this attribute with the `v` flag where a bare "/" in a
          character class throws and silently disables validation altogether;
          and it stays a static attribute, so svelte-pattern-attributes.test.ts
          keeps compiling it the way the browser does.
        -->
        <TextInput
          id={HUGGINGFACE_ENDPOINT_ID}
          type="url"
          pattern="[Hh][Tt][Tt][Pp][Ss]?:\/\/[^\/?#@]+(\/[^?#]*)?"
          value={birdnet?.huggingFaceEndpoint ?? ''}
          label={t('analysis.downloadSource.endpoint.label')}
          placeholder={DEFAULT_HUGGINGFACE_ENDPOINT}
          helpText={t('analysis.downloadSource.endpoint.helpText')}
          validationMessage={t('analysis.downloadSource.endpoint.validationMessage')}
          disabled={store.isLoading || store.isSaving}
          onchange={value => updateBirdnetSetting('huggingFaceEndpoint', value.trim())}
        />
      </div>

      <SettingsNote>
        {t('analysis.downloadSource.note')}
      </SettingsNote>
    </SettingsSection>

    <!-- Advanced -->
    <SettingsSection
      title={t('analysis.advanced.title')}
      icon={Wrench}
      description={t('analysis.advanced.description')}
      defaultOpen={false}
      originalData={advancedChange.original}
      currentData={advancedChange.current}
    >
      <div class="grid grid-cols-1 md:grid-cols-2 gap-6">
        <TextInput
          id="model-path"
          value={birdnet?.modelPath ?? ''}
          label={t('settings.main.sections.customClassifier.modelPath.label')}
          placeholder={t('settings.main.sections.customClassifier.modelPath.placeholder')}
          helpText={t('settings.main.sections.customClassifier.modelPath.helpText')}
          disabled={store.isLoading || store.isSaving}
          onchange={value => updateBirdnetSetting('modelPath', value)}
        />

        <TextInput
          id="label-path"
          value={birdnet?.labelPath ?? ''}
          label={t('settings.main.sections.customClassifier.labelPath.label')}
          placeholder={t('settings.main.sections.customClassifier.labelPath.placeholder')}
          helpText={t('settings.main.sections.customClassifier.labelPath.helpText')}
          disabled={store.isLoading || store.isSaving}
          onchange={value => updateBirdnetSetting('labelPath', value)}
        />
      </div>
    </SettingsSection>
  </div>
{/snippet}

<!-- ── Gallery: Installed Tab ────────────────────────────────────────── -->
<!-- Shared catalog-load-error banner, rendered in both gallery tabs. A single
     definition keeps the two tabs' error UI (markup, retry action, a11y) from
     drifting, and its decorative icons carry aria-hidden. -->
{#snippet catalogErrorBanner()}
  <div
    class="flex items-center gap-3 rounded-lg border border-[var(--color-error)]/30 bg-[var(--color-error)]/10 px-4 py-3 text-sm"
    role="alert"
  >
    <AlertTriangle class="size-5 shrink-0 text-[var(--text-error)]" aria-hidden="true" />
    <span class="text-[var(--color-base-content)]">{catalogError}</span>
    <button
      type="button"
      onclick={loadCatalog}
      class="ml-auto flex items-center gap-1.5 rounded-md bg-[var(--color-base-200)] px-3 py-1.5 text-xs font-medium text-[var(--color-base-content)] hover:bg-[var(--color-base-300)] transition-colors"
    >
      <RefreshCw class="size-3.5" aria-hidden="true" />
      {t('analysis.gallery.retry')}
    </button>
  </div>
{/snippet}

{#snippet galleryGrid(
  entries: CatalogEntry[],
  mode: ModelCardMode,
  optimizeIds?: ReadonlySet<string>
)}
  <ModelCardGrid
    {mode}
    {entries}
    regionNames={regionNameMap}
    activeAction={activeGalleryAction}
    progress={downloadProgress}
    pausedReasonId={GALLERY_ACTION_STATUS_ID}
    optimizeEntryIds={optimizeIds}
    onAction={handleCardAction}
    onCancel={handleCancelInstall}
    {cancellingId}
  />
{/snippet}

{#snippet installedTabContent()}
  <div class="space-y-4">
    {#if loading}
      <div class="flex items-center justify-center py-12">
        <Loader2 class="size-6 animate-spin text-[var(--text-primary)]" />
        <span class="ml-3 text-sm text-[var(--color-base-content)]/80">
          {t('analysis.gallery.loading')}
        </span>
      </div>
    {:else if catalogError}
      {@render catalogErrorBanner()}
    {:else}
      <!-- Installed models. The permanent built-in classifier (BirdNET v2.4) sorts
           first and renders a built-in badge instead of Remove/Reinstall; every
           installed model with a better host-recommended variant shows an Optimize
           action. -->
      {@render galleryGrid(installedEntries, 'installed', optimizeEntryIds)}

      {#if installedEntries.length === 0}
        <p class="py-4 text-center text-sm text-[var(--color-base-content)]/80">
          {t('analysis.gallery.noInstalledModels')}
        </p>
      {/if}
    {/if}
  </div>
{/snippet}

{#snippet availableTabContent()}
  <div class="space-y-6">
    {#if loading}
      <div class="flex items-center justify-center py-12">
        <Loader2 class="size-6 animate-spin text-[var(--text-primary)]" />
        <span class="ml-3 text-sm text-[var(--color-base-content)]/80">
          {t('analysis.gallery.loading')}
        </span>
      </div>
    {:else if catalogError}
      {@render catalogErrorBanner()}
    {:else}
      <!-- Acoustic Classifiers section -->
      {#if availableWildlife.length > 0 || availableBirds.length > 0 || availableBats.length > 0}
        <div class="space-y-4">
          <SettingsGroupLabel as="h2">
            {t('analysis.gallery.sections.acoustic')}
          </SettingsGroupLabel>

          {#if availableWildlife.length > 0}
            <div>
              <SettingsGroupLabel as="h3" class="mb-3">
                {t('analysis.gallery.categories.wildlife')}
              </SettingsGroupLabel>
              {@render galleryGrid(availableWildlife, 'available')}
            </div>
          {/if}

          {#if availableBirds.length > 0}
            <div>
              <SettingsGroupLabel as="h3" class="mb-3">
                {t('analysis.gallery.categories.bird')}
              </SettingsGroupLabel>
              {@render galleryGrid(availableBirds, 'available')}
            </div>
          {/if}

          {#if availableBats.length > 0}
            <div>
              <SettingsGroupLabel as="h3" class="mb-3">
                {t('analysis.gallery.categories.bat')}
              </SettingsGroupLabel>
              {@render galleryGrid(availableBats, 'available')}
            </div>
          {/if}
        </div>
      {/if}

      <!-- Geomodels section -->
      {#if availableGeomodels.length > 0}
        <div class="space-y-4">
          <SettingsGroupLabel as="h2">
            {t('analysis.gallery.sections.geomodel')}
          </SettingsGroupLabel>
          {@render galleryGrid(availableGeomodels, 'available')}
        </div>
      {/if}

      {#if availableWildlife.length === 0 && availableBirds.length === 0 && availableBats.length === 0 && availableGeomodels.length === 0}
        <p class="py-8 text-center text-sm text-[var(--color-base-content)]/80">
          {t('analysis.gallery.noAvailableModels')}
        </p>
      {/if}
    {/if}
  </div>
{/snippet}

<!-- ── Main Content ──────────────────────────────────────────────────── -->
<main class="settings-page-content space-y-6" aria-label={t('analysis.title')}>
  <SettingsTabs tabs={pageTabs} bind:activeTab={pageTab} />
</main>

{#snippet licenseNote(text: string)}
  <div
    class="mt-4 flex items-start gap-2 rounded-lg bg-[var(--color-warning)]/10 p-3 text-sm"
    role="note"
  >
    <TriangleAlert class="h-4 w-4 shrink-0 mt-0.5 text-[var(--text-warning)]" aria-hidden="true" />
    <span class="text-[var(--color-base-content)]">{text}</span>
  </div>
{/snippet}

<!-- License Acceptance Dialog -->
<dialog
  bind:this={licenseDialogRef}
  class="m-auto w-full max-w-3xl rounded-xl border border-[var(--color-base-300)] bg-[var(--color-base-100)] p-0 shadow-xl backdrop:bg-black/50"
  aria-labelledby="license-dialog-title"
>
  {#if licenseModel}
    <div class="p-6">
      <h3 id="license-dialog-title" class="text-lg font-semibold text-[var(--color-base-content)]">
        {t('analysis.gallery.license.title')}
      </h3>
      {#if licenseChannelNotice}
        {@render licenseNote(licenseChannelNotice)}
      {/if}
      {#if licenseSupersededNotice}
        {@render licenseNote(licenseSupersededNotice)}
      {/if}
      <div class="mt-4 space-y-3">
        <table
          class="w-full overflow-hidden rounded-lg border-separate border-spacing-0 bg-[var(--color-base-200)] text-sm"
        >
          <tbody>
            <tr>
              <th
                scope="row"
                class="px-4 pt-4 pb-1 text-left font-normal align-top text-[var(--color-base-content)]/80"
              >
                {t('analysis.gallery.license.model')}
              </th>
              <td
                class="px-4 pt-4 pb-1 text-right align-top font-medium text-[var(--color-base-content)]"
              >
                {licenseModel.name}
              </td>
            </tr>
            <tr>
              <th
                scope="row"
                class="px-4 py-1 text-left font-normal align-top text-[var(--color-base-content)]/80"
              >
                {t('analysis.gallery.license.author')}
              </th>
              <td class="px-4 py-1 text-right align-top text-[var(--color-base-content)]">
                {licenseModel.author}
              </td>
            </tr>
            <tr>
              <th
                scope="row"
                class="px-4 py-1 text-left font-normal align-top text-[var(--color-base-content)]/80"
              >
                {t('analysis.gallery.license.license')}
              </th>
              <td class="px-4 py-1 text-right align-top text-[var(--color-base-content)]">
                {licenseModel.license}
              </td>
            </tr>
            <tr>
              <th
                scope="row"
                class="px-4 py-1 text-left font-normal align-top text-[var(--color-base-content)]/80"
              >
                {t('analysis.gallery.license.commercialUse')}
              </th>
              <td class="px-4 py-1 text-right align-top">
                {#if licenseModel.commercialUse}
                  <span class="inline-flex items-center gap-1 text-[var(--text-success)]">
                    <Shield class="size-3.5" />
                    {t('analysis.gallery.license.allowed')}
                  </span>
                {:else}
                  <span class="inline-flex items-center gap-1 text-[var(--text-warning)]">
                    <ShieldAlert class="size-3.5" />
                    {t('analysis.gallery.license.notAllowed')}
                  </span>
                {/if}
              </td>
            </tr>
            <tr>
              <th
                scope="row"
                class="px-4 pt-1 pb-4 text-left font-normal align-top text-[var(--color-base-content)]/80"
              >
                {t('analysis.gallery.license.downloadSize')}
              </th>
              <td class="px-4 pt-1 pb-4 text-right align-top text-[var(--color-base-content)]">
                {formatBytes(licenseDownloadSize)}
              </td>
            </tr>
          </tbody>
        </table>

        {#if licenseModel.variants && licenseModel.variants.length > 0}
          <ModelVariantPicker
            variants={licenseModel.variants}
            installedVariantId={licenseModel.installedVariantId}
            {selectedVariantId}
            activeRegionSlug={licenseRegionSlug}
            regionNames={regionNameMap}
            onSelect={id => (chosenVariantId = id)}
            idPrefix="license-variant"
          />
          <!-- Plain-language help for the precision jargon (FP32/FP16/INT8) and the
               Default-vs-Recommended distinction, for the non-technical audience. A
               native <details> is keyboard- and touch-accessible, unlike a
               hover-only tooltip. -->
          <details class="mt-2 text-xs text-[var(--color-base-content)]/70">
            <summary class="cursor-pointer hover:text-[var(--color-base-content)]">
              {t('analysis.gallery.variants.precisionInfo')}
            </summary>
            <p class="mt-1">{t('analysis.gallery.variants.precisionHelp')}</p>
          </details>
        {/if}

        {#if licenseBuildNotes}
          <div class="rounded-lg border border-[var(--color-base-300)] p-4 text-sm">
            <div class="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1">
              <h4 id={BUILD_NOTES_HEADING_ID} class="font-medium text-[var(--color-base-content)]">
                {t('analysis.gallery.buildNotes.heading', {
                  build: licenseBuildNotes.build,
                  version: licenseBuildNotes.version,
                })}
              </h4>
              <time
                datetime={licenseBuildNotes.date}
                class="text-xs text-[var(--color-base-content)]/80"
              >
                {t('analysis.gallery.buildNotes.released', {
                  date: formatDate(licenseBuildNotes.date),
                })}
              </time>
            </div>
            <!-- Focusable so keyboard users can scroll long notes. The region has a
                 bounded height, so the documents and the buttons below stay in reach;
                 it sits after the variant picker, so a pick that adds or removes it
                 does not push the picker down within the dialog's content. -->
            <!-- Keyed on the build, so picking a variant with other notes starts them
                 at the top instead of keeping the scroll position of the last ones. -->
            {#key `${licenseBuildNotes.version}:${licenseBuildNotes.build}`}
              <!-- svelte-ignore a11y_no_noninteractive_tabindex -->
              <div
                role="region"
                aria-labelledby={BUILD_NOTES_HEADING_ID}
                tabindex="0"
                class="mt-3 max-h-56 overflow-y-auto rounded-sm focus-visible:outline-2 focus-visible:outline-offset-2 focus-visible:outline-[var(--color-primary)]"
              >
                <ModelBuildNotes record={licenseBuildNotes} />
              </div>
            {/key}
          </div>
        {/if}

        {#if licenseDocuments.reference.length > 0}
          <div class="text-sm">
            <p class="font-medium text-[var(--color-base-content)]">
              {t('analysis.gallery.documents.heading')}
            </p>
            <ul class="mt-1 flex flex-wrap gap-x-4 gap-y-1">
              {#each licenseDocuments.reference as doc (`${doc.repo}:${doc.kind}`)}
                {@const label = documentKindLabel(doc.kind)}
                {@const href =
                  doc.url && validateProtocolURL(doc.url, DOCUMENT_LINK_PROTOCOLS) ? doc.url : null}
                <li>
                  {#if href}
                    <a {href} target="_blank" rel="noopener noreferrer" class={DOCUMENT_LINK_CLASS}>
                      {label}
                      <ExternalLink class="size-3.5" aria-hidden="true" />
                      <span class="sr-only">({t('common.aria.opensInNewTab')})</span>
                    </a>
                  {:else if doc.sha256}
                    {@const sha = doc.sha256}
                    {@const shown = licenseViewedSha === sha}
                    <button
                      type="button"
                      aria-expanded={shown}
                      aria-controls={LICENSE_DOCUMENT_TEXT_ID}
                      onclick={() => (licenseViewedSha = shown ? null : sha)}
                      class={DOCUMENT_LINK_CLASS}
                    >
                      {shown
                        ? t('analysis.gallery.documents.hide', { document: label })
                        : t('analysis.gallery.documents.view', { document: label })}
                    </button>
                  {:else}
                    <span class="text-[var(--color-base-content)]">{label}</span>
                  {/if}
                </li>
              {/each}
            </ul>
            <div id={LICENSE_DOCUMENT_TEXT_ID}>
              {#if licenseViewedDocument?.sha256}
                <ModelDocumentText
                  sha256={licenseViewedDocument.sha256}
                  label={documentKindLabel(licenseViewedDocument.kind)}
                  className="mt-2"
                />
              {/if}
            </div>
          </div>
        {/if}

        {#if !licenseModel.commercialUse}
          <div
            class="flex items-start gap-2 rounded-lg border border-[var(--color-warning)]/30 bg-[var(--color-warning)]/10 px-3 py-2.5 text-sm"
          >
            <ShieldAlert
              class="mt-0.5 size-4 shrink-0 text-[var(--text-warning)]"
              aria-hidden="true"
            />
            <p class="text-[var(--color-base-content)]">
              {t('analysis.gallery.license.nonCommercialWarning')}
            </p>
          </div>
        {/if}
      </div>

      {#if licenseNeedsAgreement}
        <p class="mt-4 text-sm text-[var(--color-base-content)]/80">
          {t('analysis.gallery.license.agreementNext')}
        </p>
      {/if}
      {#if installBlocked}
        <p id={INSTALL_BLOCKED_HELP_ID} class="mt-4 text-sm text-[var(--text-error)]" role="alert">
          {t('analysis.gallery.variants.incompatible')}
        </p>
      {/if}
      <div class="mt-6 flex justify-end gap-3">
        <button
          type="button"
          onclick={closeLicenseDialog}
          class="rounded-lg border border-[var(--color-base-300)] px-4 py-2 text-sm font-medium text-[var(--color-base-content)] hover:bg-[var(--color-base-200)] transition-colors"
        >
          {t('common.cancel')}
        </button>
        <button
          type="button"
          onclick={handleInstall}
          aria-disabled={installBlocked ? 'true' : undefined}
          aria-describedby={installBlocked ? INSTALL_BLOCKED_HELP_ID : undefined}
          title={installBlocked ? t('analysis.gallery.variants.incompatible') : undefined}
          class="inline-flex items-center gap-2 rounded-lg bg-[var(--color-primary)] px-4 py-2 text-sm font-medium text-[var(--color-primary-content)] hover:bg-[var(--color-primary-hover)] transition-colors aria-disabled:cursor-not-allowed aria-disabled:opacity-50 aria-disabled:hover:bg-[var(--color-primary)]"
        >
          {#if licenseNeedsAgreement}
            {t('analysis.gallery.license.continue')}
            <ArrowRight class="size-4" aria-hidden="true" />
          {:else}
            <Download class="size-4" />
            {t('analysis.gallery.license.acceptAndInstall')}
          {/if}
        </button>
      </div>
    </div>
  {/if}
</dialog>

<!-- Remove Confirmation Dialog -->
<dialog
  bind:this={removeDialogRef}
  class="m-auto rounded-xl border border-[var(--color-base-300)] bg-[var(--color-base-100)] p-0 shadow-xl backdrop:bg-black/50"
  aria-labelledby="remove-dialog-title"
>
  {#if removeConfirmModel}
    <div class="w-full max-w-md p-6">
      <div class="flex items-start gap-3">
        <div class="shrink-0 rounded-full bg-[var(--color-error)]/10 p-2">
          <AlertTriangle class="size-5 text-[var(--text-error)]" aria-hidden="true" />
        </div>
        <div>
          <h3
            id="remove-dialog-title"
            class="text-lg font-semibold text-[var(--color-base-content)]"
          >
            {t('analysis.gallery.removeDialog.title', { name: removeConfirmModel.name })}
          </h3>
          <p class="mt-2 text-sm text-[var(--color-base-content)]/80">
            {t('analysis.gallery.removeDialog.confirmation')}
          </p>
        </div>
      </div>

      <div class="mt-6 flex justify-end gap-3">
        <button
          type="button"
          onclick={closeRemoveDialog}
          class="rounded-lg border border-[var(--color-base-300)] px-4 py-2 text-sm font-medium text-[var(--color-base-content)] hover:bg-[var(--color-base-200)] transition-colors"
        >
          {t('common.cancel')}
        </button>
        <button
          type="button"
          onclick={handleUninstall}
          class="inline-flex items-center gap-2 rounded-lg bg-[var(--color-error)] px-4 py-2 text-sm font-medium text-[var(--color-error-content)] hover:bg-[var(--color-error-hover)] transition-colors"
        >
          <Trash2 class="size-4" />
          {t('analysis.gallery.remove')}
        </button>
      </div>
    </div>
  {/if}
</dialog>

<!-- Optimize Review Dialog -->
<OptimizeReviewDialog
  open={optimizeReviewOpen}
  {offers}
  regionNames={regionNameMap}
  inFlight={galleryActionInFlight}
  applyingId={optimizeApplyingId}
  appliedIds={appliedOptimizeIds}
  failedIds={failedOptimizeIds}
  onApply={applyOffer}
  onApplyAll={applyAllOffers}
  onClose={closeOptimizeReview}
/>

<!-- Document agreement step of an install, reinstall or swap -->
<ModelAgreementDialog
  open={agreementRequest !== null}
  modelName={agreementRequest?.modelName ?? ''}
  documents={agreementRequest?.documents ?? []}
  onAgree={handleAgreementAccept}
  onCancel={handleAgreementCancel}
/>

<!-- Range Filter Species Modal -->
{#if rangeFilterState.showModal}
  <div
    bind:this={rangeDialogElement}
    class="fixed inset-0 bg-black/50 flex items-center justify-center backdrop-blur-sm"
    style:z-index="9999"
    role="dialog"
    aria-modal="true"
    aria-labelledby={RANGE_DIALOG_TITLE_ID}
    tabindex="-1"
    onclick={e => e.target === e.currentTarget && (rangeFilterState.showModal = false)}
    onkeydown={e => e.key === 'Escape' && (rangeFilterState.showModal = false)}
  >
    <div
      class="bg-[var(--color-base-100)] rounded-2xl p-6 max-w-4xl max-h-[80vh] overflow-hidden flex flex-col shadow-2xl"
      role="document"
    >
      <div class="flex justify-between items-center mb-4">
        <h3 id={RANGE_DIALOG_TITLE_ID} class="text-xl font-semibold">
          {t('settings.main.sections.rangeFilter.modal.title')}
        </h3>
        <button
          type="button"
          class="inline-flex items-center justify-center w-8 h-8 rounded-full bg-transparent hover:bg-black/5 dark:hover:bg-white/10 transition-colors"
          aria-label={t('common.aria.closeModal')}
          onclick={() => (rangeFilterState.showModal = false)}
        >
          <X class="size-5" />
        </button>
      </div>

      <div class="mb-4 p-3 bg-[var(--color-base-200)]/50 rounded-lg">
        <div class="grid grid-cols-2 md:grid-cols-4 gap-4 text-sm">
          <div>
            <span class="text-[var(--color-base-content)] opacity-60">
              {t('settings.main.sections.rangeFilter.modal.speciesCount')}
            </span>
            <span class="font-medium ml-1">{rangeFilterState.speciesCount}</span>
          </div>
          <div>
            <span class="text-[var(--color-base-content)] opacity-60">
              {t('settings.main.sections.rangeFilter.modal.threshold')}
            </span>
            <span class="font-medium ml-1">{birdnet?.rangeFilter?.threshold}</span>
          </div>
          <div>
            <span class="text-[var(--color-base-content)] opacity-60">
              {t('settings.main.sections.rangeFilter.modal.latitude')}
            </span>
            <span class="font-medium ml-1">{birdnet?.latitude}</span>
          </div>
          <div>
            <span class="text-[var(--color-base-content)] opacity-60">
              {t('settings.main.sections.rangeFilter.modal.longitude')}
            </span>
            <span class="font-medium ml-1">{birdnet?.longitude}</span>
          </div>
        </div>
      </div>

      {#if rangeFilterState.error}
        <div
          class="flex items-start gap-3 p-4 rounded-lg mb-4 bg-[color-mix(in_srgb,var(--color-error)_15%,transparent)] text-[var(--text-error)]"
          role="alert"
        >
          <XCircle class="size-5 shrink-0" aria-hidden="true" />
          <span>{rangeFilterState.error}</span>
          <button
            type="button"
            class="ml-auto inline-flex items-center justify-center p-1.5 rounded-md bg-transparent hover:bg-black/5 dark:hover:bg-white/5 transition-colors"
            aria-label={t('common.aria.dismissAlert')}
            onclick={() => (rangeFilterState.error = null)}
          >
            <X class="size-4" aria-hidden="true" />
          </button>
        </div>
      {/if}

      <div class="flex-1 overflow-auto">
        {#if rangeFilterState.loading}
          <div class="text-center py-12">
            <LoadingSpinner size="lg" aria-hidden="true" />
            <p class="mt-3 text-[var(--color-base-content)] opacity-90">
              {t('settings.main.sections.rangeFilter.modal.loadingSpecies')}
            </p>
          </div>
        {:else if rangeFilterState.species.length > 0}
          <div class="grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-2">
            {#each rangeFilterState.species as species, index (`${species.scientificName}_${species.commonName}_${index}`)}
              <div class="p-3 rounded-lg hover:bg-[var(--color-base-200)]/50 transition-colors">
                <div class="font-medium">{species.commonName}</div>
                <div class="text-sm text-[var(--color-base-content)] opacity-60 italic">
                  {species.scientificName}
                </div>
              </div>
            {/each}
          </div>
        {:else}
          <div class="text-center py-12 text-[var(--color-base-content)] opacity-60">
            {t('settings.main.sections.rangeFilter.modal.noSpeciesFound')}
          </div>
        {/if}
      </div>

      <div
        class="flex justify-between items-center mt-4 pt-4 border-t border-[var(--color-base-200)]"
      >
        <button
          type="button"
          class="inline-flex items-center justify-center gap-2 h-8 px-3 text-sm font-medium rounded-lg bg-[var(--color-primary)] text-[var(--color-primary-content)] hover:not-disabled:bg-[var(--color-primary-hover)] focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-primary)] focus-visible:ring-offset-2 transition-colors disabled:opacity-50 disabled:cursor-not-allowed"
          onclick={downloadSpeciesCSV}
          disabled={rangeFilterState.loading ||
            rangeFilterState.downloading ||
            !rangeFilterState.speciesCount}
        >
          <Download class="size-4" />
          {t('analytics.filters.exportCsv')}
        </button>
        <button
          type="button"
          class="inline-flex items-center justify-center h-10 px-4 text-sm font-medium rounded-lg border border-[var(--color-base-content)]/30 bg-transparent hover:bg-black/5 dark:hover:bg-white/10 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-[var(--color-primary)] focus-visible:ring-offset-2 transition-colors"
          onclick={() => (rangeFilterState.showModal = false)}
        >
          {t('settings.main.sections.rangeFilter.modal.close')}
        </button>
      </div>
    </div>
  </div>
{/if}
