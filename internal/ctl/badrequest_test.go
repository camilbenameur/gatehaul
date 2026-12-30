package ctl

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/job"
	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

// An option that the runner refuses is a mistake in the command, never a
// broken host: exit 2, and no Fix that stops, deletes or recreates anything.

func wantUsageError(t *testing.T, e *env, code int, wantFix string) {
	t.Helper()
	var v errJSON
	decode(t, e.stderr, &v)
	if code != out.ExitUsage || v.Code != string(out.CodeUsage) || !strings.Contains(v.Fix, wantFix) {
		t.Errorf("exit %d, error %+v; want a usage error (exit 2) whose Fix holds %q", code, v, wantFix)
	}
	if strings.Contains(v.Fix, "--delete") || strings.Contains(v.Fix, "doctor") {
		t.Errorf("Fix %q blames the host", v.Fix)
	}
}

func TestRunRefusesATimeoutTheRunnerWouldRefuse(t *testing.T) {
	for _, d := range []time.Duration{25 * time.Hour, 24*time.Hour + time.Second, 500 * time.Millisecond, 0, -time.Minute} {
		t.Run(d.String(), func(t *testing.T) {
			e := newEnv(t, running(1))
			e.api.probeErr = fmt.Errorf("the host was contacted")
			o := runOpts("true")
			o.Timeout, o.JSON = d, true
			code := e.c.Run(context.Background(), o)
			wantUsageError(t, e, code, "--timeout 30m")
			if len(e.api.submits) != 0 {
				t.Error("a job was submitted")
			}
		})
	}
	for _, d := range []time.Duration{time.Second, 24 * time.Hour} {
		e := newEnv(t, running(1))
		e.api.waitFn = e.advanceWait("succeeded")
		o := runOpts("true")
		o.Timeout = d
		if code := e.c.Run(context.Background(), o); code != out.ExitOK {
			t.Errorf("--timeout %s: exit %d; stderr %q", d, code, e.stderr.String())
		}
	}
}

func TestLogRefusesATailTheRunnerWouldRefuse(t *testing.T) {
	const id = "1-01JB0000000000000000000001"
	e := newEnv(t, running(1))
	seed(t, e, id, headSHA)
	e.api.logFn = func(runner.LogRequest) (runner.LogChunk, error) {
		return runner.LogChunk{}, fmt.Errorf("the host was contacted")
	}
	code := e.c.Log(context.Background(), LogOptions{ID: id, Tail: 100001, JSON: true})
	wantUsageError(t, e, code, "--tail 1000")
}

func TestBadRequestOfTheRunnerIsAUsageError(t *testing.T) {
	const id = "1-01JB0000000000000000000001"
	for _, c := range []struct {
		name    string
		o       LogOptions
		message string
		fix     string
	}{
		{"pattern", LogOptions{ID: id, Grep: "foo("}, "invalid grep pattern", `gatehaul log ` + id + ` --grep 'foo\('`},
		{"another option", LogOptions{ID: id, Since: 1 << 62}, "invalid since", "gatehaul help"},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t, running(1))
			seed(t, e, id, headSHA)
			e.api.logFn = func(runner.LogRequest) (runner.LogChunk, error) {
				return runner.LogChunk{}, &runner.RemoteError{Code: runner.ErrCodeBadRequest, Message: c.message}
			}
			c.o.JSON = true
			code := e.c.Log(context.Background(), c.o)
			if !strings.Contains(e.stderr.String(), c.message) {
				t.Errorf("stderr %q does not say %q", e.stderr.String(), c.message)
			}
			wantUsageError(t, e, code, c.fix)
		})
	}
}

