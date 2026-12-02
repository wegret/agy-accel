package exec

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/core/budget"
	"github.com/wegret/agy-accel/internal/core/pruner"
	"github.com/wegret/agy-accel/internal/infra/proc"
	"github.com/wegret/agy-accel/internal/infra/spill"
	"github.com/wegret/agy-accel/internal/tools/toolutil"
)

const (
	minCommands    = 1
	maxCommands    = 12
	minConcurrency = 1
	maxConcurrency = 8

	outputModeCompact = "compact"
	outputModeFull    = "full"

	defaultBudgetFloor = 128
	spillFooterReserve = 120
)

type Task struct {
	Name       string `json:"name,omitempty"`
	Command    string `json:"command"`
	Cwd        string `json:"cwd,omitempty"`
	TimeoutSec int    `json:"timeoutSec,omitempty"`
}

type Request struct {
	Cwd          string   `json:"cwd,omitempty"`
	Commands     []Task   `json:"commands"`
	Concurrency  int      `json:"concurrency,omitempty"`
	OutputMode   string   `json:"outputMode,omitempty"`
	MaxChars     int      `json:"maxChars,omitempty"`
	AllowedRoots []string `json:"-"` // 显式配置白名单时启用边界校验，默认为空即放行跨目录 cwd
}

type taskOutcome struct {
	name    string
	command string
	cwd     string
	res     proc.Result
}

// Execute 并发执行 1..12 条命令，校验所有 task.cwd 位于工作区内，按 compact/full 裁剪并按需落盘完整日志。
func Execute(
	ctx context.Context,
	outCfg config.OutputConfig,
	execCfg config.ExecConfig,
	spillStore *spill.Store,
	req Request,
) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	if len(req.Commands) < minCommands || len(req.Commands) > maxCommands {
		return "", fmt.Errorf("commands 数量 (%d) 必须在 %d..%d 之间", len(req.Commands), minCommands, maxCommands)
	}

	mode := strings.ToLower(strings.TrimSpace(req.OutputMode))
	if mode == "" {
		mode = outputModeCompact
	}
	if mode != outputModeCompact && mode != outputModeFull {
		return "", fmt.Errorf("不支持的 outputMode %q，仅支持 %s 或 %s", req.OutputMode, outputModeCompact, outputModeFull)
	}

	baseCwd, err := toolutil.ResolveBaseCwd(req.Cwd)
	if err != nil {
		return "", err
	}

	conc := resolveConcurrency(req.Concurrency, execCfg.DefaultConcurrency, len(req.Commands))
	maxChars := req.MaxChars
	if maxChars <= 0 {
		maxChars = outCfg.InlineMaxChars
	}
	if maxChars <= 0 {
		maxChars = config.Default().Output.InlineMaxChars
	}
	defaultTimeout := execCfg.DefaultTimeoutSec
	if defaultTimeout <= 0 {
		defaultTimeout = config.Default().Exec.DefaultTimeoutSec
	}

	outcomes := make([]taskOutcome, len(req.Commands))
	timeouts := make([]time.Duration, len(req.Commands))
	for i, task := range req.Commands {
		cmdLine := strings.TrimSpace(task.Command)
		if cmdLine == "" {
			return "", fmt.Errorf("commands[%d].command 不能为空", i)
		}
		name := strings.TrimSpace(task.Name)
		if name == "" {
			name = fmt.Sprintf("check-%d", i+1)
		}
		taskCwd := baseCwd
		if strings.TrimSpace(task.Cwd) != "" {
			resolved, err := toolutil.ResolveTargetPath(task.Cwd, baseCwd, req.AllowedRoots)
			if err != nil {
				return "", fmt.Errorf("commands[%d].cwd: %w", i, err)
			}
			taskCwd = resolved
		}
		tSec := task.TimeoutSec
		if tSec <= 0 {
			tSec = defaultTimeout
		}
		outcomes[i] = taskOutcome{name: name, command: cmdLine, cwd: taskCwd}
		timeouts[i] = time.Duration(tSec) * time.Second
	}

	jobs := make(chan int, len(req.Commands))
	for i := range req.Commands {
		jobs <- i
	}
	close(jobs)

	var wg sync.WaitGroup
	wg.Add(conc)
	for w := 0; w < conc; w++ {
		go func() {
			defer wg.Done()
			for idx := range jobs {
				item := &outcomes[idx]
				item.res = proc.RunShell(ctx, item.cwd, item.command, timeouts[idx])
			}
		}()
	}
	wg.Wait()

	passed := 0
	hasFailure := false
	hasProcTruncated := false
	for _, out := range outcomes {
		if !out.res.TimedOut && out.res.ExitCode == 0 {
			passed++
		} else {
			hasFailure = true
		}
		if out.res.Truncated {
			hasProcTruncated = true
		}
	}

	header := fmt.Sprintf("Checks: %d/%d passed", passed, len(outcomes))
	canSpill := spillStore != nil && spillStore.Enabled()

	var spillPath, spillFooter string
	if hasFailure && canSpill {
		spillPath, spillFooter = saveSpillLog(spillStore, outcomes)
	}

	reserve := 0
	if canSpill {
		if spillFooter != "" {
			reserve = utf8.RuneCountInString(spillFooter)
		} else {
			reserve = spillFooterReserve
		}
	}
	bodyBudget := maxChars - reserve
	if bodyBudget < 1 {
		bodyBudget = maxChars
	}

	var body string
	var outputPruned bool
	if mode == outputModeCompact {
		body, outputPruned = renderCompact(header, outcomes, bodyBudget)
	} else {
		body, outputPruned = renderFull(header, outcomes, bodyBudget)
	}
	if hasProcTruncated {
		outputPruned = true
	}

	if (hasFailure || outputPruned) && canSpill && spillPath == "" {
		spillPath, spillFooter = saveSpillLog(spillStore, outcomes)
	}

	if spillFooter != "" {
		footerRunes := utf8.RuneCountInString(spillFooter)
		if maxChars > footerRunes+16 {
			maxBody := maxChars - footerRunes
			if utf8.RuneCountInString(body) > maxBody {
				body = pruner.PruneMiddle(body, pruner.Options{MaxChars: maxBody}).Text
			}
		}
		return body + spillFooter, nil
	}
	return body, nil
}

