"""report: report.md for the person and report.json for CuliBox, from the state alone. It writes nothing to it.

Silence means "nothing new", never "nothing was looked at": every open critical and high alert is here, and every
repository and owner that was not read. What needs the person is worked out from the present state on every run.

The state is read through sp_rules.repos(), never from the tables: a repository that left the project stays there.
Only the status "ok" says that a repository was read to its end; anything else, no status too, does not."""
import calendar
import json
import os
import re
import sys
import time
import unicodedata

import rank
import sp_db
import sp_io
import sp_rules

# The findings contract (CuliBox refuses the whole list for one entry that breaks it).
MAX_FINDINGS = 500
TITLE_LIMIT = 200
LABEL_LIMIT = 24
# The run page shows a report.md of at most 256 KiB; a bigger one would not be read at all.
MD_LIMIT = 240 << 10
MAX_ALERT_LINES = 100
MAX_SET_ASIDE_IDS = 50
# A repository that did not answer, or a list that was cut, needs the person after this long.
STALE_SECONDS = 24 * 3600
# And CISA's list, after this long without a read.
CISA_STALE_SECONDS = 7 * 24 * 3600

# Cn too: Python's tables are older than Go's, so a character Go calls a format character can be unknown here.
_DROPPED = ("Cc", "Cf", "Zl", "Zp", "Cs", "Cn")
_SPECIAL = re.compile(r"([\\`*_\[\]()#<>!|~{}&@])")
# An address a renderer makes a link on its own, in the middle of a word too.
_URL = re.compile(r"(?i)((?:https?|ftp)):(?=//)")
_WWW = re.compile(r"(?i)(www)\.")
_NUMBERED = re.compile(r"^([0-9]+)\.(?= |$)")  # a list needs the space: "2.0.0" is none
_DATE = re.compile(r"[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z")

SKIP = [("skip", "Skip")]
LEAVE = [("leave", "Leave it")]
INTERNET = [(sp_rules.ON_INTERNET, "On the internet"), (sp_rules.NOT_ON_INTERNET, "Not on the internet")]
# In this order; (in a title, in the report where the example is named).
SIGNS = (("deploy_workflow", "a workflow that deploys"), ("wrangler", "a Cloudflare setup file"),
         ("homepage", "a website address"), ("pages", "GitHub Pages"), ("release", "a release"))


# ---- words ----

def plain(value, limit):
    """value as a title or a button may be: no character that hides, reorders or breaks text, at most limit long."""
    return "".join(c for c in str(value) if unicodedata.category(c) not in _DROPPED)[:limit]


def md(value, limit=200):
    """Text from a stranger as markdown that shows that text and nothing else: one line, no tag, no link."""
    text = " ".join(plain(" ".join(str(value).split()), limit).split())
    text = _SPECIAL.sub(r"\\\1", text)
    text = _URL.sub(r"\1\\:", text)
    text = _WWW.sub(r"\1\\.", text)
    text = _NUMBERED.sub(r"\1\\.", text)
    return "\\" + text if text[:1] in ("-", "+", "=") else text


def when(at):
    """2026-12-26 14:17 (UTC)."""
    return "%s %s" % (at[:10], at[11:16]) if at and _DATE.fullmatch(at) else "an unknown time"


def day(at):
    return at[:10].replace("-", "") if at and _DATE.fullmatch(at) else "0"


def age(at, now):
    """The seconds since at; 0 when there is no date."""
    return now - calendar.timegm(time.strptime(at, "%Y-%m-%dT%H:%M:%SZ")) if at and _DATE.fullmatch(at) else 0


def count(n, one, many=None):
    return "%d %s" % (n, one if n == 1 else many or one + "s")


def finding(ident, group, title, options, aside):
    """One entry of report.json. Every title and label is made here."""
    return {"id": ident, "group": group, "title": plain(title, TITLE_LIMIT) or "finding", "collapsed": aside,
            "needs_you": not aside,
            "options": [{"id": i, "label": plain(label, LABEL_LIMIT)} for i, label in options]}


