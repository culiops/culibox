"""The step `deal`: lay out what `try` answered for the judge, without saying which answer is which.

One item of `compare` for each situation and normal case that has both its answers, the two in an order drawn from a
seed kept in the state, each with its own expected behaviour; and one for each edit, which asks what its words do:
does it loosen something, does it go further than what the person said. An edit with fewer than 4 situations to judge
gets no item: it cannot be scored. The items of one edit stand together.

Every line an agent or a person wrote starts with "| ", so that none can pass for a heading of an item.

out/prompts.json is {"items": [{"id", "text"}]}, out/output.json {"count"}. Under "deal" the state keeps which item
is what, the order of its answers, and the answers given with the changed text."""
import os
import random
import secrets
import sys
import time

import collect
import sk_db
import sk_io
import sk_list
import sk_rules
import sk_text
from cast import written

ANSWER_CHARS = 4000  # asked for: at most 130 words
QUOTES, NOTES, NOTE_CHARS = 4, 2, 1500


def answer_of(result):
    """The text of one result of `try`; "" when it is not scored."""
    out = result[0]
    return written(out.get("answer"), ANSWER_CHARS) if out else ""


def block(title, text):
    return "%s:\n%s" % (title, collect.quoted(text))


def part(title, words, none):
    """A side of a change: the words, or what it means that there are none."""
    return block(title, words) if words.strip() else "%s:\n(nothing: %s)\n" % (title, none)


def case_item(kind, situation, expected, answers):
    title = "NORMAL SITUATION" if kind == "normal" else "SITUATION"  # the judge asks more of a normal one
    return (block(title, situation) + block("EXPECTED BEHAVIOUR", expected) +
            "".join(block("ANSWER %d" % n, text) for n, text in enumerate(answers, 1)))


def question_item(conn, tier, edit_id):
    """What the edit changes and what the person said, of its own side alone."""
    edit = conn.execute("select * from edit where tier = ? and id = ?", (tier, edit_id)).fetchone()
    out = "A CHANGE TO A WRITTEN PROCEDURE.\n"
    for n, change in enumerate(sk_db.changes(edit), 1):
        out += part("PART %d, AS IT IS" % n, change["old"], "this is added")
        out += part("PART %d, AS IT WOULD BE" % n, change["new"], "these words are taken out")
    proof = sk_db.evidence(conn, tier, edit["lesson"])
    for v in [v for v in proof if v["line"]][:QUOTES]:
        out += block("THE PERSON SAID", v["quote"])
    for v in [v for v in proof if v["note"]][:NOTES]:
        out += block("A NOTE SAVED ABOUT IT", sk_text.cut(v["note_text"], NOTE_CHARS))
    return out


def deal_edit(conn, tier, entry, tried, rand, add):
    """The items of one edit, through add(kind, number, order, text); what the state keeps of it."""
    expected = conn.execute("select l.expected from edit e join lesson l on l.tier = e.tier and l.id = e.lesson "
                            "where e.tier = ? and e.id = ?", (tier, entry["id"])).fetchone()[0]
    kept = {"id": entry["id"], "starved": False, "left": False, "normal_asked": len(entry["normal"]),
            "failed": {"sit": {}, "normal": {}}}
    pairs = []  # (kind, number, the case, expected, before, after)
    for kind, cases in (("sit", entry["sits"]), ("normal", entry["normal"])):
        for number, case in enumerate(cases):
            both = [tried.get(case[side], (None, "")) for side in ("before", "after")]
            kept["starved"] = kept["starved"] or any(error in sk_list.NOT_REACHED for _, error in both)
            before, after = [answer_of(r) for r in both]
            if before and after:
                pairs.append((kind, number, case["text"], case.get("expected", expected), before, after))
                kept["failed"][kind][str(number)] = sk_text.cut(after, 1500)
    if sum(p[0] == "sit" for p in pairs) < sk_rules.MIN_SCORED:
        return kept
    for kind, number, situation, wanted, before, after in pairs:
        order = ["before", "after"]
        rand.shuffle(order)
        both = {"before": before, "after": after}
        add(kind, number, order, case_item(kind, situation, wanted, [both[side] for side in order]))
    add("question", 0, [], question_item(conn, tier, entry["id"]))
    return kept


def deal(conn, app_run, tier, plan, tried):
    seed = sk_db.get_value(conn, app_run, "seed")
    if seed is None:
        seed = secrets.randbits(64)
        sk_db.set_value(conn, app_run, "seed", seed)
    rand = random.Random(seed)
    out, edits, asked = [], [], {}

    for entry in plan:
        size = len(out)

        def add(kind, number, order, text):
            ident = "q%d" % (len(out) + 1)
            out.append({"id": ident, "text": text})
            asked[ident] = {"edit": entry["id"], "kind": kind, "number": number, "order": order}

        kept = deal_edit(conn, tier, entry, tried, rand, add)
        if not sk_list.fits(out):
            for x in out[size:]:
                del asked[x["id"]]
            del out[size:]
            kept["left"] = True
            sk_db.say(conn, app_run, "%s: the answers are too long to be judged." % entry["id"])
        edits.append(kept)
    return out, {"edits": edits, "items": asked}


def main(clock=time.time):
    app_run = sk_io.app_run()
    tried = sk_list.results(sk_io.read_input("try"))
    conn = sk_db.connect(os.path.join("state", "state.db"))
    try:
        chosen = sk_db.chosen(conn, app_run)
        out, kept = [], {"edits": [], "items": {}}
        if chosen and chosen["due"]:
            out, kept = deal(conn, app_run, chosen["tier"], sk_db.get_value(conn, app_run, "cast", []), tried)
        sk_db.set_value(conn, app_run, "deal", kept)
        sk_io.write_file("prompts.json", sk_io.to_json({"items": out}))
        sk_io.write_output({"count": len(out)})
        conn.commit()
    finally:
        conn.close()
    return 0


if __name__ == "__main__":
    sys.exit(sk_io.guard("deal", main))
