"""The step `report`: judge what was tried (sk_verdict), keep what came of it, and write report.md and report.json.

report.json holds every open offered suggestion of a picked skill, on a day with nothing due too, and one entry for
each stopped side. A suggestion that CuliBox may write into the skill itself says so with "apply" (apply_of). CuliBox
refuses the whole list for one string it does not take: an entry that would hold one is left out and said. report.md is
shown as markdown, so what a person, a note, a skill or an agent wrote is escaped, or stands in a fenced block that its
own words cannot close.

out/output.json is {"version", "waiting", "needs_you"}."""
import datetime
import json
import os
import re
import sys
import time

import check
import collect
import sk_db
import sk_io
import sk_list
import sk_rules
import sk_text
import sk_verdict
from pick import counted, field, said

# CuliBox's limits of its findings list (internal/apps/findings).
MAX_FINDINGS = 500
MAX_JSON = 3 << 20  # CuliBox reads 4 MiB
TITLE_CHARS = LINE_CHARS = 200
# The run page draws a report.md of at most 256 KiB.
MD_LIMIT = 240 << 10
MD_REST = 60 << 10  # what stays free for the sections after the suggestions
NOTE_CHARS, HEARD_NOTE_CHARS, SHOWN_QUOTES, SHOWN_NOTES = 16000, 1500, 10, 3
SAID_CHARS = 200  # of the agent's words above a quote
NOTE_LESSON_CHARS = 80  # of a lesson's words where a run's note names it

OPTIONS = [("used", "Used it"), ("no", "Not useful"), ("later", "Later")]
GO_ON = [(sk_db.GO_ON, "Keep looking")]
# What a suggestion is to be looked at for, in this order.
CONFLICT = "it disagrees with a line of %s"  # the rules file's name, cut to what the line has room for
CAREFUL = (("removes", "changes or removes words"), ("conflict", CONFLICT),
           ("loosens", "may loosen an approval, review, test or warning"),
           ("further", "may go further than what was said"), ("code", "adds code"), ("address", "adds a web address"),
           ("path", "adds a file path"))
UNCHECKED = {"loosens": "loosening was not checked", "further": "going further was not checked"}
# Whose skill CuliBox writes, and the marks of new words that are copied by hand all the same.
OWN = ("project", "person")
BY_HAND = {"code", "address", "path"}
_DIGEST = re.compile(r"[0-9a-f]{64}")
MONTHS = "Jan Feb Mar Apr May Jun Jul Aug Sep Oct Nov Dec".split()


# ---- the look ----

def end_of_look(conn, app_run, look, now):
    """End the chosen look when it got to its end; returns the runs it read, None when it did not end."""
    if not look or not look["due"] or sk_db.unanswered(conn, app_run):
        return None
    key = (look["skill"], look["tier"])
    before = sk_db.new_runs(conn, *key)
    # Edits it could try none of make it due again tomorrow: that is counted, so that it does not go on for ever.
    # One that could not be cast was counted as a try: the count does not stand still, so it is not stuck.
    stuck = (not sk_db.get_value(conn, app_run, "cast", []) and not sk_db.get_value(conn, app_run, "uncast_counted")
             and bool(sk_db.untested(conn, *key)))
    sk_db.end_look(conn, app_run, now, counted=not stuck)
    read = sk_db.get_value(conn, app_run, "read")
    if read is None:
        read = before - sk_db.new_runs(conn, *key)
        sk_db.set_value(conn, app_run, "read", read)
        late = look["tier"] in sk_db.get_value(conn, app_run, "late", {})
        sk_db.set_late_looks(conn, *key, sk_db.late_looks(conn, *key) + 1 if late else 0)
    return read


# ---- words ----

def short(s):
    """s in one line of a finding."""
    return s if len(s) <= LINE_CHARS else sk_text.cut(s, LINE_CHARS - 1).rstrip() + "\u2026"


def name_of(skill):
    return sk_text.one_line(skill, sk_rules.TARGET_CHARS) or "a skill with no name"


def side_of(skill, tier):
    return "%s (%s)" % (name_of(skill), sk_db.SIDES[tier])


def md_side(skill, tier):
    """side_of as markdown: the name escaped, the app's own words as they are."""
    return "%s (%s)" % (md(name_of(skill), 100), sk_db.SIDES[tier])


def group_of(skill):
    return re.sub(r"[^a-z0-9_-]+", "-", skill.lower()).strip("-_")[:32].rstrip("-_") or "skill"


_SPECIAL = re.compile(r"([\\`*_\[\]()#<>!|~{}&@])")
# What a renderer makes a link on its own.
_URL = re.compile(r"(?i)((?:https?|ftp)):(?=//)")
_WWW = re.compile(r"(?i)(www)\.")
_NUMBERED = re.compile(r"^([0-9]+)\.(?= |$)")


