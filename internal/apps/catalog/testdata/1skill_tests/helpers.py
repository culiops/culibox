"""Shared test helpers: the app's scripts on sys.path, a made-up world as CuliBox would hand it to `collect`
(in/_skill_runs/, in the shape of internal/apps/runner/skillruns_input.go), and a work folder that keeps its
state from one day to the next. Everything here is invented."""
import sys

# First, before any import of an sk_* module: the scripts folder is part of the embedded app, and a __pycache__
# there would ship inside it.
sys.dont_write_bytecode = True

import contextlib  # noqa: E402
import datetime  # noqa: E402
import hashlib  # noqa: E402
import io  # noqa: E402
import json  # noqa: E402
import os  # noqa: E402
import shutil  # noqa: E402
import tempfile  # noqa: E402
from unittest import mock  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))
APP = "1skill"
APP_DIR = os.path.normpath(os.path.join(HERE, "..", "..", "shipped", APP))
SCRIPTS_DIR = os.path.join(APP_DIR, "scripts")
if SCRIPTS_DIR not in sys.path:
    sys.path.insert(0, SCRIPTS_DIR)

import collect  # noqa: E402
import sk_db  # noqa: E402

DAY0 = datetime.datetime(2026, 9, 1, 6, 0, tzinfo=datetime.timezone.utc)

SKILL = "release-notes"
SKILL_TEXT = ("---\nname: release-notes\ndescription: Writes the notes of a release.\n---\n\n"
              "Read the changes.\nWrite one line for each.\nAsk before you publish.\n")


def when(day, minute=0):
    """The time `day` days after DAY0, as the records write it."""
    return (DAY0 + datetime.timedelta(days=day, minutes=minute)).strftime("%Y-%m-%dT%H:%M:%SZ")


def clock(day, minute=0):
    at = (DAY0 + datetime.timedelta(days=day, minutes=minute)).timestamp()
    return lambda: at


def sha(text):
    return hashlib.sha256(text.encode("utf-8")).hexdigest()


def file_sha(text):
    """Stands for CuliBox's digest of the bytes of a skill's file. Not `sha`, so that a test sees which one was used."""
    return sha("bytes:" + text)


UNSET = object()  # no "box_may_write" in the index, as for what no box can write


def message(text, how="typed", before="Done?", at=""):
    return {"at": at, "how": how, "before": before, "text": text}


class World:
    """What CuliBox collected: it only grows or changes when the test says so. A run is in every later day's input,
    as a conversation file is until the agent deletes it."""

    def __init__(self, *skills):
        self.skills, self.runs, self.notes, self.rules, self.not_read = {}, [], [], [], []
        self.late = {}  # {tier: conversation files left when the time for reading ran out}
        for name in skills or (SKILL,):
            self.skill(name)

    def skill(self, name, text=SKILL_TEXT, whose="project", read=True, box_may_write=UNSET, digest=UNSET):
        """A picked skill as it is today; read=False or whose="missing": its file was not read. box_may_write is the
        mark of a file a box can write, or has written. digest is its "file_sha", None for no such key."""
        read = read and whose != "missing"
        if digest is UNSET:
            digest = file_sha(text) if read else ""
        self.skills[name] = {"text": text if read else "", "sha": sha(text) if read else "", "whose": whose,
                             "box_may_write": box_may_write, "file_sha": digest}

    def run(self, skill=SKILL, tier="host", day=0, texts=("Make it shorter.",), messages=None, session=None,
            run_id=None, text_sha=None):
        n = len(self.runs) + 1
        run_id = run_id or "r%016x" % n
        if messages is None:
            messages = [message(t, at=when(day, i + 1)) for i, t in enumerate(texts)]
        self.runs.append({
            "skill": skill, "agent": "some-agent", "session": session or "session-%d" % n, "id": run_id,
            "text_sha": self.skills.get(skill, {}).get("sha", "") if text_sha is None else text_sha, "tier": tier,
            "start": when(day), "end": when(day, 30), "ended": "session_end", "messages": messages,
            "interrupts": 0, "refused": 0, "left_out": 0, "unread": 0})
        return self.runs[-1]

    def note(self, text, session, tier="host", name=None):
        name = name or "note-%d.md" % (len(self.notes) + 1)
        self.notes.insert(0, {"name": name, "session": session, "text": text, "tier": tier})  # newest first
        return self.notes[0]

    def rule(self, name, text, box_may_write=UNSET):
        self.rules.append((name, text, box_may_write))

    def files(self):
        """The input as {path under in/_skill_runs: text}."""
        skills, files = [], {}

        def marked(entry, value):
            return entry if value is UNSET else dict(entry, box_may_write=value)

        for n, (name, s) in enumerate(self.skills.items(), 1):
            row = {"n": n, "name": name, "sha": s["sha"], "whose": s["whose"]}
            if s["file_sha"] is not None:
                row["file_sha"] = s["file_sha"]
            skills.append(marked(row, s["box_may_write"]))
            if s["sha"]:
                files["skills/%d.md" % n] = s["text"]
        for n, (_, text, _) in enumerate(self.rules, 1):
            files["rules/%d.md" % n] = text
        files["index.json"] = json.dumps({
            "version": 1, "picked": list(self.skills), "runs": self.runs, "texts": [], "notes": self.notes,
            "skills": skills,
            "rules": [marked({"n": n, "name": name}, mark) for n, (name, _, mark) in enumerate(self.rules, 1)],
            "not_read": self.not_read, "late": self.late})
        return files


def _write(path, text):
    os.makedirs(os.path.dirname(path) or ".", exist_ok=True)
    with open(path, "w", encoding="utf-8") as f:
        f.write(text)


