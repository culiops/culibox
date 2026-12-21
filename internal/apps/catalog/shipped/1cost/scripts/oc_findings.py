"""A finding's life across weeks: feedback in, one row per key, one hit per week, closing and reopening.

A finding is identified by its key. Its id is make_id(key, first_seen), so a finding that closed and came back
has a new id and an old answer never lands on it. Every date here is the run's period end (what fetch reported
as complete), never the clock.

States: open (new), real, planned, false_alarm, closed. planned and false_alarm quiet a finding until
quiet_until (28 days after the answer); real clears that. A finding is quiet while quiet_until > period_end.
"""
import datetime

import oc_rules

QUIET_DAYS = 28
CLOSE_AFTER_DAYS = 28
ANSWERS = ("real", "planned", "false_alarm")
PERIOD = "week"
# What a reopened finding forgets: it is a new finding, so no old verdict or answer may speak for it.
_FORGOTTEN = ("verdict", "priority", "verified", "cause", "confidence", "recommendation", "reason",
              "last_answer", "answered_at", "quiet_until")


def parse_at(text):
    """An RFC 3339 time as an aware UTC datetime; None when it is not one. A time without an offset is UTC."""
    if not isinstance(text, str):
        return None
    try:
        at = datetime.datetime.fromisoformat(text)
    except ValueError:
        return None
    if at.tzinfo is None:
        return at.replace(tzinfo=datetime.timezone.utc)
    return at.astimezone(datetime.timezone.utc)


def _newest_answers(answers):
    """The newest valid answer for each finding id, as (at, text, id, answer); unknown values and ids are dropped."""
    newest = {}
    for a in answers:
        if not isinstance(a, dict) or not isinstance(a.get("finding_id"), str) or a.get("answer") not in ANSWERS:
            continue
        at = parse_at(a.get("at"))
        if at is None:
            continue
        if a["finding_id"] not in newest or at >= newest[a["finding_id"]][0]:
            newest[a["finding_id"]] = (at, a["at"], a["finding_id"], a["answer"])
    return list(newest.values())


def _valid_answers(answers):
    """Every answer that names a finding id, a known value and a time, as (at, text, id, answer), oldest first."""
    out = []
    for a in answers:
        if not isinstance(a, dict) or not isinstance(a.get("finding_id"), str) or a.get("answer") not in ANSWERS:
            continue
        at = parse_at(a.get("at"))
        if at is not None:
            out.append((at, a["at"], a["finding_id"], a["answer"], a.get("run_id") if isinstance(a.get("run_id"), str) else None))
    return sorted(out, key=lambda t: t[0])


def keep_answers(conn, answers):
    """Append every answer to the answers table with the verdict its finding holds now, which is the one the person was
    shown: the rules and the report of this run have not rewritten it yet. An answer already kept (same finding id and
    time) is left as it was. An id that names no finding leaves nothing. Call this before record_hits."""
    for _at, text, fid, value, run_id in _valid_answers(answers):
        row = conn.execute("select rule, verdict from findings where id = ?", (fid,)).fetchone()
        if row is not None:
            conn.execute("insert or ignore into answers(finding_id, answered_at, answer, verdict_shown, rule, run_id)"
                         " values (?, ?, ?, ?, ?, ?)", (fid, text, value, row[1], row[0], run_id))


def apply_feedback(conn, answers):
    """Apply the newest answer of each finding id, only when it is newer than the one stored. Returns the count.

    An id that names no finding, or a closed one, is ignored. real sets state real and clears quiet_until;
    planned and false_alarm set that state and quiet_until = the answer's UTC date + 28 days."""
    keep_answers(conn, answers)
    applied = 0
    for at, text, fid, value in _newest_answers(answers):
        row = conn.execute("select state, answered_at from findings where id = ?", (fid,)).fetchone()
        if row is None or row[0] == "closed":
            continue
        stored = parse_at(row[1])
        if stored is not None and at <= stored:
            continue
        quiet = None if value == "real" else (at.date() + datetime.timedelta(days=QUIET_DAYS)).isoformat()
        conn.execute("update findings set state = ?, quiet_until = ?, last_answer = ?, answered_at = ? where id = ?",
                     (value, quiet, value, text, fid))
        applied += 1
    return applied


def is_quiet(quiet_until, period_end):
    return bool(quiet_until) and quiet_until > period_end.isoformat()


