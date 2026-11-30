package proc

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestRunShellSuccessAndExitCode(t *testing.T) {
	res := RunShell(context.Background(), t.TempDir(), `echo "hello-proc"`, 5*time.Second)
	if res.TimedOut || res.ExitCode != 0 {
		t.Fatalf("期望执行成功，实际: %+v", res)
	}
	if !strings.Contains(res.Stdout, "hello-proc") {
		t.Fatalf("stdout 缺少期望文本: %q", res.Stdout)
	}

	failCmd := "exit 7"
	failRes := RunShell(context.Background(), t.TempDir(), failCmd, 5*time.Second)
	if failRes.TimedOut || failRes.ExitCode != 7 {
		t.Fatalf("期望退出码 7，实际: %+v", failRes)
	}
}

func TestRunExecTimeout(t *testing.T) {
	testExe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AGY_ACCEL_PROC_TEST_CHILD", "1")

	start := time.Now()
	res := RunExec(context.Background(), t.TempDir(), testExe, []string{"-test.run=^TestProcBlockingChild$"}, 2*time.Second)
	elapsed := time.Since(start)

	if !res.TimedOut || res.ExitCode != -1 {
		t.Fatalf("期望超时终止且退出码为 -1，实际: %+v", res)
	}
	if !strings.Contains(res.Stdout, "proc-blocking-child-ready") {
		t.Fatalf("超时前未确认子进程启动，实际: %+v", res)
	}
	if elapsed > 6*time.Second {
		t.Fatalf("子进程超时回收耗时过长: %v", elapsed)
	}
}

func TestProcBlockingChild(t *testing.T) {
	if os.Getenv("AGY_ACCEL_PROC_TEST_CHILD") != "1" {
		t.Skip("仅由超时测试的子进程调用")
	}
	fmt.Println("proc-blocking-child-ready")
	time.Sleep(10 * time.Second)
}

func TestOutputCapTruncation(t *testing.T) {
	cmd := "printf '%0200d' 0"
	if runtime.GOOS == "windows" {
		cmd = "echo " + strings.Repeat("a", 200)
	}
	res := runShellWithLimit(context.Background(), t.TempDir(), cmd, 5*time.Second, 64)
	if !res.Truncated {
		t.Fatal("输出超过上限时 Truncated 必须为 true")
	}
	if len(res.Stdout) > 64 {
		t.Fatalf("捕获字节数超出上限 64: 实际 %d", len(res.Stdout))
	}
}
