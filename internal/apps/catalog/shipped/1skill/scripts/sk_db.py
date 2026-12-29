"""The app's state file: one SQLite database, schema v1. Times are TEXT, "YYYY-MM-DDTHH:MM:SSZ", "" for none.

A look is a skill on one side (tier "host" or "box"). The two sides never meet: every table of a look has the tier
in its key, and the foreign keys carry it, so a box line cannot be joined to a Host lesson, nor a box edit.

meta: the schema version, and for each skill and side the time of the newest line dropped over the cap, and
  whether a changed text sent a suggestion back and its look was not chosen since; for each edit that was offered,
  whose the skill was and the sha of the text, as it was last offered. For "What happened since" and what goes with
  it: for a suggestion whose words were not in the skill, when that was last read; for one the person took back,
  when; for each skill and side the time of the newest message dropped over the cap before any look read it; for a
  lesson, when a look last may have missed something said of it; and since when that is kept. For each skill and
  side how many looks in a row had not all of its records, because the time for reading ran out. For each suggestion
  that was closed and that no report has said yet, whether its lesson went back for new words ("1"); and for a lesson
  how often it did since it was last said.
skill: the picked skills as of today: the sha of today's text ("" when it was not read), whose it is, and whether
  a box can write its file, or has. A skill no longer picked stays, with picked 0.
skill_file: CuliBox's digest of the bytes of each skill's file of today, as it came.
text: the versions of a skill, by sha. body is the whole SKILL.md for a version that was today's on some day, ""
  for one only a run named.
rule: the project's rules files of today, each with the same mark as a skill.
lesson: pending = 1 while it was said and not yet judged by `suggest`, so one that has to wait is not lost.
edit: target is "" for words of the skill itself, else the name of the rules file the words are a rule for.
  base_sha is the text the words were made from, and once offered the text they were last tried on.
change: a suggestion whose words are in the skill: since when, and the sha of the text before.
look: when a look was last chosen and last ended, how often it was chosen since it ended, and whether it is
  stopped.
run, line, note: what happened and what was said. covered = 1 once a look that ended has read it.
evidence: why a lesson is one. edit: what `check` and `report` make of it.
app_run: what one run of the app decided, by name; only the current run's rows are kept.

What grows, and why it stays small: line and note hold what a person said and go after 90 days unless an open
suggestion uses them; run is one short row for a use of a watched skill (some hundreds a month); a text row stays
while it has a body (the newest 10 versions that were today's) or a stored run names it; lesson, evidence and edit
are a few rows a look, and evidence goes with its line or note. Records a box invents are capped at 5,000 lines and
5,000 runs for one skill and side."""
import hashlib
import json
import re
import sqlite3

import sk_rules

SCHEMA_VERSION = 1
HOST, BOX = "host", "box"
SIDES = {HOST: "Host", BOX: "boxes"}  # as the person reads them

# The states of an edit. An open one can still be offered, or is.
NEW, OFFERED, NO_EFFECT, WORSE = "new", "offered", "no_effect", "worse"
FOLDED, WITHDRAWN, ANSWERED = "folded", "withdrawn", "answered"
OPEN_STATES = (NEW, OFFERED, NO_EFFECT, WORSE)
_OPEN = "('new', 'offered', 'no_effect', 'worse')"

# Why `check` folded an edit that can never be tried: until a report has said it, and after.
TOO_LONG, TOO_LONG_SAID = "too long to be tried", "too long to be tried, and said"

# The person's answers on a finding. CuliBox answers "later" too when the person takes a written edit back.
USED, NOT_USEFUL, LATER, GO_ON = "used", "no", "later", "go_on"

# Why an open suggestion was closed by `collect`. Those in NOT_UNUSED do not count towards stopping a look: the
# person took it without saying so, or may have, or changed the skill, which is no word about the suggestion.
SKILL_CHANGED = "the skill changed since"
IN_SKILL = "its words are in the skill now"
IN_RULES = "its words are in the project's rules now"
PART_IN_SKILL = "part of it is in the skill now"
WORDS_GONE = "the words it wanted to change are gone"  # taken or not cannot be told
# The text it was made from is no longer kept: what it adds may always have been there.
WORDS_THERE = "its words are there, but whether it was taken cannot be told"
NOT_UNUSED = (SKILL_CHANGED, IN_SKILL, IN_RULES, PART_IN_SKILL, WORDS_GONE, WORDS_THERE)

