import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, waitFor } from '@testing-library/svelte';
import { createComponentTestFactory } from '../../../test/render-helpers';
import Drive from './Drive.svelte';
const { get, put } = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn() }));
vi.mock('$lib/utils/api', () => ({ api: { get, put } }));
const panel = createComponentTestFactory(Drive);
const snapshot = {
  AutoRetrySec: 15,
  CudaRetrySec: 3,
  TimeoutMS: 180,
  Mode: 'auto',
  Device: 'CPU',
  Last: Date.now(),
  Rate: 2,
  LatencyMS: 3,
};
afterEach(() => {
  cleanup();
  get.mockReset();
  put.mockReset();
});
describe('GPU Drive', () => {
  it('shows the last device independently from the saved mode', async () => {
    get.mockResolvedValue(snapshot);
    put.mockResolvedValue({ ...snapshot, Mode: 'cuda' });
    const view = panel.render({});
    const button = await view.findByRole('button', { name: 'CUDA' });
    await fireEvent.click(button);
    await waitFor(() => expect(button.getAttribute('aria-pressed')).toBe('true'));
    expect(put).toHaveBeenCalledWith('/api/v2/system/gpu-drive', { mode: 'cuda' });
    expect(view.container.querySelector('.numbers b')?.textContent).toBe('CPU');
  });
  it('switches to CPU and restores the previous GPU mode on this visit', async () => {
    get.mockResolvedValue({ ...snapshot, Mode: 'cuda' });
    put
      .mockResolvedValueOnce({ ...snapshot, Mode: 'cpu' })
      .mockResolvedValueOnce({ ...snapshot, Mode: 'cuda' });
    const view = panel.render({});
    const toggle = await view.findByRole('switch');
    await fireEvent.click(toggle);
    await waitFor(() => expect(toggle).not.toBeChecked());
    expect(put).toHaveBeenLastCalledWith('/api/v2/system/gpu-drive', { mode: 'cpu' });
    await fireEvent.click(toggle);
    await waitFor(() => expect(toggle).toBeChecked());
    expect(put).toHaveBeenLastCalledWith('/api/v2/system/gpu-drive', { mode: 'cuda' });
  });
  it('keeps the previous mode after a rejected switch', async () => {
    get.mockResolvedValue(snapshot);
    put.mockRejectedValueOnce(new Error('Save failed'));
    const view = panel.render({});
    const toggle = await view.findByRole('switch');
    await fireEvent.click(toggle);
    await view.findByRole('alert');
    expect(toggle).toBeChecked();
  });
  it('does not report an absent provider as a failed request', async () => {
    get.mockResolvedValue(null);
    const view = panel.render({});
    await waitFor(() => expect(get).toHaveBeenCalled());
    expect(view.queryByRole('alert')).toBeNull();
    expect(view.queryByRole('button')).toBeNull();
  });
  it('shows configuration errors even before the first audio window', async () => {
    get.mockResolvedValue({ ...snapshot, Last: 0, Issue: 'config' });
    const view = panel.render({});
    expect(await view.findByRole('alert')).toBeTruthy();
    expect(view.container.querySelector('.numbers b')?.textContent).not.toBe('CPU');
  });
  it('only submits valid edits and confirms the settings from the server', async () => {
    get.mockResolvedValue(snapshot);
    put.mockResolvedValue({ ...snapshot, TimeoutMS: 240 });
    const view = panel.render({});
    const fields = await view.findAllByRole('spinbutton');
    const save = view.container.querySelector('button[type="submit"]');
    if (!save) throw new Error('Missing submit button');
    expect(save).toBeDisabled();
    await fireEvent.input(fields[2], { target: { value: '49' } });
    expect(save).toBeDisabled();
    expect(view.getByRole('alert')).toBeTruthy();
    await fireEvent.input(fields[2], { target: { value: '240' } });
    await fireEvent.click(save);
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith('/api/v2/system/gpu-drive', { timeoutMS: 240 })
    );
    expect(fields[2]).toHaveValue(240);
    expect(save).toBeDisabled();
  });
  it('preserves edits when switching to CPU', async () => {
    get.mockResolvedValue(snapshot);
    put.mockResolvedValue({ ...snapshot, Mode: 'cpu' });
    const view = panel.render({});
    const fields = await view.findAllByRole('spinbutton');
    await fireEvent.input(fields[0], { target: { value: '24' } });
    await fireEvent.click(view.getByRole('switch'));
    await waitFor(() => expect(view.getByRole('switch')).not.toBeChecked());
    expect(fields[0]).toHaveValue(24);
    expect(view.getByRole('status').textContent).toBeTruthy();
    expect(put).toHaveBeenCalledWith('/api/v2/system/gpu-drive', { mode: 'cpu' });
  });
});
