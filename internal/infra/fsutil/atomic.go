package fsutil

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// WriteFileAtomic 通过同目录临时文件 + Sync + Rename 保证替换原子性；
// 若目标已存在则保留其原有权限位，perm 为 0 时默认使用 0644。
func WriteFileAtomic(path string, data []byte, perm os.FileMode) error {
	if strings.TrimSpace(path) == "" {
		return errors.New("目标文件路径不能为空")
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("创建父目录 %s 失败: %w", dir, err)
	}

	targetPerm := perm
	if info, err := os.Stat(path); err == nil {
		targetPerm = info.Mode().Perm()
	} else if targetPerm == 0 {
		targetPerm = 0o644
	}

	// 同目录创建临时文件以保证位于同一文件系统挂载点，避免跨分区 Rename 失败。
	tmpFile, err := os.CreateTemp(dir, filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("创建临时文件失败: %w", err)
	}
	tmpPath := tmpFile.Name()

	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()

	if _, err := tmpFile.Write(data); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("写入临时文件失败: %w", err)
	}
	if err := tmpFile.Sync(); err != nil {
		_ = tmpFile.Close()
		return fmt.Errorf("同步临时文件失败: %w", err)
	}
	if err := tmpFile.Close(); err != nil {
		return fmt.Errorf("关闭临时文件失败: %w", err)
	}
	if err := os.Chmod(tmpPath, targetPerm); err != nil {
		return fmt.Errorf("设置临时文件权限失败: %w", err)
	}
	if err := renameWithRetry(tmpPath, path); err != nil {
		return fmt.Errorf("原子替换目标文件 %s 失败: %w", path, err)
	}

	cleanup = false
	return nil
}

// renameWithRetry 在 Windows 下为杀软扫描或短时文件句柄占用提供短暂退避重试。
func renameWithRetry(src, dst string) error {
	backoffs := []time.Duration{15 * time.Millisecond, 45 * time.Millisecond}
	var lastErr error
	for attempt := 0; attempt <= len(backoffs); attempt++ {
		if err := os.Rename(src, dst); err == nil {
			return nil
		} else {
			lastErr = err
		}
		if runtime.GOOS != "windows" || attempt == len(backoffs) {
			break
		}
		time.Sleep(backoffs[attempt])
	}
	return lastErr
}
