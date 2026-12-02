package patch

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/core/patcher"
	"github.com/wegret/agy-accel/internal/infra/fsutil"
	"github.com/wegret/agy-accel/internal/infra/spill"
)

func TestExecuteAtomicRollbackVerifyAndBoundary(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "repo")
	_ = os.MkdirAll(ws, 0o755)

	aPath := filepath.Join(ws, "a.txt")
	bPath := filepath.Join(ws, "b.txt")
	_ = os.WriteFile(aPath, []byte("hello\n"), 0o644)
	_ = os.WriteFile(bPath, []byte("world\n"), 0o644)

	def := config.Default()
	store := spill.NewStore(t.TempDir(), def.Spill)

	// 原子失败：b.txt 未命中时，a.txt 必须原样保持未改动。
	_, err := Execute(context.Background(), def.Output, def.Exec, store, Request{
		Cwd: ws,
		Edits: []FileEdit{
			{Path: "a.txt", Hunks: []patcher.Hunk{{Target: "hello", Replacement: "HELLO"}}},
			{Path: "b.txt", Hunks: []patcher.Hunk{{Target: "missing", Replacement: "X"}}},
		},
	})
	if err == nil {
		t.Fatal("期望原子失败")
	}
	if got, _ := os.ReadFile(aPath); string(got) != "hello\n" {
		t.Fatalf("原子失败后不应修改 a.txt，实际 %q", got)
	}

	// 显式配置 AllowedRoots 时，白名单外写入必须被拒绝；默认不配置白名单时放行跨目录写入。
	outsideContent := "boom"
	if _, err := Execute(context.Background(), def.Output, def.Exec, store, Request{
		Cwd:          ws,
		AllowedRoots: []string{ws},
		Edits:        []FileEdit{{Path: "../escape.txt", Create: &outsideContent}},
	}); err == nil || !strings.Contains(err.Error(), "白名单外部") {
		t.Fatalf("显式配置 AllowedRoots 时应拒绝外部写入，实际 err=%v", err)
	}
	if _, err := Execute(context.Background(), def.Output, def.Exec, store, Request{
		Cwd:   ws,
		Edits: []FileEdit{{Path: "../sibling.txt", Create: &outsideContent}},
	}); err != nil {
		t.Fatalf("未配置白名单时应放行跨目录写入，实际 err=%v", err)
	}

	// 正常应用 + 内联 verify PASS。
	out, err := Execute(context.Background(), def.Output, def.Exec, store, Request{
		Cwd: ws,
		Edits: []FileEdit{
			{Path: "a.txt", Hunks: []patcher.Hunk{{Target: "hello", Replacement: "HELLO"}}},
		},
		Verify: "echo ok",
	})
	if err != nil {
		t.Fatalf("正常 patch + verify 失败: %v", err)
	}
	if !strings.Contains(out, "Patch: 1/1 applied") || !strings.Contains(out, "[verify PASS") {
		t.Fatalf("输出缺少预期状态:\n%s", out)
	}
}

func TestExecuteMultiFileWriteFailureRollsBack(t *testing.T) {
	ws := t.TempDir()
	existing := filepath.Join(ws, "first.txt")
	created := filepath.Join(ws, "new.txt")
	failing := filepath.Join(ws, "second.txt")
	_ = os.WriteFile(existing, []byte("orig-first\n"), 0o644)
	_ = os.WriteFile(failing, []byte("orig-second\n"), 0o644)

	origWriter := writeFileAtomic
	t.Cleanup(func() { writeFileAtomic = origWriter })
	writeFileAtomic = func(path string, data []byte, perm os.FileMode) error {
		if filepath.Clean(path) == filepath.Clean(failing) {
			return errors.New("simulated disk failure")
		}
		return fsutil.WriteFileAtomic(path, data, perm)
	}

	def := config.Default()
	newContent := "brand-new\n"
	_, err := Execute(context.Background(), def.Output, def.Exec, nil, Request{
		Cwd: ws,
		Edits: []FileEdit{
			{Path: "first.txt", Hunks: []patcher.Hunk{{Target: "orig-first", Replacement: "changed-first"}}},
			{Path: "new.txt", Create: &newContent},
			{Path: "second.txt", Hunks: []patcher.Hunk{{Target: "orig-second", Replacement: "changed-second"}}},
		},
	})
	if err == nil || !strings.Contains(err.Error(), "已回滚") {
		t.Fatalf("期望写入失败并报告回滚，实际 err=%v", err)
	}
	if got, _ := os.ReadFile(existing); string(got) != "orig-first\n" {
		t.Fatalf("first.txt 未回滚到原始内容，实际 %q", got)
	}
	if _, statErr := os.Stat(created); !os.IsNotExist(statErr) {
		t.Fatalf("new.txt 未在回滚时删除: %v", statErr)
	}
}