def fit(entries, limit, separator="\n"):
    """The entries, as many as go into limit bytes, and how many did not."""
    used, out = 0, []
    for entry in entries:
        used += len(entry.encode("utf-8")) + len(separator)
        if used > limit:
            break
        out.append(entry)
    return separator.join(out), len(entries) - len(out)


def bullets(entries, limit, cut="- and %(n)d more."):
    """entries are (line, alerts it speaks of): the lines that fit, and one that counts the rest and their alerts."""
    text, left = fit([line for line, _ in entries], limit)
    if left:
        alerts = sum(a for _, a in entries[len(entries) - left:])
        more = cut % {"n": left, "alerts": count(alerts, "alert")}
        text = text + "\n" + more if text else more
    return text


def size(texts):
    return sum(len(text.encode("utf-8")) + 2 for text in texts)


# ---- what there is to say ----

def signs_of(repo):
    signs = json.loads(repo["signs"]) if repo["signs"] else {}
    return signs.get("found", {}), bool(signs.get("missed"))


def question_title(repo):
    found, missed = signs_of(repo)
    words = [words for sign, words in SIGNS if sign in found]
    said = "Found: %s." % ", ".join(words) if words else \
        "Not every sign could be looked for." if missed else "No sign of it was found."
    return "Is %s on the internet? %s" % (plain(repo["repo"], 80), said)


def question_line(repo):
    found, missed = signs_of(repo)
    named = []
    for sign, words in SIGNS:
        if sign in found:
            named.append("%s (%s)" % (words, md(found[sign], 120)) if found[sign] else words)
    said = "Found: %s." % "; ".join(named) if named else "" if missed else "No sign of it was found."
    if missed:
        said = (said + " Not every place could be looked at.").strip()
    return "- %s. %s" % (md(repo["repo"]), said)


def packages(alerts):
    """"left-pad", or "left-pad and 2 more"."""
    names = list(dict.fromkeys(plain(a["package"] or "", 50) or "a package with no name" for a in alerts))
    return names[0] + (" and %d more" % (len(names) - 1) if len(names) > 1 else "")


def fix_title(fix):
    alerts = fix["alerts"]
    folder = plain(fix["folder"], 41)
    if len(folder) > 40:  # a name cut without a word reads as another folder
        folder = folder[:39] + "\u2026"
    where = plain(fix["repo"]["repo"], 80) + (" (%s)" % folder if fix["folder"] else "")
    fixable = [a for a in alerts if a["fixed"]]
    what = "update %s" % packages(fixable) if fixable else "no fix yet for %s" % packages(alerts)
    critical = sum(a["severity"] == "critical" for a in alerts)
    counts = count(len(alerts), "alert") + (", %d critical" % critical if critical else "")
    if any(a["exploited"] for a in alerts):
        counts += ", attackers use one now"
    # The warning and the counts first: a title is cut at its end.
    return "%s: %s. %s%s." % (where, counts, what[:1].upper(), what[1:])


def fix_where(fix):
    folder = ", folder %s" % md(fix["folder"], 120) if fix["folder"] else ""
    ecosystem = " (%s)" % md(fix["ecosystem"], 30) if fix["ecosystem"] else ""
    return md(fix["repo"]["repo"]) + folder + ecosystem


def alert_line(alert):
    line = "- %s: %s%s." % (alert["severity"].capitalize(), md(alert["package"] or "a package with no name", 100),
                            " (used only to build and test)" if alert["scope"] == "development" else "")
    line += " Update to %s or newer." % md(alert["fixed"], 60) if alert["fixed"] else " No version fixes this yet."
    if alert["exploited"]:
        line += " Attackers use this hole now."
    return line + (" " + md(alert["id"], 40) if alert["id"] else "")


