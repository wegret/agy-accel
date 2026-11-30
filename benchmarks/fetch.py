# -*- coding: utf-8 -*-
"""根据声明式题集配置拉取外部仓库并构造防泄漏单提交快照与自检补丁集。"""
from __future__ import annotations

import argparse
import json
import os
import shutil
import subprocess
import sys
from pathlib import Path

from common import (
    DEFAULT_SUITES_FILE,
    DEFAULT_WORK_DIR,
    apply_patch_smart,
    ensure_worktree,
    expand_test_cmd,
    is_code_file,
    is_test_file,
    load_suites,
    make_test_env,
    remove_worktree,
    rmtree_force,
    run_cmd,
    safe_child_path,
    validate_safe_ident,
)


def ensure_source_repo(repo_url: str, dest: Path, local_override: Path | None = None) -> Path:
    """获取外部源仓库；支持通过 --local-repo 复用本地镜像避免重复联网克隆。"""
    if local_override is not None:
        if not (local_override / ".git").exists():
            raise FileNotFoundError(f"指定的本地仓库不含 .git: {local_override}")
        return local_override

    if (dest / ".git").exists():
        return dest

    dest.parent.mkdir(parents=True, exist_ok=True)
    # 使用 blobless 浅克隆大幅缩减磁盘与下载流量，按需拉取历史提交对象。
    rc, _, err, _, _ = run_cmd(
        ["git", "clone", "--filter=blob:none", "--no-checkout", repo_url, str(dest)],
        cwd=dest.parent,
        timeout=300,
    )
    if rc != 0:
        raise RuntimeError(f"克隆仓库失败 ({repo_url}): {err}")
    return dest


def restore_test_files(wt: Path, base_rev: str, test_files: list[str]) -> None:
    rc, out, err, _, _ = run_cmd(["git", "-C", str(wt), "ls-tree", "-r", "--name-only", base_rev], cwd=wt, timeout=30)
    if rc != 0:
        raise RuntimeError(f"读取基线文件列表失败: {err}")
    tracked = set(out.splitlines())
    to_checkout = [f for f in test_files if f in tracked]
    to_remove = [f for f in test_files if f not in tracked]
    if to_checkout:
        rc2, _, err2, _, _ = run_cmd(["git", "-C", str(wt), "checkout", base_rev, "--"] + to_checkout, cwd=wt, timeout=30)
        if rc2 != 0:
            raise RuntimeError(f"恢复基线测试文件失败: {err2}")
    for rel in to_remove:
        p = wt / rel
        if p.exists():
            p.unlink()


