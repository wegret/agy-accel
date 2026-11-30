//go:build !windows

package proc

import (
	"context"
	"os"
	"os/exec"
	"syscall"
	"time"
)

func buildShellCmd(ctx context.Context, commandLine string) *exec.Cmd {
	return exec.CommandContext(ctx, "sh", "-c", commandLine)
}

// 启用独立进程组并在超时时向负 PID 发送 SIGKILL，一并清理孙进程。
func configureProcessLifecycle(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return os.ErrProcessDone
		}
		if err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL); err != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.WaitDelay = 2 * time.Second
}
