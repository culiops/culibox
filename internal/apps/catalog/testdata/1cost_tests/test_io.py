import os
import unittest
from unittest import mock

import helpers
import oc_io


class PaidCapTests(unittest.TestCase):
    def cap(self, value):
        env = {} if value is None else {"APP_PAID_AWS_PER_RUN": value}
        with mock.patch.dict(os.environ, env, clear=True):
            return oc_io.paid_cap("aws")

    def test_a_number_is_the_cap(self):
        self.assertEqual(self.cap("25"), 25)
        self.assertEqual(self.cap("0"), 0)

    def test_unset_means_the_source_is_off(self):
        self.assertIsNone(self.cap(None))

    def test_an_unreadable_cap_turns_the_source_off_never_to_no_cap(self):
        for bad in ("", " ", "abc", "-1", "1.5", "2²", "٣", "25\n", " 25", "1e3"):
            self.assertIsNone(self.cap(bad), repr(bad))

    def test_the_name_is_upper_cased_with_dashes_as_underscores(self):
        with mock.patch.dict(os.environ, {"APP_PAID_MY_SRC_PER_RUN": "7"}, clear=True):
            self.assertEqual(oc_io.paid_cap("my-src"), 7)


class TodayTests(unittest.TestCase):
    def test_the_clock_is_utc_today(self):
        with mock.patch.dict(os.environ, {}, clear=True):
            now = oc_io.datetime.datetime.now(oc_io.datetime.timezone.utc).date()
            self.assertIn(oc_io.today_utc() - now, (oc_io.datetime.timedelta(0), oc_io.datetime.timedelta(days=1)))

    def test_tests_can_pin_the_day_with_onecost_today(self):
        with mock.patch.dict(os.environ, {"ONECOST_TODAY": "2026-12-21"}, clear=True):
            self.assertEqual(oc_io.today_utc().isoformat(), "2026-12-21")

    def test_an_unreadable_pin_is_ignored_not_a_crash(self):
        with mock.patch.dict(os.environ, {"ONECOST_TODAY": "tomorrow"}, clear=True):
            self.assertIsInstance(oc_io.today_utc(), oc_io.datetime.date)


class OutputTests(unittest.TestCase):
    def test_write_then_read(self):
        with helpers.workdir():
            oc_io.write_output({"a": 1})
            self.assertFalse(os.path.exists(os.path.join("out", "output.json.tmp")))
            os.rename(os.path.join("out"), os.path.join("in-out"))
            os.makedirs(os.path.join("in", "fetch"))
            os.rename(os.path.join("in-out", "output.json"), os.path.join("in", "fetch", "output.json"))
            self.assertEqual(oc_io.read_input("fetch"), {"a": 1})
            self.assertIsNone(oc_io.read_input("nope"))

    def test_an_output_over_900_kib_is_refused(self):
        with helpers.workdir():
            with self.assertRaises(ValueError):
                oc_io.write_output({"x": "y" * (900 * 1024)})
            self.assertFalse(os.path.exists(os.path.join("out", "output.json")))


if __name__ == "__main__":
    unittest.main()