def build_suite(
    suite: dict,
    work_dir: Path,
    local_repo: Path | None = None,
    force: bool = False,
    skip_verify: bool = False,
) -> Path:
    suite_id = validate_safe_ident(suite["suite_id"], "suite_id")
    repo_name = validate_safe_ident(suite["repo"], "repo")
    src_repo = ensure_source_repo(suite["repo_url"], safe_child_path(work_dir, "repos", repo_name), local_override=local_repo)

    snapshot_repo = safe_child_path(work_dir, "snapshots", suite_id)
    task_dir = safe_child_path(work_dir, "tasks", suite_id)
    manifest_path = task_dir / "episode.json"
    if not force and manifest_path.exists() and (snapshot_repo / ".git").exists():
        print(f"[SKIP] {suite_id} 已构建完成 -> {manifest_path}", flush=True)
        return manifest_path

    tmp_wt = safe_child_path(work_dir, "tmp", f"build_{suite_id}")
    ensure_worktree(src_repo, tmp_wt, suite["anchor"])

    try:
        raw_turns = []
        for turn in suite["turns"]:
            sha = turn["sha"]
            files_out = subprocess.check_output(
                ["git", "-C", str(src_repo), "show", "--name-only", "--format=", sha],
                text=True,
                encoding="utf-8",
                errors="ignore",
            ).splitlines()
            tfiles = [f for f in files_out if is_test_file(f, suite["test_globs"])]
            cfiles = [f for f in files_out if is_code_file(f, suite["code_globs"], suite["test_globs"])]
            if not cfiles or not tfiles:
                raise RuntimeError(f"{suite_id} / {turn['id']} 缺少代码文件或测试文件 (code={cfiles}, test={tfiles})")

            cp = subprocess.check_output(
                ["git", "-C", str(src_repo), "diff", "--full-index", "--binary", f"{sha}^", sha, "--"] + cfiles
            )
            tp = subprocess.check_output(
                ["git", "-C", str(src_repo), "diff", "--full-index", "--binary", f"{sha}^", sha, "--"] + tfiles
            )
            raw_turns.append((turn, cfiles, tfiles, cp, tp))

        # 逆序回退全部轮次的代码与测试改动，构造无冲突的干净演进起点。
        for turn, _, _, cp, tp in reversed(raw_turns):
            ok, err = apply_patch_smart(tmp_wt, cp, reverse=True)
            if not ok:
                raise RuntimeError(f"反向回退代码补丁失败 ({turn['id']}): {err}")
            ok, err = apply_patch_smart(tmp_wt, tp, reverse=True)
            if not ok:
                raise RuntimeError(f"反向回退测试补丁失败 ({turn['id']}): {err}")

        commit_cmd = ["git", "-C", str(tmp_wt), "-c", "user.name=bench", "-c", "user.email=bench@local", "commit"]
        subprocess.run(["git", "-C", str(tmp_wt), "add", "-A"], check=True)
        subprocess.run(commit_cmd + ["-m", "base", "--quiet"], check=True)
        tmp_base = subprocess.check_output(["git", "-C", str(tmp_wt), "rev-parse", "HEAD"], text=True).strip()

        # 按演进顺序累进导出独立补丁：切断对上游对象哈希的依赖，同时兼容相邻行演进的同文件改动。
        rmtree_force(task_dir)
        task_dir.mkdir(parents=True, exist_ok=True)

        clean_cps: list[bytes] = []
        subprocess.run(["git", "-C", str(tmp_wt), "reset", "--hard", "--quiet", tmp_base], check=True)
        subprocess.run(["git", "-C", str(tmp_wt), "clean", "-fd", "--quiet"], check=True)
        for turn, cfiles, _, cp, _ in raw_turns:
            ok, err = apply_patch_smart(tmp_wt, cp, reverse=False)
            if not ok:
                raise RuntimeError(f"重放代码补丁失败 ({turn['id']}): {err}")
            subprocess.run(["git", "-C", str(tmp_wt), "add", "-A"], check=True)
            clean_cp = subprocess.check_output(["git", "-C", str(tmp_wt), "diff", "HEAD", "--binary", "--"] + cfiles)
            clean_cps.append(clean_cp)
            subprocess.run(commit_cmd + ["-m", f"code-{turn['turn']}", "--quiet"], check=True)

        clean_tps: list[bytes] = []
        subprocess.run(["git", "-C", str(tmp_wt), "reset", "--hard", "--quiet", tmp_base], check=True)
        subprocess.run(["git", "-C", str(tmp_wt), "clean", "-fd", "--quiet"], check=True)
        for turn, _, tfiles, _, tp in raw_turns:
            ok, err = apply_patch_smart(tmp_wt, tp, reverse=False)
            if not ok:
                raise RuntimeError(f"重放测试补丁失败 ({turn['id']}): {err}")
            subprocess.run(["git", "-C", str(tmp_wt), "add", "-A"], check=True)
            clean_tp = subprocess.check_output(["git", "-C", str(tmp_wt), "diff", "HEAD", "--binary", "--"] + tfiles)
            clean_tps.append(clean_tp)
            subprocess.run(commit_cmd + ["-m", f"test-{turn['turn']}", "--quiet"], check=True)

        clean_turns = []
        for idx, (turn, cfiles, tfiles, _, _) in enumerate(raw_turns):
            turn_no = turn["turn"]
            cp_name = f"turn_{turn_no}.gold.patch"
            tp_name = f"turn_{turn_no}.test.patch"
            (task_dir / cp_name).write_bytes(clean_cps[idx])
            (task_dir / tp_name).write_bytes(clean_tps[idx])
            clean_turns.append((turn, cfiles, tfiles, clean_cps[idx], clean_tps[idx], cp_name, tp_name))

        # 构造单提交孤儿快照，彻底清除上游历史提交以杜绝 Agent 通过 git log 窥探答案。
        subprocess.run(["git", "-C", str(tmp_wt), "reset", "--hard", "--quiet", tmp_base], check=True)
        subprocess.run(["git", "-C", str(tmp_wt), "clean", "-fd", "--quiet"], check=True)
        rmtree_force(snapshot_repo)
        shutil.copytree(tmp_wt, snapshot_repo, ignore=shutil.ignore_patterns(".git"))
        subprocess.run(["git", "init", "-q", str(snapshot_repo)], check=True)
        subprocess.run(["git", "-C", str(snapshot_repo), "config", "core.autocrlf", "false"], check=True)
        subprocess.run(["git", "-C", str(snapshot_repo), "config", "user.name", "bench"], check=True)
        subprocess.run(["git", "-C", str(snapshot_repo), "config", "user.email", "bench@local"], check=True)
        subprocess.run(["git", "-C", str(snapshot_repo), "add", "-A"], check=True)
        subprocess.run(["git", "-C", str(snapshot_repo), "commit", "-m", "Initial workspace snapshot", "--quiet"], check=True)
        base_sha = subprocess.check_output(["git", "-C", str(snapshot_repo), "rev-parse", "HEAD"], text=True).strip()
    finally:
        remove_worktree(src_repo, tmp_wt)

    if not skip_verify:
        verify_snapshot(suite, snapshot_repo, base_sha, clean_turns, work_dir)

    manifest = {
        "suite_id": suite_id,
        "repo": repo_name,
        "repo_url": suite["repo_url"],
        "lang": suite["lang"],
        "base_sha": base_sha,
        "verify_hint": suite["verify_hint"],
        "code_globs": suite["code_globs"],
        "test_globs": suite["test_globs"],
        "turns": [
            {
                "turn": turn["turn"],
                "id": turn["id"],
                "title": turn["title"],
                "body": turn["body"],
                "code_files": cfiles,
                "test_files": tfiles,
                "gold_patch": cp_name,
                "test_patch": tp_name,
                "cum_test_cmd": expand_test_cmd(
                    suite["test_cmd"],
                    list(dict.fromkeys(f for _, _, tf_k, _, _, _, _ in clean_turns[: turn["turn"]] for f in tf_k)),
                ),
            }
            for turn, cfiles, tfiles, _, _, cp_name, tp_name in clean_turns
        ],
    }
    manifest_path.write_text(json.dumps(manifest, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
    print(f"[OK] 构建完成 {suite_id} (base={base_sha[:10]}) -> {manifest_path}", flush=True)
    return manifest_path


def verify_snapshot(suite: dict, snapshot_repo: Path, base_sha: str, clean_turns: list, work_dir: Path) -> None:
    """按演进顺序预检每一轮：仅打入前 k-1 轮修复时累加测试 1..k 必须失败，补齐第 k 轮修复后必须全绿。"""
    v_wt = safe_child_path(work_dir, "tmp", f"verify_{validate_safe_ident(suite['suite_id'], 'suite_id')}")
    ensure_worktree(snapshot_repo, v_wt, base_sha)
    env = make_test_env()
    try:
        subprocess.run(["git", "-C", str(v_wt), "reset", "--hard", "--quiet", base_sha], check=True)
        subprocess.run(["git", "-C", str(v_wt), "clean", "-fd", "--quiet"], check=True)
        for i, (turn, _, _, clean_cp, _, _, _) in enumerate(clean_turns):
            cum_tfiles: list[str] = []
            for j in range(i + 1):
                _, _, tf_j, _, tp_j, _, _ = clean_turns[j]
                for f in tf_j:
                    if f not in cum_tfiles:
                        cum_tfiles.append(f)
                ok_t, err_t = apply_patch_smart(v_wt, tp_j, reverse=False)
                if not ok_t:
                    raise RuntimeError(f"预检累加打入第 {j+1} 轮测试补丁失败: {err_t}")

            cmd = expand_test_cmd(suite["test_cmd"], cum_tfiles)
            rc_pre, _, _, _, _ = run_cmd(cmd, cwd=v_wt, env=env, timeout=120)
            print(f"  [Pre-Fix ] Turn 1..{i+1} ({turn['id']}): rc={rc_pre} (expect !=0)", flush=True)
            if rc_pre == 0:
                raise RuntimeError(f"预检异常：{turn['id']} 在未修复前测试意外通过")

            ok, err = apply_patch_smart(v_wt, clean_cp, reverse=False)
            if not ok:
                raise RuntimeError(f"预检打入官方代码补丁失败 ({turn['id']}): {err}")

            rc_post, out, err_out, _, _ = run_cmd(cmd, cwd=v_wt, env=env, timeout=120)
            print(f"  [Cum-Pass] Turn 1..{i+1} ({turn['id']}): rc={rc_post} (expect 0)", flush=True)
            if rc_post != 0:
                raise RuntimeError(f"预检累加测试失败 ({turn['id']}):\n{(out + err_out)[-600:]}")
            restore_test_files(v_wt, base_sha, cum_tfiles)
    finally:
        remove_worktree(snapshot_repo, v_wt)


def parse_local_repos(items: list[str]) -> dict[str, Path]:
    mapping: dict[str, Path] = {}
    for item in items:
        if "=" not in item:
            raise ValueError(f"--local-repo 参数格式应为 <repo>=<path>，实际: {item}")
        name, raw_path = item.split("=", 1)
        mapping[name.strip()] = Path(raw_path.strip()).resolve()
    return mapping


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="按声明式配置拉取并构造防泄漏基准快照")
    parser.add_argument("--suites-file", type=Path, default=DEFAULT_SUITES_FILE, help="题集配置文件路径")
    parser.add_argument("--work-dir", type=Path, default=DEFAULT_WORK_DIR, help="本地工作目录（已纳入 .gitignore）")
    parser.add_argument("--suite", action="append", default=[], help="仅构建指定 suite_id（可重复）")
    parser.add_argument("--local-repo", action="append", default=[], help="复用本地已克隆仓库，格式: <repo>=<path>")
    parser.add_argument("--force", action="store_true", help="强制重建已有快照")
    parser.add_argument("--skip-verify", action="store_true", help="跳过预检测试（仅调试用）")
    args = parser.parse_args(argv)

    suites = load_suites(args.suites_file)
    selected = set(args.suite)
    targets = [s for s in suites if not selected or s["suite_id"] in selected]
    if not targets:
        print(f"未匹配到任何题集: {sorted(selected)}", file=sys.stderr)
        return 2

    local_repos = parse_local_repos(args.local_repo)
    for suite in targets:
        build_suite(
            suite,
            work_dir=args.work_dir.resolve(),
            local_repo=local_repos.get(suite["repo"]),
            force=args.force,
            skip_verify=args.skip_verify,
        )
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
