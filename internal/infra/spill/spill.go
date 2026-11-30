package spill

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/infra/fsutil"
)

// 仅清理本模块生成的带专用前缀与哈希指纹的落盘文件，避免误删用户在同目录手动放置的 .txt。
var managedSpillFileRe = regexp.MustCompile(`^agy-spill-[A-Za-z0-9_-]+-[0-9]+-[0-9a-f]{12}\.txt$`)

type Store struct {
	dir     string
	enabled bool
	maxAge  time.Duration // <= 0 表示不自动过期清理
	now     func() time.Time
}

// NewStore 按数据目录与 SpillConfig 构造落盘缓存管理器；目录固定为 <dataDir>/spill。
func NewStore(dataDir string, cfg config.SpillConfig) *Store {
	base := strings.TrimSpace(dataDir)
	if base == "" {
		base = filepath.Join(os.TempDir(), "agy-accel-data")
	}
	spillDir := filepath.Join(base, "spill")
	if absDir, err := filepath.Abs(spillDir); err == nil {
		spillDir = absDir
	}

	var maxAge time.Duration
	if cfg.MaxAgeHours > 0 {
		maxAge = time.Duration(cfg.MaxAgeHours) * time.Hour
	}

	return &Store{
		dir:     spillDir,
		enabled: cfg.Enabled,
		maxAge:  maxAge,
		now:     time.Now,
	}
}

func (s *Store) Dir() string {
	if s == nil {
		return ""
	}
	return s.dir
}

func (s *Store) Enabled() bool {
	return s != nil && s.enabled
}

// Save 将完整内容原子写入 <dir>/<category>-<unixMilli>-<shortSHA256>.txt 并返回绝对路径。
// 未启用落盘时直接返回 ("", nil)，避免调用方重复判断开关。
func (s *Store) Save(category, content string) (string, error) {
	if s == nil || !s.enabled {
		return "", nil
	}
	dir := strings.TrimSpace(s.dir)
	if dir == "" {
		return "", errors.New("spill 目录不能为空")
	}

	safeCategory := sanitizeCategory(category)
	sum := sha256.Sum256([]byte(content))
	shortHash := hex.EncodeToString(sum[:6])
	fileName := fmt.Sprintf("agy-spill-%s-%d-%s.txt", safeCategory, s.now().UnixMilli(), shortHash)
	fullPath := filepath.Join(dir, fileName)

	if err := fsutil.WriteFileAtomic(fullPath, []byte(content), 0o644); err != nil {
		return "", fmt.Errorf("写入落盘文件失败: %w", err)
	}

	if absPath, err := filepath.Abs(fullPath); err == nil {
		fullPath = absPath
	}
	if s.maxAge > 0 {
		s.cleanupExpired(dir, fileName)
	}
	return fullPath, nil
}

func (s *Store) cleanupExpired(dir, keepFileName string) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return
	}
	now := s.now()
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		name := entry.Name()
		if name == keepFileName || !managedSpillFileRe.MatchString(name) {
			continue
		}
		info, err := entry.Info()
		if err != nil {
			continue
		}
		if now.Sub(info.ModTime()) > s.maxAge {
			_ = os.Remove(filepath.Join(dir, name))
		}
	}
}

// sanitizeCategory 将分类名清洗为安全文件名前缀，杜绝路径分隔符或穿越字符。
func sanitizeCategory(category string) string {
	trimmed := strings.TrimSpace(category)
	if trimmed == "" {
		return "output"
	}
	var b strings.Builder
	b.Grow(len(trimmed))
	lastDash := false
	for _, r := range trimmed {
		isSafe := (r >= 'a' && r <= 'z') ||
			(r >= 'A' && r <= 'Z') ||
			(r >= '0' && r <= '9') ||
			r == '_' || r == '-'
		if isSafe {
			b.WriteRune(r)
			lastDash = false
		} else if !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	res := strings.Trim(b.String(), "-")
	if res == "" {
		return "output"
	}
	return res
}
