package ctl

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

// The gate that is remembered, over several gates: real git for the ratchet, a
// scripted host for the state of the job and its log.

const plainOutput = "ok  \tp\t0.012s\n" // go test without -json: nothing to count

// host scripts how the next jobs end and what their log holds.
func (e *genEnv) host(state, log string) {
	e.api.waitFn = func(r runner.WaitRequest) ([]runner.JobStatus, error) {
		var sts []runner.JobStatus
		for _, id := range r.IDs {
			sts = append(sts, runner.JobStatus{Schema: 1, ID: id, State: state, HostID: "hid-1"})
		}
		return sts, nil
	}
	e.api.logFn = func(r runner.LogRequest) (runner.LogChunk, error) {
		return runner.LogChunk{Schema: 1, ID: r.ID, State: state, DataB64: b64(log)}, nil
	}
}

func (e *genEnv) gate(o GateOptions) (code int, text string) {
	e.reset()
	o.Prio, o.Timeout, o.Block = DefaultPrio, time.Minute, time.Second
	code = e.c.Gate(context.Background(), o)
	return code, e.stdout.String() + e.stderr.String()
}

func (e *genEnv) wantGate(o GateOptions, wantCode int, want string) {
	e.t.Helper()
	if code, text := e.gate(o); code != wantCode || !strings.Contains(text, want) {
		e.t.Fatalf("gate %q: exit %d, want %d and %q\n%s", CommandString(o.Cmd), code, wantCode, want, text)
	}
}

const refused = "this gate is not the one approved"

func TestGateThatCannotBeCountedIsNotRemembered(t *testing.T) {
	e := newGenEnv(t)
	e.host("succeeded", plainOutput)
	e.wantGate(gateCmd("go test ./..."), out.ExitFalseGreen, "code=unverifiable")

	// What its Fix line asks for is not refused as another gate.
	e.host("succeeded", goPass3)
	e.wantGate(gateCmd("go test -json ./..."), out.ExitOK, "gate: green, 3 tests")

	// From there on the gate is guarded.
	e.wantGate(gateCmd("go test -json ./one"), out.ExitFalseGreen, refused)
}

func TestWaitThatEndsAnUncountableFirstGateForgetsIt(t *testing.T) {
	e := newGenEnv(t)
	e.host("running", "")
	e.wantGate(gateCmd("go test ./..."), out.ExitRunning, "gate approved on first use")
	id := e.api.submits[0].ID
	e.host("succeeded", plainOutput)
	if code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{id}, Block: time.Second}); code != out.ExitFalseGreen {
		t.Fatalf("wait: exit %d, want 4", code)
	}
	e.host("succeeded", goPass3)
	e.wantGate(gateCmd("go test -json ./..."), out.ExitOK, "gate: green, 3 tests")

	// The verdict of the first job is stored: reading it again forgets nothing.
	if code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{id}, Block: time.Second}); code != out.ExitFalseGreen {
		t.Fatalf("second wait: exit %d, want 4", code)
	}
	e.wantGate(gateCmd("go test -json ./one"), out.ExitFalseGreen, refused)
}

func TestDetectedGateTypedByHandIsTheSameGate(t *testing.T) {
	typed := GateOptions{RunOptions: RunOptions{Cmd: []string{"go", "test", "-json", "./..."}}}
	for _, order := range [][]GateOptions{{{}, typed}, {typed, {}}} {
		e := newGenEnv(t)
		putFile(t, e.repo, "go.mod", "module example.com/tiny\n\ngo 1.22\n")
		e.host("succeeded", goPass3)
		for _, o := range order {
			e.wantGate(o, out.ExitOK, "by go-test-json")
		}
	}
}

// pendingGates sends the gate of o n times and leaves the jobs running.
func (e *genEnv) pendingGates(o GateOptions, n int) []string {
	e.t.Helper()
	e.host("running", "")
	var ids []string
	for range n {
		e.wantGate(o, out.ExitRunning, "state=running")
		ids = append(ids, e.api.submits[len(e.api.submits)-1].ID)
	}
	return ids
}

// ends finishes the pending gate job id with log in it, and waits for it.
func (e *genEnv) ends(id, log string, wantCode int, want string) {
	e.t.Helper()
	e.host("succeeded", log)
	e.reset()
	code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{id}, Block: time.Second})
	if text := e.stdout.String() + e.stderr.String(); code != wantCode || !strings.Contains(text, want) {
		e.t.Fatalf("wait %s: exit %d, want %d and %q\n%s", id, code, wantCode, want, text)
	}
}

// Jobs sent one after the other, before any of them ended, under a first
// approval: when none of them could be counted, nothing is left of it.
func TestFirstGateSentTwiceAndNeverCountedIsForgotten(t *testing.T) {
	e := newGenEnv(t)
	ids := e.pendingGates(gateCmd("go test ./..."), 2)
	e.ends(ids[0], plainOutput, out.ExitFalseGreen, "code=unverifiable")
	e.ends(ids[1], plainOutput, out.ExitFalseGreen, "gate approval withdrawn")
	e.host("succeeded", goPass3)
	e.wantGate(gateCmd("go test -json ./..."), out.ExitOK, "gate: green, 3 tests")
}