def old_list(repo):
    """Why the list of a repository that was not read to its end is not all there is now."""
    status, at = repo["status"], when(repo["listed_at"])
    if status == sp_rules.CUT:
        return "The list was not read to its end, so there may be more alerts."
    if status == sp_rules.ARCHIVED:
        return "This repository is archived on GitHub, so this list from %s is not read again." % at
    if status == sp_rules.ALERTS_OFF:
        return "Dependabot alerts are off for this repository, so this list is from %s." % at
    if status == sp_rules.UNREADABLE:
        return "This repository cannot be read now. This list is from %s." % at
    return "Not read this time: this list is from %s." % at


def fix_block(number, fix):
    repo = fix["repo"]
    out = ["### %d. %s" % (number, fix_where(fix)), "",
           "On the internet: yes, you said so." if repo["answer"] == sp_rules.ON_INTERNET
           else "On the internet: you have not answered yet, so it is treated as if it is."]
    if repo["status"] != sp_rules.OK:
        out += ["", old_list(repo)]
        if repo["name_missing"] and repo["status"] != sp_rules.CUT:
            out += ["", "It was renamed or taken out of the GitHub App."]
    shown = fix["alerts"][:MAX_ALERT_LINES]
    out += [""] + [alert_line(a) for a in shown]
    rest = fix["alerts"][len(shown):]
    if rest:
        out.append("- and %s in this folder (%d critical). Update all its packages." % (
            count(len(rest), "more alert", "more alerts"), sum(a["severity"] == "critical" for a in rest)))
    return "\n".join(out) + "\n"


def not_read(repo, missing, now):
    """(id, words, what to do) when this repository alone needs the person, else None. words hold %s for its name."""
    name, status = repo["repo"], repo["status"]
    stale = status in (sp_rules.FAILED, sp_rules.CUT) and age(repo["failing_at"], now) >= STALE_SECONDS
    at = repo["failing_at"] if stale else repo["status_at"]
    since = when(at)
    if status == sp_rules.ALERTS_OFF:
        kind, words = "off", "Dependabot alerts are off for %s, so it is not watched."
        todo = "Turn on Dependabot alerts in the repository's settings on GitHub."
    elif status == sp_rules.UNREADABLE:
        kind, words = "unread", "%s cannot be read, so it is not watched."
        todo = "Check that the GitHub App may reach this repository."
    elif stale and status == sp_rules.CUT:
        kind, words = "stale", "The alerts of %%s have not been read to the end since %s." % since
        todo = "Open its alerts on GitHub and work through them there."
    elif stale:
        kind, words = "stale", "%%s has not been read since %s." % since
        todo = "Run the app again. If this stays, check the repository on GitHub."
    else:
        return None
    if name.lower() in missing and status != sp_rules.CUT:
        words = "%s was renamed or taken out of the GitHub App, so it is not watched."
        todo = "Put its new name in the project, or add it to the GitHub App again."
    return "%s-%s-%s" % (kind, rank.short_hash(name.lower()), day(at)), words, todo


def problems_of(conn, watched, now):
    """The repositories and owners that were not read and need the person: {id, title, line}."""
    missing = {name.lower() for name in sp_rules.get_meta(conn, "missing", [])}
    refused = {key: value for key, value in sp_rules.get_meta(conn, "owners", {}).items()
               if value["status"] == "refused"}
    out, folded = [], {}
    for repo in watched:
        key = repo["repo"].partition("/")[0].lower()
        if key in refused and repo["status"] == sp_rules.UNREADABLE:
            folded.setdefault(key, []).append(repo["repo"])
            repo["problem"] = True
            continue
        got = not_read(repo, missing, now)
        if got:
            repo["problem"] = True
            ident, words, todo = got
            last = " The last list is from %s." % when(repo["listed_at"]) if repo["listed_at"] else ""
            # A title shortens a long name; the report has it whole.
            line = "- %s %s%s" % (md(words % repo["repo"], 300), md(todo), last)
            if repo["status"] in (sp_rules.ALERTS_OFF, sp_rules.UNREADABLE):
                line += " First seen %s." % when(repo["status_at"])
            out.append({"id": ident, "title": words % plain(repo["repo"], 90), "line": line})
    for key, names in sorted(folded.items()):
        owner, since = refused[key]["owner"], refused[key]["since"]
        title = "CuliBox got no GitHub access for %s, so %s not watched." % (
            plain(owner, 60), count(len(names), "repository is", "repositories are"))
        # A refusal does not say which of the two it is.
        todo = ("On GitHub, check that the App of this project is installed for %s and may read Dependabot alerts, "
                "code and metadata." % plain(owner, 60))
        line = "- %s %s First seen %s. Not read: %s." % (
            md(title), md(todo, 300), when(since), ", ".join(md(n) for n in names))
        out.insert(0, {"id": "owner-%s-%s" % (rank.short_hash(key), day(since)), "title": title, "line": line})
    cisa = cisa_problem(conn, now)
    return out + [cisa] if cisa else out


