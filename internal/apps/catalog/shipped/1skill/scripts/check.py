"""The step `check`: judge the edits `suggest` answered, store the usable ones as new, and write what `scenes` is
given to try them.

An edit of a skill changes only the body of SKILL.md, in at most four places whose old words are each there exactly
once and do not overlap, adds nothing that runs while the skill loads, and holds nothing that cannot be seen. A skill
that accepted edits have made a fifth longer only gets shorter. For a skill that is not the person's to change the
edit is one rule of at most 60 words for the project's rules file. What an edit does that the person should see is
marked, and is no reason to drop it.

CuliBox asks the agent again once in a whole run, so `check` asks only when no edit at all can be used; else the bad
ones are dropped and said. Run twice on the same answer it writes the same rows.

An edit whose skill leaves no room in one item of `try` for a situation can never be tried: it is folded here,
before `scenes` costs anything, and its id kept in the state under "too_long" for `report`.

out/output.json is {"check": "pass" or "retry", "message", "tries": the edits of this look that are still to be
tried}. out/tries.json is {"skill" (its name), "lessons": [{"id" (the edit's), "lesson", "expected", "exchanges":
[{"before", "said"}]}], "normal_lines": [{"line", "before", "said"}]}, without "skill" when there is no lesson.
`scenes` sees both and must judge without the skill, the rules or the edit: none of their words, and no agent's words
about them, go into either."""
import collections
import json
import os
import sys
import time

import collect
import sk_db
import sk_io
import sk_list
import sk_rules
import sk_text
from pick import Look, counted, field, items, string

VERDICTS = ("edit", "covered", "project", "once", "obsolete")
FAILED = (sk_db.NO_EFFECT, sk_db.WORSE)
SITUATION_CHARS = 1500  # a made-up situation as `scenes` writes it: 60 to 120 words are asked for

UNSEEN = "it holds a character that cannot be seen"
# Why write_edit did not open an edit.
REFUSED = {"no": "you turned these words down before", "used": "you have taken these words before",
           "folded": "these words were set aside before", "rewritten": "these words did not work before",
           "there": "another suggestion has these words"}


class Refused(Exception):
    """Why an edit cannot be used, in the app's own words."""


def read_changes(raw):
    """[{"old", "new"}] of an answer's edit, as far as that needs no file."""
    if not isinstance(raw, list) or not raw:
        raise Refused("it has no words to change")
    if len(raw) > sk_rules.MAX_CHANGES:
        raise Refused("it has more than %d changes" % sk_rules.MAX_CHANGES)
    changes = []
    for c in raw:
        old, new = field(c, "old"), field(c, "new")
        if not isinstance(old, str) or not isinstance(new, str):
            raise Refused("it has no words to change")
        if sk_text.hidden(old, "\n\t") or sk_text.hidden(new, "\n\t") or sk_text.holds_marker(old + new):
            raise Refused(UNSEEN)
        new = new if new.strip() else ""
        if not old.strip() and not new:
            raise Refused("it is empty")
        if old == new:
            raise Refused("it changes nothing")
        if max(len(old), len(new)) > sk_rules.CHANGE_CHARS:
            raise Refused("it is too long")
        changes.append({"old": old, "new": new})
    return changes


def check_rule(changes, rules):
    """A rule that is added to a rules file."""
    if len(changes) != 1:
        raise Refused("a rule is one change")
    old, new = changes[0]["old"], changes[0]["new"]
    if old:
        raise Refused("a rule is added, with no old words")
    if sk_text.words(new) > sk_rules.RULE_WORDS or len(new) > sk_rules.RULE_CHARS:
        raise Refused("a rule has at most %d words" % sk_rules.RULE_WORDS)
    if sk_text.pulls_in(new):
        raise Refused("a rule cannot pull in another file")
    if not sk_text.one_paragraph(new):
        raise Refused("a rule is one paragraph, with no heading, comment or block")
    if sk_text.runs_a_command("", new, changes):
        raise Refused("it would run a command while the skill loads")
    if any(sk_text.fold(new) in sk_text.fold(body) for body in rules):
        raise Refused("the rules file already has these words")


