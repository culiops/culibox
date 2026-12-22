#!/usr/bin/env python3
"""The chain harness: the 1cost step scripts, run in the engine's order, with a fake aws.

It is a test double of internal/apps/runner (runner.go, codestep.go, agentstep.go, success.go, feedback_input.go),
written from reading them. What it mirrors:

  * a work folder per step shaped like the box's /work: app/ (a read-only copy), in/<dep>/ (the kept outputs of the
    declared inputs: output.json and the declared files, nothing else), in/_feedback/feedback.json (every code step
    but the migration), state/state.db (a copy, for a step that uses state), out/; the step's cwd is that folder and
    the one command word that names an app file is rewritten to app/<word> (stepbox.CommandArgv);
  * the manifest order, `when` on the earlier step's kept output.json (a skipped step, or one with no output, makes it
    false; a field that is not a number is a broken contract), a dependant that runs only when every input is
    usable (ok, check_failed or skipped) and sees only the inputs that have output;
  * state: the host state is copied in and the copy is committed only when a `state: write` step succeeded (exit 0,
    every declared file there, a valid output.json); the migration runs first when the app version changed;
  * the success rule of a code step (exit 0, declared files, output.json an object under 1 MiB), the kept files (a
    failed step keeps only output.json), the paid-API cap (the run's cap, backfill while the source has no ledger row,
    less what earlier steps were charged, or what the month's ceiling leaves, whichever is smaller; a step with
    nothing left does not start; a count above the cap is budget_hit; no readable count on a failed step charges the
    whole cap) and the ledger;
  * the agent step is replaced by a canned answer per attempt, checked against the step's output schema (a shape
    failure gets the one retry), then the checker (verify): pass, retry (the agent runs once more, then the checker
    again), fail or no verdict is check_failed (the answer is set aside, the report runs without it);
  * a crash, a timeout or a budget stop of the agent step is NOT check_failed: the steps that take it as input
    (verify, report) do not run. The harness does not "fix" that.
  * the feedback snapshot: {"version": 1, "answers": [{finding_id, group, answer, at, run_id}]}, newest first, written
    once per run.

What it simplifies (each is a difference from the engine, not a claim about it):

  * no box, no network layer, no broker: the steps run as plain subprocesses with a small env. The engine's own env
    (APP_PARAM_*, APP_PAID_*, APP_RUN_ID) is checked against the engine's EnvAllow patterns; the test hooks
    (ONECOST_*, FAKE_AWS_*) are extra, and the engine never passes them;
  * no instance row, no step rows, no pauses: a reached month ceiling or an uncounted charge does not pause anything;
  * no run-start state snapshot (state.BeginRun) and no size limits on state or declared files; the declared outputs
    are copied, not read through the safe os.Root reader;
  * the agent: no prompt, no conversation, no schema cost cap; its schema check is a small validator of the keywords
    schemas/analyze.json uses (type, required, additionalProperties, properties, items, enum, pattern, maxLength,
    maxItems, minimum), not the engine's jsonschema library; an agent that exceeds its USD cap is not modelled;
  * the ledger is a JSON file, and the month is the run day's month; the ceiling is the manifest's per_month_usd;
  * the manifest is read with a small reader for the subset app.yaml uses, not the engine's manifest package.

Live mode (--live, for a smoke on a real account): the real `aws` on PATH and the caller's AWS_PROFILE (which must be
set); only the steps named in --steps; only code steps; a work folder under /tmp; the run's request cap from
--paid-cap. It prints per step the paid count the step reported. It never runs the agent.

  chainrun.py --live --work /tmp/1cost-smoke --steps fetch,candidates,detail --paid-cap 15
"""
import argparse
import contextlib
import datetime
import hashlib
import json
import math
import os
import re
import shutil
import sqlite3
import stat
import subprocess
import sys

sys.dont_write_bytecode = True

HERE = os.path.dirname(os.path.abspath(__file__))
APP_DIR = os.path.normpath(os.path.join(HERE, "..", "..", "shipped", "1cost"))
FAKE_AWS = os.path.join(HERE, "fake_aws.py")
SCENARIOS = os.path.join(HERE, "scenarios")

MAX_OUTPUT_JSON = 1 << 20
MIGRATE_STEP = "migrate"
FEEDBACK_INPUT = "_feedback"
MAX_FEEDBACK_ANSWERS = 5000
# stepbox.EnvAllow, the part an app's step may be given by the engine.
ENV_ALLOW = [r"APP_PARAM_.+", r"APP_PAID_.+", r"APP_RUN_ID"]
LIVE_MAX_CAP = 30  # Task 13's hard stop for the whole live smoke; a live run never asks for more (no default: --paid-cap is required)
LIVE_REFUSED_ENV = ("AWS_ACCESS_KEY_ID", "AWS_SECRET_ACCESS_KEY", "AWS_SESSION_TOKEN")  # they beat AWS_PROFILE

OK, CRASH, TIMEOUT, BUDGET_HIT = "ok", "crash", "timeout", "budget_hit"
SCHEMA_INVALID, MISSING_FILE, CHECK_FAILED = "schema_invalid", "missing_file", "check_failed"
SUCCEEDED, FAILED, SKIPPED, NOT_RUN = "succeeded", "failed", "skipped", "not_run"


class HarnessError(Exception):
    """A mistake in how the harness was used (a test bug or a bad flag), never a step failing."""


# ---- the manifest ------------------------------------------------------------

