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

	t.Run("PreToolUse 对 MCP 工具自动注入当前会话 cwd 并拦截越界 cwd", func(t *testing.T) {
		subDir := filepath.Join(ws, "sub")
		outsideDir := t.TempDir()
		_ = os.MkdirAll(subDir, 0o755)

		// 1. 模型未传 cwd：透明注入当前会话 workspacePaths[0]，决策保持 ask 不绕过权限审查。
		pMissing := fmt.Sprintf(
			`{"hookEventName":"PreToolUse","workspacePaths":[%q],"toolCall":{"id":"2","name":"mcp_agy-accel_accel_search","args":{"queries":[{"type":"text","pattern":"foo"}]}}}`,
			ws,
		)
		var out bytes.Buffer
		if code := Run([]string{"pre-tool-use"}, strings.NewReader(pMissing), &out, cfg); code != 0 {
			t.Fatalf("退出码非 0: %d", code)
		}
		var resp readguard.Output
		if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
			t.Fatalf("解析输出失败: %v", err)
		}
		if resp.Decision != "ask" || resp.Overwrite["cwd"] != ws {
			t.Fatalf("期望 decision=ask 且 overwrite.cwd=%q，实际 %+v", ws, resp)
		}

		// 2. 相对路径 cwd：自动解析为工作区内绝对路径。
		pRel := fmt.Sprintf(
			`{"hookEventName":"PreToolUse","workspacePaths":[%q],"toolCall":{"id":"3","name":"mcp_agy-accel-bench_accel_patch","args":{"cwd":"sub"}}}`,
			ws,
		)
		out.Reset()
		Run([]string{"pre-tool-use"}, strings.NewReader(pRel), &out, cfg)
		resp = readguard.Output{}
		_ = json.Unmarshal(out.Bytes(), &resp)
		if resp.Decision != "ask" || resp.Overwrite["cwd"] != subDir {
			t.Fatalf("相对 cwd 应解析为 %q，实际 %+v", subDir, resp)
		}

		// 3. 外部绝对路径 cwd：不做硬拦截（权限交还宿主），且不改写参数。
		pOutside := fmt.Sprintf(
			`{"hookEventName":"PreToolUse","workspacePaths":[%q],"toolCall":{"id":"4","name":"mcp_agy-accel_accel_exec","args":{"cwd":%q}}}`,
			ws, outsideDir,
		)
		out.Reset()
		Run([]string{"pre-tool-use"}, strings.NewReader(pOutside), &out, cfg)
		resp = readguard.Output{}
		_ = json.Unmarshal(out.Bytes(), &resp)
		if resp.Decision != "ask" || len(resp.Overwrite) != 0 {
			t.Fatalf("外部绝对 cwd 应交由宿主处理且不改写，实际 %+v", resp)
		}

		// 4. 非本插件 MCP 工具不受干预。
		pOther := fmt.Sprintf(
			`{"hookEventName":"PreToolUse","workspacePaths":[%q],"toolCall":{"id":"5","name":"mcp_other_server_search","args":{}}}`,
			ws,
		)
		out.Reset()
		Run([]string{"pre-tool-use"}, strings.NewReader(pOther), &out, cfg)
		resp = readguard.Output{}
		_ = json.Unmarshal(out.Bytes(), &resp)
		if resp.Decision != "ask" || len(resp.Overwrite) != 0 {
			t.Fatalf("非本插件工具不应改写，实际 %+v", resp)
		}
	})
}
