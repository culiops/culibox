"""The candidates step: the week's findings, the answers the user gave, and everything the agent reads.

Order: fetch's period end -> apply the feedback snapshot (so a fresh "planned" quiets this week) -> the rules and
the provider's anomalies -> each candidate onto its findings row -> record every hit (quiet and over_cap ones are
hits too) -> split into quiet / candidates / over_cap -> write the output. The state is committed only after the
output is written: a step that fails leaves the findings as they were.

Exit 0 on success; exit 2 with the reason on stderr when fetch's period end is unreadable, the feedback file is
unreadable, or the candidates alone do not fit in the output.
"""
import datetime
import os
import sys

import oc_db
import oc_findings
import oc_io
import oc_rules

MAX_AGENT_CANDIDATES = 150
MAX_DETAIL_TARGETS = 5
MAX_OPEN_FINDINGS = 100
MAX_FEEDBACK = 200
MAX_ANOMALIES = 50
FEEDBACK_WEEKS = 12
ANOMALY_DAYS = 14
# The lists the size limit trims, first to last. Candidates, over_cap and quiet are never trimmed.
TRIM_ORDER = ("open_findings", "feedback", "provider_anomalies")

_CANDIDATE_KEYS = ("key", "id", "rule", "provider", "account", "service", "region", "currency", "observed", "baseline",
                   "delta", "pct", "weekly", "provider_signal", "week_of_finding", "anomaly_ids", "first_seen", "state",
                   "quiet_until", "last_answer", "answered_at", "impact")


class Fail(Exception):
    """A reason to exit 2."""


def empty_output():
    return {"count": 0, "period_end": None, "candidates": [], "over_cap": [], "quiet": [], "detail_targets": [],
            "rules_skipped": [], "open_findings": [], "feedback": [], "provider_anomalies": [], "history": {}}


def read_sources():
    """{provider: source block} from fetch's output; {} when fetch ran no source."""
    fetch = oc_io.read_input("fetch") or {}
    sources = fetch.get("sources") if isinstance(fetch, dict) else None
    return {p: s for p, s in (sources or {}).items() if isinstance(s, dict)}


def period_end_of(sources):
    """The earliest complete_through of the sources: the last day every one of them has complete."""
    ends = []
    for provider, block in sorted(sources.items()):
        try:
            ends.append(datetime.date.fromisoformat(block["complete_through"]))
        except (KeyError, TypeError, ValueError):
            raise Fail("fetch reported no readable complete_through for source %r" % provider)
    return min(ends)


def read_feedback():
    """The answers of in/_feedback/feedback.json; [] when the file is absent."""
    try:
        data = oc_io.read_input("_feedback", "feedback.json")
    except FileNotFoundError:
        return []
    except ValueError as e:
        raise Fail("the feedback file is unreadable: %s" % e)
    answers = data.get("answers") if isinstance(data, dict) else None
    return answers if isinstance(answers, list) else []


def _by_size(c):
    return (-abs(c["delta"]), c["key"])


def split(cands, period_end):
    """(candidates, over_cap, quiet): quiet ones aside, the rest by |delta| largest first, cut at the agent's cap."""
    quiet = [c for c in cands if oc_findings.is_quiet(c["quiet_until"], period_end)]
    rest = sorted((c for c in cands if not oc_findings.is_quiet(c["quiet_until"], period_end)), key=_by_size)
    return rest[:MAX_AGENT_CANDIDATES], rest[MAX_AGENT_CANDIDATES:], sorted(quiet, key=_by_size)


def candidate_view(c):
    return {k: c[k] for k in _CANDIDATE_KEYS if k in c}


def detail_targets(ordered, period_end):
    """The top 5 distinct series (provider, account, service, region) among the non-quiet candidates, ranked by
    the largest |delta| of any of their candidates. R1, R2 and R3 can all fire on one series, and its drill-down
    costs the same whichever rule found it, so a series is one target: `keys` lists all its candidate keys
    (largest |delta| first) and `key` is the first. A candidate that names no one service and region (R4, or a
    provider anomaly with no root cause) is skipped before the cut: there is nothing to drill into.
    `ordered` is sorted by |delta| largest first, so a series' first candidate is its largest."""
    series = {}
    for c in ordered:
        if c["rule"] == "R4" or "*" in (c["service"], c["region"]):
            continue
        ident = (c["provider"], c["account"], c["service"], c["region"])
        series.setdefault(ident, []).append(c)
    return [{"key": cs[0]["key"], "keys": [c["key"] for c in cs], "provider": cs[0]["provider"],
             "account": cs[0]["account"], "service": cs[0]["service"], "region": cs[0]["region"],
             "period_end": period_end.isoformat()}
            for cs in list(series.values())[:MAX_DETAIL_TARGETS]]


def open_findings(conn, firing):
    """Findings not closed and not firing this week, newest last_seen first: context for the agent."""
    out = []
    for r in conn.execute(
            "select key, id, rule, provider, account, service, region, currency, state, first_seen, last_seen,"
            " quiet_until, verdict, priority, cause, confidence, recommendation, last_answer, answered_at from findings"
            " where state != 'closed' order by last_seen desc, key"):
        if r[0] not in firing:
            out.append(dict(zip(("key", "id", "rule", "provider", "account", "service", "region", "currency", "state",
                                 "first_seen", "last_seen", "quiet_until", "verdict", "priority", "cause", "confidence",
                                 "recommendation", "last_answer", "answered_at"), r)))
        if len(out) == MAX_OPEN_FINDINGS:
            break
    return out


