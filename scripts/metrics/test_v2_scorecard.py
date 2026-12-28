#!/usr/bin/env python3
"""Tests for v2_scorecard.py. Run: python3 -m unittest -v test_v2_scorecard"""
import argparse
import copy
import hashlib
import json
import os
import stat
import subprocess
import sys
import tempfile
import textwrap
import unittest
from unittest import mock

HERE = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, HERE)
import v2_scorecard as sc

sc.PRODUCT_PATTERN = "alpha"  # deployments set their own; the default matches nothing  # noqa: E402

PRICING = {
    "model-a": {"input_cost_per_token": 1e-06, "output_cost_per_token": 1e-05,
                "cache_read_input_token_cost": 1e-07, "cache_creation_input_token_cost": 2e-06},
    "model-nocw": {"input_cost_per_token": 1e-06, "output_cost_per_token": 1e-05,
                   "cache_read_input_token_cost": 1e-07, "cache_creation_input_token_cost": None},
    "gpt-x": {"input_cost_per_token": 2e-06, "output_cost_per_token": 2e-05,
              "cache_read_input_token_cost": 2e-07, "cache_creation_input_token_cost": 0},
    "sample_spec": "not-a-dict",
}
ASOF = "2026-12-20T00:00:00Z"


def U(model, i=0, o=0, cr=0, cw=0):
    return {"model": model, "provider": "p", "input_tokens": i, "output_tokens": o,
            "cache_read_tokens": cr, "cache_write_tokens": cw}


def R(rid, issue, status="completed", done="2026-12-19T10:00:00Z", usage=None, agent="ag1"):
    return {"id": rid, "agent_id": agent, "issue_id": issue, "chat_session_id": None, "autopilot_run_id": None,
            "kind": "direct", "status": status, "attempt": 1, "created_at": done, "started_at": done,
            "completed_at": done if status in sc.TERMINAL else None, "usage": usage or [], "sources": ["agent_tasks"]}


def I(iid, ident, status="done", parent=None, changes=None, prs=None, sub=None, touches=None, server=None):
    return {"id": iid, "identifier": ident, "status": status, "status_category": status, "parent_issue_id": parent,
            "project_id": "p", "created_at": "2026-12-18T00:00:00Z", "submission_pr": sub,
            "status_changes": changes if changes is not None else ([{"at": "2026-12-19T11:00:00Z", "from": "in_review", "to": "done", "actor_type": "agent"}] if status == "done" else []),
            "member_touches": touches or [], "prs": prs or [], "server_usage": server}


def P(key, merged=None, state="closed"):
    return {"key": key, "state": state, "merged_at": merged, "author": "bot[bot]", "link_source": "title"}


def snap(runs, issues, gh=None, agents=None):
    return {"schema": sc.SCHEMA, "captured_at": ASOF, "source": {}, "warnings": [],
            "agents": agents or [{"id": "ag1", "name": "Agent One", "model": "model-a", "runtime_id": "rt"},
                                 {"id": "ag2", "name": "Agent Two", "model": "gpt-x", "runtime_id": "rt"}],
            "runs": runs, "issues": issues, "github_prs": gh or {}}


def rd(path):
    with open(path) as f:
        return f.read()


def wr(path, text):
    with open(path, "w") as f:
        f.write(text)


def sha(path):
    with open(path, "rb") as f:
        return hashlib.sha256(f.read()).hexdigest()


def cfg(**kw):
    d = dict(cache_min_tokens=5_000_000, cache_hit_floor=0.70, wei_usd_per_pr_target=5.0,
             wei_prs_per_day_target=5.0, wei_fail_ceiling=0.25, wei_min_coverage=0.95)
    d.update(kw)
    return sc.Cfg(argparse.Namespace(**d))


def pricing():
    return sc.Pricing(PRICING, {"path": "t.json", "sha256": "0" * 64, "entries": len(PRICING)})


def model(s, asof=ASOF):
    return sc.Model(s, pricing(), asof=asof)


def window(m):
    s, e = m.window(0)
    return m.metrics(s, e, cfg())


class PricingTests(unittest.TestCase):
    def test_exact_price(self):
        usd, st, key = pricing().price_row(U("model-a", i=1000, o=100, cr=10000, cw=50))
        self.assertEqual(st, "priced")
        self.assertAlmostEqual(usd, 1000e-6 + 100e-5 + 10000e-7 + 50 * 2e-6)

    def test_missing_model_never_uses_sibling(self):
        for m in ("model-a-preview", "model-b", "gpt-x-high", "", None):
            usd, st, _ = pricing().price_row(U(m, i=10))
            self.assertIsNone(usd)
            self.assertEqual(st, "missing-model")

    def test_routing_prefix_is_stripped_only(self):
        usd, st, key = pricing().price_row(U("custom:host-openai:gpt-x", i=1))
        self.assertEqual((st, key), ("priced", "gpt-x"))
        usd, st, key = pricing().price_row(U("vendor/model-a", i=1))
        self.assertEqual((st, key), ("priced", "model-a"))

    def test_missing_rate_only_matters_when_tokens_nonzero(self):
        self.assertEqual(pricing().price_row(U("model-nocw", i=10, cw=0))[1], "priced")
        usd, st, _ = pricing().price_row(U("model-nocw", i=10, cw=5))
        self.assertEqual((usd, st), (None, "missing-rate:cache_write_tokens"))

    def test_zero_rate_is_a_real_rate(self):
        self.assertEqual(pricing().price_row(U("gpt-x", cw=100))[:2], (0.0, "priced"))

    def test_non_dict_entry_is_missing(self):
        self.assertEqual(pricing().price_row(U("sample_spec", i=1))[1], "missing-model")


