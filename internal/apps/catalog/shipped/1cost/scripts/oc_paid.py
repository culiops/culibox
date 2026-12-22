"""The one place the app calls the AWS CLI, and the counter that bounds paid requests.

A Cost Explorer request costs money, each page is a request, and a request is
counted when it is attempted (a failed call is still billed). STS and CloudTrail
LookupEvents are free: they pass no counter and are never counted.
"""
import json
import os
import subprocess
import time

# The engine's env allow-list never passes ONECOST_*, so only tests set this.
AWS_CLI = os.environ.get("ONECOST_AWS_CLI", "/usr/local/bin/aws")

STDERR_TAIL_BYTES = 400

# A step's own deadline for starting a paid or CloudTrail call: the engine kills a step at its limit (15 minutes)
# and then never reads its paid count, so it charges the whole cap. One call can take run_aws's 60 s timeout, so a
# call may start until 15 min - 60 s (the call) - 60 s (slack) after the step began.
STEP_DEADLINE_SECONDS = 15 * 60 - 60 - 60


class BudgetStop(Exception):
    """The next paid request would go over the per-run cap."""


class AwsError(Exception):
    """An AWS CLI call failed or answered something that is not a JSON object."""

    def __init__(self, message, code=-1, stderr_tail=""):
        super().__init__(message)
        self.code = code
        self.stderr_tail = stderr_tail


class TimeStop(BudgetStop):
    """The step's time is used up: no new request starts (handled like a spent cap)."""


class PaidCounter:
    """The paid requests of one run, bounded by a cap and, when given, by a monotonic-clock deadline.

    The deadline is the step's: a step started at monotonic time t0 passes t0 + STEP_DEADLINE_SECONDS."""

    def __init__(self, cap, deadline=None, clock=time.monotonic):
        self.cap = cap
        self.used = 0
        self.deadline = deadline
        self.clock = clock

    def check_time(self):
        """Raise TimeStop when the deadline has passed. Free calls (CloudTrail) check this too."""
        if self.deadline is not None and self.clock() > self.deadline:
            raise TimeStop("step time is nearly up (%d s used), so no new request starts" % STEP_DEADLINE_SECONDS)

    def charge(self):
        """Count one request, or raise TimeStop past the deadline or BudgetStop before it would pass the cap."""
        self.check_time()
        if self.used + 1 > self.cap:
            raise BudgetStop("paid request %d would pass the cap of %d" % (self.used + 1, self.cap))
        self.used += 1


def _tail(raw):
    """The last 400 bytes of stderr as text; a cut inside a character drops that character."""
    if not raw:
        return ""
    text = raw.decode("utf-8", "replace").encode("utf-8")
    if len(text) > STDERR_TAIL_BYTES:
        text = text[-STDERR_TAIL_BYTES:]
        while text and (text[0] & 0xC0) == 0x80:
            text = text[1:]
    return text.decode("utf-8", "replace")


def run_aws(args, counter, runner=subprocess.run, timeout=60):
    """Run one AWS CLI call and return its JSON object.

    With a counter the request is charged first (BudgetStop raises before any
    process starts). The CLI never retries (AWS_MAX_ATTEMPTS=1) and never pages
    on its own (--no-paginate): the app pages itself, so every page is counted.

    Cost Explorer ("ce") costs money, so a "ce" call without a counter is a bug
    in the caller and raises ValueError before anything runs. A call that cannot
    even start (no such file, no permission, a NUL byte in an argument) is an
    AwsError, and it is still counted: the charge comes first.
    """
    if args and args[0] == "ce" and counter is None:
        raise ValueError("a Cost Explorer call must pass a PaidCounter")
    if counter is not None:
        counter.charge()
    argv = [AWS_CLI] + list(args) + ["--output", "json", "--no-paginate"]
    env = dict(os.environ)
    env.update({"AWS_MAX_ATTEMPTS": "1", "AWS_RETRY_MODE": "standard", "AWS_PAGER": ""})
    try:
        proc = runner(argv, env=env, capture_output=True, timeout=timeout, check=False)
    except subprocess.TimeoutExpired:
        raise AwsError("aws call timed out after %d seconds" % timeout) from None
    except (OSError, ValueError) as e:
        raise AwsError("aws could not be started: %s" % e.__class__.__name__) from None
    if proc.returncode != 0:
        raise AwsError("aws exited with code %d" % proc.returncode, proc.returncode, _tail(proc.stderr))
    try:
        body = json.loads((proc.stdout or b"").decode("utf-8"))
    except ValueError:  # includes UnicodeDecodeError and JSONDecodeError
        raise AwsError("aws answered something that is not JSON", 0) from None
    if not isinstance(body, dict):
        raise AwsError("aws answered JSON that is not an object", 0)
    return body


def pages(args, counter, token_in, token_out, max_pages, runner=subprocess.run):
    """Follow a token through up to max_pages calls; return (pages, complete).

    token_out is the key of the answer that carries the next token, token_in the
    option that hands it back (NextPageToken -> --next-page-token). complete is
    False when max_pages was reached with a token left. BudgetStop propagates:
    the pages already read are not returned. A token that is present but not a
    non-empty string is a malformed answer (AwsError), never the end of the
    walk; null, "" or no token at all is the end.
    """
    got = []
    token = None
    while len(got) < max_pages:
        call = list(args)
        if token:
            call += [token_in, token]
        body = run_aws(call, counter, runner=runner)
        got.append(body)
        token = body.get(token_out)
        if token is None or token == "":
            return got, True
        if not isinstance(token, str):
            raise AwsError("aws answered a page token that is not a string", 0)
    return got, False
