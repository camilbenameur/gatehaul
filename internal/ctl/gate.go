package ctl

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/camilbenameur/gatehaul/internal/detect"
	"github.com/camilbenameur/gatehaul/internal/gate"
	"github.com/camilbenameur/gatehaul/internal/job"
	"github.com/camilbenameur/gatehaul/internal/lock"
	"github.com/camilbenameur/gatehaul/internal/out"
	"github.com/camilbenameur/gatehaul/internal/runner"
)

// stageVerdict is the stage of a gate that found a false green.
const stageVerdict = "verdict"

// maxGateLogCalls bounds the log chunks read for one verdict: the log of a job
// holds at most runner.MaxLogFile bytes, in chunks of runner.MaxLogChunk. A
// chunk of a filtered log ends before a line that does not fit, so a chunk can
// be short: three in a row hold more than one full chunk.
const maxGateLogCalls = 3*runner.MaxLogFile/runner.MaxLogChunk + 8

// GateOptions configures Gate. Cmd may be empty: the gate is then the one
// detected from the project files (Go, or pytest). Parser is only for an
// explicit command, and defaults to gate.ParserAuto.
type GateOptions struct {
	RunOptions
	Parser     string
	AcceptDrop bool
}

// GateReport is the verdict, in the JSON output and in verdict.json. Exit is 0
// for a green gate, 4 for a false green and 5 when the verdict could not be
// computed (the job's log or the ratchet could not be read): that one is not
// stored, so that wait computes it again.
type GateReport struct {
	Verdict      string      `json:"verdict"` // green, false_green or unverified
	Exit         int         `json:"exit"`
	Code         out.Code    `json:"code,omitempty"`
	Reason       string      `json:"reason,omitempty"`
	Fix          string      `json:"fix,omitempty"`
	Parser       string      `json:"parser,omitempty"`
	Counts       gate.Counts `json:"counts"`
	Executed     int         `json:"executed"`
	Ratchet      int         `json:"ratchet"`       // the count required before this run
	RatchetAfter int         `json:"ratchet_after"` // the count required from now on
	AcceptedDrop bool        `json:"accepted_drop,omitempty"`
	TreeDirty    bool        `json:"tree_dirty_after,omitempty"`
}

// Gate runs a test command on a host like run, then decides on the laptop,
// from the log it fetches and what the job recorded, whether the tests really
// ran (docs/SPEC.md §3): zero tests executed, fewer than the ratchet, a failed
// test in a report of a command that exited 0, or a tree left dirty exit 4.
// A failing command keeps its own exit code, and a green gate raises the
// ratchet.
func (c *Controller) Gate(ctx context.Context, o GateOptions) int {
	spec, cmd, e := c.gateSpec(ctx, o)
	if e != nil {
		return c.fail(o.JSON, e)
	}
	ro := o.RunOptions
	ro.Cmd = []string{cmd}
	ro.Gate = spec
	rs, code := c.dispatch(ctx, ro, runner.KindRun, false)
	if rs == nil {
		c.forgetUnsent(ctx, o.Dir, spec)
		return code
	}
	c.judgeFinished(ctx, rs)
	return c.report(rs, false, o.JSON)
}

// gateSpec resolves what the gate runs and how it is counted, checks it
// against the policy approved on first use, and draws the job's nonce.
func (c *Controller) gateSpec(ctx context.Context, o GateOptions) (*job.GateSpec, string, *out.Error) {
	const synopsis = "gatehaul gate [<ref>] [--cd DIR] [--parser P] [--accept-drop] [-- <cmd>]"
	if o.Parser != "" && !gate.ValidParser(o.Parser) {
		return nil, "", usageError(fmt.Sprintf("--parser %q is not a parser that can count tests", o.Parser),
			"use --parser go-test-json, junit or auto; the other kinds of report are planned")
	}
	if o.Parser != "" && len(o.Cmd) == 0 {
		return nil, "", usageError("--parser needs a command after --", synopsis)
	}
	subdir, e := cleanSubdir(o.Dir, "gatehaul gate")
	if e != nil {
		return nil, "", e
	}
	parser, cmd := o.Parser, CommandString(o.Cmd)
	if len(o.Cmd) == 0 {
		var e *out.Error
		if parser, cmd, e = c.detectGate(ctx, subdir); e != nil {
			return nil, "", e
		}
	} else if parser == "" {
		parser = gate.ParserAuto
	}

	parser = gate.ParserOf(parser, cmd)

	b := make([]byte, 8)
	if _, err := io.ReadFull(c.Entropy, b); err != nil {
		return nil, "", asError(err, out.CodeCacheError, "retry; if it persists, check that the system can provide random numbers")
	}
	nonce := hex.EncodeToString(b)
	pol := gate.Policy{Parser: parser, Command: cmd, Dir: subdir}
	if e := c.checkPolicy(ctx, pol, o.AcceptDrop, nonce); e != nil {
		return nil, "", e
	}
	return &job.GateSpec{Parser: parser, Nonce: nonce, Policy: pol.Fingerprint(), AcceptDrop: o.AcceptDrop}, cmd, nil
}