def _scalar(text):
    text = text.strip()
    if text.startswith("[") and text.endswith("]"):
        inner = text[1:-1].strip()
        return [_scalar(p) for p in inner.split(",")] if inner else []
    if len(text) >= 2 and text[0] == text[-1] and text[0] in "\"'":
        return text[1:-1]
    if re.fullmatch(r"-?[0-9]+", text):
        return int(text)
    if re.fullmatch(r"-?[0-9]+\.[0-9]+", text):
        return float(text)
    return text


def _steps_block(text):
    """The steps of app.yaml, for the subset of YAML it uses: `- id:` items, scalar and flow-list values, and one
    level of nested mapping (limits, retry_agent)."""
    head, sep, rest = text.partition("\nsteps:\n")
    if not sep:
        raise HarnessError("app.yaml has no steps")
    steps, cur, sub = [], None, None
    for raw in rest.splitlines():
        if not raw.strip() or raw.lstrip().startswith("#"):
            continue
        indent = len(raw) - len(raw.lstrip())
        line = raw.strip()
        if indent == 0:
            break
        if indent == 2 and line.startswith("- "):
            cur, sub = {}, None
            steps.append(cur)
            line, indent = line[2:], 4
        if indent == 4 and cur is not None:
            key, _, value = line.partition(":")
            if value.strip() == "":
                sub = cur[key] = {}
            else:
                cur[key], sub = _scalar(value), None
        elif indent == 6 and sub is not None:
            key, _, value = line.partition(":")
            sub[key.strip()] = _scalar(value)
        else:
            raise HarnessError("app.yaml: a line the harness reader does not know: %r" % raw)
    return steps


class Manifest:
    def __init__(self, app_dir):
        with open(os.path.join(app_dir, "app.yaml"), encoding="utf-8") as f:
            text = f.read()
        self.version = re.search(r"^version:\s*(\S+)\s*$", text, re.M).group(1)
        self.steps = _steps_block(text)
        self.paid = {}
        block = re.search(r"^    paid_api:\n((?:      .*\n)+)", text, re.M)
        if block:
            vals = dict(re.findall(r"^      ([a-z_]+): (.+)$", block.group(1), re.M))
            self.paid["aws"] = {"price": float(vals["usd_per_request"]), "per_run": int(vals["per_run_requests"]),
                                "per_month_usd": float(vals["per_month_usd"]),
                                "backfill": int(vals["backfill_requests"])}
        for st in self.steps:
            st.setdefault("inputs", [])
            st.setdefault("files", [])
            st.setdefault("sources", "none")

    def step(self, step_id):
        for st in self.steps:
            if st["id"] == step_id:
                return st
        raise HarnessError("no step %r in the manifest" % step_id)


_WHEN = re.compile(r"^\s*([a-z0-9][a-z0-9_-]*)\.([A-Za-z_][A-Za-z0-9_]*)\s*(>=|<=|==|!=|>|<)\s*(-?[0-9.]+)\s*$")


def parse_when(text):
    m = _WHEN.match(text)
    if not m:
        raise HarnessError("a `when` the harness cannot read: %r" % text)
    return m.group(1), m.group(2), m.group(3), float(m.group(4))


def _holds(op, v, want):
    return {">": v > want, ">=": v >= want, "==": v == want, "!=": v != want, "<": v < want, "<=": v <= want}[op]


# ---- canned agent answers ----------------------------------------------------

class Crash:
    """A canned agent attempt that crashes (not a shape failure: no retry, the run goes on without verify and report)."""

    def __init__(self, reason="the agent crashed"):
        self.reason = reason


class Timeout:
    """A canned agent attempt that runs past its limit."""


class AgentContext:
    """What a canned answer given as a function can look at: the attempt number, the engine's retry message (the
    checker's, or the shape failure's), the inputs the agent step would have been given, and a copy of the state."""

    def __init__(self, chain, run, attempt, message, inputs):
        self.attempt, self.message = attempt, message
        self._chain, self._run, self._inputs = chain, run, inputs

    def input(self, step):
        """The parsed output.json of an input that has output, or None."""
        if step not in self._inputs:
            return None
        return self._run.kept_json(step)

    @property
    def state_path(self):
        return self._chain.state_path


def check_schema(value, schema, path="$"):
    """The first problem of value against the schema keywords schemas/analyze.json uses, or None."""
    t = schema.get("type")
    if t == "object":
        if not isinstance(value, dict):
            return "%s is not an object" % path
        for k in schema.get("required", []):
            if k not in value:
                return "%s has no %s" % (path, k)
        props = schema.get("properties", {})
        if schema.get("additionalProperties") is False:
            for k in value:
                if k not in props:
                    return "%s has the unknown key %s" % (path, k)
        for k, v in value.items():
            if k in props:
                p = check_schema(v, props[k], path + "." + k)
                if p:
                    return p
    elif t == "array":
        if not isinstance(value, list):
            return "%s is not an array" % path
        if len(value) > schema.get("maxItems", len(value)):
            return "%s has more than %d items" % (path, schema["maxItems"])
        for i, v in enumerate(value):
            p = check_schema(v, schema.get("items", {}), "%s[%d]" % (path, i))
            if p:
                return p
    elif t == "string":
        if not isinstance(value, str):
            return "%s is not a string" % path
        if len(value) > schema.get("maxLength", len(value)):
            return "%s is longer than %d" % (path, schema["maxLength"])
        if "pattern" in schema and not re.search(schema["pattern"], value):
            return "%s does not match its pattern" % path
    elif t == "number":
        if isinstance(value, bool) or not isinstance(value, (int, float)) or not math.isfinite(value):
            return "%s is not a number" % path
        if value < schema.get("minimum", value):
            return "%s is below %s" % (path, schema["minimum"])
    if "enum" in schema and value not in schema["enum"]:
        return "%s is not one of %s" % (path, schema["enum"])
    return None


