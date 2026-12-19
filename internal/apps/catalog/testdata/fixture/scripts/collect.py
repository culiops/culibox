"""Write a few readings into the state copy and report how many there are."""
import json
import os
import sqlite3

db = sqlite3.connect(os.path.join("state", "state.db"))
db.execute("create table if not exists readings (day text primary key, amount real not null)")
for day, amount in (("2026-12-01", 1.5), ("2026-12-02", 2.5), ("2026-12-03", 4.0)):
    db.execute("insert or replace into readings values (?, ?)", (day, amount))
db.commit()
count = db.execute("select count(*) from readings").fetchone()[0]
db.close()

os.makedirs("out", exist_ok=True)
with open(os.path.join("out", "output.json"), "w") as f:
    json.dump({"count": count, "paid": {"demo": 3}}, f)
