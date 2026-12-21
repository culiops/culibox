"""The verify step: the checker of the analyze step. It writes the engine's verdict (out/output.json).

Two layers. The floor decides whether the engine lets the agent answer once more: every candidate has an entry,
no key twice, no key the app never made, every `agent|...` key names a stored series, every period_end is the
candidates' own. The recompute never asks for a retry: it re-derives every number the agent gave from the stored
data, looks up every evidence id, and marks a finding unverified (with a problem line) when one does not hold.

`results` carries code's numbers (observed, baseline, delta, currency), never the agent's. Text the agent wrote
(cause, reason, recommendation) is never copied anywhere; the retry message holds keys only, one line each, cut
short, so the agent's next turn learns nothing from it that the agent did not write itself.

Every output carries "answered": true when an analyze answer was read, false when there was none (then check is
"fail", which the engine ignores, and report reads in/analyze presence plus this flag). A bug in the checker itself
is caught last of all: it writes check "fail" naming only the exception class, so the run keeps its report.

Exit 0 with a verdict, always: an unreadable input is a fail verdict like any other checker bug.
"""
import datetime
import math
import os
import pathlib
import re
import sqlite3
import sys
import unicodedata

import oc_io
import oc_rules

MAX_LISTED = 50          # keys named in one retry line before "and N more"
MAX_KEY_SHOWN = 200      # characters of one key shown in a message
MAX_ID_SHOWN = 100       # characters of one evidence id shown in a problem line
MAX_MESSAGE = 15 * 1024  # bytes; the engine accepts 16 KiB
ABS_TOL = 0.01
REL_TOL = 0.005
EVIDENCE_KINDS = ("candidate", "series", "usage_type", "cloudtrail", "anomaly")
AGENT_PARTS = 5
MAX_NUMBER = 10 ** 300   # a number beyond this is not a figure: math.isfinite(10 ** 400) would raise


class Fail(Exception):
    """A reason the checker cannot run; main() turns it into a fail verdict."""


# ---- small helpers ---------------------------------------------------------

def _san(text):
    """A name as make_key writes it into a key."""
    return str(text).replace("|", "/")


def _show(text, limit):
    """Text from the agent as one short plain line: control characters become spaces, the rest is cut."""
    line = "".join(" " if unicodedata.category(ch) in ("Cc", "Cf", "Zl", "Zp") else ch for ch in str(text))
    return line if len(line) <= limit else line[:limit] + "..."


def _num(v):
    """A finite number of sane size. Never raises: an int too big for a float is simply not a number."""
    if isinstance(v, bool):
        return False
    if isinstance(v, int):
        return -MAX_NUMBER <= v <= MAX_NUMBER
    return isinstance(v, float) and math.isfinite(v) and abs(v) <= MAX_NUMBER


def clean(value):
    """The same JSON value with no lone surrogate in any string or key: later code encodes text as UTF-8.
    Iterative, with an explicit stack: no nesting depth can overflow it."""
    def fix(text):
        try:
            text.encode("utf-8")
            return text
        except UnicodeEncodeError:
            return text.encode("utf-8", "replace").decode("utf-8")

    if not isinstance(value, (list, dict)):
        return fix(value) if isinstance(value, str) else value
    root = [] if isinstance(value, list) else {}
    stack = [(value, root)]
    while stack:
        src, dst = stack.pop()
        for k, v in (enumerate(src) if isinstance(src, list) else src.items()):
            if isinstance(v, (list, dict)):
                new = [] if isinstance(v, list) else {}
                stack.append((v, new))
            else:
                new = fix(v) if isinstance(v, str) else v
            if isinstance(dst, list):
                dst.append(new)
            else:
                dst[fix(k)] = new
    return root


def _tol(code):
    return max(ABS_TOL, REL_TOL * abs(code))


def _fmt(x):
    if not _num(x):
        return "not a number"
    return "%.4f" % x if abs(x) < 1e12 else "%.4g" % x


def _read_state():
    """The state file, opened read-only."""
    path = os.path.abspath(os.path.join("state", "state.db"))
    if not os.path.isfile(path):
        raise Fail("there is no state/state.db")
    try:
        return sqlite3.connect(pathlib.Path(path).as_uri() + "?mode=ro", uri=True)
    except sqlite3.Error as e:
        raise Fail("the state file cannot be opened: %s" % e)


def _input(step):
    try:
        return clean(oc_io.read_input(step))
    except (OSError, ValueError) as e:
        raise Fail("in/%s/output.json is unreadable: %s" % (step, e))


