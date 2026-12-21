"""The AWS side of the detail step: what moved inside one finding, and what changed near it.

Per target (a candidate's service and region, at most 5 a run):

  1. Cost Explorer, one walk: daily cost by USAGE_TYPE for the target's service and region over the
     63 days ending period_end. Paid ($0.01 a page), counted, and inside the cap fetch left over.
     A walk that is cut short stores nothing. A finished one replaces that service and region's rows for
     the days the answer lists, in one transaction (the rule fetch uses), and the 9 weekly sums and the
     delta are read back from the stored rows.
  2. CloudTrail LookupEvents (free, never counted): up to MAX_TRAIL_PAGES pages of 50 for the service's
     event source, in the finding's week plus the 7 days before. Only a few fields of each event are kept,
     each cut to 200 characters; the raw CloudTrailEvent blob is read for one flag and dropped.

This file holds the detail code so oc_aws.py (fetch) stays readable; the plan's name for it, oc_aws.detail, is
oc_detail.detail. A spent cap, or step time that ran out, ends the drill-down: the item in hand and every item
after it get an errors line and the step still succeeds. Any other failure is that item's errors line: an AWS error
or an answer this app cannot read by its message, anything else (a bug, a sqlite error) by its class only.
"""
import datetime
import json
import math
import re
import statistics
import subprocess
import time

import oc_aws
import oc_io
import oc_paid
import oc_rules

# CE SERVICE dimension value -> CloudTrail event source. The names are the ones Cost Explorer prints;
# TO BE CONFIRMED by the Task 13 live smoke (CE renames services now and then, and a name that is not
# here costs nothing: that item gets an errors line instead of a lookup).
EVENT_SOURCES = {
    "Amazon Elastic Compute Cloud - Compute": "ec2.amazonaws.com",
    "EC2 - Other": "ec2.amazonaws.com",
    "Amazon Simple Storage Service": "s3.amazonaws.com",
    "Amazon Relational Database Service": "rds.amazonaws.com",
    "AWS Lambda": "lambda.amazonaws.com",
    "Amazon DynamoDB": "dynamodb.amazonaws.com",
    "Amazon CloudFront": "cloudfront.amazonaws.com",
    "Amazon Elastic Container Service": "ecs.amazonaws.com",
    "Amazon Elastic Container Service for Kubernetes": "eks.amazonaws.com",
    "Amazon ElastiCache": "elasticache.amazonaws.com",
    "AmazonCloudWatch": "monitoring.amazonaws.com",
    "Amazon Virtual Private Cloud": "ec2.amazonaws.com",
}

WEEKS = oc_rules.WEEKS  # 9 weekly sums = 63 days
WINDOW_DAYS = 7 * WEEKS
MAX_USAGE_TYPES = 10  # per currency
MAX_EVENTS = 100
MAX_RESOURCES = 20  # per event: a bound on the output, not a rule from the brief
TEXT_LIMIT = 200
TRAIL_PAGE_SIZE = 50
TRAIL_PAUSE_SECONDS = 0.6  # LookupEvents allows 2 requests a second per region (AWS docs)
# No new item starts after this much step time (the step's limit is 15 minutes; one item can take a few minutes).
TIME_LIMIT_SECONDS = 8 * 60
_NO_REGION = ("", "global", "NoRegion")
_ONE_DAY = datetime.timedelta(days=1)


class NoLookup(Exception):
    """CloudTrail is not asked for this item; the message is its errors line."""


def _cut(text):
    return text[:TEXT_LIMIT]


# ---- Cost Explorer: usage types --------------------------------------------

def usage_args(service, region, period_end):
    """The argv (before the CLI's own --output/--no-paginate) of one target's usage-type walk; End is exclusive."""
    first = period_end - datetime.timedelta(days=WINDOW_DAYS - 1)
    flt = {"And": [{"Dimensions": {"Key": "SERVICE", "Values": [service]}},
                   {"Dimensions": {"Key": "REGION", "Values": [region]}},
                   {"Dimensions": {"Key": "RECORD_TYPE", "Values": oc_aws.USAGE_RECORD_TYPES}}]}
    return ["ce", "get-cost-and-usage", "--region", oc_aws.CE_REGION,
            "--time-period", "Start=%s,End=%s" % (first.isoformat(), (period_end + _ONE_DAY).isoformat()),
            "--granularity", "DAILY", "--metrics", "UnblendedCost",
            "--group-by", "Type=DIMENSION,Key=USAGE_TYPE",
            "--filter", json.dumps(flt, sort_keys=True, separators=(",", ":"))]


