package ctl

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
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

// A job that died with its host is sent again by the command on the next: line:
// it must test what the first one tested, with the same time to do it.
func TestRerunKeepsTheRefAndTheTimeout(t *testing.T) {
	e := newGenEnv(t)
	gitIn(t, e.repo, "branch", "feature")
	e.api.waitFn = func(r runner.WaitRequest) ([]runner.JobStatus, error) {
		return []runner.JobStatus{{Schema: 1, ID: r.IDs[0], State: "running", HostID: "another-host"}}, nil
	}
	for _, c := range []struct {
		ref     string
		timeout time.Duration
		want    string
	}{
		{"feature", time.Hour, "gatehaul run feature --timeout 1h0m0s -- 'make test'"},
		{"feature", DefaultTimeout, "gatehaul run feature -- 'make test'"},
		{"", 90 * time.Second, "gatehaul run --timeout 1m30s -- 'make test'"},
		{"", DefaultTimeout, "gatehaul run -- 'make test'"},
		{"HEAD^{commit}", DefaultTimeout, "gatehaul run 'HEAD^{commit}' -- 'make test'"},
	} {
		e.reset()
		o := runOpts("make test")
		o.Ref, o.Timeout = c.ref, c.timeout
		if code := e.c.Run(context.Background(), o); code != out.ExitInfra {
			t.Fatalf("run %q: exit %d, want 5; stderr %q", c.ref, code, e.stderr.String())
		}
		if !strings.Contains(e.stdout.String(), "\nnext: "+c.want+"\n") {
			t.Errorf("run %q --timeout %s: stdout %q, want next: %s", c.ref, c.timeout, e.stdout.String(), c.want)
		}
	}
}

// A job sent without a ref tested the branch that was checked out. Once another
// one is, the command that runs it again has to name that branch.
func TestRerunNamesTheBranchThatIsNotCheckedOutAnyMore(t *testing.T) {
	e := newGenEnv(t)
	e.host("running", "")
	send := func(ref string) string {
		t.Helper()
		e.reset()
		o := runOpts("make test")
		o.Ref, o.Block = ref, time.Second
		if code := e.c.Run(context.Background(), o); code != out.ExitRunning {
			t.Fatalf("run %q: exit %d; stderr %q", ref, code, e.stderr.String())
		}
		return e.api.submits[len(e.api.submits)-1].ID
	}
	gitIn(t, e.repo, "checkout", "-q", "-b", "feature")
	plain, typedHead := send(""), send("HEAD")

	// The host was recreated: every command that says so gives the rerun.
	e.api.waitFn = func(r runner.WaitRequest) ([]runner.JobStatus, error) {
		return []runner.JobStatus{{Schema: 1, ID: r.IDs[0], State: "running", HostID: "another-host"}}, nil
	}
	e.api.cancelFn = func(id string) (runner.JobStatus, error) {
		return runner.JobStatus{Schema: 1, ID: id, State: "running", HostID: "another-host"}, nil
	}
	check := func(id, want string) {
		t.Helper()
		for _, c := range []struct {
			name string
			run  func() int
		}{
			{"status", func() int { return e.c.Status(context.Background(), StatusOptions{ID: id}) }},
			{"wait", func() int { return e.c.Wait(context.Background(), WaitOptions{IDs: []string{id}}) }},
			{"status, ended", func() int { return e.c.Status(context.Background(), StatusOptions{ID: id}) }},
			{"cancel", func() int { return e.c.Cancel(context.Background(), CancelOptions{ID: id}) }},
		} {
			e.reset()
			c.run()
			if !strings.Contains(e.stdout.String(), "next: "+want+"\n") {
				t.Errorf("%s: stdout %q, want next: %s", c.name, e.stdout.String(), want)
			}
		}
	}

	// On the branch itself the command stays the typed one.
	e.reset()
	e.c.Wait(context.Background(), WaitOptions{IDs: []string{plain}})
	if !strings.Contains(e.stdout.String(), "next: gatehaul run -- 'make test'\n") {
		t.Errorf("on the branch: stdout %q", e.stdout.String())
	}
	gitIn(t, e.repo, "checkout", "-q", "main")
	check(plain, "gatehaul run feature -- 'make test'")
	check(typedHead, "gatehaul run feature -- 'make test'")

	// A tag of the same name must not be what gets tested.
	gitIn(t, e.repo, "tag", "feature")
	check(plain, "gatehaul run refs/heads/feature -- 'make test'")
}
