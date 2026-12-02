package patch

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/wegret/agy-accel/internal/config"
	"github.com/wegret/agy-accel/internal/core/patcher"
	"github.com/wegret/agy-accel/internal/core/pruner"
	"github.com/wegret/agy-accel/internal/infra/fsutil"
	"github.com/wegret/agy-accel/internal/infra/proc"
	"github.com/wegret/agy-accel/internal/infra/spill"
	"github.com/wegret/agy-accel/internal/tools/toolutil"
)

const (
	minEdits = 1
	maxEdits = 50
)

// 包级变量便于单测注入落盘失败，验证多文件原子回滚行为。
var writeFileAtomic = fsutil.WriteFileAtomic

type FileEdit struct {
	Path      string         `json:"path"`
	Hunks     []patcher.Hunk `json:"hunks,omitempty"`
	Create    *string        `json:"create,omitempty"`
	Overwrite bool           `json:"overwrite,omitempty"`
}

type Request struct {
	Cwd              string     `json:"cwd,omitempty"`
	Edits            []FileEdit `json:"edits"`
	BestEffort       bool       `json:"bestEffort,omitempty"`
	DryRun           bool       `json:"dryRun,omitempty"`
	Verify           string     `json:"verify,omitempty"`
	VerifyTimeoutSec int        `json:"verifyTimeoutSec,omitempty"`
	AllowedRoots     []string   `json:"-"` // 显式配置白名单时启用边界校验，默认为空即放行跨目录路径
}

type stagedEdit struct {
	displayPath string
	absPath     string
	action      string
	applied     int
	newContent  string
	errMsg      string
	existed     bool
	origBytes   []byte
	origPerm    os.FileMode
}

// Execute 先在内存中全量校验并预演多文件修改，严格校验工作区边界后再原子落盘并可选运行内联 verify。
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
	if len(req.Edits) < minEdits || len(req.Edits) > maxEdits {
		return "", fmt.Errorf("edits 数量 (%d) 必须在 %d..%d 之间", len(req.Edits), minEdits, maxEdits)
	}

	baseCwd, err := toolutil.ResolveBaseCwd(req.Cwd)
	if err != nil {
		return "", err
	}

	seenPaths := make(map[string]int, len(req.Edits))
	staged := make([]stagedEdit, len(req.Edits))

	for i, edit := range req.Edits {
		rawPath := strings.TrimSpace(edit.Path)
		if rawPath == "" {
			return "", fmt.Errorf("edits[%d].path 不能为空", i)
		}
		hasCreate := edit.Create != nil
		hasHunks := len(edit.Hunks) > 0
		if hasCreate == hasHunks {
			return "", fmt.Errorf("edits[%d] (%s) 必须且仅能指定 create 或非空 hunks 其中之一", i, rawPath)
		}

		resolved, err := toolutil.ResolveTargetPath(rawPath, baseCwd, req.AllowedRoots)
		if err != nil {
			return "", fmt.Errorf("edits[%d]: %w", i, err)
		}
		dedupKey := normalizePathKey(resolved)
		if prevIdx, exists := seenPaths[dedupKey]; exists {
			return "", fmt.Errorf("edits[%d] (%s) 与 edits[%d] 指向同一目标文件", i, rawPath, prevIdx)
		}
		seenPaths[dedupKey] = i

		staged[i] = stagedEdit{displayPath: rawPath, absPath: resolved}
	}

	for i, edit := range req.Edits {
		item := &staged[i]
		if edit.Create != nil {
			stageCreate(item, *edit.Create, edit.Overwrite)
		} else {
			stageHunks(item, edit.Hunks)
		}
	}

	var okIndices, failIndices []int
	for i := range staged {
		if staged[i].errMsg == "" {
			okIndices = append(okIndices, i)
		} else {
			failIndices = append(failIndices, i)
		}
	}

	if !req.BestEffort && len(failIndices) > 0 {
		return "", errors.New(formatAtomicFailure(staged, failIndices))
	}

	if !req.DryRun {
		var writeSucceeded, writeFailed []int
		for _, idx := range okIndices {
			item := &staged[idx]
			if err := writeFileAtomic(item.absPath, []byte(item.newContent), 0o644); err != nil {
				item.errMsg = fmt.Sprintf("原子写入失败: %v", err)
				writeFailed = append(writeFailed, idx)
				if !req.BestEffort {
					rbErrs := rollbackWritten(staged, writeSucceeded)
					if len(rbErrs) == 0 {
						return "", fmt.Errorf("写入文件 %s 失败（已回滚此前写入的 %d 个文件）: %w", item.displayPath, len(writeSucceeded), err)
					}
					return "", fmt.Errorf("写入文件 %s 失败: %w；回滚不完整（请手动核查）: %s", item.displayPath, err, strings.Join(rbErrs, "; "))
				}
				continue
			}
			writeSucceeded = append(writeSucceeded, idx)
		}
		okIndices = writeSucceeded
		failIndices = append(failIndices, writeFailed...)
	}

	if req.BestEffort && len(failIndices) > 0 {
		return formatBestEffortSummary(staged, okIndices, failIndices, req.DryRun), nil
	}

	summary := formatSuccessSummary(staged, okIndices, req.DryRun)
	if verifyCmd := strings.TrimSpace(req.Verify); !req.DryRun && verifyCmd != "" {
		summary += "\n" + runInlineVerify(ctx, outCfg, execCfg, spillStore, baseCwd, verifyCmd, req.VerifyTimeoutSec, summary)
	}
	return summary, nil
}

