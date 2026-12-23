"""The bridge from the standard `logging` module."""

from __future__ import annotations

import logging
import sys
import threading
from collections.abc import Iterable, Mapping
from typing import Any

from . import _console
from ._client import LEVELS, Console, Core, Lens, exception_of, level_name
from ._encode import UNSERIALIZABLE, _json

# Everything else on a record came in through `extra`.
_STANDARD = frozenset(logging.makeLogRecord({}).__dict__) | {
    "message", "asctime", "taskName",
    "color_message",  # uvicorn's copy of the message with terminal colors
    "_logger", "_name", "_record", "_from_structlog",
}  # fmt: skip

SERVERS = (
    "uvicorn",
    "uvicorn.error",
    "uvicorn.access",
    "gunicorn.error",
    "gunicorn.access",
    "hypercorn.error",
    "hypercorn.access",
)


def record_fields(record: logging.LogRecord) -> tuple[str, dict[str, Any]]:
    """The message and the fields of a log record."""
    fields = {k: v for k, v in record.__dict__.items() if k not in _STANDARD}
    if isinstance(record.msg, Mapping):  # logger.info({"event": ..., ...}), and structlog on top of logging
        fields = {**record.msg, **fields}
        message = next((str(fields.pop(k)) for k in ("event", "message", "msg") if k in fields), "")
        for key in ("level", "timestamp", "_record", "_from_structlog"):
            fields.pop(key, None)
    else:
        try:
            message = record.getMessage()
        except Exception:  # wrong % arguments: the text is still worth having
            try:
                message = f"{record.msg} {record.args!r}"
            except Exception:
                message = UNSERIALIZABLE
    fields["logger"] = record.name
    fields["source"] = f"{record.filename}:{record.lineno}"
    error = exception_of(record.exc_info) or exception_of(fields.pop("exc_info", None))
    if error is not None:
        fields.setdefault("error", error)
    elif record.exc_text:  # the record crossed a process and lost its exception
        fields.setdefault("error", {"message": record.exc_text.rpartition("\n")[2], "stack": record.exc_text})
    if record.stack_info:
        fields["stack"] = record.stack_info
    return message, fields


class LensHandler(logging.Handler):
    """Sends log records to Lens. Everything passed as `extra` becomes a field.

    Takes a Lens, or the options of one. Without a token it does nothing, because the app's other handlers print.
    """

    def __init__(self, client: Lens | None = None, level: int | str = logging.NOTSET, **options: Any) -> None:
        super().__init__(level)
        self.client = client if client is not None else Lens(**dict[str, Any](console=None) | options)

    def emit(self, record: logging.LogRecord) -> None:
        core = self.client._core
        if not core.active:
            return
        try:
            message, fields = record_fields(record)
            core.record(level_name(record.levelno), message, fields, self.client._bound, record.created)
        except Exception:
            self.handleError(record)

    def flush(self) -> None:
        transport = self.client._core.transport
        if transport:
            transport.flush(transport.close_timeout)


class JsonFormatter(logging.Formatter):
    """One JSON object per line, the same events that LensHandler sends. For any handler of the standard library."""

    def __init__(
        self,
        *,
        service: str | None = None,
        env: str | None = None,
        redact: Iterable[str] | bool = (),
        fields: Mapping[str, Any] | None = None,
    ) -> None:
        super().__init__()
        self._core = Core("", None, None, service, env, None, None, redact, fields, 1, 1, 1, 1, 1)

    def format(self, record: logging.LogRecord) -> str:
        message, fields = record_fields(record)
        event = self._core.event(level_name(record.levelno), message, fields, None, record.created)
        return _json(event)


_default: Lens | None = None
_making = threading.Lock()


def get_client() -> Lens:
    """The Lens that configure() made, or one from the LENS_* variables."""
    global _default
    if _default is None:
        with _making:
            if _default is None:
                _default = Lens()
    return _default


def configure(
    *,
    level: int | str = "info",
    console: Console = "auto",
    **options: Any,
) -> Lens:
    """Sets up `logging` for the whole program: every logger prints to stdout and, with a token, goes to Lens.

    `console` is "json", "pretty", None for no local output, or "auto": pretty on a terminal, else json.
    The other options are those of Lens. Handlers that already print to the terminal are replaced, others stay, and the
    loggers of uvicorn, gunicorn and hypercorn are included. `level` applies to loggers that have no level of their own.
    """
    global _default
    if console == "auto":
        console = "pretty" if _console.is_terminal() else "json"
    client = Lens(level=level, console=console, **options)
    root = logging.getLogger()
    for name in ("", *SERVERS):
        logger = logging.getLogger(name) if name else root
        if name and not logger.handlers and not logger.propagate:
            continue  # turned off, for example by uvicorn's --no-access-log
        for handler in list(logger.handlers):
            if isinstance(handler, LensHandler) or (console and _prints(handler)):
                logger.removeHandler(handler)
        if name:
            logger.propagate = True
    root.addHandler(LensHandler(client))
    root.setLevel(LEVELS[level_name(level)])
    _default = client
    return client


def _prints(handler: logging.Handler) -> bool:
    terminal = (sys.stdout, sys.stderr, sys.__stdout__, sys.__stderr__)
    return isinstance(handler, logging.StreamHandler) and any(handler.stream is s for s in terminal if s is not None)