# ---- the floor -------------------------------------------------------------

def _listed(keys, label):
    """One line: the label, up to 50 keys, then how many more."""
    keys = list(keys)
    shown = ", ".join("'%s'" % _show(k, MAX_KEY_SHOWN) for k in keys[:MAX_LISTED])
    more = " and %d more" % (len(keys) - MAX_LISTED) if len(keys) > MAX_LISTED else ""
    return "%s (%d): %s%s" % (label, len(keys), shown, more)


def _clip(text):
    data = text.encode("utf-8")
    if len(data) <= MAX_MESSAGE:
        return text
    return data[:MAX_MESSAGE].decode("utf-8", "ignore")


def parse_agent_key(key):
    """(provider, account, service, region) of an agent key, or None when it is not `agent|p|a|s|r`."""
    parts = key.split("|")
    if len(parts) != AGENT_PARTS or parts[0] != "agent" or not all(parts[1:3]) or not parts[3] or not parts[4]:
        return None
    return tuple(parts[1:])


_NAMES = {}  # (column, provider, account) -> stored names; one read-only state file per process


def _raw_names(conn, column, provider, account, written):
    """The stored names a key part can stand for: `written` is a name as make_key writes it ("|" is "/")."""
    if written == "*":
        return ["*"]
    got = _NAMES.get((column, provider, account))
    if got is None:
        got = _NAMES[(column, provider, account)] = [n for (n,) in conn.execute(
            "select distinct %s from cost_daily where provider = ? and account = ? and charge_category = 'Usage'" % column,
            (provider, account))]
    return [n for n in got if _san(n) == written]


def resolve_agent_series(conn, parts, period_end):
    """The Series (with its currency) an agent key names, or None when the key names no stored series.

    The key has no currency, so it is the one with the largest billed usage over the 9 weeks ending period_end
    ("*" parts sum over all). A "/" in a part may stand for a "|" in the stored name."""
    provider, account, service, region = parts
    services = _raw_names(conn, "service", provider, account, service)
    regions = _raw_names(conn, "region", provider, account, region)
    if len(services) != 1 or len(regions) != 1:  # none stored, or two names that read alike: no one series
        return None
    currency = oc_rules.usage_currency(conn, provider, account, services[0], regions[0], period_end)
    return None if currency is None else (provider, account, services[0], regions[0], currency)


# ---- the recompute ---------------------------------------------------------

class Evidence:
    """Looks evidence ids up in the inputs and the state. Names are compared as make_key writes them."""

    def __init__(self, conn, cands, detail):
        self.conn = conn
        self._tables = {}
        self.keys = {c["key"] for c in cands if isinstance(c, dict) and isinstance(c.get("key"), str)}
        self.anomalies = set()
        self.events = set()
        self.usage = {}  # (provider, account, service, region) as written in keys -> usage types the detail file lists
        series_of = {c["key"]: tuple(_san(c.get(f)) for f in ("provider", "account", "service", "region"))
                     for c in cands if isinstance(c, dict) and isinstance(c.get("key"), str)}
        for c in cands:
            if isinstance(c, dict):
                self.anomalies.update(a for a in c.get("anomaly_ids") or [] if isinstance(a, str))
        for item in (detail or {}).get("items") or []:
            if not isinstance(item, dict):
                continue
            self.events.update(_san(e["id"]) for e in item.get("events") or [] if isinstance(e, dict) and isinstance(e.get("id"), str))
            keys = [k for k in item.get("keys") or [] if isinstance(k, str)]
            if isinstance(item.get("key"), str):
                keys.append(item["key"])
            types = {_san(u["usage_type"]) for u in item.get("usage_types") or []
                     if isinstance(u, dict) and isinstance(u.get("usage_type"), str)}
            for k in keys:
                if k in series_of:
                    self.usage.setdefault(series_of[k], set()).update(types)

    def add_anomalies(self, listed):
        self.anomalies.update(a["anomaly_id"] for a in listed if isinstance(a, dict) and isinstance(a.get("anomaly_id"), str))

    def _table(self, name, sql):
        """The rows of a query as a set of tuples in written form, read once per check: a lookup of an invented id
        must not cost a table scan, and the schema allows thousands of ids."""
        got = self._tables.get(name)
        if got is None:
            got = self._tables[name] = {tuple(_san(x) for x in row) for row in self.conn.execute(sql)}
        return got

    def problem(self, ev):
        """None when the evidence holds, else one plain line."""
        kind, ident = (ev.get("kind"), ev.get("id")) if isinstance(ev, dict) else (None, None)
        shown = _show(ident, MAX_ID_SHOWN)
        if kind not in EVIDENCE_KINDS or not isinstance(ident, str):
            return "evidence '%s' has no known kind" % shown
        lookup = getattr(self, "_" + kind)
        prefix = kind + ":"
        if ident.startswith(prefix):
            found = lookup(ident[len(prefix):])
        else:
            # The kind field already says what the id is, so an id without its prefix is looked up as written: a
            # real model left the prefix off a correct id (measured). Only a stored id counts, so a name that holds
            # ':' or '|' naturally is never mistaken for a prefix. An id that starts with another kind's prefix
            # matches nothing stored (no stored id starts so), and is named a wrong pair.
            found = lookup(ident)
            if not found:
                for other in EVIDENCE_KINDS:
                    if other != kind and ident.startswith(other + ":"):
                        return "evidence '%s' is kind %s but its id starts with %s:" % (shown, kind, other)
        return None if found else "evidence '%s' is not in the inputs or the state" % shown

    def _candidate(self, rest):
        return rest in self.keys

    def _series(self, rest):
        parts = rest.split("|")
        return len(parts) == 4 and tuple(parts) in self._table(
            "series", "select distinct provider, account, service, region from cost_daily where charge_category = 'Usage'")

    def _usage_type(self, rest):
        parts = rest.split("|", 4)
        if len(parts) != 5 or not parts[4]:
            return False
        if parts[4] in self.usage.get(tuple(parts[:4]), ()):
            return True
        return tuple(parts) in self._table(
            "usage", "select distinct provider, account, service, region, usage_type from usage_daily")

    def _cloudtrail(self, rest):
        return rest in self.events

    def _anomaly(self, rest):
        return rest in self.anomalies or (rest,) in self._table("anomalies", "select anomaly_id from provider_anomalies")


