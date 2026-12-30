package ctl

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/camilbenameur/gatehaul/internal/out"
)

// commitRaw commits content as it is, which "git add" would not do under these
// attributes.
func (e *e2eEnv) commitRaw(name, content, attributes string) {
	e.t.Helper()
	e.commit(map[string]string{".gitattributes": attributes})
	file := filepath.Join(e.t.TempDir(), "raw")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		e.t.Fatal(err)
	}
	e.git("update-index", "--add", "--cacheinfo", "100644,"+e.git("hash-object", "-w", "--no-filters", file)+","+name)
	e.git("commit", "-q", "-m", "add "+name)
	e.git("checkout", "-q", "--", name)
}

func TestGateSeesAChangeHiddenFromGitStatus(t *testing.T) {
	for name, hide := range map[string]string{
		"commit":           "git -c user.name=t -c user.email=t@example.com commit -q -am generated",
		"skip-worktree":    "git update-index --skip-worktree f.txt",
		"assume-unchanged": "git update-index --assume-unchanged f.txt",
		// The index that the runner compares the tree with, from wt/<key>.
		"flag in the runner's index": `GIT_INDEX_FILE="$PWD/../../jobs/$GATEHAUL_JOB/patch.idx" git update-index --skip-worktree f.txt`,
	} {
		t.Run(name, func(t *testing.T) {
			e := newE2E(t)
			e.commit(map[string]string{"results.txt": goPass3})
			code, stdout, stderr := e.gate(gateCmd("cat results.txt; echo changed >> f.txt; " + hide))
			if code != out.ExitFalseGreen || !strings.Contains(stdout, "code=tree_dirty_after") {
				t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
			}
			// The next gate of the branch starts from the commit again. The gate
			// itself changed: AcceptDrop approves that.
			o := gateCmd("cat results.txt f.txt")
			o.AcceptDrop = true
			if code, stdout, stderr := e.gate(o); code != out.ExitOK || strings.Contains(stdout, "changed") {
				t.Fatalf("next gate: exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
			}
		})
	}
}

func TestGateDoesNotBlameTheCommandForAFileThatIsNotNormalised(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": goPass3})
	e.commitRaw("w.bat", "echo w\r\n", "*.bat text eol=crlf\n")
	// The touch makes git read the file again, as it does on its own when the
	// checkout has only just ended.
	if code, stdout, stderr := e.gate(gateCmd("touch w.bat; cat results.txt")); code != out.ExitOK {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	o := gateCmd(`cat results.txt; printf 'more\r\n' >> w.bat`)
	o.AcceptDrop = true
	if code, stdout, stderr := e.gate(o); code != out.ExitFalseGreen || !strings.Contains(stdout, "code=tree_dirty_after") {
		t.Fatalf("a real change of the same file: exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
}

// git checks this file out as it is, but refuses to add it.
func TestGateRunsWithAFileThatGitCannotConvert(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": goPass3})
	e.commitRaw("u.txt", "hello\n", "u.txt working-tree-encoding=NOPE\n")
	if code, stdout, stderr := e.gate(gateCmd("cat results.txt")); code != out.ExitOK {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
}

// The worktree of the branch keeps the submodule where the last job left it, so
// the command that updates it to what the commit asks for changes nothing.
func TestGateThatUpdatesASubmoduleIsNotDirty(t *testing.T) {
	e := newE2E(t)
	sub := newE2E(t)
	pin := func() {
		t.Helper()
		e.git("update-index", "--add", "--cacheinfo", "160000,"+sub.git("rev-parse", "HEAD")+",sub")
		e.git("commit", "-q", "-m", "pin the submodule")
	}
	e.commit(map[string]string{"results.txt": goPass3, ".gitmodules": "[submodule \"sub\"]\n\tpath = sub\n\turl = " + sub.repo + "\n"})
	gate := func() (code int, stdout, stderr string) {
		t.Helper()
		return e.gate(gateCmd("git -c protocol.file.allow=always submodule --quiet update --init; cat results.txt; cat sub/f.txt"))
	}
	pin()
	if code, stdout, stderr := gate(); code != out.ExitOK || !strings.Contains(stdout, "hello") {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	sub.commit(map[string]string{"f.txt": "moved\n"})
	pin()
	if code, stdout, stderr := gate(); code != out.ExitOK || !strings.Contains(stdout, "moved") {
		t.Fatalf("after the submodule moved: exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
}

// What a submodule holds is judged as "git status" judges it, with the "ignore"
// setting that .gitmodules gives it.
func TestGateHonoursTheIgnoreSettingOfASubmodule(t *testing.T) {
	const (
		untracked = "echo new > sub/new.txt"
		modified  = "echo changed >> sub/f.txt"
	)
	for name, c := range map[string]struct {
		ignore, change string
		want           int
	}{
		"unset, untracked file": {"", untracked, out.ExitOK},
		"unset, modified file":  {"", modified, out.ExitFalseGreen},
		"dirty, modified file":  {"dirty", modified, out.ExitOK},
		"all, modified file":    {"all", modified, out.ExitOK},
	} {
		t.Run(name, func(t *testing.T) {
			e := newE2E(t)
			sub := newE2E(t)
			modules := "[submodule \"sub\"]\n\tpath = sub\n\turl = " + sub.repo + "\n"
			if c.ignore != "" {
				modules += "\tignore = " + c.ignore + "\n"
			}
			e.commit(map[string]string{"results.txt": goPass3, ".gitmodules": modules})
			e.git("update-index", "--add", "--cacheinfo", "160000,"+sub.git("rev-parse", "HEAD")+",sub")
			e.git("commit", "-q", "-m", "pin the submodule")
			code, stdout, stderr := e.gate(gateCmd("git -c protocol.file.allow=always submodule --quiet update --init; cat results.txt; " + c.change))
			if code != c.want {
				t.Fatalf("exit %d, want %d\nstdout %s\nstderr %s", code, c.want, stdout, stderr)
			}
		})
	}
}
