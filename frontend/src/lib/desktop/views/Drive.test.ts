import { tick } from 'svelte';
import { describe, it, expect, vi, afterEach } from 'vitest';
import { cleanup, fireEvent, waitFor } from '@testing-library/svelte';
import userEvent from '@testing-library/user-event';
import { createComponentTestFactory } from '../../../test/render-helpers';
import { resetBasePath, setBasePath } from '$lib/utils/urlHelpers';
import { appState } from '$lib/stores/appState.svelte';
import DriveMetrics from './DriveMetrics.svelte';
import Drive from './Drive.svelte';
import { drivePollMs } from './gpuDrive';
const { get, put } = vi.hoisted(() => ({ get: vi.fn(), put: vi.fn() }));
vi.mock('$lib/utils/api', () => ({ api: { get, put } }));
const metrics = createComponentTestFactory(DriveMetrics);
const panel = createComponentTestFactory(Drive);
const snapshot = {
  AutoRetrySec: 15,
  CudaRetrySec: 3,
  TimeoutMS: 180,
  Mode: 'auto',
  Device: 'CPU',
  Last: Date.now(),
  AgeMS: 500,
  Rate: 2,
  LatencyMS: 3,
};
afterEach(() => {
  cleanup();
  resetBasePath();
  get.mockReset();
  put.mockReset();
});
describe('GPU Drive', () => {
  it('saves the mode and links to metrics without rendering telemetry', async () => {
    get.mockResolvedValue(snapshot);
    put.mockResolvedValue({ ...snapshot, Mode: 'cuda' });
    const view = panel.render({});
    const button = await view.findByRole('button', { name: 'CUDA' });
    await fireEvent.click(button);
    await waitFor(() => expect(button.getAttribute('aria-pressed')).toBe('true'));
    expect(put).toHaveBeenCalledWith('/api/v2/system/gpu-drive', { mode: 'cuda' });
    expect(view.container.querySelector('.numbers')).toBeNull();
    expect(view.getByRole('link')).toHaveAttribute('href', '/ui/system/inference');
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
    expect(await view.findByRole('alert')).toHaveTextContent('gpuDrive.issueConfig');
  });
  it('only submits valid edits and confirms the settings from the server', async () => {
    get.mockResolvedValue(snapshot);
    put.mockResolvedValue({ ...snapshot, TimeoutMS: 240 });
    const view = panel.render({});
    const fields = await view.findAllByRole('spinbutton');
    const save = view.container.querySelector('button[type="submit"]');
    if (!save) throw new Error('Missing submit button');
    expect(save).toHaveAttribute('aria-disabled', 'true');
    expect(save).toHaveAccessibleDescription('settings.actions.noChangesToSave');
    await fireEvent.input(fields[2], { target: { value: '49' } });
    expect(save).toHaveAccessibleDescription('gpuDrive.invalid');
    expect(view.queryByRole('alert')).toBeNull();
    // Enter submits the form while the field keeps focus, so no blur event fires.
    const user = userEvent.setup();
    fields[2].focus();
    await user.keyboard('{Enter}');
    await view.findByRole('alert');
    expect(fields[2]).toHaveFocus();
    expect(put).not.toHaveBeenCalled();
    expect(fields[2]).toHaveAttribute('aria-invalid', 'true');
    expect(fields[2]).toHaveAttribute(
      'aria-describedby',
      view.getByRole('alert').parentElement?.id
    );
    expect(view.getByRole('alert')).toHaveTextContent('gpuDrive.invalid');
    await fireEvent.input(fields[2], { target: { value: '' } });
    expect(view.queryByRole('alert')).toBeNull();
    expect(fields[2]).not.toHaveAttribute('aria-invalid');
    await fireEvent.blur(fields[2]);
    expect(view.getByRole('alert')).toHaveTextContent('common.validation.required');
    await fireEvent.input(fields[2], { target: { value: '240' } });
    await fireEvent.click(save);
    await waitFor(() =>
      expect(put).toHaveBeenCalledWith('/api/v2/system/gpu-drive', { timeoutMS: 240 })
    );
    await waitFor(() =>
      expect(view.getByRole('status')).toHaveTextContent('settings.autoSave.saved')
    );
    expect(fields[2]).not.toHaveAttribute('aria-invalid');
    expect(fields[2]).toHaveValue(240);
    expect(save).toHaveAttribute('aria-disabled', 'true');
  });
  it('keeps a failed save visible after the next poll', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    try {
      get.mockResolvedValue(snapshot);
      put.mockRejectedValueOnce(new Error('Save failed'));
      const view = panel.render({});
      await fireEvent.click(await view.findByRole('switch'));
      const message = 'notifications.content.settings.saveFailed';
      expect(await view.findByRole('alert')).toHaveTextContent(message);
      const calls = get.mock.calls.length;
      vi.advanceTimersByTime(drivePollMs);
      await waitFor(() => expect(get.mock.calls.length).toBeGreaterThan(calls));
      await tick();
      expect(view.getByRole('alert')).toHaveTextContent(message);
      expect(view.getAllByRole('spinbutton')).toHaveLength(3);
    } finally {
      vi.useRealTimers();
    }
  });
  it('keeps the form and focus when a background poll fails', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] });
    try {
      get.mockResolvedValueOnce(snapshot);
      const view = panel.render({});
      const field = (await view.findAllByRole('spinbutton'))[2];
      field.focus();
      await fireEvent.input(field, { target: { value: '240' } });
      get.mockRejectedValueOnce(new Error('offline'));
      vi.advanceTimersByTime(drivePollMs);
      expect(await view.findByRole('alert')).toHaveTextContent('gpuDrive.loadFailed');
      expect(field).toHaveFocus();
      expect(field).toHaveValue(240);
    } finally {
      vi.useRealTimers();
    }
  });
  it('keeps focus in the field while Enter saves it', async () => {
    get.mockResolvedValue(snapshot);
    put.mockReturnValue(new Promise(() => {}));
    const view = panel.render({});
    const field = (await view.findAllByRole('spinbutton'))[2];
    field.focus();
    await fireEvent.input(field, { target: { value: '240' } });
    await userEvent.setup().keyboard('{Enter}');
    await waitFor(() => expect(field).toHaveAttribute('readonly'));
    expect(field).not.toBeDisabled();
    expect(field).toHaveFocus();
  });
  it('labels a pending save as saving, not loading', async () => {
    get.mockResolvedValue(snapshot);
    put.mockReturnValue(new Promise(() => {}));
    const view = panel.render({});
    await fireEvent.click(await view.findByRole('switch'));
    await waitFor(() =>
      expect(view.getByRole('status')).toHaveTextContent('settings.actions.saving')
    );
  });
  it('shows a skeleton only until the first response', async () => {
    let resolve: (value: unknown) => void = () => {};
    get.mockReturnValue(new Promise(done => (resolve = done)));
    const view = panel.render({});
    expect(view.getByTestId('gpu-drive-skeleton')).toBeTruthy();
    expect(view.getAllByRole('status')).toHaveLength(1);
    resolve(snapshot);
    await view.findAllByRole('spinbutton');
    expect(view.queryByTestId('gpu-drive-skeleton')).toBeNull();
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

describe('GPU telemetry', () => {
  it('shows a skeleton only for the first request', async () => {
    const previous = appState.gpuWorker;
    try {
      appState.gpuWorker = true;
      let resolve: (value: unknown) => void = () => {};
      get.mockReturnValueOnce(new Promise(done => (resolve = done)));
      const view = metrics.render({});
      expect(await view.findByTestId('gpu-metrics-skeleton')).toBeInTheDocument();
      expect(view.getAllByRole('status')).toHaveLength(1);
      resolve({ ...snapshot, Last: Date.now() });
      await waitFor(() => expect(view.queryByTestId('gpu-metrics-skeleton')).toBeNull());
      const calls = get.mock.calls.length;
      get.mockReturnValue(new Promise(() => {}));
      document.dispatchEvent(new Event('visibilitychange'));
      await waitFor(() => expect(get.mock.calls.length).toBeGreaterThan(calls));
      expect(view.queryByTestId('gpu-metrics-skeleton')).toBeNull();
    } finally {
      appState.gpuWorker = previous;
    }
  });
  it('follows the worker capability while the view is open', async () => {
    const previous = appState.gpuWorker;
    try {
      appState.gpuWorker = false;
      get.mockResolvedValue({ ...snapshot, Last: Date.now() });
      const view = metrics.render({});
      await tick();
      expect(view.queryByRole('region')).toBeNull();
      expect(get).not.toHaveBeenCalled();

      appState.gpuWorker = true;
      // The metrics card links to the settings page, the skeleton does not.
      expect(await view.findByRole('link')).toBeInTheDocument();
      expect(view.queryByTestId('gpu-metrics-skeleton')).toBeNull();
      // A finished poll must not restart polling.
      expect(get).toHaveBeenCalledTimes(1);

      appState.gpuWorker = false;
      await waitFor(() => expect(view.queryByRole('region')).toBeNull());
      document.dispatchEvent(new Event('visibilitychange'));
      expect(get).toHaveBeenCalledTimes(1);
    } finally {
      appState.gpuWorker = previous;
    }
  });
  const active = {
    ...snapshot,
    Device: 'CUDA:0',
    Model: 'test.onnx',
    gpu: 'NVIDIA RTX A4000',
    kernels: 246,
    Used: 123,
    Total: 16384,
    Load: 17,
    Temperature: 52,
    Fallbacks: 3,
    Returns: 2,
    Failures: 3,
    ms: 1.25,
  };
  it('shows the remote GPU and card metrics with a proxy-aware link and no controls', async () => {
    setBasePath('/proxy');
    get.mockResolvedValue(active);
    const view = metrics.render({});
    await view.findByText(/RTX A4000/);
    expect(view.getByText('123 / 16384 MiB')).toBeTruthy();
    expect(view.getByText('17% · 52 °C')).toBeTruthy();
    expect(view.getByRole('link')).toHaveAttribute('href', '/proxy/ui/settings/gpu');
    expect(view.queryByRole('switch')).toBeNull();
    expect(view.queryByRole('button')).toBeNull();
    expect(put).not.toHaveBeenCalled();
  });
  it('shows the actual CPU fallback independently of the GPU setting', async () => {
    get.mockResolvedValue({ ...active, Mode: 'cuda', Device: 'CPU', Issue: 'worker' });
    const view = metrics.render({});
    await view.findByText('CPU');
    expect(view.queryByText(/RTX A4000/)).toBeNull();
    expect(view.getByRole('status')).toHaveTextContent('gpuDrive.issueWorker');
  });
  it('hides GPU readings when the server reports old audio', async () => {
    get.mockResolvedValue({ ...active, AgeMS: 31_000 });
    const view = metrics.render({});
    await view.findByText('gpuDrive.stale');
    expect(view.queryByText(/RTX A4000/)).toBeNull();
    expect(view.queryByText('CUDA:0')).toBeNull();
  });
  it('keeps ageing readings while the next poll is pending', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval', 'performance'] });
    try {
      get.mockResolvedValueOnce({ ...active, AgeMS: 25_000 });
      const view = metrics.render({});
      expect(await view.findByText('CUDA:0')).toBeInTheDocument();
      get.mockReturnValue(new Promise(() => {}));
      vi.advanceTimersByTime(drivePollMs);
      await tick();
      expect(get).toHaveBeenCalledTimes(2);
      expect(view.getByText('CUDA:0')).toBeInTheDocument();
      vi.advanceTimersByTime(drivePollMs);
      await tick();
      expect(get).toHaveBeenCalledTimes(2);
      expect(view.getByText('gpuDrive.stale')).toBeInTheDocument();
      expect(view.queryByText('CUDA:0')).toBeNull();
    } finally {
      vi.useRealTimers();
    }
  });
  it('trusts the server for freshness when the browser clock is wrong', async () => {
    get.mockResolvedValue({ ...active, Last: Date.now() - 3_600_000, AgeMS: 500 });
    const view = metrics.render({});
    expect(await view.findByText('CUDA:0')).toBeInTheDocument();
  });
  it('omits the panel when no provider is registered', async () => {
    get.mockResolvedValue(null);
    const view = metrics.render({});
    await waitFor(() => expect(get).toHaveBeenCalled());
    expect(view.queryByRole('region')).toBeNull();
  });
  it('reports a telemetry error without exposing settings controls', async () => {
    get.mockRejectedValue(new Error('unreachable'));
    const view = metrics.render({});
    await view.findByRole('status');
    expect(view.queryByRole('switch')).toBeNull();
  });
});
