import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { act, cleanup, fireEvent, screen, waitFor } from '@testing-library/svelte';
import { createComponentTestFactory } from '../../../test/render-helpers';
import { api, fetchWithCSRF } from '$lib/utils/api';
import { buildSearchUrl, type SearchQuery } from '$lib/utils/searchQuery';
import { navigation } from '$lib/stores/navigation.svelte';
import Search from './Search.svelte';
import { flushSync } from 'svelte';

vi.mock('$lib/desktop/components/data/WeatherInfo.svelte');
vi.mock('$lib/desktop/features/dashboard/components/SourceBadge.svelte');
vi.mock('$lib/desktop/components/media/AudioPlayer.svelte');
vi.mock('$lib/desktop/components/media/MobileAudioPlayer.svelte');
vi.mock('$lib/desktop/components/ui/DatePicker.svelte');

vi.mock('$lib/utils/api', () => ({
  api: { get: vi.fn(), post: vi.fn() },
  fetchWithCSRF: vi.fn(),
}));

vi.mock('$lib/utils/auth', async () => {
  const { readable } = await import('svelte/store');
  return { isAuthenticated: readable(false), hasReviewPermission: readable(true) };
});

vi.mock('$lib/stores/settings', async () => {
  const { readable } = await import('svelte/store');
  return { dashboardSettings: readable({ temperatureUnit: 'celsius' }) };
});

vi.mock('$lib/stores/speciesDictionary.svelte', () => ({
  PER_VISITOR_SPECIES_LOCALE_ENABLED: false,
  loadDictionary: vi.fn(),
  searchScientificByCommon: vi.fn(),
  localizeScientific: () => undefined,
}));

const searchTest = createComponentTestFactory(Search);
const setupLocation = window.location;
const species = 'Red-breasted Nuthatch';
const response = {
  results: [
    {
      id: '42',
      timestamp: '2026-10-28T07:52:26',
      timeOfDay: 'day',
      commonName: species,
      scientificName: 'Sitta canadensis',
      confidence: 0.94,
      verified: 'unverified',
      locked: false,
      hasAudio: false,
    },
  ],
  total: 38,
  pages: 3,
};

async function waitForResults() {
  await waitFor(() => {
    expect(screen.getByRole('button', { name: 'common.search' })).toBeEnabled();
    expect(screen.getAllByText('Sitta canadensis').length).toBeGreaterThan(0);
  });
}

async function goBack() {
  await new Promise<void>(resolve => {
    window.addEventListener('popstate', () => resolve(), { once: true });
    window.history.back();
  });
}

async function goForward() {
  await new Promise<void>(resolve => {
    window.addEventListener('popstate', () => resolve(), { once: true });
    window.history.forward();
  });
}

