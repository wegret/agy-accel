# -*- coding: utf-8 -*-
"""旁路影子工作树累加回归判分器，仅以 1..k 全量累加测试作为正确性标准。"""
from __future__ import annotations

import shutil
import subprocess
from pathlib import Path

from common import apply_patch_smart, is_test_file, make_test_env, run_cmd


def sync_non_test_changes(src_wt: Path, dst_wt: Path, test_globs: list[str]) -> None:
    """将 Agent 工作树中的非测试源码改动同步到干净影子判分树，忽略 .git 与 .agents 插件目录。"""
    status_out = subprocess.check_output(
        ["git", "-C", str(src_wt), "status", "--porcelain", "-uall"],
        text=True,
        encoding="utf-8",
        errors="ignore",
    )
    for raw_line in status_out.splitlines():
        if len(raw_line) < 4:
            continue
        st = raw_line[:2]
        rel = raw_line[3:].strip()
        if " -> " in rel:
            rel = rel.split(" -> ", 1)[1].strip()
        rel = rel.strip('"')
        rel_posix = rel.replace("\\", "/")
        if (
            rel_posix.startswith(".git")
            or rel_posix == ".agents"
            or rel_posix.startswith(".agents/")
            or is_test_file(rel_posix, test_globs)
        ):
            continue

        src_path = src_wt / Path(rel_posix)
        dst_path = dst_wt / Path(rel_posix)
        if "D" in st or not src_path.exists():
            if dst_path.exists():
                dst_path.unlink()
        elif src_path.is_file():
            dst_path.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(src_path, dst_path)


def grade_cumulative_turn(
    episode: dict,
    task_dir: Path,
    agent_wt: Path,
    grade_wt: Path,
    turn_idx_1based: int,
    env: dict[str, str] | None = None,
    timeout_sec: int = 60,
) -> dict:
    """在第 k 轮结束后，同步非测试改动并按序打入第 1..k 轮全部测试补丁执行零回归校验。"""
    base_sha = episode["base_sha"]
    test_globs = episode["test_globs"]
    turns = episode["turns"]
    cur_turn = turns[turn_idx_1based - 1]

    subprocess.run(["git", "-C", str(grade_wt), "reset", "--hard", "--quiet", base_sha], check=True)
    subprocess.run(["git", "-C", str(grade_wt), "clean", "-fd", "--quiet"], check=True)
    sync_non_test_changes(agent_wt, grade_wt, test_globs)

    code_diff = subprocess.check_output(
        ["git", "-C", str(grade_wt), "diff"],
        text=True,
        encoding="utf-8",
        errors="ignore",
    )

    for j in range(turn_idx_1based):
        patch_bytes = (task_dir / turns[j]["test_patch"]).read_bytes()
        ok, err = apply_patch_smart(grade_wt, patch_bytes, reverse=False)
        if not ok:
            return {
                "cum_passed": False,
                "diff_bytes": len(code_diff.encode("utf-8")),
                "cum_detail": f"apply test patch T{j+1} failed: {err[:200]}",
                "_diff_text": code_diff,
            }

    rc, out, err_out, timed_out, _ = run_cmd(
        cur_turn["cum_test_cmd"],
        cwd=grade_wt,
        env=make_test_env(env),
        timeout=timeout_sec,
    )
    if timed_out:
        detail = f"Test timeout ({timeout_sec}s)"
        passed = False
    elif rc == 0:
        detail = "PASS"
        passed = True
    else:
        detail = (out + "\n" + err_out)[-500:].strip()
        passed = False

    return {
        "cum_passed": passed,
        "diff_bytes": len(code_diff.encode("utf-8")),
        "cum_detail": detail,
        "_diff_text": code_diff,
    }