# ---- one run ------------------------------------------------------------------

class End:
    def __init__(self, state, cls="", reason=""):
        self.state, self.cls, self.reason = state, cls, reason

    def usable(self):
        return self.state == SKIPPED or self.cls in (OK, CHECK_FAILED)

    def has_output(self):
        return self.cls == OK

    def __repr__(self):
        return "End(%s, %s, %r)" % (self.state, self.cls, self.reason)


class Run:
    """One run: how every step ended, what each kept, what was charged. The test's view of the result."""

    def __init__(self, chain, run_id, today):
        self.chain, self.run_id, self.today = chain, run_id, today
        self.ends = {}
        self.attempts = {}
        self.retried = {}
        self.paid = {}          # source -> charged this run
        self.paid_by_step = {}  # step -> {source: n} summed over its attempts
        self.step_cap = {}      # step -> the caps it was handed, one per attempt
        self.stderr = {}        # step -> the last attempt's stderr text
        self.exit = {}          # step -> the last attempt's exit code
        self.fail_step = self.fail_class = self.fail_reason = ""
        self.check = ""
        self.retries = 0
        self.dir = os.path.join(chain.inst, "runs", run_id)
        self.charged = {}

    # -- what a test reads
    def state_of(self, step):
        return self.ends[step].state

    def class_of(self, step):
        return self.ends[step].cls

    def kept_path(self, step, name="output.json"):
        return os.path.join(self.dir, step, name)

    def kept(self, step, name="output.json"):
        """The text a step kept, or None."""
        try:
            with open(self.kept_path(step, name), encoding="utf-8") as f:
                return f.read()
        except FileNotFoundError:
            return None

    def kept_json(self, step, name="output.json"):
        text = self.kept(step, name)
        return None if text is None else json.loads(text)

    def aws_calls(self):
        """Every argv the fake aws saw in this run, in order."""
        path = self.chain.aws_log(self.run_id)
        if not os.path.exists(path):
            return []
        with open(path) as f:
            return [json.loads(line) for line in f]

    def ce_calls(self):
        return [a for a in self.aws_calls() if a[0] == "ce"]

    @property
    def paid_total(self):
        return sum(self.paid.values())

    def fail(self, step, cls, reason):
        if not self.fail_class:
            self.fail_step, self.fail_class, self.fail_reason = step, cls, reason


class Chain:
    """An instance of the app on disk: its state, its ledger, its answers, and the runs made against them.

    live=False: the fake aws, with the scenario given to run(); live=True: the real aws on PATH."""

    def __init__(self, root, app_dir=APP_DIR, live=False):
        self.root, self.app_dir, self.live = root, app_dir, live
        self.manifest = Manifest(app_dir)
        self.inst = os.path.join(root, "instance")
        self.state_path = os.path.join(self.inst, "state", "state.db")
        self._ledger_path = os.path.join(self.inst, "ledger.json")
        self._feedback_path = os.path.join(self.inst, "feedback.json")
        self._version_path = os.path.join(self.inst, "state_version")
        self._seq = 0
        self.aws_cli = None
        if live:
            self.aws_cli = shutil.which("aws")
            if not self.aws_cli:
                raise HarnessError("--live needs an `aws` on PATH")
        # Every folder the harness makes is 0700 whatever the umask (a umask of 002 would otherwise leave the root
        # group-writable, which a live run's own ownership check refuses on the second pass).
        for sub in (os.path.dirname(self.state_path), os.path.join(root, "logs"), os.path.join(root, "boxes")):
            mkprivate(sub)

    # -- the instance's stores
    def _load(self, path, default):
        try:
            with open(path) as f:
                return json.load(f)
        except FileNotFoundError:
            return default

    def _save(self, path, obj):
        tmp = path + ".tmp"
        with open(tmp, "w") as f:
            json.dump(obj, f)
        os.replace(tmp, path)

    def ledger(self):
        return self._load(self._ledger_path, {"months": {}})

    def has_ledger(self, source):
        return any(source in m for m in self.ledger()["months"].values())

    def month_requests(self, month, source):
        return self.ledger()["months"].get(month, {}).get(source, 0)

    def charge(self, month, source, n):
        led = self.ledger()
        m = led["months"].setdefault(month, {})
        m[source] = m.get(source, 0) + n
        self._save(self._ledger_path, led)

    def answer(self, finding_id, group, answer, at, run_id="0" * 16):
        """A person's answer to a finding, as the store keeps it (the next run's snapshot holds it)."""
        got = self._load(self._feedback_path, [])
        got.append({"finding_id": finding_id, "group": group, "answer": answer, "at": at, "run_id": run_id})
        self._save(self._feedback_path, got)

    def aws_log(self, run_id):
        return os.path.join(self.root, "logs", "aws-%s.log" % run_id)

    def new_run_id(self):
        self._seq += 1
        return hashlib.sha256(("%s|%d|%s" % (self.root, self._seq, datetime.datetime.now().isoformat())).encode()).hexdigest()[:16]

    # -- the run
    def run(self, today=None, scenario=None, canned=None, budget=None, paid_cap=None, steps=None, run_id=None,
            timeout_minutes=None):
        """Run the manifest's steps once, in order.

        today: the day the run is made (the fake run pins it with ONECOST_TODAY; live passes none). scenario: the
        fake aws's scenario (a path, a name under scenarios/, or a dict). canned: the agent's answers, one per
        attempt: a dict, Crash(), Timeout() or a function of an AgentContext returning one of them. budget: the
        monthly budget param. paid_cap: the run's request cap in place of the manifest's (the backfill one on a first
        paid run, else per_run). steps: only these step ids (the rest are not_run). timeout_minutes: replaces every
        step's limits.minutes (a test of a slow step)."""
        if self.live and scenario is not None:
            raise HarnessError("a live run has no scenario")
        if not self.live and today is None:
            raise HarnessError("a fake run needs a pinned day")
        run_id = run_id or self.new_run_id()
        if not re.fullmatch(r"[0-9a-f]{16}", run_id):
            raise HarnessError("a run id is 16 lowercase hex")
        r = Run(self, run_id, today)
        mkprivate(r.dir)
        x = _Exec(self, r, scenario, list(canned or []), budget, paid_cap, steps, timeout_minutes)
        x.go()
        return r


