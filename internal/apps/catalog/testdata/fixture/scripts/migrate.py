"""Create or upgrade the app's tables in its own copy of the state file."""
import os
import sqlite3

db = sqlite3.connect(os.path.join("state", "state.db"))
db.execute("create table if not exists readings (day text primary key, amount real not null)")
db.commit()
db.close()