def _stale_before(period_end):
    return (period_end - datetime.timedelta(days=CLOSE_AFTER_DAYS)).isoformat()


def _live(row, period_end):
    """A row that still speaks for its key: not closed, and seen within the last 28 days. (A run that was skipped
    for weeks never got to close it; a key that fires again after that is a new finding all the same.)"""
    return row is not None and row["state"] != "closed" and row["last_seen"] >= _stale_before(period_end)


def _row(conn, key):
    cur = conn.execute("select * from findings where key = ?", (key,))
    got = cur.fetchone()
    return None if got is None else dict(zip([d[0] for d in cur.description], got))


def map_candidates(conn, cands, period_end):
    """Put each candidate's identity from its findings row, before anything is written: a live finding keeps its
    id and first_seen (and shows its state, quiet_until and last answer); a new, closed or stale key is a new
    finding with first_seen = period_end. Sets id, first_seen, state, quiet_until, last_answer, answered_at."""
    for c in cands:
        row = _row(conn, c["key"])
        if _live(row, period_end):
            c.update(id=row["id"], first_seen=row["first_seen"], state=row["state"], quiet_until=row["quiet_until"],
                     last_answer=row["last_answer"], answered_at=row["answered_at"])
        else:
            c.update(id=oc_rules.make_id(c["key"], period_end.isoformat()), first_seen=period_end.isoformat(),
                     state="open", quiet_until=None, last_answer=None, answered_at=None)


def _insert(conn, c, pe):
    conn.execute(
        "insert into findings(key, id, rule, provider, account, service, region, currency, first_seen, last_seen, state)"
        " values (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 'open')",
        (c["key"], oc_rules.make_id(c["key"], pe), c["rule"], c["provider"], c["account"], c["service"], c["region"],
         c["currency"], pe, pe))


def _reopen(conn, c, pe):
    sets = ", ".join("%s = NULL" % col for col in _FORGOTTEN)
    conn.execute("update findings set id = ?, first_seen = ?, last_seen = ?, state = 'open', " + sets + " where key = ?",
                 (oc_rules.make_id(c["key"], pe), pe, pe, c["key"]))


def record_hits(conn, cands, period_end):
    """Upsert one findings row per candidate and one finding_hits row per (key, week, period_end), then close
    the findings that have not fired for 28 days. A second call for the same period changes nothing."""
    pe = period_end.isoformat()
    for c in cands:
        row = _row(conn, c["key"])
        if row is None:
            _insert(conn, c, pe)
        elif not _live(row, period_end):
            _reopen(conn, c, pe)
        elif row["last_seen"] < pe:
            conn.execute("update findings set last_seen = ? where key = ?", (pe, c["key"]))
        conn.execute(
            "insert into finding_hits(key, period, period_end, observed, baseline, delta) values (?, ?, ?, ?, ?, ?)"
            " on conflict(key, period, period_end) do update set"
            " observed = excluded.observed, baseline = excluded.baseline, delta = excluded.delta",
            (c["key"], PERIOD, pe, c["observed"], c["baseline"], c["delta"]))
    close_stale(conn, period_end)


def close_stale(conn, period_end):
    """Close the findings (not closed already) whose last_seen is before period_end - 28 days."""
    conn.execute("update findings set state = 'closed' where state != 'closed' and last_seen < ?",
                 (_stale_before(period_end),))


STREAK_GAP_DAYS = 13  # hits at most this far apart are one streak: a weekly run, give or take an off-cycle run


def week_of_finding(conn, key, period_end):
    """Which week of its current streak the finding is in at period_end; 0 when it has no hit at period_end.

    A streak is a run of hits whose consecutive period ends are at most 13 days apart (ruling R27), so a Run now on
    another weekday or a catch-up run a day late does not restart the count, and a missed week (14 days) does.
    Week N = (period_end - the streak's first period end) // 7 + 1."""
    ends = [datetime.date.fromisoformat(pe) for (pe,) in conn.execute(
        "select period_end from finding_hits where key = ? and period = ? and period_end <= ?"
        " order by period_end desc", (key, PERIOD, period_end.isoformat()))]
    if not ends or ends[0] != period_end:
        return 0
    start = period_end
    for pe in ends[1:]:
        if (start - pe).days > STREAK_GAP_DAYS:
            break
        start = pe
    return (period_end - start).days // 7 + 1
