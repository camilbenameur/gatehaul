package ctl

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

func TestWaitForAnUnknownJobLeavesTheOthersAlone(t *testing.T) {
	e := newEnv(t, running(1))
	unknown, busy := "1-01JB0000000000000000000001", "1-01JB0000000000000000000002"
	seed(t, e, unknown, headSHA)
	seed(t, e, busy, headSHA)
	e.api.waitFn = func(r runner.WaitRequest) ([]runner.JobStatus, error) {
		for _, id := range r.IDs { // like the runner: one unknown id refuses the call
			if id == unknown {
				return nil, &runner.RemoteError{Code: runner.ErrCodeUnknownJob, Message: "no such job: " + id}
			}
		}
		return []runner.JobStatus{{Schema: 1, ID: busy, State: "running", HostID: "hid-1"}}, nil
	}
	code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{unknown, busy}, Block: time.Minute})
	if code == out.ExitOK || !strings.Contains(e.stderr.String(), unknown) {
		t.Fatalf("exit %d, stderr %q; want an error about %s", code, e.stderr.String(), unknown)
	}
	if !e.cache.IsTerminal(unknown) || e.cache.IsTerminal(busy) {
		t.Fatalf("terminal: unknown job %v, running job %v; want true and false", e.cache.IsTerminal(unknown), e.cache.IsTerminal(busy))
	}
}