// detectGate is the gate of the project files in subdir (docs/SPEC.md §2). The
// kinds of report that gatehaul cannot count yet are refused with a way out,
// never run with a verdict that would be a guess.
func (c *Controller) detectGate(ctx context.Context, subdir string) (parser, cmd string, e *out.Error) {
	top, err := (detect.Git{Runner: c.Runner, Dir: c.Dir}).TopLevel(ctx)
	if err != nil {
		return "", "", asError(err, out.CodeNotGitRepo, "run gatehaul from inside the repository, or pass -C <dir>")
	}
	g, ok := detect.DetectGate(detect.DirFS(filepath.Join(top, filepath.FromSlash(subdir))))
	switch {
	case !ok:
		return "", "", &out.Error{Code: out.CodeNoGate, Message: "no gate was recognised in " + dirName(subdir),
			Fix: "name the command: gatehaul gate -- <cmd> (gatehaul doctor looks for a gate in the subdirectories)", Exit: out.ExitUsage}
	case g.Source == "gatehaul.toml":
		return "", "", &out.Error{Code: out.CodeGateTomlPlanned, Message: "gatehaul.toml is not read yet, so the gate it describes cannot run",
			Fix: "name the command: gatehaul gate -- <cmd>", Exit: out.ExitUsage}
	}
	cmd = gate.DefaultCommand(g.Parser)
	if cmd == "" {
		return "", "", &out.Error{Code: out.CodeNoGateParser,
			Message: fmt.Sprintf("%s was detected (%s), but gatehaul cannot count the tests of its reports yet, so it could not prove they ran", g.Command, g.Source),
			Fix:     "run a command that writes go test -json or a JUnit report: gatehaul gate -- <cmd>", Exit: out.ExitUsage}
	}
	return g.Parser, cmd, nil
}

func dirName(subdir string) string {
	if subdir == "" {
		return "the repository root"
	}
	return subdir
}

