package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/wegret/agy-accel/internal/config"
)

func TestServeDualFramingAndStringifiedArrayArgs(t *testing.T) {
	ws := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws, "demo.go"), []byte("package demo\n\nfunc Hello() string {\n\treturn \"ok\"\n}\n"), 0o644)

	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	srv := NewServer(cfg)

	t.Run("换行分隔帧完成 initialize、tools/list 与字符串化数组 tools/call", func(t *testing.T) {
		initReq := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","rootPath":%q}}`, ws)
		notif := `{"jsonrpc":"2.0","method":"notifications/initialized"}`
		listReq := `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`
		// 模拟宿主把 queries 数组二次序列化成字符串。
		callReq := `{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"search","arguments":{"queries":"[{\"type\":\"text\",\"pattern\":\"Hello\"}]"}}}`

		input := strings.Join([]string{initReq, notif, listReq, callReq}, "\n") + "\n"
		var out bytes.Buffer
		if err := srv.Serve(context.Background(), strings.NewReader(input), &out); err != nil {
			t.Fatalf("Serve 失败: %v", err)
		}

		lines := strings.Split(strings.TrimSpace(out.String()), "\n")
		if len(lines) != 3 {
			t.Fatalf("通知消息不应回包，期望 3 条响应，实际 %d:\n%s", len(lines), out.String())
		}
		if !strings.Contains(lines[1], `"search"`) || !strings.Contains(lines[1], `"patch"`) {
			t.Fatalf("tools/list 缺少工具声明: %s", lines[1])
		}
		if !strings.Contains(lines[2], "demo.go:3:") || !strings.Contains(lines[2], `"isError":false`) {
			t.Fatalf("tools/call search 未按预期返回: %s", lines[2])
		}
	})

	t.Run("Content-Length 头帧通信与超限保护", func(t *testing.T) {
		pingBody := `{"jsonrpc":"2.0","id":9,"method":"ping"}`
		frame := fmt.Sprintf("Content-Length: %d\r\n\r\n%s", len(pingBody), pingBody)

		var out bytes.Buffer
		if err := srv.Serve(context.Background(), strings.NewReader(frame), &out); err != nil {
			t.Fatalf("Content-Length 帧失败: %v", err)
		}
		if !strings.HasPrefix(out.String(), "Content-Length: ") || !strings.Contains(out.String(), `"id":9`) {
			t.Fatalf("未以 Content-Length 帧回包: %q", out.String())
		}

		// 畸形超大 Content-Length 必须直接拒绝而非分配内存。
		var badOut bytes.Buffer
		err := srv.Serve(context.Background(), strings.NewReader("Content-Length: 999999999\r\n\r\n{}"), &badOut)
		if err == nil {
			t.Fatal("超限 Content-Length 必须返回错误")
		}
	})
}

func TestNormalizeToolArgsAndParseFileURI(t *testing.T) {
	raw := json.RawMessage(`{"edits":"[{\"path\":\"a.go\",\"hunks\":\"[{\\\"target\\\":\\\"a\\\",\\\"replacement\\\":\\\"b\\\"}]\"}]"}`)
	norm, err := NormalizeToolArgs(raw)
	if err != nil {
		t.Fatalf("NormalizeToolArgs 失败: %v", err)
	}
	var decoded struct {
		Edits []struct {
			Path  string `json:"path"`
			Hunks []struct {
				Target string `json:"target"`
			} `json:"hunks"`
		} `json:"edits"`
	}
	if err := json.Unmarshal(norm, &decoded); err != nil || len(decoded.Edits) != 1 || len(decoded.Edits[0].Hunks) != 1 {
		t.Fatalf("嵌套字符串化数组展开失败: err=%v norm=%s", err, norm)
	}

	if got := ParseFileURI("file:///D:/project/agy-accel"); !strings.HasSuffix(filepath.ToSlash(got), "D:/project/agy-accel") {
		t.Fatalf("Windows file URI 解析异常: %q", got)
	}
	if got := ParseFileURI("https://example.com/repo"); got != "" {
		t.Fatalf("非 file:// URI 必须忽略，实际返回 %q", got)
	}
}

