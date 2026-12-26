import hashlib
import io
import sys
import json
import os
from pathlib import Path
import subprocess
import tempfile
import threading
import unittest

import a4
from smoke import Handler, ThreadingHTTPServer


class Replay(unittest.TestCase):
    def setUp(self):
        self.spec = a4.v.load(Path(__file__).with_name("a4.example.json"))
        self.matrix = a4.jobs(self.spec)

    def test_cli(self):
        with tempfile.TemporaryDirectory() as d:
            spec = Path(d)/"inventory"
            binary = Path(d)/"fixture"
            binary.write_bytes(b"mock")
            digest = "sha256:"+hashlib.sha256(b"mock").hexdigest()
            spec.write_text(json.dumps(dict(self.spec, driverDigest=digest, pluginDigest=digest)))
            cmd = [sys.executable, "-B", a4.__file__, spec]
            pin = subprocess.check_output(cmd).strip().decode()
            cmd.extend([pin, "balanced-60-json-static", binary, binary])
            self.assertEqual(json.loads(subprocess.check_output(cmd))["Lock"], pin)
            binary.write_bytes(b"changed")
            self.assertEqual(subprocess.run(cmd, capture_output=True).returncode, 1)

    def test_inventory(self):
        self.assertEqual(len(self.matrix), 24)
        for key in self.spec:
            with self.assertRaises(ValueError):
                a4.jobs({k: v for k, v in self.spec.items() if k != key})
        for k, value in dict(queueUnit="tokens", sampleMS=15000, capacityRPS=False,
                             scorer="receipt", pluginDigest="unsigned",
                             candidates=self.spec["candidates"][:1]*2).items():
            with self.assertRaises(ValueError):
                a4.jobs(dict(self.spec, **{k: value}))
        for key, job in self.matrix.items():
            self.assertEqual(job["Rate"], .6 if "-60-" in key else .9)
            self.assertEqual(job["Path"], a4.PATHS[key.split("-")[-1]])

    @unittest.skipUnless(os.getenv("A4_PERF"), "set A4_PERF to compiled perf test")
    def test_loopback(self):
        bodies = []

        class Capture(Handler):
            def do_POST(self):
                original = self.rfile
                bodies.append(original.read(int(self.headers["Content-Length"])))
                self.rfile = io.BytesIO(bodies[-1])
                try:
                    super().do_POST()
                finally:
                    self.rfile = original

        with tempfile.TemporaryDirectory() as d, ThreadingHTTPServer(
                ("127.0.0.1", 0), Capture) as server:
            threading.Thread(target=server.serve_forever, daemon=True).start()
            self.addCleanup(server.shutdown)
            for prefix in ("balanced-60-json", "backlog-first-90-sse"):
                bodies.clear()
                traces = []
                for arm in a4.PATHS:
                    key = prefix+"-"+arm
                    output = Path(d)/key
                    job = dict(self.matrix[key], Output=str(output),
                               URL=f"http://127.0.0.1:{server.server_port}")
                    subprocess.run([os.environ["A4_PERF"], "-test.run", "^TestP1Replay$"],
                                   env=dict(os.environ, P1_REPLAY=json.dumps(job),
                                            INFERBRAID_PERF_REPORT_DIR=d),
                                   cwd=Path(__file__).resolve().parents[1], check=True, timeout=15)
                    trace = a4.v.load(output)
                    self.assertFalse(trace["Arrivals"][0]["Failed"])
                    traces.append(trace)
                self.assertEqual(len(bodies), 3)
                self.assertEqual(len(set(bodies)), 1)
                a4.check(self.matrix, prefix, traces)
                with self.assertRaises(ValueError):
                    a4.check(self.matrix, prefix, traces[:2])
                with self.assertRaises(ValueError):
                    a4.check(a4.jobs(dict(self.spec, l1="other")), prefix, traces)
                traces[-1]["Job"]["Tokens"] += 1
                with self.assertRaises(ValueError):
                    a4.check(self.matrix, prefix, traces)
