"""collect: the open alerts of each repository, and for one with a critical or high alert, the signs that it is on
the internet. It only reads GitHub.

What was not read is never stored as "no alerts": the repository gets a status that says so, its last list stays
with its date, and no alert is closed. Everything a repository's read gives is gathered first and written at once,
so one that fails half way leaves its rows as they were."""
import base64
import json
import os
import re
import sys
import time

import sp_db
import sp_github
import sp_io
import sp_rules
import sp_text
from sp_github import url_path

# Under the step's 20 minutes: a step the engine stops keeps nothing, and the same repositories would be first and
# too slow every time.
BUDGET_SECONDS = 15 * 60
# One list's pages: a slow or a very long one must leave time for the others.
PAGES_SECONDS = BUDGET_SECONDS // 3
MAX_WORKFLOWS = 30
MAX_WORKFLOW_BYTES = 100 << 10

# CuliBox's own rules for an owner and a repository.
_NAME = re.compile(r"[A-Za-z0-9-]{1,39}/(?!\.{1,2}$)[A-Za-z0-9._-]{1,100}")
_WORKFLOW = re.compile(r"\.github/workflows/[^/]+\.ya?ml")
_WRANGLER = ("wrangler.toml", "wrangler.json", "wrangler.jsonc")
_DEPLOY = re.compile("deploy", re.IGNORECASE)
# The signs that take a request of their own, which can fail.
_LOOKED_UP = ("deploy_workflow", "wrangler", "release")


def _listing():
    """(covered as {lower name: (name, handled_by)}, elsewhere) from CuliBox's list."""
    data = sp_io.read_input("_github", "repos.json")
    try:
        covered = {}
        for entry in data["covered"]:
            name = sp_text.clean(entry["repo"])
            covered.setdefault(name.lower(), (name, sp_text.clean(entry.get("handled_by")) or None))
        elsewhere = [{"repo": sp_text.clean(e["repo"]), "projects": [sp_text.clean(p) for p in e["projects"]],
                      "why": sp_text.clean(e["why"])} for e in data.get("elsewhere") or []]
    except (TypeError, KeyError, AttributeError):
        raise ValueError("CuliBox's list of repositories (in/_github/repos.json) is missing or cannot be read")
    return covered, elsewhere


def _blob(api, parts, entry):
    """A file's text by its blob id, or None when it could not be read."""
    sha, size = entry.get("sha"), entry.get("size")
    if not isinstance(sha, str) or not re.fullmatch("[0-9a-f]{40}|[0-9a-f]{64}", sha):
        return None
    if type(size) is int and size > MAX_WORKFLOW_BYTES:
        return None
    try:
        status, _, blob = api.get(url_path("repos", *parts, "git", "blobs", sha), limit=2 * MAX_WORKFLOW_BYTES)
        if status != 200 or blob.get("encoding") != "base64":
            return None
        data = base64.b64decode(blob["content"])
    except (sp_github.TooBig, AttributeError, KeyError, TypeError, ValueError):
        return None
    return data.decode("utf-8", "replace") if len(data) <= MAX_WORKFLOW_BYTES else None


def _tree(api, parts, info, found, late):
    """Wrangler files and a deploy workflow on the default branch. False when not everything could be looked at."""
    branch = info.get("default_branch")
    if not isinstance(branch, str):
        return False
    status, _, tree = api.get(url_path("repos", *parts, "git", "trees", branch, recursive=1))
    if status != 200 or not isinstance(tree, dict) or not isinstance(tree.get("tree"), list):
        return False
    whole = tree.get("truncated") is not True
    files = [e for e in tree["tree"] if isinstance(e, dict) and e.get("type") == "blob"
             and isinstance(e.get("path"), str)]
    workflows = []
    for entry in sorted(files, key=lambda e: e["path"]):
        if entry["path"].rpartition("/")[2] in _WRANGLER:
            found.setdefault("wrangler", sp_text.clean(entry["path"]))
        elif _WORKFLOW.fullmatch(entry["path"]):
            workflows.append(entry)
    for entry in workflows:
        if _DEPLOY.search(entry["path"].rpartition("/")[2]):
            found["deploy_workflow"] = sp_text.clean(entry["path"])
            return whole
    for number, entry in enumerate(workflows):
        if number >= MAX_WORKFLOWS or late():
            return False
        text = _blob(api, parts, entry)
        if text is None:
            whole = False
        elif _DEPLOY.search(text):
            found["deploy_workflow"] = sp_text.clean(entry["path"])
            break
    return whole


def _release(api, parts, info, found, late):
    status, _, releases = api.get(url_path("repos", *parts, "releases", per_page=1))
    if status != 200 or not isinstance(releases, list):
        return False
    for release in releases:
        if isinstance(release, dict) and release.get("draft") is not True:
            found["release"] = sp_text.clean(release.get("tag_name"))
    return True


