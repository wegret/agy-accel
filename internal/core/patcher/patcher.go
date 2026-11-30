package patcher

import (
	"fmt"
	"sort"
	"strings"
)

const lineTolerance = 3 // 行号窗口上下各宽容 3 行缓冲

type Hunk struct {
	Target      string `json:"target"`
	Replacement string `json:"replacement"`
	StartLine   int    `json:"startLine,omitempty"` // 1-based 期望起始行
	EndLine     int    `json:"endLine,omitempty"`   // 1-based 期望结束行
	ReplaceAll  bool   `json:"replaceAll,omitempty"`
}

// PatchError 封装失败补丁块的结构化定位信息，便于调用方单轮修正行号漂移或文本歧义。
type PatchError struct {
	HunkIndex   int
	Message     string
	ClosestLine int
	Preview     string
}

func (e *PatchError) Error() string {
	if e == nil {
		return ""
	}
	if e.ClosestLine > 0 && e.Preview != "" {
		return fmt.Sprintf("补丁块 #%d 失败: %s (最近似行号: %d)\n%s", e.HunkIndex+1, e.Message, e.ClosestLine, e.Preview)
	}
	if e.ClosestLine > 0 {
		return fmt.Sprintf("补丁块 #%d 失败: %s (最近似行号: %d)", e.HunkIndex+1, e.Message, e.ClosestLine)
	}
	return fmt.Sprintf("补丁块 #%d 失败: %s", e.HunkIndex+1, e.Message)
}

type matchRange struct {
	start        int
	end          int
	targetIndent string // 仅二级缩进容错命中时非空/启用，用于保留替换块的相对缩进
	origIndent   string
	reindent     bool
}

type replacementSpan struct {
	start       int
	end         int
	replacement string
	hunkIndex   int
}

