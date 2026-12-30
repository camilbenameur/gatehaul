// Package doctor checks everything gatehaul needs on this machine and reports,
// for every problem, the command that fixes it. It never stops at the first
// failure: checks that depend on a failed one are reported as skipped.
package doctor

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/camilbenameur/gatehaul/internal/detect"
	"github.com/camilbenameur/gatehaul/internal/gate"
	"github.com/camilbenameur/gatehaul/internal/ghx"
	"github.com/camilbenameur/gatehaul/internal/host"
	"github.com/camilbenameur/gatehaul/internal/host/codespaces"
	"github.com/camilbenameur/gatehaul/internal/out"
)

// Report is the result of a doctor run, printed as is by --json.
type Report struct {
	OK       bool                    `json:"ok"`
	Checks   []out.Check             `json:"checks"`
	Resolved map[string]detect.Value `json:"resolved"`
	Hosts    []ghx.Codespace         `json:"hosts,omitempty"`
}

// Options configures a run. Zero values use the real environment.
type Options struct {
	Runner ghx.Runner
	Dir    string                 // working directory; "" means "."
	Repo   string                 // --repo owner/repo, overrides the git remote
	Getenv func(string) string    // defaults to os.Getenv
	DirFS  func(dir string) fs.FS // defaults to os.DirFS
	// Self locates the running binary for the "path" check; its zero fields
	// use the real process (Getenv defaults to the Getenv above).
	Self detect.Invocation
}

var repoRE = regexp.MustCompile(`^[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$`)