def md(value, limit=4000):
    """Words as markdown that shows those words and nothing else: one line, no tag, no link, no heading."""
    text = _SPECIAL.sub(r"\\\1", sk_text.one_line(sk_io.text(value), limit))
    text = _WWW.sub(r"\1\\.", _URL.sub(r"\1\\:", text))
    text = _NUMBERED.sub(r"\1\\.", text)
    return "\\" + text if text[:1] in ("-", "+", "=", ":") else text


def fenced(value):
    """Words as a block that shows them as they are: the fence is longer than any run of its character in them."""
    text = sk_text.visible(sk_io.text(value))
    fence = "`" * max([3] + [len(run) + 1 for run in re.findall("`+", text)])
    return "%s\n%s\n%s" % (fence, text.strip("\n"), fence)


# ---- a finding ----

def kept_json(value, kind, otherwise):
    try:
        found = json.loads(value)
    except (TypeError, ValueError):
        return otherwise
    return found if isinstance(found, kind) else otherwise


def rules_file_of(conn, line):
    """The name of the rules file that holds the line an edit disagrees with; "a rules file" when none does now."""
    for r in sk_db.rules(conn):
        if any(sk_text.one_line(x, 180) == line for x in r["body"].splitlines()):  # as sk_text.rules_line keeps it
            return sk_text.one_line(r["name"], sk_rules.TARGET_CHARS) or "a rules file"
    return "a rules file"


def careful_line(conn, edit, test):
    """The line of what a suggestion is to be looked at for, "" for nothing."""
    found = set(m for m in kept_json(edit["marks_json"], list, []) if isinstance(m, str))
    found.update(k for k in UNCHECKED if sk_verdict.said_yes_or_no(test.get(k)) is True)
    careful = [words for mark, words in CAREFUL if mark in found]
    careful += [words for key, words in UNCHECKED.items() if sk_verdict.said_yes_or_no(test.get(key)) is None]
    if CONFLICT in careful:
        name = rules_file_of(conn, edit["conflict"])
        room = LINE_CHARS - len("Careful: %s." % "; ".join(careful)) + len("%s")
        if len(name) > room:  # the name gives way, so that no warning is cut off
            name = sk_text.cut(name, max(room - 1, 1)) + "\u2026"
        careful[careful.index(CONFLICT)] = CONFLICT % name
    return "Careful: %s." % "; ".join(careful) if careful else ""


def lines_of(conn, edit, changes):
    """The lines of an edit, in this order: who said it, how it did, what to look at, and its length."""
    typed, also = said(sk_db.evidence(conn, edit["tier"], edit["lesson"]))
    out = ["Seen %s%s%s." % ("on the Host" if edit["tier"] == sk_db.HOST else "in boxes",
                            "" if not typed else ", said once" if typed == 1 else ", said %d times" % typed,
                            "; also %s" % also if also else "")]
    test = kept_json(edit["tries_json"], dict, {})
    numbers = [test.get(k) for k in ("better", "worse", "scored", "normal")]
    if all(type(n) is int and 0 <= n <= sk_rules.SITUATIONS for n in numbers):
        better, worse, done, normal = numbers
        left = sk_rules.SITUATIONS - done
        out.append("Tested in words only: better in %d of %d%s%s; %s." % (
            better, sk_rules.SITUATIONS, ", worse in %d" % worse if worse else "",
            ", %d not scored" % left if left else "",
            "no normal case to try" if not normal else "1 normal case, it did not go from yes to no" if normal == 1
            else "%d normal cases, none went from yes to no" % normal))
    else:
        out.append("Tested in words only.")
    today = conn.execute("select sha from skill where name = ?", (edit["skill"],)).fetchone()
    if today and today["sha"] and today["sha"] != edit["base_sha"]:  # offered still, and not tried on this text
        out.append("The skill has changed since this was tested.")
    careful = careful_line(conn, edit, test)
    if careful:
        out.append(careful)
    if edit["target"] and all(not c["old"] for c in changes):
        out.append("Length: a rule of %s." % counted(sum(sk_text.words(c["new"]) for c in changes), "word", "words"))
    else:
        more = sk_text.words_added(changes)
        out.append("Length: as many words as before." if not more else
                   "Length: %s %s." % (counted(abs(more), "word", "words"), "more" if more > 0 else "fewer"))
    return [short(x) for x in out]


def usable_changes(changes):
    """Whether CuliBox takes these as the changes of a finding."""
    return 0 < len(changes) <= sk_rules.MAX_CHANGES and all(
        (c["old"].strip() or c["new"].strip()) and
        all(len(t) <= sk_rules.CHANGE_CHARS and not sk_text.hidden(t, "\n\t") for t in c.values()) for c in changes)


