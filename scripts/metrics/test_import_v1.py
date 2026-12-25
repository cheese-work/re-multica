import csv
import io
import unittest

import import_v1

HEAD = ("day,maker,maker_rule,merged_prs,usd_per_merged_pr,usd_per_merged_pr_lower_bound,runs_per_merged_pr,"
        "hours_start_to_merge,wasted_usd_pct,wasted_usd_pct_priced_only,reverted_or_reopened_pct,"
        "priced_coverage,unmetered_runs,pr_share,unknown_prs\n")


def rows(*lines):
    by_day = import_v1.points(csv.DictReader(io.StringIO(HEAD + "".join(line + "\n" for line in lines))))
    return {(day, m, maker): (v, src) for day, pts in by_day.items() for m, maker, v, src in pts}


class ImportV1(unittest.TestCase):
    def test_run_record_only_empty_is_no_data_and_unknown_stays_visible(self):
        got = rows("2026-12-14,v1,pr200-body,1,9,,1,1,,0,0,1,0,0.2,3",
                   "2026-12-14,v1,run-record,3,,10.6420,26.8125,27.8,,0.5456,0.0000,0.8672,89,0.75,1")
        self.assertEqual(got["2026-12-14", "usd_per_merged_pr", "v1"], (None, "v1"))
        self.assertEqual(got["2026-12-14", "usd_per_merged_pr_lower_bound", "v1"], (10.642, "v1"))
        self.assertEqual(got["2026-12-14", "reverted_or_reopened_pct", "v1"], (0.0, "v1"))
        self.assertEqual(got["2026-12-14", "merged_prs", "v1"], (3.0, "v1"))
        self.assertEqual(got["2026-12-14", "merged_prs", "unknown"], (1.0, "v1"))
        self.assertEqual(got["2026-12-14", "pr_share", "unknown"], (0.25, "v1"))

    def test_day_after_the_move_is_refused(self):
        with self.assertRaisesRegex(ValueError, "2026-12-17"):
            rows("2026-12-17,v1,run-record,1,,,,,,,,,,1,0")


if __name__ == "__main__":
    unittest.main()
