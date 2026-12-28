"""The step `report`: judge what was tried, keep what came of it, and write report.md and report.json.

The verdict, by code. A situation is scored when the judge gave both its answers a score. An edit is offered when the
changed text did better in 3 or more of the 5 and no normal case went from yes to no; worse when it did worse in 2 or
more, or a normal case went from yes to no; else it has no effect. Worse comes first. One that is worse or has no effect
is written again once, on a later run, and folded after that. With fewer than 4 scored situations, or a normal case
that was cast and not scored where the edit would be offered, it is not tested: it stays new, and after 3 such tests
it is folded. An edit the money or the time did not reach is not counted, unless it was first in the list, so that the
count cannot stand still. A run that failed never gets here, so it counts nothing.

report.json holds every open offered suggestion of a picked skill, on a day with nothing due too, and one entry for
each stopped side. CuliBox refuses the whole list for one string it does not take: an entry that would hold one is left
out and said. report.md is shown as markdown, so what a person, a note, a skill or an agent wrote is escaped, or stands
in a fenced block that its own words cannot close.

out/output.json is {"version", "waiting", "needs_you"}."""
import json
import os
import re
import sys
import time

import sk_db
import sk_io
import sk_list
import sk_rules
import sk_text
from pick import counted, field, items

# CuliBox's limits of its findings list (internal/apps/findings).
MAX_FINDINGS = 500
MAX_JSON = 3 << 20  # CuliBox reads 4 MiB
TITLE_CHARS = LINE_CHARS = 200
# The run page draws a report.md of at most 256 KiB.
MD_LIMIT = 240 << 10
MD_REST = 60 << 10  # what stays free for the sections after the suggestions
NOTE_CHARS, HEARD_NOTE_CHARS, SHOWN_QUOTES, SHOWN_NOTES = 16000, 1500, 10, 3

SIDES = {sk_db.HOST: "Host", sk_db.BOX: "boxes"}
SCORES = {"no": 0, "partly": 1, "yes": 2}
OFFER, UNTESTED = "offer", "untested"
OPTIONS = [("used", "Used it"), ("no", "Not useful"), ("later", "Later")]
GO_ON = [(sk_db.GO_ON, "Keep looking")]
# What a suggestion is to be looked at for, in this order.
CAREFUL = (("removes", "removes words"), ("conflict", "disagrees with a rules line"),
           ("loosens", "may loosen an approval, review, test or warning"),
           ("further", "may go further than what was said"), ("code", "adds code"), ("address", "adds a web address"),
           ("path", "adds a file path"))
UNCHECKED = {"loosens": "loosening was not checked", "further": "going further was not checked"}


# ---- the verdict ----

def scored(out, order):
    """{"before", "after"} as numbers from one answer of `compare`; None when it does not score both."""
    seen = {}
    for entry in items(field(out, "scores")):
        number, score = field(entry, "answer"), field(entry, "score")
        if type(number) in (int, float) and number in (1, 2) and isinstance(score, str) and score in SCORES:
            seen.setdefault(int(number), set()).add(SCORES[score])
    if len(order) != 2 or any(len(seen.get(n, ())) != 1 for n in (1, 2)):
        return None
    return {side: min(seen[n]) for n, side in enumerate(order, 1)}


def verdict(sits, normals, normal_asked):
    """sits and normals: the scored cases as {"before", "after"}."""
    if len(sits) < sk_rules.MIN_SCORED:
        return UNTESTED
    better = sum(x["after"] > x["before"] for x in sits)
    worse = sum(x["after"] < x["before"] for x in sits)
    if worse >= sk_rules.WORSE or any(x["before"] == SCORES["yes"] and x["after"] == SCORES["no"] for x in normals):
        return sk_db.WORSE
    if better < sk_rules.BETTER:
        return sk_db.NO_EFFECT
    return OFFER if len(normals) == normal_asked else UNTESTED  # nothing is offered past a check that did not happen


def said_yes_or_no(value):
    return value if isinstance(value, bool) else None