class FalseZeroAndCoverage(unittest.TestCase):
    def test_false_zero_server_ticks_are_ignored_and_reported(self):
        server = {"cost_usd_ticks": 0, "total_input_tokens": 1000, "total_output_tokens": 0, "total_cache_read_tokens": 0}
        s = snap([R("r1", "i1", usage=[U("model-a", i=1000)])], [I("i1", "RC-1", server=server)])
        m = model(s)
        w = window(m)
        self.assertAlmostEqual(w["usd"], 0.001)
        md, _, _ = sc.render_markdown(m, cfg())
        self.assertIn("False zero: 1/1 issues", md)

    def test_unpriced_tokens_are_listed_not_zeroed(self):
        s = snap([R("r1", "i1", usage=[U("model-a", i=1000)]),
                  R("r2", "i1", usage=[U("mystery-9", i=3000)]),
                  R("r3", "i1", usage=[U("model-a", i=1000), U("mystery-9", i=1000)])],
                 [I("i1", "RC-1")])
        w = window(model(s))
        c = w["coverage"]
        self.assertEqual((c["priced"], c["unpriced"], c["partial"]), (1, 1, 1))
        self.assertEqual(c["unpriced_tokens"], 4000)
        self.assertEqual(c["priced_tokens"], 2000)
        self.assertAlmostEqual(c["token_coverage"], 2000 / 6000)
        self.assertEqual(c["missing"], {"mystery-9 (missing-model)": 4000})
        self.assertAlmostEqual(w["usd"], 0.002)

    def test_unmetered_terminal_run_is_counted_and_flagged(self):
        s = snap([R("r1", "i1", usage=[]), R("r2", "i1", usage=[U("model-a", i=1)])], [I("i1", "RC-1")])
        m = model(s)
        w = window(m)
        self.assertEqual((w["runs"], w["coverage"]["unmetered"]), (2, 1))
        md, _, _ = sc.render_markdown(m, cfg())
        self.assertIn("Incomplete usage: 1 terminal run(s) with no usage rows", md)

    def test_inflight_runs_excluded_from_cost(self):
        s = snap([R("r1", "i1", status="running", usage=[U("model-a", i=10**6)])], [I("i1", "RC-1")])
        w = window(model(s))
        self.assertEqual((w["runs"], w["inflight"], w["usd"]), (0, 1, 0.0))


class DedupAndAttribution(unittest.TestCase):
    def base(self):
        runs = [R("r1", "i1", done="2026-12-19T09:00:00Z", usage=[U("model-a", i=1000)]),
                R("r2", "i2", done="2026-12-19T09:30:00Z", usage=[U("model-a", i=2000)]),
                R("r3", "i1", done="2026-12-19T13:00:00Z", usage=[U("model-a", i=4000)]),  # after merge
                R("r4", "i0", done="2026-12-19T09:00:00Z", usage=[U("model-a", i=8000)])]  # parent
        issues = [I("i0", "RC-10", status="in_progress", prs=[P("o/r#1", state="open")]),
                  I("i1", "RC-11", parent="i0", prs=[P("o/r#1", state="open")]),
                  I("i2", "RC-12", parent="i0", sub="o/r#1")]
        gh = {"o/r#1": {"state": "closed", "merged_at": "2026-12-19T12:00:00Z", "merge_commit_sha": "abc", "author": "bot[bot]",
                        "base_ref": "main", "default_branch": "main"}}
        return snap(runs, issues, gh)

    def test_duplicate_run_rows_dropped(self):
        s = self.base()
        s["runs"].append(copy.deepcopy(s["runs"][0]))
        m = model(s)
        self.assertEqual(m.dup_runs, 1)
        self.assertEqual(len(m.runs), 4)

    def test_pr_dedup_metadata_link_shared_parent_and_cutoff(self):
        m = model(self.base())
        self.assertEqual(list(m.prs), ["o/r#1"])
        p = m.prs["o/r#1"]
        self.assertEqual(p["issue_ids"], ["i1", "i2"])             # parent RC-10 excluded, RC-12 via metadata
        self.assertEqual(m.parent_excluded, [("o/r#1", "RC-10")])
        self.assertEqual([r["id"] for r in p["runs"]], ["r1", "r2"])  # r3 after merge, r4 on parent
        self.assertEqual(sc.iso(p["merged_at"]), "2026-12-19T12:00:00Z")  # GitHub overrides stale open snapshot
        self.assertEqual(m.pr_mismatch, [("o/r#1", "open", None, "2026-12-19T12:00:00Z")])
        w = window(m)
        self.assertEqual(len(w["merged"]), 1)
        self.assertAlmostEqual(w["pr_cost"][0][1], 0.003)

    def test_unverified_pr_falls_back_and_is_flagged(self):
        s = self.base()
        s["github_prs"] = {"o/r#1": {"error": "gh: Not Found (HTTP 404)"}}
        s["issues"][1]["prs"] = [P("o/r#1", merged="2026-12-19T12:00:00Z")]
        m = model(s)
        self.assertFalse(m.prs["o/r#1"]["verified"])
        md, _, _ = sc.render_markdown(m, cfg())
        self.assertIn("GitHub-unverified PRs (Multica snapshot merge time used): o/r#1 — reason: gh: Not Found (HTTP 404)", md)

    def test_reopened_done_issue_not_closed(self):
        ch = [{"at": "2026-12-19T01:00:00Z", "from": "in_review", "to": "done", "actor_type": "agent"},
              {"at": "2026-12-19T02:00:00Z", "from": "done", "to": "in_review", "actor_type": "member"}]
        m = model(snap([], [I("i1", "RC-1", status="merged", changes=ch)]))
        self.assertIsNone(m.issues["i1"]["done_at"])
        self.assertEqual(len(window(m)["closed"]), 0)

    def test_first_pass_and_human_touches(self):
        s = self.base()
        s["issues"][1]["status_changes"] = [
            {"at": "2026-12-19T08:00:00Z", "from": "agent_review", "to": "in_progress", "actor_type": "agent"},
            {"at": "2026-12-19T11:00:00Z", "from": "in_review", "to": "done", "actor_type": "agent"}]
        s["issues"][1]["member_touches"] = ["2026-12-19T08:00:00Z", "2026-12-19T13:00:00Z"]  # 2nd after merge
        w = window(model(s))
        self.assertEqual((w["first_pass_rate"], w["human_touches_per_pr"]), (0.0, 1.0))
        s["issues"][1]["status_changes"][0]["to"] = "blocked"  # a wait is not rework
        self.assertEqual(window(model(s))["first_pass_rate"], 1.0)


