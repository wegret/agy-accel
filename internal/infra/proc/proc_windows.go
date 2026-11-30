//go:build windows

package proc

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"syscall"
	"time"
)

// 使用 SysProcAttr.CmdLine 原样透传命令给 cmd.exe /d /s /c，
// 规避标准库 syscall.EscapeArg 将内部双引号转义为 \" 导致引号路径或内联脚本失效。
func buildShellCmd(ctx context.Context, commandLine string) *exec.Cmd {
	cmd := exec.CommandContext(ctx, "cmd.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CmdLine: `cmd.exe /d /s /c "` + commandLine + `"`,
	}
	return cmd
}

// 超时时调用 taskkill /T 递归终止整棵进程树并设置管道释放上限，防止孙进程占住句柄导致永久阻塞。
func configureProcessLifecycle(cmd *exec.Cmd) {
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		killCmd := exec.Command("taskkill", "/F", "/T", "/PID", strconv.Itoa(cmd.Process.Pid))
		if err := killCmd.Run(); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
}