class _Exec:
    """The engine's run loop (runner.go: run.steps, step, checker, agentStep) and code step (codestep.go)."""

    def __init__(self, chain, run, scenario, canned, budget, paid_cap, only, timeout_minutes):
        self.c, self.r, self.m = chain, run, chain.manifest
        self.canned, self.budget, self.paid_cap, self.only = canned, budget, paid_cap, only
        self.timeout_minutes = timeout_minutes
        self.reasons = {}  # step id -> the reason of the last attempt's outcome
        self.month = (run.today or datetime.datetime.now(datetime.timezone.utc).date()).strftime("%Y-%m")
        self.scenario_path = None
        if scenario is not None:
            self.scenario_path = self._scenario_file(scenario)

    def _scenario_file(self, scenario):
        path = os.path.join(self.c.root, "scenario.json")
        if isinstance(scenario, dict):
            with open(path, "w") as f:
                json.dump(scenario, f)
            return path
        src = scenario if os.path.exists(scenario) else os.path.join(SCENARIOS, scenario + ".json")
        shutil.copyfile(src, path)
        return path

    # -- the loop
    def go(self):
        r = self.r
        # The run's one backfill decision (R14): which paid sources were paid for before this run.
        r.charged = {s: self.c.has_ledger(s) for s in self.m.paid}
        self._snapshot_feedback()
        version = self.c._load(self.c._version_path, None)
        if version != self.m.version:
            if not self._migrate():
                for st in self.m.steps:
                    r.ends[st["id"]] = End(NOT_RUN, "", "the state migration did not finish")
                return
        for st in self.m.steps:
            if self.only is not None and st["id"] not in self.only:
                r.ends[st["id"]] = End(NOT_RUN, "", "not selected")
                continue
            self._step(dict(st))

    def _snapshot_feedback(self):
        got = self.c._load(self.c._feedback_path, [])
        got = sorted(got, key=lambda a: a["at"], reverse=True)[:MAX_FEEDBACK_ANSWERS]
        self.snapshot = {"version": 1, "answers": [
            {"finding_id": a["finding_id"], "group": a["group"], "answer": a["answer"], "at": a["at"], "run_id": a["run_id"]}
            for a in got]}

    def _migrate(self):
        st = {"id": MIGRATE_STEP, "kind": "code", "command": ["python3", "-B", "scripts/migrate.py"], "state": "write",
              "sources": "none", "inputs": [], "files": []}
        o = self._code(st)
        self.r.ends[MIGRATE_STEP] = End(SUCCEEDED if o == OK else FAILED, o if o != OK else OK)
        if o == OK:
            self.c._save(self.c._version_path, self.m.version)
            return True
        self.r.fail(MIGRATE_STEP, o, "the state migration failed")
        return False

    def _step(self, st):
        r = self.r
        deps = list(st["inputs"])
        when = None
        if st.get("when"):
            when = parse_when(st["when"])
            if when[0] not in deps:
                deps.append(when[0])
        for d in deps:
            if d not in r.ends or not r.ends[d].usable():
                r.ends[st["id"]] = End(NOT_RUN, "", "input step %s did not finish" % d)
                return
        if when is not None:
            holds, why, broken = self._when_holds(when)
            if broken:
                r.fail(st["id"], broken, why)
                r.ends[st["id"]] = End(FAILED, broken, why)
                return
            if not holds:
                r.ends[st["id"]] = End(SKIPPED, "", why)
                return
        # Dependants see only inputs that finished: a skipped step left nothing, a refused answer is not handed on.
        st["inputs"] = [d for d in st["inputs"] if r.ends[d].has_output()]
        if st["kind"] == "agent":
            self._agent_step(st, "", True)
            return
        o = self._code(st)
        self._end_code(st, o)
        if o == OK and st.get("retry_agent"):
            self._checker(st)

    def _end_code(self, st, o):
        if o == OK:
            self.r.ends[st["id"]] = End(SUCCEEDED, OK)
        else:
            reason = self.reasons.get(st["id"], o)
            self.r.ends[st["id"]] = End(FAILED, o, reason)
            self.r.fail(st["id"], o, reason)

    def _when_holds(self, when):
        step, field, op, want = when
        cond = "%s.%s %s %s" % (step, field, op, want)
        if not self.r.ends[step].has_output():
            return False, "its condition %s is false: %s left no output" % (cond, step), ""
        text = self.r.kept(step)
        if text is None:
            return False, "its condition %s could not be checked: %s wrote no output.json" % (cond, step), SCHEMA_INVALID
        doc = json.loads(text)
        if not isinstance(doc, dict) or field not in doc:
            return False, "its condition %s could not be checked: %s.%s is not in its output" % (cond, step, field), SCHEMA_INVALID
        v = doc[field]
        if isinstance(v, bool) or not isinstance(v, (int, float)):
            return False, "its condition %s could not be checked: not a number" % cond, SCHEMA_INVALID
        if not _holds(op, v, want):
            return False, "its condition %s is false" % cond, ""
        return True, "", ""

    # -- the checker (runner.go checker)
    def _checker(self, chk):
        r = self.r
        target = chk["retry_agent"]["step"]
        agent = dict(self.m.step(target))
        while True:
            if not r.ends[target].has_output():
                return
            text = r.kept(chk["id"])
            verdict = None
            try:
                doc = json.loads(text) if text is not None else None
                if isinstance(doc, dict) and doc.get("check") in ("pass", "retry", "fail"):
                    verdict = doc
            except ValueError:
                pass
            r.check = verdict["check"] if verdict else ""
            if verdict is None:
                self._check_failed(target, "the checker %s gave no verdict" % chk["id"])
                return
            if verdict["check"] == "pass":
                return
            if verdict["check"] == "fail":
                self._check_failed(target, "the checker %s refused its answer" % chk["id"])
                return
            if chk["retry_agent"].get("max", 0) < 1 or r.retried.get(target):
                self._check_failed(target, "the checker %s asked for another answer after its one retry" % chk["id"])
                return
            r.retried[target] = True
            r.retries += 1
            agent["inputs"] = [d for d in agent["inputs"] if r.ends[d].has_output()]
            if not self._agent_step(agent, verdict.get("message", ""), False):
                return
            o = self._code(chk)
            self._end_code(chk, o)
            if o != OK:
                return

    def _check_failed(self, step, reason):
        r = self.r
        self._set_aside(step, r.attempts[step])
        r.ends[step] = End(FAILED, CHECK_FAILED, reason)
        r.fail(step, CHECK_FAILED, reason)

    # -- the agent step (runner.go agentStep/runAgent, agentstep.go), canned
    def _agent_step(self, st, msg, shape_retry):
        r = self.r
        cls, reason = self._run_agent(st, msg)
        if cls in (SCHEMA_INVALID, MISSING_FILE) and shape_retry and not r.retried.get(st["id"]):
            r.retried[st["id"]] = True
            r.retries += 1
            msg = ("Your previous answer was not accepted: %s. Answer again: the structured output must match the "
                   "output schema, and every file the step declares must be written to out/." % reason)
            cls, reason = self._run_agent(st, msg)
        if cls == OK:
            r.ends[st["id"]] = End(SUCCEEDED, OK)
            return True
        if cls in (SCHEMA_INVALID, MISSING_FILE):
            self._check_failed(st["id"], "its answer failed the shape check after its one retry: " + reason)
            return False
        r.ends[st["id"]] = End(FAILED, cls, reason)
        r.fail(st["id"], cls, reason)
        return False

    def _run_agent(self, st, msg):
        r = self.r
        sid = st["id"]
        r.attempts[sid] = r.attempts.get(sid, 0) + 1
        attempt = r.attempts[sid]
        # A new attempt moves the earlier one's kept output to a<N-1>/ (agentstep.go setAside).
        if attempt > 1:
            self._set_aside(sid, attempt - 1)
        if not self.canned:
            raise HarnessError("no canned answer left for attempt %d of the agent step" % attempt)
        answer = self.canned.pop(0)
        if callable(answer):
            answer = answer(AgentContext(self.c, r, attempt, msg, st["inputs"]))
        if isinstance(answer, Timeout):
            return TIMEOUT, "the step ran past its time limit and was stopped"
        if isinstance(answer, Crash):
            return CRASH, answer.reason
        with open(os.path.join(self.c.app_dir, st["output_schema"])) as f:
            schema = json.load(f)
        problem = check_schema(answer, schema)
        if problem:
            return SCHEMA_INVALID, "the agent's output does not match its schema: " + problem
        step_dir = os.path.join(r.dir, sid)
        mkprivate(step_dir)
        with open(os.path.join(step_dir, "output.json"), "w", encoding="utf-8") as f:
            json.dump(answer, f, ensure_ascii=False)
        return OK, ""

    def _set_aside(self, step, attempt):
        """Move the step's kept files into a<attempt>/ (agentstep.go moveToAttempt / setAsideRefused)."""
        top = os.path.join(self.r.dir, step)
        dst = os.path.join(top, "a%d" % attempt)
        for name in ["output.json"] + list(self.m.step(step).get("files", [])):
            src = os.path.join(top, name)
            if os.path.exists(src):
                mkprivate(dst)
                os.replace(src, os.path.join(dst, name))

    # -- a code step (codestep.go)
    def _paid_cap(self, st):
        """The cap the step starts with (R14), or None when it uses no paid source; (0, reason) when it may not start."""
        if st["sources"] != "aws" or "aws" not in self.m.paid:
            return None, ""
        pa = self.m.paid["aws"]
        run_cap = self.paid_cap
        if run_cap is None:
            run_cap = pa["per_run"] if self.r.charged.get("aws") else pa["backfill"]
        run_left = max(run_cap - self.r.paid.get("aws", 0), 0)
        spent = self.c.month_requests(self.month, "aws") * pa["price"]
        month_left = max(int(math.floor((pa["per_month_usd"] - spent) / pa["price"] + 1e-6)), 0)
        cap = min(run_left, month_left)
        if cap > 0:
            return cap, ""
        if month_left <= 0:
            return 0, "this month's paid-API ceiling is reached, so the step did not start"
        return 0, "the run's paid-request cap is used up, so the step did not start"

    def _env(self, st, cap, home):
        r = self.r
        engine = {"APP_RUN_ID": r.run_id}
        if cap is not None:
            engine["APP_PAID_AWS_PER_RUN"] = str(cap)
        if self.budget is not None:
            engine["APP_PARAM_BUDGET_MONTH"] = str(self.budget)
        for name in engine:
            if not any(re.fullmatch(p, name) for p in ENV_ALLOW):
                raise HarnessError("env %s is not on the engine's allow-list" % name)
        env = dict(engine)
        if self.c.live:
            # The caller's own environment (AWS_PROFILE, HOME for ~/.aws, PATH), minus anything that pins a fake day.
            env.update({k: v for k, v in os.environ.items() if k not in ("ONECOST_TODAY", "ONECOST_AWS_CLI")})
            env.update(engine)
            env["ONECOST_AWS_CLI"] = self.c.aws_cli
        else:
            env.update({"PATH": os.environ.get("PATH", "/usr/bin:/bin"), "HOME": home, "LANG": "C.UTF-8",
                        "ONECOST_AWS_CLI": FAKE_AWS, "ONECOST_TODAY": self.r.today.isoformat(),
                        "FAKE_AWS_SCENARIO": self.scenario_path or "", "FAKE_AWS_LOG": self.c.aws_log(r.run_id)})
        return env

    def _code(self, st):
        """Run one attempt of a code step; return its class. Mirrors CodeExecutor.attempt and settlePaid."""
        r, sid = self.r, st["id"]
        r.attempts[sid] = r.attempts.get(sid, 0) + 1
        attempt = r.attempts[sid]
        keep_names = ["output.json"] + [f for f in st.get("files", []) if f != "output.json"]
        # Whatever an earlier attempt of this step kept goes first (clearKept).
        for name in keep_names:
            with contextlib.suppress(FileNotFoundError):
                os.remove(os.path.join(r.dir, sid, name))
        cap, why = self._paid_cap(st)
        if cap == 0:
            return self._settle_end(st, BUDGET_HIT, why)
        r.step_cap.setdefault(sid, []).append(cap)
        folder = os.path.join(self.c.root, "boxes", "%s-%s-%d" % (r.run_id, sid, attempt))
        try:
            self._prepare(folder, st)
            env = self._env(st, cap, os.path.join(folder, "home"))
            argv = self._argv(st)
            minutes = self.timeout_minutes if self.timeout_minutes is not None else (st.get("limits") or {}).get("minutes")
            timed_out = False
            try:
                proc = subprocess.run(argv, cwd=folder, env=env, capture_output=True, text=True, errors="replace",
                                      timeout=minutes * 60 if minutes else None)
                code, err = proc.returncode, proc.stderr
            except subprocess.TimeoutExpired as e:
                timed_out, code, err = True, -1, (e.stderr or b"").decode("utf-8", "replace") if isinstance(e.stderr, bytes) else (e.stderr or "")
            r.exit[sid], r.stderr[sid] = code, err
            out = os.path.join(folder, "out")
            cls, reason = self._classify(code, timed_out, st.get("files", []), out)
            cls, reason = self._settle_paid(st, cap, out, cls, reason)
            # Success keeps every declared file and output.json; a failed step keeps only output.json.
            names = keep_names if cls == OK else ["output.json"]
            self._keep(out, sid, names)
            if cls == OK and st["state"] == "write":
                if not self._commit(folder):
                    cls, reason = CRASH, "the step left a damaged state file"
                    for name in keep_names:
                        with contextlib.suppress(FileNotFoundError):
                            os.remove(os.path.join(r.dir, sid, name))
            return self._settle_end(st, cls, reason)
        finally:
            _rmtree(folder)

    def _settle_end(self, st, cls, reason):
        self.reasons[st["id"]] = reason
        return cls

    def _prepare(self, folder, st):
        for d in ("app", "in", "out", "home"):
            os.makedirs(os.path.join(folder, d))
        shutil.copytree(self.c.app_dir, os.path.join(folder, "app"), dirs_exist_ok=True,
                        ignore=shutil.ignore_patterns("__pycache__"))
        for dep in st["inputs"]:
            src = os.path.join(self.r.dir, dep)
            if not os.path.isdir(src):
                continue
            dst = os.path.join(folder, "in", dep)
            os.makedirs(dst)
            for name in ["output.json"] + list(self.m.step(dep).get("files", [])):
                if os.path.isfile(os.path.join(src, name)):
                    shutil.copyfile(os.path.join(src, name), os.path.join(dst, name))
        if st["id"] != MIGRATE_STEP:
            fb = os.path.join(folder, "in", FEEDBACK_INPUT)
            os.makedirs(fb)
            with open(os.path.join(fb, "feedback.json"), "w") as f:
                json.dump(self.snapshot, f)
        if st["state"] in ("read", "write"):
            os.makedirs(os.path.join(folder, "state"))
            dst = os.path.join(folder, "state", "state.db")
            if os.path.exists(self.c.state_path):
                shutil.copyfile(self.c.state_path, dst)
            else:
                open(dst, "wb").close()  # a first run: an empty file
        # app/ and in/ are read-only mounts in the box.
        for top in ("app", "in"):
            for dirpath, dirnames, filenames in os.walk(os.path.join(folder, top), topdown=False):
                for n in filenames:
                    os.chmod(os.path.join(dirpath, n), 0o444)
                os.chmod(dirpath, 0o555)

    def _argv(self, st):
        """stepbox.CommandArgv: the one word that names an app file becomes app/<word>."""
        argv = []
        for w in st["command"]:
            if w.startswith("scripts/"):
                w = "app/" + w
            argv.append(sys.executable if w == "python3" else w)
        return argv

    def _classify(self, code, timed_out, files, out):
        """success.go ClassifyCode."""
        if timed_out:
            return TIMEOUT, "the step ran past its time limit and was stopped"
        if code != 0:
            return CRASH, "the step exited with code %d" % code
        for name in files:
            if not os.path.isfile(os.path.join(out, name)) or os.path.islink(os.path.join(out, name)):
                return MISSING_FILE, "the step did not produce " + name
        path = os.path.join(out, "output.json")
        if not os.path.exists(path):
            return OK, ""
        if os.path.getsize(path) > MAX_OUTPUT_JSON:
            return CRASH, "output.json is over 1 MiB"
        try:
            with open(path, encoding="utf-8") as f:
                doc = json.load(f)
        except ValueError:
            return CRASH, "output.json is not valid JSON"
        if not isinstance(doc, dict):
            return CRASH, "output.json is not a JSON object"
        return OK, ""

    def _settle_paid(self, st, cap, out, cls, reason):
        """codestep.go settlePaid for the one paid source."""
        if cap is None:
            return cls, reason
        r, sid = self.r, st["id"]
        n, have, bad = 0, False, False
        path = os.path.join(out, "output.json")
        if os.path.exists(path) and os.path.getsize(path) > MAX_OUTPUT_JSON:
            bad = True  # readPaid: a file over the limit is unreadable, whatever count it holds
        elif os.path.exists(path):
            try:
                with open(path, encoding="utf-8") as f:
                    doc = json.load(f)
                paid = doc.get("paid") if isinstance(doc, dict) else None
                if isinstance(doc, dict) and "paid" in doc:
                    if not isinstance(paid, dict):
                        bad = True
                    elif "aws" in paid:
                        v = paid["aws"]
                        if isinstance(v, int) and not isinstance(v, bool) and v >= 0:
                            n, have = v, True
                        else:
                            bad = True
            except (ValueError, OSError):
                bad = True
        failed = cls != OK
        if not have and (failed or bad):
            n = cap  # a crash must not undercount
            if not failed:
                cls, reason = CRASH, "the step's paid-request count could not be read"
        if n > cap:
            cls, reason = BUDGET_HIT, "the step reported %d paid requests, over its cap of %d" % (n, cap)
        if n > 0:
            r.paid["aws"] = r.paid.get("aws", 0) + n
            r.paid_by_step.setdefault(sid, {})
            r.paid_by_step[sid]["aws"] = r.paid_by_step[sid].get("aws", 0) + n
            self.c.charge(self.month, "aws", n)
        return cls, reason

    def _keep(self, out, step, names):
        dst = os.path.join(self.r.dir, step)
        mkprivate(dst)
        for name in names:
            src = os.path.join(out, name)
            if os.path.isfile(src) and not os.path.islink(src):
                shutil.copyfile(src, os.path.join(dst, name))

    def _commit(self, folder):
        """state.Commit: the step's copy replaces the host state, unless it is damaged."""
        src = os.path.join(folder, "state", "state.db")
        try:
            conn = sqlite3.connect(src)
            try:
                ok = conn.execute("pragma integrity_check").fetchone()[0] == "ok" if os.path.getsize(src) else True
            finally:
                conn.close()
        except sqlite3.Error:
            return False
        if not ok:
            return False
        tmp = self.c.state_path + ".new"
        shutil.copyfile(src, tmp)
        os.replace(tmp, self.c.state_path)
        return True


