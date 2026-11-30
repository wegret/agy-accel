package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/hook"
	"github.com/wegret/agy-accel/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	subcmd := strings.ToLower(strings.TrimSpace(args[0]))
	rest := args[1:]
	switch subcmd {
	case "version", "-v", "--version":
		_, _ = fmt.Fprintln(stdout, version.String())
		return 0
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	case "hook":
		return runHook(rest, stdin, stdout)
	case "mcp", "cli":
		_, _ = fmt.Fprintf(stderr, "子命令 %q 尚未实现，将在后续模块中接入。\n", subcmd)
		return 2
	default:
		_, _ = fmt.Fprintf(stderr, "未知子命令: %q\n\n", subcmd)
		printUsage(stderr)
		return 2
	}
}

func runHook(args []string, stdin io.Reader, stdout io.Writer) int {
	cfg, err := config.Load("")
	if err != nil {
		_, _ = fmt.Fprintln(stdout, "{}")
		return 0
	}
	return hook.Run(args, stdin, stdout, cfg)
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `用法: agy-accel <子命令> [参数]

子命令:
  hook      处理 Antigravity 生命周期 Hook 事件
  mcp       启动 MCP Stdio 服务端（待接入）
  cli       以命令行模式直接调用内置工具（待接入）
  version   输出构建版本信息
  help      显示此帮助信息
`)
}
