import contextlib
import http.client
import io
import os
import unittest
from unittest import mock

import helpers
import sp_github
from fake_github import FakeBroker, FakeGitHub, FakeProxy, cut_short, drop, never


class Case(unittest.TestCase):
    def fake(self, f):
        self.addCleanup(f.close)
        return f

    def env(self, **kw):
        cm = helpers.step_env(**kw)
        cm.__enter__()
        self.addCleanup(cm.__exit__, None, None, None)

    def assert_silent(self, exc):
        said = helpers.everything_said(exc)
        for secret in ("ghs_", helpers.BEARER, "pw-test", "pw%40test"):
            self.assertNotIn(secret, said)


class BrokerTests(Case):
    def test_over_a_unix_socket(self):
        broker = self.fake(FakeBroker(unix=True, missing={"acme": ["old-tool"]}))
        self.env(broker=broker)
        self.assertEqual(sp_github.token("acme"), ("ghs_test", ["old-tool"]))
        req, = broker.requests
        self.assertEqual((req.method, req.path, req.body), ("POST", "/v1/github/token", b'{"owner": "acme"}'))
        self.assertEqual(req.headers["authorization"], "Bearer " + helpers.BEARER)

    def test_over_tcp(self):
        broker = self.fake(FakeBroker())
        self.env(broker=broker)
        self.assertEqual(sp_github.token("acme"), ("ghs_test", []))
        self.assertEqual(broker.requests[0].headers["authorization"], "Bearer " + helpers.BEARER)

    def test_the_proxy_is_never_used_for_the_broker(self):
        broker = self.fake(FakeBroker())
        proxy = self.fake(FakeProxy())
        self.env(broker=broker, proxy=proxy)
        for name in ("HTTP_PROXY", "http_proxy", "ALL_PROXY", "https_proxy"):
            os.environ[name] = proxy.url
        self.assertEqual(sp_github.token("acme")[0], "ghs_test")
        proxy.wait()
        self.assertEqual(proxy.heads, [])

    def test_403_is_refused(self):
        broker = self.fake(FakeBroker())
        self.env(broker=broker)
        with self.assertRaises(sp_github.Refused) as cm:
            sp_github.token("globex")
        self.assertIn("globex", str(cm.exception))
        self.assert_silent(cm.exception)

    def test_429_waits_once_at_most_60_seconds(self):
        for after, want in (("7", 7), ("3600", 60), (None, 60), ("soon", 60)):
            broker = self.fake(FakeBroker())
            self.env(broker=broker)
            broker.queue(429, {"error": "slow down"}, {"Retry-After": after} if after else {})
            waits = []
            self.assertEqual(sp_github.token("acme", sleep=waits.append)[0], "ghs_test")
            self.assertEqual(waits, [want], after)

    def test_429_twice_is_unavailable(self):
        broker = self.fake(FakeBroker())
        self.env(broker=broker)
        broker.queue(429)
        broker.queue(429)
        waits = []
        with self.assertRaises(sp_github.Unavailable):
            sp_github.token("acme", sleep=waits.append)
        self.assertEqual((len(waits), len(broker.requests)), (1, 2))

    def test_no_usable_answer_is_unavailable(self):
        broker = self.fake(FakeBroker())
        self.env(broker=broker)
        answers = [(502, {"error": "x"}), (503, {"error": "x"}), (500, b""), (401, b""), (200, b"not json"),
                   (200, []), (200, {}), (200, {"token": ""}), (200, {"token": 5}),
                   (200, {"token": "ghs_test\r\nX-More: 1"}), (200, {"token": "ghs test"}),
                   (200, {"token": "ghs_test", "missing": "shop-web"}),
                   (200, {"token": "ghs_test", "missing": [1]}),
                   (200, b'{"token": "ghs_test"')]  # cut off: the parser's own error holds the whole body
        for status, body in answers:
            broker.queue(status, body)
            with self.assertRaises(sp_github.Unavailable, msg=(status, body)) as cm:
                sp_github.token("acme")
            self.assert_silent(cm.exception)

    def ask(self, *answers, timeout=30):
        """(broker, waits, ask) with answers queued before the broker's own."""
        broker = self.fake(FakeBroker())
        self.env(broker=broker)
        for answer in answers:
            broker.queue(*answer)
        waits = []
        return broker, waits, lambda: sp_github.token("acme", sleep=waits.append, timeout=timeout)

    def test_a_lost_reply_is_asked_for_once_more(self):
        # The time limit holds for the second request too, so it is not too short for a loaded machine.
        for lost, timeout in ((drop, 30), (cut_short, 30), (never, 2)):
            broker, waits, ask = self.ask((lost,), timeout=timeout)
            self.assertEqual(ask(), ("ghs_test", []), lost.__name__)
            self.assertEqual((waits, len(broker.requests)), ([2], 2), lost.__name__)

    def test_a_reply_lost_twice_is_unavailable(self):
        broker, waits, ask = self.ask((drop,), (cut_short,))
        with self.assertRaises(sp_github.Unavailable) as cm:
            ask()
        self.assert_silent(cm.exception)
        self.assertEqual((waits, len(broker.requests)), ([2], 2))

    def test_a_lost_reply_and_a_429_are_three_requests_at_most(self):
        slow = (429, b"", {"Retry-After": "7"})
        for answers, waited, good in (((slow, (drop,)), [7, 2], True), (((drop,), slow), [2, 7], True),
                                      ((slow, (drop,), (drop,)), [7, 2], False),
                                      (((drop,), slow, slow), [2, 7], False)):
            broker, waits, ask = self.ask(*answers)
            if good:
                self.assertEqual(ask(), ("ghs_test", []), waited)
            else:
                with self.assertRaises(sp_github.Unavailable, msg=waited):
                    ask()
            self.assertEqual((waits, len(broker.requests)), (waited, 3))

    def test_an_answer_that_came_is_not_asked_for_again(self):
        for answer in ((403,), (502, {"error": "x"}), (200, b"not json"), (200, {"token": ""}),
                       (200, b" " * ((1 << 20) + 1))):
            broker, waits, ask = self.ask(answer)
            with self.assertRaises((sp_github.Refused, sp_github.Unavailable), msg=answer[0]):
                ask()
            self.assertEqual((waits, len(broker.requests)), ([], 1), answer[:1])

    def test_nobody_listening_is_not_asked_again(self):
        self.env(broker="http://127.0.0.1:1")
        waits = []
        with self.assertRaises(sp_github.Unavailable):
            sp_github.token("acme", sleep=waits.append)
        self.assertEqual(waits, [])

    def test_nobody_listening_is_unavailable(self):
        for url in ("unix:///nonexistent/broker.sock", "http://127.0.0.1:1", "https://127.0.0.1:1", "ftp://x",
                    "unix://relative", "http://", ""):
            self.env(broker=url)
            with self.assertRaises(sp_github.Unavailable, msg=url) as cm:
                sp_github.token("acme")
            self.assert_silent(cm.exception)

    def test_a_step_without_the_broker(self):
        self.env()
        with self.assertRaises(sp_github.Unavailable):
            sp_github.token("acme")


