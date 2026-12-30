package ctl

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/host"
	"github.com/camilbenameur/gatehaul/internal/job"
	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

// start dispatches cmd and returns its id: the job is still pending when the
// short block ends.
func (e *e2eEnv) start(ctx context.Context, cmd string) string {
	e.t.Helper()
	c, stdout, stderr := e.controller()
	code := c.Run(ctx, RunOptions{Prio: DefaultPrio, Timeout: 5 * time.Minute, Block: time.Second, JSON: true, Cmd: []string{cmd}})
	if code != out.ExitRunning {
		e.t.Fatalf("run %q: exit %d, want 3\nstdout %s\nstderr %s", cmd, code, stdout, stderr)
	}
	var rep Report
	decode(e.t, stdout, &rep)
	if len(rep.PendingIDs) != 1 {
		e.t.Fatalf("report %+v", rep)
	}
	return rep.PendingIDs[0]
}

// cancel runs "cancel" on a fresh controller and decodes the JSON report.
func (e *e2eEnv) cancel(ctx context.Context, id string) (int, CancelReport) {
	e.t.Helper()
	c, stdout, stderr := e.controller()
	code := c.Cancel(ctx, CancelOptions{ID: id, JSON: true})
	var rep CancelReport
	if stdout.Len() == 0 {
		e.t.Fatalf("cancel %q: exit %d, no report\nstderr %s", id, code, stderr)
	}
	decode(e.t, stdout, &rep)
	return code, rep
}

// uniquePrefix is the shortest prefix of id that is not a prefix of any other.
func uniquePrefix(id string, others ...string) string {
	for n := len("1-") + 1; n < len(id); n++ {
		clash := false
		for _, o := range others {
			clash = clash || strings.HasPrefix(o, id[:n])
		}
		if !clash {
			return id[:n]
		}
	}
	return id
}

func TestEndToEndCancelAQueuedJobBeforeItStarts(t *testing.T) {
	e := newE2E(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	running := e.start(ctx, "sleep 300")
	queued := e.start(ctx, "echo must-not-run")

	code, rep := e.cancel(ctx, uniquePrefix(queued, running))
	if code != out.ExitOK || rep.ID != queued || rep.State != "cancelled" || !rep.Cancelled || rep.Stage != "queue" || rep.Next != "" {
		t.Fatalf("cancel queued: exit %d, report %+v", code, rep)
	}

	// The job ahead of it is untouched, and the cancelled one is final.
	c, stdout, stderr := e.controller()
	var st StatusReport
	if code := c.Status(ctx, StatusOptions{ID: running, JSON: true}); code != out.ExitOK {
		t.Fatalf("status of the running job: exit %d\n%s\n%s", code, stdout, stderr)
	}
	decode(t, stdout, &st)
	if st.State != "running" {
		t.Fatalf("the job ahead of the cancelled one is %s, want running", st.State)
	}
	c, stdout, _ = e.controller()
	if code := c.Wait(ctx, WaitOptions{IDs: []string{queued}, Block: time.Second}); code != out.ExitRed || !strings.HasPrefix(stdout.String(), "job="+queued+" state=cancelled exit=1") {
		t.Fatalf("wait on the cancelled job: exit %d\n%s", code, stdout)
	}
	if code, _ := e.cancel(ctx, running); code != out.ExitOK {
		t.Fatalf("cleanup cancel: exit %d", code)
	}
}

func TestEndToEndCancelARunningJobKillsItsProcess(t *testing.T) {
	e := newE2E(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// The command records its pid, then waits: cancel must end that process.
	id := e.start(ctx, `echo $$ > "$HOME/job.pid"; exec sleep 300`)
	hosts, err := e.backend.Discover(ctx)
	if err != nil || len(hosts) != 1 {
		t.Fatalf("hosts %v, %v", hosts, err)
	}
	pidFile := filepath.Join(filepath.Dir(e.backend.Root(hosts[0])), "job.pid")
	pid := waitForPid(t, pidFile)

	// Use HEAD's default target: no id.
	code, rep := e.cancel(ctx, "")
	if code != out.ExitOK || rep.ID != id || rep.State != "cancelled" || !rep.Cancelled || rep.Stage != "command" || rep.Reason == "" || rep.Next != "" {
		t.Fatalf("cancel running: exit %d, report %+v", code, rep)
	}
	if alive, err := processAlive(pid); alive {
		t.Fatalf("process %d is still alive after cancel (kill -0: %v)", pid, err)
	}

	// The record is final: the host reports the same, and nothing is pending.
	c, stdout, _ := e.controller()
	if code := c.Wait(ctx, WaitOptions{IDs: []string{id}, Block: time.Second}); code != out.ExitRed || !strings.HasPrefix(stdout.String(), "job="+id+" state=cancelled") {
		t.Fatalf("wait: exit %d\n%s", code, stdout)
	}
}

func waitForPid(t *testing.T, path string) int {
	t.Helper()
	for deadline := time.Now().Add(30 * time.Second); time.Now().Before(deadline); time.Sleep(100 * time.Millisecond) {
		if b, err := os.ReadFile(path); err == nil && strings.HasSuffix(string(b), "\n") {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(b))); err == nil {
				return pid
			}
		}
	}
	t.Fatalf("the job never wrote %s", path)
	return 0
}

