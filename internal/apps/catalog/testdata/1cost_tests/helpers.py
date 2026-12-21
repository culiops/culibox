"""Shared test helpers: the app's scripts folder on sys.path, and a work folder shaped like a step's."""
import sys

# First, before any import of an oc_* module: the scripts folder is part of the
# embedded app, and a __pycache__ there would ship inside it (the unittest
# command passes -B too; this covers a run without it).
sys.dont_write_bytecode = True

import contextlib  # noqa: E402
import os  # noqa: E402
import shutil  # noqa: E402
import tempfile  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
APP_DIR = os.path.normpath(os.path.join(HERE, "..", "..", "shipped", "1cost"))
SCRIPTS_DIR = os.path.join(APP_DIR, "scripts")
if SCRIPTS_DIR not in sys.path:
    sys.path.insert(0, SCRIPTS_DIR)


@contextlib.contextmanager
def workdir(inputs=None, with_state=True):
    """A temporary folder shaped like a step's (state/, in/, out/), made the current folder.

    inputs maps a step id to the text of its output.json. With with_state the
    state/state.db file exists and is empty, as the engine hands it on a first run.
    """
    old = os.getcwd()
    root = tempfile.mkdtemp(prefix="1cost-test-")
    try:
        os.makedirs(os.path.join(root, "state"))
        os.makedirs(os.path.join(root, "out"))
        if with_state:
            open(os.path.join(root, "state", "state.db"), "wb").close()
        for step, text in (inputs or {}).items():
            os.makedirs(os.path.join(root, "in", step))
            with open(os.path.join(root, "in", step, "output.json"), "w") as f:
                f.write(text)
        os.chdir(root)
        yield root
    finally:
        os.chdir(old)
        shutil.rmtree(root, ignore_errors=True)
