package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/infra/fsutil"
	"github.com/wegret/agy-accel/internal/infra/spill"
	"github.com/wegret/agy-accel/internal/tools/exec"
	"github.com/wegret/agy-accel/internal/tools/inspect"
	"github.com/wegret/agy-accel/internal/tools/patch"
	"github.com/wegret/agy-accel/internal/tools/search"
)

func isKnownTool(name string) bool {
	switch name {
	case "search", "inspect", "patch", "exec":
		return true
	default:
		return false
	}
}

// resolveToolCwd 在会话已绑定受信任根目录时强制校验 cwd 边界；
// 若宿主不支持 MCP roots 且未配置白名单根目录，MCP 模式（requireCwd=true）要求显式传入 cwd（兼容不传 roots 的宿主，同时绝不回退进程目录）。
func resolveToolCwd(reqCwd string, allowedRoots []string, requireCwd bool) (string, error) {
	trimmed := strings.TrimSpace(reqCwd)
	if len(allowedRoots) == 0 {
		if requireCwd && trimmed == "" {
			return "", fmt.Errorf("当前 MCP 会话未绑定工作区根目录，请在参数中显式提供 cwd")
		}
		return trimmed, nil
	}
	if trimmed == "" {
		return allowedRoots[0], nil
	}
	absCwd, ok := fsutil.ResolveAbs(trimmed, allowedRoots[0])
	if !ok {
		return "", fmt.Errorf("无法解析 cwd %q", reqCwd)
	}
	if !fsutil.IsWithinWorkspace(absCwd, allowedRoots, "") {
		return "", fmt.Errorf("拒绝越界 cwd %q：超出当前会话允许的工作区根目录", reqCwd)
	}
	return absCwd, nil
}

// ExecuteTool 归一化输入参数、校验会话工作区边界并按域传递子配置执行目标工具，供 MCP 服务与 cli 子命令共用。
func ExecuteTool(
	ctx context.Context,
	cfg config.Config,
	spillStore *spill.Store,
	name string,
	rawArgs json.RawMessage,
	allowedRoots []string,
	requireCwd bool,
) (string, error) {
	normArgs, err := NormalizeToolArgs(rawArgs)
	if err != nil {
		return "", fmt.Errorf("参数归一化失败: %w", err)
	}

	switch name {
	case "search":
		var req search.Request
		if err := json.Unmarshal(normArgs, &req); err != nil {
			return "", fmt.Errorf("解析 search 参数失败: %w", err)
		}
		cwd, err := resolveToolCwd(req.Cwd, allowedRoots, requireCwd)
		if err != nil {
			return "", err
		}
		req.Cwd = cwd
		return search.Execute(ctx, cfg.Output, cfg.Exec, spillStore, req)

	case "inspect":
		var req inspect.Request
		if err := json.Unmarshal(normArgs, &req); err != nil {
			return "", fmt.Errorf("解析 inspect 参数失败: %w", err)
		}
		cwd, err := resolveToolCwd(req.Cwd, allowedRoots, requireCwd)
		if err != nil {
			return "", err
		}
		req.Cwd = cwd
		return inspect.Execute(ctx, cfg.Output, cfg.Exec, spillStore, req)

	case "patch":
		var req patch.Request
		if err := json.Unmarshal(normArgs, &req); err != nil {
			return "", fmt.Errorf("解析 patch 参数失败: %w", err)
		}
		cwd, err := resolveToolCwd(req.Cwd, allowedRoots, requireCwd)
		if err != nil {
			return "", err
		}
		req.Cwd = cwd
		return patch.Execute(ctx, cfg.Output, cfg.Exec, spillStore, req)

	case "exec":
		var req exec.Request
		if err := json.Unmarshal(normArgs, &req); err != nil {
			return "", fmt.Errorf("解析 exec 参数失败: %w", err)
		}
		cwd, err := resolveToolCwd(req.Cwd, allowedRoots, requireCwd)
		if err != nil {
			return "", err
		}
		req.Cwd = cwd
		return exec.Execute(ctx, cfg.Output, cfg.Exec, spillStore, req)

	default:
		return "", fmt.Errorf("未知工具: %s", name)
	}
}

