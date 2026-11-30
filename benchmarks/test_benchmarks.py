# -*- coding: utf-8 -*-
from __future__ import annotations

import json
import subprocess
import sys
import tempfile
import unittest
from pathlib import Path

BENCH_DIR = Path(__file__).resolve().parent
if str(BENCH_DIR) not in sys.path:
    sys.path.insert(0, str(BENCH_DIR))

import common  # noqa: E402
import fetch  # noqa: E402
import grading  # noqa: E402
import metrics  # noqa: E402
import run as bench_run  # noqa: E402


class TestSuitesAndGlobs(unittest.TestCase):
    def test_default_suites_valid(self) -> None:
        suites = common.load_suites(common.DEFAULT_SUITES_FILE)
        self.assertGreaterEqual(len(suites), 1)
        cobra = next(s for s in suites if s["suite_id"] == "cobra-evo")
        self.assertEqual(len(cobra["turns"]), 5)
        self.assertEqual(len(cobra["anchor"]), 40)
        for t in cobra["turns"]:
            self.assertEqual(len(t["sha"]), 40)

    def test_reject_unsafe_ident_and_plugin_conflicts(self) -> None:
        for bad in ("../escape", "a/b", "a\\b", "..", ""):
            with self.assertRaises(ValueError):
                common.validate_safe_ident(bad, "suite_id")

        parsed = bench_run.parse_enabled_plugins_output(
            "Installed plugins:\n- agy-accel (enabled, 0.1.0)\n- agy-fast (disabled, 0.3.3)\n- rea (enabled)\n"
        )
        self.assertEqual(parsed, {"agy-accel", "rea"})
        self.assertEqual(
            bench_run.find_conflicting_global_plugins(["agy_baseline", "agy_accel"], parsed),
            ["agy-accel", "rea"],
        )
        self.assertEqual(
            bench_run.find_conflicting_global_plugins(["agy_accel"], parsed),
            ["agy-accel"],
        )

    def test_code_and_test_globs(self) -> None:
        code_globs = ["*.go", "**/*.go"]
        test_globs = ["*_test.go", "**/*_test.go"]
        self.assertTrue(common.is_code_file("completions.go", code_globs, test_globs))
        self.assertTrue(common.is_code_file("pkg/sub/a.go", code_globs, test_globs))
        self.assertFalse(common.is_code_file("completions_test.go", code_globs, test_globs))
        self.assertTrue(common.is_test_file("completions_test.go", test_globs))
        self.assertTrue(common.is_test_file("pkg/sub/a_test.go", test_globs))

    def test_workspace_install_spec_pins_mcp_root(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            wt = Path(td) / "wt"
            wt.mkdir()
            dest = wt / ".agents" / "plugins" / "agy-accel"
            win_cmd, _ = bench_run.build_workspace_install_spec(wt, dest, {}, platform_name="nt")
            self.assertIn("-Root", win_cmd)
            self.assertEqual(win_cmd[win_cmd.index("-Root") + 1], str(wt.resolve()))

            posix_cmd, posix_env = bench_run.build_workspace_install_spec(wt, dest, {}, platform_name="posix")
            self.assertEqual(posix_cmd[0], "sh")
            self.assertEqual(posix_env["PLUGIN_DEST"], str(dest))
            self.assertEqual(posix_env["ALLOWED_ROOTS"], str(wt.resolve()))


class TestMetricsAttributionAndAggregation(unittest.TestCase):
    def test_split_tool_and_model_context_delta(self) -> None:
        lines = [
            json.dumps(
                {
                    "type": "PLANNER_RESPONSE",
                    "input_tokens": 10000,
                    "cache_read_tokens": 0,
                    "output_tokens": 500,
                    "tool_calls": [{"name": "mcp_agy-accel_accel_search"}],
                }
            ),
            json.dumps(
                {
                    "type": "PLANNER_RESPONSE",
                    "input_tokens": 2500,
                    "cache_read_tokens": 10000,
                    "output_tokens": 300,
                    "tool_calls": [{"name": "read_file"}],
                }
            ),
            json.dumps({"type": "CHECKPOINT"}),
            json.dumps(
                {
                    "type": "PLANNER_RESPONSE",
                    "input_tokens": 5000,
                    "cache_read_tokens": 0,
                    "output_tokens": 100,
                    "tool_calls": [],
                }
            ),
        ]
        m, last_ctx, last_out, had_tools = metrics.parse_transcript_lines(lines)
        self.assertEqual(m["model_steps"], 3)
        self.assertEqual(m["mcp_calls"], 1)
        self.assertEqual(m["builtin_read_calls"], 1)
        self.assertEqual(m["checkpoint_count"], 1)
        # 第二步总增长 2500 = 上一步模型输出 500 + 工具返回 2000；第三步在 CHECKPOINT 之后不计增量。
        self.assertEqual(m["model_output_ctx_delta"], 500)
        self.assertEqual(m["tool_return_ctx_delta"], 2000)
        self.assertEqual(m["user_input_ctx_delta"], 0)
        self.assertEqual(last_ctx, 5000)
        self.assertEqual(last_out, 100)
        self.assertFalse(had_tools)

        # 跨轮新 USER_INPUT 触发的上下文增长必须归入 user_input_ctx_delta，不能混入工具返回。
        turn2_lines = [
            json.dumps({"type": "USER_INPUT", "content": "next task"}),
            json.dumps(
                {
                    "type": "PLANNER_RESPONSE",
                    "input_tokens": 900,
                    "cache_read_tokens": 5000,
                    "output_tokens": 200,
                    "tool_calls": [],
                }
            ),
        ]
        m2, _, _, _ = metrics.parse_transcript_lines(
            turn2_lines,
            prev_ctx=last_ctx,
            prev_out=last_out,
            prev_had_tools=had_tools,
        )
        self.assertEqual(m2["model_output_ctx_delta"], 100)
        self.assertEqual(m2["user_input_ctx_delta"], 800)
        self.assertEqual(m2["tool_return_ctx_delta"], 0)

    def test_multi_run_median_and_range(self) -> None:
        runs = [
            {
                "suite_id": "cobra-evo",
                "agent": "agy_accel",
                "total_wall_seconds": 120.0,
                "total_model_steps": 12,
                "total_tool_calls": 18,
                "total_cum_prompt_tokens": 300000,
                "max_peak_context_tokens": 42000,
                "total_tool_return_ctx_delta": 18000,
                "total_model_output_ctx_delta": 4000,
                "final_cum_passed": True,
            },
            {
                "suite_id": "cobra-evo",
                "agent": "agy_accel",
                "total_wall_seconds": 100.0,
                "total_model_steps": 10,
                "total_tool_calls": 16,
                "total_cum_prompt_tokens": 250000,
                "max_peak_context_tokens": 40000,
                "total_tool_return_ctx_delta": 15000,
                "total_model_output_ctx_delta": 3500,
                "final_cum_passed": True,
            },
            {
                "suite_id": "cobra-evo",
                "agent": "agy_accel",
                "total_wall_seconds": 150.0,
                "total_model_steps": 15,
                "total_tool_calls": 20,
                "total_cum_prompt_tokens": 380000,
                "max_peak_context_tokens": 48000,
                "total_tool_return_ctx_delta": 22000,
                "total_model_output_ctx_delta": 5000,
                "final_cum_passed": False,
            },
        ]
        rows = metrics.aggregate_runs(runs)
        self.assertEqual(len(rows), 1)
        row = rows[0]
        self.assertEqual(row["runs"], 3)
        self.assertEqual(row["passed_runs"], 2)
        self.assertEqual(row["wall_seconds"], {"median": 120.0, "min": 100.0, "max": 150.0})
        md = metrics.render_markdown_summary(rows)
        self.assertIn("120.0 [100.0..150.0]", md)
        self.assertNotIn("重复次数少于 3 次", md)


class TestEndToEndFetchAndCumulativeGrading(unittest.TestCase):
    def test_anti_leak_snapshot_and_cumulative_grader(self) -> None:
        with tempfile.TemporaryDirectory() as td:
            root = Path(td)
            src = root / "upstream"
            src.mkdir()

            def git(repo: Path, *args: str) -> str:
                return subprocess.check_output(
                    ["git", "-C", str(repo), *args],
                    text=True,
                    encoding="utf-8",
                ).strip()

            subprocess.run(["git", "init", "-q", str(src)], check=True)
            git(src, "config", "core.autocrlf", "false")
            git(src, "config", "user.name", "tester")
            git(src, "config", "user.email", "tester@local")

            # 基础版本：两处待修复函数
            (src / "calc.py").write_text("def add(a, b):\n    return a - b\n\ndef mul(a, b):\n    return a + b\n", encoding="utf-8")
            (src / "test_calc.py").write_text(
                "import unittest, calc\nclass T(unittest.TestCase):\n    def test_base(self):\n        self.assertTrue(True)\n",
                encoding="utf-8",
            )
            git(src, "add", "-A")
            git(src, "commit", "-m", "initial", "--quiet")

            # Turn 1：修 add，并新增 test_add
            (src / "calc.py").write_text("def add(a, b):\n    return a + b\n\ndef mul(a, b):\n    return a + b\n", encoding="utf-8")
            (src / "test_calc.py").write_text(
                "import unittest, calc\nclass T(unittest.TestCase):\n    def test_add(self):\n        self.assertEqual(calc.add(2, 3), 5)\n",
                encoding="utf-8",
            )
            git(src, "add", "-A")
            git(src, "commit", "-m", "fix add", "--quiet")
            sha1 = git(src, "rev-parse", "HEAD")

            # Turn 2：修 mul，并累加 test_mul
            (src / "calc.py").write_text("def add(a, b):\n    return a + b\n\ndef mul(a, b):\n    return a * b\n", encoding="utf-8")
            (src / "test_calc.py").write_text(
                "import unittest, calc\nclass T(unittest.TestCase):\n    def test_add(self):\n        self.assertEqual(calc.add(2, 3), 5)\n    def test_mul(self):\n        self.assertEqual(calc.mul(2, 3), 6)\n",
                encoding="utf-8",
            )
            git(src, "add", "-A")
            git(src, "commit", "-m", "fix mul", "--quiet")
            sha2 = git(src, "rev-parse", "HEAD")

            suite = {
                "suite_id": "mini-py",
                "repo": "mini",
                "repo_url": str(src),
                "lang": "Python",
                "anchor": sha2,
                "verify_hint": f"{sys.executable} -m unittest",
                "code_globs": ["*.py"],
                "test_globs": ["test_*.py"],
                "test_cmd": [sys.executable, "-m", "unittest", "{test_files}"],
                "turns": [
                    {"turn": 1, "id": "t1", "sha": sha1, "title": "Fix add", "body": "Fix add"},
                    {"turn": 2, "id": "t2", "sha": sha2, "title": "Fix mul", "body": "Fix mul"},
                ],
            }

            work_dir = root / "work"
            manifest_path = fetch.build_suite(suite, work_dir=work_dir, local_repo=src)
            episode = json.loads(manifest_path.read_text(encoding="utf-8"))
            snap_repo = work_dir / "snapshots" / "mini-py"

            # 验证孤儿快照只有 1 条提交，且源仓库的 Git 作者配置未被篡改。
            commit_count = int(git(snap_repo, "rev-list", "--count", "HEAD"))
            self.assertEqual(commit_count, 1)
            self.assertEqual(git(src, "config", "user.name"), "tester")
            self.assertEqual(git(src, "config", "user.email"), "tester@local")

            # 验证旁路影子判分：忽略 .agents/，并在第 1 轮修错退化时准确报 CUM_FAIL。
            agent_wt = work_dir / "agent_wt"
            grade_wt = work_dir / "grade_wt"
            common.ensure_worktree(snap_repo, agent_wt, episode["base_sha"])
            common.ensure_worktree(snap_repo, grade_wt, episode["base_sha"])
            try:
                (agent_wt / ".agents").mkdir()
                (agent_wt / ".agents" / "marker.txt").write_text("plugin", encoding="utf-8")

                # 仅修对 mul 而破坏 add：第 2 轮累加判分必须失败
                (agent_wt / "calc.py").write_text("def add(a, b):\n    return 0\n\ndef mul(a, b):\n    return a * b\n", encoding="utf-8")
                res_regressed = grading.grade_cumulative_turn(episode, manifest_path.parent, agent_wt, grade_wt, 2)
                self.assertFalse(res_regressed["cum_passed"])
                self.assertFalse((grade_wt / ".agents").exists())

                # 两处都修对：第 2 轮累加判分全绿
                (agent_wt / "calc.py").write_text("def add(a, b):\n    return a + b\n\ndef mul(a, b):\n    return a * b\n", encoding="utf-8")
                res_ok = grading.grade_cumulative_turn(episode, manifest_path.parent, agent_wt, grade_wt, 2)
                self.assertTrue(res_ok["cum_passed"])
            finally:
                common.remove_worktree(snap_repo, agent_wt)
                common.remove_worktree(snap_repo, grade_wt)


if __name__ == "__main__":
    unittest.main()