func TestSessionWorkspaceDefaultAndOptInAllowlist(t *testing.T) {
	wsAllowed := t.TempDir()
	wsSub := filepath.Join(wsAllowed, "sub")
	wsOutside := t.TempDir()
	_ = os.MkdirAll(wsSub, 0o755)
	_ = os.WriteFile(filepath.Join(wsSub, "ok.txt"), []byte("inside\n"), 0o644)
	outsideFile := filepath.Join(wsOutside, "secret.txt")
	_ = os.WriteFile(outsideFile, []byte("outside\n"), 0o644)

	cfg := config.Default()
	cfg.DataDir = t.TempDir()

	// 1. 默认模式（未配置白名单）：initialize 提供默认目录，但不拦截显式传入的外部 cwd。
	srv := NewServer(cfg)
	initReq := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"rootPath":%q}}`, wsAllowed)
	okCall := fmt.Sprintf(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"inspect","arguments":{"cwd":%q,"files":[{"path":"ok.txt"}]}}}`, wsSub)
	outsideCall := fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"inspect","arguments":{"cwd":%q,"files":[{"path":"secret.txt"}]}}}`, wsOutside)

	var out bytes.Buffer
	if err := srv.Serve(context.Background(), strings.NewReader(initReq+"\n"+okCall+"\n"+outsideCall+"\n"), &out); err != nil {
		t.Fatalf("Serve 失败: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 {
		t.Fatalf("期望 3 行响应，实际 %d:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[1], "inside") || !strings.Contains(lines[1], `"isError":false`) {
		t.Fatalf("会话子目录 cwd 应放行: %s", lines[1])
	}
	if !strings.Contains(lines[2], "outside") || !strings.Contains(lines[2], `"isError":false`) {
		t.Fatalf("未启用白名单时显式外部 cwd 应放行: %s", lines[2])
	}

	// 2. 无工作区会话：相对路径缺省 cwd 报错（不误用进程目录）；但若参数自带绝对路径则自动推断目录放行。
	unbound := NewServer(cfg)
	initEmpty := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	noCwdRelCall := `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"inspect","arguments":{"files":[{"path":"ok.txt"}]}}}`
	noCwdAbsCall := fmt.Sprintf(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"inspect","arguments":{"files":[{"path":%q}]}}}`, outsideFile)
	var out2 bytes.Buffer
	if err := unbound.Serve(context.Background(), strings.NewReader(initEmpty+"\n"+noCwdRelCall+"\n"+noCwdAbsCall+"\n"), &out2); err != nil {
		t.Fatalf("Serve 失败: %v", err)
	}
	lines2 := strings.Split(strings.TrimSpace(out2.String()), "\n")
	if len(lines2) != 3 {
		t.Fatalf("期望 3 行响应，实际 %d:\n%s", len(lines2), out2.String())
	}
	if !strings.Contains(lines2[1], `"isError":true`) || !strings.Contains(lines2[1], "提供 cwd 或绝对路径") {
		t.Fatalf("无工作区且仅传相对路径时必须报错: %s", lines2[1])
	}
	if !strings.Contains(lines2[2], "outside") || !strings.Contains(lines2[2], `"isError":false`) {
		t.Fatalf("无工作区但参数已含绝对路径时应自动推断目录并放行: %s", lines2[2])
	}

	// 3. 显式配置可信 allowedRoots 白名单时：严格仅放行配置根目录及子目录，拦截外部 cwd。
	cfgWithRoots := cfg
	cfgWithRoots.Workspace.AllowedRoots = []string{wsAllowed}
	configured := NewServer(cfgWithRoots)
	var out3 bytes.Buffer
	if err := configured.Serve(context.Background(), strings.NewReader(initEmpty+"\n"+okCall+"\n"+outsideCall+"\n"), &out3); err != nil {
		t.Fatalf("Serve 失败: %v", err)
	}
	lines3 := strings.Split(strings.TrimSpace(out3.String()), "\n")
	if len(lines3) != 3 {
		t.Fatalf("期望 3 行响应，实际 %d:\n%s", len(lines3), out3.String())
	}
	if !strings.Contains(lines3[1], "inside") || !strings.Contains(lines3[1], `"isError":false`) {
		t.Fatalf("白名单根目录内子目录应放行: %s", lines3[1])
	}
	if !strings.Contains(lines3[2], `"isError":true`) || !strings.Contains(lines3[2], "越界 cwd") {
		t.Fatalf("显式配置白名单时，外部 cwd 必须拒绝: %s", lines3[2])
	}
}