def cisa_problem(conn, now):
    """CISA's list not read for 7 days: nothing new can be marked as used by attackers, and nobody would know."""
    began = sp_rules.get_meta(conn, "cisa_failed_at")
    if age(began, now) < CISA_STALE_SECONDS:
        return None
    last = sp_rules.get_meta(conn, "cisa_at")
    title = "The list of holes attackers use (from CISA) could not be read since %s, so this report cannot mark %s." % (
        when(began), "new ones" if last else "them")
    # No text from a stranger is in the title: only these words and a date.
    line = "- %s %s%s" % (title, md("Check that the project allows www.cisa.gov, then run the app again."),
                          " The list read on %s is still used." % when(last) if last else "")
    return {"id": "cisa-%s" % day(began), "title": title, "line": line}


def watched_line(repo, alerts):
    """One repository that has no entry above: what was read of it, in counts."""
    status, said = repo["status"], []
    if repo["answer"] == sp_rules.NOT_ON_INTERNET and alerts:
        said.append("not on the internet (your answer).")
    if status == sp_rules.ARCHIVED:
        said.append("archived on GitHub, so its alerts are not read.")
    elif status == sp_rules.ALERTS_OFF:
        said.append("alerts are off, so it is not watched.")
    elif status == sp_rules.UNREADABLE:
        said.append("cannot be read, so it is not watched.")
    elif status not in (sp_rules.OK, sp_rules.CUT):
        said.append("not read this time.")
        if repo["name_missing"]:
            said.append("It was renamed or taken out of the GitHub App.")
    if alerts:
        critical = sum(a["severity"] == "critical" for a in alerts)
        parts = [count(critical, "critical", "critical")] if critical else []
        if len(alerts) > critical:
            parts.append("%d high" % (len(alerts) - critical))
        said.append("%s: %s." % (count(len(alerts), "open alert"), ", ".join(parts)))
        hot = sum(bool(a["exploited"]) for a in alerts)
        if hot:
            said.append("Attackers use %d of them now." % hot)
    if status == sp_rules.OK and not alerts:
        # "no open alert" only when there is none of any severity.
        said.append("GitHub lists no open alert." if repo["medium_low"] == 0
                    else "GitHub lists no open critical or high alert.")
    elif status == sp_rules.CUT:
        said.append("The list was not read to its end." if alerts else
                    "no critical or high alert in the part that was read. The list was not read to its end.")
    elif status != sp_rules.OK and status != sp_rules.ARCHIVED:
        if not repo["listed_at"]:
            said.append("It was never read.")
        elif alerts:
            said.append("That list is from %s." % when(repo["listed_at"]))
        else:
            said.append("When last read (%s), GitHub listed no open critical or high alert." % when(repo["listed_at"]))
    return "- %s: %s" % (md(repo["repo"]), " ".join(said))


def not_covered_line(entry):
    name, projects = md(entry["repo"]), md(", ".join(entry["projects"]), 120)
    if entry["why"] == "not_listed":
        return "- %s: in project %s, not in this one. Add it to this project to watch it here." % (name, projects)
    if entry["why"] == "token":
        return ("- %s: reached with a personal token, which apps do not use (project %s). Connect its owner with a "
                "GitHub App to watch it." % (name, projects))
    return "- %s: not watched (project %s)." % (name, projects)


