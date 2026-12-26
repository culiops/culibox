"""GitHub, for one owner at a time: the token from CuliBox's broker, and the reads it is used for.

The token stays in memory and goes to one place, api_base(). A redirect or a next page gives only its path:
the connection is never made to a host named in an answer. No error text holds anything from a request."""
import json
import os
import re
import time
from urllib.parse import quote, urlencode, urljoin, urlsplit

import sp_io
import sp_text
from sp_io import TooBig, Unavailable

GITHUB = "https://api.github.com"
# Points the scripts at the fake GitHub of the tests (sp_io.base_address).
TEST_API_ENV = "SP_TEST_GITHUB_API"

_MAX_WAIT = 60
_AGAIN_WAIT = 2
_MAX_REDIRECTS = 3
_REDIRECTS = (301, 302, 303, 307, 308)


class Refused(Exception):
    """CuliBox gives this step no token for that owner."""


class Limited(Exception):
    """GitHub's rate limit, past the one wait."""


class Status(Exception):
    """A page came with another status than 200. message is GitHub's own, made plain."""

    def __init__(self, status, data):
        self.status = status
        self.message = sp_text.clean(data.get("message")) if isinstance(data, dict) else ""
        super().__init__("GitHub answered %d" % status)


def api_base():
    """GitHub's address; in tests, the fake one."""
    return sp_io.base_address(TEST_API_ENV, GITHUB)


def _seconds(value):
    """A header that is a whole number of seconds, or None."""
    return int(value) if value and re.fullmatch(r"[0-9]{1,12}", value) else None


def token(owner, sleep=time.sleep, timeout=30):
    """(value, missing) for an owner's approved repositories; missing names those GitHub's App does not reach.

    The broker is asked with the step's own bearer and never through the proxy. It is asked once more after a 429,
    and once after a lost reply: it keeps the token it made and gives the same one again.
    Raises Refused or Unavailable."""
    broker, bearer = os.environ.get("AGENTBOX_BROKER", ""), os.environ.get("AGENTBOX_BROKER_TOKEN", "")
    if not broker.startswith(("unix://", "http://")) or not bearer:
        raise Unavailable("this step was not given CuliBox's broker")
    headers = {"Authorization": "Bearer " + bearer, "Content-Type": "application/json"}
    body = json.dumps({"owner": owner}).encode("utf-8")
    waited = asked_again = False
    while True:
        try:
            status, said, data = sp_io.request(broker, "/v1/github/token", "POST", headers, body, limit=1 << 20,
                                               timeout=timeout)
        except sp_io.Lost:
            if asked_again:
                raise
            asked_again = True
            sleep(_AGAIN_WAIT)
            continue
        if status != 429 or waited:
            break
        waited = True
        after = _seconds(said.get("Retry-After"))
        sleep(_MAX_WAIT if after is None else min(after, _MAX_WAIT))
    if status == 403:
        raise Refused("CuliBox refused GitHub access for %s" % owner)
    if status != 200:
        raise Unavailable("CuliBox gave no GitHub token for %s (answer %d)" % (owner, status))
    try:
        reply = json.loads(data)
        value, missing = reply["token"], reply.get("missing") or []
        # A value with a space or a line break in it could not go into a header as one.
        usable = (re.fullmatch(r"[\x21-\x7e]{1,4096}", value) is not None and isinstance(missing, list)
                  and all(isinstance(name, str) for name in missing))
    except (ValueError, KeyError, TypeError, AttributeError, RecursionError):
        usable = False
    if not usable:
        raise Unavailable("CuliBox's answer for %s could not be read" % owner)
    return value, missing


def url_path(*parts, **query):
    """"/a/b?x=1" from parts and query values, each percent-encoded, a "/" in a part too."""
    encoded = []
    for part in parts:
        text = "" if part is None else str(part)
        # "." and ".." stay themselves when encoded, and a server resolves them.
        if text in ("", ".", "..") or re.search("[\ud800-\udfff]", text):
            raise Unavailable("a name cannot be part of an address: %r" % sp_text.clean(text))
        encoded.append(quote(text, safe=""))
    return "/" + "/".join(encoded) + ("?" + urlencode(query) if query else "")


def _next_link(values):
    for value in values or []:
        for url, params in re.findall(r"<([^<>]*)>([^<]*)", value):
            if re.search(r';\s*rel="?next"?\s*(?:[;,]|$)', params):
                return url
    return None


