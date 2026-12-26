package worktree

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

func normalizeUpOptions(opts UpOptions) (UpOptions, error) {
	out := opts
	switch out.ReplicatePolicy {
	case "", ReplicatePolicyMissingOnly:
		out.ReplicatePolicy = ReplicatePolicyMissingOnly
	case ReplicatePolicyRefresh, ReplicatePolicyOff:
	default:
		return UpOptions{}, newError("up", CodeInvalidArgument, "", "unknown replicate policy %q", out.ReplicatePolicy)
	}
	for _, item := range out.ReplicateItems {
		switch item.Mode {
		case "", ReplicateModeCopy, ReplicateModeLink:
		default:
			return UpOptions{}, newError("up", CodeInvalidArgument, "", "unknown replicate mode %q for pattern %q", item.Mode, item.Pattern)
		}
	}
	return out, nil
}

// validateReplicateItems applies [ValidateReplicateItem] to each item with the
// manager's own roots and records the refused_hazard outcome for a hazard
// refusal. Up decides refusal only here, so its verdict cannot differ from the
// exported function's.
//
// DHF-REQ: keel/requirement-181 (keel/ac-782)
func (m *Manager) validateReplicateItems(items []ReplicateItem) error {
	for _, item := range items {
		if refusal, hazard := validateReplicateItem(m.repoRoot, m.worktreesDir, item); refusal != nil {
			if hazard {
				m.logReplicateHazard(item)
			}
			return refusal
		}
	}
	return nil
}

// ValidateReplicateItems applies [ValidateReplicateItem] to each item in order
// and returns the first refusal, or nil when every item is accepted.
//
// DHF-REQ: keel/requirement-181 (keel/ac-781)
func ValidateReplicateItems(repoRoot, worktreesDir string, items []ReplicateItem) error {
	for _, item := range items {
		if err := ValidateReplicateItem(repoRoot, worktreesDir, item); err != nil {
			return err
		}
	}
	return nil
}

// ValidateReplicateItem validates item.Pattern for a manager built with
// repoRoot and worktreesDir. It applies the same pattern and scope rule that
// [Manager.Up] runs before copying: it refuses an empty or absolute pattern, a
// pattern whose literal root escapes repoRoot, a worktreesDir equal to or
// outside repoRoot, and a pattern that reaches worktreesDir. It does not
// validate item.Mode.
//
// A refusal is an [*Error] with Op "up", [CodeInvalidArgument], and the
// "keel/worktree:" prefix. Pattern and scope refusals quote item.Pattern,
// except when item.Pattern is empty or worktreesDir cannot be made relative to
// repoRoot. Both directories are canonicalized as in [New].
// ValidateReplicateItem runs no git command, reads no file, and logs nothing.
//
// DHF-REQ: keel/requirement-181 (keel/ac-781)
func ValidateReplicateItem(repoRoot, worktreesDir string, item ReplicateItem) error {
	if refusal, _ := validateReplicateItem(canonical(repoRoot), canonical(worktreesDir), item); refusal != nil {
		return refusal
	}
	return nil
}

// validateReplicateItem is the refusal rule over already-canonical roots. hazard
// reports whether the refusal is a replication hazard the manager records as
// refused_hazard; an empty pattern is malformed input, not a hazard.
func validateReplicateItem(repoRoot, worktreesDir string, item ReplicateItem) (refusal *Error, hazard bool) {
	pattern := strings.TrimSpace(item.Pattern)
	if pattern == "" {
		return newError("up", CodeInvalidArgument, "", "replicate pattern must not be empty"), false
	}
	if filepath.IsAbs(pattern) {
		return newError("up", CodeInvalidArgument, "", "replicate pattern %q must be relative to the repository root", item.Pattern), true
	}
	clean := filepath.Clean(filepath.FromSlash(patternRoot(pattern)))
	if clean == "." || clean == string(filepath.Separator) || strings.HasPrefix(clean, ".."+string(filepath.Separator)) || clean == ".." {
		return newError("up", CodeInvalidArgument, "", "replicate pattern %q escapes the repository root", item.Pattern), true
	}
	worktreesRel, relErr := filepath.Rel(repoRoot, worktreesDir)
	if relErr != nil {
		return newError("up", CodeInvalidArgument, "", "worktrees directory %s is not relative to repository root %s", worktreesDir, repoRoot), true
	}
	worktreesRel = filepath.Clean(worktreesRel)
	if worktreesRel == "." || strings.HasPrefix(worktreesRel, ".."+string(filepath.Separator)) || clean == worktreesRel || strings.HasPrefix(clean, worktreesRel+string(filepath.Separator)) {
		return newError("up", CodeInvalidArgument, "", "replicate pattern %q reaches the worktrees parent %s", item.Pattern, worktreesRel), true
	}
	return nil, false
}

func patternRoot(pattern string) string {
	pattern = strings.TrimSpace(strings.TrimPrefix(filepath.ToSlash(pattern), "./"))
	cut := len(pattern)
	for _, marker := range []string{"**", "*", "?", "["} {
		if idx := strings.Index(pattern, marker); idx >= 0 && idx < cut {
			cut = idx
		}
	}
	root := strings.TrimRight(pattern[:cut], "/")
	if root == "" {
		return pattern
	}
	return root
}