def entry_of(ident, skill, title, options, edit=None):
    out = {"id": ident, "group": group_of(skill), "title": short(title), "collapsed": False, "needs_you": True,
           "options": [{"id": i, "label": label} for i, label in options]}
    if edit is not None:
        out["edit"] = edit
    return out


def apply_of(conn, edit, changes):
    """{"skill", "whose", "base"} for CuliBox's button that writes the changes into the file of that owner with the
    digest base; None when the person is to copy them. Only for a Host suggestion for words of a skill of the person's
    own, with no code, address or path in the new words, that today's text takes as `check` would, in a skill that runs
    nothing while it loads."""
    if edit["tier"] != sk_db.HOST or edit["target"]:
        return None
    row = conn.execute("select s.whose, s.sha as text_sha, f.sha from skill s join skill_file f on f.name = s.name "
                       "where s.name = ?", (edit["skill"],)).fetchone()
    if row is None or row["whose"] not in OWN or not _DIGEST.fullmatch(row["sha"]):
        return None
    # A skill of the same name may be another one's now: then only the very text the edit was tried on.
    whose, text_sha = sk_db.offered_on(conn, edit["tier"], edit["id"]) or ("", edit["base_sha"])
    if whose != row["whose"] and text_sha != row["text_sha"]:
        return None
    today = sk_db.today_text(conn, edit["skill"])
    # Marked when it was written, or marked in today's text, where its old words may stand in a block of code now.
    marks = [m for m in kept_json(edit["marks_json"], list, []) if isinstance(m, str)]
    if BY_HAND.intersection(marks + sk_text.marks(changes, today, edit["tier"], "")):
        return None
    try:
        after = check.check_body(changes, today)
    except check.Refused:
        return None
    # CuliBox writes no skill whose text, as it is or as it would be, runs a command while it loads.
    if sk_text.load_hazards(today) or sk_text.load_hazards(after):
        return None
    return {"skill": edit["skill"], "whose": row["whose"], "base": row["sha"]}


def finding_of(conn, edit):
    """The finding of an edit; None when CuliBox would refuse it."""
    try:
        changes = [{"old": c["old"], "new": c["new"]} for c in sk_db.changes(edit)]
    except ValueError:
        return None
    target = edit["target"] or edit["skill"]
    if not usable_changes(changes) or not target.strip() or len(target) > sk_rules.TARGET_CHARS \
            or sk_text.hidden(target):
        return None
    found = {"target": target, "changes": changes, "lines": lines_of(conn, edit, changes)}
    warn = sk_text.warn(edit["tier"], edit["box_text"])
    if warn:
        found["warn"] = warn
    button = apply_of(conn, edit, changes)
    if button:
        found["apply"] = button
    title = "%s: %s" % (side_of(edit["skill"], edit["tier"]), sk_text.one_line(edit["lesson_text"], 300))
    return entry_of(edit["id"], edit["skill"], title, OPTIONS, found)


def stopped_finding(skill, tier, ident):
    title = "%s: %d suggestions and none used, so it is no longer looked at." % (side_of(skill, tier),
                                                                              sk_rules.STOP_AFTER)
    return entry_of(ident, skill, title, GO_ON)


def fit_findings(found):
    """The findings CuliBox can take, as their lines of report.json, and the ids of those it has no room for."""
    out, left, size = [], set(), 1 << 10
    for entry in found:
        line = sk_io.to_json(entry)
        more = len(line.encode("utf-8")) + 2
        if len(out) < MAX_FINDINGS and size + more <= MAX_JSON:
            out.append(line)
            size += more
        else:
            left.add(entry["id"])
    return out, left


# ---- report.md ----

def quote_line(v):
    """A quote, under the end of what the agent had said right before: the person's "yes" can make the agent's words
    a lesson, and the agent can repeat what it read."""
    said = v["before"] or ""
    said = sk_text.tail(sk_text.one_line(said, len(said)), SAID_CHARS)
    line = "%s, %s: %s" % (md(v["how"], 20), md(v["at"][:10], 10), md(v["quote"]))
    return "- the agent had said: %s\\\n  %s" % (md(said), line) if said else "- " + line


def quotes_of(conn, tier, lesson_id, note_chars=NOTE_CHARS):
    """What was said, as lines, and the notes, whole up to note_chars, as blocks."""
    proof = sk_db.evidence(conn, tier, lesson_id)
    lines = [quote_line(v) for v in proof if v["line"]]
    notes = [v["note_text"] for v in proof if v["note"]]
    out = ["What was said:\n\n" + "\n".join(lines[:SHOWN_QUOTES])] if lines else []
    if len(lines) > SHOWN_QUOTES:
        out.append("%s not written here." % counted(len(lines) - SHOWN_QUOTES, "more quote is", "more quotes are"))
    for note in notes[:SHOWN_NOTES]:
        cut = sk_text.cut(note, note_chars)
        out.append("A saved note%s:\n\n%s" % ("" if cut == note else " (its beginning)", fenced(cut)))
    if len(notes) > SHOWN_NOTES:
        out.append("%s not written here."
                   % counted(len(notes) - SHOWN_NOTES, "more saved note is", "more saved notes are"))
    return out


