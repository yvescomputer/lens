from __future__ import annotations

import asyncio
import logging

import fastapi
import pytest
from fastapi.responses import StreamingResponse
from fastapi.testclient import TestClient

import lens_logs
from lens_logs.asgi import LensMiddleware

PARENT = "00-4bf92f3577b34da6a3ce929d0e0e4736-00f067aa0ba902b7-01"


@pytest.fixture
def client(log):
    app = fastapi.FastAPI()
    app.add_middleware(LensMiddleware, client=log, skip=["/health"])

    @app.get("/orders/{order_id}")
    async def order(order_id: int, user: str = "ann"):
        lens_logs.bind(user_id=user)
        log.info("inside", order=order_id)
        return {"traceparent": lens_logs.traceparent()}

    @app.get("/sync")
    def sync():
        lens_logs.add_context(user_id="sync")
        logging.getLogger("t").warning("x")
        log.info("inside")

    @app.get("/fail")
    async def fail():
        raise ValueError("boom")

    @app.get("/gone")
    async def gone():
        raise fastapi.HTTPException(503, "later")

    @app.get("/stream")
    async def stream():
        async def body():
            for n in range(3):
                await asyncio.sleep(0.01)
                log.info("chunk", n=n)
                yield b"x"

        return StreamingResponse(body(), headers={"X-Trace-Id": "mine"})

    @app.get("/health")
    async def health():
        log.info("checked")

    @app.websocket("/ws")
    async def ws(socket: fastapi.WebSocket):
        await socket.accept()
        log.info("open")
        await socket.close()

    return TestClient(app, raise_server_exceptions=False)


def test_request_event_and_trace(server, log, client):
    headers = {"traceparent": PARENT, "X-Request-Id": "req-1"}
    reply = client.get("/orders/7?user=eve&code=hunter2", headers=headers)
    log.flush()
    inside, request = server.events
    assert request["message"] == request["name"] == "GET /orders/{order_id}"
    want = {"kind": "span", "level": "info", "method": "GET", "path": "/orders/7", "route": "/orders/{order_id}",
            "http_status": 200, "status": "ok", "user_id": "eve", "request_id": "req-1",
            "trace_id": PARENT[3:35], "parent_span_id": PARENT[36:52]}  # fmt: skip
    assert want.items() <= request.items()
    assert request["duration_ms"] > 0 and "hunter2" not in str(server.events)
    for key in ("trace_id", "span_id", "request_id"):
        assert inside[key] == request[key]
    assert reply.headers["x-trace-id"] == PARENT[3:35]
    assert reply.json()["traceparent"] == f"00-{request['trace_id']}-{request['span_id']}-01"


def test_new_ids_and_hostile_headers(server, log, client):
    client.get("/orders/1", headers={"X-Trace-Id": "a" * 32})
    client.get("/orders/1", headers={"X-Trace-Id": 'x" onload=', "X-Request-Id": "a b", "traceparent": "junk"})
    log.flush()
    first, second = (e for e in server.events if e.get("kind") == "span")
    assert first["trace_id"] == "a" * 32 and "parent_span_id" not in first
    assert len(second["trace_id"]) == 32 and second["request_id"] == second["span_id"]


def test_sync_endpoints_can_add_to_the_request(server, log, client):
    client.get("/sync")
    log.flush()
    assert [e["user_id"] for e in server.events] == ["sync", "sync"]


def test_failures(server, log, client):
    assert client.get("/fail").status_code == 500
    assert client.get("/gone").status_code == 503
    assert client.get("/missing").status_code == 404
    log.flush()
    fail, gone, missing = server.events
    assert (fail["level"], fail["http_status"], fail["status"]) == ("error", 500, "error")
    assert fail["error"]["type"] == "ValueError" and "in fail" in fail["error"]["stack"]
    assert (gone["level"], gone["http_status"]) == ("error", 503)
    assert (missing["level"], missing["http_status"], missing["message"]) == ("info", 404, "GET /missing")


def test_streaming_lasts_until_the_end_and_keeps_the_apps_header(server, log, client):
    reply = client.get("/stream")
    log.flush()
    *chunks, request = server.events
    assert [c["n"] for c in chunks] == [0, 1, 2]
    assert {c["trace_id"] for c in chunks} == {request["trace_id"]}
    assert request["duration_ms"] >= 30
    assert reply.headers.get_list("x-trace-id") == ["mine"]


def test_skip_and_websocket(server, log, client):
    client.get("/health")
    with client.websocket_connect("/ws"):
        pass
    log.flush()
    checked, opened, request = server.events
    assert checked["message"] == "checked" and checked["trace_id"] != opened["trace_id"]
    assert request["message"] == "WEBSOCKET /ws" and request["http_status"] == 101


def test_without_a_token_the_app_is_called_directly():
    called = []

    async def app(scope, receive, send):
        called.append((receive, send))

    asyncio.run(LensMiddleware(app, lens_logs.Lens(console=None))({"type": "http"}, 1, 2))
    assert called == [(1, 2)]


def test_concurrent_requests_do_not_mix(server, log):
    async def app(scope, receive, send):
        lens_logs.bind(n=scope["path"])
        await asyncio.sleep(0.001)
        log.info("inside", path_seen=scope["path"])
        await send({"type": "http.response.start", "status": 200, "headers": []})

    async def main():
        async def send(message):
            pass

        middleware = LensMiddleware(app, log)
        await asyncio.gather(
            *(
                middleware({"type": "http", "method": "GET", "path": f"/{n}", "headers": []}, None, send)
                for n in range(50)
            )
        )

    asyncio.run(main())
    log.flush()
    traces = {}
    for e in server.events:
        assert e["n"] == e.get("path_seen", e.get("path"))
        traces.setdefault(e["trace_id"], []).append(e["n"])
    assert len(traces) == 50 and all(len(v) == 2 and v[0] == v[1] for v in traces.values())
