"""The Lens client: the public logging calls."""

from __future__ import annotations

import asyncio
import os
import sys
from collections.abc import Iterable, Iterator, Mapping
from contextlib import contextmanager
from time import perf_counter, time
from types import TracebackType
from typing import Any, Literal

from . import _console
from ._context import Scope, TraceContext, bind, current, current_trace, new_span_id, new_trace_id, otel_trace
from ._context import parse_traceparent as _parse
from ._encode import UNSERIALIZABLE, Encoder, new_id, serialise, text, timestamp
from ._transport import Transport, warn

Console = Literal["auto", "json", "pretty"] | None

LEVELS = {"trace": 5, "debug": 10, "info": 20, "warn": 30, "error": 40, "fatal": 50}
_ALIASES = {"warning": "warn", "critical": "fatal", "notset": "trace"}
DEFAULT_URL = "https://lens.yves.computer"


def level_name(level: int | str) -> str:
    """`logging` numbers and names to Lens levels. Anything unknown is info."""
    if isinstance(level, int):
        return next((name for name in reversed(LEVELS) if level >= LEVELS[name]), "trace")
    name = str(level).strip().lower()
    name = _ALIASES.get(name, name)
    return name if name in LEVELS else "info"


class Core:
    """Shared by a Lens and its children."""

    def __init__(
        self,
        token: str | None,
        dataset: str | None,
        url: str | None,
        service: str | None,
        env: str | None,
        level: int | str | None,
        console: Console,
        redact: Iterable[str] | bool,
        fields: Mapping[str, Any] | None,
        flush_interval: float,
        max_batch_events: int,
        max_queue: int,
        retry_base: float,
        close_timeout: float,
    ) -> None:
        self.encoder = Encoder(redact)
        self.head: dict[str, Any] = {}
        for key, given, variable in (("service", service, "LENS_SERVICE"), ("env", env, "LENS_ENV")):
            value = given if given is not None else os.environ.get(variable)
            if value:
                self.head[key] = text(str(value))
        self.base = {**self.head, **self.encoder.fields(fields or {})}
        self.minimum = LEVELS[level_name(level if level is not None else os.environ.get("LENS_LEVEL") or "trace")]
        self.transport: Transport | None = None

        token = (token if token is not None else os.environ.get("LENS_TOKEN", "")).strip()
        url = (url or os.environ.get("LENS_URL") or DEFAULT_URL).strip()
        if token:
            try:
                if not url.startswith(("https://", "http://")):
                    raise ValueError("the url must start with https:// or http://")
                if not (token.isascii() and token.isprintable()) or " " in token:
                    raise ValueError("the token has characters that no token has")
                self.transport = Transport(
                    url=url,
                    token=token,
                    dataset=dataset or os.environ.get("LENS_DATASET") or "default",
                    report=self.report,
                    interval=flush_interval,
                    max_batch=max(1, max_batch_events),
                    max_queue=max(1, max_queue),
                    retry_base=retry_base,
                    close_timeout=close_timeout,
                )
            except ValueError as error:
                warn(f"{error}. Nothing will be sent.")
        if console == "auto":
            console = None if self.transport else "pretty" if _console.is_terminal() else "json"
        self.console: Literal["json", "pretty"] | None = console
        self.active = self.transport is not None or console is not None

    def report(self, dropped: int) -> bytes:
        at = time()
        event = {"_id": new_id(at), "_time": timestamp(at), "level": "warn", "message": "lens.dropped"}
        return serialise({**event, **self.head, "dropped": dropped})

    def event(
        self, level: str, message: object, fields: Mapping[Any, Any] | None, bound: Scope | None, at: float | None
    ) -> dict[str, Any]:
        if at is None:
            at = time()
        try:
            line = text(message if type(message) is str else str(message))
        except Exception:
            line = UNSERIALIZABLE
        event = {"_id": new_id(at), "_time": timestamp(at), "level": level, "message": line, **self.base}
        scope = current.get()
        if scope is not None:
            event.update(scope.encoded(self.encoder))
        if bound is not None:
            event.update(bound.encoded(self.encoder))
        if fields:
            event.update(self.encoder.fields(fields))
        if "trace_id" not in event and "opentelemetry.trace" in sys.modules:
            trace = otel_trace()
            if trace:
                event["trace_id"], event["span_id"] = trace.trace_id, trace.span_id
        return event

    def record(
        self,
        level: str,
        message: object,
        fields: Mapping[Any, Any] | None = None,
        bound: Scope | None = None,
        at: float | None = None,
    ) -> None:
        """Never raises, whatever it is given."""
        if not self.active:
            return
        try:
            event = self.event(level, message, fields, bound, at)
            if self.console is not None:
                _console.write_event(event, self.console)
            if self.transport is not None:
                self.transport.push(serialise(event))
        except Exception:
            pass