func renderCompact(header string, outcomes []taskOutcome, maxChars int) (string, bool) {
	statusLines := make([]string, len(outcomes))
	var failIndices []int
	fixedRunes := utf8.RuneCountInString(header)

	for i, out := range outcomes {
		line := formatStatusLine(out)
		statusLines[i] = line
		fixedRunes += 1 + utf8.RuneCountInString(line)
		if out.res.TimedOut || out.res.ExitCode != 0 {
			failIndices = append(failIndices, i)
		}
	}

	pruned := false
	failSummaries := make(map[int]string, len(failIndices))
	if len(failIndices) > 0 {
		avail := max(maxChars-fixedRunes-len(failIndices), 0)
		demands := make([]int, len(failIndices))
		for k, idx := range failIndices {
			demands[k] = utf8.RuneCountInString(pruner.StripNoise(outcomes[idx].res.Combined))
		}
		allocs := budget.Allocate(demands, avail, defaultBudgetFloor)
		for k, idx := range failIndices {
			if demands[k] == 0 {
				continue
			}
			if allocs[k] <= 0 {
				pruned = true
				failSummaries[idx] = "[... 失败输出因总预算限制已省略 ...]"
				continue
			}
			summary := pruner.ExtractFailureSummary(outcomes[idx].res.Combined, allocs[k])
			if utf8.RuneCountInString(summary) < demands[k] {
				pruned = true
			}
			failSummaries[idx] = summary
		}
	}

	var b strings.Builder
	b.WriteString(header)
	for i := range outcomes {
		b.WriteByte('\n')
		b.WriteString(statusLines[i])
		if summary, ok := failSummaries[i]; ok && strings.TrimSpace(summary) != "" {
			b.WriteByte('\n')
			b.WriteString(summary)
		}
	}

	text := b.String()
	if maxChars > 0 && utf8.RuneCountInString(text) > maxChars {
		return pruner.PruneMiddle(text, pruner.Options{MaxChars: maxChars}).Text, true
	}
	return text, pruned
}