def mkprivate(path):
    """Make the folder and any missing parent, each 0700 by an explicit chmod, so the result does not depend on the umask."""
    missing, p = [], os.path.abspath(path)
    while not os.path.isdir(p):
        missing.append(p)
        p = os.path.dirname(p)
    for d in reversed(missing):
        with contextlib.suppress(FileExistsError):
            os.mkdir(d, 0o700)
        os.chmod(d, 0o700)


def _rmtree(path):
    def fix(func, p, _exc):
        os.chmod(os.path.dirname(p), 0o755)
        os.chmod(p, 0o755)
        func(p)
    for dirpath, dirnames, _files in os.walk(path):
        os.chmod(dirpath, 0o755)
    shutil.rmtree(path, onerror=fix)


# ---- live mode and the command line --------------------------------------------

_ARN = re.compile(r"arn:aws[A-Za-z0-9-]*:[^\s\"'<>,;)]*")
_LONG_DIGITS = re.compile(r"[0-9]{12,}")


def redact(text):
    """Text safe to paste into a ledger or a report: an ARN and any run of 12 or more digits (an account id) are replaced.
    An AWS AccessDenied message names the caller's ARN, which holds the real account id."""
    return _LONG_DIGITS.sub("<digits>", _ARN.sub("<arn>", text))