func TestEndToEndCancelIsIdempotent(t *testing.T) {
	e := newE2E(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// A finished job is left as it is, even from a laptop whose cache lost it.
	c, stdout, stderr := e.controller()
	if code := c.Run(ctx, RunOptions{Prio: DefaultPrio, Timeout: time.Minute, Block: time.Minute, JSON: true, Cmd: []string{"echo done"}}); code != out.ExitOK {
		t.Fatalf("run: exit %d\n%s\n%s", code, stdout, stderr)
	}
	var run Report
	decode(t, stdout, &run)
	done := run.CompletedIDs[0]
	code, rep := e.cancel(ctx, done)
	if code != out.ExitOK || rep.State != "succeeded" || rep.Cancelled || rep.Note == "" || rep.Next != "" {
		t.Fatalf("cancel of a finished job: exit %d, report %+v", code, rep)
	}
	if err := os.RemoveAll(e.cache + "/jobs/" + done + "/status.json"); err != nil {
		t.Fatal(err)
	}
	code, rep = e.cancel(ctx, done)
	if code != out.ExitOK || rep.State != "succeeded" || rep.Cancelled {
		t.Fatalf("cancel of a finished job the laptop forgot: exit %d, report %+v", code, rep)
	}

	// Cancelling twice: the second call changes nothing.
	id := e.start(ctx, "sleep 300")
	if code, rep := e.cancel(ctx, id); code != out.ExitOK || !rep.Cancelled {
		t.Fatalf("first cancel: exit %d, report %+v", code, rep)
	}
	code, rep = e.cancel(ctx, id)
	if code != out.ExitOK || rep.State != "cancelled" || rep.Cancelled {
		t.Fatalf("second cancel: exit %d, report %+v", code, rep)
	}
}

func TestEndToEndCancelUnknownJob(t *testing.T) {
	e := newE2E(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	// Nothing in the cache matches.
	c, _, stderr := e.controller()
	if code := c.Cancel(ctx, CancelOptions{ID: "1-01JB0000000000000000000000"}); code != out.ExitInfra ||
		!strings.Contains(stderr.String(), "no job matches") || !strings.Contains(stderr.String(), "Fix: ") {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}

	// The cache knows it, the host does not (cleaned up): it is recorded lost.
	id := e.start(ctx, "sleep 300")
	hosts, _ := e.backend.Discover(ctx)
	if err := os.RemoveAll(filepath.Join(e.backend.Root(hosts[0]), "jobs", id)); err != nil {
		t.Fatal(err)
	}
	c, _, stderr = e.controller()
	if code := c.Cancel(ctx, CancelOptions{ID: id, JSON: true}); code != out.ExitInfra || !strings.Contains(stderr.String(), `"no_such_job"`) {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if st, ok, err := job.NewCache(e.cache).LoadStatus(id); err != nil || !ok || st.State != "lost" {
		t.Fatalf("cached status %+v, %v, %v", st, ok, err)
	}
}

func TestCancelWithoutAnIdNeedsOnePendingJobOfHEAD(t *testing.T) {
	e := newEnv(t, running(1))
	if code := e.c.Cancel(context.Background(), CancelOptions{}); code != out.ExitInfra || !strings.Contains(e.stderr.String(), "no job matches the pending job of") || !strings.Contains(e.stderr.String(), "Fix: ") {
		t.Fatalf("exit %d, stderr %q", code, e.stderr.String())
	}
	e.stderr.Reset()
	seed(t, e, mineID, headSHA)
	seed(t, e, otherID, headSHA)
	if code := e.c.Cancel(context.Background(), CancelOptions{}); code != out.ExitUsage || !strings.Contains(e.stderr.String(), "Fix: ") {
		t.Fatalf("two pending jobs: exit %d, stderr %q", code, e.stderr.String())
	}
}

func TestCancelTextOutputAndNextLine(t *testing.T) {
	e := newEnv(t, running(1))
	seed(t, e, mineID, headSHA)
	e.api.cancelFn = func(id string) (runner.JobStatus, error) {
		return runner.JobStatus{Schema: 1, ID: id, State: "cancelled", FailureKind: "user", Stage: "command", Reason: "cancelled by the user", HostID: "hid-1"}, nil
	}
	if code := e.c.Cancel(context.Background(), CancelOptions{ID: "1-01JB0000000000000000000001"}); code != out.ExitOK {
		t.Fatalf("exit %d, stderr %q", code, e.stderr.String())
	}
	want := "job=" + mineID + " state=cancelled host=gatehaul-1\n# kind=user stage=command reason=cancelled by the user\n"
	if e.stdout.String() != want {
		t.Fatalf("stdout %q, want %q", e.stdout.String(), want)
	}

	// A job that ended failed before the cancel arrived keeps its own next:.
	e2 := newEnv(t, running(1))
	seed(t, e2, mineID, headSHA)
	e2.api.cancelFn = func(id string) (runner.JobStatus, error) {
		return runner.JobStatus{Schema: 1, ID: id, State: "failed", FailureKind: "user", Stage: "command", HostID: "hid-1"}, nil
	}
	if code := e2.c.Cancel(context.Background(), CancelOptions{ID: mineID}); code != out.ExitOK || !strings.Contains(e2.stdout.String(), "next: gatehaul log "+mineID) {
		t.Fatalf("exit %d, stdout %q", code, e2.stdout.String())
	}
}

func TestCancelFailuresCarryAFix(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code out.Code
	}{
		{"lost answer", fmt.Errorf("cancel: %w", runner.ErrOutcomeUnknown), out.CodeOutcomeUnknown},
		{"host unreachable", fmt.Errorf("cancel: %w", runner.ErrNotStarted), out.CodeHostUnreachable},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newEnv(t, running(1))
			seed(t, e, mineID, headSHA)
			e.api.cancelFn = func(string) (runner.JobStatus, error) { return runner.JobStatus{}, tc.err }
			if code := e.c.Cancel(context.Background(), CancelOptions{ID: mineID, JSON: true}); code != out.ExitInfra {
				t.Fatalf("exit %d, want 5", code)
			}
			if s := e.stderr.String(); !strings.Contains(s, `"`+string(tc.code)+`"`) || !strings.Contains(s, "fix") {
				t.Fatalf("stderr %q", s)
			}
			if e.cache.IsTerminal(mineID) {
				t.Error("a lost answer must not be recorded as a terminal state")
			}
		})
	}
}

