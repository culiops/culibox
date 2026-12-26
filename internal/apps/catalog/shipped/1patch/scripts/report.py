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


def bullets(lines, limit):
    text, left = fit(lines, limit)
    if left:
        text += "\n- and %d more." % left
    return text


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
    where = plain(fix["repo"]["repo"], 80) + (" (%s)" % plain(fix["folder"], 40) if fix["folder"] else "")
    fixable = [a for a in alerts if a["fixed"]]
    what = "update %s" % packages(fixable) if fixable else "no fix yet for %s" % packages(alerts)
    critical = sum(a["severity"] == "critical" for a in alerts)
    title = "%s: %s. %s%s." % (where, what, count(len(alerts), "alert"), ", %d critical" % critical if critical else "")
    if any(a["exploited"] for a in alerts):
        title += " Attackers use one now."
    return title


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


def fix_block(number, fix):
    repo = fix["repo"]
    out = ["### %d. %s" % (number, fix_where(fix)), "",
           "On the internet: yes, you said so." if repo["answer"] == sp_rules.ON_INTERNET
           else "On the internet: you have not answered yet, so it is treated as if it is."]
    if repo["status"] != sp_rules.OK:
        if repo["status"] == sp_rules.CUT:
            out += ["", "The list was not read to its end, so there may be more alerts."]
        else:
            out += ["", "Not read this time: this list is from %s." % when(repo["listed_at"])]
            if repo["name_missing"]:
                out += ["", "It was renamed or taken out of the GitHub App."]
    shown = fix["alerts"][:MAX_ALERT_LINES]
    out += [""] + [alert_line(a) for a in shown]
    rest = fix["alerts"][len(shown):]
    if rest:
        out.append("- and %s in this folder (%d critical). Update all its packages." % (
            count(len(rest), "more alert", "more alerts"), sum(a["severity"] == "critical" for a in rest)))
    return "\n".join(out) + "\n"


def not_read(repo, missing, now):
    """(id, title, what to do) when this repository alone needs the person, else None."""
    name, status = repo["repo"], repo["status"]
    short = plain(name, 90)
    renamed = name.lower() in missing
    stale = status in (sp_rules.FAILED, sp_rules.CUT) and age(repo["status_at"], now) >= STALE_SECONDS
    since = when(repo["status_at"])
    if status == sp_rules.ALERTS_OFF:
        kind, title = "off", "Dependabot alerts are off for %s, so it is not watched." % short
        todo = "Turn on Dependabot alerts in the repository's settings on GitHub."
    elif status == sp_rules.UNREADABLE:
        kind, title = "unread", "%s cannot be read, so it is not watched." % short
        todo = "Check that the GitHub App may reach this repository."
    elif stale and status == sp_rules.CUT:
        kind, title = "stale", "The alerts of %s have not been read to the end since %s." % (short, since)
        todo = "Open its alerts on GitHub and work through them there."
    elif stale:
        kind, title = "stale", "%s has not been read since %s." % (short, since)
        todo = "Run the app again. If this stays, check the repository on GitHub."
    else:
        return None
    if renamed and status != sp_rules.CUT:
        title = "%s was renamed or taken out of the GitHub App, so it is not watched." % short
        todo = "Put its new name in the project, or add it to the GitHub App again."
    ident = "%s-%s-%s" % (kind, rank.short_hash(name.lower()), day(repo["status_at"]))
    return ident, title, todo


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
            ident, title, todo = got
            last = " The last list is from %s." % when(repo["listed_at"]) if repo["listed_at"] else ""
            line = "- %s %s%s" % (md(title, 250), md(todo), last)
            if repo["status"] in (sp_rules.ALERTS_OFF, sp_rules.UNREADABLE):
                line += " First seen %s." % when(repo["status_at"])
            out.append({"id": ident, "title": title, "line": line})
    for key, names in sorted(folded.items()):
        owner, since = refused[key]["owner"], refused[key]["since"]
        title = "CuliBox got no GitHub access for %s, so %s not watched." % (
            plain(owner, 60), count(len(names), "repository is", "repositories are"))
        line = "- %s Check the project's GitHub connection. First seen %s. Not read: %s%s." % (
            md(title), when(since), ", ".join(md(n) for n in names[:20]),
            " and %d more" % (len(names) - 20) if len(names) > 20 else "")
        out.insert(0, {"id": "owner-%s-%s" % (rank.short_hash(key), day(since)), "title": title, "line": line})
    return out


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