// checkPolicy approves the gate on first use. A gate that differs from the
// approved one is refused (exit 4) unless the person who runs it passes
// --accept-drop, which approves the new one: an agent that edits a command to
// make it weaker must not be able to approve its own change. nonce is that of
// the job about to be sent.
func (c *Controller) checkPolicy(ctx context.Context, p gate.Policy, accept bool, nonce string) *out.Error {
	release, err := c.lockPolicies(ctx)
	if err != nil {
		if errors.Is(err, context.DeadlineExceeded) {
			return &out.Error{Code: out.CodeLockBusy, Message: "another gatehaul is reading or writing the approved gates: " + err.Error(),
				Fix: "wait for it to finish, then run the gate again", Exit: out.ExitInfra}
		}
		return asError(err, out.CodeCacheError, "check the permissions of "+c.Cache.Dir()+" (set GATEHAUL_CACHE_DIR to move it)")
	}
	defer func() { _ = release() }()

	store := gate.Policies{Dir: c.Cache.Dir()}
	st, old, err := store.Check(c.Repo, p)
	if err != nil {
		return &out.Error{Code: out.CodeCacheError, Message: err.Error(),
			Fix: "remove the damaged file, or check the permissions of " + c.Cache.Dir() + " (set GATEHAUL_CACHE_DIR to move it)", Exit: out.ExitInfra}
	}
	if st == gate.PolicySame {
		if accept {
			c.cacheWarn(store.Confirm(c.Repo, p.Dir, p.Fingerprint()))
		} else if err := store.Join(c.Repo, p.Dir, p.Fingerprint(), nonce); err != nil {
			return c.approvalError(err)
		}
		return nil
	}
	if st == gate.PolicyChanged && !accept {
		return &out.Error{Code: out.CodePolicyChanged, Exit: out.ExitFalseGreen,
			Message: fmt.Sprintf("this gate is not the one approved on %s: it ran %q (%s) in %s, and now it would run %q (%s)",
				old.ApprovedAt, old.Command, old.Parser, dirName(old.Dir), p.Command, p.Parser),
			Fix: "if the change is intended, a person approves it by running the gate again with --accept-drop; otherwise restore the approved command"}
	}
	firstUse := ""
	if !accept {
		firstUse = nonce
	}
	if err := store.Approve(c.Repo, p, c.Clock.Now(), firstUse); err != nil {
		return c.approvalError(err)
	}
	if st == gate.PolicyNew {
		fmt.Fprintf(c.Stderr, "gate approved on first use: %s (%s, in %s)\n", p.Command, p.Parser, dirName(p.Dir))
	} else {
		fmt.Fprintf(c.Stderr, "gate change approved (--accept-drop): %s (%s, in %s)\n", p.Command, p.Parser, dirName(p.Dir))
	}
	return nil
}

func (c *Controller) approvalError(err error) *out.Error {
	return &out.Error{Code: out.CodeCacheError, Message: "cannot record the approval of the gate: " + err.Error(),
		Fix: "check the permissions of " + c.Cache.Dir() + " (set GATEHAUL_CACHE_DIR to move it)", Exit: out.ExitInfra}
}

// policyLockWait bounds the wait for the lock of the approved gates, which is
// held for the time of a few small reads and writes.
const policyLockWait = 10 * time.Second

func (c *Controller) lockPolicies(ctx context.Context) (release func() error, err error) {
	lctx, cancel := context.WithTimeout(ctx, policyLockWait)
	defer cancel()
	return lock.Acquire(lctx, filepath.Join(c.Cache.Dir(), "gates.lock"))
}

// settlePolicy records in the approval of the gate what job d showed. After a
// green gate it stands for good. A job whose tests could not be counted proved
// nothing: when no other job holds the first approval, it is withdrawn, or the
// corrected command would be refused as a change.
func (c *Controller) settlePolicy(ctx context.Context, d job.Dispatch, v *GateReport) {
	if v.Exit != out.ExitOK && v.Code != out.CodeUnverifiable {
		return
	}
	release, err := c.lockPolicies(ctx)
	if err != nil {
		c.cacheWarn(err)
		return
	}
	defer func() { _ = release() }()
	store := gate.Policies{Dir: c.Cache.Dir()}
	if v.Exit == out.ExitOK {
		c.cacheWarn(store.Confirm(d.Repo, d.Dir, d.Gate.Policy))
		return
	}
	withdrawn, err := store.Withdraw(d.Repo, d.Dir, d.Gate.Nonce)
	c.cacheWarn(err)
	if withdrawn {
		fmt.Fprintln(c.Stderr, "gate approval withdrawn: no gate sent under this first approval could be counted, so the corrected command will be approved on first use")
	}
}

// forgetUnsent takes the job of spec, the gate of the directory dir, out of the
// approval when no host can have received it: dispatch keeps the record of
// every job that may exist. A first gate that was never sent approved nothing.
func (c *Controller) forgetUnsent(ctx context.Context, dir string, spec *job.GateSpec) {
	jobs, err := c.Cache.List()
	if err != nil {
		c.cacheWarn(err) // the job may exist: the approval stands
		return
	}
	if slices.ContainsFunc(jobs, func(d job.Dispatch) bool { return d.Gate != nil && d.Gate.Nonce == spec.Nonce }) {
		return
	}
	subdir, e := cleanSubdir(dir, "gatehaul gate")
	if e != nil {
		return // gateSpec refuses it before anything is approved
	}
	// Also after an interrupt, which is one way not to send a job.
	release, err := c.lockPolicies(context.WithoutCancel(ctx))
	if err != nil {
		c.cacheWarn(err)
		return
	}
	defer func() { _ = release() }()
	// Nothing is printed: the error of the send is already out, and it must
	// stay the last thing on stderr.
	_, err = gate.Policies{Dir: c.Cache.Dir()}.Withdraw(c.Repo, subdir, spec.Nonce)
	c.cacheWarn(err)
}

