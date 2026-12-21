"""The AWS adapter: fetch complete days of cost into the app's FOCUS-shaped state.

Cost Explorer costs $0.01 a request and every page is a request, so the order of
work, the cap and what counts as "fetched" are the point of this file:

  1. the newest gap of missing days (the last five days always count as missing:
     AWS restates them), usage query then other-charges query;
  2. provider anomalies of the last 14 days;
  3. the forecast, only when a monthly budget is set;
  4. older missing days, newest first, in chunks of at most 31 days.

A chunk is stored all or nothing: its days are marked fetched, and its rows
written, only when every page of its query arrived. A chunk the cap or the page
limit cuts short leaves nothing behind, and the next run asks for it again.
"""
import datetime
import json
import math
import re
import subprocess

import oc_paid


# Cost Explorer lives in us-east-1 only; the CLI call passes it explicitly.
CE_REGION = "us-east-1"

# The CloudTrail regions the app may call, so its egress list can be static.
# Source: the "aws" partition of botocore/data/endpoints.json in AWS CLI 2.40.3
# (/usr/local/aws-cli/v2/2.40.3/dist/awscli/botocore/data/endpoints.json),
# measured 2026-12-21. Not read at runtime: the manifest egress must match this
# tuple (test_manifest) and the installed CLI (test_paid), so an image bump that
# adds a region fails a test instead of being silently refused at the proxy.
TRAIL_REGIONS = (
    "af-south-1",
    "ap-east-1",
    "ap-east-2",
    "ap-northeast-1",
    "ap-northeast-2",
    "ap-northeast-3",
    "ap-south-1",
    "ap-south-2",
    "ap-southeast-1",
    "ap-southeast-2",
    "ap-southeast-3",
    "ap-southeast-4",
    "ap-southeast-5",
    "ap-southeast-6",
    "ap-southeast-7",
    "ca-central-1",
    "ca-west-1",
    "eu-central-1",
    "eu-central-2",
    "eu-north-1",
    "eu-south-1",
    "eu-south-2",
    "eu-west-1",
    "eu-west-2",
    "eu-west-3",
    "il-central-1",
    "me-central-1",
    "me-south-1",
    "mx-central-1",
    "sa-east-1",
    "us-east-1",
    "us-east-2",
    "us-west-1",
    "us-west-2",
)

MAX_CE_PAGES = 10
MAX_TRAIL_PAGES = 3

PROVIDER = "aws"
USD_PER_REQUEST = 0.01
HISTORY_DAYS = 395  # Cost Explorer keeps 13 months; the wanted window starts this far before complete_through
RESTATE_DAYS = 5  # the newest days are re-fetched every run: AWS restates them
RECENT_DAYS = 35  # the newest gap is looked for inside this many days
CHUNK_DAYS = 31  # the longest older chunk
ANOMALY_DAYS = 14
QUERIES = ("usage", "other")  # the order work is done in, and the fetched_days.query values
MAX_ERRORS = 10
_USAGE_TYPES = ["Usage", "DiscountedUsage", "SavingsPlanCoveredUsage"]
_OTHER_CATEGORY = {
    "Tax": "Tax",
    "Credit": "Credit",
    "Refund": "Adjustment",
    "Fee": "Purchase",
    "RIFee": "Purchase",
    "SavingsPlanUpfrontFee": "Purchase",
    "SavingsPlanRecurringFee": "Purchase",
    "SavingsPlanNegation": "Adjustment",
}  # a record type not listed is an Adjustment
_ONE_DAY = datetime.timedelta(days=1)