def suggestion_block(conn, number, edit, finding):
    """One offered suggestion, with everything whole."""
    out = ["### %d. %s" % (number, md_side(edit["skill"], edit["tier"]))]
    shown = finding["edit"]
    if "warn" in shown:
        out.append(shown["warn"])
    out.append("Lesson: %s\n\nExpected: %s" % (md(edit["lesson_text"]), md(edit["expected"])))
    out.append("\n".join("- %s" % md(line) for line in shown["lines"]))
    if edit["conflict"]:
        out.append("The line of %s it disagrees with: %s"
                   % (md(rules_file_of(conn, edit["conflict"]), 100), md(sk_text.unlisted(edit["conflict"]), 400)))
    reason = field(kept_json(edit["tries_json"], dict, {}), "reason")
    if isinstance(reason, str) and reason:
        out.append("What the judge said of the change: %s" % md(reason, 500))
    out += quotes_of(conn, edit["tier"], edit["lesson"])
    out.append("The change to %s:" % md(shown["target"], 100))
    for n, change in enumerate(shown["changes"], 1):
        for label, text in (("as it is", change["old"]), ("as it would be", change["new"])):
            if text:
                out.append("Change %d, %s:\n\n%s" % (n, label, fenced(text)))
            elif change["old"]:
                out.append("Change %d, %s: the words are taken out." % (n, label))
    return "\n\n".join(out)


def after(warn):
    return " %s" % warn if warn else ""


def lesson_line(edit, said):
    return "- %s: %s %s%s" % (md_side(edit["skill"], edit["tier"]), md(edit["lesson_text"], 400), said,
                             after(sk_text.warn(edit["tier"], edit["box_text"])))


def name_line(edit):
    """A suggestion by its name alone, where there is no room for it."""
    return "- %s: %s%s" % (md_side(edit["skill"], edit["tier"]), md(edit["lesson_text"], 400),
                          after(sk_text.warn(edit["tier"], edit["box_text"])))


def named(edits):
    """name_line of each, as many as there is room for."""
    written, more = room_for([name_line(e) for e in edits], 8 << 10)
    return written + (["- and %d more." % more] if more else [])


def untested_lines(shown):
    out = []
    for edit in shown:
        if edit["state"] == sk_db.NEW:
            if edit["tries_json"]:  # only one that was offered keeps what its test said
                said = "The skill changed since it was tested, so it is to be tried again."
            elif edit["tries"]:
                said = "It could not be tested yet (try %d of %d)." % (edit["tries"], sk_rules.MAX_TRIES)
            else:
                said = "It is not tested yet."
            out.append(lesson_line(edit, said))
    return out


def closed_lines(conn, closed):
    """The suggestions that today's files closed: each is said once."""
    out = []
    for x in closed:
        edit = sk_db.edit_row(conn, x["tier"], x["id"])
        why = "the skill changed and it no longer fits" if edit["why"] == sk_db.SKILL_CHANGED else edit["why"]
        out.append(lesson_line(edit, "It is closed: %s.%s" % (
            why, " The lesson may be suggested again." if x["again"] else "")))
    return out


_DID = {sk_db.NO_EFFECT: "It made no difference in the test", sk_db.WORSE: "It made things worse in the test"}
UNCAST = {sk_verdict.FEW: "too few test situations were written for it",
          sk_verdict.WORDS: "its words did not fit the skill"}
LONG = "long"  # `check` folded it: it can never be tried


def tried_lines(conn, tier, shown, done):
    """The suggestions that were tried and are not offered: those that wait to be written again, and those this run
    set aside."""
    out = [lesson_line(edit, "%s, and is written again on a later run." % _DID[edit["state"]])
           for edit in shown if edit["state"] in _DID]
    for x in done:
        if x["what"] != sk_db.FOLDED:
            continue
        edit = sk_db.edit_row(conn, x.get("tier", tier), x["id"])
        if x["why"] == LONG:
            why = "It is too long to be tried"
        elif x["why"] in UNCAST:
            why = "It could not be tested in %d tries (the last time: %s)" % (sk_rules.MAX_TRIES, UNCAST[x["why"]])
        elif x["why"] == sk_verdict.UNTESTED:
            why = "It could not be tested in %d tries" % sk_rules.MAX_TRIES
        else:
            why = "It could not be shown under Findings" if x["why"] == "unshown" else _DID[x["why"]]
        out.append(lesson_line(edit, "%s, so it is set aside." % why))
    return out