def _signs(api, parts, info, late):
    """({"found": {sign: an example}, "missed": could not look everywhere}, whether the rate limit is used up)."""
    found, missed, limited = {}, False, False
    homepage = sp_text.clean(info.get("homepage")).strip()
    if homepage:
        found["homepage"] = homepage
    if info.get("has_pages") is True:
        found["pages"] = ""
    for look in (_tree, _release):
        if limited or late():
            missed = True
            break
        try:
            if not look(api, parts, info, found, late):
                missed = True
        except sp_github.Limited:
            missed = limited = True
        except (sp_github.Refused, sp_github.Unavailable):
            missed = True
    return {"found": found, "missed": missed}, limited


def _read(api, parts, late, clock):
    """What GitHub says of one repository: its status and, as far as they were read, private, alerts and signs."""
    status, _, info = api.get(url_path("repos", *parts))
    if status != 200:
        message = info.get("message") if isinstance(info, dict) else None
        return {"status": sp_rules.refusal(status, sp_text.clean(message))}
    if not isinstance(info, dict):
        raise sp_github.Unavailable("GitHub's answer could not be read")
    got = {"private": {True: 1, False: 0}.get(info.get("private"))}
    if info.get("archived") is True:
        return dict(got, status=sp_rules.ARCHIVED)
    began = clock()

    def enough():  # between two pages: what was read is kept, and the list is cut
        return late() or clock() - began > PAGES_SECONDS

    try:
        items, cut = api.pages(url_path("repos", *parts, "dependabot", "alerts", state="open", per_page=100),
                               stop=enough)
    except sp_github.Status as e:
        return dict(got, status=sp_rules.refusal(e.status, e.message))
    listed, others = sp_rules.alerts(items)
    got.update(status=sp_rules.CUT if cut else sp_rules.OK, alerts=listed, others=others)
    if listed:
        got["signs"], got["limited"] = _signs(api, parts, info, late)
    return got


def _keep(conn, name, got, now):
    """Write what _read gave into the repository's rows."""
    before, since, asked, asked_signs, answer, old_signs, failing = conn.execute(
        "select status, status_at, asked_id, asked_signs, answer, signs, failing_at from repo where repo = ?",
        (name,)).fetchone()
    status = got["status"]
    # status_at is since when it is not ok (or ok): from one trouble to another it stays.
    if not since or (before == sp_rules.OK) != (status == sp_rules.OK):
        since = now
    # failing_at is since when reads fail or are cut: an older trouble of another kind does not count towards it.
    failing = (failing or now) if status in (sp_rules.FAILED, sp_rules.CUT) else None
    conn.execute("update repo set status = ?, status_at = ?, failing_at = ?, private = coalesce(?, private) "
                 "where repo = ?", (status, since, failing, got.get("private"), name))
    listed = got.get("alerts")
    if listed is None:
        return
    for alert in listed.values():
        row = dict(alert, repo=name, first_seen=now)
        columns = list(row)
        conn.execute("insert into alert(%s) values (%s) on conflict(repo, number) do update set %s, closed_at = null"
                     % (", ".join(columns), ", ".join(":" + c for c in columns),
                        ", ".join("%s = excluded.%s" % (c, c) for c in columns if c != "first_seen")), row)
    if status == sp_rules.OK:  # only a list read to its end says what is no longer open
        numbers = conn.execute("select number from alert where repo = ? and closed_at is null", (name,)).fetchall()
        conn.executemany("update alert set closed_at = ? where repo = ? and number = ?",
                         [(now, name, n) for n, in numbers if n not in listed])
    conn.execute("update repo set listed_at = ?, medium_low = ? where repo = ?", (now, got["others"], name))
    if not listed:
        return
    signs = got["signs"]
    if signs["missed"] and old_signs:
        # What could not be looked up this time is not gone. homepage and pages came with the repository itself.
        kept = {sign: found for sign, found in json.loads(old_signs)["found"].items() if sign in _LOOKED_UP}
        signs = {"found": {**kept, **signs["found"]}, "missed": True}
    conn.execute("update repo set signs = ? where repo = ?",
                 (json.dumps(signs, ensure_ascii=False, sort_keys=True), name))
    seen = set(signs["found"])
    before_signs = set(json.loads(asked_signs or "[]"))
    # Every sign ever shown with the question stays in the set, so that a new question never has the id of an
    # answered one.
    shown = sorted(before_signs | seen)
    if asked is None or (answer == sp_rules.NOT_ON_INTERNET and seen - before_signs):
        conn.execute("update repo set asked_id = ?, asked_signs = ?, answer = null where repo = ?",
                     (sp_rules.question_id(name, shown), json.dumps(shown), name))
    elif answer != sp_rules.NOT_ON_INTERNET:
        # Still open, or "on the internet": a later "not" is said with this sign in view.
        conn.execute("update repo set asked_signs = ? where repo = ?", (json.dumps(shown), name))