_TIER = "tier text not null check(tier in ('host', 'box'))"

# A suggestion made, or written again, while a box can write the skill or a rules file says so for good: the
# report must not depend on the mark still being there. The database does it, so no step can forget to.
_MARK_BOX_TEXT = """update edit set box_text = 1 where tier = new.tier and id = new.id and (
    exists(select 1 from rule where box_may_write = 1) or exists(select 1 from lesson l
        join skill s on s.name = l.skill where l.tier = new.tier and l.id = new.lesson and s.box_may_write = 1))"""

_TABLES = """
create table if not exists meta(key text primary key, value text not null);
create table if not exists app_run(run_id text not null, key text not null, value text not null,
    primary key(run_id, key));
create table if not exists skill(
    name text primary key, sha text not null default '', whose text not null default '',
    picked integer not null default 0, box_may_write integer not null default 0);
create table if not exists text(sha text not null, skill text not null, first_seen text not null,
    body text not null default '', primary key(skill, sha));
create table if not exists rule(n integer primary key, name text not null, body text not null,
    box_may_write integer not null default 0);
create table if not exists skill_file(name text primary key, sha text not null default '');
create table if not exists look(skill text not null, {tier}, last_look text not null default '',
    last_chosen text not null default '', unfinished integer not null default 0,
    stopped text not null default '', went_on text not null default '',
    primary key(skill, tier));
create table if not exists run(
    {tier}, id text not null, skill text not null, session text not null default '',
    start text not null default '', text_sha text not null default '', messages integer not null default 0,
    interrupts integer not null default 0, refused integer not null default 0,
    left_out integer not null default 0, unread integer not null default 0, covered integer not null default 0,
    primary key(tier, id));
create index if not exists run_of_look on run(skill, tier, covered);
create index if not exists run_of_text on run(skill, text_sha);
create table if not exists line(
    {tier}, id text not null, run text not null, how text not null, before text not null, text text not null,
    at text not null, mark text not null default '', covered integer not null default 0,
    primary key(tier, id), foreign key(tier, run) references run(tier, id) on delete cascade);
create index if not exists line_of_run on line(tier, run);
create table if not exists note(
    {tier}, id text not null, name text not null, sha text not null, skill text not null, session text not null,
    text text not null, first_seen text not null, covered integer not null default 0,
    primary key(tier, id), unique(tier, skill, name, sha));
create index if not exists note_of_look on note(skill, tier, covered);
create table if not exists lesson(
    {tier}, id text not null, skill text not null, lesson text not null, expected text not null,
    first_seen text not null, pending integer not null default 0, primary key(tier, id));
create index if not exists lesson_of_look on lesson(skill, tier);
create table if not exists evidence(
    {tier}, lesson text not null, line text, note text, quote text not null, how text not null,
    session text not null,
    check((line is null) <> (note is null)),
    foreign key(tier, lesson) references lesson(tier, id) on delete cascade,
    foreign key(tier, line) references line(tier, id) on delete cascade,
    foreign key(tier, note) references note(tier, id) on delete cascade);
create unique index if not exists evidence_once on evidence(tier, lesson, ifnull(line, ''), ifnull(note, ''), quote);
create index if not exists evidence_of_line on evidence(tier, line);
create index if not exists evidence_of_note on evidence(tier, note);
create table if not exists edit(
    {tier}, id text not null, lesson text not null, changes_json text not null, base_sha text not null,
    state text not null check(state in
        ('new', 'offered', 'no_effect', 'worse', 'folded', 'withdrawn', 'answered')),
    tries integer not null default 0, rewrites integer not null default 0 check(rewrites in (0, 1)),
    tries_json text not null default '', failed_answer text not null default '',
    marks_json text not null default '', conflict text not null default '', offered_at text not null default '',
    answer text not null default '', answered_at text not null default '', why text not null default '',
    box_text integer not null default 0 check(box_text in (0, 1)),
    target text not null default '', was_json text not null default '',
    primary key(tier, id), foreign key(tier, lesson) references lesson(tier, id));
create index if not exists edit_of_lesson on edit(tier, lesson);
create table if not exists change(
    {tier}, edit text not null, at text not null, old_sha text not null,
    primary key(tier, edit), foreign key(tier, edit) references edit(tier, id));
create trigger if not exists edit_made after insert on edit begin {mark_box_text}; end;
create trigger if not exists edit_remade after update of changes_json on edit begin {mark_box_text}; end;
create trigger if not exists edit_reopened after update of state, base_sha on edit
    when (new.state = 'new' and old.state <> 'new') or new.base_sha <> old.base_sha begin {mark_box_text}; end;
create trigger if not exists edit_kept before insert on edit
    when exists(select 1 from edit where tier = new.tier and id = new.id and box_text = 1)
    begin select raise(abort, 'a marked edit is never written over'); end;
""".format(tier=_TIER, mark_box_text=_MARK_BOX_TEXT)