def _parse_usage(pgs, first, last):
    """({(day, usage_type): (billed, currency)}, listed_days) of one finished walk. A day the answer lists with
    no groups is listed with no rows; days outside first..last are ignored."""
    rows, listed = {}, set()
    for page in pgs:
        results = page.get("ResultsByTime")
        if not isinstance(results, list):
            raise oc_aws.bad_answer("no ResultsByTime")
        for res in results:
            try:
                day = datetime.date.fromisoformat(res["TimePeriod"]["Start"])
                groups = res.get("Groups") or []
                if not isinstance(groups, list):
                    raise TypeError
            except (KeyError, TypeError, ValueError, AttributeError):
                raise oc_aws.bad_answer("a day that is not a date") from None
            if not first <= day <= last:
                continue
            listed.add(day)
            for g in groups:
                keys = g.get("Keys") if isinstance(g, dict) else None
                if not isinstance(keys, list) or len(keys) != 1 or not isinstance(keys[0], str) or not keys[0]:
                    raise oc_aws.bad_answer("a group without one usage type")
                billed, cur = oc_aws.parse_amount(g, "UnblendedCost")
                old = rows.get((day, keys[0]))
                if old is not None and old[1] != cur:
                    raise oc_aws.bad_answer("one usage type in two currencies on a day")
                rows[(day, keys[0])] = ((old[0] if old else 0.0) + billed, cur)
    return rows, listed


def _store_usage(conn, t, rows, days):
    """One transaction: replace this service and region's rows for the listed days."""
    with conn:
        conn.executemany(
            "delete from usage_daily where provider = ? and account = ? and service = ? and region = ? and date = ?",
            [(oc_aws.PROVIDER, t["account"], t["service"], t["region"], d.isoformat()) for d in days])
        conn.executemany(
            "insert into usage_daily(date, provider, account, service, region, usage_type, billed, currency)"
            " values (?, ?, ?, ?, ?, ?, ?, ?) on conflict(date, provider, account, service, region, usage_type)"
            " do update set billed = excluded.billed, currency = excluded.currency",
            [(d.isoformat(), oc_aws.PROVIDER, t["account"], t["service"], t["region"], ut, billed, cur)
             for (d, ut), (billed, cur) in sorted(rows.items())])


def _weekly(conn, t, period_end):
    """[{usage_type, currency, weekly, delta}] from the stored rows, top MAX_USAGE_TYPES by delta per currency.

    Week k is the 7 days ending period_end - 7k, bucketed as oc_rules.weekly_sums does; weekly runs oldest to
    newest. delta = the last week minus the median of the 8 before it. Two currencies never mix."""
    first = period_end - datetime.timedelta(days=WINDOW_DAYS - 1)
    buckets = {}
    for ut, cur, d, billed in conn.execute(
            "select usage_type, currency, date, billed from usage_daily where provider = ? and account = ?"
            " and service = ? and region = ? and date between ? and ?",
            (oc_aws.PROVIDER, t["account"], t["service"], t["region"], first.isoformat(), period_end.isoformat())):
        k = oc_rules.week_index(period_end, datetime.date.fromisoformat(d))
        buckets.setdefault((cur, ut), [[] for _ in range(WEEKS)])[WEEKS - 1 - k].append(billed)
    out = {}
    for (cur, ut), per in buckets.items():
        weekly = [math.fsum(b) for b in per]
        out.setdefault(cur, []).append(
            {"usage_type": _cut(ut), "currency": cur, "weekly": weekly, "delta": weekly[-1] - statistics.median(weekly[:-1])})
    items = []
    for cur in sorted(out):
        items += sorted(out[cur], key=lambda u: (-u["delta"], u["usage_type"]))[:MAX_USAGE_TYPES]
    return items


def _usage_types(conn, counter, runner, t, period_end):
    first = period_end - datetime.timedelta(days=WINDOW_DAYS - 1)
    pgs, complete = oc_paid.pages(usage_args(t["service"], t["region"], period_end), counter,
                                  "--next-page-token", "NextPageToken", oc_aws.MAX_CE_PAGES, runner)
    if not complete:
        raise oc_paid.AwsError("the usage-type answer needs more than %d pages; nothing was stored" % oc_aws.MAX_CE_PAGES, 0)
    rows, listed = _parse_usage(pgs, first, period_end)
    _store_usage(conn, t, rows, listed)
    return _weekly(conn, t, period_end)


