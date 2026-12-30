// Package out defines what gatehaul prints: exit codes, stable error codes and
// diagnostic checks. Every problem carries a Fix, the command or action that
// resolves it, because the reader is often an agent that cannot ask.
package out

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"
)

// Exit codes shared by every command (docs/SPEC.md §3).
const (
	ExitOK           = 0 // success, or green verdict
	ExitRed          = 1 // the job ran and failed
	ExitUsage        = 2 // bad invocation; also the Claude Code Stop hook's "block" code
	ExitRunning      = 3 // still running: call wait with the returned id
	ExitFalseGreen   = 4 // the gate cannot prove the tests ran
	ExitInfra        = 5 // infrastructure or environment problem, see Fix
	ExitPatchRefused = 6 // the patch from a gen job was refused
)

// Code is a stable, machine-readable error code. Codes never change meaning
// once released; add new ones instead.
type Code string

const (
	CodeUsage          Code = "usage"
	CodeGHMissing      Code = "gh_missing"
	CodeGHTooOld       Code = "gh_too_old"
	CodeGHError        Code = "gh_error"
	CodeNotLoggedIn    Code = "not_logged_in"
	CodeScopeMissing   Code = "scope_missing"
	CodeRateLimited    Code = "rate_limited"
	CodeNetwork        Code = "network"
	CodeGitMissing     Code = "git_missing"
	CodeGitTooOld      Code = "git_too_old"
	CodeNotGitRepo     Code = "not_git_repo"
	CodeNoGitHubRemote Code = "no_github_remote"
	CodeNoCommit       Code = "no_commit"
	CodeDirtyTree      Code = "dirty_tree"
	CodeUntracked      Code = "untracked_files"
	CodeNoGate         Code = "no_gate"
	CodeGateSubdir     Code = "gate_in_subdirectory"
	CodeNoHosts        Code = "no_hosts"
	CodeSkipped        Code = "skipped"
	// The gatehaul on PATH is missing or is another binary: next: lines name
	// the running one by its full path.
	CodeNotOnPath Code = "not_on_path"

	// The submit answer was lost (the job may exist), and the host-related codes.
	CodeOutcomeUnknown     Code = "outcome_unknown"
	CodeHostReplaced       Code = "host_replaced"
	CodeHostGone           Code = "host_gone"
	CodeNoSuchJob          Code = "no_such_job"
	CodeAmbiguousJob       Code = "ambiguous_job"
	CodeWrongRepo          Code = "wrong_repo"
	CodeConfirmationNeeded Code = "confirmation_required"
	CodeHostUnreachable    Code = "host_unreachable"
	CodeHostState          Code = "host_state"
	CodeRunnerError        Code = "runner_error"
	CodeMissingTool        Code = "missing_tool"
	CodeTooManyHosts       Code = "too_many_hosts"
	CodeBundleFailed       Code = "bundle_failed"
	CodeCacheError         Code = "cache_error"
	CodeLockBusy           Code = "lock_busy"
	CodeCreateFailed       Code = "create_failed"
	CodeCreateUnknown      Code = "create_unknown"
	CodeInterrupted        Code = "interrupted"

	// Patches of gen jobs (M3). patch_refused, patch_conflict and
	// patch_too_large exit 6; patch_mismatch (the sha256 is not the one the
	// host reported) and patch_error (git failed while checking or applying)
	// exit 5. no_patch means the job is not a gen job or did not succeed;
	// job_not_finished means it has not ended yet. stale_base (exit 6) means
	// the working tree is not the commit the job ran on, and the patch touches
	// files that differ between the two.
	CodePatchRefused  Code = "patch_refused"
	CodePatchConflict Code = "patch_conflict"
	CodePatchTooLarge Code = "patch_too_large"
	CodePatchMismatch Code = "patch_mismatch"
	CodePatchError    Code = "patch_error"
	CodeNoPatch       Code = "no_patch"
	CodeJobNotDone    Code = "job_not_finished"
	CodeStaleBase     Code = "stale_base"

	// Verdicts of gate jobs. All of them exit 4 except no_gate_parser and
	// gate_toml_unsupported, which refuse to start (exit 2).
	// zero_tests: no test was executed. below_ratchet: fewer tests than the
	// ratchet. tree_dirty_after: the command changed tracked files.
	// unverifiable: the tests could not be counted. failed_tests_reported: the
	// command exited 0 but its report holds failed tests. policy_changed: the
	// gate (command, parser, directory) is not the one approved on first use.
	CodeZeroTests       Code = "zero_tests"
	CodeBelowRatchet    Code = "below_ratchet"
	CodeTreeDirtyAfter  Code = "tree_dirty_after"
	CodeUnverifiable    Code = "unverifiable"
	CodeFailedTests     Code = "failed_tests_reported"
	CodePolicyChanged   Code = "policy_changed"
	CodeNoGateParser    Code = "no_gate_parser"
	CodeGateTomlPlanned Code = "gate_toml_unsupported"
	CodeRatchetError    Code = "ratchet_error"
)

