package ctl

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	"github.com/camilbenameur/gatehaul/internal/host"
	"github.com/camilbenameur/gatehaul/internal/job"
	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

// cancelBudget bounds one cancel call. The runner may spend up to about 80 s
// stopping a job (TERM, KILL, the sweep, then waiting for the job's lock) on
// top of the time to wake a stopped host.
const cancelBudget = probeBudget + 2*time.Minute

// CancelOptions configures Cancel. An empty ID means the unique unfinished job
// of HEAD; otherwise it is a full id or a unique prefix.
type CancelOptions struct {
	ID   string
	JSON bool
}

// CancelReport is the JSON output of cancel. Cancelled is true when this call
// is what ended the job; a job that had already ended is reported as it is,
// with Cancelled false.
type CancelReport struct {
	ID          string `json:"id"`
	State       string `json:"state"`
	Cancelled   bool   `json:"cancelled"`
	Exit        int    `json:"exit"`
	Host        string `json:"host,omitempty"`
	FailureKind string `json:"failure_kind,omitempty"`
	Stage       string `json:"stage,omitempty"`
	Reason      string `json:"reason,omitempty"`
	Code        string `json:"code,omitempty"`
	Note        string `json:"note,omitempty"`
	Next        string `json:"next,omitempty"`
}

// Cancel stops a job: a queued one never starts, a running one gets TERM, then
// KILL, then a sweep of whatever it started. It is idempotent: cancelling a
// job that already ended changes nothing and exits 0. The exit code is 0 once
// the job has ended (whatever its state), 3 if the host could not stop it in
// time, and 5 when the host could not be reached.
func (c *Controller) Cancel(ctx context.Context, o CancelOptions) int {
	d, e := c.cancelTarget(ctx, o)
	if e != nil {
		return c.fail(o.JSON, e)
	}
	if e := c.checkRepo(d); e != nil {
		return c.fail(o.JSON, e)
	}
	r := c.cachedResult(d).reopened()
	note := ""
	if r.done {
		note = fmt.Sprintf("it was already %s: nothing to cancel", r.state)
		return c.cancelReport(r, false, note, o.JSON)
	}
	hosts, e := c.discover(ctx)
	if e != nil {
		return c.fail(o.JSON, e)
	}
	h, found := hostFor(hosts, d)
	switch found {
	case hostGone:
		c.markGone(r)
		return c.cancelReport(r, false, r.status.Reason, o.JSON)
	case hostRecreated:
		c.markReplaced(r, "")
		return c.cancelReport(r, false, r.status.Reason, o.JSON)
	}
	if e := unusable(h); e != nil {
		return c.fail(o.JSON, e)
	}
	if e := c.cancelOn(ctx, h, r); e != nil {
		return c.fail(o.JSON, e)
	}
	note = ""
	switch {
	case r.code != "":
		note = r.status.Reason
	case r.state != job.Cancelled && r.done:
		note = fmt.Sprintf("it was already %s: nothing to cancel", r.state)
	}
	return c.cancelReport(r, r.state == job.Cancelled && r.code == "", note, o.JSON)
}

// cancelTarget finds the job to cancel.
func (c *Controller) cancelTarget(ctx context.Context, o CancelOptions) (job.Dispatch, *out.Error) {
	if o.ID != "" {
		d, err := c.Cache.Resolve(o.ID)
		if err != nil {
			return job.Dispatch{}, c.lookupError(err, o.ID)
		}
		return d, nil
	}
	sha, _, e := c.commit(ctx, "")
	if e != nil {
		return job.Dispatch{}, e
	}
	d, err := c.Cache.FindActive(c.Repo, sha)
	if err != nil {
		return job.Dispatch{}, c.lookupError(err, "the pending job of "+short(sha))
	}
	return d, nil
}

// cachedResult is what this machine already knows of d: the saved status when
// it is a terminal one, else a queued job.
func (c *Controller) cachedResult(d job.Dispatch) *jobResult {
	r := queuedResult(d)
	if st, ok, err := c.Cache.LoadStatus(d.ID); err == nil && ok {
		if s, perr := job.Parse(st.State); perr == nil {
			r.status, r.state, r.done = st, s, s.Terminal()
			if s == job.Lost {
				r.code = codeForStage(st.Stage)
			}
		}
	}
	return r
}

// queuedResult is a job nothing is known of but its dispatch.
func queuedResult(d job.Dispatch) *jobResult {
	return &jobResult{d: d, state: job.Queued, status: runner.JobStatus{ID: d.ID, State: string(job.Queued), HostID: d.HostID, SHA: d.SHA}}
}

