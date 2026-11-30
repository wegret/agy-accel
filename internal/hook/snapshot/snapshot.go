package snapshot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/wegret/agy-accel/internal/core/pruner"
	"github.com/wegret/agy-accel/internal/infra/proc"
)

const (
	defaultMaxChars       = 1800
	maxTopEntries         = 24
	maxScanDepth          = 4
	maxSourceMapFiles     = 22
	maxTestMapFiles       = 10
	maxCountFileSizeBytes = 2 * 1024 * 1024
	maxGitStatusLines     = 10
	gitCommandTimeout     = 1200 * time.Millisecond
)

var ignoredDirs = map[string]struct{}{
	".git":         {},
	".github":      {},
	".vscode":      {},
	".idea":        {},
	"node_modules": {},
	"vendor":       {},
	"dist":         {},
	"build":        {},
	"bin":          {},
	"target":       {},
	"__pycache__":  {},
	".venv":        {},
	"venv":         {},
	"coverage":     {},
}

var nonCoreDirs = map[string]struct{}{
	"docs":       {},
	"doc":        {},
	"assets":     {},
	"examples":   {},
	"benchmarks": {},
}

var codeExts = map[string]struct{}{
	".go": {}, ".py": {}, ".js": {}, ".cjs": {}, ".mjs": {},
	".ts": {}, ".tsx": {}, ".jsx": {}, ".rs": {}, ".java": {},
	".c": {}, ".cc": {}, ".cpp": {}, ".h": {}, ".hpp": {}, ".cs": {},
}

var knownManifests = []string{
	"go.mod",
	"package.json",
	"Cargo.toml",
	"pyproject.toml",
	"setup.py",
	"Makefile",
}

// Build 生成精简工作区启动快照，并按 maxChars 裁剪输出（<=0 时使用默认 1800 码点）。
// 优先选用 workspacePaths[0]，其次回退 cwd；目录无效或为空时返回空字符串。
func Build(cwd string, workspacePaths []string, maxChars int) string {
	root := selectWorkspaceRoot(cwd, workspacePaths)
	if root == "" {
		return ""
	}

	workspace, err := os.OpenRoot(root)
	if err != nil {
		return ""
	}
	defer workspace.Close()
	dirEntries, err := fs.ReadDir(workspace.FS(), ".")
	if err != nil || len(dirEntries) == 0 {
		return ""
	}

	if maxChars <= 0 {
		maxChars = defaultMaxChars
	}

	topItems, manifests, entrySet, hasGit := scanTopLevel(dirEntries)
	testCmd := detectTestCommand(workspace, entrySet)
	srcFiles, testFiles := scanSourceMap(workspace)

	var statusText, logText string
	if hasGit {
		// 并发查询只读 Git 状态与最近提交，缩短 Windows 下 SessionStart 冷启动耗时。
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			statusText = readGitStatus(root)
		}()
		go func() {
			defer wg.Done()
			logText = readGitLog(root)
		}()
		wg.Wait()
	}

	var b strings.Builder
	fmt.Fprintf(&b, "[工作区启动快照] 根目录: %s\n", root)

	if len(manifests) > 0 {
		fmt.Fprintf(&b, "工程清单: %s\n", strings.Join(manifests, ", "))
	}
	if testCmd != "" {
		fmt.Fprintf(&b, "推荐测试命令: %s\n", testCmd)
	}
	if len(topItems) > 0 {
		b.WriteString("顶层目录: ")
		b.WriteString(strings.Join(topItems, ", "))
		b.WriteByte('\n')
	}
	if len(srcFiles) > 0 {
		b.WriteString("核心源码(含行数): ")
		b.WriteString(strings.Join(srcFiles, ", "))
		b.WriteByte('\n')
	}
	if len(testFiles) > 0 {
		b.WriteString("测试文件(含行数): ")
		b.WriteString(strings.Join(testFiles, ", "))
		b.WriteByte('\n')
	}
	if statusText != "" {
		b.WriteString("Git 状态:\n")
		b.WriteString(statusText)
		b.WriteByte('\n')
	}
	if logText != "" {
		b.WriteString("最近提交:\n")
		b.WriteString(logText)
		b.WriteByte('\n')
	}

	raw := strings.TrimSpace(b.String())
	if raw == "" {
		return ""
	}
	return pruner.PruneMiddle(raw, pruner.Options{MaxChars: maxChars}).Text
}