func renderFull(header string, outcomes []taskOutcome, maxChars int) (string, bool) {
	statusLines := make([]string, len(outcomes))
	cleanedOutputs := make([]string, len(outcomes))
	demands := make([]int, len(outcomes))
	fixedRunes := utf8.RuneCountInString(header)

	for i, out := range outcomes {
		statusLines[i] = formatStatusLine(out)
		fixedRunes += 1 + utf8.RuneCountInString(statusLines[i])
		cleaned := pruner.StripNoise(out.res.Combined)
		cleanedOutputs[i] = cleaned
		demands[i] = utf8.RuneCountInString(cleaned)
		if demands[i] > 0 {
			fixedRunes++
		}
	}

	avail := max(maxChars-fixedRunes, 0)
	allocs := budget.Allocate(demands, avail, defaultBudgetFloor)

	pruned := false
	var b strings.Builder
	b.WriteString(header)
	for i := range outcomes {
		b.WriteByte('\n')
		b.WriteString(statusLines[i])
		if demands[i] == 0 {
			continue
		}
		b.WriteByte('\n')
		if allocs[i] <= 0 {
			pruned = true
			b.WriteString("[... 输出因总预算限制已省略 ...]")
			continue
		}
		if allocs[i] < demands[i] {
			res := pruner.PruneMiddle(cleanedOutputs[i], pruner.Options{MaxChars: allocs[i]})
			if res.Pruned {
				pruned = true
			}
			b.WriteString(res.Text)
		} else {
			b.WriteString(cleanedOutputs[i])
		}
	}

	text := b.String()
	if maxChars > 0 && utf8.RuneCountInString(text) > maxChars {
		return pruner.PruneMiddle(text, pruner.Options{MaxChars: maxChars}).Text, true
	}
	return text, pruned
}

func formatStatusLine(out taskOutcome) string {
	if !out.res.TimedOut && out.res.ExitCode == 0 {
		return fmt.Sprintf("[PASS] %s (%dms)", out.name, out.res.DurationMs)
	}
	if out.res.TimedOut {
		return fmt.Sprintf("[FAIL] %s (exit=%d, %dms, timeout)", out.name, out.res.ExitCode, out.res.DurationMs)
	}
	return fmt.Sprintf("[FAIL] %s (exit=%d, %dms)", out.name, out.res.ExitCode, out.res.DurationMs)
}

func resolveConcurrency(reqConc, defaultConc, taskCount int) int {
	c := reqConc
	if c <= 0 {
		c = defaultConc
	}
	if c <= 0 {
		c = config.Default().Exec.DefaultConcurrency
	}
	c = min(max(c, minConcurrency), maxConcurrency)
	return min(c, max(taskCount, 1))
}

func saveSpillLog(store *spill.Store, outcomes []taskOutcome) (string, string) {
	var b strings.Builder
	for i, out := range outcomes {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "=== %s ===\ncommand: %s\nexit=%d duration=%dms timedOut=%v\n%s",
			out.name, out.command, out.res.ExitCode, out.res.DurationMs, out.res.TimedOut, out.res.Combined)
	}
	savedPath, err := store.Save("exec", b.String())
	if err != nil || savedPath == "" {
		return "", ""
	}
	return savedPath, "\n[完整命令日志已落盘: " + savedPath + "]"
}