class ProxyTests(Case):
    """GitHub is reached at its real name, so these go to the proxy and no further."""

    def test_connect_carries_the_password_and_not_githubs_token(self):
        broker = self.fake(FakeBroker())
        proxy = self.fake(FakeProxy(password="pw%40test%2F1"))
        self.env(broker=broker, proxy=proxy)
        waits = []
        api = sp_github.Api("acme", sleep=waits.append)
        with self.assertRaises(sp_github.Unavailable) as cm:
            api.get("/repos/acme/shop-web")
        self.assert_silent(cm.exception)
        proxy.wait()
        head, again = proxy.heads  # it hangs up in the TLS handshake: a dropped connection, asked once more
        self.assertEqual((again, waits), (head, [2]))
        lines = head.decode("latin-1").split("\r\n")
        self.assertEqual(lines[0].split()[:2], ["CONNECT", "api.github.com:443"])
        sent = [l for l in lines[1:] if l]
        if "Host: api.github.com:443" in sent:  # http.client adds it from Python 3.12 on
            sent.remove("Host: api.github.com:443")
        self.assertEqual(sent, ["Proxy-Authorization: " + proxy.expected])
        everything = head + b"".join(proxy.through)
        for secret in (b"ghs_test", helpers.BEARER.encode(), b"Bearer"):
            self.assertNotIn(secret, everything)
        self.assertEqual(proxy.through[0][:1], b"\x16", "what goes through the tunnel is not TLS")

    def test_the_proxy_refuses(self):
        broker = self.fake(FakeBroker())
        proxy = self.fake(FakeProxy(password="pw%40test%2F1", status=403))
        self.env(broker=broker, proxy=proxy)
        with self.assertRaises(sp_github.Unavailable) as cm:
            sp_github.Api("acme").get("/repos/acme/shop-web")
        self.assertIn("403", str(cm.exception))
        self.assert_silent(cm.exception)

    def test_a_proxy_address_that_cannot_be_used(self):
        broker = self.fake(FakeBroker())
        for bad in ("https://step:pw-test@127.0.0.1:1", "http://step:pw-test@127.0.0.1:x", "pw-test", "http://"):
            self.env(broker=broker, proxy=bad)
            with self.assertRaises(sp_github.Unavailable, msg=bad) as cm:
                sp_github.Api("acme").get("/x")
            self.assert_silent(cm.exception)


