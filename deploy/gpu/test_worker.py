"""Run with python -m unittest discover -s deploy/gpu, no CUDA installation needed."""
import importlib.util
import sys
import unittest
from pathlib import Path
from unittest.mock import Mock, patch

spec = importlib.util.spec_from_file_location("gpu_worker", Path(__file__).with_name("worker.py"))
worker = importlib.util.module_from_spec(spec)
with patch.dict(sys.modules, {name: Mock() for name in ("numpy", "onnxruntime", "pynvml")}):
    spec.loader.exec_module(worker)


class WorkerTests(unittest.TestCase):
    def setUp(self):
        self.nv = Mock(NVMLError=RuntimeError)
        self.nv.nvmlDeviceGetHandleByIndex.side_effect = lambda index: index
        self.nv.nvmlDeviceGetCount.return_value = 3
        self.nv.nvmlDeviceGetPciInfo.side_effect = [
            Mock(pciDeviceId=0x123410DE), Mock(pciDeviceId=0x123410DE),
            Mock(pciDeviceId=0xFFFF10DE)]
        self.enterContext(patch.object(worker, "nv", self.nv))

    def test_conflicting_product_labels(self):
        self.nv.nvmlDeviceGetName.side_effect = ["A", "B", b"C"]
        self.assertEqual(worker.pci_names(), {"10de:ffff": "C"})

    def test_inaccessible_card(self):
        self.nv.nvmlDeviceGetName.side_effect = ["A", "A", RuntimeError()]
        self.assertEqual(worker.pci_names(), {"10de:1234": "A"})

    def test_partial_metrics(self):
        self.nv.nvmlDeviceGetName.return_value = "Test GPU"
        self.nv.nvmlDeviceGetUtilizationRates.return_value = Mock(gpu=9)
        self.nv.nvmlDeviceGetTemperature.side_effect = RuntimeError()
        self.nv.nvmlDeviceGetMemoryInfo.side_effect = RuntimeError()
        with patch.dict(worker.os.environ, CUDA_VISIBLE_DEVICES="GPU-test"):
            self.assertEqual(worker.metrics(), {"gpu": "Test GPU", "load": 9})

    def test_missing_nvml(self):
        self.nv.nvmlDeviceGetCount.side_effect = RuntimeError()
        self.assertEqual(worker.pci_names(), {})

    def test_bad_windows_do_not_stop_the_next_request(self):
        session = Mock()
        tensor = Mock(size=6522)
        tensor.astype.return_value.tobytes.return_value = b"ok"
        session.run.side_effect = [RuntimeError(), [], [tensor]]
        with patch.object(worker, "read_exact", side_effect=[b"JIG1", b""] * 3), \
                patch.object(worker, "metrics", return_value={}), patch.object(worker.sys, "stderr"):
            for expected in [False, False, True]:
                conn = Mock()
                worker.handle_request(conn, session, Mock(), (1, 144000), b"", 3, {})
                self.assertEqual(conn.sendall.called, expected)