def failed_answer(kept, found, state):
    """One answer given with the changed text, of a case that shows why it was not offered."""
    worse = state == sk_db.WORSE
    for kind in ("sit", "normal"):
        for number, x in sorted(found[kind].items()):
            if x["after"] < x["before"] or not worse and x["after"] <= x["before"]:
                return kept["failed"][kind].get(str(number), "")
    return ""


def judge(conn, app_run, tier, dealt, results, now):
    """Keep what came of each dealt edit; returns [{"id", "what"}]."""
    done = []
    for place, kept in enumerate(dealt["edits"]):
        row = conn.execute("select * from edit where tier = ? and id = ?", (tier, kept["id"])).fetchone()
        if row is None or row["state"] != sk_db.NEW or kept["left"]:
            continue
        found, question, starved = {"sit": {}, "normal": {}}, None, kept["starved"]
        for ident, item in dealt["items"].items():
            if item["edit"] != kept["id"]:
                continue
            out, error = results.get(ident, (None, ""))
            if item["kind"] == "question":
                question = out
                continue
            starved = starved or error in sk_list.NOT_REACHED
            both = scored(out, item["order"])
            if both:
                found[item["kind"]][item["number"]] = both
        sits, normals = list(found["sit"].values()), list(found["normal"].values())
        what = verdict(sits, normals, kept["normal_asked"])
        if what == UNTESTED:
            if starved and place:  # the first of the list is always counted
                continue
            tries = row["tries"] + 1
            what = sk_db.FOLDED if tries >= sk_rules.MAX_TRIES else UNTESTED
            sk_db.set_tried(conn, tier, row["id"], sk_db.FOLDED if what == sk_db.FOLDED else sk_db.NEW, tries)
            done.append({"id": row["id"], "what": what, "why": UNTESTED})
            continue
        result = json.dumps({
            "better": sum(x["after"] > x["before"] for x in sits),
            "worse": sum(x["after"] < x["before"] for x in sits), "scored": len(sits), "normal": len(normals),
            "loosens": said_yes_or_no(field(question, "loosens")),
            "further": said_yes_or_no(field(question, "further")),
            "reason": sk_text.one_line(sk_io.text(field(question, "reason")), 500)})
        if what == OFFER:
            sk_db.set_tried(conn, tier, row["id"], sk_db.NEW, row["tries"], result)
            if finding_of(conn, sk_db.edit_row(conn, tier, row["id"])) is None:  # it would have no button, and hold one of the places for good
                sk_db.set_tried(conn, tier, row["id"], sk_db.FOLDED, row["tries"], result)
                done.append({"id": row["id"], "what": sk_db.FOLDED, "why": "unshown"})
                continue
            sk_db.offer(conn, tier, row["id"], now)
            done.append({"id": row["id"], "what": sk_db.OFFERED, "why": ""})
            continue
        state = sk_db.FOLDED if row["rewrites"] >= sk_rules.MAX_REWRITES else what
        sk_db.set_tried(conn, tier, row["id"], state, row["tries"], result, failed_answer(kept, found, what))
        done.append({"id": row["id"], "what": state, "why": what})
    return done


def end_of_look(conn, app_run, look, now):
    """End the chosen look when it got to its end; returns the runs it read, None when it did not end."""
    if not look or not look["due"] or sk_db.unanswered(conn, app_run):
        return None
    key = (look["skill"], look["tier"])
    before = sk_db.new_runs(conn, *key)
    # Edits it could try none of make it due again tomorrow: that is counted, so that it does not go on for ever.
    stuck = not sk_db.get_value(conn, app_run, "cast", []) and bool(sk_db.untested(conn, *key))
    sk_db.end_look(conn, app_run, now, counted=not stuck)
    read = sk_db.get_value(conn, app_run, "read")
    if read is None:
        read = before - sk_db.new_runs(conn, *key)
        sk_db.set_value(conn, app_run, "read", read)
    return read


# ---- words ----

def short(s):
    """s in one line of a finding."""
    return s if len(s) <= LINE_CHARS else sk_text.cut(s, LINE_CHARS - 1).rstrip() + "\u2026"