class CacheThresholds(unittest.TestCase):
    def cohort(self, inp, cr):
        return window(model(snap([R("r1", "i1", usage=[U("model-a", i=inp, cr=cr)])], [I("i1", "RC-1")])))["cache"][0]

    def test_threshold_boundaries(self):
        c = self.cohort(1_500_000, 3_499_999)  # 4,999,999 tokens
        self.assertFalse(c["eligible"])
        self.assertFalse(c["flag"])
        c = self.cohort(1_500_000, 3_500_000)  # exactly 5M, hit 70.0%
        self.assertTrue(c["eligible"])
        self.assertAlmostEqual(c["hit"], 0.70)
        self.assertFalse(c["flag"])
        c = self.cohort(1_550_000, 3_450_000)  # 5M, hit 69%
        self.assertTrue(c["flag"])

    def test_cohorts_split_by_model_and_agent(self):
        s = snap([R("r1", "i1", usage=[U("model-a", i=1, cr=9)], agent="ag1"),
                  R("r2", "i1", usage=[U("model-a", i=5, cr=5)], agent="ag2"),
                  R("r3", "i1", usage=[U("gpt-x", i=1)], agent="ag1")], [I("i1", "RC-1")])
        keys = [(c["model"], c["agent"]) for c in window(model(s))["cache"]]
        self.assertEqual(keys, [("gpt-x", "Agent One"), ("model-a", "Agent One"), ("model-a", "Agent Two")])


class StatsAndWei(unittest.TestCase):
    def test_quantiles_and_gini(self):
        v = [1, 2, 3, 4, 5, 6, 7, 8, 9, 10]
        d = sc.dist(v)
        self.assertAlmostEqual(d["p50"], 5.5)
        self.assertAlmostEqual(d["p90"], 9.1)
        self.assertAlmostEqual(d["p95"], 9.55)
        self.assertAlmostEqual(d["top5_avg"], 8.0)
        self.assertAlmostEqual(sc.gini([1, 1, 1, 1]), 0.0)
        self.assertAlmostEqual(sc.gini([0, 0, 0, 10]), 0.75)
        self.assertIsNone(sc.dist([]))
        self.assertIsNone(sc.gini([0, 0]))

    def test_wei_needs_coverage_and_prs(self):
        s = DedupAndAttribution().base()
        w = window(model(s))
        self.assertIsNotNone(w["wei"]["total"])
        self.assertEqual(w["wei"]["parts"]["cost"], 100.0)    # $0.015/PR <= $5 target
        self.assertAlmostEqual(w["wei"]["parts"]["throughput"], 100 * (1 / 7) / 5)
        self.assertEqual(w["wei"]["parts"]["reliability"], 100.0)
        self.assertEqual(w["wei"]["parts"]["balance"], 0.0)   # single agent
        s["runs"].append(R("r9", "i1", done="2026-12-19T09:00:00Z", usage=[U("nope", i=10**6)]))
        w = window(model(s))
        self.assertIsNone(w["wei"]["parts"]["cost"])          # coverage < 95%
        self.assertIsNone(w["wei"]["total"])

    def test_logscore(self):
        self.assertEqual(sc._logscore(5, 5), 100.0)
        self.assertAlmostEqual(sc._logscore(50, 5), 0.0)
        self.assertAlmostEqual(sc._logscore(5 * 10 ** 0.5, 5), 50.0)


