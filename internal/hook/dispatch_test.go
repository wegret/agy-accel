package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/hook/readguard"
)

func TestRunFaultTolerance(t *testing.T) {
	cfg := config.Default()
	cases := []struct {
		name  string
		args  []string
		stdin string
	}{
		{name: "空输入安全回退", args: []string{"session-start"}, stdin: "   "},
		{name: "畸形JSON安全回退", args: []string{"pre-tool-use"}, stdin: "{broken"},
		{name: "未知事件安全回退", args: []string{"unknown"}, stdin: `{"hookEventName":"Unknown"}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out bytes.Buffer
			code := Run(tc.args, strings.NewReader(tc.stdin), &out, cfg)
			if code != 0 {
				t.Fatalf("Hook 故障回退必须返回 0，实际 %d", code)
			}
			if strings.TrimSpace(out.String()) != "{}" {
				t.Fatalf("期望输出 {}，实际 %q", out.String())
			}
		})
	}
}

func TestRunSessionStartAndPreToolUse(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "go.mod"), []byte("module demo\n"), 0o644)
	largeFile := filepath.Join(ws, "big.go")
	_ = os.WriteFile(largeFile, []byte(strings.Repeat("a\n", 15000)), 0o644)

	cfg := config.Default()

	t.Run("SessionStart 注入源码地图系统消息", func(t *testing.T) {
		payload := fmt.Sprintf(`{"hookEventName":"SessionStart","workspacePaths":[%q]}`, ws)
		var out bytes.Buffer
		if code := Run(nil, strings.NewReader(payload), &out, cfg); code != 0 {
			t.Fatalf("退出码非 0: %d", code)
		}
		var resp InjectOutput
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("解析输出失败: %v (raw=%q)", err, out.String())
		}
		if len(resp.InjectSteps) != 1 || resp.InjectSteps[0].SystemMessage == nil {
			t.Fatalf("期望注入 1 条 SystemMessage，实际 %+v", resp)
		}
		if !strings.Contains(resp.InjectSteps[0].SystemMessage.SystemMessage, "big.go") {
			t.Fatalf("启动快照未包含源码索引: %q", resp.InjectSteps[0].SystemMessage.SystemMessage)
		}
	})

	t.Run("PreToolUse 对大文件盲读返回行号改写", func(t *testing.T) {
		payload := fmt.Sprintf(
			`{"hookEventName":"PreToolUse","workspacePaths":[%q],"toolCall":{"id":"1","name":"read_file","args":{"Path":%q}}}`,
			ws, largeFile,
		)
		var out bytes.Buffer
		if code := Run([]string{"pre-tool-use"}, strings.NewReader(payload), &out, cfg); code != 0 {
			t.Fatalf("退出码非 0: %d", code)
		}
		var resp readguard.Output
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("解析输出失败: %v", err)
		}
		if resp.Decision != "allow" || resp.Overwrite["EndLine"] != float64(cfg.ReadGuard.MaxLines) {
			t.Fatalf("期望触发盲读改写，实际 %+v", resp)
		}
	})
}