class TestAddressTests(Case):
    def test_only_a_loopback_address_is_taken(self):
        broker = self.fake(FakeBroker())
        for bad in ("http://example.test:80", "http://10.0.0.1:80", "http://localhost:80", "http://0.0.0.0:80",
                    "https://127.0.0.1:443", "http://127.0.0.1.example.test:80", "http://user@127.0.0.1:80",
                    "http://127.0.0.1:80@example.test", "http://127.0.0.1:80/x", "http://127.0.0.1", "127.0.0.1:80",
                    "http://127.0.0.1:x", "http://[::2]:80", "http://127.0.0.1:80?x", "http://2130706433:80"):
            self.env(broker=broker, github=bad)
            with self.assertRaises(sp_github.Unavailable, msg=bad) as cm:
                sp_github.Api("acme")
            self.assert_silent(cm.exception)
        self.assertEqual(broker.requests, [], "a token was asked for with a test address that is refused")

    def test_the_real_host_without_it(self):
        self.env()
        self.assertEqual(sp_github.api_base(), "https://api.github.com")
        for good in ("http://127.0.0.1:8080", "http://127.0.0.1:8080/", "http://[::1]:8080"):
            self.env(github=good)
            self.assertEqual(sp_github.api_base(), good.rstrip("/"))


class RealHostTests(Case):
    """api.github.com itself, with the request function replaced: no connection is made."""

    def setUp(self):
        self.env(proxy="http://step:pw-test@127.0.0.1:1")
        self.sent = []
        self.answers = []
        for target, name, new in ((sp_github, "token", lambda owner, **kw: ("ghs_test", [])),
                                  (sp_github.sp_io, "request", self.request)):
            patch = mock.patch.object(target, name, new)
            patch.start()
            self.addCleanup(patch.stop)

    def request(self, base, path, **kw):
        self.sent.append((base, path, kw["through"]))
        status, location = self.answers.pop(0) if self.answers else (200, None)
        headers = http.client.HTTPMessage()
        if location:
            headers["Location"] = location
        return status, headers, b"[]"

    def test_the_host_and_the_proxy(self):
        self.answers = [(302, "https://api.github.com:443/b"), (301, "https://API.GitHub.com/c?x=1"), (307, "d")]
        self.assertEqual(sp_github.Api("acme").get("/a")[0], 200)
        self.assertEqual([p for _, p, _ in self.sent], ["/a", "/b", "/c?x=1", "/d"])
        self.assertEqual({(b, proxy) for b, _, proxy in self.sent},
                         {("https://api.github.com", "http://step:pw-test@127.0.0.1:1")})

    def test_no_other_address(self):
        for target in ("http://api.github.com/x", "https://api.github.com:444/x", "https://github.com/x",
                       "https://api.github.com.example.test/x", "https://api.github.com@example.test/x",
                       "https://example.test\\@api.github.com/x", "https://uploads.github.com/x"):
            del self.sent[:]
            self.answers = [(302, target)]
            with self.assertRaises(sp_github.Unavailable, msg=target):
                sp_github.Api("acme").get("/a")
            self.assertEqual(len(self.sent), 1, target)


class ApiCase(Case):
    def setUp(self):
        self.github = self.fake(FakeGitHub())
        self.broker = self.fake(FakeBroker(tokens={"acme": ["ghs_test", "ghs_test2"]},
                                           missing={"acme": ["old-tool"]}))
        self.env(broker=self.broker, github=self.github)
        self.waits = []

    def api(self, **kw):
        kw.setdefault("sleep", self.waits.append)
        kw.setdefault("clock", lambda: 1000.0)
        return sp_github.Api("acme", **kw)

    def values_sent(self):
        return [r.headers.get("authorization") for r in self.github.requests]


