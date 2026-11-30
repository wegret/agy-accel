package search

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wegret/agy-accel/internal/infra/proc"
)

var allowedGitSubcommands = map[string]bool{
	"status":    true,
	"diff":      true,
	"log":       true,
	"show":      true,
	"branch":    true,
	"rev-parse": true,
	"ls-files":  true,
}

// validateGitPattern 按严格只读白名单校验 git 参数，拦截写盘、外部命令执行、路径逃逸及全历史重扫描。
func validateGitPattern(pattern string) ([]string, error) {
	tokens, err := splitCommandTokens(pattern)
	if err != nil {
		return nil, fmt.Errorf("解析 git 参数失败: %w", err)
	}
	if len(tokens) == 0 {
		return nil, errors.New("git 查询的 pattern 不能为空")
	}

	subcmd := tokens[0]
	if strings.HasPrefix(subcmd, "-") {
		return nil, fmt.Errorf("不允许在 git 子命令前传入全局选项 %q", subcmd)
	}
	if !allowedGitSubcommands[subcmd] {
		return nil, fmt.Errorf("拒绝执行非只读白名单内的 git 子命令 %q（仅允许 status/diff/log/show/branch/rev-parse/ls-files）", subcmd)
	}

	hasListFlag := false
	afterDoubleDash := false
	for _, tok := range tokens[1:] {
		if tok == "--" {
			afterDoubleDash = true
			continue
		}
		if !afterDoubleDash {
			if err := checkDangerousGitFlag(subcmd, tok); err != nil {
				return nil, err
			}
			if err := checkExpensiveGitHistoryFlag(subcmd, tok); err != nil {
				return nil, err
			}
			if subcmd == "branch" {
				if tok == "--list" || tok == "-l" {
					hasListFlag = true
				}
				if err := checkBranchReadOnlyArg(tok, hasListFlag); err != nil {
					return nil, err
				}
			}
		}
	}
	return tokens, nil
}

func checkDangerousGitFlag(subcmd, tok string) error {
	lower := strings.ToLower(tok)
	for _, p := range []string{
		"--output=", "--ext-diff=", "--exec=", "--exec-path=",
		"--upload-pack=", "--receive-pack=", "--config-env=",
		"--git-dir=", "--work-tree=", "-c=",
	} {
		if strings.HasPrefix(lower, p) {
			return fmt.Errorf("拒绝危险 git 参数 %q", tok)
		}
	}

	switch lower {
	case "--output", "-o", "--ext-diff", "--exec", "--exec-path",
		"--upload-pack", "--receive-pack", "--config-env",
		"--git-dir", "--work-tree", "--paginate", "-c":
		return fmt.Errorf("拒绝危险 git 参数 %q", tok)
	}

	// diff --no-index 可读取仓库外任意文件，直接禁止。
	if subcmd == "diff" && lower == "--no-index" {
		return fmt.Errorf("拒绝可能越界读文件的 git diff 参数 %q", tok)
	}
	if strings.HasPrefix(tok, "-o") && len(tok) > 2 {
		return fmt.Errorf("拒绝危险写盘参数 %q", tok)
	}
	if strings.HasPrefix(tok, "-c") && len(tok) > 2 && tok != "-cc" {
		return fmt.Errorf("拒绝危险配置参数 %q", tok)
	}
	if tok == "-C" || (strings.HasPrefix(tok, "-C") && len(tok) > 2) {
		return fmt.Errorf("拒绝路径切换参数 %q", tok)
	}
	if strings.Contains(lower, "core.fsmonitor") || strings.Contains(lower, "alias.") {
		return fmt.Errorf("拒绝潜在危险配置参数 %q", tok)
	}
	return nil
}

