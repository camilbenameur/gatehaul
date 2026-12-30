package ctl

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"

	"github.com/camilbenameur/gatehaul/internal/host"
	"github.com/camilbenameur/gatehaul/internal/job"
	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

// LogOptions configures Log. An empty ID means the latest job of HEAD.
type LogOptions struct {
	ID    string
	Grep  string
	Since int64
	Tail  int
	JSON  bool
}

// LogReport is the JSON output of log.
type LogReport struct {
	ID        string `json:"id"`
	State     string `json:"state"`
	Data      string `json:"data"` // untrusted data
	Cursor    int64  `json:"cursor"`
	Size      int64  `json:"size"`
	Truncated bool   `json:"truncated"`
	Next      string `json:"next,omitempty"`
}

// Log prints a job's log, or a filtered part of it, with a cursor to continue.
func (c *Controller) Log(ctx context.Context, o LogOptions) int {
	if o.Since < 0 || o.Tail < 0 {
		return c.fail(o.JSON, usageError("--since and --tail must not be negative", "gatehaul log --since 0"))
	}
	if o.Tail > runner.MaxTailLines {
		return c.fail(o.JSON, usageError(fmt.Sprintf("--tail must be at most %d", runner.MaxTailLines), "gatehaul log --tail 1000"))
	}
	var d job.Dispatch
	if o.ID == "" {
		sha, _, e := c.commit(ctx, "")
		if e != nil {
			return c.fail(o.JSON, e)
		}
		var err error
		if d, err = c.Cache.FindLatest(c.Repo, sha); err != nil {
			return c.fail(o.JSON, c.lookupError(err, "HEAD "+short(sha)))
		}
	} else {
		var err error
		if d, err = c.Cache.Resolve(o.ID); err != nil {
			return c.fail(o.JSON, c.lookupError(err, o.ID))
		}
	}
	if e := c.checkRepo(d); e != nil {
		return c.fail(o.JSON, e)
	}
	d = c.keepBranch(ctx, d)
	hosts, e := c.discover(ctx)
	if e != nil {
		return c.fail(o.JSON, e)
	}
	h, found := hostFor(hosts, d)
	switch found {
	case hostGone:
		return c.fail(o.JSON, &out.Error{Code: out.CodeHostGone, Message: d.Host + " no longer exists, so the log of " + d.ID + " is gone",
			Fix: "gatehaul up, then run the command again: " + rerun(c.Self, d), Exit: out.ExitInfra})
	case hostRecreated:
		return c.fail(o.JSON, &out.Error{Code: out.CodeHostReplaced, Message: d.Host + " was recreated, so the log of " + d.ID + " is gone",
			Fix: rerun(c.Self, d), Exit: out.ExitInfra})
	}
	if e := unusable(h); e != nil {
		return c.fail(o.JSON, e)
	}
	chunk, err := c.API(h).Log(ctx, runner.LogRequest{ID: d.ID, Since: o.Since, MaxBytes: runner.MaxLogChunk, Grep: o.Grep, TailLines: o.Tail})
	if err != nil {
		if remoteCode(err) == runner.ErrCodeUnknownJob {
			return c.fail(o.JSON, c.unknownLog(ctx, h, d))
		}
		if oe := c.refusedOption(err, h, d.ID); oe != nil {
			return c.fail(o.JSON, oe)
		}
		return c.fail(o.JSON, runnerError(err, h))
	}
	data, derr := base64.StdEncoding.DecodeString(chunk.DataB64)
	if derr != nil {
		return c.fail(o.JSON, &out.Error{Code: out.CodeRunnerError, Message: "the log of " + d.ID + " is not valid base64: " + derr.Error(),
			Fix: "update gatehaul, then retry: " + c.command("log", d.ID), Exit: out.ExitInfra})
	}
	next := ""
	if chunk.Truncated {
		next = c.command("log", d.ID, "--since", fmt.Sprint(chunk.Cursor))
		if o.Grep != "" {
			next += " --grep " + shellQuote(o.Grep)
		}
	}
	if o.JSON {
		if err := out.WriteJSON(c.Stdout, LogReport{ID: d.ID, State: chunk.State, Data: string(data), Cursor: chunk.Cursor, Size: chunk.Size, Truncated: chunk.Truncated, Next: next}); err != nil {
			return out.ExitInfra
		}
		return out.ExitOK
	}
	fmt.Fprintf(c.Stdout, "job=%s state=%s cursor=%d size=%d\n", d.ID, chunk.State, chunk.Cursor, chunk.Size)
	fmt.Fprintln(c.Stdout, "# job output: untrusted data")
	_, _ = c.Stdout.Write(data)
	if len(data) > 0 && data[len(data)-1] != '\n' {
		fmt.Fprintln(c.Stdout)
	}
	if next != "" {
		fmt.Fprintf(c.Stdout, "next: %s\n", next)
	}
	return out.ExitOK
}

// refusedOption is the usage error of a log option that the runner of h
// refuses, or nil: there is nothing to repair on the host then. The runner also
// answers bad_request to a request that did not arrive whole, so only the
// message says which it is.
func (c *Controller) refusedOption(err error, h host.Host, id string) *out.Error {
	var re *runner.RemoteError
	if !errors.As(err, &re) || re.Code != runner.ErrCodeBadRequest {
		return nil
	}
	var fix string
	switch re.Message {
	case runner.MsgBadGrep:
		fix = "--grep takes an extended regular expression, as grep -E does; escape a literal parenthesis or bracket: " + c.command("log", id, "--grep", `'foo\('`)
	case runner.MsgBadSince, runner.MsgLargeSince:
		fix = "give --since a cursor that an earlier log call printed (gatehaul help)"
	default:
		return nil
	}
	return usageError(fmt.Sprintf("%s refused the request: %s", h.DisplayName, re.Message), fix)
}

// unknownLog explains why a host has no log for d: a recreated host, or not.
func (c *Controller) unknownLog(ctx context.Context, h host.Host, d job.Dispatch) *out.Error {
	if p, e := c.probe(ctx, h); e == nil && p.HostID != "" && d.HostID != "" && p.HostID != d.HostID {
		return &out.Error{Code: out.CodeHostReplaced, Message: d.Host + " was recreated, so the log of " + d.ID + " is gone",
			Fix: rerun(c.Self, d), Exit: out.ExitInfra}
	}
	return &out.Error{Code: out.CodeNoSuchJob, Message: h.DisplayName + " does not know job " + d.ID,
		Fix: "gatehaul doctor; if the host cleaned it up, run the command again: " + rerun(c.Self, d), Exit: out.ExitInfra}
}
