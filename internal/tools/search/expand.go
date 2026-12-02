package search

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/wegret/agy-accel/internal/core/pruner"
	"github.com/wegret/agy-accel/internal/core/symbols"
	"github.com/wegret/agy-accel/internal/infra/fsutil"
)

const (
	maxAutoExpandHits         = 8
	maxExpandedSymsPerQuery   = 3
	maxFullSymbolLines        = 85
	maxExpandedCharsPerQuery  = 3800
	maxExpandableFileSizeByte = 2 * 1024 * 1024
	fallbackWindowBefore      = 10
	fallbackWindowAfter       = 18
	fallbackSkipContextLines  = 6 // 调用方已请求较宽 contextLines 时不再重复附加通用窗口
)

type parsedHitLoc struct {
	relFile string
	lineNo  int
}

type cachedSymbolFile struct {
	content   string
	lineCount int
	outline   []symbols.Symbol
}

// appendMatchedSymbolBodies 在命中数较少（1..8）时自动内联所属函数体；
// 对未适配符号扫描的语言或函数外顶层命中，退化为带行号的通用上下文窗口，同样把“搜行号 -> 读文件”压成一轮。
func appendMatchedSymbolBodies(baseCwd string, allowedRoots []string, targetPath, rawBody string, contextLines int) string {
	lines := strings.Split(rawBody, "\n")
	hits := make([]parsedHitLoc, 0, maxAutoExpandHits+1)
	for _, ln := range lines {
		rel, lno, ok := parseMatchLineLocation(ln)
		if !ok {
			continue
		}
		hits = append(hits, parsedHitLoc{relFile: rel, lineNo: lno})
		if len(hits) > maxAutoExpandHits {
			return rawBody
		}
	}
	if len(hits) == 0 {
		return rawBody
	}

	baseDir := targetPath
	if st, err := os.Stat(targetPath); err == nil && !st.IsDir() {
		baseDir = filepath.Dir(targetPath)
	}

	cache := make(map[string]*cachedSymbolFile, 4)
	expandedRanges := make(map[string][][2]int, 4)
	var expansions []string
	totalChars := 0

	for _, h := range hits {
		if len(expansions) >= maxExpandedSymsPerQuery || totalChars >= maxExpandedCharsPerQuery {
			break
		}
		ext := strings.ToLower(filepath.Ext(h.relFile))
		if ext == ".md" || ext == ".markdown" {
			continue
		}
		if lineInRanges(expandedRanges[h.relFile], h.lineNo) {
			continue
		}

		absPath := filepath.Clean(filepath.Join(baseDir, filepath.FromSlash(h.relFile)))
		if len(allowedRoots) > 0 && !fsutil.IsWithinWorkspace(absPath, allowedRoots, baseCwd) {
			continue
		}
		fc, loaded := cache[absPath]
		if !loaded {
			fc = loadCachedSymbolFile(absPath)
			cache[absPath] = fc
		}
		if fc == nil || fc.lineCount == 0 {
			continue
		}

		sepChars := 0
		if len(expansions) > 0 {
			sepChars = 2 // "\n\n"
		}
		remaining := maxExpandedCharsPerQuery - totalChars - sepChars
		if remaining <= 0 {
			break
		}

		var winStart, winEnd int
		var headerFn func(start, end int) string

		if sym, ok := findBestEnclosingSymbol(fc.outline, h.lineNo); ok {
			span := sym.EndLine - sym.StartLine + 1
			if span <= maxFullSymbolLines {
				winStart, winEnd = sym.StartLine, sym.EndLine
				headerFn = func(start, end int) string {
					if start == sym.StartLine && end == sym.EndLine {
						return fmt.Sprintf("### [自动展开符号] %s :: %s [L%d-L%d]", h.relFile, sym.Name, start, end)
					}
					return fmt.Sprintf("### [自动展开片段] %s :: %s [L%d-L%d / 全符号 L%d-L%d]", h.relFile, sym.Name, start, end, sym.StartLine, sym.EndLine)
				}
			} else {
				winStart = max(sym.StartLine, h.lineNo-18)
				winEnd = min(sym.EndLine, h.lineNo+29)
				headerFn = func(start, end int) string {
					return fmt.Sprintf("### [自动展开片段] %s :: %s [L%d-L%d / 全符号 L%d-L%d]", h.relFile, sym.Name, start, end, sym.StartLine, sym.EndLine)
				}
			}
		} else {
			if contextLines >= fallbackSkipContextLines {
				continue
			}
			winStart = max(1, h.lineNo-fallbackWindowBefore)
			winEnd = min(fc.lineCount, h.lineNo+fallbackWindowAfter)
			if winStart > winEnd {
				continue
			}
			headerFn = func(start, end int) string {
				return fmt.Sprintf("### [自动展开上下文] %s [L%d-L%d]", h.relFile, start, end)
			}
		}

		block, emitStart, emitEnd, ok := buildBudgetedExpansion(fc.content, winStart, winEnd, h.lineNo, remaining, headerFn)
		if !ok {
			if len(expansions) > 0 {
				break
			}
			continue
		}

		expandedRanges[h.relFile] = append(expandedRanges[h.relFile], [2]int{emitStart, emitEnd})
		expansions = append(expansions, block)
		totalChars += sepChars + utf8.RuneCountInString(block)
	}

	if len(expansions) == 0 {
		return rawBody
	}
	return rawBody + "\n\n" + strings.Join(expansions, "\n\n")
}

