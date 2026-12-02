package exec

import (
	"context"
	"strings"
	"testing"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/infra/spill"
)

func TestExecuteCompactFailureSpillAndBoundary(t *testing.T) {
	ws := t.TempDir()
	def := config.Default()
	store := spill.NewStore(t.TempDir(), def.Spill)

	out, err := Execute(context.Background(), def.Output, def.Exec, store, Request{
		Cwd: ws,
		Commands: []Task{
			{Name: "ok", Command: "echo fine"},
			{Name: "bad", Command: "echo FAIL: expected 1 got 2 && exit 1"},
		},
	})
	if err != nil {
		t.Fatalf("exec 执行出错: %v", err)
	}
	for _, want := range []string{
		"Checks: 1/2 passed",
		"[PASS] ok",
		"[FAIL] bad",
		"expected 1 got 2",
		"[完整命令日志已落盘:",
	} {
		if !strings.Contains(out, want) {
			t.Fatalf("输出缺少 %q:\n%s", want, out)
		}
	}

	if _, err := Execute(context.Background(), def.Output, def.Exec, store, Request{
		Cwd:          ws,
		AllowedRoots: []string{ws},
		Commands:     []Task{{Name: "escape", Command: "echo hi", Cwd: ".."}},
	}); err == nil || !strings.Contains(err.Error(), "白名单外部") {
		t.Fatalf("显式配置 AllowedRoots 时应拒绝越界 task.cwd，实际 err=%v", err)
	}
}