def merge(fields: object, more: Mapping[str, Any]) -> dict[Any, Any]:
    """The arguments of a log call as one mapping."""
    out: dict[Any, Any]
    if fields is None:
        out = {}
    elif isinstance(fields, BaseException):
        out = {"error": fields}
    elif isinstance(fields, Mapping):
        out = dict(fields)
    else:
        out = {"value": fields}
    out.update(more)
    if "exc_info" in out:  # as in the logging module
        error = exception_of(out.pop("exc_info"))
        if error is not None:
            out.setdefault("error", error)
    return out


def exception_of(exc_info: object) -> BaseException | None:
    if isinstance(exc_info, BaseException):
        return exc_info
    if isinstance(exc_info, tuple):
        return exc_info[1] if len(exc_info) == 3 and isinstance(exc_info[1], BaseException) else None
    return sys.exc_info()[1] if exc_info else None


class Span:
    """Handed to the `with` block of Lens.span()."""

    def __init__(self, trace: TraceContext, fields: dict[str, Any]) -> None:
        self.trace_id = trace.trace_id
        self.span_id = trace.span_id
        self.traceparent = trace.traceparent
        self._fields = fields

    def set(self, fields: Mapping[str, Any] | None = None, /, **more: Any) -> None:
        """Adds fields to the span event."""
        self._fields.update(fields or {}, **more)


