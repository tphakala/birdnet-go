import { describe, it, expect, vi } from 'vitest';
import { fireEvent, screen } from '@testing-library/svelte';
import { createComponentTestFactory, createI18nMock } from '../../../../test/render-helpers';
import SearchBox from './SearchBox.svelte';

// German strings, so a hardcoded English fallback cannot pass these tests.
vi.mock('$lib/i18n', () => ({
  t: createI18nMock({
    'search.box.placeholder': 'Erkennungen durchsuchen',
    'search.box.clearSearch': 'Suche löschen',
  }),
}));

describe('SearchBox', () => {
  const searchBoxTest = createComponentTestFactory(SearchBox, { currentPage: 'dashboard' });

  it('uses the translated placeholder and accessible name by default', () => {
    searchBoxTest.render();

    const input = screen.getByRole('textbox', { name: 'Erkennungen durchsuchen' });
    expect(input).toHaveAttribute('placeholder', 'Erkennungen durchsuchen');
  });

  it('prefers a placeholder passed by the caller', () => {
    searchBoxTest.render({ placeholder: 'Find birds' });

    const input = screen.getByRole('textbox', { name: 'Find birds' });
    expect(input).toHaveAttribute('placeholder', 'Find birds');
  });

  it('labels the clear button with the translated text', async () => {
    searchBoxTest.render();

    const input = screen.getByRole('textbox');
    await fireEvent.input(input, { target: { value: 'robin' } });

    expect(screen.getByRole('button', { name: 'Suche löschen' })).toBeInTheDocument();
  });
});
