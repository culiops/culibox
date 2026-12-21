"""The report step: report.md and report.json from every earlier step's output, and the week's final state.

report.md prints code's numbers, never the agent's. The analysis is usable only when in/analyze/output.json exists AND
in/verify/output.json says check "pass" with answered true (verify writes "answered" on every output). Otherwise the
report is the code part alone: every candidate with its numbers, under the line FAILED_LINE. Every candidate stays
visible either way (the floor): to look at, likely noise, not analysed (over the agent's cap) or quiet (answered
planned or false alarm in the last 4 weeks).

Everything an agent wrote or the cloud named goes through oc_text.md_text before it reaches report.md. report.json is
the findings contract of the app engine (internal/web/apps_findings.go): one entry per finding, plain text titles,
at most 500 entries (not collapsed ones first), because one entry the reader refuses makes the whole list unreadable.

State: the agent's verdict on each finding, agent-found findings (through oc_findings.record_hits, with code's numbers),
the data gaps of this run, the reports row, and reported_at on the hits shown.

A finding that fired in a week whose report was never made (analyze crashed or ran out of time or usage, fetch failed,
...) and has not fired since is listed once, under "Found while no report was made", with the numbers code stored for
that week (ruling R26): its hit still has no reported_at. Every finding the report prints gets reported_at on all its
hits up to this period end, so it is never listed that way again. The state is committed only after both
files are written, so a step that fails leaves the state as it was.

Exit 0 on success; exit 2 with the reason on stderr when APP_RUN_ID is not set or the candidates input is unreadable.
"""
import datetime
import json
import math
import os
import re
import sys

import oc_db
import oc_findings
import oc_io
import oc_rules
import oc_text
import oc_version
from oc_text import md_text

FAILED_LINE = "Analysis failed its checks this week; the candidates below are the facts code found."
# The last-resort report: the report step itself broke, so the analysis is not to blame.
FALLBACK_LINE = "The report could not be built in full this week; the candidates below are the facts code found."
MAX_JSON_FINDINGS = 500
TITLE_LIMIT = 200
NAME_LIMIT = 60  # of a service or region in a title, so a long name cannot push the numbers out of it
GAP_REPORTS = 4
ANSWER_WEEKS = 26
OPTIONS = [{"id": "real", "label": "Real"}, {"id": "planned", "label": "Planned"}, {"id": "false_alarm", "label": "False alarm"}]
ANSWER_WORDS = {"real": "Real", "planned": "Planned", "false_alarm": "False alarm"}
PRIORITY_ORDER = {"high": 0, "medium": 1, "low": 2}
RULE_WORDS = {"R1": "spike", "R2": "slow creep", "R3": "new spend", "R4": "forecast over budget"}
# Used with fullmatch, as Go's regexp is: Python's `$` would also let a trailing newline through.
ID_RE = re.compile(r"[a-z0-9][a-z0-9_-]{0,63}")
GROUP_RE = re.compile(r"[a-z0-9][a-z0-9_-]{0,31}")
PROMPT_VERSION_RE = re.compile(r"^<!-- prompt-version: (\S+) -->")
UNVERIFIED = ("This finding is unverified: what the analysis wrote about it did not match the stored data, or evidence it "
              "cited was not found. The numbers above are code's own; the cause is the analysis's word alone.")


class Fail(Exception):
    """A reason to exit 2."""


# ---- reading ------------------------------------------------------------------

def _optional(step):
    """A step's output as an object, or None when it is absent or unreadable."""
    try:
        got = oc_io.read_input(step)
    except (OSError, ValueError, RecursionError):
        return None
    return got if isinstance(got, dict) else None


def _num(v):
    if isinstance(v, bool) or not isinstance(v, (int, float)):
        return 0.0
    try:
        f = float(v)
    except OverflowError:
        return 0.0
    return f if math.isfinite(f) else 0.0


def _str(v):
    return oc_text.clean(v) if isinstance(v, str) else ""


def _list(v):
    return v if isinstance(v, list) else []


def prompt_version():
    """The version line of the analyze prompt (the app folder is read-only beside scripts/), or None."""
    path = os.path.join(os.path.dirname(os.path.abspath(__file__)), os.pardir, "prompts", "analyze.md")
    try:
        with open(path, encoding="utf-8") as f:
            m = PROMPT_VERSION_RE.match(f.readline())
    except (OSError, ValueError):
        return None
    return m.group(1) if m else None


def load_analysis():
    """(analysis, verdict, usable). Usable: the analyze output exists and is a findings list, and verify passed it."""
    analyze, verify = _optional("analyze"), _optional("verify")
    usable = (analyze is not None and isinstance(analyze.get("findings"), list) and verify is not None
              and verify.get("check") == "pass" and verify.get("answered") is True)
    return analyze, verify, usable


# ---- the findings of the week ----------------------------------------------------

def _item(c, section):
    key = c["key"]
    pct = c.get("pct")
    week = c.get("week_of_finding")
    return {
        "key": key, "id": _str(c.get("id")), "rule": _str(c.get("rule")) or key.split("|")[0],
        "provider": _str(c.get("provider")), "account": _str(c.get("account")), "service": _str(c.get("service")),
        "region": _str(c.get("region")), "currency": _str(c.get("currency")), "observed": _num(c.get("observed")),
        "baseline": _num(c.get("baseline")), "delta": _num(c.get("delta")),
        "pct": _num(pct) if isinstance(pct, (int, float)) and not isinstance(pct, bool) else None,
        "week": week if isinstance(week, int) and not isinstance(week, bool) and week >= 1 else None,
        "signal": _str(c.get("provider_signal")), "last_answer": _str(c.get("last_answer")) or None,
        "answered_at": _str(c.get("answered_at")) or None, "quiet_until": _str(c.get("quiet_until")) or None,
        "section": section, "judged": False, "verified": False, "problems": [],
    }


