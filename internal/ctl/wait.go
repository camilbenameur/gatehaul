package ctl

import (
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/camilbenameur/gatehaul/internal/host"
	"github.com/camilbenameur/gatehaul/internal/job"
	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

// jobResult is what is known about one job while waiting.
type jobResult struct {
	d      job.Dispatch
	status runner.JobStatus
	state  job.State
	code   out.Code // host_replaced when the host was recreated
	done   bool
	patch  *patchOutcome // gen jobs that succeeded: what became of the patch

	// verdict is the gate's decision for a gate job that succeeded.
	verdict *GateReport

	// askAgain is set for a job recorded lost by a list of codespaces alone:
	// its host is looked up again before anything is said of it.
	askAgain bool

	// err says why the job could not be followed: its host cannot be used, or
	// does not know it.
	err *out.Error

	// unanswered is why the last call about the job got no answer, nil after
	// one. That is no failure: the job is still pending.
	unanswered error
}

// open reports whether the job is still to be followed in this call.
func (r *jobResult) open() bool { return !r.done && r.err == nil }

// fail stops following r in this call.
func (r *jobResult) fail(e *out.Error) { r.err, r.code = e, e.Code }

// WaitOptions configures Wait. IDs are full ids or unique prefixes; none means
// the unique pending job of HEAD.
type WaitOptions struct {
	IDs   []string
	Any   bool
	Block time.Duration
	JSON  bool
}

// JobReport is one job in the JSON output.
type JobReport struct {
	ID           string `json:"id"`
	State        string `json:"state"`
	Exit         int    `json:"exit"`
	Code         string `json:"code,omitempty"`
	FailureKind  string `json:"failure_kind,omitempty"`
	Stage        string `json:"stage,omitempty"`
	Reason       string `json:"reason,omitempty"`
	CommandExit  *int   `json:"command_exit_code,omitempty"`
	SHA          string `json:"sha,omitempty"`
	Host         string `json:"host,omitempty"`
	QueuePos     int    `json:"queue_pos,omitempty"`
	LogTail      string `json:"log_tail,omitempty"` // untrusted data
	LogTruncated bool   `json:"log_truncated,omitempty"`
	TreeDirty    bool   `json:"tree_dirty_after,omitempty"`
	Next         string `json:"next,omitempty"`
	Ref          string `json:"ref,omitempty"`
	Dir          string `json:"dir,omitempty"`

	// Patch is set for a gen job that succeeded.
	Patch *PatchReport `json:"patch,omitempty"`

	// Gate is set for a gate job whose command succeeded.
	Gate *GateReport `json:"gate,omitempty"`
}

// Report is the one JSON object that run and wait print.
type Report struct {
	Exit         int         `json:"exit"`
	CompletedIDs []string    `json:"completed_ids"`
	PendingIDs   []string    `json:"pending_ids"`
	Jobs         []JobReport `json:"jobs"`
}

// Wait waits for jobs and never cancels them.
func (c *Controller) Wait(ctx context.Context, o WaitOptions) int {
	if o.Block < 0 {
		return c.fail(o.JSON, usageError("--block must not be negative", "gatehaul wait --block 5m"))
	}
	var ds []job.Dispatch
	if len(o.IDs) == 0 {
		sha, _, e := c.commit(ctx, "")
		if e != nil {
			return c.fail(o.JSON, e)
		}
		d, err := c.Cache.FindActive(c.Repo, sha)
		if err != nil {
			return c.fail(o.JSON, c.lookupError(err, "the pending job of "+short(sha)))
		}
		ds = append(ds, d)
	}
	seen := map[string]bool{}
	for _, p := range o.IDs {
		d, err := c.Cache.Resolve(p)
		if err != nil {
			return c.fail(o.JSON, c.lookupError(err, p))
		}
		if !seen[d.ID] {
			seen[d.ID] = true
			ds = append(ds, d)
		}
	}
	rs, e := c.waitJobs(ctx, ds, !o.Any, o.Block)
	if e != nil {
		return c.fail(o.JSON, e)
	}
	c.applyFinished(ctx, rs, false)
	c.judgeFinished(ctx, rs)
	return c.report(rs, o.Any, o.JSON)
}

// lookupError explains a failed cache lookup.
func (c *Controller) lookupError(err error, what string) *out.Error {
	var amb *job.AmbiguousError
	switch {
	case asAmbiguous(err, &amb):
		return &out.Error{Code: out.CodeAmbiguousJob, Message: err.Error(),
			Fix: "use a longer prefix, or one of: " + strings.Join(amb.Candidates, " "), Exit: out.ExitUsage}
	case isNotFound(err):
		return &out.Error{Code: out.CodeNoSuchJob, Message: "no job matches " + what,
			Fix: "gatehaul run -- <cmd> starts one; dispatched jobs are listed in " + c.Cache.Dir(), Exit: out.ExitInfra}
	}
	return &out.Error{Code: out.CodeCacheError, Message: "cannot read the job cache: " + err.Error(),
		Fix: "check the permissions of " + c.Cache.Dir() + " (set GATEHAUL_CACHE_DIR to move it)", Exit: out.ExitInfra}
}

func (c *Controller) cacheWarn(err error) {
	if err != nil {
		fmt.Fprintf(c.Stderr, "warning: cannot update the job cache in %s: %v\n", c.Cache.Dir(), err)
	}
}

// waitJobs polls the hosts of ds in slices until every job (all) or any job
// ended, or block passed on the controller's clock. A host that cannot be used
// does not stop the wait for the others: its jobs carry the error. Only when no
// job could be followed, all for the same reason, is that error returned,
// without results.
func (c *Controller) waitJobs(ctx context.Context, ds []job.Dispatch, all bool, block time.Duration) ([]*jobResult, *out.Error) {
	for _, d := range ds {
		if e := c.checkRepo(d); e != nil {
			return nil, e
		}
	}
	res := make([]*jobResult, len(ds))
	byID := map[string]*jobResult{}
	for i, d := range ds {
		r := c.cachedResult(c.keepBranch(ctx, d)).reopened()
		res[i], byID[d.ID] = r, r
	}
	if satisfied(res, all) {
		if !slices.ContainsFunc(res, func(r *jobResult) bool { return r.askAgain }) {
			return res, nil
		}
		block = 0 // nothing is left to wait for, only to ask
	}
	hosts, e := c.discover(ctx)
	if e != nil {
		return nil, e
	}
	deadline := c.Clock.Now().Add(block)
	cuts := 0
	for first := true; ; first = false {
		groups := map[int][]*jobResult{}
		var nums []int
		for _, r := range res {
			if r.open() {
				if _, ok := groups[r.d.HostNum]; !ok {
					nums = append(nums, r.d.HostNum)
				}
				groups[r.d.HostNum] = append(groups[r.d.HostNum], r)
			}
		}
		sort.Ints(nums)
		slice := waitSlice
		if len(nums) > 1 {
			slice = multiSlice
		}
		finished := false
		polled := false
		for _, n := range nums {
			// The time left is read again for every host: a slow one must not
			// push the others past the deadline. The first pass asks each of
			// them all the same, or a short --block would only ever ask the
			// first one.
			rem := deadline.Sub(c.Clock.Now())
			if polled && !first && rem <= 0 {
				break
			}
			hs := min(slice, rem)
			if hs < time.Second {
				hs = time.Second
			}
			polled = true
			before := countDone(res)
			var h host.Host
			var live []*jobResult
			for _, r := range groups[n] {
				hh, found := hostFor(hosts, r.d)
				switch found {
				case hostGone:
					c.markGone(r)
				case hostRecreated:
					c.markReplaced(r, "")
				default:
					h = hh
					live = append(live, r)
				}
			}
			if len(live) > 0 {
				e := unusable(h)
				if e == nil {
					e = c.waitGroup(ctx, h, live, byID, hs, all && len(nums) == 1, &cuts)
				}
				if e != nil {
					if e.Code == out.CodeInterrupted {
						return nil, e
					}
					for _, r := range live {
						if r.open() {
							r.fail(e)
						}
					}
					cuts = 0 // the next host starts afresh
				}
			}
			if countDone(res) > before {
				finished = true
			}
		}
		if satisfied(res, all) || countOpen(res) == 0 || !c.Clock.Now().Before(deadline) {
			c.warnUnanswered(res)
			return followed(res)
		}
		if !finished {
			if err := c.Clock.Sleep(ctx, pollPause); err != nil {
				return nil, interrupted()
			}
		}
	}
}

// followed returns rs, or their error when no job could be followed and all for
// the same reason: the error is then the whole answer. Errors that differ are
// reported with their jobs, or only one of them would be told.
func followed(rs []*jobResult) ([]*jobResult, *out.Error) {
	for _, r := range rs {
		if r.err == nil || *r.err != *rs[0].err {
			return rs, nil
		}
	}
	return nil, rs[0].err
}

// warnUnanswered names the hosts whose last call was not answered. The state
// reported for their jobs is an old one, and nothing else tells such a wait
// from that of a job that runs.
func (c *Controller) warnUnanswered(rs []*jobResult) {
	warned := map[int]bool{}
	for _, r := range rs {
		if !r.open() || r.unanswered == nil || warned[r.d.HostNum] {
			continue
		}
		warned[r.d.HostNum] = true
		w := out.Warn("host", out.CodeHostUnreachable,
			fmt.Sprintf("%s did not answer, so the state of its jobs is the last one seen from here: %s", r.d.Host, oneLine(r.unanswered.Error())),
			"gatehaul doctor, then retry (a stopped codespace can take up to 3 minutes to wake): "+c.command("wait", r.d.ID))
		fmt.Fprintf(c.Stderr, "warning: %s\nFix: %s\n", w.Message, w.Fix)
	}
}

func countOpen(rs []*jobResult) int {
	n := 0
	for _, r := range rs {
		if r.open() {
			n++
		}
	}
	return n
}

func countDone(rs []*jobResult) int {
	n := 0
	for _, r := range rs {
		if r.done {
			n++
		}
	}
	return n
}

func satisfied(rs []*jobResult, all bool) bool {
	n := countDone(rs)
	if all {
		return n == len(rs)
	}
	return n > 0
}

// waitGroup makes one wait call to host h for the jobs rs.
func (c *Controller) waitGroup(ctx context.Context, h host.Host, rs []*jobResult, byID map[string]*jobResult, slice time.Duration, all bool, cuts *int) *out.Error {
	ids := make([]string, len(rs))
	for i, r := range rs {
		ids[i] = r.d.ID
	}
	// This call may not outlast its slice by more than the margin (the time to
	// wake a host and open the connection): --block is a promise to the caller.
	cctx, cancel := context.WithTimeout(ctx, slice+callMargin)
	defer cancel()
	sts, err := c.API(h).Wait(cctx, runner.WaitRequest{IDs: ids, Slice: slice, All: all, TailBytes: tailBytes})
	for _, r := range rs {
		r.unanswered = err // only used when the jobs are left pending
	}
	if err != nil {
		switch {
		case ctx.Err() != nil:
			return interrupted()
		case cctx.Err() != nil, errors.Is(err, context.DeadlineExceeded):
			return nil // out of time for this call: the jobs are still pending
		case isOutcomeUnknown(err):
			*cuts++
			if *cuts > maxUnknownWaits {
				return runnerError(err, h)
			}
			return nil // wait is idempotent: ask again
		case remoteCode(err) == runner.ErrCodeUnknownJob && len(rs) > 1:
			// One unknown id makes the host refuse the whole call, and nothing
			// says which: ask about each job alone.
			for _, r := range rs {
				if e := c.waitGroup(ctx, h, []*jobResult{r}, byID, 0, true, cuts); e != nil {
					if e.Code == out.CodeInterrupted {
						return e
					}
					r.fail(e)
				}
			}
			return nil
		case remoteCode(err) == runner.ErrCodeUnknownJob:
			return c.unknownJob(ctx, h, rs[0])
		}
		return runnerError(err, h)
	}
	*cuts = 0
	for _, st := range sts {
		r := byID[st.ID]
		if r == nil || r.done {
			continue
		}
		state, perr := job.Parse(st.State)
		if perr != nil {
			return &out.Error{Code: out.CodeRunnerError, Message: fmt.Sprintf("%s reported %v for job %s", h.DisplayName, perr, st.ID),
				Fix: "update gatehaul, then run: " + c.command("wait", st.ID), Exit: out.ExitInfra}
		}
		if st.HostID != "" && r.d.HostID != "" && st.HostID != r.d.HostID {
			c.markReplaced(r, st.HostID)
			continue
		}
		r.status, r.state, r.done = st, state, state.Terminal()
		c.cacheWarn(c.Cache.SaveStatus(st))
	}
	return nil
}

// unknownJob handles a host that does not know the job, asked about it alone:
// either the codespace was recreated (lost, host_replaced) or something is
// wrong, and r.err says so. The returned error is that of asking the host.
func (c *Controller) unknownJob(ctx context.Context, h host.Host, r *jobResult) *out.Error {
	p, e := c.probe(ctx, h)
	if e != nil {
		return e
	}
	if p.HostID != "" && r.d.HostID != "" && p.HostID != r.d.HostID {
		c.markReplaced(r, p.HostID)
		return nil
	}
	// The same host, and it does not know the job: it never will. Recording it
	// keeps the job from staying "pending" forever (and from making a wait
	// without an id ambiguous).
	c.markLost(r, out.CodeNoSuchJob, stageUnknown, h.DisplayName+" does not know this job (it was refused, or cleaned up)", p.HostID)
	r.err = &out.Error{Code: out.CodeNoSuchJob, Message: fmt.Sprintf("%s does not know job %s", h.DisplayName, r.d.ID),
		Fix: "gatehaul doctor; if the host was cleaned up (gc), run the command again: gatehaul run -- <cmd>", Exit: out.ExitInfra}
	return nil
}

// Stages of the jobs that the controller itself marks lost. The cache keeps the
// stage, so that the code (host_replaced, host_gone) survives a restart.
const (
	stageReplaced = job.StageHostReplaced
	stageGone     = job.StageHostGone
	stageUnknown  = "unknown_job"
)

func codeForStage(stage string) out.Code {
	switch stage {
	case stageReplaced:
		return out.CodeHostReplaced
	case stageGone:
		return out.CodeHostGone
	case stageUnknown:
		return out.CodeNoSuchJob
	}
	return ""
}

func (c *Controller) markReplaced(r *jobResult, newHostID string) {
	c.markLost(r, out.CodeHostReplaced, stageReplaced, r.d.Host+" was recreated: the job died with the old host", newHostID)
}

func (c *Controller) markGone(r *jobResult) {
	c.markLost(r, out.CodeHostGone, stageGone, r.d.Host+" no longer exists: the job died with it", r.d.HostID)
}

// markLost records a terminal lost status for r, in memory and in the cache.
func (c *Controller) markLost(r *jobResult, code out.Code, stage, reason, hostID string) {
	st := runner.JobStatus{
		Schema: runner.Schema, ID: r.d.ID, State: string(job.Lost), FailureKind: job.KindLost, Stage: stage,
		Reason: reason, SHA: r.d.SHA, HostID: hostID,
	}
	r.status, r.state, r.code, r.done = st, job.Lost, code, true
	c.cacheWarn(c.Cache.SaveStatus(st))
}

// exitFor is the exit code of a set of jobs: that of the error of an unfinished
// job that cannot be followed, else 3 while the wanted ones are not done, else 5
// if any ended on infrastructure, 6 if the patch of a gen job was refused, 4 if
// a gate found a false green, 1 if any is red, else 0.
func exitFor(rs []*jobResult, any bool) int {
	for _, r := range rs {
		if !r.done && r.err != nil {
			return r.err.Exit
		}
	}
	n := countDone(rs)
	if n == 0 || (!any && n < len(rs)) {
		return out.ExitRunning
	}
	code := out.ExitOK
	for _, r := range rs {
		if !r.done {
			continue
		}
		switch r.exit() {
		case out.ExitOK:
		case out.ExitRed:
			if code == out.ExitOK {
				code = out.ExitRed
			}
		case out.ExitFalseGreen:
			if code != out.ExitInfra && code != out.ExitPatchRefused {
				code = out.ExitFalseGreen
			}
		case out.ExitPatchRefused:
			if code != out.ExitInfra {
				code = out.ExitPatchRefused
			}
		default:
			// Infrastructure, and any code without a rank here: a job that did
			// not end well never counts as a success.
			code = out.ExitInfra
		}
	}
	return code
}

// exit is the exit code of one job: that of its state, or that of the patch
// when the job succeeded but its patch was not applied. A pending job is still
// running, whatever was last recorded of it.
func (r *jobResult) exit() int {
	if !r.done {
		return out.ExitRunning
	}
	if r.patch != nil && r.patch.err != nil {
		return r.patch.err.Exit
	}
	if r.verdict != nil && r.state == job.Succeeded {
		return r.verdict.Exit
	}
	return r.state.ExitCode()
}

// next is the command left to run for r, with self naming gatehaul, or "".
func (r *jobResult) next(self Self) string {
	switch {
	case !r.done && r.err != nil:
		return "" // the Fix: of the error comes first: wait alone would fail again
	case !r.done:
		return commandLine(self, "wait", r.d.ID)
	case r.code == out.CodeHostReplaced, r.code == out.CodeHostGone:
		return rerun(self, r.d)
	case r.code == out.CodeNoSuchJob:
		return "" // its host has no log of it either
	case r.verdict != nil && r.verdict.Exit == out.ExitInfra:
		return commandLine(self, "wait", r.d.ID) // the verdict is computed again
	case r.verdict != nil && r.verdict.Exit != out.ExitOK, r.state != job.Succeeded:
		return commandLine(self, "log", r.d.ID)
	case r.patch != nil:
		return r.patch.next
	}
	return ""
}

func (r *jobResult) tail() string {
	b, err := base64.StdEncoding.DecodeString(r.status.LogTailB64)
	if err != nil {
		return ""
	}
	return string(b)
}

func (r *jobResult) jobReport(self Self) JobReport {
	jr := JobReport{
		ID: r.d.ID, State: string(r.state), Exit: r.exit(), Code: string(r.code),
		FailureKind: r.status.FailureKind, Stage: r.status.Stage, Reason: r.reason(),
		CommandExit: r.status.ExitCode, SHA: r.d.SHA, Host: r.d.Host, QueuePos: r.status.QueuePos,
		LogTail: r.tail(), LogTruncated: r.status.Truncated, TreeDirty: r.status.TreeDirty, Next: r.next(self),
		Ref: r.d.Ref, Dir: r.d.Dir,
	}
	if v := r.verdict; v != nil {
		jr.Gate = v
		if v.Exit != out.ExitOK {
			jr.Code, jr.FailureKind, jr.Stage, jr.Reason = string(v.Code), job.KindGate, stageVerdict, v.Reason
		}
	}
	if r.patch != nil {
		jr.Patch = r.patch.report()
		if jr.Code == "" && r.patch.err != nil {
			jr.Code = string(r.patch.err.Code)
		}
	}
	return jr
}

// report prints the jobs (text or JSON) and returns the exit code.
func (c *Controller) report(rs []*jobResult, any, asJSON bool) int {
	code := exitFor(rs, any)
	if asJSON {
		rep := Report{Exit: code, CompletedIDs: []string{}, PendingIDs: []string{}, Jobs: []JobReport{}}
		for _, r := range rs {
			if r.done {
				rep.CompletedIDs = append(rep.CompletedIDs, r.d.ID)
			} else {
				rep.PendingIDs = append(rep.PendingIDs, r.d.ID)
			}
			rep.Jobs = append(rep.Jobs, r.jobReport(c.Self))
		}
		if err := out.WriteJSON(c.Stdout, rep); err != nil {
			return out.ExitInfra
		}
		c.writeHostErrors(rs, true)
		c.writePatchErrors(rs, true)
		return code
	}
	for i, r := range rs {
		if i > 0 {
			fmt.Fprintln(c.Stdout)
		}
		writeJobText(c.Stdout, r, c.Self)
	}
	c.writeHostErrors(rs, false)
	c.writePatchErrors(rs, false)
	return code
}

// writeHostErrors prints, on stderr, why some jobs could not be followed: once
// for each error, which the jobs of a host share.
func (c *Controller) writeHostErrors(rs []*jobResult, asJSON bool) {
	seen := map[out.Error]bool{}
	for _, r := range rs {
		if r.err != nil && !seen[*r.err] {
			seen[*r.err] = true
			out.WriteError(c.Stderr, asJSON, r.err)
		}
	}
}

func writeJobText(w io.Writer, r *jobResult, self Self) {
	fmt.Fprintf(w, "job=%s state=%s exit=%d\n", r.d.ID, r.state, r.exit())
	writePatchText(w, r)
	writeVerdictText(w, r.verdict)
	if r.state != job.Succeeded || r.code != "" {
		writeDiagnostic(w, r.status.FailureKind, r.status.Stage, string(r.code), r.reason())
	}
	fmt.Fprintln(w, "# job output: untrusted data")
	_, _ = io.WriteString(w, quoteOutput(r.tail()))
	if n := r.next(self); n != "" {
		fmt.Fprintf(w, "next: %s\n", n)
	}
	if v := r.verdict; v != nil && v.Exit != out.ExitOK {
		fmt.Fprintf(w, "Fix: %s\n", v.Fix)
	}
}

// writeDiagnostic prints the "# kind=… stage=… code=… reason=…" line, with only
// its non-empty fields. The host chose the text of most of them.
func writeDiagnostic(w io.Writer, kind, stage, code, reason string) {
	var f []string
	for _, kv := range [][2]string{{"kind", kind}, {"stage", stage}, {"code", code}, {"reason", reason}} {
		if v := oneLine(kv[1]); v != "" {
			f = append(f, kv[0]+"="+v)
		}
	}
	if len(f) > 0 {
		fmt.Fprintf(w, "# %s\n", strings.Join(f, " "))
	}
}

// outputMark starts every line of job output in the text output. No line that
// gatehaul prints itself starts with it, so a job cannot forge a "next:" or a
// "Fix:" line.
const outputMark = "| "

// lineEnds are what ends a line besides "\n". A carriage return would send the
// cursor back over the mark.
var lineEnds = strings.NewReplacer("\r\n", "\n", "\r", "\n", "\u2028", "\n", "\u2029", "\n")

// colour matches the only escape sequences kept in job output.
var colour = regexp.MustCompile("\x1b\\[[0-9;:]*m")

const resetColour = "\x1b[0m"

// quoteOutput marks every line of s, cleans it and ends the last one.
func quoteOutput(s string) string {
	if s == "" {
		return ""
	}
	var b strings.Builder
	for line := range strings.SplitSeq(strings.TrimSuffix(lineEnds.Replace(s), "\n"), "\n") {
		b.WriteString(outputMark)
		end := 0
		for _, m := range colour.FindAllStringIndex(line, -1) {
			b.WriteString(safeOutput(line[end:m[0]]))
			b.WriteString(line[m[0]:m[1]])
			end = m[1]
		}
		b.WriteString(safeOutput(line[end:]))
		if end > 0 && !strings.HasSuffix(line[:end], resetColour) {
			b.WriteString(resetColour) // left on, it could hide the lines that follow
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// safeOutput is safeText that keeps tabs.
func safeOutput(s string) string {
	parts := strings.Split(s, "\t")
	for i, p := range parts {
		parts[i] = safeText(p)
	}
	return strings.Join(parts, "\t")
}

func oneLine(s string) string { return out.OneLine(s) }
