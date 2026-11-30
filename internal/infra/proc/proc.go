package proc

import (
	"bytes"
	"context"
	"errors"
	"os/exec"
	"strings"
	"sync"
	"time"
)

// DefaultMaxOutputBytes 限制单次子进程捕获上限（2 MiB），防止失控输出撑爆内存。
const DefaultMaxOutputBytes = 2 * 1024 * 1024

type Result struct {
	Stdout     string
	Stderr     string
	Combined   string
	ExitCode   int // 超时或进程启动失败时为 -1
	DurationMs int64
	TimedOut   bool
	Truncated  bool
}

type cappedBuffer struct {
	mu        sync.Mutex
	buf       bytes.Buffer
	limit     int
	truncated bool
}

func newCappedBuffer(limit int) *cappedBuffer {
	if limit <= 0 {
		limit = DefaultMaxOutputBytes
	}
	return &cappedBuffer{limit: limit}
}

func (c *cappedBuffer) Write(p []byte) (int, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	origLen := len(p)
	rem := c.limit - c.buf.Len()
	if rem <= 0 {
		c.truncated = true
		return origLen, nil
	}
	if len(p) > rem {
		c.buf.Write(p[:rem])
		c.truncated = true
		return origLen, nil
	}
	c.buf.Write(p)
	return origLen, nil
}

func (c *cappedBuffer) String() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.buf.String()
}

func (c *cappedBuffer) Truncated() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.truncated
}

type multiSafeWriter struct {
	a *cappedBuffer
	b *cappedBuffer
}

func (m multiSafeWriter) Write(p []byte) (int, error) {
	_, _ = m.a.Write(p)
	_, _ = m.b.Write(p)
	return len(p), nil
}

// RunExec 按参数数组直接启动外部程序，不经过 Shell 解析以杜绝命令注入。
func RunExec(parent context.Context, cwd, bin string, args []string, timeout time.Duration) Result {
	return runExecWithLimit(parent, cwd, bin, args, timeout, DefaultMaxOutputBytes)
}

func runExecWithLimit(parent context.Context, cwd, bin string, args []string, timeout time.Duration, maxBytes int) Result {
	if parent == nil {
		parent = context.Background()
	}
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, bin, args...)
	if strings.TrimSpace(cwd) != "" {
		cmd.Dir = cwd
	}
	return runPrepared(ctx, cmd, maxBytes)
}

// RunShell 通过平台原生轻量 Shell 执行单条非交互命令（Windows 使用 cmd.exe，Unix 使用 sh）。
func RunShell(parent context.Context, cwd, commandLine string, timeout time.Duration) Result {
	return runShellWithLimit(parent, cwd, commandLine, timeout, DefaultMaxOutputBytes)
}

func runShellWithLimit(parent context.Context, cwd, commandLine string, timeout time.Duration, maxBytes int) Result {
	if parent == nil {
		parent = context.Background()
	}
	if timeout <= 0 {
		timeout = 45 * time.Second
	}
	ctx, cancel := context.WithTimeout(parent, timeout)
	defer cancel()

	cmd := buildShellCmd(ctx, commandLine)
	if strings.TrimSpace(cwd) != "" {
		cmd.Dir = cwd
	}
	return runPrepared(ctx, cmd, maxBytes)
}

func runPrepared(ctx context.Context, cmd *exec.Cmd, maxBytes int) Result {
	stdoutBuf := newCappedBuffer(maxBytes)
	stderrBuf := newCappedBuffer(maxBytes)
	combBuf := newCappedBuffer(maxBytes)

	cmd.Stdout = multiSafeWriter{a: stdoutBuf, b: combBuf}
	cmd.Stderr = multiSafeWriter{a: stderrBuf, b: combBuf}
	// 关闭标准输入，避免交互式子进程阻塞挂起。
	cmd.Stdin = nil
	configureProcessLifecycle(cmd)

	start := time.Now()
	err := cmd.Run()
	dur := time.Since(start).Milliseconds()

	res := Result{
		Stdout:     stdoutBuf.String(),
		Stderr:     stderrBuf.String(),
		Combined:   combBuf.String(),
		ExitCode:   0,
		DurationMs: dur,
		Truncated:  stdoutBuf.Truncated() || stderrBuf.Truncated() || combBuf.Truncated(),
	}

	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		res.TimedOut = true
		res.ExitCode = -1
		return res
	}
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			res.ExitCode = exitErr.ExitCode()
		} else {
			res.ExitCode = -1
			if res.Stderr == "" {
				res.Stderr = err.Error()
				res.Combined = err.Error()
			}
		}
	}
	return res
}
