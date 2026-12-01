<!--
 * @Date: 2026-11-30 15:36:02
 * @LastEditors: wegret
 * @LastEditTime: 2026-12-01 22:46:38
 * @FilePath: \agy-accel\README.md
-->
针对antigravity（desktop）的速度优化插件——让antigravity和codex/claude code一样快，最高能节省将近一半时间。

## 安装

### Windows

```powershell
irm https://github.com/wegret/agy-accel/releases/latest/download/install.ps1 | iex
```

### macOS / Linux

```bash
curl -fsSL https://github.com/wegret/agy-accel/releases/latest/download/install.sh | sh
```


## 测试效果

agy 测试统一用 gemini-4-neon-high。

### 单个issue

使用 4 个真实 GitHub Issue （`gjson-405`、`commander-2636`、`cobra-2257`、`bottle-router`），判分用上游官方 `test.patch`。

| 方案 | 通过率 | 平均耗时 | 耗时变化 | 平均模型轮数 | 平均工具调用 | 平均累计输入 Token |
|---|:---:|---:|---:|---:|---:|---:|
| 纯 agy | 4/4 | 332.0s | 基准 | 17.25 | 22.0 | 676.6k |
| agy + 其他优化插件 | 4/4 | 277.0s | -16.6% | 16.25 | 19.75 | 702.8k |
| codex（gpt-6.2-sol） | 4/4 | 187.5s | -43.5% | — | 18.5 | 1466.2k |
| **agy-accel** | **4/4** | **170.6s** | **-48.6%** | **8.25 (-52.2%)** | **10.5 (-52.3%)** | **262.6k (-61.2%)** |

### 长程测试

题集：`spf13/cobra`（Go）、`tj/commander.js`（JS/TS）、`Python-Markdown`（Python），每个仓库连续 5 个真实 PR，同一会话、同一工作树，逐轮累加回归判分。

| 方案 | 多轮总耗时 | 耗时变化 | 总步数 | 工具调用 | 累计输入 Token | 峰值上下文均值 |
|---|---:|---:|---:|---:|---:|---:|
| 纯 agy | 1730.9s | 基准 | 89 | 104 | 5.35M | 96.4k |
| codex（gpt-6.2-sol） | 1399.9s | -19.1% | — | 109 | 9.89M | — |
| agy + 其他优化插件 | 1205.3s | -30.4% | 64 (-28.1%) | 81 | 3.89M (-27.2%) | 98.7k |
| **agy-accel** | **986.5s** | **-43.0%** | **46 (-48.3%)** | **43 (-58.7%)** | **2.03M (-62.1%)** | **68.7k (-28.7%)** |
