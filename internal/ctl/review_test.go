package ctl

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/host"
	"github.com/camilbenameur/gatehaul/internal/job"
	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

// seedHost stores a dispatched job of repo o/r on gatehaul-<num>, sent to the
// codespace called hostName.
func seedHost(t *testing.T, e *env, id string, num int, hostName string) {
	t.Helper()
	err := e.cache.SaveDispatch(job.Dispatch{
		ID: id, Repo: "o/r", Host: host.DisplayName(num), HostNum: num, HostID: "hid-1", HostName: hostName,
		Ref: "refs/heads/main", Key: "main-abcdef", SHA: headSHA, Kind: runner.KindRun, Cmd: "make test",
		Fingerprint: "fp", SubmittedAt: "2026-10-29T12:00:00Z",
	})
	if err != nil {
		t.Fatal(err)
	}
}

// jsonAfterNoise decodes the JSON object in b, which may follow other text.
func jsonAfterNoise(t *testing.T, b *bytes.Buffer, v any) {
	t.Helper()
	s := b.String()
	i := strings.Index(s, "{")
	if i < 0 {
		t.Fatalf("no JSON in %q", s)
	}
	if err := json.Unmarshal([]byte(s[i:]), v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, s)
	}
}

func jobByID(t *testing.T, rep Report, id string) JobReport {
	t.Helper()
	for _, j := range rep.Jobs {
		if j.ID == id {
			return j
		}
	}
	t.Fatalf("no job %s in %+v", id, rep)
	return JobReport{}
}

func TestWaitRefusesAJobOfAnotherRepository(t *testing.T) {
	e := newEnv(t, running(1))
	id := "1-01JB0000000000000000000001"
	err := e.cache.SaveDispatch(job.Dispatch{
		ID: id, Repo: "other/repo", Host: "gatehaul-1", HostNum: 1, HostID: "hid-1", Ref: "refs/heads/main",
		Key: "main-abcdef", SHA: headSHA, Kind: runner.KindRun, Cmd: "make", Fingerprint: "fp",
	})
	if err != nil {
		t.Fatal(err)
	}
	e.api.waitFn = func(runner.WaitRequest) ([]runner.JobStatus, error) {
		t.Error("the gatehaul-1 of another repository was asked about the job")
		return nil, nil
	}
	code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{id}, Block: time.Minute, JSON: true})
	if code != out.ExitUsage {
		t.Fatalf("exit %d, want 2", code)
	}
	var v struct{ Code, Fix string }
	decode(t, e.stderr, &v)
	if v.Code != "wrong_repo" || !strings.Contains(v.Fix, "--repo other/repo") {
		t.Fatalf("error %+v", v)
	}
	if e.cache.IsTerminal(id) {
		t.Error("the job was recorded as finished by a host that is not its own")
	}
}

func TestUpWithoutAnAnswerIsNotASuccess(t *testing.T) {
	e := newEnv(t)
	e.c.IsTerminal = func() bool { return true }
	e.c.Stdin = strings.NewReader("") // end of input: /dev/null, or a closed pipe
	if code := e.c.Up(context.Background(), UpOptions{N: 1, Max: 2, JSON: true}); code != out.ExitInfra {
		t.Fatalf("exit %d, want 5", code)
	}
	var v struct{ Code, Fix string }
	jsonAfterNoise(t, e.stderr, &v)
	if v.Code != "confirmation_required" || v.Fix != "gatehaul up --repo o/r -n 1 --yes" {
		t.Fatalf("error %+v", v)
	}
	if len(e.be.created) != 0 {
		t.Fatal("a codespace was created without confirmation")
	}
}

func TestRefusedSubmitForgetsTheJobSoWaitIsNeverAmbiguous(t *testing.T) {
	e := newEnv(t, running(1))
	e.api.submitErrs = []error{&runner.RemoteError{Code: runner.ErrCodeDiskFull, Message: "cannot store the bundle"}}
	o := runOpts("true")
	o.JSON = true
	if code := e.c.Run(context.Background(), o); code != out.ExitInfra {
		t.Fatalf("exit %d, want 5", code)
	}
	refused := e.api.submits[0].ID
	if _, err := e.cache.LoadDispatch(refused); !errors.Is(err, job.ErrNotFound) {
		t.Fatalf("the refused job is still in the cache: %v", err)
	}

	// A later run goes through; waiting without an id finds exactly that one.
	e.api.waitFn = e.advanceWait("running")
	o.Block = time.Minute
	if code := e.c.Run(context.Background(), o); code != out.ExitRunning {
		t.Fatalf("second run: exit %d, want 3", code)
	}
	e.api.waitFn = e.advanceWait("succeeded")
	if code := e.c.Wait(context.Background(), WaitOptions{Block: time.Minute, JSON: true}); code != out.ExitOK {
		t.Fatalf("wait without an id: exit %d; stderr %q", code, e.stderr.String())
	}
}

