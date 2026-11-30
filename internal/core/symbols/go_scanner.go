package symbols

import (
	"go/ast"
	"go/parser"
	"go/token"
	"strings"
)

type goScanner struct{}

// Extract 优先使用标准库 go/parser 做精确 AST 解析；仅当文件语法严重残缺无法产出任何节点时回退大括号扫描。
func (goScanner) Extract(content string, lines []string) []Symbol {
	norm := strings.ReplaceAll(content, "\r\n", "\n")
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, "file.go", norm, 0)
	if file == nil {
		return braceScanner{lang: braceLangGo}.Extract(content, lines)
	}

	var out []Symbol
	for _, decl := range file.Decls {
		switch d := decl.(type) {
		case *ast.FuncDecl:
			if d.Name == nil {
				continue
			}
			start := fset.PositionFor(d.Pos(), false).Line
			end := fset.PositionFor(d.End(), false).Line
			kind := "func"
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				kind = "method"
				if recv := receiverTypeName(d.Recv.List[0].Type); recv != "" {
					name = recv + "." + name
				}
			}
			out = append(out, Symbol{
				Name:      name,
				Kind:      kind,
				StartLine: start,
				EndLine:   end,
				Signature: signatureAt(lines, start),
			})

		case *ast.GenDecl:
			if d.Tok != token.TYPE {
				continue
			}
			for _, spec := range d.Specs {
				ts, ok := spec.(*ast.TypeSpec)
				if !ok || ts.Name == nil {
					continue
				}
				start := fset.PositionFor(ts.Pos(), false).Line
				// 单个 type 声明把起止行对齐到 `type` 关键字所在行，多行 type (...) 组保持在各自 TypeSpec 上。
				if len(d.Specs) == 1 && !d.Lparen.IsValid() {
					start = fset.PositionFor(d.Pos(), false).Line
				}
				end := fset.PositionFor(ts.End(), false).Line
				kind := "type"
				switch ts.Type.(type) {
				case *ast.StructType:
					kind = "struct"
				case *ast.InterfaceType:
					kind = "interface"
				}
				out = append(out, Symbol{
					Name:      ts.Name.Name,
					Kind:      kind,
					StartLine: start,
					EndLine:   end,
					Signature: signatureAt(lines, start),
				})
			}
		}
	}

	if err != nil && len(out) == 0 {
		return braceScanner{lang: braceLangGo}.Extract(content, lines)
	}
	return out
}

// receiverTypeName 递归解包指针与泛型索引表达式（如 *Cache[K, V] -> Cache）。
func receiverTypeName(expr ast.Expr) string {
	switch t := expr.(type) {
	case *ast.Ident:
		return t.Name
	case *ast.StarExpr:
		return receiverTypeName(t.X)
	case *ast.IndexExpr:
		return receiverTypeName(t.X)
	case *ast.IndexListExpr:
		return receiverTypeName(t.X)
	default:
		return ""
	}
}

func signatureAt(lines []string, lineNo int) string {
	if lineNo < 1 || lineNo > len(lines) {
		return ""
	}
	return strings.TrimSpace(lines[lineNo-1])
}
