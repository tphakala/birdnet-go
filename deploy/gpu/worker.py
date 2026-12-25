"""One private Unix socket, one model, one GPU. Never persist PCM."""
import hashlib
import json
import os
from pathlib import Path
import socket
import struct
import tempfile
import time
import sys

import numpy as np
import onnxruntime as ort
import pynvml as nv


def read_exact(connection, length):
    data = bytearray(length)
    view = memoryview(data)
    while view:
        count = connection.recv_into(view)
        if not count:
            raise ConnectionError("short request")
        view = view[count:]
    return data


def metrics():
    info = {}
    try:
        handle = nv.nvmlDeviceGetHandleByUUID(os.environ["CUDA_VISIBLE_DEVICES"])
        memory = nv.nvmlDeviceGetMemoryInfo(handle)
        info = dict(gpu=nv.nvmlDeviceGetName(handle), used=memory.used >> 20,
                    total=memory.total >> 20, load=nv.nvmlDeviceGetUtilizationRates(handle).gpu,
                    temperature=nv.nvmlDeviceGetTemperature(handle, nv.NVML_TEMPERATURE_GPU))
    except (nv.NVMLError, KeyError):
        pass
    return info


def bind_worker(server, address):
    """Recover a stale socket only in the worker's private run directory."""
    path = Path(address)
    if path.is_socket() and not path.is_symlink() and path.stat().st_uid == os.getuid():
        with socket.socket(socket.AF_UNIX) as probe:
            probe.settimeout(1)
            try:
                probe.connect(address)
            except ConnectionRefusedError:
                path.unlink()
            else:
                raise RuntimeError("another worker is already listening")
    server.bind(address)


def serve(model, address):
    digest = hashlib.sha256(Path(model).read_bytes()).digest()
    with tempfile.TemporaryDirectory() as tmp:
        opts = ort.SessionOptions()
        opts.enable_profiling = True
        opts.profile_file_prefix = tmp + "/probe"
        opts.intra_op_num_threads = 2
        session = ort.InferenceSession(model, sess_options=opts, providers=[
            ("CUDAExecutionProvider", {"device_id": 0, "use_tf32": 0,
                                      "cudnn_conv_algo_search": "HEURISTIC"})])
        session.disable_fallback()
        source, = session.get_inputs()
        shape = [1, *source.shape[1:]]
        if np.prod(shape) != 144000:
            raise ValueError("expected BirdNET v2.4 input")
        session.run(None, {source.name: np.zeros(shape, dtype=np.float32)})
        events = json.loads(Path(session.end_profiling()).read_text())
        kernels = sum(e.get("args", {}).get("provider") == "CUDAExecutionProvider" for e in events)
        if not kernels:
            raise RuntimeError("no CUDA kernels in session probe")
    try:
        nv.nvmlInit()
    except nv.NVMLError:
        pass
    print("ready", kernels, metrics(), flush=True)
    with socket.socket(socket.AF_UNIX) as server:
        bind_worker(server, address)
        os.chmod(address, 0o660)
        server.listen(2)
        while True:
            conn, _ = server.accept()
            with conn:
                conn.settimeout(1)
                try:
                    if read_exact(conn, 36) != b"JIG1" + digest:
                        continue
                    audio = np.frombuffer(read_exact(conn, 576000), dtype="<f4").reshape(shape)
                    start = time.monotonic_ns()
                    outputs = session.run(None, {source.name: audio})
                    ms = (time.monotonic_ns() - start) / 1e6
                    if sorted(t.size for t in outputs) not in ([6522], [1024, 6522]):
                        raise ValueError("unexpected classifier outputs")
                    header = json.dumps(dict(kernels=kernels, ms=ms, embedding=len(outputs)==2,
                                             **metrics())).encode()
                    conn.sendall(struct.pack("<I", len(header)) + header)
                    for tensor in sorted(outputs, key=lambda a: -a.size):
                        conn.sendall(tensor.astype("<f4", copy=False).tobytes())
                except (ConnectionError, TimeoutError):
                    continue


if __name__ == "__main__":
    os.umask(0o007)
    serve(*sys.argv[1:])
