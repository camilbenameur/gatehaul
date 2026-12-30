package ctl

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/camilbenameur/gatehaul/internal/job"
	"github.com/camilbenameur/gatehaul/internal/out"
)

// Gate tests run the real runner on the fake backend, in a real repository:
// the command is `cat results.txt`, so the "test output" is whatever the
// commit holds, and the verdict is computed from the log the host serves.

const (
	goPass3 = `{"Action":"pass","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p","Test":"TestB"}
{"Action":"pass","Package":"p","Test":"TestC"}
{"Action":"pass","Package":"p"}
`
	goPass2 = `{"Action":"pass","Package":"p","Test":"TestA"}
{"Action":"pass","Package":"p","Test":"TestB"}
{"Action":"pass","Package":"p"}
`
	// A package without tests: go test -json reports it as skipped.
	goNoTests = `{"Action":"output","Package":"p","Output":"?   \tp\t[no test files]\n"}
{"Action":"skip","Package":"p"}
`
)

func (e *e2eEnv) commit(files map[string]string) {
	e.t.Helper()
	for name, content := range files {
		path := filepath.Join(e.repo, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
			e.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			e.t.Fatal(err)
		}
	}
	e.git("add", "-A")
	e.git("commit", "-q", "-m", "update")
}

func (e *e2eEnv) git(args ...string) string {
	e.t.Helper()
	cmd := exec.Command("git", append([]string{"-C", e.repo, "-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false"}, args...)...)
	b, err := cmd.CombinedOutput()
	if err != nil {
		e.t.Fatalf("git %v: %v\n%s", args, err, b)
	}
	return strings.TrimSpace(string(b))
}

// ratchet is the count stored for the current branch, or -1 when none.
func (e *e2eEnv) ratchet() int {
	e.t.Helper()
	refs := e.git("for-each-ref", "--format=%(refname)", "refs/gatehaul/ratchet/")
	if refs == "" {
		return -1
	}
	if strings.Contains(refs, "\n") {
		e.t.Fatalf("several ratchets: %s", refs)
	}
	var mark struct {
		Tests int `json:"tests"`
	}
	blob := e.git("cat-file", "blob", refs)
	if err := json.Unmarshal([]byte(blob), &mark); err != nil {
		e.t.Fatalf("ratchet blob %q: %v", blob, err)
	}
	return mark.Tests
}

func (e *e2eEnv) gate(o GateOptions) (code int, stdout, stderr string) {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	c, so, se := e.controller()
	if o.Prio == 0 {
		o.Prio = DefaultPrio
	}
	if o.Timeout == 0 {
		o.Timeout = time.Minute
	}
	if o.Block == 0 {
		o.Block = time.Minute
	}
	code = c.Gate(ctx, o)
	return code, so.String(), se.String()
}

func gateCmd(cmd string) GateOptions {
	return GateOptions{RunOptions: RunOptions{Cmd: []string{cmd}}}
}