class EmptyAndOutputs(unittest.TestCase):
    def test_empty_window_is_explicit_and_digest_silent(self):
        m = model(snap([], []))
        md, cur, prv = sc.render_markdown(m, cfg())
        self.assertIn("**Empty window (This week):** no terminal runs; no deliveries", md)
        self.assertIsNone(cur["usd_per_pr"])
        self.assertIsNone(cur["wei"]["total"])
        self.assertEqual(sc.render_digest(cur, prv), "")
        self.assertNotIn("$0.00 / merged", md)

    def test_digest_is_capped_at_three_lines_and_markdown(self):
        s = DedupAndAttribution().base()
        s["runs"].append(R("r9", "i1", done="2026-12-19T09:00:00Z", usage=[U("nope", i=10**6, cr=10**7)]))
        _, cur, prv = sc.render_markdown(model(s), cfg())
        d = sc.render_digest(cur, prv)
        self.assertEqual(len(d.strip().splitlines()), 3)
        self.assertTrue(all(l.startswith("- ") for l in d.strip().splitlines()))
        self.assertIn("UNPRICED: nope", d)
        self.assertNotIn("<", d)

    def test_checkpoint_lines(self):
        m = model(DedupAndAttribution().base())
        _, cur, _ = sc.render_markdown(m, cfg())
        lines = sc.render_checkpoint(m, cur).strip().splitlines()
        self.assertTrue(lines[0].startswith("rc50 window=2026-12-13T00:00:00Z..2026-12-20T00:00:00Z usd_matched=0.0150"))
        self.assertIn("rc50 agent=Agent_One model=model-a runs=4 pricing=priced usd=0.0150 tokens=15000 unpriced_tokens=0 cache_hit=0.0000 "
                      "cache_read_usd=0.0000 cache_write_usd=0.0000 cache_matched_usd=0.0000", lines)

    def test_markdown_has_no_html_tables(self):
        md, _, _ = sc.render_markdown(model(DedupAndAttribution().base()), cfg())
        self.assertNotIn("<table", md)
        self.assertIn("| Metric | This week | Last week | Δ |", md)


