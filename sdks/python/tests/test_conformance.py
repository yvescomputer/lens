"""The cases every Lens SDK runs: sdks/conformance/cases.json."""

from __future__ import annotations

import contextlib
import json
import re
import time
from datetime import datetime
from pathlib import Path
from typing import Any

import pytest
from server import Server

import lens_logs
from lens_logs._encode import Encoder

FILE = Path(__file__).parents[2] / "conformance" / "cases.json"
if not FILE.exists():
    pytest.skip("cases.json is only in the repository", allow_module_level=True)
CASES = json.loads(FILE.read_text("utf-8"))


def by_name(key: str) -> Any:
    return pytest.mark.parametrize("case", CASES[key], ids=lambda c: c.get("name") or c.get("header") or "empty")


class DemoError(Exception):
    pass


class Throws:
    def __str__(self) -> str:
        raise RuntimeError("no")

    __repr__ = __str__


def build(value: Any) -> Any:
    if isinstance(value, list):
        return [build(v) for v in value]
    if not isinstance(value, dict):
        return value
    kind = value.get("$type")
    if kind is None:
        return {k: build(v) for k, v in value.items()}
    if kind == "error":
        assert value["name"] == "DemoError"
        try:
            raise DemoError(value["message"]) from build(value.get("cause"))
        except DemoError as error:
            return error
    if kind == "circular":
        node: dict[str, Any] = {"id": value["id"]}
        node["self"] = node
        return node
    if kind == "shared":
        item = build(value["value"])
        return [item, item]
    if kind in ("nan", "inf", "-inf"):
        return float(kind)
    if kind == "date":
        return datetime.fromisoformat(value["value"].replace("Z", "+00:00"))
    if kind == "bytes":
        return b"x" * value["size"]
    if kind == "throws":
        return Throws()
    if kind == "repeat":
        return value["value"] * value["count"] + value.get("suffix", "")
    if kind == "list":
        return [build(value["value"])] * value["count"]
    if kind == "nest":
        nested: Any = value.get("leaf", 1)
        for _ in range(value["depth"]):
            nested = {"n": nested}
        return nested
    raise AssertionError(f"unknown $type {kind}")


MISSING = object()


def compare(got: Any, want: Any, at: str = "event") -> None:
    if isinstance(want, dict) and "$match" in want:
        kind = want["$match"]
        if kind == "type_name":
            assert got == want["value"] or re.search(rf"[.:\\/$]{re.escape(want['value'])}$", got), at
        elif kind == "stack":
            assert isinstance(got, str) and "DemoError" in got, at
        elif kind == "time":
            a, b = (datetime.fromisoformat(t.replace("Z", "+00:00")) for t in (got, want["value"]))
            assert abs((a - b).total_seconds()) < 0.001, at
        elif kind == "number":
            assert want["min"] <= got <= want["max"], at
        else:
            raise AssertionError(f"unknown $match {kind}")
    elif isinstance(want, dict) and "$type" not in want:
        assert isinstance(got, dict), at
        assert set(got) == set(want), at
        for key in want:
            compare(got[key], want[key], f"{at}.{key}")
    elif isinstance(want, list):
        assert isinstance(got, list) and len(got) == len(want), at
        for i, (g, w) in enumerate(zip(got, want, strict=True)):
            compare(g, w, f"{at}[{i}]")
    else:
        want = build(want)
        assert got == want and isinstance(got, bool) == isinstance(want, bool), at


def make(case: dict[str, Any], server: Server) -> lens_logs.Lens:
    config = {**CASES["defaults"], **case.get("config", {})}
    options: dict[str, Any] = {"url": server.url, "console": None}
    for key, value in config.items():
        name, scale = (key[:-3], 1000) if key.endswith("_ms") else (key, None)
        options[name] = value / scale if scale else value
    return lens_logs.Lens(**options)


def check_form(event: dict[str, Any]) -> None:
    assert re.fullmatch(r"[0-9A-Za-z_-]{16,64}", event["_id"])
    assert re.fullmatch(r"\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d\.\d{3,}Z", event["_time"])
    assert abs(datetime.fromisoformat(event["_time"].replace("Z", "+00:00")).timestamp() - time.time()) < 60


