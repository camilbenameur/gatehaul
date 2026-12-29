package ctl

import (
	"context"
	"strings"
	"testing"

	"github.com/camilbenameur/gatehaul/internal/out"
)

// The full name of the ref decides the branch key: the host ref, the worktree
// and the ratchet. These tests use real git, because it is git's own output
// that has to be read right.

func TestCommitNamesTheRefThatWasAsked(t *testing.T) {
	e := newGenEnv(t)
	gitIn(t, e.repo, "branch", "feature")
	gitIn(t, e.repo, "tag", "v1")
	gitIn(t, e.repo, "update-ref", "refs/remotes/origin/feature", e.sha)
	for _, c := range []struct{ ref, want string }{
		{"", "refs/heads/main"},
		{"HEAD", "refs/heads/main"},
		{"main", "refs/heads/main"},
		{"feature", "refs/heads/feature"},
		{"refs/heads/feature", "refs/heads/feature"},
		{"origin/feature", "refs/remotes/origin/feature"},
		{"v1", "refs/tags/v1"},
		{e.sha, "HEAD"},
		{"feature^0", "HEAD"},
	} {
		sha, ref, oe := e.c.commit(context.Background(), c.ref)
		if oe != nil || sha != e.sha || ref != c.want {
			t.Errorf("commit(%q) = %s %q, %v; want %s %q", c.ref, sha, ref, oe, e.sha, c.want)
		}
	}
}

func TestGateDropAcceptedOnOneRefLeavesTheOthersAlone(t *testing.T) {
	e := newE2E(t)
	five := goPass3 + `{"Action":"pass","Package":"p","Test":"TestD"}` + "\n" + `{"Action":"pass","Package":"p","Test":"TestE"}` + "\n"
	e.commit(map[string]string{"results.txt": five})
	e.git("checkout", "-q", "-b", "feature")
	e.commit(map[string]string{"results.txt": goPass2})
	e.git("checkout", "-q", "main")
	gate := func(ref string, accept bool) (int, string) {
		o := gateCmd("cat results.txt")
		o.Ref, o.AcceptDrop = ref, accept
		code, stdout, stderr := e.gate(o)
		return code, stdout + stderr
	}

	if code, text := gate("main", false); code != out.ExitOK || !strings.Contains(text, "ratchet 0 -> 5") {
		t.Fatalf("main: exit %d\n%s", code, text)
	}
	if code, text := gate("feature", true); code != out.ExitOK || !strings.Contains(text, "ratchet 5 -> 2") {
		t.Fatalf("feature --accept-drop: exit %d\n%s", code, text)
	}

	// Two tests disappear from main: nobody accepted a drop there.
	e.commit(map[string]string{"results.txt": goPass3})
	if code, text := gate("main", false); code != out.ExitFalseGreen || !strings.Contains(text, "3 tests executed, fewer than the ratchet of 5") {
		t.Fatalf("main with 3 tests: exit %d, want 4\n%s", code, text)
	}
}