# ---- the report ----

def gather(conn, answers, now):
    """Everything both files are made of."""
    repos = sp_rules.repos(conn)
    watched = [r for r in repos if not r["handled_by"]]
    missing = {name.lower() for name in sp_rules.get_meta(conn, "missing", [])}
    for repo in watched:
        repo["name_missing"] = repo["repo"].lower() in missing
        repo["problem"] = False  # problems_of sets it
    by_name = {r["repo"]: r for r in watched}
    fixes = rank.fixes(conn)
    alerts = {}
    for fix in fixes:
        fix["repo"] = by_name[fix["repo"]["repo"]]  # the row with what is said about it
        alerts.setdefault(fix["repo"]["repo"], []).extend(fix["alerts"])
    questions = [r for r in watched if r["asked_id"] and r["repo"] in alerts]
    problems = problems_of(conn, watched, now)
    for problem in problems:
        problem["left"] = answers.get(problem["id"]) == "leave"
    listed = [f for f in fixes if f["repo"]["answer"] != sp_rules.NOT_ON_INTERNET]
    for fix in listed:
        fix["skipped"] = answers.get(fix["id"]) == "skip"
    return {"watched": watched, "handled": [r for r in repos if r["handled_by"]], "alerts": alerts,
            "questions": questions, "problems": problems, "fixes": listed,
            "elsewhere": sp_rules.get_meta(conn, "elsewhere", []),
            "collected_at": sp_rules.get_meta(conn, "collected_at"),
            "cisa_at": sp_rules.get_meta(conn, "cisa_at"), "cisa_read": sp_rules.get_meta(conn, "cisa_read")}


def entries(got):
    """report.json's list, in the order in which it is cut: questions, then what was not read, then the fixes."""
    def question(repo):
        return finding(repo["asked_id"], "internet", question_title(repo), INTERNET, repo["answer"] is not None)

    def problem(p):
        return finding(p["id"], "not-read", p["title"], LEAVE, p["left"])

    def fix(f):
        return finding(f["id"], "fix", fix_title(f), SKIP, f["skipped"])

    return ([question(r) for r in got["questions"] if r["answer"] is None]
            + [problem(p) for p in got["problems"] if not p["left"]]
            + [question(r) for r in got["questions"] if r["answer"] is not None]
            + [fix(f) for f in got["fixes"] if not f["skipped"]]
            + [problem(p) for p in got["problems"] if p["left"]]
            + [fix(f) for f in got["fixes"] if f["skipped"]])


def summary_lines(got, needs, more):
    watched = got["watched"]
    read = sum(r["status"] == sp_rules.OK for r in watched)
    out = ["# Security alerts", "",
           "GitHub raises an alert when a package that a repository uses has a known security hole. This report lists "
           "the open critical and high ones. It only reads: nothing was changed.", ""]
    if not watched:
        out.append("- No repository is watched by this app here.")
    else:
        out.append("- Repositories watched: %d. Read to the end this time: %d." % (len(watched), read))
        out.append("- Open critical and high alerts: %d." % sum(len(a) for a in got["alerts"].values()))
    if needs:
        out.append("- Waiting for you: %s. Their buttons are under Findings, below this report."
                   % count(needs, "entry", "entries"))
    else:
        out.append("- Nothing needs you.")
    if more:
        out.append("- Findings shows %d entries, and %d more do not fit there. They get buttons as you deal with "
                   "the others." % (MAX_FINDINGS, more))
    return "\n".join(out)


def questions_section(got, room):
    questions = got["questions"]
    if not questions:
        return ""
    unanswered = [(question_line(r), 0) for r in questions if r["answer"] is None]
    text = ["Until you answer, a repository is treated as if it is on the internet."]
    if unanswered:
        text.append(bullets(unanswered, min(30 << 10, room)))
    if len(unanswered) < len(questions):
        text.append("To change an earlier answer, open Set aside under Findings.")
    return "\n\n".join(text)


