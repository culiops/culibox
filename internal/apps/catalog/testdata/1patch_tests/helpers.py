"""Shared test helpers: the app's scripts folder on sys.path, a work folder shaped like a step's, and a step's
environment pointed at the fake servers of fake_github."""
import sys

# First, before any import of an sp_* module: the scripts folder is part of the
# embedded app, and a __pycache__ there would ship inside it (the unittest
# command passes -B too; this covers a run without it).
sys.dont_write_bytecode = True

import contextlib  # noqa: E402
import os  # noqa: E402
import shutil  # noqa: E402
import tempfile  # noqa: E402
import traceback  # noqa: E402
from unittest import mock  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
APP = "1patch"
APP_DIR = os.path.normpath(os.path.join(HERE, "..", "..", "shipped", APP))
SCRIPTS_DIR = os.path.join(APP_DIR, "scripts")
if SCRIPTS_DIR not in sys.path:
    sys.path.insert(0, SCRIPTS_DIR)

# What a step's requests to the broker carry. Plainly fake.
BEARER = "step-bearer-test"

_PROXY_NAMES = ("HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy", "NO_PROXY",
                "no_proxy")


@contextlib.contextmanager
def workdir(inputs=None, with_state=True):
    """A temporary folder shaped like a step's (state/, in/, out/), made the current folder.

    inputs maps a step id to the text of its output.json; a name with a "/" is a file under in/, such as
    "_github/repos.json". With with_state the state/state.db file exists and is empty, as the engine hands it
    on a first run.
    """
    old = os.getcwd()
    root = tempfile.mkdtemp(prefix="sp-test-")
    try:
        os.makedirs(os.path.join(root, "state"))
        os.makedirs(os.path.join(root, "out"))
        if with_state:
            open(os.path.join(root, "state", "state.db"), "wb").close()
        for name, text in (inputs or {}).items():
            path = os.path.join(root, "in", name if "/" in name else name + "/output.json")
            os.makedirs(os.path.dirname(path), exist_ok=True)
            with open(path, "w", encoding="utf-8") as f:
                f.write(text)
        os.chdir(root)
        yield root
    finally:
        os.chdir(old)
        shutil.rmtree(root, ignore_errors=True)


@contextlib.contextmanager
def step_env(broker=None, github=None, proxy=None):
    """The environment of a step: the broker (a FakeBroker or an address), the fake GitHub (a FakeGitHub or an
    address; None leaves GitHub at its real host) and the proxy's address. Proxy settings of the machine that
    runs the tests never come through. subprocess.run inherits it."""
    env = {k: v for k, v in os.environ.items() if k not in _PROXY_NAMES and not k.startswith(("AGENTBOX_", "SP_"))}
    if broker is not None:
        env["AGENTBOX_BROKER"] = getattr(broker, "url", broker)
        env["AGENTBOX_BROKER_TOKEN"] = BEARER
    if github is not None:
        env["SP_TEST_GITHUB_API"] = getattr(github, "url", github)
    if proxy is not None:
        env["HTTPS_PROXY"] = getattr(proxy, "url", proxy)
    with mock.patch.dict(os.environ, env, clear=True):
        yield


def everything_said(exc):
    """Every text an exception can show: its traceback, and the whole chain behind it, hidden links too."""
    texts, seen, todo = [], set(), [exc]
    while todo:
        e = todo.pop()
        if e is None or id(e) in seen:
            continue
        seen.add(id(e))
        texts.append("".join(traceback.format_exception(type(e), e, e.__traceback__)))
        texts.append(repr(e) + repr(getattr(e, "args", "")) + repr(vars(e)))
        todo += [e.__cause__, e.__context__]
    return "\n".join(texts)
