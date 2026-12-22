import os
import unittest

import helpers
import oc_db

TABLES = {
    "cost_daily", "fetched_days", "usage_daily", "provider_anomalies", "forecasts", "findings",
    "finding_hits", "reports", "api_ledger", "data_gaps", "meta",
}


def schema(conn):
    return conn.execute("select type, name, sql from sqlite_master order by type, name").fetchall()


class MigrateTests(unittest.TestCase):
    def test_migrate_creates_every_table(self):
        with helpers.workdir():
            conn = oc_db.connect(os.path.join("state", "state.db"))
            oc_db.migrate(conn)
            names = {r[0] for r in conn.execute("select name from sqlite_master where type = 'table'")}
            self.assertTrue(TABLES <= names, TABLES - names)
            self.assertEqual(oc_db.SCHEMA_VERSION, 1)
            row = conn.execute("select value from meta where key = 'schema_version'").fetchone()
            self.assertEqual(row[0], "1")
            conn.close()

    def test_migrate_is_idempotent(self):
        with helpers.workdir():
            conn = oc_db.connect(os.path.join("state", "state.db"))
            oc_db.migrate(conn)
            first = schema(conn)
            oc_db.migrate(conn)
            self.assertEqual(first, schema(conn))
            self.assertEqual(conn.execute("select count(*) from meta where key = 'schema_version'").fetchone()[0], 1)
            conn.close()

    def test_migrate_on_empty_zero_byte_file(self):
        with helpers.workdir():
            path = os.path.join("state", "state.db")
            self.assertEqual(os.path.getsize(path), 0)
            conn = oc_db.connect(path)
            oc_db.migrate(conn)
            conn.close()
            conn = oc_db.connect(path)  # a second step's copy of the saved file
            self.assertTrue(TABLES <= {r[0] for r in conn.execute("select name from sqlite_master")})
            conn.close()

    def test_connection_settings(self):
        with helpers.workdir():
            conn = oc_db.connect(os.path.join("state", "state.db"))
            self.assertEqual(conn.execute("pragma foreign_keys").fetchone()[0], 1)
            self.assertEqual(conn.execute("pragma journal_mode").fetchone()[0], "delete")
            conn.close()

    def test_a_newer_schema_is_refused(self):
        with helpers.workdir():
            conn = oc_db.connect(os.path.join("state", "state.db"))
            oc_db.migrate(conn)
            conn.execute("update meta set value = '99' where key = 'schema_version'")
            conn.commit()
            with self.assertRaises(RuntimeError):
                oc_db.migrate(conn)
            conn.close()

    def test_an_unreadable_schema_version_is_refused_clearly(self):
        for bad in ("", "abc", "1.5", "-1", "0", "2\u00b2"):
            with helpers.workdir():
                conn = oc_db.connect(os.path.join("state", "state.db"))
                oc_db.migrate(conn)
                conn.execute("update meta set value = ? where key = 'schema_version'", (bad,))
                conn.commit()
                with self.assertRaises(RuntimeError, msg=repr(bad)) as cm:
                    oc_db.migrate(conn)
                self.assertIn("schema version", str(cm.exception))
                conn.close()

    def test_one_row_per_hit_key(self):
        with helpers.workdir():
            conn = oc_db.connect(os.path.join("state", "state.db"))
            oc_db.migrate(conn)
            ins = "insert into finding_hits(key, period, period_end, observed) values ('k', 'week', '2026-12-20', 1.0)"
            conn.execute(ins)
            with self.assertRaises(Exception):
                conn.execute(ins)
            conn.close()


if __name__ == "__main__":
    unittest.main()
