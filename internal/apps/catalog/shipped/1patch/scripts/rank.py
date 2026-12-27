"""rank: what to look at first. It reads CISA's list of vulnerabilities that attackers use, and numbers each fix.

A fix is one repository, one folder of a manifest and one ecosystem: what one change would repair. Its number (gen)
goes up when there is something new to act on, so that a fix the person skipped comes back. rank starts no fix."""
import hashlib
import json
import os
import re
import sys
import time

import sp_db
import sp_io
import sp_rules

CISA = "https://www.cisa.gov"
CISA_PATH = "/sites/default/files/feeds/known_exploited_vulnerabilities.json"
# Points the script at the fake CISA of the tests (sp_io.base_address).
TEST_CISA_ENV = "SP_TEST_CISA_API"

_CVE = re.compile(r"CVE-[0-9]{4}-[0-9]{4,19}")
# Far above the real list's size: what is longer is not that list, and the state file keeps what is read.
MAX_CISA_IDS = 20000
# Confirmed on the internet, then not answered, then "no".
_INTERNET = {sp_rules.ON_INTERNET: 0, None: 1, sp_rules.NOT_ON_INTERNET: 2}


def cisa_list(base):
    """The CVE ids on CISA's list. Raises sp_io.Unavailable when there is no usable list, an empty or a far too
    long one too."""
    status, _, raw = sp_io.request(base, CISA_PATH, headers={"User-Agent": "CuliBox-app"}, limit=20 << 20,
                                   timeout=60, through=sp_io.proxy() if base == CISA else "")
    if status != 200:
        raise sp_io.Unavailable("CISA answered %d" % status)
    try:
        listed = {v["cveID"] for v in json.loads(raw)["vulnerabilities"]
                  if isinstance(v, dict) and isinstance(v.get("cveID"), str) and _CVE.fullmatch(v["cveID"])}
    except (ValueError, KeyError, TypeError, RecursionError):
        listed = set()
    if not listed:
        raise sp_io.Unavailable("the answer is not a list of vulnerabilities")
    if len(listed) > MAX_CISA_IDS:
        raise sp_io.Unavailable("the answer lists more than %d vulnerabilities" % MAX_CISA_IDS)
    return listed


def short_hash(text):
    return hashlib.sha256(text.encode("utf-8")).hexdigest()[:16]


def _fix_id(key, gen):
    return "fix-%s-%d" % (short_hash(key), gen)


def _development(alert):
    return alert["scope"] == "development"


def _alert_order(alert):
    return (not alert["exploited"], alert["severity"] != "critical", _development(alert), -(alert["epss"] or 0),
            alert["first_seen"], alert["number"])


def _fix_order(fix):
    """The best of its alerts counts for each rule, one rule after another."""
    alerts = fix["alerts"]
    return (_INTERNET.get(fix["repo"]["answer"], 1),
            not any(a["exploited"] for a in alerts),
            not any(a["severity"] == "critical" for a in alerts),
            all(_development(a) for a in alerts),
            -max(a["epss"] or 0 for a in alerts),
            min((a["first_seen"], a["number"]) for a in alerts),
            fix["key"])


def open_alerts(conn, repo):
    """A covered repository's open alerts. Asked for by its name in SQL, which takes any spelling of it: rows that
    were written before a change of letters keep the old one."""
    cursor = conn.execute("select * from alert where repo = ? and closed_at is null order by number", (repo,))
    names = [d[0] for d in cursor.description]
    return [dict(zip(names, values)) for values in cursor]


def fixes(conn):
    """The open fixes of the covered repositories that no other project handles, the most urgent first. Alerts of a
    repository that left the project stay in the table, open, and are never reached from here.

    Each is {key, id, gen, repo (its row), folder, ecosystem, alerts}; an alert also has exploited: those of its
    CVEs that are on CISA's list, the last one that was accepted."""
    listed = {cve for cve, in conn.execute("select cve from exploited")}
    found = {}
    for repo in sp_rules.repos(conn):
        if repo["handled_by"]:
            continue
        for alert in open_alerts(conn, repo["repo"]):
            names = {c.upper() for c in json.loads(alert["aliases"] or "[]") + [alert["id"] or ""]}
            alert["exploited"] = sorted(names & listed)
            folder, ecosystem = (alert["manifest"] or "").rpartition("/")[0], alert["ecosystem"] or ""
            # The repository is one whatever its case, as at GitHub; a folder is not.
            key = "\n".join((repo["repo"].lower(), folder, ecosystem.lower()))
            fix = found.setdefault(key, {"key": key, "repo": repo, "folder": folder, "ecosystem": ecosystem,
                                         "alerts": []})
            fix["alerts"].append(alert)
    gens = dict(conn.execute("select key, gen from fix"))
    for key, fix in found.items():
        fix["alerts"].sort(key=_alert_order)
        fix["gen"] = gens.get(key, 1)
        fix["id"] = _fix_id(key, fix["gen"])
    return sorted(found.values(), key=_fix_order)


