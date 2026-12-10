import { getLocalDateString, parseLocalDateString } from './date';

/** Submitted filters and result ordering for the detection search page. */
export interface SearchQuery {
  species: string;
  dateStart: string;
  dateEnd: string;
  confidenceMin: number;
  confidenceMax: number;
  verifiedStatus: 'any' | 'correct' | 'unverified' | 'false_positive';
  lockedStatus: 'any' | 'locked' | 'unlocked';
  deviceFilter: string;
  timeOfDay: 'any' | 'day' | 'night' | 'sunrise' | 'sunset';
  page: number;
  sortBy: 'date_desc' | 'date_asc' | 'species_asc' | 'confidence_desc';
}

const SEARCH_MARKER = 'searched';
const DEFAULT_QUERY: Readonly<SearchQuery> = {
  species: '',
  dateStart: '',
  dateEnd: '',
  confidenceMin: 0,
  confidenceMax: 1,
  verifiedStatus: 'any',
  lockedStatus: 'any',
  deviceFilter: '',
  timeOfDay: 'any',
  page: 1,
  sortBy: 'date_desc',
};

function readOption<T extends string>(
  params: URLSearchParams,
  key: string,
  options: readonly [T, ...T[]]
): T {
  return options.find(option => option === params.get(key)) ?? options[0];
}

function readConfidence(params: URLSearchParams, key: string, fallback: number): number {
  const raw = params.get(key);
  const value = raw === null || raw.trim() === '' ? NaN : Number(raw);
  return Number.isFinite(value) && value >= 0 && value <= 1 ? value : fallback;
}

function readDate(params: URLSearchParams, key: string): string {
  const raw = params.get(key) ?? '';
  const date = parseLocalDateString(raw);
  return date && getLocalDateString(date) === raw ? raw : '';
}

/** Restore a submitted search, validating values from editable/bookmarked URLs. */
export function readSearchQuery(search: string): SearchQuery | null {
  const params = new URLSearchParams(search);
  // An unfiltered search also needs to survive navigation, while a fresh visit
  // to /ui/search must continue to show the initial empty form.
  if (params.get(SEARCH_MARKER) !== '1') return null;

  const page = Number(params.get('page'));
  const query: SearchQuery = {
    species: params.get('species') ?? '',
    dateStart: readDate(params, 'dateStart'),
    dateEnd: readDate(params, 'dateEnd'),
    confidenceMin: readConfidence(params, 'confidenceMin', DEFAULT_QUERY.confidenceMin),
    confidenceMax: readConfidence(params, 'confidenceMax', DEFAULT_QUERY.confidenceMax),
    verifiedStatus: readOption(params, 'verifiedStatus', [
      'any',
      'correct',
      'unverified',
      'false_positive',
    ]),
    lockedStatus: readOption(params, 'lockedStatus', ['any', 'locked', 'unlocked']),
    deviceFilter: params.get('deviceFilter') ?? '',
    timeOfDay: readOption(params, 'timeOfDay', ['any', 'day', 'night', 'sunrise', 'sunset']),
    page: Number.isSafeInteger(page) && page >= DEFAULT_QUERY.page ? page : DEFAULT_QUERY.page,
    sortBy: readOption(params, 'sortBy', [
      'date_desc',
      'date_asc',
      'species_asc',
      'confidence_desc',
    ]),
  };

  if (query.confidenceMin > query.confidenceMax) {
    query.confidenceMin = DEFAULT_QUERY.confidenceMin;
    query.confidenceMax = DEFAULT_QUERY.confidenceMax;
  }
  if (query.dateStart && query.dateEnd && query.dateStart > query.dateEnd) {
    query.dateEnd = '';
  }
  return query;
}

/** Build a search URL without changing its proxy prefix, hash, or unrelated parameters. */
export function buildSearchUrl(href: string, query: SearchQuery | null): string {
  const url = new URL(href);
  for (const key of Object.keys(DEFAULT_QUERY)) {
    url.searchParams.delete(key);
  }
  url.searchParams.delete(SEARCH_MARKER);

  if (query) {
    url.searchParams.set(SEARCH_MARKER, '1');
    for (const [key, value] of Object.entries(query)) {
      if (
        value !== '' &&
        !(value === 'any' && ['verifiedStatus', 'lockedStatus', 'timeOfDay'].includes(key))
      ) {
        url.searchParams.set(key, String(value));
      }
    }
  }
  return url.pathname + url.search + url.hash;
}
