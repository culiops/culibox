import json
import os
import time
import unittest

import helpers
import sp_io
import sp_text
from fake_github import FakeBroker, FakeGitHub


class OutputTests(unittest.TestCase):
    def test_write_then_read(self):
        with helpers.workdir():
            sp_io.write_output({"a": "é"})
            self.assertFalse(os.path.exists(os.path.join("out", "output.json.tmp")))
            with open(os.path.join("out", "output.json"), encoding="utf-8") as f:
                self.assertEqual(json.load(f), {"a": "é"})

    def test_the_inputs_of_a_step(self):
        inputs = {"collect": '{"n":1}', "_github/repos.json": '{"r":[]}', "_feedback/feedback.json": '{"f":[]}'}
        with helpers.workdir(inputs=inputs):
            self.assertEqual(sp_io.read_input("collect"), {"n": 1})
            self.assertEqual(sp_io.read_input("_github", "repos.json"), {"r": []})
            self.assertEqual(sp_io.read_input("_feedback", "feedback.json"), {"f": []})
            self.assertIsNone(sp_io.read_input("rank"))

    def test_an_output_over_900_kib_is_refused(self):
        with helpers.workdir():
            with self.assertRaises(ValueError):
                sp_io.write_output({"x": "y" * (900 * 1024)})
            self.assertFalse(os.path.exists(os.path.join("out", "output.json")))


class CleanTests(unittest.TestCase):
    def test_control_format_and_separator_characters_are_dropped(self):
        # Cc, Cf (zero width, bidirectional), Zl, Zp, and a lone surrogate, which no file or database takes.
        dirty = "a\x00\n\t\x1b\x7f\x85b\u200b\u202e\u2066\ufeffc\u2028d\u2029e\ud800f"
        self.assertEqual(sp_text.clean(dirty), "abcdef")

    def test_every_python_cleans_a_name_the_same_way(self):
        # A fix's id holds a folder's name, so it must not change with the Python that reads it. Python 3.11 does not
        # know these: format characters of Unicode 15, dropped everywhere, and two emoji, kept and told apart.
        self.assertEqual(sp_text.clean("a\U00013439\U0001343fb"), "ab")
        for name in ("svc-\U0001fae8", "svc-\U0001fa77"):
            self.assertEqual(sp_text.clean(name), name)

    def test_other_text_stays(self):
        self.assertEqual(sp_text.clean("shop web é 漢 [x](y) <b>"), "shop web é 漢 [x](y) <b>")

    def test_cut_after_dropping(self):
        self.assertEqual(sp_text.clean("\u200b" * 50 + "x" * 400), "x" * 200)
        self.assertEqual(sp_text.clean("x" * 40, 24), "x" * 24)

    def test_what_is_not_text_is_empty(self):
        for value in (None, 7, ["a"], {"a": 1}, b"a"):
            self.assertEqual(sp_text.clean(value), "", repr(value))


class RequestTests(unittest.TestCase):
    def setUp(self):
        self.server = FakeGitHub()
        self.addCleanup(self.server.close)

    def get(self, path, **kw):
        return sp_io.request(self.server.url, path, **kw)

    def test_status_headers_and_bytes(self):
        self.server.on("/a?b=1", b"hello", status=201, headers={"X-Said": "yes"})
        status, headers, data = self.get("/a?b=1")
        self.assertEqual((status, headers.get("x-said"), data), (201, "yes", b"hello"))

    def test_a_redirect_is_returned_not_followed(self):
        self.server.on("/a", status=302, headers={"Location": "/b"})
        self.assertEqual(self.get("/a")[0], 302)
        self.assertEqual(self.server.paths(), ["/a"])

    def test_the_size_is_bounded(self):
        self.server.on("/a", b"x" * 1001)
        with self.assertRaises(sp_io.TooBig):
            self.get("/a", limit=1000)
        self.assertEqual(len(self.get("/a", limit=1001)[2]), 1001)

    def test_the_size_is_bounded_when_no_length_is_said(self):
        def endless(req, handler):
            handler.send_response(200)
            handler.end_headers()
            while not handler.server.fake.done.is_set():
                handler.wfile.write(b"x" * 4096)

        self.server.on_call("/a", endless)
        with self.assertRaises(sp_io.TooBig):
            self.get("/a", limit=100_000)

    def test_an_answer_cut_short_is_not_an_answer(self):
        def short(req, handler):
            handler.send_response(200)
            handler.send_header("Content-Length", "100")
            handler.end_headers()
            handler.wfile.write(b"[]")

        self.server.on_call("/a", short)
        with self.assertRaises(sp_io.Unavailable):
            self.get("/a")

    def test_the_whole_request_has_a_time_limit(self):
        # Each byte comes well inside the socket's own limit: only a limit on the whole request ends this.
        def drip(head):
            def call(req, handler):
                done = handler.server.fake.done
                handler.wfile.write(head)
                for _ in range(300):  # 6 s, then it ends by itself: a lost limit fails the test, never hangs it
                    if done.wait(0.02):
                        return
                    handler.wfile.write(b"x")

            return call

        unix = FakeBroker(unix=True)
        self.addCleanup(unix.close)
        for where, head in (("body", b"HTTP/1.1 200 OK\r\n\r\n"), ("headers", b"HTTP/1.1 200 OK\r\nX-Slow: ")):
            unix.answer = drip(head)
            self.server.on_call("/" + where, drip(head))
            for server in (self.server, unix):
                start = time.monotonic()
                with self.assertRaises(sp_io.Unavailable, msg=(server.url, where)) as cm:
                    sp_io.request(server.url, "/" + where, timeout=0.3)
                self.assertIn("timed out", str(cm.exception), (server.url, where))
                # The words alone prove little: the connection must be cut at the limit, not when the answer ends.
                self.assertLess(time.monotonic() - start, 4, (server.url, where))

    def test_no_answer(self):
        self.server.close()
        with self.assertRaises(sp_io.Unavailable):
            self.get("/a")

    def test_a_failure_says_nothing_of_the_headers(self):
        for value in ("Bearer ghs_test\nx", "Bearer ghs_test\u0100"):
            with self.assertRaises(sp_io.Unavailable) as cm:
                self.get("/a", headers={"Authorization": value})
            self.assertNotIn("ghs_", helpers.everything_said(cm.exception))


if __name__ == "__main__":
    unittest.main()
