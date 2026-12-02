package inspect

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/core/symbols"
	"github.com/wegret/agy-accel/internal/infra/spill"
	"github.com/wegret/agy-accel/internal/tools/toolutil"
)

const (
	minFiles               = 1
	maxFiles               = 30
	inlineFullFileMaxLines = 180
	binaryProbeBytes       = 512
)

type FileSpec struct {
	Path    string   `json:"path"`
	Symbols []string `json:"symbols,omitempty"`
	Ranges  [][2]int `json:"ranges,omitempty"`
	Outline bool     `json:"outline,omitempty"`
}

type Request struct {
	Cwd          string     `json:"cwd,omitempty"`
	Files        []FileSpec `json:"files"`
	MaxChars     int        `json:"maxChars,omitempty"`
	AllowedRoots []string   `json:"-"` // 显式配置白名单时启用边界校验，默认为空即放行跨目录路径
}

type fileOutcome struct {
	block string
	err   error
}

// Execute 并发读取 1..30 个文件（按符号名、行段、大纲或小文件全文），严格限制路径位于工作区或落盘目录内。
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
	if len(req.Files) < minFiles || len(req.Files) > maxFiles {
		return "", fmt.Errorf("files 数量 (%d) 必须在 %d..%d 之间", len(req.Files), minFiles, maxFiles)
	}

	baseCwd, err := toolutil.ResolveBaseCwd(req.Cwd)
	if err != nil {
		return "", err
	}
	for i, f := range req.Files {
		if strings.TrimSpace(f.Path) == "" {
			return "", fmt.Errorf("file #%d: path 不能为空", i+1)
		}
	}

	var extraRoots []string
	if spillStore != nil && spillStore.Dir() != "" {
		// 允许按需只读查看本插件自己落盘的 spill 完整输出文件。
		extraRoots = append(extraRoots, spillStore.Dir())
	}

	concurrency := execCfg.DefaultConcurrency
	if concurrency < 1 {
		concurrency = config.Default().Exec.DefaultConcurrency
	}
	concurrency = min(concurrency, len(req.Files))

	outcomes := make([]fileOutcome, len(req.Files))
	sem := make(chan struct{}, concurrency)
	var wg sync.WaitGroup

	for i, spec := range req.Files {
		wg.Add(1)
		go func(idx int, fs FileSpec) {
			defer wg.Done()
			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-ctx.Done():
				outcomes[idx] = fileOutcome{err: ctx.Err()}
				return
			}
			outcomes[idx] = inspectSingleFile(baseCwd, req.AllowedRoots, extraRoots, fs)
		}(i, spec)
	}
	wg.Wait()
	if ctx.Err() != nil {
		return "", ctx.Err()
	}

	errCount := 0
	var firstErr error
	blocks := make([]string, len(outcomes))
	for i, out := range outcomes {
		if out.err != nil {
			errCount++
			if firstErr == nil {
				firstErr = out.err
			}
			display := filepath.ToSlash(strings.TrimSpace(req.Files[i].Path))
			blocks[i] = fmt.Sprintf("## %s\n[读取失败: %v]", display, out.err)
			continue
		}
		blocks[i] = out.block
	}
	if errCount == len(outcomes) && firstErr != nil {
		return "", firstErr
	}

	return toolutil.ApplyBudgetAndSpill(outCfg, spillStore, "inspect", "完整检查结果已落盘", req.MaxChars, blocks), nil
}