func checkExpensiveGitHistoryFlag(subcmd, tok string) error {
	if subcmd != "log" && subcmd != "diff" && subcmd != "show" {
		return nil
	}
	if tok == "-L" || tok == "-S" || tok == "-G" ||
		tok == "--pickaxe-all" || tok == "--pickaxe-regex" ||
		(len(tok) > 2 && (strings.HasPrefix(tok, "-L") || strings.HasPrefix(tok, "-S") || strings.HasPrefix(tok, "-G"))) {
		return fmt.Errorf("拒绝高开销全历史扫描参数 %q，请改用 search(text/regex) 或 inspect 精读当前源码", tok)
	}
	return nil
}

func checkBranchReadOnlyArg(tok string, hasListFlag bool) error {
	if strings.HasPrefix(tok, "-") {
		lower := strings.ToLower(tok)
		switch lower {
		case "-d", "--delete", "-m", "--move", "-c", "--copy", "-f", "--force",
			"-u", "--unset-upstream", "--edit-description", "--create-reflog",
			"--track", "--no-track":
			return fmt.Errorf("拒绝 git branch 修改类标志 %q", tok)
		}
		if tok == "-D" || tok == "-M" || tok == "-C" ||
			strings.HasPrefix(lower, "--set-upstream-to") ||
			strings.HasPrefix(lower, "--track=") {
			return fmt.Errorf("拒绝 git branch 修改类标志 %q", tok)
		}
		return nil
	}
	if !hasListFlag {
		return fmt.Errorf("git branch 仅允许只读列举（按模式过滤请显式加 --list），拒绝位置参数 %q", tok)
	}
	return nil
}

func splitCommandTokens(input string) ([]string, error) {
	var tokens []string
	var cur strings.Builder
	inToken := false
	var quote byte

	for i := 0; i < len(input); i++ {
		ch := input[i]
		if quote != 0 {
			if quote == '\'' {
				if ch == '\'' {
					quote = 0
				} else {
					cur.WriteByte(ch)
				}
				continue
			}
			// 双引号内仅反转义 \" 与 \\，保留其余反斜杠兼容 Windows 路径。
			if ch == '\\' && i+1 < len(input) && (input[i+1] == '"' || input[i+1] == '\\') {
				i++
				cur.WriteByte(input[i])
				continue
			}
			if ch == '"' {
				quote = 0
			} else {
				cur.WriteByte(ch)
			}
			continue
		}

		switch {
		case ch == ' ' || ch == '\t' || ch == '\r' || ch == '\n':
			if inToken {
				tokens = append(tokens, cur.String())
				cur.Reset()
				inToken = false
			}
		case ch == '\'' || ch == '"':
			quote = ch
			inToken = true
		case ch == '\\' && i+1 < len(input) && (input[i+1] == ' ' || input[i+1] == '"' || input[i+1] == '\'' || input[i+1] == '\\'):
			i++
			cur.WriteByte(input[i])
			inToken = true
		default:
			cur.WriteByte(ch)
			inToken = true
		}
	}

	if quote != 0 {
		return nil, errors.New("存在未闭合的引号")
	}
	if inToken {
		tokens = append(tokens, cur.String())
	}
	return tokens, nil
}

func runGitQuery(ctx context.Context, targetPath string, timeout time.Duration, gitArgs []string) (string, error) {
	info, err := os.Stat(targetPath)
	if err != nil {
		return "", err
	}
	runDir := targetPath
	if !info.IsDir() {
		runDir = filepath.Dir(targetPath)
	}

	args := append([]string{"--no-optional-locks", "--no-pager"}, gitArgs...)
	res := proc.RunExec(ctx, runDir, "git", args, timeout)
	if res.TimedOut {
		return "", fmt.Errorf("git 命令执行超时（>%s）", timeout)
	}
	if res.ExitCode != 0 {
		msg := strings.TrimSpace(res.Stderr)
		if msg == "" {
			msg = strings.TrimSpace(res.Combined)
		}
		return "", fmt.Errorf("git 执行失败 (exit=%d): %s", res.ExitCode, msg)
	}
	return strings.TrimRight(strings.ReplaceAll(res.Stdout, "\r\n", "\n"), "\n"), nil
}
