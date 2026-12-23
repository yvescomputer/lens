import logging
import os

import pytest
from server import Server

import lens_logs
from lens_logs import _handler


@pytest.fixture(autouse=True)
def clean(monkeypatch):
    for name in list(os.environ):
        if name.startswith("LENS_") or name.lower().endswith("_proxy"):
            monkeypatch.delenv(name)
    root = logging.getLogger()
    handlers, level = list(root.handlers), root.level
    yield
    lens_logs.unbind()
    root.handlers[:] = handlers
    root.setLevel(level)
    if _handler._default:
        _handler._default.close(0)
        _handler._default = None


@pytest.fixture
def server():
    with Server() as fake:
        yield fake


@pytest.fixture
def log(server):
    with lens_logs.Lens("lens_test_token", url=server.url, dataset="app", service="svc", console=None) as client:
        yield client