def recent_feedback(conn, answers, period_end):
    """The snapshot's answers from the 12 weeks before period_end (newest first), each naming its
    finding's key, rule, service and region when the id is known."""
    cutoff = datetime.datetime.combine(period_end - datetime.timedelta(weeks=FEEDBACK_WEEKS), datetime.time(),
                                       datetime.timezone.utc)
    dated = [(oc_findings.parse_at(a.get("at")), a) for a in answers if isinstance(a, dict)]
    dated = sorted(((at, a) for at, a in dated if at is not None and at >= cutoff), key=lambda p: p[0], reverse=True)
    out = []
    for _at, a in dated:
        item = {k: a.get(k) for k in ("finding_id", "group", "answer", "at", "run_id")}
        row = conn.execute("select key, rule, service, region from findings where id = ?",
                           (a.get("finding_id"),)).fetchone() if isinstance(a.get("finding_id"), str) else None
        if row is not None:
            item.update(zip(("key", "rule", "service", "region"), row))
        out.append(item)
        if len(out) == MAX_FEEDBACK:
            break
    return out


def _day(text):
    try:
        return datetime.date.fromisoformat(text[:10]) if isinstance(text, str) and text else None
    except ValueError:
        return None


def recent_anomalies(anomalies, period_end):
    """Of these anomalies, those whose window overlaps the 14 days ending at period_end, newest start first."""
    first = period_end - datetime.timedelta(days=ANOMALY_DAYS - 1)
    got = []
    for an in anomalies:
        start, end = _day(an.get("start")), _day(an.get("end"))
        if start is not None and start <= period_end and (end is None or end >= first):
            got.append(an)
    got.sort(key=lambda an: (an["start"], an["anomaly_id"]), reverse=True)
    return got[:MAX_ANOMALIES]


def fit(out):
    """Trim the context lists until the output fits; fail rather than drop a candidate."""
    limit = oc_io.MAX_OUTPUT_BYTES
    for name in TRIM_ORDER:
        if len(oc_io.encode(out)) <= limit:
            return out
        full = out[name]
        lo, hi = 0, len(full)  # the most items that still fit; size grows with the count
        while lo < hi:
            mid = (lo + hi + 1) // 2
            out[name] = full[:mid]
            if len(oc_io.encode(out)) <= limit:
                lo = mid
            else:
                hi = mid - 1
        out[name] = full[:lo]
    if len(oc_io.encode(out)) > limit:
        raise Fail("the candidates are too big for one step output (%d bytes; at most %d); none were dropped, so the "
                   "step stops" % (len(oc_io.encode(out)), limit))
    return out


def active_accounts(sources):
    """The (provider, account) pairs fetch read this run. The state may hold others (an account switched away
    from); they take no part: their old rows must not fire, claim anomalies, or sit in rules_skipped."""
    return {(p, b.get("account")) for p, b in sources.items()}


def build(conn, sources, period_end, answers):
    budget = oc_io.budget_param()
    active = active_accounts(sources)
    oc_findings.apply_feedback(conn, answers)
    cands, skipped = oc_rules.candidates(conn, period_end, budget)
    cands = [c for c in cands if (c["provider"], c["account"]) in active]
    skipped = [s for s in skipped if (s["provider"], s["account"]) in active]
    anomalies = [a for a in oc_rules.load_anomalies(conn) if (a["provider"], a["account"]) in active]
    cands = cands + oc_rules.match_anomalies(conn, cands, anomalies, period_end)
    oc_findings.map_candidates(conn, cands, period_end)
    oc_findings.record_hits(conn, cands, period_end)
    for c in cands:
        c["week_of_finding"] = oc_findings.week_of_finding(conn, c["key"], period_end)
    shown, over_cap, quiet = split(cands, period_end)
    out = {
        "count": len(shown) + len(over_cap), "period_end": period_end.isoformat(),
        "candidates": [candidate_view(c) for c in shown], "over_cap": [candidate_view(c) for c in over_cap],
        "quiet": [candidate_view(c) for c in quiet], "detail_targets": detail_targets(shown + over_cap, period_end),
        "rules_skipped": skipped, "open_findings": open_findings(conn, {c["key"] for c in cands}),
        "feedback": recent_feedback(conn, answers, period_end), "provider_anomalies": recent_anomalies(anomalies, period_end),
        "history": {"%s/%s" % (p, b.get("account")): oc_rules.history_days(conn, p, b.get("account"), period_end)
                    for p, b in sorted(sources.items())},
    }
    return fit(out)


def main():
    sources = read_sources()
    if "aws" not in sources:
        oc_io.write_output(empty_output())
        return 0
    period_end = period_end_of(sources)
    answers = read_feedback()
    conn = oc_db.connect(os.path.join("state", "state.db"))
    try:
        out = build(conn, sources, period_end, answers)
        oc_io.write_output(out)
        conn.commit()
    finally:
        conn.close()
    return 0


try:
    sys.exit(main())
except Fail as e:
    sys.stderr.write("candidates stopped: %s\n" % e)
    sys.exit(2)