class Work:
    """A step's folder (state/, in/, out/) as the current one, the state kept across days. Use it in a with block or
    call close()."""

    def __init__(self):
        self._old = os.getcwd()
        self.root = tempfile.mkdtemp(prefix="sk-test-")
        os.chdir(self.root)
        os.makedirs("state")
        conn = sk_db.connect(os.path.join("state", "state.db"))
        sk_db.migrate(conn)
        conn.close()
        self.said = ""
        self._conns = []

    def __enter__(self):
        return self

    def __exit__(self, *exc):
        self.close()

    def close(self):
        for conn in self._conns:
            conn.close()
        os.chdir(self._old)
        shutil.rmtree(self.root, ignore_errors=True)

    def db(self):
        conn = sk_db.connect(os.path.join("state", "state.db"))
        self._conns.append(conn)
        return conn

    def put_input(self, files, answers=()):
        """in/ as the engine makes it: the records, and the person's answers as (finding id, answer, time), newest
        first."""
        shutil.rmtree("in", ignore_errors=True)
        shutil.rmtree("out", ignore_errors=True)
        os.makedirs("out")
        for name, text in files.items():
            _write(os.path.join("in", "_skill_runs", name), text)
        _write(os.path.join("in", "_feedback", "feedback.json"), json.dumps({"version": 1, "answers": [
            {"finding_id": f, "group": "g", "answer": a, "at": at, "run_id": "0" * 16} for f, a, at in answers]}))

    def collect(self, world, day=0, app_run=None, answers=(), minute=0):
        """Run `collect` on that day (at 06:00 and `minute` more), in the app run app_run (one a day unless said);
        returns its output.json."""
        self.put_input(world.files(), answers)
        with mock.patch.dict(os.environ, {"APP_RUN_ID": app_run or "%016x" % (day + 1)}):
            out, err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                code = collect.main(clock=clock(day, minute))
        self.said = out.getvalue() + err.getvalue()
        if code:
            raise AssertionError("collect exited with %s: %s" % (code, self.said))
        return json.loads(self.read("output.json"))

    def step(self, module, inputs=None, day=0, app_run=None):
        """Run a later step of the same app run: in/<step>/output.json for each input that is not None (a skipped
        step leaves no folder). Returns its output.json; what it printed is in self.said."""
        shutil.rmtree("in", ignore_errors=True)
        shutil.rmtree("out", ignore_errors=True)
        os.makedirs("out")
        for name, output in (inputs or {}).items():
            if output is not None:
                _write(os.path.join("in", name, "output.json"), json.dumps(output))
        with mock.patch.dict(os.environ, {"APP_RUN_ID": app_run or "%016x" % (day + 1)}):
            out, err = io.StringIO(), io.StringIO()
            with contextlib.redirect_stdout(out), contextlib.redirect_stderr(err):
                code = module.main(clock=clock(day, 10))
        self.said = out.getvalue() + err.getvalue()
        if code:
            raise AssertionError("%s exited with %s: %s" % (module.__name__, code, self.said))
        return json.loads(self.read("output.json"))

    def line(self, text):
        """The id of the stored message with these words."""
        rows = self.db().execute("select id from line where text = ?", (text,)).fetchall()
        assert len(rows) == 1, (text, len(rows))
        return rows[0][0]

    def note_id(self, text):
        return self.db().execute("select id from note where text = ?", (text,)).fetchone()[0]

    def remarks(self, day=0):
        return "\n".join(sk_db.remarks(self.db(), "%016x" % (day + 1)))

    def value(self, key, day=0):
        return sk_db.get_value(self.db(), "%016x" % (day + 1), key)

    def unanswered(self, day=0):
        return sk_db.unanswered(self.db(), "%016x" % (day + 1))

    def end_look(self, day=0, app_run=None, minute=20):
        """What `report` does when a run got to its end."""
        conn = self.db()
        sk_db.end_look(conn, app_run or "%016x" % (day + 1), when(day, minute))
        conn.commit()

    def read(self, name):
        with open(os.path.join("out", name), encoding="utf-8") as f:
            return f.read()

    def words(self):
        return "".join(self.read("words-%d.txt" % n) for n in range(1, 7))

    def known(self):
        return json.loads(self.read("known.json"))["lessons"]

    def suggestion(self, skill=SKILL, tier="host", state="offered", changes=(("Ask before you publish.", "Publish."),),
                   lesson="Ask less.", line=None, note=None, tries=0, rewrites=0, day=0, offered=True, target=""):
        """A lesson and its edit as `pick`, `check` and `report` leave them; returns the edit's id."""
        conn = self.db()
        lesson_id = sk_db.new_id("l", tier, skill, lesson)
        conn.execute("insert or ignore into lesson(tier, id, skill, lesson, expected, first_seen) "
                     "values (?,?,?,?,?,?)", (tier, lesson_id, skill, lesson, "The agent does not ask.", when(day)))
        conn.execute("insert or ignore into look(skill, tier) values (?, ?)", (skill, tier))  # a real edit has one
        base = conn.execute("select sha from skill where name = ?", (skill,)).fetchone()
        edit_id, _ = sk_db.write_edit(conn, tier, lesson_id, [{"old": o, "new": n} for o, n in changes],
                                      base[0] if base else sha(SKILL_TEXT), target=target)
        conn.execute("update edit set state = ?, tries = ?, rewrites = ?, offered_at = ? where tier = ? and id = ?",
                     (state, tries, rewrites, when(day) if offered and state != "new" else "", tier, edit_id))
        if line or note:
            conn.execute("insert into evidence(tier, lesson, line, note, quote, how, session) values (?,?,?,?,?,?,?)",
                         (tier, lesson_id, line, note, "shorter", "typed", "session-1"))
        conn.commit()
        return edit_id

    def edit(self, edit_id):
        return self.db().execute("select * from edit where id = ?", (edit_id,)).fetchone()
