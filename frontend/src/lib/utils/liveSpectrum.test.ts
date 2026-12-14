import { beforeEach, describe, expect, it, vi } from 'vitest';
import { LiveSpectrum, spectrumGainMap } from './liveSpectrum';

const streams = vi.hoisted(() => ({
  opened: [] as Array<{
    events: Map<string, (event: MessageEvent<string>) => void>;
    close: () => void;
  }>,
}));

vi.mock('./ReconnectingEventSource', () => ({
  ReconnectingEventSource: class {
    events = new Map<string, (event: MessageEvent<string>) => void>();
    close = vi.fn();
    constructor() {
      streams.opened.push(this);
    }
    addEventListener(name: string, handler: (event: MessageEvent<string>) => void) {
      this.events.set(name, handler);
    }
  },
}));

const start = 1_790_000_000_000;

function createSession(native = false) {
  const audio = document.createElement('audio');
  let nativeStart: Date | null = null;
  Object.defineProperties(audio, {
    paused: { value: false },
    readyState: { value: 4 },
    getStartDate: { value: () => nativeStart },
  });
  const browser = new Uint8Array(512);
  const context = { state: 'running' };
  const analyser = { context } as unknown as AnalyserNode;
  const spectrum = new LiveSpectrum('/api/v2/streams/hls/spectrum', audio, () =>
    native ? null : new Date(start + audio.currentTime * 1000)
  );
  const tick = (seconds: number) => {
    audio.currentTime = seconds;
    return spectrum.observe(analyser, browser);
  };
  return {
    browser,
    context,
    spectrum,
    tick,
    setNativeStart: (value: Date | null) => {
      nativeStart = value;
    },
  };
}

function emit(name: string, value: unknown) {
  streams.opened[0].events.get(name)?.(new MessageEvent(name, { data: JSON.stringify(value) }));
}

function sendMeta() {
  emit('spectrum-meta', { fftSize: 1024, sampleRate: 48000, columnIntervalMs: 50 });
}

function sendColumn(ms: number, level: number, epoch = 0) {
  emit('spectrum', {
    pdtMs: start + ms,
    epoch,
    bins: globalThis.btoa(String.fromCharCode(level).repeat(512)),
  });
}

describe('LiveSpectrum', () => {
  beforeEach(() => {
    streams.opened.length = 0;
  });

  it('never subscribes after the browser has produced bins', () => {
    const { browser, tick } = createSession();
    browser[0] = 4;
    expect(tick(0)).toBeNull();
    browser[0] = 0;
    expect(tick(5)).toBeNull();
    expect(streams.opened).toHaveLength(0);
  });

  it('probes running playback, waits for aligned energy, and does not stretch across gaps', () => {
    const { spectrum, tick } = createSession();
    expect(tick(0)).toBeNull();
    expect(tick(1)).toBeNull();
    expect(streams.opened).toHaveLength(1);
    sendMeta();
    sendColumn(1200, 0);
    sendColumn(4000, 120);
    expect(tick(1.2)).toBeNull();
    expect(tick(2)).toBeNull();
    expect(streams.opened).toHaveLength(1);
    expect(tick(4)).toEqual({ time: start + 4000, epoch: 0 });
    expect(spectrum.binsAt(start + 4024)?.[0]).toBe(120);
    expect(spectrum.binsAt(start + 4025)).toBeUndefined();
    expect(tick(4)).toEqual({ time: start + 4000, epoch: 0 });

    sendColumn(4500, 0, 1);
    expect(tick(4.5)).toEqual({ time: start + 4500, epoch: 1 });
    expect(spectrum.binsAt(start + 4500)?.[0]).toBe(0);
    spectrum.close();
    expect(streams.opened[0].close).toHaveBeenCalledOnce();
    expect(tick(9)).toBeNull();
  });

  it('ignores a suspended analyser and abandons a provisional stream if browser audio returns', () => {
    const { browser, context, tick } = createSession();
    context.state = 'suspended';
    tick(0);
    tick(5);
    expect(streams.opened).toHaveLength(0);
    context.state = 'running';
    tick(6);
    tick(7);
    expect(streams.opened).toHaveLength(1);
    sendMeta();
    emit('spectrum', { pdtMs: 'invalid', bins: 'AAAA', epoch: 0 });
    expect(tick(8)).toBeNull();
    browser[0] = 5;
    expect(tick(9)).toBeNull();
    expect(streams.opened[0].close).toHaveBeenCalledOnce();
  });

  it('switches back to a working browser analyser after fallback selected', () => {
    const { browser, tick } = createSession();
    tick(0);
    tick(1);
    sendMeta();
    sendColumn(1200, 120);
    expect(tick(1.2)).toEqual({ time: start + 1200, epoch: 0 });
    browser[0] = 5;
    expect(tick(1.25)).toBeNull();
    expect(streams.opened[0].close).toHaveBeenCalledOnce();
    browser[0] = 0;
    expect(tick(5)).toBeNull();
    expect(streams.opened).toHaveLength(1);
  });

  it('keeps aligned history for a delayed native playhead and a same-generation reconnect', () => {
    const { setNativeStart, spectrum, tick } = createSession(true);
    tick(0);
    setNativeStart(new Date(Number.NaN));
    tick(1);
    expect(streams.opened).toHaveLength(0);
    setNativeStart(new Date(start));
    tick(2);
    tick(3);
    sendMeta();
    for (let time = 4000; time <= 220000; time += 50) sendColumn(time, 120);
    sendMeta();
    sendColumn(220100, 90, 1);
    expect(spectrum.binsAt(start + 4000)).toBeUndefined();
    expect(tick(40)).toEqual({ time: start + 40000, epoch: 0 });
    expect(spectrum.binsAt(start + 40000)?.[0]).toBe(120);
    expect(spectrum.binsAt(start + 220050)).toBeUndefined();
    expect(tick(220.1)).toEqual({ time: start + 220100, epoch: 1 });
  });

  it('honors per-viewer visual gain and leaves silence at the floor', () => {
    const gain = spectrumGainMap(14);
    expect(gain[0]).toBe(0);
    expect(gain[100]).toBe(151);
    expect(gain[250]).toBe(255);
    expect(spectrumGainMap(-14)[100]).toBe(49);
  });
});