class ReplayAndCollect(unittest.TestCase):
    def run_report(self, snap_path, pricing_path, out):
        subprocess.run([sys.executable, os.path.join(HERE, "v2_scorecard.py"), "report", "--snapshot", snap_path,
                        "--pricing", pricing_path, "--format", "all", "--out", out], check=True, capture_output=True)
        return {ext: sha(out + ext) for ext in (".md", ".digest.md", ".rc50.txt")}

    def test_offline_replay_is_byte_identical(self):
        with tempfile.TemporaryDirectory() as d:
            sp, pp = os.path.join(d, "s.json"), os.path.join(d, "p.json")
            wr(sp, json.dumps(DedupAndAttribution().base()))
            wr(pp, json.dumps(PRICING))
            a = self.run_report(sp, pp, os.path.join(d, "a"))
            b = self.run_report(sp, pp, os.path.join(d, "b"))
            self.assertEqual(a, b)

    def test_baseline_cohort_comes_from_a_local_file(self):
        with tempfile.TemporaryDirectory() as d:
            path = os.path.join(d, "b.json")
            wr(path, json.dumps({"prs": {"o/r#9": [["RC-1"], "2026-12-19T00:00:00Z", "abc", 1, 1, 1, 0]}, "status": {}}))
            prs, status = sc.load_baseline(path)
        with mock.patch.object(sc, "BASELINE", prs), mock.patch.object(sc, "BASELINE_STATUS", status):
            md, _, _ = sc.render_markdown(model(DedupAndAttribution().base()), cfg())
        self.assertIn("| o/r#9 | RC-1 |", md)
        self.assertNotIn("Baseline cohort", sc.render_markdown(model(DedupAndAttribution().base()), cfg())[0])

    def test_unset_product_pattern_is_not_reported_as_below_target(self):
        with mock.patch.object(sc, "PRODUCT_PATTERN", sc.UNSET_PATTERN):
            md = sc.render_markdown(model(DedupAndAttribution().base()), cfg())[0]
        self.assertIn("of agent seconds: **not configured**", md)

    def test_schema_guard(self):
        with self.assertRaises(ValueError):
            sc.Model({"schema": "other"}, pricing())

    @unittest.skipUnless(os.path.exists(os.path.join(HERE, "live", "snapshot.json")) and sc.BASELINE, "no live snapshot and baseline")
    def test_live_snapshot_baseline_and_replay(self):
        live = os.path.join(HERE, "live")
        s = json.loads(rd(os.path.join(live, "snapshot.json")))
        m = sc.Model(s, sc.Pricing.load(os.path.join(HERE, "pricing", "model_prices.json")))
        rows, status, st_ok, _ = sc.baseline_cohort(m)
        self.assertEqual([v for _, _, v, _ in rows], ["MATCH"] * len(sc.BASELINE))
        self.assertTrue(st_ok, status)
        with tempfile.TemporaryDirectory() as d:
            a = self.run_report(os.path.join(live, "snapshot.json"), os.path.join(HERE, "pricing", "model_prices.json"), os.path.join(d, "a"))
            b = self.run_report(os.path.join(live, "snapshot.json"), os.path.join(HERE, "pricing", "model_prices.json"), os.path.join(d, "b"))
            self.assertEqual(a, b)

    def test_collect_pages_dedups_and_scrubs(self):
        """Fake CLI: 2 issue pages, 2 agent-task pages (cursor on stderr), a run seen via both sources,
        private fields in runs/metadata that must not reach the snapshot."""
        fake = textwrap.dedent(r'''
            #!/usr/bin/env python3
            import json, sys
            a = [x for x in sys.argv[1:] if x not in ("--output", "json")]
            def out(o, err=""):
                print(json.dumps(o)); sys.stderr.write(err); sys.exit(0)
            run = lambda rid, iss: {"id": rid, "agent_id": "ag1", "issue_id": iss, "kind": "direct", "status": "completed",
                "created_at": "2026-12-19T01:00:00Z", "completed_at": "2026-12-19T01:00:00Z", "attempt": 1,
                "result": {"output": "PRIVATE-OUTPUT"}, "attribution": {"initiator": {"email": "x@example.com"}},
                "usage": [{"model": "model-a", "provider": "p", "input_tokens": 5, "output_tokens": 1,
                           "cache_read_tokens": 0, "cache_write_tokens": 0, "secret": "S"}]}
            if a[:1] == ["--version"]: print("multica test"); sys.exit(0)
            if a[:2] == ["agent", "list"]: out([{"id": "ag1", "name": "A", "model": "model-a", "runtime_id": "rt", "thinking_level": "high", "instructions": "PRIVATE-INSTR"}])
            if a[:2] == ["project", "list"]:
                out([{"id": "pz", "title": "Zed", "archived_at": "2026-12-18T00:00:00Z", "description": "PRIVATE-DESC"}] if "--archived" in a
                    else [{"id": "p", "title": "alpha", "archived_at": None}])
            if a[:2] == ["issue", "list"]:
                off = int(a[a.index("--offset") + 1])
                iss = [{"id": f"i{off}", "identifier": f"RC-{off}", "status": "done", "status_category": "done",
                        "parent_issue_id": None, "project_id": "p", "created_at": "2026-12-18T00:00:00Z",
                        "metadata": {"submission_pr": "see https://github.com/o/r/pull/7 thanks", "notes": "PRIVATE-META"}}]
                out({"issues": iss, "has_more": off == 0})
            if a[:2] == ["agent", "tasks"]:
                if "--before" in a: out([run("r2", "i0"), run("r1", "i0")])
                out([run("r1", "i0")], 'More runs available; use --before "cur|r1" to fetch the next page.\n')
            if a[:2] == ["issue", "runs"]: out([run("r1", a[2])])
            if a[:2] == ["issue", "pull-requests"]: out({"pull_requests": []})
            if a[:2] == ["issue", "timeline"]: out([{"type": "comment", "actor_type": "member", "created_at": "2026-12-19T00:00:00Z", "content": "PRIVATE-COMMENT"}])
            if a[:2] == ["issue", "usage"]: out({"cost_usd_ticks": 0, "total_input_tokens": 5})
            sys.exit(2)
        ''').lstrip()
        fake_gh = "#!/bin/sh\necho '{\"state\":\"closed\",\"merged_at\":\"2026-12-19T02:00:00Z\",\"merge_commit_sha\":\"m\",\"user\":{\"login\":\"b[bot]\"}}'\n"
        with tempfile.TemporaryDirectory() as d:
            cli, gh, out = os.path.join(d, "multica"), os.path.join(d, "gh"), os.path.join(d, "snap.json")
            for p, body in ((cli, fake), (gh, fake_gh)):
                wr(p, body)
                os.chmod(p, os.stat(p).st_mode | stat.S_IEXEC)
            sc.main(["collect", "--cli", cli, "--gh", gh, "--out", out, "--workers", "2"])
            raw = rd(out)
            s = json.loads(raw)
        self.assertEqual([i["identifier"] for i in s["issues"]], ["RC-0", "RC-1"])
        self.assertEqual([r["id"] for r in s["runs"]], ["r1", "r2"])
        self.assertEqual(sorted(s["runs"][0]["sources"]), ["agent_tasks", "issue_runs"])
        self.assertEqual(s["issues"][0]["submission_pr"], "o/r#7")
        self.assertEqual(s["issues"][0]["member_touches"], ["2026-12-19T00:00:00Z"])
        self.assertIn("o/r#7", s["github_prs"])
        self.assertEqual(s["projects"], [{"archived": False, "id": "p", "title": "alpha"}, {"archived": True, "id": "pz", "title": "Zed"}])
        self.assertEqual(s["agents"][0]["thinking_level"], "high")
        for needle in ("PRIVATE", "example.com", '"secret"', '"result"', '"attribution"'):
            self.assertNotIn(needle, raw)


