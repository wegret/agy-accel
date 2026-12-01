package hook

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/hook/readguard"
	"github.com/wegret/agy-accel/internal/hook/snapshot"
)

// Run 统一处理 Antigravity 生命周期 Hook 事件。
// 任何读取失败、空输入或畸形 JSON 均安全回退为 "{}" 且返回退出码 0，绝不阻塞宿主主循环。
func Run(args []string, stdin io.Reader, stdout io.Writer, cfg config.Config) int {
	raw, err := io.ReadAll(stdin)
	if err != nil {
		writeEmpty(stdout)
		return 0
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		writeEmpty(stdout)
		return 0
	}

	var env Envelope
	if err := json.Unmarshal(trimmed, &env); err != nil {
		writeEmpty(stdout)
		return 0
	}

	eventName := ""
	if len(args) > 0 {
		eventName = normalizeEvent(args[0])
	}
	if eventName == "" {
		eventName = normalizeEvent(env.HookEventName)
	}

	switch eventName {
	case "session-start":
		text := snapshot.Build(env.Cwd, env.WorkspacePaths, 0)
		if strings.TrimSpace(text) == "" {
			writeEmpty(stdout)
			return 0
		}
		writeJSONLine(stdout, InjectOutput{
			InjectSteps: []InjectedStep{
				{
					SystemMessage: &SystemMessagePayload{
						SystemMessage: text,
					},
				},
			},
		})
		return 0

	case "pre-tool-use":
		var in readguard.Input
		if err := json.Unmarshal(trimmed, &in); err != nil {
			writeEmpty(stdout)
			return 0
		}
		if out, handled := evaluateMCPWorkspace(in); handled {
			writeJSONLine(stdout, out)
			return 0
		}
		writeJSONLine(stdout, readguard.Evaluate(cfg.ReadGuard, in))
		return 0

	default:
		writeEmpty(stdout)
		return 0
	}
}

func normalizeEvent(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "session-start", "sessionstart":
		return "session-start"
	case "pre-tool-use", "pretooluse":
		return "pre-tool-use"
	default:
		return ""
	}
}

func writeEmpty(w io.Writer) {
	_, _ = fmt.Fprintln(w, "{}")
}

func writeJSONLine(w io.Writer, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		writeEmpty(w)
		return
	}
	_, _ = fmt.Fprintf(w, "%s\n", data)
}