func TestGateGreenRaisesTheRatchet(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": goPass3})

	code, stdout, stderr := e.gate(gateCmd("cat results.txt"))
	if code != out.ExitOK {
		t.Fatalf("gate: exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	if !strings.Contains(stdout, "state=succeeded exit=0") || !strings.Contains(stdout, "gate: green, 3 tests executed (3 passed, 0 skipped) by go-test-json; ratchet 0 -> 3") {
		t.Fatalf("stdout %q", stdout)
	}
	if strings.Contains(stdout, "next:") || strings.Contains(stdout, "Fix:") {
		t.Fatalf("a green gate has nothing left to do: %q", stdout)
	}
	if !strings.Contains(stderr, "gate approved on first use: cat results.txt") {
		t.Fatalf("stderr %q", stderr)
	}
	if got := e.ratchet(); got != 3 {
		t.Fatalf("ratchet = %d, want 3", got)
	}

	// A second green run with more tests moves it up; with the same, not.
	e.commit(map[string]string{"results.txt": goPass3 + `{"Action":"pass","Package":"p","Test":"TestD"}` + "\n"})
	if code, stdout, _ := e.gate(gateCmd("cat results.txt")); code != out.ExitOK || !strings.Contains(stdout, "ratchet 3 -> 4") {
		t.Fatalf("exit %d, stdout %s", code, stdout)
	}
	if got := e.ratchet(); got != 4 {
		t.Fatalf("ratchet = %d, want 4", got)
	}
}

func TestGateZeroTestsIsAFalseGreen(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": goNoTests})

	code, stdout, stderr := e.gate(gateCmd("cat results.txt"))
	if code != out.ExitFalseGreen {
		t.Fatalf("exit %d, want 4\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	for _, want := range []string{"state=succeeded exit=4", "code=zero_tests", "kind=gate stage=verdict", "next: gatehaul log ", "Fix: "} {
		if !strings.Contains(stdout, want) {
			t.Errorf("stdout lacks %q:\n%s", want, stdout)
		}
	}
	if got := e.ratchet(); got != -1 {
		t.Fatalf("a false green stored a ratchet: %d", got)
	}
}

func TestGateOutputThatCannotBeCountedIsAFalseGreen(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": "ok  \tp\t0.012s\n"})
	code, stdout, _ := e.gate(gateCmd("cat results.txt"))
	if code != out.ExitFalseGreen || !strings.Contains(stdout, "code=unverifiable") {
		t.Fatalf("exit %d, stdout %s", code, stdout)
	}
}

func TestGateDropBelowTheRatchetNeedsAccepting(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": goPass3})
	if code, stdout, stderr := e.gate(gateCmd("cat results.txt")); code != out.ExitOK {
		t.Fatalf("first gate: exit %d\n%s\n%s", code, stdout, stderr)
	}

	// A test disappears from the suite.
	e.commit(map[string]string{"results.txt": goPass2})
	code, stdout, _ := e.gate(gateCmd("cat results.txt"))
	if code != out.ExitFalseGreen || !strings.Contains(stdout, "code=below_ratchet") || !strings.Contains(stdout, "2 tests executed, fewer than the ratchet of 3") {
		t.Fatalf("exit %d, stdout %s", code, stdout)
	}
	if got := e.ratchet(); got != 3 {
		t.Fatalf("ratchet = %d after the refused drop, want 3", got)
	}

	// A person accepts the drop: green, and the ratchet follows it down.
	o := gateCmd("cat results.txt")
	o.AcceptDrop = true
	code, stdout, stderr := e.gate(o)
	if code != out.ExitOK || !strings.Contains(stdout, "ratchet 3 -> 2") || !strings.Contains(stdout, "lowered") {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	if got := e.ratchet(); got != 2 {
		t.Fatalf("ratchet = %d, want 2", got)
	}

	// And it stays accepted: the next plain run is green at 2.
	if code, stdout, _ := e.gate(gateCmd("cat results.txt")); code != out.ExitOK {
		t.Fatalf("exit %d, stdout %s", code, stdout)
	}
}

func TestGateDirtyTreeAfterTheRunIsAFalseGreen(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": goPass3})
	code, stdout, _ := e.gate(gateCmd("cat results.txt; echo changed >> f.txt"))
	if code != out.ExitFalseGreen || !strings.Contains(stdout, "code=tree_dirty_after") {
		t.Fatalf("exit %d, stdout %s", code, stdout)
	}
	if got := e.ratchet(); got != -1 {
		t.Fatalf("ratchet = %d, want none", got)
	}
}

func TestGateFailingCommandKeepsItsOwnExitCode(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": goPass3})
	code, stdout, _ := e.gate(gateCmd("cat results.txt; exit 1"))
	if code != out.ExitRed || !strings.Contains(stdout, "state=failed exit=1") || strings.Contains(stdout, "gate:") {
		t.Fatalf("exit %d, stdout %s", code, stdout)
	}
	if got := e.ratchet(); got != -1 {
		t.Fatalf("a failed gate stored a ratchet: %d", got)
	}
}

func TestGateFailedTestsInAReportOfACommandThatExitedZero(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": goPass2 + `{"Action":"fail","Package":"p","Test":"TestBad"}` + "\n"})
	code, stdout, _ := e.gate(gateCmd("cat results.txt"))
	if code != out.ExitFalseGreen || !strings.Contains(stdout, "code=failed_tests_reported") {
		t.Fatalf("exit %d, stdout %s", code, stdout)
	}
}

func TestGateJUnitReportIsCountedFromTheFileTheCommandWrites(t *testing.T) {
	e := newE2E(t)
	const report = `<?xml version="1.0" encoding="utf-8"?><testsuites><testsuite name="pytest"><testcase name="a"/><testcase name="b"/><testcase name="c"><skipped/></testcase></testsuite></testsuites>`
	e.commit(map[string]string{"report.xml": report})
	o := gateCmd(`cp report.xml "$GATEHAUL_JUNIT"`)
	o.Parser = "junit"
	code, stdout, stderr := e.gate(o)
	if code != out.ExitOK || !strings.Contains(stdout, "gate: green, 2 tests executed (2 passed, 1 skipped) by junit") {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	if got := e.ratchet(); got != 2 {
		t.Fatalf("ratchet = %d, want 2", got)
	}
}

func TestGateChangedCommandNeedsApprovalBeforeAnythingRuns(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": goPass3})
	if code, _, _ := e.gate(gateCmd("cat results.txt")); code != out.ExitOK {
		t.Fatal("first gate is not green")
	}
	jobs := func() int {
		m, _ := filepath.Glob(filepath.Join(e.cache, "jobs", "*"))
		return len(m)
	}
	before := jobs()

	// An agent weakens the gate: a command that prints fewer events.
	code, _, stderr := e.gate(gateCmd("head -n 1 results.txt"))
	if code != out.ExitFalseGreen || !strings.Contains(stderr, "not the one approved") {
		t.Fatalf("exit %d, stderr %s", code, stderr)
	}
	if !strings.Contains(stderr, "Fix: ") || !strings.Contains(stderr, "--accept-drop") {
		t.Fatalf("the refusal must say how a person approves it: %s", stderr)
	}
	if jobs() != before {
		t.Fatal("a refused gate must not send a job")
	}

	// The person approves the new gate.
	o := gateCmd("head -n 1 results.txt")
	o.AcceptDrop = true
	if code, stdout, stderr := e.gate(o); code != out.ExitFalseGreen && code != out.ExitOK {
		t.Fatalf("exit %d\n%s\n%s", code, stdout, stderr)
	} else if !strings.Contains(stderr, "gate change approved") {
		t.Fatalf("stderr %q", stderr)
	}
}

func TestGateWaitGivesTheVerdictOnceAndMovesTheRatchetOnce(t *testing.T) {
	e := newE2E(t)
	e.commit(map[string]string{"results.txt": goPass3})
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()

	c, stdout, stderr := e.controller()
	o := gateCmd("sleep 3; cat results.txt")
	o.Prio, o.Timeout, o.Block, o.JSON = DefaultPrio, time.Minute, time.Second, true
	if code := c.Gate(ctx, o); code != out.ExitRunning {
		t.Fatalf("gate: exit %d, want 3\nstdout %s\nstderr %s", code, stdout, stderr)
	}
	var first Report
	decode(t, stdout, &first)
	id := first.PendingIDs[0]
	if first.Jobs[0].Gate != nil {
		t.Fatal("a job that has not ended has no verdict")
	}

	// Another process finishes the job: wait computes the verdict.
	for i := 0; i < 2; i++ {
		c2, so, se := e.controller()
		code := c2.Wait(ctx, WaitOptions{IDs: []string{id}, Block: time.Minute, JSON: true})
		var rep Report
		decode(t, so, &rep)
		g := rep.Jobs[0].Gate
		if code != out.ExitOK || g == nil || g.Verdict != "green" || g.Executed != 3 || g.RatchetAfter != 3 {
			t.Fatalf("wait %d: exit %d, report %+v\nstderr %s", i, code, rep, se)
		}
	}
	if got := e.ratchet(); got != 3 {
		t.Fatalf("ratchet = %d", got)
	}
}

func TestGateWithAGoModuleRunsGoTestJSONForReal(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip("go is not on PATH")
	}
	e := newE2E(t)
	e.backend.Env = nil // the usual Go cache: an empty one would compile the standard library
	e.commit(map[string]string{
		"go.mod":       "module example.com/tiny\n\ngo 1.22\n",
		"tiny.go":      "package tiny\n\nfunc Add(a, b int) int { return a + b }\n",
		"tiny_test.go": "package tiny\n\nimport \"testing\"\n\nfunc TestAdd(t *testing.T) {\n\tt.Run(\"sub\", func(t *testing.T) {\n\t\tif Add(1, 2) != 3 {\n\t\t\tt.Fatal(\"bad\")\n\t\t}\n\t})\n}\n",
	})
	code, stdout, stderr := e.gate(GateOptions{})
	if code != out.ExitOK || !strings.Contains(stdout, "gate: green, 2 tests executed") {
		t.Fatalf("exit %d\nstdout %s\nstderr %s", code, stdout, stderr)
	}

	// Without its test file the same gate runs nothing: exit 4.
	e.git("rm", "-q", "tiny_test.go")
	e.git("-c", "user.name=t", "-c", "user.email=t@example.com", "-c", "commit.gpgsign=false", "commit", "-q", "-m", "drop the tests")
	code, stdout, _ = e.gate(GateOptions{})
	if code != out.ExitFalseGreen || !strings.Contains(stdout, "code=zero_tests") {
		t.Fatalf("exit %d, stdout %s", code, stdout)
	}
}

func TestGateWithoutACommandRefusesWhatItCannotCount(t *testing.T) {
	cases := []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"nothing detected", map[string]string{"notes.txt": "x"}, `"no_gate"`},
		{"npm cannot be counted yet", map[string]string{"package.json": `{"scripts":{"test":"jest"}}`}, `"no_gate_parser"`},
		{"cargo cannot be counted yet", map[string]string{"Cargo.toml": "[package]\n"}, `"no_gate_parser"`},
		{"gatehaul.toml is not read yet", map[string]string{"gatehaul.toml": "x = 1\n"}, `"gate_toml_unsupported"`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			e := newE2E(t)
			e.commit(tc.files)
			o := GateOptions{}
			o.JSON = true
			code, _, stderr := e.gate(o)
			if code != out.ExitUsage || !strings.Contains(stderr, tc.want) || !strings.Contains(stderr, "gatehaul gate -- ") {
				t.Fatalf("exit %d, stderr %s", code, stderr)
			}
		})
	}
}

