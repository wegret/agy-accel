package pruner

import (
	"regexp"
	"strings"
)

const (
	failureTailLines    = 20
	failureContextAfter = 2
)

var (
	// 匹配 Go/Rust/Python/GCC 等 "file.ext:line[:col]:" 格式定位。
	fileLineColonRe = regexp.MustCompile(`[^\s:()\[\]]+\.[a-zA-Z0-9]{1,8}:\d+(?::\d+)?:`)
	// 匹配 TypeScript/MSBuild/C# 等 "file.ext(line,col)" 格式定位。
	fileLineParenRe = regexp.MustCompile(`[^\s:()\[\]]+\.[a-zA-Z0-9]{1,8}\(\d+,\s*\d+\)`)

	diagnosticKeywords = []string{
		"error",
		"Error",
		"ERROR",
		"FAIL",
		"fatal",
		"FATAL",
		"panic:",
		"Traceback",
		"Exception",
		"AssertionError",
		"expected",
		"want ",
		"got ",
	}
)

// ExtractFailureSummary 从构建或测试失败输出中提取高信噪比诊断片段：
// 保留命中错误/期望与实际差异特征的行及其后 2 行上下文，并与末尾 20 行按原序去重合并后裁剪至 maxChars。
func ExtractFailureSummary(raw string, maxChars int) string {
	cleaned := StripNoise(raw)
	if cleaned == "" {
		return ""
	}

	lines := strings.Split(cleaned, "\n")
	keep := make([]bool, len(lines))

	for i, line := range lines {
		if isDiagnosticLine(line) {
			end := min(i+failureContextAfter, len(lines)-1)
			for j := i; j <= end; j++ {
				keep[j] = true
			}
		}
	}

	tailStart := max(len(lines)-failureTailLines, 0)
	for i := tailStart; i < len(lines); i++ {
		keep[i] = true
	}

	summaryLines := make([]string, 0, len(lines))
	for i, line := range lines {
		if keep[i] {
			summaryLines = append(summaryLines, line)
		}
	}

	return PruneMiddle(strings.Join(summaryLines, "\n"), Options{MaxChars: maxChars}).Text
}

func isDiagnosticLine(line string) bool {
	for _, kw := range diagnosticKeywords {
		if strings.Contains(line, kw) {
			return true
		}
	}
	return fileLineColonRe.MatchString(line) || fileLineParenRe.MatchString(line)
}