# ---- CloudTrail: nearby changes ---------------------------------------------

def trail_args(region, source, period_end):
    """The argv of one lookup: the finding's week plus the 7 days before, UTC midnight to midnight."""
    start = period_end - datetime.timedelta(days=13)
    end = period_end + _ONE_DAY
    return ["cloudtrail", "lookup-events", "--region", region,
            "--start-time", start.isoformat() + "T00:00:00Z", "--end-time", end.isoformat() + "T00:00:00Z",
            "--lookup-attributes", "AttributeKey=EventSource,AttributeValue=" + source,
            "--max-results", str(TRAIL_PAGE_SIZE)]


def _text(v):
    if isinstance(v, str):
        return _cut(v)
    if isinstance(v, (int, float)) and not isinstance(v, bool):
        return _cut(str(v))
    return None


def _flag(v):
    if isinstance(v, bool):
        return v
    if isinstance(v, str) and v.strip().lower() in ("true", "false"):
        return v.strip().lower() == "true"
    return None


def _read_only(ev):
    """The event's ReadOnly flag: the top-level field, else the one inside the CloudTrailEvent JSON; None if neither."""
    flag = _flag(ev.get("ReadOnly"))
    blob = ev.get("CloudTrailEvent")
    if flag is None and isinstance(blob, str):
        try:
            inner = json.loads(blob)
        except (ValueError, RecursionError):  # a blob nested too deep for the parser is just unreadable
            inner = None
        if isinstance(inner, dict):
            flag = _flag(inner.get("readOnly", inner.get("ReadOnly")))
    return flag


def _event(ev):
    resources = []
    listed = ev.get("Resources")
    for r in listed if isinstance(listed, list) else []:
        if not isinstance(r, dict) or len(resources) == MAX_RESOURCES:
            continue
        name, kind = _text(r.get("ResourceName")), _text(r.get("ResourceType"))
        if name:
            resources.append(_cut("%s:%s" % (kind, name) if kind else name))
    return {"id": _text(ev.get("EventId")), "name": _text(ev.get("EventName")), "time": _text(ev.get("EventTime")),
            "user": _text(ev.get("Username")), "source": _text(ev.get("EventSource")), "read_only": _read_only(ev),
            "resources": resources}


def _spaced(runner, sleep, counter):
    """A runner that waits TRAIL_PAUSE_SECONDS before every call but the first, and starts none once the counter's
    step deadline has passed (CloudTrail is free but a hung call still eats the step's time)."""
    calls = []

    def run(*args, **kwargs):
        counter.check_time()
        if calls:
            sleep(TRAIL_PAUSE_SECONDS)
        calls.append(1)
        return runner(*args, **kwargs)
    return run


def trail_region(region):
    """The region a lookup goes to, or NoLookup when CloudTrail cannot be asked for it."""
    if region in _NO_REGION:
        return oc_aws.CE_REGION
    if region not in oc_aws.TRAIL_REGIONS:
        raise NoLookup(_cut("no CloudTrail lookup for region %s" % region))
    return region


def _events(runner, sleep, counter, t, period_end):
    source = EVENT_SOURCES.get(t["service"])
    if source is None:
        raise NoLookup(_cut("no CloudTrail event source known for %s" % t["service"]))
    region = trail_region(t["region"])
    pgs, _complete = oc_paid.pages(trail_args(region, source, period_end), None, "--next-token", "NextToken",
                                   oc_aws.MAX_TRAIL_PAGES, _spaced(runner, sleep, counter))
    events = []
    for page in pgs:
        listed = page.get("Events")
        if not isinstance(listed, list):
            raise oc_aws.bad_answer("no Events")
        events += [_event(e) for e in listed if isinstance(e, dict)]
    return events[:MAX_EVENTS]


# ---- the entry point ---------------------------------------------------------

