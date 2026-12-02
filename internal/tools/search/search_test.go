package search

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

func TestExecuteBatchFallbackAndSymbolExpansion(t *testing.T) {
	origRG := resolveRipgrep
	resolveRipgrep = func() string { return "" }
	t.Cleanup(func() { resolveRipgrep = origRG })

	ws := t.TempDir()
	src := "package demo\n\nfunc Compute(x int) int {\n\tmagicToken := x * 2\n\treturn magicToken\n}\n"
	_ = os.WriteFile(filepath.Join(ws, "calc.go"), []byte(src), 0o644)
	_ = os.MkdirAll(filepath.Join(ws, "sub"), 0o755)
	_ = os.WriteFile(filepath.Join(ws, "sub", "note.txt"), []byte("hello\n"), 0o644)

	def := config.Default()
	store := spill.NewStore(t.TempDir(), def.Spill)

	out, err := Execute(context.Background(), def.Output, def.Exec, store, Request{
		Cwd: ws,
		Queries: []Query{
			{Type: "text", Pattern: "magicToken"},
			{Type: "glob", Pattern: "**/*.{go,txt}"},
		},
	})
	if err != nil {
		t.Fatalf("批量检索失败: %v", err)
	}
	for _, want := range []string{
		"calc.go:4:",
		"### [自动展开符号] calc.go :: Compute [L3-L6]",
		"sub/note.txt",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q:\n%s", want, out)
		}
	}
}

func TestSearchGenericContextFallbackForUnspecializedLanguages(t *testing.T) {
	origRG := resolveRipgrep
	resolveRipgrep = func() string { return "" }
	t.Cleanup(func() { resolveRipgrep = origRG })

	ws := t.TempDir()
	rubySrc := strings.Join([]string{
		"module Billing",
		"  def self.discount(total)",
		"    promo_key = 'VIP'",
		"    return total * 0.9 if promo_key == 'VIP'",
		"    total",
		"  end",
		"end",
	}, "\n") + "\n"
	_ = os.WriteFile(filepath.Join(ws, "billing.rb"), []byte(rubySrc), 0o644)

	def := config.Default()
	out, err := Execute(context.Background(), def.Output, def.Exec, nil, Request{
		Cwd:     ws,
		Queries: []Query{{Type: "text", Pattern: "promo_key"}},
	})
	if err != nil {
		t.Fatalf("未适配语言检索失败: %v", err)
	}
	if !strings.Contains(out, "### [自动展开上下文] billing.rb [L1-L7]") {
		t.Fatalf("未适配语言应自动展开上下文窗口:\n%s", out)
	}
	if strings.Count(out, "### [自动展开上下文]") != 1 {
		t.Fatalf("相邻多行命中应去重，避免重复输出同一窗口:\n%s", out)
	}

	// 调用方已显式请求较宽 contextLines 时，不再重复附加通用上下文窗口。
	outWide, err := Execute(context.Background(), def.Output, def.Exec, nil, Request{
		Cwd:     ws,
		Queries: []Query{{Type: "text", Pattern: "promo_key", ContextLines: 6}},
	})
	if err != nil {
		t.Fatalf("宽上下文检索失败: %v", err)
	}
	if strings.Contains(outWide, "### [自动展开上下文]") {
		t.Fatalf("contextLines>=6 时不应重复附加通用窗口:\n%s", outWide)
	}
}

func TestSearchExpansionRespectsStrictCharCapAndKeepsHitLine(t *testing.T) {
	ws := t.TempDir()

	// 1. 短命中行 + 超长相邻行：第一段展开不得突破 maxExpandedCharsPerQuery，且必须保留命中行。
	longLine := strings.Repeat("x", 5200)
	_ = os.WriteFile(filepath.Join(ws, "mixed.txt"), []byte("target_marker = 42\n"+longLine+"\n"), 0o644)

	rawBody := "mixed.txt:1:target_marker = 42"
	got := appendMatchedSymbolBodies(ws, nil, ws, rawBody, 0)
	suffix := strings.TrimPrefix(got, rawBody)
	suffix = strings.TrimPrefix(suffix, "\n\n")
	if suffix == "" {
		t.Fatalf("期望附加展开上下文，实际未展开: %q", got)
	}
	if gotRunes := utf8.RuneCountInString(suffix); gotRunes > maxExpandedCharsPerQuery {
		t.Fatalf("展开内容超出上限 %d，实际 %d 字符", maxExpandedCharsPerQuery, gotRunes)
	}
	if !strings.Contains(suffix, "1: target_marker = 42") {
		t.Fatalf("截断后必须保留命中行:\n%s", suffix)
	}

	// 2. 命中行本身超长（如压缩单行文件）：也必须压在上限内并保留行号前缀。
	hugeHit := "target_huge_" + strings.Repeat("y", 5000) + "_end"
	_ = os.WriteFile(filepath.Join(ws, "minified.txt"), []byte(hugeHit+"\n"), 0o644)

	rawMin := "minified.txt:1:" + hugeHit
	gotMin := appendMatchedSymbolBodies(ws, nil, ws, rawMin, 0)
	minSuffix := strings.TrimPrefix(strings.TrimPrefix(gotMin, rawMin), "\n\n")
	if minSuffix == "" {
		t.Fatalf("超长单行命中应裁剪保留而非空展开")
	}
	if gotRunes := utf8.RuneCountInString(minSuffix); gotRunes > maxExpandedCharsPerQuery {
		t.Fatalf("超长单行展开超出上限 %d，实际 %d 字符", maxExpandedCharsPerQuery, gotRunes)
	}
	if !strings.Contains(minSuffix, "1: target_huge_") {
		t.Fatalf("超长单行裁剪后应保留命中行头部:\n%s", minSuffix)
	}
}

func TestSecurityBlocksAllowlistEscapeAndDangerousGit(t *testing.T) {
	ws := t.TempDir()
	def := config.Default()

	if _, err := Execute(context.Background(), def.Output, def.Exec, nil, Request{
		Cwd:          ws,
		AllowedRoots: []string{ws},
		Queries:      []Query{{Type: "text", Pattern: "x", Path: ".."}},
	}); err == nil || !strings.Contains(err.Error(), "白名单外部") {
		t.Fatalf("显式配置 AllowedRoots 时应拒绝越界检索路径，实际 err=%v", err)
	}

	badGit := []string{
		"commit -m evil",
		"diff --no-index a b",
		"log -L 1,5:main.go",
		"status --output=out.txt",
		"branch -D main",
		"branch new-branch",
		"-c core.pager=cat status",
	}
	for _, pat := range badGit {
		if _, err := validateGitPattern(pat); err == nil {
			t.Errorf("应拒绝危险 git 参数 %q", pat)
		}
	}

	if args, err := validateGitPattern("branch --list 'feat/*'"); err != nil || len(args) != 3 {
		t.Fatalf("合法只读 branch --list 应放行，实际 args=%v err=%v", args, err)
	}
}