class GetTests(ApiCase):
    def test_status_headers_and_json(self):
        self.github.on("/repos/acme/shop-web", {"full_name": "acme/shop-web"}, headers={"X-Said": "1"})
        api = self.api()
        self.assertEqual(api.missing, ["old-tool"])
        status, headers, data = api.get("/repos/acme/shop-web")
        self.assertEqual((status, headers.get("x-said"), data), (200, "1", {"full_name": "acme/shop-web"}))
        req, = self.github.requests
        self.assertEqual(req.headers["authorization"], "Bearer ghs_test")
        self.assertEqual(req.headers["accept"], "application/vnd.github+json")
        self.assertIn("x-github-api-version", req.headers)
        self.assertTrue(req.headers["user-agent"], "GitHub refuses a request without one")
        self.assertNotIn(helpers.BEARER, str(req))

    def test_an_error_status_is_returned(self):
        self.github.on("/a", {"message": "Dependabot alerts are disabled for this repository."}, status=403)
        self.github.on("/b", b"<html>", status=502)
        api = self.api()
        self.assertEqual(api.get("/a")[::2], (403, {"message": "Dependabot alerts are disabled for this repository."}))
        self.assertEqual(api.get("/b")[::2], (502, None))
        self.assertEqual(api.get("/gone")[0], 404)
        self.assertEqual(self.waits, [])

    def test_a_200_that_cannot_be_read_is_unavailable(self):
        self.github.on("/a", b"[1,")
        self.github.on("/b", b"[" * 100_000)
        api = self.api()
        for path in ("/a", "/b"):
            with self.assertRaises(sp_github.Unavailable) as cm:
                api.get(path)
            self.assert_silent(cm.exception)

    def test_size_and_time(self):
        self.github.on("/big", b"[" + b"1," * 1000 + b"1]")

        def never(req, handler):
            handler.server.fake.done.wait(5)

        self.github.on_call("/slow", never)
        api = self.api()
        with self.assertRaises(sp_github.TooBig) as cm:
            api.get("/big", limit=100)
        self.assert_silent(cm.exception)
        api._timeout = 0.3  # for the slow one alone: a loaded machine must not time out the rest
        with self.assertRaises(sp_github.Unavailable) as cm:
            api.get("/slow")
        self.assert_silent(cm.exception)

    def test_a_lost_read_is_asked_once_more(self):
        for path, lost in (("/a", drop), ("/b", cut_short)):
            self.github.on_call(path, lost)
            self.github.on(path, [1])
            del self.waits[:]
            self.assertEqual(self.api().get(path)[::2], (200, [1]), lost.__name__)
            self.assertEqual(self.waits, [2], lost.__name__)

    def test_one_more_ask_for_an_owner(self):
        for path in ("/a", "/b"):
            self.github.on_call(path, drop)
            self.github.on(path, [])
        api = self.api()
        self.assertEqual(api.get("/a")[0], 200)
        with self.assertRaises(sp_github.Unavailable) as cm:
            api.get("/b")
        self.assert_silent(cm.exception)
        self.assertEqual((self.waits, self.github.paths()), ([2], ["/a", "/a", "/b"]))

    def test_the_path_is_on_this_host(self):
        api = self.api()
        for bad in ("repos/acme", "@example.test/x", "https://example.test/x", "/a b", "/a\r\nX: 1"):
            with self.assertRaises(sp_github.Unavailable, msg=bad) as cm:
                api.get(bad)
            self.assert_silent(cm.exception)
        self.assertEqual(self.github.requests, [])


class PathTests(ApiCase):
    def test_every_part_is_encoded(self):
        path = sp_github.url_path("repos", "acme", "shop web", "git", "trees", "a#b?c%2e/..", recursive=1)
        self.assertEqual(path, "/repos/acme/shop%20web/git/trees/a%23b%3Fc%252e%2F..?recursive=1")
        self.github.on(path, {"ok": True})
        self.assertEqual(self.api().get(path)[0], 200)
        self.assertEqual(self.github.paths(), [path])

    def test_a_query_value_is_encoded(self):
        self.assertEqual(sp_github.url_path("x", state="open", after="a&b=c #"), "/x?state=open&after=a%26b%3Dc+%23")

    def test_a_part_that_would_walk_is_refused(self):
        for bad in ("", ".", "..", None, "a\ud800"):
            with self.assertRaises(sp_github.Unavailable, msg=repr(bad)):
                sp_github.url_path("repos", "acme", bad)


