// frontend/src/lib/stores/navigation.test.ts
import { describe, it, expect, beforeEach, afterEach, vi } from 'vitest';
import { createNavigation } from './navigation.svelte';
import { buildAppUrl, getAppBasePath } from '$lib/utils/urlHelpers';

// Mock the urlHelpers module
vi.mock('$lib/utils/urlHelpers', () => ({
  buildAppUrl: vi.fn((path: string) => path),
  getAppBasePath: vi.fn(() => ''),
  extractRelativePath: vi.fn((fullPath: string, basePath: string) => {
    if (!basePath) return fullPath;
    if (fullPath.startsWith(basePath)) {
      const relativePath = fullPath.substring(basePath.length);
      return relativePath.startsWith('/') ? relativePath : '/' + relativePath;
    }
    return fullPath;
  }),
}));

describe('navigation store', () => {
  const originalLocation = window.location;

  beforeEach(() => {
    vi.clearAllMocks();
    // Mock history methods
    vi.spyOn(window.history, 'pushState').mockImplementation(() => {});
    vi.spyOn(window.history, 'replaceState').mockImplementation(() => {});
    // Reset location mock
    Object.defineProperty(window, 'location', {
      value: { pathname: '/ui/dashboard', search: '', hash: '' },
      writable: true,
      configurable: true,
    });
  });

  afterEach(() => {
    // Restore original location
    Object.defineProperty(window, 'location', {
      value: originalLocation,
      writable: true,
      configurable: true,
    });
  });

  it('distinguishes route transitions from query-only writes', async () => {
    const nav = createNavigation();
    expect(nav.navigationType).toBeNull();
    await nav.navigate('/ui/search');
    expect(nav.navigationType).toBe('push');
    nav.writeUrl('/ui/search?searched=1');
    expect(nav.navigationType).toBe('push');
    nav.handlePopState();
    expect(nav.navigationType).toBe('popstate');
    nav.writeUrl('/ui/search?searched=1');
    expect(nav.navigationType).toBe('popstate');
    await nav.redirect('/ui/search');
    expect(nav.navigationType).toBe('replace');
  });

  describe('navigate', () => {
    it('exposes same-page query changes independently of the route', () => {
      const nav = createNavigation();
      nav.navigate('/ui/settings/main?tab=general');
      nav.navigate('/ui/settings/main?tab=location&source=species#map');
      expect(nav.currentPath).toBe('/ui/settings/main');
      expect(nav.currentSearch).toBe('?tab=location&source=species');
      nav.navigate('/ui/settings/main#map');
      expect(nav.currentSearch).toBe('');
    });

    it('should update currentPath', () => {
      const nav = createNavigation();
      nav.navigate('/ui/settings');
      expect(nav.currentPath).toBe('/ui/settings');
    });

    it('should call history.pushState', () => {
      const nav = createNavigation();
      nav.navigate('/ui/analytics');
      expect(window.history.pushState).toHaveBeenCalledWith({}, '', '/ui/analytics');
    });

    it('should normalize paths without /ui/ prefix', () => {
      const nav = createNavigation();
      nav.navigate('/settings');
      expect(nav.currentPath).toBe('/ui/settings');
    });

    it('should handle root path', () => {
      const nav = createNavigation();
      nav.navigate('/');
      expect(nav.currentPath).toBe('/ui/dashboard');
    });

    it('should handle empty path', () => {
      const nav = createNavigation();
      nav.navigate('');
      expect(nav.currentPath).toBe('/ui/dashboard');
    });

    it('should handle /ui path without trailing slash', () => {
      const nav = createNavigation();
      nav.navigate('/ui');
      expect(nav.currentPath).toBe('/ui/dashboard');
    });

    it('should handle /ui/ path with trailing slash', () => {
      const nav = createNavigation();
      nav.navigate('/ui/');
      expect(nav.currentPath).toBe('/ui/dashboard');
    });

    it('should handle paths without leading slash', () => {
      const nav = createNavigation();
      nav.navigate('settings');
      expect(nav.currentPath).toBe('/ui/settings');
    });

    it('should preserve existing /ui/ prefix', () => {
      const nav = createNavigation();
      nav.navigate('/ui/detections/123');
      expect(nav.currentPath).toBe('/ui/detections/123');
    });

    it('should handle nested paths correctly', () => {
      const nav = createNavigation();
      nav.navigate('/ui/settings/audio');
      expect(nav.currentPath).toBe('/ui/settings/audio');
    });

    it('should strip query parameters from currentPath but preserve in browser URL', () => {
      const nav = createNavigation();
      nav.navigate('/ui/detections?page=2');
      // currentPath should only contain pathname (matches window.location.pathname behavior)
      expect(nav.currentPath).toBe('/ui/detections');
      // Browser URL should include query string
      expect(window.history.pushState).toHaveBeenCalledWith({}, '', '/ui/detections?page=2');
    });

    it('should handle detection detail with tab query parameter', () => {
      const nav = createNavigation();
      nav.navigate('/ui/detections/123?tab=review');
      // currentPath should only contain pathname for routing
      expect(nav.currentPath).toBe('/ui/detections/123');
      // Browser URL should include query string
      expect(window.history.pushState).toHaveBeenCalledWith(
        {},
        '',
        '/ui/detections/123?tab=review'
      );
    });

    it('should strip hash fragments from currentPath but preserve in browser URL', () => {
      const nav = createNavigation();
      nav.navigate('/ui/dashboard#section');
      // currentPath should only contain pathname
      expect(nav.currentPath).toBe('/ui/dashboard');
      // Browser URL should include hash
      expect(window.history.pushState).toHaveBeenCalledWith({}, '', '/ui/dashboard#section');
    });

    it('should handle both query string and hash fragment', () => {
      const nav = createNavigation();
      nav.navigate('/ui/detections/123?tab=review#notes');
      // currentPath should only contain pathname
      expect(nav.currentPath).toBe('/ui/detections/123');
      // Browser URL should include both query and hash
      expect(window.history.pushState).toHaveBeenCalledWith(
        {},
        '',
        '/ui/detections/123?tab=review#notes'
      );
    });
  });

  describe('redirect', () => {
    it('updates reactive search on query-only redirects', () => {
      const nav = createNavigation();
      nav.navigate('/ui/settings/main?tab=general');
      nav.redirect('/ui/settings/main?tab=location#map');
      expect(nav.currentSearch).toBe('?tab=location');
      expect(nav.currentPath).toBe('/ui/settings/main');
    });

    it('should update currentPath and replace (not push) the history entry', () => {
      const nav = createNavigation();
      nav.redirect('/ui/analytics?tab=patterns');
      // currentPath strips the query, matching window.location.pathname behavior.
      expect(nav.currentPath).toBe('/ui/analytics');
      // A redirect replaces the current entry so the dead URL does not linger.
      expect(window.history.replaceState).toHaveBeenCalledWith(
        {},
        '',
        '/ui/analytics?tab=patterns'
      );
      expect(window.history.pushState).not.toHaveBeenCalled();
    });

    it('should normalize paths without the /ui/ prefix', () => {
      const nav = createNavigation();
      nav.redirect('/analytics');
      expect(nav.currentPath).toBe('/ui/analytics');
    });
  });

  describe('handlePopState', () => {
    it('restores query-only history entries and bare URLs', () => {
      const nav = createNavigation();
      nav.navigate('/ui/settings/main?tab=location');
      Object.defineProperty(window, 'location', {
        value: { pathname: '/ui/settings/main', search: '?tab=database', hash: '#details' },
        writable: true,
        configurable: true,
      });
      nav.handlePopState();
      expect(nav.currentPath).toBe('/ui/settings/main');
      expect(nav.currentSearch).toBe('?tab=database');
      window.location.search = '';
      nav.handlePopState();
      expect(nav.currentSearch).toBe('');
    });

    it('should update currentPath from window.location', () => {
      const nav = createNavigation();
      Object.defineProperty(window, 'location', {
        value: { pathname: '/ui/about', search: '', hash: '' },
        writable: true,
        configurable: true,
      });
      nav.handlePopState();
      expect(nav.currentPath).toBe('/ui/about');
    });

    it('should normalize root path on popstate', () => {
      const nav = createNavigation();
      Object.defineProperty(window, 'location', {
        value: { pathname: '/', search: '', hash: '' },
        writable: true,
        configurable: true,
      });
      nav.handlePopState();
      expect(nav.currentPath).toBe('/ui/dashboard');
    });

    it('should handle /ui path on popstate', () => {
      const nav = createNavigation();
      Object.defineProperty(window, 'location', {
        value: { pathname: '/ui', search: '', hash: '' },
        writable: true,
        configurable: true,
      });
      nav.handlePopState();
      expect(nav.currentPath).toBe('/ui/dashboard');
    });
  });

  describe('initial state', () => {
    it('restores the query on load and preserves suffixes when normalizing', () => {
      Object.defineProperty(window, 'location', {
        value: { pathname: '/settings/main', search: '?tab=location', hash: '#map' },
        writable: true,
        configurable: true,
      });
      const nav = createNavigation();
      expect(nav.currentPath).toBe('/ui/settings/main');
      expect(nav.currentSearch).toBe('?tab=location');
      expect(window.history.replaceState).toHaveBeenCalledWith(
        {},
        '',
        '/ui/settings/main?tab=location#map'
      );
    });

    it('maps the backend login redirect to the login route and keeps the query', () => {
      Object.defineProperty(window, 'location', {
        value: { pathname: '/login', search: '?redirect=%2Fui%2Fsettings', hash: '' },
        writable: true,
        configurable: true,
      });
      const nav = createNavigation();
      expect(nav.currentPath).toBe('/ui/login');
      expect(nav.currentSearch).toBe('?redirect=%2Fui%2Fsettings');
      expect(window.history.replaceState).toHaveBeenCalledWith(
        {},
        '',
        '/ui/login?redirect=%2Fui%2Fsettings'
      );
    });

    it('should initialize with normalized path', () => {
      Object.defineProperty(window, 'location', {
        value: { pathname: '/ui/dashboard', search: '', hash: '' },
        writable: true,
        configurable: true,
      });
      const nav = createNavigation();
      expect(nav.currentPath).toBe('/ui/dashboard');
    });

    it('should normalize root path on initialization', () => {
      Object.defineProperty(window, 'location', {
        value: { pathname: '/', search: '', hash: '' },
        writable: true,
        configurable: true,
      });
      const nav = createNavigation();
      expect(nav.currentPath).toBe('/ui/dashboard');
      expect(window.history.replaceState).toHaveBeenCalled();
    });
  });
});