func TestAcceptedJobWhoseWaitFailsKeepsItsID(t *testing.T) {
	e := newEnv(t, running(1))
	e.api.waitFn = func(runner.WaitRequest) ([]runner.JobStatus, error) {
		return nil, fmt.Errorf("wait: %w", runner.ErrOutcomeUnknown)
	}
	o := runOpts("true")
	o.JSON = true
	if code := e.c.Run(context.Background(), o); code != out.ExitInfra {
		t.Fatalf("exit %d, want 5", code)
	}
	id := e.api.submits[0].ID
	first, rest, _ := strings.Cut(e.stderr.String(), "\n")
	if first != "next: gatehaul wait "+id {
		t.Fatalf("first stderr line %q", first)
	}
	var v struct{ Code, Fix, ID string }
	if err := json.Unmarshal([]byte(rest), &v); err != nil {
		t.Fatalf("not JSON: %v\n%s", err, rest)
	}
	if v.Fix != "gatehaul wait "+id || v.ID != id {
		t.Fatalf("error %+v: the fix must be to wait on the job, never to run it again", v)
	}
}

func TestWaitCallThatRunsOutOfTimeLeavesTheJobPending(t *testing.T) {
	e := newEnv(t, running(1))
	id := "1-01JB0000000000000000000001"
	seed(t, e, id, headSHA)
	e.api.waitFn = func(r runner.WaitRequest) ([]runner.JobStatus, error) {
		e.clk.Advance(r.Slice)
		return nil, fmt.Errorf("runner wait: %w", context.DeadlineExceeded)
	}
	code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{id}, Block: 30 * time.Second, JSON: true})
	if code != out.ExitRunning {
		t.Fatalf("exit %d, want 3 (still pending); stderr %q", code, e.stderr.String())
	}
}

func TestWaitThatEndsWithoutAnAnswerSaysSo(t *testing.T) {
	e := newEnv(t, running(1))
	seed(t, e, mineID, headSHA)
	seed(t, e, otherID, headSHA)
	answers := false
	e.api.waitFn = func(runner.WaitRequest) ([]runner.JobStatus, error) {
		e.clk.Advance(10 * time.Second)
		if answers {
			return []runner.JobStatus{{Schema: 1, ID: mineID, State: "running", HostID: "hid-1"}, {Schema: 1, ID: otherID, State: "queued", HostID: "hid-1"}}, nil
		}
		answers = true // the next one
		return nil, fmt.Errorf("runner wait: %w: gh codespace ssh: exit status 255: Connection refused\nnext: evil", context.DeadlineExceeded)
	}
	o := WaitOptions{IDs: []string{mineID, otherID}, Block: 10 * time.Second} // one call
	if code := e.c.Wait(context.Background(), o); code != out.ExitRunning {
		t.Fatalf("exit %d, want 3: the jobs may well be running", code)
	}
	want := "warning: gatehaul-1 did not answer, so the state of its jobs is the last one seen from here: " +
		"runner wait: context deadline exceeded: gh codespace ssh: exit status 255: Connection refused next: evil\n" +
		"Fix: gatehaul doctor, then retry (a stopped codespace can take up to 3 minutes to wake): gatehaul wait " + mineID + "\n"
	if e.stderr.String() != want {
		t.Errorf("stderr:\n%s\nwant:\n%s", e.stderr.String(), want)
	}

	// A call that was cut, then one that is answered: nothing to say.
	e.stderr.Reset()
	answers = false
	o.Block = 15 * time.Second // two calls
	if code := e.c.Wait(context.Background(), o); code != out.ExitRunning || e.stderr.Len() != 0 {
		t.Errorf("exit %d, stderr %q", code, e.stderr.String())
	}
}

// The limit docs/SPEC.md gives for lost answers: three in a row leave the job
// pending, the next one is an error.
func TestWaitGivesUpAfterMoreThanThreeLostAnswers(t *testing.T) {
	for lost, want := range map[int]int{3: out.ExitRunning, 4: out.ExitInfra} {
		e := newEnv(t, running(1))
		seed(t, e, mineID, headSHA)
		n := 0
		e.api.waitFn = func(r runner.WaitRequest) ([]runner.JobStatus, error) {
			if n++; n <= lost {
				return nil, fmt.Errorf("wait: %w", runner.ErrOutcomeUnknown)
			}
			e.clk.Advance(r.Slice)
			return []runner.JobStatus{{Schema: 1, ID: mineID, State: "running", HostID: "hid-1"}}, nil
		}
		if code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{mineID}, Block: time.Minute}); code != want {
			t.Errorf("%d lost answers: exit %d, want %d; stderr %q", lost, code, want, e.stderr.String())
		}
	}
}

