package fsutil

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// ResolveAbs 将路径归一化为绝对路径；相对路径在缺少 cwd 时返回 false，避免隐式依赖进程当前目录。
func ResolveAbs(rawPath, cwd string) (string, bool) {
	p := strings.TrimSpace(rawPath)
	if p == "" {
		return "", false
	}
	if !filepath.IsAbs(p) {
		trimmedCwd := strings.TrimSpace(cwd)
		if !filepath.IsAbs(trimmedCwd) {
			return "", false
		}
		p = filepath.Join(trimmedCwd, p)
	}
	absPath, err := filepath.Abs(p)
	if err != nil {
		return "", false
	}
	return filepath.Clean(absPath), true
}

// IsWithinWorkspace 校验目标是否位于声明的工作区内；宿主未声明工作区时才使用 cwd。
func IsWithinWorkspace(absTarget string, workspacePaths []string, cwd string) bool {
	_, _, ok := ResolveWorkspaceTarget(absTarget, workspacePaths, cwd)
	return ok
}

// ResolveWorkspaceTarget 返回实际工作区与目标的相对路径，供调用者在 os.Root 内打开文件。
func ResolveWorkspaceTarget(absTarget string, workspacePaths []string, cwd string) (root, relative string, ok bool) {
	if !filepath.IsAbs(absTarget) {
		return "", "", false
	}
	if len(workspacePaths) == 0 {
		workspacePaths = []string{cwd}
	}
	cleanTarget := filepath.Clean(absTarget)
	for _, candidate := range workspacePaths {
		candidate = strings.TrimSpace(candidate)
		if !filepath.IsAbs(candidate) || !IsSubPath(candidate, cleanTarget) {
			continue
		}
		realRoot, err := filepath.EvalSymlinks(candidate)
		if err != nil {
			continue
		}
		realTarget, resolved := resolveWorkspacePath(cleanTarget)
		if !resolved || !IsSubPath(realRoot, realTarget) {
			continue
		}
		if rel, err := filepath.Rel(realRoot, realTarget); err == nil {
			return realRoot, rel, true
		}
	}
	return "", "", false
}

// IsSubPath 判断 target 是否等于 root 或位于 root 目录树内部。
func IsSubPath(root, target string) bool {
	r := filepath.Clean(root)
	t := filepath.Clean(target)
	if runtime.GOOS == "windows" {
		r = strings.ToLower(r)
		t = strings.ToLower(t)
	}
	rel, err := filepath.Rel(r, t)
	if err != nil {
		return false
	}
	if rel == "." {
		return true
	}
	if rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return false
	}
	return true
}

// 对尚未创建的尾部逐层回退；已有链接解析失败时保持拒绝。
func resolveWorkspacePath(path string) (string, bool) {
	if _, err := os.Lstat(path); err == nil {
		resolved, err := filepath.EvalSymlinks(path)
		return resolved, err == nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	parent := filepath.Dir(path)
	if parent == path {
		return "", false
	}
	resolved, ok := resolveWorkspacePath(parent)
	if !ok {
		return "", false
	}
	return filepath.Join(resolved, filepath.Base(path)), true
}
