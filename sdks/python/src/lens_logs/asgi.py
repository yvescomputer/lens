"""ASGI middleware for FastAPI, Starlette and every other ASGI framework."""

from __future__ import annotations

import asyncio
import re
from collections.abc import Awaitable, Callable, Iterable, MutableMapping
from time import perf_counter, time
from typing import Any

from ._client import LEVELS, Lens
from ._context import Scope, TraceContext, current, new_span_id, new_trace_id, parse_traceparent
from ._handler import get_client

_Message = MutableMapping[str, Any]
_Receive = Callable[[], Awaitable[_Message]]
_Send = Callable[[_Message], Awaitable[None]]
_App = Callable[[_Message, _Receive, _Send], Awaitable[None]]

_ID = re.compile(r"[\w:.-]{1,128}", re.ASCII)
_TRACE_ID = re.compile(r"[0-9a-f]{32}")


class LensMiddleware:
    """Logs one event per request and adds trace_id, span_id and request_id to every event logged while it runs.

    The trace continues from an incoming `traceparent` or `X-Trace-Id` header and goes back in `X-Trace-Id`.
    Query strings are not logged, because they often hold secrets. Requests to `skip` paths are not logged themselves.
    Without a client it uses the one from configure().
    """

    def __init__(self, app: _App, client: Lens | None = None, *, skip: Iterable[str] = ()) -> None:
        self.app = app
        self._client = client
        self._skip = frozenset((skip,) if isinstance(skip, str) else skip)

    async def __call__(self, scope: _Message, receive: _Receive, send: _Send) -> None:
        client = self._client or get_client()
        if not client._core.active:
            return await self.app(scope, receive, send)
        if scope["type"] == "lifespan":
            return await self.app(scope, receive, _flush_at_shutdown(client, send))
        if scope["type"] not in ("http", "websocket"):
            return await self.app(scope, receive, send)

        headers = {bytes(k).lower(): bytes(v).decode("latin-1") for k, v in reversed(list(scope.get("headers") or ()))}
        parent = parse_traceparent(headers.get(b"traceparent"))
        given = headers.get(b"x-trace-id", "")
        trace_id = parent.trace_id if parent else given if _TRACE_ID.fullmatch(given) else new_trace_id()
        trace = TraceContext(trace_id, new_span_id())
        given = headers.get(b"x-request-id", "")
        request_id = given if _ID.fullmatch(given) else trace.span_id
        ids = {"request_id": request_id, "trace_id": trace_id, "span_id": trace.span_id}

        status = 0

        async def reply(message: _Message) -> None:
            nonlocal status
            if message["type"] in ("http.response.start", "websocket.http.response.start"):
                status = message["status"]
                sent = list(message.get("headers") or ())
                if not any(bytes(k).lower() == b"x-trace-id" for k, _ in sent):
                    message = {**message, "headers": [*sent, (b"x-trace-id", trace_id.encode())]}
            elif message["type"] == "websocket.accept":
                status = 101
            await send(message)

        at, start = time(), perf_counter()
        error: BaseException | None = None
        cancelled = False
        fields = Scope({**(before.raw if (before := current.get()) else {}), **ids})
        token = current.set(fields)
        try:
            await self.app(scope, receive, reply)
        except asyncio.CancelledError:
            cancelled = True
            raise
        except BaseException as err:
            error = err
            raise
        finally:
            inner = current.get()
            try:
                current.reset(token)
            except ValueError:
                current.set(before)
            path = str(scope.get("path", ""))
            if path not in self._skip:
                method = str(scope.get("method") or "WEBSOCKET")
                route = getattr(scope.get("route"), "path", None)
                failed = error is not None or status >= 500
                event: dict[str, Any] = {
                    **(inner or fields).raw,  # with what the app bound on the way, such as the user id
                    **fields.raw,
                    **ids,
                    "kind": "span",
                    "name": f"{method} {route or path}",
                    "method": method,
                    "path": path,
                    "http_status": status or (500 if error is not None else None),
                    "duration_ms": round((perf_counter() - start) * 1000, 3),
                    "status": "cancelled" if cancelled else "error" if failed else "ok",
                }
                if route:
                    event["route"] = route
                if parent:
                    event["parent_span_id"] = parent.span_id
                if error is not None:
                    event["error"] = error
                level = "error" if failed else "info"
                if LEVELS[level] >= client._core.minimum:
                    client._core.record(level, event["name"], event, client._bound, at)


def _flush_at_shutdown(client: Lens, send: _Send) -> _Send:
    """uvicorn ends by raising the signal that stopped it, and then Python runs no exit code. So this is the time to
    flush, and the server's last few lines are sent one by one."""
    transport = client._core.transport

    async def forward(message: _Message) -> None:
        if transport and message["type"].startswith("lifespan."):
            ending = message["type"].startswith("lifespan.shutdown.")
            transport.ending = ending and await client.aflush(transport.close_timeout)
        await send(message)

    return forward