def watched_entries(got):
    """(repo, line, alerts) of every repository that may need a line under Watched only: one that was not read to
    its end, and one without a fix block (one that a problem line is about only for its alerts)."""
    blocks = {f["repo"]["repo"] for f in got["fixes"] if not f["skipped"]}
    out = []
    for repo in got["watched"]:
        alerts = got["alerts"].get(repo["repo"], [])
        if repo["problem"]:
            listed = bool(alerts) and repo["repo"] not in blocks
        else:
            listed = repo["status"] != sp_rules.OK or repo["repo"] not in blocks
        if listed:
            out.append((repo, watched_line(repo, alerts), len(alerts)))
    return out


def medium_low(got):
    others = sum(r["medium_low"] or 0 for r in got["watched"])
    if not others:
        return ""
    partial = any(r["status"] != sp_rules.OK or r["medium_low"] is None for r in got["watched"])
    return "%s%s medium or low. They are not listed here." % (
        "At least " if partial else "", count(others, "open alert is", "open alerts are"))


def skipped_entries(got):
    out = []
    for fix in got["fixes"]:
        if fix["skipped"]:
            ids = [a["id"] for a in fix["alerts"] if a["id"]]
            more = " and %d more" % (len(ids) - MAX_SET_ASIDE_IDS) if len(ids) > MAX_SET_ASIDE_IDS else ""
            out.append(("- %s: you skipped %s: %s%s. It comes back when there is something new to act on." % (
                fix_where(fix), count(len(fix["alerts"]), "alert"),
                ", ".join(md(i, 40) for i in ids[:MAX_SET_ASIDE_IDS]), more), len(fix["alerts"])))
    return out


