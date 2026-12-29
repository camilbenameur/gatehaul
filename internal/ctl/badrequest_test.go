package ctl

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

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