class RedirectTests(ApiCase):
    def test_on_the_same_host(self):
        # A renamed repository: GitHub answers with its number.
        self.github.on("/repos/acme/old-tool", status=301, headers={"Location": self.github.url + "/repositories/7"})
        self.github.on("/repositories/7", status=307, headers={"Location": "8?x=1"})
        self.github.on("/repositories/8?x=1", {"full_name": "acme/shop-web"})
        status, _, data = self.api().get("/repos/acme/old-tool")
        self.assertEqual((status, data), (200, {"full_name": "acme/shop-web"}))
        self.assertEqual(self.values_sent(), ["Bearer ghs_test"] * 3)

    def test_never_to_another_host(self):
        other = self.fake(FakeGitHub())
        port = other.url.rsplit(":", 1)[1]
        targets = [other.url + "/x", "//127.0.0.1:%s/x" % port, "https://api.github.com/x", "https://example.test/x",
                   self.github.url.replace("http:", "https:") + "/x", self.github.url + "@example.test/x",
                   "http://user@" + self.github.url[len("http://"):] + "/x", "http://[", None]
        api = self.api()
        for i, target in enumerate(targets):
            self.github.on("/r%d" % i, status=302, headers={"Location": target} if target else {})
            with self.assertRaises(sp_github.Unavailable, msg=target) as cm:
                api.get("/r%d" % i)
            self.assert_silent(cm.exception)
        self.assertEqual(other.requests, [])
        self.assertEqual(len(self.github.requests), len(targets))

    def test_at_most_three(self):
        for i in range(5):
            self.github.on("/%d" % i, status=302, headers={"Location": "/%d" % (i + 1)})
        with self.assertRaises(sp_github.Unavailable):
            self.api().get("/0")
        self.assertEqual(self.github.paths(), ["/0", "/1", "/2", "/3"])
        self.assertEqual(self.api().get("/2")[0], 404)  # three are followed: 3, 4, 5


class RenewTests(ApiCase):
    def test_a_401_asks_for_a_new_token_once(self):
        self.github.on("/a", {"message": "Bad credentials"}, status=401)
        self.github.on("/a", [])
        self.assertEqual(self.api().get("/a")[::2], (200, []))
        self.assertEqual(self.values_sent(), ["Bearer ghs_test", "Bearer ghs_test2"])
        self.assertEqual(len(self.broker.requests), 2)

    def test_then_it_is_unavailable(self):
        self.github.on("/a", status=401)
        api = self.api()
        for _ in range(2):
            with self.assertRaises(sp_github.Unavailable) as cm:
                api.get("/a")
            self.assert_silent(cm.exception)
        self.assertEqual((len(self.github.requests), len(self.broker.requests)), (3, 2))

    def test_the_approval_ended_meanwhile(self):
        self.github.on("/a", status=401)
        api = self.api()
        self.broker.tokens = {}
        with self.assertRaises(sp_github.Refused) as cm:
            api.get("/a")
        self.assert_silent(cm.exception)


