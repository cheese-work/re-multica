import datetime as dt
import json
import re
import os
import tempfile
import unittest
from unittest import mock

import metric_points as mp
import v2_scorecard as sc
from test_v2_scorecard import ASOF, I, P, snap

PRICES = {"model-a": {"input_cost_per_token": 0.001, "output_cost_per_token": 0.001,
                      "cache_read_input_token_cost": 0.0, "cache_creation_input_token_cost": 0.0}}
DAY = "2026-12-19"


def run(rid, issue, model="model-a", status="completed"):
    return {"id": rid, "issue_id": issue, "agent_id": "ag1", "status": status,
            "started_at": "2026-12-19T01:00:00Z", "completed_at": "2026-12-19T02:00:00Z",
            "created_at": "2026-12-19T01:00:00Z",
            "usage": [{"model": model, "input_tokens": 1000, "output_tokens": 0}]}


def gh(maker="v2", merged="2026-12-19T05:00:00Z", reverts=()):
    return {"merged_at": merged, "base_ref": "main", "default_branch": "main", "maker": maker, "reverts": list(reverts)}


def points(runs, issues, ghs, orca=None):
    model = sc.Model(snap(runs, issues, ghs), sc.Pricing(PRICES, {}), asof=ASOF)
    return {(m, k): v for m, k, v, _ in mp.points(model, DAY, orca)}


def one(model="model-a", maker="v2", **kw):
    iss = I("i1", "RC-1", prs=[P("o/r#1", "2026-12-19T05:00:00Z")], changes=[
        {"at": "2026-12-19T00:00:00Z", "from": "todo", "to": "in_progress"}], **kw)
    return [run("r1", "i1", model)], [iss], {"o/r#1": gh(maker)}


class Points(unittest.TestCase):
    def test_priced_day_by_maker(self):
        p = points(*one())
        self.assertEqual(p["usd_per_merged_pr", "v2"], 1.0)
        self.assertEqual(p["runs_per_merged_pr", "v2"], 1.0)
        self.assertEqual(p["hours_start_to_merge", "v2"], 5.0)
        self.assertEqual(p["wasted_usd_pct", "v2"], 0.0)
        self.assertEqual(p["reverted_or_reopened_pct", "v2"], 0.0)
        self.assertEqual(p["priced_coverage", "v2"], 1.0)

    def test_unpriced_model_is_no_data_not_zero(self):
        p = points(*one(model="mystery"))
        self.assertIsNone(p["usd_per_merged_pr", "v2"])
        self.assertIsNone(p["usd_per_merged_pr_lower_bound", "v2"])
        self.assertIsNone(p["wasted_usd_pct", "v2"])
        self.assertIsNone(p["wasted_usd_pct_priced_only", "v2"])
        self.assertEqual(p["priced_coverage", "v2"], 0.0)

    def test_partly_priced_group_is_only_a_lower_bound(self):
        runs, issues, ghs = one()
        p = points(runs + [run("r2", "i1", "mystery")], issues, ghs)
        self.assertIsNone(p["usd_per_merged_pr", "v2"])
        self.assertEqual(p["usd_per_merged_pr_lower_bound", "v2"], 1.0)

    def test_completed_run_without_usage_is_not_a_full_total(self):
        runs, issues, ghs = one()
        p = points(runs + [dict(run("r2", "i1"), usage=[])], issues, ghs)
        self.assertIsNone(p["usd_per_merged_pr", "v2"])
        self.assertEqual(p["usd_per_merged_pr_lower_bound", "v2"], 1.0)
        p = points(runs + [dict(run("r2", "i1", status="cancelled"), usage=[], started_at=None)], issues, ghs)
        self.assertEqual((p["usd_per_merged_pr", "v2"], p["unmetered_runs", "v2"]), (1.0, 1))

    def test_started_failed_run_without_usage_is_not_a_full_total(self):
        runs, issues, ghs = one()
        p = points(runs + [dict(run("r2", "i1", status="failed"), usage=[])], issues, ghs)
        self.assertIsNone(p["usd_per_merged_pr", "v2"])
        self.assertIsNone(p["wasted_usd_pct", "v2"])

    def test_unpriced_waste_is_no_data_not_zero(self):
        runs, issues, ghs = one()
        for bad in (run("r2", "i1", "mystery", "failed"), dict(run("r2", "i1", status="failed"), usage=[])):
            p = points(runs + [bad], issues, ghs)
            self.assertIsNone(p["wasted_usd_pct", "v2"])
            self.assertIsNone(p["wasted_usd_pct_priced_only", "v2"])

    def test_empty_maker_and_missing_sources_are_no_data(self):
        p = points(*one())
        self.assertEqual(p["merged_prs", "v1"], 0)
        for maker in ("v1", "orca", "unknown"):
            self.assertIsNone(p["usd_per_merged_pr", maker])
        self.assertEqual(p["pr_share", "unknown"], 0.0)

    def test_orca_cost_comes_only_from_the_daily_file(self):
        self.assertIsNone(points(*one(maker="orca"))["usd_per_merged_pr", "orca"])
        p = points(*one(maker="orca"), orca={"merged_prs": 4, "usd": 10.0, "wasted_usd": 1.0, "runs": 8})
        self.assertEqual((p["usd_per_merged_pr", "orca"], p["runs_per_merged_pr", "orca"],
                          p["wasted_usd_pct", "orca"]), (2.5, 2.0, 10.0))

    def test_reverted_and_reopened(self):
        runs, issues, ghs = one()
        ghs["o/r#2"] = gh(reverts=["o/r#1"], merged="2026-12-20T05:00:00Z")
        self.assertEqual(points(runs, issues, ghs)["reverted_or_reopened_pct", "v2"], 100.0)
        runs, issues, ghs = one(status="todo")
        issues[0]["status_changes"].append({"at": "2026-12-19T06:00:00Z", "from": "done", "to": "todo"})
        self.assertEqual(points(runs, issues, ghs)["reverted_or_reopened_pct", "v2"], 100.0)

    def test_reopen_after_the_follow_up_window_does_not_count(self):
        runs, issues, ghs = one(status="todo")
        ghs["o/r#2"] = gh(reverts=["o/r#1"], merged="2026-12-27T05:00:00Z")
        issues[0]["status_changes"].append({"at": "2026-12-27T06:00:00Z", "from": "done", "to": "todo"})
        self.assertEqual(points(runs, issues, ghs)["reverted_or_reopened_pct", "v2"], 0.0)

    def test_daily_job_recomputes_the_follow_up_window_but_no_v1_day(self):
        self.assertEqual(mp.default_days(dt.date(2026, 12, 19)), ["2026-12-17", "2026-12-18", "2026-12-19"])
        self.assertEqual(mp.default_days(dt.date(2026, 12, 30))[::7], ["2026-12-23", "2026-12-30"])

    def test_sql_replays_identically_and_upserts(self):
        model = sc.Model(snap(*one()), sc.Pricing(PRICES, {}), asof=ASOF)
        ws = "00000000-0000-4000-8000-000000000001"
        a = mp.sql(ws, {DAY: mp.points(model, DAY)})
        self.assertEqual(a, mp.sql(ws, {DAY: mp.points(model, DAY)}))
        self.assertTrue(a.startswith("\\set ON_ERROR_STOP on\n"), "psql must exit non-zero on an SQL error")
        self.assertIn("ON CONFLICT (workspace_id, metric, scope_type, scope_id, at) DO UPDATE", a)
        self.assertIn("NULL", a)


    def test_no_real_workspace_id_is_committed(self):
        uuid_re = re.compile(r"[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}", re.I)
        for folder, _, names in os.walk(mp.HERE):
            for name in names:
                if name.endswith(".pyc"):
                    continue
                with open(os.path.join(folder, name), errors="ignore") as f:
                    found = [u for u in uuid_re.findall(f.read()) if not u.startswith("00000000-")]
                self.assertEqual(found, [], f"{name}: use a synthetic 00000000- ID")

    def test_apply_needs_a_configured_database_command(self):
        with mock.patch.dict(os.environ, {}, clear=True), self.assertRaisesRegex(SystemExit, "METRICS_PSQL"):
            mp.main(["--snapshot", "absent", "--workspace-id", "x", "--apply"])


