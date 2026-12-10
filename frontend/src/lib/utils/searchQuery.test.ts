import { describe, expect, it } from 'vitest';
import { buildSearchUrl, readSearchQuery, type SearchQuery } from './searchQuery';

const query: SearchQuery = {
  species: 'Red-breasted Nuthatch & friends',
  dateStart: '2026-10-01',
  dateEnd: '2026-11-30',
  confidenceMin: 0.8,
  confidenceMax: 0.95,
  verifiedStatus: 'unverified',
  lockedStatus: 'unlocked',
  deviceFilter: 'USB Audio',
  timeOfDay: 'day',
  page: 3,
  sortBy: 'confidence_desc',
};

describe('search URL state', () => {
  it('round-trips every filter, ordering, and page through a proxy URL', () => {
    const path = buildSearchUrl('http://localhost/proxy/ui/search?other=keep#results', query);
    const url = new URL(path, 'http://localhost');

    expect(url.pathname).toBe('/proxy/ui/search');
    expect(url.hash).toBe('#results');
    expect(url.searchParams.get('other')).toBe('keep');
    expect(readSearchQuery(url.search)).toEqual(query);
  });

  it('preserves literal any text filters while omitting enum sentinels', () => {
    const literal = {
      ...query,
      species: 'any',
      deviceFilter: 'any',
      verifiedStatus: 'any' as const,
    };
    const url = new URL(buildSearchUrl('http://localhost/ui/search', literal), 'http://localhost');
    expect(url.searchParams.has('verifiedStatus')).toBe(false);
    expect(readSearchQuery(url.search)).toEqual(literal);
  });

  it('distinguishes an unfiltered submitted search from a fresh visit', () => {
    expect(readSearchQuery('')).toBeNull();
    expect(readSearchQuery('?other=keep')).toBeNull();
    expect(readSearchQuery('?searched=1')).toMatchObject({
      species: '',
      confidenceMin: 0,
      confidenceMax: 1,
      page: 1,
      sortBy: 'date_desc',
    });
  });

  it('removes all saved search parameters on reset, retaining unrelated URL state', () => {
    const saved = buildSearchUrl('http://localhost/proxy/ui/search?other=keep#results', query);
    const cleared = buildSearchUrl(new URL(saved, 'http://localhost').href, null);
    expect(cleared).toBe('/proxy/ui/search?other=keep#results');
  });

  it.each(['0', '-1', '1.5', 'NaN', 'Infinity', '9007199254740992'])(
    'falls back to page one for an invalid page %s',
    page => {
      expect(readSearchQuery(`?searched=1&page=${page}`)?.page).toBe(1);
    }
  );

  it('rejects invalid enum values, confidence bounds, and calendar dates', () => {
    expect(
      readSearchQuery(
        '?searched=1&sortBy=invalid&verifiedStatus=invalid&lockedStatus=invalid' +
          '&timeOfDay=invalid&confidenceMin=-1&confidenceMax=NaN' +
          '&dateStart=2026-02-30&dateEnd=invalid'
      )
    ).toMatchObject({
      sortBy: 'date_desc',
      verifiedStatus: 'any',
      lockedStatus: 'any',
      timeOfDay: 'any',
      confidenceMin: 0,
      confidenceMax: 1,
      dateStart: '',
      dateEnd: '',
    });
  });

  it('normalizes reversed ranges so restoring a URL can still run a search', () => {
    expect(
      readSearchQuery(
        '?searched=1&confidenceMin=0.9&confidenceMax=0.1' +
          '&dateStart=2026-11-30&dateEnd=2026-10-01'
      )
    ).toMatchObject({
      confidenceMin: 0,
      confidenceMax: 1,
      dateStart: '2026-11-30',
      dateEnd: '',
    });
  });
});
