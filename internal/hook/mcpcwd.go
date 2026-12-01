package hook

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/wegret/agy-accel/internal/hook/readguard"
	"github.com/wegret/agy-accel/internal/infra/fsutil"
)

// evaluateMCPWorkspace 拦截 agy-accel 自身暴露的 4 个 MCP 工具，通过宿主可信的 workspacePaths/cwd
// 透明注入当前会话的工作区 cwd，让模型免传 cwd 且避免多窗口跨会话串台，同时在入口拦截越界 cwd。
func evaluateMCPWorkspace(in readguard.Input) (readguard.Output, bool) {
	if !isAccelMCPTool(in.ToolCall.Name) {
		return readguard.Output{}, false
	}

	hostRoots := collectHostRoots(in.WorkspacePaths, in.Cwd)
	defaultCwd := ""
	if len(hostRoots) > 0 {
		defaultCwd = hostRoots[0]
	} else if trimmedCwd := strings.TrimSpace(in.Cwd); trimmedCwd != "" {
		if abs, ok := fsutil.ResolveAbs(trimmedCwd, ""); ok {
			defaultCwd = abs
		}
	}

	reqCwd := extractCwdArg(in.ToolCall.Args)
	if reqCwd == "" {
		if defaultCwd == "" {
			return readguard.Output{Decision: "ask"}, true
		}
		return readguard.Output{
			Decision:  "ask",
			Overwrite: map[string]any{"cwd": defaultCwd},
		}, true
	}

	if len(hostRoots) > 0 {
		absCwd, ok := fsutil.ResolveAbs(reqCwd, hostRoots[0])
		if !ok || !fsutil.IsWithinWorkspace(absCwd, hostRoots, "") {
			return readguard.Output{
				Decision: "deny",
				Reason:   fmt.Sprintf("拒绝越界 cwd %q：超出当前会话允许的工作区根目录", reqCwd),
			}, true
		}
		if !filepath.IsAbs(reqCwd) {
			return readguard.Output{
				Decision:  "ask",
				Overwrite: map[string]any{"cwd": absCwd},
			}, true
		}
		return readguard.Output{Decision: "ask"}, true
	}

	if !filepath.IsAbs(reqCwd) && defaultCwd != "" {
		if absCwd, ok := fsutil.ResolveAbs(reqCwd, defaultCwd); ok {
			return readguard.Output{
				Decision:  "ask",
				Overwrite: map[string]any{"cwd": absCwd},
			}, true
		}
	}
	return readguard.Output{Decision: "ask"}, true
}

func isAccelMCPTool(rawName string) bool {
	name := strings.ToLower(strings.TrimSpace(rawName))
	if !strings.HasPrefix(name, "mcp_") {
		return false
	}
	for _, suffix := range []string{"_accel_search", "_accel_inspect", "_accel_patch", "_accel_exec"} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	return false
}

func collectHostRoots(workspacePaths []string, fallbackCwd string) []string {
	var roots []string
	seen := make(map[string]bool, len(workspacePaths))
	for _, raw := range workspacePaths {
		abs, ok := fsutil.ResolveAbs(raw, fallbackCwd)
		if !ok || seen[abs] {
			continue
		}
		seen[abs] = true
		roots = append(roots, abs)
	}
	return roots
}

func extractCwdArg(args map[string]any) string {
	if args == nil {
		return ""
	}
	for _, key := range []string{"cwd", "Cwd"} {
		if v, ok := args[key]; ok {
			if s, ok := v.(string); ok {
				if trimmed := strings.TrimSpace(s); trimmed != "" {
					return trimmed
				}
			}
		}
	}
	return ""
}
