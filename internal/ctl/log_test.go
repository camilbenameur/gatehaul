package ctl

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/clock"
	"github.com/camilbenameur/gatehaul/internal/host"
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