def candidate_items(cands_out):
    """(items, series_of_key): every candidate of the three lists, section as the candidates step put it."""
    items, series_of = [], {}
    for name, section in (("candidates", "look"), ("over_cap", "over_cap"), ("quiet", "quiet")):
        for c in _list(cands_out.get(name)):
            if isinstance(c, dict) and isinstance(c.get("key"), str):
                it = _item(c, section)
                items.append(it)
                series_of[it["key"]] = (it["provider"], it["account"], it["service"], it["region"])
    return items, series_of


def _raw_name(conn, column, provider, account, written):
    """The stored name a key part stands for ("|" is written "/" in keys); the part itself when it is not one name."""
    if written == "*":
        return written
    names = [n for (n,) in conn.execute(
        "select distinct %s from cost_daily where provider = ? and account = ? and charge_category = 'Usage'" % column,
        (provider, account)) if n.replace("|", "/") == written]
    return names[0] if len(names) == 1 else written


def apply_analysis(conn, items, analysis, verdict, period_end):
    """Put the agent's verdict on every item it spoke of, and return the findings it found itself as new items.

    Each judged item gets verdict, priority, cause, confidence, recommendation, reason, evidence and whether code
    verified it. Numbers are never copied: a candidate keeps its own, an agent finding takes verify's (code's)."""
    entries = {}
    for f in _list(analysis.get("findings")):
        if isinstance(f, dict) and isinstance(f.get("key"), str):
            entries.setdefault(f["key"], f)
    results = {r["key"]: r for r in _list(verdict.get("results")) if isinstance(r, dict) and isinstance(r.get("key"), str)}
    known = {it["key"]: it for it in items}
    new = []
    for key, f in entries.items():
        res = results.get(key)
        if key in known:
            it = known[key]
            if it["section"] != "look":
                continue  # an over-cap or quiet candidate stays as code wrote it, whatever the agent said
        elif key.startswith("agent|") and res is not None and len(key.split("|")) == 5:
            _, provider, account, service, region = key.split("|")
            it = _item({"key": key, "rule": "agent", "provider": provider, "account": account,
                        "service": _raw_name(conn, "service", provider, account, service),
                        "region": _raw_name(conn, "region", provider, account, region), "currency": res.get("currency"),
                        "observed": res.get("observed"), "baseline": res.get("baseline"), "delta": res.get("delta")}, "look")
            baseline = it["baseline"]
            it["pct"] = it["delta"] / baseline if baseline > 0 else None
            new.append(it)
        else:
            continue
        evidence = [(_str(e.get("kind")), _str(e.get("id"))) for e in _list(f.get("evidence")) if isinstance(e, dict)]
        it.update(judged=True, verdict=f.get("verdict") if f.get("verdict") in ("report", "likely_noise") else "report",
                  priority=f.get("priority") if f.get("priority") in PRIORITY_ORDER else None,
                  cause=_str(f.get("cause")), confidence=f.get("confidence") if f.get("confidence") in PRIORITY_ORDER else None,
                  recommendation=_str(f.get("recommendation")), reason=_str(f.get("reason")), evidence=evidence,
                  verified=res is not None and res.get("verified") is True,
                  problems=[_str(p) for p in _list((res or {}).get("problems"))])
        if it["section"] == "look" and it["verdict"] == "likely_noise":
            it["section"] = "noise"
    return new


def record_agent_findings(conn, new, period_end):
    """The agent's own findings go through record_hits, so they are one row per key and one hit per week like any
    other; an answer already given on the key (quiet_until) puts the finding in Quiet, not in the list to look at."""
    oc_findings.record_hits(conn, [dict(it) for it in new], period_end)
    for it in new:
        state, quiet_until, answer, answered_at = conn.execute(
            "select state, quiet_until, last_answer, answered_at from findings where key = ?", (it["key"],)).fetchone()
        it.update(state=state, quiet_until=quiet_until, last_answer=answer, answered_at=answered_at)
        if oc_findings.is_quiet(quiet_until, period_end):
            it["section"] = "quiet"


def settle(conn, items, period_end):
    """Each item's id (the findings row's) and week of the finding; the week of a candidate is what the candidates
    step stored with its hit."""
    ids = dict(conn.execute("select key, id from findings"))
    for it in items:
        it["id"] = ids.get(it["key"]) or it["id"]
        if it["week"] is None:
            it["week"] = max(1, oc_findings.week_of_finding(conn, it["key"], period_end))


def write_verdicts(conn, items):
    for it in items:
        if it["judged"]:
            conn.execute(
                "update findings set verdict = ?, priority = ?, verified = ?, cause = ?, confidence = ?,"
                " recommendation = ?, reason = ? where key = ?",
                (it["verdict"], it["priority"], 1 if it["verified"] else 0, it["cause"], it["confidence"],
                 it["recommendation"], it["reason"], it["key"]))