def places(text, old):
    """Where old is in text, overlapping places too; no more than two are of use."""
    found, at = [], text.find(old)
    while at >= 0 and len(found) < 2:
        found.append(at)
        at = text.find(old, at + 1)
    return found


def spans_of(changes, text):
    """(start, end, new words) of each change in text, in the order of the text; Refused when they cannot be applied."""
    spans = []
    for c in changes:
        if not c["old"].strip():
            raise Refused("it has no old words")
        found = places(text, c["old"])
        if len(found) != 1:
            raise Refused("its old words are not in the skill exactly once")
        spans.append((found[0], found[0] + len(c["old"]), c["new"]))
    spans.sort()
    if any(b[0] < a[1] for a, b in zip(spans, spans[1:])):
        raise Refused("its changes overlap")
    return spans


def apply(text, spans):
    for a, b, new in reversed(spans):
        text = text[:a] + new + text[b:]
    return text


def changed(edit, today):
    """(skill, rule) of the text as it would be; Refused when the changes no longer fit."""
    changes = json.loads(edit["changes_json"])
    if edit["target"]:
        return today, changes[0]["new"]
    return apply(today, spans_of(changes, today)), ""


def attempt(skill, situation, rule=""):
    """What one item of `try` holds."""
    text = "THE PROCEDURE:\n<procedure>\n%s\n</procedure>\n" % skill
    if rule:
        text += "\nRULES OF THIS PROJECT:\n<rules>\n%s\n</rules>\n" % rule
    return text + "\nWHERE YOU ARE NOW:\n<situation>\n%s\n</situation>\n" % situation


def too_long(edit, today):
    """Whether the edit can never be tried: with the text as it is, or as it would be, one item of `try` has no room
    for a situation. Room is kept for the longest one, so that `cast` never has to leave out, run after run, what
    only a short situation would fit beside."""
    worst = "\U0001f600" * SITUATION_CHARS
    texts = [attempt(today, worst)]
    try:
        skill, rule = changed(edit, today)
        texts.append(attempt(skill, worst, rule))
    except (Refused, ValueError, KeyError, IndexError, TypeError):
        pass  # `cast` says that
    return any(len(t.encode("utf-8")) > sk_list.MAX_ITEM_BYTES for t in texts)


def check_skill(changes, text, grown):
    """An edit of the skill's own text. grown is the words accepted edits have added to it."""
    start, spans = sk_text.body_start(text), spans_of(changes, text)
    if start is None or spans[0][0] < start:
        raise Refused("it changes more than the body")
    after = apply(text, spans)
    if sk_text.body_start(after) != start or after[:start] != text[:start]:
        raise Refused("it changes more than the body")
    if sk_text.runs_a_command(text, after, changes):
        raise Refused("it would run a command while the skill loads")
    # What `collect` would close the next day is never opened.
    if collect.why_closed(changes, text, text):
        raise Refused("the skill already has these words")
    base = sk_text.words(text) - grown
    if grown > 0 and grown * 5 >= base and sk_text.words_added(changes) >= 0:
        raise Refused("the skill has grown by a fifth, so only a shortening passes")


def grown_by_answers(conn, skill):
    """The words the edits the person used have added to the skill."""
    rows = conn.execute("select e.changes_json from edit e join lesson l on l.tier = e.tier and l.id = e.lesson "
                        "where l.skill = ? and e.answer = ? and e.target = ''", (skill, sk_db.USED))
    return sum(sk_text.words_added(json.loads(r[0])) for r in rows)


