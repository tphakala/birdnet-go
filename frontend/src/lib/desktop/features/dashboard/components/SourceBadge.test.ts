import { cleanup, screen } from '@testing-library/svelte';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { renderTyped } from '../../../../../test/render-helpers';
import SourceBadge from './SourceBadge.svelte';

const state = vi.hoisted(() => ({
  sources: [] as { name: string; device: string }[],
  streams: [] as { name: string; url: string; enabled: boolean }[],
}));

vi.mock('$lib/stores/settings', async () => {
  const { readable } = await import('svelte/store');
  return {
    settingsStore: readable({
      formData: {
        realtime: { audio: { sources: state.sources }, rtsp: { streams: state.streams } },
      },
    }),
  };
});
vi.mock('$lib/utils/auth', async () => {
  const { readable } = await import('svelte/store');
  return { isAuthenticated: readable(true) };
});

const garden = { name: 'Garden', device: 'hw:0' };
const pond = { name: 'Pond', url: 'rtsp://pond', enabled: true };

function show(displayName: string, variant: 'overlay' | 'inline' = 'overlay') {
  renderTyped(SourceBadge, {
    props: { detection: { source: { id: 'audio_card_1', displayName } }, variant },
  });
}

afterEach(() => {
  cleanup();
  state.sources.length = 0;
  state.streams.length = 0;
});

describe('SourceBadge overlay', () => {
  it('hides the label of the only active source', () => {
    state.sources.push(garden);
    state.streams.push({ ...pond, enabled: false });
    show('Garden');
    expect(screen.queryByText('Garden')).not.toBeInTheDocument();
  });

  it('keeps the label of a removed or disabled source', () => {
    state.sources.push(garden);
    state.streams.push({ ...pond, enabled: false });
    show('Pond');
    expect(screen.getByText('Pond')).toBeInTheDocument();
  });

  it('keeps every label when several sources are active', () => {
    state.sources.push(garden);
    state.streams.push(pond);
    show('Garden');
    expect(screen.getByText('Garden')).toBeInTheDocument();
  });

  it('always shows the inline variant', () => {
    state.sources.push(garden);
    show('Garden', 'inline');
    expect(screen.getByText('Garden')).toBeInTheDocument();
  });
});
