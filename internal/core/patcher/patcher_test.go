package patcher

import (
	"errors"
	"strings"
	"testing"
)

func TestApplyHunksCRLFAndMultiHunk(t *testing.T) {
	orig := "line1\r\nfunc a() {\r\n\treturn 1\r\n}\r\nfunc b() {\r\n\treturn 2\r\n}\r\n"
	patched, applied, err := ApplyHunks(orig, []Hunk{
		{Target: "return 1", Replacement: "return 10", StartLine: 2, EndLine: 4},
		{Target: "return 2", Replacement: "return 20", StartLine: 5, EndLine: 7},
	})
	if err != nil {
		t.Fatalf("期望成功应用，实际错误: %v", err)
	}
	if applied != 2 {
		t.Fatalf("期望应用 2 次，实际 %d", applied)
	}
	if !strings.Contains(patched, "\r\n") {
		t.Fatal("未保留原文件 CRLF 换行风格")
	}
	if !strings.Contains(patched, "return 10\r\n") || !strings.Contains(patched, "return 20\r\n") {
		t.Fatalf("替换结果异常: %q", patched)
	}
}

func TestApplyHunksWhitespaceToleranceAndWindowBounds(t *testing.T) {
	// Python 场景：用未缩进片段匹配函数体内 4 空格缩进代码时，必须保留原块缩进与块内相对缩进。
	pyOrig := "def calc():\n    x = 1\n    y = 2\n    return x + y\n"
	pyPatched, applied, err := ApplyHunks(pyOrig, []Hunk{
		{Target: "x = 1\ny = 2", Replacement: "if True:\n    x = 10\n    y = 20"},
	})
	wantPy := "def calc():\n    if True:\n        x = 10\n        y = 20\n    return x + y\n"
	if err != nil || applied != 1 || pyPatched != wantPy {
		t.Fatalf("缩进平移保留失败: applied=%d err=%v\ngot:\n%q\nwant:\n%q", applied, err, pyPatched, wantPy)
	}

	// 若 replacement 基准缩进与 target 不兼容，拒绝静默改坏缩进。
	tabOrig := "func f() {\n\t\tfoo()\n\t\tbar()\n}\n"
	if _, _, err := ApplyHunks(tabOrig, []Hunk{
		{Target: "  foo()\n  bar()", Replacement: "foo2()\nbar2()"},
	}); err == nil {
		t.Fatal("replacement 缺少 target 基准缩进时必须拒绝应用")
	}

	// 混合 CRLF/LF 文件仅改首行时，不得篡改后续未触及的 LF 行。
	mixed := "first\r\nsecond\nthird\n"
	gotMixed, _, err := ApplyHunks(mixed, []Hunk{{Target: "first", Replacement: "FIRST"}})
	if err != nil || gotMixed != "FIRST\r\nsecond\nthird\n" {
		t.Fatalf("混合换行符文件中未触及行被改动: err=%v got=%q", err, gotMixed)
	}

	// 验证窗口上界不会向后越界 1 行（EndLine=2 + lineTolerance=3 -> 窗口到第 5 行，第 6 行不应命中）。
	winOrig := "1\n2\n3\n4\n5\n6_outside   \n"
	_, _, err = ApplyHunks(winOrig, []Hunk{
		{Target: "6_outside", Replacement: "replaced", StartLine: 1, EndLine: 2},
	})
	if err == nil {
		t.Fatal("窗口外行不应被空白容错误命中")
	}
}

func TestApplyHunksErrorsAndOverlap(t *testing.T) {
	src := "alpha\nbeta\nalpha\ngamma\n"

	t.Run("歧义匹配拒绝并给出行号提示", func(t *testing.T) {
		_, _, err := ApplyHunks(src, []Hunk{{Target: "alpha", Replacement: "ALPHA"}})
		var pe *PatchError
		if !errors.As(err, &pe) || pe.ClosestLine != 1 {
			t.Fatalf("期望返回 PatchError 且定位第 1 行，实际: %v", err)
		}
	})

	t.Run("replaceAll 替换全部命中", func(t *testing.T) {
		got, n, err := ApplyHunks(src, []Hunk{{Target: "alpha", Replacement: "ALPHA", ReplaceAll: true}})
		if err != nil || n != 2 || strings.Count(got, "ALPHA") != 2 {
			t.Fatalf("replaceAll 结果异常: n=%d err=%v got=%q", n, err, got)
		}
	})

	t.Run("重叠区间整体拒绝", func(t *testing.T) {
		_, _, err := ApplyHunks(src, []Hunk{
			{Target: "alpha\nbeta", Replacement: "X"},
			{Target: "beta\nalpha", Replacement: "Y"},
		})
		if err == nil || !strings.Contains(err.Error(), "重叠冲突") {
			t.Fatalf("期望拦截重叠区间，实际: %v", err)
		}
	})

	t.Run("未命中返回最近似行号预览", func(t *testing.T) {
		_, _, err := ApplyHunks("one\ntwo_value := 1\nthree\n", []Hunk{
			{Target: "two_value := 999", Replacement: "two_value := 2"},
		})
		var pe *PatchError
		if !errors.As(err, &pe) || pe.ClosestLine != 2 || !strings.Contains(pe.Preview, "2: two_value := 1") {
			t.Fatalf("期望定位最近似第 2 行预览，实际: %v", err)
		}
	})
}