func TestGateRejectsABadParser(t *testing.T) {
	e := newE2E(t)
	o := gateCmd("true")
	o.Parser = "regex"
	if code, _, stderr := e.gate(o); code != out.ExitUsage || !strings.Contains(stderr, "Fix: ") {
		t.Fatalf("exit %d, stderr %s", code, stderr)
	}
	o = GateOptions{Parser: "junit"}
	if code, _, stderr := e.gate(o); code != out.ExitUsage || !strings.Contains(stderr, "--parser needs a command") {
		t.Fatalf("exit %d, stderr %s", code, stderr)
	}
}

func TestExitForRanksAFalseGreenBetweenAPatchRefusalAndARedJob(t *testing.T) {
	done := func(state job.State, verdictExit int) *jobResult {
		r := &jobResult{done: true, state: state}
		if verdictExit != 0 {
			r.verdict = &GateReport{Exit: verdictExit}
		}
		return r
	}
	falseGreen := done(job.Succeeded, out.ExitFalseGreen)
	red := done(job.Failed, 0)
	lost := done(job.Lost, 0)
	green := done(job.Succeeded, 0)
	for _, tc := range []struct {
		name string
		rs   []*jobResult
		want int
	}{
		{"a false green alone", []*jobResult{falseGreen}, out.ExitFalseGreen},
		{"a false green and a red job", []*jobResult{red, falseGreen}, out.ExitFalseGreen},
		{"a red job and a false green, in the other order", []*jobResult{falseGreen, red}, out.ExitFalseGreen},
		{"infrastructure wins over a false green", []*jobResult{falseGreen, lost}, out.ExitInfra},
		{"a green gate and a green job", []*jobResult{green, green}, out.ExitOK},
	} {
		if got := exitFor(tc.rs, false); got != tc.want {
			t.Errorf("%s: exit %d, want %d", tc.name, got, tc.want)
		}
	}
}
