package snapshot

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestBuildGoWorkspaceSnapshot(t *testing.T) {
	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "go.mod"), "module example.com/demo\n\ngo 1.24\n")
	mustWrite(t, filepath.Join(root, "internal", "core", "pruner", "pruner.go"), "package pruner\n\nfunc Run() {}\n")
	mustWrite(t, filepath.Join(root, "internal", "core", "pruner", "pruner_test.go"), "package pruner\n")
	mustWrite(t, filepath.Join(root, "node_modules", "ignored.js"), "console.log(1)\n")
	mustWrite(t, filepath.Join(root, "docs", "guide.go"), "package docs\n")

	out := Build("", []string{root}, 0)
	for _, want := range []string{
		"工程清单: go.mod",
		"推荐测试命令: go test ./...",
		"internal/core/pruner/pruner.go(3L)",
		"internal/core/pruner/pruner_test.go(1L)",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("快照缺少 %q:\n%s", want, out)
		}
	}
	for _, forbidden := range []string{"node_modules", "docs/guide.go"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("快照不应包含忽略目录项 %q:\n%s", forbidden, out)
		}
	}
}

func TestBuildDetectTestCommands(t *testing.T) {
	t.Run("package.json 提取自定义测试脚本", func(t *testing.T) {
		root := t.TempDir()
		mustWrite(t, filepath.Join(root, "package.json"), `{"scripts":{"test":"vitest run"}}`)
		out := Build(root, nil, 0)
		if !strings.Contains(out, "推荐测试命令: npm test (vitest run)") {
			t.Fatalf("未识别 package.json 测试命令:\n%s", out)
		}
	})

	t.Run("pyproject.toml 包含 pytest 时优先推荐 pytest", func(t *testing.T) {
		root := t.TempDir()
		mustWrite(t, filepath.Join(root, "pyproject.toml"), "[tool.pytest.ini_options]\naddopts = '-q'\n")
		out := Build(root, nil, 0)
		if !strings.Contains(out, "推荐测试命令: pytest") {
			t.Fatalf("未识别 pytest 测试命令:\n%s", out)
		}
	})
}

func TestBuildEmptyAndMaxChars(t *testing.T) {
	if got := Build("", nil, 0); got != "" {
		t.Fatalf("无工作区时应返回空串，实际 %q", got)
	}
	if got := Build(t.TempDir(), nil, 0); got != "" {
		t.Fatalf("空目录应返回空串，实际 %q", got)
	}

	root := t.TempDir()
	mustWrite(t, filepath.Join(root, "go.mod"), "module demo\n")
	for i := 0; i < 20; i++ {
		name := filepath.Join(root, "pkg", "file_"+string(rune('a'+i))+".go")
		mustWrite(t, name, "package pkg\n")
	}

	out := Build(root, nil, 160)
	if utf8.RuneCountInString(out) > 160 {
		t.Fatalf("输出码点数超过 160 上限: 实际 %d", utf8.RuneCountInString(out))
	}
}

func TestBuildIgnoresExternalSourceAndManifestLinks(t *testing.T) {
	root, outside := t.TempDir(), t.TempDir()
	source := filepath.Join(outside, "outside.py")
	manifest := filepath.Join(outside, "package.json")
	mustWrite(t, source, "a\nb\n")
	mustWrite(t, manifest, "{\"scripts\":{\"test\":\"outside-marker\"}}")
	for name, target := range map[string]string{"linked.py": source, "package.json": manifest} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("当前环境无法创建符号链接: %v", err)
		}
	}
	out := Build("", []string{root}, 0)
	if strings.Contains(out, "linked.py(2L)") || strings.Contains(out, "推荐测试命令") {
		t.Fatalf("快照使用了工作区外文件的内容:\n%s", out)
	}
}

func mustWrite(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatalf("写入文件失败: %v", err)
	}
}