// DHF-REQ: keel/requirement-157
func (m *Manager) replicate(ctx context.Context, op string, wt *Worktree, opts UpOptions) error {
	if opts.ReplicatePolicy == ReplicatePolicyOff || len(opts.ReplicateItems) == 0 {
		return nil
	}
	for _, item := range opts.ReplicateItems {
		result, err := m.replicateItem(ctx, op, wt.Path, opts.ReplicatePolicy, item)
		wt.Replication = append(wt.Replication, result)
		m.logReplicateResult(result)
		if err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) replicateItem(ctx context.Context, op, worktreePath string, policy ReplicatePolicy, item ReplicateItem) (ReplicateResult, error) {
	mode := item.Mode
	if mode == "" {
		mode = ReplicateModeCopy
	}
	result := ReplicateResult{Pattern: item.Pattern, Mode: mode}

	sources, exists, ignored, tracked, err := m.classifyReplicateSource(ctx, op, item.Pattern)
	if err != nil {
		return result, err
	}
	if len(sources) > 0 {
		result.Path = m.materializationRoot(item.Pattern, sources[0])
	} else {
		result.Path = literalPattern(item.Pattern)
	}
	switch {
	case tracked:
		result.Outcome = ReplicateOutcomeSkippedTracked
		return result, nil
	case !exists:
		result.Outcome = ReplicateOutcomeSkippedAbsent
		return result, nil
	case !ignored:
		result.Outcome = ReplicateOutcomeSkippedNotIgnored
		return result, nil
	}

	result.Eligible = len(sources)
	if mode == ReplicateModeLink {
		src := filepath.Join(m.repoRoot, filepath.FromSlash(result.Path))
		dst := filepath.Join(worktreePath, filepath.FromSlash(result.Path))
		if err := materializeLink(op, src, dst, policy); err != nil {
			return result, err
		}
		settleOutcome(worktreePath, &result, sources, ReplicateOutcomeLinked)
		return result, nil
	}
	for _, sourceRel := range sources {
		src := filepath.Join(m.repoRoot, filepath.FromSlash(sourceRel))
		dst := filepath.Join(worktreePath, filepath.FromSlash(sourceRel))
		if err := materializeCopy(op, src, dst, policy); err != nil {
			return result, err
		}
	}
	settleOutcome(worktreePath, &result, sources, ReplicateOutcomeCopied)
	return result, nil
}

// settleOutcome reports what actually reached the worktree rather than what the
// mode intended. `copied` and `linked` assert completeness, so an item covering
// fewer than its eligible candidates settles on [ReplicateOutcomePartial]
// instead — a caller that reads a success outcome for a 1-of-24,327
// materialization has no signal at all, which is worse than a hard failure.
//
// DHF-REQ: keel/requirement-160 (keel/ac-673)
func settleOutcome(worktreePath string, result *ReplicateResult, sources []string, complete ReplicateOutcome) {
	result.Materialized = materializedCount(worktreePath, sources)
	if result.Materialized < result.Eligible {
		result.Outcome = ReplicateOutcomePartial
		return
	}
	result.Outcome = complete
}

// materializedCount counts the eligible candidates reachable in the worktree.
// It calls lstat on each candidate, so a candidate that is itself a symlink
// counts without its target having to resolve, while a candidate reached THROUGH a
// materialized directory link still counts — the intermediate components of the
// path are followed either way.
func materializedCount(worktreePath string, sources []string) int {
	materialized := 0
	for _, sourceRel := range sources {
		if _, err := os.Lstat(filepath.Join(worktreePath, filepath.FromSlash(sourceRel))); err == nil {
			materialized++
		}
	}
	return materialized
}

func materializeLink(op, src, dst string, policy ReplicatePolicy) error {
	if policy == ReplicatePolicyMissingOnly {
		if _, statErr := os.Lstat(dst); statErr == nil {
			return nil
		} else if !os.IsNotExist(statErr) {
			return wrapError(op, CodeReplicateFailed, dst, statErr, "inspect replicated destination %s", dst)
		}
	}
	if policy == ReplicatePolicyRefresh {
		if err := os.RemoveAll(dst); err != nil {
			return wrapError(op, CodeReplicateFailed, dst, err, "refresh replicated destination %s", dst)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return wrapError(op, CodeReplicateFailed, dst, err, "create parent for replicated destination %s", dst)
	}
	if err := os.Symlink(src, dst); err != nil {
		return wrapError(op, CodeReplicateFailed, dst, err, "link replicated destination %s", dst)
	}
	return nil
}

func materializeCopy(op, src, dst string, policy ReplicatePolicy) error {
	if policy == ReplicatePolicyMissingOnly {
		if _, statErr := os.Lstat(dst); statErr == nil {
			return nil
		} else if !os.IsNotExist(statErr) {
			return wrapError(op, CodeReplicateFailed, dst, statErr, "inspect replicated destination %s", dst)
		}
	}
	if policy == ReplicatePolicyRefresh {
		if err := os.RemoveAll(dst); err != nil {
			return wrapError(op, CodeReplicateFailed, dst, err, "refresh replicated destination %s", dst)
		}
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return wrapError(op, CodeReplicateFailed, dst, err, "create parent for replicated destination %s", dst)
	}
	if err := copyPath(src, dst); err != nil {
		return wrapError(op, CodeReplicateFailed, dst, err, "copy replicated destination %s", dst)
	}
	return nil
}

func (m *Manager) classifyReplicateSource(ctx context.Context, op, pattern string) (paths []string, exists, ignored, tracked bool, err error) {
	pattern = strings.TrimSpace(pattern)
	trackedOut, err := m.run(ctx, op, m.repoRoot, "ls-files", "-z", "--", pattern)
	if err != nil {
		return nil, false, false, false, err
	}
	trackedLines := nulSeparatedPaths(trackedOut)

	ignoredOut, err := m.run(ctx, op, m.repoRoot, "ls-files", "-z", "--others", "--ignored", "--exclude-standard", "--", pattern)
	if err != nil {
		return nil, false, false, false, err
	}
	if ignoredLines := nulSeparatedPaths(ignoredOut); len(ignoredLines) > 0 {
		return ignoredLines, true, true, false, nil
	}

	rel := literalPattern(pattern)
	if _, statErr := os.Lstat(filepath.Join(m.repoRoot, filepath.FromSlash(rel))); statErr == nil {
		return []string{rel}, true, false, len(trackedLines) > 0, nil
	} else if !os.IsNotExist(statErr) {
		return nil, false, false, false, wrapError(op, CodeReplicateFailed, rel, statErr, "inspect replicated source %s", rel)
	}
	return nil, false, false, len(trackedLines) > 0, nil
}

// nulSeparatedPaths splits `git ls-files -z` output into its paths. The names
// are taken byte for byte: no trimming and no unquoting, because -z output is
// neither padded nor C-quoted, so a name with edge spaces, a quote, a newline or
// non-ASCII bytes is the exact repository-relative path.
//
// DHF-REQ: keel/requirement-157 (keel/ac-783)
func nulSeparatedPaths(out string) []string {
	var paths []string
	for _, path := range strings.Split(out, "\x00") {
		if path != "" {
			paths = append(paths, path)
		}
	}
	return paths
}

// materializationRoot resolves the path an item materializes at from the item's
// shape on disk, never from how its pattern happens to be spelled. A pattern
// naming a directory materializes that whole directory whether it is written
// `d`, `d/`, or `d/**`; only a pattern that names no directory falls back to the
// matched member. Reading the suffix instead made `d` link one member file and
// report the same outcome as the complete `d/` materialization.
//
// DHF-REQ: keel/requirement-160 (keel/ac-671)
func (m *Manager) materializationRoot(pattern, first string) string {
	root := patternRoot(pattern)
	if root == "" {
		return first
	}
	info, err := os.Lstat(filepath.Join(m.repoRoot, filepath.FromSlash(root)))
	if err == nil && info.IsDir() {
		return root
	}
	return first
}

func literalPattern(pattern string) string {
	return strings.Trim(strings.TrimPrefix(filepath.ToSlash(strings.TrimSpace(pattern)), "./"), "/")
}

// copyPath reproduces one candidate. A symlink is reproduced as a symlink
// carrying the same target string — never dereferenced — the way `cp -a` and
// `rsync -a` do it: dereferencing turned a directory symlink into a read of a
// directory file descriptor and aborted bring-up outright.
//
// DHF-REQ: keel/requirement-160 (keel/ac-672)
func copyPath(src, dst string) error {
	info, err := os.Lstat(src)
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&os.ModeSymlink != 0:
		return copySymlink(src, dst)
	case info.IsDir():
		return errors.New("directory copy requires ignored file candidates")
	}
	return copyFile(src, dst, info.Mode())
}

// copySymlink recreates a link rather than its target. The destination is
// unlinked first because a symlink cannot be truncated into place the way a
// regular file can.
func copySymlink(src, dst string) error {
	target, err := os.Readlink(src)
	if err != nil {
		return err
	}
	if err := os.Remove(dst); err != nil && !os.IsNotExist(err) {
		return err
	}
	return os.Symlink(target, dst)
}

func copyFile(src, dst string, mode os.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode.Perm())
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	closeErr := out.Close()
	return errors.Join(copyErr, closeErr)
}

func (m *Manager) logReplicateResult(result ReplicateResult) {
	if m.logger == nil {
		return
	}
	m.logger.Info("worktree replicate item",
		"pattern", result.Pattern,
		"path", result.Path,
		"mode", string(result.Mode),
		"outcome", string(result.Outcome),
		"eligible", result.Eligible,
		"materialized", result.Materialized,
	)
}

func (m *Manager) logReplicateHazard(item ReplicateItem) {
	mode := item.Mode
	if mode == "" {
		mode = ReplicateModeCopy
	}
	m.logReplicateResult(ReplicateResult{
		Pattern: item.Pattern,
		Mode:    mode,
		Outcome: ReplicateOutcomeRefusedHazard,
	})
}