def code_numbers(conn, rule, series, period_end, budget):
    """oc_rules.numbers, or None when the figures cannot be worked out."""
    try:
        return oc_rules.numbers(conn, rule, series, period_end, budget)
    except (ValueError, sqlite3.Error):
        return None


def judge(finding, base, series, rule, conn, period_end, budget, evidence):
    """The results row of one finding. base is the candidate's own figures (the fallback when none can be
    recomputed); series and rule say what to recompute."""
    problems = []
    n = code_numbers(conn, rule, series, period_end, budget)
    if n is None:
        problems.append("the numbers could not be worked out again from the stored data")
        observed, baseline, delta = base
    else:
        observed, baseline, delta = n.observed, n.baseline, n.delta
        for field, code in (("observed", observed), ("baseline", baseline)):
            given = finding.get(field)
            if not _num(given):
                problems.append("%s is not a number" % field)
            elif abs(given - code) > _tol(code):
                problems.append("%s: you wrote %s, the stored data gives %s" % (field, _fmt(given), _fmt(code)))
        est = finding.get("est")
        if not _num(est):
            problems.append("est is not a number")
        elif delta > 0 and est > delta + _tol(delta):
            problems.append("est: you wrote %s, above the change of %s" % (_fmt(est), _fmt(delta)))
        # When delta is not above 0 there is no amount at stake to bound est by, so est is left unchecked.
    ev = finding.get("evidence")
    for item in ev if isinstance(ev, list) else []:
        p = evidence.problem(item)
        if p:
            problems.append(p)
    return {"key": finding["key"], "verified": not problems, "problems": problems, "observed": observed,
            "baseline": baseline, "delta": delta, "currency": series[4]}


# ---- the step ---------------------------------------------------------------