def usable(look, answer, asked, target):
    """The changes of one edit of the answer; Refused says why there are none."""
    changes = read_changes(field(answer, "changes"))
    if asked["failed"] and same_words(changes, json.loads(asked["failed"]), sk_db.today_text(look.conn, look.skill)):
        raise Refused("these are the words that did not work")
    if target:
        check_rule(changes, [r["body"] for r in sk_db.rules(look.conn)])
    else:
        check_skill(changes, sk_db.today_text(look.conn, look.skill), grown_by_answers(look.conn, look.skill))
    return changes


def pairs(changes):
    """The changes in no order, their words folded."""
    return collections.Counter((sk_text.fold(c["old"]), sk_text.fold(c["new"])) for c in changes)


def core(change):
    """The change without the lines and sentences that its old and new words both begin with, and end with."""
    old, new = sk_text.sentences(change["old"]), sk_text.sentences(change["new"])
    shared, head, tail = min(len(old), len(new)), 0, 0
    while head < shared and old[head] == new[head]:
        head += 1
    while tail < shared - head and old[-1 - tail] == new[-1 - tail]:
        tail += 1
    return " ".join(old[head:len(old) - tail]), " ".join(new[head:len(new) - tail])


def cores(changes):
    """What the changes change, in no order: it stays the same when the skill's text around it changes."""
    return collections.Counter(c for c in map(core, changes) if c != ("", ""))


def result(changes, text):
    """The text after the changes, folded; None when they cannot be applied to it."""
    try:
        return sk_text.fold(apply(text, spans_of(changes, text)))
    except Refused:
        return None


def same_words(changes, before, text, answered=False):
    """Whether changes say what `before` said: the same changes in any order, whatever unchanged lines stand around
    them, or the same skill after them. A rule with more beside it is the same only for one the person answered, which
    it has to hold as whole sentences."""
    if pairs(changes) == pairs(before) or cores(changes) and cores(changes) == cores(before):
        return True
    if not changes[0]["old"] and not before[0]["old"]:
        return answered and sk_text.holds_sentences(changes[0]["new"], before[0]["new"])
    after = result(changes, text)
    return after is not None and after == result(before, text)


def words_taken(look, lesson_id, changes):
    """Why these words are not opened under this lesson, as write_edit names it; "" when no other edit says them.
    write_edit knows one lesson and one order only, and the same thing said in other words is another lesson."""
    text = sk_db.today_text(look.conn, look.skill)
    rows = look.conn.execute(
        "select e.tier, e.lesson, e.state, e.answer, e.changes_json, e.was_json from edit e join lesson l "
        "on l.tier = e.tier and l.id = e.lesson where l.skill = ?", (look.skill,)).fetchall()
    there = False
    for r in rows:
        before = json.loads(r["changes_json"])
        same = same_words(changes, before, text, answered=bool(r["answer"]))
        # What the person answered is not asked again with more changes beside it either.
        held = not pairs(before) - pairs(changes) or cores(before) and not cores(before) - cores(changes)
        if r["answer"] and (same or held):
            return r["answer"]
        if same and r["state"] == sk_db.FOLDED:
            return "folded"
        if r["was_json"] and same_words(changes, json.loads(r["was_json"]), text):
            return "rewritten"
        # Its own words, in their own order, are write_edit's to know.
        there = there or (same and r["state"] in sk_db.OPEN_STATES and r["tier"] == look.tier
                          and (r["lesson"] != lesson_id or before != changes))
    return "there" if there else ""


def fold_failed(look, edit_id):
    """A suggestion that changed nothing had its one chance to be written again."""
    look.conn.execute("update edit set state = ? where tier = ? and id = ? and state in (?, ?)",
                      (sk_db.FOLDED, look.tier, edit_id) + FAILED)


def retry_message(lines):
    return ("Your answer could not be used: no edit in it passed the check.\n" + "".join("- %s\n" % x for x in lines) +
            "Answer again with a verdict for every lesson of in/pick/lessons.json. An edit's old words are copied "
            "exactly from the body of in/pick/skill.md and occur there once. When nothing can be changed, give "
            "another verdict than edit.")


