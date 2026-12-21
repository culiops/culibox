"""The rules that pick candidate findings from the cost rows (R1-R4), and the cross-check with the provider's anomalies.

Pure: the only input is the sqlite connection passed in. Money is never added across currencies: a Series carries
its currency, and a "*" for service or region sums the rows of that one currency only. Detection reads billed
usage rows only (charge_category 'Usage'), so a credit, a tax line or a refund can neither hide a rise nor make
one. The one exception is R4, which projects the month's whole bill (every charge category).

numbers() is the one formula for observed, baseline and delta: candidates() takes its figures from the same
function that verify.py calls, so a candidate and its verification can never disagree.
"""
import datetime
import hashlib
import json
import math
import statistics
from typing import NamedTuple

# Series = (provider, account, service, region, currency); service and region may be "*" (all of them).
Series = tuple

R1_MIN_DELTA = 10
R1_MIN_PCT = 0.25
R1_MIN_BASELINE = 1
R2_UP_WEEKS = 4
R2_OF_WEEKS = 6
R2_MIN_SLOPE = 0.05
R2_MIN_DELTA = 10
R3_QUIET_DAYS = 90
R3_MIN = 1

# History each rule needs, in days: R1 the last week and 8 weeks before it; R2 8 weeks; R3 the last week and 90 days.
NEED_DAYS = {"R1": 63, "R2": 56, "R3": 97}
WEEKS = 9  # the weekly sums a candidate carries: the last week and the 8 before it
EPS = 1e-9  # a threshold met "exactly" in decimal can miss by a float rounding error; this is the slack
_ONE_DAY = datetime.timedelta(days=1)


class Numbers(NamedTuple):
    observed: float
    baseline: float
    delta: float


# ---- readers ---------------------------------------------------------------

def _iso(d):
    return d.isoformat()


def week_index(period_end, d):
    """Which week a date is in: 0 = the 7 days ending period_end, 1 = the 7 before that, ..."""
    return (period_end - d).days // 7


def weekly_sums(conn, period_end, weeks):
    """Billed usage per (provider, account, service, region, currency), as `weeks` sums, oldest -> newest.

    Week k is the 7 days ending period_end - 7k. Only series with a usage row in the window appear."""
    first = period_end - datetime.timedelta(days=7 * weeks - 1)
    buckets = {}
    for p, a, s, r, c, d, billed in conn.execute(
            "select provider, account, service, region, currency, date, billed from cost_daily"
            " where charge_category = 'Usage' and date between ? and ?", (_iso(first), _iso(period_end))):
        k = week_index(period_end, datetime.date.fromisoformat(d))
        buckets.setdefault((p, a, s, r, c), [[] for _ in range(weeks)])[weeks - 1 - k].append(billed)
    return {series: [math.fsum(b) for b in per] for series, per in buckets.items()}


def _rows(conn, series, first, last, usage_only):
    """The billed amounts of a series between two dates; "*" for service or region means all of them."""
    provider, account, service, region, currency = series
    sql = "select date, billed from cost_daily where provider = ? and account = ? and currency = ? and date between ? and ?"
    args = [provider, account, currency, _iso(first), _iso(last)]
    if service != "*":
        sql += " and service = ?"
        args.append(service)
    if region != "*":
        sql += " and region = ?"
        args.append(region)
    if usage_only:
        sql += " and charge_category = 'Usage'"
    return conn.execute(sql, args).fetchall()


def _weekly_of(conn, series, period_end, weeks):
    """weekly_sums for one series (which may hold "*"); None when it has no usage row in the window."""
    first = period_end - datetime.timedelta(days=7 * weeks - 1)
    rows = _rows(conn, series, first, period_end, True)
    if not rows:
        return None
    per = [[] for _ in range(weeks)]
    for d, billed in rows:
        per[weeks - 1 - week_index(period_end, datetime.date.fromisoformat(d))].append(billed)
    return [math.fsum(b) for b in per]


