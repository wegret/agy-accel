/*
 * @Date: 2026-11-30 16:16:53
 * @LastEditors: wegret
 * @LastEditTime: 2026-11-30 16:19:07
 * @FilePath: \agy-accel\cmd\agy-accel\main.go
 */
package main

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/wegret/agy-accel/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func run(args []string, _ io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return 2
	}

	subcmd := strings.ToLower(strings.TrimSpace(args[0]))
	switch subcmd {
	case "version", "-v", "--version":
		_, _ = fmt.Fprintln(stdout, version.String())
		return 0
	case "help", "-h", "--help":
		printUsage(stdout)
		return 0
	case "mcp", "hook", "cli":
		_, _ = fmt.Fprintf(stderr, "子命令 %q 尚未实现，将在后续模块中接入。\n", subcmd)
		return 2
	default:
		_, _ = fmt.Fprintf(stderr, "未知子命令: %q\n\n", subcmd)
		printUsage(stderr)
		return 2
	}
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `用法: agy-accel <子命令> [参数]

子命令:
  mcp       启动 MCP Stdio 服务端（待接入）
  hook      处理 Antigravity 生命周期 Hook 事件（待接入）
  cli       以命令行模式直接调用内置工具（待接入）
  version   输出构建版本信息
  help      显示此帮助信息
`)
}
