"""Tiny loopback-only wiring exercise. Never creates a campaign lock."""
import http.client
import json
import multiprocessing
import os
import subprocess
import sys
from http.server import HTTPServer
from pathlib import Path

import campaign
import smoke
import verdict as v


def serve(channel, target):
    class Relay(smoke.Handler):
        def do_POST(self):
            body = self.rfile.read(int(self.headers["Content-Length"]))
            conn = http.client.HTTPConnection("127.0.0.1", target, timeout=3)
            try:
                conn.request("POST", self.path, body)
                response = conn.getresponse()
                data = response.read()
                self.send_response(response.status)
                self.send_header("Content-Type", response.getheader("Content-Type"))
                self.send_header("Content-Length", str(len(data)))
                self.end_headers()
                self.wfile.write(data)
            finally:
                conn.close()

    with HTTPServer(("127.0.0.1", 0), Relay if target else smoke.Handler) as server:
        channel.send(server.server_port)
        server.serve_forever(poll_interval=.2)


def measure(binary, root, side):
    root.mkdir(mode=0o700)
    children = []
    port = None
    try:
        for _ in range(2):
            reader, writer = multiprocessing.Pipe(False)
            child = multiprocessing.Process(target=serve, args=(writer, port))
            child.start()
            children.append(child)
            writer.close()
            if not reader.poll(5):
                raise TimeoutError("stub startup")
            port = reader.recv()
        output = root/"trace"
        job = dict(URL=f"http://127.0.0.1:{port}", Model="mock", Mode="json",
                   Output=str(output), Rate=2, Deadline=3, Seconds=1, Input=128,
                   Tokens=32, Concurrency=1, Cell="demo", Arm=side)
        subprocess.run([str(binary), "-test.run=^TestP1Replay$"], timeout=10, check=True,
                       cwd=Path(__file__).resolve().parents[1],
                       env=dict(os.environ, P1_REPLAY=json.dumps(job), GOPROXY="off",
                                NO_PROXY="*", GOMAXPROCS="1", GOMEMLIMIT="128MiB",
                                INFERBRAID_PERF_REPORT_DIR=str(root/"reports")))
        trace = v.load(output)
        block = v.block()
        for x in trace["Arrivals"]:
            v.arrival(x, dict(mode="json", deadline=3, slo=dict(total=4000)), block)
        if block["n"] != 2 or block["good"] != 2:
            raise RuntimeError("invalid demo response")
        return dict(trace=v.digest(trace), good=block["good"], drained=True,
                    latency=[sum(block["data"]["total"])/(2*v.NS_PER_MS)], errors=[block["errors"]],
                    queue=[], inflight=[], isolated=False)
    finally:
        for child in children:
            if child.is_alive():
                child.terminate()
            child.join()


def demo(binary, root):
    root.mkdir(mode=0o700)
    rows = [measure(binary, root/side, side) for side in "AB"]
    try:
        campaign.pilot(rows)
    except ValueError as exc:
        result = json.dumps(dict(state="pending", reason=str(exc), arms=rows))
        (root/"summary.json").write_text(result)
        print(result)
        return 2
    raise RuntimeError("short pilot accepted")


if __name__ == "__main__":
    raise SystemExit(demo(*(Path(p).resolve() for p in sys.argv[1:])))