def _quiet_sum(conn, series, period_end):
    """The R3 baseline: billed usage over the 90 days before the last week."""
    last = period_end - datetime.timedelta(days=7)
    first = last - datetime.timedelta(days=R3_QUIET_DAYS - 1)
    return math.fsum(b for _, b in _rows(conn, series, first, last, True))


def _quiet_sums(conn, period_end):
    """_quiet_sum for every series at once."""
    last = period_end - datetime.timedelta(days=7)
    first = last - datetime.timedelta(days=R3_QUIET_DAYS - 1)
    got = {}
    for p, a, s, r, c, billed in conn.execute(
            "select provider, account, service, region, currency, billed from cost_daily"
            " where charge_category = 'Usage' and date between ? and ?", (_iso(first), _iso(last))):
        got.setdefault((p, a, s, r, c), []).append(billed)
    return {k: math.fsum(v) for k, v in got.items()}


def month_to_date(conn, series, period_end):
    """Billed, every charge category, from the 1st of the period end's month through the period end."""
    return math.fsum(b for _, b in _rows(conn, series, period_end.replace(day=1), period_end, False))


def forecast_mean(conn, provider, account, currency, period_end):
    """The newest forecast mean for the month of the period end, in this currency; None when there is none."""
    row = conn.execute(
        "select mean from forecasts where provider = ? and account = ? and month = ? and currency = ?"
        " order by as_of desc limit 1", (provider, account, period_end.strftime("%Y-%m"), currency)).fetchone()
    return None if row is None else row[0]


def month_fetched(conn, provider, account, period_end):
    """(have, need): of the `need` days from the 1st of period_end's month through period_end, how many are fetched
    for BOTH queries (usage and other charges, each a complete walk). R4 and the report's budget lines read every
    charge category of the month, so a day missing either query makes the month's total wrong in either direction:
    a missing credit inflates it, a missing usage day deflates it."""
    first = period_end.replace(day=1)
    per_day = {}
    for d, q in conn.execute(
            "select date, query from fetched_days where provider = ? and account = ? and date between ? and ?",
            (provider, account, _iso(first), _iso(period_end))):
        per_day.setdefault(d, set()).add(q)
    have = sum(1 for qs in per_day.values() if {"usage", "other"} <= qs)
    return have, (period_end - first).days + 1


def month_complete(conn, provider, account, period_end):
    have, need = month_fetched(conn, provider, account, period_end)
    return have == need


def history_days(conn, provider, account, period_end):
    """Days of usage fetched without a gap, counting back from period_end (a missing day ends the run)."""
    have = {d for (d,) in conn.execute(
        "select date from fetched_days where provider = ? and account = ? and query = 'usage' and date <= ?",
        (provider, account, _iso(period_end)))}
    n, d = 0, period_end
    while _iso(d) in have:
        n += 1
        d -= _ONE_DAY
    return n


# ---- the formula -----------------------------------------------------------

def _formula(rule, weekly, quiet, projected, budget):
    """Observed, baseline and delta from already-read figures. weekly is 9 sums oldest -> newest."""
    if rule in ("R1", "provider", "agent"):
        observed, baseline = weekly[-1], statistics.median(weekly[:-1])
    elif rule == "R2":
        observed, baseline = weekly[-1], weekly[-WEEKS + 1]  # the week 7 weeks before the last
    elif rule == "R3":
        observed, baseline = weekly[-1], quiet
    elif rule == "R4":
        if budget is None or projected is None:
            return None
        observed, baseline = projected, budget
    else:
        raise ValueError("unknown rule %r" % (rule,))
    return Numbers(observed, baseline, observed - baseline)


def numbers(conn, rule, series, period_end, budget):
    """The figures of a rule for a series, or None when the series has no rows the rule reads."""
    if rule == "R4":
        provider, account, _, _, currency = series
        rows = _rows(conn, series, period_end.replace(day=1), period_end, False)
        forecast = forecast_mean(conn, provider, account, currency, period_end)
        if not rows and forecast is None:
            return None
        # No forecast row: the projection is the month to date alone.
        return _formula(rule, None, None, math.fsum(b for _, b in rows) + (forecast or 0.0), budget)
    weekly = _weekly_of(conn, series, period_end, WEEKS)
    if weekly is None:
        return None
    return _formula(rule, weekly, _quiet_sum(conn, series, period_end) if rule == "R3" else None, None, budget)


