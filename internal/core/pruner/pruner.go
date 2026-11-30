package pruner

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/wegret/agy-accel/internal/config"
)

const (
	// 换行符对齐的最大回溯/前瞻码点窗口，避免在单行代码中间硬切。
	alignWindow = 200
)

type Options struct {
	MaxChars  int // 允许输出的最大 Unicode 码点（rune）数
	HeadChars int // 中间省略时优先保留的头部码点数
	TailChars int // 中间省略时优先保留的尾部码点数
}

type Result struct {
	Text          string
	Pruned        bool
	OriginalRunes int
	EmittedRunes  int
	OmittedRunes  int
}

func OptionsFromConfig(cfg config.OutputConfig) Options {
	return Options{
		MaxChars:  cfg.InlineMaxChars,
		HeadChars: cfg.HeadChars,
		TailChars: cfg.TailChars,
	}
}

// StripNoise 剥离 ANSI 控制序列、处理同行 \r 进度覆盖并折叠 3 行以上的连续空行。
func StripNoise(raw string) string {
	if raw == "" {
		return ""
	}

	cleaned := stripANSI(raw)
	// 先把 CRLF 规范为 LF，剩余孤立 \r 即为进度条等同行回车覆写。
	normalized := strings.ReplaceAll(cleaned, "\r\n", "\n")
	lines := strings.Split(normalized, "\n")

	out := make([]string, 0, len(lines))
	emptyRun := 0
	for _, line := range lines {
		if idx := strings.LastIndexByte(line, '\r'); idx >= 0 {
			line = line[idx+1:]
		}
		if line == "" {
			emptyRun++
			if emptyRun > 2 {
				continue
			}
		} else {
			emptyRun = 0
		}
		out = append(out, line)
	}
	return strings.Join(out, "\n")
}

// stripANSI 用单次线性扫描移除常见 CSI / OSC / DCS 等转义序列，遇到未闭合序列在换行处止损。
func stripANSI(s string) string {
	if !strings.ContainsRune(s, '\x1b') {
		return s
	}

	var b strings.Builder
	b.Grow(len(s))

	n := len(s)
	last := 0
	for i := 0; i < n; {
		if s[i] != '\x1b' {
			i++
			continue
		}
		if i > last {
			b.WriteString(s[last:i])
		}
		if i+1 >= n {
			i++
			last = i
			break
		}

		next := s[i+1]
		switch next {
		case '[':
			// CSI：参数字节 0x20..0x3f，终结字节 0x40..0x7e。
			j := i + 2
			for j < n && s[j] >= 0x20 && s[j] <= 0x3f {
				j++
			}
			if j < n && s[j] >= 0x40 && s[j] <= 0x7e {
				j++
			}
			i = j
		case ']', 'P', 'X', '^', '_':
			// OSC/DCS/SOS/PM/APC：由 BEL(\x07) 或 ST(\x1b\\) 结束；遇换行止损以免吞掉后续正文。
			j := i + 2
			for j < n {
				if s[j] == '\x07' {
					j++
					break
				}
				if s[j] == '\x1b' && j+1 < n && s[j+1] == '\\' {
					j += 2
					break
				}
				if s[j] == '\n' {
					break
				}
				j++
			}
			i = j
		default:
			if next >= 0x20 && next <= 0x2f {
				j := i + 2
				for j < n && s[j] >= 0x20 && s[j] <= 0x2f {
					j++
				}
				if j < n && s[j] >= 0x30 && s[j] <= 0x7e {
					j++
				}
				i = j
			} else if next >= 0x30 && next <= 0x7e {
				i += 2
			} else {
				i++
			}
		}
		last = i
	}

	if last < n {
		b.WriteString(s[last:])
	}
	return b.String()
}

