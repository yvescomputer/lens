"""python tests/load.py: 100,000 events through the real pipeline to a server in another process.

First paced like a very busy app, where nothing may be lost, then as fast as Python can, where the queue may overflow
but every event must be accounted for."""

from __future__ import annotations

import logging
import multiprocessing
import threading
import time
from multiprocessing.connection import Connection

from server import Server

import lens_logs

TOTAL = 100_000
THREADS = 4
EXTRA = {
    "method": "GET",
    "path": "/api/users",
    "http_status": 200,
    "duration_ms": 12.5,
    "user": {"id": 42, "plan": "pro"},
}


def serve(pipe: Connection) -> None:
    with Server() as server:
        pipe.send(server.url)
        while pipe.recv() != "stop":
            events = server.events
            pipe.send((len({e["_id"] for e in events}), len(events), server.dropped, len(server.requests)))
            server.requests.clear()


def measure(pipe: Connection, url: str, name: str, per_second: float | None) -> bool:
    log = lens_logs.Lens("lens_test_token", url=url, service="load", console=None, close_timeout=30)
    logger = logging.getLogger(name)
    logger.propagate = False
    logger.setLevel(logging.INFO)
    logger.addHandler(lens_logs.LensHandler(log))
    spent: list[list[float]] = [[] for _ in range(THREADS)]
    began = time.perf_counter()

    def work(times: list[float]) -> None:
        for n in range(TOTAL // THREADS):
            start = time.perf_counter()
            logger.info("request finished", extra=EXTRA)
            times.append(time.perf_counter() - start)
            if per_second:
                ahead = began + n * THREADS / per_second - time.perf_counter()
                if ahead > 0.001:
                    time.sleep(ahead)

    threads = [threading.Thread(target=work, args=(times,)) for times in spent]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    logged = time.perf_counter()
    log.close()
    drained = time.perf_counter()
    pipe.send("count")
    unique, received, dropped, requests = pipe.recv()
    times = sorted(t for part in spent for t in part)
    print(
        f"{name}: {TOTAL / (logged - began):,.0f} events/s, call p50 {times[TOTAL // 2] * 1e6:.0f} us, "
        f"p99 {times[TOTAL * 99 // 100] * 1e6:.0f} us, max {times[-1] * 1e3:.1f} ms, "
        f"drained in {drained - logged:.2f} s, {requests} requests, delivered {unique}, dropped {dropped}"
    )
    return unique == received and unique + dropped == TOTAL and (per_second is None or dropped == 0)


def unconfigured() -> None:
    log = lens_logs.Lens("", console=None)
    start = time.perf_counter()
    for _ in range(1_000_000):
        log.info("request finished", EXTRA)
    print(f"without token and console: {(time.perf_counter() - start) * 1000:.0f} ns per call")


if __name__ == "__main__":
    ours, theirs = multiprocessing.Pipe()
    server = multiprocessing.get_context("spawn").Process(target=serve, args=(theirs,), daemon=True)
    server.start()
    url = ours.recv()
    ok = [measure(ours, url, "paced", 10_000), measure(ours, url, "burst", None)]
    unconfigured()
    ours.send("stop")
    server.join()
    raise SystemExit(0 if all(ok) else 1)