def stamp_reported(conn, items, period_end, now):
    """reported_at on every hit of each printed finding up to this period end: a hit of a week with no report counts as
    reported once the finding is printed again, so it is never listed under "Found while no report was made" later."""
    for it in items:
        conn.execute("update finding_hits set reported_at = ? where key = ? and period = ? and period_end <= ? and reported_at is null",
                     (now, it["key"], oc_findings.PERIOD, period_end.isoformat()))


def missed_items(conn, period_end, shown):
    """The findings, not closed, that fired in a week whose report was never made and not since (R26), as items with
    the numbers code stored for the newest such week. `shown` are the keys this report prints anyway."""
    out = []
    for key, fid, rule, provider, account, service, region, currency, state, quiet_until, answer, answered_at in conn.execute(
            "select key, id, rule, provider, account, service, region, currency, state, quiet_until, last_answer, answered_at"
            " from findings where state != 'closed' and last_seen < ? order by key", (period_end.isoformat(),)):
        if key in shown:
            continue
        hits = conn.execute(
            "select period_end, observed, baseline, delta from finding_hits where key = ? and period = ? and period_end < ?"
            " and reported_at is null order by period_end desc", (key, oc_findings.PERIOD, period_end.isoformat())).fetchall()
        if not hits:
            continue
        pe, observed, baseline, delta = hits[0]
        it = _item({"key": key, "id": fid, "rule": rule, "provider": provider, "account": account, "service": service,
                    "region": region, "currency": currency, "observed": observed, "baseline": baseline, "delta": delta,
                    "last_answer": answer, "answered_at": answered_at, "quiet_until": quiet_until}, "missed")
        it["pct"] = it["delta"] / it["baseline"] if it["baseline"] > 0 else None
        try:
            it["week"] = max(1, oc_findings.week_of_finding(conn, key, datetime.date.fromisoformat(pe)))
        except ValueError:
            it["week"] = 1
        it.update(hit_end=pe, missed_weeks=len(hits))
        out.append(it)
    return out


def write_gaps(conn, run_id, analysis):
    """This run's data gaps, replacing any an earlier try of this step left under the same run id."""
    conn.execute("delete from data_gaps where run_id = ?", (run_id,))
    for g in _list(analysis.get("data_gaps")):
        if isinstance(g, dict) and _str(g.get("need")):
            conn.execute("insert into data_gaps(run_id, need, would_answer, possible_source, finding_key) values (?, ?, ?, ?, ?)",
                         (run_id, _str(g.get("need"))[:64], _str(g.get("would_answer"))[:300],
                          _str(g.get("possible_source"))[:200], _str(g.get("finding_key"))[:300]))


# ---- the fee line's figures -----------------------------------------------------------

def ledger_month(period_end):
    """The month fetch wrote the ledger under: the month of the day it ran, which is its period end plus the lag."""
    return (period_end + datetime.timedelta(days=oc_io.FETCH_LAG_DAYS)).strftime("%Y-%m")


def ledger_row(conn, period_end):
    row = conn.execute("select requests, usd from api_ledger where month = ? and provider = 'aws' and api = 'ce'",
                       (ledger_month(period_end),)).fetchone()
    return (int(row[0]), _num(row[1])) if row else (0, 0.0)


# ---- words ---------------------------------------------------------------------------

def _amt(x):
    return "%.2f" % (0.0 if round(x, 2) == 0 else x)


def _signed(x):
    return "%+.2f" % (0.0 if round(x, 2) == 0 else x)


def _day(text):
    at = oc_findings.parse_at(text)
    return at.date().isoformat() if at is not None else None


def _name(value, wild, empty):
    text = oc_text.plain(value, NAME_LIMIT)
    return wild if text == "*" else text or empty


def title_of(it):
    """The finding's one-line title for report.json: plain text, cut to 200 characters."""
    where = "%s %s" % (_name(it["service"], "all services", "no service"), _name(it["region"], "all regions", "no region"))
    cur, rule = oc_text.plain(it["currency"], 12), oc_text.plain(it["rule"], 20)
    if it["rule"] == "R4":
        core = "%s: %s %s over budget (%s, week %d)" % (where, _signed(it["delta"]), cur, rule, it["week"])
    else:
        core = "%s: %s %s a week (%s, week %d)" % (where, _signed(it["delta"]), cur, rule, it["week"])
    return oc_text.plain(core, TITLE_LIMIT) or "finding"


def numbers_line(it):
    cur = md_text(it["currency"], 12)
    o, b, d = it["observed"], it["baseline"], it["delta"]
    if it["rule"] == "R4":
        return "- Forecast for the month: %s %s. Budget: %s %s. %s by %s %s." % (
            _amt(o), cur, _amt(b), cur, "Over budget" if d > 0 else "Under budget", _amt(abs(d)), cur)
    usual = {"R2": "7 weeks earlier", "R3": "In the 90 days before"}.get(it["rule"], "Usual (median of the 8 weeks before)")
    pct = " (%s%%)" % ("%+.0f" % (it["pct"] * 100)) if it["pct"] is not None else ""
    return "- This week: %s %s. %s: %s %s. Change: %s %s%s." % (_amt(o), cur, usual, _amt(b), cur, _signed(d), cur, pct)


def answer_line(it):
    """What the person answered, and how long the finding stays quiet."""
    if it["last_answer"] not in ANSWER_WORDS and not it["quiet_until"]:
        return None
    parts = []
    if it["last_answer"] in ANSWER_WORDS:
        on = _day(it["answered_at"])
        parts.append("You marked this %s%s" % (ANSWER_WORDS[it["last_answer"]], " on " + on if on else ""))
    if it["quiet_until"]:
        parts.append("it stays quiet until %s" % md_text(it["quiet_until"], 10) if parts else "Quiet until %s" % md_text(it["quiet_until"], 10))
    return "- " + "; ".join(parts) + "."