func TestCancelThatCannotStopTheJobExitsRunning(t *testing.T) {
	e := newEnv(t, running(1))
	seed(t, e, mineID, headSHA)
	e.api.cancelFn = func(id string) (runner.JobStatus, error) {
		return runner.JobStatus{Schema: 1, ID: id, State: "running", HostID: "hid-1"}, nil
	}
	if code := e.c.Cancel(context.Background(), CancelOptions{ID: mineID}); code != out.ExitRunning || !strings.Contains(e.stdout.String(), "next: gatehaul cancel "+mineID) {
		t.Fatalf("exit %d, stdout %q", code, e.stdout.String())
	}
}

func TestCancelOnAGoneOrRecreatedHostRecordsTheJobAsLost(t *testing.T) {
	gone := newEnv(t)
	seed(t, gone, mineID, headSHA)
	var rep CancelReport
	code := gone.c.Cancel(context.Background(), CancelOptions{ID: mineID, JSON: true})
	decode(t, gone.stdout, &rep)
	if code != out.ExitOK || rep.State != "lost" || rep.Code != "host_gone" || rep.Next != "" {
		t.Fatalf("gone: exit %d, report %+v", code, rep)
	}
	h := running(1)
	h.Name = "cs-new"
	replaced := newEnv(t, h)
	seedHost(t, replaced, mineID, 1, "cs-old")
	if code := replaced.c.Cancel(context.Background(), CancelOptions{ID: mineID}); code != out.ExitOK || !strings.Contains(replaced.stdout.String(), "state=lost") || !strings.Contains(replaced.stdout.String(), "code=host_replaced") {
		t.Fatalf("recreated: exit %d, stdout %q", code, replaced.stdout.String())
	}
}

