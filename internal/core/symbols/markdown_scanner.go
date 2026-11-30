package symbols

import (
	"fmt"
	"strings"
)

type markdownScanner struct{}

type mdFrame struct {
	symIdx int
	level  int
}

// Extract 按 ATX 标题层级提取 Markdown 章节范围，自动跳过围栏代码块内部的井号行。
func (markdownScanner) Extract(_ string, lines []string) []Symbol {
	var out []Symbol
	var stack []mdFrame
	fenceChar := byte(0)

	closeTo := func(level, prevIdx int) {
		for len(stack) > 0 && stack[len(stack)-1].level >= level {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			out[top.symIdx].EndLine = trimTrailingBlankLines(lines, out[top.symIdx].StartLine-1, prevIdx) + 1
		}
	}

	for i, raw := range lines {
		trimmed := strings.TrimSpace(raw)
		if fenceChar != 0 {
			if strings.HasPrefix(trimmed, strings.Repeat(string(fenceChar), 3)) {
				fenceChar = 0
			}
			continue
		}
		if strings.HasPrefix(trimmed, "```") {
			fenceChar = '`'
			continue
		}
		if strings.HasPrefix(trimmed, "~~~") {
			fenceChar = '~'
			continue
		}

		level, title, ok := parseATXHeading(trimmed)
		if !ok {
			continue
		}
		closeTo(level, i-1)

		idx := len(out)
		out = append(out, Symbol{
			Name:      title,
			Kind:      fmt.Sprintf("h%d", level),
			StartLine: i + 1,
			EndLine:   len(lines),
			Signature: trimmed,
		})
		stack = append(stack, mdFrame{symIdx: idx, level: level})
	}

	closeTo(0, len(lines)-1)
	return out
}

func parseATXHeading(trimmed string) (level int, title string, ok bool) {
	for level < len(trimmed) && level < 6 && trimmed[level] == '#' {
		level++
	}
	if level == 0 || level >= len(trimmed) || trimmed[level] != ' ' {
		return 0, "", false
	}
	title = strings.TrimSpace(strings.TrimRight(trimmed[level+1:], "# "))
	if title == "" {
		return 0, "", false
	}
	return level, title, true
}