class Detail:
    """The detail items, found by the keys they list (R1, R2 and R3 on one series share one item) or by series."""

    def __init__(self, detail, series_of):
        self.by_key, self.by_series, self.events = {}, {}, {}
        for item in _list((detail or {}).get("items")):
            if not isinstance(item, dict):
                continue
            keys = [k for k in _list(item.get("keys")) if isinstance(k, str)]
            if isinstance(item.get("key"), str):
                keys.append(item["key"])
            for k in keys:
                self.by_key.setdefault(k, item)
                if k in series_of:
                    self.by_series.setdefault(series_of[k], item)
            for e in _list(item.get("events")):
                if isinstance(e, dict) and isinstance(e.get("id"), str):
                    self.events.setdefault(e["id"].replace("|", "/"), e)

    def for_item(self, it):
        return self.by_key.get(it["key"]) or self.by_series.get((it["provider"], it["account"], it["service"], it["region"]))

    def lines(self, it):
        item = self.for_item(it)
        if item is None:
            return []
        out = []
        moves = [u for u in _list(item.get("usage_types")) if isinstance(u, dict) and u.get("currency") == it["currency"]
                 and _num(u.get("delta")) > 0]
        moves.sort(key=lambda u: -_num(u.get("delta")))
        if moves:
            out.append("- Biggest usage types: " + ", ".join(
                "%s %s %s" % (md_text(u.get("usage_type"), 120), _signed(_num(u["delta"])), md_text(it["currency"], 12)) for u in moves[:3]) + ".")
        notes = [md_text(e, 200) for e in _list(item.get("errors")) if isinstance(e, str)]
        if notes:
            out.append("- Drill-down note: " + " ".join(_end(n) for n in notes[:2]))
        return out

    def evidence_text(self, kind, ident):
        """`kind: id`, the id without its own `kind:` prefix; a CloudTrail id also names the event the detail file holds."""
        prefix = kind + ":"
        rest = ident[len(prefix):] if ident.startswith(prefix) else ident
        text = "%s: %s" % (md_text(kind, 40), md_text(rest, 400))
        e = self.events.get(rest.replace("|", "/")) if kind == "cloudtrail" else None
        if e is not None:
            who = " by " + md_text(e.get("user"), 80) if e.get("user") else ""
            when = ", " + md_text(e.get("time"), 40) if e.get("time") else ""
            text += " (%s%s%s)" % (md_text(e.get("name"), 80), who, when)
        return text


def finding_lines(it, n, detail, usable):
    """The report.md block of a finding to look at (or, when the analysis failed, of a candidate)."""
    out = ["### %d. %s" % (n, md_text(title_of(it), TITLE_LIMIT))]
    if usable and it["judged"] and it["priority"]:
        out.append("- Priority: %s." % it["priority"])
    out.append(numbers_line(it))
    week = "- Week %d of this finding." % it["week"]
    if it["signal"] == "agrees":
        week += " AWS's own anomaly detector flagged it too."
    elif it["signal"] == "provider_only":
        week += " Found by AWS's own anomaly detector, not by a rule."
    out.append(week)
    if usable and it["judged"]:
        if it["cause"]:
            sure = it["confidence"] == "high"
            out.append("- %s (%s confidence): %s" % ("Cause" if sure else "Possible cause", md_text(it["confidence"] or "low", 10), md_text(it["cause"])))
        if it["recommendation"]:
            out.append("- Recommendation: " + md_text(it["recommendation"]))
        if it["evidence"]:
            out.append("- Evidence: " + "; ".join(detail.evidence_text(k, i) for k, i in it["evidence"]) + ".")
    out += detail.lines(it)
    if usable and (not it["judged"] or not it["verified"]):
        out.append("- " + UNVERIFIED)
    return out


def missed_lines(it):
    """A finding from a week with no report: its title, the week, code's numbers of that week, any answer."""
    weeks = " It fired in %d weeks that had no report; these are the last one's numbers." % it["missed_weeks"] if it["missed_weeks"] > 1 else ""
    out = ["### " + md_text(title_of(it), TITLE_LIMIT), "- Week ending %s.%s" % (md_text(it["hit_end"], 10), weeks), numbers_line(it)]
    answer = answer_line(it)
    if answer:
        out.append(answer)
    return out


def other_lines(it, detail, why=None):
    out = ["### " + md_text(title_of(it), TITLE_LIMIT), numbers_line(it)]
    if why:
        out.append("- Set aside because: " + _end(md_text(why) or "no reason given"))
    answer = answer_line(it)
    if answer:
        out.append(answer)
    return out


# ---- the sections ----------------------------------------------------------------------

def _by_size(it):
    return (-abs(it["delta"]), it["key"])


def _end(escaped):
    """An already escaped sentence with one full stop at its end, unless it ends in some stop of its own."""
    return escaped if not escaped or escaped.endswith((".", "?", "!")) else escaped + "."


def _count_words(n, one, many):
    return "%d %s" % (n, one if n == 1 else many)