def fetch_cap(cap):
    """What fetch may spend of the run's cap: the rest is kept for detail (min(5, cap // 4))."""
    return cap - min(5, cap // 4)


# ---- window planning (pure) -------------------------------------------------

def _span(first, last):
    return {first + datetime.timedelta(days=i) for i in range((last - first).days + 1)}


def missing_days(fetched, complete_through):
    """For each query, the wanted days not yet fetched, plus the restatement window.

    fetched maps a query to the set of days already marked fetched."""
    first = complete_through - datetime.timedelta(days=HISTORY_DAYS)
    restate = complete_through - datetime.timedelta(days=RESTATE_DAYS - 1)
    return {q: {d for d in _span(first, complete_through) if d >= restate or d not in fetched.get(q, ())} for q in QUERIES}


def _runs(days):
    """Sorted days as (first, last) runs of consecutive days."""
    runs = []
    for d in sorted(days):
        if runs and d - runs[-1][1] == _ONE_DAY:
            runs[-1][1] = d
        else:
            runs.append([d, d])
    return [(a, b) for a, b in runs]


def plan(missing, complete_through):
    """Split the missing days into (recent, older): lists of (query, first_day, last_day).

    recent is the newest gap (the run that ends at complete_through, at most 35
    days back), usage then other. older is everything else, newest chunk first,
    at most 31 days a chunk, usage before other on the same end day."""
    floor = complete_through - datetime.timedelta(days=RECENT_DAYS - 1)
    recent, older = [], []
    for q in QUERIES:
        days = set(missing.get(q, ()))
        start = complete_through
        while start - _ONE_DAY in days and start - _ONE_DAY >= floor:
            start -= _ONE_DAY
        if complete_through in days:
            recent.append((q, start, complete_through))
            days -= _span(start, complete_through)
        for a, b in _runs(days):
            end = b
            while end >= a:
                first = max(a, end - datetime.timedelta(days=CHUNK_DAYS - 1))
                older.append((q, first, end))
                end = first - _ONE_DAY
    older.sort(key=lambda c: (-c[2].toordinal(), QUERIES.index(c[0])))
    return recent, older


# ---- Cost Explorer calls ----------------------------------------------------

def _cost_args(query, first, last):
    """The argv (before the CLI's own --output/--no-paginate) of one cost query; End is exclusive."""
    usage_filter = {"Dimensions": {"Key": "RECORD_TYPE", "Values": _USAGE_TYPES}}
    if query == "usage":
        group_by, flt = ["Type=DIMENSION,Key=SERVICE", "Type=DIMENSION,Key=REGION"], usage_filter
    else:
        group_by, flt = ["Type=DIMENSION,Key=RECORD_TYPE", "Type=DIMENSION,Key=SERVICE"], {"Not": usage_filter}
    return ["ce", "get-cost-and-usage", "--region", CE_REGION,
            "--time-period", "Start=%s,End=%s" % (first.isoformat(), (last + _ONE_DAY).isoformat()),
            "--granularity", "DAILY", "--metrics", "UnblendedCost", "AmortizedCost",
            "--group-by"] + group_by + ["--filter", json.dumps(flt, sort_keys=True, separators=(",", ":"))]


def _bad(what):
    return oc_paid.AwsError("Cost Explorer answered something this app cannot read (%s)" % what, 0)


def _amount(group, name):
    try:
        metric = group["Metrics"][name]
        value, unit = float(metric["Amount"]), metric["Unit"]
    except (KeyError, TypeError, ValueError):
        raise _bad("a group without a readable %s" % name) from None
    if not math.isfinite(value) or not isinstance(unit, str) or not unit:
        raise _bad("a group with an unreadable %s" % name)
    return value, unit


def _parse_chunk(pages, query, first, last):
    """(rows, listed_days) of one finished query. A day the answer lists with no groups is listed
    with no rows; a day it does not list is not in listed_days. Days outside the chunk are ignored."""
    rows, listed = [], set()
    for page in pages:
        results = page.get("ResultsByTime")
        if not isinstance(results, list):
            raise _bad("no ResultsByTime")
        for res in results:
            try:
                day = datetime.date.fromisoformat(res["TimePeriod"]["Start"])
                groups = res.get("Groups") or []
                if not isinstance(groups, list):
                    raise TypeError
            except (KeyError, TypeError, ValueError):
                raise _bad("a day that is not a date") from None
            if not first <= day <= last:
                continue
            listed.add(day)
            for g in groups:
                keys = g.get("Keys") if isinstance(g, dict) else None
                if not isinstance(keys, list) or len(keys) != 2 or not all(isinstance(k, str) for k in keys):
                    raise _bad("a group without two keys")
                billed, cur = _amount(g, "UnblendedCost")
                effective, _ = _amount(g, "AmortizedCost")
                if query == "usage":
                    service, region, cat, rtype = keys[0], keys[1], "Usage", ""
                else:
                    rtype, service, region = keys[0], keys[1], ""
                    cat = _OTHER_CATEGORY.get(rtype, "Adjustment")
                    if not rtype:
                        raise _bad("an empty record type")
                rows.append((day.isoformat(), service, region, cat, rtype, billed, effective, cur))
    return rows, listed


def _store_chunk(conn, account, query, rows, days, now):
    """One transaction: replace the listed days' rows of this query's kind, mark the days fetched."""
    kind = "record_type = ''" if query == "usage" else "record_type != ''"
    with conn:
        conn.executemany("delete from cost_daily where provider = ? and account = ? and date = ? and " + kind,
                         [(PROVIDER, account, d.isoformat()) for d in days])
        conn.executemany(
            "insert into cost_daily(date, provider, account, service, region, charge_category, record_type,"
            " billed, effective, currency, fetched_at) values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)"
            " on conflict(date, provider, account, service, region, charge_category, record_type) do update set"
            " billed = excluded.billed, effective = excluded.effective, currency = excluded.currency,"
            " fetched_at = excluded.fetched_at",
            [(r[0], PROVIDER, account, r[1], r[2], r[3], r[4], r[5], r[6], r[7], now) for r in rows])
        conn.executemany(
            "insert into fetched_days(provider, account, date, query, fetched_at) values (?, ?, ?, ?, ?)"
            " on conflict(provider, account, date, query) do update set fetched_at = excluded.fetched_at",
            [(PROVIDER, account, d.isoformat(), query, now) for d in days])


def _fetch_chunk(conn, counter, runner, account, query, first, last, now):
    """Fetch one chunk and store it whole; return the days marked fetched.

    BudgetStop and AwsError propagate with nothing stored. A walk cut off by the
    page limit is an AwsError too: its rows are not a complete day."""
    pgs, complete = oc_paid.pages(_cost_args(query, first, last), counter, "--next-page-token", "NextPageToken",
                                  MAX_CE_PAGES, runner)
    if not complete:
        raise oc_paid.AwsError("the %s answer for %s..%s needs more than %d pages" % (query, first, last, MAX_CE_PAGES), 0)
    rows, listed = _parse_chunk(pgs, query, first, last)
    _store_chunk(conn, account, query, rows, listed, now)
    return listed


# ---- the other sources of the block ----------------------------------------

def error_line(e):
    """One short plain line about a failed call: the message and the first line of the CLI's stderr."""
    text = str(e)
    tail = (getattr(e, "stderr_tail", "") or "").strip().splitlines()
    if tail:
        text += ": " + tail[0]
    return re.sub(r"[\x00-\x1f\x7f]+", " ", " ".join(text.split()))[:200]


def _account(runner):
    body = oc_paid.run_aws(["sts", "get-caller-identity", "--region", CE_REGION], None, runner=runner)
    acct = body.get("Account")
    if not isinstance(acct, str) or not re.fullmatch(r"[0-9]{12}", acct):
        raise oc_paid.AwsError("sts answered an account id that is not 12 digits", 0)
    return acct


def _anomalies(conn, counter, runner, account, today, now):
    """Fetch and keep the provider's anomalies of the last 14 days; return the block's status."""
    args = ["ce", "get-anomalies", "--region", CE_REGION, "--date-interval",
            "StartDate=%s,EndDate=%s" % ((today - datetime.timedelta(days=ANOMALY_DAYS)).isoformat(), today.isoformat())]
    try:
        pgs, complete = oc_paid.pages(args, counter, "--next-page-token", "NextPageToken", MAX_CE_PAGES, runner)
        rows = []
        for page in pgs:
            for a in page.get("Anomalies") or []:
                if not isinstance(a, dict) or not isinstance(a.get("AnomalyId"), str):
                    raise _bad("an anomaly without an id")
                impact = a.get("Impact") if isinstance(a.get("Impact"), dict) else {}
                value = impact.get("TotalImpact", impact.get("MaxImpact"))
                value = float(value) if isinstance(value, (int, float)) and not isinstance(value, bool) and math.isfinite(value) else None
                rows.append((PROVIDER, account, a["AnomalyId"], a.get("AnomalyStartDate"), a.get("AnomalyEndDate"), value,
                             json.dumps(a.get("RootCauses") or [], separators=(",", ":")), now))
    except (oc_paid.AwsError, oc_paid.BudgetStop) as e:
        return "error: " + error_line(e)
    with conn:
        conn.executemany(
            "insert into provider_anomalies(provider, account, anomaly_id, start, end, impact, root_causes_json, seen_at)"
            " values (?, ?, ?, ?, ?, ?, ?, ?) on conflict(provider, anomaly_id) do update set account = excluded.account,"
            " start = excluded.start, end = excluded.end, impact = excluded.impact,"
            " root_causes_json = excluded.root_causes_json, seen_at = excluded.seen_at", rows)
    return "ok" if complete else "error: more than %d pages; the rest was not read" % MAX_CE_PAGES


def _forecast(conn, counter, runner, account, today):
    """The rest-of-month unblended forecast, kept as the month's latest (as_of today); return the status."""
    nxt = (today.replace(day=1) + datetime.timedelta(days=32)).replace(day=1)
    args = ["ce", "get-cost-forecast", "--region", CE_REGION, "--time-period", "Start=%s,End=%s" % (today.isoformat(), nxt.isoformat()),
            "--metric", "UNBLENDED_COST", "--granularity", "MONTHLY"]
    try:
        body = oc_paid.run_aws(args, counter, runner=runner)
        total = body.get("Total")
        mean, unit = float(total["Amount"]), total["Unit"]
        if not math.isfinite(mean) or not isinstance(unit, str) or not unit:
            raise _bad("an unreadable forecast")
    except (oc_paid.AwsError, oc_paid.BudgetStop) as e:
        return "error: " + error_line(e)
    except (KeyError, TypeError, ValueError):
        return "error: " + error_line(_bad("an unreadable forecast"))
    with conn:
        conn.execute(
            "insert into forecasts(provider, account, month, as_of, mean, currency) values (?, ?, ?, ?, ?, ?)"
            " on conflict(provider, account, month, as_of) do update set mean = excluded.mean, currency = excluded.currency",
            (PROVIDER, account, today.strftime("%Y-%m"), today.isoformat(), mean, unit))
    return "ok"


def _fetched(conn, account):
    out = {q: set() for q in QUERIES}
    for d, q in conn.execute("select date, query from fetched_days where provider = ? and account = ?", (PROVIDER, account)):
        if q in out:
            out[q].add(datetime.date.fromisoformat(d))
    return out


def _ledger(conn, today, requests):
    if requests <= 0:
        return
    with conn:
        conn.execute(
            "insert into api_ledger(month, provider, api, requests, usd) values (?, ?, 'ce', ?, ?)"
            " on conflict(month, provider, api) do update set requests = api_ledger.requests + excluded.requests,"
            " usd = (api_ledger.requests + excluded.requests) * ?",
            (today.strftime("%Y-%m"), PROVIDER, requests, requests * USD_PER_REQUEST, USD_PER_REQUEST))


# ---- the entry point --------------------------------------------------------

def fetch(conn, counter, today, budget, runner=subprocess.run):
    """Fetch what is missing inside the counter's cap and return the source block.

    A BudgetStop or AwsError while fetching the newest gap (or reading the
    account) propagates: the step fails. In the older backfill a BudgetStop is
    normal and an AwsError is noted in the block; either ends the backfill for
    this run. The requests made are added to api_ledger however this ends."""
    complete_through = today - datetime.timedelta(days=2)
    first = complete_through - datetime.timedelta(days=HISTORY_DAYS)
    used_before = counter.used
    now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    try:
        account = _account(runner)
        recent, older = plan(missing_days(_fetched(conn, account), complete_through), complete_through)
        done, errors = set(), []
        for q, a, b in recent:
            done |= {(q, d) for d in _fetch_chunk(conn, counter, runner, account, q, a, b, now)}
        anomalies = _anomalies(conn, counter, runner, account, today, now)
        forecast = "skipped" if budget is None else _forecast(conn, counter, runner, account, today)
        for q, a, b in older:
            try:
                done |= {(q, d) for d in _fetch_chunk(conn, counter, runner, account, q, a, b, now)}
            except oc_paid.BudgetStop:
                break
            except oc_paid.AwsError as e:
                errors.append(("%s %s..%s: " % (q, a, b) + error_line(e))[:200])
                break
        fetched = _fetched(conn, account)
        left = sum(1 for d in _span(first, complete_through) if any(d not in fetched[q] for q in QUERIES))
        currencies = [r[0] for r in conn.execute(
            "select distinct currency from cost_daily where provider = ? and account = ? order by currency", (PROVIDER, account))]
        return {"account": account, "complete_through": complete_through.isoformat(), "days_fetched": len({d for _q, d in done}),
                "backfill_left_days": left, "currencies": currencies, "anomalies": anomalies, "forecast": forecast,
                "errors": errors[:MAX_ERRORS]}
    finally:
        _ledger(conn, today, counter.used - used_before)
