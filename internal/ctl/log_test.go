package ctl

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/clock"
	"github.com/camilbenameur/gatehaul/internal/host"
	"github.com/camilbenameur/gatehaul/internal/job"
	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

// countLogs counts the log calls, each of which is an ssh connection.
type countLogs struct {
	runner.API
	n *int
}

func (c countLogs) Log(ctx context.Context, r runner.LogRequest) (runner.LogChunk, error) {
	*c.n++
	return c.API.Log(ctx, r)
}

func TestGateReadsALongLogInOneCall(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": goPass3})
	c, stdout, stderr := e.controller()
	calls := 0
	c.API = func(h host.Host) runner.API {
		return countLogs{runner.NewClient(e.backend.Transport(h), e.backend.Root(h), clock.Real{}), &calls}
	}
	o := gateCmd("head -c 1000000 /dev/zero | tr '\\0' x | fold -w 99; echo; cat results.txt")
	o.Prio, o.Timeout, o.Block = DefaultPrio, time.Minute, time.Minute
	if code := c.Gate(context.Background(), o); code != out.ExitOK || !strings.Contains(stdout.String(), "3 tests executed") {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	if calls != 1 {
		t.Errorf("the verdict took %d log calls, want 1", calls)
	}
}

func TestLogNextKeepsTheFilter(t *testing.T) {
	e := newEnv(t, running(1))
	id := "1-01JB0000000000000000000001"
	seed(t, e, id, headSHA)
	e.api.logFn = func(runner.LogRequest) (runner.LogChunk, error) {
		return runner.LogChunk{Schema: 1, ID: id, State: "failed", DataB64: b64("x\n"), Cursor: 99, Size: 120, Truncated: true}, nil
	}
	if code := e.c.Log(context.Background(), LogOptions{ID: id, Grep: "it's|FAIL"}); code != out.ExitOK {
		t.Fatalf("exit %d; stderr %q", code, e.stderr.String())
	}
	if want := "\nnext: gatehaul log " + id + ` --since 99 --grep 'it'\''s|FAIL'` + "\n"; !strings.Contains(e.stdout.String(), want) {
		t.Fatalf("stdout %q, want it to contain %q", e.stdout.String(), want)
	}
}

// Matching lines a little longer than half an answer come one to a call: a log
// of runner.MaxLogFile bytes of them is still read to its end.
func TestGateReadsALogOfLongMatchingLines(t *testing.T) {
	e := newEnv(t, running(1))
	id := "1-01JB0000000000000000000001"
	seed(t, e, id, headSHA)
	d, err := e.cache.LoadDispatch(id)
	if err != nil {
		t.Fatal(err)
	}
	d.Gate = &job.GateSpec{Nonce: "ab12"}
	const lines = runner.MaxLogFile / (runner.MaxLogChunk/2 + 1)
	e.api.logFn = func(r runner.LogRequest) (runner.LogChunk, error) {
		return runner.LogChunk{Schema: 1, ID: id, DataB64: b64("x\n"), Cursor: r.Since + 1, Truncated: r.Since+1 < lines}, nil
	}
	data, fail := e.c.gateLog(context.Background(), d)
	if fail != nil || len(data) != 2*lines {
		t.Fatalf("%d bytes, %v; want %d lines", len(data), fail, lines)
	}
}