// Run performs every check.
func Run(ctx context.Context, o Options) Report {
	if o.Runner == nil {
		o.Runner = ghx.ExecRunner{}
	}
	if o.Dir == "" {
		o.Dir = "."
	}
	if o.Getenv == nil {
		o.Getenv = os.Getenv
	}
	if o.DirFS == nil {
		o.DirFS = detect.DirFS
	}
	r := Report{Resolved: map[string]detect.Value{}}
	add := func(c out.Check) { r.Checks = append(r.Checks, c) }

	// How the commands gatehaul prints (next: lines) will name it.
	if o.Self.Getenv == nil {
		o.Self.Getenv = o.Getenv
	}
	self := detect.DetectSelf(o.Self)
	r.Resolved["self"] = detect.Value{Value: self.Prefix, Source: self.Source, Fallback: detect.NextEnv}
	add(selfCheck(self))

	host := detect.GHHost(o.Getenv)
	r.Resolved["gh_host"] = host
	h := host.Value

	// gh and its authentication.
	ghOK := false
	switch v, err := ghx.GHVersion(ctx, o.Runner); {
	case ghx.IsNotFound(err):
		add(out.Fail("gh", out.CodeGHMissing, "gh is not installed", "install gh from https://cli.github.com, then run: gh auth login -h "+h))
	case err != nil:
		add(out.Fail("gh", out.CodeGHError, "cannot run gh: "+err.Error(), "run gh --version by hand to see the error"))
	case v.Less(ghx.MinGHVersion):
		add(out.Fail("gh", out.CodeGHTooOld, fmt.Sprintf("gh %s is older than %s", v, ghx.MinGHVersion), "upgrade gh: https://cli.github.com"))
	default:
		ghOK = true
		add(out.OK("gh", "gh "+v.String()))
		r.Resolved["gh_version"] = detect.Value{Value: v.String(), Source: "gh --version"}
	}

	authOK, scopeUsable := false, false
	tokenSource := ""
	if !ghOK {
		add(out.Skip("auth", "gh"))
		add(out.Skip("scope", "gh"))
	} else {
		acc, err := ghx.ActiveAccount(ctx, o.Runner, h)
		if err != nil {
			add(authFailure(err, h))
			add(out.Skip("scope", "auth"))
		} else {
			authOK, tokenSource = true, acc.TokenSource
			add(out.OK("auth", fmt.Sprintf("logged in to %s as %s (token from %s)", h, acc.Login, acc.TokenSource)))
			r.Resolved["account"] = detect.Value{Value: acc.Login, Source: "gh auth status"}

			switch has, known := acc.HasScope("codespace"); {
			case !known:
				scopeUsable = true
				add(out.Warn("scope", out.CodeScopeMissing,
					"gh does not report the scopes of this token (token from "+acc.TokenSource+"), so the codespace scope cannot be checked",
					"if codespace commands fail: "+scopeFix(tokenSource, h)))
			case !has:
				add(out.Fail("scope", out.CodeScopeMissing, "the gh token lacks the codespace scope", scopeFix(tokenSource, h)))
			default:
				scopeUsable = true
				add(out.OK("scope", "the gh token has the codespace scope"))
			}
		}
	}

	// git and the repository.
	g := detect.Git{Runner: o.Runner, Dir: o.Dir}
	gitOK := false
	switch v, err := g.Version(ctx); {
	case ghx.IsNotFound(err):
		add(out.Fail("git", out.CodeGitMissing, "git is not installed", "install git "+detect.MinGitVersion.String()+" or later: https://git-scm.com"))
	case err != nil:
		add(out.Fail("git", out.CodeGitMissing, "cannot run git: "+err.Error(), "run git --version by hand to see the error"))
	case v.Less(detect.MinGitVersion):
		add(out.Fail("git", out.CodeGitTooOld, fmt.Sprintf("git %s is older than %s", v, detect.MinGitVersion), "upgrade git: https://git-scm.com"))
	default:
		gitOK = true
		add(out.OK("git", "git "+v.String()))
	}

	top := ""
	var topErr error
	if gitOK {
		top, topErr = g.TopLevel(ctx)
	}

	repoOK := false
	repo := ""
	switch {
	case o.Repo != "":
		if !repoRE.MatchString(o.Repo) {
			add(out.Fail("repo", out.CodeUsage, fmt.Sprintf("--repo %q is not of the form owner/repo", o.Repo), "pass --repo owner/repo"))
			break
		}
		repoOK, repo = true, o.Repo
		r.Resolved["repo"] = detect.Value{Value: o.Repo, Source: "--repo"}
		add(out.OK("repo", o.Repo+" (from --repo)"))
	case !gitOK:
		add(out.Skip("repo", "git"))
	case topErr != nil:
		add(notRepo(o.Dir, topErr))
	default:
		v, err := g.Repo(ctx, h)
		var nr *detect.NoGitHubRemoteError
		switch {
		case errors.As(err, &nr):
			msg, fix := nr.Explain()
			add(out.Fail("repo", out.CodeNoGitHubRemote, msg, fix))
		case err != nil:
			add(out.Fail("repo", out.CodeNotGitRepo, "cannot read the git remotes: "+err.Error(), "run git remote -v by hand to see the error"))
		default:
			repoOK, repo = true, v.Value
			r.Resolved["repo"] = v
			add(out.OK("repo", v.Value+" (from "+v.Source+")"))
		}
	}

	// What would be sent, and what would run.
	switch {
	case !gitOK:
		add(out.Skip("commit", "git"))
	case topErr != nil || top == "":
		add(out.Skip("commit", "repo"))
	default:
		head, err := g.Head(ctx)
		switch {
		case errors.Is(err, detect.ErrNoCommit):
			add(out.Fail("commit", out.CodeNoCommit, "the repository has no commit yet",
				"commit your work: gatehaul sends commits, never the working tree"))
		case err != nil:
			add(out.Fail("commit", out.CodeNotGitRepo, "cannot read HEAD: "+err.Error(), "run git rev-parse HEAD by hand to see the error"))
		default:
			r.Resolved["commit"] = head
			add(out.OK("commit", "HEAD is "+short(head.Value)))
		}

		ch, err := g.Changes(ctx)
		switch {
		case err != nil:
			add(out.Fail("worktree", out.CodeNotGitRepo, "cannot read git status: "+err.Error(), "run git status by hand to see the error"))
		default:
			switch {
			case len(ch.Modified) > 0:
				add(out.Warn("worktree", out.CodeDirtyTree,
					fmt.Sprintf("%d modified file(s) are not committed, so NOT sent and NOT tested: %s", len(ch.Modified), list(ch.Modified, 5)),
					"commit them before gatehaul run, or stash them"))
			case len(ch.Untracked) > 0:
				add(out.OK("worktree", "no modified file"))
			default:
				add(out.OK("worktree", "clean"))
			}
			if len(ch.Untracked) > 0 {
				add(out.Warn("untracked", out.CodeUntracked,
					fmt.Sprintf("%d untracked file(s) are not in git, so not sent: %s", len(ch.Untracked), list(ch.Untracked, 5)),
					"git add and commit them if the build needs them; otherwise ignore them (add them to .gitignore)"))
			}
		}
	}

	if top == "" {
		add(out.Skip("gate", "repo"))
	} else if g, dir, ok := detect.FindGate(o.DirFS(top), gateSearchDepth); ok {
		v, c := gateCheck(g, dir)
		r.Resolved["gate"] = v
		add(c)
	} else {
		add(out.Warn("gate", out.CodeNoGate,
			"no test command recognised at the root or in subdirectories (looked for gatehaul.toml, go.mod, package.json with a test script, Cargo.toml, pyproject.toml); "+gateRole,
			"nothing to do for gatehaul run; to test a subdirectory: gatehaul run --cd <dir> -- <your test command>"))
	}

	// The codespaces gatehaul may use.
	switch {
	case !authOK:
		add(out.Skip("hosts", "auth"))
	case !scopeUsable:
		add(out.Skip("hosts", "scope"))
	case !repoOK:
		add(out.Skip("hosts", "repo"))
	default:
		list, err := ghx.ListHosts(ctx, o.Runner, repo)
		r.Hosts = list
		hosts, twice := codespaces.Hosts(list)
		var ghErr *ghx.GHError
		switch {
		case errors.As(err, &ghErr):
			code, fix := ghx.Classify(h, string(ghErr.Result.Stderr))
			if code == out.CodeScopeMissing {
				fix = scopeFix(tokenSource, h)
			}
			add(out.Fail("hosts", code, err.Error(), fix))
		case err != nil:
			add(out.Fail("hosts", out.CodeGHError, "cannot list codespaces: "+err.Error(), "run gh codespace list --repo "+repo+" by hand to see the error"))
		case twice != nil:
			add(out.Fail("hosts", twice.Code, twice.Message, twice.Fix))
		case len(hosts) == 0:
			add(out.Warn("hosts", out.CodeNoHosts, "no codespace of "+repo+" is labelled "+ghx.DisplayPrefix+"<n>",
				self.Prefix+" up --repo "+repo+" (asks first: it uses your Codespaces quota)"))
		default:
			add(hostsCheck(hosts, describeHosts(list)))
		}
	}

	r.OK = true
	for _, c := range r.Checks {
		if c.Level == out.LevelError {
			r.OK = false
		}
	}
	return r
}