def name_of(skill):
    return sk_text.one_line(skill, sk_rules.TARGET_CHARS) or "a skill with no name"


def side_of(skill, tier):
    return "%s (%s)" % (name_of(skill), SIDES[tier])


def md_side(skill, tier):
    """side_of as markdown: the name escaped, the app's own words as they are."""
    return "%s (%s)" % (md(name_of(skill), 100), SIDES[tier])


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
    text = "".join(c for c in sk_io.text(value) if c in "\n\t" or c == "\ufe0f" or not sk_text.hidden(c))
    fence = "`" * max([3] + [len(run) + 1 for run in re.findall("`+", text)])
    return "%s\n%s\n%s" % (fence, text.strip("\n"), fence)


# ---- a finding ----

def kept_json(value, kind, otherwise):
    try:
        found = json.loads(value)
    except (TypeError, ValueError):
        return otherwise
    return found if isinstance(found, kind) else otherwise


def lines_of(conn, edit, changes):
    """The lines of an edit, in this order: who said it, how it did, what to look at, and its length."""
    sessions = len({v["session"] for v in sk_db.evidence(conn, edit["tier"], edit["lesson"])})
    out = ["Seen %s%s." % ("on the Host" if edit["tier"] == sk_db.HOST else "in boxes",
                          "" if not sessions else ", said once" if sessions == 1 else ", said %d times" % sessions)]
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
    found = set(m for m in kept_json(edit["marks_json"], list, []) if isinstance(m, str))
    found.update(k for k in UNCHECKED if said_yes_or_no(test.get(k)) is True)
    careful = [words for mark, words in CAREFUL if mark in found]
    careful += [words for key, words in UNCHECKED.items() if said_yes_or_no(test.get(key)) is None]
    if careful:
        out.append("Careful: %s." % "; ".join(careful))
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
    title = "%s: %s" % (side_of(edit["skill"], edit["tier"]), sk_text.one_line(edit["lesson_text"], 300))
    return entry_of(edit["id"], edit["skill"], title, OPTIONS, found)


def stopped_finding(skill, tier, ident):
    title = "%s: %d suggestions and none used, so it is no longer looked at." % (side_of(skill, tier),
                                                                              sk_rules.STOP_AFTER)
    return entry_of(ident, skill, title, GO_ON)


def fit_findings(found):
    """The findings CuliBox can take, as their lines of report.json."""
    out, size = [], 1 << 10
    for entry in found:
        line = sk_io.to_json(entry)
        more = len(line.encode("utf-8")) + 2
        if len(out) < MAX_FINDINGS and size + more <= MAX_JSON:
            out.append(line)
            size += more
    return out


# ---- report.md ----

def quotes_of(conn, tier, lesson_id, note_chars=NOTE_CHARS):
    """What was said, as lines, and the notes, whole up to note_chars, as blocks."""
    proof = sk_db.evidence(conn, tier, lesson_id)
    lines = ["- %s, %s: %s" % (md(v["how"], 20), md(v["at"][:10], 10), md(v["quote"]))
             for v in proof if v["line"]][:SHOWN_QUOTES]
    notes = [v["note_text"] for v in proof if v["note"]][:SHOWN_NOTES]
    out = ["What was said:\n\n" + "\n".join(lines)] if lines else []
    for note in notes:
        cut = sk_text.cut(note, note_chars)
        out.append("A saved note%s:\n\n%s" % ("" if cut == note else " (its beginning)", fenced(cut)))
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
        out.append("The rules line it disagrees with: %s" % md(edit["conflict"], 400))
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


def untested_lines(shown):
    out = []
    for edit in shown:
        if edit["state"] == sk_db.NEW:
            said = "It could not be tested yet (try %d of %d)." % (edit["tries"], sk_rules.MAX_TRIES) \
                if edit["tries"] else "It is not tested yet."
            out.append(lesson_line(edit, said))
    return out


_DID = {sk_db.NO_EFFECT: "It made no difference in the test", sk_db.WORSE: "It made things worse in the test"}