func TestWaitJobOfARecreatedCodespaceIsLostAndStaysLost(t *testing.T) {
	e := newEnv(t, running(1)) // its codespace is called cs-1
	id := "1-01JB0000000000000000000001"
	seedHost(t, e, id, 1, "cs-old")
	e.api.waitFn = func(runner.WaitRequest) ([]runner.JobStatus, error) {
		t.Error("a host that is not the job's own was asked about it")
		return nil, nil
	}
	for i := 0; i < 2; i++ {
		e.stdout.Reset()
		code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{id}, Block: time.Minute, JSON: true})
		var rep Report
		decode(t, e.stdout, &rep)
		if code != out.ExitInfra || rep.Jobs[0].State != "lost" || rep.Jobs[0].Code != "host_replaced" {
			t.Fatalf("wait %d: exit %d, report %+v", i+1, code, rep)
		}
	}
}

// gh lists no codespace while another account is active, for example.
func TestJobOfAHostThatIsListedAgainIsNotLost(t *testing.T) {
	other := running(1)
	other.Name = "cs-other"
	for name, list := range map[string][]host.Host{"absent": nil, "another codespace": {other}} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, list...)
			seedHost(t, e, mineID, 1, "cs-1")
			state := "running"
			e.api.waitFn = func(runner.WaitRequest) ([]runner.JobStatus, error) {
				return []runner.JobStatus{{Schema: 1, ID: mineID, State: state, HostID: "hid-1"}}, nil
			}
			cancelled := false
			e.api.cancelFn = func(id string) (runner.JobStatus, error) {
				cancelled = true
				return runner.JobStatus{Schema: 1, ID: id, State: "running", HostID: "hid-1"}, nil
			}
			ctx, wait := context.Background(), WaitOptions{IDs: []string{mineID}, Block: time.Minute}
			status := func() string {
				e.stdout.Reset()
				e.c.Status(ctx, StatusOptions{ID: mineID})
				return e.stdout.String()
			}
			if code := e.c.Wait(ctx, wait); code != out.ExitInfra {
				t.Fatalf("exit %d, want 5", code)
			}
			if s := status(); !strings.Contains(s, " state=lost ") || !strings.Contains(s, "next: gatehaul run -- ") {
				t.Errorf("status while the host is not listed: %q", s)
			}

			e.be.hosts = []host.Host{running(1)}
			if s := status(); !strings.Contains(s, " state=running ") {
				t.Errorf("status once it is listed again: %q", s)
			}
			if e.c.Cancel(ctx, CancelOptions{ID: mineID}); !cancelled {
				t.Error("cancel did not ask the host")
			}
			state = "succeeded"
			if code := e.c.Wait(ctx, wait); code != out.ExitOK {
				t.Errorf("wait: exit %d, want 0; stdout %q", code, e.stdout.String())
			}
			if st, _, err := e.cache.LoadStatus(mineID); err != nil || st.State != "succeeded" {
				t.Errorf("recorded %q, %v", st.State, err)
			}
		})
	}
}

// The answer of the host must reach the cache: wait and cancel without an id
// only look there, and else tell the caller to start the command again.
func TestAHostThatIsListedAgainIsFoundWithoutAnID(t *testing.T) {
	for name, askByID := range map[string]bool{"after a wait by id": true, "straight away": false} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			seedHost(t, e, mineID, 1, "cs-1")
			e.api.waitFn = e.advanceWait("running")
			ctx := context.Background()
			if code := e.c.Wait(ctx, WaitOptions{IDs: []string{mineID}}); code != out.ExitInfra {
				t.Fatalf("exit %d, want 5", code)
			}
			e.be.hosts = []host.Host{running(1)}
			if askByID {
				e.c.Wait(ctx, WaitOptions{IDs: []string{mineID}})
				if st, _, err := e.cache.LoadStatus(mineID); err != nil || st.State != "running" {
					t.Fatalf("recorded %q, %v, want what the host said", st.State, err)
				}
			}
			e.stdout.Reset()
			if code := e.c.Wait(ctx, WaitOptions{}); code != out.ExitRunning {
				t.Fatalf("wait without an id: exit %d, stderr %q", code, e.stderr.String())
			}
			if s := e.stdout.String(); !strings.Contains(s, "job="+mineID+" state=running ") {
				t.Errorf("stdout %q", s)
			}
		})
	}
}