def _advisory(alert):
    return alert["id"] or "#%d" % alert["number"]


def _number(conn, answers):
    """Give each open fix its gen: one higher when an advisory joins it that was not open in it the last time, when
    one that was gets its first patched version, when one of its CVEs is on CISA's list for the first time, or when
    it was gone and is back. An alert closes only when its repository's list was read to the end (collect), so a
    list that was cut or not read makes none of them new.

    A CVE that leaves the list while the fix is not set aside is kept as exploited_left: the person can then set
    the fix aside without seeing the mark, so the CVE's return raises the gen of a fix that is set aside."""
    listed = {cve for cve, in conn.execute("select cve from exploited")}
    found = fixes(conn)
    for fix in found:
        ids = {_advisory(a) for a in fix["alerts"]}
        patched = {_advisory(a) for a in fix["alerts"] if a["fixed"]}
        hot = {cve for a in fix["alerts"] for cve in a["exploited"]}
        row = conn.execute("select gen, known from fix where key = ?", (fix["key"],)).fetchone()
        gen, known = 1, {}
        if row is not None:
            gen, known = row[0], json.loads(row[1])
        had, had_patch = set(known.get("advisories", [])), set(known.get("patched", []))
        counted, left = set(known.get("exploited", [])), set(known.get("exploited_left", []))
        returned = hot & left and answers.get(_fix_id(fix["key"], gen)) == "skip"
        if row is not None and (known.get("gone") or ids - had or (patched & had) - had_patch
                                or hot - counted - left or returned):
            gen += 1
        if answers.get(_fix_id(fix["key"], gen)) != "skip":
            left |= counted - listed
            counted &= listed
        now_known = {"advisories": sorted(ids), "patched": sorted((had_patch | patched) & ids),
                     "exploited": sorted(counted | hot), "exploited_left": sorted(left - hot)}
        conn.execute("insert or replace into fix(key, gen, known) values (?, ?, ?)",
                     (fix["key"], gen, json.dumps(now_known, ensure_ascii=False)))
    _mark_gone(conn, {fix["key"] for fix in found})
    return len(found)


def _mark_gone(conn, open_keys):
    """A fix is gone when its repository was read to the end and nothing is open in it. A list that was cut or not
    read, and a repository that is not this app's to read, say nothing about it."""
    read = {r["repo"].lower() for r in sp_rules.repos(conn) if not r["handled_by"] and r["status"] == sp_rules.OK}
    for key, known in conn.execute("select key, known from fix").fetchall():
        if key not in open_keys and key.partition("\n")[0] in read:
            conn.execute("update fix set known = ? where key = ?",
                         (json.dumps(dict(json.loads(known), gone=True), ensure_ascii=False), key))


def main(clock=time.time):
    try:
        base = sp_io.base_address(TEST_CISA_ENV, CISA)
    except sp_io.Unavailable as e:
        sys.stderr.write("rank: %s\n" % e)
        return 1
    now = sp_rules.iso(clock())
    answers = sp_rules.read_feedback()
    try:
        listed = cisa_list(base)
    except sp_io.Unavailable as e:
        listed = None
        sys.stderr.write("rank: CISA's list was not read (%s); the last one is used\n" % e)
    conn = sp_db.connect(os.path.join("state", "state.db"))
    try:
        sp_db.migrate(conn)
        try:
            # cisa_at: the last read. cisa_failed_at: the first try that failed since then, or ever.
            if listed is not None:
                # The newest list only, so that a wrong one is put right by the next. One transaction with the rest.
                before = conn.execute("delete from exploited").rowcount
                if len(listed) * 2 < before:  # taken all the same: the step's log says it
                    sys.stderr.write("rank: CISA's list has %d vulnerabilities, less than half of the %d before\n"
                                     % (len(listed), before))
                conn.executemany("insert into exploited(cve) values (?)", [(c,) for c in sorted(listed)])
                sp_rules.set_meta(conn, "cisa_at", now)
                sp_rules.set_meta(conn, "cisa_failed_at", None)
            elif sp_rules.get_meta(conn, "cisa_failed_at") is None:
                sp_rules.set_meta(conn, "cisa_failed_at", now)
            sp_rules.set_meta(conn, "cisa_read", listed is not None)
            count = _number(conn, answers)
            conn.commit()
        except BaseException:
            conn.rollback()
            raise
    finally:
        conn.close()
    sp_io.write_output({"version": 1, "at": now, "fixes": count, "cisa": "read" if listed is not None else "not_read"})
    return 0


if __name__ == "__main__":
    sys.exit(main())
