/**
 * URL manipulation utility functions
 */

import { loggers } from './logger';

const logger = loggers.ui;

// Module-level cache for the backend-provided base path.
// null = not yet set (use URL heuristic), string = authoritative value from backend.
let _cachedBasePath: string | null = null;

/**
 * Called by appState after a successful config fetch to set the authoritative base path.
 * Once set, getAppBasePath() returns this value instead of the URL heuristic.
 */
export function setBasePath(basePath: string): void {
  _cachedBasePath = basePath;
}

/**
 * Resets the cached base path to null (unset state).
 * Exported only for testing; production code should not call this.
 */
export function resetBasePath(): void {
  _cachedBasePath = null;
}

/**
 * Extracts a relative path from a full path by removing the base path prefix.
 * Ensures the resulting path always starts with '/'.
 *
 * @param fullPath - The complete URL path (e.g., '/ui/dashboard')
 * @param basePath - The base path to remove (e.g., '/ui/')
 * @returns The relative path (e.g., '/dashboard')
 *
 * @example
 * extractRelativePath('/ui/dashboard', '/ui/') // returns '/dashboard'
 * extractRelativePath('/ui/analytics/species', '/ui/') // returns '/analytics/species'
 * extractRelativePath('/custom/path', '/ui/') // returns '/custom/path' (unchanged)
 * extractRelativePath('/ui/', '/ui/') // returns '/ui/' (unchanged when equal)
 */
export function extractRelativePath(fullPath: string, basePath: string): string {
  // Input validation: check for empty, undefined, or non-string inputs
  if (!fullPath || typeof fullPath !== 'string' || fullPath.trim() === '') {
    return typeof fullPath === 'string' ? fullPath : '';
  }

  if (!basePath || typeof basePath !== 'string' || basePath.trim() === '') {
    return fullPath;
  }

  // Return unchanged if fullPath doesn't start with basePath or if they're equal
  if (!fullPath.startsWith(basePath) || fullPath === basePath) {
    return fullPath;
  }

  // Extract the relative portion
  const relativePath = fullPath.substring(basePath.length);

  // Ensure it starts with '/'
  return relativePath.startsWith('/') ? relativePath : '/' + relativePath;
}

/**
 * Validates if a path is a relative URL (starts with '/' but not '//')
 *
 * @param path - The path to validate
 * @returns true if the path is a valid relative URL
 */
export function isRelativePath(path: string): boolean {
  // Input validation
  if (!path || typeof path !== 'string') {
    return false;
  }

  // Must start with a single '/' and not be protocol-relative.
  if (!path.startsWith('/') || path.startsWith('//')) {
    return false;
  }

  // Robust open-redirect guard: resolve against a sentinel origin and require
  // the result to stay same-origin. This delegates to the browser's URL parser,
  // which catches backslash variants ('/\host' -> '//host'), mixed slashes, and
  // control-character tricks that manual string checks can miss.
  try {
    const base = 'http://relative-check.internal';
    return new URL(path, base).origin === base;
  } catch {
    return false;
  }
}

/**
 * Normalizes a path by ensuring it has proper leading/trailing slashes
 *
 * @param path - The path to normalize
 * @param addTrailingSlash - Whether to ensure a trailing slash
 * @returns The normalized path
 */
export function normalizePath(path: unknown, addTrailingSlash = false): string {
  // Input validation: check for undefined, null, or empty string
  if (path === undefined || path === null || path === '') {
    return '/';
  }

  // Convert to string
  const pathStr = String(path);

  // Ensure leading slash
  let normalized = pathStr.startsWith('/') ? pathStr : '/' + pathStr;

  // Handle trailing slash
  if (addTrailingSlash && !normalized.endsWith('/')) {
    normalized += '/';
  } else if (!addTrailingSlash && normalized.length > 1 && normalized.endsWith('/')) {
    // Only remove trailing slash if it's not a special case like '///'
    // For paths like '///', preserve the structure as it might be intentional
    if (!normalized.match(/^\/+$/)) {
      normalized = normalized.slice(0, -1);
    }
  }

  return normalized;
}

