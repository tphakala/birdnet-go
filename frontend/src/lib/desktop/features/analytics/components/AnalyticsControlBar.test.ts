import { describe, it, expect, vi, afterEach } from 'vitest';
import { render, screen, cleanup, fireEvent, within } from '@testing-library/svelte';

import AnalyticsControlBar from './AnalyticsControlBar.svelte';
import { parseAnalyticsParams } from '../registry/analyticsParams';
import { createSpeciesId } from '$lib/types/species';
import type { Species } from '$lib/types/species';
import type { AnalyticsParams, AudioSourceOption } from '../registry/types';

afterEach(() => cleanup());

const sources: AudioSourceOption[] = [
  { id: '7', name: 'camera-7', count: 42 },
  { id: '3', name: 'audio-source-3', count: 9 },
];

const NOW = new Date(2026, 5, 19, 12, 0, 0);

const species: Species[] = [
  {
    id: createSpeciesId('Turdus merula'),
    commonName: 'Common Blackbird',
    scientificName: 'Turdus merula',
    count: 120,
  },
  {
    id: createSpeciesId('Parus major'),
    commonName: 'Great Tit',
    scientificName: 'Parus major',
    count: 80,
  },
];

function makeParams(overrides: Partial<AnalyticsParams> = {}): AnalyticsParams {
  return {
    ...parseAnalyticsParams('', { now: NOW }),
    ...overrides,
  };
}

