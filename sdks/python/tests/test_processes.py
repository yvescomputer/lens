"""Exit, fork and connection behaviour, each in real processes."""

from __future__ import annotations

import os
import signal
import socket
import subprocess
import sys
import textwrap
import threading
import time

import pytest
from server import Server

from lens_logs import Lens

unix = pytest.mark.skipif(not hasattr(os, "fork"), reason="needs fork")


def start(code: str, server: Server, *args: str, **env: str) -> subprocess.Popen[str]:
    env = {**os.environ, "LENS_TOKEN": "t", "LENS_URL": server.url, "PYTHONWARNINGS": "ignore", **env}
    command = [sys.executable, *(args or ("-c", textwrap.dedent(code)))]
    return subprocess.Popen(command, env=env, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)


def run(code: str, server: Server, **env: str) -> str:
    process = start(code, server, **env)
    out, err = process.communicate(timeout=30)
    assert process.returncode == 0, err
    return out + err


def messages(server: Server) -> list[str]:
    return sorted(e["message"] for e in server.events)


def test_exit_sends_what_is_queued(server):
    run(
        """
        import atexit, logging, lens_logs
        atexit.register(lambda: logging.getLogger("late").warning("from atexit"))
        lens_logs.configure(console=None)
        logging.getLogger("x").info("last words")
        """,
        server,
    )
    assert messages(server) == ["from atexit", "last words"]


def test_an_uncaught_exception_still_flushes(server):
    process = start("import lens_logs\nlens_logs.Lens().info('before')\nraise SystemExit(3)", server)
    process.communicate(timeout=30)
    assert process.returncode == 3 and messages(server) == ["before"]


def test_first_event_during_exit_without_a_thread(server):
    """Python 3.12 and later refuse to start threads by then."""
    run(
        """
        import atexit, lens_logs
        log = None
        atexit.register(lambda: (log.info("only"), log.flush(5)))
        log = lens_logs.Lens()
        """,
        server,
    )
    assert messages(server) == ["only"]


def test_exit_with_a_dead_server_is_bounded():
    with socket.socket() as unused:
        unused.bind(("127.0.0.1", 0))
        code = """
            import logging, lens_logs
            lens_logs.configure(console=None, close_timeout=0.5)
            logging.info("x")
            lens_logs.Lens(close_timeout=0.5).info("y")
        """
        with Server() as server:
            began = time.monotonic()
            out = run(code, server, LENS_URL=f"http://127.0.0.1:{unused.getsockname()[1]}")
        assert time.monotonic() - began < 3
        assert "Traceback" not in out and out.count("lens:") <= 2


@unix
def test_fork_sends_nothing_twice(server):
    run(
        """
        import os, lens_logs
        log = lens_logs.Lens(flush_interval=60)
        log.info("parent before")
        for n in range(3):
            if os.fork() == 0:
                log.info(f"child {n}")
                raise SystemExit
        for _ in range(3):
            os.wait()
        log.info("parent after")
        """,
        server,
    )
    assert messages(server) == ["child 0", "child 1", "child 2", "parent after", "parent before"]


@unix
def test_fork_while_other_threads_log(server):
    run(
        """
        import os, threading, lens_logs
        log = lens_logs.Lens()
        going = True
        def noise():
            while going:
                log.info("noise")
        threads = [threading.Thread(target=noise) for _ in range(4)]
        for t in threads: t.start()
        children = []
        for n in range(20):
            pid = os.fork()
            if pid == 0:
                log.info("child")
                os._exit(0 if log.flush(10) else 1)
            children.append(pid)
        codes = [os.waitpid(pid, 0)[1] for pid in children]
        going = False
        for t in threads: t.join()
        assert codes == [0] * 20, codes
        """,
        server,
    )
    assert messages(server).count("child") == 20


@pytest.mark.parametrize("method", [pytest.param("fork", marks=unix), "spawn", pytest.param("forkserver", marks=unix)])
def test_multiprocessing(server, method, tmp_path):
    script = tmp_path / "main.py"
    script.write_text(
        textwrap.dedent(
            f"""
            import multiprocessing, lens_logs
            log = lens_logs.Lens(flush_interval=60)
            def work(n):
                log.info(f"child {{n}}")
            if __name__ == "__main__":
                log.info("parent")
                context = multiprocessing.get_context("{method}")
                jobs = [context.Process(target=work, args=(n,)) for n in range(2)]
                for job in jobs: job.start()
                for job in jobs: job.join()
                with context.Pool(1) as pool:
                    pool.map(work, [2])
                    pool.close()
                    pool.join()
            """
        )
    )
    process = start("", server, str(script))
    _, err = process.communicate(timeout=30)
    assert process.returncode == 0, err
    assert messages(server) == ["child 0", "child 1", "child 2", "parent"]


APP = """
import logging, os, lens_logs
from lens_logs.asgi import LensMiddleware
from fastapi import FastAPI

lens_logs.configure(console="json", flush_interval=60)
logging.getLogger("app").info("loaded", extra={"pid": os.getpid()})
app = FastAPI()
app.add_middleware(LensMiddleware)

@app.get("/")
def index():
    logging.getLogger("app").info("index", extra={"pid": os.getpid()})
    return {}
"""

