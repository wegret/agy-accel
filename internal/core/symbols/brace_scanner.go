package symbols

import (
	"regexp"
	"strings"
)

type braceLang int

const (
	braceLangGo braceLang = iota
	braceLangTSJS
	braceLangRust
	braceLangCStyle
)

type braceScanner struct {
	lang braceLang
}

type braceDecl struct {
	name      string
	kind      string
	container bool
}

var (
	reGoFunc = regexp.MustCompile(`^func\s+(?:\([^)]*\b(\w+)(?:\[[^\]]*\])?\s*\)\s+)?([A-Za-z_]\w*)\s*(?:\[[^\]]*\])?\s*\(`)
	reGoType = regexp.MustCompile(`^type\s+([A-Za-z_]\w*)(?:\[[^\]]*\])?\s+(struct|interface)\b`)

	reTSClass  = regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:abstract\s+)?(class|interface|enum)\s+([A-Za-z_$][\w$]*)`)
	reTSFunc   = regexp.MustCompile(`^(?:export\s+)?(?:default\s+)?(?:async\s+)?function\s*\*?\s+([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\s*\(`)
	reTSArrow  = regexp.MustCompile(`^(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s+)?(?:\(|[A-Za-z_$][\w$]*\s*=>)`)
	reTSMethod = regexp.MustCompile(`^(?:(?:public|private|protected|static|readonly|override|abstract|async|get|set)\s+)*\*?([A-Za-z_$][\w$]*)\s*(?:<[^>]*>)?\s*\(`)

	reRustContainer = regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:unsafe\s+)?(struct|enum|trait|mod)\s+([A-Za-z_]\w*)`)
	reRustImpl      = regexp.MustCompile(`^(?:unsafe\s+)?impl(?:<[^>]*>)?\s+(?:[A-Za-z_][\w:<>]*\s+for\s+)?([A-Za-z_]\w*)`)
	reRustFn        = regexp.MustCompile(`^(?:pub(?:\([^)]*\))?\s+)?(?:default\s+)?(?:const\s+)?(?:async\s+)?(?:unsafe\s+)?(?:extern\s+"[^"]*"\s+)?fn\s+([A-Za-z_]\w*)`)

	reCClass  = regexp.MustCompile(`^(?:(?:public|private|protected|abstract|final|static|sealed|partial|export)\s+)*(class|struct|interface|enum|namespace)\s+([A-Za-z_]\w*)`)
	reCFunc   = regexp.MustCompile(`^(?:[\w:*&<>\[\]]+\s+)+([A-Za-z_~]\w*(?:::[A-Za-z_~]\w*)?)\s*\([^;]*\)\s*(?:const\s*)?(?:noexcept\s*)?(?:override\s*)?(?:throws\s+[\w.,\s]+)?\{`)
	reControl = map[string]struct{}{
		"if": {}, "for": {}, "while": {}, "switch": {}, "catch": {},
		"else": {}, "do": {}, "try": {}, "return": {}, "typeof": {}, "sizeof": {},
	}
)

type containerFrame struct {
	name  string
	depth int
}

// Extract 先用词法掩码消除字符串与注释中的大括号和伪声明，再做单趟深度追踪提取符号起止行。
func (b braceScanner) Extract(_ string, lines []string) []Symbol {
	masked := maskCommentsAndStrings(lines, b.lang)
	depth := 0
	var containers []containerFrame
	var out []Symbol

	for i := 0; i < len(lines); i++ {
		trimmed := strings.TrimSpace(masked[i])
		rawSig := strings.TrimSpace(lines[i])

		// 弹出已经闭合的外部容器帧。
		for len(containers) > 0 && depth < containers[len(containers)-1].depth {
			containers = containers[:len(containers)-1]
		}

		if trimmed != "" {
			inContainer := len(containers) > 0 && depth == containers[len(containers)-1].depth
			if decl, ok := matchBraceDecl(b.lang, trimmed, depth == 0, inContainer); ok {
				isCallable := decl.kind == "func" || decl.kind == "method"
				endLine, opened := findBlockEnd(masked, i, depth, isCallable)
				if opened {
					fullName := decl.name
					kind := decl.kind
					if inContainer && !decl.container {
						fullName = containers[len(containers)-1].name + "." + decl.name
						if kind == "func" {
							kind = "method"
						}
					}
					out = append(out, Symbol{
						Name:      fullName,
						Kind:      kind,
						StartLine: i + 1,
						EndLine:   endLine + 1,
						Signature: rawSig,
					})
					if decl.container {
						containers = append(containers, containerFrame{name: decl.name, depth: depth + 1})
					}
				}
			}
		}

		depth = max(depth+braceDelta(masked[i]), 0)
	}
	return out
}

func matchBraceDecl(lang braceLang, line string, topLevel, inContainer bool) (braceDecl, bool) {
	switch lang {
	case braceLangGo:
		if !topLevel {
			return braceDecl{}, false
		}
		if m := reGoFunc.FindStringSubmatch(line); m != nil {
			if m[1] != "" {
				return braceDecl{name: m[1] + "." + m[2], kind: "method"}, true
			}
			return braceDecl{name: m[2], kind: "func"}, true
		}
		if m := reGoType.FindStringSubmatch(line); m != nil {
			return braceDecl{name: m[1], kind: m[2]}, true
		}

	case braceLangTSJS:
		if topLevel {
			if m := reTSClass.FindStringSubmatch(line); m != nil {
				return braceDecl{name: m[2], kind: m[1], container: m[1] == "class"}, true
			}
			if m := reTSFunc.FindStringSubmatch(line); m != nil {
				return braceDecl{name: m[1], kind: "func"}, true
			}
			if m := reTSArrow.FindStringSubmatch(line); m != nil {
				return braceDecl{name: m[1], kind: "func"}, true
			}
		} else if inContainer {
			if m := reTSMethod.FindStringSubmatch(line); m != nil {
				if _, ctrl := reControl[m[1]]; !ctrl {
					return braceDecl{name: m[1], kind: "method"}, true
				}
			}
		}

	case braceLangRust:
		if topLevel {
			if m := reRustContainer.FindStringSubmatch(line); m != nil {
				return braceDecl{name: m[2], kind: m[1], container: m[1] == "trait" || m[1] == "mod"}, true
			}
			if m := reRustImpl.FindStringSubmatch(line); m != nil {
				return braceDecl{name: m[1], kind: "impl", container: true}, true
			}
			if m := reRustFn.FindStringSubmatch(line); m != nil {
				return braceDecl{name: m[1], kind: "func"}, true
			}
		} else if inContainer {
			if m := reRustFn.FindStringSubmatch(line); m != nil {
				return braceDecl{name: m[1], kind: "method"}, true
			}
		}

	case braceLangCStyle:
		if topLevel {
			if m := reCClass.FindStringSubmatch(line); m != nil {
				return braceDecl{name: m[2], kind: m[1], container: true}, true
			}
		}
		if topLevel || inContainer {
			if m := reCFunc.FindStringSubmatch(line); m != nil {
				base := m[1]
				if idx := strings.LastIndex(base, "::"); idx >= 0 {
					base = base[idx+2:]
				}
				if _, ctrl := reControl[base]; !ctrl {
					kind := "func"
					if inContainer {
						kind = "method"
					}
					return braceDecl{name: m[1], kind: kind}, true
				}
			}
		}
	}
	return braceDecl{}, false
}

// findBlockEnd 从声明首行起定位真正的代码块 '{' 并追踪闭合位置：
// 对函数/方法（isCallable）先越过参数括号 (...) 内的对象类型或解构花括号，再跳过 TS 签名里的 inline 返回对象类型。
func findBlockEnd(masked []string, startIdx, baseDepth int, isCallable bool) (endIdx int, opened bool) {
	depth := baseDepth
	maxLookahead := min(startIdx+12, len(masked)-1)

	bodyStarted := false
	inParams := false
	sawParams := !isCallable
	parenDepth := 0
	// 函数/方法签名中若在 ) 之后遇到 { ... } 且同一声明头后面紧跟另一个 {（如 TS 返回类型 `: { y: number } {`），
	// 需忽略返回类型花括号，继续把后续的 { 当作函数体起点。
	typeBraceDepth := 0

	for i := startIdx; i < len(masked); i++ {
		if !bodyStarted && i > maxLookahead {
			return startIdx, false
		}
		line := masked[i]
		for j := 0; j < len(line); j++ {
			ch := line[j]
			if !bodyStarted {
				if !sawParams {
					switch ch {
					case '(':
						inParams = true
						parenDepth++
					case ')':
						if inParams {
							parenDepth--
							if parenDepth == 0 {
								inParams = false
								sawParams = true
							}
						}
					case ';':
						if !inParams {
							return startIdx, false
						}
					case '=':
						// 兼容无括号单参箭头函数（如 `const f = x => {`）。
						if !inParams && j+1 < len(line) && line[j+1] == '>' {
							sawParams = true
							j++
						}
					}
					continue
				}

				if typeBraceDepth > 0 {
					if ch == '{' {
						typeBraceDepth++
					} else if ch == '}' {
						typeBraceDepth--
					}
					continue
				}

				switch ch {
				case '{':
					// 判定是否为 TS 返回对象类型注解（闭合后紧跟 '{' 而非函数体语句）。
					if isCallable && looksLikeHeaderTypeBrace(masked, i, j) {
						typeBraceDepth = 1
						continue
					}
					depth++
					bodyStarted = true
				case ';':
					return startIdx, false
				}
				continue
			}

			switch ch {
			case '{':
				depth++
			case '}':
				depth--
				if depth <= baseDepth {
					return i, true
				}
			}
		}
	}
	return len(masked) - 1, bodyStarted
}

// looksLikeHeaderTypeBrace 判断位于 (lineIdx, colIdx) 的 '{' 是否为函数头内的内联对象类型（闭合后仍存在函数体 '{'）。
func looksLikeHeaderTypeBrace(masked []string, lineIdx, colIdx int) bool {
	bal := 0
	maxLine := min(lineIdx+6, len(masked)-1)
	for i := lineIdx; i <= maxLine; i++ {
		startCol := 0
		if i == lineIdx {
			startCol = colIdx
		}
		line := masked[i]
		for j := startCol; j < len(line); j++ {
			switch line[j] {
			case '{':
				bal++
			case '}':
				bal--
				if bal == 0 {
					return hasNextBodyBrace(masked, i, j+1, maxLine)
				}
			}
		}
	}
	return false
}

func hasNextBodyBrace(masked []string, lineIdx, colIdx, maxLine int) bool {
	for i := lineIdx; i <= maxLine; i++ {
		startCol := 0
		if i == lineIdx {
			startCol = colIdx
		}
		line := masked[i]
		for j := startCol; j < len(line); j++ {
			switch line[j] {
			case ' ', '\t', '|', '&', '[', ']', '?':
				continue
			case '{':
				return true
			case ';':
				return false
			default:
				// 若遇到箭头 `=>`，其后出现 `{` 也表示真正的函数体。
				if line[j] == '=' && j+1 < len(line) && line[j+1] == '>' {
					j++
					continue
				}
				return false
			}
		}
	}
	return false
}

func braceDelta(line string) int {
	delta := 0
	for _, ch := range line {
		if ch == '{' {
			delta++
		} else if ch == '}' {
			delta--
		}
	}
	return delta
}

// maskCommentsAndStrings 将注释与字符串字面量替换为空格，严格保持行号索引不变。
func maskCommentsAndStrings(lines []string, lang braceLang) []string {
	out := make([]string, len(lines))
	inBlockComment := false
	inBacktick := false
	supportsBacktick := lang == braceLangGo || lang == braceLangTSJS

	for li, line := range lines {
		buf := make([]byte, len(line))
		inDouble := false
		inSingle := false

		for i := 0; i < len(line); i++ {
			ch := line[i]
			buf[i] = ' '

			if inBlockComment {
				if ch == '*' && i+1 < len(line) && line[i+1] == '/' {
					buf[i+1] = ' '
					inBlockComment = false
					i++
				}
				continue
			}
			if inBacktick {
				if ch == '`' {
					inBacktick = false
				} else if lang == braceLangTSJS && ch == '\\' && i+1 < len(line) {
					buf[i+1] = ' '
					i++
				}
				continue
			}
			if inDouble {
				if ch == '\\' && i+1 < len(line) {
					buf[i+1] = ' '
					i++
				} else if ch == '"' {
					inDouble = false
				}
				continue
			}
			if inSingle {
				if ch == '\\' && i+1 < len(line) {
					buf[i+1] = ' '
					i++
				} else if ch == '\'' {
					inSingle = false
				}
				continue
			}

			if ch == '/' && i+1 < len(line) {
				if line[i+1] == '/' {
					break
				}
				if line[i+1] == '*' {
					buf[i+1] = ' '
					inBlockComment = true
					i++
					continue
				}
			}
			if ch == '"' {
				inDouble = true
				continue
			}
			if ch == '\'' {
				// Rust 生命周期标记如 'a 不是字符字面量，跳过单字符引号以外的情况。
				if lang == braceLangRust && !(i+2 < len(line) && line[i+2] == '\'' || i+3 < len(line) && line[i+1] == '\\' && line[i+3] == '\'') {
					buf[i] = ch
					continue
				}
				inSingle = true
				continue
			}
			if supportsBacktick && ch == '`' {
				inBacktick = true
				continue
			}
			buf[i] = ch
		}
		out[li] = string(buf)
	}
	return out
}
