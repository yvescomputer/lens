"""Fields that follow the current task or thread, and W3C trace context."""

from __future__ import annotations

import os
import re
import sys
from collections.abc import Mapping
from contextvars import ContextVar, Token
from dataclasses import dataclass
from types import TracebackType
from typing import Any

from ._encode import Encoder


class Scope:
    """Fields shared by many events. Their plain form is computed once per encoder, not once per event."""

    __slots__ = ("raw", "_plain", "_by")

    def __init__(self, raw: dict[str, Any]) -> None:
        self.raw = raw
        self._plain: dict[str, Any] = {}
        self._by: Encoder | None = None

    def add(self, fields: Mapping[str, Any]) -> None:
        self.raw = {**self.raw, **fields}
        self._by = None

    def encoded(self, encoder: Encoder) -> dict[str, Any]:
        if self._by is encoder:
            return self._plain
        raw = self.raw
        plain = encoder.fields(raw)
        if raw is self.raw:  # else another thread added fields meanwhile
            self._plain, self._by = plain, encoder
        return plain


current: ContextVar[Scope | None] = ContextVar("lens_logs", default=None)


class Binding:
    """Returned by bind(). Leaving its `with` block restores the fields from before."""

    def __init__(self, token: Token[Scope | None], before: Scope | None) -> None:
        self._token = token
        self._before = before

    def __enter__(self) -> None:
        return None

    def __exit__(self, kind: type[BaseException] | None, error: BaseException | None, tb: TracebackType | None) -> None:
        try:
            current.reset(self._token)
        except (ValueError, RuntimeError):  # left in another context, as generators can
            current.set(self._before)


def bind(fields: Mapping[str, Any] | None = None, /, **more: Any) -> Binding:
    """Adds fields to every event of the current task or thread, from now on or for the length of a `with` block."""
    before = current.get()
    scope = Scope({**(before.raw if before else {}), **(fields or {}), **more})
    return Binding(current.set(scope), before)


def add_context(fields: Mapping[str, Any] | None = None, /, **more: Any) -> None:
    """Adds fields to the scope that is already open, for example the user id to the request that LensMiddleware
    opened. Unlike bind(), this also works from a sync endpoint, which runs in another thread."""
    scope = current.get()
    if scope is None:
        bind(fields, **more)
    else:
        scope.add({**(fields or {}), **more})


def unbind(*keys: str) -> None:
    """Removes these fields from the current task or thread, or all of them."""
    scope = current.get()
    if scope is not None:
        current.set(Scope({k: v for k, v in scope.raw.items() if k not in keys}) if keys else None)


def context() -> dict[str, Any]:
    """A copy of the fields bound to the current task or thread."""
    scope = current.get()
    return dict(scope.raw) if scope else {}


_TRACEPARENT = re.compile(r"([0-9a-f]{2})-([0-9a-f]{32})-([0-9a-f]{16})-([0-9a-f]{2})(-.*)?")


@dataclass(frozen=True)
class TraceContext:
    trace_id: str
    span_id: str
    sampled: bool = True

    @property
    def traceparent(self) -> str:
        """The header value that continues this trace in another service."""
        return f"00-{self.trace_id}-{self.span_id}-{'01' if self.sampled else '00'}"


def parse_traceparent(header: str | None) -> TraceContext | None:
    """Reads a W3C traceparent header. None when it is missing or malformed."""
    match = _TRACEPARENT.fullmatch(header.strip()) if isinstance(header, str) else None
    if not match:
        return None
    version, trace_id, span_id, flags, rest = match.groups()
    if version == "ff" or (version == "00" and rest) or not trace_id.strip("0") or not span_id.strip("0"):
        return None
    return TraceContext(trace_id, span_id, bool(int(flags, 16) & 1))


def new_trace_id() -> str:
    return os.urandom(16).hex()


def new_span_id() -> str:
    return os.urandom(8).hex()


def otel_trace() -> TraceContext | None:
    """The active OpenTelemetry span, if the app uses OpenTelemetry."""
    api = sys.modules.get("opentelemetry.trace")
    if api is None:
        return None
    try:
        ids = api.get_current_span().get_span_context()
        return TraceContext(f"{ids.trace_id:032x}", f"{ids.span_id:016x}") if ids.is_valid else None
    except Exception:
        return None


def current_trace(*scopes: Scope | None) -> TraceContext | None:
    for scope in (current.get(), *scopes):
        if scope:
            trace_id, span_id = scope.raw.get("trace_id"), scope.raw.get("span_id")
            if isinstance(trace_id, str) and isinstance(span_id, str):
                return TraceContext(trace_id, span_id)
    return otel_trace()


def traceparent() -> str | None:
    """The `traceparent` header for an outgoing request, when there is a current trace."""
    trace = current_trace()
    return trace.traceparent if trace else None
