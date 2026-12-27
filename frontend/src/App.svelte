<script lang="ts">
  import { onMount, untrack } from 'svelte';
  import Button from './lib/desktop/components/ui/Button.svelte';
  import LoadingSpinner from './lib/desktop/components/ui/LoadingSpinner.svelte';
  import RootLayout from './lib/desktop/layouts/RootLayout.svelte';
  import DashboardPage from './lib/desktop/features/dashboard/pages/DashboardPage.svelte'; // Keep dashboard for initial load
  import LoginModal from './lib/desktop/components/modals/LoginModal.svelte';
  import ConfirmModal from './lib/desktop/components/modals/ConfirmModal.svelte';
  import type { Component } from 'svelte';
  import { getLogger } from './lib/utils/logger';
  import { createSafeMap } from './lib/utils/security';
  import { sseNotifications } from './lib/stores/sseNotifications'; // Initialize SSE toast handler
  import { t, getLocale } from './lib/i18n';
  import {
    loadDictionary,
    PER_VISITOR_SPECIES_LOCALE_ENABLED,
  } from './lib/stores/speciesDictionary.svelte';
  import {
    appState,
    initApp,
    MAX_RETRIES,
    getSpeciesDictVersion,
  } from './lib/stores/appState.svelte';
  import { navigation } from './lib/stores/navigation.svelte';
  import { unsavedChanges } from './lib/stores/unsavedChanges.svelte';
  import { buildAppUrl } from './lib/utils/urlHelpers';
  import { resolveLoginRedirect, DEFAULT_LOGIN_TARGET } from './lib/utils/loginRedirect';
  import { resolveAnalyticsRedirect } from './lib/desktop/features/analytics/registry/analyticsRouting';
  // Type-only import (erased at build time, so GenericErrorPage stays lazily loaded via
  // dynamic import below) used to type the dynamic component precisely instead of `any`.
  import type GenericErrorPageComponent from './lib/desktop/views/GenericErrorPage.svelte';
  import { resolveSettingsAlias } from './lib/utils/settingsAlias';
  import { settingsActions } from './lib/stores/settings.js';
  import { activateWatchdog } from './lib/stores/connectionState.svelte';
  import WizardDialog from './lib/desktop/features/wizard/WizardDialog.svelte';
  import {
    wizardState,
    WIZARD_DISMISSED_VERSION_KEY,
  } from './lib/desktop/features/wizard/wizardState.svelte';
  import {
    resolveWizardLaunch,
    type SettingsLoadState,
  } from './lib/desktop/features/wizard/wizardLaunch';

  const logger = getLogger('app');

  // The brand is not translated, so it is not an i18n key.
  const APP_NAME = 'BirdNET-Go';
  const SETTINGS_TITLE_KEY = 'navigation.settings';
  const LOGIN_TITLE_KEY = 'auth.loginTitle';
  const TITLE_SEPARATOR = ' - ';

  /**
   * Client-side navigation function.
   * Updates URL via History API. Route handling is triggered reactively
   * by the $effect watching navigation.currentPath.
   */
  function navigate(url: string): void {
    navigation.navigate(url);
  }

  // Dynamic imports for heavy pages - properly typed component references
  let SummaryPage = $state<Component | null>(null);
  let ActivityPage = $state<Component | null>(null);
  let TrendsPage = $state<Component | null>(null);
  let BiodiversityPage = $state<Component | null>(null);
  let NocturnalPage = $state<Component | null>(null);
  let WeatherPage = $state<Component | null>(null);
  let SoundscapePage = $state<Component | null>(null);
  let ReviewPage = $state<Component | null>(null);
  let Species = $state<Component | null>(null);
  let Search = $state<Component | null>(null);
  let About = $state<Component | null>(null);
  let Help = $state<Component | null>(null);
  let ReportBug = $state<Component | null>(null);
  let SystemHealth = $state<Component | null>(null);
  let System = $state<Component | null>(null);
  let Settings = $state<Component | null>(null);
  let Notifications = $state<Component | null>(null);
  let Detections = $state<Component | null>(null);
  let DetectionDetail = $state<Component | null>(null);
  let ErrorPage = $state<Component | null>(null);
  let ServerErrorPage = $state<Component | null>(null);
  let LiveStream = $state<Component | null>(null);
  let GenericErrorPage = $state<typeof GenericErrorPageComponent | null>(null);

  let currentRoute = $state<string>('');
  let currentPage = $state<string>('');
  let pageTitleKey = $state<string>('navigation.dashboard');
  let loadingComponent = $state<boolean>(false);

  // Track the last path we routed to, to avoid duplicate routing
  let lastRoutedPath = $state<string | null>(null);

  // Derived translated title - automatically updates when language changes
  let pageTitle = $derived(t(pageTitleKey));
  let dynamicErrorCode = $state<string | null>(null);
  let detectionId = $state<string | null>(null);

  // Configuration derived from centralized appState
  let securityEnabled = $derived(appState.security.enabled);
  let accessAllowed = $derived(appState.security.accessAllowed);
  let privateMode = $derived(appState.security.privateMode);
  let version = $derived(appState.version);
  let authConfig = $derived(appState.security.authConfig);

  // When PrivateMode is enabled and the user is not authenticated, render
  // only a full-screen login form. The SPA shell loads at any /ui/* route
  // (those routes are publicly served) but the user cannot reach any data
  // or controls until they log in. The data layer is enforced server-side.
  let requireLogin = $derived(privateMode && securityEnabled && !accessAllowed);

  // After login, send the user back to the page they originally requested.
  // Reading navigation.currentPath makes this $derived re-evaluate on every
  // client-side route change so the redirect target always reflects the
  // current view (which is what the user expects when they log in mid-session).
  // buildAppUrl adds the reverse-proxy prefix: LoginModal strips the prefixed UI base
  // from this value, and the backend adds the base back.
  let postLoginRedirect = $derived.by(() => {
    const path = buildAppUrl(navigation.currentPath || '/ui/');
    if (typeof window !== 'undefined') {
      return path + window.location.search;
    }
    return path;
  });

  // The login route (/ui/login) shows the same full-screen login form as private mode
  // to a visitor who is not allowed in. The backend sends logged-out visitors of
  // protected pages to /login?redirect=<page>, which the navigation store's `/ui` prefixing
  // turns into this route; the form returns to the page after a password login. A visitor
  // who is already allowed goes straight to that target.
  let loginRouteActive = $derived(currentRoute === 'login' && securityEnabled && !accessAllowed);
  // The validated post-login page (unprefixed); only meaningful on the login route.
  let loginTarget = $derived(
    currentRoute === 'login' ? resolveLoginRedirect(navigation.currentSearch) : DEFAULT_LOGIN_TARGET
  );
  let loginRedirectUrl = $derived(
    currentRoute === 'login' ? buildAppUrl(loginTarget) : postLoginRedirect
  );

  // App initialization state
  let appInitialized = $derived(appState.initialized);

  // Outcome of the settings load started at app init; gates the onboarding wizard
  let settingsLoad = $state<SettingsLoadState>('pending');
  let appLoading = $derived(appState.loading);
  let appError = $derived(appState.error);

  // The single writer of document.title: "<Page> - BirdNET-Go". The precedence mirrors the
  // template: while loading only the app name shows, then the login screen, then an init error
  // (app name only). A settings section adds Settings after the section and a generic error page
  // puts its code in front. A title that equals its key has no translation, so it is dropped.
  let documentTitle = $derived.by(() => {
    if (appLoading || (!appInitialized && !appError)) return APP_NAME;
    const showsLogin = requireLogin || loginRouteActive;
    if (appError && !showsLogin) return APP_NAME;
    const page = translated(showsLogin ? LOGIN_TITLE_KEY : pageTitleKey);
    if (!page) return APP_NAME;
    // The generic error page shows its code, so the tab carries it too.
    const code = !showsLogin && currentRoute === 'error-generic' ? dynamicErrorCode : null;
    // A settings section is named after the section only, so the tab says it is part of Settings.
    const inSettings =
      !showsLogin && currentRoute === 'settings' && pageTitleKey !== SETTINGS_TITLE_KEY;
    const parts = [code, page, inSettings ? translated(SETTINGS_TITLE_KEY) : null, APP_NAME];
    return parts.filter(Boolean).join(TITLE_SEPARATOR);
  });

  // The translation of a key, or null when it has none (the lookup returns the key itself).
  function translated(key: string): string | null {
    const value = t(key);
    return value && value !== key ? value : null;
  }

  // Route configuration for better maintainability
  interface RouteConfig {
    route: string;
    page: string;
    titleKey: string;
    component: string;
  }

  const routeConfigs: RouteConfig[] = [
    { route: 'login', page: 'login', titleKey: LOGIN_TITLE_KEY, component: '' },
    { route: 'dashboard', page: 'dashboard', titleKey: 'navigation.dashboard', component: '' },
    {
      route: 'live-stream',
      page: 'live-stream',
      titleKey: 'spectrogram.page.title',
      component: 'live-stream',
    },
    {
      route: 'notifications',
      page: 'notifications',
      titleKey: 'navigation.notifications',
      component: 'notifications',
    },
    {
      route: 'species',
      page: 'analytics/species',
      titleKey: 'pageTitle.speciesAnalytics',
      component: 'species',
    },
    {
      route: 'analytics-summary',
      page: 'analytics/summary',
      titleKey: 'pageTitle.analyticsSummary',
      component: 'analytics-summary',
    },
    {
      route: 'analytics-activity',
      page: 'analytics/activity',
      titleKey: 'pageTitle.analyticsActivity',
      component: 'analytics-activity',
    },
    {
      route: 'analytics-trends',
      page: 'analytics/trends',
      titleKey: 'pageTitle.analyticsTrends',
      component: 'analytics-trends',
    },
    {
      route: 'analytics-biodiversity',
      page: 'analytics/biodiversity',
      titleKey: 'pageTitle.analyticsBiodiversity',
      component: 'analytics-biodiversity',
    },
    {
      route: 'analytics-nocturnal',
      page: 'analytics/nocturnal',
      titleKey: 'pageTitle.analyticsNocturnal',
      component: 'analytics-nocturnal',
    },
    {
      route: 'analytics-weather',
      page: 'analytics/weather',
      titleKey: 'pageTitle.analyticsWeather',
      component: 'analytics-weather',
    },
    {
      route: 'analytics-soundscape',
      page: 'analytics/soundscape',
      titleKey: 'pageTitle.analyticsSoundscape',
      component: 'analytics-soundscape',
    },
    {
      route: 'analytics-review',
      page: 'analytics/review',
      titleKey: 'pageTitle.analyticsReview',
      component: 'analytics-review',
    },
    { route: 'search', page: 'search', titleKey: 'navigation.search', component: 'search' },
    {
      route: 'detections',
      page: 'detections',
      titleKey: 'navigation.detections',
      component: 'detections',
    },
    {
      route: 'detection-detail',
      page: 'detection-detail',
      titleKey: 'pageTitle.detectionDetails',
      component: 'detection-detail',
    },
    { route: 'about', page: 'about', titleKey: 'navigation.about', component: 'about' },
    { route: 'help', page: 'help', titleKey: 'navigation.helpAndSupport', component: 'help' },
    {
      route: 'report-bug',
      page: 'help/report-bug',
      titleKey: 'navigation.reportBug',
      component: 'report-bug',
    },
    { route: 'system', page: 'system', titleKey: 'navigation.system', component: 'system' },
    {
      route: 'system-health',
      page: 'system/health',
      titleKey: 'health.title',
      component: 'system-health',
    },
    { route: 'settings', page: 'settings', titleKey: SETTINGS_TITLE_KEY, component: 'settings' },
  ];

  // Settings subpage title keys
  const settingsSubpages: Record<string, string> = {
    '/analysis': 'settings.sections.analysis',
    '/gpu': 'settings.sections.gpu',
    '/main': 'settings.sections.node',
    '/userinterface': 'settings.sections.userinterface',
    '/audio': 'settings.sections.audio',
    '/detectionfilters': 'settings.sections.filters',
    '/integrations': 'settings.sections.integration',
    '/security': 'settings.sections.security',
    '/species': 'settings.sections.species',
    '/notifications': 'settings.sections.notifications',
    '/support': 'settings.sections.support',
  };

  // System subpage title keys
  const systemSubpages: Record<string, string> = {
    '/database': 'system.sections.database',
    '/terminal': 'system.sections.terminal',
    '/inference': 'system.sections.inference',
    '/import-export': 'system.sections.importExport',
  };

  // Dynamic import helper
  async function loadComponent(route: string): Promise<void> {
    if (loadingComponent) return;
    loadingComponent = true;

    try {
      switch (route) {
        case 'live-stream':
          if (!LiveStream) {
            const module =
              await import('./lib/desktop/features/live-stream/pages/LiveStreamPage.svelte');
            LiveStream = module.default;
          }
          break;
        case 'analytics-summary':
          if (!SummaryPage) {
            const module =
              await import('./lib/desktop/features/analytics/pages/SummaryPage.svelte');
            SummaryPage = module.default;
          }
          break;
        case 'analytics-activity':
          if (!ActivityPage) {
            const module =
              await import('./lib/desktop/features/analytics/pages/ActivityPage.svelte');
            ActivityPage = module.default;
          }
          break;
        case 'analytics-trends':
          if (!TrendsPage) {
            const module = await import('./lib/desktop/features/analytics/pages/TrendsPage.svelte');
            TrendsPage = module.default;
          }
          break;
        case 'analytics-biodiversity':
          if (!BiodiversityPage) {
            const module =
              await import('./lib/desktop/features/analytics/pages/BiodiversityPage.svelte');
            BiodiversityPage = module.default;
          }
          break;
        case 'analytics-nocturnal':
          if (!NocturnalPage) {
            const module =
              await import('./lib/desktop/features/analytics/pages/NocturnalPage.svelte');
            NocturnalPage = module.default;
          }
          break;
        case 'analytics-weather':
          if (!WeatherPage) {
            const module =
              await import('./lib/desktop/features/analytics/pages/WeatherPage.svelte');
            WeatherPage = module.default;
          }
          break;
        case 'analytics-soundscape':
          if (!SoundscapePage) {
            const module =
              await import('./lib/desktop/features/analytics/pages/SoundscapePage.svelte');
            SoundscapePage = module.default;
          }
          break;
        case 'analytics-review':
          if (!ReviewPage) {
            const module = await import('./lib/desktop/features/analytics/pages/ReviewPage.svelte');
            ReviewPage = module.default;
          }
          break;
        case 'species':
          if (!Species) {
            const module = await import('./lib/desktop/features/analytics/pages/Species.svelte');
            Species = module.default;
          }
          break;
        case 'search':
          if (!Search) {
            const module = await import('./lib/desktop/views/Search.svelte');
            Search = module.default;
          }
          break;
        case 'about':
          if (!About) {
            const module = await import('./lib/desktop/views/About.svelte');
            About = module.default;
          }
          break;
        case 'help':
          if (!Help) {
            const module = await import('./lib/desktop/views/Help.svelte');
            Help = module.default;
          }
          break;
        case 'report-bug':
          if (!ReportBug) {
            const module = await import('./lib/desktop/views/ReportBug.svelte');
            ReportBug = module.default;
          }
          break;
        case 'system-health':
          if (!SystemHealth) {
            const module = await import('./lib/desktop/views/SystemHealth.svelte');
            SystemHealth = module.default;
          }
          break;
        case 'system':
          if (!System) {
            const module = await import('./lib/desktop/views/System.svelte');
            System = module.default;
          }
          break;
        case 'settings':
          if (!Settings) {
            const module = await import('./lib/desktop/views/Settings.svelte');
            Settings = module.default;
          }
          break;
        case 'notifications':
          if (!Notifications) {
            const module = await import('./lib/desktop/views/Notifications.svelte');
            Notifications = module.default;
          }
          break;
        case 'detections':
          if (!Detections) {
            const module = await import('./lib/desktop/views/Detections.svelte');
            Detections = module.default;
          }
          break;
        case 'detection-detail':
          if (!DetectionDetail) {
            const module = await import('./lib/desktop/views/DetectionDetail.svelte');
            DetectionDetail = module.default;
          }
          break;
        case 'error-404':
          if (!ErrorPage) {
            const module = await import('./lib/desktop/views/ErrorPage.svelte');
            ErrorPage = module.default;
          }
          break;
        case 'error-500':
          if (!ServerErrorPage) {
            const module = await import('./lib/desktop/views/ServerErrorPage.svelte');
            ServerErrorPage = module.default;
          }
          break;
        case 'error-generic':
          if (!GenericErrorPage) {
            const module = await import('./lib/desktop/views/GenericErrorPage.svelte');
            GenericErrorPage = module.default;
          }
          break;
      }
    } catch (error) {
      logger.error(`Failed to load component for route "${route}"`, error, {
        component: 'App',
        action: 'loadComponent',
        route,
      });
      // Fall back to generic error page on component load failure
      currentRoute = 'error-generic';
      currentPage = 'error-generic';
      pageTitleKey = 'pageTitle.componentError';
      dynamicErrorCode = '500';
      // Try to load the generic error component if it hasn't been loaded yet
      if (!GenericErrorPage) {
        try {
          const module = await import('./lib/desktop/views/GenericErrorPage.svelte');
          GenericErrorPage = module.default;
        } catch (fallbackError) {
          logger.error('Failed to load fallback error component', fallbackError, {
            component: 'App',
            action: 'loadFallbackError',
          });
        }
      }
    } finally {
      loadingComponent = false;
    }
  }

  // Helper function to safely find route configs
  function findRouteConfig(route: string): RouteConfig | undefined {
    return routeConfigs.find(r => r.route === route);
  }

  // Build UI paths immune to nginx sub_filter text rewriting.
  // sub_filter rewrites quoted strings like '/ui/...' but can't match array joins.
  function uiPath(...segments: string[]): string {
    return ['', 'ui', ...segments].join('/');
  }

  // Regex patterns for prefix matching (immune to sub_filter)
  const UI_DETECTIONS_PREFIX_RE = /^\/ui\/detections\//;
  const UI_SYSTEM_PREFIX_RE = /^\/ui\/system\//;
  const UI_SETTINGS_PREFIX_RE = /^\/ui\/settings\//;

  // Route path to config mapping - using Map for safe lookups.
  // Keys use computed uiPath() to avoid sub_filter corruption.
  const pathToRouteMap = createSafeMap<RouteConfig | undefined>({
    '/': findRouteConfig('dashboard'),
    [uiPath() + '/']: findRouteConfig('dashboard'),
    [uiPath()]: findRouteConfig('dashboard'),
    [uiPath('dashboard')]: findRouteConfig('dashboard'),
    [uiPath('login')]: findRouteConfig('login'),
    [uiPath('live-stream')]: findRouteConfig('live-stream'),
    [uiPath('notifications')]: findRouteConfig('notifications'),
    // Fallbacks if handleRouting's redirect does not fire (e.g. an aggressive
    // sub_filter proxy rewrite that corrupts the literal path before handleRouting
    // runs, or SSR). The normal flow never reaches these entries directly: the bare
    // hub redirects to summary and the retired /advanced path redirects to activity.
    [uiPath('analytics')]: findRouteConfig('analytics-summary'),
    [uiPath('analytics', 'advanced')]: findRouteConfig('analytics-activity'),
    [uiPath('analytics', 'species')]: findRouteConfig('species'),
    [uiPath('analytics', 'summary')]: findRouteConfig('analytics-summary'),
    [uiPath('analytics', 'activity')]: findRouteConfig('analytics-activity'),
    [uiPath('analytics', 'trends')]: findRouteConfig('analytics-trends'),
    [uiPath('analytics', 'biodiversity')]: findRouteConfig('analytics-biodiversity'),
    [uiPath('analytics', 'nocturnal')]: findRouteConfig('analytics-nocturnal'),
    [uiPath('analytics', 'weather')]: findRouteConfig('analytics-weather'),
    [uiPath('analytics', 'soundscape')]: findRouteConfig('analytics-soundscape'),
    [uiPath('analytics', 'review')]: findRouteConfig('analytics-review'),
    [uiPath('search')]: findRouteConfig('search'),
    [uiPath('detections')]: findRouteConfig('detections'),
    [uiPath('about')]: findRouteConfig('about'),
    [uiPath('help')]: findRouteConfig('help'),
    [uiPath('help', 'report-bug')]: findRouteConfig('report-bug'),
    [uiPath('system')]: findRouteConfig('system'),
    [uiPath('system', 'health')]: findRouteConfig('system-health'),
    [uiPath('settings')]: findRouteConfig('settings'),
  });

  /**
   * Handles routing for sections with subpages (e.g., system, settings).
   * Finds the route config, sets the current route/page/title, and loads the component.
   * Falls back to a 404 error page if the route config is not found.
   */
  function handleSubpageRouting(
    path: string,
    routeName: string,
    subpagesMap: Record<string, string>,
    errorTitleKey: string
  ): void {
    const config = findRouteConfig(routeName);
    if (config) {
      currentRoute = config.route;
      currentPage = config.page;
      pageTitleKey = config.titleKey;

      for (const [subpath, titleKey] of Object.entries(subpagesMap)) {
        if (path.endsWith(subpath)) {
          pageTitleKey = titleKey;
          break;
        }
      }

      if (config.component) {
        loadComponent(config.component);
      }
    } else {
      currentRoute = 'error-404';
      currentPage = 'error-404';
      pageTitleKey = errorTitleKey;
      loadComponent('error-404');
    }
  }

  function handleRouting(path: string): void {
    // The title must match the section Settings.svelte renders for bare settings.
    path = resolveSettingsAlias(path);

    // Analytics routes: redirect the bare hub, the retired /advanced path, and
    // legacy ?tab= deep links onto the per-view routes (single hop), preserving
    // other query params. resolveAnalyticsRedirect returns null when canonical.
    const analyticsRedirect = resolveAnalyticsRedirect(
      path,
      typeof window !== 'undefined' ? window.location.search : ''
    );
    if (analyticsRedirect) {
      navigation.redirect(analyticsRedirect);
      return;
    }

    // Special handling for detection detail pages
    if (UI_DETECTIONS_PREFIX_RE.test(path) && path.split('/').length > 3) {
      const pathParts = path.split('/');
      const id = pathParts[3];
      if (id && !isNaN(Number(id))) {
        detectionId = id;
        currentRoute = 'detection-detail';
        currentPage = 'detection-detail';
        pageTitleKey = 'pageTitle.detectionDetails';
        loadComponent('detection-detail');
        return;
      }
    }

    // Handle system and settings subpages
    if (UI_SYSTEM_PREFIX_RE.test(path)) {
      const exactMatch = pathToRouteMap.get(path);
      if (exactMatch) {
        currentRoute = exactMatch.route;
        currentPage = exactMatch.page;
        pageTitleKey = exactMatch.titleKey;
        if (exactMatch.component) loadComponent(exactMatch.component);
        return;
      }
      handleSubpageRouting(path, 'system', systemSubpages, 'pageTitle.systemNotAvailable');
      return;
    }

    if (UI_SETTINGS_PREFIX_RE.test(path)) {
      handleSubpageRouting(path, 'settings', settingsSubpages, 'pageTitle.settingsNotAvailable');
      return;
    }

    // Normal route lookup - using Map.get() for safe access
    const routeConfig = pathToRouteMap.get(path);
    if (routeConfig) {
      currentRoute = routeConfig.route;
      currentPage = routeConfig.page;
      pageTitleKey = routeConfig.titleKey;

      if (routeConfig.component) {
        loadComponent(routeConfig.component);
      }
      return;
    }

    // Handle error pages or unknown routes
    const urlParams = new URLSearchParams(window.location.search);
    const errorCode = urlParams.get('error');

    if (errorCode === '404') {
      currentRoute = 'error-404';
      currentPage = 'error-404';
      pageTitleKey = 'pageTitle.pageNotFound';
      loadComponent('error-404');
    } else if (errorCode === '500') {
      currentRoute = 'error-500';
      currentPage = 'error-500';
      pageTitleKey = 'pageTitle.serverError';
      loadComponent('error-500');
    } else if (errorCode) {
      currentRoute = 'error-generic';
      currentPage = 'error-generic';
      // For dynamic error titles from URL, we use a generic error key
      pageTitleKey = 'common.error';
      // errorCode is already truthy in this branch, so no '500' fallback is needed.
      dynamicErrorCode = errorCode;
      loadComponent('error-generic');
    } else {
      // Unknown route, default to 404
      currentRoute = 'error-404';
      currentPage = 'error-404';
      pageTitleKey = 'pageTitle.pageNotFound';
      loadComponent('error-404');
    }
  }

  onMount(async () => {
    // Initialize application configuration from API with retry logic
    const success = await initApp();

    if (!success) {
      // Fatal initialization error - appState.error will contain the message
      logger.error('App initialization failed after all retries', {
        error: appState.error,
      });
      // The template will show the error page based on appError state
      return;
    }

    // Ensure SSE notifications manager is connected (it auto-connects on import)
    // This prevents tree-shaking and ensures toast messages work properly
    if (sseNotifications) {
      logger.debug('SSE notifications manager initialized');
    }

    // Activate connection watchdog now that app is initialized
    activateWatchdog();

    // Load settings at app startup so they are available on any page the user navigates to
    // first (e.g. System → Terminal) without requiring a visit to the Settings page.
    // Skip when authentication is required but not yet provided to avoid 401 console errors.
    // The onboarding wizard saves settings, so it launches only once this load resolved.
    if (!securityEnabled || accessAllowed) {
      settingsActions
        .loadSettings()
        .then(() => {
          settingsLoad = 'loaded';
        })
        .catch(err => {
          settingsLoad = 'failed';
          logger.error('Failed to load settings on app init', err);
        });
    } else {
      settingsLoad = 'skipped';
    }

    // Initial routing is handled by the reactive $effect below when appInitialized becomes true
  });

  // Reactive routing: automatically handle route changes when navigation.currentPath updates.
  // This handles both initial routing (when appInitialized becomes true) and subsequent
  // navigation from any component calling navigation.navigate().
  $effect(() => {
    const currentPath = navigation.currentPath;

    // Skip if app isn't initialized yet
    if (!appInitialized) return;

    // Skip if we already routed to this path (prevents duplicate routing)
    if (currentPath === lastRoutedPath) return;

    lastRoutedPath = currentPath;
    handleRouting(currentPath);
  });

  // A visitor who is already allowed has nothing to do on the login route: send them to
  // the requested page. Keyed on the route and the access state, so it also covers access
  // changing while the route is shown. The replace keeps Back from returning here. The
  // target is read untracked: the redirect itself changes it, and must not run this again.
  $effect(() => {
    if (currentRoute !== 'login' || loginRouteActive) return;
    const target = untrack(() => loginTarget);
    navigation.redirect(target);
  });

  // Wizard trigger: launch after first route loads. Onboarding also waits for the
  // App's settings load (see resolveWizardLaunch), so the effect re-runs when
  // settingsLoad changes.
  let wizardChecked = $state(false);
  $effect(() => {
    if (!appInitialized || loadingComponent || wizardChecked) return;
    if (appState.freshInstall && settingsLoad === 'pending') return;

    // Check localStorage dismissal before any wizard flow. This covers the case
    // where the server-side dismiss failed (e.g. 401 when not authenticated) but
    // the client-side fallback persisted the dismissal.
    let dismissedVersion: string | null = null;
    try {
      dismissedVersion = localStorage.getItem(WIZARD_DISMISSED_VERSION_KEY);
    } catch {
      // localStorage unavailable (private browsing, etc.)
    }

    const decision = resolveWizardLaunch({
      dismissedVersion,
      version: appState.version,
      freshInstall: appState.freshInstall,
      newVersion: appState.newVersion,
      settingsLoad,
    });
    if (decision === 'wait') return;
    wizardChecked = true;

    if (decision === 'onboarding') {
      wizardState.launch('onboarding', {
        currentVersion: appState.version,
      });
    } else if (decision === 'whats-new') {
      wizardState.launch('whats-new', {
        previousVersion: appState.previousVersion ?? undefined,
        currentVersion: appState.version,
      });
      // If no changelog steps matched (e.g., pre-wizard install with empty
      // previousVersion), auto-dismiss to prevent repeated triggering on reload
      if (!wizardState.isActive) {
        wizardState.dismissOnly(appState.version);
      }
    }
  });

  // Load the per-visitor species-name display dictionary on first paint and
  // refetch whenever the UI locale changes. getLocale() reads reactive state, so
  // reading it here re-runs the effect on locale switch. Fire-and-forget: the
  // dashboard falls back to server-provided common names until this resolves.
  //
  // PARKED behind PER_VISITOR_SPECIES_LOCALE_ENABLED: while off, we never fetch
  // the dictionary, so species names follow the server-side species language
  // (settings.BirdNET.Locale) instead of the visitor's UI locale.
  $effect(() => {
    if (!PER_VISITOR_SPECIES_LOCALE_ENABLED) return;
    const locale = getLocale();
    // Read the version so the effect re-runs once app config populates it, fetching
    // the content-addressed URL instead of staying on the unversioned (short-cache) one.
    getSpeciesDictVersion();
    loadDictionary(locale).catch(err => {
      logger.error('Failed to load species dictionary', err, { locale });
    });
  });

  // Use $effect for browser back/forward navigation with automatic cleanup
  $effect(() => {
    const handlePopState = (event: Event) => {
      // The reactive routing effect above will handle the actual routing
      // when navigation.currentPath updates. A pop held for the unsaved-changes prompt is
      // stopped here, so route pages' own popstate listeners never see it.
      if (!navigation.handlePopState()) event.stopImmediatePropagation();
    };

    // Capture phase: runs before the listeners route pages add on window.
    window.addEventListener('popstate', handlePopState, { capture: true });

    return () => {
      window.removeEventListener('popstate', handlePopState, { capture: true });
    };
  });

  // A page restored from the back/forward cache closed its streams on pagehide and kept one-way
  // flags (unload allowance, 401 redirect guard), so it starts over with a reload. The leave
  // prompt must not hold that reload.
  $effect(() => {
    const handlePageShow = (event: Event & { persisted?: boolean }) => {
      if (!event.persisted) return;
      unsavedChanges.allowUnload();
      window.location.reload();
    };
    window.addEventListener('pageshow', handlePageShow);
    return () => window.removeEventListener('pageshow', handlePageShow);
  });