describe('AnalyticsControlBar', () => {
  it('hides the source filter when no chart on the tab uses source and no source is selected', () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      // sourceApplicable defaults to false and no source is set: the control is hidden entirely
      // (no chart consumes the source dimension yet, so a permanently-disabled control is dropped).
      props: {
        params: makeParams(),
        availableSpecies: species,
        availableSources: sources,
        onParamsChange,
      },
    });

    expect(screen.queryByText('analytics.hub.controls.source')).not.toBeInTheDocument();
    expect(
      screen.queryByText('analytics.hub.controls.sourceNotApplicable')
    ).not.toBeInTheDocument();
  });

  it('still shows the source filter (enabled, so it is clearable) when a stale source is set even though no chart uses source', () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      // sourceApplicable defaults to false, but a stale source arrived via a URL/bookmark. The
      // control must render so the value is never stuck, and stay enabled so it can be cleared.
      props: {
        params: makeParams({ source: '7' }),
        availableSpecies: species,
        availableSources: [],
        onParamsChange,
      },
    });

    expect(screen.getByText('analytics.hub.controls.source')).toBeInTheDocument();
    // Enabled: no disabled-reason help text is present, so "All sources" can be selected to clear it.
    expect(
      screen.queryByText('analytics.hub.controls.sourceNotApplicable')
    ).not.toBeInTheDocument();
    expect(screen.queryByText('analytics.hub.controls.sourceNone')).not.toBeInTheDocument();
  });

  it('disables the source filter with a distinct reason when applicable but no sources exist', () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      props: {
        params: makeParams(),
        availableSpecies: species,
        availableSources: [],
        sourceApplicable: true,
        onParamsChange,
      },
    });

    expect(screen.getByText('analytics.hub.controls.sourceNone')).toBeInTheDocument();
  });

  it('disables the source filter with a loading reason while sources load', () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      props: {
        params: makeParams(),
        availableSpecies: species,
        availableSources: [],
        sourceApplicable: true,
        loadingSources: true,
        onParamsChange,
      },
    });

    expect(screen.getByText('analytics.hub.controls.sourceLoading')).toBeInTheDocument();
  });

  it('enables the source filter and reports a selection when a chart on the tab uses source', async () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      props: {
        params: makeParams(),
        availableSpecies: species,
        availableSources: sources,
        sourceApplicable: true,
        onParamsChange,
      },
    });

    // Enabled: no disabled-reason help text is present.
    expect(
      screen.queryByText('analytics.hub.controls.sourceNotApplicable')
    ).not.toBeInTheDocument();

    // Open the source dropdown (its trigger shows the "All sources" label) and pick a source.
    const trigger = screen.getByText('analytics.hub.controls.sourceAll').closest('button');
    expect(trigger).not.toBeNull();
    await fireEvent.click(trigger as HTMLButtonElement);

    const option = await screen.findByText('camera-7');
    await fireEvent.click(option);

    expect(onParamsChange).toHaveBeenCalledWith({ source: '7' });
  });

  it('keeps the source filter enabled to clear a stale selection even when no sources are returned', () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      props: {
        // A source is set (e.g. from a URL/bookmark) but the live list came back empty.
        params: makeParams({ source: '7' }),
        availableSpecies: species,
        availableSources: [],
        sourceApplicable: true,
        onParamsChange,
      },
    });

    // Enabled (no disabled reason) so the user can reset back to "All sources" and recover.
    expect(screen.queryByText('analytics.hub.controls.sourceNone')).not.toBeInTheDocument();
    expect(
      screen.queryByText('analytics.hub.controls.sourceNotApplicable')
    ).not.toBeInTheDocument();
  });

  it('explains when species filtering does not apply to the active tab', () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      props: {
        params: makeParams(),
        availableSpecies: species,
        speciesApplicable: false,
        onParamsChange,
      },
    });

    expect(
      screen.getAllByText('analytics.hub.controls.speciesNotApplicable').length
    ).toBeGreaterThan(0);
  });

  it('reports custom date edits through onParamsChange', async () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      props: {
        params: makeParams({ range: 'custom', start: '2026-01-01', end: '2026-02-01' }),
        availableSpecies: species,
        onParamsChange,
      },
    });

    const startInput = screen.getByLabelText('analytics.advanced.filters.startDate');
    await fireEvent.change(startInput, { target: { value: '2026-01-15' } });

    expect(onParamsChange).toHaveBeenCalledWith(
      expect.objectContaining({ range: 'custom', start: '2026-01-15', end: '2026-02-01' })
    );
  });

  it('reports a preset range change through onParamsChange', async () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      props: { params: makeParams({ range: 'week' }), availableSpecies: species, onParamsChange },
    });

    // Open the date-range dropdown (trigger shows the current value label).
    const trigger = screen.getByText('analytics.advanced.dateRangeOptions.week').closest('button');
    expect(trigger).not.toBeNull();
    await fireEvent.click(trigger as HTMLButtonElement);

    // Pick the "month" option.
    const monthOption = await screen.findByText('analytics.advanced.dateRangeOptions.month');
    await fireEvent.click(monthOption);

    expect(onParamsChange).toHaveBeenCalledWith(expect.objectContaining({ range: 'month' }));
  });

  it('expands and collapses the species selector via the toggle', async () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      props: { params: makeParams(), availableSpecies: species, onParamsChange },
    });

    const toggle = document.getElementById('analyticsSpeciesToggle') as HTMLButtonElement;
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    // Collapsed by default: the species panel is not in the DOM.
    expect(document.querySelector('#analyticsSpeciesPanel')).not.toBeInTheDocument();

    await fireEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'true');
    expect(document.querySelector('#analyticsSpeciesPanel')).toBeInTheDocument();

    await fireEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(document.querySelector('#analyticsSpeciesPanel')).not.toBeInTheDocument();
  });

  it('applies a picked species to the params', async () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      props: { params: makeParams(), availableSpecies: species, onParamsChange },
    });

    // The toggle labels the panel, so the two share an accessible name.
    const name = 'analytics.advanced.speciesSelection';
    await fireEvent.click(screen.getByRole('button', { name }));
    const panel = within(screen.getByRole('group', { name }));
    await fireEvent.focus(panel.getByRole('combobox'));
    await fireEvent.click(panel.getByRole('option', { name: /Common Blackbird/ }));

    expect(onParamsChange).toHaveBeenCalledExactlyOnceWith({ species: ['Turdus merula'] });
  });

  it('hides the species toggle entirely when species filtering does not apply', () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      props: {
        params: makeParams(),
        availableSpecies: species,
        speciesApplicable: false,
        onParamsChange,
      },
    });

    // A permanently-disabled toggle with a stale selection count is confusing, so the control is
    // dropped entirely; the "not applicable" note (asserted above) is the only explanation shown.
    expect(document.querySelector('#analyticsSpeciesToggle')).not.toBeInTheDocument();
    expect(document.querySelector('#analyticsSpeciesPanel')).not.toBeInTheDocument();
  });

  it('shows the species toggle when species filtering applies', () => {
    const onParamsChange = vi.fn();
    render(AnalyticsControlBar, {
      props: {
        params: makeParams(),
        availableSpecies: species,
        speciesApplicable: true,
        onParamsChange,
      },
    });

    const toggle = document.getElementById('analyticsSpeciesToggle');
    expect(toggle).toBeInTheDocument();
    expect(toggle).not.toBeDisabled();
  });
});