# ---- keys and ids ----------------------------------------------------------

def make_key(rule, provider, account, service, region, currency=None):
    """The finding's key. R4 alone ends with its currency (6 parts): its series is account-wide, so one account
    billed in two currencies has one R4 finding per currency, and the key never depends on what else fires.
    The other rules read a (service, region) series, which holds one currency per day, so their keys have 5 parts."""
    parts = (rule, provider, account, service, region) + ((currency,) if rule == "R4" else ())
    return "|".join(str(p).replace("|", "/") for p in parts)


def make_id(key, first_seen):
    """A reopened finding has a new first_seen and so a new id: an old answer never lands on it."""
    return key.split("|", 1)[0].lower() + "-" + hashlib.sha256((key + "|" + first_seen).encode()).hexdigest()[:16]


def _candidate(rule, series, n, weekly, period_end, signal="rule_only"):
    provider, account, service, region, currency = series
    key = make_key(rule, provider, account, service, region, currency)
    first_seen = _iso(period_end)  # Task 8 recomputes the id with the finding's real first_seen when it already exists
    return {
        "key": key, "id": make_id(key, first_seen), "rule": rule, "provider": provider, "account": account,
        "service": service, "region": region, "currency": currency, "first_seen": first_seen,
        "observed": n.observed, "baseline": n.baseline, "delta": n.delta,
        "pct": n.delta / n.baseline if n.baseline > 0 else None,
        "weekly": weekly, "provider_signal": signal, "anomaly_ids": [],
    }


# ---- the rules -------------------------------------------------------------

def _r1(n):
    return (n.baseline >= R1_MIN_BASELINE - EPS and n.delta >= R1_MIN_DELTA - EPS
            and n.delta / n.baseline >= R1_MIN_PCT - EPS)


def _r2(weekly, n):
    last8 = weekly[-8:]
    steps = [b - a for a, b in zip(last8, last8[1:])][-R2_OF_WEEKS:]
    if sum(1 for s in steps if s > 0) < R2_UP_WEEKS:
        return False
    mean = math.fsum(last8) / 8
    if mean <= 0:
        return False
    xbar = 3.5
    slope = math.fsum((i - xbar) * (y - mean) for i, y in enumerate(last8)) / math.fsum((i - xbar) ** 2 for i in range(8))
    return slope / mean >= R2_MIN_SLOPE - EPS and n.delta >= R2_MIN_DELTA - EPS


def _r3(n):
    return abs(n.baseline) <= EPS and n.observed >= R3_MIN - EPS


def _accounts(conn):
    got = set(conn.execute("select distinct provider, account from fetched_days where query = 'usage'"))
    got |= set(conn.execute("select distinct provider, account from cost_daily where charge_category = 'Usage'"))
    return sorted(got)


def candidates(conn, period_end, budget):
    """(candidates, rules_skipped). Rules R1-R3 run on each (service, region) series of each currency;
    R4 runs per (provider, account, currency) on the account's whole bill. A rule without enough history
    for an account is listed in rules_skipped and produces nothing for it."""
    out, skipped, runnable = [], [], set()
    for provider, account in _accounts(conn):
        have = history_days(conn, provider, account, period_end)
        for rule in ("R1", "R2", "R3"):
            if have >= NEED_DAYS[rule]:
                runnable.add((rule, provider, account))
            else:
                skipped.append({"rule": rule, "provider": provider, "account": account,
                                "have_days": have, "need_days": NEED_DAYS[rule]})
    quiet = _quiet_sums(conn, period_end)
    for series, weekly in sorted(weekly_sums(conn, period_end, WEEKS).items()):
        provider, account = series[:2]
        # R3 deviation from the spec, which also names "usage type": the fetch reads no usage-type rows except for
        # detail candidates, so R3 is per (service, region); a usage-type R3 would need one more query per run.
        for rule in ("R1", "R2", "R3"):
            if (rule, provider, account) not in runnable:
                continue
            n = _formula(rule, weekly, quiet.get(series, 0.0) if rule == "R3" else None, None, None)
            if (rule == "R1" and _r1(n)) or (rule == "R2" and _r2(weekly, n)) or (rule == "R3" and _r3(n)):
                out.append(_candidate(rule, series, n, weekly, period_end))
    if budget is not None:
        out.extend(_r4(conn, period_end, budget, skipped))
    out = _one_per_key(out, skipped)
    out.sort(key=lambda c: (c["key"], c["currency"]))
    return out, skipped


