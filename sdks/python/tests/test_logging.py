from __future__ import annotations

import io
import json
import logging
import logging.config
import logging.handlers
import queue
import sys

import pytest
import structlog as structlog_library

import lens_logs
from lens_logs.structlog import LensProcessor


@pytest.fixture
def logger(server, log):
    logger = logging.getLogger("app.db")
    handler = lens_logs.LensHandler(log)
    logger.addHandler(handler)
    logger.setLevel(1)
    yield logger
    logger.removeHandler(handler)
    logger.setLevel(logging.NOTSET)


def test_records_become_events(server, log, logger):
    logger.info("user %s signed in", "ann", extra={"user_id": 42, "token": "x", "level": "mine"})
    logger.log(5, "very fine")
    logger.critical("down", stack_info=True)
    try:
        raise ValueError("boom")
    except ValueError:
        logger.exception("failed")
    # Not through the logger, because pytest's own handler raises here.
    lens_logs.LensHandler(log).handle(logger.makeRecord("app.db", 20, __file__, 1, "%d", ("not a number",), None))
    with lens_logs.bind(request_id="r1"):
        logger.warning({"event": "from dict", "n": 1})
    log.flush()
    first, trace, fatal, failed, wrong, mapping = server.events
    assert first["message"] == "user ann signed in" and first["logger"] == "app.db"
    assert (first["user_id"], first["token"], first["field_level"]) == (42, "[redacted]", "mine")
    assert first["source"].startswith("test_logging.py:")
    assert set(first) == {
        "_id",
        "_time",
        "level",
        "message",
        "service",
        "logger",
        "source",
        "user_id",
        "token",
        "field_level",
    }
    assert trace["level"] == "trace"
    assert fatal["level"] == "fatal" and "test_logging.py" in fatal["stack"]
    assert (
        failed["level"] == "error"
        and failed["error"]["type"] == "ValueError"
        and "Traceback" in failed["error"]["stack"]
    )
    assert wrong["message"] == "%d ('not a number',)"
    assert (mapping["message"], mapping["n"], mapping["request_id"], mapping["level"]) == ("from dict", 1, "r1", "warn")


def test_exception_text_survives_a_queue_handler(server, log):
    waiting: queue.Queue = queue.Queue()
    logger = logging.getLogger("queued")
    logger.propagate = False
    logger.addHandler(logging.handlers.QueueHandler(waiting))
    listener = logging.handlers.QueueListener(waiting, lens_logs.LensHandler(log))
    listener.start()
    try:
        raise ValueError("boom")
    except ValueError:
        logger.exception("failed")
    listener.stop()
    log.flush()
    [event] = server.events
    assert "failed" in event["message"]


def test_configure_replaces_printing_handlers_and_keeps_others(server, capsys):
    root = logging.getLogger()
    printing = logging.StreamHandler(sys.stderr)
    other = logging.StreamHandler(io.StringIO())
    access = logging.getLogger("uvicorn.access")
    access.addHandler(logging.StreamHandler(sys.stdout))
    access.propagate = False
    root.addHandler(printing)
    root.addHandler(other)

    log = lens_logs.configure(token="t", url=server.url, service="api", console="json", level="INFO")
    assert printing not in root.handlers and other in root.handlers and not access.handlers
    assert lens_logs.get_client() is log
    logging.getLogger("x").info("one", extra={"n": 1})
    logging.getLogger("x").debug("hidden")
    access.info("GET /")
    log.info("direct")
    log.debug("hidden")
    log.flush()
    lines = [json.loads(line) for line in capsys.readouterr().out.splitlines()]
    assert [e["message"] for e in lines] == ["one", "GET /", "direct"]
    assert lines == server.events, "both outputs hold the same event"

    again = lens_logs.configure(service="api", console=None)
    assert sum(isinstance(h, lens_logs.LensHandler) for h in root.handlers) == 1
    assert lens_logs.get_client() is again
    root.removeHandler(other)
    log.close()


