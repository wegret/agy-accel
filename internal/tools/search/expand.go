package search

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"github.com/wegret/agy-accel/internal/core/symbols"
	"github.com/wegret/agy-accel/internal/infra/fsutil"
)

const (
	maxAutoExpandHits         = 8
	maxExpandedSymsPerQuery   = 3
	maxFullSymbolLines        = 85
	maxExpandedCharsPerQuery  = 3800
	maxExpandableFileSizeByte = 2 * 1024 * 1024
)

type parsedHitLoc struct {
	relFile string
	lineNo  int
}

type cachedSymbolFile struct {
	content string
	outline []symbols.Symbol
}

// appendMatchedSymbolBodies 在命中数较少（1..8）时自动内联所属函数/方法源码，把“搜行号 -> 读文件”两轮压成一轮。
func appendMatchedSymbolBodies(baseCwd, targetPath, rawBody string) string {
	lines := strings.Split(rawBody, "\n")
	hits := make([]parsedHitLoc, 0, maxAutoExpandHits+1)
	for _, ln := range lines {
		rel, lno, ok := parseMatchLineLocation(ln)
		if !ok {
			continue
		}
		hits = append(hits, parsedHitLoc{relFile: rel, lineNo: lno})
		if len(hits) > maxAutoExpandHits {
			return rawBody
		}
	}
	if len(hits) == 0 {
		return rawBody
	}

	baseDir := targetPath
	if st, err := os.Stat(targetPath); err == nil && !st.IsDir() {
		baseDir = filepath.Dir(targetPath)
	}

	cache := make(map[string]*cachedSymbolFile, 4)
	seenSym := make(map[string]bool, 4)
	var expansions []string
	totalChars := 0

	for _, h := range hits {
		if len(expansions) >= maxExpandedSymsPerQuery || totalChars >= maxExpandedCharsPerQuery {
			break
		}
		ext := strings.ToLower(filepath.Ext(h.relFile))
		if ext == ".md" || ext == ".markdown" || ext == "" {
			continue
		}

		absPath := filepath.Clean(filepath.Join(baseDir, filepath.FromSlash(h.relFile)))
		if !fsutil.IsWithinWorkspace(absPath, []string{baseCwd}, baseCwd) {
			continue
		}
		fc, loaded := cache[absPath]
		if !loaded {
			fc = loadCachedSymbolFile(absPath)
			cache[absPath] = fc
		}
		if fc == nil || len(fc.outline) == 0 {
			continue
		}

		sym, ok := findBestEnclosingSymbol(fc.outline, h.lineNo)
		if !ok {
			continue
		}

		dedupKey := fmt.Sprintf("%s:%d-%d", h.relFile, sym.StartLine, sym.EndLine)
		if seenSym[dedupKey] {
			continue
		}
		seenSym[dedupKey] = true

		var block string
		span := sym.EndLine - sym.StartLine + 1
		if span <= maxFullSymbolLines {
			sliced := symbols.SliceLines(fc.content, sym.StartLine, sym.EndLine, true)
			block = fmt.Sprintf("### [自动展开符号] %s :: %s [L%d-L%d]\n%s", h.relFile, sym.Name, sym.StartLine, sym.EndLine, sliced)
		} else {
			winStart := max(sym.StartLine, h.lineNo-18)
			winEnd := min(sym.EndLine, h.lineNo+29)
			sliced := symbols.SliceLines(fc.content, winStart, winEnd, true)
			block = fmt.Sprintf("### [自动展开片段] %s :: %s [L%d-L%d / 全符号 L%d-L%d]\n%s", h.relFile, sym.Name, winStart, winEnd, sym.StartLine, sym.EndLine, sliced)
		}

		blockChars := utf8.RuneCountInString(block)
		if totalChars+blockChars > maxExpandedCharsPerQuery && len(expansions) > 0 {
			break
		}
		expansions = append(expansions, block)
		totalChars += blockChars
	}

	if len(expansions) == 0 {
		return rawBody
	}
	return rawBody + "\n\n" + strings.Join(expansions, "\n\n")
}

func loadCachedSymbolFile(absPath string) *cachedSymbolFile {
	st, err := os.Stat(absPath)
	if err != nil || st.IsDir() || st.Size() == 0 || st.Size() > maxExpandableFileSizeByte {
		return nil
	}
	raw, err := os.ReadFile(absPath)
	if err != nil || bytes.IndexByte(raw[:min(len(raw), binaryProbeBytes)], 0) >= 0 {
		return nil
	}
	content := string(raw)
	outline := symbols.ExtractOutline(absPath, content)
	if len(outline) == 0 {
		return nil
	}
	return &cachedSymbolFile{content: content, outline: outline}
}

// findBestEnclosingSymbol 优先返回覆盖命中行的最内层函数/方法，其次才退回外层类/结构体容器。
func findBestEnclosingSymbol(outline []symbols.Symbol, lineNo int) (symbols.Symbol, bool) {
	var bestCallable *symbols.Symbol
	var bestContainer *symbols.Symbol

	for i := range outline {
		s := &outline[i]
		if lineNo < s.StartLine || lineNo > s.EndLine {
			continue
		}
		span := s.EndLine - s.StartLine
		if s.Kind == "func" || s.Kind == "method" {
			if bestCallable == nil || span < (bestCallable.EndLine-bestCallable.StartLine) {
				bestCallable = s
			}
		} else if bestContainer == nil || span < (bestContainer.EndLine-bestContainer.StartLine) {
			bestContainer = s
		}
	}
	if bestCallable != nil {
		return *bestCallable, true
	}
	if bestContainer != nil {
		return *bestContainer, true
	}
	return symbols.Symbol{}, false
}
