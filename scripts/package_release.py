# -*- coding: utf-8 -*-
"""交叉编译多平台预编译插件包并生成 GitHub Release 产物（纯标准库，无需 cgo）。"""
from __future__ import annotations

import argparse
import hashlib
import json
import os
import shutil
import stat
import subprocess
import sys
import tarfile
import tempfile
import zipfile
from datetime import datetime, timezone
from pathlib import Path

REPO_ROOT = Path(__file__).resolve().parent.parent
PKG_VERSION = "github.com/wegret/agy-accel/internal/version"

DEFAULT_TARGETS = [
    ("linux", "amd64"),
    ("linux", "arm64"),
    ("darwin", "amd64"),
    ("darwin", "arm64"),
    ("windows", "amd64"),
    ("windows", "arm64"),
]

BUNDLE_FILES = [
    "hooks.json",
    "mcp_config.json",
    "assets/logo.svg",
    "rules/AGENTS.md",
    "agents/scout.md",
]


def detect_git_commit() -> str:
    try:
        out = subprocess.check_output(
            ["git", "-C", str(REPO_ROOT), "rev-parse", "--short", "HEAD"],
            stderr=subprocess.DEVNULL,
            text=True,
        ).strip()
        return out or "none"
    except Exception:
        return "none"


def normalize_version(raw: str) -> str:
    v = raw.strip()
    if not v:
        meta = json.loads((REPO_ROOT / "plugin.json").read_text(encoding="utf-8"))
        v = str(meta.get("version") or "0.1.0").strip()
    return v[1:] if v.startswith("v") and len(v) > 1 else v


def parse_targets(raw_targets: list[str]) -> list[tuple[str, str]]:
    if not raw_targets:
        return list(DEFAULT_TARGETS)
    parsed: list[tuple[str, str]] = []
    for item in raw_targets:
        for tok in item.split(","):
            s = tok.strip()
            if not s:
                continue
            if "/" not in s:
                raise ValueError(f"无效目标平台格式 {s!r}，期望如 linux/amd64")
            goos, goarch = s.split("/", 1)
            parsed.append((goos.strip().lower(), goarch.strip().lower()))
    return parsed


def build_target_archive(
    go_bin: str,
    goos: str,
    goarch: str,
    version: str,
    commit: str,
    build_date: str,
    out_dir: Path,
) -> Path:
    bin_name = "agy-accel.exe" if goos == "windows" else "agy-accel"
    ext = "zip" if goos == "windows" else "tar.gz"
    archive_path = out_dir / f"agy-accel_{goos}_{goarch}.{ext}"

    with tempfile.TemporaryDirectory() as td:
        stage = Path(td) / "stage"
        (stage / "bin").mkdir(parents=True, exist_ok=True)

        ldflags = (
            f"-s -w "
            f"-X {PKG_VERSION}.Version={version} "
            f"-X {PKG_VERSION}.Commit={commit} "
            f"-X {PKG_VERSION}.BuildDate={build_date}"
        )
        env = os.environ.copy()
        env["CGO_ENABLED"] = "0"
        env["GOOS"] = goos
        env["GOARCH"] = goarch

        built_bin = stage / "bin" / bin_name
        subprocess.run(
            [go_bin, "build", "-trimpath", "-ldflags", ldflags, "-o", str(built_bin), "./cmd/agy-accel"],
            cwd=REPO_ROOT,
            env=env,
            check=True,
        )

        plugin_meta = json.loads((REPO_ROOT / "plugin.json").read_text(encoding="utf-8"))
        plugin_meta["version"] = version
        (stage / "plugin.json").write_bytes(
            (json.dumps(plugin_meta, indent=2, ensure_ascii=False) + "\n").encode("utf-8")
        )

        for rel in BUNDLE_FILES:
            src = REPO_ROOT / rel
            dst = stage / rel
            dst.parent.mkdir(parents=True, exist_ok=True)
            shutil.copy2(src, dst)

        if goos == "windows":
            with zipfile.ZipFile(archive_path, "w", compression=zipfile.ZIP_DEFLATED) as zf:
                for file_path in sorted(stage.rglob("*")):
                    if file_path.is_file():
                        zf.write(file_path, file_path.relative_to(stage).as_posix())
        else:
            with tarfile.open(archive_path, "w:gz") as tf:
                for file_path in sorted(stage.rglob("*")):
                    if not file_path.is_file():
                        continue
                    rel_posix = file_path.relative_to(stage).as_posix()
                    info = tf.gettarinfo(str(file_path), arcname=rel_posix)
                    info.uid = 0
                    info.gid = 0
                    info.uname = "root"
                    info.gname = "root"
                    info.mode = 0o755 if rel_posix == f"bin/{bin_name}" else 0o644
                    with file_path.open("rb") as f:
                        tf.addfile(info, f)

    return archive_path


