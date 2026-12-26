import os
import sqlite3
import subprocess
import sys
import unittest

import helpers
import sp_db

STATE = os.path.join("state", "state.db")

COLUMNS = {
    "repo": "repo status status_at listed_at private signs asked_id asked_signs answer handled_by medium_low "
            "failing_at",
    "alert": "repo number id aliases purl package ecosystem manifest affected fixed severity scope epss first_seen "
             "closed_at",
    "fix": "key gen known",
    "exploited": "cve",
    "meta": "key value",
}
KEYS = {"repo": ["repo"], "alert": ["repo", "number"], "fix": ["key"], "exploited": ["cve"], "meta": ["key"]}


def schema(conn):
    return list(conn.execute("select type, name, sql from sqlite_master order by type, name")) + \
        list(conn.execute("select key, value from meta order by key"))


class MigrateTests(unittest.TestCase):
    def test_the_tables(self):
        with helpers.workdir():
            conn = sp_db.connect(STATE)
            sp_db.migrate(conn)
            names = [r[0] for r in conn.execute("select name from sqlite_master where type = 'table' order by name")]
            self.assertEqual(names, sorted(COLUMNS))
            for table, want in COLUMNS.items():
                info = list(conn.execute("pragma table_info(%s)" % table))
                self.assertEqual([r[1] for r in info], want.split(), table)
                self.assertEqual([r[1] for r in sorted(info, key=lambda r: r[5]) if r[5]], KEYS[table], table)
            conn.close()

    def test_twice_is_the_same_as_once(self):
        with helpers.workdir():
            conn = sp_db.connect(STATE)
            sp_db.migrate(conn)
            conn.execute("insert into repo(repo, status) values ('acme/shop-web', 'ok')")
            conn.commit()
            once = schema(conn)
            sp_db.migrate(conn)
            self.assertEqual(schema(conn), once)
            self.assertEqual(conn.execute("select repo, status from repo").fetchall(), [("acme/shop-web", "ok")])
            conn.close()

    def test_one_repository_whatever_its_case(self):
        with helpers.workdir():
            conn = sp_db.connect(STATE)
            sp_db.migrate(conn)
            conn.execute("insert into repo(repo) values ('acme/shop-web')")
            with self.assertRaises(sqlite3.IntegrityError):
                conn.execute("insert into repo(repo) values ('Acme/Shop-Web')")
            conn.execute("insert into alert(repo, number, first_seen) values ('acme/shop-web', 1, 'x')")
            with self.assertRaises(sqlite3.IntegrityError):
                conn.execute("insert into alert(repo, number, first_seen) values ('Acme/Shop-Web', 1, 'x')")
            conn.close()

    def test_a_newer_file_is_refused(self):
        with helpers.workdir():
            conn = sp_db.connect(STATE)
            sp_db.migrate(conn)
            for bad in ("2", "x", "0"):
                conn.execute("update meta set value = ? where key = 'schema_version'", (bad,))
                with self.assertRaises(RuntimeError, msg=bad):
                    sp_db.migrate(conn)
            conn.close()

    def test_one_file_beside_nothing(self):
        with helpers.workdir():
            conn = sp_db.connect(STATE)
            self.assertEqual(conn.execute("pragma journal_mode").fetchone()[0], "delete")
            conn.close()

    def test_the_migrate_script(self):
        with helpers.workdir():
            script = os.path.join(helpers.SCRIPTS_DIR, "migrate.py")
            for _ in range(2):
                subprocess.run([sys.executable, "-B", script], check=True, timeout=30)
            conn = sp_db.connect(STATE)
            self.assertEqual(conn.execute("select value from meta where key = 'schema_version'").fetchone(), ("1",))
            conn.close()


if __name__ == "__main__":
    unittest.main()
