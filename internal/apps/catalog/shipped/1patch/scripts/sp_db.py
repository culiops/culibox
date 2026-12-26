"""The app's state file: one SQLite database, schema v1. Names follow OSV's where it has one.

Dates are TEXT in ISO 8601. A repository's name is one whatever its case, as it is at GitHub.
repo: one row per repository; status_at is since when it is not ok (or is ok), failing_at since when its reads fail
or are cut (null otherwise), listed_at when its alerts were last read.
alert: what GitHub listed; aliases is JSON; closed_at is set once a whole list no longer holds it.
fix: one row per repository, manifest folder and ecosystem; known is JSON, gen goes up when something new comes.
exploited: the CVEs of the last list of CISA that was accepted. meta: everything else, by name."""
import re
import sqlite3

SCHEMA_VERSION = 1

_TABLES = """
create table if not exists repo(
    repo text collate nocase primary key, status text, status_at text, listed_at text, private integer,
    signs text, asked_id text, asked_signs text, answer text, handled_by text, medium_low integer, failing_at text);
create table if not exists alert(
    repo text collate nocase not null, number integer not null, id text, aliases text, purl text, package text,
    ecosystem text, manifest text, affected text, fixed text, severity text, scope text, epss real,
    first_seen text not null, closed_at text,
    primary key(repo, number));
create table if not exists fix(key text primary key, gen integer not null default 1, known text);
create table if not exists exploited(cve text primary key);
create table if not exists meta(key text primary key, value text not null);
"""


def connect(path):
    """Open the state file. journal_mode DELETE, because the engine checkpoints and copies this one file and a
    -wal file beside it would be lost."""
    conn = sqlite3.connect(path)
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
            raise RuntimeError("the state file's schema version is unreadable (%r); this app knows version %d"
                               % (row[0], SCHEMA_VERSION))
        if int(row[0]) > SCHEMA_VERSION:
            raise RuntimeError("the state is at schema version %s; this app knows version %d" % (row[0], SCHEMA_VERSION))
    conn.executescript("begin;" + _TABLES + "commit;")
    conn.execute("insert or replace into meta(key, value) values ('schema_version', ?)", (str(SCHEMA_VERSION),))
    conn.commit()