class Makers(unittest.TestCase):
    def test_body_then_run_record_then_unknown(self):
        tails = {"0123456789ab"}
        for body, ref, want in (
                ("Agent: DevPool · Requested by: @x · Issue: RC-663\nOrca chat: none", "x", "v2"),
                ("Role: DevPool. Tool: Claude Code in Orca.", "x", "orca"),
                ("DevPool, Claude Code in Orca, model x.", "x", "orca"),
                ("Role: DevPool · Orca tasks task_0123456789ab (change)", "x", "orca"),
                ('RC-569 · DevPool, Claude Code, Orca workspace "rc-569".', "x", "orca"),
                ("Author lab: Anthropic. Agent: DevPool · Requested by: @x · Issue: RC-5", "x", "v2"),
                ("Agent: Engineer · Requested by: @x · Issue: CHE-1", "x", "v1"),
                ("Totals arrive from the Orca coordinator.", "x", "unknown"),
                (None, "agent/devpool/0123456789ab", "v2"),
                (None, "agent/devpool/000000000000", "unknown")):
            self.assertEqual(sc.classify_maker(body, ref, tails), want, body)
        self.assertEqual(sc.revert_targets("o/r", "Reverts o/r#4\nReverts #5"), ["o/r#4", "o/r#5"])

    def test_github_failure_writes_nothing(self):
        with tempfile.NamedTemporaryFile("w", suffix=".json") as f:
            json.dump({"github_prs": {"o/r#1": {"error": "gh: HTTP 502"}}}, f)
            f.flush()
            with self.assertRaisesRegex(SystemExit, "nothing written"):
                mp.main(["--snapshot", f.name, "--workspace-id", "x", "--psql", "false", "--apply"])

    def test_v1_days_are_never_overwritten(self):
        for day in ("2026-12-16", "20261216", "2026-W51-3"):
            with self.subTest(day=day), self.assertRaisesRegex(SystemExit, "import_v1"):
                mp.main(["--snapshot", "absent", "--workspace-id", "x", "--day", day, "--apply"])

    def test_404_on_a_pr_known_as_merged_writes_nothing(self):
        with tempfile.NamedTemporaryFile("w", suffix=".json") as f:
            json.dump({"issues": [{"prs": [{"key": "o/r#1", "state": "merged", "merged_at": DAY}]}],
                       "github_prs": {"o/r#1": {"error": "gh: Not Found (HTTP 404)"}}}, f)
            f.flush()
            with self.assertRaisesRegex(SystemExit, "nothing written"):
                mp.main(["--snapshot", f.name, "--workspace-id", "x", "--psql", "false", "--apply"])


if __name__ == "__main__":
    unittest.main()