// ApplyHunks 原子校验并一次性应用全部补丁块：
// 内部统一按 LF 计算，输出自动恢复原文件的 CRLF/LF 风格；若任意块失败或区间重叠则整体报错。
func ApplyHunks(original string, hunks []Hunk) (patched string, applied int, err error) {
	if len(hunks) == 0 {
		return original, 0, nil
	}

	normOriginal, normToOrig := normalizeWithMap(original)

	lines := strings.Split(normOriginal, "\n")
	lineStarts := computeLineStarts(normOriginal)

	var spans []replacementSpan
	for i, h := range hunks {
		target := strings.ReplaceAll(h.Target, "\r\n", "\n")
		replacement := strings.ReplaceAll(h.Replacement, "\r\n", "\n")

		if target == "" {
			return "", 0, &PatchError{HunkIndex: i, Message: "target 匹配文本不能为空"}
		}
		if h.StartLine > 0 && h.EndLine > 0 && h.EndLine < h.StartLine {
			return "", 0, &PatchError{
				HunkIndex: i,
				Message:   fmt.Sprintf("无效的行号范围 [%d, %d]：endLine 不能小于 startLine", h.StartLine, h.EndLine),
			}
		}

		winStart, winEnd, emptyWindow := resolveSearchWindow(normOriginal, lines, lineStarts, h.StartLine, h.EndLine)
		var matched []matchRange
		if !emptyWindow {
			for _, pos := range findAllOccurrences(normOriginal[winStart:winEnd], target, winStart) {
				matched = append(matched, matchRange{start: pos, end: pos + len(target)})
			}
			// 精确匹配未命中时，在当前窗口内启用两级空白容错回退。
			if len(matched) == 0 {
				matched = findWhitespaceTolerantRanges(normOriginal, lines, lineStarts, winStart, winEnd, target)
			}
		}

		if len(matched) == 0 {
			closestLine, preview := findClosestMatch(lines, target)
			msg := "未找到精确匹配的 target 文本"
			if h.StartLine > 0 || h.EndLine > 0 {
				msg = fmt.Sprintf("在指定行窗口 [%d, %d]（含上下 %d 行缓冲）内未找到精确匹配的 target 文本", h.StartLine, h.EndLine, lineTolerance)
			}
			return "", 0, &PatchError{
				HunkIndex:   i,
				Message:     msg,
				ClosestLine: closestLine,
				Preview:     preview,
			}
		}

		if len(matched) > 1 && !h.ReplaceAll {
			hitLine := offsetToLine(lineStarts, matched[0].start)
			return "", 0, &PatchError{
				HunkIndex:   i,
				Message:     fmt.Sprintf("匹配结果不唯一（共命中 %d 处），请补充上下文或设置 replaceAll=true", len(matched)),
				ClosestLine: hitLine,
				Preview:     buildThreeLinePreview(lines, hitLine),
			}
		}

		for _, mr := range matched {
			rep := replacement
			if mr.reindent {
				adjusted, ok := applyIndentShift(replacement, mr.targetIndent, mr.origIndent)
				if !ok {
					hitLine := offsetToLine(lineStarts, mr.start)
					return "", 0, &PatchError{
						HunkIndex:   i,
						Message:     "空白容错命中但 replacement 缩进基准与 target 不一致，拒绝改写以避免破坏缩进语法",
						ClosestLine: hitLine,
						Preview:     buildThreeLinePreview(lines, hitLine),
					}
				}
				rep = adjusted
			}
			spans = append(spans, replacementSpan{
				start:       mr.start,
				end:         mr.end,
				replacement: rep,
				hunkIndex:   i,
			})
		}
	}

	sort.Slice(spans, func(a, b int) bool {
		if spans[a].start != spans[b].start {
			return spans[a].start < spans[b].start
		}
		return spans[a].end < spans[b].end
	})

	for i := 1; i < len(spans); i++ {
		prev, curr := spans[i-1], spans[i]
		if curr.start < prev.end {
			conflictLine := offsetToLine(lineStarts, curr.start)
			return "", 0, &PatchError{
				HunkIndex:   curr.hunkIndex,
				Message:     fmt.Sprintf("与补丁块 #%d 的替换区间发生重叠冲突", prev.hunkIndex+1),
				ClosestLine: conflictLine,
				Preview:     buildThreeLinePreview(lines, conflictLine),
			}
		}
	}

	// 按 normToOrig 直接从 original 拷贝未触及片段，保证混合 CRLF/LF 文件的未修改行换行符零改动。
	var out strings.Builder
	out.Grow(len(original))
	origCursor := 0
	for _, sp := range spans {
		origStart := normToOrig[sp.start]
		origEnd := normToOrig[sp.end]
		out.WriteString(original[origCursor:origStart])
		rep := sp.replacement
		if regionUsesCRLF(original, origStart, origEnd) {
			rep = strings.ReplaceAll(rep, "\n", "\r\n")
		}
		out.WriteString(rep)
		origCursor = origEnd
	}
	out.WriteString(original[origCursor:])

	return out.String(), len(spans), nil
}

// normalizeWithMap 将 CRLF 规范为 LF，同时记录每个规范化字节索引对应 original 中的原始字节偏移。
func normalizeWithMap(original string) (string, []int) {
	var b strings.Builder
	b.Grow(len(original))
	mapping := make([]int, 0, len(original)+1)

	for i := 0; i < len(original); i++ {
		if original[i] == '\r' && i+1 < len(original) && original[i+1] == '\n' {
			mapping = append(mapping, i)
			b.WriteByte('\n')
			i++
			continue
		}
		mapping = append(mapping, i)
		b.WriteByte(original[i])
	}
	mapping = append(mapping, len(original))
	return b.String(), mapping
}

// regionUsesCRLF 仅依据被替换区间自身（单行未含换行时回看该行结尾）判断局部换行风格。
func regionUsesCRLF(original string, origStart, origEnd int) bool {
	if strings.Contains(original[origStart:origEnd], "\r\n") {
		return true
	}
	if strings.Contains(original[origStart:origEnd], "\n") {
		return false
	}
	for i := origEnd; i < len(original); i++ {
		if original[i] == '\n' {
			return i > 0 && original[i-1] == '\r'
		}
	}
	for i := origStart - 1; i >= 0; i-- {
		if original[i] == '\n' {
			return i > 0 && original[i-1] == '\r'
		}
	}
	return false
}