// With --any, a job that has already ended is enough to return, but not to
// report as pending one that nothing was asked about.
func TestWaitAnyStillAsksAboutAJobLostByAList(t *testing.T) {
	b := "2-01JB0000000000000000000002"
	for name, tc := range map[string]struct {
		hosts []host.Host
		exit  int
		state string
		asked int
	}{
		"still absent": {[]host.Host{running(2)}, out.ExitInfra, "lost", 0},
		"listed again": {[]host.Host{running(1), running(2)}, out.ExitOK, "running", 1},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, tc.hosts...)
			seedHost(t, e, mineID, 1, "cs-1")
			seedHost(t, e, b, 2, "cs-2")
			for _, st := range []runner.JobStatus{
				{Schema: 1, ID: mineID, State: "lost", Stage: stageGone, HostID: "hid-1"},
				{Schema: 1, ID: b, State: "succeeded", HostID: "hid-1"},
			} {
				if err := e.cache.SaveStatus(st); err != nil {
					t.Fatal(err)
				}
			}
			asked := 0
			e.api.waitFn = func(r runner.WaitRequest) ([]runner.JobStatus, error) {
				asked++
				if r.Slice > time.Second {
					t.Errorf("slice %v: nothing is left to wait for", r.Slice)
				}
				return []runner.JobStatus{{Schema: 1, ID: mineID, State: "running", HostID: "hid-1"}}, nil
			}
			code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{mineID, b}, Any: true, Block: time.Minute, JSON: true})
			var rep Report
			decode(t, e.stdout, &rep)
			if j := jobByID(t, rep, mineID); code != tc.exit || j.State != tc.state || asked != tc.asked {
				t.Errorf("exit %d, job %+v, asked %d times", code, j, asked)
			}
		})
	}
}

// Until the host answers, lost is the last thing known of the job: it was never
// seen queued.
func TestJobLostByAListKeepsItsStateUntilTheHostAnswers(t *testing.T) {
	e := newEnv(t, stopped(1))
	seedHost(t, e, mineID, 1, "cs-1")
	if err := e.cache.SaveStatus(runner.JobStatus{Schema: 1, ID: mineID, State: "lost", Stage: stageGone, HostID: "hid-1"}); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	want := "job=" + mineID + " state=lost host=gatehaul-1 ref=main\n" +
		"# reason=recorded lost while gatehaul-1 was not listed, and not confirmed by the host\n" +
		"# gatehaul-1 is stopped (job not checked): lost is the last state seen from here\n" +
		"next: gatehaul wait " + mineID + "\n"
	if e.c.Status(ctx, StatusOptions{ID: mineID}); e.stdout.String() != want {
		t.Errorf("status:\n%s\nwant:\n%s", e.stdout.String(), want)
	}

	e.be.hosts = []host.Host{running(1)}
	e.api.waitFn = func(r runner.WaitRequest) ([]runner.JobStatus, error) {
		e.clk.Advance(r.Slice)
		return nil, fmt.Errorf("runner wait: %w", context.DeadlineExceeded)
	}
	e.stdout.Reset()
	code := e.c.Wait(ctx, WaitOptions{IDs: []string{mineID}, Block: time.Second, JSON: true})
	var rep Report
	decode(t, e.stdout, &rep)
	if j := jobByID(t, rep, mineID); code != out.ExitRunning || j.State != "lost" || j.Exit != out.ExitRunning ||
		j.Next != "gatehaul wait "+mineID || len(rep.PendingIDs) != 1 {
		t.Errorf("wait: exit %d, report %+v", code, rep)
	}
}

func TestWaitJobOfADeletedHostDoesNotFailTheOtherJobs(t *testing.T) {
	e := newEnv(t, running(2)) // gatehaul-1 no longer exists
	a, b := "1-01JB0000000000000000000001", "2-01JB0000000000000000000002"
	seedHost(t, e, a, 1, "cs-1")
	seedHost(t, e, b, 2, "cs-2")
	e.api.waitFn = func(r runner.WaitRequest) ([]runner.JobStatus, error) {
		if len(r.IDs) != 1 || r.IDs[0] != b {
			t.Errorf("waited on %v, want only %s", r.IDs, b)
		}
		return []runner.JobStatus{{Schema: 1, ID: b, State: "succeeded", HostID: "hid-1"}}, nil
	}
	code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{a, b}, Block: time.Minute, JSON: true})
	var rep Report
	decode(t, e.stdout, &rep)
	if code != out.ExitInfra {
		t.Fatalf("exit %d, want 5; stderr %q", code, e.stderr.String())
	}
	if ja := jobByID(t, rep, a); ja.State != "lost" || ja.Code != "host_gone" {
		t.Errorf("job of the deleted host: %+v", ja)
	}
	if jb := jobByID(t, rep, b); jb.State != "succeeded" {
		t.Errorf("job of the live host: %+v", jb)
	}
}

