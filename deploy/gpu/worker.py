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

REQUEST_SECONDS = 1
MAX_HEADER = 4096  # The BirdNET-Go client rejects a longer probe header.


def read_exact(connection, length, deadline):
    """Bound the whole request, not each read, so a slow peer cannot hold the worker."""
    data = bytearray(length)
    view = memoryview(data)
    while view:
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise TimeoutError("request deadline exceeded")
        connection.settimeout(remaining)
        count = connection.recv_into(view)
        if not count:
            raise ConnectionError("short request")
        view = view[count:]
    return data


def device_name(handle):
    name = nv.nvmlDeviceGetName(handle)
    return name.decode("utf-8", "replace") if isinstance(name, bytes) else name


def pci_names():
    """Model hints only. A matching PCI product ID never identifies a physical GPU."""
    try:
        count = nv.nvmlDeviceGetCount()
    except nv.NVMLError:
        return {}
    names = {}
    for index in range(min(count, 16)):
        try:
            handle = nv.nvmlDeviceGetHandleByIndex(index)
            product = nv.nvmlDeviceGetPciInfo(handle).pciDeviceId
            key = f"{product & 0xffff:04x}:{product >> 16:04x}"
            label = device_name(handle)
            if len(label.encode("utf-8")) <= 96 and names.setdefault(key, label) != label:
                names[key] = None
        except nv.NVMLError:
            continue
    return {key: label for key, label in names.items() if label}


def metrics():
    info = {}
    try:
        handle = nv.nvmlDeviceGetHandleByUUID(os.environ["CUDA_VISIBLE_DEVICES"])
    except (nv.NVMLError, KeyError):
        return info
    for key, read in (
        ("gpu", device_name),
        ("load", lambda h: nv.nvmlDeviceGetUtilizationRates(h).gpu),
        ("temperature", lambda h: nv.nvmlDeviceGetTemperature(h, nv.NVML_TEMPERATURE_GPU)),
    ):
        try:
            info[key] = read(handle)
        except nv.NVMLError:
            continue
    try:
        memory = nv.nvmlDeviceGetMemoryInfo(handle)
        info.update(used=memory.used >> 20, total=memory.total >> 20)
    except nv.NVMLError:
        pass
    return info


def encode_header(probe, cards):
    """Drop optional labels, never the timing fields, until the header fits."""
    unnamed = {key: value for key, value in probe.items() if key != "gpu"}
    for fields in (dict(cards=cards, **probe), probe, unnamed):
        header = json.dumps(fields, ensure_ascii=False).encode()
        if len(header) <= MAX_HEADER:
            break
    return header


def respond(conn, session, source, shape, digest, kernels, cards):
    deadline = time.monotonic() + REQUEST_SECONDS
    if read_exact(conn, 36, deadline) != b"JIG1" + digest:
        return
    audio = np.frombuffer(read_exact(conn, 576000, deadline), dtype="<f4").reshape(shape)
    start = time.monotonic_ns()
    outputs = session.run(None, {source.name: audio})
    ms = (time.monotonic_ns() - start) / 1e6
    if sorted(t.size for t in outputs) not in ([6522], [1024, 6522]):
        raise ValueError("unexpected classifier outputs")
    probe = dict(kernels=kernels, ms=ms, embedding=len(outputs) == 2, **metrics())
    header = encode_header(probe, cards)
    conn.settimeout(REQUEST_SECONDS)
    conn.sendall(struct.pack("<I", len(header)) + header)
    for tensor in sorted(outputs, key=lambda a: -a.size):
        conn.sendall(tensor.astype("<f4", copy=False).tobytes())


def handle_request(conn, *args):
    try:
        respond(conn, *args)
    except (ConnectionError, TimeoutError):
        return
    except Exception as exc:
        # ORT raises several native exception classes. Closing this connection
        # triggers CPU fallback for this window without dropping the listener.
        print("GPU request failed", type(exc).__name__, file=sys.stderr, flush=True)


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
    cards = pci_names()
    print("ready", kernels, metrics(), flush=True)
    with socket.socket(socket.AF_UNIX) as server:
        bind_worker(server, address)
        os.chmod(address, 0o660)
        server.listen(2)
        while True:
            conn, _ = server.accept()
            with conn:
                handle_request(conn, session, source, shape, digest, kernels, cards)


if __name__ == "__main__":
    os.umask(0o007)
    serve(*sys.argv[1:])
