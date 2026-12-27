import { render, screen, fireEvent, cleanup } from '@testing-library/svelte';
import { describe, it, expect, afterEach, vi } from 'vitest';
import SpeciesSelector from './SpeciesSelector.svelte';
import { createSpeciesId } from '$lib/types/species';

afterEach(() => cleanup());

describe('SpeciesSelector chip dropdown', () => {
  it('marks a selected option as checked', async () => {
    render(SpeciesSelector, {
      props: {
        species: [
          {
            id: createSpeciesId('sp1'),
            commonName: 'Robin',
            scientificName: 'Turdus migratorius',
          },
        ],
        selected: ['sp1'],
        variant: 'chip',
      },
    });

    // The dropdown options only render once the combobox is expanded.
    const input = screen.getByRole('combobox');
    await fireEvent.focus(input);

    const option = screen.getByRole('option', { name: /Robin/ });
    expect(option).toHaveAttribute('aria-selected', 'true');
    expect(option.querySelector('[data-checked="true"]')).not.toBeNull();
  });

  it('reports the new selection through onChange when an option is picked, removed or cleared', async () => {
    const onChange = vi.fn();
    render(SpeciesSelector, {
      props: {
        species: [
          { id: createSpeciesId('sp1'), commonName: 'Robin' },
          { id: createSpeciesId('sp2'), commonName: 'Wren' },
          { id: createSpeciesId('sp3'), commonName: 'Dunnock' },
        ],
        selected: ['sp1', 'sp2'],
        variant: 'chip',
        onChange,
      },
    });
    await fireEvent.focus(screen.getByRole('combobox'));

    // The parent owns the selection, so every step starts from sp1 and sp2.
    await fireEvent.click(screen.getByRole('option', { name: /Dunnock/ }));
    expect(onChange).toHaveBeenLastCalledWith(['sp1', 'sp2', 'sp3']);

    await fireEvent.click(screen.getByRole('option', { name: /Robin/ }));
    expect(onChange).toHaveBeenLastCalledWith(['sp2']);

    await fireEvent.click(screen.getByRole('button', { name: 'Remove Wren' }));
    expect(onChange).toHaveBeenLastCalledWith(['sp1']);

    await fireEvent.click(screen.getByTitle('Clear all selections'));
    expect(onChange).toHaveBeenLastCalledWith([]);
    expect(onChange).toHaveBeenCalledTimes(4);
  });
});