def heard_blocks(conn, app_run, tier):
    out = []
    for lesson_id in sk_db.get_value(conn, app_run, "under_bar", []):
        row = sk_db.lesson(conn, tier, lesson_id)
        if row is not None:
            head = "- %s: %s%s" % (md_side(row["skill"], tier), md(row["lesson"], 400), after(sk_text.warn(tier, False)))
            out.append("\n\n".join([head] + quotes_of(conn, tier, lesson_id, HEARD_NOTE_CHARS)))
    return out


def day_of(value):
    """The day of a time of the state, as "28 Dec"."""
    try:
        day = datetime.date.fromisoformat(value[:10])
    except ValueError:
        return md(value, 10)
    return "%d %s" % (day.day, MONTHS[day.month - 1])


def holds_words(conn, skill, changes, made_from, old, sha):
    """Whether the text of that sha has the words: True or False, None when that is not known. made_from is the text
    they were made from, None when not kept; old is the sha of a text that lacked them when the change was noted;
    changes is None for an edit whose words cannot be read."""
    body = sk_db.kept_text(conn, skill, sha)
    if body is not None and changes is not None:
        return collect.words_in(changes, body, "", made_from)
    return False if old and sha == old else None


def seen_since(conn, edit, at, holds):
    """What was said of the lesson since the words came: (whether anything may have been, the newest quote of a read
    message of a run with the words, the newest saved note of a session with them as (day, text), the newest quote of a
    run that had the words before the change was noted, the newest note of such a session as (day, text, whether it was
    first seen after the change), and the newest note first seen after it that is neither). Left out of the first is what
    is from a run since with the old text, and what was said before unless a run or session that is known to have had
    the words says it, begun after the suggestion was offered."""
    seen, offered = False, edit["offered_at"]
    quote = note = early_quote = early_note = unsure = None
    rows = conn.execute(
        "select v.line, v.quote, v.how, v.session, l.before, l.at, l.covered, r.start, r.text_sha, n.text as note_text, "
        "n.first_seen from evidence v left join line l on l.tier = v.tier and l.id = v.line "
        "left join run r on r.tier = l.tier and r.id = l.run left join note n on n.tier = v.tier and n.id = v.note "
        "where v.tier = ? and v.lesson = ? order by coalesce(l.at, n.first_seen) desc, v.rowid",
        (edit["tier"], edit["lesson"])).fetchall()
    for v in rows:
        if v["line"]:
            held, early = holds(v["text_sha"]), v["start"] <= at
            had = bool(held) and v["start"] > offered
            if v["at"] <= at and early and not had:
                continue
            seen = seen or held is not False
            if not held or not v["covered"]:
                continue
            if early and had:
                early_quote = early_quote or v
            elif not early and v["at"] > at:
                quote = quote or v
        else:
            # A box's note can be of a session that ran on the Host.
            runs = [] if v["session"] in collect.NO_SESSION else conn.execute(
                "select start, text_sha from run where skill = ? and session = ? and (tier = ? or ? = 'box')",
                (edit["skill"], v["session"], edit["tier"], edit["tier"])).fetchall()
            held = [holds(r["text_sha"]) for r in runs]
            later = v["first_seen"] > at
            had = [r["start"] for r, h in zip(runs, held)  # a session the note can be of: begun before it was seen
                   if h and offered < r["start"] <= v["first_seen"]]
            if not later and not had:
                continue
            # A session that began before the change may have gone on after it.
            since = bool(runs) and all(r["start"] > at for r in runs)
            may = bool(had) or not (since and all(x is False for x in held))
            seen = seen or may
            if later and since and all(held):
                note = note or (day_of(min(r["start"] for r in runs)), v["note_text"])
            elif had and min(had) <= at:
                early_note = early_note or (day_of(min(had)), v["note_text"], later)
            elif may:
                unsure = unsure or v["note_text"]
    return seen, quote, note, early_quote, early_note, unsure


def note_of(head, note):
    """A saved note as "What happened since" shows it: the line that begins with head, and the note."""
    text = sk_text.cut(note, HEARD_NOTE_CHARS)
    return ["%s%s:" % (head, "" if text == note else " (its beginning)"), fenced(text)]


def may_have_left_out(conn, skill, tier, at):
    """For a change older than the record of lessons left out: whether a look may have left one out unrecorded, which
    it could only when they do not all fit."""
    row = conn.execute("select value from meta where key = 'left out since'").fetchone()
    lessons = sk_db.lessons(conn, skill, tier)
    return bool(row) and at < row[0] and len(collect.fitting(lessons)) < len(lessons)


