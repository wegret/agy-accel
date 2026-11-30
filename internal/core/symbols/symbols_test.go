package symbols

import (
	"strings"
	"testing"
)

func TestExtractOutlineGoASTAndGenerics(t *testing.T) {
	src := `package demo

/*
func FakeInComment() {}
*/

type Cache[K comparable, V any] struct {
	data map[K]V
}

type Loader interface {
	Load() error
}

func (c *Cache[K, V]) Get(k K) (V, bool) {
	s := "} fake brace in string {"
	_ = s
	v, ok := c.data[k]
	return v, ok
}

func Helper() { return }
`
	got := ExtractOutline("cache.go", src)
	want := map[string]struct {
		kind      string
		startLine int
		endLine   int
	}{
		"Cache":     {kind: "struct", startLine: 7, endLine: 9},
		"Loader":    {kind: "interface", startLine: 11, endLine: 13},
		"Cache.Get": {kind: "method", startLine: 15, endLine: 20},
		"Helper":    {kind: "func", startLine: 22, endLine: 22},
	}

	if len(got) != len(want) {
		t.Fatalf("Go 大纲符号数异常: got=%+v", got)
	}
	for _, s := range got {
		w, ok := want[s.Name]
		if !ok {
			t.Fatalf("意外符号: %+v", s)
		}
		if s.Kind != w.kind || s.StartLine != w.startLine || s.EndLine != w.endLine {
			t.Errorf("符号 %s 不匹配: got=%+v want=%+v", s.Name, s, w)
		}
	}

	enc, ok := FindEnclosing("cache.go", src, 18)
	if !ok || enc.Name != "Cache.Get" {
		t.Fatalf("第 18 行应命中 Cache.Get，实际 ok=%v sym=%+v", ok, enc)
	}

	// //line 指令只影响逻辑行号，扫描器必须返回物理行号以匹配 SliceLines。
	lineDirSrc := "package p\n//line fake.go:100\nfunc Physical() {}\n"
	phys := ExtractOutline("line.go", lineDirSrc)
	if len(phys) != 1 || phys[0].StartLine != 3 || phys[0].EndLine != 3 {
		t.Fatalf("含 //line 指令时应返回物理行号 3，实际 %+v", phys)
	}
}

func TestExtractOutlineTSPythonRustMarkdown(t *testing.T) {
	t.Run("TypeScript 参数对象类型、返回对象类型与箭头函数", func(t *testing.T) {
		src := `export class Service {
  // fake() {
  async fetch(opts: { id: string }): { ok: boolean } {
    const s = "{not a block}";
    return { ok: Boolean(opts.id && s) };
  }
}

export function run(opts: { x: number }) {
  return opts.x + 1;
}

export const sum = (a: number, b: number) => {
  return a + b;
}

export const inc = x => {
  return x + 1;
}
`
		got := ExtractOutline("service.ts", src)
		assertHasSymbol(t, got, "Service", "class", 1, 7)
		assertHasSymbol(t, got, "Service.fetch", "method", 3, 6)
		assertHasSymbol(t, got, "run", "func", 9, 11)
		assertHasSymbol(t, got, "sum", "func", 13, 15)
		assertHasSymbol(t, got, "inc", "func", 17, 19)
	})

	t.Run("Python 多行签名、缩进块与三引号伪定义过滤", func(t *testing.T) {
		src := `"""
def fake_in_doc():
    pass
"""

class Parser:
    async def parse(
        self,
        raw: str,
    ) -> str:
        return raw.strip()

def helper(
    a: int,
    b: int,
) -> int:
    return a + b
`
		got := ExtractOutline("parser.py", src)
		assertHasSymbol(t, got, "Parser", "class", 6, 11)
		assertHasSymbol(t, got, "Parser.parse", "method", 7, 11)
		assertHasSymbol(t, got, "helper", "func", 13, 17)
		for _, s := range got {
			if s.Name == "fake_in_doc" {
				t.Fatalf("不应提取三引号内的伪定义: %+v", got)
			}
		}
	})

	t.Run("Rust impl 方法与生命周期引号", func(t *testing.T) {
		src := `pub struct Engine<'a> {
    name: &'a str,
}

impl<'a> Engine<'a> {
    pub fn run(&self) {
        let _ = self.name;
    }
}
`
		got := ExtractOutline("engine.rs", src)
		assertHasSymbol(t, got, "Engine", "struct", 1, 3)
		assertHasSymbol(t, got, "Engine.run", "method", 6, 8)
	})

	t.Run("Markdown 章节与代码块过滤", func(t *testing.T) {
		src := "# Title\n\n```bash\n# fake heading\n```\n\n## Sub\nbody\n"
		got := ExtractOutline("README.md", src)
		assertHasSymbol(t, got, "Title", "h1", 1, 8)
		assertHasSymbol(t, got, "Sub", "h2", 7, 8)
		if len(got) != 2 {
			t.Fatalf("不应提取围栏代码块内的注释行: %+v", got)
		}
	})
}

func TestFindSymbolsAndSliceLines(t *testing.T) {
	src := "package p\n\ntype Config struct{}\n\nfunc (Config) Validate() error {\n\treturn nil\n}\n"
	matched, missing := FindSymbols("cfg.go", src, []string{"validate", "MissingFn"})
	if len(matched) != 1 || matched[0].Name != "Config.Validate" {
		t.Fatalf("期望后缀+忽略大小写命中 Config.Validate，实际 %+v", matched)
	}
	if len(missing) != 1 || missing[0] != "MissingFn" {
		t.Fatalf("期望缺失列表为 [MissingFn]，实际 %v", missing)
	}

	sliced := SliceLines(src, 5, 7, true)
	if !strings.Contains(sliced, "5: func (Config) Validate()") || !strings.Contains(sliced, "7: }") {
		t.Fatalf("SliceLines 输出异常:\n%s", sliced)
	}
}

func assertHasSymbol(t *testing.T, list []Symbol, name, kind string, startLine, endLine int) {
	t.Helper()
	for _, s := range list {
		if s.Name == name && s.Kind == kind && s.StartLine == startLine && s.EndLine == endLine {
			return
		}
	}
	t.Fatalf("未找到期望符号 %s (%s L%d-L%d)，实际列表: %+v", name, kind, startLine, endLine, list)
}