// gateSearchDepth is how many directory levels below the root doctor searches
// for a project when the root has none.
const gateSearchDepth = 3

const gateRole = "the gate is only used by gatehaul gate; gatehaul run -- <cmd> works without it"

// gateCheck reports the gate found in dir ("" for the root). It is OK only for
// a gate that gatehaul gate runs without a command; the others get the code
// that gatehaul gate would refuse them with.
func gateCheck(g detect.Gate, dir string) (detect.Value, out.Check) {
	runs := gate.DefaultCommand(g.Parser)
	if runs != "" {
		g.Command = runs
	}
	v := detect.Value{Value: g.Command, Source: path.Join(dir, g.Source), Fallback: "gatehaul gate -- <cmd>"}
	isToml := g.Source == "gatehaul.toml"
	switch {
	case dir != "":
		found := g.Source + " in " + dir
		if !isToml {
			found += " (" + g.Command + ")"
		}
		return v, out.Warn("gate", out.CodeGateSubdir, "no test command at the repository root; found "+found+". "+gateRole, subdirFix(g, dir))
	case isToml:
		return v, out.Warn("gate", out.CodeGateTomlPlanned, "gatehaul.toml is not read yet, so the gate it describes cannot run; "+gateRole,
			"name the command: gatehaul gate -- <cmd>")
	case runs == "":
		return v, out.Warn("gate", out.CodeNoGateParser,
			g.Command+" was detected ("+g.Source+"), but gatehaul gate cannot count its tests yet; "+gateRole,
			"gatehaul run -- "+g.Command+" (its exit code only, without proof that the tests ran)")
	}
	return v, out.OK("gate", g.Command+" (from "+g.Source+")")
}

// subdirFix is a runnable command for the gate found in dir.
func subdirFix(g detect.Gate, dir string) string {
	switch g.Source {
	case "go.mod":
		return "gatehaul run --cd " + dir + " -- go test ./..."
	case "package.json":
		return "gatehaul run --cd " + dir + " -- npm test"
	case "Cargo.toml":
		return "gatehaul run --cd " + dir + " -- cargo test"
	case "pyproject.toml":
		return "gatehaul run --cd " + dir + " -- pytest"
	}
	return "gatehaul run --cd " + dir + " -- <your test command> (gatehaul.toml is not read yet)"
}

