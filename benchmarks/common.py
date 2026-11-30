# -*- coding: utf-8 -*-
from __future__ import annotations

import fnmatch
import json
import os
import re
import shutil
import signal
import stat
import subprocess
import time
from pathlib import Path
from typing import Sequence

BENCH_DIR = Path(__file__).resolve().parent
REPO_ROOT = BENCH_DIR.parent
DEFAULT_SUITES_FILE = BENCH_DIR / "suites.json"
DEFAULT_WORK_DIR = BENCH_DIR / ".work"
SAFE_IDENT_RE = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._-]*$")


def validate_safe_ident(value: str, field_name: str) -> str:
    """限制 suite_id / repo 仅为单段安全标识，防止路径拼接后逃逸出 work_dir 触发误删。"""
    ident = str(value).strip()
    if not ident or ident in (".", "..") or not SAFE_IDENT_RE.match(ident):
        raise ValueError(f"{field_name} 包含非法路径字符或为空: {value!r}")
    return ident


def safe_child_path(base_dir: Path, *parts: str) -> Path:
    base_resolved = base_dir.resolve()
    target = base_resolved.joinpath(*parts).resolve()
    if not target.is_relative_to(base_resolved) or target == base_resolved:
        raise ValueError(f"目标路径越界 ({target} 不在 {base_resolved} 内)")
    return target


def load_suites(suites_file: Path = DEFAULT_SUITES_FILE) -> list[dict]:
    data = json.loads(suites_file.read_text(encoding="utf-8"))
    if not isinstance(data, dict) or not isinstance(data.get("suites"), list):
        raise ValueError(f"题集配置格式无效: {suites_file}")

    required_suite_keys = {
        "suite_id",
        "repo",
        "repo_url",
        "lang",
        "anchor",
        "verify_hint",
        "code_globs",
        "test_globs",
        "test_cmd",
        "turns",
    }
    required_turn_keys = {"turn", "id", "sha", "title", "body"}

    suites: list[dict] = []
    seen_ids: set[str] = set()
    for suite in data["suites"]:
        missing = required_suite_keys - set(suite.keys())
        if missing:
            raise ValueError(f"题集缺少必填字段 {sorted(missing)}: {suite.get('suite_id')}")
        sid = validate_safe_ident(suite["suite_id"], "suite_id")
        validate_safe_ident(suite["repo"], "repo")
        if sid in seen_ids:
            raise ValueError(f"suite_id 重复: {sid!r}")
        seen_ids.add(sid)
        if not suite["turns"]:
            raise ValueError(f"题集 {sid} 至少需要包含 1 轮任务")
        for idx, turn in enumerate(suite["turns"], start=1):
            t_missing = required_turn_keys - set(turn.keys())
            if t_missing:
                raise ValueError(f"题集 {sid} 第 {idx} 轮缺少字段 {sorted(t_missing)}")
            if int(turn["turn"]) != idx:
                raise ValueError(f"题集 {sid} 轮次编号必须从 1 连续递增，实际 {turn['turn']}")
        suites.append(suite)
    return suites


def match_any_glob(rel_posix: str, patterns: Sequence[str]) -> bool:
    """用 POSIX 相对路径匹配声明式文件模式，兼容单层通配与 **/* 前缀。"""
    norm = rel_posix.replace("\\", "/").lstrip("./")
    for pat in patterns:
        p = pat.replace("\\", "/")
        if fnmatch.fnmatch(norm, p):
            return True
        # fnmatch 中 "**/" 不会匹配零级目录，额外展开一次根目录回退。
        if p.startswith("**/") and fnmatch.fnmatch(norm, p[3:]):
            return True
    return False


def is_test_file(rel_posix: str, test_globs: Sequence[str]) -> bool:
    return match_any_glob(rel_posix, test_globs)


def is_code_file(rel_posix: str, code_globs: Sequence[str], test_globs: Sequence[str]) -> bool:
    return match_any_glob(rel_posix, code_globs) and not is_test_file(rel_posix, test_globs)


def rmtree_force(path: Path) -> None:
    """跨平台强制删除目录，解除 Windows 下 .git 对象文件的只读属性。"""
    if not path.exists():
        return

    def _on_error(func, p, _exc):
        try:
            os.chmod(p, stat.S_IWRITE)
            func(p)
        except OSError:
            pass

    shutil.rmtree(path, onerror=_on_error)