def connect(path):
    """Open the state file. journal_mode DELETE, because the engine checkpoints and copies this one file and a
    -wal file beside it would be lost."""
    conn = sqlite3.connect(path)
    conn.row_factory = sqlite3.Row
    conn.execute("pragma journal_mode = delete")
    conn.execute("pragma foreign_keys = on")
    return conn


def migrate(conn):
    """Bring the file to SCHEMA_VERSION. Safe to run again, and on a zero-byte file.

    A file written by a newer app is refused, not downgraded."""
    row = None
    if conn.execute("select 1 from sqlite_master where type = 'table' and name = 'meta'").fetchone():
        row = conn.execute("select value from meta where key = 'schema_version'").fetchone()
    if row is not None:
        if not re.fullmatch(r"[0-9]+", row[0]) or int(row[0]) < 1:
            raise RuntimeError("the state file's schema version is unreadable")
        if int(row[0]) > SCHEMA_VERSION:
            raise RuntimeError("the state is at a newer schema version than this app knows (%d)" % SCHEMA_VERSION)
    conn.executescript("begin;" + _TABLES + "commit;")
    conn.execute("insert or replace into meta(key, value) values ('schema_version', ?)", (str(SCHEMA_VERSION),))
    conn.commit()


def new_id(prefix, *parts):
    """An id from what a thing is, so that writing it twice writes one row: prefix + 16 hex. A note, a lesson and
    an edit start with their tier, and an edit's id is its finding's id."""
    return prefix + hashlib.sha256("\0".join(parts).encode("utf-8")).hexdigest()[:16]


# What a run of the app decided.

def get_value(conn, app_run, key, default=None):
    row = conn.execute("select value from app_run where run_id = ? and key = ?", (app_run, key)).fetchone()
    return default if row is None else json.loads(row[0])


def set_value(conn, app_run, key, value):
    conn.execute("insert into app_run(run_id, key, value) values (?, ?, ?) "
                 "on conflict(run_id, key) do update set value = excluded.value",
                 (app_run, key, json.dumps(value)))


def chosen(conn, app_run):
    """What `collect` chose in this run: {"due": 0 or 1, "skill", "tier"}; None before it ran."""
    return get_value(conn, app_run, "look")


def given(conn, app_run):
    """The ids `collect` put in the words files of this run: {"lines": [...], "notes": [...]}, the only ones `read`
    could have seen."""
    return get_value(conn, app_run, "given", {"lines": [], "notes": []})


def say(conn, app_run, line):
    """Add a line for the report of this run, once."""
    lines = remarks(conn, app_run)
    if line not in lines:
        set_value(conn, app_run, "remarks", lines + [line])


def remarks(conn, app_run):
    return get_value(conn, app_run, "remarks", [])


# Today.

def today_text(conn, name):
    """Today's SKILL.md, header included; "" when it was not read."""
    row = conn.execute("select t.body from skill s join text t on t.skill = s.name and t.sha = s.sha "
                       "where s.name = ? and s.sha <> ''", (name,)).fetchone()
    return row[0] if row else ""


def kept_text(conn, name, sha):
    """A version of a skill's SKILL.md; None when its text is not kept."""
    row = conn.execute("select body from text where skill = ? and sha = ?", (name, sha)).fetchone()
    return row[0] if row and row[0] else None


def rules(conn):
    """The project's rules files: rows (name, body)."""
    return conn.execute("select name, body from rule order by n").fetchall()