func TestMCPRootsListAndChangeNotification(t *testing.T) {
	ws1 := t.TempDir()
	ws2 := t.TempDir()
	_ = os.WriteFile(filepath.Join(ws1, "a.txt"), []byte("from-ws1\n"), 0o644)
	_ = os.WriteFile(filepath.Join(ws2, "b.txt"), []byte("from-ws2\n"), 0o644)

	cfg := config.Default()
	cfg.DataDir = t.TempDir()
	srv := NewServer(cfg)

	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	defer c2sR.Close()
	defer s2cR.Close()

	serveDone := make(chan error, 1)
	go func() {
		defer s2cW.Close()
		serveDone <- srv.Serve(context.Background(), c2sR, s2cW)
	}()

	reader := bufio.NewReader(s2cR)
	writeLine := func(line string) {
		t.Helper()
		if _, err := io.WriteString(c2sW, line+"\n"); err != nil {
			t.Fatalf("写入请求失败: %v", err)
		}
	}
	readLine := func() string {
		t.Helper()
		line, err := reader.ReadString('\n')
		if err != nil {
			t.Fatalf("读取服务端输出失败: %v", err)
		}
		return strings.TrimSpace(line)
	}
	replyRootsList := func(roots []string) {
		t.Helper()
		raw := readLine()
		var req struct {
			ID     string `json:"id"`
			Method string `json:"method"`
		}
		if err := json.Unmarshal([]byte(raw), &req); err != nil || req.Method != "roots/list" || req.ID == "" {
			t.Fatalf("期望服务端请求 roots/list，实际收到: %s", raw)
		}
		entries := make([]map[string]string, 0, len(roots))
		for _, r := range roots {
			entries = append(entries, map[string]string{"uri": toTestFileURI(r)})
		}
		resp, _ := json.Marshal(map[string]any{
			"jsonrpc": "2.0",
			"id":      req.ID,
			"result":  map[string]any{"roots": entries},
		})
		writeLine(string(resp))
	}

	// 1. initialize 声明支持 MCP roots，但不传旧式 rootUri/rootPath。
	writeLine(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{"roots":{"listChanged":true}}}}`)
	if initResp := readLine(); !strings.Contains(initResp, `"protocolVersion":"2025-03-26"`) {
		t.Fatalf("initialize 响应异常: %s", initResp)
	}

	// 2. 发送 notifications/initialized 后应主动拉取 roots/list，缺省 cwd 自动指向 ws1。
	writeLine(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
	replyRootsList([]string{ws1})

	writeLine(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"inspect","arguments":{"files":[{"path":"a.txt"}]}}}`)
	if r := readLine(); !strings.Contains(r, "from-ws1") || !strings.Contains(r, `"isError":false`) {
		t.Fatalf("缺省 cwd 应指向 ws1: %s", r)
	}

	// 3. 触发 notifications/roots/list_changed 切换为 ws2：缺省 cwd 自动切到 ws2，显式跨目录 cwd 也不再被硬拒。
	writeLine(`{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`)
	replyRootsList([]string{ws2})

	writeLine(`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"inspect","arguments":{"files":[{"path":"b.txt"}]}}}`)
	if r := readLine(); !strings.Contains(r, "from-ws2") || !strings.Contains(r, `"isError":false`) {
		t.Fatalf("切换后的缺省 cwd 应指向 ws2: %s", r)
	}
	writeLine(fmt.Sprintf(`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"inspect","arguments":{"cwd":%q,"files":[{"path":"a.txt"}]}}}`, ws1))
	if r := readLine(); !strings.Contains(r, "from-ws1") || !strings.Contains(r, `"isError":false`) {
		t.Fatalf("未启用白名单时显式传入外部 cwd 应放行: %s", r)
	}

	// 4. 宿主清空全部 roots 后，仅传相对路径报错，显式传绝对路径或 cwd 仍可正常执行。
	writeLine(`{"jsonrpc":"2.0","method":"notifications/roots/list_changed"}`)
	replyRootsList(nil)

	writeLine(`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"inspect","arguments":{"files":[{"path":"b.txt"}]}}}`)
	if r := readLine(); !strings.Contains(r, `"isError":true`) || !strings.Contains(r, "提供 cwd 或绝对路径") {
		t.Fatalf("清空 roots 且无路径信息时应提示提供 cwd 或绝对路径: %s", r)
	}
	writeLine(fmt.Sprintf(`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"inspect","arguments":{"cwd":%q,"files":[{"path":"b.txt"}]}}}`, ws2))
	if r := readLine(); !strings.Contains(r, "from-ws2") || !strings.Contains(r, `"isError":false`) {
		t.Fatalf("清空 roots 后显式传入 cwd 应正常放行: %s", r)
	}

	_ = c2sW.Close()
	if err := <-serveDone; err != nil {
		t.Fatalf("Serve 退出异常: %v", err)
	}
}

func toTestFileURI(p string) string {
	slashed := filepath.ToSlash(p)
	if !strings.HasPrefix(slashed, "/") {
		slashed = "/" + slashed
	}
	return (&url.URL{Scheme: "file", Path: slashed}).String()
}