def kill_process_tree(proc: subprocess.Popen) -> None:
    if proc.poll() is not None:
        return
    if os.name == "nt":
        subprocess.run(
            ["taskkill", "/F", "/T", "/PID", str(proc.pid)],
            stdin=subprocess.DEVNULL,
            capture_output=True,
        )
        return
    try:
        os.killpg(proc.pid, signal.SIGKILL)
    except OSError:
        try:
            proc.kill()
        except OSError:
            pass


def make_test_env(base_env: dict[str, str] | None = None) -> dict[str, str]:
    """构造单测执行环境：禁用 Python 字节码缓存，避免同秒同长度补丁命中过期 .pyc 导致误判。"""
    env = dict(base_env) if base_env is not None else os.environ.copy()
    env["PYTHONDONTWRITEBYTECODE"] = "1"
    return env


def run_cmd(
    cmd: Sequence[str],
    cwd: Path | str,
    env: dict[str, str] | None = None,
    timeout: int = 60,
    input_bytes: bytes | None = None,
) -> tuple[int, str, str, bool, float]:
    """执行外部命令，超时时清理完整进程树，返回 (rc, stdout, stderr, timed_out, wall_sec)。"""
    popen_kwargs: dict = {
        "cwd": str(cwd),
        "env": env,
        "stdin": subprocess.PIPE if input_bytes is not None else subprocess.DEVNULL,
        "stdout": subprocess.PIPE,
        "stderr": subprocess.PIPE,
    }
    if os.name != "nt":
        popen_kwargs["start_new_session"] = True

    t0 = time.perf_counter()
    proc = subprocess.Popen(list(cmd), **popen_kwargs)
    timed_out = False
    try:
        raw_out, raw_err = proc.communicate(input=input_bytes, timeout=timeout)
        rc = proc.returncode
    except subprocess.TimeoutExpired:
        timed_out = True
        kill_process_tree(proc)
        try:
            raw_out, raw_err = proc.communicate(timeout=3)
        except subprocess.TimeoutExpired:
            raw_out, raw_err = b"", b""
        rc = -1

    wall = round(time.perf_counter() - t0, 2)
    return (
        rc,
        raw_out.decode("utf-8", errors="ignore"),
        raw_err.decode("utf-8", errors="ignore"),
        timed_out,
        wall,
    )


def apply_patch_smart(wt: Path, patch_bytes: bytes, reverse: bool = False) -> tuple[bool, str]:
    """优先使用 -C1 宽松上下文打补丁，失败时再尝试 -3 三方合并。"""
    if not patch_bytes.strip():
        return True, ""
    base = ["git", "-C", str(wt), "apply", "--ignore-whitespace"]
    if reverse:
        base.append("-R")
    rc, _, err, _, _ = run_cmd(base + ["-C1", "-"], cwd=wt, input_bytes=patch_bytes, timeout=30)
    if rc == 0:
        return True, ""
    rc2, _, err2, _, _ = run_cmd(base + ["-3", "-"], cwd=wt, input_bytes=patch_bytes, timeout=30)
    if rc2 == 0:
        return True, ""
    return False, (err2 or err).strip()


def expand_test_cmd(template: Sequence[str], test_files: Sequence[str]) -> list[str]:
    """展开测试命令模板中的 {test_files} 占位符，兼容按文件列表或正则过滤两种单测风格。"""
    expanded: list[str] = []
    for token in template:
        if token == "{test_files}":
            expanded.extend(test_files)
        else:
            expanded.append(token)
    return expanded


def ensure_worktree(repo_dir: Path, wt_dir: Path, rev: str) -> None:
    run_cmd(["git", "-C", str(repo_dir), "worktree", "remove", "--force", str(wt_dir)], cwd=repo_dir, timeout=30)
    rmtree_force(wt_dir)
    wt_dir.parent.mkdir(parents=True, exist_ok=True)
    rc, _, err, _, _ = run_cmd(
        ["git", "-C", str(repo_dir), "-c", "core.autocrlf=false", "worktree", "add", "--detach", "--quiet", str(wt_dir), rev],
        cwd=repo_dir,
        timeout=60,
    )
    if rc != 0:
        raise RuntimeError(f"创建 worktree 失败 ({wt_dir}): {err}")


def remove_worktree(repo_dir: Path, wt_dir: Path) -> None:
    run_cmd(["git", "-C", str(repo_dir), "worktree", "remove", "--force", str(wt_dir)], cwd=repo_dir, timeout=30)
    rmtree_force(wt_dir)
