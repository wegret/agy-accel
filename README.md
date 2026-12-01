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

使用 4 个真实 GitHub Issue。

题目：`gjson-405`、`commander-2636`、`cobra-2257`、`bottle-router`，判分用上游官方的 `test.patch`。

| 方案 | 通过率 | 平均耗时 | 平均模型轮数 | 平均工具调用 | 平均累计输入 token |
|---|---|---|---|---|---|
| **agy-accel** | 4/4 | **170.6s** | **8.25** | **10.5** | **262.6k** |
| codex（gpt-6.2-sol） | 4/4 | 187.5s | — | 18.5 | 1466.2k |
| agy + 其他优化插件 | 4/4 | 277.0s | 16.25 | 19.75 | 702.8k |
| 纯 agy | 4/4 | 332.0s | 17.25 | 22.0 | 676.6k |

### 长程测试

题集：`spf13/cobra`（Go）、`tj/commander.js`（JS/TS）、`Python-Markdown`（Python），每个仓库连续 5 个真实 PR，同一会话、同一工作树，逐轮累加回归判分。

| 方案 | 15 轮总耗时 | 相对纯 agy | 平均步数 | 平均工具调用 | 累计输入 token | 回归通过率 |
|---|---|---|---|---|---|---|
| 纯 agy | 2512s | 1.00× | 63.3 | 71.0 | 18.27M | 13/15 |
| agy + 其他优化插件  | 2302s | 1.09× | 44.0 | 57.3 | 13.16M | 14/15 |
| **agy-accel** | **1811s** | **1.39×** | **31.0** | **38.3** | **7.22M** | 13/15 |
| codex（gpt-6.2-sol） | 1675s | 1.50× | 5.0* | 66.0 | 38.65M* | 14/15 |

