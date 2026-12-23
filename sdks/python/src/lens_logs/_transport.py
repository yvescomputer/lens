"""The queue and the one background thread that sends it. Callers only ever append to the queue."""

from __future__ import annotations

import atexit
import base64
import codecs
import gzip
import http.client
import json
import os
import random
import socket
import ssl
import sys
import threading
import weakref
from collections import deque
from collections.abc import Callable
from email.utils import parsedate_to_datetime
from time import monotonic, time
from typing import Literal, NamedTuple
from urllib.parse import quote, unquote, urlsplit
from urllib.request import getproxies, proxy_bypass

from ._encode import MAX_EVENT
from ._version import __version__

MAX_QUEUE_BYTES = 64_000_000  # so that huge events cannot use up the host's memory
MAX_TRIES = 5
REQUEST_TIMEOUT = 10.0
MAX_BACKOFF = 30.0
MAX_RETRY_AFTER = 60.0

Result = Literal["delivered", "refused", "lost"]

# Host lookups load this codec on first use. Were that in the sender while another thread forks, the child would inherit
# a held import lock and hang.
codecs.lookup("idna")


class Item(NamedTuple):
    seq: int
    at: float
    line: bytes


def warn(message: str) -> None:
    try:
        print("lens: " + message, file=sys.stderr, flush=True)
    except Exception:
        pass


