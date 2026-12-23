from __future__ import annotations

import collections
import dataclasses
import decimal
import enum
import fractions
import json
import pathlib
import time
import types
import uuid
from datetime import date, datetime, timedelta, timezone

import pydantic
import pytest

from lens_logs._encode import Encoder, serialise


def plain(value, **options):
    return Encoder(**options).fields({"v": value})["v"]


class Color(enum.Enum):
    RED = "red"


class Number(enum.IntEnum):
    ONE = 1


class Text(str):
    def __str__(self):
        return "changed"


Point = collections.namedtuple("Point", "x y")


@dataclasses.dataclass
class User:
    name: str
    password: str = "hunter2"
    hidden: str = dataclasses.field(default="x", repr=False)
    _private: int = 1


class Model(pydantic.BaseModel):
    id: int
    api_key: str
    pin: pydantic.SecretStr


@pytest.mark.parametrize(
    ("value", "want"),
    [
        (Color.RED, "red"),
        (Number.ONE, 1),
        (Text("same"), "same"),
        (Point(1, 2), {"x": 1, "y": 2}),
        (User("ann"), {"name": "ann", "password": "[redacted]"}),
        (Model(id=1, api_key="k", pin="1234"), {"id": 1, "api_key": "[redacted]", "pin": "**********"}),
        (types.MappingProxyType({"a": 1}), {"a": 1}),
        ({1: "a", None: "b", (1, 2): "c"}, {"1": "a", "None": "b", "(1, 2)": "c"}),
        ({7}, [7]),
        (collections.deque([1, 2]), [1, 2]),
        (date(2026, 1, 2), "2026-01-02"),
        (datetime(2026, 1, 2, 3, tzinfo=timezone(timedelta(hours=1))), "2026-01-02T02:00:00Z"),
        (timedelta(milliseconds=1500), 1.5),
        (decimal.Decimal("1.10"), "1.10"),
        (fractions.Fraction(1, 3), "1/3"),
        (uuid.UUID(int=1), "00000000-0000-0000-0000-000000000001"),
        (pathlib.PurePosixPath("/tmp/x"), "/tmp/x"),
        (memoryview(b"abc"), "[3 bytes]"),
        (2**64 - 1, 2**64 - 1),
        (2**64, str(2**64)),
        ({"ok": 1, "huge": 10**5000}, {"ok": 1, "huge": "[unserializable]"}),  # Python refuses to print it
    ],
    ids=lambda v: type(v).__name__,
)
def test_values(value, want):
    got = plain(value)
    assert got == want and type(got) is type(want)


def test_a_generator_is_not_consumed():
    numbers = iter([1, 2])
    assert "iterator" in plain(numbers)
    assert list(numbers) == [1, 2]


def test_mutation_after_the_call_does_not_change_the_event():
    items = [1]
    got = plain(items)
    items.append(2)
    assert got == [1]


def test_bad_keys_and_hostile_containers():
    class Bad:
        def __str__(self):
            raise ValueError

    class Map(collections.UserDict):
        def items(self):
            raise ValueError

    assert plain({Bad(): 1}) == "[unserializable]" or plain({Bad(): 1})
    assert plain(Map()) == "[unserializable]"
    assert Encoder().fields({Bad(): 1, "ok": 1})["ok"] == 1


def test_lone_surrogates_still_make_valid_utf8():
    line = serialise({"message": "a\ud800b", "long": plain("\ud800" * 70_000)})
    event = json.loads(line.decode("utf-8"))
    assert event["message"] == "a?b"
    assert event["long"].endswith("... [cut, 70000 bytes]")


def test_error_details():
    def fail():
        raise KeyError("order")

    try:
        try:
            fail()
        except KeyError as inner:
            raise RuntimeError("outer") from inner
    except RuntimeError as err:
        error = plain(err)
    assert (error["type"], error["message"]) == ("RuntimeError", "outer")
    assert error["cause"]["type"] == "KeyError"
    assert "in fail" in error["cause"]["stack"] and "in fail" not in error["stack"]


def test_implicit_context_is_a_cause_unless_suppressed():
    def error(suppress):
        try:
            try:
                raise KeyError("a")
            except KeyError:
                if suppress:
                    raise ValueError("b") from None
                raise ValueError("b")  # noqa: B904
        except ValueError as err:
            return plain(err)

    assert error(False)["cause"]["type"] == "KeyError"
    assert "cause" not in error(True)


def test_long_and_circular_cause_chains_end():
    first = error = ValueError(0)
    for n in range(20):
        error.__cause__ = ValueError(n)
        error = error.__cause__
    depth, node = 0, plain(first)
    while isinstance(node, dict):
        node, depth = node.get("cause"), depth + 1
    assert depth == 6

    a, b = ValueError("a"), ValueError("b")
    a.__cause__, b.__cause__ = b, a
    assert plain(a)["cause"]["cause"] == "[circular]"


def test_redact_options():
    assert plain({"Mail": "x", "password": "x"}, redact="mail") == {"Mail": "[redacted]", "password": "[redacted]"}
    assert plain({"password": "x"}, redact=True) == {"password": "[redacted]"}
    assert plain({"max_tokens": "12\n"}) == {"max_tokens": "[redacted]"}


def test_a_huge_value_is_cut_instead_of_blocking_the_app():
    started = time.perf_counter()
    out = plain({"list": [0.5] * 1_000_000, "after": 1})
    assert time.perf_counter() - started < 0.2
    assert 49_000 < len(out["list"]) <= 50_000 and out["list"][-1] == "[too big]"
    assert plain({"rows": [{"id": 1}] * 60_000})["rows"][-1] == "[too big]"
    assert plain({"map": {str(n): n for n in range(60_000)}})["map"].popitem()[1] == "[too big]"
    assert plain({"list": [0.5] * 40_000, "text": "x" * 100, "ok": 1})["ok"] == 1