</script>

<svelte:head>
  <title>{documentTitle}</title>
</svelte:head>

{#snippet renderRoute(component: Component | null)}
  {#if component}
    {@const Component = component}
    <Component />
  {/if}
{/snippet}

<!-- Show loading screen during initialization -->
{#if appLoading || (!appInitialized && !appError)}
  <div class="flex h-screen w-full items-center justify-center bg-[var(--color-base-200)]">
    <div class="flex flex-col items-center gap-4">
      <LoadingSpinner size="lg" />
      <p class="text-[var(--color-base-content)]/70">{t('common.loading')}</p>
      {#if appState.retryCount > 0}
        <p class="text-sm text-[var(--text-warning)]">
          {t('common.retrying')} ({appState.retryCount}/{MAX_RETRIES})...
        </p>
      {/if}
    </div>
  </div>
  <!-- Private mode: force login form before any app UI is visible -->
{:else if requireLogin || loginRouteActive}
  <div class="flex h-screen w-full items-center justify-center bg-[var(--color-base-200)]">
    <!-- Private mode keeps the form open; on the login route, closing goes to the dashboard -->
    <LoginModal
      isOpen={true}
      onClose={() => {}}
      onCancel={requireLogin ? undefined : () => navigation.redirect(DEFAULT_LOGIN_TARGET)}
      redirectUrl={loginRedirectUrl}
      {authConfig}
    />
  </div>
  <!-- Show fatal error page if initialization failed -->
{:else if appError}
  <div
    class="flex min-h-screen flex-col items-center justify-center bg-[var(--color-base-200)] p-4"
  >
    <div class="max-w-lg rounded-lg bg-[var(--color-base-100)] shadow-xl">
      <div class="flex flex-col items-center p-6 text-center">
        <div class="mb-4 text-6xl text-[var(--text-error)]">500</div>
        <h2 class="text-xl font-semibold text-[var(--text-error)]">{t('error.server.title')}</h2>
        <p class="mt-1 text-[var(--color-base-content)]/70">{t('error.server.description')}</p>
        <div class="mt-4 w-full rounded-lg bg-[var(--color-base-200)] p-4 text-left">
          <p class="font-mono text-sm text-[var(--text-error)]">{appError}</p>
        </div>
        <div class="mt-6">
          <Button variant="primary" size="md" onclick={() => window.location.reload()}>
            {t('common.retry')}
          </Button>
        </div>
      </div>
    </div>
  </div>
{:else}
  <RootLayout
    title={pageTitle}
    {currentPage}
    currentPath={navigation.currentPath}
    {securityEnabled}
    {accessAllowed}
    {version}
    {authConfig}
    onNavigate={navigate}
  >
    {#if currentRoute === 'dashboard'}
      <DashboardPage />
    {:else if currentRoute === 'live-stream'}
      {@render renderRoute(LiveStream)}
    {:else if currentRoute === 'notifications'}
      {@render renderRoute(Notifications)}
    {:else if currentRoute === 'analytics-summary'}
      {@render renderRoute(SummaryPage)}
    {:else if currentRoute === 'analytics-activity'}
      {@render renderRoute(ActivityPage)}
    {:else if currentRoute === 'analytics-trends'}
      {@render renderRoute(TrendsPage)}
    {:else if currentRoute === 'analytics-biodiversity'}
      {@render renderRoute(BiodiversityPage)}
    {:else if currentRoute === 'analytics-nocturnal'}
      {@render renderRoute(NocturnalPage)}
    {:else if currentRoute === 'analytics-weather'}
      {@render renderRoute(WeatherPage)}
    {:else if currentRoute === 'analytics-soundscape'}
      {@render renderRoute(SoundscapePage)}
    {:else if currentRoute === 'analytics-review'}
      {@render renderRoute(ReviewPage)}
    {:else if currentRoute === 'species'}
      {@render renderRoute(Species)}
    {:else if currentRoute === 'search'}
      {@render renderRoute(Search)}
    {:else if currentRoute === 'about'}
      {@render renderRoute(About)}
    {:else if currentRoute === 'help'}
      {@render renderRoute(Help)}
    {:else if currentRoute === 'report-bug'}
      {@render renderRoute(ReportBug)}
    {:else if currentRoute === 'system-health'}
      {@render renderRoute(SystemHealth)}
    {:else if currentRoute === 'system'}
      {@render renderRoute(System)}
    {:else if currentRoute === 'settings'}
      {@render renderRoute(Settings)}
    {:else if currentRoute === 'detections'}
      {@render renderRoute(Detections)}
    {:else if currentRoute === 'detection-detail'}
      {#if DetectionDetail}
        {@const Component = DetectionDetail}
        <Component {detectionId} />
      {/if}
    {:else if currentRoute === 'error-404'}
      {@render renderRoute(ErrorPage)}
    {:else if currentRoute === 'error-500'}
      {@render renderRoute(ServerErrorPage)}
    {:else if currentRoute === 'error-generic'}
      {#if GenericErrorPage}
        {@const ErrorComponent = GenericErrorPage}
        <ErrorComponent
          code={dynamicErrorCode || '500'}
          title={t('error.generic.componentLoadError')}
          message={t('error.generic.failedToLoadComponent')}
        />
      {/if}
    {/if}
  </RootLayout>

  <WizardDialog />
{/if}

<!-- Outside the branch chain above, so a branch switch cannot unmount an open prompt. Mounted only
     while open: Modal keeps its dialog element in the DOM when closed. -->
{#if unsavedChanges.prompting}
  <ConfirmModal
    isOpen={true}
    title={t('common.unsavedChanges.title')}
    message={t('common.unsavedChanges.message')}
    confirmLabel={t('common.unsavedChanges.leave')}
    cancelLabel={t('common.unsavedChanges.stay')}
    onConfirm={() => unsavedChanges.leave()}
    onClose={() => unsavedChanges.stay()}
  />
{/if}