func selectWorkspaceRoot(cwd string, workspacePaths []string) string {
	for _, wp := range workspacePaths {
		if trimmed := strings.TrimSpace(wp); filepath.IsAbs(trimmed) {
			return filepath.Clean(trimmed)
		}
	}
	if trimmedCwd := strings.TrimSpace(cwd); len(workspacePaths) == 0 && filepath.IsAbs(trimmedCwd) {
		return filepath.Clean(trimmedCwd)
	}
	return ""
}

func scanTopLevel(entries []os.DirEntry) (topItems, manifests []string, entrySet map[string]struct{}, hasGit bool) {
	entrySet = make(map[string]struct{}, len(entries))
	filtered := make([]string, 0, len(entries))

	for _, entry := range entries {
		name := entry.Name()
		entrySet[name] = struct{}{}
		if name == ".git" && (entry.IsDir() || entry.Type().IsRegular()) {
			hasGit = true
		}
		if _, ignored := ignoredDirs[name]; ignored {
			continue
		}
		display := name
		if entry.IsDir() {
			display += "/"
		}
		filtered = append(filtered, display)
	}

	sort.Strings(filtered)
	if len(filtered) > maxTopEntries {
		total := len(filtered)
		filtered = append(filtered[:maxTopEntries], fmt.Sprintf("...(共 %d 项)", total))
	}

	for _, m := range knownManifests {
		if _, ok := entrySet[m]; ok {
			manifests = append(manifests, m)
		}
	}
	return filtered, manifests, entrySet, hasGit
}

func detectTestCommand(root *os.Root, entrySet map[string]struct{}) string {
	if _, ok := entrySet["go.mod"]; ok {
		return "go test ./..."
	}
	if _, ok := entrySet["package.json"]; ok {
		if raw, err := readSnapshotFile(root, "package.json"); err == nil {
			var pkg struct {
				Scripts map[string]string `json:"scripts"`
			}
			if json.Unmarshal(raw, &pkg) == nil {
				if t := strings.TrimSpace(pkg.Scripts["test"]); t != "" && !strings.Contains(t, "no test specified") {
					if len(t) <= 60 {
						return fmt.Sprintf("npm test (%s)", t)
					}
					return "npm test"
				}
			}
		}
	}
	if _, ok := entrySet["Cargo.toml"]; ok {
		return "cargo test"
	}
	if _, ok := entrySet["pyproject.toml"]; ok {
		if raw, err := readSnapshotFile(root, "pyproject.toml"); err == nil && strings.Contains(string(raw), "pytest") {
			return "pytest"
		}
		return "python -m unittest"
	}
	if _, ok := entrySet["setup.py"]; ok {
		return "python -m unittest"
	}
	return ""
}