@by_name("events")
def test_events(case: dict[str, Any]) -> None:
    known = {"context", "error_argument", "error_cause", "circular", "shared", "nonfinite", "date", "bytes", "throws"}
    assert set(case.get("requires", [])) <= known
    with Server() as server:
        log = make(case, server)
        for call in case["calls"]:
            with contextlib.ExitStack() as stack:
                for fields in call.get("context", []):
                    stack.enter_context(lens_logs.bind(build(fields)))
                logger = log
                for fields in call.get("with", []):
                    logger = logger.child(build(fields))
                getattr(logger, call["level"])(build(call["message"]), build(call.get("fields")))
        log.flush()
        log.close()
        events = server.accepted
    assert len(events) == len(case["expect"])
    assert len({e["_id"] for e in events}) == len(events)
    for event, want in zip(events, case["expect"], strict=True):
        check_form(event)
        compare({k: v for k, v in event.items() if k not in ("_id", "_time")}, want)


def test_redaction_keys() -> None:
    keys = CASES["redaction_keys"]
    got = Encoder().fields({k: 1 for k in keys["redacted"] + keys["kept"]})
    assert [k for k, v in got.items() if v == "[redacted]"] == keys["redacted"]
    assert [k for k, v in got.items() if v == 1] == keys["kept"]


@by_name("traceparent")
def test_traceparent(case: dict[str, Any]) -> None:
    trace = lens_logs.parse_traceparent(case["header"])
    if case.get("invalid"):
        assert trace is None
    else:
        assert trace == lens_logs.TraceContext(case["trace_id"], case["span_id"], case["sampled"])


@by_name("transport")
def test_transport(case: dict[str, Any], capfd: pytest.CaptureFixture[str]) -> None:
    expect = case["expect"]
    with Server(case.get("server")) as server:
        log = make(case, server)
        sent = 0
        for step in case["steps"]:
            start = time.monotonic()
            for _ in range(step.get("log", 0)):
                log.info("m", {"n": sent, **({"pad": "a" * step["size"]} if "size" in step else {})})
                sent += 1
            if step.get("flush"):
                log.flush()
            if step.get("close"):
                log.close()
            if "wait_delivered" in step:
                server.wait(step["wait_delivered"], step["within_ms"] / 1000)
            if "within_ms" in step:
                assert time.monotonic() - start <= step["within_ms"] / 1000
        log.close()

    requests = server.requests
    if "requests" in expect:
        assert len(requests) == expect["requests"]
    assert len(requests) >= expect.get("min_requests", 0)
    assert [e["n"] for e in server.events] == list(range(*expect["delivered"]))
    assert server.dropped == expect.get("dropped", 0)
    for event in server.accepted:
        if event["message"] == "lens.dropped":
            check_form(event)
            assert (event["level"], event["service"], event["env"]) == ("warn", "conformance", "test")
    for request in requests:
        assert len([e for e in request.events if e["message"] != "lens.dropped"]) <= expect.get(
            "max_batch_events", 500 * 2
        )
        assert len(request.text) <= expect.get("max_batch_bytes", 1 << 20)
    if expect.get("same_ids"):
        assert len({tuple(e["_id"] for e in r.events) for r in requests}) == 1
    if "min_gap_ms" in expect:
        assert (requests[1].at - requests[0].at) * 1000 >= expect["min_gap_ms"]
    if expect.get("headers"):
        for r in requests:
            assert (r.method, r.path) == ("POST", "/v1/ingest/app")
            assert r.headers["Authorization"] == "Bearer lens_test_token"
            assert r.headers["Content-Type"] == "application/x-ndjson"
            assert r.headers["Content-Encoding"] == "gzip"
            assert r.headers["User-Agent"] == f"lens-python/{lens_logs.__version__}"
    err = capfd.readouterr().err
    if "warnings" in expect:
        assert len([line for line in err.splitlines() if line.startswith("lens:")]) == expect["warnings"]
    assert "lens_test_token" not in err