class LimitTests(ApiCase):
    def limited(self, path, status, headers, message="x"):
        self.github.on(path, {"message": message}, status=status, headers=headers)

    def test_one_wait_then_the_answer(self):
        cases = [(403, {"Retry-After": "30"}, "x", 30), (429, {"Retry-After": "0"}, "x", 0),
                 (403, {"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "1040"}, "x", 41),
                 (403, {"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "900"}, "x", 1),
                 (403, {"X-RateLimit-Remaining": "0"}, "x", 60), (429, {}, "x", 60),
                 (403, {}, "You have exceeded a secondary rate limit.", 60),
                 (403, {"Retry-After": "Wed, 21 Oct 2026 07:28:00 GMT"}, "x", 60)]
        for i, (status, headers, message, want) in enumerate(cases):
            path = "/%d" % i
            self.limited(path, status, headers, message)
            self.github.on(path, [i])
            del self.waits[:]
            self.assertEqual(self.api().get(path)[::2], (200, [i]), cases[i])
            self.assertEqual(self.waits, [want], cases[i])

    def test_one_wait_for_an_owner(self):
        self.limited("/a", 403, {"Retry-After": "5"})
        self.github.on("/a", [])
        self.limited("/b", 429, {"Retry-After": "5"})
        api = self.api()
        api.get("/a")
        with self.assertRaises(sp_github.Limited) as cm:
            api.get("/b")
        self.assert_silent(cm.exception)
        self.assertEqual(self.waits, [5])
        self.assertEqual(self.github.paths(), ["/a", "/a", "/b"])

    def test_a_longer_wait_is_not_waited(self):
        for headers in ({"Retry-After": "61"}, {"Retry-After": "9" * 12},
                        {"X-RateLimit-Remaining": "0", "X-RateLimit-Reset": "4600"}):
            self.github.routes.clear()
            self.limited("/a", 403, headers)
            with self.assertRaises(sp_github.Limited):
                self.api().get("/a")
        self.assertEqual(self.waits, [])

    def test_a_403_that_is_no_limit(self):
        self.limited("/a", 403, {"X-RateLimit-Remaining": "4999"}, "Resource not accessible by integration")
        self.assertEqual(self.api().get("/a")[0], 403)
        self.assertEqual(self.waits, [])


class PagesTests(ApiCase):
    def link(self, path, next_path):
        return {"Link": '<%s%s>; rel="next", <%s/last>; rel="last"' % (self.github.url, next_path, self.github.url)}

    def test_every_page(self):
        self.github.on("/x?per_page=100", [1, 2], headers=self.link("/x", "/r/7/x?after=a,b"))
        self.github.on("/r/7/x?after=a,b", [3], headers={"Link": '<%s/x>; rel="prev"' % self.github.url})
        self.assertEqual(self.api().pages("/x?per_page=100"), ([1, 2, 3], False))

    def test_cut_at_most(self):
        self.github.on("/x", [0], headers=self.link("/x", "/x"))
        self.assertEqual(self.api().pages("/x", most=3), ([0, 0, 0], True))
        self.assertEqual(len(self.github.requests), 3)
        del self.github.requests[:]
        self.assertEqual(len(self.api().pages("/x")[0]), 50)

    def test_a_link_to_another_host_is_an_error(self):
        other = self.fake(FakeGitHub())
        api = self.api()
        for i, target in enumerate((other.url + "/x", "https://example.test/x")):
            self.github.on("/%d" % i, [1], headers={"Link": '<%s>; rel="next"' % target})
            for most in (1, 50):
                with self.assertRaises(sp_github.Unavailable, msg=target) as cm:
                    api.pages("/%d" % i, most=most)
                self.assert_silent(cm.exception)
        self.assertEqual(other.requests, [])

    def test_a_page_that_is_no_list(self):
        self.github.on("/a", {"message": "Dependabot alerts are disabled for this repository."}, status=403)
        self.github.on("/b", [1], headers=self.link("/b", "/c"))
        self.github.on("/c", {"message": "Server Error\u202e" + "x" * 500}, status=500)
        self.github.on("/d", {"total": 1})
        api = self.api()
        with self.assertRaises(sp_github.Status) as cm:
            api.pages("/a")
        self.assertEqual((cm.exception.status, cm.exception.message),
                         (403, "Dependabot alerts are disabled for this repository."))
        with self.assertRaises(sp_github.Status) as cm:
            api.pages("/b")
        self.assertEqual((cm.exception.status, cm.exception.message), (500, ("Server Error" + "x" * 500)[:200]))
        with self.assertRaises(sp_github.Unavailable):
            api.pages("/d")


class QuietTests(ApiCase):
    def test_nothing_is_printed(self):
        self.github.on("/a", [1])
        self.github.on("/b", status=401)
        self.github.on("/c", status=429, headers={"Retry-After": "1"})
        out, err = io.StringIO(), io.StringIO()
        with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
            api = self.api()
            api.get("/a")
            for path in ("/b", "/c"):
                with contextlib.suppress(sp_github.Unavailable, sp_github.Limited):
                    api.get(path)
        self.assertEqual((out.getvalue(), err.getvalue()), ("", ""))
        self.assertNotIn("ghs_", repr(api))


if __name__ == "__main__":
    unittest.main()