func TestWaitGoesOnWhenOneHostCannotBeUsed(t *testing.T) {
	a, b := mineID, "2-01JB0000000000000000000002"
	failed := running(1)
	failed.State, failed.RawState = host.Failed, "Failed"
	for name, tc := range map[string]struct {
		first host.Host
		code  string
	}{
		"failed":      {failed, "host_state"},
		"unreachable": {running(1), "host_unreachable"},
	} {
		for _, any := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s any=%v", name, any), func(t *testing.T) {
				e := newEnv(t, tc.first, running(2))
				seedHost(t, e, a, 1, "cs-1")
				seedHost(t, e, b, 2, "cs-2")
				d, err := e.cache.LoadDispatch(b)
				if err != nil {
					t.Fatal(err)
				}
				d.Kind = runner.KindGen
				if err := e.cache.SaveDispatch(d); err != nil {
					t.Fatal(err)
				}
				asked := 0
				e.api.waitFn = func(r runner.WaitRequest) ([]runner.JobStatus, error) {
					if r.IDs[0] == a {
						asked++
						return nil, fmt.Errorf("wait: %w", runner.ErrNotStarted)
					}
					e.clk.Advance(r.Slice)
					state := "running"
					if e.clk.Now().Sub(time.Date(2026, 10, 29, 12, 0, 0, 0, time.UTC)) > 30*time.Second {
						state = "succeeded"
					}
					return []runner.JobStatus{{Schema: 1, ID: b, State: state, HostID: "hid-1"}}, nil
				}
				code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{a, b}, Any: any, Block: 5 * time.Minute, JSON: true})
				if code != out.ExitInfra {
					t.Fatalf("exit %d, want 5; stderr %q", code, e.stderr.String())
				}
				var rep Report
				decode(t, e.stdout, &rep)
				// No next: line: waiting again before the Fix: is applied would
				// only give the same error.
				if j := jobByID(t, rep, a); j.State != "queued" || j.Code != tc.code || j.Next != "" {
					t.Errorf("job of the host that cannot be used: %+v", j)
				}
				if j := jobByID(t, rep, b); j.State != "succeeded" || j.Patch == nil {
					t.Errorf("job of the other host, whose patch must be handled: %+v", j)
				}
				var v struct{ Code, Fix string }
				decode(t, e.stderr, &v)
				if v.Code != tc.code || v.Fix == "" {
					t.Errorf("error %+v", v)
				}
				if e.cache.IsTerminal(a) || asked > 1 {
					t.Errorf("terminal %v, asked %d times", e.cache.IsTerminal(a), asked)
				}
			})
		}
	}
}

func TestWaitWithoutBlockAsksEveryHost(t *testing.T) {
	e := newEnv(t, running(1), running(2))
	b := "2-01JB0000000000000000000002"
	seedHost(t, e, mineID, 1, "cs-1")
	seedHost(t, e, b, 2, "cs-2")
	e.api.waitFn = func(r runner.WaitRequest) ([]runner.JobStatus, error) {
		e.clk.Advance(r.Slice)
		state := "running"
		if r.IDs[0] == b {
			state = "succeeded"
		}
		return []runner.JobStatus{{Schema: 1, ID: r.IDs[0], State: state, HostID: "hid-1"}}, nil
	}
	if code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{mineID, b}, Any: true}); code != out.ExitOK {
		t.Fatalf("exit %d, want 0: the job of gatehaul-2 has ended\n%s", code, e.stdout.String())
	}
}

// Alone, the job has nothing to report: the error is the whole answer.
func TestWaitForAJobOfAHostThatCannotBeUsed(t *testing.T) {
	failed := running(1)
	failed.State, failed.RawState = host.Failed, "Failed"
	e := newEnv(t, failed)
	seed(t, e, mineID, headSHA)
	seed(t, e, otherID, headSHA)
	code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{mineID, otherID}, Block: time.Minute})
	if s := e.stderr.String(); code != out.ExitInfra || e.stdout.Len() != 0 || strings.Count(s, "error: ") != 1 || strings.Count(s, "Fix: ") != 1 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, e.stdout.String(), s)
	}
}