func stageCreate(item *stagedEdit, content string, overwrite bool) {
	info, err := os.Stat(item.absPath)
	if err == nil {
		if info.IsDir() {
			item.errMsg = "目标路径已存在且为目录，无法写入"
			return
		}
		if !overwrite {
			item.errMsg = "目标文件已存在且 overwrite=false"
			return
		}
		orig, readErr := os.ReadFile(item.absPath)
		if readErr != nil {
			item.errMsg = fmt.Sprintf("读取覆盖前原文件失败: %v", readErr)
			return
		}
		item.existed = true
		item.origBytes = orig
		item.origPerm = info.Mode().Perm()
		item.action = "overwritten"
		item.newContent = content
		return
	}
	if errors.Is(err, os.ErrNotExist) {
		item.existed = false
		item.action = "created"
		item.newContent = content
		return
	}
	item.errMsg = fmt.Sprintf("检查目标文件失败: %v", err)
}

func stageHunks(item *stagedEdit, hunks []patcher.Hunk) {
	info, statErr := os.Stat(item.absPath)
	raw, err := os.ReadFile(item.absPath)
	if err != nil {
		item.errMsg = fmt.Sprintf("读取文件失败: %v", err)
		return
	}
	patched, applied, err := patcher.ApplyHunks(string(raw), hunks)
	if err != nil {
		item.errMsg = err.Error()
		return
	}
	item.existed = true
	item.origBytes = raw
	if statErr == nil {
		item.origPerm = info.Mode().Perm()
	} else {
		item.origPerm = 0o644
	}
	item.action = "patched"
	item.applied = applied
	item.newContent = patched
}

// rollbackWritten 按写入逆序恢复已落盘文件或删除本次新建文件，保证默认多文件补丁的事务一致性。
func rollbackWritten(staged []stagedEdit, writtenIndices []int) []string {
	var errs []string
	for i := len(writtenIndices) - 1; i >= 0; i-- {
		item := staged[writtenIndices[i]]
		if item.existed {
			if err := fsutil.WriteFileAtomic(item.absPath, item.origBytes, item.origPerm); err != nil {
				errs = append(errs, fmt.Sprintf("恢复 %s 失败: %v", item.displayPath, err))
			}
		} else {
			if err := os.Remove(item.absPath); err != nil && !errors.Is(err, os.ErrNotExist) {
				errs = append(errs, fmt.Sprintf("删除新建文件 %s 失败: %v", item.displayPath, err))
			}
		}
	}
	return errs
}