def _collect(conn, covered, elsewhere, answers, clock, sleep):
    """Read every covered repository that no other project handles. Returns their statuses by name."""
    started = clock()
    now = sp_rules.iso(started)

    def late():
        return clock() - started > BUDGET_SECONDS

    for name, asked in conn.execute("select repo, asked_id from repo where asked_id is not null").fetchall():
        if answers.get(asked) in (sp_rules.ON_INTERNET, sp_rules.NOT_ON_INTERNET):
            conn.execute("update repo set answer = ? where repo = ?", (answers[asked], name))

    # A repository that is not covered has no status: if it comes back, its trouble did not last meanwhile.
    for name, in conn.execute("select repo from repo").fetchall():
        if name.lower() not in covered:
            conn.execute("update repo set status = null, status_at = null, failing_at = null where repo = ?", (name,))

    todo = []
    for name, handled_by in covered.values():
        conn.execute("insert or ignore into repo(repo) values (?)", (name,))
        if handled_by:  # the other project reads it: here it has no status
            conn.execute("update repo set repo = ?, handled_by = ?, status = null, status_at = null, failing_at = null "
                         "where repo = ?", (name, handled_by, name))
            continue
        conn.execute("update repo set repo = ?, handled_by = null, status_at = coalesce(status_at, ?) where repo = ?",
                     (name, now, name))
        listed_at, = conn.execute("select listed_at from repo where repo = ?", (name,)).fetchone()
        todo.append((listed_at or "", name.lower(), name))

    apis, stopped, owners, missing, statuses = {}, {}, {}, [], {}
    known = {name.lower() for name in sp_rules.get_meta(conn, "missing", [])}
    # The oldest list first, so that a limit never leaves out the same repositories.
    for _, _, name in sorted(todo):
        got = {"status": sp_rules.FAILED}
        owner, _, short = name.partition("/")
        key = owner.lower()

        def stop(status, owner_status):
            stopped[key] = status
            owners[key] = {"owner": owner, "status": owner_status}

        def unreached():  # what the token's reply says; without one, what was known
            if key not in apis:
                return name.lower() in known
            return short.lower() in {m.rpartition("/")[2].lower() for m in apis[key].missing}

        try:
            if not _NAME.fullmatch(name):
                got = {"status": sp_rules.UNREADABLE}
            else:
                if key not in apis and key not in stopped and not late():
                    apis[key] = sp_github.Api(owner, sleep=sleep, clock=clock)
                if key in apis and unreached():
                    got = {"status": sp_rules.UNREADABLE}
                elif key in stopped:
                    got = {"status": stopped[key]}
                    # Only now is something of this owner not read: a limit at the last signs costs no list.
                    owners.setdefault(key, {"owner": owner, "status": "failed"})
                elif not late():
                    got = _read(apis[key], (owner, short), late, clock)
                    if got.get("limited"):
                        stopped[key] = sp_rules.FAILED
        except sp_github.Refused:
            stop(sp_rules.UNREADABLE, "refused")
            got = {"status": sp_rules.UNREADABLE}
        except sp_github.Limited:
            stop(sp_rules.FAILED, "failed")
        except sp_github.Unavailable:
            if key not in apis:  # no token: the broker is not asked again for this owner
                stop(sp_rules.FAILED, "failed")
        except Exception as e:  # one strange repository must not hide the others; its words are not printed
            sys.stderr.write("collect: %s: %s\n" % (name, type(e).__name__))
        if unreached():
            missing.append(name)
        _keep(conn, name, got, now)
        statuses[name] = got["status"]
        if got["status"] != sp_rules.OK:
            sys.stderr.write("collect: %s: %s\n" % (name, got["status"]))

    before = sp_rules.get_meta(conn, "owners", {})
    # An owner that was not asked this run (no time left) stays as it was.
    not_asked = {lower.partition("/")[0] for _, lower, _ in todo} - apis.keys()
    kept = {key: value for key, value in before.items() if key in not_asked}
    for key, value in owners.items():
        kept[key] = dict(value, since=before.get(key, {}).get("since") or now)
    for name, value in (("covered", [name for name, _ in covered.values()]), ("elsewhere", elsewhere),
                        ("missing", missing), ("owners", kept), ("collected_at", now)):
        sp_rules.set_meta(conn, name, value)
    return statuses


def main(clock=time.time, sleep=time.sleep):
    try:
        covered, elsewhere = _listing()
        answers = sp_rules.read_feedback()
    except (OSError, ValueError) as e:
        sys.stderr.write("collect: %s: run the app again\n" % e)
        return 1
    conn = sp_db.connect(os.path.join("state", "state.db"))
    try:
        sp_db.migrate(conn)
        try:
            statuses = _collect(conn, covered, elsewhere, answers, clock, sleep)
            conn.commit()
        except BaseException:
            conn.rollback()
            raise
    finally:
        conn.close()
    counts = {}
    for status in statuses.values():
        counts[status] = counts.get(status, 0) + 1
    sp_io.write_output({"version": 1, "at": sp_rules.iso(clock()), "repos": counts})
    if statuses and set(statuses.values()) == {sp_rules.FAILED}:
        sys.stderr.write("collect: no repository could be read this time: run the app again later\n")
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main())
