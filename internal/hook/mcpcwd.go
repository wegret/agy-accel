package hook

import (
	"path/filepath"
	"strings"

	"github.com/wegret/agy-accel/internal/hook/readguard"
	"github.com/wegret/agy-accel/internal/infra/fsutil"
)

// evaluateMCPWorkspace 仅负责为 agy-accel 的 4 个 MCP 工具透明补全缺省或相对 cwd；
// 不做工作区硬拦截（绝不返回 deny），权限审批完全交还 Antigravity 宿主。
func evaluateMCPWorkspace(in readguard.Input) (readguard.Output, bool) {
	if !isAccelMCPTool(in.ToolCall.Name) {
		return readguard.Output{}, false
	}

	defaultCwd := resolveDefaultHostCwd(in.WorkspacePaths, in.Cwd)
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

func resolveDefaultHostCwd(workspacePaths []string, fallbackCwd string) string {
	for _, raw := range workspacePaths {
		if abs, ok := fsutil.ResolveAbs(raw, fallbackCwd); ok {
			return abs
		}
	}
	if trimmed := strings.TrimSpace(fallbackCwd); trimmed != "" {
		if abs, ok := fsutil.ResolveAbs(trimmed, ""); ok {
			return abs
		}
	}
	return ""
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