WSGI = """
import logging, os, lens_logs
lens_logs.configure(console=None, flush_interval=60)
logging.getLogger("app").info("loaded", extra={"pid": os.getpid()})

def app(environ, start_response):
    logging.getLogger("app").info("index", extra={"pid": os.getpid()})
    start_response("200 OK", [])
    return [b""]
"""


def free_port() -> int:
    with socket.socket() as s:
        s.bind(("127.0.0.1", 0))
        return s.getsockname()[1]


def get(port: int, path: str = "/") -> None:
    import http.client

    for _ in range(100):
        try:
            connection = http.client.HTTPConnection("127.0.0.1", port, timeout=5)
            connection.request("GET", path)
            assert connection.getresponse().status == 200
            return
        except ConnectionError:
            time.sleep(0.1)
    raise AssertionError("the app did not start")


@unix
def test_uvicorn_flushes_on_sigterm(server, tmp_path):
    (tmp_path / "main.py").write_text(APP)
    port = free_port()
    process = start("", server, "-m", "uvicorn", "--app-dir", str(tmp_path), "--port", str(port), "main:app")
    try:
        get(port)
    finally:
        process.send_signal(signal.SIGTERM)
        out, err = process.communicate(timeout=30)
    seen = messages(server)
    assert {"loaded", "index", "GET /", "Application startup complete."} <= set(seen), out + err
    assert "Finished server process" in " ".join(seen), "uvicorn's own last lines arrive too"
    assert len(out.splitlines()) == len(seen), "every event is printed once"


@unix
def test_gunicorn_with_preload_flushes_every_worker(server, tmp_path):
    (tmp_path / "main.py").write_text(WSGI)
    port = free_port()
    args = ("--chdir", str(tmp_path), "--preload", "-w", "2", "-b", f"127.0.0.1:{port}", "main:app")
    process = start("", server, "-m", "gunicorn", *args)
    try:
        for _ in range(20):
            get(port)
    finally:
        process.send_signal(signal.SIGTERM)
        _, err = process.communicate(timeout=30)
    app = [e for e in server.events if e["logger"] == "app"]
    assert [e["message"] for e in app if e["message"] == "loaded"] == ["loaded"], err
    assert sum(e["message"] == "index" for e in app) == 20
    loaded = next(e["pid"] for e in app if e["message"] == "loaded")
    assert loaded not in {e["pid"] for e in app if e["message"] == "index"}


def test_one_connection_is_reused_and_a_stale_one_replaced_without_backoff(server):
    with Lens("t", url=server.url, console=None, retry_base=30) as log:
        for n in range(3):
            log.info("m", n=n)
            assert log.flush(5)
        assert server.connections == 1
        # The server drops the idle connection, as every server does after a while.
        connection = log._core.transport._connection
        socket.socket.shutdown(connection.sock, socket.SHUT_RDWR)
        log.info("m", n=3)
        assert log.flush(2)
    assert [e["n"] for e in server.events] == [0, 1, 2, 3]
    assert server.connections == 2


def test_http_proxy(server, monkeypatch):
    monkeypatch.setenv("http_proxy", server.url.replace("http://", "http://user:pass@"))
    monkeypatch.setenv("no_proxy", "")
    with Lens("t", url="http://lens.example.com", console=None) as log:
        log.info("x")
    assert server.requests[0].path == "http://lens.example.com/v1/ingest/default"
    assert server.requests[0].headers["Proxy-Authorization"].startswith("Basic ")


def test_redirects_are_not_followed(capfd):
    answers = [{"status": 307, "headers": {"Location": "http://127.0.0.1:1/"}}]
    with Server(answers) as server, Lens("t", url=server.url, console=None) as log:
        log.info("x")
    assert len(server.requests) == 1
    assert "redirected" in capfd.readouterr().err


def test_rejected_events_are_reported_once(capfd):
    body = {"ingested": 0, "failed": 1, "failures": [{"index": 0, "error": "too old"}]}
    with Server([{"status": 200, "body": body}]) as server, Lens("t", url=server.url, console=None) as log:
        for _ in range(2):
            log.info("x")
            log.flush()
    assert capfd.readouterr().err == "lens: the server rejected 1 events: too old\n"


def test_close_from_two_threads(server):
    log = Lens("t", url=server.url, console=None)
    log.info("x")
    results: list[bool] = []
    threads = [threading.Thread(target=lambda: results.append(log.close())) for _ in range(2)]
    for t in threads:
        t.start()
    for t in threads:
        t.join(5)
    assert results == [True, True] and len(server.events) == 1


def test_the_sender_imports_nothing(server):
    """A fork during an import in another thread leaves the import lock held in the child."""
    out = run(
        """
        import sys, lens_logs
        log = lens_logs.Lens(retry_base=0.01)
        tls = lens_logs.Lens(url="https://127.0.0.1:1", retry_base=0.01)
        before = set(sys.modules)
        for client in (log, tls):
            client.info("x")
            client.flush()
        print("new:", sorted(set(sys.modules) - before))
        """,
        server,
    )
    assert "new: []" in out


def test_exactly_five_tries():
    with Server([{"status": 500}]) as server, Lens("t", url=server.url, console=None, retry_base=0.001) as log:
        log.info("x")
        assert log.flush(5)
        assert len(server.requests) == 5