def _wait(status, headers, data, now):
    """The seconds a rate limit asks to wait, or None when the answer is no rate limit."""
    if status not in (403, 429):
        return None
    after = headers.get("Retry-After")
    if _seconds(after) is not None:
        return _seconds(after)
    if headers.get("X-RateLimit-Remaining") == "0":
        reset = _seconds(headers.get("X-RateLimit-Reset"))
        return _MAX_WAIT if reset is None else max(int(reset - now), 0) + 1
    # A secondary limit can say so in words alone, and must not read as "no access".
    message = str(data.get("message", "")) if isinstance(data, dict) else ""
    if status == 429 or after is not None or "rate limit" in message.lower():
        return _MAX_WAIT
    return None


class Api:
    """GitHub's REST API with one owner's token. missing is what token() said.

    get and pages raise Unavailable, Limited, or Refused (when a new token is asked for and not given)."""

    def __init__(self, owner, sleep=time.sleep, clock=time.time, timeout=30):
        self.owner = owner
        self._base = api_base()  # before a token is asked for
        self._sleep, self._clock, self._timeout = sleep, clock, timeout
        self._waited = self._renewed = self._asked_again = False
        self._fetch()

    def _fetch(self):
        self._value, self.missing = token(self.owner, sleep=self._sleep, timeout=self._timeout)

    def _local(self, target, current):
        """The path and query of a redirect or a next page, which must be on the host the token is for."""
        base = urlsplit(self._base)
        allowed = [base.netloc] + ([base.netloc + ":443"] if base.scheme == "https" else [])
        try:
            u = urlsplit(urljoin(self._base + current, target)) if target else None
        except ValueError:
            u = None
        if u is None or u.scheme != base.scheme or u.netloc.lower() not in allowed:
            raise Unavailable("GitHub pointed to another address, which is not followed")
        return (u.path or "/") + ("?" + u.query if u.query else "")

    def get(self, path, limit=10 << 20):
        """(status, headers, json) for a path of url_path. json is None when an error's body is none."""
        if not path.startswith("/"):
            raise Unavailable("not a path on GitHub")
        redirects = 0
        while True:
            headers = {"Authorization": "Bearer " + self._value, "Accept": "application/vnd.github+json",
                       "X-GitHub-Api-Version": "2022-11-28", "User-Agent": "CuliBox-app"}
            try:
                status, said, raw = sp_io.request(self._base, path, headers=headers, limit=limit,
                                                  timeout=self._timeout,
                                                  through=sp_io.proxy() if self._base == GITHUB else "")
            except sp_io.Lost:
                # Once for the owner, like the wait for a rate limit: a step has its own time limit.
                if self._asked_again:
                    raise
                self._asked_again = True
                self._sleep(_AGAIN_WAIT)
                continue
            if status == 401:
                if self._renewed:
                    raise Unavailable("GitHub did not accept the token for %s" % self.owner)
                self._renewed = True
                self._fetch()
                continue
            if status in _REDIRECTS:
                redirects += 1
                if redirects > _MAX_REDIRECTS:
                    raise Unavailable("GitHub redirected more than %d times" % _MAX_REDIRECTS)
                path = self._local(said.get("Location"), path)
                continue
            try:
                data, readable = (json.loads(raw) if raw else None), True
            except (ValueError, RecursionError):
                data, readable = None, False
            wait = _wait(status, said, data, self._clock())
            if wait is not None:
                # One wait for the owner: a step has its own time limit, and more waits would use it up.
                if self._waited or wait > _MAX_WAIT:
                    raise Limited("GitHub's rate limit for %s is used up" % self.owner)
                self._waited = True
                self._sleep(wait)
                continue
            if not readable and 200 <= status < 300:
                raise Unavailable("GitHub's answer could not be read")
            return status, said, data

    def pages(self, path, most=50, stop=None):
        """(items, cut) of a list, following the Link header's next page; cut: there were more pages than were read,
        more than most or because stop() said so between two of them.

        A page with another status than 200 raises Status."""
        items = []
        for _ in range(most):
            status, headers, data = self.get(path)
            if status != 200:
                raise Status(status, data)
            if not isinstance(data, list):
                raise Unavailable("GitHub's answer is not a list")
            items += data
            following = _next_link(headers.get_all("Link"))
            if following is None:
                return items, False
            if stop is not None and stop():
                break
            path = self._local(following, path)
        return items, True
