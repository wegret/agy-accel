package symbols

import (
	"regexp"
	"strings"
)

type pythonScanner struct{}

var (
	rePyClass = regexp.MustCompile(`^class\s+([A-Za-z_]\w*)\b`)
	rePyDef   = regexp.MustCompile(`^(?:async\s+)?def\s+([A-Za-z_]\w*)\s*\(`)
)

type pyFrame struct {
	symIdx int
	indent int
	name   string
	isCls  bool
}

// Extract 按缩进层级提取 Python 顶层类、函数与类方法；
// 跳过三引号多行字符串中的伪定义，并追踪多行 def/class 签名括号以免 `):` 行提前结束符号范围。
func (pythonScanner) Extract(_ string, lines []string) []Symbol {
	var out []Symbol
	var stack []pyFrame
	tripleDelim := ""
	headerBracketDepth := 0

	closeFrames := func(curIndent, prevLineIdx int) {
		for len(stack) > 0 && curIndent <= stack[len(stack)-1].indent {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			out[top.symIdx].EndLine = trimTrailingBlankLines(lines, out[top.symIdx].StartLine-1, prevLineIdx) + 1
		}
	}

	for i, raw := range lines {
		if tripleDelim != "" {
			if strings.Contains(raw, tripleDelim) {
				tripleDelim = ""
			}
			continue
		}

		// 仍处于上一条 def/class 的多行签名头内时，跳过缩进闭合判定，避免与 def 同缩进的 `):` 截断函数体。
		if headerBracketDepth > 0 {
			headerBracketDepth = max(headerBracketDepth+pyHeaderBracketDelta(raw), 0)
			continue
		}

		trimmed := strings.TrimSpace(raw)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}

		if delim := detectUnclosedTripleQuote(trimmed); delim != "" {
			tripleDelim = delim
			continue
		}

		indent := countIndent(raw)
		closeFrames(indent, i-1)

		var name, kind string
		isCls := false
		if m := rePyClass.FindStringSubmatch(trimmed); m != nil {
			name, kind, isCls = m[1], "class", true
		} else if m := rePyDef.FindStringSubmatch(trimmed); m != nil {
			name, kind = m[1], "func"
		} else {
			continue
		}

		// 仅提取顶层类/函数与类的直接方法，忽略函数内部嵌套辅助函数以保持大纲精炼。
		if indent > 0 {
			if len(stack) == 0 || !stack[len(stack)-1].isCls || isCls {
				continue
			}
			name = stack[len(stack)-1].name + "." + name
			kind = "method"
		}

		idx := len(out)
		out = append(out, Symbol{
			Name:      name,
			Kind:      kind,
			StartLine: i + 1,
			EndLine:   len(lines),
			Signature: trimmed,
		})
		stack = append(stack, pyFrame{symIdx: idx, indent: indent, name: name, isCls: isCls})
		headerBracketDepth = max(pyHeaderBracketDelta(raw), 0)
	}

	closeFrames(-1, len(lines)-1)
	return out
}

// pyHeaderBracketDelta 统计 Python 签名行中未处于字符串与 # 注释内的括号净变化。
func pyHeaderBracketDelta(line string) int {
	delta := 0
	inQuote := byte(0)
	for i := 0; i < len(line); i++ {
		ch := line[i]
		if inQuote != 0 {
			if ch == '\\' && i+1 < len(line) {
				i++
				continue
			}
			if ch == inQuote {
				inQuote = 0
			}
			continue
		}
		switch ch {
		case '#':
			return delta
		case '\'', '"':
			inQuote = ch
		case '(', '[', '{':
			delta++
		case ')', ']', '}':
			delta--
		}
	}
	return delta
}

func countIndent(line string) int {
	n := 0
	for _, ch := range line {
		if ch == ' ' {
			n++
		} else if ch == '\t' {
			n += 4
		} else {
			break
		}
	}
	return n
}

func detectUnclosedTripleQuote(trimmed string) string {
	for _, delim := range []string{`"""`, `'''`} {
		if cnt := strings.Count(trimmed, delim); cnt%2 == 1 {
			return delim
		}
	}
	return ""
}

func trimTrailingBlankLines(lines []string, startIdx, endIdx int) int {
	for endIdx > startIdx && strings.TrimSpace(lines[endIdx]) == "" {
		endIdx--
	}
	return endIdx
}
