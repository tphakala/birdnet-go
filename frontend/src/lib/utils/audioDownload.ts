import type { Detection } from '$lib/types/detection.types';
import { downloadFromUrl } from '$lib/utils/fileHelpers';
import { audioUrlFor, getPlaybackDenoiseDefault } from '$lib/utils/playbackDenoise';

/** Download a detection's audio clip from a card or action menu. */
export function downloadDetectionAudio(detection: Detection): void {
  // Content-Disposition names the stored clip or the denoised WAV the server returns.
  downloadFromUrl(audioUrlFor(detection.id, getPlaybackDenoiseDefault()));
}

/** Matches the RFC 5987 `filename*=UTF-8''<percent-encoded>` form. */
const EXTENDED_FILENAME_PATTERN = /filename\*=UTF-8''([^;]+)/i;
/** Matches the plain `filename="<name>"` form. */
const PLAIN_FILENAME_PATTERN = /filename="?([^";]+)"?/i;

/**
 * File extension of the container the server produces for the formats whose name
 * is not their extension; other formats use their own name.
 */
export const CLIP_CONTAINER_EXTENSION: Partial<Record<string, string>> = {
  aac: 'm4a',
  opus: 'ogg',
};

/**
 * Return the file extension (without a dot) of the filename in a
 * Content-Disposition header, so a download is named for the container the
 * server actually produced. Falls back to `fallback` when the header is absent,
 * carries no filename, or the filename has no extension.
 */
export function extensionFromContentDisposition(header: string | null, fallback: string): string {
  if (!header) return fallback;

  let filename: string | undefined;
  const extended = EXTENDED_FILENAME_PATTERN.exec(header);
  if (extended?.[1] !== undefined) {
    try {
      filename = decodeURIComponent(extended[1]);
    } catch {
      filename = undefined;
    }
  }
  filename ??= PLAIN_FILENAME_PATTERN.exec(header)?.[1];

  const dot = filename?.lastIndexOf('.') ?? -1;
  if (!filename || dot < 0 || dot === filename.length - 1) return fallback;
  return filename.slice(dot + 1);
}
