package search

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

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

func TestSecurityBlocksWorkspaceEscapeAndDangerousGit(t *testing.T) {
	ws := t.TempDir()
	def := config.Default()

	if _, err := Execute(context.Background(), def.Output, def.Exec, nil, Request{
		Cwd:     ws,
		Queries: []Query{{Type: "text", Pattern: "x", Path: ".."}},
	}); err == nil || !strings.Contains(err.Error(), "工作区外部") {
		t.Fatalf("应拒绝越界检索路径，实际 err=%v", err)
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
