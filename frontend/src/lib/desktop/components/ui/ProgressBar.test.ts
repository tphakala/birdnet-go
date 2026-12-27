import { describe, it, expect, vi } from 'vitest';
import { readFileSync } from 'node:fs';
import { dirname, join } from 'node:path';
import { fileURLToPath } from 'node:url';
import { stripComments } from '../../../../test/source-comments';
import { createComponentTestFactory, screen } from '../../../../test/render-helpers';
import ProgressBar from './ProgressBar.svelte';
import { safeGet } from '$lib/utils/security';

describe('ProgressBar', () => {
  const progressTest = createComponentTestFactory(ProgressBar);
  it('renders with default props', () => {
    const { container } = progressTest.render({
      value: 50,
    });

    const progressbar = screen.getByRole('progressbar');
    expect(progressbar).toBeInTheDocument();
    expect(progressbar).toHaveAttribute('aria-valuenow', '50');
    expect(progressbar).toHaveAttribute('aria-valuemin', '0');
    expect(progressbar).toHaveAttribute('aria-valuemax', '100');

    // Check the inner bar element has correct classes and style
    const bar = container.querySelector('.bg-\\[var\\(--color-primary\\)\\]');
    expect(bar).toBeInTheDocument();
    expect(bar).toHaveClass(
      'bg-[var(--color-primary)]',
      'h-full',
      'transition-all',
      'duration-300',
      'ease-out'
    );
    expect(bar).toHaveAttribute('style', 'width: 50%;');
    expect(bar).not.toHaveClass('bg-stripes');
    expect(bar).not.toHaveClass('animate-stripes');
  });

  it('renders with custom max value', () => {
    const { container } = progressTest.render({
      value: 25,
      max: 50,
    });

    const progressbar = screen.getByRole('progressbar');
    expect(progressbar).toHaveAttribute('aria-valuemax', '50');

    const bar = container.querySelector('.bg-\\[var\\(--color-primary\\)\\]');
    expect(bar).toBeInTheDocument();
    expect(bar).toHaveClass('bg-[var(--color-primary)]');
    expect(bar).toHaveAttribute('style', 'width: 50%;'); // 25/50 = 50%
  });

  it('renders with different sizes', () => {
    const sizes = ['xs', 'sm', 'md', 'lg'] as const;

    sizes.forEach(size => {
      const { container, unmount } = progressTest.render({
        value: 50,
        size,
      });

      const progressbar = container.querySelector('[role="progressbar"]');
      const sizeClasses = {
        xs: 'h-1',
        sm: 'h-2',
        md: 'h-4',
        lg: 'h-6',
      };
      const expectedClass = safeGet(sizeClasses, size, 'h-4');

      expect(progressbar).toHaveClass(expectedClass);
      unmount();
    });
  });

  it('renders with different variants', () => {
    const variants = [
      'primary',
      'secondary',
      'accent',
      'info',
      'success',
      'warning',
      'error',
    ] as const;

    variants.forEach(variant => {
      const { container, unmount } = progressTest.render({
        value: 50,
        variant,
      });

      const bar = container.querySelector(`.bg-\\[var\\(--color-${variant}\\)\\]`);
      expect(bar).toBeInTheDocument();
      expect(bar).toHaveClass(
        `bg-[var(--color-${variant})]`,
        'h-full',
        'transition-all',
        'duration-300',
        'ease-out'
      );
      expect(bar).toHaveAttribute('style', 'width: 50%;');
      unmount();
    });
  });

  it('shows label when showLabel is true', () => {
    progressTest.render({
      value: 75,
      showLabel: true,
    });

    expect(screen.getAllByText('75%')[0]).toBeInTheDocument();
  });

  it('uses custom label format', () => {
    const labelFormat = vi.fn((value: number, max: number) => `${value} of ${max}`);

    progressTest.render({
      value: 30,
      max: 100,
      showLabel: true,
      labelFormat,
    });

    expect(labelFormat).toHaveBeenCalledWith(30, 100);
    expect(screen.getAllByText('30 of 100')[0]).toBeInTheDocument();
  });

  it('applies color thresholds', async () => {
    const { container, rerender } = progressTest.render({
      value: 20,
      colorThresholds: [
        { value: 25, variant: 'warning' },
        { value: 50, variant: 'info' },
        { value: 75, variant: 'success' },
      ],
    });

    // Below first threshold - should use default variant
    let bar = container.querySelector('.bg-\\[var\\(--color-primary\\)\\]');
    expect(bar).toBeInTheDocument();
    expect(bar).toHaveClass('bg-[var(--color-primary)]');
    expect(bar).toHaveAttribute('style', 'width: 20%;');

    // Between 25-50 - should be warning
    await rerender({
      value: 30,
      colorThresholds: [
        { value: 25, variant: 'warning' },
        { value: 50, variant: 'info' },
        { value: 75, variant: 'success' },
      ],
    });
    bar = container.querySelector('.bg-\\[var\\(--color-warning\\)\\]');
    expect(bar).toBeInTheDocument();
    expect(bar).toHaveClass('bg-[var(--color-warning)]');
    expect(bar).toHaveAttribute('style', 'width: 30%;');
    expect(bar).not.toHaveClass('bg-[var(--color-primary)]');

    // Between 50-75 - should be info
    await rerender({
      value: 60,
      colorThresholds: [
        { value: 25, variant: 'warning' },
        { value: 50, variant: 'info' },
        { value: 75, variant: 'success' },
      ],
    });
    bar = container.querySelector('.bg-\\[var\\(--color-info\\)\\]');
    expect(bar).toBeInTheDocument();
    expect(bar).toHaveClass('bg-[var(--color-info)]');
    expect(bar).toHaveAttribute('style', 'width: 60%;');
    expect(bar).not.toHaveClass('bg-[var(--color-warning)]');

    // Above 75 - should be success
    await rerender({
      value: 80,
      colorThresholds: [
        { value: 25, variant: 'warning' },
        { value: 50, variant: 'info' },
        { value: 75, variant: 'success' },
      ],
    });
    bar = container.querySelector('.bg-\\[var\\(--color-success\\)\\]');
    expect(bar).toBeInTheDocument();
    expect(bar).toHaveClass('bg-[var(--color-success)]');
    expect(bar).toHaveAttribute('style', 'width: 80%;');
    expect(bar).not.toHaveClass('bg-[var(--color-info)]');
  });

  it('clamps value between 0 and max', () => {
    const { container } = progressTest.render({
      value: 150,
      max: 100,
    });

    const bar = container.querySelector('.bg-\\[var\\(--color-primary\\)\\]');
    expect(bar).toBeInTheDocument();
    expect(bar).toHaveClass('bg-[var(--color-primary)]');
    expect(bar).toHaveAttribute('style', 'width: 100%;');

    const { container: container2 } = progressTest.render({
      value: -20,
      max: 100,
    });

    const bar2 = container2.querySelector('.bg-\\[var\\(--color-primary\\)\\]');
    expect(bar2).toBeInTheDocument();
    expect(bar2).toHaveClass('bg-[var(--color-primary)]');
    expect(bar2).toHaveAttribute('style', 'width: 0%;');
  });

  it('applies striped styles', () => {
    const { container } = progressTest.render({
      value: 50,
      striped: true,
    });

    const bar = container.querySelector('.bg-\\[var\\(--color-primary\\)\\]');
    expect(bar).toBeInTheDocument();
    expect(bar).toHaveClass('bg-[var(--color-primary)]', 'bg-stripes');
    expect(bar).not.toHaveClass('animate-stripes');
    expect(bar).toHaveAttribute('style', 'width: 50%;');
  });

  it('applies animated stripes', () => {
    const { container } = progressTest.render({
      value: 50,
      striped: true,
      animated: true,
    });

    const bar = container.querySelector('.bg-\\[var\\(--color-primary\\)\\]');
    expect(bar).toBeInTheDocument();
    expect(bar).toHaveClass('bg-[var(--color-primary)]', 'bg-stripes', 'animate-stripes');
    expect(bar).toHaveAttribute('style', 'width: 50%;');
  });

  it('applies custom classes', () => {
    const { container } = progressTest.render({
      value: 50,
      className: 'custom-container',
      barClassName: 'custom-bar',
    });

    const progressbar = screen.getByRole('progressbar');
    expect(progressbar).toHaveClass('custom-container');

    const bar = container.querySelector('.bg-\\[var\\(--color-primary\\)\\]');
    expect(bar).toBeInTheDocument();
    expect(bar).toHaveClass('bg-[var(--color-primary)]', 'custom-bar');
    expect(bar).toHaveAttribute('style', 'width: 50%;');
  });

  it('spreads additional props', () => {
    progressTest.render({
      value: 50,
      id: 'test-progress',
      'data-testid': 'progress-bar',
    });

    const progressbar = screen.getByRole('progressbar');
    expect(progressbar).toHaveAttribute('id', 'test-progress');
    expect(progressbar).toHaveAttribute('data-testid', 'progress-bar');
  });

  it('sets aria-label when showLabel is true', () => {
    progressTest.render({
      value: 75,
      showLabel: true,
    });

    const progressbar = screen.getByRole('progressbar');
    expect(progressbar).toHaveAttribute('aria-label', '75%');
  });

  describe('label over the fill and the track', () => {
    /** The two copies of the label: the track copy and the fill copy. */
    function labelCopies(container: HTMLElement) {
      return {
        track: container.querySelector<HTMLElement>('[data-label-part="track"]'),
        fill: container.querySelector<HTMLElement>('[data-label-part="fill"]'),
      };
    }

    it.each(['primary', 'success', 'warning', 'error'] as const)(
      'draws a base-content copy on the track and a %s content copy on the fill',
      variant => {
        const { container } = progressTest.render({ value: 70, showLabel: true, variant });
        const { track, fill } = labelCopies(container);

        expect(track).toHaveTextContent('70%');
        expect(track).toHaveClass('text-[var(--color-base-content)]');
        expect(fill).toHaveTextContent('70%');
        expect(fill).toHaveClass(`text-[var(--color-${variant}-content)]`);
        expect(fill?.className).not.toContain('mix-blend');
      }
    );

    it('hides only the fill copy from assistive technology', () => {
      const { container } = progressTest.render({ value: 70, showLabel: true });
      const { track, fill } = labelCopies(container);

      expect(fill).toHaveAttribute('aria-hidden', 'true');
      expect(track).not.toHaveAttribute('aria-hidden');
    });

    it.each([
      [0, 'inset(0px 100% 0px 0px)', 'inset(0px 0px 0px 0%)'],
      [30, 'inset(0px 70% 0px 0px)', 'inset(0px 0px 0px 30%)'],
      [70, 'inset(0px 30% 0px 0px)', 'inset(0px 0px 0px 70%)'],
      [100, 'inset(0px 0% 0px 0px)', 'inset(0px 0px 0px 100%)'],
    ])('clips the two copies at the fill edge for value %i', (value, fillClip, trackClip) => {
      const { container } = progressTest.render({ value, showLabel: true });
      const { track, fill } = labelCopies(container);

      expect(fill?.style.clipPath).toBe(fillClip);
      expect(track?.style.clipPath).toBe(trackClip);
    });

    it('follows the threshold variant and the value range', () => {
      const { container } = progressTest.render({
        value: 45,
        max: 50,
        showLabel: true,
        colorThresholds: [{ value: 80, variant: 'warning' }],
      });
      const { track, fill } = labelCopies(container);

      expect(fill).toHaveClass('text-[var(--color-warning-content)]');
      expect(fill?.style.clipPath).toBe('inset(0px 10% 0px 0px)');
      expect(track?.style.clipPath).toBe('inset(0px 0px 0px 90%)');
    });

    it('renders no label copies when showLabel is false', () => {
      const { container } = progressTest.render({ value: 70 });

      expect(container.querySelector('[data-label-part]')).toBeNull();
    });
  });

  it.each(['primary', 'secondary', 'accent', 'info', 'success', 'warning', 'error'] as const)(
    'labels a mostly filled %s bar with the content color of its fill',
    variant => {
      const { container } = progressTest.render({ value: 70, showLabel: true, variant });

      const bar = container.querySelector(`.bg-\\[var\\(--color-${variant}\\)\\]`);
      expect(bar).toBeInTheDocument();
      const label = container.querySelector(`.text-\\[var\\(--color-${variant}-content\\)\\]`);
      expect(label).toBeInTheDocument();
      expect(label?.className).not.toContain('mix-blend');
    }
  );

  it('labels a mostly filled bar with the content color of the threshold variant', () => {
    const { container } = progressTest.render({
      value: 90,
      showLabel: true,
      colorThresholds: [{ value: 80, variant: 'warning' }],
    });

    expect(
      container.querySelector('.text-\\[var\\(--color-warning-content\\)\\]')
    ).toBeInTheDocument();
  });

  describe('label chip on a striped fill', () => {
    const chipOf = (container: HTMLElement) =>
      container.querySelector<HTMLElement>('[data-label-part="fill"] [data-label-chip]');

    it.each([
      ['a striped default bar', { striped: true }, 'bg-[var(--color-primary)]'],
      [
        'a striped bar past a warning threshold',
        { striped: true, colorThresholds: [{ value: 80, variant: 'warning' as const }] },
        'bg-[var(--color-warning)]',
      ],
    ])('puts the fill colour on the chip of %s', (_name, props, expected) => {
      const { container } = progressTest.render({ value: 90, showLabel: true, ...props });

      expect(chipOf(container)).toHaveTextContent('90%');
      expect(chipOf(container)).toHaveClass(expected);
    });

    it('gives both label copies the same box so they stay aligned at the fill edge', () => {
      const { container } = progressTest.render({ value: 50, showLabel: true, striped: true });
      const track = container.querySelector('[data-label-part="track"] span');

      for (const copy of [track, chipOf(container)]) {
        expect(copy).toHaveClass('flex', 'items-center', 'self-stretch', 'px-1');
      }
    });

    it('leaves the chip of an unstriped bar without a background', () => {
      const { container } = progressTest.render({ value: 90, showLabel: true });

      expect(chipOf(container)).toHaveTextContent('90%');
      expect(chipOf(container)?.className).not.toContain('bg-');
    });
  });

  it('starts the stripe animation only under no-preference for reduced motion', () => {
    const source = stripComments(
      readFileSync(join(dirname(fileURLToPath(import.meta.url)), 'ProgressBar.svelte'), 'utf8')
    );
    const start = source.indexOf('.animate-stripes {');
    const body = source.slice(start, source.indexOf('\n  }\n', start));
    const guard = '@media (prefers-reduced-motion: no-preference)';

    expect(start).toBeGreaterThan(-1);
    expect(body).toContain(guard);
    expect(body.slice(0, body.indexOf(guard))).not.toContain('animation');
  });
});
