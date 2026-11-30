package config

import (
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func mapEnv(values map[string]string) EnvLookup {
	return func(key string) (string, bool) {
		v, ok := values[key]
		return v, ok
	}
}

func TestDefaultValid(t *testing.T) {
	cfg := Default()
	if err := cfg.Validate(); err != nil {
		t.Fatalf("默认配置校验失败: %v", err)
	}
}

func TestLoadMergePriority(t *testing.T) {
	tmp := t.TempDir()
	raw := `{
		"output": { "inlineMaxChars": 8000, "headChars": 5000, "tailChars": 2000 },
		"spill": { "enabled": false, "maxAgeHours": 12 },
		"readGuard": { "maxLines": 120 },
		"exec": { "defaultConcurrency": 6 }
	}`
	if err := os.WriteFile(filepath.Join(tmp, "config.json"), []byte(raw), 0o644); err != nil {
		t.Fatalf("写入测试配置失败: %v", err)
	}

	env := mapEnv(map[string]string{
		"AGY_ACCEL_INLINE_MAX_CHARS":    "10000",
		"AGY_ACCEL_GUARD_BLIND_READ":    "off",
		"AGY_ACCEL_DEFAULT_TIMEOUT_SEC": "60",
	})

	cfg, err := LoadWithEnv(tmp, env)
	if err != nil {
		t.Fatalf("加载配置失败: %v", err)
	}

	if cfg.Output.InlineMaxChars != 10000 {
		t.Errorf("环境变量应覆盖 inlineMaxChars=10000，实际 %d", cfg.Output.InlineMaxChars)
	}
	if cfg.Output.HeadChars != 5000 || cfg.Output.TailChars != 2000 {
		t.Errorf("文件覆盖 head/tail 异常: head=%d tail=%d", cfg.Output.HeadChars, cfg.Output.TailChars)
	}
	if cfg.Spill.Enabled {
		t.Error("文件覆盖 spill.enabled=false 未生效")
	}
	if cfg.Spill.MaxAgeHours != 12 {
		t.Errorf("文件覆盖 spill.maxAgeHours=12 失败，实际 %d", cfg.Spill.MaxAgeHours)
	}
	if cfg.ReadGuard.Enabled {
		t.Error("环境变量 AGY_ACCEL_GUARD_BLIND_READ=off 未生效")
	}
	if cfg.ReadGuard.MaxLines != 120 {
		t.Errorf("文件覆盖 readGuard.maxLines=120 失败，实际 %d", cfg.ReadGuard.MaxLines)
	}
	if cfg.Exec.DefaultConcurrency != 6 || cfg.Exec.DefaultTimeoutSec != 60 {
		t.Errorf("exec 合并异常: %+v", cfg.Exec)
	}
}

func TestLoadRejectsInvalidFileAndEnv(t *testing.T) {
	t.Run("拒绝未知JSON字段", func(t *testing.T) {
		tmp := t.TempDir()
		_ = os.WriteFile(filepath.Join(tmp, "config.json"), []byte(`{"unknownField": 1}`), 0o644)
		if _, err := LoadWithEnv(tmp, mapEnv(nil)); err == nil {
			t.Fatal("期望未知字段返回错误")
		}
	})

	t.Run("拒绝尾部多余JSON内容", func(t *testing.T) {
		tmp := t.TempDir()
		_ = os.WriteFile(filepath.Join(tmp, "config.json"), []byte(`{}{} `), 0o644)
		if _, err := LoadWithEnv(tmp, mapEnv(nil)); err == nil {
			t.Fatal("期望尾部冗余数据返回错误")
		}
	})

	t.Run("拒绝非法整数环境变量", func(t *testing.T) {
		tmp := t.TempDir()
		_, err := LoadWithEnv(tmp, mapEnv(map[string]string{
			"AGY_ACCEL_INLINE_MAX_CHARS": "not-a-number",
		}))
		if err == nil || !strings.Contains(err.Error(), "AGY_ACCEL_INLINE_MAX_CHARS") {
			t.Fatalf("期望返回明确环境变量错误，实际: %v", err)
		}
	})

	t.Run("拒绝非法布尔环境变量", func(t *testing.T) {
		tmp := t.TempDir()
		_, err := LoadWithEnv(tmp, mapEnv(map[string]string{
			"AGY_ACCEL_SPILL_ENABLED": "maybe",
		}))
		if err == nil || !strings.Contains(err.Error(), "AGY_ACCEL_SPILL_ENABLED") {
			t.Fatalf("期望返回明确布尔错误，实际: %v", err)
		}
	})
}

func TestValidateBounds(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*Config)
	}{
		{
			name:   "inlineMaxChars过小",
			mutate: func(c *Config) { c.Output.InlineMaxChars = 128 },
		},
		{
			name:   "headChars为负",
			mutate: func(c *Config) { c.Output.HeadChars = -1 },
		},
		{
			name:   "head与tail相加可能溢出",
			mutate: func(c *Config) { c.Output.HeadChars = math.MaxInt },
		},
		{
			name: "head与tail之和大于等于inlineMaxChars",
			mutate: func(c *Config) {
				c.Output.InlineMaxChars = 4000
				c.Output.HeadChars = 3000
				c.Output.TailChars = 1000
			},
		},
		{
			name:   "spill过期小时为负",
			mutate: func(c *Config) { c.Spill.MaxAgeHours = -1 },
		},
		{
			name:   "盲读字节阈值过小",
			mutate: func(c *Config) { c.ReadGuard.MaxBytes = 512 },
		},
		{
			name:   "盲读行数阈值过小",
			mutate: func(c *Config) { c.ReadGuard.MaxLines = 10 },
		},
		{
			name:   "并发数超出范围",
			mutate: func(c *Config) { c.Exec.DefaultConcurrency = 32 },
		},
		{
			name:   "超时秒数超出范围",
			mutate: func(c *Config) { c.Exec.DefaultTimeoutSec = 0 },
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := Default()
			tc.mutate(&cfg)
			if err := cfg.Validate(); err == nil {
				t.Fatalf("场景 %q 期望校验失败，但返回 nil", tc.name)
			}
		})
	}
}