// toolDefinitions 仅使用通用 JSON Schema 子集声明 4 个核心工具，保证跨模型与宿主客户端兼容。
func toolDefinitions() []toolDefinition {
	return []toolDefinition{
		{
			Name:        "search",
			Description: "Run 1-20 concurrent searches (text, regex, glob) and read-only git queries; focused matches automatically inline the enclosing function/method code with line numbers.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"cwd": map[string]any{
						"type":        "string",
						"description": "Optional when an active workspace is open (auto-filled); required when no workspace is open.",
					},
					"queries": map[string]any{
						"type":        "array",
						"description": "List of 1-20 search queries to execute concurrently.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"type": map[string]any{
									"type":        "string",
									"enum":        []string{"text", "regex", "glob", "git"},
									"description": "Query type.",
								},
								"pattern": map[string]any{
									"type":        "string",
									"description": "Literal text, regex pattern, glob pattern, or read-only git subcommand (status, diff, log, show, branch, rev-parse, ls-files).",
								},
								"path": map[string]any{
									"type":        "string",
									"description": "Optional file or directory path relative to cwd.",
								},
								"glob": map[string]any{
									"type":        "string",
									"description": "Optional file filter glob for text/regex queries.",
								},
								"caseSensitive": map[string]any{
									"type":        "boolean",
									"description": "Case-sensitive matching for text/regex queries (default true).",
								},
								"contextLines": map[string]any{
									"type":        "integer",
									"description": "Number of context lines around each match (0-10).",
								},
								"maxResults": map[string]any{
									"type":        "integer",
									"description": "Maximum matches to return for this query.",
								},
								"outputMode": map[string]any{
									"type":        "string",
									"enum":        []string{"content", "files", "count"},
									"description": "Output format (default content).",
								},
								"expandSymbols": map[string]any{
									"type":        "boolean",
									"description": "Auto-inline enclosing function/method source when hits <= 8 (default true).",
								},
							},
							"required": []string{"type", "pattern"},
						},
					},
					"maxChars": map[string]any{
						"type":        "integer",
						"description": "Optional inline character limit for combined output.",
					},
				},
				"required": []string{"queries"},
			},
		},
		{
			Name:        "inspect",
			Description: "Inspect 1-30 files in one round by exact symbol names, line ranges, structural outline, or full content for small files.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"cwd": map[string]any{
						"type":        "string",
						"description": "Optional when an active workspace is open (auto-filled); required when no workspace is open.",
					},
					"files": map[string]any{
						"type":        "array",
						"description": "List of 1-30 files to inspect.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"path": map[string]any{
									"type":        "string",
									"description": "Relative or absolute file path inside cwd.",
								},
								"symbols": map[string]any{
									"type":        "array",
									"description": "Symbol names (functions, methods, types, classes) to extract directly.",
									"items":       map[string]any{"type": "string"},
								},
								"ranges": map[string]any{
									"type":        "array",
									"description": "1-based inclusive line ranges as [start, end] pairs.",
									"items": map[string]any{
										"type":  "array",
										"items": map[string]any{"type": "integer"},
									},
								},
								"outline": map[string]any{
									"type":        "boolean",
									"description": "Return structural symbol outline with line ranges.",
								},
							},
							"required": []string{"path"},
						},
					},
					"maxChars": map[string]any{
						"type":        "integer",
						"description": "Optional inline character limit for combined output.",
					},
				},
				"required": []string{"files"},
			},
		},
		{
			Name:        "patch",
			Description: "Atomically apply multi-file, multi-hunk edits or file creations with closest-line hints and optional inline verify command.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"cwd": map[string]any{
						"type":        "string",
						"description": "Optional when an active workspace is open (auto-filled); required when no workspace is open.",
					},
					"edits": map[string]any{
						"type":        "array",
						"description": "List of 1-50 file edits or creations.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"path": map[string]any{
									"type":        "string",
									"description": "Target file path inside cwd.",
								},
								"hunks": map[string]any{
									"type":        "array",
									"description": "Exact text replacement hunks (mutually exclusive with create).",
									"items": map[string]any{
										"type": "object",
										"properties": map[string]any{
											"target":      map[string]any{"type": "string", "description": "Exact source text to match and replace."},
											"replacement": map[string]any{"type": "string", "description": "Replacement text."},
											"startLine":   map[string]any{"type": "integer", "description": "Optional 1-based expected start line."},
											"endLine":     map[string]any{"type": "integer", "description": "Optional 1-based expected end line."},
											"replaceAll":  map[string]any{"type": "boolean", "description": "Replace all occurrences within the search window."},
										},
										"required": []string{"target", "replacement"},
									},
								},
								"create": map[string]any{
									"type":        "string",
									"description": "Full file content to create (mutually exclusive with hunks).",
								},
								"overwrite": map[string]any{
									"type":        "boolean",
									"description": "Allow overwriting an existing file when using create.",
								},
							},
							"required": []string{"path"},
						},
					},
					"bestEffort":       map[string]any{"type": "boolean", "description": "Commit valid files even if other files fail (skips verify on partial failure)."},
					"dryRun":           map[string]any{"type": "boolean", "description": "Validate edits in memory without writing files."},
					"verify":           map[string]any{"type": "string", "description": "Optional shell command to run after all edits succeed."},
					"verifyTimeoutSec": map[string]any{"type": "integer", "description": "Timeout in seconds for the verify command."},
				},
				"required": []string{"edits"},
			},
		},
		{
			Name:        "exec",
			Description: "Execute 1-12 non-interactive shell commands concurrently with compact noise-reduced output or full logs and disk spill.",
			InputSchema: map[string]any{
				"type": "object",
				"properties": map[string]any{
					"cwd": map[string]any{
						"type":        "string",
						"description": "Optional when an active workspace is open (auto-filled); required when no workspace is open.",
					},
					"commands": map[string]any{
						"type":        "array",
						"description": "List of 1-12 commands to execute.",
						"items": map[string]any{
							"type": "object",
							"properties": map[string]any{
								"name":       map[string]any{"type": "string", "description": "Optional display label for the command."},
								"command":    map[string]any{"type": "string", "description": "Shell command line to run."},
								"cwd":        map[string]any{"type": "string", "description": "Optional working directory override inside cwd."},
								"timeoutSec": map[string]any{"type": "integer", "description": "Optional timeout in seconds for this command."},
							},
							"required": []string{"command"},
						},
					},
					"concurrency": map[string]any{"type": "integer", "description": "Max concurrent commands (1-8)."},
					"outputMode":  map[string]any{"type": "string", "enum": []string{"compact", "full"}, "description": "Output mode (default compact)."},
					"maxChars":    map[string]any{"type": "integer", "description": "Optional inline character limit."},
				},
				"required": []string{"commands"},
			},
		},
	}
}