class Transport:
    def __init__(
        self,
        *,
        url: str,
        token: str,
        dataset: str,
        report: Callable[[int], bytes],
        interval: float,
        max_batch: int,
        max_queue: int,
        retry_base: float,
        close_timeout: float,
    ) -> None:
        target = urlsplit(url)
        self._secure = target.scheme == "https"
        self._host = target.hostname or ""
        self._port = target.port or (443 if self._secure else 80)
        self._path = f"{target.path.rstrip('/')}/v1/ingest/{quote(dataset, safe='')}"
        self._endpoint = f"{target.scheme}://{target.netloc.rpartition('@')[2]}{self._path}"
        self._token = token
        self._report = report
        self._interval = interval
        self._max_batch = max_batch
        self._max_queue = max_queue
        self._retry_base = retry_base
        self.close_timeout = close_timeout
        self._warned: set[str] = set()
        self._tls: ssl.SSLContext | None = None
        self._reset()
        _transports.add(self)
        _hook_exit()

    def _reset(self) -> None:
        """Fresh state, also in a forked child: the parent sends what it had queued, and its thread is not here."""
        # The lock is reentrant because a signal handler or a __del__ can log while this thread holds it.
        self._changed = threading.Condition(threading.RLock())
        self._queue: deque[Item] = deque()
        self._bytes = 0
        self._seq = 0
        self._in_flight = 0  # number of the first event being sent, 0 = none
        self._flush_to = 0  # send without waiting up to this number
        self._dropped = 0
        self._closed = False
        self._stop = threading.Event()
        self._thread: threading.Thread | None = None
        self._connection: http.client.HTTPConnection | None = None
        self._via_proxy: dict[str, str] | None = None  # headers for a proxy that takes whole requests
        self.ending = False  # the process can end without warning: wait for the delivery of every event

    # Called by the app's threads.

    def push(self, line: bytes) -> None:
        with self._changed:
            if self._closed:
                return
            self._seq += 1
            self._queue.append(Item(self._seq, monotonic(), line))
            self._bytes += len(line) + 1
            while len(self._queue) > self._max_queue or (self._bytes > MAX_QUEUE_BYTES and len(self._queue) > 1):
                self._pop()
                self._dropped += 1
            if self._thread is None:
                self._start()
            # Only the first event, which starts the clock, and a full batch change what the sender does.
            if len(self._queue) == 1 or self._full():
                self._changed.notify_all()
        if self.ending and not self.flush(self.close_timeout):
            self.ending = False

    def flush(self, timeout: float | None = None) -> bool:
        """Waits until everything queued before the call is delivered or dropped. False when time ran out."""
        deadline = None if timeout is None else monotonic() + timeout
        with self._changed:
            target = self._seq
            self._flush_to = max(self._flush_to, target)
            if self._settled(target):
                return True
            if self._thread is None and not self._stop.is_set():
                self._start()
            alone = self._thread is None
            self._changed.notify_all()
        if alone:  # the interpreter is ending and starts no more threads
            self._drain(deadline)
        with self._changed:
            while not self._settled(target):
                left = None if deadline is None else deadline - monotonic()
                if self._stop.is_set() or (left is not None and left <= 0):
                    return False
                self._changed.wait(left)
        return True

    def close(self, timeout: float | None = None) -> bool:
        with self._changed:
            self._closed = True
        done = self.flush(self.close_timeout if timeout is None else timeout)
        with self._changed:
            self._stop.set()
            self._changed.notify_all()
            connection = self._connection
        if not done and connection is not None and connection.sock is not None:
            try:  # wakes the sender from a request that hangs; not through TLS, whose state is the sender's
                socket.socket.shutdown(connection.sock, socket.SHUT_RDWR)
            except (OSError, TypeError):
                pass
        return done

    # Shared. The caller holds the lock.

    def _pop(self) -> bytes:
        line = self._queue.popleft().line
        self._bytes -= len(line) + 1
        return line

    def _full(self) -> bool:
        return len(self._queue) >= self._max_batch or self._bytes >= MAX_EVENT

    def _settled(self, target: int) -> bool:
        oldest = self._in_flight or (self._queue[0].seq if self._queue else self._seq + 1)
        return oldest > target

    def _start(self) -> None:
        _hook_exit()
        self._thread = threading.Thread(target=self._run, name="lens-logs", daemon=True)
        try:
            self._thread.start()
        except RuntimeError:  # the interpreter is ending
            self._thread = None

    # The sender.

    def _run(self) -> None:
        try:
            while not self._stop.is_set():
                with self._changed:
                    wait = self._due()
                    if wait != 0:
                        self._changed.wait(wait)
                        continue
                self._send_one()
        finally:
            self._disconnect()
            with self._changed:
                self._thread = None

    def _drain(self, deadline: float | None) -> None:
        while self._queue and (deadline is None or monotonic() < deadline):
            self._send_one()

    def _due(self) -> float | None:
        """Seconds until a batch must go out, 0 for now, None for not before something changes."""
        if not self._queue:
            return None
        first = self._queue[0]
        if self._full() or first.seq <= self._flush_to:
            return 0
        return max(0.0, first.at + self._interval - monotonic())

    def _send_one(self) -> None:
        with self._changed:
            if not self._queue:
                return
            self._in_flight = self._queue[0].seq
            lines: list[bytes] = []
            size = 0
            while self._queue and len(lines) < self._max_batch:
                size += len(self._queue[0].line) + 1
                if lines and size > MAX_EVENT:
                    break
                lines.append(self._pop())
            dropped, self._dropped = self._dropped, 0
        result: Result = "lost"
        try:
            head = [self._report(dropped)] if dropped else []
            result = self._send(gzip.compress(b"\n".join(head + lines), 6), len(lines))
        except Exception as error:
            self._warn("internal", f"could not send events: {type(error).__name__}: {error}")
        finally:
            with self._changed:
                self._in_flight = 0
                if result != "delivered":
                    self._dropped += dropped
                if result == "lost":
                    self._dropped += len(lines)
                self._changed.notify_all()

    def _send(self, body: bytes, count: int) -> Result:
        for attempt in range(MAX_TRIES):
            wait = min(MAX_BACKOFF, self._retry_base * 2**attempt) * random.uniform(0.5, 1)
            why = ""
            try:
                status, retry_after, reply = self._post(body)
                if 200 <= status < 300:
                    self._check(reply)
                    return "delivered"
                if status not in (408, 429) and status < 500:
                    self._refused(status, reply)
                    return "refused"
                why = f"status {status}"
                if retry_after is not None:
                    wait = retry_after
            except (OSError, http.client.HTTPException) as error:
                self._disconnect()
                why = f"{type(error).__name__}: {error}"
            if attempt == MAX_TRIES - 1 or self._stop.wait(wait):
                break
        self._warn("unreachable", f"could not deliver {count} events to {self._endpoint} ({why}). They were dropped.")
        return "lost"

    def _post(self, body: bytes) -> tuple[int, float | None, bytes]:
        reused = self._connection is not None
        try:
            return self._request(self._connection or self._connect(), body)
        except (ConnectionError, http.client.RemoteDisconnected, ssl.SSLEOFError):
            if not reused or self._stop.is_set():
                raise
        # The server had closed the idle connection. That says nothing about its health, so no backoff.
        self._disconnect()
        return self._request(self._connect(), body)

    def _request(self, connection: http.client.HTTPConnection, body: bytes) -> tuple[int, float | None, bytes]:
        headers = {
            "Authorization": f"Bearer {self._token}",
            "Content-Type": "application/x-ndjson",
            "Content-Encoding": "gzip",
            "User-Agent": f"lens-python/{__version__}",
            **(self._via_proxy or {}),
        }
        connection.request("POST", self._path if self._via_proxy is None else self._endpoint, body, headers)
        response = connection.getresponse()
        reply = response.read(1_000_000)
        if response.will_close or not response.isclosed():
            self._disconnect()
        return response.status, parse_retry_after(response.headers.get("Retry-After")), reply

    def _connect(self) -> http.client.HTTPConnection:
        host, port = self._host, self._port
        auth: dict[str, str] | None = None
        proxy = getproxies().get("https" if self._secure else "http")
        if proxy and not proxy_bypass(self._host):
            via = urlsplit(proxy if "://" in proxy else "http://" + proxy)
            if via.hostname and via.scheme == "http":
                host, port, auth = via.hostname, via.port or 80, {}
                if via.username:
                    login = f"{unquote(via.username)}:{unquote(via.password or '')}".encode()
                    auth["Proxy-Authorization"] = "Basic " + base64.b64encode(login).decode()
        connection: http.client.HTTPConnection
        if self._secure:
            self._tls = self._tls or ssl.create_default_context()
            connection = http.client.HTTPSConnection(host, port, timeout=REQUEST_TIMEOUT, context=self._tls)
            if auth is not None:
                connection.set_tunnel(self._host, self._port, auth)
        else:
            connection = http.client.HTTPConnection(host, port, timeout=REQUEST_TIMEOUT)
            self._via_proxy = auth
        self._connection = connection
        return connection

    def _disconnect(self) -> None:
        connection, self._connection = self._connection, None
        if connection is not None:
            try:
                connection.close()
            except Exception:
                pass

    def _refused(self, status: int, reply: bytes) -> None:
        if status in (401, 403):
            why = "The token is not valid for this dataset."
        elif status < 400:
            why = "The server redirected. Check the url."
        else:
            why = _error_text(reply)
        self._warn("refused", f"{self._endpoint} refused events with status {status}. {why} They were dropped.")

    def _check(self, reply: bytes) -> None:
        if "failed" in self._warned:
            return
        try:
            answer = json.loads(reply)
            if answer["failed"] > 0:
                why = answer["failures"][0]["error"]
                self._warn("failed", f"the server rejected {answer['failed']} events: {why}")
        except (ValueError, KeyError, TypeError, IndexError):
            pass  # not our server's format, but it said 2xx

    def _warn(self, kind: str, message: str) -> None:
        if kind not in self._warned:
            self._warned.add(kind)
            warn(message.replace(self._token, "[token]") if len(self._token) >= 8 else message)


