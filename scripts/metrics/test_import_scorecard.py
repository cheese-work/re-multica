import json
import os
import subprocess
import unittest

import import_scorecard as im


class ImportScorecardTest(unittest.TestCase):
    def document(self, days=None, weeks=None):
        return "Old example:\n```json\n{}\n```\nLatest:\n```json\n" + json.dumps({
            "schema": "scorecard/1", "days": days or {}, "weeks": weeks or {}}) + "\n```"

    def test_latest_block_separates_periods_and_preserves_null_and_zero(self):
        rows, periods = im.points(self.document(
            {"2001-01-01": {"usd": 0, "missing": None}},
            {"2001-01-01": {"usd": 7}}))
        self.assertEqual(rows, [("usd", "scorecard_days", "2001-01-01", 0),
                                ("missing", "scorecard_days", "2001-01-01", None),
                                ("usd", "scorecard_weeks", "2001-01-01", 7)])
        self.assertEqual(len(periods), 2)
        self.assertNotIn("absent", [r[0] for r in rows])

    @unittest.skipUnless(os.environ.get("SCORECARD_TEST_PSQL"), "requires a disposable PostgreSQL database")
    def test_database_replay_and_removed_keys(self):
        def db(sql):
            return subprocess.run(os.environ["SCORECARD_TEST_PSQL"], shell=True, input=sql,
                                  text=True, check=True, capture_output=True).stdout.strip()
        ws = "00000000-0000-0000-0000-000000000002"
        db("DELETE FROM metric_point WHERE workspace_id = '" + ws + "';")
        db("INSERT INTO metric_point VALUES ('" + ws +
           "','sentinel','maker','v1','2001-01-01',9,'v1');")
        rows, periods = im.points(self.document(
            {"2001-01-01": {"x": 0, "gone": 2}}, {"2001-01-01": {"x": 7}}))
        statement = im.sql(ws, rows, periods)
        db(statement)
        checksum = ("SELECT md5(string_agg(row(p.*)::text || xmin::text, ',' ORDER BY metric,scope_type,at)) "
                    "FROM metric_point p;")
        before = db(checksum)
        db(statement)
        self.assertEqual(db(checksum), before)
        rows, periods = im.points(self.document({"2001-01-01": {"x": None}},
                                               {"2001-01-01": {"x": 7}}))
        db(im.sql(ws, rows, periods))
        self.assertEqual(db("SELECT count(*) FROM metric_point WHERE metric='gone';"), "0")
        self.assertEqual(db("SELECT value IS NULL FROM metric_point WHERE metric='x' "
                            "AND scope_type='scorecard_days' AND workspace_id='" + ws + "';"), "t")
        self.assertEqual(db("SELECT value FROM metric_point WHERE metric='sentinel';"), "9")
        db(f"""
CREATE TEMP TABLE comment (id int, workspace_id uuid, created_at timestamptz, question jsonb);
INSERT INTO comment VALUES
    (1, '{ws}', '2001-01-01 12:00:00+07', '{{"decision_kind":"gate2_preview"}}'),
    (2, '{ws}', '2001-01-01 12:00:00+07', '{{"gate":"preview","ui_comparison":{{"new_page":true}}}}'),
    (3, '{ws}', '2001-01-01 12:00:00+07', '{{"gate":"preview","ui_comparison":{{"current_page":{{"screenshot":"current.png"}}}}}}');
""" + im.sql(ws, rows, periods))
        self.assertEqual(db("SELECT value FROM metric_point WHERE metric='ui_approval_cards_without_current_page_14d' "
                            "AND workspace_id='" + ws + "';"), "1")
        before = db(checksum)
        with self.assertRaises(subprocess.CalledProcessError):
            db("BEGIN; DELETE FROM metric_point; SELECT 1/0; COMMIT;")
        self.assertEqual(db(checksum), before)

    def test_bad_input_is_rejected_before_sql(self):
        for doc in [self.document() + '\n```json\n{"schema":"wrong"}\n```',
                    '```json\n{"schema":"scorecard/1","days":{},"days":{},"weeks":{}}\n```',
                    "no block", '```json\n{}\n```',
                    self.document({"20010101": {"usd": 1}}),
                    self.document({"2001-01-01": {"usd": True}}),
                    self.document({"2001-01-01": {"usd": float("nan")}}),
                    self.document({"2001-01-01": {"x'); DROP TABLE metric_point; --": 1}}),
                    self.document({"2001-01-01": {"usd": {"nested": 1}}})]:
            with self.subTest(doc=doc), self.assertRaises(ValueError):
                im.points(doc)

    def test_transaction_is_scoped_and_avoids_unchanged_updates(self):
        rows, periods = im.points(self.document({"2001-01-01": {"usd": None, "zero": 0}}))
        sql = im.sql("00000000-0000-0000-0000-000000000001", rows, periods)
        self.assertIn("'usd','scorecard_days','workspace','2001-01-01',NULL,'scorecard/1')", sql)
        self.assertIn("'zero','scorecard_days','workspace','2001-01-01',0.0,'scorecard/1')", sql)
        self.assertTrue(sql.startswith("\\set ON_ERROR_STOP on\nBEGIN;"))
        self.assertIn("IS DISTINCT FROM", sql)
        self.assertIn("p.source = 'scorecard/1'", sql)
        self.assertTrue(sql.endswith("COMMIT;\n"))


if __name__ == "__main__":
    unittest.main()
