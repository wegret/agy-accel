package search

import (
	"context"
	"fmt"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/infra/spill"
	"github.com/wegret/agy-accel/internal/tools/toolutil"
)

const (
	minQueries             = 1
	maxQueries             = 20
	defaultTextMaxResults  = 40
	defaultGlobMaxResults  = 200
	defaultMaxContextLines = 10
	binaryProbeBytes       = 512
)

var ignoredDirs = map[string]bool{
	".git":         true,
	"node_modules": true,
	"bin":          true,
	"dist":         true,
	"target":       true,
}

type Query struct {
	Type          string `json:"type"`
	Pattern       string `json:"pattern"`
	Path          string `json:"path,omitempty"`
	Glob          string `json:"glob,omitempty"`
	CaseSensitive *bool  `json:"caseSensitive,omitempty"`
	ContextLines  int    `json:"contextLines,omitempty"`
	MaxResults    int    `json:"maxResults,omitempty"`
	OutputMode    string `json:"outputMode,omitempty"`
	ExpandSymbols *bool  `json:"expandSymbols,omitempty"`
}

type Request struct {
	Cwd          string   `json:"cwd,omitempty"`
	Queries      []Query  `json:"queries"`
	MaxChars     int      `json:"maxChars,omitempty"`
	AllowedRoots []string `json:"-"` // 显式配置白名单时启用边界校验，默认为空即放行跨目录路径
}

type queryOutcome struct {
	header string
	body   string
	err    error
}

// Execute 并发执行 1..20 条检索（text/regex/glob/只读 git），严格校验工作区边界并按预算裁剪落盘。
func Execute(
	ctx context.Context,
	outCfg config.OutputConfig,
	execCfg config.ExecConfig,
	spillStore *spill.Store,
	req Request,
) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(req.Queries) < minQueries || len(req.Queries) > maxQueries {
		return "", fmt.Errorf("queries 数量 (%d) 必须在 %d..%d 之间", len(req.Queries), minQueries, maxQueries)
	}

	baseCwd, err := toolutil.ResolveBaseCwd(req.Cwd)
	if err != nil {
		return "", err
	}

	prepared := make([]Query, len(req.Queries))
	gitArgsList := make([][]string, len(req.Queries))
	for i, q := range req.Queries {
		normQ, gitArgs, prepErr := validateAndNormalizeQuery(i, q)
		if prepErr != nil {
			return "", prepErr
		}
		prepared[i] = normQ
		gitArgsList[i] = gitArgs
	}

	concurrency := execCfg.DefaultConcurrency
	if concurrency < 1 {
		concurrency = config.Default().Exec.DefaultConcurrency
	}
	timeoutSec := execCfg.DefaultTimeoutSec
	if timeoutSec <= 0 {
		timeoutSec = config.Default().Exec.DefaultTimeoutSec
	}
	timeout := time.Duration(timeoutSec) * time.Second

	outcomes := make([]queryOutcome, len(prepared))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup

	for i := range prepared {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[idx] = queryOutcome{err: ctx.Err()}
				return
			}
			outcomes[idx] = executeSingleQuery(ctx, baseCwd, req.AllowedRoots, timeout, concurrency, idx, prepared[idx], gitArgsList[idx])
		}(i)
	}
	wg.Wait()

	errCount := 0
	var firstErr error
	blocks := make([]string, len(outcomes))
	for i, out := range outcomes {
		if out.err != nil {
			errCount++
			if firstErr == nil {
				firstErr = out.err
			}
			blocks[i] = fmt.Sprintf("%s\n[执行失败: %v]", out.header, out.err)
			continue
		}
		if out.body == "" {
			blocks[i] = fmt.Sprintf("%s\n(无匹配结果)", out.header)
		} else {
			blocks[i] = fmt.Sprintf("%s\n%s", out.header, out.body)
		}
	}
	if errCount == len(outcomes) && firstErr != nil {
		return "", firstErr
	}

	return toolutil.ApplyBudgetAndSpill(outCfg, spillStore, "search", "完整检索结果已落盘", req.MaxChars, blocks), nil
}

