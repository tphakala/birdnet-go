import { describe, it, expect, vi, afterEach } from 'vitest';
import {
  downloadDetectionAudio,
  CLIP_CONTAINER_EXTENSION,
  extensionFromContentDisposition,
} from './audioDownload';
import type { Detection } from '$lib/types/detection.types';

const playbackDefault = vi.hoisted(() => ({ preset: '' }));
vi.mock('$lib/utils/playbackDenoise', async importOriginal => ({
  ...(await importOriginal<typeof import('$lib/utils/playbackDenoise')>()),
  getPlaybackDenoiseDefault: () => playbackDefault.preset,
}));

function makeDetection(overrides: Partial<Detection>): Detection {
  return {
    id: 42,
    commonName: 'House Sparrow',
    scientificName: 'Passer domesticus',
    date: '2026-06-22',
    time: '14:30:05',
    beginTime: '2026-06-22T14:30:05',
    endTime: '2026-06-22T14:30:08',
    speciesCode: 'houspa',
    confidence: 0.9,
    verified: 'unverified',
    locked: false,
    ...overrides,
  };
}

describe('extensionFromContentDisposition', () => {
  it('reads the extension from the extended filename form', () => {
    expect(
      extensionFromContentDisposition("attachment; filename*=UTF-8''clip_0.5-1.5.m4a", 'aac')
    ).toBe('m4a');
    expect(
      extensionFromContentDisposition("attachment; filename*=UTF-8''clip_1.0-2.0.ogg", 'opus')
    ).toBe('ogg');
  });

  it('reads the extension from the plain filename form', () => {
    expect(extensionFromContentDisposition('attachment; filename="clip.flac"', 'wav')).toBe('flac');
  });

  it('decodes percent-encoded filenames', () => {
    expect(extensionFromContentDisposition("attachment; filename*=UTF-8''a%20b.mp3", 'wav')).toBe(
      'mp3'
    );
  });

  it('falls back when there is no usable filename', () => {
    expect(extensionFromContentDisposition(null, 'wav')).toBe('wav');
    expect(extensionFromContentDisposition('attachment', 'wav')).toBe('wav');
    expect(extensionFromContentDisposition('attachment; filename="clip"', 'wav')).toBe('wav');
    expect(extensionFromContentDisposition("attachment; filename*=UTF-8''%E0%A4%A", 'wav')).toBe(
      'wav'
    );
  });
});

describe('CLIP_CONTAINER_EXTENSION', () => {
  it('maps AAC and Opus to their containers', () => {
    expect(CLIP_CONTAINER_EXTENSION).toEqual({ aac: 'm4a', opus: 'ogg' });
  });
});

describe('downloadDetectionAudio', () => {
  afterEach(() => {
    playbackDefault.preset = '';
    vi.restoreAllMocks();
  });

  function triggerDownload() {
    const click = vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => {});
    downloadDetectionAudio(makeDetection({ clipName: '2026/06/clip.m4a' }));
    expect(click).toHaveBeenCalledOnce();
    return click.mock.contexts[0];
  }

  it('uses the filename from the stored audio response for an M4A clip', () => {
    const link = triggerDownload();
    expect(link).toHaveAttribute('href', '/api/v2/audio/42');
    expect(link).toHaveAttribute('download', '');
  });

  it('uses the response filename when denoising changes the audio format', () => {
    playbackDefault.preset = 'light-medium';
    const link = triggerDownload();
    expect(link).toHaveAttribute('href', '/api/v2/audio/42?denoise=light-medium');
    expect(link).toHaveAttribute('download', '');
  });
});