def since_block(conn, row):
    """What happened since a suggestion's words came into the skill. It may say less than is known, never more: a run
    counts as one since only when its text is known to have the words, and "Not seen again" is not said when a message
    or a note may say otherwise, or may be missing."""
    edit = sk_db.edit_row(conn, row["tier"], row["edit"])
    skill, tier, at = edit["skill"], row["tier"], row["at"]
    known, made = {}, sk_db.kept_text(conn, skill, edit["base_sha"])
    try:
        changes = sk_db.changes(edit)
    except ValueError:
        changes = None

    def holds(sha):
        if sha not in known:
            known[sha] = holds_words(conn, skill, changes, made, row["old_sha"], sha)
        return known[sha]

    stamp = conn.execute("select value from meta where key = ?", ("unread_cap %s %s" % (tier, skill),)).fetchone()
    dropped = stamp[0] if stamp else ""
    runs = conn.execute("select tier, text_sha, start, covered, left_out + unread as missed from run "
                        "where skill = ? and start > ?", (skill, at)).fetchall()
    # A run no look has read says nothing, nor one that may have lost messages before a look got to them.
    mine = [r for r in runs if r["tier"] == tier and r["covered"] and r["start"] > dropped]
    own = [holds(r["text_sha"]) for r in mine]
    read, stale, unknown = own.count(True), own.count(False), own.count(None)
    # What CuliBox left out of a run, or could not read in it, may have been said of the lesson.
    missed = any(r["missed"] and holds(r["text_sha"]) for r in mine)
    other = sum(holds(r["text_sha"]) is True for r in runs if r["tier"] != tier)
    seen, quote, note, early_quote, early_note, unsure = seen_since(conn, edit, at, holds)
    unasked = sk_db.missed_at(conn, tier, edit["lesson"]) > at or may_have_left_out(conn, skill, tier, at)
    line = "Changed %s." % day_of(at)
    if read:
        line += " %s read since." % counted(read, "run", "runs")
    elif dropped <= at:
        line += " No run read since."
    out = [name_line(edit)]
    if quote:
        out += ["%s Seen again on %s:" % (line, day_of(quote["at"])), quote_line(quote)]
    else:
        whole = not (seen or missed or unasked) and dropped <= at
        out.append(line + (" Not seen again." if read and whole else ""))
    if early_quote and not quote:
        out += ["Seen again on %s, in a run with the new text that began before this change was noted:"
                % day_of(early_quote["at"]), quote_line(early_quote)]
    if note:
        out += note_of("A note was saved about it again in a session of %s" % note[0], note[1])
    elif early_note:
        day, text, later = early_note
        out += note_of("A note was saved about it again in a session of %s that had the new text%s"
                       % (day, "" if later else ", before this change was noted"), text)
    elif unsure:  # it takes "Not seen again." away, so it is said
        out += note_of("A note about it came in after this change was noted, and may be about the new text", unsure)
    if stale:
        out.append("%s still used the old text." % counted(stale, "more run", "more runs"))
    if unknown:
        out.append("%s used a text that is not known." % counted(unknown, "other run", "other runs"))
    if other:
        where = ("run in boxes", "runs in boxes") if tier == sk_db.HOST else ("run on the Host", "runs on the Host")
        out.append("%s used the new text. What was said there is not compared." % counted(other, *where))
    if missed:
        out.append("Some of what was said since then was left out or could not be read.")
    if unasked and read:
        out.append("A look since then may have missed this lesson.")
    if dropped > at:
        out.append("Some messages since then are no longer kept.")
    return "\n\n".join(out)


def since_blocks(conn, now):
    """since_block of each change of the last KEEP_DAYS days in a picked skill, the newest first."""
    rows = conn.execute(
        "select c.tier, c.edit, c.at, c.old_sha from change c join edit e on e.tier = c.tier and e.id = c.edit "
        "join lesson l on l.tier = e.tier and l.id = e.lesson join skill s on s.name = l.skill "
        "where s.picked = 1 and c.at >= ? order by c.at desc, l.skill, c.tier desc, e.rowid",
        (collect.shown_from(now),)).fetchall()
    return [since_block(conn, row) for row in rows]


def room_for(entries, room, gap="\n"):
    """The entries that go into room bytes, in order, and how many did not."""
    out, used = [], 0
    for entry in entries:
        size = len((entry + gap).encode("utf-8"))
        if used + size <= room:
            out.append(entry)
            used += size
    return out, len(entries) - len(out)


def last_look(conn):
    return conn.execute("select l.skill, l.tier, l.last_look from look l join skill s on s.name = l.skill where "
                        "s.picked = 1 and l.last_look <> '' order by l.last_look desc, l.skill, l.tier desc").fetchone()


_ID_RE = re.compile(r"\b[le][0-9a-f]{16}\b")  # of a lesson or of an edit, as the steps name one


