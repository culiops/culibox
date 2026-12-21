#!/usr/bin/env python3
"""A fake `aws` for the 1cost tests. It never touches the network.

Env: FAKE_AWS_SCENARIO = a scenario JSON file (made-up data only), FAKE_AWS_LOG =
a file every call's argv is appended to, one JSON list per line. It answers
sts get-caller-identity, ce get-cost-and-usage (the fetch queries and the
usage-type drill-down), ce get-anomalies, ce get-cost-forecast and cloudtrail
lookup-events, and refuses (exit 252) any argv the real app should not send:
a missing --region us-east-1, --output json, --no-paginate, or a filter or
group-by it does not know. Scenario keys (all optional except usage/other):
  account, currency, page_groups, usage [{service,region,billed,effective}],
  other [{record_type,service,billed,effective}], day_overrides {date: {usage, other}},
  oldest_start "YYYY-MM-DD" (an older Start is refused with oldest_stderr), ce_error {from_call, stderr, code},
  anomalies [...], anomalies_error {stderr, code}, forecast {amount, unit},
  forecast_error {stderr, code}, sts_error {stderr, code}
Usage-type drill-down (group-by USAGE_TYPE, filter And[SERVICE, REGION, RECORD_TYPE], metric UnblendedCost only):
  ut = a list of rows for every target, or a dict "service|region" -> rows; a row is {usage_type, billed (a daily
  amount), days {date: amount} (overrides billed for those days), currency (default: the scenario's)};
  ut_error {"service|region": {stderr, code}} fails that target's walk; page_groups pages it like the others.
CloudTrail: events = a list for every lookup, or a dict event source -> list; trail_page_size (default 50) is how many
  events one page returns (a page token is tok-N); trail_error {stderr, code} fails every lookup. Calls pass any
  --region (the log shows which); the other options are checked as strictly as the cost calls.
"""
import datetime
import json
import os
import re
import sys

USAGE_TYPES = ["Usage", "DiscountedUsage", "SavingsPlanCoveredUsage"]


def refuse(msg):
    sys.stderr.write("fake aws: " + msg + "\n")
    sys.exit(252)


def parse(argv):
    opts, key = {}, None
    for tok in argv:
        if tok.startswith("--"):
            key = tok
            opts[key] = []
        elif key is None:
            refuse("stray argument %r" % tok)
        else:
            opts[key].append(tok)
    return opts


def one(opts, name):
    v = opts.get(name)
    if v is None or len(v) != 1:
        refuse("%s needs exactly one value, got %r" % (name, v))
    return v[0]


def day(text):
    return datetime.date.fromisoformat(text)


def fail(spec, default_code=254):
    sys.stderr.write(spec.get("stderr", "An error occurred (FakeError)"))
    sys.exit(spec.get("code", default_code))


def page(items, size, opts):
    start = 0
    if "--next-page-token" in opts:
        tok = one(opts, "--next-page-token")
        if not tok.startswith("tok-"):
            refuse("unknown page token %r" % tok)
        start = int(tok[4:])
    chunk = items[start:start + size]
    nxt = "tok-%d" % (start + size) if start + size < len(items) else None
    return chunk, nxt


def usage_type_answer(sc, opts, start, end):
    if opts.get("--metrics") != ["UnblendedCost"]:
        refuse("usage-type metrics %r" % opts.get("--metrics"))
    flt = json.loads(one(opts, "--filter"))
    conds = flt.get("And") if isinstance(flt, dict) and list(flt) == ["And"] else None
    if not conds or len(conds) != 3 or [c.get("Dimensions", {}).get("Key") for c in conds] != ["SERVICE", "REGION", "RECORD_TYPE"]:
        refuse("usage-type filter %r" % flt)
    service, region = conds[0]["Dimensions"]["Values"], conds[1]["Dimensions"]["Values"]
    if len(service) != 1 or len(region) != 1:
        refuse("usage-type filter wants one service and one region")
    if conds[2]["Dimensions"]["Values"] != USAGE_TYPES:
        refuse("usage-type filter record types %r" % conds[2])
    target = service[0] + "|" + region[0]
    if target in sc.get("ut_error", {}):
        fail(sc["ut_error"][target])
    ut = sc.get("ut", [])
    rows = ut.get(target, []) if isinstance(ut, dict) else ut
    cur = sc.get("currency", "USD")
    entries, d = [], start
    while d < end:
        got = [(r, r.get("days", {}).get(d.isoformat(), r.get("billed"))) for r in rows]
        got = [(r, amount) for r, amount in got if amount is not None]
        if not got:
            entries.append((d, None))
        for r, amount in got:
            entries.append((d, {"Keys": [r["usage_type"]], "Metrics": {
                "UnblendedCost": {"Amount": "%.4f" % amount, "Unit": r.get("currency", cur)}}}))
        d += datetime.timedelta(days=1)
    return entries


