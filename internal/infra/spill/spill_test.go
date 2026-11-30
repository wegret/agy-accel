package spill

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/wegret/agy-accel/internal/config"
)

func TestStoreSaveDisabledAndSanitize(t *testing.T) {
	base := t.TempDir()

	disabled := NewStore(base, config.SpillConfig{Enabled: false, MaxAgeHours: 24})
	p, err := disabled.Save("search", "hello")
	if err != nil || p != "" {
		t.Fatalf("关闭开关时应返回空路径且无错，实际 path=%q err=%v", p, err)
	}

	store := NewStore(base, config.SpillConfig{Enabled: true, MaxAgeHours: 0})
	saved, err := store.Save("../weird/cat name!", "full-payload")
	if err != nil {
		t.Fatalf("落盘写入失败: %v", err)
	}
	if filepath.Dir(saved) != store.Dir() {
		t.Fatalf("路径清洗失效，逃逸出 spill 目录: %s", saved)
	}
	if !strings.HasPrefix(filepath.Base(saved), "agy-spill-weird-cat-name-") {
		t.Fatalf("分类前缀未按预期清洗: %s", filepath.Base(saved))
	}
	got, err := os.ReadFile(saved)
	if err != nil || string(got) != "full-payload" {
		t.Fatalf("落盘内容不一致: got=%q err=%v", got, err)
	}
}

func TestStoreCleanupExpired(t *testing.T) {
	base := t.TempDir()
	store := NewStore(base, config.SpillConfig{Enabled: true, MaxAgeHours: 1})

	if err := os.MkdirAll(store.Dir(), 0o755); err != nil {
		t.Fatalf("创建目录失败: %v", err)
	}
	oldManaged := filepath.Join(store.Dir(), "agy-spill-exec-1700000000000-0123456789ab.txt")
	manualTxt := filepath.Join(store.Dir(), "manual-note.txt")
	freshManaged := filepath.Join(store.Dir(), "agy-spill-exec-1799999999999-abcdef012345.txt")
	for _, f := range []string{oldManaged, manualTxt, freshManaged} {
		_ = os.WriteFile(f, []byte("x"), 0o644)
	}
	expiredAt := time.Now().Add(-2 * time.Hour)
	_ = os.Chtimes(oldManaged, expiredAt, expiredAt)
	_ = os.Chtimes(manualTxt, expiredAt, expiredAt)

	saved, err := store.Save("exec", "new-output")
	if err != nil {
		t.Fatalf("写入失败: %v", err)
	}

	if _, err := os.Stat(oldManaged); !os.IsNotExist(err) {
		t.Fatalf("过期的模块落盘文件未被清理: %v", err)
	}
	for _, mustKeep := range []string{manualTxt, freshManaged, saved} {
		if _, err := os.Stat(mustKeep); err != nil {
			t.Fatalf("不应清理文件 %s: %v", mustKeep, err)
		}
	}
}