func validateAndNormalizeQuery(idx int, q Query) (Query, []string, error) {
	q.Type = strings.ToLower(strings.TrimSpace(q.Type))
	q.OutputMode = strings.ToLower(strings.TrimSpace(q.OutputMode))
	if q.OutputMode == "" {
		q.OutputMode = "content"
	}
	switch q.OutputMode {
	case "content", "files", "count":
	default:
		return q, nil, fmt.Errorf("query #%d: 不支持的 outputMode %q（仅支持 content/files/count）", idx+1, q.OutputMode)
	}

	q.ContextLines = min(max(q.ContextLines, 0), defaultMaxContextLines)

	switch q.Type {
	case "text":
		if q.Pattern == "" {
			return q, nil, fmt.Errorf("query #%d: text 查询的 pattern 不能为空", idx+1)
		}
		if q.MaxResults <= 0 {
			q.MaxResults = defaultTextMaxResults
		}
	case "regex":
		if q.Pattern == "" {
			return q, nil, fmt.Errorf("query #%d: regex 查询的 pattern 不能为空", idx+1)
		}
		if _, err := regexp.Compile(q.Pattern); err != nil {
			return q, nil, fmt.Errorf("query #%d: 无效正则表达式 %q: %w", idx+1, q.Pattern, err)
		}
		if q.MaxResults <= 0 {
			q.MaxResults = defaultTextMaxResults
		}
	case "glob":
		if strings.TrimSpace(q.Pattern) == "" {
			return q, nil, fmt.Errorf("query #%d: glob 查询的 pattern 不能为空", idx+1)
		}
		if _, err := compileGlobMatchers(q.Pattern); err != nil {
			return q, nil, fmt.Errorf("query #%d: 无效 glob 模式 %q: %w", idx+1, q.Pattern, err)
		}
		if q.MaxResults <= 0 {
			q.MaxResults = defaultGlobMaxResults
		}
	case "git":
		gitArgs, err := validateGitPattern(q.Pattern)
		if err != nil {
			return q, nil, fmt.Errorf("query #%d: %w", idx+1, err)
		}
		return q, gitArgs, nil
	default:
		return q, nil, fmt.Errorf("query #%d: 不支持的查询类型 %q（仅支持 text/regex/glob/git）", idx+1, q.Type)
	}

	if strings.TrimSpace(q.Glob) != "" {
		if _, err := compileGlobMatchers(q.Glob); err != nil {
			return q, nil, fmt.Errorf("query #%d: 无效过滤 glob %q: %w", idx+1, q.Glob, err)
		}
	}
	return q, nil, nil
}

func executeSingleQuery(
	ctx context.Context,
	baseCwd string,
	allowedRoots []string,
	timeout time.Duration,
	concurrency int,
	idx int,
	q Query,
	gitArgs []string,
) queryOutcome {
	header := fmt.Sprintf("## Query %d [%s] %s", idx+1, q.Type, q.Pattern)
	if strings.TrimSpace(q.Path) != "" {
		header += fmt.Sprintf(" (path: %s)", filepath.ToSlash(strings.TrimSpace(q.Path)))
	}

	targetPath := baseCwd
	if strings.TrimSpace(q.Path) != "" {
		resolved, err := toolutil.ResolveTargetPath(q.Path, baseCwd, allowedRoots)
		if err != nil {
			return queryOutcome{header: header, err: err}
		}
		targetPath = resolved
	}

	var body string
	var err error
	switch q.Type {
	case "text", "regex":
		body, err = runTextOrRegexQuery(ctx, baseCwd, allowedRoots, targetPath, timeout, concurrency, q)
	case "glob":
		body, err = runGlobQuery(ctx, targetPath, q)
	case "git":
		body, err = runGitQuery(ctx, targetPath, timeout, gitArgs)
	}
	return queryOutcome{header: header, body: body, err: err}
}

func runTextOrRegexQuery(
	ctx context.Context,
	baseCwd string,
	allowedRoots []string,
	targetPath string,
	timeout time.Duration,
	concurrency int,
	q Query,
) (string, error) {
	var body string
	var err error
	if rgBin := resolveRipgrep(); rgBin != "" {
		body, err = runRipgrep(ctx, rgBin, targetPath, timeout, q)
	} else {
		body, err = runGoSearchFallback(ctx, targetPath, concurrency, q)
	}
	if err != nil || body == "" {
		return body, err
	}
	if q.OutputMode == "content" && (q.ExpandSymbols == nil || *q.ExpandSymbols) {
		body = appendMatchedSymbolBodies(baseCwd, allowedRoots, targetPath, body, q.ContextLines)
	}
	return body, nil
}