def cost_answer(sc, opts, ncall):
    spec = sc.get("ce_error")
    if spec and ncall >= spec.get("from_call", 1):
        fail(spec)
    if one(opts, "--granularity") != "DAILY":
        refuse("granularity must be DAILY")
    period = dict(p.split("=", 1) for p in one(opts, "--time-period").split(","))
    start, end = day(period["Start"]), day(period["End"])
    if end <= start:
        refuse("empty time period")
    if opts.get("--group-by") == ["Type=DIMENSION,Key=USAGE_TYPE"]:
        entries = usage_type_answer(sc, opts, start, end)
        return answer(entries, sc, opts)
    if opts.get("--metrics") != ["UnblendedCost", "AmortizedCost"]:
        refuse("metrics %r" % opts.get("--metrics"))
    if "oldest_start" in sc and start < day(sc["oldest_start"]):
        sys.stderr.write(sc.get("oldest_stderr", "An error occurred (DataUnavailableException): Start date is older than the history CE keeps"))
        sys.exit(254)
    group_by = opts.get("--group-by")
    flt = json.loads(one(opts, "--filter"))
    if group_by == ["Type=DIMENSION,Key=SERVICE", "Type=DIMENSION,Key=REGION"]:
        kind = "usage"
        want = {"Dimensions": {"Key": "RECORD_TYPE", "Values": USAGE_TYPES}}
    elif group_by == ["Type=DIMENSION,Key=RECORD_TYPE", "Type=DIMENSION,Key=SERVICE"]:
        kind = "other"
        want = {"Not": {"Dimensions": {"Key": "RECORD_TYPE", "Values": USAGE_TYPES}}}
    else:
        refuse("group-by %r" % group_by)
    if flt != want:
        refuse("filter %r" % flt)
    cur = sc.get("currency", "USD")
    entries, d = [], start
    while d < end:
        rows = sc.get("day_overrides", {}).get(d.isoformat(), {}).get(kind, sc.get(kind, []))
        if not rows:
            entries.append((d, None))
        for r in rows:
            keys = [r["service"], r["region"]] if kind == "usage" else [r["record_type"], r["service"]]
            entries.append((d, {"Keys": keys, "Metrics": {
                "UnblendedCost": {"Amount": "%.4f" % r["billed"], "Unit": cur},
                "AmortizedCost": {"Amount": "%.4f" % r["effective"], "Unit": cur}}}))
        d += datetime.timedelta(days=1)
    return answer(entries, sc, opts)


def answer(entries, sc, opts):
    chunk, nxt = page(entries, sc.get("page_groups", 1000), opts)
    results = []
    for d, g in chunk:
        if not results or results[-1]["TimePeriod"]["Start"] != d.isoformat():
            results.append({"TimePeriod": {"Start": d.isoformat(), "End": (d + datetime.timedelta(days=1)).isoformat()},
                            "Total": {}, "Groups": [], "Estimated": False})
        if g is not None:
            results[-1]["Groups"].append(g)
    body = {"GroupDefinitions": [], "ResultsByTime": results, "DimensionValueAttributes": []}
    if nxt:
        body["NextPageToken"] = nxt
    return body