def test_dict_config(server, monkeypatch, capsys):
    monkeypatch.setenv("LENS_TOKEN", "t")
    monkeypatch.setenv("LENS_URL", server.url)
    config = {
        "version": 1,
        "disable_existing_loggers": False,
        "formatters": {"json": {"()": "lens_logs.JsonFormatter", "service": "api", "redact": ["ssn"]}},
        "handlers": {
            "console": {"class": "logging.StreamHandler", "formatter": "json", "stream": "ext://sys.stdout"},
            "lens": {"class": "lens_logs.LensHandler", "service": "api", "level": "WARNING"},
        },
        "loggers": {"configured": {"level": "INFO", "handlers": ["console", "lens"], "propagate": False}},
    }
    logging.config.dictConfig(config)
    logger = logging.getLogger("configured")
    logger.info("only printed", extra={"ssn": "1"})
    logger.warning("both")
    for handler in logger.handlers:
        handler.flush()
    printed = [json.loads(line) for line in capsys.readouterr().out.splitlines()]
    assert [(e["message"], e["service"]) for e in printed] == [("only printed", "api"), ("both", "api")]
    assert printed[0]["ssn"] == "[redacted]"
    assert [e["message"] for e in server.events] == ["both"]


def test_handler_without_a_token_is_silent(capsys):
    logger = logging.getLogger("silent")
    logger.propagate = False
    logger.addHandler(lens_logs.LensHandler())
    logger.warning("x")
    assert capsys.readouterr() == ("", "")


def test_structlog(server, log):
    rendered = []
    structlog_library.configure(
        processors=[
            structlog_library.contextvars.merge_contextvars,
            structlog_library.processors.add_log_level,
            structlog_library.processors.TimeStamper(fmt="iso"),
            LensProcessor(log),
            lambda _, __, event: rendered.append(dict(event)) or "",
        ],
        logger_factory=structlog_library.ReturnLoggerFactory(),
    )
    try:
        logger = structlog_library.get_logger().bind(component="db", api_key="x")
        with structlog_library.contextvars.bound_contextvars(request_id="r1"):
            logger.warning("slow query", ms=1900)
        try:
            raise ValueError("boom")
        except ValueError:
            logger.exception("failed")
    finally:
        structlog_library.reset_defaults()
    log.flush()
    slow, failed = server.events
    assert (slow["level"], slow["message"], slow["component"], slow["request_id"], slow["ms"]) == (
        "warn", "slow query", "db", "r1", 1900,
    )  # fmt: skip
    assert slow["api_key"] == "[redacted]" and "timestamp" not in slow and "event" not in slow
    assert failed["level"] == "error" and failed["error"]["message"] == "boom"
    assert rendered[0]["api_key"] == "x", "the event is passed on unchanged"


def test_structlog_on_top_of_logging(server, log, logger):
    formatter = structlog_library.stdlib.ProcessorFormatter
    structlog_library.configure(
        processors=[structlog_library.stdlib.add_log_level, formatter.wrap_for_formatter],
        logger_factory=structlog_library.stdlib.LoggerFactory(),
        wrapper_class=structlog_library.stdlib.BoundLogger,
    )
    try:
        structlog_library.get_logger("app.db").info("hello", n=1)
    finally:
        structlog_library.reset_defaults()
    log.flush()
    [event] = server.events
    assert (event["message"], event["n"], event["logger"]) == ("hello", 1, "app.db")
    assert not any(k.startswith("_") for k in event if k not in ("_id", "_time"))


def test_configure_leaves_a_silenced_server_logger_silent(server):
    access = logging.getLogger("uvicorn.access")  # what uvicorn --no-access-log does
    access.handlers, access.propagate = [], False
    try:
        log = lens_logs.configure(token="t", url=server.url, console=None)
        access.info("GET /?token=x")
        log.info("direct")
        log.flush()
        assert [e["message"] for e in server.events] == ["direct"]
    finally:
        access.propagate = True
