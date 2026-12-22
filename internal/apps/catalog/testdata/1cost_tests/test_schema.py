"""Pins schema v1 as a literal, so an edit of the DDL in oc_db.py is noticed and has to be made here too.

Each column is (name, declared type, notnull, position in the primary key; 0 = not in it).
Each constraint index is (origin, columns): origin 'pk' is the primary key, 'u' a UNIQUE.
"""
import os
import unittest

import helpers
import oc_db

COLUMNS = {
    "answers": [("finding_id", "TEXT", 1, 0), ("answered_at", "TEXT", 1, 0), ("answer", "TEXT", 1, 0),
                ("verdict_shown", "TEXT", 0, 0), ("rule", "TEXT", 1, 0), ("run_id", "TEXT", 0, 0)],
    "api_ledger": [("month", "TEXT", 1, 1), ("provider", "TEXT", 1, 2), ("api", "TEXT", 1, 3),
                   ("requests", "INTEGER", 1, 0), ("usd", "REAL", 1, 0)],
    "cost_daily": [("date", "TEXT", 1, 1), ("provider", "TEXT", 1, 2), ("account", "TEXT", 1, 3),
                   ("service", "TEXT", 1, 4), ("region", "TEXT", 1, 5), ("charge_category", "TEXT", 1, 6),
                   ("record_type", "TEXT", 1, 7), ("billed", "REAL", 1, 0), ("effective", "REAL", 1, 0),
                   ("currency", "TEXT", 1, 0), ("fetched_at", "TEXT", 1, 0)],
    "data_gaps": [("run_id", "TEXT", 1, 0), ("need", "TEXT", 1, 0), ("would_answer", "TEXT", 0, 0),
                  ("possible_source", "TEXT", 0, 0), ("finding_key", "TEXT", 0, 0)],
    "fetched_days": [("provider", "TEXT", 1, 1), ("account", "TEXT", 1, 2), ("date", "TEXT", 1, 3),
                     ("query", "TEXT", 1, 4), ("fetched_at", "TEXT", 1, 0)],
    "finding_hits": [("key", "TEXT", 1, 0), ("period", "TEXT", 1, 0), ("period_end", "TEXT", 1, 0),
                     ("observed", "REAL", 0, 0), ("baseline", "REAL", 0, 0), ("delta", "REAL", 0, 0),
                     ("reported_at", "TEXT", 0, 0)],
    "findings": [("key", "TEXT", 0, 1), ("id", "TEXT", 1, 0), ("rule", "TEXT", 1, 0), ("provider", "TEXT", 1, 0),
                 ("account", "TEXT", 1, 0), ("service", "TEXT", 1, 0), ("region", "TEXT", 1, 0),
                 ("currency", "TEXT", 1, 0), ("first_seen", "TEXT", 1, 0), ("last_seen", "TEXT", 1, 0),
                 ("state", "TEXT", 1, 0), ("quiet_until", "TEXT", 0, 0), ("verdict", "TEXT", 0, 0),
                 ("priority", "TEXT", 0, 0), ("verified", "INTEGER", 0, 0), ("cause", "TEXT", 0, 0),
                 ("confidence", "TEXT", 0, 0), ("recommendation", "TEXT", 0, 0), ("reason", "TEXT", 0, 0),
                 ("last_answer", "TEXT", 0, 0), ("answered_at", "TEXT", 0, 0)],
    "forecasts": [("provider", "TEXT", 1, 1), ("account", "TEXT", 1, 2), ("month", "TEXT", 1, 3),
                  ("as_of", "TEXT", 1, 4), ("mean", "REAL", 1, 0), ("currency", "TEXT", 1, 0)],
    "meta": [("key", "TEXT", 0, 1), ("value", "TEXT", 1, 0)],
    "provider_anomalies": [("provider", "TEXT", 1, 1), ("account", "TEXT", 1, 0), ("anomaly_id", "TEXT", 1, 2),
                           ("start", "TEXT", 0, 0), ("end", "TEXT", 0, 0), ("impact", "REAL", 0, 0),
                           ("root_causes_json", "TEXT", 0, 0), ("seen_at", "TEXT", 1, 0)],
    "reports": [("run_id", "TEXT", 0, 1), ("period_end", "TEXT", 1, 0), ("app_version", "TEXT", 1, 0),
                ("prompt_version", "TEXT", 0, 0), ("summary_json", "TEXT", 0, 0), ("created_at", "TEXT", 1, 0)],
    "usage_daily": [("date", "TEXT", 1, 1), ("provider", "TEXT", 1, 2), ("account", "TEXT", 1, 3),
                    ("service", "TEXT", 1, 4), ("region", "TEXT", 1, 5), ("usage_type", "TEXT", 1, 6),
                    ("billed", "REAL", 1, 0), ("currency", "TEXT", 1, 0)],
}

INDEXES = {
    "answers": [("u", ("finding_id", "answered_at"))],
    "api_ledger": [("pk", ("month", "provider", "api"))],
    "cost_daily": [("pk", ("date", "provider", "account", "service", "region", "charge_category", "record_type"))],
    "data_gaps": [],
    "fetched_days": [("pk", ("provider", "account", "date", "query"))],
    "finding_hits": [("u", ("key", "period", "period_end"))],
    "findings": [("pk", ("key",)), ("u", ("id",))],
    "forecasts": [("pk", ("provider", "account", "month", "as_of"))],
    "meta": [("pk", ("key",))],
    "provider_anomalies": [("pk", ("provider", "anomaly_id"))],
    "reports": [("pk", ("run_id",))],
    "usage_daily": [("pk", ("date", "provider", "account", "service", "region", "usage_type"))],
}


class SchemaPinTests(unittest.TestCase):
    def setUp(self):
        self.ctx = helpers.workdir()
        self.ctx.__enter__()
        self.addCleanup(self.ctx.__exit__, None, None, None)
        self.conn = oc_db.connect(os.path.join("state", "state.db"))
        self.addCleanup(self.conn.close)
        oc_db.migrate(self.conn)

    def test_the_tables_are_exactly_these(self):
        names = {r[0] for r in self.conn.execute("select name from sqlite_master where type = 'table'")}
        self.assertEqual(names, set(COLUMNS))
        self.assertEqual(set(INDEXES), set(COLUMNS))

    def test_columns(self):
        for table, want in COLUMNS.items():
            got = [(r[1], r[2], r[3], r[5]) for r in self.conn.execute("pragma table_info(%s)" % table)]
            self.assertEqual(got, want, table)

    def test_unique_indexes(self):
        for table, want in INDEXES.items():
            got = []
            for row in self.conn.execute("pragma index_list(%s)" % table).fetchall():
                cols = tuple(c[2] for c in self.conn.execute("pragma index_info('%s')" % row[1]))
                got.append((row[3], cols))
            self.assertEqual(sorted(got), sorted(want), table)

    def test_no_index_or_view_beyond_the_constraints(self):
        extra = self.conn.execute(
            "select type, name from sqlite_master where type not in ('table') and name not like 'sqlite_autoindex_%'"
        ).fetchall()
        self.assertEqual(extra, [])


if __name__ == "__main__":
    unittest.main()