def spend_lines(conn, sources, period_end, budget):
    out = ["## Spend", ""]
    if not sources:
        return out + ["No source was read this week.", ""]
    first = period_end.replace(day=1)
    last_first = (first - datetime.timedelta(days=1)).replace(day=1)
    for provider, block in sorted(sources.items()):
        account = _str(block.get("account"))
        out += ["### %s account %s" % (md_text(provider, 40), md_text(account, 40)), ""]
        left = block.get("backfill_left_days")
        if isinstance(left, int) and not isinstance(left, bool) and left > 0:
            out += ["History is still loading: %s are not fetched yet." % _count_words(left, "day", "days"), ""]
        out += gap_lines(block.get("recent_gap"))
        notes = [md_text(e, 200) for e in _list(block.get("errors")) if isinstance(e, str)]
        if notes:
            out += ["Fetch notes: " + " ".join(_end(n) for n in notes[:3]), ""]
        currencies = [c for (c,) in conn.execute(
            "select distinct currency from cost_daily where provider = ? and account = ? and date between ? and ? order by currency",
            (provider, account, last_first.isoformat(), period_end.isoformat()))]
        if not currencies:
            out += ["No cost rows for this month or last month yet.", ""]
        have, need = oc_rules.month_fetched(conn, provider, account, period_end)
        if currencies and have < need:
            # a day missing either query makes the month's total wrong in either direction (N1): no total, no comparison
            out += ["The month is not fully fetched yet (%d of %d days have every charge), so this report shows no month "
                    "to date and no comparison with the budget." % (have, need), ""]
        for cur in currencies:
            series = (provider, account, "*", "*", cur)
            out += ["**%s**" % md_text(cur, 12), ""]
            if have == need:
                mtd = oc_rules.month_to_date(conn, series, period_end)
                out.append("- Month to date (%s to %s): %s %s, all charges." % (first.isoformat(), period_end.isoformat(), _amt(mtd), md_text(cur, 12)))
                if budget is not None:
                    out.append(forecast_line(conn, series, period_end, budget, _str(block.get("forecast"))))
            out.append("")
            out += other_charges(conn, provider, account, cur, first, last_first, period_end)
    return out


def gap_lines(gap):
    """fetch's recent_gap (R28): the run stopped catching up after a pause, so some of the newest days are missing."""
    if not isinstance(gap, dict):
        return []
    days = gap.get("days")
    count = _count_words(days, "day", "days") if isinstance(days, int) and not isinstance(days, bool) else "Some days"
    line = "The newest days are not all fetched yet: %s between %s and %s are missing (%s)." % (
        count, md_text(gap.get("first"), 10), md_text(gap.get("last"), 10), md_text(gap.get("reason"), 200) or "no reason given")
    return [line + " The next runs fetch them, newest first. Until then the rules that need those days wait; they "
            "are listed under Rules that need more history.", ""]


def forecast_line(conn, series, period_end, budget, status):
    provider, account, _, _, cur = series
    if oc_rules.forecast_mean(conn, provider, account, cur, period_end) is None:
        extra = " (fetch said: %s)" % md_text(status, 200) if status and status != "ok" else ""
        return "- Budget: %s, but there is no forecast for this month, so there is no forecast line%s." % (_amt(budget), extra)
    n = oc_rules.numbers(conn, "R4", series, period_end, budget)
    mtd = oc_rules.month_to_date(conn, series, period_end)
    rest = n.observed - mtd
    verdict = ("over by %s" % _amt(n.delta)) if n.delta > 0 else ("under by %s" % _amt(-n.delta))
    return ("- Forecast for the month: %s %s (month to date %s plus %s for the rest), against a budget of %s: %s. "
            "The forecast starts today, so yesterday's partial day is not in it." % (
                _amt(n.observed), md_text(cur, 12), _amt(mtd), _amt(rest), _amt(budget), verdict))


def other_charges(conn, provider, account, cur, first, last_first, period_end):
    """Non-usage charges (tax, credits, fees) by category: this month so far against the whole of last month."""
    this_end = first - datetime.timedelta(days=1)
    rows = {}
    for cat, month, billed in conn.execute(
            "select charge_category, case when date >= ? then 'this' else 'last' end, sum(billed) from cost_daily"
            " where provider = ? and account = ? and currency = ? and charge_category != 'Usage' and date between ? and ?"
            " group by 1, 2", (first.isoformat(), provider, account, cur, last_first.isoformat(), period_end.isoformat())):
        rows.setdefault(cat, {})[month] = billed
    if not rows:
        return ["No tax, credit or fee lines in this month or last month.", ""]
    out = ["Other charges (not usage) in %s: this month so far against the whole of last month." % md_text(cur, 12), "",
           "| Category | This month so far | Last month |", "|---|---|---|"]
    for cat in sorted(rows):
        out.append("| %s | %s | %s |" % (md_text(cat, 40), _amt(rows[cat].get("this", 0.0)), _amt(rows[cat].get("last", 0.0))))
    return out + [""]


def _last_reports(n):
    return "last report" if n == 1 else "last %d reports" % n