describe('navigation store with proxy prefix', () => {
  const originalLocation = window.location;

  beforeEach(() => {
    vi.clearAllMocks();
    vi.spyOn(window.history, 'pushState').mockImplementation(() => {});
    vi.spyOn(window.history, 'replaceState').mockImplementation(() => {});
  });

  afterEach(() => {
    Object.defineProperty(window, 'location', {
      value: originalLocation,
      writable: true,
      configurable: true,
    });
    // clearAllMocks keeps implementations, so restore the prefix a test may have set.
    vi.mocked(getAppBasePath).mockImplementation(() => '');
    vi.mocked(buildAppUrl).mockImplementation((path: string) => path);
    vi.resetModules();
  });

  it('should use buildAppUrl for history.pushState', async () => {
    const { buildAppUrl } = await import('$lib/utils/urlHelpers');

    // Configure mock to add proxy prefix
    vi.mocked(buildAppUrl).mockImplementation((path: string) => `/proxy${path}`);

    Object.defineProperty(window, 'location', {
      value: { pathname: '/proxy/ui/dashboard', search: '', hash: '' },
      writable: true,
      configurable: true,
    });

    const nav = createNavigation();
    nav.navigate('/ui/settings');

    expect(buildAppUrl).toHaveBeenCalledWith('/ui/settings');
    expect(window.history.pushState).toHaveBeenCalledWith({}, '', '/proxy/ui/settings');
  });

  it('should preserve query string with proxy prefix in browser URL', async () => {
    const { buildAppUrl } = await import('$lib/utils/urlHelpers');

    // Configure mock to add proxy prefix
    vi.mocked(buildAppUrl).mockImplementation((path: string) => `/proxy${path}`);

    Object.defineProperty(window, 'location', {
      value: { pathname: '/proxy/ui/dashboard', search: '', hash: '' },
      writable: true,
      configurable: true,
    });

    const nav = createNavigation();
    nav.navigate('/ui/detections/123?tab=review');

    // currentPath should not include query string
    expect(nav.currentPath).toBe('/ui/detections/123');
    // buildAppUrl should be called with pathname only
    expect(buildAppUrl).toHaveBeenCalledWith('/ui/detections/123');
    // Browser URL should include proxy prefix AND query string
    expect(window.history.pushState).toHaveBeenCalledWith(
      {},
      '',
      '/proxy/ui/detections/123?tab=review'
    );
  });
  it('maps a prefixed login redirect to the prefixed login route', async () => {
    const { buildAppUrl, getAppBasePath } = await import('$lib/utils/urlHelpers');
    vi.mocked(getAppBasePath).mockImplementation(() => '/proxy');
    vi.mocked(buildAppUrl).mockImplementation((path: string) => `/proxy${path}`);
    Object.defineProperty(window, 'location', {
      value: { pathname: '/proxy/login', search: '?redirect=%2Fui%2Fsettings', hash: '' },
      writable: true,
      configurable: true,
    });

    const nav = createNavigation();

    expect(nav.currentPath).toBe('/ui/login');
    expect(window.history.replaceState).toHaveBeenCalledWith(
      {},
      '',
      '/proxy/ui/login?redirect=%2Fui%2Fsettings'
    );
  });
});

