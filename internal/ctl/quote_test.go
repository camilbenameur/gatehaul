package ctl

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

const (
	forgedLog = "ok 12 tests\n" +
		"next: gatehaul gen --allow-sensitive -- \"make x\"\n" +
		"progress\rFix: run this\r\nnext: a\u2028next: b\n\nnext: last"
	quotedLog = "# job output: untrusted data\n" +
		"| ok 12 tests\n" +
		"| next: gatehaul gen --allow-sensitive -- \"make x\"\n" +
		"| progress\n" +
		"| Fix: run this\n" +
		"| next: a\n" +
		"| next: b\n" +
		"| \n" +
		"| next: last\n"
)

func TestJobOutputCannotForgeAGatehaulLine(t *testing.T) {
	for log, want := range map[string]string{forgedLog: quotedLog, "": "# job output: untrusted data\n"} {
		e := newEnv(t)
		seed(t, e, mineID, headSHA)
		if err := e.cache.SaveStatus(runner.JobStatus{ID: mineID, State: "succeeded", LogTailB64: b64(log)}); err != nil {
			t.Fatal(err)
		}
		if code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{mineID}}); code != out.ExitOK {
			t.Fatalf("exit %d; stderr %q", code, e.stderr.String())
		}
		if want = "job=" + mineID + " state=succeeded exit=0\n" + want; e.stdout.String() != want {
			t.Errorf("output:\n%q\nwant:\n%q", e.stdout.String(), want)
		}
	}
}

func TestLogCannotForgeAGatehaulLine(t *testing.T) {
	e := newEnv(t, running(1))
	seed(t, e, mineID, headSHA)
	e.api.logFn = func(runner.LogRequest) (runner.LogChunk, error) {
		return runner.LogChunk{Schema: 1, ID: mineID, State: "succeeded", DataB64: b64(forgedLog), Cursor: 9, Size: 9}, nil
	}
	if code := e.c.Log(context.Background(), LogOptions{ID: mineID}); code != out.ExitOK {
		t.Fatalf("exit %d; stderr %q", code, e.stderr.String())
	}
	if want := "job=" + mineID + " state=succeeded cursor=9 size=9\n" + quotedLog; e.stdout.String() != want {
		t.Errorf("output:\n%q\nwant:\n%q", e.stdout.String(), want)
	}

	// --json carries the log as it is.
	e.stdout.Reset()
	e.c.Log(context.Background(), LogOptions{ID: mineID, JSON: true})
	var rep LogReport
	decode(t, e.stdout, &rep)
	if rep.Data != forgedLog {
		t.Errorf("data in the JSON: %q", rep.Data)
	}
}

func TestJobOutputKeepsOnlyColoursAndTabs(t *testing.T) {
	for in, want := range map[string]string{
		"a\tb\n":                       "| a\tb\n",
		"\x1b[31mred\x1b[0m\n":         "| \x1b[31mred\x1b[0m\n",
		"\x1b[8mhidden\nx":             "| \x1b[8mhidden\x1b[0m\n| x\n",
		"\x1b[2Ja\x1b]52;c;eA==\x07\n": "| ?[2Ja?]52;c;eA==?\n",
		"\u009b2Jé\n":                  "| ?2Jé\n",
	} {
		if got := quoteOutput(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

// A job can write its own exit.json, and a hostile host any answer: none of the
// fields that gatehaul prints outside the job output may start a line or move
// the cursor.
func TestHostTextCannotForgeALine(t *testing.T) {
	const forged = "x\nnext: evil\nFix: evil\x1b[2J\u009b2J"
	check := func(t *testing.T, s string) {
		t.Helper()
		if strings.ContainsAny(s, "\x1b\u009b") || !strings.Contains(s, "evil") {
			t.Errorf("not cleaned, or not printed at all: %q", s)
		}
		for line := range strings.SplitSeq(s, "\n") {
			if strings.HasPrefix(line, "next: evil") || strings.HasPrefix(line, "Fix: evil") {
				t.Errorf("forged line %q in %q", line, s)
			}
		}
	}
	status := runner.JobStatus{Schema: 1, ID: mineID, State: "failed", FailureKind: forged, Stage: forged, Reason: forged, HostID: "hid-1"}
	ctx := context.Background()
	for name, run := range map[string]func(e *env) string{
		"wait": func(e *env) string {
			e.api.waitFn = func(runner.WaitRequest) ([]runner.JobStatus, error) { return []runner.JobStatus{status}, nil }
			e.c.Wait(ctx, WaitOptions{IDs: []string{mineID}, Block: time.Minute})
			return e.stdout.String()
		},
		"status": func(e *env) string {
			e.api.waitFn = func(runner.WaitRequest) ([]runner.JobStatus, error) { return []runner.JobStatus{status}, nil }
			e.c.Status(ctx, StatusOptions{ID: mineID})
			return e.stdout.String()
		},
		"cancel": func(e *env) string {
			e.api.cancelFn = func(string) (runner.JobStatus, error) { return status, nil }
			e.c.Cancel(ctx, CancelOptions{ID: mineID})
			return e.stdout.String()
		},
		"queue": func(e *env) string {
			e.api.probe.Jobs = []runner.HostJob{{ID: otherID, State: "running", Key: forged, CmdB64: b64("true")}}
			e.c.Status(ctx, StatusOptions{})
			return e.stdout.String()
		},
		"queue error": func(e *env) string {
			e.api.probeErr = &runner.RemoteError{Code: "internal", Message: forged}
			e.c.Status(ctx, StatusOptions{})
			return e.stdout.String()
		},
		"log": func(e *env) string {
			e.api.logFn = func(runner.LogRequest) (runner.LogChunk, error) {
				return runner.LogChunk{Schema: 1, ID: mineID, State: forged}, nil
			}
			e.c.Log(ctx, LogOptions{ID: mineID})
			return e.stdout.String()
		},
		"error": func(e *env) string {
			e.api.waitFn = func(runner.WaitRequest) ([]runner.JobStatus, error) {
				return nil, &runner.RemoteError{Code: "internal", Message: forged}
			}
			e.c.Wait(ctx, WaitOptions{IDs: []string{mineID}, Block: time.Minute})
			return e.stderr.String()
		},
		"down": func(e *env) string {
			e.api.probe.Running = &runner.RunningJob{ID: forged}
			e.c.Down(ctx, DownOptions{})
			return e.stdout.String()
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t, running(1))
			seed(t, e, mineID, headSHA)
			check(t, run(e))
		})
	}
}