def check(analyze, cands_out, detail, conn, budget):
    findings = analyze.get("findings") if isinstance(analyze, dict) else None
    if not isinstance(findings, list):
        return {"check": "retry", "message": "Your answer has no findings list. Answer again with `findings` and `data_gaps`.",
                "results": []}
    period_end_text = cands_out.get("period_end")
    if period_end_text is None:  # fetch ran no source: there are no candidates and no period to check findings against
        if findings:
            return {"check": "retry", "results": [], "message": "Your answer lists findings, but there are no candidates "
                    "and no period to check them against. Answer again with an empty findings list."}
        return {"check": "pass", "message": "", "results": []}
    try:
        period_end = datetime.date.fromisoformat(period_end_text)
    except (TypeError, ValueError):
        raise Fail("the candidates' period_end is unreadable")
    lists = {name: [c for c in cands_out.get(name) or [] if isinstance(c, dict) and isinstance(c.get("key"), str)]
             for name in ("candidates", "over_cap", "quiet")}
    known = {c["key"]: c for name in ("quiet", "over_cap", "candidates") for c in lists[name]}

    seen, dupes, unknown, bad_agent, no_series, wrong_end, malformed = set(), [], [], [], [], [], 0
    plan = []  # (finding, base figures, series, rule) of every finding that parsed
    for f in findings:
        if not isinstance(f, dict) or not isinstance(f.get("key"), str):
            malformed += 1
            continue
        key = f["key"]
        if key in seen:
            if key not in dupes:
                dupes.append(key)
            continue
        seen.add(key)
        if f.get("period_end") != period_end_text:
            wrong_end.append(key)
        if key.startswith("agent|") or key == "agent":
            parts = parse_agent_key(key)
            if parts is None:
                bad_agent.append(key)
                continue
            series = resolve_agent_series(conn, parts, period_end)
            if series is None:
                no_series.append(key)
                continue
            plan.append((f, (0.0, 0.0, 0.0), series, "agent"))
        elif key in known:
            c = known[key]
            series = tuple(c.get(x) for x in ("provider", "account", "service", "region", "currency"))
            base = tuple(c.get(x) if _num(c.get(x)) else 0.0 for x in ("observed", "baseline", "delta"))
            plan.append((f, base, series, c.get("rule")))
        else:
            unknown.append(key)

    missing = [c["key"] for c in lists["candidates"] if c["key"] not in seen]
    lines = []
    if missing:
        lines.append(_listed(missing, "These candidate keys have no entry in findings. Every key in candidates needs exactly one"))
    if dupes:
        lines.append(_listed(dupes, "These keys appear more than once. Write each key once"))
    if unknown:
        lines.append(_listed(unknown, "These keys are not candidate keys and do not start with agent|. Use only candidate keys, "
                                      "or agent|<provider>|<account>|<service or *>|<region or *>"))
    if bad_agent:
        lines.append(_listed(bad_agent, "These agent keys do not have the form agent|<provider>|<account>|<service or *>|<region or *>"))
    if no_series:
        lines.append(_listed(no_series, "These agent keys name no stored series (no billed usage in the 9 weeks ending %s)" % period_end_text))
    if wrong_end:
        lines.append(_listed(wrong_end, "These findings have a wrong period_end. It must be %s in every finding" % period_end_text))
    if malformed:
        lines.append("%d entries in findings are not objects with a key." % malformed)
    if lines:
        message = "Your answer was not accepted. Answer again and fix all of these.\n" + "\n".join(lines)
        return {"check": "retry", "message": _clip(message), "results": []}

    evidence = Evidence(conn, lists["candidates"] + lists["over_cap"] + lists["quiet"], detail)
    evidence.add_anomalies(cands_out.get("provider_anomalies") or [])
    results = [judge(f, base, series, rule, conn, period_end, budget, evidence) for f, base, series, rule in plan]
    return {"check": "pass", "message": "", "results": results}


def _fail(why):
    """The verdict for a checker that could not finish. Only the exception class is named, never its text, which can
    hold the agent's data."""
    return {"check": "fail", "message": "verify could not check the analysis (%s)" % why, "results": []}


def verdict():
    """The verdict for the analyze answer; the agent step's own absence is not a failure of this step."""
    analyze = _input("analyze")
    if analyze is None:
        # The agent step left no answer. The engine does not read this verdict; report reads in/analyze presence plus "answered".
        return {"check": "fail", "answered": False, "message": "no analysis answer to check", "results": []}
    cands_out = _input("candidates")
    if not isinstance(cands_out, dict):
        raise Fail("there is no candidates input")
    detail = _input("detail")
    conn = _read_state()
    try:
        out = check(analyze, cands_out, detail if isinstance(detail, dict) else None, conn, oc_io.budget_param())
    finally:
        conn.close()
    out["answered"] = True
    return out


def main():
    """Always leaves an out/output.json (SystemExit aside): a bug or an unreadable input in this checker sets the
    analysis aside as check_failed, so the run keeps its report."""
    try:
        out = verdict()
    except Exception as e:
        out = dict(_fail(type(e).__name__), answered=True)  # the analyze folder was there, or no verdict would be read at all
    try:
        oc_io.write_output(out)
    except Exception as e:  # e.g. a verdict over the output limit
        oc_io.write_output(dict(_fail(type(e).__name__), answered=True))
    return 0


sys.exit(main())
