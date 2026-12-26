package worktree

import (
	"errors"
	"fmt"
	"strings"
)

// ErrorCode classifies a failure. The numeric values are the exit-code
// taxonomy keel's worktree shell scripts already established, so a command
// wrapper can map an [*Error] straight onto a process exit status.
type ErrorCode int

// DHF-REQ: keel/requirement-114
const (
	// CodeGit reports an underlying git failure, unreadable git output, or an
	// unclassified worktree filesystem error such as an unexpected stat failure.
	CodeGit ErrorCode = 1
	// CodeNotInRepository is a path or working directory that is not inside a
	// git repository.
	CodeNotInRepository ErrorCode = 2
	// CodeInvalidArgument reports an invalid caller-supplied value, such as an
	// unsafe work-item name, an option-like base ref or branch prefix, an
	// unknown policy or mode, or a refused replication pattern.
	CodeInvalidArgument ErrorCode = 64
	// CodeConflict reports a path, branch, or registration mismatch. [Manager.Up]
	// returns it when the target path is occupied by an unowned checkout or the
	// requested branch is checked out elsewhere. [Manager.Compare] and
	// [Manager.ResetToBase] return it when the target path is not registered
	// with this repository, and [Manager.ResetToBase] also returns it when the
	// checkout is on a different branch.
	CodeConflict ErrorCode = 65
	// CodeBlocked reports a safety refusal. [Manager.Down] returns it with a
	// populated [Error.Blockers] report when work, registration state, the
	// current working directory, content that cannot be unlinked, or an
	// inspection failure blocks removal. [Manager.ResetToBase] returns it with a
	// nil Blockers field when the branch has commits not in its base ref.
	CodeBlocked ErrorCode = 66
	// CodeBranchMissing reports a missing local branch or a base ref that does
	// not resolve to a commit. [Manager.DeleteBranch] and
	// [Manager.ForceDeleteBranch] return it when the target branch does not
	// exist. [Manager.Up] and [Manager.ResetToBase] return it when the
	// configured or fallback base ref does not resolve.
	CodeBranchMissing ErrorCode = 67
	// CodeReplicateFailed is an eligible declared item that could not be
	// materialized in the worktree, or a materialized item tear-down could not
	// clear back out of it.
	CodeReplicateFailed ErrorCode = 68
)

// String renders the code as its lower-case taxonomy name.
func (c ErrorCode) String() string {
	switch c {
	case CodeGit:
		return "git"
	case CodeNotInRepository:
		return "not_in_repository"
	case CodeInvalidArgument:
		return "invalid_argument"
	case CodeConflict:
		return "conflict"
	case CodeBlocked:
		return "blocked"
	case CodeBranchMissing:
		return "branch_missing"
	case CodeReplicateFailed:
		return "replicate_failed"
	default:
		return "unknown"
	}
}

// ExitCodeSpec describes one public worktree exit-code taxonomy row.
// DHF-REQ: keel/requirement-114
type ExitCodeSpec struct {
	// Code is the numeric process status returned for this failure class.
	Code ErrorCode
	// Meaning is the generated-help description of the failure class.
	Meaning string
}

// ExitCodeTaxonomy returns the public worktree exit-code taxonomy in display
// order. The Code fields are the ErrorCode constants the verbs return.
//
// DHF-REQ: keel/requirement-114
func ExitCodeTaxonomy() []ExitCodeSpec {
	return []ExitCodeSpec{
		{Code: CodeGit, Meaning: "underlying git failure or unclassified worktree failure"},
		{Code: CodeNotInRepository, Meaning: "current directory is not inside a git repository"},
		{Code: CodeInvalidArgument, Meaning: "invalid worktree argument or option"},
		{Code: CodeConflict, Meaning: "path, registration, or branch/worktree conflict"},
		{Code: CodeBlocked, Meaning: "checkout cannot be removed because work or stale state blocks removal"},
		{Code: CodeBranchMissing, Meaning: "requested branch is required but does not exist"},
		{Code: CodeReplicateFailed, Meaning: "declared gitignored item could not be replicated into the checkout"},
	}
}

// Error is every failure this package returns. Callers branch on Code (or map
// it onto an exit status); Blockers is populated only for [CodeBlocked].
// DHF-REQ: keel/requirement-113, keel/requirement-114
type Error struct {
	// Op is the operation that failed, e.g. "up" or "down".
	Op string
	// Code classifies the failure.
	Code ErrorCode
	// Path is the filesystem path the failure concerns, such as a worktree
	// directory, repository root, or replicated item path. Empty when no
	// specific path applies.
	Path string
	// Message states the failure in the caller's terms.
	Message string
	// Blockers lists the blocking items behind a [Manager.Down] refusal with
	// [CodeBlocked]. It is nil for [Manager.ResetToBase] refusals and for every
	// other error code.
	Blockers *BlockerReport
	// Err is the wrapped cause, if any.
	Err error
}

// Error renders the failure with keel/worktree's package-path prefix.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("keel/worktree: ")
	if e.Op != "" {
		b.WriteString(e.Op)
		b.WriteString(": ")
	}
	b.WriteString(e.Message)
	if e.Err != nil {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	return b.String()
}

// Unwrap returns the wrapped cause so errors.Is and errors.As see through it.
func (e *Error) Unwrap() error { return e.Err }

// ExitCode returns the numeric taxonomy value of the failure's code.
func (e *Error) ExitCode() int { return int(e.Code) }

// CodeOf reports the [ErrorCode] carried by err, or zero when err is nil or is
// not an [*Error].
func CodeOf(err error) ErrorCode {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	return 0
}

func newError(op string, code ErrorCode, path, format string, args ...any) *Error {
	return &Error{Op: op, Code: code, Path: path, Message: fmt.Sprintf(format, args...)}
}

func wrapError(op string, code ErrorCode, path string, err error, format string, args ...any) *Error {
	return &Error{Op: op, Code: code, Path: path, Message: fmt.Sprintf(format, args...), Err: err}
}