def box_may_write(conn, skill):
    """Whether today's text of the skill, or ANY rules file, is one a box can write or has written. A suggestion
    made then carries the line about it: edit.box_text, which the database sets, and mark_shown for one shown then."""
    return bool(conn.execute("select exists(select 1 from rule where box_may_write = 1) or "
                             "exists(select 1 from skill where name = ? and box_may_write = 1)", (skill,)).fetchone()[0])


def mark_shown(conn):
    """Before a report shows an edit: every edit of a picked skill that a box_may_write today has the line about it
    from now on, however clean the text it was made from."""
    for row in conn.execute("select name from skill where picked = 1").fetchall():
        if box_may_write(conn, row["name"]):
            conn.execute("update edit set box_text = 1 where exists(select 1 from lesson l where l.tier = edit.tier "
                         "and l.id = edit.lesson and l.skill = ?)", (row["name"],))


# One side of one skill. A box's records are never in an answer for "host", nor the other way round.

def new_runs(conn, skill, tier):
    return conn.execute("select count(*) from run where skill = ? and tier = ? and covered = 0",
                        (skill, tier)).fetchone()[0]


def new_lines(conn, skill, tier):
    """The lines no ended look has read: the newest run first, its lines in the order they were said."""
    return conn.execute(
        "select l.id, l.run, l.how, l.before, l.text, l.at from line l join run r on r.tier = l.tier and r.id = l.run "
        "where r.skill = ? and l.tier = ? and l.covered = 0 order by r.start desc, r.id, l.rowid",
        (skill, tier)).fetchall()


def new_notes(conn, skill, tier):
    """The notes no ended look has read, the newest first."""
    return conn.execute("select id, session, text from note where skill = ? and tier = ? and covered = 0 "
                        "order by first_seen desc, rowid", (skill, tier)).fetchall()


def lessons(conn, skill, tier):
    """The lessons of this skill on this side, the newest first."""
    return conn.execute("select id, lesson, expected from lesson where skill = ? and tier = ? "
                        "order by first_seen desc, rowid desc", (skill, tier)).fetchall()


def unanswered(conn, app_run):
    """Whether an agent step of this run that had something to do gave no answer: the look did not get to its end."""
    return bool(get_value(conn, app_run, "unread") or get_value(conn, app_run, "unjudged"))


# Lessons and what they rest on.

def lesson(conn, tier, lesson_id):
    return conn.execute("select * from lesson where tier = ? and id = ?", (tier, lesson_id)).fetchone()


def evidence(conn, tier, lesson_id):
    """Why a lesson is one, the newest first. A row is a message (line: its words, how it was sent, when, and when its
    run started) or a saved note (note: its whole text); quote is the person's words of a message, "" for a note."""
    return conn.execute(
        "select v.line, v.note, v.quote, v.how, v.session, l.before, l.text, l.at, r.start, n.text as note_text "
        "from evidence v left join line l on l.tier = v.tier and l.id = v.line "
        "left join run r on r.tier = l.tier and r.id = l.run "
        "left join note n on n.tier = v.tier and n.id = v.note "
        "where v.tier = ? and v.lesson = ? order by l.at desc, v.rowid", (tier, lesson_id)).fetchall()


def set_pending(conn, tier, lesson_id, pending):
    conn.execute("update lesson set pending = ? where tier = ? and id = ?", (1 if pending else 0, tier, lesson_id))


def lesson_edits(conn, tier, lesson_id):
    return conn.execute("select * from edit where tier = ? and lesson = ? order by rowid", (tier, lesson_id)).fetchall()


def mark_missed(conn, tier, lesson_id, now):
    """Keep that a look may have missed something said of a lesson: `read` was not given it, or not all `read` said of
    it was kept. "What happened since" then cannot say that it was not seen. No such lesson, nothing kept."""
    conn.execute("insert or replace into meta(key, value) select 'missed ' || tier || ' ' || id, ? from lesson "
                 "where tier = ? and id = ?", (now, tier, lesson_id))


def missed_at(conn, tier, lesson_id):
    """When a look last may have missed something said of the lesson; "" for never."""
    row = conn.execute("select value from meta where key = ?", ("missed %s %s" % (tier, lesson_id),)).fetchone()
    return row[0] if row else ""