def tried_lines(conn, tier, shown, done):
    """The suggestions that were tried and are not offered: those that wait to be written again, and those this run
    set aside."""
    out = [lesson_line(edit, "%s, and is written again on a later run." % _DID[edit["state"]])
           for edit in shown if edit["state"] in _DID]
    for x in done:
        if x["what"] != sk_db.FOLDED:
            continue
        edit = sk_db.edit_row(conn, tier, x["id"])
        why = ("It could not be tested in %d tries" % sk_rules.MAX_TRIES if x["why"] == UNTESTED else
               "It could not be shown under Findings" if x["why"] == "unshown" else _DID[x["why"]])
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


def today_line(conn, app_run, look, read):
    if not look or not look["due"]:
        return "No look was due today."
    where = md_side(look["skill"], look["tier"])
    if read is None:
        return ("The look at %s did not get to its end: not everything was judged. It is taken again on a later run."
                % where)
    nothing = not (sk_db.get_value(conn, app_run, "cast") or sk_db.open_edits(conn, look["skill"], look["tier"])
                   or len(sk_db.open_edits(conn, look["skill"])) >= sk_rules.MAX_OPEN)
    return "Looked today at %s: %s read.%s" % (where, counted(read, "run", "runs"),
                                              " No change worth making." if nothing else "")


def markdown(conn, app_run, look, read, done, offered, stopped, unshown, unlisted):
    """report.md, within MD_LIMIT."""
    head = ["# Skill review", ""]
    last = last_look(conn)
    head.append("- Last look: %s, %s." % (md_side(last["skill"], last["tier"]), last["last_look"][:10])
                if last else "- No look has got to its end yet.")
    head.append("- " + today_line(conn, app_run, look, read))
    head.append("- Waiting for you: %s. The buttons are under Findings, below this report."
                % counted(len(offered), "suggestion", "suggestions") if offered else "- No suggestion waits for you.")
    if unlisted:
        head.append("- %d do not fit under Findings. They get buttons as you answer the others." % unlisted)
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
            parts.append("%d more are not written here." % more)
    shown = sk_db.shown_edits(conn)
    sections = [("Not tested yet", untested_lines(shown), "\n"),
                ("Tried and not offered", tried_lines(conn, look["tier"] if look else "", shown, done), "\n"),
                ("Heard once, not enough", heard_blocks(conn, app_run, look["tier"]) if look and look["due"] else [],
                 "\n\n"),
                ("Stopped", ["- %s: %d suggestions were shown and none was used, so it is not looked at. To go on, "
                             "press Keep looking under Findings." % (md_side(skill, tier), sk_rules.STOP_AFTER)
                             for skill, tier, _ in stopped], "\n"),
                ("Notes on this run", ["- " + md(x, 600) for x in sk_db.remarks(conn, app_run)], "\n")]
    foot = ("A suggestion is tested in words only: the test does not see your machine, your files or your tools.\n\n"
            "Your own rules for all projects are not read.")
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
        # With items dealt and no answer of `compare`, nothing was judged.
        if done is None and dealt is not None and (compare is not None or not dealt["items"]):
            done = judge(conn, app_run, look["tier"], dealt, sk_list.results(compare), now)
            sk_db.set_value(conn, app_run, "judged", done)
        read = end_of_look(conn, app_run, look, now)
        sk_db.stop_unused(conn, now)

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
        listed = fit_findings(found)
        last = last_look(conn)
        summary = {"at": now, "last_look": last["last_look"][:10] if last else "", "waiting": len(offered),
                   "needs_you": len(listed), "findings": len(found), "listed": len(listed)}
        sk_io.write_file("report.md", markdown(conn, app_run, look, read, done or [], offered, stopped, unshown,
                                               len(found) - len(listed)))
        sk_io.write_file("report.json", '{"findings":[\n%s\n],\n"summary":%s}\n' % (",\n".join(listed),
                                                                                  sk_io.to_json(summary)))
        sk_io.write_output({"version": 1, "waiting": len(offered), "needs_you": len(listed)})
        conn.commit()
    finally:
        conn.close()
    return 0


if __name__ == "__main__":
    sys.exit(sk_io.guard("report", main))