def _one_per_key(cands, skipped):
    """Keep one candidate per key. Two can share one only when escaping a "|" makes two names equal ("A|B" and
    "A/B"); the one with the larger |delta| stays, and the other is listed in rules_skipped as
    {rule: "key_collision", provider, account, key, dropped_rule, have_days: None, need_days: None}."""
    kept = {}
    for c in sorted(cands, key=lambda c: (-abs(c["delta"]), c["key"], c["currency"], c["service"])):
        if c["key"] not in kept:
            kept[c["key"]] = c
        else:
            skipped.append({"rule": "key_collision", "provider": c["provider"], "account": c["account"], "key": c["key"],
                            "dropped_rule": c["rule"], "have_days": None, "need_days": None})
    return list(kept.values())


def _r4(conn, period_end, budget, skipped):
    """R4 per (provider, account, currency), only for an account whose month is fully fetched (month_fetched);
    another account gets a rules_skipped entry {rule R4, have_days, need_days, reason "month_not_fetched"}."""
    # One budget number has no currency, so it is compared in each currency the account is billed in, never added across.
    found = set(conn.execute(
        "select distinct provider, account, currency from cost_daily where date between ? and ?",
        (_iso(period_end.replace(day=1)), _iso(period_end))))
    found |= set(conn.execute("select distinct provider, account, currency from forecasts where month = ?",
                              (period_end.strftime("%Y-%m"),)))
    out, incomplete = [], {}
    for provider, account, currency in sorted(found):
        if (provider, account) not in incomplete:
            have, need = month_fetched(conn, provider, account, period_end)
            incomplete[(provider, account)] = (have, need) if have < need else None
            if have < need:
                skipped.append({"rule": "R4", "provider": provider, "account": account, "have_days": have,
                                "need_days": need, "reason": "month_not_fetched"})
        if incomplete[(provider, account)] is not None:
            continue
        series = (provider, account, "*", "*", currency)
        n = numbers(conn, "R4", series, period_end, budget)
        if n is not None and n.delta > EPS:
            weekly = _weekly_of(conn, series, period_end, WEEKS) or [0.0] * WEEKS
            out.append(_candidate("R4", series, n, weekly, period_end))
    return out


# ---- the provider's anomalies ---------------------------------------------

def load_anomalies(conn):
    """The stored anomalies as dicts, root causes parsed."""
    out = []
    for p, a, aid, start, end, impact, rc in conn.execute(
            "select provider, account, anomaly_id, start, end, impact, root_causes_json from provider_anomalies"
            " order by anomaly_id"):
        try:
            causes = json.loads(rc) if rc else []
        except ValueError:
            causes = []
        out.append({"provider": p, "account": a, "anomaly_id": aid, "start": start, "end": end, "impact": impact,
                    "root_causes": causes if isinstance(causes, list) else []})
    return out


def _day(text):
    """The date of an ISO date or timestamp; None when there is none."""
    try:
        return datetime.date.fromisoformat(text[:10]) if isinstance(text, str) and text else None
    except ValueError:
        return None


def _overlaps_week(anomaly, period_end):
    start, end = _day(anomaly.get("start")), _day(anomaly.get("end"))
    if start is None:
        return False  # without a start there is nothing to place in the week
    # An open end means it is still running.
    return start <= period_end and (end is None or end >= period_end - datetime.timedelta(days=6))