// judgeFinished computes the verdict of every gate job in rs whose command
// succeeded. A job whose command failed, timed out or was cancelled has no
// verdict: its own exit code stands.
func (c *Controller) judgeFinished(ctx context.Context, rs []*jobResult) {
	for _, r := range rs {
		if r.d.Gate != nil && r.done && r.state == job.Succeeded {
			c.judge(ctx, r)
		}
	}
}

// judge sets r.verdict: the stored one, or a new one, computed from the job's
// log. A verdict is stored once it is decided, so that the ratchet moves once;
// one that could not be computed (exit 5) is not.
func (c *Controller) judge(ctx context.Context, r *jobResult) {
	var saved GateReport
	if ok, err := c.Cache.LoadVerdict(r.d.ID, &saved); err == nil && ok {
		r.verdict = &saved
		return
	}
	v := c.verdict(ctx, r)
	r.verdict = v
	if v.Exit != out.ExitInfra {
		c.settlePolicy(ctx, r.d, v) // before the verdict is stored: a crash in between repeats it
		c.cacheWarn(c.Cache.SaveVerdict(r.d.ID, v))
	}
}

func (c *Controller) verdict(ctx context.Context, r *jobResult) *GateReport {
	spec := r.d.Gate
	ratchets := gate.Ratchets{Runner: c.Runner, Dir: c.Dir}
	key := gate.Key(r.d.Key, r.d.Dir)
	floor, err := ratchets.Floor(ctx, key, c.baseKeys(ctx, r.d.Dir)...)
	if err != nil {
		return unverified(out.CodeRatchetError, "cannot read the ratchet: "+err.Error(),
			"git for-each-ref refs/gatehaul/ratchet/ shows the ratchets; fix or delete the damaged one, then: "+c.command("wait", r.d.ID))
	}
	data, e := c.gateLog(ctx, r.d)
	if e != nil {
		return unverified(e.Code, e.Message, e.Fix)
	}
	parser, counts, cerr := gate.Count(spec.Parser, data, spec.Nonce)
	in := gate.Input{Counts: counts, TreeDirty: r.status.TreeDirty, Ratchet: floor, AcceptDrop: spec.AcceptDrop}
	if cerr != nil {
		in.CountErr = cerr.Error()
	}
	v := gate.Evaluate(in)
	rep := &GateReport{
		Verdict: "false_green", Exit: v.Exit, Code: v.Code, Reason: v.Reason, Fix: v.Fix, Parser: parser,
		Counts: counts, Executed: counts.Executed(), Ratchet: floor, RatchetAfter: floor, TreeDirty: r.status.TreeDirty,
	}
	if !v.Green {
		return rep
	}
	rep.Verdict, rep.RatchetAfter = "green", v.Ratchet
	rep.AcceptedDrop = spec.AcceptDrop && v.Ratchet < floor
	if err := ratchets.Set(ctx, key, gate.Mark{Tests: v.Ratchet, SHA: r.d.SHA}, spec.AcceptDrop); err != nil {
		return unverified(out.CodeRatchetError, "the gate is green but the ratchet could not be stored: "+err.Error(),
			"check that the repository is writable, then: "+c.command("wait", r.d.ID))
	}
	return rep
}

func unverified(code out.Code, reason, fix string) *GateReport {
	return &GateReport{Verdict: "unverified", Exit: out.ExitInfra, Code: code, Reason: reason, Fix: fix}
}

// baseKeys are the ratchet keys of the branches this one may have grown from:
// the default branch of origin, then main and master.
func (c *Controller) baseKeys(ctx context.Context, dir string) []string {
	refs := []string{"refs/heads/main", "refs/heads/master"}
	if res, err := c.git(ctx, "symbolic-ref", "-q", "refs/remotes/origin/HEAD"); err == nil && res.OK() {
		if b, ok := strings.CutPrefix(strings.TrimSpace(string(res.Stdout)), "refs/remotes/origin/"); ok && b != "" {
			refs = append([]string{"refs/heads/" + b}, refs...)
		}
	}
	keys := make([]string, 0, len(refs))
	seen := map[string]bool{}
	for _, ref := range refs {
		if k := gate.Key(job.BranchKey(ref), dir); !seen[k] {
			seen[k] = true
			keys = append(keys, k)
		}
	}
	return keys
}

