"""Structured logging for Lens. See https://github.com/yvescomputer/lens/tree/main/sdks/python"""

from ._client import Lens, Span
from ._context import TraceContext, add_context, bind, context, parse_traceparent, traceparent, unbind
from ._handler import JsonFormatter, LensHandler, configure, get_client
from ._version import __version__

__all__ = [
    "JsonFormatter",
    "Lens",
    "LensHandler",
    "Span",
    "TraceContext",
    "__version__",
    "add_context",
    "bind",
    "configure",
    "context",
    "get_client",
    "parse_traceparent",
    "traceparent",
    "unbind",
]
