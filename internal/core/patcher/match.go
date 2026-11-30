package patcher

import (
	"fmt"
	"sort"
	"strings"
)

func computeLineStarts(norm string) []int {
	starts := []int{0}
	for i := 0; i < len(norm); i++ {
		if norm[i] == '\n' {
			starts = append(starts, i+1)
		}
	}
	return starts
}

func resolveSearchWindow(norm string, lines []string, lineStarts []int, startLine, endLine int) (byteStart, byteEnd int, empty bool) {
	if startLine <= 0 && endLine <= 0 {
		return 0, len(norm), false
	}
	totalLines := len(lines)
	winStart := 1
	winEnd := totalLines
	if startLine > 0 {
		winStart = max(startLine-lineTolerance, 1)
	}
	if endLine > 0 {
		winEnd = min(endLine+lineTolerance, totalLines)
	}
	if winStart > totalLines || winEnd < 1 || winStart > winEnd {
		return 0, 0, true
	}

	byteStart = lineStarts[winStart-1]
	if winEnd < totalLines {
		byteEnd = lineStarts[winEnd]
	} else {
		byteEnd = len(norm)
	}
	return byteStart, byteEnd, false
}

func findAllOccurrences(windowText, target string, baseOffset int) []int {
	var hits []int
	searchFrom := 0
	for searchFrom <= len(windowText)-len(target) {
		idx := strings.Index(windowText[searchFrom:], target)
		if idx < 0 {
			break
		}
		hits = append(hits, baseOffset+searchFrom+idx)
		searchFrom += idx + len(target)
	}
	return hits
}

// findWhitespaceTolerantRanges 在搜索窗口内做两级容错匹配：
// 第一级仅忽略行尾空白；第二级要求至少 2 个非空行且行间相对缩进完全一致，记录缩进平移量以供替换时还原。
func findWhitespaceTolerantRanges(norm string, lines []string, lineStarts []int, winByteStart, winByteEnd int, target string) []matchRange {
	hasTrailingNL := strings.HasSuffix(target, "\n")
	tLines := strings.Split(strings.TrimSuffix(target, "\n"), "\n")
	if len(tLines) == 0 {
		return nil
	}

	nonEmptyCount := 0
	for _, tl := range tLines {
		if strings.TrimSpace(tl) != "" {
			nonEmptyCount++
		}
	}
	if nonEmptyCount == 0 {
		return nil
	}

	startIdx := max(offsetToLine(lineStarts, winByteStart)-1, 0)
	endIdx := len(lines) - 1
	if winByteEnd < len(norm) && winByteEnd > winByteStart {
		// winByteEnd 是半开区间上界，减 1 才能精确定位到窗口最后一行而非下一行。
		endIdx = offsetToLine(lineStarts, winByteEnd-1) - 1
	}

	// 第一级：严格保留行首缩进，仅忽略行尾多余空格/制表符。
	var trailingOut []matchRange
	for li := startIdx; li+len(tLines)-1 <= endIdx; li++ {
		ok := true
		for k := 0; k < len(tLines); k++ {
			if strings.TrimRight(lines[li+k], " \t") != strings.TrimRight(tLines[k], " \t") {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		trailingOut = append(trailingOut, makeLineSpanRange(norm, lines, lineStarts, li, len(tLines), hasTrailingNL))
		li += len(tLines) - 1
	}
	if len(trailingOut) > 0 {
		return trailingOut
	}
	if nonEmptyCount < 2 {
		return nil
	}

	// 第二级：校验整块公共基准缩进平移后每行（含块内相对缩进）精确一致，防止破坏 Python 等缩进敏感语言。
	targetBase, okTarget := commonBaseIndent(tLines)
	if !okTarget {
		return nil
	}
	var indentOut []matchRange
	for li := startIdx; li+len(tLines)-1 <= endIdx; li++ {
		block := lines[li : li+len(tLines)]
		origBase, okOrig := commonBaseIndent(block)
		if !okOrig {
			continue
		}
		ok := true
		for k := 0; k < len(tLines); k++ {
			origTrim := strings.TrimRight(block[k], " \t")
			targTrim := strings.TrimRight(tLines[k], " \t")
			if strings.TrimSpace(origTrim) == "" && strings.TrimSpace(targTrim) == "" {
				continue
			}
			if !strings.HasPrefix(origTrim, origBase) || !strings.HasPrefix(targTrim, targetBase) {
				ok = false
				break
			}
			if origTrim[len(origBase):] != targTrim[len(targetBase):] {
				ok = false
				break
			}
		}
		if !ok {
			continue
		}
		mr := makeLineSpanRange(norm, lines, lineStarts, li, len(tLines), hasTrailingNL)
		mr.targetIndent = targetBase
		mr.origIndent = origBase
		mr.reindent = targetBase != origBase
		indentOut = append(indentOut, mr)
		li += len(tLines) - 1
	}
	return indentOut
}

func makeLineSpanRange(norm string, lines []string, lineStarts []int, startLineIdx, count int, hasTrailingNL bool) matchRange {
	bStart := lineStarts[startLineIdx]
	lastLineIdx := startLineIdx + count - 1
	bEnd := lineStarts[lastLineIdx] + len(lines[lastLineIdx])
	if hasTrailingNL && bEnd < len(norm) && norm[bEnd] == '\n' {
		bEnd++
	}
	return matchRange{start: bStart, end: bEnd}
}

func leadingIndent(line string) string {
	i := 0
	for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
		i++
	}
	return line[:i]
}

// commonBaseIndent 提取代码块所有非空行的最短基准缩进，并要求所有非空行均以该基准为前缀（不混用不兼容缩进）。
func commonBaseIndent(lines []string) (string, bool) {
	base := ""
	hasNonEmpty := false
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		ind := leadingIndent(line)
		if !hasNonEmpty {
			base = ind
			hasNonEmpty = true
			continue
		}
		if len(ind) < len(base) {
			if !strings.HasPrefix(base, ind) {
				return "", false
			}
			base = ind
		} else if !strings.HasPrefix(ind, base) {
			return "", false
		}
	}
	return base, hasNonEmpty
}

