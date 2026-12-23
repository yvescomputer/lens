"""Turns any Python value into plain JSON data: sizes and depth limited, secrets redacted, nothing raised."""

from __future__ import annotations

import dataclasses
import json
import math
import numbers
import os
import re
import traceback
from collections import deque
from collections.abc import Iterable, Mapping
from datetime import date, datetime, time, timedelta, timezone
from enum import Enum
from time import time as now
from typing import Any

MAX_EVENT = 1_000_000
MAX_STRING = 65_536
CUT_STRING = 65_000
MAX_DEPTH = 10
MAX_CAUSES = 5
MAX_WORK = 50_000  # values per event, so that one huge list cannot block an event loop
REDACTED = "[redacted]"
UNSERIALIZABLE = "[unserializable]"
TOO_BIG = "[too big]"

RESERVED = frozenset(("_id", "_time", "level", "message"))
CORE = ("_id", "_time", "level", "message", "service", "env", "trace_id", "span_id")

_SECRET = re.compile(r"password|passwd|secret|token|authorization|cookie|api[-_]?key|private[-_]?key|credit[-_]?card")
_COUNTER = re.compile(r"tokens|token[-_]?(?:count|usage|limit|budget)")
_DIGITS = re.compile(r"[0-9]+(?:\.[0-9]+)?")
_KEEP, _REDACT, _COUNT = range(3)

_MIN_INT, _MAX_INT = -(2**63), 2**64 - 1

_json = json.JSONEncoder(ensure_ascii=False, check_circular=False, separators=(",", ":")).encode


def new_id(at: float | None = None) -> str:
    """32 hex characters: milliseconds since the epoch, then 80 random bits."""
    return f"{int((now() if at is None else at) * 1000):012x}{os.urandom(10).hex()}"


def rfc3339(value: datetime) -> str:
    return value.astimezone(timezone.utc).replace(tzinfo=None).isoformat() + "Z"


def timestamp(at: float) -> str:
    return datetime.fromtimestamp(at, timezone.utc).replace(tzinfo=None).isoformat(timespec="microseconds") + "Z"


def text(value: str) -> str:
    # A character takes at most 4 bytes, so short strings need no counting.
    if len(value) * 4 <= MAX_STRING:
        return value
    raw = value.encode("utf-8", "replace")
    if len(raw) <= MAX_STRING:
        return value
    return f"{raw[:CUT_STRING].decode('utf-8', 'ignore')}... [cut, {len(raw)} bytes]"


def serialise(event: dict[str, Any]) -> bytes:
    """One line of JSON. Lone surrogates, which UTF-8 cannot hold, become question marks."""
    line = _json(event).encode("utf-8", "replace")
    if len(line) <= MAX_EVENT:
        return line
    core = {k: event[k] for k in CORE if type(event.get(k)) is str}
    return _json({**core, "lens_truncated": True, "lens_bytes": len(line)}).encode("utf-8", "replace")


class Walk(set[int]):
    """The ids of the containers that are open right now, and how many more values the event may have."""

    left = MAX_WORK


