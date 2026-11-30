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
