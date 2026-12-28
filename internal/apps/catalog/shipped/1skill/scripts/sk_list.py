"""The list of an agent step with `each`, and what such a step answers.

CuliBox refuses a whole list over its limits, so `cast` and `deal` leave whole edits out instead: the items of one edit
stand together, and money or time that runs out leaves whole edits too."""
import sk_io

MAX_ITEMS = 60
MAX_ITEM_BYTES = 256 << 10
MAX_LIST_BYTES = 8 << 20

# An item's error when CuliBox never got to it, or the money or the time ended in it.
NOT_REACHED = ("budget", "timeout")


def fits(items):
    """Whether CuliBox takes these items, each {"id", "text"}, as one list."""
    return (len(items) <= MAX_ITEMS
            and all(len(x["text"].encode("utf-8")) <= MAX_ITEM_BYTES for x in items)
            and len(sk_io.to_json({"items": items}).encode("utf-8")) <= MAX_LIST_BYTES)


def results(output):
    """{id: (the answer or None, the error or "")} of a step's output.json; the first of an id counts."""
    found = {}
    rows = output.get("results") if isinstance(output, dict) else None
    for row in rows if isinstance(rows, list) else []:
        if not isinstance(row, dict) or not isinstance(row.get("id"), str):
            continue
        answer, error = row.get("output"), sk_io.text(row.get("error"))
        found.setdefault(row["id"], (answer if isinstance(answer, dict) and not error else None, error))
    return found