// When the jobs failed for different reasons, one error is not the whole answer,
// and the order of the ids must not choose which one is told.
func TestWaitReportsEveryJobWhenTheirErrorsDiffer(t *testing.T) {
	b := "2-01JB0000000000000000000002"
	failed := running(2)
	failed.State, failed.RawState = host.Failed, "Failed"
	for _, ids := range [][]string{{mineID, b}, {b, mineID}} {
		e := newEnv(t, running(1), failed)
		seedHost(t, e, mineID, 1, "cs-1")
		seedHost(t, e, b, 2, "cs-2")
		e.api.waitFn = refuseUnknown(mineID, "running")
		code := e.c.Wait(context.Background(), WaitOptions{IDs: ids, Block: time.Minute})
		s, se := e.stdout.String(), e.stderr.String()
		if code != out.ExitInfra || !strings.Contains(s, "job="+mineID+" ") || !strings.Contains(s, "job="+b+" ") {
			t.Errorf("%v: exit %d, stdout %q", ids, code, s)
		}
		if !strings.Contains(se, "does not know job "+mineID) || !strings.Contains(se, "gh codespace delete -c cs-2") {
			t.Errorf("%v: stderr %q", ids, se)
		}
	}
}

func TestUnknownJobOnTheSameHostIsRecordedAsFinished(t *testing.T) {
	e := newEnv(t, running(1))
	id := "1-01JB0000000000000000000001"
	seed(t, e, id, headSHA)
	e.api.waitFn = func(runner.WaitRequest) ([]runner.JobStatus, error) {
		return nil, &runner.RemoteError{Code: runner.ErrCodeUnknownJob, Message: "no such job"}
	}
	code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{id}, Block: time.Minute, JSON: true})
	var v struct{ Code string }
	decode(t, e.stderr, &v)
	if code != out.ExitInfra || v.Code != "no_such_job" {
		t.Fatalf("exit %d, error %+v", code, v)
	}
	if !e.cache.IsTerminal(id) {
		t.Error("the job stays pending forever, which makes a wait without an id ambiguous")
	}
}

// refuseUnknown answers like the runner, which refuses a whole wait at the
// first id it does not know, and else reports every job in the given state.
func refuseUnknown(unknown, state string) func(runner.WaitRequest) ([]runner.JobStatus, error) {
	return func(r runner.WaitRequest) ([]runner.JobStatus, error) {
		var sts []runner.JobStatus
		for _, id := range r.IDs {
			if id == unknown {
				return nil, &runner.RemoteError{Code: runner.ErrCodeUnknownJob, Message: "no such job: " + id}
			}
			sts = append(sts, runner.JobStatus{Schema: 1, ID: id, State: state, HostID: "hid-1", LogTailB64: b64("done\n")})
		}
		return sts, nil
	}
}

func TestUnknownJobDoesNotLoseTheOtherJobsOfItsHost(t *testing.T) {
	e := newEnv(t, running(1))
	seed(t, e, mineID, headSHA)
	seed(t, e, otherID, headSHA)
	e.api.waitFn = refuseUnknown(mineID, "running")
	if code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{mineID, otherID}, Block: time.Minute, JSON: true}); code != out.ExitRunning {
		t.Fatalf("exit %d, want 3: a job still runs", code)
	}
	if s := e.stderr.String(); !strings.Contains(s, "no_such_job") || !strings.Contains(s, mineID) || strings.Contains(s, otherID) {
		t.Errorf("stderr %q", s)
	}
	if !e.cache.IsTerminal(mineID) {
		t.Error("the job the host does not know stays pending")
	}
	if st, _, err := e.cache.LoadStatus(otherID); err != nil || st.State != "running" {
		t.Errorf("the job that runs is recorded %q, %v", st.State, err)
	}
}

// A host has no log of a job it does not know, so none is suggested: not by the
// wait that finds out, nor by a later command that reads the cache.
func TestNoNextLineForAJobItsHostDoesNotKnow(t *testing.T) {
	e := newEnv(t, running(1))
	seed(t, e, mineID, headSHA)
	seed(t, e, otherID, headSHA)
	e.api.waitFn = refuseUnknown(mineID, "succeeded")
	ctx := context.Background()
	for name, call := range map[string]func(){
		"wait":       func() { e.c.Wait(ctx, WaitOptions{IDs: []string{mineID, otherID}, Block: time.Minute}) },
		"wait again": func() { e.c.Wait(ctx, WaitOptions{IDs: []string{mineID}, Block: time.Minute}) },
		"status":     func() { e.c.Status(ctx, StatusOptions{ID: mineID}) },
		"cancel":     func() { e.c.Cancel(ctx, CancelOptions{ID: mineID}) },
	} {
		t.Run(name, func(t *testing.T) {
			if name != "wait" {
				st := runner.JobStatus{Schema: 1, ID: mineID, State: "lost", Stage: stageUnknown, HostID: "hid-1"}
				if err := e.cache.SaveStatus(st); err != nil {
					t.Fatal(err)
				}
			}
			e.stdout.Reset()
			call()
			if s := e.stdout.String(); !strings.Contains(s, "state=lost") || strings.Contains(s, "next:") {
				t.Errorf("stdout %q", s)
			}
		})
	}
}

