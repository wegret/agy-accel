package search

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/wegret/agy-accel/internal/infra/proc"
)

var (
	rgOnce sync.Once
	rgPath string
	// 包级变量便于单测替换，覆盖无 rg 时的纯 Go 回退链路。
	resolveRipgrep = defaultResolveRipgrep
)

// defaultResolveRipgrep 仅探测显式环境变量、PATH 与常见标准安装路径，不硬编码个人目录。
func defaultResolveRipgrep() string {
	rgOnce.Do(func() {
		if custom := strings.TrimSpace(os.Getenv("AGY_ACCEL_RG_PATH")); custom != "" {
			if st, err := os.Stat(custom); err == nil && !st.IsDir() {
				rgPath = custom
				return
			}
		}
		if p, err := exec.LookPath("rg"); err == nil {
			rgPath = p
			return
		}
		exe := "rg"
		if runtime.GOOS == "windows" {
			exe = "rg.exe"
		}
		var candidates []string
		if home, err := os.UserHomeDir(); err == nil && home != "" {
			candidates = append(candidates,
				filepath.Join(home, ".cargo", "bin", exe),
				filepath.Join(home, ".local", "bin", exe),
				filepath.Join(home, "scoop", "shims", exe),
			)
		}
		if runtime.GOOS != "windows" {
			candidates = append(candidates,
				filepath.Join("/opt/homebrew/bin", exe),
				filepath.Join("/usr/local/bin", exe),
				filepath.Join("/usr/bin", exe),
			)
		}
		for _, c := range candidates {
			if st, err := os.Stat(c); err == nil && !st.IsDir() {
				rgPath = c
				return
			}
		}
	})
	return rgPath
}

func runRipgrep(ctx context.Context, rgBin, targetPath string, timeout time.Duration, q Query) (string, error) {
	info, err := os.Stat(targetPath)
	if err != nil {
		return "", fmt.Errorf("访问检索目标失败: %w", err)
	}

	runDir := targetPath
	searchTarget := "."
	if !info.IsDir() {
		runDir = filepath.Dir(targetPath)
		searchTarget = filepath.Base(targetPath)
	}

	args := []string{"--line-number", "--no-heading", "--color=never"}
	if q.OutputMode != "files" {
		args = append(args, "--with-filename")
	}
	if q.Type == "text" {
		args = append(args, "--fixed-strings")
	}
	if q.CaseSensitive != nil && !*q.CaseSensitive {
		args = append(args, "--ignore-case")
	} else {
		args = append(args, "--case-sensitive")
	}

	switch q.OutputMode {
	case "files":
		args = append(args, "--files-with-matches")
	case "count":
		args = append(args, "--count")
	case "content":
		if q.ContextLines > 0 {
			args = append(args, "--context", strconv.Itoa(q.ContextLines))
		}
		if q.MaxResults > 0 {
			args = append(args, "--max-count", strconv.Itoa(q.MaxResults))
		}
	}

	if strings.TrimSpace(q.Glob) != "" {
		args = append(args, "--glob", q.Glob)
	}
	args = append(args, "--", q.Pattern, searchTarget)

	res := proc.RunExec(ctx, runDir, rgBin, args, timeout)
	if res.TimedOut {
		return "", fmt.Errorf("ripgrep 检索超时（>%s）", timeout)
	}
	// rg 退出码 1 表示正常无命中，仅 >=2 或负值视为错误。
	if res.ExitCode == 1 {
		return "", nil
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Combined)
		}
		return "", fmt.Errorf("ripgrep 执行失败 (exit=%d): %s", res.ExitCode, msg)
	}

	return formatRipgrepOutput(res.Stdout, q.OutputMode, q.MaxResults, q.ContextLines), nil
}

