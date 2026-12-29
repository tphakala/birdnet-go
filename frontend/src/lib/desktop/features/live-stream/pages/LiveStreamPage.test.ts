import { describe, it, expect, vi } from 'vitest';
import Hls from 'hls.js';
import { fireEvent, render, screen, waitFor } from '@testing-library/svelte';
import { installFakeMediaElement } from '../../../../../test/fakeMediaElement';
import LiveStreamPage from './LiveStreamPage.svelte';

const mocks = vi.hoisted(() => ({
  spectrumStart: vi.fn(),
  spectrumClose: vi.fn(),
  fetchWithCSRF: vi.fn().mockResolvedValue({
    stream_token: 'token',
    playlist_url: '/playlist.m3u8',
    spectrum_url: '/spectrum',
  }),
}));

vi.mock('$lib/utils/api', () => ({ fetchWithCSRF: mocks.fetchWithCSRF }));

vi.mock('$lib/utils/liveSpectrum', async importOriginal => ({
  ...(await importOriginal<typeof import('$lib/utils/liveSpectrum')>()),
  LiveSpectrum: class {
    fftSize = 1024;
    sampleRate = 48000;
    close = mocks.spectrumClose;
    observe = () => null;
    constructor(url: string, media: HTMLMediaElement) {
      mocks.spectrumStart(url, media);
    }
  },
}));

vi.mock('$lib/utils/ReconnectingEventSource', () => ({
  ReconnectingEventSource: class {
    set onmessage(handler: ((event: { data: string }) => void) | null) {
      queueMicrotask(() =>
        handler?.({
          data: JSON.stringify({ type: 'audio-level', levels: { fixture: { name: 'Fixture' } } }),
        })
      );
    }
    onerror: unknown = null;
    addEventListener() {}
    close() {}
  },
}));

vi.mock('$lib/stores/appState.svelte', () => ({
  hasLiveAudioAccess: () => true,
  appState: { csrfToken: 'token', audioExportEnabled: false },
  getCsrfToken: () => 'token',
}));

describe('LiveStreamPage accessibility', () => {
  it('names the audio source dropdown independently of its placeholder or selection', () => {
    render(LiveStreamPage);

    const trigger = screen.getByRole('combobox', { name: 'spectrogram.page.sourceLabel' });
    expect(trigger).toHaveAttribute('aria-haspopup', 'listbox');
  });
});

describe('LiveStreamPage spectrum lifecycle', () => {
  it('uses the spectrum URL for the active media element and releases it on unmount', async () => {
    const media = installFakeMediaElement();
    const supportsHls = vi.spyOn(Hls, 'isSupported').mockReturnValue(false);
    const canPlayType = vi.spyOn(media.element, 'canPlayType').mockReturnValue('maybe');
    const view = render(LiveStreamPage);
    try {
      const startButton = await screen.findByRole('button', {
        name: 'spectrogram.page.sourceLabel',
      });
      await fireEvent.click(startButton);
      await waitFor(() =>
        expect(mocks.spectrumStart).toHaveBeenCalledWith('/spectrum', media.element)
      );
      expect(await screen.findByText('spectrogram.page.connected')).toBeInTheDocument();
      expect(mocks.spectrumClose).not.toHaveBeenCalled();
    } finally {
      view.unmount();
      canPlayType.mockRestore();
      supportsHls.mockRestore();
      media.restore();
    }
    expect(mocks.spectrumClose).toHaveBeenCalledOnce();
  });
});