def lacked_lines(conn):
    """The `need`s the analysis named over the last 4 reports: in how many of those reports each was named."""
    runs = [r for (r,) in conn.execute("select run_id from reports order by period_end desc, created_at desc, run_id desc limit ?", (GAP_REPORTS,))]
    if not runs:
        return []
    rank = {r: i for i, r in enumerate(runs)}
    marks = ",".join("?" * len(runs))
    got = {}
    for run_id, need, would, source in conn.execute(
            "select run_id, need, would_answer, possible_source from data_gaps where run_id in (%s)" % marks, runs):
        g = got.setdefault(need, {"runs": set(), "newest": rank[run_id], "would": would, "source": source})
        g["runs"].add(run_id)  # a report that names a need twice names it once
        if rank[run_id] < g["newest"]:
            g.update(newest=rank[run_id], would=would, source=source)
    if not got:
        return []
    out = ["## What the analysis lacked", "",
           "What the analysis said it could not answer for want of data, counted over the %s:" % _last_reports(len(runs)), ""]
    for need, g in sorted(got.items(), key=lambda kv: (-len(kv[1]["runs"]), kv[0])):
        if len(runs) == 1:
            line = "- %s: asked for in the last report." % md_text(need, 64)
        else:
            line = "- %s: asked for in %d of the %s." % (md_text(need, 64), len(g["runs"]), _last_reports(len(runs)))
        if g["would"]:
            line += " It would answer: %s" % _end(md_text(g["would"], 300))
        if g["source"]:
            line += " Possible source: %s." % md_text(g["source"], 200)
        out.append(line)
    return out + [""]


def did_lines(conn, period_end):
    """Per rule and verdict, how the person answered over the last 26 weeks. Each answer is counted against the
    verdict the finding held when the answer was applied (answers.verdict_shown), whatever the verdict is now."""
    cutoff = datetime.datetime.combine(period_end - datetime.timedelta(weeks=ANSWER_WEEKS), datetime.time(), datetime.timezone.utc)
    tally = {}
    for rule, verdict, answer, at in conn.execute(
            "select rule, verdict_shown, answer, answered_at from answers where verdict_shown is not null"):
        when = oc_findings.parse_at(at)
        if when is not None and when >= cutoff and answer in oc_findings.ANSWERS:
            tally.setdefault((rule, verdict), {}).setdefault(answer, 0)
            tally[(rule, verdict)][answer] += 1
    out = ["## How the analysis did", ""]
    if not tally:
        return out + ["Nothing has been marked yet. The Real, Planned and False alarm buttons feed this table.", ""]
    out += ["What you answered in the last %d weeks, by what the analysis had said when you answered:" % ANSWER_WEEKS, "",
            "| Rule | The analysis said | Real | Planned | False alarm |", "|---|---|---|---|---|"]
    for (rule, verdict), t in sorted(tally.items(), key=lambda kv: (kv[0][0], kv[0][1] != "report", kv[0][1])):
        out.append("| %s | %s | %d | %d | %d |" % (md_text(rule, 20), "report" if verdict == "report" else "likely noise",
                                                   t.get("real", 0), t.get("planned", 0), t.get("false_alarm", 0)))
    return out + [""]


def _money(x, cur):
    return "$%.2f" % x if cur == "USD" else "%.2f %s" % (x, md_text(cur, 12))


def fee_lines(conn, sources, period_end):
    requests, usd = ledger_row(conn, period_end)
    month_first = datetime.date.fromisoformat(ledger_month(period_end) + "-01")
    out = ["## Cost Explorer fees this month", "",
           "- This app counted %s in runs that finished, about $%.2f. A run that failed after paying is not in this count." % (
               _count_words(requests, "request", "requests"), usd)]
    accounts = sorted({_str(b.get("account")) for p, b in sources.items() if p == "aws"})
    if month_first > period_end:
        out.append("- AWS's bill for this month has no complete day in the data yet.")
    else:
        billed = {}
        for account in accounts:
            for cur, total in conn.execute(
                    "select currency, sum(billed) from cost_daily where provider = 'aws' and account = ? and service = 'AWS Cost Explorer'"
                    " and date between ? and ? group by currency", (account, month_first.isoformat(), period_end.isoformat())):
                billed[cur] = billed.get(cur, 0.0) + total
        if billed:
            out.append("- AWS billed %s for AWS Cost Explorer through %s." % (
                " and ".join(_money(t, c) for c, t in sorted(billed.items())), period_end.isoformat()))
        else:
            out.append("- AWS shows no charge for AWS Cost Explorer through %s in the data fetched." % period_end.isoformat())
    return out + [""], requests


def skipped_lines(skipped):
    lines = []
    for s in skipped:
        if not isinstance(s, dict):
            continue
        rule, where = _str(s.get("rule")), "%s account %s" % (md_text(s.get("provider"), 40), md_text(s.get("account"), 40))
        if rule == "R4" and s.get("reason") == "month_not_fetched":
            have, need = s.get("have_days"), s.get("need_days")
            counts = " (%d of %d days have every charge)" % (have, need) if all(
                isinstance(v, int) and not isinstance(v, bool) for v in (have, need)) else ""
            lines.append("- R4 (%s), %s: the month is not fully fetched yet%s, so the forecast is not compared with the "
                         "budget this week." % (RULE_WORDS["R4"], where, counts))
            continue
        if rule == "key_collision":
            lines.append("- %s: two series wrote the same key; the smaller change was dropped (key %s, rule %s)." % (
                where, md_text(s.get("key"), 300), md_text(s.get("dropped_rule"), 20)))
            continue
        have, need = s.get("have_days"), s.get("need_days")
        word = RULE_WORDS.get(rule)
        lines.append("- %s%s, %s: %s, needs %s." % (
            md_text(rule, 20), " (%s)" % word if word else "", where,
            "has %s of history" % _count_words(have, "day", "days") if isinstance(have, int) and not isinstance(have, bool) else "has an unknown amount of history",
            _count_words(need, "day", "days") if isinstance(need, int) and not isinstance(need, bool) else "more history"))
    if not lines:
        return []
    return ["## Rules that need more history", ""] + lines + [""]


