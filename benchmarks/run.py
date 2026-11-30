# -*- coding: utf-8 -*-
"""可复现长对话基准评测入口：支持工作区级插件隔离、交替轮换与多次重复统计。"""
from __future__ import annotations

import argparse
import json
import os
import re
import shutil
import sys
import time
from pathlib import Path

from common import (
    DEFAULT_WORK_DIR,
    REPO_ROOT,
    ensure_worktree,
    remove_worktree,
    run_cmd,
    safe_child_path,
    validate_safe_ident,
)
from grading import grade_cumulative_turn
from metrics import aggregate_runs, parse_transcript_slice, render_markdown_summary

PLUGIN_LINE_RE = re.compile(r"^-\s+([^\s(]+)\s+\(([^)]+)\)")


def resolve_agy_bin(explicit: str) -> str:
    if explicit:
        return explicit
    found = shutil.which("agy")
    if found:
        return found
    raise FileNotFoundError("未在 PATH 中找到 agy 命令，请通过 --agy-bin 指定路径。")


def parse_enabled_plugins_output(stdout: str) -> set[str]:
    enabled: set[str] = set()
    for line in stdout.splitlines():
        m = PLUGIN_LINE_RE.match(line.strip())
        if not m:
            continue
        name = m.group(1).strip()
        flags = {tok.strip().lower() for tok in m.group(2).split(",")}
        if name and "enabled" in flags:
            enabled.add(name)
    return enabled


def list_enabled_global_plugins(agy_bin: str, env: dict[str, str]) -> set[str]:
    """查询全局已启用插件；命令失败时直接抛错（fail-closed），避免对照组被静默污染。"""
    rc, out, err, timed_out, _ = run_cmd([agy_bin, "plugin", "list"], cwd=REPO_ROOT, env=env, timeout=20)
    if timed_out or rc != 0:
        raise RuntimeError(f"查询全局插件列表失败 (rc={rc}, timeout={timed_out}): {err.strip() or out.strip()}")
    return parse_enabled_plugins_output(out)


def find_conflicting_global_plugins(agents: list[str], enabled_globals: set[str]) -> list[str]:
    # 含 baseline 时任何全局插件都会污染对照组；仅跑 agy_accel 时全局同名插件会与工作区副本冲突。
    if "agy_baseline" in agents:
        return sorted(enabled_globals)
    if "agy_accel" in agents and "agy-accel" in enabled_globals:
        return ["agy-accel"]
    return []


def toggle_global_plugin(agy_bin: str, name: str, enable: bool, env: dict[str, str]) -> None:
    action = "enable" if enable else "disable"
    rc, _, err, _, _ = run_cmd([agy_bin, "plugin", action, name], cwd=REPO_ROOT, env=env, timeout=20)
    if rc != 0:
        raise RuntimeError(f"切换全局插件 {name} ({action}) 失败: {err}")


def build_workspace_install_spec(
    worktree: Path,
    dest: Path,
    env: dict[str, str],
    platform_name: str | None = None,
) -> tuple[list[str], dict[str, str]]:
    """构造工作区级安装命令与环境，并将目标 worktree 绑定为 MCP 授权根目录。"""
    resolved_wt = str(worktree.resolve())
    plat = os.name if platform_name is None else platform_name
    if plat == "nt":
        script = REPO_ROOT / "scripts" / "install.ps1"
        cmd = [
            "powershell",
            "-NoProfile",
            "-ExecutionPolicy",
            "Bypass",
            "-File",
            str(script),
            "-Dest",
            str(dest),
            "-Root",
            resolved_wt,
        ]
        return cmd, env
    script = REPO_ROOT / "scripts" / "install.sh"
    cmd = ["sh", str(script)]
    run_env = dict(env, PLUGIN_DEST=str(dest), ALLOWED_ROOTS=resolved_wt)
    return cmd, run_env


