package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type EnvLookup func(key string) (string, bool)

type OutputConfig struct {
	InlineMaxChars int `json:"inlineMaxChars"` // 按 Unicode 码点计
	HeadChars      int `json:"headChars"`
	TailChars      int `json:"tailChars"`
}

func (c OutputConfig) Validate() error {
	if c.InlineMaxChars < 256 {
		return fmt.Errorf("output.inlineMaxChars (%d) 不能小于 256", c.InlineMaxChars)
	}
	if c.HeadChars < 0 || c.TailChars < 0 {
		return errors.New("output.headChars 与 output.tailChars 不能为负数")
	}
	if c.HeadChars >= c.InlineMaxChars-c.TailChars {
		return fmt.Errorf(
			"output.headChars (%d) + output.tailChars (%d) 必须小于 output.inlineMaxChars (%d)",
			c.HeadChars, c.TailChars, c.InlineMaxChars,
		)
	}
	return nil
}

type SpillConfig struct {
	Enabled     bool `json:"enabled"`
	MaxAgeHours int  `json:"maxAgeHours"` // 0 表示不自动过期
}

func (c SpillConfig) Validate() error {
	if c.MaxAgeHours < 0 {
		return fmt.Errorf("spill.maxAgeHours (%d) 不能为负数", c.MaxAgeHours)
	}
	return nil
}

type ReadGuardConfig struct {
	Enabled  bool `json:"enabled"`
	MaxBytes int  `json:"maxBytes"`
	MaxLines int  `json:"maxLines"`
}

func (c ReadGuardConfig) Validate() error {
	if c.MaxBytes < 1024 {
		return fmt.Errorf("readGuard.maxBytes (%d) 不能小于 1024", c.MaxBytes)
	}
	if c.MaxLines < 20 {
		return fmt.Errorf("readGuard.maxLines (%d) 不能小于 20", c.MaxLines)
	}
	return nil
}

type ExecConfig struct {
	DefaultConcurrency int `json:"defaultConcurrency"`
	DefaultTimeoutSec  int `json:"defaultTimeoutSec"`
}

func (c ExecConfig) Validate() error {
	if c.DefaultConcurrency < 1 || c.DefaultConcurrency > 16 {
		return fmt.Errorf("exec.defaultConcurrency (%d) 必须在 1..16 之间", c.DefaultConcurrency)
	}
	if c.DefaultTimeoutSec < 1 || c.DefaultTimeoutSec > 300 {
		return fmt.Errorf("exec.defaultTimeoutSec (%d) 必须在 1..300 之间", c.DefaultTimeoutSec)
	}
	return nil
}

type WorkspaceConfig struct {
	AllowedRoots []string `json:"allowedRoots,omitempty"`
}

func (c WorkspaceConfig) Validate() error {
	for i, root := range c.AllowedRoots {
		trimmed := strings.TrimSpace(root)
		if trimmed == "" {
			return fmt.Errorf("workspace.allowedRoots[%d] 不能为空", i)
		}
		if !filepath.IsAbs(trimmed) {
			return fmt.Errorf("workspace.allowedRoots[%d] (%q) 必须为绝对路径", i, root)
		}
	}
	return nil
}

type Config struct {
	Output    OutputConfig    `json:"output"`
	Spill     SpillConfig     `json:"spill"`
	ReadGuard ReadGuardConfig `json:"readGuard"`
	Exec      ExecConfig      `json:"exec"`
	Workspace WorkspaceConfig `json:"workspace"`

	DataDir string `json:"-"` // 运行时解析目录，不序列化到配置文件
}

func Default() Config {
	return Config{
		Output: OutputConfig{
			InlineMaxChars: 9600,
			HeadChars:      6800,
			TailChars:      2400,
		},
		Spill: SpillConfig{
			Enabled:     true,
			MaxAgeHours: 24,
		},
		ReadGuard: ReadGuardConfig{
			Enabled:  true,
			MaxBytes: 24576,
			MaxLines: 160,
		},
		Exec: ExecConfig{
			DefaultConcurrency: 4,
			DefaultTimeoutSec:  45,
		},
	}
}

