package symbols

import (
	"fmt"
	"path/filepath"
	"strings"
)

// Symbol 描述源码中提取的单个顶层符号、类方法或 Markdown 章节，行号为 1-based 闭区间。
type Symbol struct {
	Name      string `json:"name"` // 方法统一为 Type.Method 形式
	Kind      string `json:"kind"` // func / method / struct / interface / class / enum / trait / impl / h1..h6
	StartLine int    `json:"startLine"`
	EndLine   int    `json:"endLine"`
	Signature string `json:"signature"`
}

// Scanner 定义单语言符号大纲提取契约，便于按扩展名独立扩展而不堆砌单文件。
type Scanner interface {
	Extract(content string, lines []string) []Symbol
}

// ExtractOutline 按文件扩展名提取顶层符号、类方法或 Markdown 章节大纲。
func ExtractOutline(filename, content string) []Symbol {
	lines := splitNormalizedLines(content)
	if len(lines) == 0 {
		return nil
	}
	sc := scannerForExt(strings.ToLower(filepath.Ext(strings.TrimSpace(filename))))
	if sc == nil {
		return nil
	}
	return sc.Extract(content, lines)
}

// FindSymbols 在大纲中按名称列表检索符号，返回去重后的命中结果与未命中名称。
// 匹配顺序：大小写敏感优先，无结果再降级大小写不敏感；支持精确名及点号/双冒号后缀匹配（如 Validate 命中 Config.Validate）。
func FindSymbols(filename, content string, names []string) (matched []Symbol, missing []string) {
	outline := ExtractOutline(filename, content)
	seenIdx := make(map[int]bool)

	for _, rawName := range names {
		target := strings.TrimSpace(rawName)
		if target == "" {
			continue
		}
		hits := matchOutlineIndices(outline, target, false)
		if len(hits) == 0 {
			hits = matchOutlineIndices(outline, target, true)
		}
		if len(hits) == 0 {
			missing = append(missing, rawName)
			continue
		}
		for _, idx := range hits {
			if !seenIdx[idx] {
				seenIdx[idx] = true
				matched = append(matched, outline[idx])
			}
		}
	}
	return matched, missing
}

// FindEnclosing 返回包含指定 1-based 行号的最内层（区间最小）符号，用于搜索命中自动展开函数体。
func FindEnclosing(filename, content string, line int) (Symbol, bool) {
	if line < 1 {
		return Symbol{}, false
	}
	outline := ExtractOutline(filename, content)
	var best Symbol
	found := false
	bestSpan := 0

	for _, sym := range outline {
		if line < sym.StartLine || line > sym.EndLine {
			continue
		}
		span := sym.EndLine - sym.StartLine
		if !found || span < bestSpan {
			best = sym
			bestSpan = span
			found = true
		}
	}
	return best, found
}

// SliceLines 按 1-based 闭区间 [startLine, endLine] 截取行文本，越界边界自动裁剪到有效区间。
func SliceLines(content string, startLine, endLine int, withLineNumbers bool) string {
	lines := splitNormalizedLines(content)
	if len(lines) == 0 {
		return ""
	}
	startLine = max(startLine, 1)
	endLine = min(endLine, len(lines))
	if startLine > endLine || startLine > len(lines) {
		return ""
	}

	var b strings.Builder
	for i := startLine; i <= endLine; i++ {
		if i > startLine {
			b.WriteByte('\n')
		}
		if withLineNumbers {
			fmt.Fprintf(&b, "%d: %s", i, lines[i-1])
		} else {
			b.WriteString(lines[i-1])
		}
	}
	return b.String()
}

func scannerForExt(ext string) Scanner {
	switch ext {
	case ".go":
		return goScanner{}
	case ".ts", ".tsx", ".js", ".mjs", ".jsx", ".cjs":
		return braceScanner{lang: braceLangTSJS}
	case ".rs":
		return braceScanner{lang: braceLangRust}
	case ".c", ".cpp", ".cc", ".cu", ".h", ".hpp", ".java", ".cs":
		return braceScanner{lang: braceLangCStyle}
	case ".py":
		return pythonScanner{}
	case ".md", ".markdown":
		return markdownScanner{}
	default:
		return nil
	}
}

func matchOutlineIndices(outline []Symbol, target string, foldCase bool) []int {
	norm := func(s string) string {
		if foldCase {
			return strings.ToLower(s)
		}
		return s
	}
	want := norm(target)

	var exact, suffix []int
	for i, sym := range outline {
		name := norm(sym.Name)
		if name == want {
			exact = append(exact, i)
			continue
		}
		if strings.HasSuffix(name, "."+want) || strings.HasSuffix(name, "::"+want) {
			suffix = append(suffix, i)
		}
	}
	if len(exact) > 0 {
		return exact
	}
	return suffix
}

func splitNormalizedLines(content string) []string {
	if content == "" {
		return nil
	}
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	lines := strings.Split(norm, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}
