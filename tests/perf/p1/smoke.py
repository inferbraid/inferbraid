"""Linux container smoke only. The driver and mock share CPUs."""
import json
import os
import subprocess
import threading
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path

from stats import rank


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def do_POST(self):
        request = json.loads(self.rfile.read(int(self.headers["Content-Length"])))
        stream = request["stream"]
        body = (b'data: {"choices":[{"delta":{"content":"ok"}}],"usage":{"completion_tokens":32}}\n\n'
                b'data: [DONE]\n\n' if stream else
                b'{"choices":[{"message":{"content":"ok"}}],"usage":{"completion_tokens":32}}')
        self.send_response(200)
        self.send_header("Content-Type", "text/event-stream" if stream else "application/json")
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def log_message(self, *args):
        pass


if __name__ == "__main__":
    server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
    threading.Thread(target=server.serve_forever, daemon=True).start()
    for mode in ("json", "sse"):
        for arm in "AB":
            print(Path("/proc/pressure/cpu").read_text(), flush=True)
            output = f"/results/{mode}-{arm}.json"
            job = dict(URL=f"http://127.0.0.1:{server.server_port}", Model="mock",
                       Mode=mode, Output=output, Rate=10, Deadline=4, Seconds=20,
                       Input=128, Tokens=32, Concurrency=8)
            subprocess.run(["/perf", "-test.run", "^TestP1Replay$"], check=True,
                           env=dict(os.environ, P1_REPLAY=json.dumps(job)))
            rows = json.loads(Path(output).read_text())["Arrivals"]
            assert len(rows) == 200 and all(not x["Failed"] and x["OutputTokens"] == 32
                                           and x["Stream"] == (mode == "sse") for x in rows)
            print(mode, arm, "P99 ms", rank([x["Total"] for x in rows], .99)/1e6, flush=True)
    server.shutdown()
