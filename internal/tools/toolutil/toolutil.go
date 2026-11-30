package toolutil

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/core/budget"
	"github.com/wegret/agy-accel/internal/core/pruner"
	"github.com/wegret/agy-accel/internal/infra/fsutil"
	"github.com/wegret/agy-accel/internal/infra/spill"
)

const defaultBlockFloorChars = 200

// ResolveBaseCwd 解析基准工作区目录，为空时回退进程当前目录并校验其为有效目录。
func ResolveBaseCwd(cwd string) (string, error) {
	trimmed := strings.TrimSpace(cwd)
	if trimmed == "" {
		wd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("获取当前工作目录失败: %w", err)
		}
		return filepath.Clean(wd), nil
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return "", fmt.Errorf("解析工作目录 %q 失败: %w", trimmed, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return "", fmt.Errorf("访问工作目录 %q 失败: %w", abs, err)
	}
	if !info.IsDir() {
		return "", fmt.Errorf("工作目录 %q 不是有效目录", abs)
	}
	return filepath.Clean(abs), nil
}

// ResolveWithinRoots 将路径解析为绝对路径，并严格校验其落在允许的根目录集合之内（防目录穿越与软链接逃逸）。
func ResolveWithinRoots(rawPath, baseCwd string, extraRoots ...string) (string, error) {
	absTarget, ok := fsutil.ResolveAbs(rawPath, baseCwd)
	if !ok {
		return "", fmt.Errorf("无法解析目标路径 %q", rawPath)
	}
	roots := make([]string, 0, 1+len(extraRoots))
	roots = append(roots, baseCwd)
	for _, r := range extraRoots {
		if trimmed := strings.TrimSpace(r); trimmed != "" {
			roots = append(roots, trimmed)
		}
	}
	if !fsutil.IsWithinWorkspace(absTarget, roots, baseCwd) {
		return "", fmt.Errorf("拒绝访问工作区外部路径 %q", rawPath)
	}
	return absTarget, nil
}

// ApplyBudgetAndSpill 对多个结果块执行水位预算分配与中间裁剪，严格遵守总字符上限（含分隔符与落盘提示）。
func ApplyBudgetAndSpill(
	outCfg config.OutputConfig,
	spillStore *spill.Store,
	category string,
	spillLabel string,
	reqMaxChars int,
	blocks []string,
) string {
	maxChars := reqMaxChars
	if maxChars <= 0 {
		maxChars = outCfg.InlineMaxChars
	}
	if maxChars <= 0 {
		maxChars = config.Default().Output.InlineMaxChars
	}

	fullText := strings.Join(blocks, "\n\n")
	if utf8.RuneCountInString(fullText) <= maxChars {
		return fullText
	}

	// 已确认会触发裁剪：先按需落盘以拿到精确尾注长度，确保最终正文 + 尾注严格不超过 maxChars。
	var spillFooter string
	if spillStore != nil && spillStore.Enabled() {
		if savedPath, err := spillStore.Save(category, fullText); err == nil && savedPath != "" {
			cand := fmt.Sprintf("\n[%s: %s]", spillLabel, savedPath)
			if utf8.RuneCountInString(cand) < maxChars {
				spillFooter = cand
			}
		}
	}

	bodyLimit := maxChars - utf8.RuneCountInString(spillFooter)
	if bodyLimit <= 0 {
		return truncateRunes(fullText, maxChars)
	}

	demands := make([]int, len(blocks))
	for i, b := range blocks {
		demands[i] = utf8.RuneCountInString(b)
	}

	// 按可输出块数预留 "\n\n" 分隔符空间；预算极小时直接按单块上限扣减，零预算块直接跳过不送入裁剪器。
	sepReserve := max(len(blocks)-1, 0) * 2
	availBudget := bodyLimit - sepReserve
	if availBudget < 1 {
		availBudget = bodyLimit
	}
	alloc := budget.Allocate(demands, availBudget, defaultBlockFloorChars)

	var kept []string
	for i, b := range blocks {
		if alloc[i] <= 0 {
			continue
		}
		if demands[i] > alloc[i] {
			kept = append(kept, pruner.PruneMiddle(b, pruner.Options{MaxChars: alloc[i]}).Text)
		} else {
			kept = append(kept, b)
		}
	}

	body := strings.Join(kept, "\n\n")
	if utf8.RuneCountInString(body) > bodyLimit {
		body = pruner.PruneMiddle(body, pruner.Options{MaxChars: bodyLimit}).Text
	}

	out := body + spillFooter
	if utf8.RuneCountInString(out) > maxChars {
		return truncateRunes(out, maxChars)
	}
	return out
}

func truncateRunes(s string, limit int) string {
	if limit <= 0 {
		return ""
	}
	r := []rune(s)
	if len(r) <= limit {
		return s
	}
	return string(r[:limit])
}