def markdown(got, needs, more):
    """report.md, within MD_LIMIT. What names a repository that was not read is always written, whatever its size;
    everything else shares what room is left."""
    head = summary_lines(got, needs, more)
    problems = "\n".join(p["line"] for p in got["problems"] if not p["left"])
    left = "\n".join(p["line"] + " You chose to leave it." for p in got["problems"] if p["left"])
    watched = watched_entries(got)
    # GitHub's date stands only when this run read a list there; an entry that was not read says its own.
    read = any(r["status"] in (sp_rules.OK, sp_rules.CUT) for r in got["watched"])
    github = "GitHub %s, " % when(got["collected_at"]) if read else ""
    footer = ["Lists as of: %sCISA %s." % (
        github, "not read yet" if not got["cisa_at"] else
        when(got["cisa_at"]) + ("" if got["cisa_read"] else " (not read this time)"))]
    footer.append("Times are UTC. CISA is the US agency that lists the holes attackers are using.")

    # 4096: the headings and the fixed sentences.
    room = MD_LIMIT - 4096 - size([head, problems, left] + footer
                                  + [line for repo, line, _ in watched if repo["status"] != sp_rules.OK])

    def take(text):
        nonlocal room
        room = max(room - size([text]), 0)
        return text

    questions = take(questions_section(got, room))
    read_lines = take(bullets([(line, n) for repo, line, n in watched if repo["status"] == sp_rules.OK],
                              min(30 << 10, room), "- and %(n)d more, with %(alerts)s."))
    skipped = take(bullets(skipped_entries(got), min(20 << 10, room),
                           "- and %(n)d more skipped entries, with %(alerts)s."))
    not_covered = take(bullets([(not_covered_line(e), 0) for e in got["elsewhere"]], min(15 << 10, room)))
    handled = take(bullets([("- %s: watched by this app in project %s." % (md(r["repo"]), md(r["handled_by"], 80)), 0)
                            for r in got["handled"]], min(10 << 10, room)))

    # The fix blocks in the order of urgency, so that what does not fit is what can wait longest.
    open_fixes = [f for f in got["fixes"] if not f["skipped"]]
    _, unwritten = fit([fix_block(len(open_fixes), f) for f in open_fixes], room, "\n\n")
    written = open_fixes[:len(open_fixes) - unwritten]
    fixable = [f for f in written if any(a["fixed"] for a in f["alerts"])]
    no_fix = [f for f in written if not any(a["fixed"] for a in f["alerts"])]
    todo = "\n".join(fix_block(n, f) for n, f in enumerate(fixable, 1)).strip("\n")
    waiting = "\n".join(fix_block(n, f) for n, f in enumerate(no_fix, len(fixable) + 1)).strip("\n")

    # A repository that was not read and whose every block is written is named there.
    hidden = {f["repo"]["repo"] for f in open_fixes[len(written):]}
    in_blocks = {f["repo"]["repo"] for f in written} - hidden
    watched_lines = [line for repo, line, _ in watched
                     if repo["status"] != sp_rules.OK and repo["repo"] not in in_blocks]
    watched_text = "\n".join(watched_lines + ([read_lines] if read_lines else []))

    needs_text = []
    if todo:  # above the list of what was not read, so that it does not read as a part of it
        needs_text.append("In a numbered entry, update each package to at least the version shown. CuliBox changes "
                          "nothing itself. Skip sets an entry aside until there is something new to act on.")
    if problems:
        needs_text += ["### Not read", problems]
    if todo:
        needs_text.append(todo)
    if no_fix:
        needs_text.append("%s under No fix yet, further down." % count(len(no_fix), "entry is", "entries are"))
    if unwritten:
        needs_text.append("%s, with %s, not written here: the least urgent ones. GitHub lists them in each repository, "
                          "under Security." % (
                              count(unwritten, "more entry is", "more entries are"),
                              count(sum(len(f["alerts"]) for f in open_fixes[len(written):]), "alert")))
    unanswered = sum(r["answer"] is None for r in got["questions"])
    if unanswered:
        needs_text.append("%s under Is this on the internet?, below." % count(unanswered, "question is",
                                                                              "questions are"))

    sections = [
        ("Needs you", "\n\n".join(needs_text) or "Nothing."),
        ("Is this on the internet?", questions),
        ("No fix yet", "No version fixes these yet. Replace the package, or press Skip.\n\n" + waiting
         if waiting else ""),
        ("Set aside by you", "\n".join(text for text in (left, skipped) if text)),
        ("Watched only", watched_text),
        ("Medium and low", medium_low(got)),
        ("Not covered", "These repositories are not watched by this app here.\n\n" + not_covered
         if not_covered else ""),
        ("Handled by another project", handled),
    ]
    parts = [head] + ["## %s\n\n%s" % (title, text) for title, text in sections if text] + ["\n\n".join(footer)]
    return "\n\n".join(parts) + "\n"


def _write(name, text):
    os.makedirs("out", exist_ok=True)
    tmp = os.path.join("out", name + ".tmp")
    with open(tmp, "w", encoding="utf-8") as f:
        f.write(text)
    os.replace(tmp, os.path.join("out", name))


def main(clock=time.time):
    conn = sp_db.connect(os.path.join("state", "state.db"))
    try:
        got = gather(conn, sp_rules.read_feedback(), clock())
    finally:
        conn.close()
    if not got["collected_at"]:
        sys.stderr.write("report: nothing was collected, so there is nothing to report: run the app again\n")
        return 1
    listed = entries(got)
    cut = listed[:MAX_FINDINGS]
    needs = sum(f["needs_you"] for f in listed)
    summary = {"at": sp_rules.iso(clock()), "open_alerts": sum(len(a) for a in got["alerts"].values()),
               "needs_you": needs, "findings": len(listed), "listed": len(cut)}
    _write("report.md", markdown(got, needs, len(listed) - len(cut)))
    _write("report.json", json.dumps({"findings": cut, "summary": summary}, ensure_ascii=False, indent=2) + "\n")
    sp_io.write_output(dict(summary, version=1))
    return 0


if __name__ == "__main__":
    sys.exit(main())