class R2Regressions(unittest.TestCase):
    """Pilot r1 findings: GitHub-verified overcount, unpriced exported as 0, overlap, cache formula."""

    def two_prs(self):
        s = DedupAndAttribution().base()
        # o/r#1 is GitHub-verified; x/y#2 is only known to Multica (GitHub denied).
        s["issues"].append(I("i3", "RC-13", prs=[P("x/y#2", merged="2026-12-19T12:30:00Z")]))
        s["runs"].append(R("r5", "i3", done="2026-12-19T12:10:00Z", usage=[U("model-a", i=1000)]))
        s["github_prs"]["x/y#2"] = {"error": "gh: Not Found (HTTP 404)"}
        return s

    def test_unverified_merge_is_not_labelled_github_verified(self):
        m = model(self.two_prs())
        w = window(m)
        self.assertEqual([p["key"] for p in w["merged_all"]], ["o/r#1", "x/y#2"])
        self.assertEqual([p["key"] for p in w["merged"]], ["o/r#1"])         # deliveries only
        self.assertEqual([p["key"] for p in w["merged_fallback"]], ["x/y#2"])
        self.assertAlmostEqual(w["usd_per_pr"], w["usd"] / 1)
        md, cur, prv = sc.render_markdown(m, cfg())
        self.assertNotIn("Merged PRs (GitHub-verified)", md)
        self.assertIn("| **Deliveries** (GitHub-confirmed merge into default branch) | 1 |", md)
        self.assertIn("| … excluded: merge not readable on GitHub (Multica time only) | 1 |", md)
        self.assertIn("| x/y#2 | Multica only | unknown | Unknown |", md)
        self.assertIn("1 deliveries (excluded: 1 unverified)", sc.render_digest(cur, prv))

    def test_non_default_branch_merge_excluded_from_D(self):
        s = self.two_prs()
        s["github_prs"]["o/r#1"]["base_ref"] = "feature/x"
        w = window(model(s))
        self.assertEqual([p["key"] for p in w["merged_nondefault"]], ["o/r#1"])
        self.assertEqual(w["merged"], [])
        self.assertIsNone(w["usd_per_pr"])
        md, _, _ = sc.render_markdown(model(s), cfg())
        self.assertIn("`feature/x` (**non-default**)", md)

    def test_r1_snapshot_without_base_is_unknown_not_default(self):
        s = DedupAndAttribution().base()
        for k in ("base_ref", "default_branch"):   # r1 snapshots have no base fields
            del s["github_prs"]["o/r#1"][k]
        w = window(model(s))
        self.assertEqual(len(w["merged_gh"]), 1)
        self.assertEqual(w["merged"], [])
        self.assertEqual(len(w["merged_gh_unknown_base"]), 1)

    def test_checkpoint_never_exports_unpriced_as_zero(self):
        s = snap([R("r1", "i1", usage=[U("mystery-9", i=100, cr=900)], agent="ag2"),
                  R("r2", "i1", usage=[U("model-nocw", i=10)], agent="ag1"),
                  R("r3", "i1", usage=[U("model-nocw", i=10, cw=5)], agent="ag1"),
                  R("r4", "i1", usage=[U("gpt-x", cw=100)], agent="ag2")], [I("i1", "RC-1")])
        m = model(s)
        _, cur, _ = sc.render_markdown(m, cfg())
        lines = sc.render_checkpoint(m, cur).strip().splitlines()
        self.assertIn("usd_total=UNKNOWN", lines[0])
        self.assertIn("unpriced_tokens=1015", lines[0])
        by_model = {l.split(" model=")[1].split(" ")[0]: l for l in lines[1:] if not l.startswith("rc50 agent_config")}
        self.assertIn("pricing=unpriced usd=UNPRICED", by_model["mystery-9"])
        self.assertNotIn("usd=0", by_model["mystery-9"])
        self.assertIn("pricing=partial usd=UNKNOWN usd_matched=0.0000", by_model["model-nocw"])
        self.assertIn("pricing=priced usd=0.0000", by_model["gpt-x"])  # real zero rate stays a priced zero
        self.assertIn("cache_read_usd=UNPRICED cache_write_usd=UNPRICED cache_matched_usd=UNPRICED", by_model["mystery-9"])
        cohort = [l for l in lines[1:] if not l.startswith("rc50 agent_config")]
        self.assertEqual(cohort[-1], by_model["mystery-9"])          # fully unpriced groups sort last

    def test_usd_cov_labels(self):
        self.assertEqual(sc.usd_cov(5.0, {"token_coverage": 1.0}), "$5.00")
        self.assertEqual(sc.usd_cov(5.0, {"token_coverage": 0.5}), "≥ $5.00")
        self.assertEqual(sc.usd_cov(0.0, {"token_coverage": 0.0}), "UNPRICED")
        self.assertEqual(sc.usd_cov(0.0, {"token_coverage": None}), "$0.00")
        self.assertEqual(sc.usd_cov(None, {"token_coverage": 1.0}), "n/a")

    def test_partial_coverage_headline_is_lower_bound(self):
        s = DedupAndAttribution().base()
        s["runs"].append(R("r9", "i1", done="2026-12-19T09:00:00Z", usage=[U("nope", i=10)]))
        md, cur, prv = sc.render_markdown(model(s), cfg())
        self.assertIn("| Matched USD (terminal runs) | ≥ $0.01 |", md)
        self.assertIn("| **USD / delivery** | ≥ $0.01 |", md)
        self.assertIn("≥ $0.01/delivery", sc.render_digest(cur, prv))

    def test_overlapping_attribution_is_reported(self):
        s = DedupAndAttribution().base()
        s["issues"][1]["prs"].append(P("o/r#9", merged="2026-12-19T12:00:00Z"))
        s["github_prs"]["o/r#9"] = {"state": "closed", "merged_at": "2026-12-19T12:00:00Z", "author": "b[bot]",
                                    "base_ref": "main", "default_branch": "main"}
        m = model(s)
        w = window(m)
        self.assertEqual(w["overlap"], [("o/r#1", "o/r#9", 1, 0.001)])
        self.assertEqual(w["shared_runs"], {"o/r#1": 1, "o/r#9": 1})
        self.assertAlmostEqual(w["attributed_sum_usd"], 0.004)
        self.assertAlmostEqual(w["attributed_unique_usd"], 0.003)
        md, _, _ = sc.render_markdown(m, cfg())
        self.assertIn("Per-delivery costs sum to $0.00 but cover only $0.00 of unique runs, so do not add them. "
                      "Shared pairs: o/r#1 ∩ o/r#9 1 runs ($0.00).", md)

    def test_cache_hit_includes_cache_write_everywhere(self):
        s = snap([R("r1", "i1", usage=[U("model-a", i=1_000_000, cr=8_000_000, cw=1_000_000)])], [I("i1", "RC-1")])
        m = model(s)
        md, cur, _ = sc.render_markdown(m, cfg())
        c = cur["cache"][0]
        self.assertAlmostEqual(c["hit"], 0.8)
        self.assertAlmostEqual(c["cache_usd"][0], 0.8)
        self.assertAlmostEqual(c["cache_usd"][1], 2.0)
        cp = sc.render_checkpoint(m, cur)
        self.assertIn("cache_hit=0.8000 cache_read_usd=0.8000 cache_write_usd=2.0000 cache_matched_usd=2.8000", cp)
        self.assertIn("cache_hit_priced=0.8000 cache_read_usd=0.8000 cache_write_usd=2.0000 cache_matched_usd=2.8000", cp)
        self.assertIn("| `model-a` | Agent One | 10.00M | 80.0% | $0.80 | $2.00 | $2.80 | ok |", md)
        self.assertIn("| Cache hit, priced rows | 80.0% |", md)
        self.assertIn("| Matched cache USD (read + write) | $2.80 |", md)
        self.assertIn("🧊 cache 80.0% = $0.80 read + $2.00 write = $2.80", sc.render_digest(cur, _))
        self.assertIsNone(sc.cache_hit({}))