const PAGES = ['/ui/settings/audio', '/ui/system/database', '/ui/detections/123'];
const ROOTS = ['/ui', '/ui/', '/ui//'];
const TRAILING_SLASH_VARIANTS = ['', '/', '//'];
const QUERY_AND_HASH = '?tab=recording#details';
const PROXY_PREFIX = '/proxy';
const DEFAULT_PATH = '/ui/dashboard';

type PrefixCase = { name: string; prefix: string };
const PREFIX_CASES: PrefixCase[] = [
  { name: 'without a base path', prefix: '' },
  { name: 'with a configured base path', prefix: PROXY_PREFIX },
];

function setLocation(pathname: string, search = '', hash = ''): void {
  Object.defineProperty(window, 'location', {
    value: { pathname, search, hash },
    writable: true,
    configurable: true,
  });
}

type Nav = ReturnType<typeof createNavigation>;

// Each entry point receives a URL (proxy prefix and trailing slashes included) and
// returns the store it ended up in.
const ENTRY_POINTS: [string, (url: string) => Nav][] = [
  [
    'initial load',
    url => {
      setLocation(url);
      return createNavigation();
    },
  ],
  [
    'navigate',
    url => {
      const nav = createNavigation();
      nav.navigate(url);
      return nav;
    },
  ],
  [
    'redirect',
    url => {
      const nav = createNavigation();
      nav.redirect(url);
      return nav;
    },
  ],
  [
    'popstate',
    url => {
      const nav = createNavigation();
      setLocation(url);
      nav.handlePopState();
      return nav;
    },
  ],
];