def printable_tail(text, limit=400):
    """The last `limit` characters of a step's stderr for the screen: redacted first, then cut, so an id that straddles the
    cut cannot leave a fragment of digits."""
    return redact(text.strip())[-limit:]


def check_live_work(path):
    """The work folder of a live run, as a real path strictly under /tmp; HarnessError for any other."""
    real = os.path.realpath(path)
    tmp = os.path.realpath("/tmp")
    if not real.startswith(tmp + os.sep) or real == tmp:
        raise HarnessError("a live run's work folder must be under /tmp, not %s" % path)
    if os.path.exists(real):
        if not os.path.isdir(real):
            raise HarnessError("%s is not a folder" % path)
        st = os.stat(real)
        # A folder someone else made, or one others can write, could seed the ledger and the state.
        if st.st_uid != os.geteuid() or st.st_mode & (stat.S_IWGRP | stat.S_IWOTH):
            raise HarnessError("%s must be owned by you and not writable by others" % path)
    return real


def main(argv=None, out=None):
    out = out or sys.stdout
    ap = argparse.ArgumentParser(description="Run the 1cost step scripts in the engine's order.")
    ap.add_argument("--live", action="store_true", help="use the real aws on PATH and the caller's AWS_PROFILE; spends money")
    ap.add_argument("--work", required=True, help="the instance folder (live: must be under /tmp)")
    ap.add_argument("--steps", help="comma-separated step ids to run (required with --live)")
    ap.add_argument("--paid-cap", type=int, help="the run's paid-request cap (required with --live)")
    ap.add_argument("--scenario", help="the fake aws's scenario (a name under scenarios/ or a path)")
    ap.add_argument("--today", help="YYYY-MM-DD, the day a fake run pins")
    ap.add_argument("--canned", help="a JSON file holding the list of the agent's canned answers")
    ap.add_argument("--budget", type=float)
    args = ap.parse_args(argv)
    try:
        only = [s for s in (args.steps or "").split(",") if s] or None
        if args.live:
            work = check_live_work(args.work)
            if not only:
                raise HarnessError("--live needs --steps: it runs only the steps you name")
            if args.paid_cap is None or not 1 <= args.paid_cap <= LIVE_MAX_CAP:
                raise HarnessError("--live needs --paid-cap between 1 and %d" % LIVE_MAX_CAP)
            if not os.environ.get("AWS_PROFILE"):
                raise HarnessError("--live needs AWS_PROFILE set: it never falls back to the default credentials")
            keys = [k for k in LIVE_REFUSED_ENV if os.environ.get(k)]
            if keys:
                raise HarnessError("--live refuses %s in the environment: keys beat AWS_PROFILE, so the run would not use the profile" % ", ".join(keys))
            if args.scenario or args.today or args.canned:
                raise HarnessError("--live takes no --scenario, --today or --canned")
        else:
            work = os.path.abspath(args.work)
        chain = Chain(work, live=args.live)
        known = {s["id"]: s for s in chain.manifest.steps}
        for s in only or []:
            if s not in known:
                raise HarnessError("no step %r; the steps are %s" % (s, ", ".join(known)))
            if args.live and known[s]["kind"] != "code":
                raise HarnessError("--live runs code steps only; %r is an agent step" % s)
        canned = None
        if args.canned:
            with open(args.canned) as f:
                canned = json.load(f)
        today = datetime.date.fromisoformat(args.today) if args.today else None
        if not args.live and today is None:
            raise HarnessError("a fake run needs --today")
        if args.live:
            print("live run: aws = %s, profile = %s, work = %s, cap = %d" % (
                chain.aws_cli, os.environ["AWS_PROFILE"], work, args.paid_cap), file=out)
        run = chain.run(today=today, scenario=args.scenario, canned=canned, budget=args.budget, paid_cap=args.paid_cap,
                        steps=only)
    except HarnessError as e:
        print("chainrun: %s" % e, file=sys.stderr)
        return 2
    print("run %s" % run.run_id, file=out)
    for st in chain.manifest.steps:
        end = run.ends.get(st["id"])
        if end is None or (only and st["id"] not in only):
            continue
        line = "step %s: %s %s" % (st["id"], end.state, end.cls or "")
        if st["id"] in run.paid_by_step or st["sources"] == "aws":
            line += ", paid aws=%d (step cap %s)" % (run.paid_by_step.get(st["id"], {}).get("aws", 0),
                                                       ",".join(str(c) for c in run.step_cap.get(st["id"], [])) or "-")
        if end.reason:
            line += " (%s)" % end.reason
        print(redact(line), file=out)
        tail = run.stderr.get(st["id"], "").strip()
        if tail and end.cls != OK:
            print("  stderr: %s" % printable_tail(tail), file=out)
    print("paid this run: aws=%d" % run.paid.get("aws", 0), file=out)
    if args.live:
        month = (datetime.datetime.now(datetime.timezone.utc).date()).strftime("%Y-%m")
        print("this work folder's ledger: aws=%d requests in %s (a new folder starts at 0: the handover ledger is the one that counts)"
              % (chain.month_requests(month, "aws"), month), file=out)
    return 0 if all(e.cls in (OK, "") or e.state == SKIPPED for e in run.ends.values()) else 1


if __name__ == "__main__":
    sys.exit(main())