def take_verdicts(look, judge, suggest):
    """Store what the answer is good for. Returns the message to send `suggest` back with, "" to go on."""
    conn, app_run, target = look.conn, look.app_run, judge["target"]
    asked = {j["id"]: j for j in judge["lessons"]}
    answers, strangers = {}, 0
    for v in items(field(suggest, "verdicts")):
        lesson_id = string(v, "lesson")
        if field(v, "verdict") not in VERDICTS:
            continue
        if lesson_id in asked:
            answers.setdefault(lesson_id, v)
        else:
            strangers += field(v, "verdict") == "edit"
    edits, bad = {}, {}
    for lesson_id, v in answers.items():
        if v["verdict"] == "edit":
            try:
                edits[lesson_id] = usable(look, v, asked[lesson_id], target)
            except Refused as why:
                bad[lesson_id] = str(why)
    if not edits and (bad or strangers) and not sk_db.get_value(conn, app_run, "retried"):
        sk_db.set_value(conn, app_run, "retried", True)
        sk_db.set_value(conn, app_run, "unjudged", True)
        look.say("no edit of the first answer could be used, so it was asked for again.")
        lines = ["%s: %s" % (i, why) for i, why in bad.items()]
        if strangers:
            lines.append("an edit was for a lesson that is not in the list")
        return retry_message(lines)
    sk_db.set_value(conn, app_run, "unjudged", False)
    store(look, judge, answers, edits, bad)
    if strangers:
        look.say("%s for a lesson that was not asked about."
                 % counted(strangers, "edit was", "edits were"))
    return ""


def store(look, judge, answers, edits, bad):
    conn, app_run = look.conn, look.app_run
    wrote = sk_db.get_value(conn, app_run, "wrote", [])
    # Room for new suggestions, those this run has written already not counted: the step may run again.
    room = sk_rules.MAX_OPEN - sum(e["id"] not in wrote
                                   for e in sk_db.held_places(conn, look.skill, look.tier))
    sha = conn.execute("select sha from skill where name = ?", (look.skill,)).fetchone()[0]
    rules = [r["body"] for r in sk_db.rules(conn)]
    kinds, waits = dict.fromkeys(VERDICTS + ("none",), 0), 0
    for j in judge["lessons"]:
        lesson_id, rework = j["id"], j["rework"]
        answer = answers.get(lesson_id)
        kind = answer["verdict"] if answer else "none"
        kinds[kind] += 1
        if lesson_id in edits:
            if not rework and room <= 0:
                waits += 1
                continue
            changes = edits[lesson_id]
            conflict = sk_text.rules_line(string(answer, "conflict"), rules)
            text = "" if judge["target"] else sk_db.today_text(conn, look.skill)
            edit_id, why = "", words_taken(look, lesson_id, changes)
            if not why:
                edit_id, why = sk_db.write_edit(
                    conn, look.tier, lesson_id, changes, sha,
                    marks=sk_text.marks(changes, text, look.tier, conflict), conflict=conflict, rewrite=rework,
                    target=judge["target"])
            sk_db.set_pending(conn, look.tier, lesson_id, False)
            if why:
                fold_failed(look, rework)
                look.say("no edit for %s: %s." % (lesson_id, REFUSED[why]))
                continue
            if edit_id not in wrote:
                wrote.append(edit_id)
            room -= not rework
            continue
        if lesson_id in bad:
            look.say("no edit for %s: %s." % (lesson_id, bad[lesson_id]))
        if rework:
            fold_failed(look, rework)
        if answer:  # one that got no verdict waits
            sk_db.set_pending(conn, look.tier, lesson_id, False)
    sk_db.set_value(conn, app_run, "wrote", wrote)
    if waits:
        look.say("%s: %d are open already." % (counted(waits, "suggestion waits", "suggestions wait"),
                                              sk_rules.MAX_OPEN))
    look.say("%s asked about: %s, %d already in the skill, %d for the project's rules, %d said once only, "
             "%d out of date, %d not answered."
             % (counted(len(judge["lessons"]), "lesson", "lessons"), counted(kinds["edit"], "edit", "edits"),
                kinds["covered"], kinds["project"], kinds["once"], kinds["obsolete"], kinds["none"]))


