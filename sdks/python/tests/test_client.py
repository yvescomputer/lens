from __future__ import annotations

import asyncio
import json
import logging
import threading
import time

import pytest
from server import Server

import lens_logs
from lens_logs import Lens


def test_argument_forms(server, log):
    log.info("a", {"x": 1}, y=2)
    log.info("b", "text")
    try:
        raise ValueError("boom")
    except ValueError as error:
        log.error(error)
        log.exception("handled", order=7)
        log.warning("with", exc_info=True)
    log.info("no exception", exc_info=True)
    log.log(logging.CRITICAL, "c")
    log.log("warning", 12)
    log.flush()
    a, b, c, d, e, f, g, h = server.events
    assert (a["x"], a["y"], b["value"]) == (1, 2, "text")
    assert c["message"] == "boom" and c["error"]["type"] == "ValueError"
    assert d["level"] == "error" and d["order"] == 7 and "raise ValueError" in d["error"]["stack"]
    assert e["level"] == "warn" and e["error"]["message"] == "boom"
    assert "error" not in f and "exc_info" not in f
    assert g["level"] == "fatal"
    assert h["level"] == "warn" and h["message"] == "12"


def test_environment_and_arguments(server, monkeypatch):
    for key, value in {
        "TOKEN": "t1",
        "URL": server.url + "/",
        "DATASET": "a/b",
        "SERVICE": "s",
        "ENV": "e",
        "LEVEL": "WARNING",
    }.items():
        monkeypatch.setenv("LENS_" + key, value)
    with Lens(service="given", fields={"release": "abc", "password": "x"}) as log:
        log.info("hidden")
        log.warn("shown")
        assert not log.enabled("info") and log.enabled("error")
    [event] = server.events
    assert (event["service"], event["env"], event["release"], event["password"]) == ("given", "e", "abc", "[redacted]")
    assert server.requests[0].path == "/v1/ingest/a%2Fb"
    assert server.requests[0].headers["Authorization"] == "Bearer t1"


@pytest.mark.parametrize(
    "options",
    [{"url": "ftp://x"}, {"url": "example.com"}, {"url": "http://h:port"}, {"token": "a\nb"}, {"token": "tökén"}],
)
def test_bad_settings_warn_and_never_raise(options, capfd):
    log = Lens(**{"token": "secret-token", "console": None, **options})
    log.info("x")
    assert log.flush() and log.close()
    err = capfd.readouterr().err
    assert err.startswith("lens: ") and err.count("\n") == 1
    assert "secret-token" not in err and "tökén" not in err


def test_a_refusal_is_explained_in_the_words_of_the_server(capfd):
    quota = {"error": {"code": "quota_exceeded", "message": "The quota is used up.", "hint": "Wait until January."}}
    with Server([{"status": 403, "body": quota}, {"status": 401}]) as server:
        for _ in range(2):
            with Lens("lens_test", url=server.url) as log:
                log.info("x")
    first, second = capfd.readouterr().err.splitlines()
    assert "status 403. The quota is used up. Wait until January. They were dropped" in first
    assert "status 401. The token is not valid for this dataset" in second


def test_console(capsys):
    log = Lens(console="json", service="s")
    log.info("grüezi", n=1, password="x")
    log = Lens(console="pretty")
    try:
        raise ValueError("boom")
    except ValueError as error:
        log.error("failed", error, path="/a b", n=2)
    json_line, pretty, *stack = capsys.readouterr().out.splitlines()
    event = json.loads(json_line)
    assert (event["message"], event["n"], event["password"], event["service"]) == ("grüezi", 1, "[redacted]", "s")
    assert pretty.split(" ", 1)[1] == 'ERROR failed path="/a b" n=2'
    assert stack[-1] == "  ValueError: boom"


def test_auto_console_prints_only_without_a_token(server, capsys):
    Lens().info("local")
    with Lens("t", url=server.url) as log:
        log.info("remote")
    out = capsys.readouterr().out
    assert "local" in out and "remote" not in out


def test_unusable_stdout_is_ignored(monkeypatch, server):
    monkeypatch.setattr("sys.stdout", None)
    with Lens("t", url=server.url, console="json") as log:
        log.info("still sent")
    assert len(server.events) == 1


def test_inactive_client_starts_nothing_and_builds_nothing():
    class Loud:
        def __str__(self):
            raise AssertionError("built")

    before = threading.active_count()
    log = Lens(console=None)
    log.info(Loud(), {"x": Loud()})
    assert not log.enabled("fatal")
    assert threading.active_count() == before


