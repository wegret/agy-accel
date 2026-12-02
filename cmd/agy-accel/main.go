package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/hook"
	"github.com/wegret/agy-accel/internal/infra/spill"
	"github.com/wegret/agy-accel/internal/mcp"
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
	case "mcp":
		return runMCP(rest, stdin, stdout, stderr)
	case "hook":
		return runHook(rest, stdin, stdout)
	case "cli":
		return runCLI(rest, stdin, stdout, stderr)
	default:
		_, _ = fmt.Fprintf(stderr, "未知子命令: %q\n\n", subcmd)
		printUsage(stderr)
		return 2
	}
}

type rootListFlag []string

func (f *rootListFlag) String() string {
	return strings.Join(*f, string(os.PathListSeparator))
}

func (f *rootListFlag) Set(val string) error {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" {
		return fmt.Errorf("--root 不能为空")
	}
	abs, err := filepath.Abs(trimmed)
	if err != nil {
		return fmt.Errorf("解析 --root %q 失败: %w", val, err)
	}
	*f = append(*f, filepath.Clean(abs))
	return nil
}

func runMCP(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var cliRoots rootListFlag
	fs.Var(&cliRoots, "root", "授权的工作区根目录（可重复指定）")
	if err := fs.Parse(args); err != nil {
		return 2
	}

	cfg, err := config.Load("")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "加载配置失败: %v\n", err)
		return 1
	}
	if len(cliRoots) > 0 {
		cfg.Workspace.AllowedRoots = append(cfg.Workspace.AllowedRoots, cliRoots...)
		if err := cfg.Workspace.Validate(); err != nil {
			_, _ = fmt.Fprintf(stderr, "无效的工作区根目录配置: %v\n", err)
			return 2
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := mcp.NewServer(cfg)
	if err := srv.Serve(ctx, stdin, stdout); err != nil && ctx.Err() == nil {
		_, _ = fmt.Fprintf(stderr, "MCP 服务异常退出: %v\n", err)
		return 1
	}
	return 0
}

func runHook(args []string, stdin io.Reader, stdout io.Writer) int {
	cfg, err := config.Load("")
	if err != nil {
		_, _ = fmt.Fprintln(stdout, "{}")
		return 0
	}
	return hook.Run(args, stdin, stdout, cfg)
}

func runCLI(args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		_, _ = fmt.Fprintln(stderr, "用法: agy-accel cli <search|inspect|patch|exec> [--json <payload> | --stdin]")
		return 2
	}

	toolName := strings.ToLower(strings.TrimSpace(args[0]))
	fs := flag.NewFlagSet("cli", flag.ContinueOnError)
	fs.SetOutput(stderr)
	jsonFlag := fs.String("json", "", "JSON 请求参数载荷")
	useStdin := fs.Bool("stdin", false, "从标准输入读取 JSON 请求参数")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}

	var rawPayload []byte
	switch {
	case strings.TrimSpace(*jsonFlag) != "":
		rawPayload = []byte(*jsonFlag)
	case *useStdin:
		data, err := io.ReadAll(stdin)
		if err != nil {
			_, _ = fmt.Fprintf(stderr, "读取标准输入失败: %v\n", err)
			return 1
		}
		rawPayload = data
	default:
		_, _ = fmt.Fprintln(stderr, "请通过 --json <payload> 或 --stdin 提供工具请求 JSON")
		return 2
	}

	cfg, err := config.Load("")
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "加载配置失败: %v\n", err)
		return 1
	}

	spillStore := spill.NewStore(cfg.DataDir, cfg.Spill)

	defaultCwd := ""
	if len(cfg.Workspace.AllowedRoots) > 0 {
		defaultCwd = cfg.Workspace.AllowedRoots[0]
	}
	output, err := mcp.ExecuteTool(context.Background(), cfg, spillStore, toolName, json.RawMessage(rawPayload), defaultCwd, cfg.Workspace.AllowedRoots, false)
	if output != "" {
		_, _ = fmt.Fprintln(stdout, output)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	return 0
}

func printUsage(w io.Writer) {
	_, _ = fmt.Fprint(w, `用法: agy-accel <子命令> [参数]

子命令:
  mcp       启动 MCP Stdio 服务端（支持 --root <dir> 配置授权根目录）
  hook      处理 Antigravity 生命周期 Hook 事件
  cli       以命令行模式直接调用内置工具 (search/inspect/patch/exec)
  version   输出构建版本信息
  help      显示此帮助信息
`)
}
