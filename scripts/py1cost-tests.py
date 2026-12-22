#!/usr/bin/env python3
"""Run the 1cost app's python tests, one process per test class, several at a time.

The suite is 418 tests that each start python subprocesses; run one after another
(`unittest discover`) it took 176 s on 6 cores, and 49 s this way. Every class still runs, in its own
process, so a class can no longer lean on what another left in os.environ or the
working directory. Nothing is skipped: the classes come from the same discovery
`unittest discover` does, a class that fails to import fails the run, and the run
fails unless each class reports exactly the number of tests discovery found in it.

Stdlib only, like the tests. Used by scripts/test.sh and .github/workflows/ci.yml.
"""
import concurrent.futures
import os
import re
import subprocess
import sys
import time
import unittest

TESTS = os.path.normpath(os.path.join(
    os.path.dirname(os.path.abspath(__file__)),
    "..", "internal", "apps", "catalog", "testdata", "1cost_tests"))


def classes():
    """Return {"module.Class": test count} for every discovered test."""
    sys.dont_write_bytecode = True
    loader = unittest.TestLoader()
    suite = loader.discover(TESTS, top_level_dir=TESTS)
    if loader.errors:
        sys.stderr.write("".join(loader.errors))
        sys.exit("py1cost-tests: a test module failed to load")
    found = {}

    def walk(node):
        for item in node:
            if isinstance(item, unittest.TestSuite):
                walk(item)
            else:
                name = "%s.%s" % (type(item).__module__, type(item).__qualname__)
                found[name] = found.get(name, 0) + 1

    walk(suite)
    if not found:
        sys.exit("py1cost-tests: no tests found under " + TESTS)
    return found


def run(name):
    start = time.monotonic()
    p = subprocess.run(
        [sys.executable, "-B", "-m", "unittest", name],
        cwd=TESTS, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    # The last such line is unittest's own summary; a test can print one before it.
    ran = re.findall(r"^Ran (\d+) tests? in ", p.stdout, re.M)
    return name, p.returncode, int(ran[-1]) if ran else -1, p.stdout, time.monotonic() - start


def main():
    want = classes()
    jobs = os.cpu_count() or 2
    start = time.monotonic()
    failed = 0
    ran = 0
    # Longest classes first would need a stored timing; submit order does not
    # change the result, only how even the load is.
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs) as pool:
        for name, rc, n, out, secs in pool.map(run, sorted(want)):
            if rc != 0 or n != want[name]:
                failed += 1
                print("FAIL %s (exit %d, ran %d of %d tests, %.1fs)" % (name, rc, n, want[name], secs))
                print(out)
            else:
                ran += n
                print("ok   %s (%d tests, %.1fs)" % (name, n, secs))
    total = sum(want.values())
    print("py1cost-tests: %d of %d tests passed in %d classes, %d at a time, %.0fs" % (
        ran, total, len(want), jobs, time.monotonic() - start))
    if failed or ran != total:
        sys.exit(1)


if __name__ == "__main__":
    main()