def test_span(server, log):
    with lens_logs.bind(tenant="acme"), log.span("outer", {"n": 1}) as outer:
        log.info("inside")
        assert lens_logs.traceparent() == outer.traceparent
        with pytest.raises(ValueError), log.span("inner"):
            raise ValueError("boom")
        outer.set(rows=3)
    with log.span("remote", traceparent=outer.traceparent) as span:
        assert span.trace_id == outer.trace_id
    assert lens_logs.traceparent() is None
    log.flush()
    inside, inner, out, remote = server.events
    assert (inside["trace_id"], inside["span_id"]) == (outer.trace_id, outer.span_id)
    assert (out["kind"], out["name"], out["status"], out["n"], out["rows"]) == ("span", "outer", "ok", 1, 3)
    assert out["tenant"] == "acme" and out["duration_ms"] >= 0 and "parent_span_id" not in out
    assert (inner["level"], inner["status"], inner["parent_span_id"]) == ("error", "error", outer.span_id)
    assert inner["error"]["message"] == "boom"
    assert remote["parent_span_id"] == outer.span_id and "traceparent" not in remote


def test_context_follows_tasks_not_neighbours(server, log):
    async def job(n):
        lens_logs.bind(n=n)
        await asyncio.sleep(0.001 * (5 - n))
        log.info("job")
        await asyncio.to_thread(log.info, "thread")

    async def main():
        await asyncio.gather(*(job(n) for n in range(5)))
        assert lens_logs.context() == {}
        assert await log.aflush(5)
        await log.aclose()

    asyncio.run(main())
    assert sorted((e["message"], e["n"]) for e in server.events) == [
        (m, n) for m in ("job", "thread") for n in range(5)
    ]


def test_bind_unbind_add_context():
    lens_logs.bind({"a": 1}, b=2)
    with lens_logs.bind(a=3):
        lens_logs.add_context(c=4)
        assert lens_logs.context() == {"a": 3, "b": 2, "c": 4}
    assert lens_logs.context() == {"a": 1, "b": 2}
    lens_logs.unbind("a")
    assert lens_logs.context() == {"b": 2}
    lens_logs.unbind()
    lens_logs.add_context(d=1)
    assert lens_logs.context() == {"d": 1}


def test_opentelemetry_ids(server, log, monkeypatch):
    class Ids:
        trace_id, span_id, is_valid = 0xABC, 0xDEF, True

    class Api:
        @staticmethod
        def get_current_span():
            return type("Span", (), {"get_span_context": lambda self: Ids})()

    monkeypatch.setitem(__import__("sys").modules, "opentelemetry.trace", Api)
    log.info("x")
    log.flush()
    assert (server.events[0]["trace_id"], server.events[0]["span_id"]) == (f"{0xABC:032x}", f"{0xDEF:016x}")


def test_many_threads_lose_nothing_and_keep_their_order(server, log):
    def work(thread):
        for n in range(1000):
            log.info("m", thread=thread, n=n)

    threads = [threading.Thread(target=work, args=(t,)) for t in range(8)]
    for t in threads:
        t.start()
    for t in threads:
        t.join()
    assert log.flush(20)
    events = server.events
    assert len({e["_id"] for e in events}) == len(events) == 8000
    for t in range(8):
        assert [e["n"] for e in events if e["thread"] == t] == list(range(1000))


def test_logging_from_a_destructor_while_logging(server, log):
    class Noisy:
        def __del__(self):
            log.info("destroyed")

        def __str__(self):
            return "noisy"

    with log._core.transport._changed:  # as if the garbage collector ran inside push()
        noisy = Noisy()
        log.info("x", value=noisy)
        del noisy
    assert log.flush(5)
    assert len(server.events) == 2


def test_calls_are_quick_while_the_server_hangs():
    with Server([{"hang": True}]) as server:
        log = Lens("t", url=server.url, console=None, close_timeout=0.2)
        log.info("first")
        assert not log.flush(0.1)
        start = time.perf_counter()
        for _ in range(12_000):
            log.info("x")
        assert (time.perf_counter() - start) < 3
        assert len(log._core.transport._queue) == 10_000
        assert not log.close()


def test_a_child_shares_the_connection_and_close_is_final(server, log):
    child = log.child(a=1).child({"b": 2})
    child.info("x")
    child.close()
    log.info("late")
    assert log.flush() and log.close()
    assert [(e["a"], e["b"]) for e in server.accepted] == [(1, 2)]