class Encoder:
    """`redact` lists extra keys to redact. False turns redaction off."""

    def __init__(self, redact: Iterable[str] | bool = ()) -> None:
        self._on = redact is not False
        extra: Iterable[str] = () if isinstance(redact, bool) else (redact,) if isinstance(redact, str) else redact
        self._extra = frozenset(k.lower() for k in extra)
        self._verdicts: dict[str, int] = {}

    def fields(self, fields: Mapping[Any, Any]) -> dict[str, Any]:
        """The top level of an event: never raises, and never touches the event's own keys."""
        out: dict[str, Any] = {}
        held = Walk()
        for key, value in list(fields.items()):
            try:
                name = key if type(key) is str else str(key)
                if name in RESERVED:
                    name = "field_" + name
                out[name] = self._member(name, value, 1, held)
            except Exception:
                out[key if type(key) is str else UNSERIALIZABLE] = UNSERIALIZABLE
        return out

    def _verdict(self, key: str) -> int:
        verdict = self._verdicts.get(key)
        if verdict is None:
            lower = key.lower()
            if not self._on:
                verdict = _KEEP
            elif lower in self._extra:
                verdict = _REDACT
            elif not _SECRET.search(lower):
                verdict = _KEEP
            else:
                verdict = _REDACT if _SECRET.search(_COUNTER.sub("", lower)) else _COUNT
            if len(self._verdicts) >= 4096:  # keys can come from user input
                self._verdicts.clear()
            self._verdicts[key] = verdict
        return verdict

    def _member(self, key: str, value: Any, depth: int, held: Walk) -> Any:
        verdict = self._verdict(key)
        if verdict == _KEEP:
            return self.value(value, depth, held)
        if verdict == _REDACT:
            return REDACTED
        plain = self.value(value, depth, held)
        if type(plain) is list or (type(plain) is str and not _DIGITS.fullmatch(plain)):
            return REDACTED
        return plain

    def value(self, value: Any, depth: int, held: Walk) -> Any:
        """`depth` is the depth of the container that holds the value, `held` the ids of the open containers."""
        kind = type(value)
        held.left -= 1
        if kind is str:
            held.left -= len(value) >> 7
            return text(value)
        if value is None or kind is bool:
            return value
        if kind is int and _MIN_INT <= value <= _MAX_INT:
            return value
        if kind is float:
            if math.isfinite(value):
                return value
            return "NaN" if value != value else "Infinity" if value > 0 else "-Infinity"
        if kind is dict or kind is list or kind is tuple:
            return self._container(value, depth, held)
        try:
            return self._other(value, depth, held)
        except Exception:
            return UNSERIALIZABLE

    def _container(self, value: Any, depth: int, held: Walk) -> Any:
        if depth >= MAX_DEPTH:
            return "[too deep]"
        ref = id(value)
        if ref in held:
            return "[circular]"
        held.add(ref)
        try:
            if isinstance(value, BaseException):
                return self._error(value, depth + 1, held)
            if isinstance(value, Mapping):
                out = {}
                for k, v in list(value.items()):  # a copy, another thread may be adding keys
                    name = k if type(k) is str else str(k)
                    if held.left <= 0:
                        out[name] = TOO_BIG
                        break
                    out[name] = self._member(name, v, depth + 1, held)
                return out
            items = []
            for v in list(value):
                if held.left <= 0:
                    items.append(TOO_BIG)
                    break
                items.append(self.value(v, depth + 1, held))
            return items
        finally:
            held.discard(ref)

    def _other(self, value: Any, depth: int, held: Walk) -> Any:
        if isinstance(value, Enum):
            return self.value(value.value, depth, held)
        if isinstance(value, str):
            return text(str.__str__(value))
        if isinstance(value, (bytes, bytearray, memoryview)):
            return f"[{value.nbytes if isinstance(value, memoryview) else len(value)} bytes]"
        if isinstance(value, datetime):
            return rfc3339(value)
        if isinstance(value, (date, time)):
            return value.isoformat()
        if isinstance(value, timedelta):
            return value.total_seconds()
        if isinstance(value, numbers.Integral):  # also numpy integers
            number = int(value)
            return number if _MIN_INT <= number <= _MAX_INT else str(number)
        if isinstance(value, numbers.Real) and not isinstance(value, numbers.Rational):
            return self.value(float(value), depth, held)
        if isinstance(value, tuple) and hasattr(value, "_asdict"):
            return self.value(value._asdict(), depth, held)
        if isinstance(value, (BaseException, Mapping, list, tuple, set, frozenset, deque)):
            return self._container(value, depth, held)
        kind = type(value)
        if dataclasses.is_dataclass(kind):
            # repr=False is how a dataclass marks a field that should not be printed.
            plain = {f.name: getattr(value, f.name) for f in dataclasses.fields(kind) if f.repr and f.name[0] != "_"}
            return self._object(value, plain, depth, held)
        if callable(getattr(kind, "model_dump", None)):  # pydantic
            plain = value.model_dump()
            if isinstance(plain, Mapping):
                return self._object(value, plain, depth, held)
        return text(str(value))

    def _object(self, value: Any, plain: Any, depth: int, held: Walk) -> Any:
        ref = id(value)
        if ref in held:
            return "[circular]"
        held.add(ref)
        try:
            return self._container(plain, depth, held)
        finally:
            held.discard(ref)

    def _error(self, error: BaseException, depth: int, held: Walk, causes: int = 0) -> dict[str, Any]:
        out: dict[str, Any] = {"type": type_name(type(error))}
        try:
            out["message"] = text(str(error))
        except Exception:
            out["message"] = UNSERIALIZABLE
        try:
            stack = traceback.format_exception(type(error), error, error.__traceback__, chain=False)
            out["stack"] = text("".join(stack).rstrip())
        except Exception:
            out["stack"] = UNSERIALIZABLE
        cause = error.__cause__ if error.__cause__ is not None or error.__suppress_context__ else error.__context__
        if cause is not None and causes < MAX_CAUSES:
            if depth >= MAX_DEPTH:
                out["cause"] = "[too deep]"
            elif id(cause) in held:
                out["cause"] = "[circular]"
            else:
                held.add(id(cause))
                out["cause"] = self._error(cause, depth + 1, held, causes + 1)
                held.discard(id(cause))
        return out


def type_name(kind: type) -> str:
    return kind.__qualname__ if kind.__module__ == "builtins" else f"{kind.__module__}.{kind.__qualname__}"
