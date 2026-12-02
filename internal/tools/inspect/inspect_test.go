package inspect

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/infra/spill"
)

func TestExecuteSymbolsRangesAndBoundary(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "repo")
	_ = os.MkdirAll(ws, 0o755)
	_ = os.WriteFile(filepath.Join(base, "outside.go"), []byte("package secret\n"), 0o644)
	_ = os.WriteFile(filepath.Join(ws, "app.go"), []byte("package app\n\nfunc Alpha() int {\n\treturn 1\n}\n\nfunc Beta() int {\n\treturn 2\n}\n"), 0o644)

	def := config.Default()
	store := spill.NewStore(t.TempDir(), def.Spill)

	out, err := Execute(context.Background(), def.Output, def.Exec, store, Request{
		Cwd: ws,
		Files: []FileSpec{
			{Path: "app.go", Symbols: []string{"Beta", "NoSuchFunc"}},
		},
	})
	if err != nil {
		t.Fatalf("inspect 失败: %v", err)
	}
	for _, want := range []string{"### [L7-L9] func Beta", "[未命中符号: NoSuchFunc]", "可用符号大纲:"} {
		if !strings.Contains(out, want) {
			t.Fatalf("缺少期望输出 %q:\n%s", want, out)
		}
	}

	// 默认不拦截跨目录路径（权限归宿主）；仅在显式配置 AllowedRoots 时拦截白名单外读取。
	outOutside, err := Execute(context.Background(), def.Output, def.Exec, store, Request{
		Cwd:   ws,
		Files: []FileSpec{{Path: "../outside.go"}},
	})
	if err != nil || !strings.Contains(outOutside, "package secret") {
		t.Fatalf("默认应放行跨目录读取，实际 err=%v out=%s", err, outOutside)
	}

	if _, err := Execute(context.Background(), def.Output, def.Exec, store, Request{
		Cwd:          ws,
		AllowedRoots: []string{ws},
		Files:        []FileSpec{{Path: "../outside.go"}},
	}); err == nil || !strings.Contains(err.Error(), "白名单外部") {
		t.Fatalf("显式配置 AllowedRoots 时应拦截外部读取，实际 err=%v", err)
	}

	// 多文件极小预算下，零预算块与落盘提示都不得突破 maxChars 硬上限。
	_ = os.WriteFile(filepath.Join(ws, "b.go"), []byte("package app\n\nfunc Gamma() int { return 3 }\n"), 0o644)
	for _, limit := range []int{1, 10, 120} {
		tiny, err := Execute(context.Background(), def.Output, def.Exec, store, Request{
			Cwd:      ws,
			MaxChars: limit,
			Files:    []FileSpec{{Path: "app.go"}, {Path: "b.go"}},
		})
		if err != nil {
			t.Fatalf("maxChars=%d 执行出错: %v", limit, err)
		}
		if gotRunes := utf8.RuneCountInString(tiny); gotRunes > limit {
			t.Fatalf("maxChars=%d 被突破: 实际 %d 字符 (%q)", limit, gotRunes, tiny)
		}
	}
}