// scanSourceMap 扫描至多 4 层目录（覆盖 internal/<domain>/<pkg>/*.go 布局），生成带行数锚点的源码与测试索引。
func scanSourceMap(root *os.Root) (srcOut, testOut []string) {
	var walk func(dir string, depth int)
	walk = func(dir string, depth int) {
		if depth > maxScanDepth || (len(srcOut) >= maxSourceMapFiles*2 && len(testOut) >= maxTestMapFiles*2) {
			return
		}
		entries, err := fs.ReadDir(root.FS(), dir)
		if err != nil {
			return
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			if e.IsDir() {
				if _, skip := ignoredDirs[name]; skip {
					continue
				}
				if _, skip := nonCoreDirs[strings.ToLower(name)]; skip {
					continue
				}
				walk(path.Join(dir, name), depth+1)
				continue
			}

			ext := strings.ToLower(filepath.Ext(name))
			if _, ok := codeExts[ext]; !ok || !e.Type().IsRegular() {
				continue
			}
			relPath := path.Join(dir, name)
			lines := countFileLinesFast(root, relPath)
			label := relPath
			if lines > 0 {
				label = fmt.Sprintf("%s(%dL)", relPath, lines)
			}
			if isTestFilePath(relPath) {
				testOut = append(testOut, label)
			} else {
				srcOut = append(srcOut, label)
			}
		}
	}

	walk(".", 1)
	sort.Strings(srcOut)
	sort.Strings(testOut)
	if len(srcOut) > maxSourceMapFiles {
		total := len(srcOut)
		srcOut = append(srcOut[:maxSourceMapFiles], fmt.Sprintf("...(共%d个)", total))
	}
	if len(testOut) > maxTestMapFiles {
		total := len(testOut)
		testOut = append(testOut[:maxTestMapFiles], fmt.Sprintf("...(共%d个)", total))
	}
	return srcOut, testOut
}

func isTestFilePath(rel string) bool {
	lower := strings.ToLower(rel)
	return strings.HasPrefix(lower, "test/") ||
		strings.HasPrefix(lower, "tests/") ||
		strings.Contains(lower, "/test/") ||
		strings.Contains(lower, "/tests/") ||
		strings.HasSuffix(lower, "_test.go") ||
		strings.HasSuffix(lower, "_test.py") ||
		strings.Contains(filepath.Base(lower), "test_") ||
		strings.Contains(lower, ".test.") ||
		strings.Contains(lower, ".spec.")
}

func countFileLinesFast(root *os.Root, name string) int {
	raw, err := readSnapshotFile(root, name)
	if err != nil || len(raw) == 0 {
		return 0
	}
	n := bytes.Count(raw, []byte{'\n'})
	if raw[len(raw)-1] != '\n' {
		n++
	}
	return n
}

// 快照只读取工作区内的普通文件，实际读取量也受限，避免文件在检查后增长。
func readSnapshotFile(root *os.Root, name string) ([]byte, error) {
	info, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Size() > maxCountFileSizeBytes {
		return nil, fs.ErrInvalid
	}
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	raw, err := io.ReadAll(io.LimitReader(file, maxCountFileSizeBytes+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > maxCountFileSizeBytes {
		return nil, fs.ErrInvalid
	}
	return raw, nil
}

func readGitStatus(root string) string {
	// 使用 --no-optional-locks 避免与外部 Git 进程产生 index.lock 争用。
	res := proc.RunExec(context.Background(), root, "git", []string{"--no-optional-locks", "status", "--short", "--branch"}, gitCommandTimeout)
	if res.TimedOut || res.ExitCode != 0 {
		return ""
	}
	return limitLines(res.Stdout, maxGitStatusLines)
}

func readGitLog(root string) string {
	res := proc.RunExec(context.Background(), root, "git", []string{"--no-optional-locks", "log", "-n", "3", "--oneline"}, gitCommandTimeout)
	if res.TimedOut || res.ExitCode != 0 {
		return ""
	}
	return limitLines(res.Stdout, 3)
}

func limitLines(raw string, maxLines int) string {
	normalized := strings.ReplaceAll(strings.TrimSpace(raw), "\r\n", "\n")
	if normalized == "" {
		return ""
	}
	lines := strings.Split(normalized, "\n")
	kept := make([]string, 0, min(len(lines), maxLines))
	for _, line := range lines {
		trimmedRight := strings.TrimRight(line, " \t\r")
		if trimmedRight == "" {
			continue
		}
		kept = append(kept, trimmedRight)
		if len(kept) >= maxLines {
			break
		}
	}
	return strings.Join(kept, "\n")
}
