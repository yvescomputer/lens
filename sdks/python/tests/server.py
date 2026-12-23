"""A fake ingest server that answers from a script and remembers what it saw."""

from __future__ import annotations

import gzip
import json
import socket
import struct
import threading
import time
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from typing import Any


class Request:
    def __init__(self, method: str, path: str, headers: dict[str, str], body: bytes) -> None:
        self.at = time.monotonic()
        self.method, self.path, self.headers = method, path, headers
        self.text = gzip.decompress(body)
        self.events: list[dict[str, Any]] = [json.loads(line) for line in self.text.split(b"\n") if line]
        self.status = 0


class Server:
    def __init__(self, answers: list[dict[str, Any]] | None = None) -> None:
        self.answers = answers or [{"status": 200}]
        self.requests: list[Request] = []
        self.connections = 0
        self.changed = threading.Condition()
        self.stopped = threading.Event()
        fake = self

        class Handler(BaseHTTPRequestHandler):
            protocol_version = "HTTP/1.1"

            def setup(self) -> None:
                super().setup()
                with fake.changed:
                    fake.connections += 1

            def do_POST(self) -> None:
                body = self.rfile.read(int(self.headers["Content-Length"]))
                request = Request(self.command, self.path, dict(self.headers.items()), body)
                with fake.changed:
                    answer = fake.answers[min(len(fake.requests), len(fake.answers) - 1)]
                    fake.requests.append(request)
                    if not answer.get("reset") and not answer.get("hang"):
                        request.status = answer["status"]
                    fake.changed.notify_all()
                if answer.get("hang"):
                    fake.stopped.wait()
                if answer.get("hang") or answer.get("reset"):
                    self.close_connection = True
                    self.connection.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
                    return
                default = (
                    {"ingested": len(request.events), "failed": 0, "failures": []} if answer["status"] == 200 else {}
                )
                reply = json.dumps(answer.get("body", default)).encode()
                self.send_response(answer["status"])
                for name, value in answer.get("headers", {}).items():
                    self.send_header(name, value)
                self.send_header("Content-Length", str(len(reply)))
                self.end_headers()
                self.wfile.write(reply)

            def log_message(self, *args: object) -> None:
                pass

        class Quiet(ThreadingHTTPServer):
            daemon_threads = True
            request_queue_size = 64

            def handle_error(self, *args: object) -> None:
                pass

        self.http = Quiet(("127.0.0.1", 0), Handler)
        self.url = f"http://127.0.0.1:{self.http.server_port}"
        threading.Thread(target=self.http.serve_forever, kwargs={"poll_interval": 0.02}, daemon=True).start()

    def __enter__(self) -> Server:
        return self

    def __exit__(self, *args: object) -> None:
        self.stopped.set()
        self.http.shutdown()
        self.http.server_close()

    @property
    def accepted(self) -> list[dict[str, Any]]:
        """Every event answered with 200, in order."""
        return [e for r in list(self.requests) if r.status == 200 for e in r.events]

    @property
    def events(self) -> list[dict[str, Any]]:
        return [e for e in self.accepted if e["message"] != "lens.dropped"]

    @property
    def dropped(self) -> int:
        return sum(e["dropped"] for e in self.accepted if e["message"] == "lens.dropped")

    def wait(self, count: int, timeout: float = 5) -> list[dict[str, Any]]:
        with self.changed:
            assert self.changed.wait_for(lambda: len(self.events) >= count, timeout), (
                f"got {len(self.events)} of {count}"
            )
        return self.events