// selfCheck says how next: lines name gatehaul, and warns when that is not
// the bare "gatehaul" because PATH lacks it or holds another binary.
func selfCheck(s detect.Self) out.Check {
	switch s.Source {
	case detect.SelfFromEnv:
		return out.OK("path", "next: lines start with $"+detect.NextEnv+": "+s.Prefix)
	case detect.SelfFromPath:
		return out.OK("path", "gatehaul on PATH is this binary")
	case detect.SelfFromExecutable:
		dir := filepath.Dir(s.Exe)
		if s.OnPath == "" {
			return out.Warn("path", out.CodeNotOnPath,
				"gatehaul is not on PATH, so next: lines name this binary by its full path: "+s.Prefix,
				"keep calling gatehaul by its full path ("+s.Prefix+"), or add "+filepath.ToSlash(dir)+" to PATH")
		}
		return out.Warn("path", out.CodeNotOnPath,
			"the gatehaul on PATH ("+filepath.ToSlash(s.OnPath)+") is not this binary, so next: lines name this one by its full path: "+s.Prefix,
			"call this binary by its full path ("+s.Prefix+"), or put "+filepath.ToSlash(dir)+" before the other one on PATH")
	}
	return out.Warn("path", out.CodeNotOnPath,
		"cannot locate the running gatehaul binary, so next: lines say gatehaul, which may not run",
		"call gatehaul the way you called it for this command, or set "+detect.NextEnv+" to that command")
}

// scopeFix says how to get the codespace scope. gh auth refresh refuses to run
// while the token comes from an environment variable, which gh reports as the
// source of the token (GH_TOKEN, GITHUB_TOKEN...).
func scopeFix(tokenSource, host string) string {
	if strings.HasSuffix(tokenSource, "_TOKEN") {
		return "give the token in " + tokenSource + " the codespace scope, or unset " + tokenSource +
			" and run: gh auth login -h " + host + " -s codespace"
	}
	return "gh auth refresh -h " + host + " -s codespace"
}

func authFailure(err error, host string) out.Check {
	var ghErr *ghx.GHError
	switch {
	case errors.As(err, &ghErr):
		code, fix := ghx.Classify(host, string(ghErr.Result.Stderr))
		return out.Fail("auth", code, err.Error(), fix)
	case errors.Is(err, ghx.ErrNotLoggedIn):
		return out.Fail("auth", out.CodeNotLoggedIn, err.Error(), "gh auth login -h "+host)
	default:
		return out.Fail("auth", out.CodeGHError, "cannot read gh auth status: "+err.Error(), "run gh auth status by hand to see the error")
	}
}

func notRepo(dir string, err error) out.Check {
	if errors.Is(err, detect.ErrNotRepo) {
		return out.Fail("repo", out.CodeNotGitRepo, dir+" is not inside a git repository", "cd into your project, or pass --repo owner/repo")
	}
	return out.Fail("repo", out.CodeNotGitRepo, "cannot run git in "+dir+": "+err.Error(), "run git rev-parse --show-toplevel by hand to see the error")
}

// hostsCheck is OK when gatehaul run finds a host to use among hosts, which are
// not empty. The states it refuses are those that run refuses.
func hostsCheck(hosts []host.Host, list string) out.Check {
	for _, h := range hosts {
		switch h.State {
		case host.Running, host.Stopped, host.Busy:
			return out.OK("hosts", list)
		}
	}
	fix := "gh codespace delete -c " + hosts[0].Name + ", then gatehaul up"
	switch hosts[0].State {
	case host.NotFound:
		fix = "it is being deleted: wait a minute until gh codespace list no longer shows it, then gatehaul up"
	case host.Unknown:
		fix = "wait for it to settle (gh codespace list), or delete it: " + fix
	}
	return out.Fail("hosts", out.CodeHostState, "none of these can be used: "+list, fix)
}

func describeHosts(hosts []ghx.Codespace) string {
	parts := make([]string, 0, len(hosts))
	for _, c := range hosts {
		parts = append(parts, c.DisplayName+" ("+c.State+")")
	}
	sort.Strings(parts)
	return fmt.Sprintf("%d codespace(s): %s", len(hosts), strings.Join(parts, ", "))
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

func list(items []string, n int) string {
	if len(items) <= n {
		return strings.Join(items, ", ")
	}
	return strings.Join(items[:n], ", ") + fmt.Sprintf(" and %d more", len(items)-n)
}

// Render prints the report for humans: one line per check, then its fix.
func Render(w io.Writer, r Report) {
	for _, c := range r.Checks {
		fmt.Fprintf(w, "%-8s %-9s %s\n", c.Level, c.Name, c.Message)
		if c.Fix != "" {
			fmt.Fprintf(w, "%-8s %-9s Fix: %s\n", "", "", c.Fix)
		}
	}
	if r.OK {
		fmt.Fprintln(w, "\nready: no blocking problem")
	} else {
		fmt.Fprintln(w, "\nnot ready: fix the errors above, then run gatehaul doctor again")
	}
}