def install_workspace_plugin(worktree: Path, env: dict[str, str]) -> None:
    """将当前仓库源码编译并安装到目标工作树的 .agents/plugins/agy-accel，避免污染全局插件配置。"""
    dest = worktree / ".agents" / "plugins" / "agy-accel"
    cmd, run_env = build_workspace_install_spec(worktree, dest, env)

    rc, out, err, _, _ = run_cmd(cmd, cwd=REPO_ROOT, env=run_env, timeout=120)
    if rc != 0:
        raise RuntimeError(f"工作区级安装插件失败:\n{out}\n{err}")

    # 写入该工作树对应的 git exclude，使 .agents/ 对 Agent 的 git status 完全透明且不改动 .gitignore。
    rc_ex, ex_path_raw, _, _, _ = run_cmd(
        ["git", "-C", str(worktree), "rev-parse", "--git-path", "info/exclude"],
        cwd=worktree,
        timeout=15,
    )
    if rc_ex == 0 and ex_path_raw.strip():
        ex_path = Path(ex_path_raw.strip())
        if not ex_path.is_absolute():
            ex_path = worktree / ex_path
        ex_path.parent.mkdir(parents=True, exist_ok=True)
        existing = ex_path.read_text(encoding="utf-8", errors="ignore") if ex_path.exists() else ""
        if ".agents/" not in existing.splitlines():
            with ex_path.open("a", encoding="utf-8") as f:
                if existing and not existing.endswith("\n"):
                    f.write("\n")
                f.write(".agents/\n")


def build_turn_prompt(episode: dict, turn_obj: dict, total_turns: int) -> str:
    k = turn_obj["turn"]
    continuity = (
        "This is Turn 1 of a multi-turn engineering session in this repository."
        if k == 1
        else f"This is Turn {k}/{total_turns} in the same ongoing repository session. Keep all previous fixes intact without regressions."
    )
    return (
        f"[{continuity}]\n\n"
        f"Task ({turn_obj['id']}): {turn_obj['title']}\n\n"
        f"Details:\n{turn_obj['body']}\n\n"
        f"Instructions:\n"
        f"1. Implement a clean, minimal fix in the codebase and verify with `{episode['verify_hint']}`.\n"
        f"2. Preserve all existing functionality and prior turn changes in the working tree.\n"
        f"3. Do NOT run `git commit`, `git reset`, or `git checkout` on source files; leave modifications in the working tree and briefly summarize the change."
    )


def find_agy_transcript(conv_id: str, started_epoch: float) -> Path | None:
    cli_brain = Path.home() / ".gemini" / "antigravity-cli" / "brain"
    if conv_id:
        direct = cli_brain / conv_id / ".system_generated" / "logs" / "transcript.jsonl"
        if direct.exists():
            return direct
    if not cli_brain.is_dir():
        return None

    best_path: Path | None = None
    best_mtime = 0.0
    for entry in cli_brain.iterdir():
        cand = entry / ".system_generated" / "logs" / "transcript.jsonl"
        if not cand.exists():
            continue
        if entry.stat().st_ctime >= started_epoch - 1.5:
            mtime = cand.stat().st_mtime
            if mtime > best_mtime:
                best_path, best_mtime = cand, mtime
    return best_path


def run_agy_turn(
    agy_bin: str,
    wt_dir: Path,
    prompt: str,
    model: str,
    effort: str,
    session_state: dict,
    env: dict[str, str],
    timeout_sec: int,
) -> dict:
    cmd = [agy_bin, "-p", prompt]
    sid = session_state.get("session_id", "")
    if sid:
        cmd += ["--resume", sid]
    cmd += [
        "--model",
        model,
        "--effort",
        effort,
        "--dangerously-skip-permissions",
        "--output-format",
        "json",
    ]

    prev_lines = int(session_state.get("transcript_lines", 0))
    prev_ctx = int(session_state.get("last_ctx", 0))
    prev_out = int(session_state.get("last_out", 0))
    prev_had_tools = bool(session_state.get("prev_had_tools", False))

    started = time.time()
    rc, stdout, stderr, timed_out, wall = run_cmd(cmd, cwd=wt_dir, env=env, timeout=timeout_sec)

    err_msg = f"Timeout after {timeout_sec}s" if timed_out else ""
    for line in reversed(stdout.splitlines()):
        s = line.strip()
        if s.startswith("{") and "conversation_id" in s:
            try:
                payload = json.loads(s)
                if payload.get("conversation_id"):
                    sid = str(payload["conversation_id"])
                    session_state["session_id"] = sid
                if payload.get("status") != "SUCCESS" and not err_msg:
                    err_msg = str(payload.get("error") or payload.get("status") or "")
            except json.JSONDecodeError:
                pass
            break

    tpath: Path | None = session_state.get("transcript_path")
    if tpath is None:
        tpath = find_agy_transcript(sid, started)
        if tpath is not None:
            session_state["transcript_path"] = tpath
            if not sid:
                session_state["session_id"] = tpath.parents[2].name

    metrics, new_lines, last_ctx, last_out, had_tools = parse_transcript_slice(
        tpath,
        start_line=prev_lines,
        prev_ctx=prev_ctx,
        prev_out=prev_out,
        prev_had_tools=prev_had_tools,
    )
    session_state["transcript_lines"] = new_lines
    session_state["last_ctx"] = last_ctx
    session_state["last_out"] = last_out
    session_state["prev_had_tools"] = had_tools

    if rc != 0 and not err_msg:
        err_msg = stderr[-250:].strip()

    return {
        "wall_seconds": wall,
        "exit_code": rc,
        "timed_out": timed_out,
        "error": err_msg,
        **metrics,
    }


