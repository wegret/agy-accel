# -*- coding: utf-8 -*-
"""解析 Antigravity 会话日志并汇总多次重复运行的中位数与波动区间。"""
from __future__ import annotations

import json
import statistics
from pathlib import Path
from typing import Iterable


def parse_transcript_lines(
    lines: Iterable[str],
    prev_ctx: int = 0,
    prev_out: int = 0,
    prev_had_tools: bool = False,
) -> tuple[dict, int, int, bool]:
    """解析新增的 transcript 行，区分轮间用户输入与轮内工具返回，拆分上下文增量归因。"""
    m = {
        "model_steps": 0,
        "tool_calls": 0,
        "mcp_calls": 0,
        "builtin_read_calls": 0,
        "entry_context_tokens": 0,
        "peak_context_tokens": 0,
        "cum_prompt_tokens": 0,
        "cached_tokens": 0,
        "output_tokens": 0,
        "model_output_ctx_delta": 0,
        "tool_return_ctx_delta": 0,
        "user_input_ctx_delta": 0,
        "checkpoint_count": 0,
    }

    last_ctx = prev_ctx
    last_out = prev_out
    had_tools = prev_had_tools
    saw_user_input = False

    for raw in lines:
        s = raw.strip()
        if not s:
            continue
        try:
            obj = json.loads(s)
        except json.JSONDecodeError:
            continue

        step_type = obj.get("type")
        if step_type == "CHECKPOINT":
            m["checkpoint_count"] += 1
            # 压缩后上下文基线重建，避免跨检查点做无意义的差值归因。
            last_ctx = 0
            last_out = 0
            had_tools = False
            saw_user_input = False
            continue
        if step_type == "USER_INPUT":
            saw_user_input = True
            continue
        if step_type != "PLANNER_RESPONSE":
            continue

        m["model_steps"] += 1
        tcs = obj.get("tool_calls") or []
        m["tool_calls"] += len(tcs)
        for tc in tcs:
            name = str((tc or {}).get("name") or "")
            if name.startswith("mcp_"):
                m["mcp_calls"] += 1
            elif name in ("read_file", "view_file"):
                m["builtin_read_calls"] += 1

        inp = int(obj.get("input_tokens") or 0)
        cache = int(obj.get("cache_read_tokens") or 0)
        out = int(obj.get("output_tokens") or 0)
        ctx = inp + cache

        if m["entry_context_tokens"] == 0 and ctx > 0:
            m["entry_context_tokens"] = ctx
        if ctx > m["peak_context_tokens"]:
            m["peak_context_tokens"] = ctx
        m["cum_prompt_tokens"] += ctx
        m["cached_tokens"] += cache
        m["output_tokens"] += out

        # 仅在同轮内且上一步确实触发了工具调用时，才把非模型输出增量计入 tool_return_ctx_delta。
        if last_ctx > 0 and ctx > last_ctx:
            step_delta = ctx - last_ctx
            model_contrib = min(step_delta, max(0, last_out))
            remainder = step_delta - model_contrib
            m["model_output_ctx_delta"] += model_contrib
            if saw_user_input or not had_tools:
                m["user_input_ctx_delta"] += remainder
            else:
                m["tool_return_ctx_delta"] += remainder

        if ctx > 0:
            last_ctx = ctx
            last_out = out
        had_tools = len(tcs) > 0
        saw_user_input = False

    return m, last_ctx, last_out, had_tools


def parse_transcript_slice(
    transcript_path: Path | None,
    start_line: int,
    prev_ctx: int = 0,
    prev_out: int = 0,
    prev_had_tools: bool = False,
) -> tuple[dict, int, int, int, bool]:
    if transcript_path is None or not transcript_path.exists():
        empty, last_ctx, last_out, had_tools = parse_transcript_lines(
            [],
            prev_ctx=prev_ctx,
            prev_out=prev_out,
            prev_had_tools=prev_had_tools,
        )
        return empty, start_line, last_ctx, last_out, had_tools

    all_lines = transcript_path.read_text(encoding="utf-8", errors="ignore").splitlines()
    metrics, last_ctx, last_out, had_tools = parse_transcript_lines(
        all_lines[start_line:],
        prev_ctx=prev_ctx,
        prev_out=prev_out,
        prev_had_tools=prev_had_tools,
    )
    return metrics, len(all_lines), last_ctx, last_out, had_tools