// The path segment of the backend's login redirect (see internal/api/auth/middleware.go).
const LOGIN_SEGMENT = 'login';

/**
 * Gets the base path prefix for the app (everything before /ui/).
 * Handles reverse proxy scenarios like Home Assistant Ingress.
 *
 * Uses a priority chain:
 * 1. Backend-provided value (set after config fetch via setBasePath())
 * 2. URL heuristic from pathname (used during bootstrapping)
 *
 * @returns The base path prefix (empty string if no prefix, or the prefix path)
 *
 * @example
 * // Direct access
 * // pathname: '/ui/dashboard'
 * getAppBasePath() // returns ''
 *
 * @example
 * // Home Assistant Ingress
 * // pathname: '/api/hassio_ingress/TOKEN/ui/dashboard'
 * getAppBasePath() // returns '/api/hassio_ingress/TOKEN'
 *
 * @example
 * // Custom proxy
 * // pathname: '/proxy/birdnet/ui/settings'
 * getAppBasePath() // returns '/proxy/birdnet'
 *
 * @example
 * // Backend login redirect behind a proxy (no 'ui' segment yet)
 * // pathname: '/proxy/birdnet/login'
 * getAppBasePath() // returns '/proxy/birdnet'
 */
export function getAppBasePath(): string {
  if (typeof window === 'undefined') return '';

  // Prefer backend-provided value (set after config fetch)
  if (_cachedBasePath !== null) return _cachedBasePath;

  // Fallback: runtime detection from pathname (handles bootstrapping)
  const pathname = window.location.pathname;

  // Split pathname into segments and find the first exact 'ui' segment
  // This avoids false matches on paths like '/ui-proxy/...' or '/my-ui-service/...'
  // Using indexOf (first match) ensures we find the app boundary, not nested ui paths
  const segments = pathname.split('/').filter(Boolean);
  const uiIndex = segments.indexOf('ui');

  // The backend redirects a logged-out visitor to '<prefix>/login', which has no
  // 'ui' segment. Treat what precedes a final 'login' segment as the prefix, so the
  // login route keeps it ('/login' alone has none).
  if (uiIndex === -1 && segments.length > 1 && segments.at(-1) === LOGIN_SEGMENT) {
    return '/' + segments.slice(0, -1).join('/');
  }

  // If 'ui' segment not found or is the first segment, there's no prefix
  if (uiIndex <= 0) return '';

  // Return everything before the 'ui' segment
  return '/' + segments.slice(0, uiIndex).join('/');
}

// The Svelte UI is always served under the '/ui/' segment; getAppBasePath()
// returns the reverse-proxy prefix that precedes it.
const UI_PATH_SEGMENT = '/ui/';

/**
 * Returns the full base path under which the Svelte UI is served, including any
 * reverse-proxy prefix and the trailing '/ui/' segment.
 *
 * This is the proxy-aware UI root: getAppBasePath() (the prefix before the 'ui'
 * segment) combined with the 'ui' segment itself. Use it for a post-login
 * fallback redirect target and for stripping the base from a captured location
 * before sending a relative redirect to the backend, so reverse-proxy prefixes
 * (e.g. Home Assistant Ingress) are handled consistently instead of by ad-hoc,
 * prefix-unaware detection.
 *
 * @returns The UI base path, always ending in '/ui/'.
 *
 * @example
 * // Direct access (pathname: '/ui/dashboard')
 * getUiBasePath() // returns '/ui/'
 *
 * @example
 * // Home Assistant Ingress (pathname: '/api/hassio_ingress/TOKEN/ui/dashboard')
 * getUiBasePath() // returns '/api/hassio_ingress/TOKEN/ui/'
 */
export function getUiBasePath(): string {
  // Defensively strip a trailing slash from the prefix so a backend-provided
  // base path that ends with '/' does not produce a double slash (e.g.
  // '/prefix//ui/'). The URL heuristic never emits a trailing slash, but the
  // cached value from the backend might.
  const appBase = getAppBasePath();
  const prefix = appBase.endsWith('/') ? appBase.slice(0, -1) : appBase;
  return `${prefix}${UI_PATH_SEGMENT}`;
}