class Lens:
    """Sends structured events to Lens from a background thread. Make one per process and keep it.

    Arguments that are left out come from LENS_TOKEN, LENS_DATASET, LENS_URL, LENS_SERVICE, LENS_ENV and LENS_LEVEL.
    Without a token nothing is sent. `console` prints events to stdout: "json", "pretty", None for never, or "auto",
    which prints only when there is no token. `redact` lists more keys to redact, False turns redaction off.
    Times are in seconds.
    """

    def __init__(
        self,
        token: str | None = None,
        *,
        dataset: str | None = None,
        url: str | None = None,
        service: str | None = None,
        env: str | None = None,
        level: int | str | None = None,
        console: Console = "auto",
        redact: Iterable[str] | bool = (),
        fields: Mapping[str, Any] | None = None,
        flush_interval: float = 1.0,
        max_batch_events: int = 500,
        max_queue: int = 10_000,
        retry_base: float = 0.5,
        close_timeout: float = 5.0,
    ) -> None:
        self._bound: Scope | None = None
        self._core = Core(
            token, dataset, url, service, env, level, console, redact, fields,
            flush_interval, max_batch_events, max_queue, retry_base, close_timeout,
        )  # fmt: skip

    def _log(self, level: str, message: object, fields: object, more: Mapping[str, Any]) -> None:
        core = self._core
        if not core.active or LEVELS[level] < core.minimum:
            return
        try:
            if isinstance(message, BaseException) and fields is None:
                fields = message
            merged = merge(fields, more) if fields is not None or more else None
        except Exception:
            merged = {"fields": UNSERIALIZABLE}
        core.record(level, message, merged, self._bound)

    # `fields` is a mapping, or an exception, which lands under `error`. Keyword arguments are fields too.

    def trace(self, message: object, fields: object = None, /, **more: Any) -> None:
        self._log("trace", message, fields, more)

    def debug(self, message: object, fields: object = None, /, **more: Any) -> None:
        self._log("debug", message, fields, more)

    def info(self, message: object, fields: object = None, /, **more: Any) -> None:
        self._log("info", message, fields, more)

    def warn(self, message: object, fields: object = None, /, **more: Any) -> None:
        self._log("warn", message, fields, more)

    warning = warn

    def error(self, message: object, fields: object = None, /, **more: Any) -> None:
        self._log("error", message, fields, more)

    def exception(self, message: object, fields: object = None, /, **more: Any) -> None:
        """error() with the exception that is being handled."""
        self._log("error", message, fields, {"exc_info": True, **more})

    def fatal(self, message: object, fields: object = None, /, **more: Any) -> None:
        """Logs at the highest level. It does not end the program."""
        self._log("fatal", message, fields, more)

    def log(self, level: int | str, message: object, fields: object = None, /, **more: Any) -> None:
        self._log(level_name(level), message, fields, more)

    def enabled(self, level: int | str) -> bool:
        """True when an event of this level would go anywhere. Guard expensive field building with it."""
        return self._core.active and LEVELS[level_name(level)] >= self._core.minimum

    def child(self, fields: Mapping[str, Any] | None = None, /, **more: Any) -> Lens:
        """A logger that adds these fields to every event."""
        child = object.__new__(type(self))
        child._core = self._core
        child._bound = Scope({**(self._bound.raw if self._bound else {}), **(fields or {}), **more})
        return child

    @contextmanager
    def span(self, name: str, fields: Mapping[str, Any] | None = None, /, **more: Any) -> Iterator[Span]:
        """Times a block and records one event with `kind: "span"`. Events inside carry its trace and span id.
        A `traceparent` field continues the trace of a caller."""
        extra: dict[str, Any] = {**(fields or {}), **more}
        parent = _parse(extra.pop("traceparent", None)) or current_trace(self._bound)
        trace = TraceContext(parent.trace_id if parent else new_trace_id(), new_span_id())
        ids = {"trace_id": trace.trace_id, "span_id": trace.span_id}
        at, start = time(), perf_counter()
        error: BaseException | None = None
        try:
            with bind(ids):
                yield Span(trace, extra)
        except (GeneratorExit, asyncio.CancelledError):
            extra.setdefault("status", "cancelled")
            raise
        except BaseException as err:
            error = err
            raise
        finally:
            event = {"status": "ok" if error is None else "error", **extra, **ids, "kind": "span", "name": name}
            event["duration_ms"] = round((perf_counter() - start) * 1000, 3)
            if error is not None:
                event["error"] = error
            if parent:
                event["parent_span_id"] = parent.span_id
            level = "error" if event["status"] == "error" else "info"
            if self.enabled(level):
                self._core.record(level, name, event, self._bound, at)

    def flush(self, timeout: float | None = None) -> bool:
        """Waits until everything logged so far is delivered or dropped. False when `timeout` seconds ran out."""
        transport = self._core.transport
        return transport.flush(timeout) if transport else True

    def close(self, timeout: float | None = None) -> bool:
        """Flushes with a deadline (default 5 s) and stops. Later events are ignored. Runs at exit by itself."""
        transport = self._core.transport
        return transport.close(timeout) if transport else True

    async def aflush(self, timeout: float | None = None) -> bool:
        """flush() without blocking the event loop."""
        return await asyncio.to_thread(self.flush, timeout)

    async def aclose(self, timeout: float | None = None) -> bool:
        """close() without blocking the event loop."""
        return await asyncio.to_thread(self.close, timeout)

    def __enter__(self) -> Lens:
        return self

    def __exit__(self, kind: type[BaseException] | None, error: BaseException | None, tb: TracebackType | None) -> None:
        self.close()
