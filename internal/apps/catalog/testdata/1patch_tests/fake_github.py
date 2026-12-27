"""Fake servers on 127.0.0.1, port 0: GitHub's API, CuliBox's credential broker, and the egress proxy."""
import base64
import collections
import http.server
import json
import os
import shutil
import socket
import socketserver
import tempfile
import threading
from urllib.parse import unquote

Request = collections.namedtuple("Request", "method path headers body")


class _Handler(http.server.BaseHTTPRequestHandler):
    def _serve(self):
        length = int(self.headers.get("Content-Length") or 0)
        req = Request(self.command, self.path, {k.lower(): v for k, v in self.headers.items()},
                      self.rfile.read(length))
        fake = self.server.fake
        fake.requests.append(req)
        fake.answer(req, self)

    do_GET = do_POST = _serve

    def address_string(self):  # a unix socket has no client address
        return "test"

    def log_message(self, *args):
        pass


class _TCP(http.server.ThreadingHTTPServer):
    daemon_threads = True

    def handle_error(self, request, client_address):  # a client that gave up is part of a test
        pass


class _Unix(socketserver.ThreadingMixIn, socketserver.UnixStreamServer):
    daemon_threads = True

    def handle_error(self, request, client_address):
        pass


class _Fake:
    def __init__(self, unix=False):
        self.requests = []
        self.done = threading.Event()  # set on close; a slow answer waits on it instead of sleeping
        self._dir = None
        if unix:
            self._dir = tempfile.mkdtemp(prefix="sp-sock-")
            path = os.path.join(self._dir, "broker.sock")
            self.server = _Unix(path, _Handler)
            self.url = "unix://" + path
        else:
            self.server = _TCP(("127.0.0.1", 0), _Handler)
            self.url = "http://127.0.0.1:%d" % self.server.server_address[1]
        self.server.fake = self
        threading.Thread(target=self.server.serve_forever, args=(0.01,), daemon=True).start()

    def close(self):
        self.done.set()
        self.server.shutdown()
        self.server.server_close()
        if self._dir:
            shutil.rmtree(self._dir, ignore_errors=True)

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.close()


def send(handler, status, body=b"", headers=()):
    """Write one whole answer. body: bytes, or anything JSON; headers: pairs or a dict."""
    if not isinstance(body, bytes):
        body = json.dumps(body).encode("utf-8")
    handler.send_response(status)
    for name, value in (headers.items() if isinstance(headers, dict) else headers):
        handler.send_header(name, value)
    handler.send_header("Content-Length", str(len(body)))
    handler.end_headers()
    handler.wfile.write(body)


def drop(req, handler):
    """No answer at all: the connection closes under the client."""


def cut_short(req, handler):
    """An answer that ends before the length it gave."""
    handler.send_response(200)
    handler.send_header("Content-Length", "100")
    handler.end_headers()
    handler.wfile.write(b'{"token": "ghs_test"')


def never(req, handler):
    """No answer while the client is there."""
    handler.server.fake.done.wait(30)


class FakeGitHub(_Fake):
    """Answers by path and query, exactly as sent. An unknown path is GitHub's 404."""

    def __init__(self):
        super().__init__()
        self.routes = {}

    def on(self, path, body=b"", status=200, headers=()):
        """Queue an answer for a path. Several are given in order; the last one stays."""
        self.routes.setdefault(path, []).append((status, body, headers))

    def on_call(self, path, call):
        """call(request, handler) writes the whole answer itself."""
        self.routes[path] = [call]

    def answer(self, req, handler):
        queue = self.routes.get(req.path)
        if not queue:
            send(handler, 404, {"message": "Not Found"})
            return
        entry = queue.pop(0) if len(queue) > 1 else queue[0]
        if callable(entry):
            entry(req, handler)
        else:
            send(handler, *entry)

    def paths(self):
        return [r.path for r in self.requests]


class FakeBroker(_Fake):
    """POST /v1/github/token. Each owner has the values it hands out in order (the last one stays); an owner with
    none is refused. queue() puts other answers before them."""

    def __init__(self, unix=False, tokens=None, missing=None):
        super().__init__(unix=unix)
        self.tokens = {o: list(v) for o, v in (tokens or {"acme": ["ghs_test"]}).items()}
        self.missing = dict(missing or {})
        self.queued = []

    def queue(self, status, body=b"", headers=()):
        """status may be call(request, handler) instead, which writes the whole answer itself."""
        self.queued.append((status, body, headers))

    def answer(self, req, handler):
        if self.queued:
            status, body, headers = self.queued.pop(0)
            if callable(status):
                status(req, handler)
            else:
                send(handler, status, body, headers)
            return
        if req.path != "/v1/github/token" or req.method != "POST":
            send(handler, 404, {"error": "no such route"})
            return
        owner = json.loads(req.body)["owner"]
        values = self.tokens.get(owner)
        if not values:
            send(handler, 403, {"error": "this step may not do that"})
            return
        out = {"token": values.pop(0) if len(values) > 1 else values[0],
               "expires_at": "2030-01-01T00:00:00Z", "permissions": {"metadata": "read"}}
        if owner in self.missing:
            out["missing"] = self.missing[owner]
        send(handler, 200, out)


class FakeProxy:
    """Records what a client sends to a proxy. It answers CONNECT with status; after a 200 it keeps the first
    bytes of what would go through, and hangs up (no TLS is served)."""

    def __init__(self, user="step", password="pw-test", status=200):
        self.status = status
        self.heads = []    # each request head, as sent
        self.through = []  # what followed a 200
        self._sock = socket.socket()
        self._sock.bind(("127.0.0.1", 0))
        self._sock.listen(8)
        self.port = self._sock.getsockname()[1]
        self.url = "http://%s:%s@127.0.0.1:%d" % (user, password, self.port)
        login = "%s:%s" % (unquote(user), unquote(password))
        self.expected = "Basic " + base64.b64encode(login.encode()).decode()  # what a client should send
        self._threads = []
        self._accept = threading.Thread(target=self._run, daemon=True)
        self._accept.start()

    def _run(self):
        while True:
            try:
                conn, _ = self._sock.accept()
            except OSError:
                return
            t = threading.Thread(target=self._one, args=(conn,), daemon=True)
            self._threads.append(t)
            t.start()

    def _one(self, conn):
        with conn:
            conn.settimeout(5)
            try:
                head = b""
                while b"\r\n\r\n" not in head:
                    chunk = conn.recv(4096)
                    if not chunk:
                        break
                    head += chunk
                self.heads.append(head)
                conn.sendall(b"HTTP/1.1 %d Said\r\n\r\n" % self.status)
                if self.status == 200:
                    self.through.append(conn.recv(65536))
            except OSError:
                pass

    def wait(self):
        """Until every connection taken so far has been read."""
        for t in list(self._threads):
            t.join(5)

    def close(self):
        try:
            self._sock.shutdown(socket.SHUT_RDWR)
        except OSError:
            pass
        self._sock.close()
        self.wait()

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.close()
