import { ReconnectingEventSource } from './ReconnectingEventSource';
import { isPlainObject } from './security';

const FFT_SIZE = 1024;
const BIN_COUNT = FFT_SIZE / 2;
const SAMPLE_RATE = 48000;
const COLUMN_INTERVAL_MS = 50;
const ANALYSER_PROBE_MS = 1000;
// Six HLS segments of up to 30 seconds, plus one segment of headroom.
const MAX_HISTORY_MS = 210_000;
const MAX_COLUMNS = MAX_HISTORY_MS / COLUMN_INTERVAL_MS;
const SPECTRUM_DB_SPAN = 70;
const HAVE_CURRENT_DATA = 2;
const MAX_RECONNECT_FAILURES = 3;

interface Column {
  time: number;
  epoch: number;
  bins: Uint8Array;
}

interface Position {
  time: number;
  epoch: number;
}

function parseSpectrumEvent(event: Event): unknown {
  if (!(event instanceof MessageEvent) || typeof event.data !== 'string') return null;
  try {
    const payload: unknown = JSON.parse(event.data);
    return payload;
  } catch {
    return null;
  }
}

/** Look up display magnitudes after applying the viewer's visualization gain. */
export function spectrumGainMap(gainDb: number): Uint8Array {
  const offset = (gainDb * 255) / SPECTRUM_DB_SPAN;
  return Uint8Array.from({ length: 256 }, (_, value) =>
    value === 0 ? 0 : Math.max(0, Math.min(255, Math.round(value + offset)))
  );
}

/** Live spectrum for one playback session. The canvas remains the only analyser reader. */
export class LiveSpectrum {
  readonly sampleRate = SAMPLE_RATE;
  readonly fftSize = FFT_SIZE;

  private stream: ReconnectingEventSource | null = null;
  private columns: Column[] = [];
  private oldestColumn = 0;
  private metadataReceived = false;
  private browserWorks = false;
  private selected = false;
  private closed = false;
  private position: Position | null = null;
  private firstBlindTime: number | null = null;
  private lastMediaTime = -1;

  constructor(
    private readonly url: string,
    private readonly audio: HTMLMediaElement,
    private readonly hlsDate: () => Date | null
  ) {}

  private programTime(): number | null {
    const playingDate = this.hlsDate()?.getTime();
    if (playingDate !== undefined && Number.isFinite(playingDate) && playingDate > 0) {
      return playingDate;
    }
    if (!('getStartDate' in this.audio) || typeof this.audio.getStartDate !== 'function') {
      return null;
    }
    const startDate: unknown = this.audio.getStartDate();
    if (!(startDate instanceof Date)) return null;
    const start = startDate.getTime();
    return Number.isFinite(start) && start > 0 ? start + this.audio.currentTime * 1000 : null;
  }

  /** Observe the current render frame and return the media clock once the fallback is selected. */
  observe(analyser: AnalyserNode | null, bins: Uint8Array): Position | null {
    if (this.closed || this.browserWorks) return null;
    if (analyser?.context.state === 'running' && bins.some(value => value > 0)) {
      this.browserWorks = true;
      this.disconnect();
      return null;
    }

    const mediaTime = this.audio.currentTime;
    if (
      this.audio.paused ||
      this.audio.ended ||
      this.audio.seeking ||
      this.audio.readyState < HAVE_CURRENT_DATA ||
      mediaTime === this.lastMediaTime
    ) {
      return this.position;
    }
    const rewound = mediaTime < this.lastMediaTime;
    this.lastMediaTime = mediaTime;
    if (rewound) this.firstBlindTime = null;

    const time = this.programTime();
    if (time === null) return this.position;
    if (!this.selected && analyser && analyser.context.state !== 'running') {
      this.firstBlindTime = null;
      return null;
    }
    this.firstBlindTime ??= mediaTime;
    if (!this.stream && (mediaTime - this.firstBlindTime) * 1000 >= ANALYSER_PROBE_MS) {
      this.connect();
    }

    const col = this.columnAt(time);
    // Compare with the column actually at the playhead. Genuine silence
    // leaves the provisional subscription open without selecting it.
    if (!this.selected && col?.bins.some(value => value > 0)) this.selected = true;
    if (!this.selected) return null;
    this.position = { time, epoch: col?.epoch ?? this.position?.epoch ?? 0 };
    return this.position;
  }

  /** Read the bins that cover a pixel's playhead time. A gap has no bins. */
  binsAt(time: number): Uint8Array | undefined {
    return this.columnAt(time)?.bins;
  }

  private columnAt(time: number): Column | undefined {
    // Find the first interval whose right boundary is after this pixel.
    let low = 0;
    let high = this.columns.length;
    while (low < high) {
      const middle = Math.floor((low + high) / 2);
      const column = this.columns.at((this.oldestColumn + middle) % MAX_COLUMNS);
      if (column && column.time + COLUMN_INTERVAL_MS / 2 <= time) {
        low = middle + 1;
      } else {
        high = middle;
      }
    }
    const col =
      low < this.columns.length
        ? this.columns.at((this.oldestColumn + low) % MAX_COLUMNS)
        : undefined;
    return col && time >= col.time - COLUMN_INTERVAL_MS / 2 ? col : undefined;
  }

  private connect(): void {
    const stream = new ReconnectingEventSource(this.url);
    this.stream = stream;
    stream.onreconnectfailed = attempts => {
      if (attempts >= MAX_RECONNECT_FAILURES) this.close();
    };
    stream.addEventListener('spectrum-meta', event => {
      const meta = parseSpectrumEvent(event);
      this.metadataReceived =
        isPlainObject(meta) &&
        meta.sampleRate === SAMPLE_RATE &&
        meta.fftSize === FFT_SIZE &&
        meta.columnIntervalMs === COLUMN_INTERVAL_MS;
      if (!this.metadataReceived) this.clearColumns();
    });
    stream.addEventListener('spectrum', event => {
      if (!this.metadataReceived) return;
      const column = parseSpectrumEvent(event);
      if (
        !isPlainObject(column) ||
        typeof column.pdtMs !== 'number' ||
        !Number.isSafeInteger(column.pdtMs) ||
        column.pdtMs <= 0 ||
        typeof column.epoch !== 'number' ||
        !Number.isSafeInteger(column.epoch) ||
        column.epoch < 0 ||
        typeof column.bins !== 'string' ||
        column.bins.length !== Math.ceil(BIN_COUNT / 3) * 4
      ) {
        return;
      }
      try {
        const decoded = globalThis.atob(column.bins);
        if (decoded.length !== BIN_COUNT) return;
        const last = this.columns.at((this.oldestColumn + this.columns.length - 1) % MAX_COLUMNS);
        if (last && column.pdtMs <= last.time) {
          if (column.epoch <= last.epoch) return;
          this.clearColumns();
        }
        const bins = Uint8Array.from(decoded, char => char.charCodeAt(0));
        const next = { time: column.pdtMs, epoch: column.epoch, bins };
        if (this.columns.length < MAX_COLUMNS) {
          this.columns.push(next);
        } else {
          this.columns[this.oldestColumn] = next;
          this.oldestColumn = (this.oldestColumn + 1) % MAX_COLUMNS;
        }
      } catch {
        // A malformed event must not interrupt audio playback.
      }
    });
  }

  private disconnect(): void {
    this.stream?.close();
    this.stream = null;
    this.clearColumns();
  }

  private clearColumns(): void {
    this.columns = [];
    this.oldestColumn = 0;
  }

  /** Release this session's subscription and prevent further probes. */
  close(): void {
    this.closed = true;
    this.disconnect();
  }
}
