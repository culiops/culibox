#!/usr/bin/env python3
"""Run the python tests of the shipped apps, one process per test class, several at a time.

Each internal/apps/catalog/testdata/<app>_tests folder is one app's. A folder is discovered in its own process,
and each of its classes runs in its own, with that folder as the working one: the apps use the same module names
(helpers, test_io), so no process may import two of them.

The 1cost suite is 418 tests that each start python subprocesses; run one after another (`unittest discover`) it
took 176 s on 6 cores, and 49 s this way. Nothing is skipped: the classes come from the same discovery `unittest
discover` does, a class that fails to import fails the run, a folder with no tests fails it, and the run fails
unless each class reports exactly the number of tests discovery found in it.

Stdlib only, like the tests. Used by scripts/test.sh and .github/workflows/ci.yml.
"""
import concurrent.futures
import glob
import json
import os
import re
import subprocess
import sys
import time
import unittest

TESTDATA = os.path.normpath(os.path.join(
    os.path.dirname(os.path.abspath(__file__)),
    "..", "internal", "apps", "catalog", "testdata"))


def discover(folder):
    """In a process of its own: print {"module.Class": test count} of one folder as the last line."""
    sys.dont_write_bytecode = True
    sys.path.insert(0, folder)
    loader = unittest.TestLoader()
    suite = loader.discover(folder, top_level_dir=folder)
    if loader.errors:
        sys.stderr.write("".join(loader.errors))
        sys.exit("pyapps-tests: a test module failed to load")
    found = {}

    def walk(node):
        for item in node:
            if isinstance(item, unittest.TestSuite):
                walk(item)
            else:
                name = "%s.%s" % (type(item).__module__, type(item).__qualname__)
                found[name] = found.get(name, 0) + 1

    walk(suite)
    print("\n" + json.dumps(found))


def classes():
    """Return {(folder, "module.Class"): test count} for every discovered test of every app."""
    folders = sorted(glob.glob(os.path.join(TESTDATA, "*_tests")))
    if not folders:
        sys.exit("pyapps-tests: no *_tests folder under " + TESTDATA)
    want = {}
    for folder in folders:
        p = subprocess.run([sys.executable, "-B", os.path.abspath(__file__), "--discover", folder],
                           cwd=folder, stdout=subprocess.PIPE, text=True)
        if p.returncode != 0:
            sys.exit("pyapps-tests: discovery failed in " + folder)
        found = json.loads(p.stdout.splitlines()[-1])
        if not found:
            sys.exit("pyapps-tests: no tests found under " + folder)
        for name, count in found.items():
            want[(folder, name)] = count
    return want


def run(key):
    folder, name = key
    start = time.monotonic()
    p = subprocess.run(
        [sys.executable, "-B", "-m", "unittest", name],
        cwd=folder, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True)
    # The last such line is unittest's own summary; a test can print one before it.
    ran = re.findall(r"^Ran (\d+) tests? in ", p.stdout, re.M)
    return key, p.returncode, int(ran[-1]) if ran else -1, p.stdout, time.monotonic() - start


def main():
    want = classes()
    jobs = os.cpu_count() or 2
    start = time.monotonic()
    failed = 0
    ran = 0
    # Longest classes first would need a stored timing; submit order does not
    # change the result, only how even the load is.
    with concurrent.futures.ThreadPoolExecutor(max_workers=jobs) as pool:
        for key, rc, n, out, secs in pool.map(run, sorted(want)):
            name = "%s/%s" % (os.path.basename(key[0]), key[1])
            if rc != 0 or n != want[key]:
                failed += 1
                print("FAIL %s (exit %d, ran %d of %d tests, %.1fs)" % (name, rc, n, want[key], secs))
                print(out)
            else:
                ran += n
                print("ok   %s (%d tests, %.1fs)" % (name, n, secs))
    total = sum(want.values())
    print("pyapps-tests: %d of %d tests passed in %d classes, %d at a time, %.0fs" % (
        ran, total, len(want), jobs, time.monotonic() - start))
    if failed or ran != total:
        sys.exit(1)


if __name__ == "__main__":
    if sys.argv[1:2] == ["--discover"]:
        discover(sys.argv[2])
    else:
        main()
