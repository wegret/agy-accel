package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestHookMalformedConfig(t *testing.T) {
	configDir := t.TempDir()
	t.Setenv("AGY_ACCEL_DATA_DIR", configDir)
	if err := os.WriteFile(filepath.Join(configDir, "config.json"), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	workspace := t.TempDir()
	if err := os.WriteFile(filepath.Join(workspace, "go.mod"), []byte("module demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	input, err := json.Marshal(map[string]any{"workspacePaths": []string{workspace}})
	if err != nil {
		t.Fatal(err)
	}

	var stdout, stderr bytes.Buffer
	code := run([]string{"hook", "session-start"}, bytes.NewReader(input), &stdout, &stderr)
	if code != 0 || stdout.String() != "{}\n" || stderr.Len() != 0 {
		t.Fatalf("配置损坏时应安静退出，实际 code=%d stdout=%q stderr=%q", code, stdout.String(), stderr.String())
	}
}

func TestMCPRootFlagRestrictsCwd(t *testing.T) {
	t.Setenv("AGY_ACCEL_DATA_DIR", t.TempDir())
	allowed := t.TempDir()
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(allowed, "ok.txt"), []byte("allowed-body\n"), 0o644)
	_ = os.WriteFile(filepath.Join(outside, "no.txt"), []byte("outside-body\n"), 0o644)

	initReq := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`
	okCall, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      2,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "inspect",
			"arguments": map[string]any{"files": []map[string]string{{"path": "ok.txt"}}},
		},
	})
	badCall, _ := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      3,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      "inspect",
			"arguments": map[string]any{"cwd": outside, "files": []map[string]string{{"path": "no.txt"}}},
		},
	})

	in := initReq + "\n" + string(okCall) + "\n" + string(badCall) + "\n"
	var stdout, stderr bytes.Buffer
	code := run([]string{"mcp", "--root", allowed}, bytes.NewBufferString(in), &stdout, &stderr)
	if code != 0 {
		t.Fatalf("mcp 退出码异常: code=%d stderr=%q", code, stderr.String())
	}
	out := stdout.String()
	if !bytes.Contains(stdout.Bytes(), []byte("allowed-body")) {
		t.Fatalf("--root 目录内文件应放行: %s", out)
	}
	if !bytes.Contains(stdout.Bytes(), []byte("越界 cwd")) {
		t.Fatalf("--root 目录外 cwd 必须拒绝: %s", out)
	}
}