def _error_text(reply: bytes) -> str:
    try:
        error = json.loads(reply)["error"]
        return " ".join(str(error[k]) for k in ("message", "hint") if error.get(k))[:300]
    except (ValueError, KeyError, TypeError, AttributeError):
        return ""


def parse_retry_after(value: str | None) -> float | None:
    if not value:
        return None
    try:
        seconds = float(value) if value.strip().isdigit() else parsedate_to_datetime(value).timestamp() - time()
    except (ValueError, TypeError, OverflowError):
        return None
    return min(MAX_RETRY_AFTER, max(0.0, seconds))


_transports: weakref.WeakSet[Transport] = weakref.WeakSet()


def _after_fork() -> None:
    for transport in list(_transports):
        closed = transport._closed
        transport._reset()
        transport._closed = closed


if hasattr(os, "register_at_fork"):
    os.register_at_fork(after_in_child=_after_fork)


_exiting = False


def _hook_exit() -> None:
    """Runs when a client is made and when a sender starts, because multiprocessing children start without hooks."""
    if _exiting:
        return
    atexit.unregister(_at_exit)
    atexit.register(_at_exit)
    # Forked multiprocessing children can end without atexit and run only these.
    process = sys.modules.get("multiprocessing.process")
    if process is not None and process.parent_process() is not None:
        from multiprocessing.util import Finalize

        Finalize(None, _at_exit, exitpriority=0)


def _at_exit() -> None:
    """One deadline for all clients. A client that misses it is closed, so nothing later waits for it again."""
    global _exiting
    _exiting = True
    transports = [t for t in list(_transports) if not t._closed]
    deadline = monotonic() + max((t.close_timeout for t in transports), default=0)
    for transport in transports:
        if not transport.flush(max(0.0, deadline - monotonic())):
            transport.close(0)