func runInlineVerify(
	ctx context.Context,
	outCfg config.OutputConfig,
	execCfg config.ExecConfig,
	spillStore *spill.Store,
	cwd string,
	verifyCmd string,
	timeoutSec int,
	patchSummary string,
) string {
	if timeoutSec <= 0 {
		timeoutSec = execCfg.DefaultTimeoutSec
	}
	if timeoutSec <= 0 {
		timeoutSec = config.Default().Exec.DefaultTimeoutSec
	}

	res := proc.RunShell(ctx, cwd, verifyCmd, time.Duration(timeoutSec)*time.Second)
	if !res.TimedOut && res.ExitCode == 0 {
		return fmt.Sprintf("[verify PASS (%dms)]", res.DurationMs)
	}

	statusDesc := fmt.Sprintf("exit=%d, %dms", res.ExitCode, res.DurationMs)
	if res.TimedOut {
		statusDesc = fmt.Sprintf("timeout, exit=%d, %dms", res.ExitCode, res.DurationMs)
	}
	header := fmt.Sprintf("[verify FAIL (%s)]", statusDesc)

	var spillFooter string
	if spillStore != nil && spillStore.Enabled() {
		if savedPath, err := spillStore.Save("verify", res.Combined); err == nil && savedPath != "" {
			spillFooter = fmt.Sprintf("\n完整构建输出已落盘: %s", savedPath)
		}
	}

	maxChars := outCfg.InlineMaxChars
	if maxChars <= 0 {
		maxChars = config.Default().Output.InlineMaxChars
	}
	overhead := utf8.RuneCountInString(patchSummary) + 1 +
		utf8.RuneCountInString(header) +
		utf8.RuneCountInString(spillFooter)
	if maxChars <= overhead+1 {
		return header + spillFooter
	}

	extracted := pruner.ExtractFailureSummary(res.Combined, maxChars-overhead-1)
	if strings.TrimSpace(extracted) == "" {
		return header + spillFooter
	}
	return header + "\n" + extracted + spillFooter
}

func normalizePathKey(p string) string {
	key := filepath.Clean(p)
	if abs, err := filepath.Abs(key); err == nil {
		key = abs
	}
	if runtime.GOOS == "windows" {
		key = strings.ToLower(key)
	}
	return key
}

func formatAtomicFailure(staged []stagedEdit, failIndices []int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "原子补丁预演失败（未修改任何文件，%d/%d 文件失败）：", len(failIndices), len(staged))
	for _, idx := range failIndices {
		item := staged[idx]
		fmt.Fprintf(&b, "\n[FAIL] %s: %s", item.displayPath, item.errMsg)
	}
	return b.String()
}

func formatBestEffortSummary(staged []stagedEdit, okIndices, failIndices []int, dryRun bool) string {
	var b strings.Builder
	prefix := "Patch (bestEffort)"
	if dryRun {
		prefix = "Patch (bestEffort, dryRun)"
	}
	fmt.Fprintf(&b, "%s: %d/%d succeeded, %d failed", prefix, len(okIndices), len(staged), len(failIndices))
	for _, idx := range okIndices {
		fmt.Fprintf(&b, "\n%s", formatEditLine(staged[idx], dryRun))
	}
	for _, idx := range failIndices {
		item := staged[idx]
		fmt.Fprintf(&b, "\n[FAIL] %s: %s", item.displayPath, item.errMsg)
	}
	return b.String()
}

func formatSuccessSummary(staged []stagedEdit, okIndices []int, dryRun bool) string {
	var b strings.Builder
	if dryRun {
		fmt.Fprintf(&b, "Patch [dryRun]: %d/%d validated", len(okIndices), len(staged))
	} else {
		fmt.Fprintf(&b, "Patch: %d/%d applied", len(okIndices), len(staged))
	}
	for _, idx := range okIndices {
		fmt.Fprintf(&b, "\n%s", formatEditLine(staged[idx], dryRun))
	}
	return b.String()
}

func formatEditLine(item stagedEdit, dryRun bool) string {
	tag := "[OK]"
	if dryRun {
		tag = "[DRY-RUN]"
	}
	if item.action == "patched" {
		return fmt.Sprintf("%s %s (patched, %d hunks)", tag, item.displayPath, item.applied)
	}
	return fmt.Sprintf("%s %s (%s)", tag, item.displayPath, item.action)
}
