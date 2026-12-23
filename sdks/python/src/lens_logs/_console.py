"""Local output: one JSON line per event, or a line for people."""

from __future__ import annotations

import os
import sys
from typing import Any

from ._encode import _json

_COLORS = {"trace": "2", "debug": "2", "info": "0", "warn": "33", "error": "31", "fatal": "31;1"}


def is_terminal() -> bool:
    try:
        return sys.stdout.isatty()
    except Exception:  # None or closed
        return False


def pretty(event: dict[str, Any], color: bool = False) -> str:
    rest = {k: v for k, v in event.items() if k not in ("_id", "_time", "level", "message", "service", "env", "error")}
    level = event["level"]
    label = f"{level.upper():<5}"
    if color:
        label = f"\x1b[{_COLORS[level]}m{label}\x1b[0m"
    parts = [event["_time"][11:23], label, event["message"]]
    for key, value in rest.items():
        plain = type(value) is str and value != "" and not any(c.isspace() or c == '"' for c in value)
        parts.append(f"{key}={value if plain else _json(value)}")
    line = " ".join(parts)
    error = event.get("error")
    if isinstance(error, dict):
        while isinstance(error, dict):
            line += "\n  " + str(error.get("stack") or f"{error.get('type')}: {error.get('message')}").replace(
                "\n", "\n  "
            )
            error = error.get("cause")
    elif error is not None:
        line += f" error={_json(error)}"
    return line


def write(line: str) -> None:
    """One write per line, so that lines of several threads and processes do not mix."""
    out = sys.stdout
    try:
        out.write(line + "\n")
        out.flush()
    except UnicodeEncodeError:
        out.write(line.encode("ascii", "backslashreplace").decode() + "\n")
        out.flush()


def write_event(event: dict[str, Any], style: str) -> None:
    try:
        if style == "json":
            write(_json(event))
        else:
            write(pretty(event, color=is_terminal() and "NO_COLOR" not in os.environ))
    except Exception:
        pass  # stdout is closed or gone