describe('Search navigation state', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    // The shared setup replaces window.location with a static object. Use
    // jsdom's real Location so pushState/Back exercise actual history entries.
    Object.defineProperty(window, 'location', {
      configurable: true,
      writable: true,
      value: document.location,
    });
    window.history.replaceState({ unrelated: 'preserve' }, '', '/ui/search');
    vi.mocked(api.post).mockResolvedValue(response);
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    Object.defineProperty(window, 'location', { value: setupLocation });
  });

  it('restores the search, sort, page, and results after opening a detection and going Back', async () => {
    const first = searchTest.render();
    expect(api.post).not.toHaveBeenCalled();

    await fireEvent.input(screen.getByRole('textbox'), { target: { value: species } });
    await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
    await waitForResults();
    await fireEvent.click(
      screen.getByRole('button', { name: 'search.sortOptions.confidenceDesc' })
    );
    await waitForResults();
    await fireEvent.click(screen.getByRole('button', { name: '»' }));
    await waitForResults();

    expect(window.history.state).toEqual({ unrelated: 'preserve' });
    await fireEvent.click(
      screen.getAllByRole('button', { name: 'search.detailsPanel.viewDetails' })[0]
    );
    expect(window.location.pathname).toBe('/ui/detections/42');
    first.unmount();

    await goBack();
    expect(window.location.pathname).toBe('/ui/search');
    vi.mocked(api.post).mockClear();
    searchTest.render();
    await waitForResults();

    expect(screen.getByRole('textbox')).toHaveValue(species);
    expect(api.post).toHaveBeenCalledExactlyOnceWith(
      '/api/v2/search',
      expect.objectContaining({ species, sortBy: 'confidence_desc', page: 2 }),
      expect.anything()
    );
  });

  it('restores all advanced filters from a bookmarked search', async () => {
    const query: SearchQuery = {
      species,
      dateStart: '2026-10-01',
      dateEnd: '2026-11-30',
      confidenceMin: 0.8,
      confidenceMax: 0.95,
      verifiedStatus: 'unverified',
      lockedStatus: 'unlocked',
      deviceFilter: 'USB Audio',
      timeOfDay: 'day',
      page: 3,
      sortBy: 'date_asc',
    };
    window.history.replaceState({}, '', buildSearchUrl(window.location.href, query));
    searchTest.render();
    await waitForResults();

    expect(api.post).toHaveBeenCalledWith(
      '/api/v2/search',
      { ...query, speciesScientific: [] },
      expect.anything()
    );
    expect(screen.getByRole('button', { name: 'search.hideAdvancedFilters' })).toHaveAttribute(
      'aria-expanded',
      'true'
    );
    expect(screen.getByRole('slider', { name: 'search.fields.confidenceMin' })).toHaveValue('80');
    expect(screen.getByLabelText('search.fields.verifiedStatus')).toHaveValue('unverified');
  });

  it('restores Back and Forward between searches without remounting', async () => {
    searchTest.render();
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: species } });
    await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
    await waitForResults();

    navigation.navigate('/ui/search');
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: 'Robin' } });
    await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
    await waitForResults();

    await goBack();
    await waitForResults();
    expect(screen.getByRole('textbox')).toHaveValue(species);
    expect(api.post).toHaveBeenLastCalledWith(
      '/api/v2/search',
      expect.objectContaining({ species }),
      expect.anything()
    );

    await goForward();
    await waitForResults();
    expect(screen.getByRole('textbox')).toHaveValue('Robin');
    expect(api.post).toHaveBeenLastCalledWith(
      '/api/v2/search',
      expect.objectContaining({ species: 'Robin' }),
      expect.anything()
    );
  });

  it('clears the form when Back reaches a fresh search entry without remounting', async () => {
    searchTest.render();
    navigation.navigate('/ui/search');
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: species } });
    await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
    await waitForResults();

    await goBack();
    await waitFor(() => expect(screen.getByText('search.noSearchPerformed')).toBeInTheDocument());
    expect(screen.getByRole('textbox')).toHaveValue('');
    expect(window.location.search).toBe('');
  });

  it('keeps a bare Back entry clear when effects flush between popstate listeners', async () => {
    searchTest.render();
    await act(() => navigation.navigate('/ui/search'));
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: species } });
    await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
    await waitForResults();
    const capturePop = () => {
      navigation.handlePopState();
      // Native events can flush microtasks between App's capture listener and
      // Search's listener; JSDOM otherwise hides that browser ordering.
      flushSync();
    };
    window.addEventListener('popstate', capturePop, { capture: true });
    try {
      await goBack();
      await waitFor(() => expect(screen.getByText('search.noSearchPerformed')).toBeInTheDocument());
      expect(window.location.search).toBe('');
      expect(screen.getByRole('textbox')).toHaveValue('');
      expect(api.post).toHaveBeenCalledOnce();
    } finally {
      window.removeEventListener('popstate', capturePop, { capture: true });
    }
  });

  it.each(['search.sortOptions.confidenceDesc', '»'])(
    'keeps loaded results visible while requesting %s',
    async buttonName => {
      const { container } = searchTest.render();
      await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
      await waitForResults();
      await fireEvent.click(
        screen.getAllByRole('button', { name: 'search.review.reviewDetection' })[0]
      );
      vi.mocked(api.post).mockReturnValueOnce(new Promise(() => {}));
      await fireEvent.click(screen.getByRole('button', { name: buttonName }));
      expect(screen.getByText('search.loadingResults')).toBeVisible();
      expect(screen.getAllByText('Sitta canadensis').length).toBeGreaterThan(0);
      expect(container.querySelector('[data-skeleton]')).not.toBeInTheDocument();
      const nextPage = screen.getByRole('button', { name: '»' });
      expect(nextPage).toHaveAttribute('aria-disabled', 'true');
      expect(nextPage).toHaveAccessibleDescription('search.loadingResults');
      nextPage.focus();
      expect(nextPage).toHaveFocus();
      await fireEvent.click(nextPage);
      expect(api.post).toHaveBeenCalledTimes(2);
      for (const button of screen.getAllByRole('button', {
        name: 'search.detailsPanel.viewDetails',
      })) {
        expect(button).toHaveAttribute('aria-disabled', 'true');
        expect(button).toHaveAccessibleDescription('search.loadingResults');
        button.focus();
        expect(button).toHaveFocus();
        expect(button).toHaveAttribute('title', 'search.loadingResults');
        await fireEvent.click(button);
      }
      expect(window.location.pathname).toBe('/ui/search');
      for (const button of screen.getAllByRole('button', {
        name: 'search.review.reviewDetection',
      })) {
        expect(button).toHaveAttribute('aria-disabled', 'true');
        expect(button).toHaveAccessibleDescription('search.loadingResults');
        button.focus();
        expect(button).toHaveFocus();
        expect(button).toHaveAttribute('title', 'search.loadingResults');
        await fireEvent.click(button);
      }
      for (const button of screen.getAllByRole('button', { name: 'search.review.markCorrect' })) {
        expect(button).toHaveAttribute('aria-disabled', 'true');
        expect(button).toHaveAccessibleDescription('search.loadingResults');
        button.focus();
        expect(button).toHaveFocus();
        await fireEvent.click(button);
      }
      expect(fetchWithCSRF).not.toHaveBeenCalled();
    }
  );

  it('keeps pagination aligned with the attempted URL after a page request fails', async () => {
    searchTest.render();
    await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
    await waitForResults();
    vi.mocked(api.post).mockRejectedValueOnce(new Error('Network failure'));
    await fireEvent.click(screen.getByRole('button', { name: '»' }));
    await waitFor(() => expect(screen.getByRole('alert')).toBeInTheDocument());
    expect(new URLSearchParams(window.location.search).get('page')).toBe('2');
    expect(screen.getByRole('button', { name: '«' })).toHaveAttribute('aria-disabled', 'false');
    await fireEvent.click(screen.getByRole('button', { name: '»' }));
    await waitForResults();
    expect(api.post).toHaveBeenLastCalledWith(
      '/api/v2/search',
      expect.objectContaining({ page: 3 }),
      expect.anything()
    );
  });

  it('preserves the submitted query when opening details after re-selecting Search', async () => {
    const first = searchTest.render();
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: species } });
    await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
    await waitForResults();
    navigation.navigate('/ui/search');
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: 'Unsubmitted edit' } });
    await fireEvent.click(
      screen.getAllByRole('button', { name: 'search.detailsPanel.viewDetails' })[0]
    );
    first.unmount();

    await goBack();
    searchTest.render();
    await waitForResults();
    expect(screen.getByRole('textbox')).toHaveValue(species);
  });

  it('preserves only the submitted query on refresh after reselecting Search', async () => {
    const first = searchTest.render();
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: species } });
    await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
    await waitForResults();
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: 'Unsubmitted edit' } });
    await act(() => navigation.navigate('/ui/search'));
    expect(new URLSearchParams(window.location.search).get('species')).toBe(species);
    first.unmount();
    searchTest.render();
    await waitForResults();
    expect(screen.getByRole('textbox')).toHaveValue(species);
  });

  it('shows labelled skeletons while restoring results', async () => {
    vi.mocked(api.post).mockReturnValueOnce(new Promise(() => {}));
    window.history.replaceState({}, '', '/ui/search?searched=1');
    const { container } = searchTest.render();
    await waitFor(() => expect(screen.getByText('search.loadingResults')).toBeVisible());
    expect(container.querySelector('[data-skeleton]')).toBeInTheDocument();
    expect(container.querySelectorAll('thead th')).toHaveLength(7);
    expect(container.querySelector('tbody tr')?.children).toHaveLength(7);
    expect(screen.getAllByText('search.loadingResults')).toHaveLength(1);
    expect(screen.queryByText('search.noSearchPerformed')).not.toBeInTheDocument();
  });

  it.each([
    [0.29, 0.57, '29', '57'],
    [0.123, 0.987, '12', '99'],
  ])(
    'restores confidence %s–%s as whole percentages',
    async (min, max, expectedMin, expectedMax) => {
      window.history.replaceState(
        {},
        '',
        `/ui/search?searched=1&confidenceMin=${min}&confidenceMax=${max}`
      );
      searchTest.render();
      await waitForResults();
      expect(screen.getByRole('slider', { name: 'search.fields.confidenceMin' })).toHaveValue(
        expectedMin
      );
      expect(screen.getByRole('slider', { name: 'search.fields.confidenceMax' })).toHaveValue(
        expectedMax
      );
    }
  );

  it('keeps Search usable when the browser rejects a history write', async () => {
    searchTest.render();
    vi.spyOn(window.history, 'replaceState').mockImplementationOnce(() => {
      throw new DOMException('History writes are rate limited', 'SecurityError');
    });
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: species } });
    await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
    await waitForResults();
    expect(api.post).toHaveBeenCalledOnce();
    expect(screen.getByRole('button', { name: 'common.search' })).toBeEnabled();
  });

  it('restores a search with no filters, including an empty result set', async () => {
    vi.mocked(api.post).mockResolvedValue({ results: [], total: 0, pages: 1 });
    window.history.replaceState({}, '', '/ui/search?searched=1');
    searchTest.render();
    await waitFor(() => expect(screen.getByText('search.noResultsFound')).toBeInTheDocument());
    expect(screen.queryByText('search.noSearchPerformed')).not.toBeInTheDocument();
  });

  it('clears the saved search on reset so revisiting does not rerun it', async () => {
    window.history.replaceState(
      {},
      '',
      '/proxy/ui/search?searched=1&species=Robin&other=keep#results'
    );
    const first = searchTest.render();
    await waitForResults();
    await fireEvent.click(screen.getByRole('button', { name: 'common.reset' }));
    expect(window.location.pathname + window.location.search + window.location.hash).toBe(
      '/proxy/ui/search?other=keep#results'
    );
    first.unmount();

    vi.mocked(api.post).mockClear();
    searchTest.render();
    expect(api.post).not.toHaveBeenCalled();
    expect(screen.getByRole('textbox')).toHaveValue('');
    expect(screen.getByText('search.noSearchPerformed')).toBeInTheDocument();
  });

  it('does not resurrect results when a request finishes after Reset', async () => {
    let finishSearch: (value: typeof response) => void = () => {};
    const pending = new Promise<typeof response>(resolve => {
      finishSearch = resolve;
    });
    vi.mocked(api.post).mockReturnValueOnce(pending);
    searchTest.render();
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: species } });
    await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
    const signal = vi.mocked(api.post).mock.calls[0]?.[2]?.signal;

    await fireEvent.click(screen.getByRole('button', { name: 'common.reset' }));
    expect(signal?.aborted).toBe(true);
    await act(async () => {
      finishSearch(response);
      await pending;
    });

    expect(window.location.search).toBe('');
    expect(screen.getByText('search.noSearchPerformed')).toBeInTheDocument();
    expect(screen.queryByText('Sitta canadensis')).not.toBeInTheDocument();
  });

  it('keeps the submitted query when the form is edited while results load', async () => {
    let finishSearch: (value: typeof response) => void = () => {};
    const pending = new Promise<typeof response>(resolve => {
      finishSearch = resolve;
    });
    vi.mocked(api.post).mockReturnValueOnce(pending);
    const first = searchTest.render();
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: species } });
    await fireEvent.click(screen.getByRole('button', { name: 'common.search' }));
    await fireEvent.input(screen.getByRole('textbox'), { target: { value: 'Robin' } });
    await act(async () => {
      finishSearch(response);
      await pending;
    });
    first.unmount();

    searchTest.render();
    await waitForResults();
    expect(screen.getByRole('textbox')).toHaveValue(species);
    expect(api.post).toHaveBeenLastCalledWith(
      '/api/v2/search',
      expect.objectContaining({ species }),
      expect.anything()
    );
  });
});
