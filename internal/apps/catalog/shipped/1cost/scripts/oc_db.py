"""The app's state file: one SQLite database, schema v1 (the tables' meaning is in the spec's section 10.3).

answers is append-only: one row per answer the person gave, with the verdict the finding held when the answer was
applied (what the person was shown) and its rule. A finding that closes and reopens forgets its answer, this table
does not.

Money is REAL, dates are TEXT in ISO YYYY-MM-DD. In cost_daily, usage rows use
record_type ''; other charges keep the AWS RECORD_TYPE, because Fee and RIFee
both map to Purchase. (usage_daily has no record_type: it holds usage only.)
"""
import re
import sqlite3

SCHEMA_VERSION = 1

_TABLES = """
create table if not exists cost_daily(
    date text not null, provider text not null, account text not null, service text not null,
    region text not null, charge_category text not null, record_type text not null default '',
    billed real not null, effective real not null, currency text not null, fetched_at text not null,
    primary key(date, provider, account, service, region, charge_category, record_type));
create table if not exists fetched_days(
    provider text not null, account text not null, date text not null, query text not null,
    fetched_at text not null,
    primary key(provider, account, date, query));
create table if not exists usage_daily(
    date text not null, provider text not null, account text not null, service text not null,
    region text not null, usage_type text not null, billed real not null, currency text not null,
    primary key(date, provider, account, service, region, usage_type));
create table if not exists provider_anomalies(
    provider text not null, account text not null, anomaly_id text not null, start text, end text,
    impact real, root_causes_json text, seen_at text not null,
    primary key(provider, anomaly_id));
create table if not exists forecasts(
    provider text not null, account text not null, month text not null, as_of text not null,
    mean real not null, currency text not null,
    primary key(provider, account, month, as_of));
create table if not exists findings(
    key text primary key, id text not null unique, rule text not null, provider text not null,
    account text not null, service text not null, region text not null, currency text not null,
    first_seen text not null, last_seen text not null, state text not null default 'open',
    quiet_until text, verdict text, priority text, verified integer, cause text, confidence text,
    recommendation text, reason text, last_answer text, answered_at text);
create table if not exists finding_hits(
    key text not null, period text not null, period_end text not null, observed real,
    baseline real, delta real, reported_at text,
    unique(key, period, period_end));
create table if not exists reports(
    run_id text primary key, period_end text not null, app_version text not null,
    prompt_version text, summary_json text, created_at text not null);
create table if not exists api_ledger(
    month text not null, provider text not null, api text not null, requests integer not null,
    usd real not null,
    primary key(month, provider, api));
create table if not exists data_gaps(
    run_id text not null, need text not null, would_answer text, possible_source text,
    finding_key text);
create table if not exists answers(
    finding_id text not null, answered_at text not null, answer text not null, verdict_shown text,
    rule text not null, run_id text,
    unique(finding_id, answered_at));
create table if not exists meta(key text primary key, value text not null);
"""


def connect(path):
    """Open the state file. Foreign keys on; journal_mode DELETE, because the engine
    checkpoints and copies this one file and a -wal file beside it would be lost."""
    conn = sqlite3.connect(path)
    conn.execute("pragma foreign_keys = on")
    conn.execute("pragma journal_mode = delete")
    return conn


def migrate(conn):
    """Bring the file to SCHEMA_VERSION. Safe to run again, and on a zero-byte file.

    A file written by a newer app is refused, not downgraded."""
    row = None
    if conn.execute("select 1 from sqlite_master where type = 'table' and name = 'meta'").fetchone():
        row = conn.execute("select value from meta where key = 'schema_version'").fetchone()
    if row is not None:
        if not re.fullmatch(r"[0-9]+", row[0]) or int(row[0]) < 1:
            raise RuntimeError("the state file's schema version is unreadable (%r); this app knows version %d" % (row[0], SCHEMA_VERSION))
        if int(row[0]) > SCHEMA_VERSION:
            raise RuntimeError("the state is at schema version %s; this app knows version %d" % (row[0], SCHEMA_VERSION))
    conn.executescript("begin;" + _TABLES + "commit;")
    conn.execute("insert or replace into meta(key, value) values ('schema_version', ?)", (str(SCHEMA_VERSION),))
    conn.commit()
