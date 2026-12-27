import { describe, it, expect, vi, afterEach } from 'vitest';
import type { ComponentProps } from 'svelte';
import userEvent from '@testing-library/user-event';
import { fireEvent } from '@testing-library/svelte';
import { createComponentTestFactory, screen } from '../../../../test/render-helpers';
import { expectNoA11yViolations } from '$lib/utils/axe-utils';
import AudioToolbar from './AudioToolbar.svelte';
import toolbarSource from './AudioToolbar.svelte?raw';
import { DENOISE_OPTIONS } from '$lib/utils/denoisePresets';
import { describeBinding, KEYS } from '$lib/utils/keyboard';
import { SEEK_PAGE_STEP_SECONDS, SEEK_STEP_SECONDS } from '$lib/utils/seek';
import { DENOISE_BUTTON_NAME, EXPORT_BUTTON_NAME } from '../../../../test/audioPlayerQueries';
import { AUDIO_TOOLBAR_CLIP_SECONDS, audioToolbarProps } from '../../../../test/audioToolbarProps';

// The component's source without comments, for the tests that pin a CSS declaration
const toolbarCss = toolbarSource.replace(/\/\*[\s\S]*?\*\//g, '');

describe('AudioToolbar export menu', () => {
  const toolbarTest = createComponentTestFactory(AudioToolbar);

  function renderToolbar(
    onExport = vi.fn(),
    playback = { isPlaying: false, isLoading: false },
    onDenoiseChange = vi.fn()
  ) {
    toolbarTest.render({
      props: audioToolbarProps({
        ...playback,
        duration: 10,
        selectionStart: 1,
        selectionEnd: 3,
        hasSelection: true,
        onDenoiseChange,
        onExport,
      }),
    });
  }

  it('labels the play button as loading, not Pause, while a playing clip reloads', () => {
    renderToolbar(vi.fn(), { isPlaying: true, isLoading: true });

    expect(screen.getByRole('button', { name: 'media.audio.loading' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'media.audio.pause' })).not.toBeInTheDocument();
  });

  it('offers exactly the original and the five backend formats, without ALAC', async () => {
    const user = userEvent.setup();
    renderToolbar();

    await user.click(screen.getByRole('button', { name: EXPORT_BUTTON_NAME }));

    const menu = document.querySelector('.export-menu');
    expect(menu).not.toBeNull();
    const labels = Array.from(menu?.querySelectorAll('.export-option') ?? []).map(option =>
      option.textContent.trim()
    );
    expect(labels).toEqual([
      'components.audioPlayer.processing.exportOriginal',
      'WAV',
      'FLAC',
      'MP3',
      'AAC',
      'Opus',
    ]);
    expect(screen.queryByText('ALAC')).not.toBeInTheDocument();
  });

  it('reports the chosen format to the export callback', async () => {
    const user = userEvent.setup();
    const onExport = vi.fn();
    renderToolbar(onExport);

    await user.click(screen.getByRole('button', { name: EXPORT_BUTTON_NAME }));
    await user.click(screen.getByRole('button', { name: 'Opus' }));

    expect(onExport).toHaveBeenCalledWith('opus');
  });

  it('lists the denoise presets from off to heavy, with light-medium between light and medium', async () => {
    const user = userEvent.setup();
    renderToolbar();

    await user.click(screen.getByRole('button', { name: DENOISE_BUTTON_NAME }));

    const menu = document.querySelector('.denoise-menu');
    expect(menu).not.toBeNull();
    const labels = Array.from(menu?.querySelectorAll('.denoise-option') ?? []).map(option =>
      option.textContent.trim()
    );
    expect(labels).toEqual([
      'components.audioPlayer.processing.denoiseOff',
      'components.audioPlayer.processing.denoiseLight',
      'components.audioPlayer.processing.denoiseLightMedium',
      'components.audioPlayer.processing.denoiseMedium',
      'components.audioPlayer.processing.denoiseHeavy',
    ]);
  });

  it('reports the backend preset id when light-medium is chosen', async () => {
    const user = userEvent.setup();
    const onDenoiseChange = vi.fn();
    renderToolbar(vi.fn(), { isPlaying: false, isLoading: false }, onDenoiseChange);

    await user.click(screen.getByRole('button', { name: DENOISE_BUTTON_NAME }));
    await user.click(
      screen.getByRole('button', { name: 'components.audioPlayer.processing.denoiseLightMedium' })
    );

    expect(onDenoiseChange).toHaveBeenCalledWith('light-medium');
  });
});

describe('AudioToolbar Accessibility', () => {
  const toolbarTest = createComponentTestFactory(AudioToolbar);

  const CLIP_DURATION_SECONDS = AUDIO_TOOLBAR_CLIP_SECONDS;
  const CLIP_POSITION_SECONDS = 10;
  // How far past the end of the clip a stale position can be
  const CLIP_OVERSHOOT_SECONDS = 11;
  const BAR_LEFT_PX = 100;
  const BAR_WIDTH_PX = 200;

  function renderToolbar(overrides: Partial<ComponentProps<typeof AudioToolbar>> = {}) {
    const props = audioToolbarProps({ currentTime: CLIP_POSITION_SECONDS, ...overrides });
    const result = toolbarTest.render({ props });
    return { onSeek: props.onSeek, ...result };
  }

  function seekSlider(): HTMLElement {
    // The gain range input is a slider too, so find the seek bar by its class.
    const bar = document.querySelector<HTMLElement>('.progress-bar');
    if (!bar) throw new Error('seek bar not rendered');
    return bar;
  }

  it.each([
    ['ArrowRight', CLIP_POSITION_SECONDS, CLIP_POSITION_SECONDS + SEEK_STEP_SECONDS],
    ['ArrowUp', CLIP_POSITION_SECONDS, CLIP_POSITION_SECONDS + SEEK_STEP_SECONDS],
    ['ArrowLeft', CLIP_POSITION_SECONDS, CLIP_POSITION_SECONDS - SEEK_STEP_SECONDS],
    ['ArrowDown', CLIP_POSITION_SECONDS, CLIP_POSITION_SECONDS - SEEK_STEP_SECONDS],
    ['PageUp', CLIP_POSITION_SECONDS, CLIP_POSITION_SECONDS + SEEK_PAGE_STEP_SECONDS],
    ['PageDown', CLIP_POSITION_SECONDS, CLIP_POSITION_SECONDS - SEEK_PAGE_STEP_SECONDS],
    ['Home', CLIP_POSITION_SECONDS, 0],
    ['End', CLIP_POSITION_SECONDS, CLIP_DURATION_SECONDS],
    // Within one step of the clip edges, the target stops at the edge
    ['ArrowLeft', SEEK_STEP_SECONDS / 2, 0],
    ['PageUp', CLIP_DURATION_SECONDS - SEEK_STEP_SECONDS, CLIP_DURATION_SECONDS],
  ])(
    'moves the seek slider on %s from %s s to %s s and keeps the page from scrolling',
    async (key, currentTime, expected) => {
      const { onSeek } = renderToolbar({ currentTime });

      const notPrevented = await fireEvent.keyDown(seekSlider(), { key });

      expect(onSeek).toHaveBeenCalledTimes(1);
      expect(onSeek).toHaveBeenCalledWith(expected);
      expect(notPrevented).toBe(false);
    }
  );

  it('does not seek on Enter, and on Space it does not seek or scroll the page', async () => {
    const { onSeek } = renderToolbar();

    const enterNotPrevented = await fireEvent.keyDown(seekSlider(), { key: 'Enter' });
    const spaceNotPrevented = await fireEvent.keyDown(seekSlider(), { key: ' ' });

    expect(onSeek).not.toHaveBeenCalled();
    expect(enterNotPrevented).toBe(true);
    expect(spaceNotPrevented).toBe(false);
  });

  it.each(['altKey', 'ctrlKey', 'metaKey'])(
    'leaves arrow keys held with %s to the browser',
    async modifier => {
      const { onSeek } = renderToolbar();

      const notPrevented = await fireEvent.keyDown(seekSlider(), {
        key: 'ArrowLeft',
        [modifier]: true,
      });

      expect(onSeek).not.toHaveBeenCalled();
      expect(notPrevented).toBe(true);
    }
  );

  it('steps from the end of the clip when the position is past the duration', async () => {
    const { onSeek } = renderToolbar({
      currentTime: CLIP_DURATION_SECONDS + CLIP_OVERSHOOT_SECONDS,
    });

    expect(seekSlider()).toHaveAttribute('aria-valuenow', String(CLIP_DURATION_SECONDS));
    expect(seekSlider()).toHaveAttribute('aria-valuetext', '0:29 of 0:29');
    await fireEvent.keyDown(seekSlider(), { key: 'ArrowLeft' });

    expect(onSeek).toHaveBeenCalledWith(CLIP_DURATION_SECONDS - SEEK_STEP_SECONDS);
  });

  it.each([0, Number.NaN, Number.POSITIVE_INFINITY])(
    'does not seek and reports an empty range while the duration is %s',
    async duration => {
      const { onSeek } = renderToolbar({ duration, currentTime: 0 });
      vi.spyOn(seekSlider(), 'getBoundingClientRect').mockReturnValue(
        new DOMRect(BAR_LEFT_PX, 0, BAR_WIDTH_PX, 0)
      );

      const notPrevented = await fireEvent.keyDown(seekSlider(), { key: 'ArrowRight' });
      await fireEvent.click(seekSlider(), { clientX: BAR_LEFT_PX + BAR_WIDTH_PX / 2 });

      expect(onSeek).not.toHaveBeenCalled();
      expect(notPrevented).toBe(true);
      expect(seekSlider()).toHaveAttribute('aria-valuemax', '0');
      expect(seekSlider()).toHaveAttribute('aria-disabled', 'true');
      expect(seekSlider()).not.toHaveAttribute('aria-valuetext');
    }
  );

  it.each([0, Number.NaN, Number.POSITIVE_INFINITY])(
    'keeps Space from scrolling the page while the duration is %s',
    async duration => {
      const { onSeek } = renderToolbar({ duration, currentTime: 0 });

      const notPrevented = await fireEvent.keyDown(seekSlider(), { key: ' ' });

      expect(onSeek).not.toHaveBeenCalled();
      expect(notPrevented).toBe(false);
    }
  );

  it.each([
    [
      'a known clip',
      { currentTime: CLIP_POSITION_SECONDS, duration: CLIP_DURATION_SECONDS },
      '0:10 / 0:29',
    ],
    ['an unknown duration', { currentTime: 3, duration: Number.NaN }, '0:03 / 0:00'],
    ['an infinite duration', { currentTime: 3, duration: Number.POSITIVE_INFINITY }, '0:03 / 0:00'],
    ['a clip over an hour', { currentTime: 3725, duration: 4500 }, '1:02:05 / 1:15:00'],
  ])('shows the elapsed and total time for %s', (_name, props, expected) => {
    renderToolbar(props);

    expect(document.querySelector('.playback-time')).toHaveTextContent(expected);
  });

  it('lets the seek slider take keyboard focus', () => {
    renderToolbar();

    seekSlider().focus();

    expect(seekSlider()).toHaveFocus();
  });

  it('is not marked disabled while the duration is known', () => {
    renderToolbar();

    expect(seekSlider()).not.toHaveAttribute('aria-disabled');
  });

  it('seeks to the clicked fraction of the bar', async () => {
    const { onSeek } = renderToolbar();
    vi.spyOn(seekSlider(), 'getBoundingClientRect').mockReturnValue(
      new DOMRect(BAR_LEFT_PX, 0, BAR_WIDTH_PX, 0)
    );

    await fireEvent.click(seekSlider(), { clientX: BAR_LEFT_PX + BAR_WIDTH_PX / 4 });

    expect(onSeek).toHaveBeenCalledWith(CLIP_DURATION_SECONDS * 0.25);
  });

  it.each([
    ['left of the bar', BAR_LEFT_PX - 40, 0],
    ['right of the bar', BAR_LEFT_PX + BAR_WIDTH_PX + 40, CLIP_DURATION_SECONDS],
  ])('seeks to the clip edge when the click lands %s', async (_name, clientX, expected) => {
    const { onSeek } = renderToolbar();
    vi.spyOn(seekSlider(), 'getBoundingClientRect').mockReturnValue(
      new DOMRect(BAR_LEFT_PX, 0, BAR_WIDTH_PX, 0)
    );

    await fireEvent.click(seekSlider(), { clientX });

    expect(onSeek).toHaveBeenCalledWith(expected);
  });

  it('does not seek when the bar has no width', async () => {
    const { onSeek } = renderToolbar();
    vi.spyOn(seekSlider(), 'getBoundingClientRect').mockReturnValue(
      new DOMRect(BAR_LEFT_PX, 0, 0, 0)
    );

    await fireEvent.click(seekSlider(), { clientX: BAR_LEFT_PX });

    expect(onSeek).not.toHaveBeenCalled();
  });

  it('names the seek slider statically and exposes the position as value text', async () => {
    const { rerender } = renderToolbar({ currentTime: 6.4, duration: 29.2 });

    const slider = screen.getByRole('slider', { name: 'media.audio.seek' });
    expect(slider).toHaveAttribute('aria-valuemin', '0');
    expect(slider).toHaveAttribute('aria-valuetext', '0:06 of 0:29');
    expect(slider).toHaveAttribute('aria-valuenow', '6.4');
    expect(slider).toHaveAttribute('aria-valuemax', '29.2');

    await rerender({ currentTime: 12 });

    const moved = screen.getByRole('slider', { name: 'media.audio.seek' });
    expect(moved).toHaveAttribute('aria-valuetext', '0:12 of 0:29');
    expect(moved).toHaveAttribute('aria-valuenow', '12');
  });

  it('reports the loop and normalize state with aria-pressed', async () => {
    const { rerender } = renderToolbar();
    const loop = () => screen.getByRole('button', { name: 'media.audio.loop' });
    const normalize = () =>
      screen.getByRole('button', { name: 'components.audioPlayer.processing.normalize' });

    expect(loop()).toHaveAttribute('aria-pressed', 'false');
    expect(normalize()).toHaveAttribute('aria-pressed', 'false');

    await rerender({ loop: true, normalize: true });

    expect(loop()).toHaveAttribute('aria-pressed', 'true');
    expect(normalize()).toHaveAttribute('aria-pressed', 'true');
  });

  it('keeps the loop and normalize toggles from submitting a surrounding form', () => {
    renderToolbar();

    for (const name of ['media.audio.loop', 'components.audioPlayer.processing.normalize']) {
      expect(screen.getByRole('button', { name })).toHaveAttribute('type', 'button');
    }
  });

  // jsdom applies no :hover from pointer events, so the real colours are checked in the
  // browser-mode test audio-toolbar-active-hover.browser.test.ts, which CI does not run. This
  // pins the active hover rule that test relies on, so a revert cannot pass every automated check.
  it('gives active buttons their own hover background instead of the grey one', () => {
    expect(toolbarCss).toMatch(
      /\.toolbar-btn\.active:hover:not\(:disabled\)\s*\{[^}]*background:\s*var\(--color-primary-hover\)/
    );
  });

  it.each(DENOISE_OPTIONS.map(option => [option.id, option.labelKey] as const))(
    'names the Denoise button with the state it shows when denoise is %j',
    (id, labelKey) => {
      renderToolbar({ denoise: id });

      const button = screen.getByRole('button', { name: DENOISE_BUTTON_NAME });
      expect(button).toHaveAccessibleName(`components.audioPlayer.processing.denoise ${labelKey}`);
      expect(button).toHaveTextContent(labelKey);
      // The control word is visually hidden; without sr-only it would render beside the state
      expect(button.querySelector('.sr-only')).toHaveTextContent(
        'components.audioPlayer.processing.denoise'
      );
    }
  );

  it('announces an export error through role=alert alone, without an extra aria-live', async () => {
    renderToolbar({ extractionError: 'Export failed', hasSelection: true });

    const alert = screen.getByRole('alert');

    expect(alert).toHaveTextContent('Export failed');
    expect(alert).not.toHaveAttribute('aria-live');
  });

  it('has no axe violations in the playback controls', async () => {
    const { container } = renderToolbar({ loop: true });
    const group = container.querySelector('.playback-controls');
    expect(group).not.toBeNull();

    await expectNoA11yViolations(group ?? container);
  });
});

describe('AudioToolbar layout', () => {
  // jsdom computes no layout, so the real wrapping is checked in the browser-mode test
  // audio-toolbar-wrap.browser.test.ts, which CI does not run. This pins the declaration
  // whose removal lets the controls run past a narrow bar again.
  it('lets the bar wrap instead of overflowing', () => {
    expect(toolbarCss).toMatch(/\.audio-toolbar\s*\{[^}]*flex-wrap:\s*wrap/);
  });

  // The real sizes are checked in audio-toolbar-wrap.browser.test.ts with touch emulated
  it('sets the hit-area target to 32 px, and 44 px under a coarse pointer', () => {
    expect(toolbarCss).toMatch(/\.audio-toolbar\s*\{[^}]*--audio-toolbar-target:\s*32px/);
    expect(toolbarCss).toMatch(
      /@media\s*\(pointer:\s*coarse\)\s*\{\s*\.audio-toolbar\s*\{[^}]*--audio-toolbar-target:\s*44px/
    );
  });
});

type Menu = 'export' | 'denoise';

describe('AudioToolbar menus', () => {
  const toolbarTest = createComponentTestFactory(AudioToolbar);
  // Measured menu size the layout stubs report
  const MENU_WIDTH_PX = 150;
  const MENU_HEIGHT_PX = 266;
  // A 44 px tall trigger (the touch size), and the wrapper that holds it with the same box
  const TRIGGER_HEIGHT_PX = 44;

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    document.querySelectorAll('[data-testid="after-toolbar"]').forEach(el => el.remove());
  });

  function renderToolbar(overrides: Partial<ComponentProps<typeof AudioToolbar>> = {}) {
    return toolbarTest.render({
      props: audioToolbarProps({
        selectionStart: 1,
        selectionEnd: 3,
        hasSelection: true,
        ...overrides,
      }),
    });
  }

  function trigger(menu: Menu): HTMLElement {
    return screen.getByRole('button', {
      name: menu === 'export' ? EXPORT_BUTTON_NAME : DENOISE_BUTTON_NAME,
    });
  }

  function wrapper(menu: Menu): HTMLElement {
    const el = trigger(menu).closest<HTMLElement>(`.${menu}-dropdown`);
    if (!el) throw new Error(`${menu} dropdown wrapper not rendered`);
    return el;
  }

  function openedMenu(menu: Menu): HTMLElement {
    const el = document.querySelector<HTMLElement>(`.${menu}-menu`);
    if (!el) throw new Error(`${menu} menu not rendered`);
    return el;
  }

  // Places the trigger at the given viewport box, since jsdom lays nothing out. The
  // wrapper has the same box, or extends below it by wrapperExtra px (an export error).
  function placeTrigger(menu: Menu, left: number, right: number, top: number, wrapperExtra = 0) {
    const width = right - left;
    vi.spyOn(trigger(menu), 'getBoundingClientRect').mockReturnValue(
      new DOMRect(left, top, width, TRIGGER_HEIGHT_PX)
    );
    vi.spyOn(wrapper(menu), 'getBoundingClientRect').mockReturnValue(
      new DOMRect(left, top, width, TRIGGER_HEIGHT_PX + wrapperExtra)
    );
  }

  function stubMenuSize() {
    vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockReturnValue(MENU_WIDTH_PX);
    vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockReturnValue(MENU_HEIGHT_PX);
  }

  /** Left edge of the open menu in viewport coordinates. */
  function menuLeft(menu: Menu): number {
    return wrapper(menu).getBoundingClientRect().left + parseFloat(openedMenu(menu).style.left);
  }

  function menuSide(menu: Menu): 'above' | 'below' {
    const style = openedMenu(menu).style;
    if (style.bottom === '100%' && style.top === 'auto') return 'above';
    if (style.top === '100%' && style.bottom === 'auto') return 'below';
    throw new Error(`unexpected menu side: top ${style.top}, bottom ${style.bottom}`);
  }

  it.each(['export', 'denoise'] as const)(
    'moves focus from the %s button into its menu with Tab',
    async menu => {
      const user = userEvent.setup();
      renderToolbar();
      // Without a focusable element after the bar, a menu moved to the end of
      // the body would still be next in Tab order and the test would pass.
      const sentinel = document.createElement('button');
      sentinel.dataset.testid = 'after-toolbar';
      document.body.appendChild(sentinel);

      await user.click(trigger(menu));
      await user.tab();

      const firstOption = openedMenu(menu).querySelector('button');
      expect(firstOption).toHaveFocus();
      expect(sentinel).not.toHaveFocus();
    }
  );

  it.each([
    ['export', 'end aligned', { left: 400, right: 500, top: 400 }, 350, 'above'],
    ['denoise', 'start aligned', { left: 400, right: 500, top: 400 }, 400, 'above'],
    ['export', 'clamped at the right edge', { left: 980, right: 1100, top: 400 }, 866, 'above'],
    ['export', 'below, with no room above', { left: 400, right: 500, top: 100 }, 350, 'below'],
  ] as const)(
    'places the %s menu against its trigger, inside the viewport (%s)',
    async (menu, _case, box, expectedLeft, expectedSide) => {
      const user = userEvent.setup();
      renderToolbar();
      placeTrigger(menu, box.left, box.right, box.top);
      stubMenuSize();

      await user.click(trigger(menu));

      expect(menuLeft(menu)).toBe(expectedLeft);
      expect(menuSide(menu)).toBe(expectedSide);
    }
  );

  it.each([
    // The viewport alone has 92 px above and would open below; the box ends 56 px under the trigger
    ['above', 100, { top: 0, bottom: 200 }, '88px'],
    // The viewport alone has 392 px above and would open above; the box starts 100 px over the trigger
    ['below', 400, { top: 300, bottom: 768 }, '312px'],
  ] as const)(
    'keeps the export menu inside a clipping scroll box (opens %s)',
    async (expectedSide, triggerTop, box, expectedMaxHeight) => {
      const user = userEvent.setup();
      const { container } = renderToolbar();
      // The Search results table scrolls sideways, which makes it clip vertically too.
      // The test setup mocks getComputedStyle, so the container's overflow goes through it.
      const computedStyle = window.getComputedStyle;
      vi.stubGlobal('getComputedStyle', (el: Element) =>
        Object.assign(computedStyle(el), el === container ? { overflowY: 'auto' } : {})
      );
      vi.spyOn(container, 'getBoundingClientRect').mockReturnValue(
        new DOMRect(0, box.top, 1024, box.bottom - box.top)
      );
      vi.spyOn(container, 'clientHeight', 'get').mockReturnValue(box.bottom - box.top);
      placeTrigger('export', 400, 500, triggerTop);
      stubMenuSize();

      await user.click(trigger('export'));

      expect(menuSide('export')).toBe(expectedSide);
      expect(openedMenu('export').style.maxHeight).toBe(expectedMaxHeight);
    }
  );

  it.each([
    // End aligned, the menu would start at 250, left of the box at 300
    ['export', { left: 310, right: 400 }, 308],
    // Start aligned, the menu would end at 750, right of the box at 700
    ['denoise', { left: 600, right: 690 }, 542],
  ] as const)(
    'keeps the %s menu inside a sideways scrolling box',
    async (menu, box, expectedLeft) => {
      const user = userEvent.setup();
      const { container } = renderToolbar();
      // The Search results table scrolls sideways and is narrower than the window
      const computedStyle = window.getComputedStyle;
      vi.stubGlobal('getComputedStyle', (el: Element) =>
        Object.assign(computedStyle(el), el === container ? { overflowX: 'auto' } : {})
      );
      vi.spyOn(container, 'getBoundingClientRect').mockReturnValue(new DOMRect(300, 0, 400, 768));
      vi.spyOn(container, 'clientWidth', 'get').mockReturnValue(400);
      vi.spyOn(container, 'clientHeight', 'get').mockReturnValue(768);
      placeTrigger(menu, box.left, box.right, 400);
      stubMenuSize();

      await user.click(trigger(menu));

      expect(menuLeft(menu)).toBe(expectedLeft);
    }
  );

  it('ignores clipping boxes outside a fixed ancestor', async () => {
    const user = userEvent.setup();
    const { container } = renderToolbar();
    const toolbar = container.querySelector('.audio-toolbar');
    // The container clips from 0 to 200 px, but it sits outside the fixed toolbar
    const computedStyle = window.getComputedStyle;
    vi.stubGlobal('getComputedStyle', (el: Element) =>
      Object.assign(
        computedStyle(el),
        el === container ? { overflowY: 'auto' } : {},
        el === toolbar ? { position: 'fixed' } : {}
      )
    );
    vi.spyOn(container, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 1024, 200));
    vi.spyOn(container, 'clientHeight', 'get').mockReturnValue(200);
    placeTrigger('export', 400, 500, 100);
    stubMenuSize();

    await user.click(trigger('export'));

    // The viewport alone: 92 px above, 616 px below; the clip box would give above and 88px
    expect(menuSide('export')).toBe('below');
    expect(openedMenu('export').style.maxHeight).toBe('612px');
  });

  it('keeps the menu scroll position when it is placed again', async () => {
    const user = userEvent.setup();
    renderToolbar();
    placeTrigger('export', 400, 500, 400);
    stubMenuSize();
    await user.click(trigger('export'));
    // Placing clears the height cap, which resets the scroll position in a browser
    vi.spyOn(openedMenu('export'), 'scrollTop', 'get').mockReturnValue(20);
    const written = vi.spyOn(openedMenu('export'), 'scrollTop', 'set');

    window.dispatchEvent(new Event('resize'));

    expect(written).toHaveBeenCalledWith(20);
  });

  it('measures the room below from the wrapper, under an export error', async () => {
    const user = userEvent.setup();
    renderToolbar({ extractionError: 'Export failed' });
    // The error text makes the wrapper 40 px taller than the trigger
    placeTrigger('export', 400, 500, 100, 40);
    stubMenuSize();

    await user.click(trigger('export'));

    // 768 - 184 - 8 px margin leaves 576 px below the wrapper; minus the 4 px gap
    expect(menuSide('export')).toBe('below');
    expect(openedMenu('export').style.maxHeight).toBe('572px');
  });

  it('caps the menu height to the room below it in a short viewport', async () => {
    const user = userEvent.setup();
    vi.stubGlobal('innerHeight', 480);
    renderToolbar();
    placeTrigger('export', 400, 500, 200);
    stubMenuSize();

    await user.click(trigger('export'));

    // 480 - 244 - 8 px margin leaves 228 px below; minus the 4 px gap
    expect(menuSide('export')).toBe('below');
    expect(openedMenu('export').style.maxHeight).toBe('224px');
  });

  it('clamps a capped export menu by its width including the scrollbar', async () => {
    const user = userEvent.setup();
    const scrollbarPx = 15;
    vi.stubGlobal('innerHeight', 480);
    renderToolbar();
    placeTrigger('export', 980, 1100, 200);
    // With classic scrollbars a capped max-content menu grows by the scrollbar width
    vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockImplementation(function (
      this: HTMLElement
    ) {
      const cap = parseFloat(this.style.maxHeight);
      return cap < MENU_HEIGHT_PX ? MENU_WIDTH_PX + scrollbarPx : MENU_WIDTH_PX;
    });
    vi.spyOn(HTMLElement.prototype, 'offsetHeight', 'get').mockReturnValue(MENU_HEIGHT_PX);

    await user.click(trigger('export'));

    // 1024 viewport - 8 px margin - (150 + 15) px menu
    expect(menuLeft('export')).toBe(851);
  });

  it.each([
    ['resize', () => window.dispatchEvent(new Event('resize'))],
    // Scroll events do not bubble, so this only arrives through a captured listener
    ['scroll', () => document.body.dispatchEvent(new Event('scroll'))],
  ])('re-clamps an open menu on %s', async (_event, dispatch) => {
    const user = userEvent.setup();
    renderToolbar();
    placeTrigger('export', 400, 500, 400);
    stubMenuSize();
    await user.click(trigger('export'));
    expect(menuLeft('export')).toBe(350);

    // Moved into the clamp zone: a stale placement would put the left edge at 930
    vi.restoreAllMocks();
    placeTrigger('export', 980, 1100, 400);
    stubMenuSize();
    dispatch();

    expect(menuLeft('export')).toBe(866);
  });

  it('leaves an open menu in place while its own options scroll', async () => {
    const user = userEvent.setup();
    renderToolbar();
    placeTrigger('export', 400, 500, 400);
    stubMenuSize();
    await user.click(trigger('export'));
    const placed = openedMenu('export').style.left;

    // A wider menu would be placed further left, if it were placed again
    vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockReturnValue(MENU_WIDTH_PX * 2);
    openedMenu('export').dispatchEvent(new Event('scroll'));

    expect(openedMenu('export').style.left).toBe(placed);
  });
});