# ---- the whole report -----------------------------------------------------------------------

def json_entries(items_by_section):
    """report.json's findings: not collapsed first, then collapsed, at most MAX_JSON_FINDINGS, each one the reader accepts."""
    out, seen = [], set()
    for section, collapsed in (("look", False), ("missed", False), ("noise", True), ("over_cap", True), ("quiet", True)):
        for it in items_by_section.get(section, ()):
            group = re.sub(r"[^a-z0-9_-]", "", it["rule"].lower())[:32]
            if not ID_RE.fullmatch(it["id"]) or it["id"] in seen or not GROUP_RE.fullmatch(group):
                continue  # one entry the reader refuses would make the whole list unreadable
            seen.add(it["id"])
            out.append({"id": it["id"], "group": group, "title": title_of(it), "collapsed": collapsed, "options": [dict(o) for o in OPTIONS]})
    return out


def main():
    run_id = os.environ.get("APP_RUN_ID", "")
    if not run_id:
        raise Fail("APP_RUN_ID is not set")
    cands_out = _optional("candidates")
    if cands_out is None:
        raise Fail("there is no readable candidates input")
    fetch = _optional("fetch") or {}
    listed = fetch.get("sources")
    sources = {p: b for p, b in listed.items() if isinstance(b, dict)} if isinstance(listed, dict) else {}
    if cands_out.get("period_end") is None:
        return short_report()
    try:
        period_end = datetime.date.fromisoformat(cands_out["period_end"])
    except (TypeError, ValueError):
        raise Fail("the candidates' period_end is unreadable")
    now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    analysis, verify, usable = load_analysis()
    conn = oc_db.connect(os.path.join("state", "state.db"))
    try:
        try:
            body = build(conn, run_id, cands_out, sources, period_end, now, analysis, verify, usable)
            write_files(body)
            conn.commit()
        except BaseException:
            conn.rollback()
            raise
    finally:
        conn.close()
    return 0


def build(conn, run_id, cands_out, sources, period_end, now, analysis, verify, usable):
    items, series_of = candidate_items(cands_out)
    if usable:
        new = apply_analysis(conn, items, analysis, verify, period_end)
        record_agent_findings(conn, new, period_end)
        items += new
    settle(conn, items, period_end)
    if usable:
        write_verdicts(conn, items)
        write_gaps(conn, run_id, analysis)
    items += missed_items(conn, period_end, {it["key"] for it in items})
    stamp_reported(conn, items, period_end, now)
    return finish(conn, run_id, cands_out, sources, period_end, now, items, series_of, usable, verify)


def finish(conn, run_id, cands_out, sources, period_end, now, items, series_of, usable, verify):
    budget = oc_io.budget_param()
    by = {s: sorted([i for i in items if i["section"] == s], key=_by_size) for s in ("look", "missed", "noise", "over_cap", "quiet")}
    if usable:
        by["look"].sort(key=lambda i: (PRIORITY_ORDER.get(i["priority"], 3), _by_size(i)))
    unverified = sum(1 for i in by["look"] if usable and not i["verified"])
    fee, requests = fee_lines(conn, sources, period_end)
    entries = json_entries(by)
    cut = entries[:MAX_JSON_FINDINGS]
    summary = {"period_end": period_end.isoformat(), "findings": len(by["look"]), "likely_noise": len(by["noise"]),
               "unverified": unverified, "paid_requests_month": requests}
    prompt_ver = prompt_version()
    stored = dict(summary, analysis="used" if usable else "failed", not_analysed=len(by["over_cap"]), quiet=len(by["quiet"]),
                  candidates=len(items) - len(by["missed"]), missed=len(by["missed"]))
    conn.execute("insert or replace into reports(run_id, period_end, app_version, prompt_version, summary_json, created_at)"
                 " values (?, ?, ?, ?, ?, ?)", (run_id, period_end.isoformat(), oc_version.APP_VERSION, prompt_ver,
                                               json.dumps(stored, sort_keys=True), now))
    detail = Detail(_optional("detail"), series_of)
    md = markdown(conn, cands_out, sources, period_end, by, detail, usable, verify, budget, summary, fee, entries, run_id, prompt_ver)
    out = dict(stored, buttons=len(cut))
    return md, {"findings": cut, "summary": summary}, out