def rules_target(conn):
    """The rules file a new rule is for: the one with the most text, the later of two as long; "" with none. One that
    only points at the other stays out so."""
    row = conn.execute("select name from rule order by length(body) desc, n desc limit 1").fetchone()
    return row[0] if row else ""


# Edits.

_EDITS = ("select e.*, l.skill, l.lesson as lesson_text, l.expected from edit e "
          "join lesson l on l.tier = e.tier and l.id = e.lesson ")


def edit_row(conn, tier, edit_id):
    """One edit with its lesson's skill and words, as open_edits gives them; None when there is none."""
    return conn.execute(_EDITS + "where e.tier = ? and e.id = ?", (tier, edit_id)).fetchone()


def open_edits(conn, skill, tier=None):
    """The open suggestions of a skill, on one side or (tier None, to count or close them) on both."""
    return conn.execute(_EDITS + "where l.skill = ? and e.state in %s and (? is null or e.tier = ?) order by e.rowid"
                        % _OPEN, (skill, tier, tier)).fetchall()


def held_places(conn, skill, tier):
    """The open suggestions that take a place (sk_rules.MAX_OPEN) from a look on this side. A Host look counts the
    Host's alone, so that what boxes say never keeps the Host from a suggestion; a box look counts both."""
    return open_edits(conn, skill, HOST if tier == HOST else None)


def shown_edits(conn):
    """Every open suggestion of a picked skill, for the report. Those of a skill no longer picked are kept, and not
    shown. Each row has its tier: never put the two under one heading without it."""
    return conn.execute(_EDITS + "join skill s on s.name = l.skill where s.picked = 1 and e.state in %s "
                        "order by l.skill, e.tier desc, e.rowid" % _OPEN).fetchall()


def shown_once(conn, skill):
    """The edits of a skill's own words that were offered at some time, open or not, on both sides."""
    return conn.execute(_EDITS + "where l.skill = ? and e.target = '' and e.offered_at <> '' order by e.rowid",
                        (skill,)).fetchall()


def rework(conn, skill, tier):
    """The edits to write again: they changed nothing, or made things worse, and were not rewritten yet."""
    return [e for e in open_edits(conn, skill, tier)
            if e["state"] in (NO_EFFECT, WORSE) and e["rewrites"] < sk_rules.MAX_REWRITES]


def untested(conn, skill, tier):
    """The edits still to be tried."""
    return [e for e in open_edits(conn, skill, tier) if e["state"] == NEW and e["tries"] < sk_rules.MAX_TRIES]


def _closed(row):
    """Why an edit is closed for good, "" when it may be open: the person's answer, or "folded"."""
    return row["answer"] or FOLDED if row["state"] in (ANSWERED, FOLDED) else ""


def _mark(conn, tier, edit_id, box_text):
    if box_text:
        conn.execute("update edit set box_text = 1 where tier = ? and id = ?", (tier, edit_id))


