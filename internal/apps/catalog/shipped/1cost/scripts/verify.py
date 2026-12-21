"""The verify step: the checker of the analyze step. It writes the engine's verdict (out/output.json).

Two layers. The floor decides whether the engine lets the agent answer once more: every candidate has an entry,
no key twice, no key the app never made, every `agent|...` key names a stored series, every period_end is the
candidates' own. The recompute never asks for a retry: it re-derives every number the agent gave from the stored
data, looks up every evidence id, and marks a finding unverified (with a problem line) when one does not hold.

`results` carries code's numbers (observed, baseline, delta, currency), never the agent's. Text the agent wrote
(cause, reason, recommendation) is never copied anywhere; the retry message holds keys only, one line each, cut
short, so the agent's next turn learns nothing from it that the agent did not write itself.

Exit 0 with a verdict; exit 2 with the reason on stderr when an input cannot be read.
"""
import datetime
import math
import os
import pathlib
import re
import sqlite3
import sys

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


class Fail(Exception):
    """A reason to exit 2."""


# ---- small helpers ---------------------------------------------------------

def _san(text):
    """A name as make_key writes it into a key."""
    return str(text).replace("|", "/")


def _show(text, limit):
    """Text from the agent as one short plain line: control characters become spaces, the rest is cut."""
    line = re.sub(r"[\x00-\x1f\x7f-\x9f  ]", " ", str(text))
    return line if len(line) <= limit else line[:limit] + "..."


def _num(v):
    return isinstance(v, (int, float)) and not isinstance(v, bool) and math.isfinite(v)


def _tol(code):
    return max(ABS_TOL, REL_TOL * abs(code))


def _fmt(x):
    return "%.4f" % x if _num(x) else repr(x)[:40]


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
        return oc_io.read_input(step)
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


def _raw_names(conn, column, provider, account, written):
    """The stored names a key part can stand for: `written` is a name as make_key writes it ("|" is "/")."""
    if written == "*":
        return ["*"]
    return [n for (n,) in conn.execute(
        "select distinct %s from cost_daily where provider = ? and account = ? and charge_category = 'Usage'" % column,
        (provider, account)) if _san(n) == written]


def resolve_agent_series(conn, parts, period_end):
    """The Series (with its currency) an agent key names, or None when the key names no stored series.

    The key has no currency, so it is the one with the largest billed usage over the 9 weeks ending period_end
    ("*" parts sum over all). A "/" in a part may stand for a "|" in the stored name."""
    provider, account, service, region = parts
    services = _raw_names(conn, "service", provider, account, service)
    regions = _raw_names(conn, "region", provider, account, region)
    if len(services) != 1 or len(regions) != 1:  # none stored, or two names that read alike: no one series
        return None
    currency = oc_rules._anomaly_currency(conn, provider, account, services[0], regions[0], period_end)
    return None if currency is None else (provider, account, services[0], regions[0], currency)


# ---- the recompute ---------------------------------------------------------

class Evidence:
    """Looks evidence ids up in the inputs and the state. Names are compared as make_key writes them."""

    def __init__(self, conn, cands, detail):
        self.conn = conn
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

    def _one(self, sql, args):
        return self.conn.execute(sql, args).fetchone() is not None

    def problem(self, ev):
        """None when the evidence holds, else one plain line."""
        kind, ident = (ev.get("kind"), ev.get("id")) if isinstance(ev, dict) else (None, None)
        shown = _show(ident, MAX_ID_SHOWN)
        if kind not in EVIDENCE_KINDS or not isinstance(ident, str):
            return "evidence '%s' has no known kind" % shown
        prefix = kind + ":"
        if not ident.startswith(prefix):
            return "evidence '%s' is kind %s but its id does not start with %s" % (shown, kind, prefix)
        rest = ident[len(prefix):]
        found = getattr(self, "_" + kind)(rest)
        return None if found else "evidence '%s' is not in the inputs or the state" % shown

    def _candidate(self, rest):
        return rest in self.keys

    def _series(self, rest):
        parts = rest.split("|")
        return len(parts) == 4 and self._series_row(parts)

    def _series_row(self, parts):
        return self._one(
            "select 1 from cost_daily where charge_category = 'Usage' and replace(provider, '|', '/') = ?"
            " and replace(account, '|', '/') = ? and replace(service, '|', '/') = ? and replace(region, '|', '/') = ? limit 1",
            parts)

    def _usage_type(self, rest):
        parts = rest.split("|", 4)
        if len(parts) != 5 or not parts[4]:
            return False
        series, usage_type = tuple(parts[:4]), parts[4]
        if usage_type in self.usage.get(series, ()):
            return True
        return self._one(
            "select 1 from usage_daily where replace(provider, '|', '/') = ? and replace(account, '|', '/') = ?"
            " and replace(service, '|', '/') = ? and replace(region, '|', '/') = ?"
            " and replace(usage_type, '|', '/') = ? limit 1", parts)

    def _cloudtrail(self, rest):
        return rest in self.events

    def _anomaly(self, rest):
        return rest in self.anomalies or self._one(
            "select 1 from provider_anomalies where replace(anomaly_id, '|', '/') = ? limit 1", (rest,))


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
    if period_end_text is None:
        return {"check": "pass", "message": "", "results": []}  # fetch ran no source: no candidates, no period to check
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


def main():
    analyze = _input("analyze")
    if analyze is None:
        oc_io.write_output({"check": "pass", "message": "", "results": []})  # the agent step left no answer: nothing to check
        return 0
    cands_out = _input("candidates")
    if not isinstance(cands_out, dict):
        raise Fail("there is no candidates input")
    detail = _input("detail")
    conn = _read_state()
    try:
        out = check(analyze, cands_out, detail if isinstance(detail, dict) else None, conn, oc_io.budget_param())
    finally:
        conn.close()
    oc_io.write_output(out)
    return 0


try:
    sys.exit(main())
except Fail as e:
    sys.stderr.write("verify stopped: %s\n" % e)
    sys.exit(2)
