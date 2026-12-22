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

Catching up (R28): after a long pause the newest gap can need more requests than
one run may spend. Every complete chunk is kept, newest first; when the cap or
the step's time stops the newest gap after at least one chunk was stored, the run
still succeeds and names what is missing in the block's recent_gap. The missing
days are an older hole to the next run, which fills it newest first. Only a run
that stores no chunk of the newest gap at all fails.

A query that needs more than MAX_CE_PAGES pages for its chunk is asked for in
smaller pieces: the size is halved and kept in the state's meta table (see
"chunk sizes" below), so a large account still gets through, a run at a time.
"""
import datetime
import json
import math
import re
import subprocess
import time

import oc_io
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
TIME_LIMIT_SECONDS = 12 * 60  # no new Cost Explorer walk starts after this much step time (the step's limit is 15 minutes)
USAGE_RECORD_TYPES = ["Usage", "DiscountedUsage", "SavingsPlanCoveredUsage"]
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
    """What fetch may spend of the run's cap: the rest is kept for detail, min(5, cap // 4) and at least 1.

    At least 1, because the engine does not start a step it hands a cap of 0 (it ends as budget_hit), and a failed
    detail step takes analyze, verify and the report with it."""
    if cap <= 0:
        return 0
    return cap - min(cap, max(1, min(5, cap // 4)))


# ---- window planning (pure) -------------------------------------------------

def _span(first, last):
    return {first + datetime.timedelta(days=i) for i in range((last - first).days + 1)}


def missing_days(fetched, complete_through, floor=None):
    """For each query, the wanted days not yet fetched, plus the restatement window.

    fetched maps a query to the set of days already marked fetched. floor, when
    set, is the oldest day Cost Explorer is known to still answer for."""
    first = _first_day(complete_through, floor)
    restate = complete_through - datetime.timedelta(days=RESTATE_DAYS - 1)
    return {q: {d for d in _span(first, complete_through) if d >= restate or d not in fetched.get(q, ())} for q in QUERIES}


def _first_day(complete_through, floor):
    first = complete_through - datetime.timedelta(days=HISTORY_DAYS)
    return max(first, floor) if floor else first


def _runs(days):
    """Sorted days as (first, last) runs of consecutive days."""
    runs = []
    for d in sorted(days):
        if runs and d - runs[-1][1] == _ONE_DAY:
            runs[-1][1] = d
        else:
            runs.append([d, d])
    return [(a, b) for a, b in runs]


def _split(first, last, size):
    """first..last in pieces of at most size days, newest piece first."""
    out, end = [], last
    while end >= first:
        start = max(first, end - datetime.timedelta(days=size - 1))
        out.append((start, end))
        end = start - _ONE_DAY
    return out


def _by_newest(chunks):
    return sorted(chunks, key=lambda c: (-c[2].toordinal(), QUERIES.index(c[0])))


def plan(missing, complete_through, recent_sizes=None, older_sizes=None):
    """Split the missing days into (recent, older): lists of (query, first_day, last_day).

    recent is the newest gap (the run that ends at complete_through, at most 35
    days back), older is everything else. Both are cut into pieces of the query's
    size (recent_sizes / older_sizes map a query to days; the defaults are 35 and
    31), newest piece first, usage before other on the same end day."""
    recent_sizes, older_sizes = recent_sizes or {}, older_sizes or {}
    floor = complete_through - datetime.timedelta(days=RECENT_DAYS - 1)
    recent, older = [], []
    for q in QUERIES:
        days = set(missing.get(q, ()))
        start = complete_through
        while start - _ONE_DAY in days and start - _ONE_DAY >= floor:
            start -= _ONE_DAY
        if complete_through in days:
            recent += [(q, a, b) for a, b in _split(start, complete_through, recent_sizes.get(q, RECENT_DAYS))]
            days -= _span(start, complete_through)
        for a, b in _runs(days):
            older += [(q, x, y) for x, y in _split(a, b, older_sizes.get(q, CHUNK_DAYS))]
    return _by_newest(recent), _by_newest(older)


# ---- Cost Explorer calls ----------------------------------------------------

def _cost_args(query, first, last):
    """The argv (before the CLI's own --output/--no-paginate) of one cost query; End is exclusive."""
    usage_filter = {"Dimensions": {"Key": "RECORD_TYPE", "Values": USAGE_RECORD_TYPES}}
    if query == "usage":
        group_by, flt = ["Type=DIMENSION,Key=SERVICE", "Type=DIMENSION,Key=REGION"], usage_filter
    else:
        group_by, flt = ["Type=DIMENSION,Key=RECORD_TYPE", "Type=DIMENSION,Key=SERVICE"], {"Not": usage_filter}
    return ["ce", "get-cost-and-usage", "--region", CE_REGION,
            "--time-period", "Start=%s,End=%s" % (first.isoformat(), (last + _ONE_DAY).isoformat()),
            "--granularity", "DAILY", "--metrics", "UnblendedCost", "AmortizedCost",
            "--group-by"] + group_by + ["--filter", json.dumps(flt, sort_keys=True, separators=(",", ":"))]


class TooManyPages(oc_paid.AwsError):
    """A walk reached MAX_CE_PAGES with a token left: the chunk is too big for one query."""


TimeStop = oc_paid.TimeStop  # defined in oc_paid, where the counter that raises it lives


def bad_answer(what):
    return oc_paid.AwsError("Cost Explorer answered something this app cannot read (%s)" % what, 0)


def parse_amount(group, name):
    try:
        metric = group["Metrics"][name]
        value, unit = float(metric["Amount"]), metric["Unit"]
    except (KeyError, TypeError, ValueError, OverflowError):  # OverflowError: a JSON integer too big for a float
        raise bad_answer("a group without a readable %s" % name) from None
    if not math.isfinite(value) or not isinstance(unit, str) or not unit:
        raise bad_answer("a group with an unreadable %s" % name)
    return value, unit


def _parse_chunk(pages, query, first, last):
    """(rows, listed_days) of one finished query. A day the answer lists with no groups is listed
    with no rows; a day it does not list is not in listed_days. Days outside the chunk are ignored."""
    rows, listed = [], set()
    for page in pages:
        results = page.get("ResultsByTime")
        if not isinstance(results, list):
            raise bad_answer("no ResultsByTime")
        for res in results:
            try:
                day = datetime.date.fromisoformat(res["TimePeriod"]["Start"])
                groups = res.get("Groups") or []
                if not isinstance(groups, list):
                    raise TypeError
            except (KeyError, TypeError, ValueError):
                raise bad_answer("a day that is not a date") from None
            if not first <= day <= last:
                continue
            listed.add(day)
            for g in groups:
                keys = g.get("Keys") if isinstance(g, dict) else None
                if not isinstance(keys, list) or len(keys) != 2 or not all(isinstance(k, str) for k in keys):
                    raise bad_answer("a group without two keys")
                billed, cur = parse_amount(g, "UnblendedCost")
                effective, _ = parse_amount(g, "AmortizedCost")
                if query == "usage":
                    service, region, cat, rtype = keys[0], keys[1], "Usage", ""
                else:
                    rtype, service, region = keys[0], keys[1], ""
                    cat = _OTHER_CATEGORY.get(rtype, "Adjustment")
                    if not rtype:
                        raise bad_answer("an empty record type")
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
    page limit is a TooManyPages (an AwsError): its rows are not complete days."""
    pgs, complete = oc_paid.pages(_cost_args(query, first, last), counter, "--next-page-token", "NextPageToken",
                                  MAX_CE_PAGES, runner)
    if not complete:
        raise TooManyPages("the %s answer for %s..%s needs more than %d pages" % (query, first, last, MAX_CE_PAGES), 0)
    rows, listed = _parse_chunk(pgs, query, first, last)
    _store_chunk(conn, account, query, rows, listed, now)
    return listed


# ---- chunk sizes (kept in meta) and the floor ---------------------------------
# One key per (window, query): ce_chunk_days_recent_usage / _other for the newest
# gap (default 35), ce_chunk_days_usage / _other for older chunks (default 31).
# A size only shrinks: it is halved when a walk for a chunk is too big, and never
# grown back (growing back is a later version). ce_backfill_floor is the day
# Cost Explorer's retention starts at, found when it refuses the oldest chunk.
# The engine keeps state only when the step succeeds, so a size learned in a
# run that then exits 2 is lost; the retry loop below is there to finish the
# recent window inside that same run.

def _meta(conn, key):
    row = conn.execute("select value from meta where key = ?", (key,)).fetchone()
    return row[0] if row else None


def _set_meta(conn, key, value):
    with conn:
        conn.execute("insert or replace into meta(key, value) values (?, ?)", (key, value))


def _size_key(window, query):
    return "ce_chunk_days_%s%s" % ("recent_" if window == "recent" else "", query)


def _sizes(conn, window):
    default = RECENT_DAYS if window == "recent" else CHUNK_DAYS
    out = {}
    for q in QUERIES:
        raw = _meta(conn, _size_key(window, q))
        out[q] = int(raw) if raw and re.fullmatch(r"[0-9]{1,3}", raw) and 1 <= int(raw) <= default else default
    return out


def _floor(conn):
    raw = _meta(conn, "ce_backfill_floor")
    try:
        return datetime.date.fromisoformat(raw) if raw else None
    except ValueError:
        return None


def _recent_start(complete_through):
    return complete_through - datetime.timedelta(days=RECENT_DAYS - 1)


def _move_floor(conn, new, complete_through):
    """Raise the backfill floor to `new`. Never into the recent window (the first day the
    newest gap may reach): a floor there would drop a hole and everything older for good."""
    if new > _recent_start(complete_through):
        return
    old = _floor(conn)
    if old is None or old > _recent_start(complete_through) or new > old:
        _set_meta(conn, "ce_backfill_floor", new.isoformat())


def _shrink(conn, window, query, length):
    """Halve the query's size for a chunk of `length` days that was too big; keep and return the new size."""
    size = max(1, length // 2)
    key = _size_key(window, query)
    current = _sizes(conn, window)[query]
    _set_meta(conn, key, str(min(size, current)))
    return size


def _run_window(conn, counter, runner, account, window, chunks, now, guard, done, errors=None, oldest_start=None, complete_through=None):
    """Fetch chunks newest first, shrinking what is too big. Marks (query, day) pairs in done. Returns the
    BudgetStop (cap or time) that ended the recent window after at least one of its chunks was stored, else None.

    A chunk whose walk reaches the page limit stores nothing; its size is halved
    and kept, and its newer half is asked for at once if at least MAX_CE_PAGES
    requests are left (else this stops as a BudgetStop would, and the next run
    starts with the smaller size). In the older window the chunks still queued
    for that query are cut to the new size too, so none wastes a walk of its own.
    A one-day walk that is still too big is an AwsError.

    With errors (the older window): BudgetStop ends the backfill quietly, and an
    AwsError (a one-day walk that never fits included) is noted in errors and ends
    it, so the step still succeeds and the recent days are kept. In the recent window
    an AwsError propagates and the step fails; so does a BudgetStop before any of its
    chunks was stored (nothing new at all). A BudgetStop after one was stored ends the
    window quietly and is returned (R28: the chunks kept are the progress, and the
    next run carries on from them). A BudgetStop in the middle of an older
    walk (a page read, a token left) also halves that query's older size, so the
    chunk cannot stay too big for every run's leftover cap. A floor is only ever
    set for the older window and never inside the recent one (_move_floor)."""
    queue = list(chunks)
    stored = 0
    try:
        while queue:
            queue = _by_newest(queue)
            q, a, b = queue.pop(0)
            guard()
            used = counter.used
            try:
                days = _fetch_chunk(conn, counter, runner, account, q, a, b, now)
            except TooManyPages as e:
                length = (b - a).days + 1
                n = _shrink(conn, window, q, length)
                if length == 1:
                    if errors is None:
                        raise
                    # this day will never fit in one query: leave it, and everything older, behind
                    _move_floor(conn, b + _ONE_DAY, complete_through)
                    errors.append(("%s %s: " % (q, b) + error_line(e))[:200])
                    return
                if counter.cap - counter.used < MAX_CE_PAGES:
                    raise oc_paid.BudgetStop("the %s answer for %s..%s was too big and fewer than %d requests are left" % (q, a, b, MAX_CE_PAGES)) from None
                if errors is not None:
                    size = _sizes(conn, window)[q]
                    cut = []
                    for c in queue:
                        cut += [(q, x, y) for x, y in _split(c[1], c[2], size)] if c[0] == q else [c]
                    queue = cut
                # the newer n days, and the older rest as one piece (at most n + 1 days)
                queue += [(q, b - datetime.timedelta(days=n - 1), b), (q, a, b - datetime.timedelta(days=n))]
                continue
            except oc_paid.TimeStop:
                raise
            except oc_paid.BudgetStop:
                if errors is not None and counter.used > used and b > a:
                    _shrink(conn, window, q, (b - a).days + 1)
                raise
            except oc_paid.AwsError as e:
                if errors is None:
                    raise
                if a == oldest_start and "ValidationException" in (e.stderr_tail or ""):
                    # Cost Explorer refused the oldest day it was asked for: its retention starts after this chunk.
                    _move_floor(conn, b + _ONE_DAY, complete_through)
                errors.append(("%s %s..%s: " % (q, a, b) + error_line(e))[:200])
                return
            done |= {(q, d) for d in days}
            stored += 1
    except oc_paid.BudgetStop as e:
        if errors is None:
            if not stored:
                raise
            return e
    return None


def _recent_gap(conn, account, first, complete_through, stop):
    """{first, last, days, reason} of the days of the newest gap still missing (for either query) after a stopped
    catch-up; None when the newest gap was not stopped."""
    if stop is None:
        return None
    fetched = _fetched(conn, account)
    days = sorted(d for d in _span(max(first, _recent_start(complete_through)), complete_through)
                  if any(d not in fetched[q] for q in QUERIES))
    if not days:
        return None
    return {"first": days[0].isoformat(), "last": days[-1].isoformat(), "days": len(days), "reason": error_line(stop)}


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


def _finite(value):
    """A JSON number as a finite float; None for anything else (a bool, text, an integer too big for a float)."""
    if not isinstance(value, (int, float)) or isinstance(value, bool):
        return None
    try:
        f = float(value)
    except OverflowError:
        return None
    return f if math.isfinite(f) else None


def _text_or_none(value):
    """An anomaly's date as AWS sent it when it is text; None otherwise (a list or object cannot be stored)."""
    return value if isinstance(value, str) else None


def _anomalies(conn, counter, runner, account, today, now, guard):
    """Fetch and keep the provider's anomalies of the last 14 days; return the block's status."""
    args = ["ce", "get-anomalies", "--region", CE_REGION, "--date-interval",
            "StartDate=%s,EndDate=%s" % ((today - datetime.timedelta(days=ANOMALY_DAYS)).isoformat(), today.isoformat())]
    try:
        guard()
        pgs, complete = oc_paid.pages(args, counter, "--next-page-token", "NextPageToken", MAX_CE_PAGES, runner)
        rows = []
        for page in pgs:
            for a in page.get("Anomalies") or []:
                if not isinstance(a, dict) or not isinstance(a.get("AnomalyId"), str):
                    raise bad_answer("an anomaly without an id")
                impact = a.get("Impact") if isinstance(a.get("Impact"), dict) else {}
                rows.append((PROVIDER, account, a["AnomalyId"], _text_or_none(a.get("AnomalyStartDate")),
                             _text_or_none(a.get("AnomalyEndDate")), _finite(impact.get("TotalImpact", impact.get("MaxImpact"))),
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


def _forecast(conn, counter, runner, account, today, guard):
    """The rest-of-month unblended forecast, kept as the month's latest (as_of today); return the status."""
    nxt = (today.replace(day=1) + datetime.timedelta(days=32)).replace(day=1)
    args = ["ce", "get-cost-forecast", "--region", CE_REGION, "--time-period", "Start=%s,End=%s" % (today.isoformat(), nxt.isoformat()),
            "--metric", "UNBLENDED_COST", "--granularity", "MONTHLY"]
    try:
        guard()
        body = oc_paid.run_aws(args, counter, runner=runner)
        total = body.get("Total")
        mean, unit = float(total["Amount"]), total["Unit"]
        if not math.isfinite(mean) or not isinstance(unit, str) or not unit:
            raise bad_answer("an unreadable forecast")
    except (oc_paid.AwsError, oc_paid.BudgetStop) as e:
        return "error: " + error_line(e)
    except (KeyError, TypeError, ValueError, OverflowError):
        return "error: " + error_line(bad_answer("an unreadable forecast"))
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


def record_ledger(conn, today, requests):
    if requests <= 0:
        return
    with conn:
        conn.execute(
            "insert into api_ledger(month, provider, api, requests, usd) values (?, ?, 'ce', ?, ?)"
            " on conflict(month, provider, api) do update set requests = api_ledger.requests + excluded.requests,"
            " usd = (api_ledger.requests + excluded.requests) * ?",
            (today.strftime("%Y-%m"), PROVIDER, requests, requests * USD_PER_REQUEST, USD_PER_REQUEST))


# ---- the entry point --------------------------------------------------------

def fetch(conn, counter, today, budget, runner=subprocess.run, clock=time.monotonic):
    """Fetch what is missing inside the counter's cap and return the source block.

    An AwsError while fetching the newest gap (or reading the account)
    propagates: the step fails. So does a BudgetStop (cap or time) there before
    one chunk of it was stored. A BudgetStop after that ends the newest gap with
    what was stored, and the block's recent_gap names the days still missing
    (R28); the run goes on with anomalies, forecast and the older backfill, which
    the spent cap or time usually ends at once. In the older backfill a BudgetStop is
    normal and an AwsError is noted in the block; either ends the backfill for
    this run. clock (seconds, monotonic) is read when this starts and before each
    walk: no new walk starts after 12 minutes, which is handled like a spent cap.

    api_ledger is this app's own count of finished runs: the engine keeps state
    only when a step succeeds, so a failed run's rows vanish. The engine's ledger,
    fed by out/output.json's paid count, is the authoritative one."""
    complete_through = today - datetime.timedelta(days=oc_io.FETCH_LAG_DAYS)
    used_before = counter.used
    deadline = clock() + TIME_LIMIT_SECONDS
    now = datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")

    def guard():
        if clock() > deadline:
            raise TimeStop("%d minutes of step time are used, so no new Cost Explorer request starts" % (TIME_LIMIT_SECONDS // 60))

    try:
        account = _account(runner)
        done, errors = set(), []
        floor = _floor(conn)
        if floor and floor > _recent_start(complete_through):
            errors.append("the stored backfill floor %s is inside the recent window or in the future, so it is ignored" % floor.isoformat())
            with conn:
                conn.execute("delete from meta where key = 'ce_backfill_floor'")
            floor = None
        first = _first_day(complete_through, floor)
        missing = missing_days(_fetched(conn, account), complete_through, floor)
        recent, older = plan(missing, complete_through, _sizes(conn, "recent"), _sizes(conn, "older"))
        oldest = min((a for _q, a, _b in older), default=None)
        stop = _run_window(conn, counter, runner, account, "recent", recent, now, guard, done)
        anomalies = _anomalies(conn, counter, runner, account, today, now, guard)
        forecast = "skipped" if budget is None else _forecast(conn, counter, runner, account, today, guard)
        _run_window(conn, counter, runner, account, "older", older, now, guard, done, errors, oldest, complete_through)
        gap = _recent_gap(conn, account, first, complete_through, stop)
        fetched = _fetched(conn, account)
        left = sum(1 for d in _span(first, complete_through) if any(d not in fetched[q] for q in QUERIES))
        currencies = [r[0] for r in conn.execute(
            "select distinct currency from cost_daily where provider = ? and account = ? order by currency", (PROVIDER, account))]
        return {"account": account, "complete_through": complete_through.isoformat(), "days_fetched": len({d for _q, d in done}),
                "backfill_left_days": left, "currencies": currencies, "anomalies": anomalies, "forecast": forecast,
                "errors": errors[:MAX_ERRORS], "recent_gap": gap}
    finally:
        record_ledger(conn, today, counter.used - used_before)