def write_edit(conn, tier, lesson_id, changes, base_sha, marks=(), conflict="", rewrite="", target="", box_text=False):
    """The one way an edit is written: no step inserts or updates its words itself, and never `or replace`. changes
    is [{"old", "new"}]; rewrite is the id of the edit these words replace; target is the rules file the words are a
    rule for, "" for words of the skill.

    This function does not count rewrites: MAX_REWRITES is enforced by rework(), so only an edit of rework() may be
    passed as rewrite.

    Returns (the edit's id, why it was not opened): "" when it is open now, else "no" or "used" (the person answered
    it), "folded", "rewritten" (these are words that failed and were replaced), or for a rewrite "there" (another
    edit of the lesson has these words). Nothing is changed then. The database sets box_text, on the insert and on
    every write of changes_json; box_text says whoever wrote the words was given marked ones, and sets it too."""
    words = json.dumps([{"old": c["old"], "new": c["new"]} for c in changes])
    edit_id = rewrite or new_id("e", tier, lesson_id, words)
    # By its words before its id: a rewritten row keeps its first id.
    row = conn.execute("select id, state, answer, changes_json from edit where tier = ? and lesson = ? and "
                       "(id = ? or (? = '' and changes_json = ?)) order by changes_json <> ?",
                       (tier, lesson_id, edit_id, rewrite, words, words)).fetchone()
    values = (words, base_sha, json.dumps(list(marks)), conflict, target)
    if rewrite:  # not a way around an answer: the new words may be another edit's
        other = conn.execute("select id, state, answer from edit where tier = ? and lesson = ? and changes_json = ? "
                             "and id <> ?", (tier, lesson_id, words, rewrite)).fetchone()
        if other is not None:
            return other["id"], _closed(other) or "there"
    if row is None:
        if rewrite:
            raise ValueError("no edit to rewrite")
        conn.execute("insert into edit(tier, id, lesson, changes_json, base_sha, marks_json, conflict, target, state) "
                     "values (?, ?, ?, ?, ?, ?, ?, ?, 'new')", (tier, edit_id, lesson_id) + values)
        _mark(conn, tier, edit_id, box_text)
        return edit_id, ""
    if _closed(row):
        return row["id"], _closed(row)
    if not rewrite and row["changes_json"] != words:
        return row["id"], "rewritten"
    conn.execute("update edit set changes_json = ?, base_sha = ?, marks_json = ?, conflict = ?, target = ? "
                 "where tier = ? and id = ?", values + (tier, row["id"]))
    _mark(conn, tier, row["id"], box_text)
    if rewrite and row["changes_json"] != words:  # the words that failed stay known
        conn.execute("update edit set was_json = ? where tier = ? and id = ?", (row["changes_json"], tier, row["id"]))
    if rewrite or row["state"] == WITHDRAWN:
        conn.execute("update edit set state = 'new', tries = 0, tries_json = '', why = '', rewrites = max(rewrites, ?) "
                     "where tier = ? and id = ?", (1 if rewrite else 0, tier, row["id"]))
    return row["id"], ""


def changes(edit):
    """[{"old", "new"}] of an edit's row; ValueError when it holds anything else."""
    found = json.loads(edit["changes_json"])
    if not isinstance(found, list) or not all(
            isinstance(c, dict) and isinstance(c.get("old"), str) and isinstance(c.get("new"), str) for c in found):
        raise ValueError("not a list of changes")
    return found


def set_tried(conn, tier, edit_id, state, tries, tries_json="", failed_answer=""):
    """What a test made of an edit. Its words are not touched."""
    conn.execute("update edit set state = ?, tries = ?, tries_json = ?, "
                 "failed_answer = case ? when '' then failed_answer else ? end where tier = ? and id = ?",
                 (state, tries, tries_json, failed_answer, failed_answer, tier, edit_id))


def fold_too_long(conn, tier, edit_id):
    """Set aside an edit that can never be tried. Its words are not touched."""
    conn.execute("update edit set state = ?, why = ? where tier = ? and id = ?", (FOLDED, TOO_LONG, tier, edit_id))


def say_too_long(conn):
    """[{"id", "tier", "skill"}] of the edits folded as too long that no report has said yet, marked as said. The mark
    stands only when the report is written: a step commits at its end."""
    rows = conn.execute(_EDITS + "where e.state = ? and e.why = ? order by e.rowid", (FOLDED, TOO_LONG)).fetchall()
    conn.executemany("update edit set why = ? where tier = ? and id = ?",
                     [(TOO_LONG_SAID, r["tier"], r["id"]) for r in rows])
    return [{"id": r["id"], "tier": r["tier"], "skill": r["skill"]} for r in rows]


def close_edit(conn, tier, edit_id, why):
    """Close an open edit that today's files have overtaken, to be said by the next report. When the skill changed and
    nothing of the edit came into it, its lesson waits for words again: they are then written for today's text. Not
    when it has another open edit, nor more than MAX_REOPENED times."""
    conn.execute("update edit set state = ?, why = ? where tier = ? and id = ?", (WITHDRAWN, why, tier, edit_id))
    lesson_id = conn.execute("select lesson from edit where tier = ? and id = ?", (tier, edit_id)).fetchone()[0]
    key = _reopened_key(tier, lesson_id)
    row = conn.execute("select value from meta where key = ?", (key,)).fetchone()
    times = int(row[0]) if row else 0
    again = why == SKILL_CHANGED and times < sk_rules.MAX_REOPENED and not any(
        e["state"] in OPEN_STATES for e in lesson_edits(conn, tier, lesson_id))
    if again:
        set_pending(conn, tier, lesson_id, True)
        conn.execute("insert or replace into meta(key, value) values (?, ?)", (key, str(times + 1)))
    conn.execute("insert or replace into meta(key, value) values (?, ?)",
                 ("closed %s %s" % (tier, edit_id), "1" if again else ""))