def other_sections(got):
    """The sections that are not fix blocks, each held to a size: {title: text}, only those with something to say."""
    out = {}
    questions = got["questions"]
    if questions:
        unanswered = [question_line(r) for r in questions if r["answer"] is None]
        text = ["A repository on the internet is listed first. Until you answer, it is treated as if it is."]
        if unanswered:
            text.append(bullets(unanswered, 30 << 10))
        if len(unanswered) < len(questions):
            text.append("To change an earlier answer, open Set aside under Findings.")
        out["Is this on the internet?"] = "\n\n".join(text)

    # Every repository without a fix block; one that a problem line is about only for its alerts.
    above = {f["repo"]["repo"] for f in got["fixes"] if not f["skipped"]}
    lines = [watched_line(r, got["alerts"].get(r["repo"], [])) for r in got["watched"]
             if r["repo"] not in above and (r["repo"] in got["alerts"] or not r["problem"])]
    if lines:
        out["Watched only"] = bullets(lines, 30 << 10)

    others = sum(r["medium_low"] or 0 for r in got["watched"])
    partial = any(r["status"] != sp_rules.OK or r["medium_low"] is None for r in got["watched"])
    if others:
        out["Medium and low"] = "%s%s medium or low. They are not listed here." % (
            "At least " if partial else "", count(others, "open alert is", "open alerts are"))
    if got["elsewhere"]:
        out["Not covered"] = "These repositories are not watched by this app here.\n\n" + bullets(
            [not_covered_line(e) for e in got["elsewhere"]], 15 << 10)
    if got["handled"]:
        out["Handled by another project"] = bullets(
            ["- %s: watched by this app in project %s." % (md(r["repo"]), md(r["handled_by"], 80))
             for r in got["handled"]], 10 << 10)
    return out


def set_aside(got):
    lines = []
    for fix in got["fixes"]:
        if fix["skipped"]:
            ids = [a["id"] for a in fix["alerts"] if a["id"]]
            more = " and %d more" % (len(ids) - MAX_SET_ASIDE_IDS) if len(ids) > MAX_SET_ASIDE_IDS else ""
            lines.append("- %s: you skipped %s: %s%s. It comes back when something new joins it." % (
                fix_where(fix), count(len(fix["alerts"]), "alert"),
                ", ".join(md(i, 40) for i in ids[:MAX_SET_ASIDE_IDS]), more))
    lines += [p["line"] + " You chose to leave it." for p in got["problems"] if p["left"]]
    return bullets(lines, 20 << 10) if lines else ""


def markdown(got, needs, more):
    others = other_sections(got)
    aside = set_aside(got)
    open_problems = [p["line"] for p in got["problems"] if not p["left"]]
    problems = bullets(open_problems, 40 << 10) if open_problems else ""
    head = summary_lines(got, needs, more)

    footer = ["Lists as of: GitHub %s, CISA %s." % (
        when(got["collected_at"]),
        "not read yet" if not got["cisa_at"] else
        when(got["cisa_at"]) + ("" if got["cisa_read"] else " (not read this time)"))]
    footer.append("Times are UTC. CISA is the US agency that lists the holes attackers are using.")

    # The fix blocks take what the rest leaves: the rest is never cut for them.
    used = len("\n".join([head, problems, aside] + list(others.values()) + footer).encode("utf-8"))
    room = MD_LIMIT - used - 4096
    open_fixes = [f for f in got["fixes"] if not f["skipped"]]
    fixable = [f for f in open_fixes if any(a["fixed"] for a in f["alerts"])]
    no_fix = [f for f in open_fixes if not any(a["fixed"] for a in f["alerts"])]
    # One numbering for both, in the order of urgency.
    blocks = [fix_block(n, f) for n, f in enumerate(fixable + no_fix, 1)]
    written = []
    for group, size in ((fixable, blocks[:len(fixable)]), (no_fix, blocks[len(fixable):])):
        text, left = fit(size, room)
        room -= len(text.encode("utf-8"))
        if left:
            hidden = group[len(group) - left:]
            text += "\n%s, with %s, not written here. GitHub lists them in each repository, under Security." % (
                count(left, "more entry is", "more entries are"), count(sum(len(f["alerts"]) for f in hidden), "alert"))
        written.append(text.strip("\n"))
    todo, waiting = written

    needs_text = []
    if todo:  # above the list of what was not read, so that it does not read as a part of it
        needs_text.append("In a numbered entry, update each package to at least the version shown. CuliBox changes "
                          "nothing itself. Skip sets an entry aside until something new joins it.")
    if problems:
        needs_text += ["### Not read", problems]
    if todo:
        needs_text.append(todo)
    if no_fix:
        needs_text.append("%s under No fix yet, further down." % count(len(no_fix), "entry is", "entries are"))
    unanswered = sum(r["answer"] is None for r in got["questions"])
    if unanswered:
        needs_text.append("%s under Is this on the internet?, below." % count(unanswered, "question is",
                                                                              "questions are"))
    sections = [("Needs you", "\n\n".join(needs_text) or "Nothing.")]
    sections.append(("Is this on the internet?", others.get("Is this on the internet?")))
    sections.append(("No fix yet", "No version fixes these yet. Replace the package, or press Skip.\n\n" + waiting
                     if waiting else ""))
    sections.append(("Set aside by you", aside))
    sections += [(title, others.get(title)) for title in
                 ("Watched only", "Medium and low", "Not covered", "Handled by another project")]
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
