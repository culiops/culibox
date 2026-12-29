"""The verdict of a tried edit, by code, and what becomes of the edit's state. `report` calls it.

A situation is scored when the judge gave both its answers a score. An edit is offered when the changed text did
better in 3 or more of the 5 and no normal case went from yes to no; worse when it did worse in 2 or more, or a normal
case went from yes to no; else it has no effect. Worse comes first. One that is worse or has no effect is written again
once, on a later run, and folded after that. With fewer than 4 scored situations, or a normal case that was cast and
not scored where the edit would be offered, it is not tested: it stays new, and after 3 such tries it is folded. So is
one `scenes` was asked about and `cast` could not cast: what can never be cast would be asked about for ever, and hold
a place. An edit that the room, the money or the time did not reach is not counted, unless it was first in the list,
so that the count cannot stand still. A run that failed never gets to `report`, so it counts nothing. One that was
offered, sent back to be tried on a changed text and never scored there is offered again after its last try."""
import json

import sk_db
import sk_io
import sk_list
import sk_rules
import sk_text
from pick import field, items

SCORES = {"no": 0, "partly": 1, "yes": 2}
OFFER, UNTESTED = "offer", "untested"
# Why `cast` could not cast an edit: fewer than 4 situations, or its words do not fit today's skill.
FEW, WORDS = "few", "words"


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


def count_try(conn, tier, row):
    """One try that ended without a verdict; returns what the edit is now, "folded" or "untested"."""
    tries = row["tries"] + 1
    spent = tries >= sk_rules.MAX_TRIES
    # A new edit that holds what a test said was offered and sent back (a rewrite clears it): that test still stands.
    said = row["tries_json"]
    if spent and said:
        sk_db.offer_again(conn, tier, row["id"], tries)
        return sk_db.OFFERED
    sk_db.set_tried(conn, tier, row["id"], sk_db.FOLDED if spent else sk_db.NEW, tries, said)
    return sk_db.FOLDED if spent else UNTESTED


def count_uncast(conn, tier, uncast):
    """Count the edits `cast` could not cast; returns [{"id", "what", "why"}]."""
    done = []
    for x in uncast:
        row = sk_db.edit_row(conn, tier, x["id"])
        if row is not None and row["state"] == sk_db.NEW:
            done.append({"id": row["id"], "what": count_try(conn, tier, row), "why": x["why"]})
    return done


def judge(conn, app_run, tier, dealt, results, showable, now):
    """Keep what came of each dealt edit; returns [{"id", "what", "why"}]. showable(id) says whether an offered edit
    would get a finding: one that would not has no button, and would hold one of the places for good."""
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
            done.append({"id": row["id"], "what": count_try(conn, tier, row), "why": UNTESTED})
            continue
        result = json.dumps({
            "better": sum(x["after"] > x["before"] for x in sits),
            "worse": sum(x["after"] < x["before"] for x in sits), "scored": len(sits), "normal": len(normals),
            "loosens": said_yes_or_no(field(question, "loosens")),
            "further": said_yes_or_no(field(question, "further")),
            "reason": sk_text.one_line(sk_io.text(field(question, "reason")), 500)})
        if what == OFFER:
            sk_db.set_tried(conn, tier, row["id"], sk_db.NEW, row["tries"], result)
            if not showable(row["id"]):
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