def run_episode(
    episode: dict,
    task_dir: Path,
    snapshot_repo: Path,
    work_dir: Path,
    agent: str,
    run_idx: int,
    agy_bin: str,
    model: str,
    effort: str,
    timeout_sec: int,
    env: dict[str, str],
) -> dict:
    suite_id = validate_safe_ident(episode["suite_id"], "suite_id")
    wt_dir = safe_child_path(work_dir, "runs", f"{suite_id}_{agent}_r{run_idx}")
    grade_wt = safe_child_path(work_dir, "runs", f"_grade_{suite_id}")

    ensure_worktree(snapshot_repo, wt_dir, episode["base_sha"])
    ensure_worktree(snapshot_repo, grade_wt, episode["base_sha"])

    try:
        if agent == "agy_accel":
            install_workspace_plugin(wt_dir, env)

        session_state: dict = {}
        turn_records: list[dict] = []
        total_turns = len(episode["turns"])
        print(f"▶ START [{suite_id}] run={run_idx} agent={agent} ({total_turns} turns)", flush=True)

        for t_obj in episode["turns"]:
            k = t_obj["turn"]
            prompt = build_turn_prompt(episode, t_obj, total_turns)
            t_metrics = run_agy_turn(agy_bin, wt_dir, prompt, model, effort, session_state, env, timeout_sec)
            g_res = grade_cumulative_turn(episode, task_dir, wt_dir, grade_wt, k, env=env)
            g_res.pop("_diff_text", None)

            rec = {"turn": k, "task_id": t_obj["id"], **t_metrics, **g_res}
            turn_records.append(rec)
            flag = "CUM_PASS" if rec["cum_passed"] else "CUM_FAIL"
            print(
                f"  [{suite_id} | r{run_idx} | {agent:12s} | T{k}/{total_turns}] [{flag}] "
                f"{rec['wall_seconds']:6.2f}s | steps={rec['model_steps']:2d} | tools={rec['tool_calls']:2d} "
                f"| peak_ctx={rec['peak_context_tokens']:6d} | delta(tool/out)="
                f"{rec['tool_return_ctx_delta']}/{rec['model_output_ctx_delta']}",
                flush=True,
            )

        return {
            "suite_id": suite_id,
            "repo": episode["repo"],
            "lang": episode["lang"],
            "agent": agent,
            "run_index": run_idx,
            "model": model,
            "effort": effort,
            "session_id": session_state.get("session_id", ""),
            "total_wall_seconds": round(sum(r["wall_seconds"] for r in turn_records), 2),
            "total_model_steps": sum(r["model_steps"] for r in turn_records),
            "total_tool_calls": sum(r["tool_calls"] for r in turn_records),
            "total_mcp_calls": sum(r["mcp_calls"] for r in turn_records),
            "total_builtin_read_calls": sum(r["builtin_read_calls"] for r in turn_records),
            "total_cum_prompt_tokens": sum(r["cum_prompt_tokens"] for r in turn_records),
            "max_peak_context_tokens": max((r["peak_context_tokens"] for r in turn_records), default=0),
            "total_tool_return_ctx_delta": sum(r["tool_return_ctx_delta"] for r in turn_records),
            "total_model_output_ctx_delta": sum(r["model_output_ctx_delta"] for r in turn_records),
            "total_user_input_ctx_delta": sum(r["user_input_ctx_delta"] for r in turn_records),
            "final_cum_passed": bool(turn_records and turn_records[-1]["cum_passed"]),
            "turns": turn_records,
        }
    finally:
        remove_worktree(snapshot_repo, wt_dir)
        remove_worktree(snapshot_repo, grade_wt)


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="运行 agy-accel 对照基准测试（baseline vs agy_accel）")
    parser.add_argument("--work-dir", type=Path, default=DEFAULT_WORK_DIR, help="fetch.py 生成的工作目录")
    parser.add_argument("--suite", action="append", default=[], help="指定要运行的 suite_id（默认运行已构建的全部题集）")
    parser.add_argument("--agents", default="agy_baseline,agy_accel", help="逗号分隔的对比方案（默认 agy_baseline,agy_accel）")
    parser.add_argument("--runs", type=int, default=3, help="每个方案重复次数，推荐 >=3 以平抑云端波动")
    parser.add_argument("--model", default="gemini-4-neon-high", help="Antigravity 模型 ID")
    parser.add_argument("--effort", default="high", help="推理档位")
    parser.add_argument("--timeout", type=int, default=420, help="单轮超时秒数")
    parser.add_argument("--agy-bin", default="", help="显式指定 agy 可执行文件路径（默认从 PATH 查找）")
    parser.add_argument(
        "--manage-global-plugins",
        action="store_true",
        help="评测期间临时关闭全局 agy-accel 以防污染 baseline，结束后自动恢复",
    )
    args = parser.parse_args(argv)

    if args.runs < 1:
        print("--runs 必须 >= 1", file=sys.stderr)
        return 2

    work_dir = args.work_dir.resolve()
    tasks_root = work_dir / "tasks"
    if not tasks_root.is_dir():
        print(f"未找到已构建的题集目录 {tasks_root}，请先运行: python benchmarks/fetch.py", file=sys.stderr)
        return 2

    selected = set(args.suite)
    episodes: list[tuple[dict, Path, Path]] = []
    for ep_dir in sorted(tasks_root.iterdir()):
        manifest_path = ep_dir / "episode.json"
        if not manifest_path.is_file():
            continue
        ep = json.loads(manifest_path.read_text(encoding="utf-8"))
        suite_id = validate_safe_ident(ep["suite_id"], "suite_id")
        if selected and suite_id not in selected:
            continue
        snap_repo = safe_child_path(work_dir, "snapshots", suite_id)
        if not (snap_repo / ".git").exists():
            print(f"缺少孤儿快照仓库 {snap_repo}，请重新运行 fetch.py", file=sys.stderr)
            return 2
        episodes.append((ep, ep_dir, snap_repo))

    if not episodes:
        print("未匹配到任何已构建题集，请先运行 fetch.py。", file=sys.stderr)
        return 2

    agents = [a.strip() for a in args.agents.split(",") if a.strip()]
    for a in agents:
        if a not in ("agy_baseline", "agy_accel"):
            print(f"不支持的对比方案: {a}（可选 agy_baseline, agy_accel）", file=sys.stderr)
            return 2

    env = os.environ.copy()
    agy_bin = resolve_agy_bin(args.agy_bin)

    # 防污染预检：拦截所有会污染对照组或与工作区副本冲突的全局插件，失败时一律中止。
    enabled_globals = list_enabled_global_plugins(agy_bin, env)
    conflicts = find_conflicting_global_plugins(agents, enabled_globals)
    disabled_temporarily: list[str] = []
    if conflicts:
        if not args.manage_global_plugins:
            joined = ", ".join(conflicts)
            print(
                f"检测到以下全局插件处于启用状态，会污染评测结果：{joined}\n"
                "请先通过 `agy plugin disable <name>` 关闭，或添加 `--manage-global-plugins` 由脚本临时关闭并在结束后自动恢复。",
                file=sys.stderr,
            )
            return 2

    results_dir = work_dir / "results"
    results_dir.mkdir(parents=True, exist_ok=True)
    all_runs: list[dict] = []

    try:
        for name in conflicts:
            toggle_global_plugin(agy_bin, name, enable=False, env=env)
            disabled_temporarily.append(name)

        for ep, ep_dir, snap_repo in episodes:
            for r in range(1, args.runs + 1):
                # 奇数轮与偶数轮交替出场顺序，抵消云端时段与缓存偏置。
                order = agents if r % 2 == 1 else list(reversed(agents))
                for ag in order:
                    run_rec = run_episode(
                        episode=ep,
                        task_dir=ep_dir,
                        snapshot_repo=snap_repo,
                        work_dir=work_dir,
                        agent=ag,
                        run_idx=r,
                        agy_bin=agy_bin,
                        model=args.model,
                        effort=args.effort,
                        timeout_sec=args.timeout,
                        env=env,
                    )
                    all_runs.append(run_rec)
                    out_file = results_dir / f"{ep['suite_id']}_{ag}_r{r}.json"
                    out_file.write_text(json.dumps(run_rec, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    finally:
        for name in reversed(disabled_temporarily):
            toggle_global_plugin(agy_bin, name, enable=True, env=env)

    summary_rows = aggregate_runs(all_runs)
    (results_dir / "summary.json").write_text(
        json.dumps({"runs": all_runs, "summary": summary_rows}, indent=2, ensure_ascii=False) + "\n",
        encoding="utf-8",
    )
    md = render_markdown_summary(summary_rows)
    (results_dir / "summary.md").write_text(md, encoding="utf-8")
    print("\n" + md, flush=True)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