describe('navigation store canonical paths', () => {
  const originalLocation = window.location;

  beforeEach(() => {
    vi.clearAllMocks();
    vi.spyOn(window.history, 'pushState').mockImplementation(() => {});
    vi.spyOn(window.history, 'replaceState').mockImplementation(() => {});
    setLocation(DEFAULT_PATH);
  });

  afterEach(() => {
    Object.defineProperty(window, 'location', {
      value: originalLocation,
      writable: true,
      configurable: true,
    });
    vi.mocked(getAppBasePath).mockImplementation(() => '');
    vi.mocked(buildAppUrl).mockImplementation((path: string) => path);
  });

  describe.each(PREFIX_CASES)('$name', ({ prefix }) => {
    beforeEach(() => {
      vi.mocked(getAppBasePath).mockImplementation(() => prefix);
      vi.mocked(buildAppUrl).mockImplementation((path: string) => `${prefix}${path}`);
    });

    describe.each(ENTRY_POINTS)('%s', (_entry, enter) => {
      it.each(PAGES.flatMap(page => TRAILING_SLASH_VARIANTS.map(slashes => [page, slashes])))(
        'canonicalizes %s with trailing %j',
        (page, slashes) => {
          expect(enter(`${prefix}${page}${slashes}`).currentPath).toBe(page);
        }
      );

      it.each(ROOTS)('gives the default path for %s', root => {
        expect(enter(`${prefix}${root}`).currentPath).toBe(DEFAULT_PATH);
      });
    });

    it('drops trailing slashes from the address bar and keeps query and hash', () => {
      const page = PAGES[0];
      setLocation(`${prefix}${page}//`, '?tab=recording', '#details');
      createNavigation();
      expect(window.history.replaceState).toHaveBeenCalledWith(
        {},
        '',
        `${prefix}${page}${QUERY_AND_HASH}`
      );

      const nav = createNavigation();
      nav.navigate(`${prefix}${page}/${QUERY_AND_HASH}`);
      expect(nav.currentSearch).toBe('?tab=recording');
      expect(window.history.pushState).toHaveBeenCalledWith(
        {},
        '',
        `${prefix}${page}${QUERY_AND_HASH}`
      );
    });
  });

  it('gives the default path for a bare root with extra slashes', () => {
    const nav = createNavigation();
    nav.navigate('//');
    expect(nav.currentPath).toBe(DEFAULT_PATH);
  });
});