def _reopened_key(tier, lesson_id):
    return "reopened %s %s" % (tier, lesson_id)


def said_anew(conn, tier, lesson_id):
    """The person said the lesson again: close_edit counts from the start."""
    conn.execute("delete from meta where key = ?", (_reopened_key(tier, lesson_id),))


def say_closed(conn):
    """[{"id", "tier", "again"}] of the closed edits that no report has said yet, marked as said: as say_too_long;
    again says that the lesson went back for new words. One that was opened again since is not among them, nor one
    whose words are in the skill: "What happened since" tells of it."""
    rows = conn.execute(_EDITS + "join meta m on m.key = 'closed ' || e.tier || ' ' || e.id where e.state = ? and not "
                        "exists(select 1 from change c where c.tier = e.tier and c.edit = e.id) order by e.rowid",
                        (WITHDRAWN,)).fetchall()
    again = {r[0].split(" ")[2] for r in conn.execute("select key from meta where key like 'closed %' and value = '1'")}
    conn.execute("delete from meta where key like 'closed %'")
    return [{"id": r["id"], "tier": r["tier"], "again": r["id"] in again} for r in rows]


def _offered_key(tier, edit_id):
    return "offered %s %s" % (tier, edit_id)


def offered_on(conn, tier, edit_id):
    """(whose, sha) of the skill as the edit was last tried on it and offered; None when that is not known."""
    row = conn.execute("select value from meta where key = ?", (_offered_key(tier, edit_id),)).fetchone()
    return None if row is None else tuple(row[0].split(" ", 1))


def offer(conn, tier, edit_id, now):
    """Mark an edit as shown to the person. The first time is what counts for stopping a look. It was tried on
    today's text, which from now on is its base."""
    conn.execute("update edit set state = 'offered', offered_at = case offered_at when '' then ? else offered_at end, "
                 "base_sha = coalesce((select s.sha from skill s join lesson l on l.skill = s.name "
                 "where l.tier = edit.tier and l.id = edit.lesson and s.sha <> ''), base_sha) "
                 "where tier = ? and id = ?", (now, tier, edit_id))
    conn.execute("insert or replace into meta(key, value) select ?, s.whose || ' ' || s.sha from skill s "
                 "join lesson l on l.skill = s.name join edit e on e.tier = l.tier and e.lesson = l.id "
                 "where e.tier = ? and e.id = ?", (_offered_key(tier, edit_id), tier, edit_id))


def keep_offered_on(conn, tier, edit_id, sha):
    """Before an offered edit is sent back to be tried: the text its test was made on, when offer() has not kept it."""
    conn.execute("insert or ignore into meta(key, value) values (?, ?)", (_offered_key(tier, edit_id), " " + sha))


def offer_again(conn, tier, edit_id, tries):
    """Offer once more an edit that was sent back and could not be tried: with the test it has, on that text."""
    conn.execute("update edit set state = 'offered', tries = ?, base_sha = ? where tier = ? and id = ?",
                 (tries, offered_on(conn, tier, edit_id)[1], tier, edit_id))


def apply_answers(conn, answers):
    """Used it / Not useful answer a suggestion, a later one replaces an earlier one. Later opens again one that was
    used, and changes nothing else. answers is sk_io.read_feedback()."""
    for finding, (answer, at) in answers.items():
        if answer in (USED, NOT_USEFUL):
            conn.execute("update edit set state = 'answered', answer = ?, answered_at = ?, why = '' "
                         "where id = ? and (answer = '' or answered_at < ?)", (answer, at, finding, at))
        elif answer == LATER:
            # CuliBox holds one answer a suggestion: a "later" not older than the "used" kept here has replaced it.
            # That it was taken back is kept: a text without its words is then one the person clicked for.
            taken_back = "where id = ? and answer = ? and answered_at <= ?"
            conn.execute("insert or replace into meta(key, value) select 'undone ' || tier || ' ' || id, ? from edit "
                         + taken_back, (at, finding, USED, at))
            conn.execute("update edit set state = 'offered', answer = '', answered_at = '' " + taken_back,
                         (finding, USED, at))