def words_of(conn, ident):
    """A lesson or an edit as the person can tell it: the lesson's words and its side."""
    row = conn.execute("select tier, lesson from lesson where id = ? union all select l.tier, l.lesson from edit e "
                       "join lesson l on l.tier = e.tier and l.id = e.lesson where e.id = ?", (ident, ident)).fetchone()
    if row is None:
        return "a suggestion"
    words = sk_text.one_line(row["lesson"], 300)
    if len(words) > NOTE_LESSON_CHARS:
        words = sk_text.cut(words, NOTE_LESSON_CHARS - 1).rstrip() + "\u2026"
    return "\u201c%s\u201d (%s)" % (md(words), sk_db.SIDES[row["tier"]])


def note_line(conn, line):
    """A line of the run's notes as markdown, its ids said in words; what the state keeps stays as it is."""
    return _ID_RE.sub(lambda m: words_of(conn, m.group()), md(line))


def ran_out(left):
    """That the time for reading ran out, with how many conversation files left; 0 for not known."""
    return "time for reading ran out" + (" with %s left" % counted(left, "conversation file", "conversation files")
                                         if left else "")


def today_line(conn, app_run, look, read, done):
    late = sk_db.get_value(conn, app_run, "late", {})
    if not look or not look["due"]:
        left = sum(late.values()) if all(late.values()) else 0
        return ("No look was due in what was read today: the %s." % ran_out(left) if late else
                "No look was due today.")
    where = md_side(look["skill"], look["tier"])
    if read is None:
        return ("The look at %s did not get to its end: not everything was judged. It is taken again on a later run."
                % where)
    # One set aside in an earlier run, and said only now, may be another look's.
    untried = any(x["what"] == sk_db.FOLDED and x["why"] in (LONG, sk_verdict.UNTESTED) + tuple(UNCAST)
                  and (x.get("skill", look["skill"]), x.get("tier", look["tier"])) == (look["skill"], look["tier"])
                  for x in done)
    nothing = not (untried or sk_db.get_value(conn, app_run, "cast")
                   or sk_db.open_edits(conn, look["skill"], look["tier"])
                   or len(sk_db.held_places(conn, look["skill"], look["tier"])) >= sk_rules.MAX_OPEN)
    given = sk_db.given(conn, app_run)
    if read or given["lines"] or given["notes"]:
        what = "%s read" % counted(read, "run", "runs")
    else:  # due only for an edit to try or to write again
        what = "no new run to read; a suggestion was tried or written again"
    after = " No change worth making." if nothing else ""
    if look["tier"] in late:  # what was left may hold more
        key = (look["skill"], look["tier"])
        times = sk_db.late_looks(conn, *key)
        if key in [x[:2] for x in sk_db.stopped_skills(conn)]:
            then = ""
        elif times < sk_rules.MAX_LATE or sk_db.rework(conn, *key) or sk_db.untested(conn, *key):
            then = ", so it is looked at again on a later run"
        else:
            then = ", %d looks in a row, so the next look waits %d days" % (times, sk_rules.LOOK_DAYS)
        after = " The %s%s." % (ran_out(late[look["tier"]]), then)
    return "Looked today at %s: %s.%s" % (where, what, after)