// gateLog reads from the host the lines of the job's log that the count needs
// (the host filters them with gate.Pattern, in one call unless they are longer
// than a chunk). The log is data
// from the host, which is why the count is made here and not there.
func (c *Controller) gateLog(ctx context.Context, d job.Dispatch) ([]byte, *out.Error) {
	hosts, e := c.discover(ctx)
	if e != nil {
		return nil, e
	}
	h, found := hostFor(hosts, d)
	switch found {
	case hostGone:
		return nil, &out.Error{Code: out.CodeHostGone, Message: d.Host + " no longer exists, so the log of " + d.ID + " is gone and the gate cannot be verified",
			Fix: "gatehaul up, then run the gate again: " + rerun(c.Self, d), Exit: out.ExitInfra}
	case hostRecreated:
		return nil, &out.Error{Code: out.CodeHostReplaced, Message: d.Host + " was recreated, so the log of " + d.ID + " is gone and the gate cannot be verified",
			Fix: rerun(c.Self, d), Exit: out.ExitInfra}
	}
	if e := unusable(h); e != nil {
		return nil, e
	}
	api := c.API(h)
	pattern := gate.Pattern(d.Gate.Nonce)
	var buf bytes.Buffer
	var since int64
	for range maxGateLogCalls {
		chunk, err := api.Log(ctx, runner.LogRequest{ID: d.ID, Since: since, MaxBytes: runner.MaxLogChunk, Grep: pattern})
		if err != nil {
			if remoteCode(err) == runner.ErrCodeUnknownJob {
				return nil, c.unknownLog(ctx, h, d)
			}
			if ctx.Err() != nil {
				return nil, interrupted()
			}
			return nil, runnerError(err, h)
		}
		data, derr := base64.StdEncoding.DecodeString(chunk.DataB64)
		if derr != nil {
			return nil, &out.Error{Code: out.CodeRunnerError, Message: "the log of " + d.ID + " is not valid base64: " + derr.Error(),
				Fix: "update gatehaul, then: " + c.command("wait", d.ID), Exit: out.ExitInfra}
		}
		buf.Write(data)
		if !chunk.Truncated {
			return buf.Bytes(), nil
		}
		if chunk.Cursor <= since {
			break // a chunk that does not advance would loop forever
		}
		since = chunk.Cursor
	}
	return nil, &out.Error{Code: out.CodeRunnerError, Message: "the log of " + d.ID + " could not be read to its end",
		Fix: c.command("log", d.ID, "--tail", "100") + ", then run the gate again: " + rerun(c.Self, d), Exit: out.ExitInfra}
}

// writeVerdictText prints the gate's line under the first line of a job.
func writeVerdictText(w io.Writer, r *jobResult) {
	v := r.verdict
	if v == nil {
		return
	}
	switch v.Exit {
	case out.ExitOK:
		fmt.Fprintf(w, "gate: green, %d tests executed (%d passed, %d skipped) by %s; ratchet %d -> %d\n",
			v.Executed, v.Counts.Passed, v.Counts.Skipped, v.Parser, v.Ratchet, v.RatchetAfter)
		if v.AcceptedDrop {
			fmt.Fprintln(w, "# the ratchet was lowered: the drop was accepted with --accept-drop")
		}
	default:
		fmt.Fprintf(w, "# kind=%s stage=%s code=%s reason=%s\n", job.KindGate, stageVerdict, v.Code, oneLine(v.Reason))
		if v.Parser != "" {
			fmt.Fprintf(w, "gate: %s: %d executed (%d passed, %d failed, %d skipped) by %s; ratchet %d\n",
				v.Verdict, v.Executed, v.Counts.Passed, v.Counts.Failed, v.Counts.Skipped, v.Parser, v.Ratchet)
		}
	}
}