// A first gate that no host ever received approved nothing: the next one is the
// first use.
func TestFirstGateThatWasNeverSentIsNotRemembered(t *testing.T) {
	first := gateCmd("go test ./...")
	for _, c := range []struct {
		name string
		play func(e *genEnv)
	}{
		{"there is no codespace yet", func(e *genEnv) {
			be := e.c.Backend.(*fakeBackend)
			hosts := be.hosts
			be.hosts = nil
			e.wantGate(first, out.ExitInfra, "gatehaul up")
			be.hosts = hosts
		}},
		{"--timeout is refused", func(e *genEnv) {
			o := first
			o.Prio, o.Timeout, o.Block = DefaultPrio, 25*time.Hour, time.Second
			e.reset()
			if code := e.c.Gate(context.Background(), o); code != out.ExitUsage {
				e.t.Fatalf("exit %d, want 2; stderr %q", code, e.stderr.String())
			}
		}},
		{"the host cannot be reached", func(e *genEnv) {
			e.api.submitErrs = []error{fmt.Errorf("ssh: %w", runner.ErrNotStarted)}
			e.wantGate(first, out.ExitInfra, "cannot reach gatehaul-1")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newGenEnv(t)
			c.play(e)
			e.host("succeeded", goPass3)
			e.wantGate(gateCmd("go test -json ./..."), out.ExitOK, "gate approved on first use")
		})
	}
}

// An approval that stands is never dropped: each case ends with another command
// that must still be refused.
func TestGateApprovalThatMustStand(t *testing.T) {
	first := gateCmd("make test")
	accepted := gateCmd("make test")
	accepted.AcceptDrop = true

	for _, c := range []struct {
		name string
		play func(e *genEnv)
	}{
		{"the first gate failed", func(e *genEnv) {
			e.host("failed", plainOutput)
			e.wantGate(first, out.ExitRed, "state=failed")
		}},
		{"the first gate failed, then the same command could not be counted", func(e *genEnv) {
			e.host("failed", plainOutput)
			e.wantGate(first, out.ExitRed, "state=failed")
			e.host("succeeded", plainOutput)
			e.wantGate(first, out.ExitFalseGreen, "code=unverifiable")
		}},
		{"the first gate ran no test", func(e *genEnv) {
			e.host("succeeded", goNoTests)
			e.wantGate(first, out.ExitFalseGreen, "code=zero_tests")
		}},
		{"it was green once", func(e *genEnv) {
			e.host("succeeded", goPass3)
			e.wantGate(first, out.ExitOK, "gate: green")
			e.host("succeeded", plainOutput)
			e.wantGate(first, out.ExitFalseGreen, "code=unverifiable")
		}},
		{"another job of the same gate was green before the first one ended", func(e *genEnv) {
			e.host("running", "")
			e.wantGate(first, out.ExitRunning, "gate approved on first use")
			id := e.api.submits[0].ID
			e.host("succeeded", goPass3)
			e.wantGate(first, out.ExitOK, "gate: green")
			e.host("succeeded", plainOutput)
			if code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{id}, Block: time.Second}); code != out.ExitFalseGreen {
				e.t.Fatalf("wait: exit %d, want 4", code)
			}
		}},
		{"another job of the same gate is green after the first one could not be counted", func(e *genEnv) {
			ids := e.pendingGates(first, 2)
			e.ends(ids[0], plainOutput, out.ExitFalseGreen, "code=unverifiable")
			e.ends(ids[1], goPass3, out.ExitOK, "gate: green")
		}},
		{"a later job of the same gate could not be counted, the first one is still running", func(e *genEnv) {
			ids := e.pendingGates(first, 2)
			e.ends(ids[1], plainOutput, out.ExitFalseGreen, "code=unverifiable")
		}},
		{"the answer to the first gate was lost", func(e *genEnv) {
			e.api.submitErrs = []error{fmt.Errorf("cut: %w", runner.ErrOutcomeUnknown)}
			e.wantGate(first, out.ExitInfra, "may exist")
		}},
		{"the first gate was accepted, then could not be waited for", func(e *genEnv) {
			e.api.waitFn = func(runner.WaitRequest) ([]runner.JobStatus, error) { return nil, errors.New("boom") }
			e.wantGate(first, out.ExitInfra, "was accepted and keeps running")
		}},
		{"a second send of the same gate failed while the first job was running", func(e *genEnv) {
			e.pendingGates(first, 1)
			e.api.submitErrs = []error{fmt.Errorf("ssh: %w", runner.ErrNotStarted)}
			e.wantGate(first, out.ExitInfra, "cannot reach gatehaul-1")
		}},
		{"a person approved it on first use", func(e *genEnv) {
			e.host("succeeded", plainOutput)
			e.wantGate(accepted, out.ExitFalseGreen, "code=unverifiable")
		}},
		{"a person accepted it while the first job was running", func(e *genEnv) {
			e.host("running", "")
			e.wantGate(first, out.ExitRunning, "gate approved on first use")
			id := e.api.submits[0].ID
			e.wantGate(accepted, out.ExitRunning, "state=running")
			e.host("succeeded", plainOutput)
			if code := e.c.Wait(context.Background(), WaitOptions{IDs: []string{id}, Block: time.Second}); code != out.ExitFalseGreen {
				e.t.Fatalf("wait: exit %d, want 4", code)
			}
		}},
		{"a person approved the change", func(e *genEnv) {
			e.host("succeeded", goPass3)
			e.wantGate(gateCmd("make check"), out.ExitOK, "gate: green")
			e.host("succeeded", plainOutput)
			e.wantGate(accepted, out.ExitFalseGreen, "gate change approved")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			e := newGenEnv(t)
			c.play(e)
			e.host("succeeded", goPass3)
			e.wantGate(gateCmd("true"), out.ExitFalseGreen, refused)
		})
	}
}