// buildBudgetedExpansion 在严格不超过 maxRunes 的前提下生成展开块；
// 超限时以命中行为中心向两侧收拢，保证命中行始终保留且总字符数不越过上限。
func buildBudgetedExpansion(
	content string,
	winStart, winEnd, hitLine, maxRunes int,
	headerFn func(start, end int) string,
) (block string, emitStart, emitEnd int, ok bool) {
	if winStart > winEnd || maxRunes <= 0 {
		return "", 0, 0, false
	}

	fullHeader := headerFn(winStart, winEnd)
	fullBody := symbols.SliceLines(content, winStart, winEnd, true)
	fullBlock := fullHeader + "\n" + fullBody
	if utf8.RuneCountInString(fullBlock) <= maxRunes {
		return fullBlock, winStart, winEnd, true
	}

	numbered := strings.Split(fullBody, "\n")
	if len(numbered) == 0 {
		return "", 0, 0, false
	}
	hitIdx := min(max(hitLine-winStart, 0), len(numbered)-1)

	// 预留最坏情况下的标题长度（片段标题可能略长于完整符号标题），避免收拢区间后标题溢出。
	worstHeaderRunes := max(
		utf8.RuneCountInString(fullHeader),
		utf8.RuneCountInString(headerFn(winStart+hitIdx, winStart+hitIdx)),
	)
	bodyBudget := maxRunes - worstHeaderRunes - 1
	if bodyBudget <= 0 {
		return "", 0, 0, false
	}

	hitText := numbered[hitIdx]
	hitRunes := utf8.RuneCountInString(hitText)
	if hitRunes > bodyBudget {
		prunedHit := pruner.PruneMiddle(hitText, pruner.Options{MaxChars: bodyBudget}).Text
		actualLine := winStart + hitIdx
		out := headerFn(actualLine, actualLine) + "\n" + prunedHit
		if utf8.RuneCountInString(out) > maxRunes {
			return "", 0, 0, false
		}
		return out, actualLine, actualLine, true
	}

	keepStart, keepEnd := hitIdx, hitIdx
	used := hitRunes
	canDown, canUp := true, true
	for canDown || canUp {
		progressed := false
		if canDown {
			if keepEnd+1 < len(numbered) {
				cost := 1 + utf8.RuneCountInString(numbered[keepEnd+1])
				if used+cost <= bodyBudget {
					keepEnd++
					used += cost
					progressed = true
				} else {
					canDown = false
				}
			} else {
				canDown = false
			}
		}
		if canUp {
			if keepStart-1 >= 0 {
				cost := 1 + utf8.RuneCountInString(numbered[keepStart-1])
				if used+cost <= bodyBudget {
					keepStart--
					used += cost
					progressed = true
				} else {
					canUp = false
				}
			} else {
				canUp = false
			}
		}
		if !progressed {
			break
		}
	}

	emitStart = winStart + keepStart
	emitEnd = winStart + keepEnd
	out := headerFn(emitStart, emitEnd) + "\n" + strings.Join(numbered[keepStart:keepEnd+1], "\n")
	if utf8.RuneCountInString(out) > maxRunes {
		return "", 0, 0, false
	}
	return out, emitStart, emitEnd, true
}

func loadCachedSymbolFile(absPath string) *cachedSymbolFile {
	st, err := os.Stat(absPath)
	if err != nil || st.IsDir() || st.Size() == 0 || st.Size() > maxExpandableFileSizeByte {
		return nil
	}
	raw, err := os.ReadFile(absPath)
	if err != nil || bytes.IndexByte(raw[:min(len(raw), binaryProbeBytes)], 0) >= 0 {
		return nil
	}
	content := string(raw)
	return &cachedSymbolFile{
		content:   content,
		lineCount: countLines(content),
		outline:   symbols.ExtractOutline(absPath, content),
	}
}

func countLines(content string) int {
	if content == "" {
		return 0
	}
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	n := strings.Count(norm, "\n")
	if !strings.HasSuffix(norm, "\n") {
		n++
	}
	return n
}

func lineInRanges(ranges [][2]int, lineNo int) bool {
	for _, r := range ranges {
		if lineNo >= r[0] && lineNo <= r[1] {
			return true
		}
	}
	return false
}

// findBestEnclosingSymbol 优先返回覆盖命中行的最内层函数/方法，其次才退回外层类/结构体容器。
func findBestEnclosingSymbol(outline []symbols.Symbol, lineNo int) (symbols.Symbol, bool) {
	var bestCallable *symbols.Symbol
	var bestContainer *symbols.Symbol

	for i := range outline {
		s := &outline[i]
		if lineNo < s.StartLine || lineNo > s.EndLine {
			continue
		}
		span := s.EndLine - s.StartLine
		if s.Kind == "func" || s.Kind == "method" {
			if bestCallable == nil || span < (bestCallable.EndLine-bestCallable.StartLine) {
				bestCallable = s
			}
		} else if bestContainer == nil || span < (bestContainer.EndLine-bestContainer.StartLine) {
			bestContainer = s
		}
	}
	if bestCallable != nil {
		return *bestCallable, true
	}
	if bestContainer != nil {
		return *bestContainer, true
	}
	return symbols.Symbol{}, false
}