def summarize_series(values: list[float]) -> dict[str, float]:
    if not values:
        return {"median": 0.0, "min": 0.0, "max": 0.0}
    return {
        "median": round(float(statistics.median(values)), 2),
        "min": round(float(min(values)), 2),
        "max": round(float(max(values)), 2),
    }


def aggregate_runs(runs: list[dict]) -> list[dict]:
    """按 (suite_id, agent) 聚合多次重复运行，输出中位数与最小/最大波动范围。"""
    grouped: dict[tuple[str, str], list[dict]] = {}
    for run in runs:
        key = (run["suite_id"], run["agent"])
        grouped.setdefault(key, []).append(run)

    rows: list[dict] = []
    for (suite_id, agent), items in sorted(grouped.items()):
        total_runs = len(items)
        passed_runs = sum(1 for r in items if r.get("final_cum_passed"))
        rows.append(
            {
                "suite_id": suite_id,
                "agent": agent,
                "runs": total_runs,
                "passed_runs": passed_runs,
                "pass_rate": round(passed_runs / total_runs, 4) if total_runs else 0.0,
                "wall_seconds": summarize_series([float(r["total_wall_seconds"]) for r in items]),
                "model_steps": summarize_series([float(r["total_model_steps"]) for r in items]),
                "tool_calls": summarize_series([float(r["total_tool_calls"]) for r in items]),
                "cum_prompt_tokens": summarize_series([float(r["total_cum_prompt_tokens"]) for r in items]),
                "max_peak_context_tokens": summarize_series([float(r["max_peak_context_tokens"]) for r in items]),
                "tool_return_ctx_delta": summarize_series([float(r.get("total_tool_return_ctx_delta", 0)) for r in items]),
                "model_output_ctx_delta": summarize_series([float(r.get("total_model_output_ctx_delta", 0)) for r in items]),
                "user_input_ctx_delta": summarize_series([float(r.get("total_user_input_ctx_delta", 0)) for r in items]),
            }
        )
    return rows


def render_markdown_summary(rows: list[dict]) -> str:
    lines = [
        "# Benchmark 汇总结果",
        "",
    ]
    if any(r["runs"] < 3 for r in rows):
        lines.append("> 提示：存在重复次数少于 3 次的分组；单次运行受云端波动影响可达 30%，建议至少 `--runs 3` 再下结论。")
        lines.append("")

    lines.extend(
        [
            "| 题集 | 方案 | 重复次数 | 终态累加通过 | 总耗时中位数 [min..max] (s) | 步数中位数 | 累计输入 Token 中位数 | 峰值上下文中位数 | 上下文增量拆分 (工具 / 模型) |",
            "| :--- | :--- | :---: | :---: | :---: | :---: | :---: | :---: | :---: |",
        ]
    )
    for r in rows:
        w = r["wall_seconds"]
        s = r["model_steps"]
        tok = r["cum_prompt_tokens"]
        peak = r["max_peak_context_tokens"]
        t_delta = int(r["tool_return_ctx_delta"]["median"])
        m_delta = int(r["model_output_ctx_delta"]["median"])
        lines.append(
            f"| `{r['suite_id']}` | `{r['agent']}` | {r['runs']} | {r['passed_runs']}/{r['runs']} | "
            f"{w['median']:.1f} [{w['min']:.1f}..{w['max']:.1f}] | {s['median']:.1f} | "
            f"{int(tok['median']):,} | {int(peak['median']):,} | {t_delta:,} / {m_delta:,} |"
        )
    lines.append("")
    return "\n".join(lines)