func formatRipgrepOutput(raw, mode string, maxResults, contextLines int) string {
	norm := strings.TrimRight(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	if norm == "" {
		return ""
	}
	lines := strings.Split(norm, "\n")

	switch mode {
	case "files", "count":
		out := make([]string, 0, min(len(lines), maxResults))
		truncated := false
		for _, line := range lines {
			if strings.TrimSpace(line) == "" {
				continue
			}
			if mode == "files" {
				line = normalizeRelSlash(line)
			} else {
				line = normalizePrefixedLine(line, ':')
			}
			if len(out) >= maxResults {
				truncated = true
				break
			}
			out = append(out, line)
		}
		if truncated {
			out = append(out, fmt.Sprintf("[... 已截断，仅展示前 %d 条结果 ...]", maxResults))
		}
		return strings.Join(out, "\n")

	default:
		out := make([]string, 0, len(lines))
		matchCount := 0
		trailingCtx := 0
		truncated := false
		for _, line := range lines {
			if line == "--" {
				if matchCount >= maxResults {
					truncated = true
					break
				}
				out = append(out, line)
				continue
			}
			if _, _, ok := parseMatchLineLocation(line); ok {
				if matchCount >= maxResults {
					truncated = true
					break
				}
				matchCount++
				trailingCtx = contextLines
				out = append(out, normalizePrefixedLine(line, ':'))
				continue
			}
			if matchCount >= maxResults {
				if trailingCtx > 0 {
					trailingCtx--
					out = append(out, normalizePrefixedLine(line, '-'))
					continue
				}
				truncated = true
				break
			}
			out = append(out, normalizePrefixedLine(line, '-'))
		}
		if truncated {
			out = append(out, fmt.Sprintf("[... 已截断，仅展示前 %d 条结果 ...]", maxResults))
		}
		return strings.Join(out, "\n")
	}
}

type fileCandidate struct {
	absPath string
	relPath string
}

type fileScanResult struct {
	relPath    string
	matchCount int
	lines      []string
}

func runGoSearchFallback(ctx context.Context, targetPath string, concurrency int, q Query) (string, error) {
	info, err := os.Stat(targetPath)
	if err != nil {
		return "", fmt.Errorf("访问检索目标失败: %w", err)
	}

	var filterMatchers []globMatcher
	if strings.TrimSpace(q.Glob) != "" {
		filterMatchers, err = compileGlobMatchers(q.Glob)
		if err != nil {
			return "", err
		}
	}

	caseSensitive := q.CaseSensitive == nil || *q.CaseSensitive
	var re *regexp.Regexp
	needle := q.Pattern
	if q.Type == "regex" {
		pat := q.Pattern
		if !caseSensitive {
			pat = "(?i)" + pat
		}
		re, err = regexp.Compile(pat)
		if err != nil {
			return "", err
		}
	} else if !caseSensitive {
		needle = strings.ToLower(needle)
	}

	var candidates []fileCandidate
	if !info.IsDir() {
		rel := filepath.ToSlash(filepath.Base(targetPath))
		if len(filterMatchers) == 0 || matchAnyGlob(filterMatchers, rel) {
			candidates = append(candidates, fileCandidate{absPath: targetPath, relPath: rel})
		}
	} else {
		walkErr := filepath.WalkDir(targetPath, func(p string, d fs.DirEntry, walkErr error) error {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if walkErr != nil {
				return nil
			}
			if d.IsDir() {
				if p != targetPath && ignoredDirs[d.Name()] {
					return filepath.SkipDir
				}
				return nil
			}
			rel, relErr := filepath.Rel(targetPath, p)
			if relErr != nil {
				return nil
			}
			relSlash := filepath.ToSlash(rel)
			if len(filterMatchers) > 0 && !matchAnyGlob(filterMatchers, relSlash) {
				return nil
			}
			candidates = append(candidates, fileCandidate{absPath: p, relPath: relSlash})
			return nil
		})
		if walkErr != nil {
			return "", walkErr
		}
		sort.Slice(candidates, func(i, j int) bool { return candidates[i].relPath < candidates[j].relPath })
	}

	if len(candidates) == 0 {
		return "", nil
	}

	results := make([]fileScanResult, len(candidates))
	workers := min(max(concurrency, 1), len(candidates))
	jobs := make(chan int, len(candidates))
	for i := range candidates {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	wg.Add(workers)
	for w := 0; w < workers; w++ {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				if ctx.Err() != nil {
					return
				}
				results[idx] = scanSingleFile(candidates[idx], q, caseSensitive, needle, re)
			}
		}()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	return assembleFallbackResults(results, q.OutputMode, q.MaxResults), nil
}

func scanSingleFile(cand fileCandidate, q Query, caseSensitive bool, needle string, re *regexp.Regexp) fileScanResult {
	raw, err := os.ReadFile(cand.absPath)
	if err != nil || len(raw) == 0 {
		return fileScanResult{relPath: cand.relPath}
	}
	if bytes.IndexByte(raw[:min(len(raw), binaryProbeBytes)], 0) >= 0 {
		return fileScanResult{relPath: cand.relPath}
	}

	norm := strings.TrimSuffix(strings.ReplaceAll(string(raw), "\r\n", "\n"), "\n")
	lines := strings.Split(norm, "\n")

	var matchedIndices []int
	for i, line := range lines {
		var hit bool
		if q.Type == "regex" {
			hit = re.MatchString(line)
		} else if caseSensitive {
			hit = strings.Contains(line, needle)
		} else {
			hit = strings.Contains(strings.ToLower(line), needle)
		}
		if hit {
			matchedIndices = append(matchedIndices, i)
		}
	}
	if len(matchedIndices) == 0 {
		return fileScanResult{relPath: cand.relPath}
	}

	res := fileScanResult{relPath: cand.relPath, matchCount: len(matchedIndices)}
	if q.OutputMode == "content" {
		res.lines = formatFileMatchLines(cand.relPath, lines, matchedIndices, q.ContextLines)
	}
	return res
}

func formatFileMatchLines(relPath string, lines []string, matchedIndices []int, ctxLines int) []string {
	if ctxLines <= 0 {
		out := make([]string, 0, len(matchedIndices))
		for _, idx := range matchedIndices {
			out = append(out, fmt.Sprintf("%s:%d:%s", relPath, idx+1, lines[idx]))
		}
		return out
	}

	isMatch := make(map[int]bool, len(matchedIndices))
	for _, idx := range matchedIndices {
		isMatch[idx] = true
	}

	type span struct{ start, end int }
	var spans []span
	for _, idx := range matchedIndices {
		s := max(idx-ctxLines, 0)
		e := min(idx+ctxLines, len(lines)-1)
		if len(spans) > 0 && s <= spans[len(spans)-1].end+1 {
			spans[len(spans)-1].end = max(spans[len(spans)-1].end, e)
		} else {
			spans = append(spans, span{start: s, end: e})
		}
	}

	var out []string
	for si, sp := range spans {
		if si > 0 {
			out = append(out, "--")
		}
		for i := sp.start; i <= sp.end; i++ {
			if isMatch[i] {
				out = append(out, fmt.Sprintf("%s:%d:%s", relPath, i+1, lines[i]))
			} else {
				out = append(out, fmt.Sprintf("%s-%d-%s", relPath, i+1, lines[i]))
			}
		}
	}
	return out
}

func assembleFallbackResults(results []fileScanResult, mode string, maxResults int) string {
	var out []string
	count := 0
	truncated := false

	for _, r := range results {
		if r.matchCount == 0 {
			continue
		}
		switch mode {
		case "files":
			if count >= maxResults {
				truncated = true
				break
			}
			out = append(out, r.relPath)
			count++
		case "count":
			if count >= maxResults {
				truncated = true
				break
			}
			out = append(out, fmt.Sprintf("%s:%d", r.relPath, r.matchCount))
			count++
		default:
			for _, line := range r.lines {
				if line == "--" {
					if count >= maxResults {
						truncated = true
						break
					}
					out = append(out, line)
					continue
				}
				if _, _, ok := parseMatchLineLocation(line); ok {
					if count >= maxResults {
						truncated = true
						break
					}
					count++
				}
				out = append(out, line)
			}
		}
		if truncated {
			break
		}
	}

	if truncated {
		out = append(out, fmt.Sprintf("[... 已截断，仅展示前 %d 条结果 ...]", maxResults))
	}
	return strings.Join(out, "\n")
}

func normalizeRelSlash(raw string) string {
	s := strings.ReplaceAll(strings.TrimSpace(raw), "\\", "/")
	return strings.TrimPrefix(s, "./")
}

func normalizePrefixedLine(line string, sep byte) string {
	idx := strings.IndexByte(line, sep)
	if idx <= 0 {
		return line
	}
	return normalizeRelSlash(line[:idx]) + line[idx:]
}

func parseMatchLineLocation(line string) (string, int, bool) {
	if line == "" || line == "--" {
		return "", 0, false
	}
	// 跳过可能存在的 Windows 盘符前缀（如 C:\...）。
	searchStart := 0
	if len(line) >= 2 && ((line[0] >= 'A' && line[0] <= 'Z') || (line[0] >= 'a' && line[0] <= 'z')) && line[1] == ':' {
		searchStart = 2
	}
	relIdx := strings.IndexByte(line[searchStart:], ':')
	if relIdx <= 0 {
		return "", 0, false
	}
	firstColon := searchStart + relIdx
	rest := line[firstColon+1:]
	secondColon := strings.IndexByte(rest, ':')
	if secondColon <= 0 {
		return "", 0, false
	}
	lno, err := strconv.Atoi(rest[:secondColon])
	if err != nil || lno <= 0 {
		return "", 0, false
	}
	return normalizeRelSlash(line[:firstColon]), lno, true
}
