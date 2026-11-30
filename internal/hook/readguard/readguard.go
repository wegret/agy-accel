package readguard

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/infra/fsutil"
)

type ToolCall struct {
	ID   string         `json:"id"`
	Name string         `json:"name"`
	Args map[string]any `json:"args"`
}

type Input struct {
	ToolCall       ToolCall `json:"toolCall"`
	WorkspacePaths []string `json:"workspacePaths"`
	Cwd            string   `json:"cwd"`
}

type Output struct {
	Decision  string         `json:"decision"`
	Reason    string         `json:"reason,omitempty"`
	Overwrite map[string]any `json:"overwrite,omitempty"`
}

// 多媒体与二进制文件不按文本行号截断，工作区内直接放行。
var mediaBinaryExts = map[string]struct{}{
	".png": {}, ".jpg": {}, ".jpeg": {}, ".webp": {}, ".gif": {},
	".pdf": {}, ".mp4": {}, ".mp3": {}, ".wav": {},
}

// Evaluate 对工作区内的无范围大文件读取实施物理限流；
// 非目标工具、关闭开关或越界路径一律返回 ask，绝不绕过宿主原有权限确认。
func Evaluate(cfg config.ReadGuardConfig, in Input) Output {
	if !cfg.Enabled {
		return Output{Decision: "ask"}
	}

	toolName := strings.TrimSpace(in.ToolCall.Name)
	if toolName != "read_file" && toolName != "view_file" {
		return Output{Decision: "ask"}
	}

	rawPath := extractPathArg(in.ToolCall.Args)
	if rawPath == "" {
		return Output{Decision: "ask"}
	}

	absTarget, ok := fsutil.ResolveAbs(rawPath, in.Cwd)
	if !ok {
		return Output{Decision: "ask"}
	}
	workspace, relative, ok := fsutil.ResolveWorkspaceTarget(absTarget, in.WorkspacePaths, in.Cwd)
	if !ok {
		return Output{Decision: "ask"}
	}

	// 已显式传入行号范围或字节偏移时不再干预。
	if hasRangeOrOffset(in.ToolCall.Args) {
		return Output{Decision: "allow"}
	}
	if _, isMedia := mediaBinaryExts[strings.ToLower(filepath.Ext(absTarget))]; isMedia {
		return Output{Decision: "allow"}
	}

	root, err := os.OpenRoot(workspace)
	if err != nil {
		return Output{Decision: "ask"}
	}
	defer root.Close()
	info, err := root.Stat(relative)
	if err != nil || !info.Mode().IsRegular() {
		return Output{Decision: "ask"}
	}
	file, err := root.Open(relative)
	if err != nil {
		return Output{Decision: "ask"}
	}
	defer file.Close()

	maxBytes, maxLines := resolveLimits(cfg)
	lines, truncated, err := blindReadPrefix(file, maxBytes, maxLines)
	if err != nil {
		return Output{Decision: "ask"}
	}
	if !truncated {
		return Output{Decision: "allow"}
	}
	if lines == 0 {
		return Output{
			Decision: "deny",
			Reason:   fmt.Sprintf("首行超过 %d 字节，无法按行裁剪本次盲读", maxBytes),
		}
	}
	return Output{
		Decision: "allow",
		Reason:   fmt.Sprintf("盲读超过 %d 字节或 %d 行，已限制为前 %d 行", maxBytes, maxLines, lines),
		Overwrite: map[string]any{
			"StartLine": 1,
			"EndLine":   lines,
		},
	}
}

// 只统计预算内的完整行，额外探测一个字节以区分预算边界与真实 EOF。
func blindReadPrefix(file io.Reader, maxBytes, maxLines int) (lines int, truncated bool, err error) {
	budget := &io.LimitedReader{R: file, N: int64(maxBytes)}
	reader := bufio.NewReader(budget)
	hasFragment := false
	for {
		part, err := reader.ReadSlice('\n')
		hasFragment = hasFragment || len(part) > 0
		switch err {
		case nil:
			if lines == maxLines {
				return lines, true, nil
			}
			lines++
			hasFragment = false
		case bufio.ErrBufferFull:
			continue
		case io.EOF:
			if budget.N == 0 {
				var next [1]byte
				if _, err := io.ReadFull(file, next[:]); err == nil {
					return lines, true, nil
				} else if err != io.EOF {
					return 0, false, err
				}
			}
			if hasFragment {
				if lines == maxLines {
					return lines, true, nil
				}
				lines++
			}
			return lines, false, nil
		default:
			return 0, false, err
		}
	}
}

func resolveLimits(cfg config.ReadGuardConfig) (maxBytes, maxLines int) {
	def := config.Default().ReadGuard
	maxBytes = cfg.MaxBytes
	if maxBytes <= 0 {
		maxBytes = def.MaxBytes
	}
	maxLines = cfg.MaxLines
	if maxLines <= 0 {
		maxLines = def.MaxLines
	}
	return maxBytes, maxLines
}

func extractPathArg(args map[string]any) string {
	for _, key := range []string{"Path", "path"} {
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

func hasRangeOrOffset(args map[string]any) bool {
	for _, key := range []string{"StartLine", "EndLine", "ByteOffset", "startLine", "endLine", "byteOffset"} {
		v, ok := args[key]
		if !ok || v == nil {
			continue
		}
		num, ok := toFloat64(v)
		if !ok {
			continue
		}
		if strings.EqualFold(key, "ByteOffset") {
			if num >= 0 {
				return true
			}
		} else if num > 0 {
			return true
		}
	}
	return false
}

func toFloat64(v any) (float64, bool) {
	switch n := v.(type) {
	case int:
		return float64(n), true
	case int32:
		return float64(n), true
	case int64:
		return float64(n), true
	case uint:
		return float64(n), true
	case uint64:
		return float64(n), true
	case float32:
		return float64(n), true
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	default:
		return 0, false
	}
}
