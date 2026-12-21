#!/usr/bin/env python3
"""A fake `aws` for the 1cost tests. It never touches the network.

Env: FAKE_AWS_SCENARIO = a scenario JSON file (made-up data only), FAKE_AWS_LOG =
a file every call's argv is appended to, one JSON list per line. It answers
sts get-caller-identity, ce get-cost-and-usage, ce get-anomalies and ce
get-cost-forecast, and refuses (exit 252) any argv the real app should not send:
a missing --region us-east-1, --output json, --no-paginate, or a filter or
group-by it does not know. Scenario keys (all optional except usage/other):
  account, currency, page_groups, usage [{service,region,billed,effective}],
  other [{record_type,service,billed,effective}], day_overrides {date: {usage, other}},
  oldest_start "YYYY-MM-DD" (an older Start is refused with oldest_stderr), ce_error {from_call, stderr, code},
  anomalies [...], anomalies_error {stderr, code}, forecast {amount, unit},
  forecast_error {stderr, code}, sts_error {stderr, code}
"""
import datetime
import json
import os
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


def cost_answer(sc, opts, ncall):
    spec = sc.get("ce_error")
    if spec and ncall >= spec.get("from_call", 1):
        fail(spec)
    if one(opts, "--granularity") != "DAILY":
        refuse("granularity must be DAILY")
    if opts.get("--metrics") != ["UnblendedCost", "AmortizedCost"]:
        refuse("metrics %r" % opts.get("--metrics"))
    period = dict(p.split("=", 1) for p in one(opts, "--time-period").split(","))
    start, end = day(period["Start"]), day(period["End"])
    if end <= start:
        refuse("empty time period")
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
    if opts.get("--region") != ["us-east-1"]:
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
    else:
        refuse("unknown operation %s %s" % (svc, op))
    json.dump(body, sys.stdout)


main()