// The unknown id can be that of a job of the codespace gatehaul-1 was before it
// was recreated.
func TestReplacedJobDoesNotLoseTheOtherJobsOfItsHost(t *testing.T) {
	e := newEnv(t, running(1))
	seed(t, e, otherID, headSHA)
	if err := e.cache.SaveDispatch(job.Dispatch{
		ID: mineID, Repo: "o/r", Host: "gatehaul-1", HostNum: 1, HostID: "hid-old", Ref: "refs/heads/main",
		Key: "main-abcdef", SHA: headSHA, Kind: runner.KindRun, Cmd: "make test", Fingerprint: "fp",
	}); err != nil {
		t.Fatal(err)
	}
	e.api.waitFn = refuseUnknown(mineID, "succeeded")
	code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{mineID, otherID}, Block: time.Minute, JSON: true})
	var rep Report
	decode(t, e.stdout, &rep)
	if code != out.ExitInfra {
		t.Fatalf("exit %d, want 5; stderr %q", code, e.stderr.String())
	}
	if j := jobByID(t, rep, mineID); j.Code != "host_replaced" {
		t.Errorf("job of the old codespace: %+v", j)
	}
	if j := jobByID(t, rep, otherID); j.State != "succeeded" || j.LogTail != "done\n" {
		t.Errorf("job of the live codespace: %+v", j)
	}
}

func TestRunRecordsTheCodespaceName(t *testing.T) {
	e := newEnv(t, running(1))
	e.api.waitFn = e.advanceWait("succeeded")
	if code := e.c.Run(context.Background(), runOpts("true")); code != out.ExitOK {
		t.Fatalf("exit %d", code)
	}
	d, err := e.cache.LoadDispatch(e.api.submits[0].ID)
	if err != nil || d.HostName != "cs-1" {
		t.Fatalf("dispatch %+v, %v", d, err)
	}
}

func TestRunKeepsTheTransportsOwnPermanentError(t *testing.T) {
	e := newEnv(t, running(1))
	cause := &out.Error{Code: out.CodeNotLoggedIn, Message: "gh codespace ssh: not logged in", Fix: "gh auth login -h github.com", Exit: out.ExitInfra}
	e.api.probeErr = fmt.Errorf("runner probe: %w", &host.ExecError{Op: "gh codespace ssh", Err: cause, Permanent: true})
	o := runOpts("true")
	o.JSON = true
	if code := e.c.Run(context.Background(), o); code != out.ExitInfra {
		t.Fatalf("exit %d, want 5", code)
	}
	var v struct{ Code, Fix string }
	decode(t, e.stderr, &v)
	if v.Code != "not_logged_in" || v.Fix != "gh auth login -h github.com" {
		t.Fatalf("error %+v: the real cause and its fix must come out, not host_unreachable", v)
	}
}

// Retries that ran out keep the cause the transport found, if it found one.
func TestRunKeepsTheTransportsFixWhenTheRetriesRunOut(t *testing.T) {
	cause := &out.Error{Code: out.CodeHostUnreachable, Message: "no SSH server started on codespace cs-1", Fix: "add sshd:1", Exit: out.ExitInfra}
	for _, end := range []error{context.DeadlineExceeded, runner.ErrNotStarted} {
		e := newEnv(t, running(1))
		e.api.probeErr = fmt.Errorf("runner probe: %w: %w", end, &host.ExecError{Op: "gh codespace ssh", Err: cause})
		o := runOpts("true")
		o.JSON = true
		if code := e.c.Run(context.Background(), o); code != out.ExitInfra {
			t.Fatalf("exit %d, want 5", code)
		}
		var v struct{ Code, Fix string }
		decode(t, e.stderr, &v)
		if v.Code != "host_unreachable" || v.Fix != "add sshd:1" {
			t.Errorf("%v: error %+v", end, v)
		}
	}
}

// A host that never answered may hold jobs: down --delete must leave it alone.
func TestDownDeleteSkipsAHostWithoutAnSSHServer(t *testing.T) {
	e := newEnv(t, running(1))
	e.api.probeErr = fmt.Errorf("runner probe: %w: %w", context.DeadlineExceeded, &host.ExecError{Op: "gh codespace ssh",
		Err: &out.Error{Code: out.CodeHostUnreachable, Message: "no SSH server started", Fix: "add sshd:1", Exit: out.ExitInfra}})
	e.c.Down(context.Background(), DownOptions{Delete: true})
	if len(e.be.deleted) != 0 || !strings.Contains(e.stderr.String(), "Fix: add sshd:1") {
		t.Fatalf("deleted %v; stderr %q", e.be.deleted, e.stderr.String())
	}
}

