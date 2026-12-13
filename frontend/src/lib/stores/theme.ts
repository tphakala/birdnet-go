/**
 * theme.ts
 *
 * Theme store for dark/light mode. The first value comes from the shared resolver
 * (`$lib/utils/theme-resolver.js`, also inlined into the pre-paint script in index.html):
 * the stored choice, else the OS preference, else light.
 *
 * The user picks one of three modes (`themeMode`): Light, Dark or System. The `theme` store
 * always holds the theme on screen, `light` or `dark`; in System mode it follows the OS, at
 * load and live when the OS or browser preference changes.
 *
 * Persistence: Light and Dark (`set`, `toggle`, `setMode`) are saved to localStorage as a raw
 * `light` or `dark` string. System is saved as no value, so a page with nothing stored follows
 * the OS, as before. Storage may be blocked, so every access is guarded and the theme still
 * switches in memory. A choice that storage cannot keep (blocked or full) is held in memory
 * instead, so it still outlasts OS changes and a second `initialize` for the rest of the session.
 */
import { get, writable } from 'svelte/store';
import {
  PREFERS_DARK_QUERY,
  THEME_STORAGE_KEY,
  applyThemeAttributes,
  readStoredTheme,
  readSystemTheme,
  resolveTheme,
} from '$lib/utils/theme-resolver.js';

export type Theme = 'light' | 'dark';

/** What the user picked: a fixed theme, or System to follow the OS. */
export type ThemeMode = Theme | 'system';

// Create a custom theme store
function createThemeStore() {
  const { subscribe, set } = writable<Theme>(
    typeof window === 'undefined' ? 'light' : resolveTheme()
  );

  // The user's choice when storage did not keep it (blocked or full); null once storage holds it
  let chosen: ThemeMode | null = null;

  /** The mode in force: an unsaved choice, else the stored theme, else System. */
  const currentMode = (): ThemeMode => {
    if (typeof window === 'undefined') return 'system';
    return chosen ?? readStoredTheme() ?? 'system';
  };

  const mode = writable<ThemeMode>(currentMode());

  // Apply theme to the document
  const applyTheme = (theme: Theme) => {
    if (typeof window === 'undefined') return;
    applyThemeAttributes(theme);
  };

  // Save the mode as the user's choice; System is saved as no value
  const persistMode = (value: ThemeMode) => {
    try {
      if (value === 'system') localStorage.removeItem(THEME_STORAGE_KEY);
      else localStorage.setItem(THEME_STORAGE_KEY, value);
      chosen = null;
    } catch {
      // Storage may be blocked or full; keep the choice in memory for this session
      chosen = value;
    }
  };

  // Show a theme: attributes first, so subscribers see the document already switched
  const show = (theme: Theme) => {
    applyTheme(theme);
    set(theme);
  };

  // Pick a mode with side effects
  const setMode = (value: ThemeMode) => {
    persistMode(value);
    mode.set(value);
    show(value === 'system' ? readSystemTheme() : value);
  };

  // Set a fixed theme
  const setTheme = (theme: Theme) => setMode(theme);

  // Toggle to the opposite fixed theme
  const toggle = () => setMode(get({ subscribe }) === 'dark' ? 'light' : 'dark');

  // Initialize theme on mount
  const initialize = () => {
    const value = currentMode();
    mode.set(value);
    show(value === 'system' ? readSystemTheme() : value);

    // Listen for system theme changes
    // matchMedia is missing in some environments, which the types do not model
    // eslint-disable-next-line @typescript-eslint/no-unnecessary-condition
    if (window.matchMedia) {
      const mediaQuery = window.matchMedia(PREFERS_DARK_QUERY);
      const handleChange = (e: MediaQueryListEvent) => {
        if (currentMode() === 'system') {
          // System mode: follow the OS without saving it as a choice
          show(e.matches ? 'dark' : 'light');
        }
      };

      mediaQuery.addEventListener('change', handleChange);
      return () => mediaQuery.removeEventListener('change', handleChange);
    }
  };

  return {
    subscribe,
    set: setTheme,
    setMode,
    toggle,
    initialize,
    /** The mode the user picked: `light`, `dark` or `system`. */
    mode: { subscribe: mode.subscribe },
  };
}

export const theme = createThemeStore();

/** The theme mode the user picked: `light`, `dark` or `system`. */
export const themeMode = theme.mode;