// reopened is r for a command that looks its host up again. A job recorded lost
// only because a list of codespaces did not show its host is pending again:
// such a list proves little, that of another account is empty. Until the host
// answers, lost stays the last state known of it.
func (r *jobResult) reopened() *jobResult {
	if !job.LostByList(r.status) {
		return r
	}
	n := queuedResult(r.d)
	n.askAgain, n.state, n.status.State = true, job.Lost, string(job.Lost)
	n.status.Reason = "recorded lost while " + r.d.Host + " was not listed, and not confirmed by the host"
	return n
}

// cancelOn asks host h to cancel r and records what it answers in r and in the
// cache.
func (c *Controller) cancelOn(ctx context.Context, h host.Host, r *jobResult) *out.Error {
	cctx, cancel := context.WithTimeout(ctx, cancelBudget)
	defer cancel()
	st, err := c.API(h).Cancel(cctx, r.d.ID)
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return interrupted()
	case remoteCode(err) == runner.ErrCodeUnknownJob:
		if e := c.unknownJob(ctx, h, r); e != nil {
			return e
		}
		return r.err
	case isOutcomeUnknown(err), errors.Is(err, context.DeadlineExceeded):
		return &out.Error{Code: out.CodeOutcomeUnknown, ID: r.d.ID,
			Message: fmt.Sprintf("the answer of %s was lost: job %s may or may not be cancelled", h.DisplayName, r.d.ID),
			Fix:     "cancel is idempotent: " + c.command("cancel", r.d.ID), Exit: out.ExitInfra}
	default:
		return runnerError(err, h)
	}
	state, perr := job.Parse(st.State)
	if perr != nil {
		return &out.Error{Code: out.CodeRunnerError, Message: fmt.Sprintf("%s reported %v for job %s", h.DisplayName, perr, r.d.ID),
			Fix: "update gatehaul, then run: " + c.command("status", r.d.ID), Exit: out.ExitInfra}
	}
	if st.HostID != "" && r.d.HostID != "" && st.HostID != r.d.HostID {
		c.markReplaced(r, st.HostID)
		return nil
	}
	r.status, r.state, r.done = st, state, state.Terminal()
	c.cacheWarn(c.Cache.SaveStatus(st))
	return nil
}

// cancelReport prints the outcome and returns the exit code: 0 once the job
// has ended, 3 while it has not.
func (c *Controller) cancelReport(r *jobResult, cancelled bool, note string, asJSON bool) int {
	rep := CancelReport{
		ID: r.d.ID, State: string(r.state), Cancelled: cancelled, Exit: out.ExitOK, Host: r.d.Host,
		FailureKind: r.status.FailureKind, Stage: r.status.Stage, Reason: oneLine(r.reason()), Code: string(r.code), Note: note,
	}
	switch {
	case !r.done:
		rep.Exit, rep.Next = out.ExitRunning, c.command("cancel", r.d.ID)
		rep.Note = "the host did not stop the job in time; it is still " + string(r.state)
	case r.state == job.Cancelled:
	case r.code == out.CodeHostGone, r.code == out.CodeHostReplaced:
		// The job died with its host. Its next command starts it again, which
		// is not what someone who cancels it wants.
	case r.state == job.Succeeded && r.d.Gate != nil:
		// The command succeeding says nothing of the gate. Only read, as status
		// does.
		var v GateReport
		switch ok, err := c.Cache.LoadVerdict(r.d.ID, &v); {
		case err != nil || !ok:
			rep.Next = c.command("wait", r.d.ID)
			rep.Note += "; the gate has no verdict yet: it is not green"
		case v.Exit != out.ExitOK:
			rep.Next, rep.Code = c.command("log", r.d.ID), string(v.Code)
			rep.Note += "; the gate is not green"
		}
	default:
		rep.Next = r.next(c.Self)
	}
	if asJSON {
		if err := out.WriteJSON(c.Stdout, rep); err != nil {
			return out.ExitInfra
		}
		return rep.Exit
	}
	writeCancelText(c.Stdout, rep)
	return rep.Exit
}

func writeCancelText(w io.Writer, rep CancelReport) {
	fmt.Fprintf(w, "job=%s state=%s host=%s\n", rep.ID, rep.State, rep.Host)
	if rep.State != string(job.Succeeded) {
		writeDiagnostic(w, rep.FailureKind, rep.Stage, rep.Code, rep.Reason)
	} else {
		writeDiagnostic(w, "", "", rep.Code, "")
	}
	if rep.Note != "" && rep.Note != rep.Reason {
		fmt.Fprintf(w, "# %s\n", rep.Note)
	}
	if rep.Next != "" {
		fmt.Fprintf(w, "next: %s\n", rep.Next)
	}
}
