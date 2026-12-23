"""structlog processor. Put it after your own processors and before the renderer:

structlog.configure(processors=[merge_contextvars, LensProcessor(), ConsoleRenderer()])
"""

from __future__ import annotations

from collections.abc import MutableMapping
from typing import Any

from ._client import Lens, exception_of, level_name
from ._handler import get_client

_DROP = ("level", "timestamp", "_record", "_from_structlog")


class LensProcessor:
    """Sends each event to Lens and passes it on unchanged. Without a client it uses the one from configure()."""

    def __init__(self, client: Lens | None = None) -> None:
        self._client = client

    def __call__(self, logger: Any, method: str, event: MutableMapping[str, Any]) -> MutableMapping[str, Any]:
        client = self._client or get_client()
        core = client._core
        if core.active:
            try:
                fields = {k: v for k, v in event.items() if k not in _DROP}
                level = "error" if method == "exception" else level_name(event.get("level") or method)
                error = exception_of(fields.pop("exc_info", None))
                if error is not None:
                    fields.setdefault("error", error)
                message = fields.pop("event", "")
                core.record(level, message, fields, client._bound)
            except Exception:
                pass
        return event
