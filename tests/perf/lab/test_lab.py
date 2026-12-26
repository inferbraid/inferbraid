import unittest
from unittest.mock import patch

import lab


class LabTest(unittest.TestCase):
    def test_limits(self):
        sample = {"cpu.max": "10000 100000", "memory.max": str(64 << 20),
                  "memory.peak": "1024", "cpuset.cpus.effective": "1",
                  "cpu.stat": "usage_usec 1\nnr_throttled 0\nthrottled_usec 0"}
        row = dict(role="dut", affinity=[1], elapsed_ns=10, resolution=1e-9,
                   before=sample, after=sample)
        lab.validate(row, "dut", 1)
        for key, value in (("memory.max", "max"), ("cpu.max", "max 100000"),
                           ("cpuset.cpus.effective", "0-1"), ("memory.peak", "0"),
                           ("cpu.stat", sample["cpu.stat"].replace("usec 1", "usec 0"))):
            with self.subTest(key=key), self.assertRaises(ValueError):
                lab.validate(dict(row, after={**sample, key: value}), "dut", 1)

    @patch.dict("os.environ", {"DOCKER_HOST": "tcp://example.invalid"})
    @patch("lab.docker")
    def test_remote(self, docker):
        with self.assertRaises(RuntimeError):
            lab.smoke()
        docker.assert_not_called()

    @patch.dict("os.environ", {}, clear=True)
    @patch("builtins.print")
    @patch("lab.docker")
    def test_start_failure(self, docker, _):
        docker.side_effect = ["unix:///docker.sock", "linux 3 1000000000 2 arm64",
                              "image arm64", "net", "cid", RuntimeError("start"), "", ""]
        with self.assertRaisesRegex(RuntimeError, "start"):
            lab.smoke()
        self.assertEqual([call.args for call in docker.call_args_list[-2:]],
                         [("rm", "-f", "cid"), ("network", "rm", "net")])

    @patch("lab.platform.system", return_value="Linux")
    @patch("lab.os.sched_getaffinity", return_value=range(8), create=True)
    @patch("lab.Path.read_text")
    @patch("builtins.print")
    def test_inventory(self, output, read, *_):
        for cores, total, controllers, expected in [
                (8, 16, "cpu memory cpuset", True), (4, 16, "cpu memory cpuset", False),
                (8, 15, "cpu memory cpuset", False), (8, 16, "cpu memory", False)]:
            read.side_effect = [str(i % cores) for i in range(8)] + [
                f"MemTotal: {total << 20} kB\nMemAvailable: {9 << 20} kB",
                controllers, "some avg10=0.00"]
            if expected:
                lab.inventory("dut")
            else:
                with self.assertRaises(SystemExit) as exc:
                    lab.inventory("dut")
                self.assertEqual(exc.exception.code, 2)
