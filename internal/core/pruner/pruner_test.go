package pruner

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestStripNoise(t *testing.T) {
	tests := []struct {
		name string
		raw  string
		want string
	}{
		{
			name: "剥离CSI颜色与OSC标题序列",
			raw:  "\x1b]0;build\x07\x1b[32mPASS\x1b[0m ok\x1b]8;;https://example.com\x1b\\link\x1b]8;;\x1b\\",
			want: "PASS oklink",
		},
		{
			name: "未闭合OSC在换行处止损不吞下一行",
			raw:  "\x1b]0;broken\nnext-line",
			want: "\nnext-line",
		},
		{
			name: "同行CR进度条仅保留最终态",
			raw:  "10%\r50%\r100% done\r\nsecond",
			want: "100% done\nsecond",
		},
		{
			name: "连续3个以上空行折叠为最多2个",
			raw:  "a\n\n\n\n\nb",
			want: "a\n\n\nb",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := StripNoise(tc.raw); got != tc.want {
				t.Fatalf("期望 %q，实际 %q", tc.want, got)
			}
		})
	}
}

func TestPruneMiddleBoundsAndUTF8(t *testing.T) {
	// 混合多字节中文与换行，验证硬上限、UTF-8 完整性与边界对齐。
	var lines []string
	for i := 0; i < 80; i++ {
		lines = append(lines, "第行内容测试数据_abcdefghijklmnopqrstuvwxyz")
	}
	bigText := strings.Join(lines, "\n")

	for _, maxChars := range []int{16, 40, 200, 600, 1200} {
		res := PruneMiddle(bigText, Options{MaxChars: maxChars})
		if !res.Pruned {
			t.Fatalf("maxChars=%d 时应发生裁剪", maxChars)
		}
		if !utf8.ValidString(res.Text) {
			t.Fatalf("maxChars=%d 破坏了 UTF-8 编码", maxChars)
		}
		gotRunes := utf8.RuneCountInString(res.Text)
		if gotRunes > maxChars {
			t.Fatalf("maxChars=%d 超出硬上限: 实际 %d", maxChars, gotRunes)
		}
		if gotRunes != res.EmittedRunes {
			t.Fatalf("EmittedRunes (%d) 与实际码点数 (%d) 不一致", res.EmittedRunes, gotRunes)
		}
	}
}

func TestPruneMiddleDigitBoundary(t *testing.T) {
	// 故意在省略字符数接近 1000（位数从 3 变 4）时校验仍严守 MaxChars 上限。
	raw := strings.Repeat("x", 1120)
	res := PruneMiddle(raw, Options{MaxChars: 120, HeadChars: 80, TailChars: 30})
	if !res.Pruned {
		t.Fatal("期望发生裁剪")
	}
	if res.EmittedRunes > 120 || utf8.RuneCountInString(res.Text) > 120 {
		t.Fatalf("位数跳变边界超出上限: emitted=%d text=%q", res.EmittedRunes, res.Text)
	}
}

func TestPruneMiddleNoOpUnderLimit(t *testing.T) {
	raw := "\x1b[31m短文本\x1b[0m"
	res := PruneMiddle(raw, Options{MaxChars: 50})
	if res.Pruned {
		t.Fatal("未超限时不应触发裁剪")
	}
	if res.Text != "短文本" || res.OmittedRunes != 0 {
		t.Fatalf("结果异常: %+v", res)
	}
}

func TestExtractFailureSummary(t *testing.T) {
	var lines []string
	for i := 0; i < 40; i++ {
		lines = append(lines, "ok   example.com/pkg/ok_case")
	}
	lines[10] = "completions_test.go:42: AssertionError: want \"--flag\", got \"--help\""
	lines[11] = "    diff detail line 1"
	lines[12] = "    diff detail line 2"
	lines = append(lines, "FAIL example.com/pkg 0.42s")

	summary := ExtractFailureSummary(strings.Join(lines, "\n"), 2000)
	for _, want := range []string{
		"completions_test.go:42:",
		"diff detail line 1",
		"diff detail line 2",
		"FAIL example.com/pkg 0.42s",
	} {
		if !strings.Contains(summary, want) {
			t.Fatalf("失败摘要缺少 %q:\n%s", want, summary)
		}
	}
	if strings.Count(summary, "ok_case") > 22 {
		t.Fatalf("未折叠前置通过日志噪声:\n%s", summary)
	}
}