func TestResolveDataDirPriority(t *testing.T) {
	got := resolveDataDir(mapEnv(map[string]string{
		"AGY_ACCEL_DATA_DIR": "/custom/data",
		"PLUGIN_DATA":        "/plugin/data",
	}))
	if got != "/custom/data" {
		t.Fatalf("期望优先使用 AGY_ACCEL_DATA_DIR，实际 %q", got)
	}

	got = resolveDataDir(mapEnv(map[string]string{
		"PLUGIN_DATA": "/plugin/data",
	}))
	if got != "/plugin/data" {
		t.Fatalf("期望回退使用 PLUGIN_DATA，实际 %q", got)
	}
}

func TestWorkspaceAllowedRootsConfigAndEnv(t *testing.T) {
	tmp := t.TempDir()
	rootA := filepath.Join(tmp, "repo-a")
	rootB := filepath.Join(tmp, "repo-b")
	rootC := filepath.Join(tmp, "repo-c")

	raw := `{"workspace":{"allowedRoots":[` + strconvQuote(rootA) + `]}}`
	if err := os.WriteFile(filepath.Join(tmp, "config.json"), []byte(raw), 0o644); err != nil {
		t.Fatal(err)
	}

	cfg, err := LoadWithEnv(tmp, mapEnv(nil))
	if err != nil {
		t.Fatalf("加载 allowedRoots 失败: %v", err)
	}
	if len(cfg.Workspace.AllowedRoots) != 1 || cfg.Workspace.AllowedRoots[0] != rootA {
		t.Fatalf("JSON allowedRoots 异常: %v", cfg.Workspace.AllowedRoots)
	}

	envVal := strings.Join([]string{rootB, rootC}, string(os.PathListSeparator))
	cfgEnv, err := LoadWithEnv(tmp, mapEnv(map[string]string{
		"AGY_ACCEL_ALLOWED_ROOTS": envVal,
	}))
	if err != nil {
		t.Fatalf("环境变量覆盖 allowedRoots 失败: %v", err)
	}
	if len(cfgEnv.Workspace.AllowedRoots) != 2 || cfgEnv.Workspace.AllowedRoots[0] != rootB || cfgEnv.Workspace.AllowedRoots[1] != rootC {
		t.Fatalf("环境变量 allowedRoots 解析异常: %v", cfgEnv.Workspace.AllowedRoots)
	}

	if _, err := LoadWithEnv(tmp, mapEnv(map[string]string{
		"AGY_ACCEL_ALLOWED_ROOTS": "relative/dir",
	})); err == nil {
		t.Fatal("相对路径 allowedRoots 应被校验拒绝")
	}
}

func strconvQuote(s string) string {
	return `"` + strings.ReplaceAll(strings.ReplaceAll(s, `\`, `\\`), `"`, `\"`) + `"`
}