# Stopping a look whose suggestions are not used.

def stopped_id(name, tier, stopped):
    """The id of the finding that says a skill's look on one side is stopped. Each stop has its own, so that an old
    "go on", which stays in the answers, does not end a later one."""
    return new_id("stopped-%s-" % tier, name, tier, stopped)


def stopped_skills(conn):
    """[(skill, tier, its finding's id)] of the stopped looks of the picked skills, one for each side."""
    rows = conn.execute("select l.skill, l.tier, l.stopped from look l join skill s on s.name = l.skill "
                        "where s.picked = 1 and l.stopped <> '' order by l.skill, l.tier")
    return [(r["skill"], r["tier"], stopped_id(r["skill"], r["tier"], r["stopped"])) for r in rows]


def go_on(conn, answers):
    """Start again each stopped look whose finding was answered "go on". The count starts at that answer."""
    for r in conn.execute("select skill, tier, stopped from look where stopped <> ''").fetchall():
        answer, at = answers.get(stopped_id(r["skill"], r["tier"], r["stopped"]), ("", ""))
        if answer == GO_ON:
            conn.execute("update look set stopped = '', went_on = ? where skill = ? and tier = ?",
                         (at, r["skill"], r["tier"]))


def stop_unused(conn, now):
    """Stop each look with STOP_AFTER offered suggestions and none used since its last "used" or "go on"."""
    edits = "from edit e join lesson l on l.tier = e.tier and l.id = e.lesson where l.skill = ? and e.tier = ? "
    for r in conn.execute("select skill, tier, went_on from look where stopped = ''").fetchall():
        key = (r["skill"], r["tier"])
        used = conn.execute("select max(e.answered_at) " + edits + "and e.answer = 'used'", key).fetchone()[0]
        offered = conn.execute("select count(*) " + edits + "and e.offered_at > ? and e.answer <> 'used' "
                               "and e.why not in (%s)" % ", ".join("?" * len(NOT_UNUSED)),
                               key + (max(r["went_on"], used or ""),) + NOT_UNUSED).fetchone()[0]
        if offered >= sk_rules.STOP_AFTER:
            conn.execute("update look set stopped = ? where skill = ? and tier = ?", (now,) + key)


# A look that had not all records of its side, because the time for reading ran out.

def _late_key(skill, tier):
    return "late %s %s" % (tier, skill)


def late_looks(conn, skill, tier):
    """How many looks in a row were late, up to the last one."""
    row = conn.execute("select value from meta where key = ?", (_late_key(skill, tier),)).fetchone()
    return int(row[0]) if row else 0


def set_late_looks(conn, skill, tier, count):
    if count:
        conn.execute("insert or replace into meta(key, value) values (?, ?)", (_late_key(skill, tier), str(count)))
    else:
        conn.execute("delete from meta where key = ?", (_late_key(skill, tier),))


# The end of a look.

def end_look(conn, app_run, now, counted=True):
    """The look of this run ended: what `read` was given counts as read, and its 7 days start. What did not fit stays
    new, and so does its run. Does nothing for a run with nothing due. `report` calls it.

    counted=False keeps the count of looks in a row that did not get to their end: for a look that read its lines and
    could try none of its edits, which is due again every day."""
    look = chosen(conn, app_run)
    if not look or not look["due"]:
        return
    tier, key = look["tier"], (look["skill"], look["tier"])
    for table, ids in (("line", given(conn, app_run)["lines"]), ("note", given(conn, app_run)["notes"])):
        conn.executemany("update %s set covered = 1 where tier = ? and id = ?" % table, [(tier, i) for i in ids])
    conn.execute("update run set covered = 1 where skill = ? and tier = ? and not exists(select 1 from line l "
                 "where l.tier = run.tier and l.run = run.id and l.covered = 0)", key)
    conn.execute("update look set last_look = ?, unfinished = case when ? then 0 else unfinished end "
                 "where skill = ? and tier = ?", (now, counted) + key)