// Level is the severity of a check.
type Level string

const (
	LevelOK      Level = "ok"
	LevelWarning Level = "warning"
	LevelError   Level = "error"
	LevelSkipped Level = "skipped" // not run because an earlier check failed
)

// Check is one diagnostic line. A warning or an error without a Fix is a bug
// in gatehaul, which Validate reports.
type Check struct {
	Name    string `json:"name"`
	Level   Level  `json:"level"`
	Code    Code   `json:"code,omitempty"`
	Message string `json:"message"`
	Fix     string `json:"fix,omitempty"`
}

// OK returns a passing check.
func OK(name, message string) Check {
	return Check{Name: name, Level: LevelOK, Message: message}
}

// Warn returns a warning: gatehaul can work, but probably not as intended.
func Warn(name string, code Code, message, fix string) Check {
	return Check{Name: name, Level: LevelWarning, Code: code, Message: message, Fix: fix}
}

// Fail returns an error: gatehaul cannot work until it is fixed.
func Fail(name string, code Code, message, fix string) Check {
	return Check{Name: name, Level: LevelError, Code: code, Message: message, Fix: fix}
}

// Skip returns a check that was not run, and names the check it depends on.
func Skip(name, dependsOn string) Check {
	return Check{Name: name, Level: LevelSkipped, Code: CodeSkipped, Message: "not checked: fix " + dependsOn + " first"}
}

// Validate reports a check that would leave the reader without a way forward.
func (c Check) Validate() error {
	switch c.Level {
	case LevelOK, LevelSkipped:
		return nil
	case LevelWarning, LevelError:
		if strings.TrimSpace(c.Fix) == "" {
			return fmt.Errorf("check %q: level %s without a fix", c.Name, c.Level)
		}
		if c.Code == "" {
			return fmt.Errorf("check %q: level %s without a code", c.Name, c.Level)
		}
		return nil
	default:
		return fmt.Errorf("check %q: unknown level %q", c.Name, c.Level)
	}
}

// Error is an error that tells the user what to do next.
type Error struct {
	Code    Code
	Message string
	Fix     string
	Exit    int
	// ID is the job the error is about, when a job already exists: an agent
	// that only reads the JSON can still wait on it.
	ID string
}

func (e *Error) Error() string { return e.Message }

// WriteJSON writes v as indented JSON followed by a newline.
func WriteJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

// SafeText replaces what could move the cursor or start a line in text that
// comes from a host, a job, gh or git: C0 and C1 control characters, and the
// Unicode line separators.
func SafeText(s string) string {
	return strings.Map(func(r rune) rune {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) || r == 0x2028 || r == 0x2029 {
			return '?'
		}
		return r
	}, s)
}

// OneLine is SafeText with every run of white space turned into one space.
func OneLine(s string) string {
	return SafeText(strings.Join(strings.Fields(s), " "))
}

// WriteError prints an error for humans (text) or agents (JSON). The text form
// always ends with a "Fix:" line when a fix is known. The message is put on one
// line: it may quote a host, and a second line could pass for another "Fix:".
func WriteError(w io.Writer, asJSON bool, e *Error) {
	if asJSON {
		_ = WriteJSON(w, struct {
			Error   bool   `json:"error"`
			Code    Code   `json:"code"`
			Message string `json:"message"`
			Fix     string `json:"fix,omitempty"`
			ID      string `json:"id,omitempty"`
		}{true, e.Code, e.Message, e.Fix, e.ID})
		return
	}
	fmt.Fprintf(w, "error: %s\n", OneLine(e.Message))
	if e.Fix != "" {
		fmt.Fprintf(w, "Fix: %s\n", e.Fix)
	}
}
