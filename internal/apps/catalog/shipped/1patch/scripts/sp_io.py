"""A step's inputs and output (in/, out/), and its one way to make an HTTP request."""
import base64
import http.client
import ipaddress
import json
import os
import re
import socket
import ssl
import threading
from urllib.parse import unquote, urlsplit

MAX_OUTPUT_BYTES = 900 * 1024


class Unavailable(Exception):
    """No usable answer: the network, the time limit, or an answer that cannot be read. Its text never holds
    anything a request carried."""


class TooBig(Unavailable):
    """The answer is over its size limit."""


class Lost(Unavailable):
    """The connection dropped, the time limit passed or the answer ended early: the server may have done what
    was asked."""


# RemoteDisconnected is a ConnectionResetError; the two of ssl are a drop inside TLS, its handshake too. A refused
# connection is none of these: nothing was asked.
_LOST = (ConnectionResetError, ConnectionAbortedError, BrokenPipeError, TimeoutError, http.client.IncompleteRead,
         ssl.SSLEOFError, ssl.SSLZeroReturnError)


def read_input(step, name="output.json"):
    """The JSON in in/<step>/<name>, or None when in/<step> is absent."""
    folder = os.path.join("in", step)
    if not os.path.isdir(folder):
        return None
    with open(os.path.join(folder, name), encoding="utf-8") as f:
        return json.load(f)


def write_output(obj):
    """Write out/output.json whole or not at all; refuse an object over 900 KiB."""
    data = json.dumps(obj, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    if len(data) > MAX_OUTPUT_BYTES:
        raise ValueError("output is %d bytes; at most %d are allowed" % (len(data), MAX_OUTPUT_BYTES))
    os.makedirs("out", exist_ok=True)
    tmp = os.path.join("out", "output.json.tmp")
    with open(tmp, "wb") as f:
        f.write(data)
    os.replace(tmp, os.path.join("out", "output.json"))


def base_address(env, real):
    """real, or the fake server a test names in env. A step's environment is an allow-list that never passes it,
    and only a loopback address is taken, so no setting of it sends a request off this machine."""
    raw = os.environ.get(env, "")
    if not raw:
        return real
    try:
        u = urlsplit(raw)
        address = ipaddress.ip_address(u.hostname or "")
        host = "[%s]" % address if address.version == 6 else str(address)
        if (address.is_loopback and u.scheme == "http" and u.netloc == "%s:%d" % (host, u.port)
                and u.path in ("", "/") and "?" not in raw and "#" not in raw):
            return "http://" + u.netloc
    except (TypeError, ValueError):
        pass
    raise Unavailable("%s must be http://127.0.0.1:<port>" % env)


def proxy():
    """The step's way out, with its login; "" when there is none."""
    return os.environ.get("HTTPS_PROXY") or os.environ.get("https_proxy") or ""


class _Deadline:
    """A limit on a whole request. A socket's own timeout starts again with every byte, so an answer that
    trickles would never end: at the limit the connection is shut down under whoever reads it."""

    def __init__(self, seconds):
        self.passed = False
        self._socks = []
        self._lock = threading.Lock()
        self._timer = threading.Timer(seconds, self._end)
        self._timer.daemon = True
        self._timer.start()

    def hold(self, sock):
        with self._lock:
            # A second handle: TLS takes the first one over.
            self._socks.append(sock.dup())
            if self.passed:
                self._shut()

    def _end(self):
        with self._lock:
            self.passed = True
            self._shut()

    def _shut(self):
        for s in self._socks:
            try:
                s.shutdown(socket.SHUT_RDWR)
            except OSError:
                pass

    def close(self):
        self._timer.cancel()
        with self._lock:
            for s in self._socks:
                s.close()
            del self._socks[:]


class _UnixConnection(http.client.HTTPConnection):
    def __init__(self, path, timeout, deadline):
        super().__init__("localhost", timeout=timeout)
        self._path, self._deadline = path, deadline

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self._deadline.hold(self.sock)
        self.sock.connect(self._path)


def _connection(base, through, timeout, deadline):
    u = urlsplit(base)
    if u.scheme == "unix":
        if u.netloc or not u.path.startswith("/"):
            raise ValueError("not a socket address")
        return _UnixConnection(u.path, timeout, deadline)
    if u.scheme not in ("http", "https") or not u.hostname:
        raise ValueError("not an address")
    cls = http.client.HTTPSConnection if u.scheme == "https" else http.client.HTTPConnection
    port = u.port or cls.default_port
    if through:
        p = urlsplit(through)
        # The proxy carries CONNECT and nothing else, so only https goes through it.
        if u.scheme != "https" or p.scheme != "http" or not p.hostname or not p.port:
            raise ValueError("not a usable proxy address")
        conn = cls(p.hostname, p.port, timeout=timeout)
        login = "%s:%s" % (unquote(p.username or ""), unquote(p.password or ""))
        # These headers go on the CONNECT alone; the request's own go inside the tunnel.
        conn.set_tunnel(u.hostname, port, {"Proxy-Authorization": "Basic " + base64.b64encode(login.encode()).decode()})
    else:
        conn = cls(u.hostname, port, timeout=timeout)

    def dial(*args):
        sock = socket.create_connection(*args)
        deadline.hold(sock)
        return sock

    conn._create_connection = dial
    return conn


def request(base, path, method="GET", headers=None, body=None, limit=10 << 20, timeout=30, through=""):
    """One request to base ("https://host", "http://host:port" or "unix:///socket") -> (status, headers, bytes).

    A redirect is returned, never followed. through is the proxy's address, "" to connect directly: the
    machine's proxy settings are not read here. The whole request takes at most timeout seconds, the answer at most limit bytes."""
    deadline = _Deadline(timeout)
    conn = None
    data, failed, lost, big = bytearray(), "", False, False
    try:
        conn = _connection(base, through, timeout, deadline)
        conn.request(method, path, body=body, headers=headers or {})
        resp = conn.getresponse()
        while not big:
            chunk = resp.read(65536)
            if not chunk:
                break
            data += chunk
            big = len(data) > limit
        if not big and resp.length:
            failed, lost = "the answer was cut short", True
    except Exception as e:  # what an error says can quote what was sent: only its kind is passed on
        said = re.match(r"Tunnel connection failed: (\d{3})", str(e))
        failed = "the proxy answered %s" % said.group(1) if said else type(e).__name__
        lost = isinstance(e, _LOST)
    finally:
        if conn is not None:
            conn.close()
        deadline.close()
    # Raised out here, so the error that was caught is not kept behind this one.
    if deadline.passed:
        failed, lost = "timed out", True
    if failed:
        raise (Lost if lost else Unavailable)("no answer from %s: %s" % (base, failed))
    if big:
        raise TooBig("the answer from %s is over %d bytes" % (base, limit))
    return resp.status, resp.headers, bytes(data)