// TestEndToEndLogWithABadPattern has grep itself refuse the pattern.
func TestEndToEndLogWithABadPattern(t *testing.T) {
	e := newE2E(t)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, stdout, stderr := e.controller()
	if code := c.Run(ctx, RunOptions{Prio: DefaultPrio, Timeout: time.Minute, Block: time.Minute, Cmd: []string{"echo 'foo('"}}); code != out.ExitOK {
		t.Fatalf("run: exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	id := strings.TrimPrefix(strings.Fields(stdout.String())[0], "job=")

	c, _, stderr = e.controller()
	if code := c.Log(ctx, LogOptions{ID: id, Grep: "foo("}); code != out.ExitUsage || strings.Contains(stderr.String(), "--delete") {
		t.Fatalf("log --grep 'foo(': exit %d, want 2\nstderr %s", code, stderr)
	}
	// The pattern that the Fix line gives works.
	c, stdout, stderr = e.controller()
	if code := c.Log(ctx, LogOptions{ID: id, Grep: `foo\(`}); code != out.ExitOK || !strings.Contains(stdout.String(), "foo(\n") {
		t.Fatalf("log --grep 'foo\\(': exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
}

// The runner also answers bad_request to a request that did not arrive whole,
// on any call: that is no mistake in the command.
func cutHeader() error {
	return &runner.RemoteError{Code: runner.ErrCodeBadRequest, Message: "the request header is not terminated"}
}

func TestPatchThatCouldNotBeFetchedIsNeverASuccess(t *testing.T) {
	e := newGenEnv(t)
	data := e.twoFiles()
	serveGen(e.api, data, sumHex(data))
	e.api.patchFn = func(string) (runner.PatchData, error) { return runner.PatchData{}, cutHeader() }

	check := func(what string, code int) {
		t.Helper()
		text := e.stdout.String() + e.stderr.String()
		if code != out.ExitInfra || !strings.Contains(text, "patch: not applied (runner_error)") {
			t.Errorf("%s: exit %d, want 5\n%s", what, code, text)
		}
	}
	check("gen", e.gen(genOpts("gofmt", "-w", ".")))
	id := e.api.submits[0].ID
	e.reset()
	check("apply", e.c.Apply(context.Background(), ApplyOptions{ID: id}))
	e.reset()
	check("wait", e.c.Wait(context.Background(), WaitOptions{IDs: []string{id}, Block: time.Second}))
	if got := fileText(t, e.repo, "f.txt"); got != origF {
		t.Errorf("f.txt = %q", got)
	}
}

func TestBadRequestThatIsNoOptionIsNotAUsageError(t *testing.T) {
	const id = "1-01JB0000000000000000000001"
	want := func(t *testing.T, e *env, code int) {
		t.Helper()
		// The runner's answer is reported as it is, with no word about options.
		text := e.stderr.String()
		if code != out.ExitInfra || !strings.Contains(text, "gatehaul-1: bad_request: ") || strings.Contains(text, "option") {
			t.Errorf("exit %d, want 5 and the runner's answer\n%s", code, text)
		}
	}
	t.Run("wait after the job was accepted", func(t *testing.T) {
		e := newEnv(t, running(1))
		e.api.waitFn = func(runner.WaitRequest) ([]runner.JobStatus, error) { return nil, cutHeader() }
		want(t, e, e.c.Run(context.Background(), runOpts("true")))
	})
	t.Run("submit", func(t *testing.T) {
		e := newEnv(t, running(1))
		e.api.submitErrs = []error{&runner.RemoteError{Code: runner.ErrCodeBadRequest, Message: "job x is being submitted by another connection"}}
		want(t, e, e.c.Run(context.Background(), runOpts("true")))
	})
	t.Run("log with a pattern", func(t *testing.T) {
		e := newEnv(t, running(1))
		seed(t, e, id, headSHA)
		e.api.logFn = func(runner.LogRequest) (runner.LogChunk, error) { return runner.LogChunk{}, cutHeader() }
		want(t, e, e.c.Log(context.Background(), LogOptions{ID: id, Grep: "x", Since: 1}))
	})
}

func TestAPatchErrorOfAnyExitIsNotASuccess(t *testing.T) {
	r := &jobResult{state: job.Succeeded, done: true, patch: &patchOutcome{err: &out.Error{Exit: out.ExitUsage}}}
	if code := exitFor([]*jobResult{r}, false); code == out.ExitOK {
		t.Errorf("exit 0 for a patch that was not applied")
	}
}
