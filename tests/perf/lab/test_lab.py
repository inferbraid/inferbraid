import unittest
from unittest.mock import patch

import lab


class LabTest(unittest.TestCase):
    def test_limits(self):
        sample = {"cpu.max": "10000 100000", "memory.max": str(64 << 20),
                  "memory.peak": "1024", "cpuset.cpus.effective": "1",
                  "cpu.stat": "usage_usec 1\nnr_throttled 0\nthrottled_usec 0"}
        row = dict(role="dut", affinity=[1], start=1, end=11, elapsed_ns=10, resolution=1e-9,
                   before=sample, after=sample | {"cpu.stat": "usage_usec 2\nnr_throttled 1\nthrottled_usec 3"})
        result = lab.validate(row, "dut", 1)
        self.assertTrue(result["throttled"])
        self.assertFalse(result["accepted"])
        for override in (dict(end=10), dict(after=sample), dict(resolution=.01)):
            with self.assertRaises(ValueError):
                lab.validate(row | override, "dut", 1)
        for key, value in (("memory.max", "max"), ("cpu.max", "max 100000"),
                           ("cpuset.cpus.effective", "0-1"), ("memory.peak", "0"),
                           ("cpu.stat", sample["cpu.stat"].replace("usec 1", "usec 0"))):
            with self.subTest(key=key), self.assertRaises(ValueError):
                lab.validate(dict(row, after={**row["after"], key: value}), "dut", 1)

    @patch.dict("os.environ", {"DOCKER_HOST": "tcp://example.invalid"})
    @patch("lab.docker")
    def test_remote(self, docker):
        with self.assertRaises(RuntimeError):
            lab.smoke()
        docker.assert_not_called()

    @patch("lab.time.sleep")
    @patch("builtins.print")
    @patch("lab.docker")
    def test_owned_cleanup(self, docker, *_):
        for error in (RuntimeError("start"), lab.subprocess.TimeoutExpired("create", 1)):
            docker.reset_mock()
            rows = ["cid run-model\nforeign run-other", "", "net run\nother run2", ""]
            docker.side_effect = (["", ""] if isinstance(error, lab.subprocess.TimeoutExpired)
                                  else []) + rows
            with self.assertRaises(type(error)):
                with lab.owned("run", "owner=nonce"):
                    raise error
            removes = []
            for call in docker.call_args_list:
                if "ls" in call.args:
                    self.assertIn("label=owner=nonce", call.args)
                else:
                    removes.append(call.args)
            self.assertEqual(removes, [("rm", "-f", "cid"), ("network", "rm", "net")])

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