def trail_answer(sc, opts):
    if "trail_error" in sc:
        fail(sc["trail_error"])
    t0, t1 = [datetime.datetime.strptime(one(opts, o), "%Y-%m-%dT%H:%M:%SZ") for o in ("--start-time", "--end-time")]
    if t1 <= t0:
        refuse("empty time window")
    attr = one(opts, "--lookup-attributes")
    m = re.fullmatch(r"AttributeKey=EventSource,AttributeValue=([A-Za-z0-9.-]+)", attr)
    if not m:
        refuse("lookup-attributes %r" % attr)
    if one(opts, "--max-results") != "50":
        refuse("max-results must be 50")
    if not one(opts, "--region"):
        refuse("empty region")
    events = sc.get("events", [])
    if isinstance(events, dict):
        events = events.get(m.group(1), [])
    size = sc.get("trail_page_size", 50)
    if size > 50:
        refuse("a page of more than 50 events")
    start = 0
    if "--next-token" in opts:
        tok = one(opts, "--next-token")
        if not tok.startswith("tok-"):
            refuse("unknown page token %r" % tok)
        start = int(tok[4:])
    body = {"Events": events[start:start + size]}
    if start + size < len(events):
        body["NextToken"] = "tok-%d" % (start + size)
    return body


def main():
    argv = sys.argv[1:]
    with open(os.environ["FAKE_AWS_SCENARIO"]) as f:
        sc = json.load(f)
    log = os.environ.get("FAKE_AWS_LOG")
    ncall = 1
    if log:
        if os.path.exists(log):
            with open(log) as f:
                ncall = 1 + sum(1 for line in f if json.loads(line)[:2] == ["ce", "get-cost-and-usage"])
        with open(log, "a") as f:
            f.write(json.dumps(argv) + "\n")
    if len(argv) < 2:
        refuse("no service and operation")
    svc, op, opts = argv[0], argv[1], parse(argv[2:])
    if opts.get("--output") != ["json"] or "--no-paginate" not in opts:
        refuse("every call passes --output json --no-paginate")
    if os.environ.get("AWS_MAX_ATTEMPTS") != "1" or os.environ.get("AWS_PAGER") != "":
        refuse("AWS_MAX_ATTEMPTS=1 and an empty AWS_PAGER are required")
    if svc != "cloudtrail" and opts.get("--region") != ["us-east-1"]:
        refuse("ce and sts calls pass --region us-east-1")
    acct = sc.get("account", "123456789012")
    if (svc, op) == ("sts", "get-caller-identity"):
        if "sts_error" in sc:
            fail(sc["sts_error"])
        body = {"UserId": "AIDAEXAMPLE", "Account": acct, "Arn": "arn:aws:iam::%s:user/example" % acct}
    elif (svc, op) == ("ce", "get-cost-and-usage"):
        body = cost_answer(sc, opts, ncall)
    elif (svc, op) == ("ce", "get-anomalies"):
        if "anomalies_error" in sc:
            fail(sc["anomalies_error"])
        iv = dict(p.split("=", 1) for p in one(opts, "--date-interval").split(","))
        day(iv["StartDate"]), day(iv["EndDate"])
        chunk, nxt = page(sc.get("anomalies", []), sc.get("page_groups", 1000), opts)
        body = {"Anomalies": chunk}
        if nxt:
            body["NextPageToken"] = nxt
    elif (svc, op) == ("ce", "get-cost-forecast"):
        if "forecast_error" in sc:
            fail(sc["forecast_error"])
        if one(opts, "--metric") != "UNBLENDED_COST" or one(opts, "--granularity") != "MONTHLY":
            refuse("forecast metric or granularity")
        period = dict(p.split("=", 1) for p in one(opts, "--time-period").split(","))
        if day(period["End"]) <= day(period["Start"]):
            refuse("empty forecast period")
        fc = sc.get("forecast", {"amount": "100.0000", "unit": "USD"})
        body = {"Total": {"Amount": fc["amount"], "Unit": fc["unit"]},
                "ForecastResultsByTime": [{"TimePeriod": period, "MeanValue": fc["amount"]}]}
    elif (svc, op) == ("cloudtrail", "lookup-events"):
        body = trail_answer(sc, opts)
    else:
        refuse("unknown operation %s %s" % (svc, op))
    json.dump(body, sys.stdout)


main()