class R3Regressions(unittest.TestCase):
    """Pilot r2 findings: delivery denominators, cache USD pairing, Product/Meta/Unknown, RC-50 task joins."""

    def fixture(self):
        s = R2Regressions().two_prs()
        # o/r#3: GitHub-confirmed merge into a feature branch, with its own runs, touches and rework.
        s["issues"].append(I("i4", "RC-14", prs=[P("o/r#3", merged="2026-12-19T12:40:00Z")],
                             touches=["2026-12-19T12:00:00Z"],
                             changes=[{"at": "2026-12-19T12:05:00Z", "from": "agent_review", "to": "in_progress", "actor_type": "agent"},
                                      {"at": "2026-12-19T12:50:00Z", "from": "in_review", "to": "done", "actor_type": "agent"}]))
        s["runs"].append(R("r6", "i4", done="2026-12-19T12:20:00Z", usage=[U("model-a", i=50_000)]))
        s["github_prs"]["o/r#3"] = {"state": "closed", "merged_at": "2026-12-19T12:40:00Z", "author": "b[bot]",
                                    "base_ref": "feature/z", "default_branch": "main"}
        s["projects"] = [{"id": "p", "title": "alpha", "archived": False}]
        return s

    def test_deliveries_drive_every_per_pr_metric(self):
        m = model(self.fixture())
        w = window(m)
        self.assertEqual([p["key"] for p in w["merged"]], ["o/r#1"])
        self.assertEqual(sorted(p["key"] for p in w["excluded"]), ["o/r#3", "x/y#2"])
        self.assertAlmostEqual(w["usd_per_pr"], w["usd"])                   # one delivery
        self.assertEqual(w["runs_per_pr"], w["runs"])
        self.assertEqual([k for k, _, _ in w["pr_cost"]], ["o/r#1"])           # distributions
        self.assertEqual(w["first_pass_rate"], 1.0)                            # o/r#3 rework excluded
        self.assertEqual(w["human_touches_per_pr"], 0.0)                       # o/r#3 touch excluded
        self.assertAlmostEqual(w["wei"]["parts"]["throughput"], 100 * (1 / 7) / 5)
        md, cur, prv = sc.render_markdown(m, cfg())
        self.assertIn("| o/r#3 | GitHub | `feature/z` (**non-default**) | Product |", md)
        self.assertIn("| USD per delivery (attributed) | 1 |", md)
        d = sc.render_digest(cur, prv)
        self.assertIn("1 deliveries (excluded: 1 non-default, 1 unverified)", d)
        for text in (md, d):
            self.assertNotIn("from above", text)
            self.assertNotIn("upper bound", text)
            self.assertNotIn("merged PR", text)

    def test_cache_pairing_and_empty_denominators(self):
        s = snap([R("r1", "i1", usage=[U("model-a", i=100, cr=900, cw=0)]),
                  R("r2", "i1", usage=[U("mystery-9", i=100, cr=0)])], [I("i1", "RC-1")])
        w = window(model(s))
        self.assertAlmostEqual(w["cache_hit_priced"], 0.9)
        self.assertAlmostEqual(w["cache_hit_all"], 900 / 1100)
        self.assertAlmostEqual(w["cache_read_usd"], 900e-7)
        self.assertEqual(w["cache_write_usd"], 0.0)
        e = window(model(snap([R("r1", "i1", usage=[U("model-a", o=10)])], [I("i1", "RC-1")])))
        self.assertIsNone(e["cache_hit_priced"])
        md, cur, prv = sc.render_markdown(model(snap([R("r1", "i1", usage=[U("model-a", o=10)])], [I("i1", "RC-1")])), cfg())
        self.assertIn("| Cache hit, priced rows | n/a |", md)
        self.assertIn("cache_hit_priced=n/a", sc.render_checkpoint(model(snap([R("r1", "i1", usage=[U("model-a", o=10)])], [I("i1", "RC-1")])), cur))

    def test_product_meta_unknown_by_seconds_and_deliveries(self):
        def run(rid, iss, start, end):
            r = R(rid, iss, done=end, usage=[U("model-a", i=1)])
            r["started_at"] = start
            return r
        issues = [I("ip", "RC-1", prs=[P("o/r#1")]), I("im", "RC-2"), I("iu", "RC-3"), I("ix", "RC-4")]
        issues[0]["project_id"], issues[1]["project_id"], issues[2]["project_id"], issues[3]["project_id"] = "pc", "pw", None, "gone"
        runs = [run("a", "ip", "2026-12-19T00:00:00Z", "2026-12-19T01:00:00Z"),      # Product 3600 s
                run("b", "im", "2026-12-19T00:30:00Z", "2026-12-19T01:00:00Z"),      # Meta 1800 s, concurrent with a
                run("c", None, "2026-12-19T00:00:00Z", "2026-12-19T00:15:00Z"),      # chat -> Unknown 900 s
                run("d", "iu", "2026-12-19T00:00:00Z", "2026-12-19T00:05:00Z"),      # no project -> Unknown 300 s
                run("e", "ix", "2026-12-19T00:00:00Z", "2026-12-19T00:05:00Z"),      # project not in snapshot -> Unknown
                R("f", "ip", done="2026-12-19T02:00:00Z", usage=[U("model-a", i=1)])]
        runs[-1]["started_at"] = None                                                   # untimed
        s = snap(runs, issues, gh={"o/r#1": {"state": "closed", "merged_at": "2026-12-19T03:00:00Z", "author": "b[bot]",
                                             "base_ref": "main", "default_branch": "main"}})
        s["projects"] = [{"id": "pc", "title": "Alpha Office", "archived": False},
                         {"id": "pw", "title": "Beta Workspace", "archived": False}]
        m = model(s)
        w = window(m)
        self.assertEqual(w["category_seconds"], {"Product": 3600.0, "Meta": 1800.0, "Unknown": 1500.0})
        self.assertAlmostEqual(w["category_share"]["Product"], 3600 / 6900)
        self.assertEqual(w["untimed_runs"], 1)
        self.assertEqual(w["category_deliveries"], {"Product": 1, "Meta": 0, "Unknown": 0})
        md, _, _ = sc.render_markdown(m, cfg())
        self.assertIn("| Product | 1.0 | 52.2% | 1 | 100.0% |", md)
        self.assertIn("G4 product ≥ 80% of agent seconds: **BELOW**", md)
        m2 = sc.Model(s, pricing(), asof=ASOF, product_pattern="beta|alpha")
        self.assertEqual(window(m2)["category_seconds"]["Meta"], 0.0)

    def test_rc50_task_join(self):
        rows = [U("model-a", i=10, o=2, cr=30, cw=4), U("mystery-9", i=5)]
        r1 = R("r1", "i1", usage=rows)
        r1["attempt"] = 2
        r1["started_at"] = "2026-12-19T09:59:00Z"
        r2 = R("r2", None, usage=[])
        s = snap([r1, r2], [I("i1", "RC-1")])
        m = model(s)
        _, cur, _ = sc.render_markdown(m, cfg())
        lines = sc.render_tasks(m, cur).strip().split("\n")
        self.assertEqual(lines[0].split("\t"), list(sc.TASK_COLUMNS))
        recs = [dict(zip(sc.TASK_COLUMNS, l.split("\t"))) for l in lines[1:]]
        self.assertEqual(len(recs), 3)
        a, b = [x for x in recs if x["run_id"] == "r1"]
        self.assertEqual((a["attempt"], a["issue"], a["seconds"], a["provider"], a["model"]), ("2", "RC-1", "60", "p", "model-a"))
        self.assertEqual((a["effort"], a["preset_revision"]), ("ABSENT", "ABSENT"))
        self.assertEqual([a[k] for k in ("input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens")], ["10", "2", "30", "4"])
        self.assertEqual((a["pricing"], b["pricing"], b["usd"]), ("priced", "missing-model", "UNPRICED"))
        u = [x for x in recs if x["run_id"] == "r2"][0]
        self.assertEqual((u["issue"], u["category"], u["provider"], u["input_tokens"], u["pricing"], u["usd"]),
                         ("ABSENT", "Unknown", "ABSENT", "ABSENT", "unmetered", "ABSENT"))
        total = sum(int(x[k]) for x in recs if x["pricing"] != "unmetered"
                    for k in ("input_tokens", "output_tokens", "cache_read_tokens", "cache_write_tokens"))
        self.assertEqual(total, cur["coverage"]["priced_tokens"] + cur["coverage"]["unpriced_tokens"])
        self.assertIn("rc50 agent_config agent=Agent_One model=model-a thinking_level=ABSENT", sc.render_checkpoint(m, cur))


if __name__ == "__main__":
    unittest.main()
