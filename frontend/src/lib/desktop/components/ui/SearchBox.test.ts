import { describe, it, expect, vi } from 'vitest';
import { readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import process from 'node:process';
import { render, screen } from '@testing-library/svelte';
import SearchBox from './SearchBox.svelte';

// Controlled i18n mock: return a clearly non-English value for the placeholder
// key so the test proves the component renders the translated string rather
// than a hardcoded English literal (which would silently pass any English
// assertion).
vi.mock('$lib/i18n', () => ({
  t: vi.fn((key: string) =>
    key === 'common.ui.searchDetections' ? 'Suchen nach Detektionen' : key
  ),
}));

const MESSAGES_DIR = join(process.cwd(), 'static/messages');
const PLACEHOLDER_KEY = 'common.ui.searchDetections';

function readPlaceholderFor(localeFile: string): string | undefined {
  const messages: unknown = JSON.parse(readFileSync(join(MESSAGES_DIR, localeFile), 'utf-8'));
  if (typeof messages !== 'object' || messages === null) return undefined;
  const common = (messages as Record<string, unknown>)['common'];
  if (typeof common !== 'object' || common === null) return undefined;
  const ui = (common as Record<string, unknown>)['ui'];
  if (typeof ui !== 'object' || ui === null) return undefined;
  const value = (ui as Record<string, unknown>)['searchDetections'];
  return typeof value === 'string' ? value : undefined;
}

describe('SearchBox placeholder i18n', () => {
  it('renders the localized "Search detections" placeholder by default', () => {
    render(SearchBox, { props: { currentPage: 'dashboard' } });
    const input = screen.getByPlaceholderText('Suchen nach Detektionen');
    expect(input).toHaveAttribute('aria-label', 'Suchen nach Detektionen');
    expect(screen.queryByPlaceholderText('Search detections')).not.toBeInTheDocument();
  });

  it('prefers an explicitly passed placeholder over the localized default', () => {
    render(SearchBox, { props: { currentPage: 'dashboard', placeholder: 'Custom search' } });
    expect(screen.getByPlaceholderText('Custom search')).toBeInTheDocument();
    expect(screen.queryByPlaceholderText('Suchen nach Detektionen')).not.toBeInTheDocument();
  });

  it('every locale defines a non-empty translation for the placeholder key', () => {
    // Only two-letter locale files; hidden files such as
    // .i18n-untranslated-baseline.json are not locales.
    const localeFiles = readdirSync(MESSAGES_DIR).filter(f => /^[a-z]{2}\.json$/.test(f));
    expect(localeFiles.length).toBeGreaterThanOrEqual(16);
    const nonEnglishFiles = localeFiles.filter(f => f !== 'en.json');
    expect(nonEnglishFiles.length).toBeGreaterThanOrEqual(15);
    for (const file of localeFiles) {
      const value = readPlaceholderFor(file);
      expect(value, `${file} is missing ${PLACEHOLDER_KEY}`).toBeTruthy();
      expect(value?.trim().length ?? 0).toBeGreaterThan(0);
    }
    // A locale that still carries the English fallback would defeat the fix;
    // guard against sync regressing the translations.
    for (const file of nonEnglishFiles) {
      expect(readPlaceholderFor(file), `${file} still has the English fallback`).not.toBe(
        'Search detections'
      );
    }
  });
});