def markdown(conn, app_run, look, read, done, offered, stopped, unshown, left, now, closed=()):
    """report.md, within MD_LIMIT. left holds the ids of the findings the list has no room for."""
    head = ["# Skill review", ""]
    last = last_look(conn)
    head.append("- Last look: %s, %s." % (md_side(last["skill"], last["tier"]), last["last_look"][:10])
                if last else "- No look has got to its end yet.")
    head.append("- " + today_line(conn, app_run, look, read, done))
    head.append("- Waiting for you: %s. The buttons are under Findings, below this report."
                % counted(len(offered), "suggestion", "suggestions") if offered else "- No suggestion waits for you.")
    if left:
        head.append("- %d do not fit under Findings. They get buttons as you answer the others." % len(left))
        head += ["  " + x for x in named([edit for edit, finding in offered if finding["id"] in left])]
    if unshown:
        head.append("- %s could not be shown under Findings: it holds what CuliBox does not take, such as a hidden "
                    "character or a name that is too long." % counted(unshown, "suggestion", "suggestions"))
    parts = ["\n".join(head)]

    def size():
        return sum(len(p.encode("utf-8")) + 2 for p in parts)

    if offered:
        blocks = [suggestion_block(conn, n, edit, finding) for n, (edit, finding) in enumerate(offered, 1)]
        written, more = room_for(blocks, MD_LIMIT - MD_REST - size(), "\n\n")
        parts += ["## Suggestions"] + written
        if more:
            missing = [edit for (edit, _), block in zip(offered, blocks) if block not in written]
            parts.append("%d more are not written here:\n\n%s" % (more, "\n".join(named(missing))))
    shown = sk_db.shown_edits(conn)
    sections = [("What happened since", since_blocks(conn, now), "\n\n"),
                ("Closed", closed_lines(conn, closed), "\n"),
                ("Not tested yet", untested_lines(shown), "\n"),
                ("Tried and not offered", tried_lines(conn, look["tier"] if look else "", shown, done), "\n"),
                ("Heard once, not enough", heard_blocks(conn, app_run, look["tier"]) if look and look["due"] else [],
                 "\n\n"),
                ("Stopped", ["- %s: %d suggestions were shown and none was used, so it is not looked at. To go on, "
                             "press Keep looking under Findings." % (md_side(skill, tier), sk_rules.STOP_AFTER)
                             for skill, tier, _ in stopped], "\n"),
                ("Notes on this run", ["- " + note_line(conn, x) for x in sk_db.remarks(conn, app_run)], "\n")]
    foot = ("A suggestion is tested in words only: the test does not see your machine, your files or your tools.\n\n"
            "Your own rules for all projects are not read.\n\n"
            "Days are in UTC.")
    for title, entries, gap in sections:
        written, more = room_for(entries, min(10 << 10, MD_LIMIT - len(foot) - 200 - size()), gap)
        if more:
            written.append("- and %d more." % more)
        if written:
            parts += ["## %s" % title, gap.join(written)]
    return "\n\n".join(parts + [foot]) + "\n"


def main(clock=time.time):
    app_run, now = sk_io.app_run(), sk_io.iso(clock())
    compare = sk_io.read_input("compare")
    conn = sk_db.connect(os.path.join("state", "state.db"))
    try:
        look = sk_db.chosen(conn, app_run)
        dealt, done = sk_db.get_value(conn, app_run, "deal"), sk_db.get_value(conn, app_run, "judged")
        # What `cast` could not cast is counted whether or not anything was dealt: once, however often this step runs.
        uncast = sk_db.get_value(conn, app_run, "uncast_counted")
        if uncast is None and look and look["due"]:
            uncast = sk_verdict.count_uncast(conn, look["tier"], sk_db.get_value(conn, app_run, "uncast", []))
            sk_db.set_value(conn, app_run, "uncast_counted", uncast)
        # With items dealt and no answer of `compare`, nothing was judged.
        if done is None and dealt is not None and (compare is not None or not dealt["items"]):
            def showable(edit_id):
                return finding_of(conn, sk_db.edit_row(conn, look["tier"], edit_id)) is not None

            done = sk_verdict.judge(conn, app_run, look["tier"], dealt, sk_list.results(compare), showable, now)
            sk_db.set_value(conn, app_run, "judged", done)
        # What `check` set aside is said by the first report that gets written, whichever run set it aside.
        long = sk_db.get_value(conn, app_run, "long_said")
        if long is None:
            long = sk_db.say_too_long(conn)
            sk_db.set_value(conn, app_run, "long_said", long)
        closed = sk_db.get_value(conn, app_run, "closed_said")
        if closed is None:
            closed = sk_db.say_closed(conn)
            sk_db.set_value(conn, app_run, "closed_said", closed)
        done = (uncast or []) + (done or []) + [dict(x, what=sk_db.FOLDED, why=LONG) for x in long]
        read = end_of_look(conn, app_run, look, now)
        sk_db.stop_unused(conn, now)
        sk_db.mark_shown(conn)  # before any row of an edit is read to be shown

        offered, unshown = [], 0
        for edit in sk_db.shown_edits(conn):
            if edit["state"] == sk_db.OFFERED:
                finding = finding_of(conn, edit)
                if finding is None:
                    unshown += 1
                else:
                    offered.append((edit, finding))
        stopped = sk_db.stopped_skills(conn)
        found = [stopped_finding(*x) for x in stopped] + [finding for _, finding in offered]
        listed, left = fit_findings(found)
        last = last_look(conn)
        summary = {"at": now, "last_look": last["last_look"][:10] if last else "", "waiting": len(offered),
                   "needs_you": len(listed), "findings": len(found), "listed": len(listed)}
        sk_io.write_file("report.md", markdown(conn, app_run, look, read, done, offered, stopped, unshown, left, now,
                                               closed))
        sk_io.write_file("report.json", '{"findings":[\n%s\n],\n"summary":%s}\n' % (",\n".join(listed),
                                                                                  sk_io.to_json(summary)))
        sk_io.write_output({"version": 1, "waiting": len(offered), "needs_you": len(listed)})
        conn.commit()
    finally:
        conn.close()
    return 0


if __name__ == "__main__":
    sys.exit(sk_io.guard("report", main))
