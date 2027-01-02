import { describe, it, expect, vi } from 'vitest';
import { screen, fireEvent } from '@testing-library/svelte';
import { renderTyped } from '../../../../test/render-helpers';
import RarityBandsEditor from './RarityBandsEditor.svelte';
import type { RarityBand } from '$lib/stores/settings';

const bands: RarityBand[] = [
  { maxOccurrence: 0.1, minDetections: 3 },
  { maxOccurrence: 0.9, minDetections: 2 },
];

function renderEditor(overrides: { bands?: RarityBand[]; disabled?: boolean } = {}) {
  const onUpdate = vi.fn<(bands: RarityBand[]) => void>();
  renderTyped(RarityBandsEditor, {
    props: {
      id: 'rarity-bands',
      bands: overrides.bands ?? bands,
      onUpdate,
      disabled: overrides.disabled ?? false,
    },
  });
  return { onUpdate };
}

describe('RarityBandsEditor', () => {
  it('renders one row per band with its values', () => {
    renderEditor();

    const occurrenceInputs = screen.getAllByLabelText(
      'components.forms.rarityBands.maxOccurrence.label'
    );
    const detectionInputs = screen.getAllByLabelText(
      'components.forms.rarityBands.minDetections.label'
    );
    expect(occurrenceInputs).toHaveLength(2);
    expect(occurrenceInputs[0]).toHaveValue(0.1);
    expect(detectionInputs[1]).toHaveValue(2);
  });

  it('appends a band when add is clicked', async () => {
    const { onUpdate } = renderEditor();

    await fireEvent.click(screen.getByRole('button', { name: /addBand/ }));

    expect(onUpdate).toHaveBeenCalledWith([...bands, { maxOccurrence: 0.5, minDetections: 2 }]);
  });

  it('removes the chosen band', async () => {
    const { onUpdate } = renderEditor();

    // The mocked t() returns the bare key, so both remove buttons share a name.
    const removeButtons = screen.getAllByRole('button', {
      name: 'components.forms.rarityBands.removeBand',
    });
    await fireEvent.click(removeButtons[0]);

    expect(onUpdate).toHaveBeenCalledWith([bands[1]]);
  });

  it('updates the edited field of the edited band only', async () => {
    const { onUpdate } = renderEditor();

    const detectionInputs = screen.getAllByLabelText(
      'components.forms.rarityBands.minDetections.label'
    );
    await fireEvent.input(detectionInputs[0], { target: { value: '5' } });
    await fireEvent.change(detectionInputs[0], { target: { value: '5' } });

    expect(onUpdate).toHaveBeenLastCalledWith([{ maxOccurrence: 0.1, minDetections: 5 }, bands[1]]);
  });

  // MAX_RARITY_BAND_DETECTIONS mirrors conf.MaxRarityBandDetections, which is capped at
  // the confirmations a detection can actually collect in the default 15s detection
  // window at the 3s BirdNET clip. A higher value here would offer the user a band that
  // the backend rejects on save.
  it('caps confirmations at the count the backend accepts', () => {
    renderEditor();

    const detectionInputs = screen.getAllByLabelText(
      'components.forms.rarityBands.minDetections.label'
    );
    for (const input of detectionInputs) {
      expect(input).toHaveAttribute('max', '5');
      expect(input).toHaveAttribute('min', '1');
    }
  });

  it('keeps a saved occurrence below the input step on focus and blur', async () => {
    const { onUpdate } = renderEditor({ bands: [{ maxOccurrence: 0.005, minDetections: 3 }] });

    const occurrenceInput = screen.getByLabelText(
      'components.forms.rarityBands.maxOccurrence.label'
    );
    await fireEvent.focus(occurrenceInput);
    await fireEvent.blur(occurrenceInput);

    expect(onUpdate).not.toHaveBeenCalled();
    expect(occurrenceInput).toHaveValue(0.005);
  });

  it('still raises an entered occurrence of 0 to the minimum', async () => {
    const { onUpdate } = renderEditor({ bands: [bands[0]] });

    const occurrenceInput = screen.getByLabelText(
      'components.forms.rarityBands.maxOccurrence.label'
    );
    await fireEvent.input(occurrenceInput, { target: { value: '0' } });
    await fireEvent.change(occurrenceInput, { target: { value: '0' } });

    expect(onUpdate).toHaveBeenLastCalledWith([{ maxOccurrence: 0.01, minDetections: 3 }]);
  });

  it('keeps the last band and says why', async () => {
    const { onUpdate } = renderEditor({ bands: [bands[0]] });

    const remove = screen.getByRole('button', {
      name: 'components.forms.rarityBands.removeBand',
    });
    expect(remove).toHaveAttribute('aria-disabled', 'true');
    expect(screen.getByText('components.forms.rarityBands.lastBandRequired')).toBeInTheDocument();

    await fireEvent.click(remove);
    expect(onUpdate).not.toHaveBeenCalled();
  });

  it('explains an empty band list', () => {
    renderEditor({ bands: [] });

    expect(screen.getByText('components.forms.rarityBands.emptyState')).toBeInTheDocument();
  });

  it('blocks adding past the band limit and says why', async () => {
    const full = Array.from({ length: 10 }, (_, i) => ({
      maxOccurrence: (i + 1) / 10,
      minDetections: 2,
    }));
    const { onUpdate } = renderEditor({ bands: full });

    const add = screen.getByRole('button', { name: /addBand/ });
    expect(add).toHaveAttribute('aria-disabled', 'true');
    expect(screen.getByText('components.forms.rarityBands.maxBandsReached')).toBeInTheDocument();

    await fireEvent.click(add);
    expect(onUpdate).not.toHaveBeenCalled();
  });

  it('explains why add is unavailable while the settings are busy', () => {
    renderEditor({ disabled: true });

    const add = screen.getByRole('button', { name: /addBand/ });
    expect(add).toHaveAttribute('aria-disabled', 'true');
    const reason = screen.getByText('components.forms.rarityBands.disabledReason');
    expect(add.getAttribute('aria-describedby')).toBe(reason.id);
  });
});