def _target(t):
    """(item, target, period_end) for one detail target, or None when it has no key to name an item by. A target
    that cannot be read still gets its item, with the reason in errors, and target None."""
    if not isinstance(t, dict) or not isinstance(t.get("key"), str):
        return None
    # key and keys are kept whole: they are bounded upstream, and a cut key would no longer join to its finding
    keys = [k for k in t["keys"] if isinstance(k, str)] if isinstance(t.get("keys"), list) else []
    item = {"key": t["key"], "keys": keys if t["key"] in keys else [t["key"]] + keys, "usage_types": [], "events": [], "errors": []}
    try:
        for field in ("provider", "account", "service", "region", "period_end"):
            if not isinstance(t.get(field), str):
                raise ValueError("no %s" % field)
        if t["provider"] != oc_aws.PROVIDER:
            raise ValueError("provider %s is not read by this step" % t["provider"])
        if not re.fullmatch(r"[0-9]{12}", t["account"]) or not t["service"] or "*" in (t["service"], t["region"]):
            raise ValueError("no one account, service and region to drill into")
        period_end = datetime.date.fromisoformat(t["period_end"])
    except ValueError as e:
        item["errors"].append(_cut("target not read: %s" % e))
        return item, None, None
    return item, t, period_end


def detail(conn, counter, targets, runner=subprocess.run, today=None, sleep=time.sleep, clock=time.monotonic, items=None):
    """Drill each target down to usage types and nearby CloudTrail events; return {"items": [...]}.

    One item per target that has a key, in order. The Cost Explorer walks are charged to counter (the cap
    fetch left over, and the step's deadline); CloudTrail is free and passes no counter but checks the same
    deadline. A BudgetStop (cap or time) ends the drill-down: that item and every later one get an errors line,
    and earlier items are kept. Any other failure (an unexpected exception included) is the item's own errors line,
    and the next item still runs. CloudTrail is asked for even
    when the item's usage-type walk failed, because it costs nothing and is a different answer. After Cost
    Explorer answers AccessDenied, no further walk is sent (CloudTrail still is).

    items, when given, is the list the items are appended to (the caller keeps it if this raises)."""
    today = today or oc_io.today_utc()
    used_before = counter.used
    deadline = clock() + TIME_LIMIT_SECONDS
    items = [] if items is None else items
    stopped, denied = None, False
    try:
        for raw in targets:
            got = _target(raw)
            if got is None:
                continue
            item, t, period_end = got
            items.append(item)
            if t is None:
                continue
            if stopped is None:
                try:
                    if clock() > deadline:
                        raise oc_aws.TimeStop("%d minutes of step time are used, so no new request starts" % (TIME_LIMIT_SECONDS // 60))
                    denied = _drill(conn, counter, runner, sleep, item, t, period_end, denied)
                except oc_paid.BudgetStop as e:
                    stopped = _cut("drill-down stopped: %s" % e)
                except Exception as e:  # noqa: BLE001 - detail is enrichment: one item's surprise must not cost the report
                    # the class only: the text can hold what an AWS answer said
                    item["errors"].append("drill-down failed on this item (%s)" % type(e).__name__)
            if stopped is not None:
                item["errors"].append(stopped)
    finally:
        oc_aws.record_ledger(conn, today, counter.used - used_before)
    return {"items": items}


def _drill(conn, counter, runner, sleep, item, t, period_end, denied):
    """Fill one item; return whether Cost Explorer has refused access (now or before). BudgetStop propagates,
    with what the item already holds (a stopped usage-type walk stores nothing)."""
    if denied:
        item["errors"].append("Cost Explorer refused access (AccessDenied) on an earlier item, so no more usage-type requests are sent")
    else:
        try:
            item["usage_types"] = _usage_types(conn, counter, runner, t, period_end)
        except oc_paid.BudgetStop:
            raise
        except oc_paid.AwsError as e:
            item["errors"].append(_cut("usage types: " + oc_aws.error_line(e)))
            denied = "AccessDenied" in (e.stderr_tail or "")
    try:
        item["events"] = _events(runner, sleep, counter, t, period_end)
    except NoLookup as e:
        item["errors"].append(str(e))
    except oc_paid.AwsError as e:
        item["errors"].append(_cut("CloudTrail: " + oc_aws.error_line(e)))
    return denied


def fit(out):
    """Drop events (the one item with most of them first, its last) until out fits the output limit, and say so
    on each item that lost some (the line counts toward the size). Never touches usage types. Returns out."""
    lost = set()
    while len(oc_io.encode(out)) > oc_io.MAX_OUTPUT_BYTES:
        biggest = max(out["items"], key=lambda i: len(i["events"]), default=None)
        if biggest is None or not biggest["events"]:
            break
        biggest["events"].pop()
        if id(biggest) not in lost:
            lost.add(id(biggest))
            biggest["errors"].append("some CloudTrail events were left out to keep the output small")
    return out
