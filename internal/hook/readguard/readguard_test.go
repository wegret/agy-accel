package readguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wegret/agy-accel/internal/config"
)

func TestEvaluateDecisions(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "ws")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("创建工作区失败: %v", err)
	}

	smallFile := filepath.Join(ws, "small.go")
	largeFile := filepath.Join(ws, "large.go")
	imageFile := filepath.Join(ws, "big.png")
	outsideFile := filepath.Join(base, "outside.go")

	_ = os.WriteFile(smallFile, []byte("package main\n"), 0o644)
	_ = os.WriteFile(largeFile, []byte(strings.Repeat("x\n", 2000)), 0o644)
	_ = os.WriteFile(imageFile, []byte(strings.Repeat("0", 4000)), 0o644)
	_ = os.WriteFile(outsideFile, []byte(strings.Repeat("x\n", 2000)), 0o644)

	cfg := config.ReadGuardConfig{
		Enabled:  true,
		MaxBytes: 1024,
		MaxLines: 80,
	}

	tests := []struct {
		name          string
		cfg           config.ReadGuardConfig
		in            Input
		wantDecision  string
		wantOverwrite bool
	}{
		{
			name: "关闭开关时交还宿主策略",
			cfg:  config.ReadGuardConfig{Enabled: false, MaxBytes: 1024, MaxLines: 80},
			in: Input{
				ToolCall:       ToolCall{Name: "read_file", Args: map[string]any{"Path": largeFile}},
				WorkspacePaths: []string{ws},
			},
			wantDecision: "ask",
		},
		{
			name: "非读取类工具原样交还ask",
			cfg:  cfg,
			in: Input{
				ToolCall:       ToolCall{Name: "edit_file", Args: map[string]any{"Path": smallFile}},
				WorkspacePaths: []string{ws},
			},
			wantDecision: "ask",
		},
		{
			name: "工作区外部文件绝不越权放行",
			cfg:  cfg,
			in: Input{
				ToolCall:       ToolCall{Name: "read_file", Args: map[string]any{"Path": outsideFile}},
				WorkspacePaths: []string{ws},
			},
			wantDecision: "ask",
		},
		{
			name: "相对路径缺少cwd时返回ask",
			cfg:  cfg,
			in: Input{
				ToolCall:       ToolCall{Name: "read_file", Args: map[string]any{"Path": "small.go"}},
				WorkspacePaths: []string{ws},
			},
			wantDecision: "ask",
		},
		{
			name: "工作区内小文件直接放行不改写",
			cfg:  cfg,
			in: Input{
				ToolCall:       ToolCall{Name: "read_file", Args: map[string]any{"Path": smallFile}},
				WorkspacePaths: []string{ws},
			},
			wantDecision: "allow",
		},
		{
			name: "大文件已显式指定行号时直接放行",
			cfg:  cfg,
			in: Input{
				ToolCall: ToolCall{
					Name: "read_file",
					Args: map[string]any{"Path": largeFile, "StartLine": float64(10), "EndLine": float64(50)},
				},
				WorkspacePaths: []string{ws},
			},
			wantDecision: "allow",
		},
		{
			name: "大体积图片不按文本行号截断",
			cfg:  cfg,
			in: Input{
				ToolCall:       ToolCall{Name: "view_file", Args: map[string]any{"path": imageFile}},
				WorkspacePaths: []string{ws},
			},
			wantDecision: "allow",
		},
		{
			name: "工作区内超限大文件盲读触发行号改写",
			cfg:  cfg,
			in: Input{
				ToolCall:       ToolCall{Name: "read_file", Args: map[string]any{"Path": largeFile}},
				WorkspacePaths: []string{ws},
			},
			wantDecision:  "allow",
			wantOverwrite: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			out := Evaluate(tc.cfg, tc.in)
			if out.Decision != tc.wantDecision {
				t.Fatalf("期望 decision=%q，实际 %q (reason=%q)", tc.wantDecision, out.Decision, out.Reason)
			}
			hasOverwrite := len(out.Overwrite) > 0
			if hasOverwrite != tc.wantOverwrite {
				t.Fatalf("期望 overwrite=%v，实际 %+v", tc.wantOverwrite, out.Overwrite)
			}
			if tc.wantOverwrite {
				if out.Overwrite["StartLine"] != 1 || out.Overwrite["EndLine"] != 80 {
					t.Fatalf("改写行号区间不符合预期: %+v", out.Overwrite)
				}
			}
		})
	}
}

func TestEvaluateBlindReadBudgets(t *testing.T) {
	cfg := config.ReadGuardConfig{Enabled: true, MaxBytes: 1024, MaxLines: 4}
	tests := []struct {
		name     string
		content  string
		decision string
		endLine  int
	}{
		{"行数超限但字节数很少", strings.Repeat("x\n", 5), "allow", 4},
		{"字节预算内只有一整行", "x\n" + strings.Repeat("y", 1025), "allow", 1},
		{"首行超过字节预算", strings.Repeat("x", 1025), "deny", 0},
		{"无末尾换行且正好达到字节预算", strings.Repeat("x", 1024), "allow", 0},
		{"无末尾换行的最后一行超过行数预算", strings.Repeat("x\n", 4) + "x", "allow", 4},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			file := filepath.Join(root, "large.txt")
			if err := os.WriteFile(file, []byte(tc.content), 0o644); err != nil {
				t.Fatal(err)
			}
			out := Evaluate(cfg, Input{
				ToolCall:       ToolCall{Name: "read_file", Args: map[string]any{"Path": file}},
				WorkspacePaths: []string{root},
			})
			if out.Decision != tc.decision || (tc.endLine == 0 && len(out.Overwrite) != 0) ||
				(tc.endLine != 0 && out.Overwrite["EndLine"] != tc.endLine) {
				t.Fatalf("期望 decision=%s、EndLine=%d，实际 %+v", tc.decision, tc.endLine, out)
			}
		})
	}
}