def _causes(anomaly):
    got = anomaly.get("root_causes")
    if got is None and anomaly.get("root_causes_json"):
        try:
            got = json.loads(anomaly["root_causes_json"])
        except ValueError:
            got = None
    return [c for c in (got or []) if isinstance(c, dict)]


def _cause_matches(cause, cand):
    service, region = cause.get("Service"), cause.get("Region")
    if service != cand["service"]:
        return False
    # A root cause without a region speaks for every region.
    return not region or region == cand["region"]


def usage_currency(conn, provider, account, service, region, period_end):
    """The currency to read a series in when it names none (an anomaly, an agent key): the one with the most
    billed usage in the last 9 weeks, "*" summing over all; None when the account has no such row."""
    first = period_end - datetime.timedelta(days=7 * WEEKS - 1)
    best = None
    for c in sorted({c for (c,) in conn.execute(
            "select distinct currency from cost_daily where provider = ? and account = ?", (provider, account))}):
        rows = _rows(conn, (provider, account, service, region, c), first, period_end, True)
        total = math.fsum(b for _, b in rows)
        if rows and (best is None or total > best[0]):
            best = (total, c)
    return None if best is None else best[1]


_anomaly_currency = usage_currency  # the anomaly code below still calls it by this name


def match_anomalies(conn, cands, anomalies, period_end):
    """Set provider_signal on each candidate ('agrees' or 'rule_only'); return the provider_only candidates.

    An anomaly agrees with a candidate when it overlaps the week, belongs to the same provider and account, and
    one root cause names the same service and (the same region or none). Anomalies no candidate matched become
    candidates of rule 'provider' with the service and region of their FIRST root cause only (or "*"); several
    anomalies on one service and region make one candidate carrying all their ids and the first one's impact.
    R4 never takes part: a budget overrun is account-wide and names no service, so it stays rule_only and
    claims no anomaly. Every candidate gets anomaly_ids ([] when none)."""
    matched = set()
    for cand in cands:
        if cand["rule"] == "R4":
            cand["provider_signal"], cand["anomaly_ids"] = "rule_only", []
            continue
        ids = []
        for an in anomalies:
            if (an.get("provider"), an.get("account")) != (cand["provider"], cand["account"]) or not _overlaps_week(an, period_end):
                continue
            if any(_cause_matches(c, cand) for c in _causes(an)):
                ids.append(an["anomaly_id"])
        if ids:
            cand["provider_signal"] = "agrees"
            cand["anomaly_ids"] = ids
            matched.update(ids)
        else:
            cand["provider_signal"], cand["anomaly_ids"] = "rule_only", []
    extra, by_key = [], {}
    for an in anomalies:
        if an["anomaly_id"] in matched or not _overlaps_week(an, period_end):
            continue
        causes = _causes(an)
        first = causes[0] if causes else {}
        service = first.get("Service") if isinstance(first.get("Service"), str) and first.get("Service") else "*"
        region = first.get("Region") if isinstance(first.get("Region"), str) and first.get("Region") else "*"
        cand = _provider_only(conn, an, service, region, period_end)
        if cand is None:
            continue
        if cand["key"] in by_key:  # two anomalies on one service and region make one candidate
            by_key[cand["key"]]["anomaly_ids"].extend(cand["anomaly_ids"])
        else:
            by_key[cand["key"]] = cand
            extra.append(cand)
    return extra


def _provider_only(conn, an, service, region, period_end):
    provider, account = an["provider"], an["account"]
    currency = _anomaly_currency(conn, provider, account, service, region, period_end)
    if currency is None:
        return None  # the series has no usage rows in any currency, so there is nothing to put a number on
    series = (provider, account, service, region, currency)
    n = numbers(conn, "provider", series, period_end, None)
    cand = _candidate("provider", series, n, _weekly_of(conn, series, period_end, WEEKS), period_end, "provider_only")
    cand["anomaly_ids"] = [an["anomaly_id"]]
    cand["impact"] = an.get("impact")  # as stored: the provider's own figure, in its own unit
    return cand