// PruneMiddle 按 Unicode 码点执行降噪与中间挖空裁剪，严格保证 EmittedRunes <= opts.MaxChars 且不截断 UTF-8。
func PruneMiddle(raw string, opts Options) Result {
	cleaned := StripNoise(raw)
	runes := []rune(cleaned)
	origRunes := len(runes)

	opts = normalizeOptions(opts)
	if origRunes <= opts.MaxChars {
		return Result{
			Text:          cleaned,
			Pruned:        false,
			OriginalRunes: origRunes,
			EmittedRunes:  origRunes,
			OmittedRunes:  0,
		}
	}

	headEnd := min(opts.HeadChars, origRunes)
	if headEnd > 0 {
		minIdx := max(headEnd-alignWindow, 1)
		searchStart := min(headEnd, origRunes-1)
		for i := searchStart; i >= minIdx; i-- {
			if runes[i] == '\n' {
				headEnd = i
				break
			}
		}
	}

	tailStart := max(origRunes-opts.TailChars, 0)
	if tailStart > 0 && runes[tailStart-1] != '\n' {
		maxIdx := min(tailStart+alignWindow, origRunes-2)
		for j := tailStart; j <= maxIdx; j++ {
			if runes[j] == '\n' {
				tailStart = j + 1
				break
			}
		}
	}

	if headEnd > tailStart {
		headEnd = tailStart
	}

	omitted := tailStart - headEnd
	markerRunes := formatOmitMarker(omitted)

	// 反复收敛头尾与省略提示的总长度，应对省略数位数跳变（如 999 -> 1000）。
	for iter := 0; iter < 8; iter++ {
		tailLen := origRunes - tailStart
		if headEnd+len(markerRunes)+tailLen <= opts.MaxChars {
			break
		}
		if len(markerRunes) >= opts.MaxChars {
			text := string(runes[:opts.MaxChars])
			return Result{
				Text:          text,
				Pruned:        true,
				OriginalRunes: origRunes,
				EmittedRunes:  opts.MaxChars,
				OmittedRunes:  origRunes - opts.MaxChars,
			}
		}

		avail := opts.MaxChars - len(markerRunes)
		keepTotal := headEnd + tailLen
		if keepTotal == 0 {
			headEnd = 0
			tailStart = origRunes
			break
		}
		newHead := min((headEnd*avail)/keepTotal, headEnd)
		newTailLen := avail - newHead
		if newTailLen > tailLen {
			newTailLen = tailLen
			newHead = avail - newTailLen
		}
		headEnd = newHead
		tailStart = origRunes - newTailLen
		omitted = tailStart - headEnd
		markerRunes = formatOmitMarker(omitted)
	}

	// 若多轮缩放后仍因提示位数增加多出个别码点，从头部微调兜底满足硬上限。
	for headEnd+len(markerRunes)+(origRunes-tailStart) > opts.MaxChars {
		if headEnd > 0 {
			headEnd--
		} else if tailStart < origRunes {
			tailStart++
		} else {
			text := string(runes[:opts.MaxChars])
			return Result{
				Text:          text,
				Pruned:        true,
				OriginalRunes: origRunes,
				EmittedRunes:  opts.MaxChars,
				OmittedRunes:  origRunes - opts.MaxChars,
			}
		}
		omitted = tailStart - headEnd
		markerRunes = formatOmitMarker(omitted)
	}

	var b strings.Builder
	b.Grow(len(cleaned))
	b.WriteString(string(runes[:headEnd]))
	b.WriteString(string(markerRunes))
	b.WriteString(string(runes[tailStart:]))
	text := b.String()

	return Result{
		Text:          text,
		Pruned:        true,
		OriginalRunes: origRunes,
		EmittedRunes:  utf8.RuneCountInString(text),
		OmittedRunes:  omitted,
	}
}

func normalizeOptions(opts Options) Options {
	def := config.Default().Output
	if opts.MaxChars <= 0 {
		opts.MaxChars = def.InlineMaxChars
	}
	if opts.HeadChars <= 0 && opts.TailChars <= 0 {
		// 仅指定 MaxChars 时沿用默认头尾比例（约 70% 头 / 25% 尾），为省略提示预留空间。
		opts.HeadChars = (opts.MaxChars * 70) / 100
		opts.TailChars = (opts.MaxChars * 25) / 100
	}
	if opts.HeadChars < 0 {
		opts.HeadChars = 0
	}
	if opts.TailChars < 0 {
		opts.TailChars = 0
	}
	return opts
}

func formatOmitMarker(omitted int) []rune {
	return []rune(fmt.Sprintf("\n\n[... 中间已省略 %d 字符 ...]\n\n", omitted))
}