/**
 * Options controlling how {@link buildAppUrl} handles paths that already appear
 * to carry the active reverse-proxy base path.
 */
export interface BuildAppUrlOptions {
  /**
   * When true, skips prepending `basePath` if `path` already starts with
   * `basePath` on a segment boundary. Use only for URLs that may have already
   * been rewritten externally (such as HTML/script attributes rewritten by a
   * reverse proxy); leave false (default) for app-relative routes so prefixes
   * that share leading segments with routes (e.g., `/api`, `/ui`) are not
   * mistaken for an already-prefixed URL.
   */
  allowPrefixed?: boolean;
}

/**
 * Builds a full URL path that works with any proxy configuration.
 * Automatically detects and prepends the app's base path (if behind a proxy).
 *
 * Callers must pass an app-relative path (e.g., `/api/v2/...`, `/ui/...`).
 * When a path may already include `basePath` (for example, a URL extracted from
 * server- or proxy-rewritten HTML), pass `{ allowPrefixed: true }` explicitly.
 *
 * @param path - Relative path (e.g., '/api/v2/detections/123' or '/ui/dashboard')
 * @param options - Optional prefixing controls
 * @returns Full path including any proxy prefix
 *
 * @example
 * // Direct access (pathname: '/ui/dashboard')
 * buildAppUrl('/ui/detections/123?tab=review')
 * // returns '/ui/detections/123?tab=review'
 *
 * @example
 * // Home Assistant Ingress (pathname: '/api/hassio_ingress/TOKEN/ui/dashboard')
 * buildAppUrl('/ui/detections/123?tab=review')
 * // returns '/api/hassio_ingress/TOKEN/ui/detections/123?tab=review'
 *
 * @example
 * // Proxy prefix overlapping an app route root (basePath = '/api')
 * buildAppUrl('/api/v2/system/metrics/stream')
 * // returns '/api/api/v2/system/metrics/stream'
 */
export function buildAppUrl(path: string, options?: BuildAppUrlOptions): string {
  const basePath = getAppBasePath();

  // Validate input to prevent open redirect vulnerabilities
  // Only allow relative paths (starting with / but not //)
  if (!isRelativePath(path)) {
    logger.error('buildAppUrl was called with a non-relative path:', path);
    // Return safe fallback to prevent open redirect
    return basePath + '/ui/dashboard';
  }

  // Only skip prepending basePath when the caller explicitly declares that
  // the input may already have been prefixed externally. Default callers pass
  // app-relative routes, where a segment match like basePath='/api' and
  // path='/api/v2/...' must still be prefixed rather than guessed away.
  if (options?.allowPrefixed && basePath && path.startsWith(basePath)) {
    // Ensure it's a segment boundary (next char is '/' or end of path)
    if (path.length === basePath.length || path[basePath.length] === '/') {
      return path;
    }
  }

  return basePath + path;
}

/**
 * Returns the current location's path together with its query string
 * (e.g. '/ui/detections?species=Foo&date=2026-06-02'), excluding origin and hash.
 *
 * Use this to capture a post-login redirect target so a user who logs in from a
 * filtered view returns to the exact same view. The hash fragment is intentionally
 * omitted: it is never sent to the server and would not survive the server-driven
 * OAuth callback redirect that completes the login.
 *
 * @returns The current relative URL (path + query), or '/' when window is unavailable (SSR/tests).
 *
 * @example
 * // location: /ui/detections?species=Foo&offset=0
 * getCurrentPathWithQuery() // returns '/ui/detections?species=Foo&offset=0'
 *
 * @example
 * // location: /ui/dashboard (no query)
 * getCurrentPathWithQuery() // returns '/ui/dashboard'
 */
export function getCurrentPathWithQuery(): string {
  if (typeof window === 'undefined') {
    return '/';
  }
  // window.location.search is '' when there is no query string and always
  // includes the leading '?' when one is present.
  return window.location.pathname + window.location.search;
}
