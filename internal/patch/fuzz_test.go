package patch

import (
	"slices"
	"strings"
	"testing"
)

// FuzzValidatePatch feeds the pure checks of the patch validator, the ones
// that run on every path of a patch before git is asked anything, with
// hostile names. The seeds are the traps the README lists: symlink and .git
// tricks, "..", Windows 8.3 aliases, case collisions, size and LFS names.
// The properties are the ones that must hold whatever the input: no panic, a
// path that names the git directory or climbs out of the tree is always
// reported, a workflow or hook path is always refused, and two spellings of
// one name always collide.
func FuzzValidatePatch(f *testing.F) {
	for _, s := range []string{
		"src/main.go",
		"../../.bashrc",
		"a/../b",
		"/etc/passwd",
		"C:/Windows/x",
		"a\\b",
		"a\x00b",
		".git/hooks/pre-commit",
		".GIT/config",
		"sub/.Git/config",
		"GIT~1/config",
		".git./config",
		".git::$INDEX_ALLOCATION/x",
		".g\u200cit/config",
		".github/workflows/ci.yml",
		".github/WORKFL~1/x.yml",
		".githooks/pre-push",
		".husky/pre-commit",
		"gatehaul.toml",
		"GATEHA~1.TOM",
		"README.md",
		"readme.md",
		"\u212a.txt",
		"k.txt",
		"a/b",
		"a",
		"big.bin",
		"model.safetensors",
		":100644 100644 1111111111111111111111111111111111111111 2222222222222222222222222222222222222222 M\x00x\x00",
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, p string) {
		reasons := checkPath(p)
		for _, c := range strings.Split(p, "/") {
			if strings.EqualFold(c, ".git") && !slices.Contains(reasons, ReasonDotGit) {
				t.Errorf("checkPath(%q) misses %s: %v", p, ReasonDotGit, reasons)
			}
			if c == ".." && !slices.Contains(reasons, ReasonParentDir) {
				t.Errorf("checkPath(%q) misses %s: %v", p, ReasonParentDir, reasons)
			}
		}
		if strings.ContainsAny(p, "\x00\\") && !slices.Contains(reasons, ReasonBadChar) {
			t.Errorf("checkPath(%q) misses %s: %v", p, ReasonBadChar, reasons)
		}

		sensitivity(p)
		if strings.EqualFold(p, "gatehaul.toml") {
			if _, refused := sensitivity(p); !refused {
				t.Errorf("sensitivity(%q) must refuse the gate policy file", p)
			}
		}
		if _, refused := sensitivity(".github/workflows/" + p); !refused && p != "" && !strings.Contains(p, "/") {
			t.Errorf("sensitivity of a workflow file named %q must refuse it", p)
		}

		// Two spellings of one name collide on a case-insensitive file system.
		if upper := strings.ToUpper(p); upper != p && p != "" {
			if got := caseCollisions([]string{p, upper}, []string{upper}); len(got) != 1 && fold(upper) == fold(p) {
				t.Errorf("caseCollisions(%q, %q) = %v, want one collision", p, upper, got)
			}
		}

		files := []File{
			{Path: p, Status: StatusDeleted},
			{Path: p + "/x", Status: StatusAdded},
			{Path: p, Status: StatusAdded},
		}
		if got := dirFileConflicts(files); !slices.Contains(conflictPathsOf(got), p+"/x") {
			t.Errorf("dirFileConflicts misses a file added below the deleted %q: %v", p, got)
		}

		entries, err := parseDiffTree([]byte(p))
		if err == nil {
			for _, e := range entries {
				if e.path == "" {
					t.Errorf("parseDiffTree(%q) returned an empty path", p)
				}
			}
		}
	})
}

func conflictPathsOf(cs []conflict) []string {
	out := make([]string, 0, len(cs))
	for _, c := range cs {
		out = append(out, c.path)
	}
	return out
}