// applyIndentShift 将 replacement 中非空行的基准缩进从 targetIndent 平移至 origIndent；
// 若存在非空行不以 targetIndent 为前缀，说明无法安全推导相对缩进，返回 false 拒绝应用。
func applyIndentShift(replacement, targetIndent, origIndent string) (string, bool) {
	if replacement == "" {
		return "", true
	}
	hasTrailingNL := strings.HasSuffix(replacement, "\n")
	rawLines := strings.Split(strings.TrimSuffix(replacement, "\n"), "\n")
	for i, line := range rawLines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if !strings.HasPrefix(line, targetIndent) {
			return "", false
		}
		rawLines[i] = origIndent + line[len(targetIndent):]
	}
	res := strings.Join(rawLines, "\n")
	if hasTrailingNL {
		res += "\n"
	}
	return res, true
}

func offsetToLine(lineStarts []int, offset int) int {
	idx := sort.Search(len(lineStarts), func(i int) bool {
		return lineStarts[i] > offset
	})
	return max(idx, 1)
}

func findClosestMatch(lines []string, target string) (int, string) {
	if len(lines) == 0 {
		return 0, ""
	}
	targetLines := strings.Split(target, "\n")
	anchor := ""
	anchorOffset := 0
	for idx, tl := range targetLines {
		if trimmed := strings.TrimSpace(tl); trimmed != "" {
			anchor = trimmed
			anchorOffset = idx
			break
		}
	}
	if anchor == "" {
		return 1, buildThreeLinePreview(lines, 1)
	}

	bestLine := 1
	bestScore := -1.0
	for i, rawLine := range lines {
		trimmedLine := strings.TrimSpace(rawLine)
		if trimmedLine == "" {
			continue
		}
		score := lineSimilarity(trimmedLine, anchor)
		if score > 0.5 && len(targetLines) > anchorOffset+1 {
			extraMatch := 0.0
			extraCount := 0
			for k := anchorOffset + 1; k < len(targetLines) && i+(k-anchorOffset) < len(lines); k++ {
				tSub := strings.TrimSpace(targetLines[k])
				if tSub == "" {
					continue
				}
				extraCount++
				extraMatch += lineSimilarity(strings.TrimSpace(lines[i+(k-anchorOffset)]), tSub)
			}
			if extraCount > 0 {
				score = score*0.75 + (extraMatch/float64(extraCount))*0.25
			}
		}
		if score > bestScore {
			bestScore = score
			candidate := (i + 1) - anchorOffset
			if candidate < 1 {
				candidate = i + 1
			}
			bestLine = candidate
		}
	}
	return bestLine, buildThreeLinePreview(lines, bestLine)
}

func lineSimilarity(a, b string) float64 {
	if a == b {
		return 1.0
	}
	if a == "" || b == "" {
		return 0.0
	}
	ra, rb := []rune(a), []rune(b)
	const maxRunes = 240
	if len(ra) > maxRunes {
		ra = ra[:maxRunes]
	}
	if len(rb) > maxRunes {
		rb = rb[:maxRunes]
	}

	maxLen := max(len(ra), len(rb))
	sim := 1.0 - float64(levenshteinDistance(ra, rb))/float64(maxLen)
	if strings.Contains(a, b) || strings.Contains(b, a) {
		containScore := 0.5 + 0.45*float64(min(len(ra), len(rb)))/float64(maxLen)
		if containScore > sim {
			sim = containScore
		}
	}
	return max(sim, 0.0)
}

func levenshteinDistance(a, b []rune) int {
	if len(a) == 0 {
		return len(b)
	}
	if len(b) == 0 {
		return len(a)
	}
	prev := make([]int, len(b)+1)
	curr := make([]int, len(b)+1)
	for j := 0; j <= len(b); j++ {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		curr[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			curr[j] = min(prev[j]+1, min(curr[j-1]+1, prev[j-1]+cost))
		}
		prev, curr = curr, prev
	}
	return prev[len(b)]
}

func buildThreeLinePreview(lines []string, centerLine int) string {
	if len(lines) == 0 {
		return ""
	}
	centerLine = min(max(centerLine, 1), len(lines))
	start := centerLine - 1
	end := centerLine + 1
	if start < 1 {
		start = 1
		end = min(len(lines), 3)
	} else if end > len(lines) {
		end = len(lines)
		start = max(1, end-2)
	}

	var b strings.Builder
	for l := start; l <= end; l++ {
		if l > start {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%d: %s", l, lines[l-1])
	}
	return b.String()
}