def normal_lines(look):
    """Messages the agent got right: an approval, of a run whose every message was read and holds no correction and no
    wish. The newest runs, one message of each."""
    rows = look.conn.execute(
        "select l.id, l.before, l.text, r.id as run from line l join run r on r.tier = l.tier and r.id = l.run "
        "where r.skill = ? and l.tier = ? and l.mark = 'approval' and not exists(select 1 from line o "
        "where o.tier = r.tier and o.run = r.id and o.mark in ('', 'correction', 'wish')) "
        "order by r.start desc, r.id, l.rowid", (look.skill, look.tier)).fetchall()
    out, runs = [], set()
    for r in rows:
        if r["run"] not in runs and len(out) < sk_rules.NORMAL:
            runs.add(r["run"])
            out.append({"line": r["id"], "before": r["before"], "said": sk_text.cut(r["text"], 1000)})
    return out


def exchanges(proof):
    """At most 3 messages of a lesson's evidence, each once, one of each conversation before a second of one."""
    first, more, lines, sessions = [], [], set(), set()
    for v in proof:
        if v["line"] and v["line"] not in lines:
            lines.add(v["line"])
            session = v["session"] if v["session"] not in collect.NO_SESSION else v["line"]
            (more if session in sessions else first).append(v)
            sessions.add(session)
    return (first + more)[:3]


def fold_too_long(look):
    today = sk_db.today_text(look.conn, look.skill)
    long = [e for e in sk_db.untested(look.conn, look.skill, look.tier) if today and too_long(e, today)]
    for e in long:
        sk_db.set_tried(look.conn, look.tier, e["id"], sk_db.FOLDED, e["tries"])
    if long:
        kept = sk_db.get_value(look.conn, look.app_run, "too_long", [])
        sk_db.set_value(look.conn, look.app_run, "too_long", kept + [e["id"] for e in long])


def tries_file(look):
    fold_too_long(look)
    lessons = []
    for e in sk_db.untested(look.conn, look.skill, look.tier):
        said = exchanges(sk_db.evidence(look.conn, look.tier, e["lesson"]))
        lessons.append({"id": e["id"], "lesson": e["lesson_text"], "expected": e["expected"],
                        "exchanges": [{"before": v["before"], "said": sk_text.cut(v["text"], 1000)} for v in said]})
    if not lessons:
        return {"lessons": [], "normal_lines": []}
    name = sk_text.one_line(look.skill, sk_rules.TARGET_CHARS)  # what `scenes` writes situations for
    return {"skill": name, "lessons": lessons, "normal_lines": normal_lines(look)}


def main(clock=time.time):
    app_run = sk_io.app_run()
    suggest = sk_io.read_input("suggest")
    conn = sk_db.connect(os.path.join("state", "state.db"))
    try:
        chosen = sk_db.chosen(conn, app_run)
        message, tries = "", {"lessons": [], "normal_lines": []}
        if chosen and chosen["due"]:
            look = Look(conn, app_run, chosen)
            judge = sk_db.get_value(conn, app_run, "judge", {"target": "", "lessons": []})
            if judge["lessons"] and suggest is None:
                sk_db.set_value(conn, app_run, "unjudged", True)
                look.say("no edit was suggested this time.")
            elif judge["lessons"]:
                message = take_verdicts(look, judge, suggest)
            tries = tries_file(look)
        sk_io.write_file("tries.json", json.dumps(tries, ensure_ascii=False, indent=1))
        sk_io.write_output({"check": "retry" if message else "pass", "message": message,
                            "tries": len(tries["lessons"])})
        conn.commit()
    finally:
        conn.close()
    return 0


if __name__ == "__main__":
    sys.exit(sk_io.guard("check", main))