func TestUpDoesNotRecreateAHostThatIsStillListed(t *testing.T) {
	deleting := running(2)
	deleting.State, deleting.RawState = host.NotFound, "Deleted"
	e := newEnv(t, running(1), deleting)
	code := e.c.Up(context.Background(), UpOptions{N: 2, Max: 2, Yes: true, JSON: true})
	if code != out.ExitInfra || len(e.be.created) != 0 {
		t.Fatalf("exit %d, created %v", code, e.be.created)
	}
	var v struct{ Code string }
	decode(t, e.stderr, &v)
	if v.Code != "host_state" {
		t.Fatalf("error %+v", v)
	}
}

func TestRunWithNoUsableHostSaysWhatIsWrongWithIt(t *testing.T) {
	for _, c := range []struct {
		state    host.State
		raw, fix string
	}{
		{host.Failed, "Failed", "gh codespace delete -c cs-1"},
		{host.Unknown, "Weird", "gh codespace delete -c cs-1"},
		{host.NotFound, "Deleted", "wait a minute"},
	} {
		t.Run(c.raw, func(t *testing.T) {
			h := running(1)
			h.State, h.RawState = c.state, c.raw
			e := newEnv(t, h)
			o := runOpts("true")
			o.JSON = true
			code := e.c.Run(context.Background(), o)
			var v struct{ Code, Message, Fix string }
			decode(t, e.stderr, &v)
			if code != out.ExitInfra || v.Code != "host_state" || !strings.Contains(v.Message, "gatehaul-1") || !strings.Contains(v.Message, c.raw) || !strings.Contains(v.Fix, c.fix) {
				t.Fatalf("exit %d, error %+v", code, v)
			}
			if s := e.stderr.String(); strings.Contains(s, "gatehaul-0") || strings.Contains(s, "-n 0") {
				t.Fatalf("stderr names host 0: %s", s)
			}
		})
	}
}

func TestUpReportsAFailedHostInsteadOfCountingIt(t *testing.T) {
	failed := running(1)
	failed.State, failed.RawState = host.Failed, "Failed"
	e := newEnv(t, failed)
	code := e.c.Up(context.Background(), UpOptions{N: 1, Max: 2, Yes: true, JSON: true})
	var v struct{ Code, Fix string }
	decode(t, e.stderr, &v)
	if code != out.ExitInfra || v.Code != "host_state" || !strings.Contains(v.Fix, "gh codespace delete -c cs-1") {
		t.Fatalf("exit %d, error %+v", code, v)
	}
}

func TestDownDeleteWakesAStoppedHostAndSkipsItWhenJobsAreQueued(t *testing.T) {
	stopped := running(2)
	stopped.State, stopped.RawState = host.Stopped, "Shutdown"
	e := newEnv(t, stopped)
	e.api.probe.QueueDepth = 1
	if code := e.c.Down(context.Background(), DownOptions{Delete: true}); code != out.ExitOK {
		t.Fatalf("exit %d; stderr %q", code, e.stderr.String())
	}
	if len(e.be.deleted) != 0 {
		t.Fatalf("deleted %v: jobs wait in its queue", e.be.deleted)
	}
	if !strings.Contains(e.stdout.String(), "gatehaul-2: skipped: 1 job(s) are queued") {
		t.Fatalf("stdout %q", e.stdout.String())
	}
}

func TestDownStopsAHostThatLacksATool(t *testing.T) {
	e := newEnv(t, running(1))
	e.api.probe.Tools["flock"] = false
	if code := e.c.Down(context.Background(), DownOptions{}); code != out.ExitOK {
		t.Fatalf("exit %d; stdout %q", code, e.stdout.String())
	}
	if len(e.be.stopped) != 1 || e.be.stopped[0] != "gatehaul-1" {
		t.Fatalf("stopped %v: a host with a missing tool must still be stoppable", e.be.stopped)
	}
}

func TestDownFailedHostIsOnlyDeletedOnRequest(t *testing.T) {
	failed := running(1)
	failed.State, failed.RawState = host.Failed, "Failed"
	e := newEnv(t, failed, running(2))
	if code := e.c.Down(context.Background(), DownOptions{}); code != out.ExitOK {
		t.Fatalf("exit %d", code)
	}
	if len(e.be.deleted) != 0 || len(e.be.stopped) != 1 || e.be.stopped[0] != "gatehaul-2" {
		t.Fatalf("deleted %v stopped %v", e.be.deleted, e.be.stopped)
	}
	e.be.stopped = nil
	if code := e.c.Down(context.Background(), DownOptions{Delete: true}); code != out.ExitOK {
		t.Fatalf("exit %d", code)
	}
	if len(e.be.deleted) != 2 {
		t.Fatalf("deleted %v, want both hosts", e.be.deleted)
	}
}