func TestCancelNeverSuggestsToRunTheCommandAgain(t *testing.T) {
	recreated := running(1)
	recreated.Name = "cs-new"
	for name, hosts := range map[string][]host.Host{"gone": nil, "recreated": {recreated}} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, hosts...)
			seedHost(t, e, mineID, 1, "cs-old")
			for range 2 { // the second call finds the job recorded lost
				if code := e.c.Cancel(context.Background(), CancelOptions{ID: mineID}); code != out.ExitOK {
					t.Fatalf("exit %d, stderr %q", code, e.stderr.String())
				}
			}
			if s := e.stdout.String(); strings.Count(s, "state=lost") != 2 || strings.Contains(s, "next:") {
				t.Errorf("stdout %q", s)
			}
		})
	}
}

// A gate whose command succeeded is green only by its verdict, which cancel
// reads and never computes, whether the job had ended before or during the call.
func TestCancelOfASucceededGateThatIsNotGreen(t *testing.T) {
	for _, tc := range []struct {
		name    string
		verdict *GateReport
		next    string
		note    string
		code    string
	}{
		{"none yet", nil, "gatehaul wait " + mineID, "; the gate has no verdict yet: it is not green", ""},
		{"false green", &GateReport{Verdict: "false_green", Exit: out.ExitFalseGreen, Code: out.CodeZeroTests},
			"gatehaul log " + mineID, "; the gate is not green", "zero_tests"},
		{"green", &GateReport{Verdict: "green"}, "", "", ""},
	} {
		for _, cached := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s cached=%v", tc.name, cached), func(t *testing.T) {
				e := newEnv(t, running(1))
				done := runner.JobStatus{Schema: 1, ID: mineID, State: "succeeded", HostID: "hid-1"}
				err := e.cache.SaveDispatch(job.Dispatch{ID: mineID, Repo: "o/r", Host: "gatehaul-1", HostNum: 1, HostID: "hid-1",
					Ref: "refs/heads/main", Key: "main-abcdef", SHA: headSHA, Kind: runner.KindRun, Cmd: "make test", Gate: &job.GateSpec{Parser: "auto"}})
				if err == nil && cached {
					err = e.cache.SaveStatus(done)
				}
				if err == nil && tc.verdict != nil {
					err = e.cache.SaveVerdict(mineID, tc.verdict)
				}
				if err != nil {
					t.Fatal(err)
				}
				e.api.cancelFn = func(string) (runner.JobStatus, error) { return done, nil }
				code := e.c.Cancel(context.Background(), CancelOptions{ID: mineID, JSON: true})
				var rep CancelReport
				decode(t, e.stdout, &rep)
				want := "it was already succeeded: nothing to cancel" + tc.note
				if code != out.ExitOK || rep.Next != tc.next || rep.Note != want || rep.Code != tc.code || len(e.git.Calls()) != 0 {
					t.Errorf("exit %d, report %+v, git calls %v", code, rep, e.git.Calls())
				}
			})
		}
	}
}