def markdown(conn, cands_out, sources, period_end, by, detail, usable, verify, budget, summary, fee, entries, run_id, prompt_ver):
    pe = period_end.isoformat()
    parts = ["%s to look at" % summary["findings"], "%s likely noise" % summary["likely_noise"]]
    if usable and summary["unverified"]:
        parts[0] += " (%d unverified)" % summary["unverified"]
    if by["missed"]:
        parts.append("%d found while no report was made" % len(by["missed"]))
    if by["over_cap"]:
        parts.append("%d not analysed" % len(by["over_cap"]))
    if by["quiet"]:
        parts.append("%d quiet" % len(by["quiet"]))
    lines = ["# 1cost weekly report: week ending %s" % pe, "", ", ".join(parts) + ".", ""]
    if not usable:
        lines += [FAILED_LINE, ""]
        said = verify.get("message") if isinstance(verify, dict) and verify.get("check") == "fail" else None
        if said:
            lines += ["The checker said: %s" % md_text(said, 300), ""]
    if len(entries) > MAX_JSON_FINDINGS:
        lines += ["Only %d of the %d findings below have Real, Planned and False alarm buttons this week (the list is capped), "
                  "the ones to look at first." % (MAX_JSON_FINDINGS, len(entries)), ""]
    if usable:
        lines += ["## Findings to look at", ""]
        empty = "Nothing needs a look this week."
    else:
        lines += ["## Candidates code found", ""]
        empty = "Code found no candidates this week."
    if by["look"]:
        for n, it in enumerate(by["look"], 1):
            lines += finding_lines(it, n, detail, usable) + [""]
    else:
        lines += [empty, ""]
    if by["missed"]:
        lines += ["## Found while no report was made", "",
                  "These fired in a week whose report was never made, and have not fired since. The numbers are code's, "
                  "from that week.", ""]
        for it in by["missed"]:
            lines += missed_lines(it) + [""]
    if by["over_cap"]:
        lines += ["## Not analysed", "",
                  "There were more candidates than the analysis can read, so these were not analysed. Their numbers are code's.", ""]
        for it in by["over_cap"]:
            lines += other_lines(it, detail) + [""]
    if by["noise"]:
        lines += ["## Likely noise", "", "The analysis set these aside. Each is listed with its reason.", ""]
        for it in by["noise"]:
            lines += other_lines(it, detail, it.get("reason") or "") + [""]
    if by["quiet"]:
        lines += ["## Quiet", "", "You answered these Planned or False alarm in the last 4 weeks, so they stay quiet until the date shown.", ""]
        for it in by["quiet"]:
            lines += other_lines(it, detail) + [""]
    lines += spend_lines(conn, sources, period_end, budget)
    lines += lacked_lines(conn)
    lines += did_lines(conn, period_end)
    lines += fee
    lines += skipped_lines(_list(cands_out.get("rules_skipped")))
    lines += ["---", "", "1cost %s, prompt %s, week ending %s, run %s" % (
        oc_version.APP_VERSION, md_text(prompt_ver or "unknown", 40), pe, md_text(run_id, 80))]
    return "\n".join(lines) + "\n"


def short_report():
    """No source was read this week (the AWS source is off): a short report, and the state is left alone."""
    md = ("# 1cost weekly report\n\nNo source was read this week, so there is nothing to report. "
          "Turn a source on in the app's settings.\n\n---\n\n1cost %s\n" % oc_version.APP_VERSION)
    summary = {"period_end": None, "findings": 0, "likely_noise": 0, "unverified": 0, "paid_requests_month": 0}
    write_files((md, {"findings": [], "summary": summary}, dict(summary, analysis="failed", buttons=0)))
    return 0


def _write(name, text):
    os.makedirs("out", exist_ok=True)
    tmp = os.path.join("out", name + ".tmp")
    with open(tmp, "w", encoding="utf-8") as f:
        f.write(text)
    os.replace(tmp, os.path.join("out", name))


def write_files(body):
    md, doc, out = body
    _write("report.md", md)
    _write("report.json", json.dumps(doc, ensure_ascii=False, indent=2) + "\n")
    oc_io.write_output(out)


def fallback(exc):
    """The last resort for a bug nobody foresaw: the candidates' own numbers, FALLBACK_LINE, and nothing else.

    No state is read or written here. By now main() has rolled its transaction back, so the state is exactly what the
    candidates step left, and a step that exits 0 gives the engine that to keep: no verdicts, no reports row, no gaps
    this week, which a later week does not depend on. Only the exception's class is named, never its text (which can
    hold what the agent wrote). If this cannot write the files either, the exception goes up and the step fails."""
    sys.stderr.write("report fell back to the code-only report (%s); the state was left as the candidates step wrote it\n" % type(exc).__name__)
    cands_out = _optional("candidates") or {}
    items, _ = candidate_items(cands_out)
    for it in items:
        it["week"] = it["week"] or 1
    by = {s: sorted([i for i in items if i["section"] == s], key=_by_size) for s in ("look", "over_cap", "quiet")}
    by["noise"] = []
    period = cands_out.get("period_end") if isinstance(cands_out.get("period_end"), str) else None
    lines = ["# 1cost weekly report" + (": week ending %s" % md_text(period, 10) if period else ""), "", FALLBACK_LINE, ""]
    for heading, section in (("Candidates code found", "look"), ("Not analysed", "over_cap"), ("Quiet", "quiet")):
        if by[section]:
            lines += ["## " + heading, ""]
            for it in by[section]:
                try:
                    lines += other_lines(it, None) + [""]
                except Exception:
                    lines += ["### " + md_text(it["key"], 300), ""]
    if not any(by.values()):
        lines += ["## Candidates code found", "", "Code found no candidates this week.", ""]
    entries = json_entries(by)[:MAX_JSON_FINDINGS]
    summary = {"period_end": period, "findings": len(by["look"]), "likely_noise": 0, "unverified": 0, "paid_requests_month": 0}
    write_files(("\n".join(lines + ["---", "", "1cost %s" % oc_version.APP_VERSION]) + "\n", {"findings": entries, "summary": summary},
                 dict(summary, analysis="failed", fallback=True, buttons=len(entries))))
    return 0


if __name__ == "__main__":
    try:
        sys.exit(main())
    except Fail as e:
        sys.stderr.write("report stopped: %s\n" % e)
        sys.exit(2)
    except Exception as e:  # not SystemExit: a deliberate exit stays one
        sys.exit(fallback(e))