def emit_release_installers(out_dir: Path) -> None:
    """导出 Release 顶层安装脚本：Windows 版剥离 UTF-8 BOM 与非 ASCII 注释行，确保 PowerShell 5.1/7 的 `irm | iex` 零编码故障。"""
    ps1_src = (REPO_ROOT / "scripts" / "install.ps1").read_text(encoding="utf-8-sig")
    ascii_lines: list[str] = []
    for line in ps1_src.splitlines():
        stripped = line.lstrip()
        if stripped.startswith("#") and not line.isascii():
            continue
        if not line.isascii():
            raise ValueError(f"install.ps1 非注释行包含非 ASCII 字符，会导致 PS 5.1 `irm | iex` 乱码: {line!r}")
        ascii_lines.append(line)
    (out_dir / "install.ps1").write_bytes(("\r\n".join(ascii_lines) + "\r\n").encode("ascii"))

    sh_bytes = (REPO_ROOT / "scripts" / "install.sh").read_bytes().replace(b"\r\n", b"\n")
    sh_dst = out_dir / "install.sh"
    sh_dst.write_bytes(sh_bytes)
    try:
        sh_dst.chmod(sh_dst.stat().st_mode | stat.S_IXUSR | stat.S_IXGRP | stat.S_IXOTH)
    except OSError:
        pass


def sha256_hex(path: Path) -> str:
    h = hashlib.sha256()
    with path.open("rb") as f:
        for chunk in iter(lambda: f.read(65536), b""):
            h.update(chunk)
    return h.hexdigest()


def main(argv: list[str] | None = None) -> int:
    parser = argparse.ArgumentParser(description="构建 agy-accel 多平台预编译包与安装脚本资产")
    parser.add_argument("--version", default="", help="发布版本号（如 v0.1.0 或 0.1.0，默认读取 plugin.json）")
    parser.add_argument("--out-dir", type=Path, default=REPO_ROOT / "dist", help="产物输出目录（默认 dist/）")
    parser.add_argument("--target", action="append", default=[], help="仅构建指定 goos/goarch（默认构建全部 6 个目标）")
    parser.add_argument("--go-bin", default=os.environ.get("GO", "go"), help="Go 可执行文件路径")
    args = parser.parse_args(argv)

    version = normalize_version(args.version)
    commit = detect_git_commit()
    build_date = datetime.now(timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")
    targets = parse_targets(args.target)

    out_dir = args.out_dir.resolve()
    if out_dir == REPO_ROOT or out_dir in REPO_ROOT.parents:
        raise ValueError(f"--out-dir 不能指向仓库根目录或其上级目录: {out_dir}")
    out_dir.mkdir(parents=True, exist_ok=True)

    archives: list[Path] = []
    for goos, goarch in targets:
        print(f"[package] Building {goos}/{goarch} (version={version}, commit={commit})...", flush=True)
        archives.append(build_target_archive(args.go_bin, goos, goarch, version, commit, build_date, out_dir))

    emit_release_installers(out_dir)

    checksum_lines = [f"{sha256_hex(p)}  {p.name}" for p in sorted(archives, key=lambda x: x.name)]
    (out_dir / "checksums.txt").write_bytes(("\n".join(checksum_lines) + "\n").encode("utf-8"))
    print(f"[package] Done -> {out_dir} ({len(archives)} archives + checksums.txt + install.ps1 + install.sh)")
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
