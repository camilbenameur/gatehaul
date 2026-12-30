package patch

import (
	"context"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"
	"time"
	"unicode"

	"github.com/camilbenameur/gatehaul/internal/ghx"
)

const gitTimeout = 2 * time.Minute

var errNoEnvRunner = errors.New("patch: the runner cannot set environment variables (it must implement ghx.EnvRunner)")

// gitCmd runs git through a ghx.Runner. Every call disables hooks and the
// user's quoting of paths; unless worktree is set, it also pins the settings
// that would change how blobs and names are read (line endings, case).
type gitCmd struct {
	r        ghx.Runner
	dir      string
	env      []string
	worktree bool
}

func (g gitCmd) argv(args []string) []string {
	argv := []string{"git"}
	if g.dir != "" {
		argv = append(argv, "-C", g.dir)
	}
	argv = append(argv, "-c", "core.hooksPath=", "-c", "core.quotepath=false")
	if !g.worktree {
		argv = append(argv, "-c", "core.autocrlf=false", "-c", "core.safecrlf=false", "-c", "core.ignorecase=false")
	}
	return append(argv, args...)
}

func (g gitCmd) run(ctx context.Context, stdin io.Reader, args ...string) (ghx.Result, error) {
	argv := g.argv(args)
	if len(g.env) == 0 {
		return g.r.Run(ctx, argv, stdin, gitTimeout)
	}
	er, ok := g.r.(ghx.EnvRunner)
	if !ok {
		return ghx.Result{}, errNoEnvRunner
	}
	return er.RunEnv(ctx, g.env, argv, stdin, gitTimeout)
}

// out runs git and returns its stdout; a non-zero exit is an error. The runner
// keeps at most its first 8 MiB of output, and out hands back that start
// without complaint: use outAll when a cut-off answer would be wrong.
func (g gitCmd) out(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	res, err := g.run(ctx, stdin, args...)
	if err != nil {
		return nil, fmt.Errorf("patch: git %s: %w", args[0], err)
	}
	if !res.OK() {
		return nil, fmt.Errorf("patch: git %s: exit %d: %s", args[0], res.ExitCode, oneLine(res.Stderr))
	}
	return res.Stdout, nil
}

// outAll is out for a command whose whole answer matters, such as a list of
// paths: output that the runner had to cut is an error.
func (g gitCmd) outAll(ctx context.Context, stdin io.Reader, args ...string) ([]byte, error) {
	res, err := g.run(ctx, stdin, args...)
	if err != nil {
		return nil, fmt.Errorf("patch: git %s: %w", args[0], err)
	}
	if !res.OK() {
		return nil, fmt.Errorf("patch: git %s: exit %d: %s", args[0], res.ExitCode, oneLine(res.Stderr))
	}
	if res.Truncated {
		return nil, fmt.Errorf("patch: git %s: the answer is too large to be read in full", args[0])
	}
	return res.Stdout, nil
}

// topLevel returns the root of the work tree that contains dir. Patch paths
// are relative to that root, and git apply only touches paths below the
// directory it runs in.
func topLevel(ctx context.Context, r ghx.Runner, dir string, worktree bool) (string, error) {
	g := gitCmd{r: r, dir: dir, worktree: worktree}
	out, err := g.out(ctx, nil, "rev-parse", "--show-toplevel")
	if err != nil {
		return "", err
	}
	top := strings.TrimSpace(string(out))
	if top == "" {
		return "", errors.New("patch: git did not print the top level of the work tree")
	}
	return top, nil
}

// HooksPathError means that git cannot resolve core.hooksPath, so Check cannot
// tell which files of a patch would be hooks and gives no verdict.
type HooksPathError struct {
	Value  string // as git config prints it
	Detail string // what git said, on one line
}

func (e *HooksPathError) Error() string {
	return fmt.Sprintf("patch: git cannot resolve core.hooksPath %q: %s", e.Value, e.Detail)
}

// hooksDir returns the directory of the work tree that the clone's
// core.hooksPath names, normalised and relative to top: "." for top itself,
// "" when it is not set or points outside the work tree. It asks git without
// gitCmd, which overrides core.hooksPath.
func hooksDir(ctx context.Context, r ghx.Runner, top string) (string, error) {
	res, err := r.Run(ctx, []string{"git", "-C", top, "config", "--get", "core.hooksPath"}, nil, gitTimeout)
	if err != nil {
		return "", fmt.Errorf("patch: git config: %w", err)
	}
	// Exit 1 means unset, and an empty value names no directory.
	if res.ExitCode == 1 || (res.OK() && strings.TrimSpace(string(res.Stdout)) == "") {
		return "", nil
	}
	if !res.OK() {
		return "", fmt.Errorf("patch: git config: exit %d: %s", res.ExitCode, oneLine(res.Stderr))
	}
	value := strings.TrimRight(string(res.Stdout), "\r\n")
	// Git expands "~" and resolves symbolic links, as for the top level.
	res, err = r.Run(ctx, []string{"git", "-C", top, "rev-parse", "--path-format=absolute", "--git-path", "hooks"}, nil, gitTimeout)
	if err != nil {
		return "", fmt.Errorf("patch: git rev-parse: %w", err)
	}
	if !res.OK() {
		return "", &HooksPathError{Value: value, Detail: oneLine(res.Stderr)}
	}
	rel, err := filepath.Rel(filepath.FromSlash(top), filepath.FromSlash(strings.TrimRight(string(res.Stdout), "\r\n")))
	if err != nil {
		return "", nil // another drive on Windows
	}
	rel = filepath.ToSlash(rel)
	if rel == ".." || strings.HasPrefix(rel, "../") {
		return "", nil
	}
	return normName(rel), nil
}

// oneLine turns command output into a single line that is safe to print: runs
// of white space collapse, other control characters become '?', and the length
// is bounded.
func oneLine(b []byte) string {
	s := strings.Join(strings.Fields(string(b)), " ")
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return '?'
		}
		return r
	}, s)
	const maxLen = 400
	if len(s) > maxLen {
		s = s[:maxLen] + "..."
	}
	return s
}
