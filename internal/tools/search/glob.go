package search

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

const maxBraceExpansions = 256

type globMatcher struct {
	matchBasename bool
	re            *regexp.Regexp
}

func runGlobQuery(ctx context.Context, targetPath string, q Query) (string, error) {
	matchers, err := compileGlobMatchers(q.Pattern)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(targetPath)
	if err != nil {
		return "", fmt.Errorf("访问 glob 目录失败: %w", err)
	}

	var matches []string
	if !info.IsDir() {
		rel := filepath.ToSlash(filepath.Base(targetPath))
		if matchAnyGlob(matchers, rel) {
			matches = append(matches, rel)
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
			if matchAnyGlob(matchers, relSlash) {
				matches = append(matches, relSlash)
			}
			return nil
		})
		if walkErr != nil {
			return "", walkErr
		}
	}

	if len(matches) == 0 {
		return "", nil
	}
	sort.Strings(matches)
	if q.OutputMode == "count" {
		return fmt.Sprintf("匹配文件数: %d", len(matches)), nil
	}

	truncated := false
	if len(matches) > q.MaxResults {
		matches = matches[:q.MaxResults]
		truncated = true
	}
	if truncated {
		matches = append(matches, fmt.Sprintf("[... 已截断，仅展示前 %d 个匹配文件 ...]", q.MaxResults))
	}
	return strings.Join(matches, "\n"), nil
}

func compileGlobMatchers(pattern string) ([]globMatcher, error) {
	expanded, err := expandBraces(strings.TrimSpace(pattern))
	if err != nil {
		return nil, err
	}
	matchers := make([]globMatcher, 0, len(expanded))
	for _, pat := range expanded {
		pat = normalizeRelSlash(pat)
		if pat == "" {
			continue
		}
		re, compErr := globToRegexp(pat)
		if compErr != nil {
			return nil, compErr
		}
		matchers = append(matchers, globMatcher{
			matchBasename: !strings.Contains(pat, "/"),
			re:            re,
		})
	}
	if len(matchers) == 0 {
		return nil, errors.New("glob 模式不能为空")
	}
	return matchers, nil
}

func matchAnyGlob(matchers []globMatcher, relSlash string) bool {
	base := path.Base(relSlash)
	for _, m := range matchers {
		if m.matchBasename {
			if m.re.MatchString(base) || m.re.MatchString(relSlash) {
				return true
			}
		} else if m.re.MatchString(relSlash) {
			return true
		}
	}
	return false
}

func expandBraces(pattern string) ([]string, error) {
	start, end, depth := -1, -1, 0
	var commaPos []int
	for i := 0; i < len(pattern); i++ {
		ch := pattern[i]
		if ch == '\\' && i+1 < len(pattern) {
			i++
			continue
		}
		switch ch {
		case '{':
			if depth == 0 && start == -1 {
				start = i
			}
			depth++
		case ',':
			if depth == 1 && start != -1 {
				commaPos = append(commaPos, i)
			}
		case '}':
			if depth > 0 {
				depth--
				if depth == 0 && start != -1 {
					end = i
					goto found
				}
			}
		}
	}
found:
	if start == -1 || end == -1 {
		return []string{pattern}, nil
	}

	prefix := pattern[:start]
	suffix := pattern[end+1:]
	var parts []string
	prev := start + 1
	for _, pos := range commaPos {
		parts = append(parts, pattern[prev:pos])
		prev = pos + 1
	}
	parts = append(parts, pattern[prev:end])

	var out []string
	for _, part := range parts {
		sub, err := expandBraces(prefix + part + suffix)
		if err != nil {
			return nil, err
		}
		out = append(out, sub...)
		if len(out) > maxBraceExpansions {
			return nil, fmt.Errorf("glob 花括号展开结果超过上限 (%d)", maxBraceExpansions)
		}
	}
	return out, nil
}

func globToRegexp(pat string) (*regexp.Regexp, error) {
	var b strings.Builder
	b.WriteByte('^')
	for i := 0; i < len(pat); {
		if strings.HasPrefix(pat[i:], "**/") {
			b.WriteString(`(?:.+/)?`)
			i += 3
			continue
		}
		if strings.HasPrefix(pat[i:], "**") {
			b.WriteString(`.*`)
			i += 2
			continue
		}
		switch ch := pat[i]; ch {
		case '*':
			b.WriteString(`[^/]*`)
			i++
		case '?':
			b.WriteString(`[^/]`)
			i++
		case '[':
			closeIdx := strings.IndexByte(pat[i+1:], ']')
			if closeIdx < 0 {
				b.WriteString(`\[`)
				i++
			} else {
				cls := pat[i+1 : i+1+closeIdx]
				if strings.HasPrefix(cls, "!") {
					cls = "^" + cls[1:]
				}
				b.WriteByte('[')
				b.WriteString(cls)
				b.WriteByte(']')
				i += closeIdx + 2
			}
		default:
			b.WriteString(regexp.QuoteMeta(string(ch)))
			i++
		}
	}
	b.WriteByte('$')
	return regexp.Compile(b.String())
}
