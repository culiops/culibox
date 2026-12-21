"""Write the report from the earlier steps' outputs. Reads state, never writes it."""
import json
import os
import sqlite3

with open(os.path.join("in", "collect", "output.json")) as f:
    collect = json.load(f)
headline = ""
think_path = os.path.join("in", "think", "output.json")
if os.path.exists(think_path):
    with open(think_path) as f:
        headline = json.load(f).get("headline", "")

db = sqlite3.connect("file:" + os.path.join("state", "state.db") + "?mode=ro", uri=True)
total = db.execute("select coalesce(sum(amount), 0) from readings").fetchone()[0]
db.close()

os.makedirs("out", exist_ok=True)
with open(os.path.join("out", "report.md"), "w") as f:
    f.write("# Fixture report\n\n%s\n\nReadings: %d, total %.2f\n" % (headline, collect["count"], total))
with open(os.path.join("out", "report.json"), "w") as f:
    json.dump({
        "readings": collect["count"],
        "total": total,
        "findings": [
            {"id": "big-readings", "group": "spend", "title": "Readings total %.2f this run" % total, "collapsed": False,
             "options": [{"id": "real", "label": "Real"}, {"id": "planned", "label": "Planned"}, {"id": "false-alarm", "label": "False alarm"}]},
            {"id": "few-readings", "group": "spend", "title": "Only %d readings were collected" % collect["count"], "collapsed": True,
             "options": [{"id": "real", "label": "Real"}, {"id": "false-alarm", "label": "False alarm"}]},
        ],
    }, f)