func inspectSingleFile(baseCwd string, allowedRoots, extraRoots []string, spec FileSpec) fileOutcome {
	rawPath := strings.TrimSpace(spec.Path)
	displayPath := filepath.ToSlash(rawPath)

	targetPath, err := toolutil.ResolveTargetPath(rawPath, baseCwd, allowedRoots, extraRoots...)
	if err != nil {
		return fileOutcome{err: err}
	}

	info, err := os.Stat(targetPath)
	if err != nil {
		return fileOutcome{err: fmt.Errorf("访问文件 %q 失败: %w", displayPath, err)}
	}
	if info.IsDir() {
		return fileOutcome{err: fmt.Errorf("路径 %q 是目录而非文件", displayPath)}
	}

	raw, err := os.ReadFile(targetPath)
	if err != nil {
		return fileOutcome{err: fmt.Errorf("读取文件 %q 失败: %w", displayPath, err)}
	}
	if bytes.IndexByte(raw[:min(len(raw), binaryProbeBytes)], 0) >= 0 {
		return fileOutcome{
			block: fmt.Sprintf("## %s\n[检测到二进制文件 (%d 字节)，已跳过源码展示]", displayPath, len(raw)),
		}
	}

	content := string(raw)
	lineCount := countNormalizedLines(content)

	var sections []string
	if len(spec.Symbols) > 0 {
		sections = append(sections, renderSymbolsSection(displayPath, content, spec.Symbols))
	}
	if len(spec.Ranges) > 0 {
		sections = append(sections, renderRangesSection(content, lineCount, spec.Ranges))
	}

	hasFilter := len(spec.Symbols) > 0 || len(spec.Ranges) > 0
	if spec.Outline || (!hasFilter && lineCount > inlineFullFileMaxLines) {
		sections = append(sections, renderOutlineSection(displayPath, content, lineCount))
	} else if !hasFilter {
		if lineCount == 0 {
			sections = append(sections, "(空文件)")
		} else {
			sections = append(sections, symbols.SliceLines(content, 1, lineCount, true))
		}
	}

	return fileOutcome{
		block: fmt.Sprintf("## %s (%d lines)\n%s", displayPath, lineCount, strings.Join(sections, "\n\n")),
	}
}

func renderSymbolsSection(displayPath, content string, names []string) string {
	matched, missing := symbols.FindSymbols(displayPath, content, names)
	var parts []string
	for _, sym := range matched {
		slice := symbols.SliceLines(content, sym.StartLine, sym.EndLine, true)
		parts = append(parts, fmt.Sprintf("### [L%d-L%d] %s %s\n%s", sym.StartLine, sym.EndLine, sym.Kind, sym.Name, slice))
	}
	if len(missing) > 0 {
		parts = append(parts, fmt.Sprintf("[未命中符号: %s]", strings.Join(missing, ", ")))
		if outline := symbols.ExtractOutline(displayPath, content); len(outline) > 0 {
			parts = append(parts, "可用符号大纲:\n"+formatCompactOutline(outline))
		} else {
			parts = append(parts, "(该文件未提取到可用符号大纲)")
		}
	}
	if len(parts) == 0 {
		return "(未提供有效符号名)"
	}
	return strings.Join(parts, "\n\n")
}

func renderRangesSection(content string, lineCount int, ranges [][2]int) string {
	var parts []string
	for _, r := range ranges {
		start, end := r[0], r[1]
		if start <= 0 && end <= 0 {
			parts = append(parts, fmt.Sprintf("[无效行段: %d-%d]", start, end))
			continue
		}
		start = max(start, 1)
		if end < start {
			parts = append(parts, fmt.Sprintf("[无效行段: L%d-L%d（结束行小于起始行）]", start, end))
			continue
		}
		if start > lineCount {
			parts = append(parts, fmt.Sprintf("[行段超出文件总行数 (%d): L%d-L%d]", lineCount, start, end))
			continue
		}
		actualEnd := min(end, lineCount)
		slice := symbols.SliceLines(content, start, actualEnd, true)
		parts = append(parts, fmt.Sprintf("### [L%d-L%d]\n%s", start, actualEnd, slice))
	}
	return strings.Join(parts, "\n\n")
}

func renderOutlineSection(displayPath, content string, lineCount int) string {
	if outline := symbols.ExtractOutline(displayPath, content); len(outline) > 0 {
		return "### 符号大纲\n" + formatCompactOutline(outline)
	}
	if lineCount == 0 {
		return "(空文件，无可用大纲)"
	}
	previewEnd := min(60, lineCount)
	return fmt.Sprintf("### 文件概览（未识别到结构化符号大纲，展示前 %d/%d 行）\n%s",
		previewEnd, lineCount, symbols.SliceLines(content, 1, previewEnd, true))
}

func formatCompactOutline(outline []symbols.Symbol) string {
	lines := make([]string, 0, len(outline))
	for _, sym := range outline {
		if strings.TrimSpace(sym.Signature) != "" {
			lines = append(lines, fmt.Sprintf("[L%d-L%d] %s %s — %s", sym.StartLine, sym.EndLine, sym.Kind, sym.Name, sym.Signature))
		} else {
			lines = append(lines, fmt.Sprintf("[L%d-L%d] %s %s", sym.StartLine, sym.EndLine, sym.Kind, sym.Name))
		}
	}
	return strings.Join(lines, "\n")
}

func countNormalizedLines(content string) int {
	if content == "" {
		return 0
	}
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	if strings.HasSuffix(norm, "\n") && len(lines) > 0 {
		lines = lines[:len(lines)-1]
	}
	return len(lines)
}
