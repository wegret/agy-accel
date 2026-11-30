package fsutil

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestWriteFileAtomic(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(dir, "nested", "state.json")

	if err := WriteFileAtomic(target, []byte(`{"v":1}`), 0o600); err != nil {
		t.Fatalf("首次原子写入失败: %v", err)
	}
	if err := WriteFileAtomic(target, []byte(`{"v":2}`), 0o644); err != nil {
		t.Fatalf("覆盖原子写入失败: %v", err)
	}

	got, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("读取写入结果失败: %v", err)
	}
	if string(got) != `{"v":2}` {
		t.Fatalf("期望覆盖内容为 v=2，实际 %q", got)
	}

	if runtime.GOOS != "windows" {
		info, err := os.Stat(target)
		if err != nil {
			t.Fatalf("读取权限失败: %v", err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("覆盖写入应保留原权限 0600，实际 %04o", info.Mode().Perm())
		}
	}

	entries, err := os.ReadDir(filepath.Dir(target))
	if err != nil {
		t.Fatalf("读取目录失败: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("写入完成后不应残留临时文件，当前目录项数: %d", len(entries))
	}
}

func TestIsWithinWorkspace(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "repo")
	sibling := filepath.Join(base, "repo2")
	outside := filepath.Join(base, "secret.txt")

	for _, d := range []string{ws, sibling} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("创建目录失败: %v", err)
		}
	}
	if err := os.WriteFile(outside, []byte("secret"), 0o644); err != nil {
		t.Fatalf("创建外部文件失败: %v", err)
	}

	tests := []struct {
		name   string
		target string
		want   bool
	}{
		{
			name:   "工作区根目录自身",
			target: ws,
			want:   true,
		},
		{
			name:   "工作区内嵌套未创建子路径",
			target: filepath.Join(ws, "a", "b", "c.go"),
			want:   true,
		},
		{
			name:   "通过上级目录逃逸",
			target: filepath.Join(ws, "..", "secret.txt"),
			want:   false,
		},
		{
			name:   "同名目录前缀碰撞必须拒绝",
			target: filepath.Join(sibling, "main.go"),
			want:   false,
		},
		{
			name:   "工作区外部文件",
			target: outside,
			want:   false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsWithinWorkspace(tc.target, []string{ws}, ""); got != tc.want {
				t.Fatalf("target=%q 期望 %v，实际 %v", tc.target, tc.want, got)
			}
		})
	}

	if IsWithinWorkspace(outside, []string{ws}, base) {
		t.Fatal("已有工作区时，工作区外的 cwd 不能授予读取权限")
	}
	if !IsWithinWorkspace(outside, nil, base) {
		t.Fatal("宿主未声明工作区时，应允许使用绝对 cwd")
	}
}

func TestIsWithinWorkspaceRejectsSymlinkEscape(t *testing.T) {
	base := t.TempDir()
	ws := filepath.Join(base, "repo")
	outsideDir := filepath.Join(base, "outside")
	if err := os.MkdirAll(ws, 0o755); err != nil {
		t.Fatalf("创建工作区失败: %v", err)
	}
	if err := os.MkdirAll(outsideDir, 0o755); err != nil {
		t.Fatalf("创建外部目录失败: %v", err)
	}

	linkPath := filepath.Join(ws, "escape")
	if err := os.Symlink(outsideDir, linkPath); err != nil {
		// Windows 非管理员且未开启开发者模式时可能无权创建软链接，直接跳过。
		t.Skipf("当前环境无法创建符号链接: %v", err)
	}

	escaped := filepath.Join(linkPath, "nested", "new.txt")
	if IsWithinWorkspace(escaped, []string{ws}, "") {
		t.Fatalf("符号链接指向工作区外部时必须拒绝放行: %s", escaped)
	}
}

func TestResolveAbsRequiresCwdForRelative(t *testing.T) {
	if _, ok := ResolveAbs("a/b.go", ""); ok {
		t.Fatal("相对路径在缺少 cwd 时必须返回 false")
	}
	cwd := t.TempDir()
	abs, ok := ResolveAbs("a/b.go", cwd)
	if !ok || !IsSubPath(cwd, abs) {
		t.Fatalf("相对路径解析异常: ok=%v abs=%q", ok, abs)
	}
}