func (c Config) Validate() error {
	if err := c.Output.Validate(); err != nil {
		return err
	}
	if err := c.Spill.Validate(); err != nil {
		return err
	}
	if err := c.ReadGuard.Validate(); err != nil {
		return err
	}
	if err := c.Exec.Validate(); err != nil {
		return err
	}
	if err := c.Workspace.Validate(); err != nil {
		return err
	}
	return nil
}

func ResolveDataDir() string {
	return resolveDataDir(os.LookupEnv)
}

func resolveDataDir(lookup EnvLookup) string {
	if d := lookupTrimmed(lookup, "AGY_ACCEL_DATA_DIR"); d != "" {
		return d
	}
	if d := lookupTrimmed(lookup, "PLUGIN_DATA"); d != "" {
		return d
	}
	home, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(home) == "" {
		return filepath.Join(os.TempDir(), "agy-accel-data")
	}
	return filepath.Join(home, ".gemini", "antigravity", "plugin-data", "agy-accel")
}

func Load(dataDir string) (Config, error) {
	return LoadWithEnv(dataDir, os.LookupEnv)
}

func LoadWithEnv(dataDir string, lookup EnvLookup) (Config, error) {
	if lookup == nil {
		lookup = os.LookupEnv
	}

	cfg := Default()
	if strings.TrimSpace(dataDir) == "" {
		dataDir = resolveDataDir(lookup)
	}
	cfg.DataDir = dataDir

	cfgPath := filepath.Join(dataDir, "config.json")
	raw, err := os.ReadFile(cfgPath)
	if err == nil {
		if len(bytes.TrimSpace(raw)) > 0 {
			if err := mergeJSON(&cfg, raw); err != nil {
				return cfg, fmt.Errorf("解析配置文件 %s 失败: %w", cfgPath, err)
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return cfg, fmt.Errorf("读取配置文件 %s 失败: %w", cfgPath, err)
	}

	if err := applyEnvOverrides(&cfg, lookup); err != nil {
		return cfg, err
	}
	if err := cfg.Validate(); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// 使用指针区分“未在 JSON 中提供”与“显式设置为 0/false/空数组”。
type configOverlay struct {
	Output    *outputOverlay    `json:"output"`
	Spill     *spillOverlay     `json:"spill"`
	ReadGuard *readGuardOverlay `json:"readGuard"`
	Exec      *execOverlay      `json:"exec"`
	Workspace *workspaceOverlay `json:"workspace"`
}

type outputOverlay struct {
	InlineMaxChars *int `json:"inlineMaxChars"`
	HeadChars      *int `json:"headChars"`
	TailChars      *int `json:"tailChars"`
}

type spillOverlay struct {
	Enabled     *bool `json:"enabled"`
	MaxAgeHours *int  `json:"maxAgeHours"`
}

type readGuardOverlay struct {
	Enabled  *bool `json:"enabled"`
	MaxBytes *int  `json:"maxBytes"`
	MaxLines *int  `json:"maxLines"`
}

type execOverlay struct {
	DefaultConcurrency *int `json:"defaultConcurrency"`
	DefaultTimeoutSec  *int `json:"defaultTimeoutSec"`
}

type workspaceOverlay struct {
	AllowedRoots *[]string `json:"allowedRoots"`
}

func mergeJSON(cfg *Config, raw []byte) error {
	var ov configOverlay
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ov); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); err != io.EOF {
		return errors.New("配置文件包含多余的尾部数据")
	}

	if ov.Output != nil {
		applyIntPtr(&cfg.Output.InlineMaxChars, ov.Output.InlineMaxChars)
		applyIntPtr(&cfg.Output.HeadChars, ov.Output.HeadChars)
		applyIntPtr(&cfg.Output.TailChars, ov.Output.TailChars)
	}
	if ov.Spill != nil {
		applyBoolPtr(&cfg.Spill.Enabled, ov.Spill.Enabled)
		applyIntPtr(&cfg.Spill.MaxAgeHours, ov.Spill.MaxAgeHours)
	}
	if ov.ReadGuard != nil {
		applyBoolPtr(&cfg.ReadGuard.Enabled, ov.ReadGuard.Enabled)
		applyIntPtr(&cfg.ReadGuard.MaxBytes, ov.ReadGuard.MaxBytes)
		applyIntPtr(&cfg.ReadGuard.MaxLines, ov.ReadGuard.MaxLines)
	}
	if ov.Exec != nil {
		applyIntPtr(&cfg.Exec.DefaultConcurrency, ov.Exec.DefaultConcurrency)
		applyIntPtr(&cfg.Exec.DefaultTimeoutSec, ov.Exec.DefaultTimeoutSec)
	}
	if ov.Workspace != nil && ov.Workspace.AllowedRoots != nil {
		roots := make([]string, 0, len(*ov.Workspace.AllowedRoots))
		for _, r := range *ov.Workspace.AllowedRoots {
			trimmed := strings.TrimSpace(r)
			if trimmed == "" {
				roots = append(roots, "")
				continue
			}
			roots = append(roots, filepath.Clean(trimmed))
		}
		cfg.Workspace.AllowedRoots = roots
	}
	return nil
}

func applyEnvOverrides(cfg *Config, lookup EnvLookup) error {
	intBindings := []struct {
		key string
		dst *int
	}{
		{"AGY_ACCEL_INLINE_MAX_CHARS", &cfg.Output.InlineMaxChars},
		{"AGY_ACCEL_HEAD_CHARS", &cfg.Output.HeadChars},
		{"AGY_ACCEL_TAIL_CHARS", &cfg.Output.TailChars},
		{"AGY_ACCEL_SPILL_MAX_AGE_HOURS", &cfg.Spill.MaxAgeHours},
		{"AGY_ACCEL_GUARD_MAX_BYTES", &cfg.ReadGuard.MaxBytes},
		{"AGY_ACCEL_GUARD_MAX_LINES", &cfg.ReadGuard.MaxLines},
		{"AGY_ACCEL_DEFAULT_CONCURRENCY", &cfg.Exec.DefaultConcurrency},
		{"AGY_ACCEL_DEFAULT_TIMEOUT_SEC", &cfg.Exec.DefaultTimeoutSec},
	}
	for _, b := range intBindings {
		if err := readIntEnv(lookup, b.key, b.dst); err != nil {
			return err
		}
	}

	boolBindings := []struct {
		key string
		dst *bool
	}{
		{"AGY_ACCEL_SPILL_ENABLED", &cfg.Spill.Enabled},
		{"AGY_ACCEL_GUARD_BLIND_READ", &cfg.ReadGuard.Enabled},
	}
	for _, b := range boolBindings {
		if err := readBoolEnv(lookup, b.key, b.dst); err != nil {
			return err
		}
	}
	if err := readPathListEnv(lookup, "AGY_ACCEL_ALLOWED_ROOTS", &cfg.Workspace.AllowedRoots); err != nil {
		return err
	}
	return nil
}

func readPathListEnv(lookup EnvLookup, key string, dst *[]string) error {
	raw := lookupTrimmed(lookup, key)
	if raw == "" {
		return nil
	}
	parts := filepath.SplitList(raw)
	roots := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			roots = append(roots, filepath.Clean(trimmed))
		}
	}
	if len(roots) == 0 {
		return fmt.Errorf("环境变量 %s=%q 未包含有效路径", key, raw)
	}
	*dst = roots
	return nil
}

func readIntEnv(lookup EnvLookup, key string, dst *int) error {
	raw := lookupTrimmed(lookup, key)
	if raw == "" {
		return nil
	}
	n, err := strconv.Atoi(raw)
	if err != nil {
		return fmt.Errorf("环境变量 %s=%q 不是合法整数: %w", key, raw, err)
	}
	*dst = n
	return nil
}

func readBoolEnv(lookup EnvLookup, key string, dst *bool) error {
	raw := strings.ToLower(lookupTrimmed(lookup, key))
	if raw == "" {
		return nil
	}
	switch raw {
	case "1", "true", "yes", "on":
		*dst = true
	case "0", "false", "no", "off":
		*dst = false
	default:
		return fmt.Errorf("环境变量 %s=%q 不是合法布尔值（允许 1/0/true/false/yes/no/on/off）", key, raw)
	}
	return nil
}

func lookupTrimmed(lookup EnvLookup, key string) string {
	v, ok := lookup(key)
	if !ok {
		return ""
	}
	return strings.TrimSpace(v)
}

func applyIntPtr(dst, src *int) {
	if src != nil {
		*dst = *src
	}
}

func applyBoolPtr(dst, src *bool) {
	if src != nil {
		*dst = *src
	}
}
