# Optional CUDA worker for BirdNET v2.4 ONNX

This experimental Linux deployment keeps a CPU ONNX session in BirdNET-Go and runs a second copy of the same model on one NVIDIA GPU. A separate process owns the CUDA libraries. The standard BirdNET-Go image needs no CUDA packages. Without the two environment variables below, the application uses its existing classifier and hides the GPU menu.

The worker can supply PCI product names through NVML. The hardware list uses these only as labels for matching product IDs, never as proof of device assignment. Unknown products retain their original PCI label. The last successful CUDA window reports the selected GPU independently. With multiple GPUs select one full UUID per worker. CUDA:0 is the first device visible to that process. This integration does not distribute inference across cards.

## Prepare the worker

Start with a working BirdNET v2.4 FP32 ONNX installation (144,000 input samples, 6,522 species) and a compatible NVIDIA driver. Use a single local user for this example. The example assumes a Linux x86-64 host with Python 3.13 and CUDA 13 compatible hardware. Supply your own licensed model. The requirements file pins the Python GPU runtime separately from the application.

From this directory, in a shell for the worker only, run the following. Substitute the absolute model path and one full GPU UUID from `nvidia-smi -L`.

```sh
python3 -m venv .venv
. .venv/bin/activate
python -m pip install -r requirements.txt
python -m pip check
export CUDA_VISIBLE_DEVICES=GPU-REPLACE-WITH-FULL-UUID
export NVIDIA_TF32_OVERRIDE=0
libs=$(python -c 'import site; print(site.getsitepackages()[0])')
export LD_LIBRARY_PATH="$libs/nvidia/cu13/lib:$libs/nvidia/cudnn/lib${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
install -d -m 700 "$HOME/.local/state/birdnet-gpu"
python worker.py /absolute/path/to/model.onnx "$HOME/.local/state/birdnet-gpu/worker.sock"
```

Wait for `ready` and a positive CUDA event count. The worker profiles a zero-input warm-up and refuses to serve if it finds no CUDA execution. The profile only verifies the warm-up. ONNX Runtime can still place some operations on CPU. NVML reports utilization and memory for the entire card. If NVML is unavailable, those readings may be absent.

Keep the socket in a private directory. Anyone with access to it could submit requests or impersonate the worker. Use one worker per socket. Stop the worker before changing models. On restart it checks for a stale socket owned by the worker user. A regular file or a live listener prevents startup.

## Enable BirdNET-Go

In a separate shell or in the BirdNET-Go service environment set both paths, then launch BirdNET-Go normally. Use absolute paths in service files. The directory that holds the settings file must exist and be writable, because BirdNET-Go replaces the file on each save. Do not bind-mount the file on its own.

```sh
export BIRDNET_GPU_SOCKET="$HOME/.local/state/birdnet-gpu/worker.sock"
export BIRDNET_GPU_MODE_FILE="$HOME/.local/state/birdnet-gpu/settings"
```

Both processes must read identical model bytes. Each request includes the model digest followed by one 3-second, 48 kHz mono float32 window. The worker does not persist audio. A missing socket, model mismatch, invalid response or timeout sends the same window through the local CPU classifier. Keep CPU ONNX Runtime installed. Other backends and model families are outside this feature.

Sign in and open **Settings → GPU settings**. Reload the browser after switching model backends. Open **System → AI Models** to see telemetry. The last execution field identifies the device used on the last completed window. The mode controls take effect independently of the timing form.

| Control | Default | Effect |
| --- | --- | --- |
| GPU acceleration | AUTO | Off selects CPU. AUTO and CUDA both allow fallback. |
| AUTO retry interval | 15 s | Wait 5–120 s before retrying after failure. |
| CUDA retry interval | 3 s | Wait 1–60 s for a more frequent retry. |
| GPU response timeout | 180 ms | Allow 50–1000 ms for socket I/O after connecting. The connection timeout is 40 ms. |

Choose **Save settings** to persist edited timings. **Restore defaults** fills the form and requires saving. Invalid stored settings select CPU. The protected GET and PUT routes are documented in the [API table](../../internal/api/v2/README.md#system-information-systemsystemgo). To remove the integration, unset both environment variables, restart BirdNET-Go and stop the worker. This feature adds no database migration.

## Verify

Run `go test -race ./internal/inference -run 'TestDrive|TestWorkerProtocol'` from the repository root. The optional paired hardware test below reads 13 consecutive three-second windows of little-endian float32 PCM on standard input. Use a test worker, the same model and the CPU ONNX Runtime library. The test deliberately calls a missing socket once and advances its retry deadline to verify recovery.

```sh
go test -c -o /tmp/birdnet-inference.test ./internal/inference
DRIVE_TEST_SOCKET="$BIRDNET_GPU_SOCKET" \
BIRDNET_TEST_MODEL=/absolute/path/to/model.onnx \
BIRDNET_TEST_CPU_ORT=/absolute/path/to/libonnxruntime.so \
/tmp/birdnet-inference.test -test.run '^TestDrivePaired$' -test.v < windows.f32
```
