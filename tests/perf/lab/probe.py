"""Single-use internal HTTP chain and Linux cgroup v2 observations."""
import http.client
import json
import os
import sys
import time
from http.server import BaseHTTPRequestHandler, HTTPServer
from pathlib import Path

PORT = 38471


def snapshot():
    root = Path("/sys/fs/cgroup")
    fields = ("cpu.max", "cpu.stat", "cpuset.cpus.effective", "memory.max",
              "memory.current", "memory.peak", "memory.events", "cpu.pressure")
    return {key: (root / key).read_text().strip() for key in fields}


def request(target):
    conn = http.client.HTTPConnection(target, PORT, timeout=5)
    try:
        conn.request("GET", "/")
        response = conn.getresponse()
        if response.status != 200 or response.read() != b"mock":
            raise RuntimeError("invalid probe response")
    finally:
        conn.close()


if __name__ == "__main__":
    role = sys.argv[1]


    class Handler(BaseHTTPRequestHandler):
        def log_message(self, *args):
            pass

        def do_GET(self):
            if role == "dut":
                request("model")
            self.send_response(200)
            self.end_headers()
            self.wfile.write(b"mock")
            self.server.done = True

    if role != "load":
        server = HTTPServer(("", PORT), Handler)
        server.timeout = 25
        print("ready", flush=True)
    before = snapshot()
    start = time.monotonic_ns()
    if role == "load":
        request("dut")
    else:
        server.handle_request()
        if not getattr(server, "done", False):
            raise RuntimeError("incomplete probe")
    end = time.monotonic_ns()
    after = snapshot()
    print(json.dumps(dict(role=role, before=before, after=after, start=start, end=end,
                          affinity=sorted(os.sched_getaffinity(0)),
                          resolution=time.get_clock_info("monotonic").resolution,
                          elapsed_ns=end - start)))