describe('AudioToolbar play shortcut hint', () => {
  const toolbarTest = createComponentTestFactory(AudioToolbar);
  const PLAY_NAME = 'media.audio.play';

  it('sets aria-keyshortcuts and a key hint title on the play button only when given a hint', () => {
    const hint = describeBinding({ key: 'p' }, false, { key: KEYS.space });
    const view = toolbarTest.render({ props: audioToolbarProps({ playShortcut: hint }) });

    const hinted = screen.getByRole('button', { name: PLAY_NAME });
    expect(hinted).toHaveAttribute('aria-keyshortcuts', 'P Space');
    expect(hinted).toHaveAttribute('title', `${PLAY_NAME} (P)`);
    view.unmount();

    toolbarTest.render({ props: audioToolbarProps() });
    const plain = screen.getByRole('button', { name: PLAY_NAME });
    expect(plain).not.toHaveAttribute('aria-keyshortcuts');
    expect(plain).not.toHaveAttribute('title');
  });
});

describe('AudioToolbar playback defaults button', () => {
  const toolbarTest = createComponentTestFactory(AudioToolbar);
  const DEFAULTS_NAME = 'components.audioPlayer.defaults.open';

  it('is not shown without a handler', () => {
    toolbarTest.render({ props: audioToolbarProps() });

    expect(screen.queryByRole('button', { name: DEFAULTS_NAME })).toBeNull();
  });

  it('is the last tabbable control of the bar and opens the dialog', async () => {
    const onOpenDefaults = vi.fn();
    const { container } = toolbarTest.render({ props: audioToolbarProps({ onOpenDefaults }) });

    const button = screen.getByRole('button', { name: DEFAULTS_NAME });
    const tabbable = Array.from(
      container.querySelectorAll<HTMLElement>('button:not([disabled]), input, [tabindex="0"]')
    );
    expect(tabbable.at(-1)).toBe(button);
    expect(button).toHaveAttribute('aria-haspopup', 'dialog');

    await fireEvent.click(button);
    expect(onOpenDefaults).toHaveBeenCalledTimes(1);
  });
});
